// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

// Routes that are not opted in pass requests through unless the boundary
// tracked them; a tracked body closed before its first read is not read.
func TestUnpacedUploadRoutePassThroughAndClosedBody(t *testing.T) {
	manager := newUploadManager(t, 0, 0)
	var served atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		if _, tracked := r.Body.(*unpacedUploadBody); tracked {
			_ = r.Body.Close()
			if _, err := r.Body.Read(make([]byte, 1)); !errors.Is(err, errUploadTransition) {
				t.Errorf("read after close = %v", err)
			}
		}
	})
	route := UnpacedUploadRoute(UploadPacingOptions{})(next)
	serve := func(selection *downloadbudget.Selection, body io.Reader) {
		req := httptest.NewRequest(http.MethodPut, "/", body)
		if body == nil {
			req.Body = http.NoBody
		}
		if selection != nil {
			req = req.WithContext(downloadbudget.WithUploadSelection(req.Context(), *selection))
		}
		route.ServeHTTP(httptest.NewRecorder(), req)
	}
	serve(nil, strings.NewReader("x"))
	serve(&downloadbudget.Selection{}, strings.NewReader("x"))
	_, lease, err := manager.SelectScopedWith(nil, "PUT")
	if err != nil {
		t.Fatal(err)
	}
	serve(&downloadbudget.Selection{Lease: lease}, nil)
	_, lease, err = manager.SelectScopedWith(nil, "PUT")
	if err != nil {
		t.Fatal(err)
	}
	serve(&downloadbudget.Selection{Lease: lease}, strings.NewReader("x"))
	if served.Load() != 4 {
		t.Fatalf("served = %d, want 4", served.Load())
	}
	if _, ok := UploadPacingFailure(context.Background()); ok {
		t.Fatal("failure reported without a paced body")
	}
	refusal := &UploadAdmissionError{Reason: "admission_queue_full", Status: http.StatusTooManyRequests}
	if refusal.Error() != "upload pacing: admission_queue_full" || refusal.UploadPacingStatus() != http.StatusTooManyRequests {
		t.Fatalf("refusal = %q %d", refusal.Error(), refusal.UploadPacingStatus())
	}
}

// With every transfer slot in use, admission refuses with 429 queue_full
// before the body is read.
func TestUploadPacingQueueFullRefusal(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	if err := enableUploadBudget(t.Context(), manager, 1<<20, downloadbudget.MaxChunk); err != nil {
		t.Fatal(err)
	}
	slot, err := manager.Current().ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	opts := uploadOpts(http.MethodPost)
	var mu sync.Mutex
	var selections []string
	opts.OnSelection = func(outcome string) { mu.Lock(); selections = append(selections, outcome); mu.Unlock() }
	h := newUploadHarness(t, manager, opts, nil)
	resp, err := http.Post(h.server.URL, "text/plain", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("status = %d Retry-After=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if reason := <-h.reasons; reason != "upload_admission_queue_full" {
		t.Fatalf("reason = %q", reason)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(selections) != 1 {
		t.Fatalf("selections = %v", selections)
	}
}

// Once the upstream transport has written the whole body, the transfer slot
// returns while the origin is still responding.
func TestUploadPacingForwardedReleasesSlotBeforeResponse(t *testing.T) {
	manager := newUploadManager(t, 4<<20, downloadbudget.MaxChunk)
	release := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
		w.WriteHeader(http.StatusCreated)
	}))
	defer origin.Close()
	defer close(release)
	result := make(chan int, 1)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		out, _ := http.NewRequestWithContext(r.Context(), http.MethodPut, origin.URL, r.Body)
		out.ContentLength = r.ContentLength
		resp, err := origin.Client().Do(out)
		if err != nil {
			result <- 0
			return
		}
		resp.Body.Close()
		result <- resp.StatusCode
	})
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPut), next)
	go func() {
		req, _ := http.NewRequest(http.MethodPut, h.server.URL, strings.NewReader(strings.Repeat("x", 4096)))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshot, _ := manager.Snapshot()
		if snapshot.Transfers == 0 && snapshot.ChargedBytes == 4096 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot held after forwarding: %+v", snapshot)
		}
		time.Sleep(time.Millisecond)
	}
	release <- struct{}{}
	if status := <-result; status != http.StatusCreated {
		t.Fatalf("origin status = %d", status)
	}
}

