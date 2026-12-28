// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/respwriter"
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

// UploadAdmissionError refuses an upload before any of its body is read: an
// exhausted initial admission (429) or a reload transition (503).
type UploadAdmissionError struct {
	Reason     string
	Status     int
	RetryAfter time.Duration
}

func (e *UploadAdmissionError) Error() string { return "upload pacing: " + e.Reason }

// UploadPacingStatus is the refusal status.
func (e *UploadAdmissionError) UploadPacingStatus() int { return e.Status }

var errUploadTransition = &UploadAdmissionError{Reason: "transition", Status: http.StatusServiceUnavailable}

// UploadPacingOptions configures one opted-in route.
type UploadPacingOptions struct {
	Methods           map[string]bool
	AdmissionTimeout  time.Duration
	ReadStallTimeout  time.Duration
	MaxUploadDuration time.Duration
	// TrackPoolBinding keeps the serving lease through the final paced read.
	// A publication that rebinds this route must drain the old pool's body.
	TrackPoolBinding bool
	// GlobalPool identifies uploads that use the directional parent directly.
	GlobalPool bool
	// RoutePool identifies the serving binding on a publication refusal.
	RoutePool string
	// DeferScopedRefusal requires a downstream pre-body admission checkpoint.
	DeferScopedRefusal bool
	// ListenerReadTimeout is the effective read_timeout of the listener. Token
	// waits are not socket reads, so the transport deadline cannot end them;
	// the paced body applies it as an absolute bound on every protocol.
	ListenerReadTimeout time.Duration
	OnSelection         func(outcome string)
	OnRefusal           func(reason string)
	OnFailure           func(reason string)
	// now is a test seam.
	now func() time.Time
}

type uploadPacingKey struct{}

type unpacedUploadKey struct{}

type pacingPreBodyRefusalKey struct{}

type pacingPluginRefusalKey struct{}

// WithPacingPreBodyRefusal lets the selected route refuse after header
// inspection but before a body consumer could trigger 100 Continue.
func WithPacingPreBodyRefusal(ctx context.Context, refuse func(http.ResponseWriter, *http.Request) int) context.Context {
	return context.WithValue(ctx, pacingPreBodyRefusalKey{}, refuse)
}

func HasPacingPreBodyRefusal(ctx context.Context) bool {
	_, ok := ctx.Value(pacingPreBodyRefusalKey{}).(func(http.ResponseWriter, *http.Request) int)
	return ok
}

// WithPacingPluginRefusal defers a named-route refusal until after ordinary
// header middleware has had a chance to handle the request.
func WithPacingPluginRefusal(ctx context.Context, refuse func(http.ResponseWriter, *http.Request) int) context.Context {
	ctx = context.WithValue(ctx, pacingPreBodyRefusalKey{}, refuse)
	return context.WithValue(ctx, pacingPluginRefusalKey{}, true)
}

func HasPacingPluginRefusal(ctx context.Context) bool {
	value, _ := ctx.Value(pacingPluginRefusalKey{}).(bool)
	return value
}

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
				opts.trackUnpaced(next).ServeHTTP(w, r)
				return
			}
			selection, ok := downloadbudget.UploadSelectionFromContext(r.Context())
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			if selection.Err != nil {
				if opts.DeferScopedRefusal && errors.Is(selection.Err, downloadbudget.ErrScopedTransition) {
					opts.deferScopedRefusal(next, w, r)
					return
				}
				reason := "unavailable"
				if errors.Is(selection.Err, downloadbudget.ErrTransition) {
					reason = "transition"
				}
				opts.observeSelection("rejected_" + reason)
				refuseUpload(w, r, opts, reason, http.StatusServiceUnavailable, 0)
				return
			}
			if selection.Budget == nil {
				if selection.Pacer != nil {
					selection.Budget = nil
				} else {
					// Disabled: the lease is held through the body phase so an
					// enable drains or refuses this unpaced body.
					opts.observeSelection("disabled")
					opts.trackUnpaced(next).ServeHTTP(w, r)
					return
				}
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
			if r.ProtoMajor == 1 {
				// The origin may answer before the body ends. Without full
				// duplex net/http would drain the slow client before sending
				// that response; finish ends the unread body instead.
				if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
					opts.observeSelection("rejected_request")
					refuseUpload(w, r, opts, "unsupported_request", http.StatusServiceUnavailable, 0)
					return
				}
			}
			budget := selection.Pacer
			if budget == nil && selection.Budget != nil {
				budget = selection.Budget
			}
			opts.observeSelection("selected")
			ctx, cancel := context.WithCancelCause(r.Context())
			defer cancel(nil)
			body := newPacedUploadBody(ctx, cancel, r, budget, selection.Lease, owner, opts)
			if selection.Lease != nil {
				selection.Lease.TakeBodyOwnership()
			}
			defer body.finish()
			ctx = context.WithValue(ctx, uploadPacingKey{}, body)
			// The absolute bound covers forwarding until the upstream has the
			// whole body, not only the client reads.
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				WroteRequest: func(httptrace.WroteRequestInfo) { body.forwarded() },
			})
			r = r.WithContext(ctx)
			r.Body = body
			next.ServeHTTP(w, r)
		})
	}
}

