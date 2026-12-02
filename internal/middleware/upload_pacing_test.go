// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

type uploadHarness struct {
	server  *httptest.Server
	reasons chan string
	bodies  chan []byte
}

// newUploadHarness serves next behind the boundary's upload selection, the
// per-request deadline owner and the upload middleware, like the serving path.
func newUploadHarness(t *testing.T, manager *downloadbudget.Manager, opts UploadPacingOptions, next http.Handler) *uploadHarness {
	t.Helper()
	h := &uploadHarness{reasons: make(chan string, 16), bodies: make(chan []byte, 16)}
	if next == nil {
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !AdmitUploadPacing(w, r) {
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				var paced *UploadPacingError
				if errors.As(err, &paced) {
					http.Error(w, "timeout", paced.UploadPacingStatus())
					return
				}
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			h.bodies <- data
			w.WriteHeader(http.StatusCreated)
		})
	}
	paced := UploadPacing(opts)(next)
	root := RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		ctx := reqdeadline.With(r.Context(), owner)
		budget, lease, err := manager.SelectTracked()
		if lease != nil {
			defer lease.Done()
		}
		ctx = downloadbudget.WithUploadSelection(ctx, downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		paced.ServeHTTP(w, r.WithContext(ctx))
		h.reasons <- PacingReasonFrom(ctx)
	}))
	h.server = httptest.NewUnstartedServer(root)
	h.server.Config.ConnContext = reqdeadline.ConnContext
	h.server.Start()
	t.Cleanup(h.server.Close)
	return h
}

func newUploadManager(t *testing.T, rate, burst int64) *downloadbudget.Manager {
	t.Helper()
	manager, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	if rate > 0 {
		if err := enableUploadBudget(t.Context(), manager, rate, burst); err != nil {
			t.Fatal(err)
		}
	}
	return manager
}

func enableUploadBudget(ctx context.Context, manager *downloadbudget.Manager, rate, burst int64) error {
	publication, err := manager.PreparePublication(ctx, &downloadbudget.Policy{Rate: rate, Burst: burst})
	if err != nil {
		return err
	}
	publication.Commit()
	publication.Release()
	return nil
}

func uploadOpts(methods ...string) UploadPacingOptions {
	set := make(map[string]bool)
	for _, m := range methods {
		set[m] = true
	}
	return UploadPacingOptions{
		Methods: set, AdmissionTimeout: 250 * time.Millisecond,
		ReadStallTimeout: time.Minute, MaxUploadDuration: time.Hour,
	}
}

func TestUploadPacingChargesEachByteOnceAndKeepsBodyIntact(t *testing.T) {
	manager := newUploadManager(t, 4<<20, 256<<10)
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPut), nil)
	payload := bytes.Repeat([]byte("0123456789abcdef"), 40000) // 640000 bytes
	for _, chunked := range []bool{false, true} {
		var body io.Reader = bytes.NewReader(payload)
		if chunked {
			body = io.MultiReader(bytes.NewReader(payload)) // unknown length
		}
		before, _ := manager.Snapshot()
		req, _ := http.NewRequest(http.MethodPut, h.server.URL, body)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("chunked=%v status = %d", chunked, resp.StatusCode)
		}
		if got := <-h.bodies; !bytes.Equal(got, payload) {
			t.Fatalf("chunked=%v body differs: %d bytes", chunked, len(got))
		}
		<-h.reasons
		after, _ := manager.Snapshot()
		if charged := after.ChargedBytes - before.ChargedBytes; charged != uint64(len(payload)) {
			t.Fatalf("chunked=%v charged %d bytes, want %d", chunked, charged, len(payload))
		}
		if after.Outstanding != 0 {
			t.Fatalf("outstanding grants = %d", after.Outstanding)
		}
	}
}

