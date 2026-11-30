// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// These characterization tests pin the per-reload handler-tree build logic
// extracted from serve() into HandlerFactory (ADR-0007, CQ-2 / #54). They run
// without a full process boot or network bind (commit=false / dry-run path).
package app

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"jul/internal/auth"
	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/plugins"
	"jul/internal/redact"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/upstream"
)

// minimalFactory builds a HandlerFactory backed by a minimal runtime and a
// real (but no-op) process-lifetime dependency set for use in table tests.
func minimalFactory(t *testing.T) (*HandlerFactory, func()) {
	t.Helper()
	log := observability.NewLogger(io.Discard, "info", "text")
	metrics := observability.NewMetrics()
	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")

	rt, err := RuntimeBuilder{Config: cfg, Logger: log, Metrics: metrics}.Build()
	if err != nil {
		t.Fatalf("RuntimeBuilder.Build: %v", err)
	}

	poolReg := upstream.NewRegistry(upstream.RegistryOptions{
		Logger:      log,
		DialContext: (&net.Dialer{}).DialContext,
	})
	genRes := NewGenerationResources(poolReg)

	pm, err := plugins.NewManager(plugins.Options{Logger: log, Inspection: rt.Inspection})
	if err != nil {
		rt.Close()
		poolReg.CloseAll()
		t.Fatalf("plugins.NewManager: %v", err)
	}

	rlStore := middleware.NewRateLimiterStore(context.Background(), 0, 0)
	logTail := observability.NewLogTail(0)

	f := &HandlerFactory{
		Log:           log,
		Metrics:       metrics,
		AccessLogTail: logTail,
		RLStore:       rlStore,
		EgressDial:    (&net.Dialer{}).DialContext,
		PoolReg:       poolReg,
		PluginMgr:     pm,
		GenRes:        genRes,
		RT:            rt,
	}

	cleanup := func() {
		_ = pm.Close()
		genRes.CloseLive()
		poolReg.CloseAll()
		rt.Close()
	}
	return f, cleanup
}

func TestDownloadPacingRejectsPluginRoutesBeforeServing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		enabled     bool
		server      bool
		grpc        bool
		wantFailure bool
	}{
		{name: "server plugin", enabled: true, server: true, wantFailure: true},
		{name: "location plugin", enabled: true, wantFailure: true},
		{name: "disabled", server: true},
		{name: "grpc excluded", enabled: true, grpc: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: tc.enabled, RateBytesPerSecond: 1, BurstBytes: 65536}
			cfg.Servers[0].Locations[0].GRPC = tc.grpc
			if tc.server {
				cfg.Servers[0].Plugins = []string{"example"}
			} else {
				cfg.Servers[0].Locations[0].Plugins = []string{"example"}
			}
			preflightErr := validateDownloadPacingRoutes(cfg)
			rtr, err := router.New(cfg, map[string]router.Builder{
				router.ActionProxy: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
					return http.NotFoundHandler(), nil
				},
			}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = downloadPacingHandler(rtr, ":0", cfg, nil, nil, nil)
			if tc.wantFailure {
				if preflightErr == nil || !strings.Contains(preflightErr.Error(), "plugins are not supported") {
					t.Fatalf("preflight got %v, want explicit unsupported plugin error", preflightErr)
				}
				if err == nil || !strings.Contains(err.Error(), "plugins are not supported") {
					t.Fatalf("got %v, want explicit unsupported plugin error", err)
				}
			} else if preflightErr != nil || err != nil {
				t.Fatalf("preflight %v; preparation %v", preflightErr, err)
			}
		})
	}
}

func TestDownloadPacingFactoryLeavesPostRequestsUnshaped(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "action" {
				t.Errorf("backend request body %q: %v", body, err)
			}
		}
		_, _ = io.WriteString(w, "response")
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	publication, err := manager.PreparePublication(context.Background(), &downloadbudget.Policy{Rate: 1, Burst: 65536})
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	handlers, _, err := f.Build(context.Background(), config.ProxyTarget(backend.URL, ":0"), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%t", h2), func(t *testing.T) {
			frontend := httptest.NewUnstartedServer(handlers[":0"])
			frontend.EnableHTTP2 = h2
			if h2 {
				frontend.StartTLS()
			} else {
				frontend.Start()
			}
			defer frontend.Close()
			before := manager.Current().Snapshot().AvailableBytes
			response, err := frontend.Client().Post(frontend.URL, "text/plain", strings.NewReader("action"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK || string(body) != "response" {
				t.Fatalf("POST response: status %d, body %q, error %v", response.StatusCode, body, err)
			}
			if h2 && response.ProtoMajor != 2 {
				t.Fatalf("expected HTTP/2, got %s", response.Proto)
			}
			if after := manager.Current().Snapshot().AvailableBytes; after < before {
				t.Fatalf("POST response was charged: before %d, after %d", before, after)
			}
		})
	}
}

func TestDownloadPacingFactoryHTTP1WebSocket(t *testing.T) {
	const refusal = "websocket refused"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refuse" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, refusal)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		if err := rw.Flush(); err != nil {
			t.Error(err)
			return
		}
		data := make([]byte, 5)
		if _, err := io.ReadFull(rw, data); err != nil || string(data) != "hello" {
			t.Errorf("tunnel input %q: %v", data, err)
			return
		}
		_, _ = conn.Write([]byte("world"))
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	publication, err := manager.PreparePublication(context.Background(), &downloadbudget.Policy{Rate: 1, Burst: 65536})
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(handlers[":0"])
	defer frontend.Close()

	request, err := http.NewRequest(http.MethodGet, frontend.URL+"/refuse", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	response, err := frontend.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusBadRequest || string(body) != refusal {
		t.Fatalf("refused handshake: status %d, body %q, error %v", response.StatusCode, body, err)
	}
	before := manager.Current().Snapshot().AvailableBytes
	if before > 65536-int64(len(refusal))+1 {
		t.Fatalf("refused handshake body was not charged: %d bytes available", before)
	}

	conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade response: %v, %v", resp, err)
	}
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 5)
	if _, err := io.ReadFull(reader, data); err != nil || string(data) != "world" {
		t.Fatalf("tunnel output %q: %v", data, err)
	}
	if after := manager.Current().Snapshot().AvailableBytes; after < before {
		t.Fatalf("tunnel frames were charged: before %d, after %d", before, after)
	}
}

func TestDownloadPacingFenceTracksServingRequests(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	body := strings.Repeat("x", 1024)
	var releaseOnce sync.Once
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-release
		_, _ = io.WriteString(w, body)
	}))
	defer backend.Close()
	defer releaseOnce.Do(func() { close(release) })
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	staticRoot := t.TempDir()
	staticBody := strings.Repeat("s", 2048)
	if err := os.WriteFile(filepath.Join(staticRoot, "file"), []byte(staticBody), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/file"}, Root: staticRoot,
	})
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(handlers[":0"])
	defer frontend.Close()
	defer releaseOnce.Do(func() { close(release) })
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	result := make(chan error, 1)
	go func() {
		response, err := client.Get(frontend.URL)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("proxy request did not reach backend")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	policy := downloadbudget.Policy{Rate: 1, Burst: 65536}
	if publication, err := manager.PreparePublication(ctx, &policy); !errors.Is(err, context.DeadlineExceeded) {
		if publication != nil {
			publication.Release()
		}
		t.Fatalf("enable while response active: %v", err)
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	publication, err := manager.PreparePublication(context.Background(), &policy)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Get(frontend.URL)
	if err != nil {
		publication.Release()
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		publication.Release()
		t.Fatalf("request during transition: %d", response.StatusCode)
	}
	publication.Commit()
	publication.Release()
	response, err = client.Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("paced response: status %d, bytes %d, error %v", response.StatusCode, len(got), err)
	}
	if available := manager.Current().Snapshot().AvailableBytes; available > 65536-int64(len(body))+2 {
		t.Fatalf("response was not charged to the shared budget: %d bytes available", available)
	}
	h2 := httptest.NewUnstartedServer(handlers[":0"])
	h2.EnableHTTP2 = true
	h2.StartTLS()
	defer h2.Close()
	h2Client := h2.Client()
	h2Client.Timeout = 5 * time.Second
	h2Client.Transport.(*http.Transport).DisableCompression = true
	response, err = h2Client.Get(h2.URL + "/file")
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusOK || string(got) != staticBody {
		t.Fatalf("paced static response: %s %d, bytes %d, error %v", response.Proto, response.StatusCode, len(got), err)
	}
	if available := manager.Current().Snapshot().AvailableBytes; available > 65536-int64(len(body)+len(staticBody))+3 {
		t.Fatalf("static response did not share the proxy budget: %d bytes available", available)
	}
	before := manager.Current().Snapshot().AvailableBytes
	req, err := http.NewRequest(http.MethodGet, frontend.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	response, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("compressed response: status %d, encoding %q, error %v", response.StatusCode, response.Header.Get("Content-Encoding"), err)
	}
	decoder, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(decoder)
	_ = decoder.Close()
	if err != nil || string(decoded) != body {
		t.Fatalf("decoded body: %d bytes, error %v", len(decoded), err)
	}
	charged := before - manager.Current().Snapshot().AvailableBytes
	if charged < int64(len(compressed))-2 || charged > int64(len(compressed)) {
		t.Fatalf("charged %d bytes for %d encoded bytes", charged, len(compressed))
	}
	if err := manager.Configure(nil); err != nil {
		t.Fatal(err)
	}
	response, err = client.Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("request after transition: %d", response.StatusCode)
	}
}

