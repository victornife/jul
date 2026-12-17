// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/admin"
	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

type mcpHTTPFixture struct {
	client   *http.Client
	endpoint string
	issuer   string
	sign     func(subject string, audience any, typ, scope string) string
}

func newMCPHTTPFixture(t *testing.T, diagnosis bool, deps admin.Deps) mcpHTTPFixture {
	t.Helper()
	return newMCPHTTPFixtureWithIssuer(t, diagnosis, deps, http.NotFoundHandler())
}

func newMCPHTTPFixtureWithIssuer(t *testing.T, diagnosis bool, deps admin.Deps, oauth http.Handler) mcpHTTPFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jwks" {
			oauth.ServeHTTP(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": "test-key", "kty": "RSA", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB",
		}}})
	}))
	t.Cleanup(issuer.Close)
	pair := issuer.TLS.Certificates[0]
	encodedKey, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encodedKey}), 0600); err != nil {
		t.Fatal(err)
	}
	authority := "127.0.0.1"
	baseURL := "https://" + authority
	cfg := config.MCPConfig{
		Enabled: true, Listen: "127.0.0.1:0", Resource: baseURL + "/mcp",
		Issuer: issuer.URL, JWKSURL: issuer.URL + "/jwks", Cert: certPath, Key: keyPath,
		AllowDiagnose: diagnosis, AllowedOrigins: []string{"https://ide.example"},
		SubjectRoles: map[string]string{"operator": "admin", "reader": "docs"},
	}
	adminCfg := config.AdminConfig{Enabled: true, Token: "local-admin"}
	adminCfg.RBAC.Enabled = true
	target := admin.New(adminCfg, nil, deps)
	policy, err := rbac.Build(true, "admin", map[string][]string{"docs": {string(rbac.ConfigRead)}}, nil, "local-admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	target.UpdatePolicy(policy)
	srv, listener, err := ListenHTTPS(cfg, target, issuer.Client())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(listener, "", "") }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("HTTPS listener: %v", err)
		}
	})
	transport := issuer.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == net.JoinHostPort(authority, "443") {
			addr = listener.Addr().String()
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	t.Cleanup(transport.CloseIdleConnections)
	return mcpHTTPFixture{
		endpoint: cfg.Resource, issuer: issuer.URL, client: &http.Client{Transport: transport},
		sign: func(subject string, audience any, typ, scope string) string {
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss": cfg.Issuer, "sub": subject, "aud": audience, "scope": scope,
				"iat": time.Now().Add(-time.Second).Unix(), "exp": time.Now().Add(time.Minute).Unix(),
			})
			token.Header["typ"], token.Header["kid"] = typ, "test-key"
			value, err := token.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			return value
		},
	}
}

type mcpTestTransport func(*http.Request) (*http.Response, error)

