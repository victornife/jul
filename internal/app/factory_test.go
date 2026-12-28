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
	"strconv"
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
	"jul/internal/reqdeadline"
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

func TestDownloadPacingAcceptsPluginRoutesBeforeServing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		server  bool
		grpc    bool
	}{
		{name: "server plugin", enabled: true, server: true},
		{name: "location plugin", enabled: true},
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
			_, err = downloadPacingHandler(rtr, ":0", cfg, nil, nil, nil, nil, nil)
			if preflightErr != nil || err != nil {
				t.Fatalf("preflight %v; preparation %v", preflightErr, err)
			}
		})
	}
}

func TestNamedPacingPluginGuardRejectsDisallowedMethod(t *testing.T) {
	policy := &namedPacingPolicy{
		methods: []string{http.MethodGet},
		allow:   http.MethodGet,
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := middleware.PacingPreBodyAdmission(w, r); !ok {
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	request := httptest.NewRequest(http.MethodPut, "http://example.test/", nil)
	response := httptest.NewRecorder()
	policy.pluginGuard(inner, nil).ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("status=%d allow=%q", response.Code, response.Header().Get("Allow"))
	}
}

func TestDownloadPacingRuntimeRefusalsAreAttributed(t *testing.T) {
	cfg := &config.Config{
		DownloadPacing: &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536},
		Servers: []config.ServerConfig{{
			Listen: "test",
			Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "exact", Path: "/plugin"}, Root: ".", Plugins: []string{"plugin"}},
				{Match: config.MatchConfig{Type: "exact", Path: "/safe"}, Root: "."},
			},
		}},
	}
	var calls atomic.Int32
	rtr, err := router.New(cfg, map[string]router.Builder{
		router.ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
			return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				calls.Add(1)
			}), nil
		},
	}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Mutating the source after compilation leaves route preselection pinned.
	cfg.Servers[0].Locations[0].Plugins = nil
	metrics := observability.NewMetrics()
	pacing, err := downloadPacingHandler(rtr, "test", cfg, nil, nil, nil, metrics, nil)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	handler := func(budget *downloadbudget.Budget) http.Handler {
		return middleware.RequestID()(middleware.AccessLog(sink)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Budget: budget})
			pacing.ServeHTTP(w, r.WithContext(ctx))
		})))
	}
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 65536}, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	for _, tc := range []struct {
		name, path, contentType, reason string
		status                          int
	}{
		{name: "grpc header", path: "/safe", contentType: "application/grpc", status: http.StatusServiceUnavailable, reason: "download_unsupported_request"},
		{name: "unsupported deadline", path: "/safe", status: http.StatusServiceUnavailable, reason: "download_unsupported_deadline"},
		{name: "unmatched", path: "/missing", status: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://example.test"+tc.path, nil)
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rr := httptest.NewRecorder()
			handler(budget).ServeHTTP(rr, req)
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d", rr.Code, tc.status)
			}
			record := sink.records[len(sink.records)-1]
			if record.Status != tc.status || record.PacingReason != tc.reason {
				t.Fatalf("access record = %+v, want status %d and reason %q", record, tc.status, tc.reason)
			}
		})
	}

	smallBudget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 4096}, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer smallBudget.Close()
	frontend := httptest.NewUnstartedServer(handler(smallBudget))
	frontend.EnableHTTP2 = true
	frontend.StartTLS()
	defer frontend.Close()
	response, err := frontend.Client().Get(frontend.URL + "/safe")
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("incompatible budget response: %s %d, error %v", response.Proto, response.StatusCode, readErr)
	}
	record := sink.records[len(sink.records)-1]
	if record.Status != http.StatusServiceUnavailable || record.PacingReason != "download_unavailable" {
		t.Fatalf("incompatible budget access record = %+v", record)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("refused or unmatched requests reached a route handler %d times", got)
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
			beforeSnapshot := manager.Current().Snapshot()
			before := beforeSnapshot.AvailableBytes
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
			if after := manager.Current().Snapshot().ChargedBytes; after != beforeSnapshot.ChargedBytes {
				t.Fatalf("unconfigured POST charged bytes: before %d, after %d", beforeSnapshot.ChargedBytes, after)
			}
		})
	}
}

func TestDownloadPacingFactoryOptedPostSharesGETBudget(t *testing.T) {
	var calls atomic.Int64
	const payload = "export-response"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil || (len(body) > 0 && string(body) != "query") {
				t.Errorf("backend request body=%q error=%v", body, err)
			}
		}
		_, _ = io.WriteString(w, payload)
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 1, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/static"}, Root: t.TempDir(), DownloadPacingPost: true,
	})
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	h1 := httptest.NewUnstartedServer(handlers[":0"])
	h1.Config.ConnContext = reqdeadline.ConnContext
	h1.Start()
	defer h1.Close()
	h2 := httptest.NewUnstartedServer(handlers[":0"])
	h2.EnableHTTP2 = true
	h2.StartTLS()
	defer h2.Close()
	request := func(client *http.Client, method, url string, body io.Reader, wantStatus, wantProto int) {
		t.Helper()
		req, err := http.NewRequest(method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		beforeSnapshot := manager.Current().Snapshot()
		before := beforeSnapshot.AvailableBytes
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != wantStatus || response.ProtoMajor != wantProto {
			t.Fatalf("%s %s: status=%d protocol=%s body=%q error=%v", method, url, response.StatusCode, response.Proto, data, err)
		}
		deadline := time.Now().Add(time.Second)
		afterSnapshot := manager.Current().Snapshot()
		wantCharged := beforeSnapshot.ChargedBytes + uint64(len(data))
		for afterSnapshot.ChargedBytes < wantCharged && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
			afterSnapshot = manager.Current().Snapshot()
		}
		if afterSnapshot.ChargedBytes != wantCharged {
			t.Fatalf("%s charged bytes=%d, want %d", method, afterSnapshot.ChargedBytes, wantCharged)
		}
		after := afterSnapshot.AvailableBytes
		if wantStatus == http.StatusOK && method != http.MethodHead {
			if string(data) != payload || after > before-int64(len(payload))+1 {
				t.Fatalf("%s response=%q credit before=%d after=%d", method, data, before, after)
			}
		} else if method == http.MethodHead && after < before {
			t.Fatalf("HEAD spent body credit: before=%d after=%d", before, after)
		}
	}
	request(h1.Client(), http.MethodGet, h1.URL+"/", nil, http.StatusOK, 1)
	request(h1.Client(), http.MethodPost, h1.URL+"/", nil, http.StatusOK, 1)
	request(h2.Client(), http.MethodPost, h2.URL+"/", strings.NewReader("query"), http.StatusOK, 2)
	request(h1.Client(), http.MethodHead, h1.URL+"/", nil, http.StatusOK, 1)
	request(h1.Client(), http.MethodPost, h1.URL+"/static", nil, http.StatusMethodNotAllowed, 1)
	request(h1.Client(), http.MethodPost, h1.URL+"/static", strings.NewReader("query"), http.StatusMethodNotAllowed, 1)
	before := calls.Load()
	request(h1.Client(), http.MethodPost, h1.URL+"/", strings.NewReader("query"), http.StatusOK, 1)
	if calls.Load() != before+1 {
		t.Fatal("HTTP/1 request did not reach the backend")
	}
}