func TestDownloadPacingFenceRefusalsAreObservable(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	policy, err := clientaddr.NewPolicy(nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	handler := middleware.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("transition refusal reached the handler")
	}), factory.globalChain(policy, nil, []middleware.AccessSink{sink})...)
	request := func(wantRetry, wantBody string) {
		t.Helper()
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", nil))
		if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != wantRetry ||
			rr.Header().Get(middleware.HeaderRequestID) == "" || strings.TrimSpace(rr.Body.String()) != wantBody {
			t.Fatalf("refusal = %d, Retry-After = %q, body = %q", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
		}
	}
	request("1", "download pacing transition unavailable")
	guard.Release()
	manager.Close()
	request("", "download pacing unavailable")
	if len(sink.records) != 2 || sink.records[0].Status != http.StatusServiceUnavailable ||
		sink.records[1].Status != http.StatusServiceUnavailable ||
		sink.records[0].RequestID == "" || sink.records[1].RequestID == "" {
		t.Fatalf("access records = %+v", sink.records)
	}
	if snapshot := factory.Metrics.Snapshot(); snapshot.RequestsTotal != 2 || snapshot.StatusClasses["5xx"] != 2 {
		t.Fatalf("request metrics = %+v", snapshot)
	}
	families, err := factory.Metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "jul_download_pacing_selections_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			outcomes[metric.GetLabel()[0].GetValue()] = metric.GetCounter().GetValue()
		}
	}
	if outcomes["rejected_transition"] != 1 || outcomes["rejected_budget"] != 1 {
		t.Fatalf("pacing refusal outcomes = %v", outcomes)
	}
}

func TestDownloadPacingFenceRefusalChecksClientCertificate(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	policy, err := clientaddr.NewPolicy(nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	handler := middleware.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("transition refusal reached the handler")
	}), factory.globalChain(policy, nil, []middleware.AccessSink{sink})...)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	checked := false
	req = req.WithContext(middleware.WithClientCertVerifier(req.Context(), func(_ *tls.ConnectionState, required bool) (bool, error) {
		if required {
			t.Fatal("transition applied a location-specific certificate requirement")
		}
		checked = true
		return false, errors.New("certificate revoked")
	}))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !checked || rr.Code != http.StatusForbidden || rr.Header().Get("Retry-After") != "" {
		t.Fatalf("checked = %v, status = %d, Retry-After = %q", checked, rr.Code, rr.Header().Get("Retry-After"))
	}
	if len(sink.records) != 1 || sink.records[0].Status != http.StatusForbidden {
		t.Fatalf("access records = %+v", sink.records)
	}
	if snapshot := factory.Metrics.Snapshot(); snapshot.RequestsTotal != 1 || snapshot.StatusClasses["4xx"] != 1 {
		t.Fatalf("request metrics = %+v", snapshot)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(middleware.WithClientCertVerifier(req.Context(), func(_ *tls.ConnectionState, _ bool) (bool, error) {
		return false, nil
	}))
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("optional client certificate: status = %d, Retry-After = %q", rr.Code, rr.Header().Get("Retry-After"))
	}
}

func TestDownloadPacingLiveConfigurationTransitions(t *testing.T) {
	unpacedEntered, pacedEntered := make(chan struct{}), make(chan struct{})
	unpacedRelease, pacedRelease := make(chan struct{}), make(chan struct{})
	releaseUnpaced := sync.OnceFunc(func() { close(unpacedRelease) })
	releasePaced := sync.OnceFunc(func() { close(pacedRelease) })
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/unpaced":
			close(unpacedEntered)
			<-unpacedRelease
		case "/paced":
			close(pacedEntered)
			<-pacedRelease
		}
		_, _ = io.WriteString(w, strings.Repeat("x", 1024))
	}))
	defer backend.Close()
	defer releaseUnpaced()
	defer releasePaced()

	addr := freePort(t)
	cfg := config.ProxyTarget(backend.URL, addr)
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, config.NewTOMLSource(""),
		func(_ context.Context, c *config.Config) error { return config.Validate(c) })
	live.DownloadBudget = manager
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	defer func() {
		releaseUnpaced()
		releasePaced()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	request := func(path string) error {
		response, err := client.Get("http://" + addr + path)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(body) != strings.Repeat("x", 1024) {
			return fmt.Errorf("status %d, body %d bytes, error %v", response.StatusCode, len(body), err)
		}
		return nil
	}
	waitEntered := func(entered <-chan struct{}) {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach backend")
		}
	}
	reload := func(c *config.Config) <-chan server.ReloadResult {
		t.Helper()
		candidate, err := config.NewCandidate(c)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, Result: result}
		return result
	}
	waitReload := func(result <-chan server.ReloadResult) {
		t.Helper()
		select {
		case r := <-result:
			if r.Outcome != server.ReloadAppliedLive || !r.Published {
				t.Fatalf("reload: %+v", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reload did not complete")
		}
	}
	unpacedDone := make(chan error, 1)
	go func() { unpacedDone <- request("/unpaced") }()
	waitEntered(unpacedEntered)
	enabled, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	enabled.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
	enabling := reload(enabled)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, lease, selectErr := manager.Select()
		if errors.Is(selectErr, downloadbudget.ErrTransition) {
			break
		}
		if selectErr != nil {
			t.Fatal(selectErr)
		}
		if lease != nil {
			lease.Done()
		}
		if time.Now().After(deadline) {
			t.Fatal("enable did not fence selections")
		}
		time.Sleep(time.Millisecond)
	}
	response, err := client.Get("http://" + addr + "/probe")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("request during enable returned %d", response.StatusCode)
	}
	releaseUnpaced()
	if err := <-unpacedDone; err != nil {
		t.Fatal(err)
	}
	waitReload(enabling)
	budget := manager.Current()
	if budget == nil {
		t.Fatal("enable did not publish the budget")
	}
	pacedDone := make(chan error, 1)
	go func() { pacedDone <- request("/paced") }()
	waitEntered(pacedEntered)
	updated, err := enabled.Clone()
	if err != nil {
		t.Fatal(err)
	}
	updated.DownloadPacing.RateBytesPerSecond = 2
	waitReload(reload(updated))
	if manager.Current() != budget || budget.Snapshot().Policy.Rate != 2 {
		t.Fatal("rate change did not update the existing budget")
	}
	waitReload(reload(enabled))
	waitReload(reload(cfg))
	if manager.Current() != nil {
		t.Fatal("disable did not stop new paced selections")
	}
	before := budget.Snapshot().AvailableBytes
	releasePaced()
	if err := <-pacedDone; err != nil {
		t.Fatal(err)
	}
	if after := budget.Snapshot().AvailableBytes; after > before-1024+10 {
		t.Fatalf("active response lost its budget after disable: before %d, after %d", before, after)
	}
	before = budget.Snapshot().AvailableBytes
	waitReload(reload(enabled))
	if manager.Current() != budget || budget.Snapshot().AvailableBytes > before+10 {
		t.Fatal("re-enable replaced or refilled the existing budget")
	}
}

func TestDownloadPacingEnabledAtStartup(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 1024))
	}))
	defer backend.Close()
	addr := freePort(t)
	cfg := config.ProxyTarget(backend.URL, addr)
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, config.NewTOMLSource(""),
		func(_ context.Context, c *config.Config) error { return config.Validate(c) })
	live.DownloadBudget = manager
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, nil, startup.Redaction) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	response, err := client.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(body) != strings.Repeat("x", 1024) {
		t.Fatalf("startup response: status %d, bytes %d, error %v", response.StatusCode, len(body), err)
	}
	budget := manager.Current()
	if budget == nil || budget.Snapshot().AvailableBytes > 65536-1024+2 {
		t.Fatal("startup response did not use the configured shared budget")
	}
}

