// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestDownloadPacingFactoryHTTP3(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("q", 2048)
	if err := os.WriteFile(filepath.Join(root, "file"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}

	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	f.DownloadBudget = manager
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 65536}); err != nil {
		guard.Release()
		t.Fatal(err)
	}
	guard.Release()
	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Servers[0].Locations = []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: root}}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http3.Server{TLSConfig: certs.TLS, Handler: handlers[":0"]}
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(packet) }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(), DisableCompression: true}
	defer func() {
		_ = transport.Close()
		_ = s.Close()
		<-done
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String() + "/file")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.ProtoMajor != 3 || response.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("HTTP/3 response: %s %d, bytes %d, error %v", response.Proto, response.StatusCode, len(got), err)
	}
	if available := manager.Current().Snapshot().AvailableBytes; available > 65536-int64(len(body))+2 {
		t.Fatalf("HTTP/3 body was not charged: %d bytes available", available)
	}
}

func TestDownloadPacingHTTP3PostDuplexAndSibling(t *testing.T) {
	start := func(handler http.Handler) pacingDuplexFrontend {
		certs := httptest.NewTLSServer(http.NotFoundHandler())
		packet, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			certs.Close()
			t.Fatal(err)
		}
		var connections atomic.Int64
		server := &http3.Server{
			TLSConfig: certs.TLS,
			Handler:   handler,
			ConnContext: func(ctx context.Context, _ *quic.Conn) context.Context {
				connections.Add(1)
				return ctx
			},
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = server.Serve(packet) }()
		transport := &http3.Transport{
			TLSClientConfig:    certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
			DisableCompression: true,
		}
		return pacingDuplexFrontend{
			client: &http.Client{Transport: transport, Timeout: 10 * time.Second},
			base:   "https://" + packet.LocalAddr().String(), connections: &connections,
			close: func() {
				_ = transport.Close()
				_ = server.Close()
				<-done
				_ = packet.Close()
				certs.Close()
			},
		}
	}
	testDownloadPacingPostDuplexAndSibling(t, 3, start)
	testDownloadPacingPostCancellation(t, 3, start)
	testDownloadPacingPostAdmissionRefusalMultiplex(t, 3, start)
	testDownloadPacingPostCappedAdmission(t, 3, start)
}

func TestDownloadPacingHTTP3PostRouteClientCertificateTLS(t *testing.T) {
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
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	frontend := &http3.Server{
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequestClientCert},
		Handler:   handlers[":0"],
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = frontend.Serve(packet) }()
	defer func() {
		_ = frontend.Close()
		<-done
		_ = packet.Close()
	}()
	for _, tt := range []struct {
		name string
		cert *tls.Certificate
		want int
	}{
		{"missing", nil, http.StatusForbidden},
		{"untrusted", &invalidCert, http.StatusForbidden},
		{"trusted", &validCert, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tlsConfig := &tls.Config{RootCAs: roots, ServerName: "app.example.test"}
			if tt.cert != nil {
				tlsConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
					return tt.cert, nil
				}
			}
			transport := &http3.Transport{TLSClientConfig: tlsConfig}
			defer transport.Close()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			response, err := client.Post("https://"+packet.LocalAddr().String(), "text/plain", strings.NewReader("request"))
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.ProtoMajor != 3 || response.StatusCode != tt.want {
				t.Fatalf("protocol=%s status=%d body=%q error=%v", response.Proto, response.StatusCode, body, readErr)
			}
		})
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("backend calls=%d, want one trusted request", got)
	}
	if refusals := f.Metrics.DownloadPostAdmissionRefusalCount(); refusals != 0 {
		t.Fatalf("certificate denial was misattributed to pacing admission: %d", refusals)
	}
}

type pacingAcceptance struct {
	mu    sync.Mutex
	bytes int64
	last  time.Time
}

type pacingAcceptanceWriter struct {
	http.ResponseWriter
	acceptance *pacingAcceptance
}

type pacingAcceptanceHandler struct {
	next       http.Handler
	acceptance *pacingAcceptance
}

func (h *pacingAcceptanceHandler) Unwrap() http.Handler { return h.next }

func (h *pacingAcceptanceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || (r.Method == http.MethodPost && r.URL.Path == "/export") {
		w = &pacingAcceptanceWriter{ResponseWriter: w, acceptance: h.acceptance}
	}
	h.next.ServeHTTP(w, r)
}

func (w *pacingAcceptanceWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *pacingAcceptanceWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *pacingAcceptanceWriter) Flush() { _ = w.FlushError() }

func (w *pacingAcceptanceWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.acceptance.mu.Lock()
		w.acceptance.bytes += int64(n)
		w.acceptance.last = time.Now()
		w.acceptance.mu.Unlock()
	}
	return n, err
}

