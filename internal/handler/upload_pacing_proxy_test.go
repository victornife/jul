// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/reqdeadline"
)

// uploadPacedProxy serves the proxy behind the boundary's upload selection,
// the request deadline owner and the upload middleware, like the serving path.
func uploadPacedProxy(t *testing.T, backend string, manager *downloadbudget.Manager, opts middleware.UploadPacingOptions) (*httptest.Server, <-chan string) {
	t.Helper()
	ph, _ := inspectableHTTPProxy(t, strings.TrimPrefix(backend, "http://"), 0)
	paced := middleware.UploadPacing(opts)(ph)
	reasons := make(chan string, 4)
	front := httptest.NewUnstartedServer(middleware.RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		ctx := reqdeadline.With(r.Context(), owner)
		budget, lease, err := manager.SelectTracked()
		if lease != nil {
			defer lease.Done()
		}
		ctx = downloadbudget.WithUploadSelection(ctx, downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		paced.ServeHTTP(w, r.WithContext(ctx))
		reasons <- middleware.PacingReasonFrom(ctx)
	})))
	front.Config.ConnContext = reqdeadline.ConnContext
	front.Start()
	t.Cleanup(front.Close)
	return front, reasons
}

func uploadPacingManager(t *testing.T, rate int64) *downloadbudget.Manager {
	t.Helper()
	manager, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	pub, err := manager.PreparePublication(t.Context(), &downloadbudget.Policy{Rate: rate, Burst: downloadbudget.MaxChunk})
	if err != nil {
		t.Fatal(err)
	}
	pub.Commit()
	pub.Release()
	return manager
}

func uploadOptions(admission, maxDuration time.Duration) middleware.UploadPacingOptions {
	return middleware.UploadPacingOptions{
		Methods:          map[string]bool{http.MethodPut: true},
		AdmissionTimeout: admission, ReadStallTimeout: time.Minute, MaxUploadDuration: maxDuration,
	}
}

// Admission runs in the proxy after upstream admission and refuses before
// any byte is forwarded.
func TestProxyRefusesUploadBeforeDispatchWhenAdmissionTimesOut(t *testing.T) {
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer backend.Close()
	manager := uploadPacingManager(t, 1)
	drain, err := manager.Current().Acquire(t.Context(), downloadbudget.MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drain.Settle(drain.Size()) }()
	front, reasons := uploadPacedProxy(t, backend.URL, manager, uploadOptions(20*time.Millisecond, time.Hour))

	req, _ := http.NewRequest(http.MethodPut, front.URL, strings.NewReader("body"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || calls.Load() != 0 {
		t.Fatalf("status = %d, origin calls = %d; want 429 and none", resp.StatusCode, calls.Load())
	}
	if reason := <-reasons; reason != "upload_admission_timeout" {
		t.Fatalf("reason = %q", reason)
	}
}

// A pacing timeout cancels forwarding; the proxy reports the pacing status,
// not a client cancellation or upstream failure.
func TestProxyMapsUploadPacingTimeoutTo408(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer backend.Close()
	front, reasons := uploadPacedProxy(t, backend.URL, uploadPacingManager(t, 1<<20), uploadOptions(time.Second, 150*time.Millisecond))

	body, write := io.Pipe()
	defer write.Close()
	go func() {
		_, _ = write.Write([]byte("first"))
		time.Sleep(2 * time.Second)
		_ = write.Close()
	}()
	req, _ := http.NewRequest(http.MethodPut, front.URL, body)
	req.ContentLength = 1 << 20
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("status = %d after %v, want prompt 408", resp.StatusCode, time.Since(start))
	}
	if reason := <-reasons; reason != "upload_max_duration" {
		t.Fatalf("reason = %q", reason)
	}
}
