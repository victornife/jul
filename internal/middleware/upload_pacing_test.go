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
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/respwriter"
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
	return newDelayedUploadHarness(t, manager, opts, next, 0)
}

// newDelayedUploadHarness spends delay between the boundary and pacing, as
// earlier middleware would.
func newDelayedUploadHarness(t *testing.T, manager *downloadbudget.Manager, opts UploadPacingOptions, next http.Handler, delay time.Duration) *uploadHarness {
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
		time.Sleep(delay)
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

func TestUploadPacingFailurePublishesCauseBeforeObserver(t *testing.T) {
	manager := newUploadManager(t, 1<<30, 1<<20)
	opts := uploadOpts(http.MethodPost)
	opts.MaxUploadDuration = 200 * time.Millisecond
	requestContext := make(chan context.Context, 1)
	observedCause := make(chan error, 1)
	opts.OnFailure = func(string) {
		observedCause <- context.Cause(<-requestContext)
	}
	h := newUploadHarness(t, manager, opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Error(err)
		}
		requestContext <- r.Context()
		<-r.Context().Done()
	}))

	resp, err := h.server.Client().Post(h.server.URL, "application/octet-stream", strings.NewReader("payload"))
	if err == nil {
		_ = resp.Body.Close()
	}
	var paced *UploadPacingError
	if cause := <-observedCause; !errors.As(cause, &paced) || paced.Reason != UploadReasonDuration {
		t.Fatalf("failure observer cause = %v, want %s", cause, UploadReasonDuration)
	}
}

// A reload fencing the candidate's route and method refuses the upload on
// the old generation's route too, even where that route paces nothing, before
// the body is read or dispatched.
func TestUploadPacingFenceRefusesOnUnpacedRoute(t *testing.T) {
	manager := newUploadManager(t, 0, 0)
	publication, err := manager.PrepareScopedPublication(t.Context(), &downloadbudget.Policy{Rate: 1 << 20, Burst: 64 << 10},
		func(scope any) bool { return scope == http.MethodPut }, func(any) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	defer publication.Release()
	for name, route := range map[string]Middleware{
		"not opted in":   UnpacedUploadRoute(UploadPacingOptions{}),
		"other methods":  UploadPacing(uploadOpts(http.MethodPost)),
		"exported track": TrackUnpacedUpload,
	} {
		t.Run(name, func(t *testing.T) {
			var dispatched bool
			var reason string
			paced := route(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dispatched = true
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusCreated)
			}))
			h := RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, lease, err := manager.SelectScopedWith(nil, http.MethodPut)
				ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Lease: lease, Err: err})
				paced.ServeHTTP(w, r.WithContext(ctx))
				reason = PacingReasonFrom(ctx)
			}))
			body := &countingReader{r: strings.NewReader("payload")}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/upload", body))
			if w.Code != http.StatusServiceUnavailable || dispatched || body.n != 0 {
				t.Fatalf("status=%d dispatched=%t read=%d, want 503 before any body read", w.Code, dispatched, body.n)
			}
			if reason != "upload_transition" {
				t.Fatalf("reason = %q", reason)
			}
		})
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The listener read_timeout runs from the request's arrival, not from the
// start of pacing: time spent in earlier middleware counts against it.
func TestUploadPacingListenerReadTimeoutStartsAtArrival(t *testing.T) {
	manager := newUploadManager(t, 1, 1024)
	opts := uploadOpts(http.MethodPost)
	opts.ListenerReadTimeout = 400 * time.Millisecond
	h := newDelayedUploadHarness(t, manager, opts, nil, 300*time.Millisecond)
	start := time.Now()
	resp, err := h.server.Client().Post(h.server.URL, "application/octet-stream", bytes.NewReader(make([]byte, 4096)))
	if err == nil {
		_ = resp.Body.Close()
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("408 after %v: the 400ms listener read_timeout restarted when pacing began", elapsed)
	}
	if reason := <-h.reasons; reason != "upload_"+UploadReasonReadTimeout {
		t.Fatalf("reason = %q", reason)
	}
}