type pacingLateHandler struct {
	next    http.Handler
	started chan<- string
	release map[string]chan struct{}
}

func (h *pacingLateHandler) Unwrap() http.Handler { return h.next }

func (h *pacingLateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if release, ok := h.release[r.Header.Get("X-Test-Late")]; ok {
		h.started <- r.Header.Get("X-Test-Late")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	h.next.ServeHTTP(w, r)
}

func TestDownloadPacingTuningKeepsRealServerAdmitting(t *testing.T) {
	var retiredBackendCalls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Late") == "retired" {
			retiredBackendCalls.Add(1)
		}
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, "control")
			return
		}
		_, _ = io.WriteString(w, strings.Repeat("x", 1024))
	}))
	defer backend.Close()
	tlsBackend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secure")
	}))
	defer tlsBackend.Close()
	signingKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var jwksUnavailable atomic.Bool
	var jwksFetches atomic.Int64
	jwks := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		jwksFetches.Add(1)
		if jwksUnavailable.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "crv": "P-256", "kid": "test-key", "alg": "ES256",
			"x": base64.RawURLEncoding.EncodeToString(signingKey.X.FillBytes(make([]byte, 32))),
			"y": base64.RawURLEncoding.EncodeToString(signingKey.Y.FillBytes(make([]byte, 32))),
		}}})
	}))
	defer jwks.Close()
	originalAuthenticator := newAuthenticator
	newAuthenticator = func(ctx context.Context, cfg config.AuthConfig, opts auth.Options) (*auth.Authenticator, error) {
		opts.HTTPClient = jwks.Client()
		return originalAuthenticator(ctx, cfg, opts)
	}
	defer func() { newAuthenticator = originalAuthenticator }()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"sub": "test", "exp": time.Now().Add(time.Hour).Unix()})
	token.Header["kid"] = "test-key"
	signedToken, err := token.SignedString(signingKey)
	if err != nil {
		t.Fatal(err)
	}
	addr := freePort(t)
	cfg := config.ProxyTarget(backend.URL, addr)
	root := filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(filepath.Join(root, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "files", "test"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "prefix", Path: "/files/"}, Root: root,
	})
	caPath := filepath.Join(t.TempDir(), "backend-ca.pem")
	trustedCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsBackend.Certificate().Raw})
	if err := os.WriteFile(caPath, trustedCA, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "prefix", Path: "/tls/"}, ProxyPass: tlsBackend.URL,
		BackendTLS: &config.BackendTLSConfig{CAMode: "file_only", CAFile: caPath},
	})
	duplicate := config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/duplicate/"}, ProxyPass: backend.URL}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, duplicate, duplicate,
		config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/withdrawn/"}, ProxyPass: backend.URL, Withdrawn: true},
		config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/withdrawn-files/"}, Root: root, Withdrawn: true},
		config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/protected"}, Return: http.StatusNoContent,
			Auth: &config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: jwks.URL, Algorithms: []string{"ES256"}}}},
	)
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	write := func(c *config.Config) [32]byte {
		t.Helper()
		raw, err := config.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(raw)
	}
	write(cfg)
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	factory.Inspection = factory.RT.Inspection
	lateStarted := make(chan string, 3)
	lateRelease := map[string]chan struct{}{
		"survives":  make(chan struct{}),
		"retired":   make(chan struct{}),
		"duplicate": make(chan struct{}),
	}
	var releaseSurvives, releaseRetired, releaseDuplicate sync.Once
	unblockLate := func(name string) {
		switch name {
		case "survives":
			releaseSurvives.Do(func() { close(lateRelease[name]) })
		case "retired":
			releaseRetired.Do(func() { close(lateRelease[name]) })
		case "duplicate":
			releaseDuplicate.Do(func() { close(lateRelease[name]) })
		}
	}
	prepare := func(ctx context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		handlers, gen, commit, abort, err := factory.Prepare(ctx, c)
		if err != nil {
			return nil, 0, nil, nil, err
		}
		for addr, handler := range handlers {
			handlers[addr] = &pacingLateHandler{next: handler, started: lateStarted, release: lateRelease}
		}
		return handlers, gen, commit, abort, nil
	}
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, prepare, config.NewTOMLSource(path),
		func(_ context.Context, c *config.Config) error { return config.Validate(c) })
	factory.servingSnapshot = live.LiveSnapshot
	live.DownloadBudget = manager
	live.Inspection = factory.RT.Inspection
	live.InspectionRequirement = factory.InspectionRequirement
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
	}()
	defer unblockLate("survives")
	defer unblockLate("retired")
	defer unblockLate("duplicate")
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	defer client.CloseIdleConnections()
	budget := manager.Current()
	if budget == nil {
		t.Fatal("startup budget unavailable")
	}
	authorized := live.LiveSnapshot()
	inspectionBefore := factory.RT.Inspection.Snapshot()
	unrelatedLimits := inspectionBefore.Limits
	unrelatedLimits.MaxBytes++
	if err := factory.RT.Inspection.PublishLimitsIfVersion(inspectionBefore.LimitsVersion, unrelatedLimits); err != nil {
		t.Fatal(err)
	}
	inspectionBefore = factory.RT.Inspection.Snapshot()
	checkServingProjection := func() {
		t.Helper()
		snapshot := live.LiveSnapshot()
		projected := factory.WAFEffective()
		if projected.Generation != snapshot.Generation || projected.ServingBaseVersion != server.CanonicalVersion(snapshot.RawConfig) {
			t.Fatalf("WAF projection does not match serving snapshot: generation=%d version=%s, want generation=%d version=%s",
				projected.Generation, projected.ServingBaseVersion, snapshot.Generation, server.CanonicalVersion(snapshot.RawConfig))
		}
	}
	checkServingProjection()
	checkProtected := func() {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, "http://"+addr+"/protected", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+signedToken)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("cached JWT request: status %d", response.StatusCode)
		}
	}
	checkProtected()
	jwksUnavailable.Store(true)

	for _, tc := range []struct {
		accept bool
		mixed  bool
	}{{accept: true}, {accept: false}, {accept: false, mixed: true}} {
		candidateConfig, err := cfg.Clone()
		if err != nil {
			t.Fatal(err)
		}
		candidateConfig.DownloadPacing.RateBytesPerSecond += 1
		candidateConfig.DownloadPacing.BurstBytes += 65536
		if tc.mixed {
			candidateConfig.Global.LogLevel = "debug"
		}
		candidate, err := config.NewCandidate(candidateConfig)
		if err != nil {
			t.Fatal(err)
		}
		digest := write(candidateConfig)
		entered, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		var checks atomic.Int32
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{
			Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: digest,
			ExpectedGeneration: live.LiveSnapshot().Generation, AuthGeneration: "authorized",
			ValidateAuthGeneration: func(string) bool {
				if checks.Add(1) == 4 {
					close(entered)
					<-release
					return tc.accept
				}
				return true
			},
			Result: result,
		}
		select {
		case <-entered:
		case got := <-result:
			t.Fatalf("reload completed before the publication barrier: %+v", got)
		case <-time.After(5 * time.Second):
			t.Fatal("reload did not reach the publication barrier")
		}
		before := budget.Snapshot().AvailableBytes
		for _, requestCase := range []struct {
			method string
			path   string
			body   string
			status int
		}{
			{http.MethodGet, "/", strings.Repeat("x", 1024), http.StatusOK},
			{http.MethodGet, "/files/test", "original", http.StatusOK},
			{http.MethodGet, "/tls/test", "secure", http.StatusOK},
			{http.MethodGet, "/withdrawn/", "", http.StatusForbidden},
			{http.MethodGet, "/withdrawn-files/", "", http.StatusForbidden},
			{http.MethodPost, "/", "control", http.StatusOK},
		} {
			request, err := http.NewRequest(requestCase.method, "http://"+addr+requestCase.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if tc.mixed {
				if readErr != nil || response.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("%s %s during mixed publication: status %d, error %v", requestCase.method, requestCase.path, response.StatusCode, readErr)
				}
			} else if readErr != nil || response.StatusCode != requestCase.status || (requestCase.status == http.StatusOK && string(body) != requestCase.body) {
				t.Fatalf("%s %s during paused tuning: status %d, body %q, error %v", requestCase.method, requestCase.path, response.StatusCode, body, readErr)
			}
		}
		if !tc.mixed {
			checkProtected()
		}
		if after := budget.Snapshot().AvailableBytes; !tc.mixed && after > before-1024+1 {
			t.Fatalf("eligible request bypassed the budget: before %d, after %d", before, after)
		}
		unblock()
		select {
		case got := <-result:
			if tc.accept {
				if !got.Published || got.Outcome != server.ReloadAppliedLive {
					t.Fatalf("accepted tuning: %+v", got)
				}
				cfg = candidateConfig
			} else if got.Published || got.Outcome != server.ReloadNotApplied || got.FailedPhase != "auth_cas" {
				t.Fatalf("rejected tuning: %+v", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reload did not complete")
		}
		if manager.Current() != budget || budget.Snapshot().Policy.Rate != cfg.DownloadPacing.RateBytesPerSecond {
			t.Fatal("tuning changed budget identity or published a rejected policy")
		}
		checkServingProjection()
		if !tc.mixed {
			checkProtected()
		}
	}
	if jwksFetches.Load() != 1 {
		t.Fatalf("tuning replaced the live JWT cache: %d JWKS fetches", jwksFetches.Load())
	}
	if after := factory.RT.Inspection.Snapshot(); after.Limits != inspectionBefore.Limits || after.LimitsVersion != inspectionBefore.LimitsVersion {
		t.Fatal("tuning changed the live inspection limits")
	}
	if _, _, ok := factory.InspectionRequirement(authorized.Generation); !ok {
		t.Fatal("tuning lost the live inspection requirement")
	}
	current := live.LiveSnapshot()
	if current.Generation != authorized.Generation || current.EffectiveVersion == authorized.EffectiveVersion {
		t.Fatal("tuning did not retain the handlers while advancing the serving version")
	}
	stale, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	stale.DownloadPacing.RateBytesPerSecond += 10
	staleCandidate, err := config.NewCandidate(stale)
	if err != nil {
		t.Fatal(err)
	}
	staleResult := make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{
		Source: server.ReloadSourceAdmin, Candidate: staleCandidate, RawDigest: write(stale),
		ExpectedGeneration: authorized.Generation, ExpectedServingVersion: authorized.EffectiveVersion, Result: staleResult,
	}
	select {
	case got := <-staleResult:
		if got.Published || got.Outcome != server.ReloadNotApplied || got.FailedPhase != "runtime_cas" ||
			manager.Current() != budget || budget.Snapshot().Policy.Rate != cfg.DownloadPacing.RateBytesPerSecond {
			t.Fatalf("stale pre-tuning authorization: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale pre-tuning authorization did not complete")
	}
	write(cfg)
	jwksUnavailable.Store(false)

	applyChangedInput := func(name string, change func()) {
		t.Helper()
		change()
		next, err := cfg.Clone()
		if err != nil {
			t.Fatal(err)
		}
		next.DownloadPacing.RateBytesPerSecond++
		candidate, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()
		var checks atomic.Int32
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{
			Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(next),
			ExpectedGeneration: live.LiveSnapshot().Generation, AuthGeneration: "authorized",
			ValidateAuthGeneration: func(string) bool {
				if checks.Add(1) == 4 {
					close(entered)
					<-release
				}
				return true
			},
			Result: result,
		}
		select {
		case <-entered:
		case got := <-result:
			t.Fatalf("changed %s completed before the barrier: %+v", name, got)
		case <-time.After(5 * time.Second):
			t.Fatalf("changed %s did not reach the publication barrier", name)
		}
		response, err := client.Get("http://" + addr + "/files/test")
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("changed %s was not fenced: status %d, error %v", name, response.StatusCode, readErr)
		}
		unblock()
		select {
		case got := <-result:
			if !got.Published || got.Outcome != server.ReloadAppliedLive {
				t.Fatalf("changed %s publication: %+v", name, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("changed %s publication did not complete", name)
		}
		cfg = next
	}
	if runtime.GOOS != "windows" {
		applyChangedInput("static root", func() {
			if err := os.Rename(root, root+"-old"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "files"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "files", "test"), []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
		})
		response, err := client.Get("http://" + addr + "/files/test")
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusOK || string(body) != "replacement" {
			t.Fatalf("published static root: status %d, body %q, error %v", response.StatusCode, body, readErr)
		}
	}
	otherCAPath, _, _, _, _, _ := generateTestPKI(t, t.TempDir())
	otherCA, err := os.ReadFile(otherCAPath)
	if err != nil {
		t.Fatal(err)
	}
	applyChangedInput("backend trust", func() {
		if err := os.WriteFile(caPath, otherCA, 0600); err != nil {
			t.Fatal(err)
		}
	})
	response, err := client.Get("http://" + addr + "/tls/test")
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode == http.StatusOK {
		t.Fatalf("changed backend trust was not enforced: status %d, error %v", response.StatusCode, readErr)
	}

	candidateConfig, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	candidateConfig.DownloadPacing.RateBytesPerSecond++
	candidate, err := config.NewCandidate(candidateConfig)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(candidateConfig), Result: result}
	select {
	case got := <-result:
		if !got.Published || manager.Current() != budget || budget.Snapshot().Policy.Rate != candidateConfig.DownloadPacing.RateBytesPerSecond {
			t.Fatalf("tuning after rejection: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("subsequent tuning did not complete")
	}
	cfg = candidateConfig
	checkProtected()
	jwksUnavailable.Store(true)

	type lateResult struct {
		status int
		body   string
		err    error
	}
	client.Timeout = 30 * time.Second
	lateResults := make(map[string]chan lateResult, 3)
	for _, name := range []string{"survives", "retired", "duplicate"} {
		result := make(chan lateResult, 1)
		lateResults[name] = result
		go func() {
			path := "/"
			if name == "duplicate" {
				path = "/duplicate/"
			}
			request, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
			if err != nil {
				result <- lateResult{err: err}
				return
			}
			request.Header.Set("X-Test-Late", name)
			response, err := client.Do(request)
			if err != nil {
				result <- lateResult{err: err}
				return
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			result <- lateResult{status: response.StatusCode, body: string(body), err: err}
		}()
	}
	for range 3 {
		select {
		case <-lateStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("delayed requests did not reach the old generation")
		}
	}
	generation := live.LiveSnapshot().Generation
	resources := factory.GenRes.live
	if len(resources) == 0 {
		t.Fatal("live generation has no retained resources")
	}
	for i := 0; i < 40; i++ {
		next, err := cfg.Clone()
		if err != nil {
			t.Fatal(err)
		}
		next.DownloadPacing.RateBytesPerSecond++
		candidate, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(next), Result: result}
		select {
		case got := <-result:
			if !got.Published || got.Outcome != server.ReloadAppliedLive || manager.Current() != budget {
				t.Fatalf("successive tuning %d: %+v", i, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("successive tuning %d timed out", i)
		}
		if live.LiveSnapshot().Generation != generation || len(factory.GenRes.live) != len(resources) || &factory.GenRes.live[0] != &resources[0] {
			t.Fatalf("successive tuning %d replaced the live generation or resources", i)
		}
		cfg = next
	}
	checkProtected()
	for _, name := range []string{"survives", "duplicate"} {
		unblockLate(name)
		select {
		case got := <-lateResults[name]:
			if got.err != nil || got.status != http.StatusOK || got.body != strings.Repeat("x", 1024) {
				t.Fatalf("%s request delayed across tuning: %+v", name, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s request delayed across tuning did not finish", name)
		}
	}

	withdrawn, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	withdrawn.Servers[0].Locations[0].Withdrawn = true
	candidate, err = config.NewCandidate(withdrawn)
	if err != nil {
		t.Fatal(err)
	}
	result = make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(withdrawn), Result: result}
	select {
	case got := <-result:
		if !got.Published {
			t.Fatalf("withdrawal after tuning: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("withdrawal after tuning did not complete")
	}
	unblockLate("retired")
	select {
	case got := <-lateResults["retired"]:
		if got.err == nil && got.status == http.StatusOK {
			t.Fatalf("old request escaped the subsequent withdrawal: %+v", got)
		}
		if retiredBackendCalls.Load() != 0 {
			t.Fatal("withdrawn old-generation request reached the backend")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retired delayed request did not finish")
	}
}

func BenchmarkDownloadPacingFence(b *testing.B) {
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		b.Fatal(err)
	}
	defer manager.Close()
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, mode := range []string{"without_fence", "disabled", "enabled"} {
		b.Run(mode, func(b *testing.B) {
			handler := http.Handler(next)
			if mode != "without_fence" {
				handler = downloadPacingFence(manager, nil)(next)
			}
			if mode == "enabled" {
				p, err := manager.PreparePublication(context.Background(), &downloadbudget.Policy{Rate: 1, Burst: 65536})
				if err != nil {
					b.Fatal(err)
				}
				p.Commit()
				p.Release()
			}
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				w := httptest.NewRecorder()
				for pb.Next() {
					handler.ServeHTTP(w, req)
				}
			})
		})
	}
}

func TestHTTPMetricInventoryPublishedBeforeReloadCallback(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(writer, "body") }))
	defer backend.Close()
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.Metrics = observability.NewMetrics(observability.WithHostLabel(true), observability.WithRouteLabel(true))
	addr := freePort(t)
	makeCandidate := func(routeID string) *config.Candidate {
		cfg := config.ProxyTarget(backend.URL, addr)
		cfg.Observability.Metrics.HostLabel = true
		cfg.Observability.Metrics.RouteLabel = true
		cfg.Servers[0].ServerNames = []string{"api.example"}
		cfg.Servers[0].Locations[0].RouteID = &routeID
		if routeID == "r-bbbbbbbbbbbbbbbbbbbbbbbbbb" {
			cfg.Servers[0].Locations[0].Match.Path = "/new"
		}
		candidate, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return candidate
	}
	initial := makeCandidate("r-aaaaaaaaaaaaaaaaaaaaaaaaaa")
	initial.Effective.Observability.Metrics.HostLabel = false
	initial.Raw.Observability.Metrics.HostLabel = false
	factory.Metrics.SetHTTPLabelInventory(initial.Effective.Servers)
	reloads := make(chan server.ReloadRequest)
	srv := server.New(initial.Effective, initial.Raw, lifecycle.ComputeFingerprint(initial.Effective), factory.Log, factory.Prepare, config.NewTOMLSource(""), func(context.Context, *config.Config) error { return nil })
	ready, callbackEntered, releaseCallback := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv.OnInitialGenerationReady = func() { close(ready) }
	srv.OnReloaded = func(cfg *config.Config) (error, error) {
		close(callbackEntered)
		<-releaseCallback
		factory.Metrics.SetHTTPLabelInventory(cfg.Servers)
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reloads, initial.Redaction) }()
	var releaseOnce sync.Once
	defer func() {
		releaseOnce.Do(func() { close(releaseCallback) })
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait := func(signal <-chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(10 * time.Second):
			t.Fatal("server phase did not complete")
		}
	}
	wait(ready)
	next := makeCandidate("r-bbbbbbbbbbbbbbbbbbbbbbbbbb")
	result := make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: next, Result: result}
	select {
	case <-callbackEntered:
	case reloaded := <-result:
		t.Fatalf("reload finished before publication callback: %+v", reloaded)
	case <-time.After(10 * time.Second):
		t.Fatal("publication callback not entered")
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+addr+"/new", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "api.example"
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", response.StatusCode)
	}
	rows := factory.Metrics.Snapshot().RouteMetrics
	if len(rows) != 1 || rows[0].RouteID != *next.Effective.Servers[0].Locations[0].RouteID || rows[0].Requests != 1 || rows[0].DurationCount != 1 || rows[0].ResponseBytes != 4 {
		t.Fatalf("new generation metrics before callback release: %+v", rows)
	}
	assertHost := func() {
		t.Helper()
		families, err := factory.Metrics.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, family := range families {
			if family.GetName() != "jul_http_requests_total" && family.GetName() != "jul_http_request_duration_seconds" && family.GetName() != "jul_http_response_bytes_total" {
				continue
			}
			for _, series := range family.GetMetric() {
				for _, label := range series.GetLabel() {
					if label.GetName() == "host" && label.GetValue() != "api.example" {
						t.Fatalf("%s host=%q", family.GetName(), label.GetValue())
					}
				}
			}
		}
	}
	assertHost()
	releaseOnce.Do(func() { close(releaseCallback) })
	select {
	case reloaded := <-result:
		if reloaded.Outcome != server.ReloadAppliedLive {
			t.Fatalf("reload=%+v", reloaded)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reload did not complete")
	}

	rejected := makeCandidate("r-cccccccccccccccccccccccccc")
	rejected.Effective.Servers[0].ServerNames = []string{"rejected.example"}
	rejected.Effective.Observability.Metrics.HostLabel = false
	_, _, _, abort, err := factory.Prepare(ctx, rejected.Effective)
	if err != nil {
		t.Fatal(err)
	}
	if got := factory.Metrics.Snapshot().RouteMetrics; len(got) != 1 || got[0].RouteID != rows[0].RouteID || got[0].Requests != 1 {
		abort()
		t.Fatalf("prepare mutated live metrics: %+v", got)
	}
	abort()
	busyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyListener.Close()
	rejected.Effective.Servers[0].Listen = busyListener.Addr().String()
	rejected.Raw.Servers[0].Listen = busyListener.Addr().String()
	reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: rejected, Result: result}
	select {
	case failed := <-result:
		if failed.Published || failed.FailedPhase != "stage_listeners" {
			t.Fatalf("failed staging=%+v", failed)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("failed staging result not delivered")
	}
	response, err = (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := factory.Metrics.Snapshot().RouteMetrics; len(got) != 1 || got[0].RouteID != rows[0].RouteID || got[0].Requests != 2 || got[0].ResponseBytes != 8 || got[0].DurationCount != 2 {
		t.Fatalf("abort/staging failure changed live inventory: %+v", got)
	}
	assertHost()
}

func TestHandlerFactoryBuildMinimalConfigDryRun(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	handlers, retire, err := f.Build(context.Background(), cfg, false /* dry-run */)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(handlers) == 0 {
		t.Fatal("Build returned empty handler map; expected at least one listen address")
	}
	if retire != nil {
		t.Error("a dry-run Build must return a nil retire func")
	}
}

func TestHandlerFactoryDuplicateMatchesKeepOwnAuthentication(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Servers[0].Locations = []config.LocationConfig{
		{Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: http.StatusOK,
			Auth: &config.AuthConfig{Allow: []string{"10.0.0.0/8"}}},
		{Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: http.StatusOK,
			Auth: &config.AuthConfig{Allow: []string{"0.0.0.0/0"}}},
	}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.test/private/data", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	rec := httptest.NewRecorder()
	handlers[":0"].ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("first route authentication returned %d, want 403", rec.Code)
	}
}

func TestHandlerFactoryBuildCommitReturnsRetire(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	handlers, retire, err := f.Build(context.Background(), cfg, true /* commit */)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(handlers) == 0 {
		t.Fatal("Build returned empty handler map")
	}
	// retire is only non-nil when there is a previous generation to close;
	// on the first commit the previous generation is empty so retire may be nil.
	// What matters is that it is callable without panic.
	if retire != nil {
		retire()
	}
}

func TestHandlerFactoryBuildTwoListenersReturnsTwo(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	// Add a second server block on a distinct address.
	cfg.Servers = append(cfg.Servers, config.ServerConfig{
		Listen: "127.0.0.2:0",
		Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://127.0.0.1:9001"},
		},
	})

	handlers, _, err := f.Build(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := len(handlers); got != 2 {
		t.Errorf("got %d handlers, want 2 (one per distinct listen addr)", got)
	}
}

func TestHandlerFactoryBuildInvalidCompressionFails(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	// Enable compression with an encoder name that is not compiled into this
	// binary — the build should fail with a clear error, not silently skip it.
	cfg.Compression.Enabled = config.Bool(true)
	cfg.Compression.Encoders = []string{"notarealencoder"}

	_, _, err := f.Build(context.Background(), cfg, false)
	if err == nil {
		t.Fatal("Build with invalid compression encoder succeeded; expected an error")
	}
}

func TestHandlerFactoryBuildErrorAbortsGeneration(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	// Force a build error by referencing an invalid plugin that is not loaded.
	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Servers[0].Locations[0].Plugin = "not-a-real-plugin"
	cfg.Servers[0].Locations[0].ProxyPass = ""

	_, _, err := f.Build(context.Background(), cfg, true /* commit */)
	if err == nil {
		t.Fatal("Build with bad plugin reference succeeded; expected an error")
	}
	// A subsequent dry-run build on a valid config must succeed, proving the
	// generation was aborted (not left in a committed/partial state) on error.
	good := config.ProxyTarget("127.0.0.1:9001", ":0")
	_, _, err = f.Build(context.Background(), good, false)
	if err != nil {
		t.Errorf("Build after aborted generation failed: %v", err)
	}
}

func TestHandlerFactoryPrepareCommit(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	handlers, genID, commitFn, abortFn, err := f.Prepare(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if len(handlers) == 0 {
		t.Fatal("Prepare returned empty handler map")
	}
	if commitFn == nil {
		t.Fatal("Prepare returned nil commitFn")
	}
	if abortFn == nil {
		t.Fatal("Prepare returned nil abortFn")
	}
	if genID == 0 {
		t.Fatal("Prepare returned zero genID")
	}
	snapshots, retirePrev := commitFn()
	_ = snapshots
	// commitFn no longer installs redaction; the caller (ReloadPlan.Publish)
	// owns that.
	// retirePrev is nil on the first commit (no previous generation).
	if retirePrev != nil {
		retirePrev()
	}
	// After commit, abortFn must be a safe no-op.
	abortFn()
	// A subsequent Build must succeed, proving the mutex was released by commitFn.
	good := config.ProxyTarget("127.0.0.1:9001", ":0")
	_, _, err = f.Build(context.Background(), good, false)
	if err != nil {
		t.Errorf("Build after Prepare+commit failed: %v", err)
	}
}

func TestHandlerFactoryPrepareAbort(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	_, _, _, abortFn, err := f.Prepare(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	abortFn()
	// After abort, commitFn must be a safe no-op (but we don't have it; verify
	// the mutex was released by successfully starting another build).
	good := config.ProxyTarget("127.0.0.1:9001", ":0")
	_, _, err = f.Build(context.Background(), good, false)
	if err != nil {
		t.Errorf("Build after Prepare+abort failed: %v", err)
	}
}

func TestHandlerFactoryPrepareAbortDoesNotInstallRedaction(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	t.Setenv("JUL_FACTORY_ABORT_TEST", "candidate-secret-value")
	redact.Install(redact.EmptyState())

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Admin.Token = "${env:JUL_FACTORY_ABORT_TEST}"
	candidate, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatalf("NewCandidate: %v", err)
	}
	if candidate.Redaction.Apply("candidate-secret-value") != "***" {
		t.Fatal("candidate redaction does not mask the secret")
	}
	_, _, _, abortFn, err := f.Prepare(context.Background(), candidate.Effective)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	abortFn()

	if redact.Apply("candidate-secret-value") != "candidate-secret-value" {
		t.Fatal("aborted Prepare installed candidate secret into live redaction state")
	}
}

func TestHandlerFactoryPrepareDoesNotReturnRedactionState(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	t.Setenv("JUL_FACTORY_COMMIT_TEST", "commit-secret-value")
	redact.Install(redact.EmptyState())

	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Admin.Token = "${env:JUL_FACTORY_COMMIT_TEST}"
	candidate, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatalf("NewCandidate: %v", err)
	}
	_, _, commitFn, abortFn, err := f.Prepare(context.Background(), candidate.Effective)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer abortFn()
	// Prepare no longer resolves secrets and does not return a redaction state;
	// the caller is responsible for the candidate redaction state (R7-05, R9-01).
	// Live registry must remain untouched before explicit install.
	if redact.Apply("commit-secret-value") != "commit-secret-value" {
		t.Fatal("commitFn installed redaction before the publish boundary")
	}
	commitFn()
}

func TestGenerationScopedPoolSnapshotsViaContext(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	up := config.UpstreamConfig{
		Name:     "api",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:8001"}},
	}
	f.PoolReg.Begin()
	pool, err := f.PoolReg.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("PoolReg.For: %v", err)
	}
	f.PoolReg.Commit()

	var counts []int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counts = append(counts, len(pool.BackendsCtx(r.Context())))
	})

	snap1 := pool.Snapshot()
	snapshots := upstream.SnapshotMap{upstream.PoolSnapshotKey{Name: "api", Scheme: "http"}: snap1}
	base := httptest.NewRequest("GET", "/", nil)
	req1 := base.WithContext(upstream.WithSnapshot(base.Context(), snapshots))
	handler.ServeHTTP(httptest.NewRecorder(), req1)

	// Simulate a later live pool update; the snapshot carried by the context
	// keeps the request stable.
	pool.UpdateBackends([]config.UpstreamServer{
		{Address: "127.0.0.1:8001"},
		{Address: "127.0.0.1:8002"},
	})
	base2 := httptest.NewRequest("GET", "/", nil)
	req2 := base2.WithContext(upstream.WithSnapshot(base2.Context(), snapshots))
	handler.ServeHTTP(httptest.NewRecorder(), req2)

	if len(counts) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(counts))
	}
	if counts[0] != 1 {
		t.Errorf("first request saw %d backends, want 1", counts[0])
	}
	if counts[1] != 1 {
		t.Errorf("second request saw %d backends, want 1 (context snapshot should be stable)", counts[1])
	}
}

