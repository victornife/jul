// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build kubernetes

package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestDynamicHTTPFallbackPublicationFollowsConfigurationAuthority(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"1"},"items":[]}`)
	}))
	defer api.Close()
	reserve := markerUpstream(t, "reserve-serving")

	for _, authority := range []string{"managed", "file_owned"} {
		t.Run(authority, func(t *testing.T) {
			adminAddr, trafficAddr := freePort(t), freePort(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "jul.toml")
			render := func(ref string) []byte {
				return fmt.Appendf(nil, `
[global]
config_authority = %q
shutdown_timeout = "1s"

[admin]
enabled = true
listen = %q
token = "fallback-publication-fixture-token"
history_dir = %q

[[servers]]
listen = %q

[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://primary"

[[upstreams]]
name = "primary"
fallback_upstream = %q
discovery = { type = "kubernetes", kubernetes = { api_server = %q, namespace = "default", service = "primary", token = "fixture-only", authoritative_empty = true } }

[[upstreams]]
name = "reserve"
servers = [{ address = %q }]
`, authority, adminAddr, filepath.Join(dir, "history"), trafficAddr, ref, api.URL, strings.TrimPrefix(reserve, "http://"))
			}
			write := func(raw []byte) {
				t.Helper()
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			baseline, paired := render(""), render("reserve")
			write(baseline)
			if authority == "managed" {
				if err := NewManagedBaselineStore(path).CommitMark(baseline, ""); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Parse(baseline)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan int, 1)
			go func() {
				done <- Serve(ctx, nil, config.NewTOMLSource(path), cfg, "Jul.IA", "fallback-qualification", WithLogOutput(io.Discard))
			}()
			t.Cleanup(func() {
				cancel()
				select {
				case code := <-done:
					if code != 0 {
						t.Errorf("Serve exit %d", code)
					}
				case <-time.After(5 * time.Second):
					t.Error("Serve did not stop")
				}
			})
			if !waitForURL(t, "http://"+adminAddr+"/healthz", 5*time.Second) {
				t.Fatal("admin listener did not start")
			}
			client := &http.Client{Timeout: 4 * time.Second}
			call := func(method, addr, path, mime string, raw []byte) (int, string) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				if addr == adminAddr {
					req.Header.Set("Authorization", "Bearer fallback-publication-fixture-token")
				}
				if mime != "" {
					req.Header.Set("Content-Type", mime)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				content, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode, string(content)
			}
			plan := func(raw []byte) string {
				t.Helper()
				code, body := call(http.MethodPost, adminAddr, "/api/v1/config/plan", "application/toml", raw)
				var got struct {
					BaseVersion string `json:"base_version"`
					Valid       bool   `json:"valid"`
					Lifecycle   struct {
						CanApplyHot bool `json:"can_apply_hot"`
					} `json:"lifecycle"`
				}
				if err := json.Unmarshal([]byte(body), &got); err != nil || code != 200 ||
					!got.Valid || !got.Lifecycle.CanApplyHot || got.BaseVersion == "" {
					t.Fatalf("candidate was not eligible for hot publication: %d %s (%v)", code, body, err)
				}
				return got.BaseVersion
			}
			waitTraffic := func(status int, want string) {
				t.Helper()
				deadline := time.Now().Add(4 * time.Second)
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					code, body := call(http.MethodGet, trafficAddr, "/", "", nil)
					if code == status && strings.TrimSpace(body) == want {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("traffic = %d %q; want %d %q", code, body, status, want)
					}
					<-ticker.C
				}
			}

			base := plan(paired)
			waitTraffic(503, "503 Service Unavailable")
			apply := "/api/v1/config/apply?base_version=" + url.QueryEscape(base)
			code, body := call(http.MethodPost, adminAddr, apply, "application/toml", paired)
			if authority == "file_owned" {
				if code != 409 || !strings.Contains(body, "file_owned") {
					t.Fatalf("file-owned apply was not denied: %d %s", code, body)
				}
				write(paired)
			} else if code != 200 {
				t.Fatalf("managed apply %d: %s", code, body)
			}
			waitTraffic(200, "reserve-serving")
			if authority == "file_owned" {
				write(baseline)
			} else {
				code, body := call(http.MethodGet, adminAddr, "/api/v1/config/history", "", nil)
				var history adminapi.HistoryListResponse
				if err := json.Unmarshal([]byte(body), &history); err != nil || code != 200 || len(history.Entries) != 1 {
					t.Fatalf("expected one rollback point: %d %s (%v)", code, body, err)
				}
				current := plan(baseline)
				code, body = call(http.MethodPost, adminAddr, "/api/v1/config/rollback", "application/json",
					fmt.Appendf(nil, `{"id":%q,"base_version":%q}`, history.Entries[0].ID, current))
				if code != 200 {
					t.Fatalf("managed rollback %d: %s", code, body)
				}
			}
			waitTraffic(503, "503 Service Unavailable")
		})
	}
}

func TestDynamicHTTPFallbackHandlerHandoffKeepsServingUntilSwap(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"1"},"items":[]}`)
	}))
	defer api.Close()
	first, second, third := markerUpstream(t, "first"), markerUpstream(t, "second"), markerUpstream(t, "third")
	listen := freePort(t)
	cfgFor := func(name, origin string) *config.Config {
		return &config.Config{
			Global: config.GlobalConfig{ShutdownTimeout: config.Duration(time.Second)},
			Servers: []config.ServerConfig{{Listen: listen, Locations: []config.LocationConfig{
				{ProxyPass: "http://primary", Match: config.MatchConfig{Type: "prefix", Path: "/"}},
			}}},
			Upstreams: []config.UpstreamConfig{
				{Name: "primary", FallbackUpstream: name, Discovery: &config.DiscoveryConfig{
					Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
						APIServer: api.URL, Namespace: "default", Service: "primary", Token: "fixture-only", AuthoritativeEmpty: true,
					},
				}},
				{Name: name, Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(origin, "http://"), Weight: 1}}},
			},
		}
	}
	initial := cfgFor("reserve-a", first)
	startup, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	write := func(c *config.Config) {
		t.Helper()
		raw, err := config.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(initial)

	factory, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithCancel(context.Background())
	paused := make(chan chan struct{})
	build := func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		handlers, id, commit, abort, err := factory.Prepare(ctx, cfg)
		if err != nil || cfg.Upstreams[0].FallbackUpstream == "reserve-a" {
			return handlers, id, commit, abort, err
		}
		return handlers, id, func() (upstream.SnapshotMap, func()) {
			snapshots, retire := commit()
			release := make(chan struct{})
			select {
			case paused <- release:
				select {
				case <-release:
				case <-ctx.Done():
				}
			case <-ctx.Done():
			}
			return snapshots, retire
		}, abort, nil
	}
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective), factory.Log, build,
		config.NewTOMLSource(path), func(_ context.Context, cfg *config.Config) error { return config.Validate(cfg) })
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})
	traffic := "http://" + listen
	if !waitForURL(t, traffic, 5*time.Second) {
		t.Fatal("initial fallback did not start")
	}
	client := &http.Client{Timeout: 2 * time.Second}
	expect := func(want string) {
		t.Helper()
		resp, err := client.Get(traffic)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || strings.TrimSpace(string(body)) != want {
			t.Fatalf("traffic = %d %q %v, want %q", resp.StatusCode, body, err, want)
		}
	}

	for _, step := range []struct{ before, after, origin string }{
		{"first", "second", second},
		{"second", "third", third},
		{"third", "second", second},
	} {
		next := cfgFor("reserve-b", step.origin)
		if step.before == "third" {
			next.Upstreams[1].Servers = append(next.Upstreams[1].Servers, config.UpstreamServer{
				Address: strings.TrimPrefix(third, "http://"), Weight: 1, Maintenance: true,
			})
		}
		write(next)
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{Source: server.ReloadSourceFileWatch, Result: result}
		var release chan struct{}
		select {
		case release = <-paused:
		case got := <-result:
			t.Fatalf("reload returned before publication pause: %+v", got)
		case <-time.After(5 * time.Second):
			t.Fatal("pool publication did not reach handoff")
		}
		func() {
			defer close(release)
			expect(step.before)
		}()
		select {
		case got := <-result:
			if got.Outcome != server.ReloadAppliedLive {
				t.Fatalf("reload outcome: %+v", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("publication did not finish")
		}
		expect(step.after)
	}
}

func TestDynamicHTTPFallbackEndpointSliceWithdrawsWithoutClosingExchange(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	poolReg := upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer poolReg.CloseAll()
	factory.PoolReg = poolReg
	factory.GenRes = NewGenerationResources(poolReg)

	entered := make(chan string, 1)
	release := make(chan struct{})
	stop := sync.OnceFunc(func() { close(release) })
	origin := func(name string) *httptest.Server {
		socket := websocket.Handler(func(ws *websocket.Conn) {
			for {
				var message string
				if err := websocket.Message.Receive(ws, &message); err != nil {
					return
				}
				if err := websocket.Message.Send(ws, name+":"+message); err != nil {
					return
				}
			}
		})
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/socket" {
				socket.ServeHTTP(w, r)
				return
			}
			if r.URL.Path == "/held" {
				_, _ = io.WriteString(w, name+";")
				w.(http.Flusher).Flush()
				entered <- name
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = io.WriteString(w, name)
		}))
		t.Cleanup(s.Close)
		return s
	}
	p1, p2, f := origin("primary-1"), origin("primary-2"), origin("fallback")
	t.Cleanup(stop)
	port := func(s *httptest.Server) string {
		t.Helper()
		_, p, err := net.SplitHostPort(strings.TrimPrefix(s.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	const item = `{"addressType":"IPv4","ports":[{"port":%s}],"endpoints":[{"addresses":["127.0.0.1"],"conditions":{"ready":%t},"targetRef":{"uid":%q}}]}`
	const list = `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"1","continue":%q},"items":[%s]}`
	var mode atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("continue") != "":
			http.Error(w, "later page unavailable", http.StatusServiceUnavailable)
		case mode.Load() == 1:
			// The first page alone must not withdraw retained membership.
			fmt.Fprintf(w, list, "next", fmt.Sprintf(item, port(p1), false, "one"))
		case mode.Load() == 2:
			fmt.Fprintf(w, list, "", fmt.Sprintf(item, port(p1), false, "one"))
		default:
			fmt.Fprintf(w, list, "", fmt.Sprintf(item, port(p1), true, "one")+","+fmt.Sprintf(item, port(p2), true, "two"))
		}
	}))
	defer api.Close()

	const listen = "127.0.0.1:18994"
	c := &config.Config{
		Global: config.GlobalConfig{ShutdownTimeout: config.Duration(5 * time.Second)},
		Upstreams: []config.UpstreamConfig{
			{
				Name: "primary", FallbackUpstream: "reserve",
				Discovery: &config.DiscoveryConfig{Type: "kubernetes", Refresh: config.Duration(20 * time.Millisecond),
					Kubernetes: &config.KubernetesDiscovery{APIServer: api.URL, Namespace: "default", Service: "primary", Token: "fixture-only", AuthoritativeEmpty: true}},
			},
			{Name: "reserve", Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(f.URL, "http://"), Weight: 1}}},
		},
		Servers: []config.ServerConfig{{Listen: listen, Locations: []config.LocationConfig{
			{ProxyPass: "http://primary", Match: config.MatchConfig{Type: "prefix", Path: "/"}},
		}}},
	}
	if err := config.ValidateStructure(c); err != nil {
		t.Fatal(err)
	}
	handlers, _, commit, abort, err := factory.Prepare(t.Context(), c)
	if err != nil {
		abort()
		t.Fatal(err)
	}
	snaps, retire := commit()
	defer retire()
	jul := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers[listen].ServeHTTP(w, r.WithContext(upstream.WithSnapshot(r.Context(), snaps)))
	}))
	t.Cleanup(jul.Close)
	t.Cleanup(stop)
	client := jul.Client()
	client.Timeout = 8 * time.Second

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get(jul.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	progress := func(want upstream.DiscoveryOutcome, membership string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			view, _ := poolReg.SnapshotPool("primary", "http").ReadDiscoveryHealth(4)
			if view.Discovery.Outcome == want {
				if view.Fallback == nil || view.Fallback.DiscoveryState != membership {
					t.Fatalf("fallback observation = %+v, want %q", view.Fallback, membership)
				}
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("discovery = %q, want %q", view.Discovery.Outcome, want)
			case <-ticker.C:
			}
		}
	}

	seen := map[string]bool{}
	for range 2 {
		status, body := get("/")
		if status != http.StatusOK {
			t.Fatalf("initial request: %d %s", status, body)
		}
		seen[body] = true
	}
	if !seen["primary-1"] || !seen["primary-2"] || seen["fallback"] {
		t.Fatalf("initial traffic selected %v", seen)
	}
	resp, err := client.Get(jul.URL + "/held")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var admitted string
	select {
	case admitted = <-entered:
	case <-time.After(time.Second):
		t.Fatal("stream did not reach an origin")
	}

	mode.Store(1)
	progress(upstream.DiscoveryFailed, "retained")
	if code, body := get("/"); code != 200 || !strings.HasPrefix(body, "primary-") {
		t.Fatalf("partial list did not preserve primary: %d %s", code, body)
	}
	mode.Store(2)
	progress(upstream.DiscoveryAcceptedEmpty, "authoritative_empty")
	if code, body := get("/"); code != 200 || body != "fallback" {
		t.Fatalf("withdrawal did not select fallback: %d %s", code, body)
	}
	stop()
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != admitted+";"+admitted {
		t.Fatalf("admitted stream did not finish on %q: %q, %v", admitted, body, err)
	}
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(jul.URL, "http")+"/socket", "", jul.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	if err := ws.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	echo := func(message string) {
		t.Helper()
		if err := websocket.Message.Send(ws, message); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := websocket.Message.Receive(ws, &got); err != nil || got != "fallback:"+message {
			t.Fatalf("admitted WebSocket got %q, %v; want fallback:%s", got, err, message)
		}
	}
	echo("before recovery")

	for range 3 {
		mode.Store(0)
		progress(upstream.DiscoveryAccepted, "worker")
		if code, body := get("/"); code != 200 || body != "fallback" {
			t.Fatalf("readiness flap bypassed the failback guard: %d %s", code, body)
		}
		mode.Store(2)
		progress(upstream.DiscoveryAcceptedEmpty, "authoritative_empty")
	}
	mode.Store(0)
	progress(upstream.DiscoveryAccepted, "worker")
	if code, body := get("/"); code != 200 || body != "fallback" {
		t.Fatalf("unstable primary bypassed the failback guard: %d %s", code, body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if code, body := get("/"); code == 200 && strings.HasPrefix(body, "primary-") {
			echo("after failback")
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("sustained healthy membership did not fail back")
		case <-ticker.C:
		}
	}
}

