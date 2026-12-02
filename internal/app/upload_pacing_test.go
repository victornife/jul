// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

// uploadPacingFrontend builds the real factory chain for one opted-in proxy
// route and performs the serving boundary's upload selection.
func uploadPacingFrontend(t *testing.T, backendURL string, policy *config.UploadPacingConfig, mutate ...func(*config.Config)) (*HandlerFactory, *downloadbudget.Manager, *httptest.Server) {
	t.Helper()
	f, manager, h := uploadPacingHandler(t, backendURL, policy, mutate...)
	frontend := httptest.NewUnstartedServer(h)
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	t.Cleanup(frontend.Close)
	return f, manager, frontend
}

func enabledPacingManager(t *testing.T, rate, burst int64) *downloadbudget.Manager {
	t.Helper()
	manager, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	publication, err := manager.PreparePublication(context.Background(), &downloadbudget.Policy{Rate: rate, Burst: burst})
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	return manager
}

// uploadPacingHandler is the serving boundary for any protocol: it pins the
// upload selection and installs the per-request deadline owner.
func uploadPacingHandler(t *testing.T, backendURL string, policy *config.UploadPacingConfig, mutate ...func(*config.Config)) (*HandlerFactory, *downloadbudget.Manager, http.Handler) {
	t.Helper()
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	cfg := config.ProxyTarget(backendURL, ":0")
	cfg.UploadPacing = policy
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"}
	for _, m := range mutate {
		m(cfg)
	}
	// Like the server, the manager is enabled only when the policy is.
	var manager *downloadbudget.Manager
	if cfg.UploadPacing != nil && cfg.UploadPacing.Enabled {
		manager = enabledPacingManager(t, cfg.UploadPacing.RateBytesPerSecond, cfg.UploadPacing.BurstBytes)
	} else {
		var err error
		if manager, err = downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(manager.Close)
	}
	f.UploadBudget = manager
	if cfg.DownloadPacing != nil && cfg.DownloadPacing.Enabled {
		f.DownloadBudget = enabledPacingManager(t, cfg.DownloadPacing.RateBytesPerSecond, cfg.DownloadPacing.BurstBytes)
	}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	h := handlers[":0"]
	return f, manager, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		budget, lease, err := manager.SelectTrackedWith(func() {})
		if lease != nil {
			defer lease.Done()
		}
		ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		h.ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
	})
}

// drainUploadBucket takes the whole burst so the next admission has to wait.
func drainUploadBucket(t *testing.T, manager *downloadbudget.Manager, burst int64) {
	t.Helper()
	grant, err := manager.Current().Acquire(context.Background(), burst)
	if err != nil {
		t.Fatal(err)
	}
	_ = grant.Settle(grant.Size())
}

// An origin that answers mid-upload reaches a slow HTTP/1.1 client at once,
// and the response completes while the client is still uploading: the
// unread body is ended boundedly, with upload pacing alone or with both
// pacing directions on.
func TestUploadPacingHTTP1EarlyUpstreamRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		dual bool
	}{{"upload_only", false}, {"dual_paced", true}} {
		t.Run(tc.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).EnableFullDuplex()
				_, _ = io.ReadFull(r.Body, make([]byte, 1024))
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, "rejected")
			}))
			defer backend.Close()
			_, manager, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
				Enabled: true, RateBytesPerSecond: 8 << 10, BurstBytes: 64 << 10,
			}, func(c *config.Config) {
				if tc.dual {
					c.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 64 << 10}
					c.Servers[0].Locations[0].DownloadPacingPost = true
				}
			})
			conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, "POST /import HTTP/1.1\r\nHost: test\r\nContent-Length: 1000000\r\n\r\n"+strings.Repeat("x", 4096)); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_ = conn.SetReadDeadline(start.Add(time.Second))
			reader := bufio.NewReader(conn)
			resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatalf("origin refusal not delivered within 1s: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("response did not complete within 1s: %v (body %q)", err, body)
			}
			if resp.StatusCode != http.StatusUnprocessableEntity || string(body) != "rejected" {
				t.Fatalf("status=%d body=%q", resp.StatusCode, body)
			}
			// The unread remainder is not drained at the client's pace.
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			if _, err := reader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("connection was not closed after the early response: %v", err)
			}
			waitUploadSlotsFree(t, manager)
		})
	}
}