// TestPrepareCapturesSnapshotsAfterCommit verifies that commitFn returns pool
// snapshots taken from the live registry AFTER pools are committed (R8-01). A
// newly staged upstream must be present in the returned snapshot map.
func TestPrepareCapturesSnapshotsAfterCommit(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":0",
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "prefix", Path: "/"},
				ProxyPass: "http://api",
			}},
		}},
		Upstreams: []config.UpstreamConfig{{
			Name:     "api",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: "127.0.0.1:8001"}},
		}},
	}

	_, _, commitFn, abortFn, err := f.Prepare(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	snapshots, retirePrev := commitFn()
	defer func() {
		if retirePrev != nil {
			retirePrev()
		}
	}()
	abortFn() // safe no-op after commit

	key := upstream.PoolSnapshotKey{Name: "api", Scheme: "http"}
	if snapshots == nil || snapshots[key] == nil {
		t.Fatalf("commitFn did not return a snapshot for newly committed pool %v", key)
	}
	if len(snapshots[key].Backends()) != 1 {
		t.Errorf("snapshot has %d backends, want 1", len(snapshots[key].Backends()))
	}

	// A second Prepare+commit must capture the new generation's backend view.
	cfg.Upstreams[0].Servers = append(cfg.Upstreams[0].Servers, config.UpstreamServer{Address: "127.0.0.1:8002"})
	_, _, commitFn2, abortFn2, err := f.Prepare(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	snapshots2, retirePrev2 := commitFn2()
	defer func() {
		if retirePrev2 != nil {
			retirePrev2()
		}
	}()
	abortFn2()

	if snapshots2 == nil || snapshots2[key] == nil {
		t.Fatalf("second commitFn did not return snapshot for %v", key)
	}
	if len(snapshots2[key].Backends()) != 2 {
		t.Errorf("second snapshot has %d backends, want 2", len(snapshots2[key].Backends()))
	}
}

func TestFifth653DottedUpstreamAndMixedCORSRuntime(t *testing.T) {
	freeAddr := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}

	startSSEBackend := func(t *testing.T, label string) (*httptest.Server, <-chan struct{}, <-chan error) {
		t.Helper()
		entered := make(chan struct{}, 8)
		closed := make(chan error, 8)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprintf(w, "data: %s\n\n", label)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				entered <- struct{}{}
				<-r.Context().Done()
				closed <- r.Context().Err()
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(label))
		}))
		t.Cleanup(ts.Close)
		return ts, entered, closed
	}

	t.Run("dotted-upstream-membership-change-must-retire-like-bare-upstream", func(t *testing.T) {
		runCase := func(t *testing.T, upstreamName string, withShadowURLPool bool) {
			t.Helper()
			backOld, enteredOld, _ := startSSEBackend(t, "old")
			backNew, _, _ := startSSEBackend(t, "new")
			oldHost := strings.TrimPrefix(backOld.URL, "http://")
			newHost := strings.TrimPrefix(backNew.URL, "http://")

			addr := freeAddr(t)
			routeID := "api"
			makeCfg := func(backendAddr string) *config.Config {
				ups := []config.UpstreamConfig{{
					Name:    upstreamName,
					Servers: []config.UpstreamServer{{Address: backendAddr}},
				}}
				if withShadowURLPool {
					ups = append(ups, config.UpstreamConfig{
						Name:    "http://" + upstreamName,
						Servers: []config.UpstreamServer{{Address: oldHost}},
					})
				}
				return &config.Config{
					Upstreams: ups,
					Servers: []config.ServerConfig{{
						Listen: addr,
						Locations: []config.LocationConfig{{
							RouteID:   &routeID,
							Match:     config.MatchConfig{Type: "prefix", Path: "/"},
							ProxyPass: "http://" + upstreamName,
						}},
					}},
				}
			}

			cfg1 := makeCfg(oldHost)
			if _, err := config.NewCandidate(cfg1); err != nil {
				t.Fatalf("cfg1 NewCandidate(%s): %v", upstreamName, err)
			}

			f, cleanup := minimalFactory(t)
			defer cleanup()
			srv := server.New(
				cfg1,
				cfg1,
				lifecycle.ComputeFingerprint(cfg1),
				observability.NewLogger(io.Discard, "error", "text"),
				f.Prepare,
				config.NewTOMLSource(""),
				func(context.Context, *config.Config) error { return nil },
			)
			srv.WAFSourceDigests = f.WAFSourceDigests
			srv.PluginModuleChanges = f.PluginModuleChanges

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reloadCh := make(chan server.ReloadRequest, 2)
			runDone := make(chan error, 1)
			go func() {
				runDone <- srv.Run(ctx, reloadCh, redact.EmptyState())
			}()
			defer func() {
				cancel()
				<-runDone
			}()

			var streamResp *http.Response
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				resp, err := http.Get("http://" + addr + "/stream")
				if err == nil {
					streamResp = resp
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if streamResp == nil {
				t.Fatal("server never became reachable")
			}
			defer streamResp.Body.Close()

			br := bufio.NewReader(streamResp.Body)
			line, err := br.ReadString('\n')
			if err != nil || !strings.Contains(line, "old") {
				t.Fatalf("initial stream line=%q err=%v", line, err)
			}
			<-enteredOld

			readDone := make(chan error, 1)
			go func() {
				_, rErr := io.ReadAll(br)
				readDone <- rErr
			}()

			cfg2 := makeCfg(newHost)
			cand2, err := config.NewCandidate(cfg2)
			if err != nil {
				t.Fatalf("cfg2 NewCandidate(%s): %v", upstreamName, err)
			}
			resCh := make(chan server.ReloadResult, 1)
			reloadCh <- server.ReloadRequest{
				ID:        "retire-" + upstreamName,
				Source:    server.ReloadSourceAdmin,
				Candidate: cand2,
				Result:    resCh,
			}
			res := <-resCh
			if res.Outcome != server.ReloadAppliedLive {
				t.Fatalf("reload outcome=%+v", res)
			}

			checkResp, err := http.Get("http://" + addr + "/check")
			if err != nil {
				t.Fatal(err)
			}
			checkBody, _ := io.ReadAll(checkResp.Body)
			_ = checkResp.Body.Close()
			if string(checkBody) != "new" {
				t.Fatalf("new request body=%q, want new", string(checkBody))
			}

			retiredWithinBound := false
			select {
			case <-readDone:
				retiredWithinBound = true
			case <-time.After(2200 * time.Millisecond):
			}
			if !retiredWithinBound || len(res.EntryRetirements) != 1 || res.EntryRetirements[0].EndedExchanges != 1 {
				t.Fatalf("upstream %q: retiredWithinBound=%v retirements=%+v", upstreamName, retiredWithinBound, res.EntryRetirements)
			}
		}

		t.Run("bare-control", func(t *testing.T) {
			runCase(t, "backend", false)
		})
		t.Run("dotted-name", func(t *testing.T) {
			runCase(t, "backend.local", false)
		})
		t.Run("shadow-url-named-pool", func(t *testing.T) {
			runCase(t, "backend", true)
		})
	})

	t.Run("cors-credentials-disabled-with-added-origin-must-retire", func(t *testing.T) {
		runCase := func(t *testing.T, originsAfter []string) {
			t.Helper()
			back, entered, _ := startSSEBackend(t, "cors")
			addr := freeAddr(t)
			routeID := "cors-api"
			makeCfg := func(origins []string, creds bool) *config.Config {
				return &config.Config{
					Servers: []config.ServerConfig{{
						Listen: addr,
						Locations: []config.LocationConfig{{
							RouteID:   &routeID,
							Match:     config.MatchConfig{Type: "prefix", Path: "/"},
							ProxyPass: back.URL,
							CORS: &config.CORSConfig{
								Enabled:          true,
								AllowedOrigins:   origins,
								AllowCredentials: creds,
							},
						}},
					}},
				}
			}

			cfg1 := makeCfg([]string{"https://old.example"}, true)
			f, cleanup := minimalFactory(t)
			defer cleanup()
			srv := server.New(
				cfg1,
				cfg1,
				lifecycle.ComputeFingerprint(cfg1),
				observability.NewLogger(io.Discard, "error", "text"),
				f.Prepare,
				config.NewTOMLSource(""),
				func(context.Context, *config.Config) error { return nil },
			)
			srv.WAFSourceDigests = f.WAFSourceDigests
			srv.PluginModuleChanges = f.PluginModuleChanges

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reloadCh := make(chan server.ReloadRequest, 2)
			runDone := make(chan error, 1)
			go func() {
				runDone <- srv.Run(ctx, reloadCh, redact.EmptyState())
			}()
			defer func() {
				cancel()
				<-runDone
			}()

			var streamResp *http.Response
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/stream", nil)
				req.Header.Set("Origin", "https://old.example")
				req.Header.Set("Cookie", "sid=secret")
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					streamResp = resp
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if streamResp == nil {
				t.Fatal("server never became reachable")
			}
			defer streamResp.Body.Close()
			if got := streamResp.Header.Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Fatalf("initial Access-Control-Allow-Credentials=%q, want true", got)
			}

			br := bufio.NewReader(streamResp.Body)
			if _, err := br.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			<-entered

			readDone := make(chan error, 1)
			go func() {
				_, rErr := io.ReadAll(br)
				readDone <- rErr
			}()

			cfg2 := makeCfg(originsAfter, false)
			cand2, err := config.NewCandidate(cfg2)
			if err != nil {
				t.Fatal(err)
			}
			resCh := make(chan server.ReloadResult, 1)
			reloadCh <- server.ReloadRequest{
				ID:        "cors-change",
				Source:    server.ReloadSourceAdmin,
				Candidate: cand2,
				Result:    resCh,
			}
			res := <-resCh
			if res.Outcome != server.ReloadAppliedLive {
				t.Fatalf("reload outcome=%+v", res)
			}

			reqAfter, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/check", nil)
			reqAfter.Header.Set("Origin", "https://old.example")
			respAfter, err := http.DefaultClient.Do(reqAfter)
			if err != nil {
				t.Fatal(err)
			}
			_ = respAfter.Body.Close()
			if got := respAfter.Header.Get("Access-Control-Allow-Credentials"); got != "" {
				t.Fatalf("post-reload Access-Control-Allow-Credentials=%q, want empty", got)
			}

			retiredWithinBound := false
			select {
			case <-readDone:
				retiredWithinBound = true
			case <-time.After(2200 * time.Millisecond):
			}
			if !retiredWithinBound || len(res.EntryRetirements) != 1 || res.EntryRetirements[0].EndedExchanges != 1 {
				t.Fatalf("originsAfter=%v: retiredWithinBound=%v retirements=%+v", originsAfter, retiredWithinBound, res.EntryRetirements)
			}
		}

		t.Run("pure-credential-disable-control", func(t *testing.T) {
			runCase(t, []string{"https://old.example"})
		})
		t.Run("mixed-added-origin-and-disabled-credentials", func(t *testing.T) {
			runCase(t, []string{"https://old.example", "https://new.example"})
		})
	})
}