// TrackUnpacedUpload holds the boundary's unpaced upload lease through the
// request's body phase only: it begins before the first body read, which a
// reload that makes this request newly eligible refuses with 503, and ends at
// EOF, a read error or Close, so a long response never holds a reload. A
// request the boundary already fenced is refused with 503 before its body is
// read or dispatched, whatever this generation's own policy for its route.
func TrackUnpacedUpload(next http.Handler) http.Handler {
	return UploadPacingOptions{}.trackUnpaced(next)
}

// UnpacedUploadRoute is TrackUnpacedUpload for a route that is not opted in,
// reporting fenced refusals through opts.
func UnpacedUploadRoute(opts UploadPacingOptions) Middleware {
	return opts.trackUnpaced
}

func (opts UploadPacingOptions) trackUnpaced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selection, ok := downloadbudget.UploadSelectionFromContext(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if selection.Lease == nil && errors.Is(selection.Err, downloadbudget.ErrTransition) {
			if opts.DeferScopedRefusal && errors.Is(selection.Err, downloadbudget.ErrScopedTransition) {
				opts.deferScopedRefusal(next, w, r)
				return
			}
			opts.observeSelection("rejected_transition")
			refuseUpload(w, r, opts, "transition", http.StatusServiceUnavailable, 0)
			return
		}
		if selection.Lease == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.Body == nil || r.Body == http.NoBody {
			selection.Lease.Done()
			next.ServeHTTP(w, r)
			return
		}
		body := &unpacedUploadBody{ReadCloser: r.Body, lease: selection.Lease, ctx: r.Context(), opts: opts}
		selection.Lease.TakeBodyOwnership()
		defer body.release()
		r = r.WithContext(context.WithValue(r.Context(), unpacedUploadKey{}, body))
		r.Body = body
		next.ServeHTTP(w, r)
	})
}

func (opts UploadPacingOptions) deferScopedRefusal(next http.Handler, w http.ResponseWriter, r *http.Request) {
	ctx := WithPacingPreBodyRefusal(r.Context(), func(w http.ResponseWriter, r *http.Request) int {
		opts.observeSelection("rejected_transition")
		refuseUpload(w, r, opts, "transition", http.StatusServiceUnavailable, 0)
		return http.StatusServiceUnavailable
	})
	next.ServeHTTP(w, r.WithContext(ctx))
}

type unpacedUploadBody struct {
	io.ReadCloser
	lease *downloadbudget.UnpacedLease
	ctx   context.Context
	opts  UploadPacingOptions
	mu    sync.Mutex
	begun bool
	stop  error
	reads int
}

func (b *unpacedUploadBody) begin() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.beginLocked()
}

func (b *unpacedUploadBody) beginLocked() error {
	// Inspection may already have consumed the body before proxy admission.
	if b.begun {
		return nil
	}
	if b.stop != nil {
		return b.stop
	}
	if err := b.lease.Begin(); err != nil {
		b.stopLocked(errUploadTransition)
		recordUploadRefusal(b.ctx, b.opts, errUploadTransition.Reason)
		return errUploadTransition
	}
	b.begun = true
	return nil
}

func (b *unpacedUploadBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.stop != nil {
		err := b.stop
		b.mu.Unlock()
		return 0, err
	}
	if err := b.beginLocked(); err != nil {
		b.mu.Unlock()
		return 0, err
	}
	b.reads++
	b.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	b.mu.Lock()
	b.reads--
	b.stopLocked(err)
	b.mu.Unlock()
	return n, err
}