// A completed upload returns its transfer slot at client EOF, while the
// origin is still responding, so the next upload is admitted.
func TestUploadPacingReleasesSlotWhenBodyEnds(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	if err := enableUploadBudget(t.Context(), manager, 1<<20, 64<<10); err != nil {
		t.Fatal(err)
	}
	read, hold := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPut), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if first.CompareAndSwap(false, true) {
			close(read)
			<-hold
		}
		w.WriteHeader(http.StatusCreated)
	}))
	put := func() *http.Response {
		req, _ := http.NewRequest(http.MethodPut, h.server.URL, bytes.NewReader(make([]byte, 100<<10)))
		resp, err := h.server.Client().Do(req)
		if err != nil {
			t.Error(err)
			return nil
		}
		_ = resp.Body.Close()
		return resp
	}
	held := make(chan *http.Response, 1)
	go func() { held <- put() }()
	<-read
	if n := manager.Current().Snapshot().Transfers; n != 0 {
		close(hold)
		t.Fatalf("completed body still holds %d transfer slot(s)", n)
	}
	resp := put()
	close(hold)
	if resp == nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("second upload refused while the first awaited its response: %+v", resp)
	}
	if resp := <-held; resp == nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("held upload: %+v", resp)
	}
	if n := manager.Current().Snapshot().Transfers; n != 0 {
		t.Fatalf("transfer slots leaked: %d", n)
	}
}

