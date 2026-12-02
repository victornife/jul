// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/websocketx"
)

// Upload pacing timeout reasons, as recorded in pacing_reason without the
// "upload_" prefix and in jul_upload_pacing_failures_total{reason}.
const (
	UploadReasonStall       = "read_stall_timeout"
	UploadReasonDuration    = "max_duration"
	UploadReasonReadTimeout = "read_timeout"
)

// UploadPacingError terminates a paced request body. Before a response is
// committed it maps to 408; afterwards only the exchange is terminated.
type UploadPacingError struct{ Reason string }

func (e *UploadPacingError) Error() string { return "upload pacing: " + e.Reason }

// UploadPacingStatus is the status for a failure that can still be answered.
func (e *UploadPacingError) UploadPacingStatus() int { return http.StatusRequestTimeout }

// Timeout reports true so transports classify the failure as a timeout.
func (e *UploadPacingError) Timeout() bool { return true }

// UploadPacingOptions configures one opted-in route.
type UploadPacingOptions struct {
	Methods           map[string]bool
	AdmissionTimeout  time.Duration
	ReadStallTimeout  time.Duration
	MaxUploadDuration time.Duration
	// HTTP3ReadTimeout is the listener read_timeout, which the HTTP/3 server
	// does not enforce itself. HTTP/1 and HTTP/2 keep their transport deadline.
	HTTP3ReadTimeout time.Duration
	// AdmitInMiddleware admits before calling next because something inside
	// (WAF inspection) reads the body before the proxy's own admission point.
	AdmitInMiddleware bool
	OnSelection       func(outcome string)
	OnRefusal         func(reason string)
	OnFailure         func(reason string)
	// now is a test seam.
	now func() time.Time
}

type uploadPacingKey struct{}

// UploadPacing paces the request bodies of opted-in methods against the
// upload budget selected at the serving boundary. Requests known to have no
// body, and every non-listed method, keep their existing behavior.
func UploadPacing(opts UploadPacingOptions) Middleware {
	if opts.now == nil {
		opts.now = time.Now
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !opts.Methods[r.Method] || r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
				ReleaseUploadLease(next).ServeHTTP(w, r)
				return
			}
			selection, ok := downloadbudget.UploadSelectionFromContext(r.Context())
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			if selection.Err != nil {
				reason := "unavailable"
				if errors.Is(selection.Err, downloadbudget.ErrTransition) {
					reason = "transition"
				}
				opts.observeSelection("rejected_" + reason)
				refuseUpload(w, r, opts, reason, http.StatusServiceUnavailable, 0)
				return
			}
			if selection.Budget == nil {
				// Disabled: the boundary lease is held until the request ends
				// so an enable waits for this unpaced body.
				opts.observeSelection("disabled")
				next.ServeHTTP(w, r)
				return
			}
			if unsupportedUpload(r) {
				opts.observeSelection("rejected_request")
				refuseUpload(w, r, opts, "unsupported_request", http.StatusBadRequest, 0)
				return
			}
			owner := reqdeadline.From(r.Context())
			if owner == nil || !owner.Supported() {
				opts.observeSelection("rejected_deadline")
				refuseUpload(w, r, opts, "unsupported_deadline", http.StatusServiceUnavailable, 0)
				return
			}
			if selection.Lease != nil {
				selection.Lease.Done()
			}
			opts.observeSelection("selected")
			ctx, cancel := context.WithCancelCause(r.Context())
			defer cancel(nil)
			body := newPacedUploadBody(ctx, cancel, r, selection.Budget, owner, opts)
			defer body.finish()
			ctx = context.WithValue(ctx, uploadPacingKey{}, body)
			r = r.WithContext(ctx)
			r.Body = body
			if opts.AdmitInMiddleware && !AdmitUploadPacing(w, r) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ReleaseUploadLease ends the boundary's unpaced upload lease for a request
// whose route or method is not opted in, so enabling upload pacing never waits
// for bodies it would not pace.
func ReleaseUploadLease(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if selection, ok := downloadbudget.UploadSelectionFromContext(r.Context()); ok && selection.Lease != nil {
			selection.Lease.Done()
		}
		next.ServeHTTP(w, r)
	})
}

func (o *UploadPacingOptions) observeSelection(outcome string) {
	if o.OnSelection != nil {
		o.OnSelection(outcome)
	}
}