func (b *unpacedUploadBody) stopLocked(err error) {
	if b.stop == nil {
		b.stop = err
	}
	if b.stop != nil && b.reads == 0 {
		b.lease.Done()
	}
}

func (b *unpacedUploadBody) Close() error {
	b.release()
	return b.ReadCloser.Close()
}

func (b *unpacedUploadBody) release() {
	b.mu.Lock()
	b.stopLocked(errUploadTransition)
	b.mu.Unlock()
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
	return pacingGRPCRequest(r)
}

func refuseUpload(w http.ResponseWriter, r *http.Request, opts UploadPacingOptions, reason string, status int, retryAfter time.Duration) {
	recordUploadRefusal(r.Context(), opts, reason)
	writeUploadRefusal(w, r, status, retryAfter)
}

func recordUploadRefusal(ctx context.Context, opts UploadPacingOptions, reason string) {
	SetPacingReason(ctx, "upload_"+reason)
	if reason == "transition" {
		SetPacingRouteBinding(ctx, "upload", opts.RoutePool)
	}
	if opts.OnRefusal != nil {
		opts.OnRefusal(reason)
	}
}

func writeUploadRefusal(w http.ResponseWriter, r *http.Request, status int, retryAfter time.Duration) {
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
	failure := body.observedFailure()
	return failure, failure != nil
}

// observedFailure returns the recorded timeout. An expired listener deadline
// is recorded first: on HTTP/1 the transport's own read deadline cancels the
// request context, which the proxy can observe before the absolute timer
// runs. A client that disconnects before the deadline is not a timeout.
func (b *pacedUploadBody) observedFailure() *UploadPacingError {
	b.mu.Lock()
	failure := b.failure
	due := failure == nil && !b.done && !b.disarmed && b.reason == UploadReasonReadTimeout &&
		!b.deadline.IsZero() && !b.opts.now().Before(b.deadline)
	b.mu.Unlock()
	if !due {
		return failure
	}
	b.fail(UploadReasonReadTimeout)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failure
}

// AdmitUploadPacing runs before the first body-consuming operation, after the
// route's header-only checks: before WAF body inspection, 100 Continue or
// forwarding. A paced upload reserves its transfer slot and first grant within
// admission_timeout; the grant carries into the first read. An unpaced upload
// begins its body phase, which a reload transition can refuse. It is
// idempotent and returns false after answering the request.
func AdmitUploadPacing(w http.ResponseWriter, r *http.Request) bool {
	_, ok := UploadPacingAdmission(w, r)
	return ok
}

// UploadPacingAdmission is AdmitUploadPacing that also returns the refusal
// status written, or 0 when the client had already gone.
func UploadPacingAdmission(w http.ResponseWriter, r *http.Request) (int, bool) {
	if status, ok := PacingPreBodyAdmission(w, r); !ok {
		return status, false
	}
	if tracked, ok := r.Context().Value(unpacedUploadKey{}).(*unpacedUploadBody); ok {
		if tracked.begin() == nil {
			return 0, true
		}
		SetPacingReason(r.Context(), "upload_transition")
		writeUploadRefusal(w, r, http.StatusServiceUnavailable, 0)
		return http.StatusServiceUnavailable, false
	}
	body, ok := r.Context().Value(uploadPacingKey{}).(*pacedUploadBody)
	if !ok {
		return 0, true
	}
	err := body.admit()
	if err == nil {
		return 0, true
	}
	var timeout *UploadPacingError
	var refused *UploadAdmissionError
	switch {
	case errors.As(err, &timeout):
		w.Header().Set("Connection", "close")
		http.Error(w, "408 Request Timeout", timeout.UploadPacingStatus())
		return timeout.UploadPacingStatus(), false
	case errors.As(err, &refused):
		writeUploadRefusal(w, r, refused.Status, refused.RetryAfter)
		return refused.Status, false
	default:
		SetPacingReason(r.Context(), "upload_canceled")
		return 0, false
	}
}

// PacingPreBodyAdmission applies a selected route's deferred refusal before its action.
func PacingPreBodyAdmission(w http.ResponseWriter, r *http.Request) (int, bool) {
	if refuse, ok := r.Context().Value(pacingPreBodyRefusalKey{}).(func(http.ResponseWriter, *http.Request) int); ok {
		return refuse(w, r), false
	}
	return 0, true
}