func TestPacedUploadRefundsInitialGrantOnRevocation(t *testing.T) {
	manager := newUploadManager(t, 1, 8)
	budget, lease, err := manager.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	held, err := budget.Acquire(t.Context(), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Settle(0) }()
	r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader("payload"))
	owner := reqdeadline.NewForRequest(httptest.NewRecorder(), r)
	defer owner.End()
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	opts := uploadOpts(http.MethodPut)
	opts.AdmissionTimeout = 2 * time.Second
	opts.MaxUploadDuration = 500 * time.Millisecond
	opts.TrackPoolBinding = true
	opts.now = time.Now
	body := newPacedUploadBody(ctx, cancel, r, budget, lease, owner, opts)
	defer body.finish()
	done := make(chan error, 1)
	go func() { done <- body.admit() }()
	for deadline := time.Now().Add(time.Second); budget.Snapshot().Waiters != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("upload did not wait for its first grant")
		}
	}
	affected := func(scope any) bool { return scope == "affected" }
	prepareCtx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	pub, err := manager.PrepareUploadDisable(prepareCtx, affected)
	if err != nil {
		t.Fatal(err)
	}
	pub.Commit()
	pub.Release()
	select {
	case err := <-done:
		if !errors.Is(err, errUploadTransition) {
			t.Fatalf("admission after revocation: %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("revoked upload remained blocked on initial credit")
	}
	if got := budget.Snapshot(); got.Outstanding != 1 || got.Waiters != 0 || got.Transfers != 0 {
		t.Fatalf("revocation did not release the wait and slot before credit returned: %+v", got)
	}
	if err := held.Settle(0); err != nil {
		t.Fatal(err)
	}
	if got := budget.Snapshot(); got.ChargedBytes != 0 || got.Transfers != 0 || got.Outstanding != 0 || got.AvailableBytes != 8 {
		t.Fatalf("revoked upload did not refund its first grant: %+v", got)
	}
}

func TestClosedUploadReleasesScopeAfterActiveReadSettles(t *testing.T) {
	t.Run("paced", func(t *testing.T) { testClosedUploadScope(t, true) })
	t.Run("unpaced", func(t *testing.T) { testClosedUploadScope(t, false) })
}

func testClosedUploadScope(t *testing.T, paced bool) {
	t.Helper()
	manager := newUploadManager(t, 1<<20, downloadbudget.MaxChunk)
	pacer, lease, err := manager.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	wire := &heldUploadRead{started: make(chan struct{}), finish: make(chan struct{})}
	r := httptest.NewRequest(http.MethodPut, "/", wire)
	r.ProtoMajor = 2
	opts := uploadOpts(http.MethodPut)
	opts.TrackPoolBinding = true
	opts.GlobalPool = paced
	opts.now = time.Now
	var body io.ReadCloser = &unpacedUploadBody{ReadCloser: wire, lease: lease, ctx: r.Context(), opts: opts}
	if paced {
		if err := lease.Begin(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		owner := reqdeadline.NewForRequest(httptest.NewRecorder(), r)
		defer owner.End()
		wrapped := newPacedUploadBody(ctx, cancel, r, pacer, lease, owner, opts)
		defer wrapped.finish()
		body = wrapped
	}
	done := make(chan error, 1)
	go func() {
		_, err := body.Read(make([]byte, 8))
		done <- err
	}()
	defer func() {
		select {
		case <-wire.finish:
		default:
			close(wire.finish)
		}
	}()
	select {
	case <-wire.started:
	case <-time.After(time.Second):
		t.Fatal("upload did not reach body read")
	}
	affected := func(scope any) bool { return scope == "affected" }
	if paced {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		pub, err := manager.PrepareFlatUploadPublication(ctx, affected, affected)
		if err != nil {
			t.Fatalf("flat publication waited for an admitted Global upload: %v", err)
		}
		pub.Release()
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer stop()
	if pub, err := manager.PrepareScopedPublication(short, nil, affected, affected); !errors.Is(err, context.DeadlineExceeded) {
		if pub != nil {
			pub.Release()
		}
		t.Fatalf("closed upload released its scope before the in-flight read settled: %v", err)
	}
	close(wire.finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := pacer.Snapshot(); paced && (got.ChargedBytes != 1 || got.Outstanding != 0 || got.Transfers != 0) {
		t.Fatalf("abandoned upload settlement: %+v", got)
	}
	bounded, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	pub, err := manager.PrepareScopedPublication(bounded, nil, affected, affected)
	if err != nil {
		t.Fatalf("closed request body held its scope until response completion: %v", err)
	}
	pub.Commit()
	pub.Release()
}

type heldUploadRead struct {
	started chan struct{}
	finish  chan struct{}
}

func (r *heldUploadRead) Read(p []byte) (int, error) {
	close(r.started)
	<-r.finish
	p[0] = 'x'
	return 1, nil
}

func (*heldUploadRead) Close() error { return nil }

// newTransportDeadlineServer serves paced uploads on a real HTTP/1.1 server
// whose ReadTimeout starts before the request header is read, through the
// production connection registration. origin counts dispatched requests.
func newTransportDeadlineServer(t *testing.T, manager *downloadbudget.Manager, opts UploadPacingOptions, readTimeout time.Duration, delay time.Duration, origin *atomic.Int32) (*httptest.Server, chan string) {
	t.Helper()
	reasons := make(chan string, 4)
	paced := UploadPacing(opts)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitUploadPacing(w, r) {
			return
		}
		origin.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	root := RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		ctx := reqdeadline.With(r.Context(), owner)
		budget, lease, err := manager.SelectTracked()
		if lease != nil {
			defer lease.Done()
		}
		ctx = downloadbudget.WithUploadSelection(ctx, downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		time.Sleep(delay)
		paced.ServeHTTP(w, r.WithContext(ctx))
		reasons <- PacingReasonFrom(ctx)
	}))
	server := httptest.NewUnstartedServer(root)
	server.Config.ReadTimeout = readTimeout
	server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
	server.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return reqdeadline.ConnContext(respwriter.SendTimeoutContext(ctx, c), c)
	}
	server.Start()
	t.Cleanup(server.Close)
	return server, reasons
}

// Time the HTTP/1.1 transport spent reading the request header counts against
// read_timeout: admission waits end at the transport's own deadline with 408
// and nothing reaches the origin.
func TestUploadPacingAdmissionEndsAtTransportReadDeadline(t *testing.T) {
	manager := newUploadManager(t, 1, 1024)
	grant, err := manager.Current().Acquire(t.Context(), 1024) // empty the bucket
	if err != nil {
		t.Fatal(err)
	}
	_ = grant.Settle(1024)
	opts := uploadOpts(http.MethodPut)
	opts.AdmissionTimeout = 5 * time.Second
	opts.ListenerReadTimeout = 650 * time.Millisecond
	var origin atomic.Int32
	server, reasons := newTransportDeadlineServer(t, manager, opts, 650*time.Millisecond, 0, &origin)
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := io.WriteString(conn, "PUT /upload HTTP/1.1\r\nHost: test\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := io.WriteString(conn, "Content-Length: 4096\r\n\r\n"+strings.Repeat("x", 4096)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if resp.StatusCode != http.StatusRequestTimeout || origin.Load() != 0 {
		t.Fatalf("status=%d origin calls=%d, want 408 with none", resp.StatusCode, origin.Load())
	}
	if elapsed > 900*time.Millisecond {
		t.Fatalf("408 after %v: admission outlived the 650ms transport read deadline", elapsed)
	}
	if reason := <-reasons; reason != "upload_"+UploadReasonReadTimeout {
		t.Fatalf("reason = %q", reason)
	}
}

// An admission whose listener deadline already passed is refused before
// dispatch, even with budget available.
func TestUploadPacingRefusesExpiredAdmission(t *testing.T) {
	manager := newUploadManager(t, 1<<20, 256<<10)
	opts := uploadOpts(http.MethodPut)
	opts.ListenerReadTimeout = 200 * time.Millisecond
	var origin atomic.Int32
	server, reasons := newTransportDeadlineServer(t, manager, opts, 0, 300*time.Millisecond, &origin)
	req, _ := http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(make([]byte, 4096)))
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout || origin.Load() != 0 {
		t.Fatalf("status=%d origin calls=%d, want 408 with none", resp.StatusCode, origin.Load())
	}
	if reason := <-reasons; reason != "upload_"+UploadReasonReadTimeout {
		t.Fatalf("reason = %q", reason)
	}
}