func TestDownloadPacingConcurrentTuningHTTP123(t *testing.T) {
	longBody := bytes.Repeat([]byte("l"), 256<<10)
	shortBody := bytes.Repeat([]byte("s"), 1024)
	exportStarted, exportRelease := make(chan struct{}, 3), make(chan struct{})
	var exportReleaseOnce sync.Once
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/control" {
			_, _ = io.WriteString(w, "control")
			return
		}
		if r.Method == http.MethodPost {
			exportStarted <- struct{}{}
			<-exportRelease
		}
		_, _ = w.Write(longBody)
	}))
	defer backend.Close()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "static"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "static", "long.bin"), longBody, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "static", "short.bin"), shortBody, 0600); err != nil {
		t.Fatal(err)
	}
	_, cert, key, roots, _, _ := generateTestPKI(t, t.TempDir())
	addr := freePort(t)
	cfg := config.ProxyTarget(backend.URL, addr)
	cfg.Global.ShutdownTimeout = config.Duration(500 * time.Millisecond)
	cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: cert, Key: key}
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "prefix", Path: "/static/"}, Root: root,
	}, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/export"}, ProxyPass: backend.URL, DownloadPacingPost: true,
	})
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(t.TempDir(), "jul.toml")
	write := func(c *config.Config) [32]byte {
		t.Helper()
		raw, err := config.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sourcePath, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(raw)
	}
	write(cfg)
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(64, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	var acceptance pacingAcceptance
	prepare := func(ctx context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		handlers, gen, commit, abort, err := factory.Prepare(ctx, c)
		if err != nil {
			return nil, 0, nil, nil, err
		}
		for addr, handler := range handlers {
			handlers[addr] = &pacingAcceptanceHandler{next: handler, acceptance: &acceptance}
		}
		return handlers, gen, commit, abort, nil
	}
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, prepare, config.NewTOMLSource(sourcePath),
		func(_ context.Context, c *config.Config) error { return config.Validate(c) })
	live.DownloadBudget = manager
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
			t.Error("server did not stop")
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	h1 := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "app.example.test", NextProtos: []string{"http/1.1"}}, DisableCompression: true}
	h2 := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "app.example.test"}, ForceAttemptHTTP2: true, DisableCompression: true}
	h3 := &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "app.example.test"}, DisableCompression: true}
	defer h1.CloseIdleConnections()
	defer h2.CloseIdleConnections()
	defer h3.Close()
	clients := []*http.Client{{Transport: h1, Timeout: 20 * time.Second}, {Transport: h2, Timeout: 20 * time.Second}, {Transport: h3, Timeout: 20 * time.Second}}
	var controls atomic.Int64
	results := make(chan error, 12)
	var workers sync.WaitGroup
	defer func() {
		exportReleaseOnce.Do(func() { close(exportRelease) })
		workers.Wait()
	}()
	doRequest := func(client *http.Client, proto int, method, path string, want []byte) error {
		req, err := http.NewRequest(method, "https://"+addr+path, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.ProtoMajor != proto || response.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
			return fmt.Errorf("%s %s: HTTP/%d status %d, bytes %d, error %v", method, path, response.ProtoMajor, response.StatusCode, len(body), readErr)
		}
		return nil
	}
	budget := manager.Current()
	if budget == nil || budget.Snapshot().ReservedBytes != 0 {
		t.Fatal("expected an active budget with no grants before the workload")
	}
	start := time.Now()
	for i, client := range clients {
		proto := i + 1
		workers.Add(1)
		go func() {
			defer workers.Done()
			results <- doRequest(client, proto, http.MethodPost, "/export", longBody)
		}()
	}
	for range clients {
		select {
		case <-exportStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("POST export did not pass initial pacing admission")
		}
	}
	for i, client := range clients {
		proto := i + 1
		path := "/proxy"
		if i == 0 {
			path = "/static/long.bin"
		}
		workers.Add(3)
		go func() {
			defer workers.Done()
			results <- doRequest(client, proto, http.MethodGet, path, longBody)
		}()
		go func() {
			defer workers.Done()
			for j := 0; j < 4; j++ {
				if err := doRequest(client, proto, http.MethodGet, "/static/short.bin", shortBody); err != nil {
					results <- err
					return
				}
			}
			results <- nil
		}()
		go func() {
			defer workers.Done()
			for j := 0; j < 12; j++ {
				if err := doRequest(client, proto, http.MethodPost, "/control", []byte("control")); err != nil {
					results <- err
					return
				}
				controls.Add(1)
				time.Sleep(50 * time.Millisecond)
			}
			results <- nil
		}()
	}
	exportReleaseOnce.Do(func() { close(exportRelease) })
	deadline := time.Now().Add(5 * time.Second)
	for budget.Snapshot().Waiters == 0 {
		if time.Now().After(deadline) {
			t.Fatal("downloads did not enter the shared budget queue")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 8; i++ {
		next, err := cfg.Clone()
		if err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			next.DownloadPacing.RateBytesPerSecond = 196608
			next.DownloadPacing.BurstBytes = 131072
		} else {
			next.DownloadPacing.RateBytesPerSecond = 262144
			next.DownloadPacing.BurstBytes = 65536
		}
		candidate, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(next), Result: result}
		select {
		case got := <-result:
			if !got.Published || got.Outcome != server.ReloadAppliedLive || manager.Current() != budget {
				t.Fatalf("tuning %d: %+v", i, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("tuning %d timed out", i)
		}
		cfg = next
		time.Sleep(50 * time.Millisecond)
	}
	if controls.Load() == 0 {
		t.Fatal("unrelated traffic made no progress during tuning")
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Error(err)
		}
	}
	if controls.Load() != 36 {
		t.Fatalf("completed %d/36 unrelated controls", controls.Load())
	}
	acceptance.mu.Lock()
	accepted, last := acceptance.bytes, acceptance.last
	acceptance.mu.Unlock()
	want := int64(6*len(longBody) + 12*len(shortBody))
	if accepted != want {
		t.Fatalf("accepted %d bytes, want %d", accepted, want)
	}
	// No grant existed at start. The largest configured rate therefore bounds
	// all credit earned during this run, including subsequently held grants.
	allowed := int64(65536) + int64(262144*last.Sub(start).Seconds()) + 1024
	if accepted > allowed {
		t.Fatalf("accepted %d bytes in %s, exceeding conservative budget envelope %d", accepted, last.Sub(start), allowed)
	}
	deadline = time.Now().Add(time.Second)
	for {
		snapshot := budget.Snapshot()
		if snapshot.ChargedBytes == uint64(want) && snapshot.Waiters == 0 && snapshot.Outstanding == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET/POST accounting did not settle to %d bytes: %+v", want, snapshot)
		}
		time.Sleep(time.Millisecond)
	}
}