// waitUploadSlotsFree fails unless every transfer slot is returned.
func waitUploadSlotsFree(t *testing.T, manager *downloadbudget.Manager) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for manager.Current().Snapshot().Transfers != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("transfer slots still held: %d", manager.Current().Snapshot().Transfers)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUploadPacingFactoryProxyChargesBodyOnce(t *testing.T) {
	payload := bytes.Repeat([]byte("u"), 200_000)
	var received atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		received.Store(n)
		w.WriteHeader(http.StatusCreated)
	}))
	defer backend.Close()
	f, manager, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1 << 30, BurstBytes: 16 << 20,
	})
	req, _ := http.NewRequest(http.MethodPut, frontend.URL+"/object", bytes.NewReader(payload))
	resp, err := frontend.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || received.Load() != int64(len(payload)) {
		t.Fatalf("status=%d received=%d log=%+v", resp.StatusCode, received.Load(), f.AccessLogTail.Snapshot(0))
	}
	if charged := manager.Current().Snapshot().ChargedBytes; charged < uint64(len(payload)) || charged > uint64(len(payload))+1 {
		t.Fatalf("charged %d bytes for a %d byte body", charged, len(payload))
	}
	// Unlisted methods are not paced.
	before := manager.Current().Snapshot().ChargedBytes
	req, _ = http.NewRequest(http.MethodPatch, frontend.URL+"/object", strings.NewReader("abc"))
	if resp, err = frontend.Client().Do(req); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if manager.Current().Snapshot().ChargedBytes != before {
		t.Fatal("unlisted PATCH was charged")
	}
}

func TestUploadPacingFactoryRefusesBeforeDispatchAndTimesOutStalls(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer backend.Close()
	f, manager, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536,
		AdmissionTimeout: config.Duration(50 * time.Millisecond), ReadStallTimeout: config.Duration(200 * time.Millisecond),
	})

	// A stalled client holding the only credit ends with an attributed 408.
	conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 100\r\n\r\n0123456789"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("stall status = %d", resp.StatusCode)
	}

	// With the bucket drained, admission refuses before the upstream sees it.
	calls.Store(0)
	grant, err := manager.Current().Acquire(context.Background(), 65536)
	if err == nil {
		_ = grant.Settle(65536)
	}
	resp, err = frontend.Client().Post(frontend.URL, "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" || calls.Load() != 0 {
		t.Fatalf("admission refusal: status=%d retry=%q calls=%d", resp.StatusCode, resp.Header.Get("Retry-After"), calls.Load())
	}
	var stall, refusal bool
	for _, e := range f.AccessLogTail.Snapshot(0) {
		stall = stall || (e.Status == http.StatusRequestTimeout && e.PacingReason == "upload_read_stall_timeout")
		refusal = refusal || e.PacingReason == "upload_admission_timeout"
	}
	if !stall || !refusal {
		t.Fatalf("missing attribution: %+v", f.AccessLogTail.Snapshot(0))
	}
}

// A route's upload timer overrides replace the [upload_pacing] defaults for
// that route only, in either direction.
func TestUploadPacingRouteTimerOverride(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer backend.Close()
	f, _, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 65536,
		ReadStallTimeout: config.Duration(time.Minute), MaxUploadDuration: config.Duration(time.Hour),
	}, func(c *config.Config) {
		c.Servers[0].Locations[0].UploadMaxDuration = config.Duration(200 * time.Millisecond)
	})
	conn, err := net.DialTimeout("tcp", frontend.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	if _, err := io.WriteString(conn, "PUT / HTTP/1.1\r\nHost: test\r\nContent-Length: 100\r\n\r\n0123456789"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPut})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout || time.Since(start) > 2*time.Second {
		t.Fatalf("status=%d after %v, want 408 at the route's 200ms upload_max_duration", resp.StatusCode, time.Since(start))
	}
	var attributed bool
	for _, e := range f.AccessLogTail.Snapshot(0) {
		attributed = attributed || e.PacingReason == "upload_max_duration"
	}
	if !attributed {
		t.Fatalf("missing upload_max_duration attribution: %+v", f.AccessLogTail.Snapshot(0))
	}
}
