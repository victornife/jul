// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestAdmissionLiveSamePathCARotationFencesPendingListener(t *testing.T) {
	firstCA, firstCert, firstKey, firstRoots, firstClient, _ := generateTestPKI(t, t.TempDir())
	secondCA, secondCert, secondKey, secondRoots, secondClient, _ := generateTestPKI(t, t.TempDir())
	replacementCA, err := os.ReadFile(secondCA)
	if err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()

	// Keep distinct configuration keys and let the kernel choose both ports
	// during the real bind, with no release-and-rebind window.
	const firstListen, secondListen = "127.0.0.1:0", "localhost:0"
	cfg := config.ProxyTarget(origin.URL, firstListen)
	cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: firstCert, Key: firstKey,
		ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: firstCA}}
	cfg.Servers[0].Locations[0].AdmissionPolicy = "edge"
	second := cfg.Servers[0]
	second.Listen = secondListen
	second.TLS = &config.TLSConfig{Enabled: true, Cert: secondCert, Key: secondKey,
		ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: secondCA}}
	second.Locations = append([]config.LocationConfig(nil), second.Locations...)
	cfg.Servers = append(cfg.Servers, second)
	policy := admissionTestPolicy(2)
	firstHash, secondHash := sha256.Sum256(firstClient.Certificate[0]), sha256.Sum256(secondClient.Certificate[0])
	policy.Certificates = []config.AdmissionCertificateMatch{
		{SHA256: hex.EncodeToString(firstHash[:]), Class: "ingress"},
		{SHA256: hex.EncodeToString(secondHash[:]), Class: "ingress"},
	}
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{"edge": policy}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	factory, cleanup := minimalFactory(t)
	factory.AdmissionRuntime = newAdmissionRuntime()
	entered := make(chan string, 2)
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	handlerFactory := func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		handlers, generation, commit, abort, err := factory.Prepare(ctx, cfg)
		if err != nil {
			return handlers, generation, commit, abort, err
		}
		for addr, handler := range handlers {
			handlers[addr] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hold" {
					verifier := middleware.ClientCertVerifierFrom(r.Context())
					if verifier == nil {
						http.Error(w, "missing listener verifier", http.StatusInternalServerError)
						return
					}
					first := true
					wrapped := middleware.ClientCertVerifier(func(cs *tls.ConnectionState, required bool) (bool, error) {
						ok, err := verifier(cs, required)
						if first {
							first = false
							if !ok || err != nil {
								return ok, fmt.Errorf("old verifier failed: verified=%v, error=%v", ok, err)
							}
							entered <- addr
							<-unblock
						}
						return ok, err
					})
					r = r.WithContext(middleware.WithClientCertVerifier(r.Context(), wrapped))
				}
				handler.ServeHTTP(w, r)
			})
		}
		return handlers, generation, commit, abort, nil
	}
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, handlerFactory, config.NewTOMLSource(path),
		func(_ context.Context, c *config.Config) error { return config.Validate(c) })
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- live.Run(ctx, reloads, startup.Redaction)
	}()
	t.Cleanup(func() {
		release()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
		cleanup()
	})
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("server exited before both listeners were ready: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("initial listeners did not start")
	}
	listeners := live.LiveSnapshot().Listeners
	firstAddr, secondAddr := listeners[firstListen].BoundAddr, listeners[secondListen].BoundAddr
	if firstAddr == "" || secondAddr == "" || firstAddr == secondAddr {
		t.Fatalf("expected two distinct bound endpoints, got %q and %q", firstAddr, secondAddr)
	}
	firstTransport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: firstRoots, Certificates: []tls.Certificate{firstClient}, MinVersion: tls.VersionTLS12,
	}}
	secondTransport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: secondRoots, Certificates: []tls.Certificate{secondClient},
		ServerName: "app.example.test", MinVersion: tls.VersionTLS12,
	}}
	defer firstTransport.CloseIdleConnections()
	defer secondTransport.CloseIdleConnections()
	type response struct {
		addr       string
		status     int
		retryAfter string
		err        error
	}
	results := make(chan response, 2)
	for _, target := range []struct {
		addr      string
		transport *http.Transport
	}{{firstAddr, firstTransport}, {secondAddr, secondTransport}} {
		go func() {
			client := &http.Client{Timeout: 10 * time.Second, Transport: target.transport}
			resp, err := client.Get("https://" + target.addr + "/hold")
			if err != nil {
				results <- response{addr: target.addr, err: err}
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			results <- response{addr: target.addr, status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
		}()
	}
	seen := map[string]bool{}
	for range 2 {
		select {
		case addr := <-entered:
			seen[addr] = true
		case result := <-results:
			t.Fatalf("%s finished before verification hold: status=%d error=%v", result.addr, result.status, result.err)
		case <-time.After(5 * time.Second):
			t.Fatal("requests did not enter listener verification")
		}
	}
	if !seen[firstListen] || !seen[secondListen] {
		t.Fatalf("verification holds = %v", seen)
	}
	if err := os.WriteFile(firstCA, replacementCA, 0o600); err != nil {
		t.Fatal(err)
	}
	next, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	generation := live.LiveSnapshot().Generation
	reloadResult := make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{ID: "admission-ca-rotation", Source: server.ReloadSourceAdmin,
		Candidate: next, ExpectedGeneration: generation, Result: reloadResult}
	deadline := time.Now().Add(5 * time.Second)
	for live.LiveSnapshot().Generation == generation && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if live.LiveSnapshot().Generation == generation {
		select {
		case result := <-reloadResult:
			t.Fatalf("reload did not publish: %+v", result)
		default:
			t.Fatal("reload did not publish")
		}
	}

	// A new connection proves that the listener actually loaded the replacement CA.
	probeTransport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: firstRoots, Certificates: []tls.Certificate{secondClient}, MinVersion: tls.VersionTLS12,
	}, DisableKeepAlives: true}
	defer probeTransport.CloseIdleConnections()
	probe, err := (&http.Client{Timeout: 5 * time.Second, Transport: probeTransport}).Get("https://" + firstAddr + "/probe")
	if err != nil {
		t.Fatalf("replacement CA connection: %v", err)
	}
	_ = probe.Body.Close()
	if probe.StatusCode != http.StatusNoContent {
		t.Fatalf("replacement CA response = %d, want 204", probe.StatusCode)
	}
	oldTransport := firstTransport.Clone()
	oldTransport.DisableKeepAlives = true
	defer oldTransport.CloseIdleConnections()
	oldProbe, err := (&http.Client{Timeout: 5 * time.Second, Transport: oldTransport}).Get("https://" + firstAddr + "/probe")
	if err == nil {
		_ = oldProbe.Body.Close()
		t.Fatalf("old client certificate accepted after rotation: status=%d", oldProbe.StatusCode)
	}
	release()
	for range 2 {
		select {
		case result := <-results:
			want := http.StatusNoContent
			if result.addr == firstAddr {
				want = http.StatusServiceUnavailable
			}
			if result.err != nil || result.status != want {
				t.Fatalf("pending request at %s: status=%d err=%v, want %d", result.addr, result.status, result.err, want)
			}
			if result.addr == firstAddr && result.retryAfter != "1" {
				t.Fatalf("fenced request Retry-After = %q, want 1", result.retryAfter)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pending request did not complete")
		}
	}
}
