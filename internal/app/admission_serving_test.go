// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
	"jul/internal/server"
)

func TestAdmissionServingReloadLargeExactRouteTable(t *testing.T) {
	testAdmissionServingReloadLargeRouteTable(t, "exact")
}

func TestAdmissionServingReloadLargeRegexRouteTable(t *testing.T) {
	testAdmissionServingReloadLargeRouteTable(t, "regex")
}

func testAdmissionServingReloadLargeRouteTable(t *testing.T, matchType string) {
	t.Helper()
	if raceTimeScale != 1 {
		t.Skip("race instrumentation can exhaust the production deadline in lifecycle assessment before admission preparation")
	}
	listen := freePort(t)
	cfg := config.ProxyTarget("", listen)
	policy := admissionTestPolicy(2)
	delete(policy.Classes, "ingress")
	policy.Certificates = nil
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{"edge": policy}
	const routeCount = 4096
	locations := make([]config.LocationConfig, routeCount)
	for i := range locations {
		path := fmt.Sprintf("/route/%04d", i)
		if matchType == "regex" {
			path = "^" + path + "$"
		}
		locations[i] = config.LocationConfig{
			Match:           config.MatchConfig{Type: matchType, Path: path},
			AdmissionPolicy: "edge", Return: http.StatusOK,
		}
	}
	cfg.Servers[0].Locations = locations
	path := filepath.Join(t.TempDir(), "jul.toml")
	write := func() {
		t.Helper()
		raw, err := config.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	source := config.NewTOMLSource(path)
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	budget := startup.Effective.Global.ReloadTimeout.Std()
	if budget <= 0 {
		t.Fatal("expected the parser to supply the default reload deadline")
	}
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.AdmissionRuntime = newAdmissionRuntime()
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, source,
		func(_ context.Context, cfg *config.Config) error { return config.Validate(cfg) })
	ctx, cancel := context.WithCancel(t.Context())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("server shutdown: %v", err)
		}
	}()
	startupDeadline := time.Now().Add(4 * budget)
	for live.LiveSnapshot().Generation == 0 && time.Now().Before(startupDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	generation := live.LiveSnapshot().Generation
	if generation == 0 {
		t.Fatal("initial server generation did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	assertStatus := func(index, want int) {
		t.Helper()
		path := fmt.Sprintf("/route/%04d", index)
		resp, err := client.Get("http://" + listen + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s: status=%d, want %d", path, resp.StatusCode, want)
		}
	}
	assertStatus(0, http.StatusOK)
	locations[0].Return = http.StatusNoContent
	write()
	results := make(chan server.ReloadResult, 1)
	start := time.Now()
	reloads <- server.ReloadRequest{Source: server.ReloadSourceSIGHUP, ExpectedGeneration: generation,
		Deadline: start.Add(budget), Result: results}
	select {
	case result := <-results:
		elapsed := time.Since(start)
		t.Logf("%d %s-route reload completed in %s (budget %s, prepare %d ms)", routeCount, matchType, elapsed, budget, result.PhaseDurations["prepare"])
		if result.Outcome != server.ReloadAppliedLive || elapsed > budget {
			t.Fatalf("reload did not apply within the default budget: %+v", result)
		}
	case <-time.After(4 * budget):
		t.Fatal("reload did not return")
	}
	assertStatus(0, http.StatusNoContent)
	assertStatus(routeCount-1, http.StatusOK)
}

func TestAdmissionPendingVerificationFencesOnlyChangedHost(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	cfg := config.ProxyTarget(backend.URL, "127.0.0.1:8080")
	cfg.Servers[0].ServerNames = []string{"a.example"}
	cfg.Servers[0].Locations[0].AdmissionPolicy = "edge"
	other := cfg.Servers[0]
	other.ServerNames = []string{"b.example"}
	other.Locations = append([]config.LocationConfig(nil), other.Locations...)
	cfg.Servers = append(cfg.Servers, other)
	cert := []byte("pending-verification-certificate")
	sum := sha256.Sum256(cert)
	policy := admissionTestPolicy(2)
	policy.Certificates[0].SHA256 = hex.EncodeToString(sum[:])
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{"edge": policy}
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.AdmissionRuntime = newAdmissionRuntime()
	handlers, _, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	handler := handlers[cfg.Servers[0].Listen]
	entered := make(chan struct{}, 2)
	unblock := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(unblock) }) }
	defer release()
	verifier := middleware.ClientCertVerifier(func(_ *tls.ConnectionState, _ bool) (bool, error) {
		entered <- struct{}{}
		<-unblock
		return true, nil
	})
	results := make(chan struct {
		host string
		code int
	}, 2)
	for _, host := range []string{"a.example", "b.example"} {
		go func() {
			request := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
			request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: cert}}}
			request = request.WithContext(middleware.WithClientCertVerifier(request.Context(), verifier))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			results <- struct {
				host string
				code int
			}{host, response.Code}
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach certificate verification")
		}
	}
	cfg.Servers[1].Locations[0].Match.Path = "/changed"
	_, retire, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	defer retire()
	release()
	for range 2 {
		select {
		case result := <-results:
			want := http.StatusNoContent
			if result.host == "b.example" {
				want = http.StatusServiceUnavailable
			}
			if result.code != want {
				t.Fatalf("%s: status=%d, want %d", result.host, result.code, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pending request did not complete")
		}
	}
}

func TestAdmissionServingRejectsSaturatedPublicSlotsBeforeBackend(t *testing.T) {
	entered := make(chan struct{})
	releaseBackend := make(chan struct{})
	var released atomic.Bool
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if backendCalls.Add(1) == 1 {
			close(entered)
			<-releaseBackend
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	defer func() {
		if released.CompareAndSwap(false, true) {
			close(releaseBackend)
		}
	}()

	cfg := config.ProxyTarget(backend.URL, "127.0.0.1:0")
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{
		"edge": {
			MaxCallers: 16,
			Classes: map[string]config.AdmissionClassConfig{
				"public": {
					Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 100},
					MaxActive: 1,
				},
			},
		},
	}
	cfg.Servers[0].Locations[0].AdmissionPolicy = "edge"
	proxy := startQuotaHTTPServer(t, cfg)

	type result struct {
		status int
		err    error
	}
	first := make(chan result, 1)
	go func() {
		response, err := proxy.Client().Get(proxy.URL + "/")
		if err != nil {
			first <- result{err: err}
			return
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			first <- result{err: readErr}
			return
		}
		first <- result{status: response.StatusCode}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not reach the backend")
	}

	second, err := proxy.Client().Get(proxy.URL + "/")
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	_, _ = io.Copy(io.Discard, second.Body)
	_ = second.Body.Close()
	if second.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("second request status = %d, want 503", second.StatusCode)
	}
	if second.ProtoMajor != 1 {
		t.Fatalf("second request protocol = %s, want HTTP/1.x", second.Proto)
	}

	if released.CompareAndSwap(false, true) {
		close(releaseBackend)
	}
	if got := <-first; got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("first request result = %+v, want 204", got)
	}
}

