// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
func uploadPacingFrontend(t *testing.T, backendURL string, policy *config.UploadPacingConfig) (*HandlerFactory, *downloadbudget.Manager, *httptest.Server) {
	t.Helper()
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	manager, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	publication, err := manager.PreparePublication(context.Background(), &downloadbudget.Policy{Rate: policy.RateBytesPerSecond, Burst: policy.BurstBytes})
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	f.UploadBudget = manager
	cfg := config.ProxyTarget(backendURL, ":0")
	cfg.UploadPacing = policy
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	h := handlers[":0"]
	frontend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		budget, lease, err := manager.SelectTrackedWith(func() {})
		if lease != nil {
			defer lease.Done()
		}
		ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		h.ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
	}))
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	t.Cleanup(frontend.Close)
	return f, manager, frontend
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