func unsupportedUpload(r *http.Request) bool {
	if websocketx.IsExtendedRequest(r) || r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" {
		return true
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.HasPrefix(ct, "application/grpc")
}

func refuseUpload(w http.ResponseWriter, r *http.Request, opts UploadPacingOptions, reason string, status int, retryAfter time.Duration) {
	SetPacingReason(r.Context(), "upload_"+reason)
	if opts.OnRefusal != nil {
		opts.OnRefusal(reason)
	}
	_ = BoundPacingRefusalCleanup(w, r)
	if status == http.StatusTooManyRequests {
		seconds := int64((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(max(1, seconds), 10))
	}
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

// UploadPacingFailure reports the paced-body timeout that terminated r, if any.
func UploadPacingFailure(ctx context.Context) (*UploadPacingError, bool) {
	body, ok := ctx.Value(uploadPacingKey{}).(*pacedUploadBody)
	if !ok {
		return nil, false
	}
	body.mu.Lock()
	defer body.mu.Unlock()
	return body.failure, body.failure != nil
}

// AdmitUploadPacing reserves the first upload grant within admission_timeout,
// before the body is read, 100 Continue is sent, or the request is forwarded.
// The grant carries into the first read. It is idempotent and returns false
// after writing a 429 or 503 refusal.
func AdmitUploadPacing(w http.ResponseWriter, r *http.Request) bool {
	body, ok := r.Context().Value(uploadPacingKey{}).(*pacedUploadBody)
	if !ok {
		return true
	}
	body.mu.Lock()
	if body.admitted {
		body.mu.Unlock()
		return true
	}
	body.admitted = true
	body.mu.Unlock()
	timeout := body.opts.AdmissionTimeout
	ctx, cancel := context.WithTimeout(body.waitCtx, timeout)
	grant, err := body.budget.Acquire(ctx, body.nextWant(downloadbudget.MaxChunk))
	cancel()
	if err == nil {
		body.mu.Lock()
		if body.done {
			body.mu.Unlock()
			_ = grant.Settle(0)
			return false
		}
		body.grant, body.used = grant, 0
		body.mu.Unlock()
		return true
	}
	if failure, failed := UploadPacingFailure(r.Context()); failed {
		w.Header().Set("Connection", "close")
		http.Error(w, "408 Request Timeout", failure.UploadPacingStatus())
		return false
	}
	if r.Context().Err() != nil && !errors.Is(err, context.DeadlineExceeded) {
		SetPacingReason(r.Context(), "upload_canceled")
		return false
	}
	reason, status := "admission_unavailable", http.StatusServiceUnavailable
	switch {
	case errors.Is(err, downloadbudget.ErrQueueFull):
		reason, status = "admission_queue_full", http.StatusTooManyRequests
	case errors.Is(err, context.DeadlineExceeded):
		reason, status = "admission_timeout", http.StatusTooManyRequests
	}
	refuseUpload(w, r, body.opts, reason, status, body.retryAfter())
	return false
}

// pacedUploadBody charges each byte read from the client once against the
// upload budget. Token waits never arm a read deadline; the stall window runs
// only while a grant is held and the client is being read. Timeouts apply the
// request's sticky read abort, so no future deadline is ever installed.
type pacedUploadBody struct {
	body    io.ReadCloser
	budget  *downloadbudget.Budget
	owner   *reqdeadline.Owner
	opts    UploadPacingOptions
	ctx     context.Context
	waitCtx context.Context
	cancel  context.CancelCauseFunc

	mu        sync.Mutex
	grant     *downloadbudget.Grant
	used      int64
	remaining int64 // declared bytes still expected, or -1
	reading   bool
	admitted  bool
	done      bool
	ended     bool // EOF, error or Close: the absolute timer no longer runs
	failure   *UploadPacingError
	stallLeft time.Duration
	absolute  *time.Timer
}

func newPacedUploadBody(ctx context.Context, cancel context.CancelCauseFunc, r *http.Request, budget *downloadbudget.Budget, owner *reqdeadline.Owner, opts UploadPacingOptions) *pacedUploadBody {
	b := &pacedUploadBody{
		body: r.Body, budget: budget, owner: owner, opts: opts,
		ctx: ctx, waitCtx: ctx, cancel: cancel,
		remaining: r.ContentLength, stallLeft: opts.ReadStallTimeout,
	}
	if b.remaining < 0 {
		b.remaining = -1
	}
	limit, reason := opts.MaxUploadDuration, UploadReasonDuration
	if r.ProtoMajor == 3 && opts.HTTP3ReadTimeout > 0 && opts.HTTP3ReadTimeout < limit {
		limit, reason = opts.HTTP3ReadTimeout, UploadReasonReadTimeout
	}
	if limit > 0 {
		b.absolute = time.AfterFunc(limit, func() { b.fail(reason) })
	}
	return b
}

func (b *pacedUploadBody) nextWant(n int64) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	want := min(n, downloadbudget.MaxChunk)
	if b.remaining > 0 {
		want = min(want, b.remaining)
	}
	return max(want, 1)
}

func (b *pacedUploadBody) retryAfter() time.Duration {
	rate := b.budget.Snapshot().Policy.Rate
	if rate <= 0 {
		return time.Second
	}
	return time.Duration(downloadbudget.MaxChunk) * time.Second / time.Duration(rate)
}

// fail records the first timeout, ends the current and future client reads,
// and cancels the forwarding context so a stalled upstream write also ends.
func (b *pacedUploadBody) fail(reason string) {
	b.mu.Lock()
	if b.failure != nil || b.done || (b.ended && reason != UploadReasonStall) {
		b.mu.Unlock()
		return
	}
	failure := &UploadPacingError{Reason: reason}
	b.failure = failure
	b.mu.Unlock()
	SetPacingReason(b.ctx, "upload_"+reason)
	if b.opts.OnFailure != nil {
		b.opts.OnFailure(reason)
	}
	_ = b.owner.Abort()
	b.cancel(failure)
}

func (b *pacedUploadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return b.body.Read(p)
	}
	b.mu.Lock()
	if b.failure != nil {
		err := b.failure
		b.mu.Unlock()
		return 0, err
	}
	if b.done {
		b.mu.Unlock()
		return 0, http.ErrBodyReadAfterClose
	}
	if b.grant == nil {
		b.mu.Unlock()
		grant, err := b.budget.Acquire(b.waitCtx, b.nextWant(int64(len(p))))
		b.mu.Lock()
		if err != nil {
			if b.failure != nil {
				err = b.failure
			}
			b.mu.Unlock()
			return 0, err
		}
		if b.done || b.failure != nil {
			err := b.failure
			b.mu.Unlock()
			_ = grant.Settle(0)
			if err == nil {
				return 0, http.ErrBodyReadAfterClose
			}
			return 0, err
		}
		b.grant, b.used = grant, 0
	}
	b.admitted = true
	limit := min(int64(len(p)), b.grant.Size()-b.used)
	b.reading = true
	stallLeft := b.stallLeft
	b.mu.Unlock()

	var stall *time.Timer
	if stallLeft > 0 {
		stall = time.AfterFunc(stallLeft, func() { b.fail(UploadReasonStall) })
	}
	start := b.opts.now()
	n, err := b.body.Read(p[:limit])
	if stall != nil {
		stall.Stop()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.reading = false
	if n > 0 {
		b.stallLeft = b.opts.ReadStallTimeout
	} else if b.stallLeft > 0 {
		b.stallLeft = max(time.Nanosecond, b.stallLeft-b.opts.now().Sub(start))
	}
	b.used += int64(n)
	if b.remaining > 0 {
		b.remaining = max(0, b.remaining-int64(n))
	}
	if err != nil {
		b.ended = true
		if b.absolute != nil {
			b.absolute.Stop()
		}
	}
	if err != nil || b.used == b.grant.Size() || b.done {
		_ = b.grant.Settle(b.used)
		b.grant, b.used = nil, 0
	}
	if b.failure != nil {
		return n, b.failure
	}
	return n, err
}

// Close ends the upload when the upstream finishes or abandons it.
func (b *pacedUploadBody) Close() error {
	b.end()
	return b.body.Close()
}

func (b *pacedUploadBody) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ended = true
	if b.absolute != nil {
		b.absolute.Stop()
	}
	if b.grant != nil && !b.reading {
		_ = b.grant.Settle(b.used)
		b.grant, b.used = nil, 0
	}
}

// finish runs when the handler returns. A read still in progress settles its
// own grant when it returns.
func (b *pacedUploadBody) finish() {
	b.end()
	b.mu.Lock()
	b.done = true
	b.mu.Unlock()
}