// pacedUploadBody charges each byte read from the client once against the
// upload budget. Token waits never arm a read deadline; the stall window runs
// only while a grant is held and the client is being read. Timeouts apply the
// request's sticky read abort, so no future deadline is ever installed.
type pacedUploadBody struct {
	body     io.ReadCloser
	budget   downloadbudget.PacingBudget
	lease    *downloadbudget.UnpacedLease
	owner    *reqdeadline.Owner
	opts     UploadPacingOptions
	ctx      context.Context
	waitCtx  context.Context
	stopWait context.CancelFunc
	cancel   context.CancelCauseFunc
	h1       bool

	admitOnce sync.Once
	admitErr  error

	mu        sync.Mutex
	slot      downloadbudget.PacingTransferSlot
	waiting   bool // a grant wait is using slot
	ended     bool // the transfer needs no further grants
	grant     downloadbudget.PacingGrant
	used      int64
	remaining int64 // declared bytes still expected, or -1
	reading   bool
	closing   bool
	closed    bool
	done      bool
	complete  bool // the client body reached its end
	disarmed  bool // the absolute bound no longer runs
	failure   *UploadPacingError
	stallLeft time.Duration
	absolute  *time.Timer
	deadline  time.Time // absolute bound, or zero
	reason    string    // timeout reason at deadline
}

func newPacedUploadBody(ctx context.Context, cancel context.CancelCauseFunc, r *http.Request, budget downloadbudget.PacingBudget, lease *downloadbudget.UnpacedLease, owner *reqdeadline.Owner, opts UploadPacingOptions) *pacedUploadBody {
	waitCtx, stopWait := context.WithCancel(ctx)
	b := &pacedUploadBody{
		body: r.Body, budget: budget, lease: lease, owner: owner, opts: opts,
		ctx: ctx, waitCtx: waitCtx, stopWait: stopWait, cancel: cancel, h1: r.ProtoMajor == 1,
		remaining: r.ContentLength, stallLeft: opts.ReadStallTimeout,
	}
	if b.remaining < 0 {
		b.remaining = -1
	}
	// max_upload_duration starts with pacing; the listener read_timeout keeps
	// the deadline the request already has. On HTTP/1 that is the transport's
	// own deadline, which started before the request header was read.
	now := opts.now()
	if opts.MaxUploadDuration > 0 {
		b.deadline, b.reason = now.Add(opts.MaxUploadDuration), UploadReasonDuration
	}
	if listener := listenerReadDeadline(r, owner, opts); !listener.IsZero() && (b.deadline.IsZero() || listener.Before(b.deadline)) {
		b.deadline, b.reason = listener, UploadReasonReadTimeout
	}
	if !b.deadline.IsZero() {
		reason := b.reason
		b.absolute = time.AfterFunc(max(0, b.deadline.Sub(now)), func() { b.fail(reason) })
	}
	return b
}