func TestUploadPacingRefusesBeforeReadingWhenAdmissionTimesOut(t *testing.T) {
	manager := newUploadManager(t, 1, downloadbudget.MaxChunk)
	budget := manager.Current()
	drain, err := budget.Acquire(t.Context(), downloadbudget.MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drain.Settle(drain.Size()) }()
	opts := uploadOpts(http.MethodPost)
	opts.AdmissionTimeout = 20 * time.Millisecond
	var refusals []string
	opts.OnRefusal = func(reason string) { refusals = append(refusals, reason) }
	h := newUploadHarness(t, manager, opts, nil)

	conn, err := net.DialTimeout("tcp", h.server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 4\r\nExpect: 100-continue\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 without 100 Continue", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" || !resp.Close {
		t.Fatalf("Retry-After=%q close=%v", resp.Header.Get("Retry-After"), resp.Close)
	}
	if reason := <-h.reasons; reason != "upload_admission_timeout" {
		t.Fatalf("reason = %q", reason)
	}
	if len(refusals) != 1 || refusals[0] != "admission_timeout" {
		t.Fatalf("refusals = %v", refusals)
	}
}

func TestUploadPacingStallTimeoutReturns408(t *testing.T) {
	manager := newUploadManager(t, 1<<20, 256<<10)
	opts := uploadOpts(http.MethodPost)
	opts.ReadStallTimeout = 50 * time.Millisecond
	var failures []string
	opts.OnFailure = func(reason string) { failures = append(failures, reason) }
	h := newUploadHarness(t, manager, opts, nil)

	conn, err := net.DialTimeout("tcp", h.server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 10\r\n\r\npart"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status = %d, want 408", resp.StatusCode)
	}
	if reason := <-h.reasons; reason != "upload_read_stall_timeout" {
		t.Fatalf("reason = %q", reason)
	}
	if len(failures) != 1 || failures[0] != UploadReasonStall {
		t.Fatalf("failures = %v", failures)
	}
	if snapshot, _ := manager.Snapshot(); snapshot.Outstanding != 0 {
		t.Fatalf("outstanding grants = %d", snapshot.Outstanding)
	}
}

func TestUploadPacingMaxDurationBoundsTokenWaits(t *testing.T) {
	// 64 bytes/s cannot deliver 4 KiB within the 100ms absolute limit.
	manager := newUploadManager(t, 64, downloadbudget.MaxChunk)
	budget := manager.Current()
	drain, err := budget.Acquire(t.Context(), downloadbudget.MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	_ = drain.Settle(drain.Size())
	opts := uploadOpts(http.MethodPost)
	opts.AdmissionTimeout = 5 * time.Second
	opts.MaxUploadDuration = 100 * time.Millisecond
	h := newUploadHarness(t, manager, opts, nil)
	start := time.Now()
	resp, err := http.Post(h.server.URL, "application/octet-stream", strings.NewReader(strings.Repeat("x", 4096)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status = %d, want 408", resp.StatusCode)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("duration limit took %v", elapsed)
	}
	if reason := <-h.reasons; reason != "upload_max_duration" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestUploadPacingScopeAndRejections(t *testing.T) {
	manager := newUploadManager(t, 1<<20, 256<<10)
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPost), nil)
	for _, tc := range []struct {
		name, method, contentType string
		upgrade                   bool
		want                      int
		reason                    string
	}{
		{"unlisted method", http.MethodPut, "text/plain", false, http.StatusCreated, ""},
		{"listed method", http.MethodPost, "text/plain", false, http.StatusCreated, ""},
		{"grpc", http.MethodPost, "application/grpc+proto", false, http.StatusBadRequest, "upload_unsupported_request"},
		{"upgrade", http.MethodPost, "text/plain", true, http.StatusBadRequest, "upload_unsupported_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := manager.Snapshot()
			req, _ := http.NewRequest(tc.method, h.server.URL, strings.NewReader("body"))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusCreated {
				<-h.bodies
			}
			if reason := <-h.reasons; reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
			after, _ := manager.Snapshot()
			charged := after.ChargedBytes - before.ChargedBytes
			if wantCharged := map[bool]uint64{true: 4, false: 0}[tc.name == "listed method"]; charged != wantCharged {
				t.Fatalf("charged %d bytes, want %d", charged, wantCharged)
			}
		})
	}
}

func TestUploadPacingDisabledHoldsLeaseAndTransitionRefuses(t *testing.T) {
	manager := newUploadManager(t, 0, 0)
	reading := make(chan struct{})
	release := make(chan struct{})
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPost), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reading)
		<-release
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	done := make(chan *http.Response, 1)
	go func() {
		resp, err := http.Post(h.server.URL, "text/plain", strings.NewReader("held"))
		if err != nil {
			t.Error(err)
		}
		done <- resp
	}()
	<-reading
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	err := enableUploadBudget(ctx, manager, 1<<20, 256<<10)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("enable did not wait for the unpaced upload: %v", err)
	}
	close(release)
	if resp := <-done; resp != nil {
		resp.Body.Close()
	}
	<-h.reasons
	if err := enableUploadBudget(t.Context(), manager, 1<<20, 256<<10); err != nil {
		t.Fatal(err)
	}
}