// A lease revoked by a reload after selection is refused and counted exactly
// like a selection the fence refused: one transition refusal per request.
func TestUploadPacingTransitionRefusalsCountedOnce(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		manager := newUploadManager(t, 0, 0)
		var refusals []string
		opts := UploadPacingOptions{OnRefusal: func(reason string) { refusals = append(refusals, reason) }}
		var lease *downloadbudget.UnpacedLease
		var selErr error
		if revoked {
			_, lease, selErr = manager.SelectScopedWith(nil, http.MethodPut)
		}
		publication, err := manager.PrepareScopedPublication(t.Context(), &downloadbudget.Policy{Rate: 1 << 20, Burst: 64 << 10},
			func(any) bool { return true }, func(any) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		if !revoked {
			_, lease, selErr = manager.SelectScopedWith(nil, http.MethodPut)
		}
		var dispatched bool
		route := UnpacedUploadRoute(opts)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !AdmitUploadPacing(w, r) {
				return
			}
			dispatched = true
			w.WriteHeader(http.StatusCreated)
		}))
		r := httptest.NewRequest(http.MethodPut, "/upload", strings.NewReader("payload"))
		r = r.WithContext(downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Lease: lease, Err: selErr}))
		w := httptest.NewRecorder()
		route.ServeHTTP(w, r)
		publication.Release()
		if w.Code != http.StatusServiceUnavailable || dispatched {
			t.Fatalf("revoked=%t: status=%d dispatched=%t, want 503", revoked, w.Code, dispatched)
		}
		if len(refusals) != 1 || refusals[0] != "transition" {
			t.Fatalf("revoked=%t: refusals = %v, want exactly one transition", revoked, refusals)
		}
	}
}

// When the HTTP/1.1 transport read deadline ends an admitted upload while the
// client is still connected, the failure is the listener timeout (408,
// upload_read_timeout), never a client cancellation. A client that really
// disconnects first stays a cancellation.
func TestUploadPacingTransportDeadlineIsNotClientCancel(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(map[bool]string{false: "deadline", true: "client disconnect"}[disconnect], func(t *testing.T) {
			manager := newUploadManager(t, 1<<30, 1<<20)
			opts := uploadOpts(http.MethodPut)
			opts.ListenerReadTimeout = 300 * time.Millisecond
			statuses, reasons := make(chan int, 1), make(chan string, 1)
			admitted := make(chan struct{})
			paced := UploadPacing(opts)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !AdmitUploadPacing(w, r) {
					statuses <- 0
					return
				}
				close(admitted)
				if _, err := io.Copy(io.Discard, r.Body); err == nil {
					statuses <- http.StatusCreated
					return
				}
				// Mirrors the proxy's error mapping.
				if failure, ok := UploadPacingFailure(r.Context()); ok {
					statuses <- failure.UploadPacingStatus()
					return
				}
				statuses <- 499
			}))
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
				reasons <- PacingReasonFrom(ctx)
			}))
			server := httptest.NewUnstartedServer(root)
			server.Config.ReadTimeout = 300 * time.Millisecond
			server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
			server.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
				return reqdeadline.ConnContext(respwriter.SendTimeoutContext(ctx, c), c)
			}
			server.Start()
			t.Cleanup(server.Close)
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, "PUT /upload HTTP/1.1\r\nHost: test\r\nContent-Length: 1048576\r\n\r\n"+strings.Repeat("x", 4096)); err != nil {
				t.Fatal(err)
			}
			if disconnect {
				select {
				case <-admitted:
				case <-time.After(5 * time.Second):
					t.Fatal("upload did not reach admission before disconnect")
				}
				_ = conn.Close()
			}
			status := <-statuses
			reason := <-reasons
			if disconnect {
				if status != 499 || reason == "upload_"+UploadReasonReadTimeout {
					t.Fatalf("disconnect: status=%d reason=%q, want 499 without a timeout reason", status, reason)
				}
				return
			}
			if status != http.StatusRequestTimeout || reason != "upload_"+UploadReasonReadTimeout {
				t.Fatalf("status=%d reason=%q, want 408 upload_read_timeout", status, reason)
			}
		})
	}
}