// listenerReadDeadline is the request's absolute listener read deadline, or
// zero without one: the earlier of the HTTP/1 transport deadline and
// read_timeout measured from the serving boundary.
func listenerReadDeadline(r *http.Request, owner *reqdeadline.Owner, opts UploadPacingOptions) time.Time {
	var deadline time.Time
	if opts.ListenerReadTimeout > 0 {
		deadline = owner.Created().Add(opts.ListenerReadTimeout)
	}
	if transport, ok := respwriter.RequestReadDeadline(r); ok && !transport.IsZero() && (deadline.IsZero() || transport.Before(deadline)) {
		deadline = transport
	}
	return deadline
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

// admit reserves a transfer slot and the first grant within admission_timeout.
// Only this initial wait can refuse with 429; once admitted, chunk waits use
// the slot and are bounded by the absolute deadline and cancellation.
func (b *pacedUploadBody) admit() error {
	b.admitOnce.Do(func() { b.admitErr = b.admitLocked() })
	return b.admitErr
}

func (b *pacedUploadBody) admitLocked() error {
	// An upload whose absolute deadline already passed is refused before
	// dispatch rather than racing the timer for a grant.
	if !b.deadline.IsZero() && !b.opts.now().Before(b.deadline) {
		b.fail(b.reason)
	}
	b.mu.Lock()
	failure := b.failure
	b.mu.Unlock()
	if failure != nil {
		return failure
	}
	if b.lease != nil && b.lease.Check() != nil {
		recordUploadRefusal(b.ctx, b.opts, errUploadTransition.Reason)
		return errUploadTransition
	}
	slot, err := b.budget.PacingReserveTransfer()
	if err == nil {
		wait := b.waitCtx
		if b.lease != nil {
			var stop func()
			wait, stop = b.lease.AdmissionContext(wait)
			defer stop()
		}
		ctx, cancel := context.WithTimeout(wait, b.opts.AdmissionTimeout)
		var grant downloadbudget.PacingGrant
		grant, err = slot.Acquire(ctx, b.nextWant(downloadbudget.MaxChunk))
		cancel()
		if errors.Is(context.Cause(wait), downloadbudget.ErrTransition) {
			if grant != nil {
				_ = grant.Settle(0)
			}
			slot.Release()
			recordUploadRefusal(b.ctx, b.opts, errUploadTransition.Reason)
			return errUploadTransition
		}
		if err == nil {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.closing || b.done || b.ended || b.failure != nil {
				_ = grant.Settle(0)
				slot.Release()
				if b.failure != nil {
					return b.failure
				}
				return http.ErrBodyReadAfterClose
			}
			if b.lease != nil && b.beginPacedLease() != nil {
				_ = grant.Settle(0)
				slot.Release()
				recordUploadRefusal(b.ctx, b.opts, errUploadTransition.Reason)
				return errUploadTransition
			}

			b.slot, b.grant, b.used = slot, grant, 0
			if b.lease != nil && !b.opts.TrackPoolBinding {
				b.lease.Done()
			}
			return nil
		}
		slot.Release()
	}
	b.mu.Lock()
	failure = b.failure
	b.mu.Unlock()
	if failure != nil {
		return failure
	}
	if b.lease != nil && b.lease.Check() != nil {
		recordUploadRefusal(b.ctx, b.opts, errUploadTransition.Reason)
		return errUploadTransition
	}
	if b.waitCtx.Err() != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	refused := &UploadAdmissionError{Reason: "admission_unavailable", Status: http.StatusServiceUnavailable}
	switch {
	case errors.Is(err, downloadbudget.ErrQueueFull):
		refused.Reason, refused.Status = "admission_queue_full", http.StatusTooManyRequests
	case errors.Is(err, context.DeadlineExceeded):
		refused.Reason, refused.Status = "admission_timeout", http.StatusTooManyRequests
	}
	if refused.Status == http.StatusTooManyRequests {
		refused.RetryAfter = b.retryAfter()
	}
	recordPacingBudgetFailure(b.ctx, "upload", b.budget, err)
	recordUploadRefusal(b.ctx, b.opts, refused.Reason)
	return refused
}

func (b *pacedUploadBody) beginPacedLease() error {
	if b.opts.GlobalPool {
		return b.lease.BeginGlobalUpload()
	}
	return b.lease.Begin()
}

// fail records the first timeout, ends the current and future client reads,
// and cancels the forwarding context so a stalled upstream write also ends.
func (b *pacedUploadBody) fail(reason string) {
	b.mu.Lock()
	if b.failure != nil || b.done || (b.disarmed && reason != UploadReasonStall) ||
		(b.lease != nil && b.lease.CommittedRevocation()) {
		b.mu.Unlock()
		return
	}
	failure := &UploadPacingError{Reason: reason}
	// A reader that sees failure can immediately record the request outcome.
	SetPacingReason(b.ctx, "upload_"+reason)
	b.failure = failure
	slot := b.endTransferLocked()
	b.mu.Unlock()
	if slot != nil {
		slot.Release()
	}
	// Publish the typed cause before interrupting the transport. Aborting an
	// HTTP/1 read can cancel the parent request context first, which would make
	// the child context retain plain context.Canceled instead.
	b.cancel(failure)
	if b.opts.OnFailure != nil {
		b.opts.OnFailure(reason)
	}
	_ = b.owner.Abort()
}

// disarm ends the absolute bound once the upstream has the whole body.
func (b *pacedUploadBody) disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.disarmed = true
	if b.absolute != nil {
		b.absolute.Stop()
	}
}

// forwarded runs once the upstream has the whole body: the absolute bound
// ends and the transfer slot returns while the origin still responds.
func (b *pacedUploadBody) forwarded() {
	b.disarm()
	b.endTransfer()
}

// endTransfer returns the transfer slot exactly once. A grant wait in flight
// keeps it until the wait returns, so the waiter queue stays bounded.
func (b *pacedUploadBody) endTransfer() {
	b.mu.Lock()
	slot := b.endTransferLocked()
	b.mu.Unlock()
	if slot != nil {
		slot.Release()
	}
}