func TestDynamicHTTPFallbackUsesIndependentTLSAndRouteAuth(t *testing.T) {
	dir := t.TempDir()
	primaryCA, _, _, _, _, _ := generateTestPKI(t, t.TempDir())
	fallbackCA, serverCert, serverKey, clientRoots, clientCert, _ := generateTestPKI(t, dir)
	certificate, err := tls.LoadX509KeyPair(serverCert, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(clientCert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	clientCertFile, clientKeyFile := filepath.Join(dir, "client.pem"), filepath.Join(dir, "client.key")
	for path, block := range map[string]*pem.Block{
		clientCertFile: {Type: "CERTIFICATE", Bytes: clientCert.Certificate[0]},
		clientKeyFile:  {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var received atomic.Int64
	remote := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		user, pass, ok := r.BasicAuth()
		payload, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || !ok || user != "fixture" || pass != "demo-only" ||
			string(payload) != "document" || r.TLS.PeerCertificates[0].Subject.CommonName != "alice" {
			http.Error(w, "wrong request or identity", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "remote")
	}))
	remote.TLS = &tls.Config{
		Certificates: []tls.Certificate{certificate}, ClientCAs: clientRoots,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12,
	}
	remote.StartTLS()
	defer remote.Close()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"kind":"EndpointSliceList","apiVersion":"discovery.k8s.io/v1","metadata":{"resourceVersion":"1"},"items":[]}`)
	}))
	defer api.Close()
	htpasswd := writeTempHTPasswd(t, dir, "fixture", "demo-only")
	verified := config.BackendTLSConfig{
		CAMode: "file_only", CAFile: fallbackCA, ServerName: "backend.internal",
		ClientCert: clientCertFile, ClientKey: clientKeyFile,
	}
	for _, test := range []struct {
		name         string
		changeTrust  func(*config.BackendTLSConfig)
		authenticate bool
		status       int
		forwarded    int64
	}{
		{name: "verified", authenticate: true, status: http.StatusOK, forwarded: 1},
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "independent CA", changeTrust: func(tls *config.BackendTLSConfig) { tls.CAFile = primaryCA }, authenticate: true, status: http.StatusBadGateway},
		{name: "hostname mismatch", changeTrust: func(tls *config.BackendTLSConfig) { tls.ServerName = "incorrect.example.test" }, authenticate: true, status: http.StatusBadGateway},
		{name: "client identity missing", changeTrust: func(tls *config.BackendTLSConfig) { tls.ClientCert, tls.ClientKey = "", "" }, authenticate: true, status: http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			factory, cleanup := minimalFactory(t)
			defer cleanup()
			policy := verified
			if test.changeTrust != nil {
				test.changeTrust(&policy)
			}
			const listen = "127.0.0.1:18995"
			cfg := &config.Config{
				Upstreams: []config.UpstreamConfig{
					{
						Name: "primary", FallbackUpstream: "reserve",
						BackendTLS: &config.BackendTLSConfig{CAMode: "file_only", CAFile: primaryCA, ServerName: "primary.example.test"},
						Discovery: &config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{
							APIServer: api.URL, Namespace: "default", Service: "primary", Token: "fixture-only", AuthoritativeEmpty: true,
						}},
					},
					{
						Name: "reserve", BackendTLS: &policy,
						Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(remote.URL, "https://"), Weight: 1}},
					},
				},
				Servers: []config.ServerConfig{{Listen: listen, Locations: []config.LocationConfig{{
					ProxyPass: "https://primary", Match: config.MatchConfig{Type: "prefix", Path: "/"},
					Auth: &config.AuthConfig{Basic: &config.BasicAuthConfig{File: htpasswd}},
				}}}},
			}
			if err := config.ValidateStructure(cfg); err != nil {
				t.Fatal(err)
			}
			handlers, _, commit, abort, err := factory.Prepare(t.Context(), cfg)
			if err != nil {
				abort()
				t.Fatal(err)
			}
			snaps, retire := commit()
			defer retire()
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handlers[listen].ServeHTTP(w, r.WithContext(upstream.WithSnapshot(r.Context(), snaps)))
			}))
			defer gateway.Close()
			before := received.Load()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gateway.URL, strings.NewReader("document"))
			if err != nil {
				t.Fatal(err)
			}
			if test.authenticate {
				req.SetBasicAuth("fixture", "demo-only")
			}
			resp, err := gateway.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != test.status || (test.forwarded == 1 && string(body) != "remote") ||
				received.Load()-before != test.forwarded {
				t.Fatalf("status=%d, body=%q, forwarded=%d, error=%v", resp.StatusCode, body, received.Load()-before, err)
			}
		})
	}
}