// Requests the middleware cannot pace are refused with an attributed status
// before any body byte is read, and unpaced requests pass through.
func TestUploadPacingRefusesUnpaceableRequests(t *testing.T) {
	enabled := newUploadManager(t, 1<<20, 64<<10)
	budget := enabled.Current()
	disabled, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(disabled.Close)
	for _, tc := range []struct {
		name      string
		selection *downloadbudget.Selection
		owner     bool
		edit      func(*http.Request)
		status    int
		reason    string
		read      bool
	}{
		{name: "no selection", status: http.StatusCreated, read: true},
		{name: "budget unavailable", selection: &downloadbudget.Selection{Err: downloadbudget.ErrClosed}, status: 503, reason: "upload_unavailable"},
		{name: "transition", selection: &downloadbudget.Selection{Err: downloadbudget.ErrTransition}, status: 503, reason: "upload_transition"},
		{name: "disabled", selection: &downloadbudget.Selection{}, status: http.StatusCreated, read: true},
		{name: "upgrade", selection: &downloadbudget.Selection{Budget: budget}, owner: true,
			edit: func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "websocket") }, status: 400, reason: "upload_unsupported_request"},
		{name: "no deadline owner", selection: &downloadbudget.Selection{Budget: budget}, status: 503, reason: "upload_unsupported_deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reason string
			body := &countingReader{r: strings.NewReader("payload")}
			paced := UploadPacing(uploadOpts(http.MethodPut))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !AdmitUploadPacing(w, r) {
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusCreated)
			}))
			h := RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				if tc.selection != nil {
					sel := *tc.selection
					if sel.Err == nil && sel.Budget == nil {
						_, sel.Lease, _ = disabled.SelectScopedWith(nil, http.MethodPut)
					}
					ctx = downloadbudget.WithUploadSelection(ctx, sel)
				}
				if tc.owner {
					owner := reqdeadline.NewForRequest(w, r)
					defer owner.End()
					ctx = reqdeadline.With(ctx, owner)
				}
				paced.ServeHTTP(w, r.WithContext(ctx))
				reason = PacingReasonFrom(ctx)
			}))
			req := httptest.NewRequest(http.MethodPut, "/upload", body)
			if tc.edit != nil {
				tc.edit(req)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status || reason != tc.reason || (body.n > 0) != tc.read {
				t.Fatalf("status=%d reason=%q read=%d, want %d %q read=%t", w.Code, reason, body.n, tc.status, tc.reason, tc.read)
			}
		})
	}
	paced := &UploadPacingError{Reason: UploadReasonDuration}
	if !paced.Timeout() || paced.Error() != "upload pacing: max_duration" {
		t.Fatalf("UploadPacingError = %q timeout=%t", paced.Error(), paced.Timeout())
	}
}

// After the handler ends an upload, further reads report a closed body
// instead of reading or waiting for budget; zero-length reads never admit.
func TestUploadPacingReadAfterFinish(t *testing.T) {
	manager := newUploadManager(t, 1<<20, 64<<10)
	var after error
	var zero int
	h := newUploadHarness(t, manager, uploadOpts(http.MethodPut), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zero, _ = r.Body.Read(nil)
		if !AdmitUploadPacing(w, r) {
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			t.Error(err)
		}
		_ = r.Body.Close()
		_, after = r.Body.Read(buf)
		w.WriteHeader(http.StatusCreated)
	}))
	req, _ := http.NewRequest(http.MethodPut, h.server.URL, bytes.NewReader(make([]byte, 256<<10)))
	resp, err := h.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if zero != 0 || after == nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("zero=%d after=%v status=%d", zero, after, resp.StatusCode)
	}
}