// An admitted upload holds a transfer slot, so filling the shared waiter queue
// after admission delays its next grant instead of failing the body read.
func TestUploadPacingAdmittedUploadWaitsThroughFullQueue(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	if err := enableUploadBudget(t.Context(), manager, 1<<20, 64<<10); err != nil {
		t.Fatal(err)
	}
	budget := manager.Current()
	payload := bytes.Repeat([]byte("q"), 200<<10)
	admitted, proceed := make(chan struct{}), make(chan struct{})
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPut), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		// Hold the retained first grant outstanding while the queue fills.
		var first [1]byte
		if _, err := io.ReadFull(r.Body, first[:]); err != nil {
			t.Error(err)
		}
		close(admitted)
		<-proceed
		rest, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h := sha256.Sum256(append(first[:], rest...))
		w.Header().Set("X-Sum", hex.EncodeToString(h[:]))
		w.WriteHeader(http.StatusCreated)
	}))
	done := make(chan *http.Response, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPut, h.server.URL, bytes.NewReader(payload))
		resp, err := h.server.Client().Do(req)
		if err != nil {
			t.Error(err)
			resp = nil
		}
		done <- resp
	}()
	<-admitted
	fillCtx, cancelFill := context.WithCancel(t.Context())
	defer cancelFill()
	go func() {
		if grant, err := budget.Acquire(fillCtx, 1); err == nil {
			_ = grant.Settle(0)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for budget.Snapshot().Waiters < 1 {
		if time.Now().After(deadline) {
			close(proceed)
			t.Fatal("filler never queued")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := budget.Acquire(t.Context(), 1); !errors.Is(err, downloadbudget.ErrQueueFull) {
		close(proceed)
		t.Fatalf("waiter queue is not full: %v", err)
	}
	close(proceed)
	resp := <-done
	if resp == nil {
		return
	}
	_ = resp.Body.Close()
	want := sha256.Sum256(payload)
	if resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Sum") != hex.EncodeToString(want[:]) {
		t.Fatalf("admitted upload failed once the queue filled: status=%d reason=%q", resp.StatusCode, <-h.reasons)
	}
}

// The listener read_timeout bounds token waits even when it is shorter than
// max_upload_duration.
func TestUploadPacingListenerReadTimeoutBoundsTokenWait(t *testing.T) {
	manager := newUploadManager(t, 1, 1024)
	opts := uploadOpts(http.MethodPost)
	opts.ListenerReadTimeout = 200 * time.Millisecond
	h := newUploadHarness(t, manager, opts, nil)
	start := time.Now()
	resp, err := h.server.Client().Post(h.server.URL, "application/octet-stream", bytes.NewReader(make([]byte, 4096)))
	if err == nil {
		_ = resp.Body.Close()
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("token wait outlived the 200ms listener read_timeout: %v", elapsed)
	}
	if reason := <-h.reasons; reason != "upload_"+UploadReasonReadTimeout {
		t.Fatalf("reason = %q", reason)
	}
}

// Client EOF does not end the absolute bound: forwarding the final bytes
// upstream is still part of the upload phase.
func TestUploadPacingDeadlineStaysArmedAfterEOF(t *testing.T) {
	manager := newUploadManager(t, 1<<30, 1<<20)
	opts := uploadOpts(http.MethodPost)
	opts.MaxUploadDuration = 300 * time.Millisecond
	canceled := make(chan error, 1)
	h := newUploadHarness(t, manager, opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Error(err)
		}
		// The final upstream write is still pending.
		select {
		case <-r.Context().Done():
			canceled <- context.Cause(r.Context())
		case <-time.After(5 * time.Second):
			canceled <- nil
		}
	}))
	resp, err := h.server.Client().Post(h.server.URL, "application/octet-stream", strings.NewReader("payload"))
	if err == nil {
		_ = resp.Body.Close()
	}
	var paced *UploadPacingError
	if cause := <-canceled; !errors.As(cause, &paced) || paced.Reason != UploadReasonDuration {
		t.Fatalf("pending upstream write outlived max_upload_duration: cause=%v", cause)
	}
}