func TestDownloadPacingFactoryPostAdmissionRefusesBeforeProxy(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 1, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	grant, err := manager.Current().Acquire(context.Background(), 65536)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(65536); err != nil {
		t.Fatal(err)
	}
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()
	response, err := frontend.Client().Post(frontend.URL, "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusTooManyRequests || response.Header.Get("Retry-After") != "1" ||
		len(body) != 0 || calls.Load() != 0 || manager.Current().Snapshot().ChargedBytes != 65536 {
		t.Fatalf("admission refusal: status=%d headers=%v body=%q calls=%d error=%v",
			response.StatusCode, response.Header, body, calls.Load(), err)
	}
	conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 8\r\nExpect: 100-continue\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err = http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	body, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusTooManyRequests || !response.Close ||
		response.Header.Get("Retry-After") != "1" || len(body) != 0 || calls.Load() != 0 ||
		manager.Current().Snapshot().ChargedBytes != 65536 {
		t.Fatalf("Expect admission refusal: status=%d close=%t body=%q calls=%d error=%v",
			response.StatusCode, response.Close, body, calls.Load(), err)
	}
	entries := f.AccessLogTail.Snapshot(0)
	if len(entries) == 0 || entries[0].PacingReason != "download_admission_timeout" {
		t.Fatalf("missing admission attribution: %+v", entries)
	}
}

func TestDownloadPacingHTTP1PostSecurityPrecedesProxyAdmission(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer backend.Close()
	for _, tc := range []struct {
		name string
		edit func(*config.LocationConfig)
		want int
	}{
		{"route client certificate", func(loc *config.LocationConfig) {
			loc.RequireClientCert = true
		}, http.StatusForbidden},
		{"authentication", func(loc *config.LocationConfig) {
			loc.Auth = &config.AuthConfig{Deny: []string{"127.0.0.0/8"}}
		}, http.StatusForbidden},
		{"declared body limit", func(loc *config.LocationConfig) {
			loc.ClientMaxBodySize = config.Size(4)
		}, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, cleanup := minimalFactory(t)
			defer cleanup()
			manager, err := downloadbudget.NewManager(4, 4)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: 1, Burst: 65536}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget(backend.URL, ":0")
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
			loc := &cfg.Servers[0].Locations[0]
			loc.DownloadPacingPost = true
			tc.edit(loc)
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			frontend := httptest.NewUnstartedServer(handlers[":0"])
			frontend.Config.ConnContext = reqdeadline.ConnContext
			frontend.Start()
			defer frontend.Close()
			conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 8\r\nExpect: 100-continue\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != tc.want || !response.Close || calls.Load() != 0 {
				t.Fatalf("status=%d close=%t backend calls=%d error=%v", response.StatusCode, response.Close, calls.Load(), err)
			}
			if refusals := f.Metrics.DownloadPostAdmissionRefusalCount(); refusals != 0 {
				t.Fatalf("security denial was misattributed to pacing admission: %d", refusals)
			}
		})
	}
}

func TestDownloadPacingPostRouteClientCertificateTLS(t *testing.T) {
	caFile, certFile, keyFile, roots, validCert, invalidCert := generateTestPKI(t, t.TempDir())
	serverCert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer backend.Close()

	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%t", h2), func(t *testing.T) {
			f, cleanup := minimalFactory(t)
			defer cleanup()
			manager, err := downloadbudget.NewManager(4, 4)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: 1 << 20, Burst: 65536}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget(backend.URL, ":0")
			cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst,
			}
			cfg.Servers[0].TLS = &config.TLSConfig{
				Enabled: true, Cert: certFile, Key: keyFile,
				ClientAuth: &config.ClientAuthConfig{Mode: "request", CAFile: caFile, VerifySAN: []string{"alice.client.test"}},
			}
			cfg.Servers[0].Locations[0].DownloadPacingPost = true
			cfg.Servers[0].Locations[0].RequireClientCert = true
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			frontend := httptest.NewUnstartedServer(handlers[":0"])
			frontend.Config.ConnContext = reqdeadline.ConnContext
			frontend.EnableHTTP2 = h2
			frontend.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequestClientCert}
			frontend.StartTLS()
			defer frontend.Close()

			before := calls.Load()
			for _, tc := range []struct {
				name string
				cert *tls.Certificate
				want int
			}{
				{"missing", nil, http.StatusForbidden},
				{"untrusted", &invalidCert, http.StatusForbidden},
				{"trusted", &validCert, http.StatusOK},
			} {
				t.Run(tc.name, func(t *testing.T) {
					tlsConfig := &tls.Config{RootCAs: roots, ServerName: "app.example.test"}
					if tc.cert != nil {
						tlsConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
							return tc.cert, nil
						}
					}
					transport := &http.Transport{TLSClientConfig: tlsConfig, ForceAttemptHTTP2: h2}
					defer transport.CloseIdleConnections()
					client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
					response, err := client.Post(frontend.URL, "text/plain", strings.NewReader("request"))
					if err != nil {
						t.Fatal(err)
					}
					body, readErr := io.ReadAll(response.Body)
					_ = response.Body.Close()
					if readErr != nil || response.StatusCode != tc.want || (response.ProtoMajor == 2) != h2 {
						t.Fatalf("protocol=%s status=%d body=%q error=%v", response.Proto, response.StatusCode, body, readErr)
					}
				})
			}
			if got := calls.Load() - before; got != 1 {
				t.Fatalf("backend calls=%d, want one trusted request", got)
			}
			if refusals := f.Metrics.DownloadPostAdmissionRefusalCount(); refusals != 0 {
				t.Fatalf("certificate denial was misattributed to pacing admission: %d", refusals)
			}
		})
	}
}