func TestSixth653CertificateRotationMustRetire(t *testing.T) {
	writeSelfSignedCert := func(t *testing.T, dir, prefix, dnsName string) (string, string, []byte) {
		t.Helper()
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: serial,
			Subject:      pkix.Name{CommonName: prefix + "-" + dnsName},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			DNSNames:     []string{dnsName},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
		if err != nil {
			t.Fatal(err)
		}
		certPath := filepath.Join(dir, prefix+".crt")
		keyPath := filepath.Join(dir, prefix+".key")
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyDER, err := x509.MarshalECPrivateKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		return certPath, keyPath, der
	}

	runCase := func(t *testing.T, alsoWithdraw bool) {
		t.Helper()
		dir := t.TempDir()
		certA, keyA, derA := writeSelfSignedCert(t, dir, "cert-a", "example.test")
		certB, keyB, derB := writeSelfSignedCert(t, dir, "cert-b", "example.test")
		certOther, keyOther, _ := writeSelfSignedCert(t, dir, "cert-other", "other.test")

		entered := make(chan struct{}, 2)
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/stream" {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, "data: open\n\n")
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				entered <- struct{}{}
				<-r.Context().Done()
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		defer backend.Close()

		addr := freePort(t)
		otherAddr := freePort(t)

		routeID := "tls-api"
		otherID := "other-api"
		makeCfg := func(certPath, keyPath string, withdrawn bool) *config.Config {
			return &config.Config{
				Servers: []config.ServerConfig{
					{
						Listen:      addr,
						ServerNames: []string{"example.test"},
						TLS: &config.TLSConfig{
							Enabled: true,
							Cert:    certPath,
							Key:     keyPath,
						},
						Locations: []config.LocationConfig{{
							RouteID:   &routeID,
							Match:     config.MatchConfig{Type: "prefix", Path: "/"},
							ProxyPass: backend.URL,
							Withdrawn: withdrawn,
						}},
					},
					{
						Listen:      otherAddr,
						ServerNames: []string{"other.test"},
						TLS: &config.TLSConfig{
							Enabled: true,
							Cert:    certOther,
							Key:     keyOther,
						},
						Locations: []config.LocationConfig{{
							RouteID:   &otherID,
							Match:     config.MatchConfig{Type: "prefix", Path: "/"},
							ProxyPass: backend.URL,
						}},
					},
				},
			}
		}

		cfg1 := makeCfg(certA, keyA, false)
		f, cleanup := minimalFactory(t)
		defer cleanup()
		srv := server.New(
			cfg1,
			cfg1,
			lifecycle.ComputeFingerprint(cfg1),
			observability.NewLogger(io.Discard, "error", "text"),
			f.Prepare,
			config.NewTOMLSource(""),
			func(context.Context, *config.Config) error { return nil },
		)
		srv.WAFSourceDigests = f.WAFSourceDigests
		srv.PluginModuleChanges = f.PluginModuleChanges

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reloadCh := make(chan server.ReloadRequest, 2)
		runDone := make(chan error, 1)
		go func() {
			runDone <- srv.Run(ctx, reloadCh, redact.EmptyState())
		}()
		defer func() {
			cancel()
			<-runDone
		}()

		client := &http.Client{
			Transport: &http.Transport{
				ForceAttemptHTTP2: true,
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: true,
					ServerName:         "example.test",
					NextProtos:         []string{"h2", "http/1.1"},
				},
			},
		}
		defer client.CloseIdleConnections()

		var streamResp *http.Response
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := client.Get("https://" + addr + "/stream")
			if err == nil {
				streamResp = resp
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if streamResp == nil {
			t.Fatal("TLS listener never became reachable")
		}
		defer streamResp.Body.Close()
		if streamResp.TLS == nil || len(streamResp.TLS.PeerCertificates) == 0 || !bytes.Equal(streamResp.TLS.PeerCertificates[0].Raw, derA) {
			t.Fatal("initial stream did not present certificate A")
		}

		br := bufio.NewReader(streamResp.Body)
		if _, err := br.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		<-entered

		readDone := make(chan error, 1)
		go func() {
			_, rErr := io.ReadAll(br)
			readDone <- rErr
		}()

		cfg2 := makeCfg(certB, keyB, alsoWithdraw)
		cand2, err := config.NewCandidate(cfg2)
		if err != nil {
			t.Fatal(err)
		}
		resCh := make(chan server.ReloadResult, 1)
		reloadCh <- server.ReloadRequest{
			ID:        "rotate-cert",
			Source:    server.ReloadSourceAdmin,
			Candidate: cand2,
			Result:    resCh,
		}
		res := <-resCh
		if res.Outcome != server.ReloadAppliedLive {
			t.Fatalf("reload outcome=%+v", res)
		}

		freshConn, err := tls.Dial("tcp", addr, &tls.Config{
			InsecureSkipVerify: true,
			ServerName:         "example.test",
		})
		if err != nil {
			t.Fatal(err)
		}
		peers := freshConn.ConnectionState().PeerCertificates
		_ = freshConn.Close()
		if len(peers) == 0 || !bytes.Equal(peers[0].Raw, derB) {
			t.Fatal("fresh connection after rotation did not present certificate B")
		}

		retiredWithinBound := false
		select {
		case <-readDone:
			retiredWithinBound = true
		case <-time.After(2200 * time.Millisecond):
		}
		if !retiredWithinBound || len(res.EntryRetirements) != 1 || res.EntryRetirements[0].RouteID != "tls-api" {
			t.Fatalf("alsoWithdraw=%v: retiredWithinBound=%v retirements=%+v", alsoWithdraw, retiredWithinBound, res.EntryRetirements)
		}
	}

	t.Run("certificate-rotation-with-withdrawal-control", func(t *testing.T) {
		runCase(t, true)
	})
	t.Run("certificate-rotation-only", func(t *testing.T) {
		runCase(t, false)
	})
}