type pacedBodyClock struct{ now atomic.Pointer[time.Time] }

func (c *pacedBodyClock) Now() time.Time { return *c.now.Load() }

func newTestPacedBody(t *testing.T, budget *downloadbudget.Budget, body string, opts UploadPacingOptions) (*pacedUploadBody, context.Context) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))
	ctx, cancel := context.WithCancelCause(context.Background())
	t.Cleanup(func() { cancel(nil) })
	if opts.now == nil {
		opts.now = time.Now
	}
	b := newPacedUploadBody(ctx, cancel, req, budget, nil, reqdeadline.NewForRequest(httptest.NewRecorder(), req), opts)
	t.Cleanup(func() { _ = b.Close() })
	return b, ctx
}

// Reads after a timeout, after Close and after the body completed return
// their recorded outcome; a transfer that ended before admission settles its
// first grant unused.
func TestPacedUploadBodyLateStates(t *testing.T) {
	manager := newUploadManager(t, 4<<20, downloadbudget.MaxChunk)
	budget := manager.Current()
	opts := uploadOpts(http.MethodPut)
	opts.MaxUploadDuration = 0

	failed, _ := newTestPacedBody(t, budget, "data", opts)
	if err := failed.admit(); err != nil {
		t.Fatal(err)
	}
	failed.fail(UploadReasonStall)
	if _, err := failed.Read(make([]byte, 4)); !errors.Is(err, &UploadPacingError{Reason: UploadReasonStall}) {
		var paced *UploadPacingError
		if !errors.As(err, &paced) || paced.Reason != UploadReasonStall {
			t.Fatalf("read after failure = %v", err)
		}
	}

	closed, _ := newTestPacedBody(t, budget, "data", opts)
	if err := closed.admit(); err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	if _, err := closed.Read(make([]byte, 4)); !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Fatalf("read after close = %v", err)
	}

	complete, _ := newTestPacedBody(t, budget, "data", opts)
	if data, err := io.ReadAll(complete); err != nil || string(data) != "data" {
		t.Fatalf("ReadAll = %q %v", data, err)
	}
	if _, err := complete.Read(make([]byte, 4)); !errors.Is(err, io.EOF) {
		t.Fatalf("read after EOF = %v", err)
	}

	ended, _ := newTestPacedBody(t, budget, "data", opts)
	ended.endTransfer()
	if err := ended.admit(); !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Fatalf("admission after the transfer ended = %v", err)
	}
	if snapshot, _ := manager.Snapshot(); snapshot.Transfers != 0 {
		t.Fatalf("transfer slots held = %d", snapshot.Transfers)
	}
}

// A listener deadline that passed before its timer ran is recorded as the
// cause when the failure is observed, and a cancelled admission is reported
// as cancellation rather than a refusal.
func TestPacedUploadBodyObservedDeadlineAndCancelledAdmission(t *testing.T) {
	manager := newUploadManager(t, 1, downloadbudget.MaxChunk)
	budget := manager.Current()
	clock := &pacedBodyClock{}
	start := time.Now()
	clock.now.Store(&start)
	opts := uploadOpts(http.MethodPut)
	opts.MaxUploadDuration, opts.ListenerReadTimeout, opts.now = 0, time.Hour, clock.Now
	b, _ := newTestPacedBody(t, budget, "data", opts)
	later := start.Add(2 * time.Hour)
	clock.now.Store(&later)
	if failure := b.observedFailure(); failure == nil || failure.Reason != UploadReasonReadTimeout {
		t.Fatalf("observed failure = %v", failure)
	}

	drain, err := budget.Acquire(t.Context(), downloadbudget.MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drain.Settle(drain.Size()) }()
	opts = uploadOpts(http.MethodPut)
	opts.AdmissionTimeout = time.Minute
	waiting, ctx := newTestPacedBody(t, budget, "data", opts)
	req := httptest.NewRequest(http.MethodPut, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), uploadPacingKey{}, waiting))
	go func() {
		time.Sleep(20 * time.Millisecond)
		waiting.cancel(context.Canceled)
	}()
	recorder := httptest.NewRecorder()
	if status, ok := UploadPacingAdmission(recorder, req); ok || status != 0 {
		t.Fatalf("cancelled admission = %d %t", status, ok)
	}
	if ctx.Err() == nil {
		t.Fatal("admission context not cancelled")
	}
}