func TestDownloadPacingPostPreservesQuotaAndUpstreamRefusals(t *testing.T) {
	for _, mode := range []string{"quota", "upstream"} {
		t.Run(mode, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			var calls atomic.Int64
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if mode == "upstream" {
					close(entered)
					<-release
				}
				_, _ = io.WriteString(w, "ok")
			}))
			defer backend.Close()
			f, cleanup := minimalFactory(t)
			defer cleanup()
			f.QuotaRuntime = newQuotaRuntime()
			manager, err := downloadbudget.NewManager(8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: 1 << 20, Burst: 65536}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget("http://exporter", ":0")
			cfg.Upstreams = []config.UpstreamConfig{{
				Name: "exporter", Strategy: "round_robin",
				Servers: []config.UpstreamServer{{Address: backend.Listener.Addr().String(), Weight: 1}},
			}}
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
			cfg.Servers[0].Locations[0].DownloadPacingPost = true
			if mode == "quota" {
				cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
					"export": quotaServingPolicy(1, 1, map[string]config.QuotaClassConfig{
						"public": quotaServingClass(1, 1, 1, 1),
					}),
				}
				cfg.Servers[0].Locations[0].QuotaPolicy = "export"
			} else {
				cfg.Upstreams[0].Resilience = &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 0}
			}
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			frontend := httptest.NewUnstartedServer(handlers[":0"])
			frontend.Config.ConnContext = reqdeadline.ConnContext
			frontend.Start()
			defer func() {
				releaseOnce.Do(func() { close(release) })
				frontend.Close()
			}()

			firstDone := make(chan error, 1)
			go func() {
				resp, err := frontend.Client().Post(frontend.URL, "text/plain", nil)
				if err == nil {
					_, err = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("first request status = %d", resp.StatusCode)
					}
				}
				firstDone <- err
			}()
			if mode == "quota" {
				if err := <-firstDone; err != nil {
					t.Fatal(err)
				}
			} else {
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("first request did not occupy the upstream slot")
				}
			}
			response, err := frontend.Client().Post(frontend.URL, "text/plain", nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			want := http.StatusTooManyRequests
			if mode == "upstream" {
				want = http.StatusServiceUnavailable
			}
			if err != nil || response.StatusCode != want || calls.Load() != 1 {
				t.Fatalf("refusal status=%d body=%q backend calls=%d error=%v", response.StatusCode, body, calls.Load(), err)
			}
			if refusals := f.Metrics.DownloadPostAdmissionRefusalCount(); refusals != 0 {
				t.Fatalf("%s refusal was misattributed to pacing admission: %d", mode, refusals)
			}
			if mode == "upstream" {
				releaseOnce.Do(func() { close(release) })
				if err := <-firstDone; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDownloadPacingConcurrentPostsRespectUpstreamLimit(t *testing.T) {
	const active, total = 16, 48
	entered := make(chan struct{}, active)
	release := make(chan struct{})
	var releaseOnce sync.Once
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		_, _ = io.WriteString(w, "ok")
	}))
	defer backend.Close()

	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(128, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 1 << 20, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget("http://exporter", ":0")
	cfg.Upstreams = []config.UpstreamConfig{{
		Name: "exporter", Strategy: "round_robin",
		Servers:    []config.UpstreamServer{{Address: backend.Listener.Addr().String(), Weight: 1}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: active, MaxPendingRequests: 0},
	}}
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer func() {
		releaseOnce.Do(func() { close(release) })
		frontend.Close()
	}()

	type outcome struct {
		status     int
		retryAfter string
		err        error
	}
	start := make(chan struct{})
	results := make(chan outcome, total)
	client := frontend.Client()
	client.Timeout = 10 * time.Second
	var ready sync.WaitGroup
	ready.Add(total)
	for range total {
		go func() {
			ready.Done()
			<-start
			response, err := client.Post(frontend.URL, "text/plain", nil)
			if err != nil {
				results <- outcome{err: err}
				return
			}
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			results <- outcome{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), err: err}
		}()
	}
	ready.Wait()
	close(start)
	for range active {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("upstream slots did not fill")
		}
	}
	for range total - active {
		select {
		case result := <-results:
			if result.err != nil || result.status != http.StatusServiceUnavailable || result.retryAfter != "1" {
				t.Fatalf("upstream refusal = %+v", result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("excess POSTs did not receive upstream refusals")
		}
	}
	if got := calls.Load(); got != active {
		t.Fatalf("origin calls while held = %d, want %d", got, active)
	}
	releaseOnce.Do(func() { close(release) })
	for range active {
		select {
		case result := <-results:
			if result.err != nil || result.status != http.StatusOK {
				t.Fatalf("admitted response = %+v", result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("admitted POSTs did not finish")
		}
	}
	if refusals := f.Metrics.DownloadPostAdmissionRefusalCount(); refusals != 0 {
		t.Fatalf("upstream refusals were misattributed to pacing admission: %d", refusals)
	}
	if rejected := manager.Current().Snapshot().QueueRejected; rejected != 0 {
		t.Fatalf("unexpected pacing queue rejections: %d", rejected)
	}
	deadline := time.Now().Add(5 * time.Second)
	var entries []observability.LogEntry
	for time.Now().Before(deadline) {
		entries = f.AccessLogTail.Snapshot(0)
		if len(entries) == total {
			break
		}
		time.Sleep(time.Millisecond)
	}
	refused := 0
	for _, entry := range entries {
		if entry.Status == http.StatusServiceUnavailable && entry.UpstreamReason == "proxy_overloaded" && entry.PacingReason == "" {
			refused++
		}
	}
	if len(entries) != total || refused != total-active {
		t.Fatalf("access-log entries=%d correctly attributed upstream refusals=%d, want %d and %d",
			len(entries), refused, total, total-active)
	}
}

func TestDownloadPacingFactoryHTTP1EarlyProxyResponse(t *testing.T) {
	payload := strings.Repeat("an early export result", 6<<10)
	var calls atomic.Int64
	releaseBackend := make(chan struct{}, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			t.Errorf("backend full duplex: %v", err)
			return
		}
		w.Header().Set("X-Export", "ready")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, payload)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("backend flush: %v", err)
		}
		// Keep the origin open until the client has received the response.
		// Closing with unread request bytes can reset TCP and truncate it.
		<-releaseBackend
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 128 << 10, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()
	for _, tc := range []struct {
		name, headers, body string
	}{
		{"client waits for response", "Content-Length: 1048576\r\nExpect: 100-continue\r\n", ""},
		{"client sends partial body", "Content-Length: 1048576\r\n", "part"},
		{"client sends partial chunk", "Transfer-Encoding: chunked\r\n", "4\r\npart\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() { releaseBackend <- struct{}{} }()
			conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
				t.Fatal(err)
			}
			before := manager.Current().Snapshot().ChargedBytes
			if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\n%s\r\n%s", tc.headers, tc.body); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.StatusCode != http.StatusAccepted || !response.Close ||
				response.Header.Get("X-Export") != "ready" || string(body) != payload {
				t.Fatalf("status=%d close=%t headers=%v body bytes=%d want=%d error=%v",
					response.StatusCode, response.Close, response.Header, len(body), len(payload), readErr)
			}
			deadline := time.Now().Add(time.Second)
			for {
				after := manager.Current().Snapshot().ChargedBytes
				if after-before == uint64(len(payload)) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("response was not charged: before=%d after=%d", before, after)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
	if calls.Load() != 3 {
		t.Fatalf("backend calls=%d, want one per POST", calls.Load())
	}
	if snapshot := manager.Current().Snapshot(); snapshot.Outstanding != 0 || snapshot.Waiters != 0 || snapshot.Waits == 0 {
		t.Fatalf("leaked pacing state: %+v", snapshot)
	}
}

func TestDownloadPacingHTTP1EarlyResponseWithCompleteSmallBody(t *testing.T) {
	responseBody := bytes.Repeat([]byte("export"), 24<<10)
	for _, size := range []int{1 << 10, 64 << 10} {
		for _, timing := range []string{"before", "overlap"} {
			for _, useTLS := range []bool{false, true} {
				t.Run(fmt.Sprintf("bytes=%d/%s/tls=%t", size, timing, useTLS), func(t *testing.T) {
					backendReady := make(chan struct{})
					startResponse := make(chan struct{})
					responseStarted := make(chan struct{})
					clientDone := make(chan struct{})
					var startOnce sync.Once
					backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
							t.Errorf("backend full duplex: %v", err)
							return
						}
						close(backendReady)
						<-startResponse
						w.Header().Set("Content-Length", strconv.Itoa(len(responseBody)))
						w.WriteHeader(http.StatusOK)
						if err := http.NewResponseController(w).Flush(); err != nil {
							t.Errorf("backend flush: %v", err)
							return
						}
						close(responseStarted)
						if _, err := w.Write(responseBody); err != nil {
							t.Errorf("backend response: %v", err)
						}
						<-clientDone
					}))
					defer backend.Close()

					f, cleanup := minimalFactory(t)
					defer cleanup()
					manager, err := downloadbudget.NewManager(8, 8)
					if err != nil {
						t.Fatal(err)
					}
					defer manager.Close()
					policy := &downloadbudget.Policy{Rate: 256 << 10, Burst: 65536}
					publication, err := manager.PreparePublication(context.Background(), policy)
					if err != nil {
						t.Fatal(err)
					}
					publication.Commit()
					publication.Release()
					f.DownloadBudget = manager
					cfg := config.ProxyTarget(backend.URL, ":0")
					cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
					cfg.Servers[0].Locations[0].DownloadPacingPost = true
					handlers, _, err := f.Build(context.Background(), cfg, true)
					if err != nil {
						t.Fatal(err)
					}
					frontend := httptest.NewUnstartedServer(handlers[":0"])
					frontend.Config.ConnContext = reqdeadline.ConnContext
					if useTLS {
						frontend.StartTLS()
					} else {
						frontend.Start()
					}
					defer frontend.Close()
					defer func() {
						startOnce.Do(func() { close(startResponse) })
						close(clientDone)
					}()

					var conn net.Conn
					if useTLS {
						tlsConfig := frontend.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
						conn, err = tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", frontend.Listener.Addr().String(), tlsConfig)
					} else {
						conn, err = net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
					}
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
						t.Fatal(err)
					}
					if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: %d\r\n\r\n", size); err != nil {
						t.Fatal(err)
					}
					body := bytes.Repeat([]byte("u"), size)
					if timing == "before" {
						if _, err := conn.Write(body); err != nil {
							t.Fatal(err)
						}
					} else if _, err := conn.Write(body[:1]); err != nil {
						t.Fatal(err)
					}
					select {
					case <-backendReady:
					case <-time.After(3 * time.Second):
						t.Fatal("backend did not receive request")
					}
					startOnce.Do(func() { close(startResponse) })
					if timing == "overlap" {
						select {
						case <-responseStarted:
						case <-time.After(3 * time.Second):
							t.Fatal("backend did not start its response")
						}
						if _, err := conn.Write(body[1:]); err != nil {
							t.Fatalf("finish small request body: %v", err)
						}
					}
					reader := bufio.NewReader(conn)
					response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
					if err != nil {
						t.Fatal(err)
					}
					got, readErr := io.ReadAll(response.Body)
					_ = response.Body.Close()
					if readErr != nil || response.StatusCode != http.StatusOK || !bytes.Equal(got, responseBody) {
						t.Fatalf("status=%d close=%t body bytes=%d want=%d error=%v",
							response.StatusCode, response.Close, len(got), len(responseBody), readErr)
					}
					if response.Close {
						if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
							t.Fatalf("connection ended with %v, want clean EOF", err)
						}
					}
				})
			}
		}
	}
}