func TestAdmissionServingProtectsVerifiedIngressWhenPublicSlotsAreFull(t *testing.T) {
	entered := make(chan struct{})
	releaseBackend := make(chan struct{})
	var released atomic.Bool
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if backendCalls.Add(1) == 1 {
			close(entered)
			<-releaseBackend
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	defer func() {
		if released.CompareAndSwap(false, true) {
			close(releaseBackend)
		}
	}()

	caFile, certFile, keyFile, roots, clientCert, _ := generateTestPKI(t, t.TempDir())
	serverCert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("load test server certificate: %v", err)
	}
	fingerprint := sha256.Sum256(clientCert.Certificate[0])
	cfg := config.ProxyTarget(backend.URL, "127.0.0.1:0")
	cfg.Servers[0].TLS = &config.TLSConfig{
		Enabled: true,
		Cert:    certFile,
		Key:     keyFile,
		ClientAuth: &config.ClientAuthConfig{
			Mode:   "request",
			CAFile: caFile,
		},
	}
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{
		"edge": {
			MaxCallers: 16,
			Certificates: []config.AdmissionCertificateMatch{
				{SHA256: hex.EncodeToString(fingerprint[:]), Class: "ingress"},
			},
			Classes: map[string]config.AdmissionClassConfig{
				"public": {
					Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 100},
					MaxActive: 1,
				},
				"ingress": {
					Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 100},
					MaxActive: 1,
				},
			},
		},
	}
	cfg.Servers[0].Locations[0].AdmissionPolicy = "edge"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("validate mTLS admission config: %v", err)
	}
	factory, cleanup := minimalFactory(t)
	factory.AdmissionRuntime = newAdmissionRuntime()
	handlers, retire, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		cleanup()
		t.Fatalf("build mTLS admission handler: %v", err)
	}
	handler := handlers[cfg.Servers[0].Listen]
	if handler == nil {
		cleanup()
		t.Fatalf("handler for %q was not built", cfg.Servers[0].Listen)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequestClientCert,
		ClientCAs:    roots,
		MinVersion:   tls.VersionTLS12,
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(func() {
		server.Close()
		if retire != nil {
			retire()
		}
		cleanup()
	})

	publicTransport := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}
	defer publicTransport.CloseIdleConnections()
	publicClient := &http.Client{Transport: publicTransport, Timeout: 5 * time.Second}
	first := make(chan error, 1)
	go func() {
		response, err := publicClient.Get(server.URL + "/")
		if err != nil {
			first <- err
			return
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			first <- readErr
			return
		}
		if response.StatusCode != http.StatusNoContent {
			first <- fmt.Errorf("first public response status = %d, want 204", response.StatusCode)
			return
		}
		if response.ProtoMajor != 2 {
			first <- fmt.Errorf("first public protocol = %s, want HTTP/2", response.Proto)
			return
		}
		first <- nil
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first public request did not reach the backend")
	}

	second, err := publicClient.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("second public request: %v", err)
	}
	_, _ = io.Copy(io.Discard, second.Body)
	_ = second.Body.Close()
	if second.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("second public request status = %d, want 503", second.StatusCode)
	}
	if second.ProtoMajor != 2 {
		t.Fatalf("second public protocol = %s, want HTTP/2", second.Proto)
	}

	protectedTransport := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:      roots,
			Certificates: []tls.Certificate{clientCert},
			MinVersion:   tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}
	defer protectedTransport.CloseIdleConnections()
	protectedClient := &http.Client{Transport: protectedTransport, Timeout: 5 * time.Second}
	protected, err := protectedClient.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("verified ingress request while public slots are full: %v", err)
	}
	_, _ = io.Copy(io.Discard, protected.Body)
	_ = protected.Body.Close()
	if protected.StatusCode != http.StatusNoContent {
		t.Fatalf("verified ingress status = %d, want 204", protected.StatusCode)
	}
	if protected.ProtoMajor != 2 {
		t.Fatalf("verified ingress protocol = %s, want HTTP/2", protected.Proto)
	}
	if released.CompareAndSwap(false, true) {
		close(releaseBackend)
	}
	if err := <-first; err != nil {
		t.Fatalf("first public request: %v", err)
	}
	if got := backendCalls.Load(); got != 2 {
		t.Fatalf("backend calls = %d, want 2 (one public and one protected)", got)
	}
}