func TestR3AuthUpstreamMembershipRetires(t *testing.T) {
	for _, poolChange := range []bool{false, true} {
		name := "direct-auth-url-change-control"
		if poolChange {
			name = "auth-pool-membership-change-and-shared-fanout"
		}
		t.Run(name, func(t *testing.T) {
			stopped1 := make(chan struct{})
			stopped2 := make(chan struct{})
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/s1":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: s1\n\n")
					_ = http.NewResponseController(w).Flush()
					<-r.Context().Done()
					close(stopped1)
				case "/s2":
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, "data: s2\n\n")
					_ = http.NewResponseController(w).Flush()
					<-r.Context().Done()
					close(stopped2)
				default:
					_, _ = io.WriteString(w, "ok")
				}
			}))
			defer backend.Close()

			allow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			defer allow.Close()
			deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			}))
			defer deny.Close()

			addr := freePort(t)
			rid1 := "private-1"
			rid2 := "private-2"
			ridPub := "public-unrelated"
			authURL := allow.URL + "/check"
			if poolChange {
				authURL = "http://authpool/check"
			}
			cfg := &config.Config{
				Upstreams: []config.UpstreamConfig{{
					Name:    "authpool",
					Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(allow.URL, "http://")}},
				}},
				Servers: []config.ServerConfig{{
					Listen: addr,
					Locations: []config.LocationConfig{
						{
							RouteID:   &rid1,
							Match:     config.MatchConfig{Type: "prefix", Path: "/s1"},
							ProxyPass: backend.URL,
							Auth:      &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: authURL}},
						},
						{
							RouteID:   &rid2,
							Match:     config.MatchConfig{Type: "prefix", Path: "/s2"},
							ProxyPass: backend.URL,
							Auth:      &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: authURL}},
						},
						{
							RouteID:   &ridPub,
							Match:     config.MatchConfig{Type: "prefix", Path: "/pub"},
							ProxyPass: backend.URL,
						},
					},
				}},
			}
			initial, err := config.NewCandidate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			f, cleanup := minimalFactory(t)
			defer cleanup()
			srv := server.New(
				initial.Effective,
				initial.Raw,
				lifecycle.ComputeFingerprint(initial.Effective),
				f.Log,
				f.Prepare,
				config.NewTOMLSource(""),
				func(context.Context, *config.Config) error { return nil },
			)
			ready := make(chan struct{})
			srv.OnInitialGenerationReady = func() { close(ready) }
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			reload := make(chan server.ReloadRequest, 1)
			go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
			defer func() { cancel(); <-done }()
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("startup timeout")
			}

			client := &http.Client{Timeout: 15 * time.Second}
			defer client.CloseIdleConnections()
			endpoint := "http://" + addr

			old1, err := client.Get(endpoint + "/s1")
			if err != nil {
				t.Fatal(err)
			}
			defer old1.Body.Close()
			if old1.StatusCode != http.StatusOK {
				t.Fatalf("old1 status=%d", old1.StatusCode)
			}
			old2, err := client.Get(endpoint + "/s2")
			if err != nil {
				t.Fatal(err)
			}
			defer old2.Body.Close()
			if old2.StatusCode != http.StatusOK {
				t.Fatalf("old2 status=%d", old2.StatusCode)
			}

			next, _ := cfg.Clone()
			if poolChange {
				next.Upstreams[0].Servers[0].Address = strings.TrimPrefix(deny.URL, "http://")
			} else {
				next.Servers[0].Locations[0].Auth.ForwardAuth.URL = deny.URL + "/check"
				next.Servers[0].Locations[1].Auth.ForwardAuth.URL = deny.URL + "/check"
			}
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan server.ReloadResult, 1)
			reload <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, Result: result}
			var res server.ReloadResult
			select {
			case res = <-result:
			case <-time.After(6 * time.Second):
				t.Fatal("reload timeout")
			}
			if res.Outcome != server.ReloadAppliedLive {
				t.Fatalf("reload=%+v", res)
			}

			fresh, err := client.Get(endpoint + "/s1")
			if err != nil {
				t.Fatal(err)
			}
			_ = fresh.Body.Close()
			if fresh.StatusCode != http.StatusForbidden {
				t.Fatalf("new auth backend not enforcing denial: status=%d", fresh.StatusCode)
			}

			for idx, ch := range []<-chan struct{}{stopped1, stopped2} {
				select {
				case <-ch:
				case <-time.After(2200 * time.Millisecond):
					t.Fatalf("stream %d survived >2s after auth dependency change; retirements=%+v", idx+1, res.EntryRetirements)
				}
			}
			if len(res.EntryRetirements) != 2 {
				t.Fatalf("expected 2 entry retirements (excluding public-unrelated), got %+v", res.EntryRetirements)
			}
		})
	}
}
