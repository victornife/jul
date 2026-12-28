// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package agenttraffic

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/middleware"
)

const directory = "https://agent.example/.well-known/http-message-signatures-directory"

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func signRequest(r *http.Request, private ed25519.PrivateKey, dir string, created, expires time.Time, legacy bool) {
	label := `"signature-agent";key="proof"`
	agent := `proof="` + dir + `"`
	tag := "web-bot-auth"
	if legacy {
		label = `"signature-agent"`
		agent = `"` + dir + `"`
		tag = "webbotauth"
	}
	key := thumbprint(private.Public().(ed25519.PublicKey))
	input := fmt.Sprintf(`("@authority" "@method" "@path" "@query" %s);created=%d;expires=%d;keyid="%s";tag="%s"`,
		label, created.Unix(), expires.Unix(), key, tag)
	message := fmt.Sprintf("\"@authority\": %s\n\"@method\": %s\n\"@path\": %s\n\"@query\": ?%s\n%s: \"%s\"\n\"@signature-params\": %s",
		r.Host, r.Method, r.URL.EscapedPath(), r.URL.RawQuery, label, dir, input)
	sig := ed25519.Sign(private, []byte(message))
	r.Header.Set("Signature-Agent", agent)
	r.Header.Set("Signature-Input", "proof="+input)
	r.Header.Set("Signature", "proof=:"+base64.StdEncoding.EncodeToString(sig)+":")
}

func TestAgentVerification(t *testing.T) {
	public, private := testKey(t)
	now := time.Now()
	lookup := func(dir, id string, _ time.Time) (ed25519.PublicKey, result) {
		if dir != directory {
			return nil, unconfigured
		}
		if id != thumbprint(public) {
			return nil, invalid
		}
		return public, verified
	}
	for _, test := range []struct {
		name  string
		alter func(*http.Request) *http.Request
		want  result
	}{
		{"signed request", nil, verified},
		{"legacy directory form", func(r *http.Request) *http.Request {
			signRequest(r, private, directory, now, now.Add(time.Minute), true)
			return r
		}, verified},
		{"unsigned", func(r *http.Request) *http.Request { r.Header.Del("Signature-Agent"); return r }, unsigned},
		{"missing input", func(r *http.Request) *http.Request { r.Header.Del("Signature-Input"); return r }, invalid},
		{"target preserved", func(r *http.Request) *http.Request {
			r = PreserveTarget(r)
			r.URL.Path, r.URL.RawPath = "/different", ""
			return r
		}, verified},
		{"modified target", func(r *http.Request) *http.Request { r.URL.RawQuery = "a=2"; return r }, invalid},
		{"modified authority", func(r *http.Request) *http.Request { r.Host = "other.example"; return r }, invalid},
		{"modified method", func(r *http.Request) *http.Request { r.Method = "HEAD"; return r }, invalid},
		{"unconfigured", func(r *http.Request) *http.Request {
			r.Header.Set("Signature-Agent", `proof="https://other.example/keys"`)
			return r
		}, unconfigured},
		{"duplicate member", func(r *http.Request) *http.Request {
			r.Header.Add("Signature-Agent", r.Header.Get("Signature-Agent"))
			return r
		}, invalid},
		{"oversized", func(r *http.Request) *http.Request {
			r.Header.Set("Signature-Agent", strings.Repeat("x", maxSignatureHeaders))
			return r
		}, invalid},
		{"expired", func(r *http.Request) *http.Request {
			signRequest(r, private, directory, now.Add(-time.Hour), now, false)
			return r
		}, invalid},
		{"long lifetime", func(r *http.Request) *http.Request {
			signRequest(r, private, directory, now, now.Add(25*time.Hour), false)
			return r
		}, invalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "https://web.example/a//b%2Fc?a=1", nil)
			signRequest(request, private, directory, now, now.Add(time.Minute), false)
			if test.alter != nil {
				request = test.alter(request)
			}
			if got := verifyRequest(request, now, lookup); got != test.want {
				t.Fatalf("verification = %s, want %s", got, test.want)
			}
		})
	}
}