func TestDownloadPacingHTTP1PostResponseTrailers(t *testing.T) {
	payload := strings.Repeat("export", 12<<10)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		w.Header().Set("Trailer", "X-Export-Result")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, payload)
		w.Header().Set("X-Export-Result", "complete")
	}))
	defer backend.Close()
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 128 << 10, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
	cfg.Compression = config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip"}, Types: []string{"text/*"}}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()

	client := frontend.Client()
	client.Transport.(*http.Transport).DisableCompression = true
	for _, compressed := range []bool{false, true} {
		t.Run(fmt.Sprintf("gzip=%t", compressed), func(t *testing.T) {
			before := manager.Current().Snapshot().ChargedBytes
			request, err := http.NewRequest(http.MethodPost, frontend.URL, strings.NewReader("request"))
			if err != nil {
				t.Fatal(err)
			}
			if compressed {
				request.Header.Set("Accept-Encoding", "gzip")
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			wire, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			body := wire
			if compressed {
				decoder, err := gzip.NewReader(bytes.NewReader(wire))
				if err != nil {
					t.Fatal(err)
				}
				body, err = io.ReadAll(decoder)
				_ = decoder.Close()
				if err != nil || response.Header.Get("Content-Encoding") != "gzip" {
					t.Fatalf("compressed response: encoding=%q error=%v", response.Header.Get("Content-Encoding"), err)
				}
			}
			if readErr != nil || response.ProtoMajor != 1 || response.StatusCode != http.StatusAccepted ||
				string(body) != payload || response.Trailer.Get("X-Export-Result") != "complete" {
				t.Fatalf("protocol=%s status=%d bytes=%d trailer=%v error=%v",
					response.Proto, response.StatusCode, len(body), response.Trailer, readErr)
			}
			if snapshot := manager.Current().Snapshot(); snapshot.ChargedBytes-before != uint64(len(wire)) ||
				snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
				t.Fatalf("response accounting: wire=%d before=%d snapshot=%+v", len(wire), before, snapshot)
			}
		})
	}
}

type pacingDuplexFrontend struct {
	client      *http.Client
	base        string
	connections *atomic.Int64
	close       func()
}

func TestDownloadPacingHTTP2PostDuplexAndSibling(t *testing.T) {
	start := func(handler http.Handler) pacingDuplexFrontend {
		var connections atomic.Int64
		server := httptest.NewUnstartedServer(handler)
		server.EnableHTTP2 = true
		server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
			connections.Add(1)
			return reqdeadline.ConnContext(ctx, conn)
		}
		server.StartTLS()
		client := server.Client()
		client.Timeout = 10 * time.Second
		transport := client.Transport.(*http.Transport)
		transport.MaxConnsPerHost = 1
		transport.DisableCompression = true
		return pacingDuplexFrontend{client: client, base: server.URL, connections: &connections, close: server.Close}
	}
	testDownloadPacingPostDuplexAndSibling(t, 2, start)
	testDownloadPacingPostCancellation(t, 2, start)
	testDownloadPacingPostAdmissionRefusalMultiplex(t, 2, start)
	testDownloadPacingPostCappedAdmission(t, 2, start)
}

func TestDownloadPacingHTTP1PostCappedAdmission(t *testing.T) {
	testDownloadPacingPostCappedAdmission(t, 1, func(handler http.Handler) pacingDuplexFrontend {
		s := httptest.NewUnstartedServer(handler)
		s.Config.ConnContext = reqdeadline.ConnContext
		s.Start()
		transport := &http.Transport{DisableCompression: true}
		return pacingDuplexFrontend{client: &http.Client{Transport: transport, Timeout: 10 * time.Second}, base: s.URL, close: func() {
			transport.CloseIdleConnections()
			s.Close()
		}}
	})
}

func testDownloadPacingPostCappedAdmission(t *testing.T, protocol int, start func(http.Handler) pacingDuplexFrontend) {
	t.Helper()
	t.Run("capped-admission", func(t *testing.T) {
		const limit, offered, size = 16, 200, 65536
		release := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(release) })
		var active, peak, calls atomic.Int64
		entered := make(chan struct{}, limit)
		payload := strings.Repeat("x", size)
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/tiny" {
				_, _ = io.WriteString(w, "ok\n")
				return
			}
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
			}
			calls.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, payload)
		}))
		defer backend.Close()
		f, cleanup := minimalFactory(t)
		defer cleanup()
		manager, err := downloadbudget.NewManager(1024, 1024)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		policy := &downloadbudget.Policy{Rate: 262144, Burst: 65536}
		publication, err := manager.PreparePublication(context.Background(), policy)
		if err != nil {
			t.Fatal(err)
		}
		publication.Commit()
		publication.Release()
		f.DownloadBudget = manager
		cfg := config.ProxyTarget("http://exporter", ":0")
		cfg.Upstreams = []config.UpstreamConfig{{
			Name: "exporter", Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(backend.URL, "http://")}},
			Resilience: &config.ResilienceConfig{MaxActiveRequests: limit},
		}}
		cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
		cfg.Servers[0].Locations[0].DownloadPacingPost = true
		cfg.Servers[0].Locations = append([]config.LocationConfig{{
			Match: config.MatchConfig{Type: "exact", Path: "/tiny"}, ProxyPass: backend.URL,
		}}, cfg.Servers[0].Locations...)
		handlers, _, err := f.Build(context.Background(), cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		frontend := start(handlers[":0"])
		defer frontend.close()
		defer releaseOnce.Do(func() { close(release) })
		type result struct {
			status int
			err    error
			body   string
		}
		results := make(chan result, offered)
		fire := make(chan struct{})
		for range offered {
			go func() {
				<-fire
				response, err := frontend.client.Post(frontend.base+"/export", "text/plain", strings.NewReader("export"))
				if err != nil {
					results <- result{err: err}
					return
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if response.ProtoMajor != protocol {
					err = fmt.Errorf("protocol=%d, want %d", response.ProtoMajor, protocol)
				}
				results <- result{response.StatusCode, err, string(body)}
			}()
		}
		close(fire)
		for range limit {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("origin did not fill finite admission slots")
			}
		}
		var refusedBytes uint64
		for range offered - limit {
			select {
			case res := <-results:
				if res.err != nil || res.status != http.StatusServiceUnavailable {
					t.Fatalf("upstream saturation response=%+v", res)
				}
				refusedBytes += uint64(len(res.body))
			case <-time.After(5 * time.Second):
				t.Fatal("excess POSTs did not refuse while origin was held")
			}
		}
		refusals := 0
		for _, entry := range f.AccessLogTail.Snapshot(0) {
			if entry.Status == http.StatusServiceUnavailable && entry.UpstreamReason != "" && entry.PacingReason == "" {
				refusals++
			}
		}
		if refusals != offered-limit || f.Metrics.DownloadPostAdmissionRefusalCount() != 0 {
			t.Fatalf("upstream refusals=%d pacing refusals=%d", refusals, f.Metrics.DownloadPostAdmissionRefusalCount())
		}
		releaseOnce.Do(func() { close(release) })
		var maxWaiters int
		var maxReserved int64
		sampleDone, sampled := make(chan struct{}), make(chan struct{})
		var stopSampling sync.Once
		stopSample := func() { stopSampling.Do(func() { close(sampleDone); <-sampled }) }
		defer stopSample()
		go func() {
			defer close(sampled)
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				snapshot := manager.Current().Snapshot()
				maxWaiters = max(maxWaiters, snapshot.Waiters)
				maxReserved = max(maxReserved, snapshot.ReservedBytes)
				select {
				case <-sampleDone:
					return
				case <-ticker.C:
				}
			}
		}()
		startTiny := time.Now()
		tiny, err := frontend.client.Get(frontend.base + "/tiny")
		if err != nil {
			t.Fatal(err)
		}
		tinyBody, err := io.ReadAll(tiny.Body)
		_ = tiny.Body.Close()
		tinyLatency := time.Since(startTiny)
		if err != nil || tiny.StatusCode != http.StatusOK || string(tinyBody) != "ok\n" || tinyLatency > time.Second {
			t.Fatalf("ordinary response: status=%d latency=%v body=%q error=%v", tiny.StatusCode, tinyLatency, tinyBody, err)
		}
		for range limit {
			res := <-results
			if res.err != nil || res.status != http.StatusOK || res.body != payload {
				t.Fatalf("admitted response=%d bytes=%d error=%v", res.status, len(res.body), res.err)
			}
		}
		stopSample()
		snapshot := manager.Current().Snapshot()
		if peak.Load() != limit || calls.Load() != limit || snapshot.ChargedBytes != limit*size+3+refusedBytes ||
			snapshot.Outstanding != 0 || snapshot.Waiters != 0 || snapshot.Waits == 0 || maxWaiters > limit+1 {
			t.Fatalf("origin peak=%d calls=%d maxWaiters=%d budget=%+v", peak.Load(), calls.Load(), maxWaiters, snapshot)
		}
		t.Logf("HTTP/%d: admitted=%d refused=%d peak_origin=%d waiter_peak=%d reserved_peak_bytes=%d small_response=%v charged=%d",
			protocol, limit, offered-limit, peak.Load(), maxWaiters, maxReserved, tinyLatency, snapshot.ChargedBytes)
	})
}

func testDownloadPacingPostAdmissionRefusalMultiplex(t *testing.T, protocol int, start func(http.Handler) pacingDuplexFrontend) {
	t.Helper()
	t.Run("admission-refusal", func(t *testing.T) {
		var postCalls atomic.Int64
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				postCalls.Add(1)
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer backend.Close()
		f, cleanup := minimalFactory(t)
		defer cleanup()
		manager, err := downloadbudget.NewManager(8, 8)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		policy := &downloadbudget.Policy{Rate: 1, Burst: 65536}
		publication, err := manager.PreparePublication(context.Background(), policy)
		if err != nil {
			t.Fatal(err)
		}
		publication.Commit()
		publication.Release()
		grant, err := manager.Current().Acquire(context.Background(), policy.Burst)
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Settle(policy.Burst); err != nil {
			t.Fatal(err)
		}
		f.DownloadBudget = manager
		cfg := config.ProxyTarget(backend.URL, ":0")
		cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
		cfg.Compression = config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip"}, Types: []string{"text/*"}}
		cfg.Servers[0].Locations[0].DownloadPacingPost = true
		handlers, _, err := f.Build(context.Background(), cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		frontend := start(handlers[":0"])
		defer frontend.close()
		req, err := http.NewRequest(http.MethodPost, frontend.base+"/export", strings.NewReader("export"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept-Encoding", "gzip")
		response, err := frontend.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.ProtoMajor != protocol || response.StatusCode != http.StatusTooManyRequests ||
			response.Header.Get("Retry-After") != "1" || len(body) != 0 || postCalls.Load() != 0 {
			t.Fatalf("refusal: protocol=%s status=%d headers=%v body=%q backend calls=%d error=%v",
				response.Proto, response.StatusCode, response.Header, body, postCalls.Load(), err)
		}
		sibling, err := frontend.client.Get(frontend.base + "/sibling")
		if err != nil {
			t.Fatal(err)
		}
		_ = sibling.Body.Close()
		snapshot := manager.Current().Snapshot()
		if sibling.ProtoMajor != protocol || sibling.StatusCode != http.StatusNoContent ||
			frontend.connections.Load() != 1 || snapshot.ChargedBytes != uint64(policy.Burst) ||
			snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
			t.Fatalf("sibling status=%d protocol=%s connections=%d snapshot=%+v",
				sibling.StatusCode, sibling.Proto, frontend.connections.Load(), snapshot)
		}
	})
}

func testDownloadPacingPostDuplexAndSibling(t *testing.T, protocol int, start func(http.Handler) pacingDuplexFrontend) {
	t.Helper()
	for _, fixedLength := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixed-length=%t", fixedLength), func(t *testing.T) {
			const chunkSize = 16 << 10
			input := bytes.Repeat([]byte("u"), 8*chunkSize)
			output := bytes.Repeat([]byte("d"), 8*chunkSize)
			inputHash := sha256.Sum256(input)
			started := make(chan struct{})
			received := make(chan error, 1)
			readDone := make(chan struct{})
			var calls atomic.Int64
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, "ok")
					return
				}
				if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
					t.Errorf("backend full duplex: %v", err)
					return
				}
				go func() {
					hash := sha256.New()
					buffer := make([]byte, chunkSize)
					n, err := r.Body.Read(buffer)
					if n > 0 {
						_, _ = hash.Write(buffer[:n])
					}
					close(started)
					if err == nil {
						_, err = io.Copy(hash, r.Body)
					}
					if errors.Is(err, io.EOF) {
						err = nil
					}
					if err == nil && !bytes.Equal(hash.Sum(nil), inputHash[:]) {
						err = errors.New("backend received a different request body")
					}
					received <- err
					close(readDone)
				}()
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Trailer", "X-Export-Result")
				w.WriteHeader(http.StatusAccepted)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("backend flush: %v", err)
					return
				}
				_, _ = w.Write(output)
				w.Header().Set("X-Export-Result", "complete")
				<-readDone
			}))
			defer backend.Close()
			f, cleanup := minimalFactory(t)
			defer cleanup()
			manager, err := downloadbudget.NewManager(8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: 128 << 10, Burst: 65536}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget(backend.URL, ":0")
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
			cfg.Servers[0].Locations[0].DownloadPacingPost = true
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			frontend := start(handlers[":0"])
			defer frontend.close()

			reader, writer := io.Pipe()
			resume, finish := make(chan struct{}), make(chan struct{})
			var resumeOnce, finishOnce sync.Once
			defer func() {
				resumeOnce.Do(func() { close(resume) })
				finishOnce.Do(func() { close(finish) })
				_ = writer.CloseWithError(context.Canceled)
			}()
			wroteSecond := make(chan struct{})
			sent := make(chan error, 1)
			go func() {
				_, err := writer.Write(input[:chunkSize])
				if err == nil {
					<-resume
					_, err = writer.Write(input[chunkSize : 2*chunkSize])
					close(wroteSecond)
				}
				if err == nil {
					<-finish
					_, err = writer.Write(input[2*chunkSize:])
				}
				sent <- errors.Join(err, writer.Close())
			}()
			req, err := http.NewRequest(http.MethodPost, frontend.base+"/export", reader)
			if err != nil {
				t.Fatal(err)
			}
			if fixedLength {
				req.ContentLength = int64(len(input))
			}
			begin := time.Now()
			resp, err := frontend.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.ProtoMajor != protocol || resp.StatusCode != http.StatusAccepted {
				t.Fatalf("early response: protocol=%s status=%d", resp.Proto, resp.StatusCode)
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("backend did not start reading the request")
			}
			resumeOnce.Do(func() { close(resume) })
			select {
			case <-wroteSecond:
			case <-time.After(3 * time.Second):
				t.Fatal("client could not continue uploading after the early response")
			}
			select {
			case err := <-sent:
				t.Fatalf("upload ended before the sibling request: %v", err)
			default:
			}
			first := make([]byte, 4096)
			if _, err := io.ReadFull(resp.Body, first); err != nil {
				t.Fatal(err)
			}
			sibling, err := frontend.client.Get(frontend.base + "/sibling")
			if err != nil {
				t.Fatal(err)
			}
			siblingBody, err := io.ReadAll(sibling.Body)
			_ = sibling.Body.Close()
			if err != nil || sibling.ProtoMajor != protocol || sibling.StatusCode != http.StatusOK || string(siblingBody) != "ok" {
				t.Fatalf("sibling: protocol=%s status=%d body=%q error=%v", sibling.Proto, sibling.StatusCode, siblingBody, err)
			}
			if frontend.connections.Load() != 1 {
				t.Fatalf("sibling used %d connections, want one", frontend.connections.Load())
			}
			finishOnce.Do(func() { close(finish) })
			if err := <-sent; err != nil {
				t.Fatalf("upload: %v", err)
			}
			if err := <-received; err != nil {
				t.Fatalf("backend request body: %v", err)
			}
			rest, err := io.ReadAll(resp.Body)
			if err != nil || !bytes.Equal(append(first, rest...), output) ||
				resp.Trailer.Get("X-Export-Result") != "complete" {
				t.Fatalf("response length=%d trailer=%v error=%v", len(first)+len(rest), resp.Trailer, err)
			}
			if calls.Load() != 2 {
				t.Fatalf("backend calls=%d, want one POST and one GET", calls.Load())
			}
			snapshot := manager.Current().Snapshot()
			allowance := policy.Burst + int64(float64(policy.Rate)*time.Since(begin).Seconds()) - int64(len(output)) - 2
			if snapshot.Waits == 0 || snapshot.AvailableBytes > max(allowance, 0)+1024 {
				t.Fatalf("POST and sibling did not share the byte budget: allowance=%d snapshot=%+v", allowance, snapshot)
			}
			if snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
				t.Fatalf("leaked pacing state: %+v", snapshot)
			}
		})
	}
}

func testDownloadPacingPostCancellation(t *testing.T, protocol int, start func(http.Handler) pacingDuplexFrontend) {
	t.Helper()
	for _, mode := range []string{"request-context", "response-body"} {
		t.Run("cancel-"+mode, func(t *testing.T) {
			backendDone := make(chan struct{})
			var calls atomic.Int64
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, "ok")
					return
				}
				if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
					t.Errorf("backend full duplex: %v", err)
					return
				}
				first := make([]byte, 4096)
				if _, err := r.Body.Read(first); err != nil {
					t.Errorf("backend first request read: %v", err)
					return
				}
				go func() { _, _ = io.Copy(io.Discard, r.Body) }()
				w.WriteHeader(http.StatusAccepted)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("backend flush: %v", err)
					return
				}
				<-r.Context().Done()
				close(backendDone)
			}))
			defer backend.Close()
			f, cleanup := minimalFactory(t)
			defer cleanup()
			manager, err := downloadbudget.NewManager(8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: 128 << 10, Burst: 65536}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget("http://exporter", ":0")
			cfg.Upstreams = []config.UpstreamConfig{{
				Name: "exporter", Strategy: "round_robin",
				Servers:  []config.UpstreamServer{{Address: backend.Listener.Addr().String(), Weight: 1}},
				MaxFails: 1, FailTimeout: config.Duration(10 * time.Second),
			}}
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
			cfg.Servers[0].Locations[0].DownloadPacingPost = true
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			frontCanceled := make(chan struct{})
			frontend := start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					go func() {
						<-r.Context().Done()
						close(frontCanceled)
					}()
				}
				handlers[":0"].ServeHTTP(w, r)
			}))
			defer frontend.close()
			reader, writer := io.Pipe()
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer func() {
				releaseOnce.Do(func() { close(release) })
				_ = writer.CloseWithError(context.Canceled)
			}()
			go func() {
				_, _ = writer.Write(bytes.Repeat([]byte("u"), 16<<10))
				<-release
				_ = writer.Close()
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, frontend.base+"/export", reader)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := frontend.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.ProtoMajor != protocol || resp.StatusCode != http.StatusAccepted {
				_ = resp.Body.Close()
				t.Fatalf("early response: protocol=%s status=%d", resp.Proto, resp.StatusCode)
			}
			if mode == "request-context" {
				cancel()
				// Wake the client transport's blocked request-body reader.
				_ = writer.CloseWithError(context.Canceled)
			} else if err := resp.Body.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-frontCanceled:
			case <-time.After(3 * time.Second):
				t.Fatal("cancellation did not reach the frontend")
			}
			select {
			case <-backendDone:
			case <-time.After(3 * time.Second):
				t.Fatal("cancellation did not reach the backend")
			}
			_ = resp.Body.Close()
			releaseOnce.Do(func() { close(release) })
			sibling, err := frontend.client.Get(frontend.base + "/sibling")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(sibling.Body)
			_ = sibling.Body.Close()
			if err != nil || sibling.ProtoMajor != protocol || sibling.StatusCode != http.StatusOK || string(body) != "ok" {
				t.Fatalf("sibling after cancellation: protocol=%s status=%d body=%q error=%v pools=%+v",
					sibling.Proto, sibling.StatusCode, body, err, f.PoolReg.Snapshot())
			}
			if frontend.connections.Load() != 1 || calls.Load() != 2 {
				t.Fatalf("connections=%d backend calls=%d, want one connection and one POST plus one GET",
					frontend.connections.Load(), calls.Load())
			}
		})
	}
}

func TestDownloadPacingFactoryHTTP1WebSocket(t *testing.T) {
	t.Run("flat", func(t *testing.T) { testDownloadPacingFactoryHTTP1WebSocket(t, false) })
	t.Run("unbound with named pools", func(t *testing.T) { testDownloadPacingFactoryHTTP1WebSocket(t, true) })
}

func testDownloadPacingFactoryHTTP1WebSocket(t *testing.T, named bool) {
	t.Helper()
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
	policy := downloadbudget.Policy{Rate: 1, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), &policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	snapshot := manager.Current().Snapshot
	if named {
		f.DownloadSubpools = pacingTestSubpoolManager(t)
		cfg.DownloadPacing = &config.DownloadPacingConfig{
			Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst,
			Subpools: map[string]config.PacingSubpoolConfig{
				"unused": {RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst},
			},
		}
		if err := f.DownloadSubpools.Configure(policy, []downloadbudget.SubpoolPolicy{{Name: "unused", Policy: policy}}); err != nil {
			t.Fatal(err)
		}
		snapshot = f.DownloadSubpools.Snapshot
	}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if named {
			budget, lease, err := manager.SelectScopedWith(nil, r.URL.Path)
			if err != nil {
				t.Errorf("select handshake scope: %v", err)
				return
			}
			defer lease.Done()
			r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease}))
		}
		handlers[":0"].ServeHTTP(w, r)
	}))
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
	before := snapshot().ChargedBytes
	if before != uint64(len(refusal)) {
		t.Fatalf("refused handshake body charged %d bytes, want %d", before, len(refusal))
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
	if got := snapshot().Transfers; got != 0 {
		t.Fatalf("established tunnel holds %d pacing transfer slots", got)
	}
	if named {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		affected := func(scope any) bool { return scope == "/" }
		pub, err := manager.PrepareScopedPublication(ctx, nil, affected, affected)
		if err != nil {
			t.Fatalf("established HTTP/1 tunnel blocked scoped publication: %v", err)
		}
		pub.Commit()
		pub.Release()
	}
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 5)
	if _, err := io.ReadFull(reader, data); err != nil || string(data) != "world" {
		t.Fatalf("tunnel output %q: %v", data, err)
	}
	if after := snapshot().ChargedBytes; after != before {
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
	}), factory.globalChain(policy, nil, middleware.NewAccessSinkSet(sink))...)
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
	}), factory.globalChain(policy, nil, middleware.NewAccessSinkSet(sink))...)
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

func TestDownloadPacingFenceBoundsHTTP1RequestCleanup(t *testing.T) {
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
		t.Error("transition refusal reached the handler")
	}), factory.globalChain(policy, nil, middleware.NewAccessSinkSet(sink))...)
	frontend := httptest.NewUnstartedServer(handler)
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()
	for _, framing := range []string{
		"Content-Length: 8\r\n",
		"Transfer-Encoding: chunked\r\n",
		"Content-Length: 8\r\nExpect: 100-continue\r\n",
	} {
		conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\n%s\r\n", framing); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		_ = conn.Close()
		if readErr != nil || response.StatusCode != http.StatusServiceUnavailable || !response.Close {
			t.Fatalf("framing %q: status=%d close=%t error=%v", framing, response.StatusCode, response.Close, readErr)
		}
	}
	if len(sink.records) != 3 {
		t.Fatalf("transition access records = %+v", sink.records)
	}
	for _, record := range sink.records {
		if record.Status != http.StatusServiceUnavailable || record.PacingReason != "download_transition" {
			t.Fatalf("transition access record = %+v", record)
		}
	}
}

func TestRevokedDownloadSelectionBoundsHTTP1RequestCleanup(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	cfg := config.ProxyTarget("http://127.0.0.1:1", ":0")
	handlers, _, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	_, lease, err := manager.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	affected := func(scope any) bool { return scope == "affected" }
	guard, err := manager.PrepareScopedPublication(t.Context(), nil, affected, affected)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	frontend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Lease: lease})
		handlers[":0"].ServeHTTP(w, r.WithContext(ctx))
	}))
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()
	conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 8\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusServiceUnavailable || !res.Close || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("revoked lease response: status=%d close=%t retry=%q", res.StatusCode, res.Close, res.Header.Get("Retry-After"))
	}
}

func TestDownloadPacingFenceAbortsWhenRequestCleanupCannotBeBounded(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	factory.DownloadBudget = manager
	policy, err := clientaddr.NewPolicy(nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	sink := &recordingSink{}
	handler := middleware.Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("transition refusal reached the handler")
	}), factory.globalChain(policy, nil, middleware.NewAccessSinkSet(sink))...)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("unread body"))
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(rr, req)
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("panic = %v, want http.ErrAbortHandler", recovered)
	}
	if len(sink.records) != 1 || sink.records[0].Status != 0 ||
		sink.records[0].PacingReason != "download_unsupported_deadline" {
		t.Fatalf("access records = %+v", sink.records)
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
	var tlsBackendConnections atomic.Int64
	tlsBackend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secure")
	}))
	tlsBackend.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			tlsBackendConnections.Add(1)
		}
	}
	tlsBackend.StartTLS()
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
	if tlsBackendConnections.Load() != 1 {
		t.Fatalf("tuning replaced the established upstream TLS connection: %d connections", tlsBackendConnections.Load())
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
				handler = downloadPacingFence(manager, nil, nil)(next)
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