func (b *pacedUploadBody) endTransferLocked() downloadbudget.PacingTransferSlot {
	b.ended = true
	if b.waiting {
		return nil
	}
	slot := b.slot
	b.slot = nil
	return slot
}

func (b *pacedUploadBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return b.body.Read(p)
	}
	if err := b.admit(); err != nil {
		return 0, err
	}
	b.mu.Lock()
	if b.failure != nil {
		err := b.failure
		b.mu.Unlock()
		return 0, err
	}
	if b.closing || b.done {
		b.mu.Unlock()
		return 0, http.ErrBodyReadAfterClose
	}
	if b.grant == nil && b.slot == nil {
		// The transfer ended: the body is complete or abandoned.
		complete := b.complete
		b.mu.Unlock()
		if complete {
			return b.body.Read(p)
		}
		return 0, http.ErrBodyReadAfterClose
	}
	if b.grant == nil {
		slot := b.slot
		b.waiting = true
		b.mu.Unlock()
		grant, err := slot.Acquire(b.waitCtx, b.nextWant(int64(len(p))))
		b.mu.Lock()
		b.waiting = false
		if b.ended && b.slot != nil {
			b.slot = nil
			slot.Release()
		}
		if err != nil {
			if b.failure != nil {
				err = b.failure
			}
			b.releaseFinishedLeaseLocked()
			b.mu.Unlock()
			return 0, err
		}
		if b.closing || b.done || b.ended || b.failure != nil {
			err := b.failure
			_ = grant.Settle(0)
			b.releaseFinishedLeaseLocked()
			b.mu.Unlock()
			if err == nil {
				return 0, http.ErrBodyReadAfterClose
			}
			return 0, err
		}
		b.grant, b.used = grant, 0
	}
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
	if err != nil && !errors.Is(err, io.EOF) {
		// Records a due listener timeout as the cause before the error surfaces.
		_ = b.observedFailure()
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
	if errors.Is(err, io.EOF) || b.remaining == 0 {
		b.complete = true
	}
	if err != nil || b.used == b.grant.Size() || b.closing || b.done || b.complete {
		_ = b.grant.Settle(b.used)
		b.grant, b.used = nil, 0
	}
	if b.complete {
		// No further grant is needed once the client body has ended.
		if b.lease != nil && b.opts.TrackPoolBinding {
			defer b.lease.Done()
		}
		if slot := b.endTransferLocked(); slot != nil {
			defer slot.Release()
		}
	} else {
		b.releaseFinishedLeaseLocked()
	}
	if b.failure != nil {
		return n, b.failure
	}
	return n, err
}

// Close returns any unused grant and the transfer slot when the upstream
// finishes or abandons the body. The absolute bound keeps running until the
// upstream has the body or the handler returns. An HTTP/1 body abandoned
// before its end is aborted first: net/http's own Close would otherwise wait
// for a blocked client read and drain the remainder at the client's pace,
// holding the handler, and with it the end of the response.
func (b *pacedUploadBody) Close() error {
	b.mu.Lock()
	b.closing = true
	abandoned := b.h1 && !b.complete && b.failure == nil
	b.mu.Unlock()
	b.stopWait()
	if abandoned {
		_ = b.owner.AbortForConnectionClose()
	}
	b.settleIdle()
	b.endTransfer()
	err := b.body.Close()
	b.mu.Lock()
	b.closed = true
	b.releaseFinishedLeaseLocked()
	b.mu.Unlock()
	return err
}

func (b *pacedUploadBody) releaseFinishedLeaseLocked() {
	if (b.closed || b.done) && !b.reading && !b.waiting && b.lease != nil {
		b.lease.Done()
	}
}

func (b *pacedUploadBody) settleIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.grant != nil && !b.reading {
		_ = b.grant.Settle(b.used)
		b.grant, b.used = nil, 0
	}
}

// finish runs when the handler returns. A read still in progress settles its
// own grant when it returns. An HTTP/1 body the client has not finished is
// ended so net/http neither drains it nor reuses the connection.
func (b *pacedUploadBody) finish() {
	b.disarm()
	b.stopWait()
	b.settleIdle()
	b.endTransfer()
	b.mu.Lock()
	b.done = true
	b.releaseFinishedLeaseLocked()
	incomplete := b.h1 && !b.complete
	b.mu.Unlock()
	if incomplete {
		_ = b.owner.AbortForConnectionClose()
	}
}