func (f mcpTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func (f mcpHTTPFixture) connect(t *testing.T, token *atomic.Pointer[string]) *mcp.ClientSession {
	t.Helper()
	httpClient := &http.Client{Transport: mcpTestTransport(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+*token.Load())
		return f.client.Do(req)
	})}
	client := mcp.NewClient(&mcp.Implementation{Name: "Jul HTTPS acceptance", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: f.endpoint, HTTPClient: httpClient}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("negotiated MCP protocol %s", session.InitializeResult().ProtocolVersion)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestHTTPSMCPTransportBoundaries(t *testing.T) {
	f := newMCPHTTPFixture(t, false, admin.Deps{})
	token := f.sign("operator", f.endpoint, "at+jwt", "mcp:read status:read")
	wrongAudience := f.sign("operator", f.endpoint+"/other", "at+jwt", "mcp:read status:read")
	multipleAudiences := f.sign("operator", []string{f.endpoint, f.endpoint + "/other"}, "at+jwt", "mcp:read status:read")
	idToken := f.sign("operator", f.endpoint, "JWT", "mcp:read status:read")
	unmapped := f.sign("unknown", f.endpoint, "at+jwt", "mcp:read")
	noScope := f.sign("operator", f.endpoint, "at+jwt", "status:read")
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`
	for _, tt := range []struct {
		name, token, origin, host, body, path string
		status                                int
		duplicateCredential                   bool
	}{
		{name: "unauthenticated", status: 401},
		{name: "invalid-token", token: "invalid", status: 401},
		{name: "wrong-audience", token: wrongAudience, status: 401},
		{name: "multiple-audiences", token: multipleAudiences, status: 401},
		{name: "wrong-token-type", token: idToken, status: 401},
		{name: "unmapped-subject", token: unmapped, status: 401},
		{name: "missing-base-scope", token: noScope, status: 403},
		{name: "invalid-origin", token: token, origin: "https://other.example", status: 403},
		{name: "invalid-authority", token: token, host: "other.example", status: 403},
		{name: "unknown-path", path: "/unexpected", status: 404},
		{name: "duplicate-credentials", token: token, duplicateCredential: true, status: 400},
		{name: "oversize", token: token, body: strings.Repeat(" ", httpRequestLimit+1), status: 413},
		{name: "legacy", token: token, origin: "https://ide.example", body: initialize, status: 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			endpoint := f.endpoint
			if tt.path != "" {
				endpoint = strings.TrimSuffix(endpoint, "/mcp") + tt.path
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tt.host
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
				if tt.duplicateCredential {
					req.Header.Add("Authorization", "Bearer "+tt.token)
				}
			}
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			resp, err := f.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d: %s (%v)", resp.StatusCode, tt.status, body, err)
			}
			if tt.status == 401 && !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
				t.Fatal("missing protected resource discovery challenge")
			}
			if tt.name == "legacy" && (!strings.Contains(string(body), "2025-11-25") || resp.Header.Get("Mcp-Session-Id") != "") {
				t.Fatalf("unexpected legacy negotiation: %s", body)
			}
			if resp.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("MCP response is cacheable")
			}
		})
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, strings.TrimSuffix(f.endpoint, "/mcp")+metadataPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var metadata struct {
		Resource string `json:"resource"`
	}
	if err := json.NewDecoder(response.Body).Decode(&metadata); err != nil || response.StatusCode != 200 || metadata.Resource != f.endpoint {
		t.Fatalf("protected resource metadata = %+v, status %d, err %v", metadata, response.StatusCode, err)
	}
	var credential atomic.Pointer[string]
	credential.Store(&token)
	session := f.connect(t, &credential)
	if _, err := session.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: "diagnose_cache_outcome"}); err == nil {
		t.Fatal("diagnosis prompt available while deployment opt-in is off")
	}
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "diagnose_request", Arguments: map[string]string{"host": "demo.example", "path": "/", "question": "cache"},
	}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("disabled diagnosis tool returned %v, want unknown tool", err)
	}
}

func TestHTTPSMCPPerRequestAuthorization(t *testing.T) {
	const listen = "127.0.0.1:18081"
	cfg := &config.Config{
		Cache: config.CacheConfig{Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute), DecisionSamples: true},
		Servers: []config.ServerConfig{{
			Listen: listen, ServerNames: []string{"demo.example"},
			Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://127.0.0.1:8081", Cache: true},
			},
		}},
	}
	c, err := cache.New(cfg.Cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	activated := time.Now().Add(-time.Minute)
	probe := &cancellationCache{Purger: c, inspect: c.InspectScope, entered: make(chan struct{}), cancelled: make(chan struct{})}
	f := newMCPHTTPFixture(t, true, admin.Deps{Cache: probe, LiveSnapshot: func() server.LiveSnapshot {
		return server.LiveSnapshot{RawConfig: cfg, EffectiveConfig: cfg, EffectiveVersion: "ev1:test", Generation: 1, ActivatedAt: activated}
	}})
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fixture"))
	}), cache.CompileRouteCacheConfig("", false, nil).WithListen(listen))
	r := httptest.NewRequest(http.MethodGet, "http://demo.example/", nil)
	r.Header.Set("Cache-Control", "no-store")
	h.ServeHTTP(httptest.NewRecorder(), r)
	const full = "mcp:read status:read observability:read cache:inspect"
	var operator, reader atomic.Pointer[string]
	operatorToken, readerToken := f.sign("operator", f.endpoint, "at+jwt", full), f.sign("reader", f.endpoint, "at+jwt", full)
	operator.Store(&operatorToken)
	reader.Store(&readerToken)
	op := f.connect(t, &operator)
	limited := f.connect(t, &reader)
	list, err := limited.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if list.CacheScope != "private" || len(list.Tools) != 1 || list.Tools[0].Name != "search_docs" {
		t.Fatalf("docs-only principal got unexpected tool discovery: %+v", list.Tools)
	}
	resources, err := limited.ListResources(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resources.CacheScope != "private" {
		t.Fatal("role-filtered resource catalog must not be cached publicly")
	}
	for _, resource := range resources.Resources {
		if resource.URI == "jul://status" || resource.URI == "jul://capabilities" {
			t.Fatalf("docs-only principal discovered %s", resource.URI)
		}
	}
	prompts, err := limited.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if prompts.CacheScope != "private" {
		t.Fatal("role-filtered prompt catalog must not be cached publicly")
	}
	for _, prompt := range prompts.Prompts {
		switch prompt.Name {
		case "diagnose_cache_outcome", "diagnose_failing_route", "check_build_compatibility":
			t.Fatalf("docs-only principal discovered %s", prompt.Name)
		}
	}
	hits := callTool(t, limited, "search_docs", map[string]string{"query": "first reverse proxy"})
	if hits.IsError {
		t.Fatalf("docs-only principal could not search: %+v", hits)
	}
	hit, ok := hits.Content[len(hits.Content)-1].(*mcp.ResourceLink)
	if !ok {
		t.Fatalf("missing search link: %+v", hits.Content)
	}
	if _, err := limited.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: hit.URI}); err != nil {
		t.Fatalf("could not attach a search hit: %v", err)
	}
	for _, uri := range []string{"jul://status", "jul://capabilities"} {
		if _, err := op.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err != nil {
			t.Fatalf("operator could not read %s: %v", uri, err)
		}
		if _, err := limited.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Fatalf("reader bypassed tool policy using %s", uri)
		}
	}
	if !callTool(t, limited, "get_status", nil).IsError {
		t.Fatal("token scope overrode native RBAC")
	}
	params := &mcp.GetPromptParams{Name: "diagnose_cache_outcome", Arguments: map[string]string{"host": "demo.example", "path": "/"}}
	if _, err := op.GetPrompt(t.Context(), params); err != nil {
		t.Fatalf("operator diagnosis prompt: %v", err)
	}
	args := map[string]string{"host": "demo.example", "path": "/", "question": "cache"}
	if result := callTool(t, op, "diagnose_request", args); result.IsError {
		body, _ := json.Marshal(result)
		t.Fatalf("operator diagnosis: %s", body)
	} else {
		checkResult(t, result, "cache.bypass_observed")
	}
	cacheOnly := f.sign("operator", f.endpoint, "at+jwt", "mcp:read status:read cache:inspect")
	operator.Store(&cacheOnly)
	if callTool(t, op, "diagnose_request", args).IsError {
		t.Fatal("cache scope alone should allow cache evidence without access-log evidence")
	}
	f.checkStepUp(t, cacheOnly, "tools/call", map[string]any{"name": "diagnose_request",
		"arguments": map[string]string{"host": "demo.example", "path": "/", "request_id": "test"}}, "mcp:read status:read observability:read")
	stripped := f.sign("operator", f.endpoint, "at+jwt", "mcp:read status:read observability:read")
	operator.Store(&stripped)
	f.checkStepUp(t, stripped, "tools/call", map[string]any{"name": "diagnose_request", "arguments": args}, "mcp:read status:read cache:inspect")
	f.checkStepUp(t, stripped, "prompts/get", params, "mcp:read status:read cache:inspect")
	operator.Store(&operatorToken)
	probe.block.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := op.CallTool(ctx, &mcp.CallToolParams{Name: "diagnose_request", Arguments: args})
		done <- err
	}()
	awaitMCP(t, probe.entered, "native cache read")
	if !callTool(t, limited, "get_status", nil).IsError {
		t.Fatal("parallel request inherited the operator's permissions")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("client cancellation returned %v", err)
	}
	awaitMCP(t, probe.cancelled, "cancellation of native cache read")
}

func (f mcpHTTPFixture) checkStepUp(t *testing.T, token, method string, params any, scopes string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.endpoint, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	want := `Bearer error="insufficient_scope", scope="` + scopes + `", resource_metadata="` +
		strings.TrimSuffix(f.endpoint, "/mcp") + metadataPath + `"`
	if got := res.Header.Get("WWW-Authenticate"); res.StatusCode != http.StatusForbidden || got != want {
		t.Fatalf("%s: HTTP %d challenge %q, want 403 %q", method, res.StatusCode, got, want)
	}
}

func TestHTTPSMCPOAuthScopeOnboarding(t *testing.T) {
	f := newMCPHTTPFixture(t, true, admin.Deps{})
	base := f.sign("operator", f.endpoint, "at+jwt", "mcp:read")
	var token atomic.Pointer[string]
	token.Store(&base)
	op := f.connect(t, &token)
	tools, err := op.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "get_status" }) {
		t.Fatal("operator with initial OAuth token cannot discover live status")
	}
	for _, step := range []struct {
		method, scopes string
		params         any
	}{
		{"tools/call", "mcp:read status:read", map[string]string{"name": "get_status"}},
		{"tools/call", "mcp:read status:read", map[string]string{"name": "get_capabilities"}},
		{"resources/read", "mcp:read status:read", &mcp.ReadResourceParams{URI: "jul://status"}},
		{"prompts/get", "mcp:read status:read", &mcp.GetPromptParams{Name: "check_build_compatibility"}},
		{"prompts/get", "mcp:read status:read observability:read", &mcp.GetPromptParams{Name: "diagnose_failing_route"}},
		{"prompts/get", "mcp:read status:read cache:inspect", &mcp.GetPromptParams{Name: "diagnose_cache_outcome"}},
	} {
		f.checkStepUp(t, base, step.method, step.params, step.scopes)
	}
	upgraded := f.sign("operator", f.endpoint, "at+jwt", "mcp:read status:read")
	token.Store(&upgraded)
	if callTool(t, op, "get_status", nil).IsError {
		t.Fatal("upgraded credential could not retry the live status tool")
	}
	if _, err := op.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "jul://status"}); err != nil {
		t.Fatalf("upgraded credential could not attach live status: %v", err)
	}
}

func TestHTTPSMCPResponseOverflowIsNotPartialSuccess(t *testing.T) {
	reply := &boundedHTTPReply{header: make(http.Header)}
	if _, err := reply.Write([]byte("private partial result")); err != nil {
		t.Fatal(err)
	}
	if _, err := reply.Write(make([]byte, httpReplyLimit)); err == nil {
		t.Fatal("response budget not enforced")
	}
	rec := httptest.NewRecorder()
	reply.send(rec)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "private partial result") {
		t.Fatalf("overflow returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
}

type cancellationCache struct {
	admin.Purger
	inspect   func(context.Context, cache.NormalizedSelector) (cache.Inspection, error)
	block     atomic.Bool
	entered   chan struct{}
	cancelled chan struct{}
}

func (c *cancellationCache) InspectScope(ctx context.Context, selector cache.NormalizedSelector) (cache.Inspection, error) {
	if !c.block.Load() {
		return c.inspect(ctx, selector)
	}
	close(c.entered)
	<-ctx.Done()
	close(c.cancelled)
	return cache.Inspection{}, ctx.Err()
}

func awaitMCP(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}