func TestAgentDirectoryAndFeedSnapshots(t *testing.T) {
	public, _ := testKey(t)
	jwks := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"%s","kid":"%s"}]}`,
		base64.RawURLEncoding.EncodeToString(public), thumbprint(public))
	keys, err := parseDirectory([]byte(jwks))
	if err != nil || len(keys[thumbprint(public)]) != ed25519.PublicKeySize {
		t.Fatalf("parse directory = %v, %v", keys, err)
	}
	if _, err := parseDirectory([]byte(strings.Replace(jwks, thumbprint(public), "unbound-key", 1))); err == nil {
		t.Fatal("accepted incorrect key ID")
	}
	if keys, err := parseDirectory([]byte(`{"keys":[]}`)); err != nil || len(keys) != 0 {
		t.Fatalf("empty revocation snapshot = %v, %v", keys, err)
	}

	networks, err := parseFeed([]byte("# prefix, origin\n192.0.2.0/24 AS64500\n192.0.2.64/26,64501\n2001:db8::/32,64501\n"), []uint32{64500, 64501})
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]uint32{"192.0.2.1": 64500, "192.0.2.70": 64501, "2001:db8::1": 64501, "198.51.100.1": 0} {
		if _, got := networks.match(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s matched ASN %d, want %d", ip, got, want)
		}
	}
	if _, err := parseFeed([]byte("192.0.2.2/24,64501"), nil); err == nil {
		t.Fatal("accepted a prefix with host bits")
	}
	filtered, err := parseFeed([]byte("192.0.2.0/24,64500\n"), []uint32{64501})
	if err != nil {
		t.Fatal(err)
	}
	if length, _ := filtered.match(netip.MustParseAddr("192.0.2.1")); length != -1 {
		t.Fatal("accepted unselected ASN")
	}
}

func TestAgentBrowserControls(t *testing.T) {
	manager, err := New(map[string]config.AgentTrafficPolicy{"browser": {
		Probe: true, Decoy: true, Mode: "enforce",
		Networks: []config.AgentTrafficNetwork{{CIDR: "192.0.2.0/24"}},
	}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher := manager.Policy("browser").Dispatcher("browser", nil, nil, true)

	const body = `<!doctype html><html><body><p>Home</p></body></html>`
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("ETag", "\"origin\"")
		if r.URL.Path == "/csp" {
			w.Header().Set("Content-Security-Policy", "script-src 'none'")
		}
		if class := Class(r.Context()); class != "" {
			w.Header().Set("Test-Class", class)
		}
		fmt.Fprint(w, body)
	})
	h := dispatcher.Observe(dispatcher.Handle(origin))
	initial := httptest.NewRecorder()
	h.ServeHTTP(initial, httptest.NewRequest("GET", "https://app.example/", nil))
	page := initial.Body.String()
	if !strings.Contains(page, "navigator.webdriver") || !strings.Contains(page, "hidden inert") ||
		initial.Header().Get("ETag") != "" || initial.Header().Get("Content-Length") != fmt.Sprint(len(page)) {
		t.Fatalf("browser instrumentation: %v %q", initial.Header(), page)
	}
	tokenRegex := regexp.MustCompile(`__jul_agent=([a-zA-Z0-9_-]+)`)
	tokens := tokenRegex.FindAllStringSubmatch(page, -1)
	if len(tokens) != 2 {
		t.Fatalf("expected two signals, got %v", tokens)
	}

	probe := httptest.NewRequest("POST", "https://app.example/?__jul_agent="+tokens[0][1], strings.NewReader("1"))
	probe.Header.Set("Sec-Fetch-Site", "same-origin")
	probe.Header.Set("Origin", "https://app.example")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, probe)
	if rr.Code != http.StatusNoContent || len(rr.Result().Cookies()) != 1 {
		t.Fatalf("probe result = %d, %v", rr.Code, rr.Header())
	}
	cookie := rr.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" || !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Fatalf("unsafe probe cookie %v", cookie)
	}
	prefetch := httptest.NewRequest("GET", "https://app.example/?__jul_agent="+tokens[1][1], nil)
	prefetch.Header.Set("Sec-Purpose", "prefetch;prerender")
	speculative := httptest.NewRecorder()
	h.ServeHTTP(speculative, prefetch)
	if speculative.Code != http.StatusNoContent || len(speculative.Result().Cookies()) != 0 {
		t.Fatalf("prefetch yielded browser evidence: %d %v", speculative.Code, speculative.Header())
	}
	decoy := httptest.NewRequest("GET", "https://app.example/?__jul_agent="+tokens[1][1], nil)
	decoy.AddCookie(cookie)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, decoy)
	if rr.Code != http.StatusNoContent || len(rr.Result().Cookies()) != 1 {
		t.Fatalf("decoy result = %d, %v", rr.Code, rr.Header())
	}

	req := httptest.NewRequest("GET", "https://app.example/csp", nil)
	req = req.WithContext(clientaddr.NewContext(req.Context(), clientaddr.Identity{Client: netip.MustParseAddr("192.0.2.5")}))
	req.AddCookie(rr.Result().Cookies()[0])
	check := httptest.NewRecorder()
	h.ServeHTTP(check, req)
	if check.Header().Get("Test-Class") != ClassBot || check.Body.String() != body {
		t.Fatalf("classification or CSP handling = %v %q", check.Header(), check.Body.String())
	}
	tampered := *cookie
	tampered.Value = "x" + tampered.Value[1:]
	req = httptest.NewRequest("GET", "https://other.example/", nil)
	req.AddCookie(&tampered)
	check = httptest.NewRecorder()
	h.ServeHTTP(check, req)
	if check.Header().Get("Test-Class") != ClassUnknown {
		t.Fatalf("forged cookie influenced class: %v", check.Header())
	}
}

func TestAgentDispatcher(t *testing.T) {
	for _, mode := range []string{"observe", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			m, err := New(map[string]config.AgentTrafficPolicy{"traffic": {
				Mode:         mode,
				ForwardClass: true,
				Actions:      []config.AgentTrafficAction{{Class: ClassUnknown, Rate: 1, Burst: 1, Alternate: "http://alternate"}},
			}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var events []string
			dispatch := m.Policy("traffic").Dispatcher("traffic", middleware.NewRateLimiterStore(t.Context(), 0, 0), func(class, verdict, reason, action, network string) {
				events = append(events, action)
			}, true)
			mainCalls, alternateCalls := 0, 0
			main := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mainCalls++
				if r.Header.Get(config.AgentClassHeader) != "" {
					t.Error("reserved header reached configured action")
				}
				w.WriteHeader(200)
			})
			alternate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				alternateCalls++
				if len(r.Header) != 0 || r.URL.RawQuery != "" || r.RemoteAddr != "" || ProxyClass(r.Context()) != "" {
					t.Errorf("alternate received request context: %v %s", r.Header, r.URL)
				}
				w.Header().Set("Set-Cookie", "shadow=1")
				w.Header().Set("Location", "https://elsewhere.invalid/")
				fmt.Fprint(w, "alternate")
			})
			h := dispatch.Observe(dispatch.Handle(Alternate(main, map[string]http.Handler{ClassUnknown: alternate})))
			for n := range 2 {
				req := httptest.NewRequest(http.MethodGet, "https://app.example/?private=1", nil)
				req.Header.Set("Cookie", "session=secret")
				req.Header.Set(config.AgentClassHeader, "verified_agent")
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, req)
				if mode == "enforce" && n == 1 {
					if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
						t.Fatalf("limiter response = %d %v", rr.Code, rr.Header())
					}
				} else if rr.Code != http.StatusOK || rr.Header().Get("Set-Cookie") != "" || rr.Header().Get("Location") != "" {
					t.Fatalf("request %d failed: %d %v", n, rr.Code, rr.Header())
				}
			}
			if mode == "observe" && (mainCalls != 2 || alternateCalls != 0 || strings.Join(events, ",") != "evaluated,would_route,evaluated,would_rate_limit") {
				t.Fatalf("observe: main=%d alternate=%d events=%v", mainCalls, alternateCalls, events)
			}
			if mode == "enforce" && (mainCalls != 0 || alternateCalls != 1 || strings.Join(events, ",") != "evaluated,routed,evaluated,rate_limited") {
				t.Fatalf("enforce: main=%d alternate=%d events=%v", mainCalls, alternateCalls, events)
			}
		})
	}
}

func TestAgentManagedSources(t *testing.T) {
	public, _ := testKey(t)
	jwks := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"%s"}]}`, base64.RawURLEncoding.EncodeToString(public))
	var broken atomic.Bool
	redirected := make(chan struct{}, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/directory":
			if broken.Load() {
				http.Redirect(w, r, "/unexpected", http.StatusFound)
				return
			}
			fmt.Fprint(w, jwks)
		case "/aws":
			if broken.Load() {
				fmt.Fprint(w, "unparseable")
				return
			}
			fmt.Fprint(w, `{"prefixes":[{"ip_prefix":"192.0.2.0/24"}],"ipv6_prefixes":[{"ipv6_prefix":"2001:db8::/32"}]}`)
		case "/google":
			fmt.Fprint(w, `{"prefixes":[{"ipv6Prefix":"2001:db8:1::/48"},{"ipv4Prefix":"198.51.100.0/24"}]}`)
		default:
			redirected <- struct{}{}
		}
	}))
	defer server.Close()

	cfg := map[string]config.AgentTrafficPolicy{"browser": {
		Signers: []config.AgentTrafficSigner{{Directory: server.URL + "/directory", Refresh: true}},
		Feeds:   []config.AgentTrafficFeed{{URL: server.URL + "/aws", Format: "aws"}, {URL: server.URL + "/google", Format: "google"}},
	}}
	if _, err := New(cfg, nil, nil); err == nil {
		t.Fatal("configured sources without guarded client")
	}
	refreshed := make(chan string, 3)
	manager, err := New(cfg, server.Client(), func(source, state string) {
		refreshed <- source + ":" + state
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range manager.SourceHealth() {
		if source.State != "pending" {
			t.Fatalf("pre-publication source state: %v", source)
		}
	}
	manager.Start()
	defer manager.Close()
	for _, want := range []string{"directory:ready", "network_feed:ready", "network_feed:ready"} {
		select {
		case got := <-refreshed:
			if got != want {
				t.Fatalf("refresh = %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("source refresh timed out")
		}
	}
	policy := manager.Policy("browser")
	if policy.signers[server.URL+"/directory"].current.Load().keys[thumbprint(public)] == nil {
		t.Fatal("fresh key is unavailable")
	}
	for i, ip := range []string{"192.0.2.10", "2001:db8:1::4"} {
		if length, _ := policy.feeds[i].current.Load().match(netip.MustParseAddr(ip)); length < 0 {
			t.Fatalf("provider feed %d did not contain %s", i, ip)
		}
	}
	broken.Store(true)
	manager.refresh(t.Context(), manager.sources[0])
	if event := <-refreshed; event != "directory:last_known_good" {
		t.Fatalf("failed refresh should preserve known keys: %s", event)
	}
	select {
	case <-redirected:
		t.Fatal("directory redirect was followed")
	default:
	}
	manager.refresh(t.Context(), manager.sources[1])
	if event := <-refreshed; event != "network_feed:last_known_good" {
		t.Fatalf("malformed feed should preserve known prefixes: %s", event)
	}
	withNetwork := httptest.NewRequest("GET", "https://app.example/", nil)
	withNetwork.RemoteAddr = "192.0.2.10:3000"
	if matched, state := policy.networkContext(withNetwork, time.Now()); !matched || state != "matched" {
		t.Fatalf("feed classification = %v %s", matched, state)
	}
	expired := *policy.feeds[0].current.Load()
	expired.expires = time.Now().Add(-time.Second)
	policy.feeds[0].current.Store(&expired)
	if matched, state := policy.networkContext(withNetwork, time.Now()); matched || state != "unmatched" {
		t.Fatalf("expired feed classification = %v %s", matched, state)
	}
	manager.sources[0].last.Store(&refreshObservation{state: "ready", lastSuccess: time.Now().Add(-maxSourceAge)})
	if state := manager.SourceHealth()[0].State; state != "unavailable" {
		t.Fatalf("expired source = %s", state)
	}
	if _, err := parseNetworkSource([]byte(`{"prefixes":[{"ipv4Prefix":"2001:db8:1::/48"}]}`), config.AgentTrafficFeed{Format: "google"}); err == nil {
		t.Fatal("accepted a provider prefix in the wrong address family")
	}
}

func TestAgentMarkupEligibility(t *testing.T) {
	for _, test := range []struct {
		name, body, cache, encoding string
		want                        bool
	}{
		{"private", "<html><body></body></html>", "private, no-store", "", true},
		{"cacheable", "<html><body></body></html>", "public, max-age=10", "", false},
		{"compressed", "<html><body></body></html>", "no-store", "gzip", false},
		{"base tag", "<html><head><base href=\"https://elsewhere.invalid\"></head><body></body></html>", "no-store", "", false},
		{"meta CSP", "<html><head><meta http-equiv=\"Content-Security-Policy\" content=\"script-src 'none'\"></head><body></body></html>", "no-store", "", false},
		{"no body terminator", "<html><body>", "no-store", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, err := New(map[string]config.AgentTrafficPolicy{"instrument": {Probe: true}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := manager.Policy("instrument")
			backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Content-Length", fmt.Sprint(len(test.body)))
				w.Header().Set("Cache-Control", test.cache)
				w.Header().Set("Content-Encoding", test.encoding)
				fmt.Fprint(w, test.body)
			})
			r := httptest.NewRequest("GET", "https://app.example/", nil)
			w := httptest.NewRecorder()
			path.serveHTML(backend, w, r)
			if got := strings.Contains(w.Body.String(), "navigator.webdriver"); got != test.want {
				t.Fatalf("injected %v, want %v", got, test.want)
			}
		})
	}
}

func TestAgentVerificationPolicyTrustAndCapacity(t *testing.T) {
	public, private := testKey(t)
	m, err := New(map[string]config.AgentTrafficPolicy{"signed": {
		Mode: "enforce", ForwardClass: true,
		Signers: []config.AgentTrafficSigner{{Directory: directory, PublicKeys: []string{base64.RawURLEncoding.EncodeToString(public)}}},
	}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := m.Policy("signed")
	now := time.Now()
	r := httptest.NewRequest("GET", "https://app.example/", nil)
	signRequest(r, private, directory, now, now.Add(time.Minute), false)
	if got, _ := p.verify(r, now); got != verified {
		t.Fatalf("known signer: %s", got)
	}
	for i := 0; i < cap(p.slots); i++ {
		p.slots <- struct{}{}
	}
	if got, reason := p.verify(r, now); got != unavailable || reason != "verifier_capacity" {
		t.Fatalf("saturated verifier: %s %s", got, reason)
	}
	for len(p.slots) != 0 {
		<-p.slots
	}
	_, unknownKey := testKey(t)
	signRequest(r, unknownKey, directory, now, now.Add(time.Minute), false)
	if got, _ := p.verify(r, now); got != invalid {
		t.Fatalf("unknown key: %s", got)
	}
	signRequest(r, private, "https://unknown.example/keys", now, now.Add(time.Minute), false)
	if got, _ := p.verify(r, now); got != unconfigured {
		t.Fatalf("unknown directory: %s", got)
	}
	signRequest(r, private, directory, now, now.Add(time.Minute), false)
	p.signers[directory].current.Store(&signerSnapshot{keys: publicKeys{thumbprint(public): public}, expires: now})
	if got, reason := p.verify(r, now); got != unavailable || reason != "verification_keys_unavailable" {
		t.Fatalf("expired keys: %s %s", got, reason)
	}
}

func TestAgentCoveredDerivedComponents(t *testing.T) {
	r := httptest.NewRequest("POST", "https://example.test:443/a%2Fb?q=1", strings.NewReader("a"))
	r.RequestURI = "/a%2Fb?q=1"
	r.Header["X-Parts"] = []string{" one ", "two"}
	for name, want := range map[string]string{
		"@authority": "example.test", "@scheme": "https", "@path": "/a%2Fb", "@method": "POST",
		"@query": "?q=1", "@target-uri": "https://example.test/a%2Fb?q=1", "@request-target": "/a%2Fb?q=1",
		"content-length": "1", "x-parts": "one, two",
	} {
		got, err := componentValue(r, name)
		if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := componentValue(r, "@unsupported"); err == nil {
		t.Error("accepted unsupported derived component")
	}
	r.Host = "[2001:DB8::1]:443"
	r.URL.RawQuery = ""
	r.URL.ForceQuery = false
	if got, _ := componentValue(r, "@target-uri"); got != "https://[2001:db8::1]/a%2Fb" {
		t.Errorf("IPv6 target URI = %q", got)
	}
}

func TestAgentStreamingResponseEscapesBuffer(t *testing.T) {
	for _, reason := range []string{"flush", "oversize"} {
		t.Run(reason, func(t *testing.T) {
			m, err := New(map[string]config.AgentTrafficPolicy{"probe": {Probe: true}}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Content-Length", "8000")
				w.WriteHeader(http.StatusEarlyHints)
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, "<html><body>")
				if reason == "flush" {
					_ = http.NewResponseController(w).Flush()
				} else {
					fmt.Fprint(w, strings.Repeat("x", maxHTML))
				}
				fmt.Fprint(w, "</body></html>")
			})
			m.Policy("probe").serveHTML(handler, recorder, httptest.NewRequest("GET", "https://app.example/", nil))
			if strings.Contains(recorder.Body.String(), "navigator.webdriver") || !strings.HasSuffix(recorder.Body.String(), "</body></html>") {
				t.Fatal("streaming response was changed or lost")
			}
		})
	}
}

func BenchmarkAgentVerifier(b *testing.B) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		b.Fatal(err)
	}
	manager, err := New(map[string]config.AgentTrafficPolicy{"profile": {
		Signers: []config.AgentTrafficSigner{{Directory: directory, PublicKeys: []string{base64.RawURLEncoding.EncodeToString(public)}}},
	}}, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	policy := manager.Policy("profile")
	now := time.Now()
	for _, name := range []string{"unsigned", "signed"} {
		b.Run(name, func(b *testing.B) {
			request := httptest.NewRequest("GET", "https://app.example/path?q=1", nil)
			if name == "signed" {
				signRequest(request, private, directory, now, now.Add(time.Hour), false)
			}
			b.ReportAllocs()
			for b.Loop() {
				policy.verify(request, now)
			}
		})
	}
}

func TestAgentVerificationMalformedProofs(t *testing.T) {
	public, private := testKey(t)
	now := time.Now()
	lookup := func(dir, id string, now time.Time) (ed25519.PublicKey, result) { return public, verified }
	for _, tc := range []struct {
		name, header, value string
	}{
		{"invalid signature dictionary", "Signature", "???"},
		{"incorrect signature value type", "Signature", "proof=?1"},
		{"empty signature value", "Signature", "proof=::"},
		{"missing label", "Signature-Input", "other=?1"},
		{"unexpected agent member", "Signature-Agent", "proof=?1"},
		{"ambiguous legacy string", "Signature-Agent", "\"https://legacy.example\";foo"},
		{"unsupported tag", "Signature-Input", `proof=("@authority");tag="another-profile"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://app.example/", nil)
			signRequest(req, private, directory, now, now.Add(time.Minute), false)
			req.Header.Set(tc.header, tc.value)
			if got := verifyRequest(req, now, lookup); got != invalid {
				t.Fatalf("malformed proof = %s", got)
			}
		})
	}
}

func TestAgentUnattributedAndExcludedRequests(t *testing.T) {
	manager, err := New(map[string]config.AgentTrafficPolicy{"traffic": {
		Mode: "enforce", ForwardClass: true,
		Networks: []config.AgentTrafficNetwork{{CIDR: "192.0.2.0/24"}},
	}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := manager.Policy("traffic")
	for _, remote := range []string{"192.0.2.1:1234", ""} {
		r := httptest.NewRequest("GET", "http://app.example/", nil)
		r.RemoteAddr = remote
		if remote != "" {
			r = r.WithContext(clientaddr.NewContext(r.Context(), clientaddr.Identity{
				Client: netip.MustParseAddr("192.0.2.1"), Result: clientaddr.ResultMalformed,
			}))
		}
		if matched, state := p.networkContext(r, time.Now()); matched || state != "unattributed" {
			t.Fatalf("unattributed client: %v %s", matched, state)
		}
	}
	observe := p.Dispatcher("traffic", nil, func(_, _, _, _, _ string) {
		t.Error("excluded request produced a decision")
	}, false)
	pass := observe.Observe(observe.Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Class(r.Context()) != "" || r.Header.Get(config.AgentClassHeader) != "" {
			t.Error("excluded request supplied a classification")
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	for _, method := range []string{http.MethodOptions, http.MethodConnect, http.MethodGet} {
		req := httptest.NewRequest(method, "http://app.example/", nil)
		req.Header.Set(config.AgentClassHeader, "verified_agent")
		if method == http.MethodOptions {
			req.Header.Set("Access-Control-Request-Method", "GET")
		}
		if method == http.MethodGet {
			req.Header.Set("Upgrade", "websocket")
		}
		rr := httptest.NewRecorder()
		pass.ServeHTTP(rr, req)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("excluded %s response: %d", method, rr.Code)
		}
	}
}

func TestAgentBrowserCallbackRecognitionMatchesDispatch(t *testing.T) {
	manager, err := New(map[string]config.AgentTrafficPolicy{"browser": {
		Probe: true, Decoy: true, Mode: "enforce",
	}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := manager.Policy("browser")
	r := httptest.NewRequest("GET", "https://app.example/", nil)
	now := time.Now()
	probe := policy.seal(r, "signal", byte(probeSignal), now.Add(time.Minute))
	decoy := policy.seal(r, "signal", byte(decoySignal), now.Add(time.Minute))

	for _, tc := range []struct {
		name, method, query, origin, body string
		enabled                           bool
		want                              int
		observed                          bool
	}{
		{"probe", "POST", probe, "https://app.example:443", "7", true, 204, false},
		{"invalid callback body", "POST", probe, "https://app.example", "x", true, 400, false},
		{"probe token on GET", "GET", probe, "", "", true, 200, true},
		{"decoy token on POST", "POST", decoy, "https://app.example", "1", true, 200, true},
		{"unmatched origin", "POST", probe, "https://other.example", "1", true, 200, true},
		{"application query", "GET", decoy + "&application=1", "", "", true, 200, true},
		{"disabled instrumentation", "GET", decoy, "", "", false, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observed bool
			dispatch := policy.Dispatcher("browser", nil, func(_, _, _, action, _ string) {
				if action == "evaluated" {
					observed = true
				}
			}, tc.enabled)
			handler := dispatch.Observe(dispatch.Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if Class(r.Context()) != ClassUnknown {
					t.Errorf("ordinary request class = %q", Class(r.Context()))
				}
				w.WriteHeader(http.StatusOK)
			})))
			request := httptest.NewRequest(tc.method, "https://app.example/?"+signalParameter+"="+tc.query, strings.NewReader(tc.body))
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
				request.Header.Set("Sec-Fetch-Site", "same-origin")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, request)
			if rec.Code != tc.want || observed != tc.observed {
				t.Fatalf("status %d observed %v, want %d %v", rec.Code, observed, tc.want, tc.observed)
			}
		})
	}
}

func TestAgentAlternateRestrictsBrowserDestinationsAndHeaders(t *testing.T) {
	main := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "primary")
	})
	alternate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/approved" {
			t.Errorf("alternate saw a different path than the attached route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Alt-Svc", "fixture")
		w.Header().Set("Trailer", "Set-Cookie")
		fmt.Fprint(w, "<p>alternate</p>")
		w.Header().Set(http.TrailerPrefix+"Set-Cookie", "fixture=1")
	})
	handler := Alternate(main, map[string]http.Handler{ClassUnknown: alternate})
	for _, tc := range []struct {
		mode, dest, typ, body string
	}{
		{"no-cors", "script", "", "primary"},
		{"same-origin", "serviceworker", "", "primary"},
		{"navigate", "document", "text/html", "<p>alternate</p>"},
		{"", "", "text/plain; charset=utf-8", "<p>alternate</p>"},
	} {
		r := httptest.NewRequest("GET", "https://app.example/", nil)
		r.Header.Set("Sec-Fetch-Mode", tc.mode)
		r.Header.Set("Sec-Fetch-Dest", tc.dest)
		request := &alternateRequest{method: http.MethodGet, path: "/approved", document: documentNavigation(r)}
		r = r.WithContext(context.WithValue(r.Context(), stateKey{}, state{allowPropagation: true, class: ClassUnknown, alternate: request}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Body.String() != tc.body {
			t.Errorf("%s received %q, want %q", tc.dest, rec.Body.String(), tc.body)
		}
		if tc.typ != "" && rec.Header().Get("Content-Type") != tc.typ {
			t.Errorf("%s mime = %q, want %q", tc.dest, rec.Header().Get("Content-Type"), tc.typ)
		}
		for _, name := range []string{"Service-Worker-Allowed", "Alt-Svc", "Trailer", http.TrailerPrefix + "Set-Cookie"} {
			if rec.Header().Get(name) != "" {
				t.Errorf("received isolated upstream header %s", name)
			}
		}
	}
}

func TestAgentReloadCarriesOnlyMatchingRemoteSnapshots(t *testing.T) {
	public, _ := testKey(t)
	beforeConfig := config.AgentTrafficPolicy{
		Mode: "observe", Probe: true,
		Signers: []config.AgentTrafficSigner{{Directory: directory, Refresh: true}},
		Feeds: []config.AgentTrafficFeed{
			{URL: "https://network.example/one", ASNs: []uint32{64500}},
			{URL: "https://network.example/two", ASNs: []uint32{64501}},
		},
	}
	before, err := New(map[string]config.AgentTrafficPolicy{"browser": beforeConfig}, &http.Client{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	keySnapshot := &signerSnapshot{keys: publicKeys{thumbprint(public): public}, expires: now.Add(time.Minute)}
	before.Policy("browser").signers[directory].current.Store(keySnapshot)
	network := newNetworkSnapshot()
	network.add(netip.MustParsePrefix("192.0.2.0/24"), 64500)
	network.prepare()
	network.expires = now.Add(time.Minute)
	before.Policy("browser").feeds[0].current.Store(network)
	before.Policy("browser").feeds[1].current.Store(network)
	before.sources[0].last.Store(&refreshObservation{state: "ready", lastSuccess: now})
	req := httptest.NewRequest("GET", "https://web.example/", nil)
	cookie := before.Policy("browser").seal(req, "cookie", probeAutomated, now.Add(time.Minute))

	nextConfig := beforeConfig
	nextConfig.Mode = "enforce"
	nextConfig.Feeds = []config.AgentTrafficFeed{
		beforeConfig.Feeds[0], {URL: beforeConfig.Feeds[1].URL, ASNs: []uint32{64502}},
	}
	next, err := New(map[string]config.AgentTrafficPolicy{"browser": nextConfig}, &http.Client{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	next.CarryForward(before)
	p := next.Policy("browser")
	if got := p.signers[directory].current.Load(); got != keySnapshot || !got.expires.Equal(keySnapshot.expires) {
		t.Fatal("unchanged directory lost its existing snapshot and expiry")
	}
	if p.feeds[0].current.Load() != network || p.feeds[1].current.Load() != nil {
		t.Fatal("reload retained the wrong network-source state")
	}
	if flags, valid := p.open(req, "cookie", cookie, now); !valid || flags != probeAutomated {
		t.Fatal("reload lost instrumented browser state with unchanged signal configuration")
	}
	after := &signerSnapshot{keys: make(publicKeys), expires: now.Add(time.Minute)}
	p.signers[directory].current.Store(after)
	if before.Policy("browser").signers[directory].current.Load() != keySnapshot {
		t.Fatal("candidate refresh modified the old generation")
	}
}
