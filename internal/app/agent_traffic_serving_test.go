// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/egress"
)

func TestAgentTrafficServingSignatureAuthenticationAndAlternate(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(public)
	digest := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + encoded + `"}`))
	keyID := base64.RawURLEncoding.EncodeToString(digest[:])
	const directory = "https://agent.example/.well-known/http-message-signatures-directory"

	var normalCalls, alternateCalls atomic.Int32
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		normalCalls.Add(1)
		fmt.Fprint(w, r.Header.Get(config.AgentClassHeader))
	}))
	defer main.Close()
	alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alternateCalls.Add(1)
		for _, name := range []string{"Authorization", "Cookie", config.AgentClassHeader, "X-Forwarded-For"} {
			if r.Header.Get(name) != "" {
				t.Errorf("alternate received %s", name)
			}
		}
		if r.URL.RawQuery != "" {
			t.Error("alternate received application query")
		}
		w.Header().Set("Set-Cookie", "shadow_cookie=1")
		fmt.Fprint(w, "alternate")
	}))
	defer alternate.Close()
	authFile := quotaBasicFile(t, map[string]string{"operator": "secret-password"})
	cfg := &config.Config{
		AgentTraffic: map[string]config.AgentTrafficPolicy{"browser": {
			Mode: "enforce", ForwardClass: true,
			Signers: []config.AgentTrafficSigner{{Directory: directory, PublicKeys: []string{encoded}}},
			Actions: []config.AgentTrafficAction{{Class: "unknown", Alternate: "http://shadow"}},
		}},
		Upstreams: []config.UpstreamConfig{{Name: "shadow", Servers: []config.UpstreamServer{
			{Address: strings.TrimPrefix(alternate.URL, "http://")},
		}}},
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:8080", ServerNames: []string{"app.example"},
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "exact", Path: "/public/browser"},
				ProxyPass: main.URL, AgentTraffic: "browser",
				Auth:    &config.AuthConfig{Basic: &config.BasicAuthConfig{File: authFile}},
				Headers: map[string]string{config.AgentClassHeader: "untrusted"},
			}, {
				Match:     config.MatchConfig{Type: "exact", Path: "/ordinary"},
				ProxyPass: main.URL,
			}},
		}},
	}
	server := startQuotaHTTPServer(t, cfg)

	request := func(signed, login bool, method string, body io.Reader) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+"/public//browser?application=secret", body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "app.example"
		req.Header.Set(config.AgentClassHeader, "inbound-forgery")
		req.AddCookie(&http.Cookie{Name: "credential", Value: "secret"})
		if login {
			req.SetBasicAuth("operator", "secret-password")
		}
		if signed {
			now := time.Now().Unix()
			proof := fmt.Sprintf(`("@authority" "@method" "@path" "@query" "signature-agent";key="j");created=%d;expires=%d;keyid="%s";tag="web-bot-auth"`, now, now+60, keyID)
			message := fmt.Sprintf("\"@authority\": %s\n\"@method\": %s\n\"@path\": %s\n\"@query\": ?%s\n\"signature-agent\";key=\"j\": \"%s\"\n\"@signature-params\": %s",
				req.Host, req.Method, req.URL.EscapedPath(), req.URL.RawQuery, directory, proof)
			sig := ed25519.Sign(private, []byte(message))
			req.Header.Set("Signature-Agent", `j="`+directory+`"`)
			req.Header.Set("Signature-Input", "j="+proof)
			req.Header.Set("Signature", "j=:"+base64.StdEncoding.EncodeToString(sig)+":")
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data), resp.Header
	}
	if status, _, _ := request(true, false, "GET", nil); status != http.StatusUnauthorized {
		t.Fatalf("signature affected authorization: %d", status)
	}
	if status, class, _ := request(true, true, "GET", nil); status != http.StatusOK || class != "verified_agent" {
		t.Fatalf("signed ingress: %d %q", status, class)
	}
	if status, reply, headers := request(false, true, "GET", nil); status != http.StatusOK || reply != "alternate" ||
		headers.Get("Set-Cookie") != "" || !strings.Contains(headers.Get("Cache-Control"), "no-store") {
		t.Fatalf("alternate request: %d %q %v", status, reply, headers)
	}
	if status, class, _ := request(false, true, "POST", strings.NewReader("body")); status != http.StatusOK || class != "unknown" {
		t.Fatalf("body request must use primary and strip reserved header: %d %q", status, class)
	}
	ordinary, err := http.NewRequest(http.MethodGet, server.URL+"/ordinary", nil)
	if err != nil {
		t.Fatal(err)
	}
	ordinary.Host = "app.example"
	ordinary.Header.Set(config.AgentClassHeader, "verified_agent")
	response, err := server.Client().Do(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	class, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || len(class) != 0 {
		t.Fatalf("unattached sibling must strip a supplied class: %d %q %v", response.StatusCode, class, err)
	}
	if normalCalls.Load() != 3 || alternateCalls.Load() != 1 {
		t.Fatalf("dispatch count mismatch: main %d, alternate %d", normalCalls.Load(), alternateCalls.Load())
	}
}

func TestAgentTrafficBuildStagesSourcesAndRejectsUnguardedRefresh(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := egress.NewManager(config.EgressConfig{})
	if err != nil {
		t.Fatal(err)
	}
	factory.Egress = manager
	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.AgentTraffic = map[string]config.AgentTrafficPolicy{
		"browser": {Signers: []config.AgentTrafficSigner{{Directory: "https://agent.example/keys", Refresh: true}}},
	}
	cfg.Servers[0].Locations[0].AgentTraffic = "browser"
	if _, _, err := factory.Build(t.Context(), cfg, false); err == nil || !strings.Contains(err.Error(), "guarded HTTPS") {
		t.Fatalf("runtime preflight accepted unguarded remote agent trust: %v", err)
	}
	cfg.Egress = config.EgressConfig{Enabled: true, Allow: []string{"agent.example"}}
	if _, _, err := factory.Build(t.Context(), cfg, false); err != nil {
		t.Fatalf("guarded agent trust preflight: %v", err)
	}
	if got := factory.Metrics.Snapshot().AgentTrafficHealth; len(got) != 0 {
		t.Fatalf("preflight published uncommitted agent sources: %v", got)
	}
}
