// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/affinity"
	"jul/internal/resilience"
)

// StopReason is the bounded set of reasons a retry sequence stopped. It is
// closed by design (ADR 0017 constraint 6): it is safe as a metric label and as
// a log field, and an unrecognized condition is not permitted to invent a new
// value.
type StopReason string

const (
	// StopNone means a retry is permitted.
	StopNone StopReason = ""
	// StopSuccess means the attempt succeeded; nothing was stopped.
	StopSuccess StopReason = "success"
	// StopAttempts means the attempt cap was reached.
	StopAttempts StopReason = "attempts_exhausted"
	// StopNotRetryable means the request itself may not be replayed: a method
	// whose retry is not safe, or a body that cannot be rewound.
	StopNotRetryable StopReason = "not_retryable"
	// StopResponseStarted means a byte may already have reached the client, so
	// there is nothing left to retry into. It dominates every other signal.
	StopResponseStarted StopReason = "response_started"
	// StopTerminalError means the failure is deterministic and would repeat: a
	// TLS identity mismatch is the same mismatch against every backend.
	StopTerminalError StopReason = "terminal_error"
	// StopCancelled means the client went away.
	StopCancelled StopReason = "cancelled"
	// StopDeadline means the overall retry deadline left no room for another
	// attempt.
	StopDeadline StopReason = "deadline_exceeded"
	// StopRetryAfter means an accepted upstream Retry-After hint exceeded the
	// configured backoff or remaining deadline envelope.
	StopRetryAfter StopReason = "retry_after_exceeded"
	// StopBudget means the pool's retry budget is spent.
	StopBudget StopReason = "budget_exhausted"
	// StopNoBackend means no untried eligible backend remains.
	StopNoBackend StopReason = "no_untried_backend"
)

// StopReasons returns every non-empty StopReason outcome in canonical order, so
// metric cardinality tests can assert exact label-set equality.
func StopReasons() []StopReason {
	return []StopReason{
		StopSuccess,
		StopAttempts,
		StopNotRetryable,
		StopResponseStarted,
		StopTerminalError,
		StopCancelled,
		StopDeadline,
		StopRetryAfter,
		StopBudget,
		StopNoBackend,
	}
}

// RetryTrigger identifies why a retry attempt was scheduled, for bounded trace
// annotation without exposing raw errors or status codes.
type RetryTrigger string

const (
	RetryTriggerTransport   RetryTrigger = "transport"
	RetryTriggerApplication RetryTrigger = "application"
)

// Decision is everything the retry rule needs, gathered by the adapter. It is a
// value: the rule that consumes it is pure, so the same eligibility can be
// evaluated by the HTTP transport, the CGI adapters and the transcoder without
// any of them re-deriving it, and tested exhaustively without a network.
type Decision struct {
	// Err is the failure that ended the attempt.
	Err error
	// ApplicationRetry records an opt-in retryable application outcome when Err
	// is nil.
	ApplicationRetry bool
	// Attempts counts attempts already made, including the one that just failed.
	Attempts int
	// MaxAttempts caps them. 0 means "every distinct backend once", which the
	// backend supply bounds instead.
	MaxAttempts int
	// ResponseStarted records that a byte may already have reached the client.
	ResponseStarted bool
	// Replayable records that the request may be sent again: a retry-safe method
	// with a body that is absent or rewindable.
	Replayable bool
	// Terminal records a deterministic failure that would repeat identically
	// against any backend.
	Terminal bool
	// Remaining is what is left of the overall deadline. A non-positive value
	// stops the sequence. Callers with no deadline pass a positive sentinel.
	Remaining time.Duration
	// UntriedBackend records that an eligible backend nobody has tried remains.
	UntriedBackend bool
	// BudgetAllows records that the pool's retry budget permitted this retry.
	// Evaluating it consumes budget, so the caller evaluates it last.
	BudgetAllows bool
}

// Retryable applies ADR 0017's eligibility rule. Every condition must hold, and
// the returned reason names the first one that did not.
//
// The order is not arbitrary. Conditions that describe what already happened to
// the client come before conditions that describe what Jul is willing to spend,
// because a request whose response has started cannot be retried no matter how
// much budget or deadline remains — reporting "budget exhausted" for it would
// send an operator to tune the wrong control.
func Retryable(d Decision) StopReason {
	switch {
	case d.Err == nil && !d.ApplicationRetry:
		return StopSuccess
	case d.ResponseStarted:
		return StopResponseStarted
	case !d.Replayable:
		return StopNotRetryable
	case d.Terminal:
		return StopTerminalError
	case errors.Is(d.Err, context.Canceled):
		return StopCancelled
	case d.MaxAttempts > 0 && d.Attempts >= d.MaxAttempts:
		return StopAttempts
	case d.Remaining <= 0:
		return StopDeadline
	case !d.UntriedBackend:
		return StopNoBackend
	case !d.BudgetAllows:
		return StopBudget
	}
	return StopNone
}

// backoffFor returns the jittered delay before attempt number n (1-based: the
// delay after the first failure is n=1), clamped by max and then by what is
// left of the overall deadline.
//
// Jitter is full — uniform over [0, d) rather than d/2 ± d/2 — because the
// failure mode being defended against is synchronised failover: every client of
// a backend that just died computes the same interval and returns together.
// Halving the spread halves the defence for no benefit.
//
// ok is false when the deadline leaves no room to sleep and still attempt, in
// which case the caller must stop rather than sleep into a guaranteed failure.
func backoffFor(n int, initial, max, remaining time.Duration, jitter func(time.Duration) time.Duration) (time.Duration, bool) {
	if initial <= 0 {
		return 0, remaining > 0
	}
	d := initial
	for i := 1; i < n && d < max; i++ {
		d *= 2
		if d <= 0 { // overflow; max clamps below anyway
			d = max
			break
		}
	}
	if max > 0 && d > max {
		d = max
	}
	d = jitter(d)
	// Room for the sleep alone is not enough: waking at the deadline only
	// converts one failure into a slower one.
	if d >= remaining {
		return 0, false
	}
	return d, true
}

// fullJitter draws uniformly from [0, d).
func fullJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d)))
}

// retryBudgetWindow is the trailing accounting window. Two of them are live at
// once, so the effective window is between one and two of these wide.
const retryBudgetWindow = 10 * time.Second

// minFreeRetries is the floor of retries permitted regardless of ratio, so a
// pool with almost no traffic can still fail over. Without it a budget would
// make the first request after an idle period unretryable, which is exactly
// when a stale connection is most likely.
const minFreeRetries = 3

// budgetWindow is one immutable-epoch accounting bucket. Rotation acquires the
// budget's write lock once per window so the previous bucket's final totals are
// copied atomically with respect to concurrent RLock primary/retry updates.
type budgetWindow struct {
	epoch         int64
	prevPrimaries int64
	prevRetries   int64
	primaries     atomic.Int64
	retries       atomic.Int64
}

// Budget is the pool-scoped retry allowance: over a trailing window, retries
// are permitted while
//
//	retries < floor(primaries * percent / 100) + minFreeRetries
//
// It bounds upstream load at (1 + percent/100) × client load + a small floor,
// which is the difference between a failing backend being helped and being
// finished off by the mechanism meant to route around it.
//
// The window is deliberately not weighted across the two buckets. A weighted
// estimate would make the counter approximate. An exact bound over a window
// whose width varies between W and 2W is more useful than an approximate bound
// over a window of exactly W.
//
// A retry is charged in the bucket where it dispatches. A reservation limits
// how many retries can wait in backoff, and dispatch rechecks the allowance
// because the primaries that funded the reservation may have aged out or the
// percentage may have changed. When older primaries expire, the stored ratio
// can briefly exceed the limit. New dispatches wait for the allowance to recover.
//
// The counters live here, on the pool, and a policy swap changes only percent.
// That is what stops a reload from handing out a fresh burst of retries: an
// operator reloading during an incident is the least appropriate moment to
// forgive the retry load that helped cause it.
type Budget struct {
	mu      sync.RWMutex
	percent atomic.Int64
	pending atomic.Int64
	win     atomic.Pointer[budgetWindow]
	// now is the clock seam. Tests substitute it to make window rotation
	// deterministic; production never sets it.
	now func() time.Time
}

// NewBudget builds a budget for the given percentage. 0 is unbudgeted.
func NewBudget(percent int) *Budget {
	b := &Budget{now: time.Now}
	b.percent.Store(int64(percent))
	b.win.Store(&budgetWindow{epoch: time.Now().UnixNano() / int64(retryBudgetWindow)})
	return b
}

// SetPercent swaps the allowance without touching the accumulated window.
func (b *Budget) SetPercent(percent int) {
	b.mu.Lock()
	b.percent.Store(int64(percent))
	b.mu.Unlock()
}

// Percent returns the current allowance; 0 is unbudgeted.
func (b *Budget) Percent() int { return int(b.percent.Load()) }

// window returns the live bucket, rotating first under mu.Lock if the epoch
// advanced so no concurrent Primary/Allow can mutate the outgoing bucket after
// its totals are copied into next.
func (b *Budget) window() *budgetWindow {
	return b.windowAt(b.now().UnixNano() / int64(retryBudgetWindow))
}

func (b *Budget) windowAt(epoch int64) *budgetWindow {
	if w := b.win.Load(); w.epoch >= epoch {
		return w
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.windowAtLocked(epoch)
}

func (b *Budget) windowAtLocked(epoch int64) *budgetWindow {
	w := b.win.Load()
	if w.epoch >= epoch {
		return w
	}
	next := &budgetWindow{epoch: epoch}
	if epoch == w.epoch+1 {
		next.prevPrimaries = w.primaries.Load()
		next.prevRetries = w.retries.Load()
	}
	b.win.Store(next)
	return next
}

// Primary records a first attempt. Primaries accrue automatically, so the
// budget needs no separate success signal.
func (b *Budget) Primary() {
	if b.percent.Load() <= 0 {
		return
	}
	epoch := b.now().UnixNano() / int64(retryBudgetWindow)
	for {
		b.mu.RLock()
		w := b.win.Load()
		if w.epoch >= epoch {
			w.primaries.Add(1)
			b.mu.RUnlock()
			return
		}
		b.mu.RUnlock()
		b.windowAt(epoch)
	}
}

// Allow consumes one retry if the budget permits it. It is exact under
// concurrency: reservations, commits and epoch rotations serialize under mu
// while hot-path primaries stay concurrent under RLock.
func (b *Budget) Allow() bool {
	ok, commit, _ := b.Reserve()
	return ok && commit(nil) == nil
}

// Reserve claims an in-flight retry reservation that stays counted across
// window rotations during backoff. Its commit checks cancellation and the live
// allowance before charging the retry to the active window. Either commit or
// refund releases the reservation exactly once.
func (b *Budget) Reserve() (bool, func(context.Context) error, func()) {
	if b.percent.Load() <= 0 {
		return true, b.commitUnreserved, func() {}
	}
	b.mu.Lock()
	percent := b.percent.Load()
	epoch := b.now().UnixNano() / int64(retryBudgetWindow)
	w := b.windowAtLocked(epoch)
	total := w.retries.Load() + w.prevRetries + b.pending.Load()
	primaries := w.primaries.Load() + w.prevPrimaries
	if percent > 0 && total >= primaries*percent/100+minFreeRetries {
		b.mu.Unlock()
		return false, nil, nil
	}
	b.pending.Add(1)
	b.mu.Unlock()

	var done sync.Once
	result := context.Canceled
	commit := func(ctx context.Context) error {
		done.Do(func() {
			b.mu.Lock()
			b.pending.Add(-1)
			result = b.commitLocked(ctx)
			b.mu.Unlock()
		})
		return result
	}
	refund := func() {
		done.Do(func() {
			b.mu.Lock()
			b.pending.Add(-1)
			b.mu.Unlock()
		})
	}
	return true, commit, refund
}

// commitUnreserved avoids locking for an unbudgeted retry. If a reload has
// enabled the budget since scheduling, dispatch goes through the live gate.
func (b *Budget) commitUnreserved(ctx context.Context) error {
	if b.percent.Load() <= 0 {
		if ctx != nil {
			return ctx.Err()
		}
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.commitLocked(ctx)
}

func (b *Budget) commitLocked(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	percent := b.percent.Load()
	if percent <= 0 {
		return nil
	}
	epoch := b.now().UnixNano() / int64(retryBudgetWindow)
	w := b.windowAtLocked(epoch)
	primaries := w.primaries.Load() + w.prevPrimaries
	// Pending reservations compete for this allowance when they dispatch.
	if w.retries.Load()+w.prevRetries >= primaries*percent/100+minFreeRetries {
		return errRetryBudgetExhausted
	}
	w.retries.Add(1)
	return nil
}

// BudgetStatus is a point-in-time read of the retry allowance, for the admin
// API. It is observational only: reading it consumes nothing.
type BudgetStatus struct {
	// Percent is the configured allowance. 0 means unbudgeted.
	Percent int
	// Primaries and Retries are the trailing-window counts the ratio is taken
	// over. They span between one and two window widths, by design.
	Primaries int64
	Retries   int64
	// Remaining is how many more retries Allow would grant right now, floored
	// at zero. It can read zero while Percent is non-zero, which is the whole
	// point of the budget and the thing an operator needs to see when retries
	// are being denied.
	Remaining int64
}

// Status reports the budget without consuming from it.
//
// It deliberately does not call Allow: a diagnostic that spends the allowance
// it is reporting on would deny a real retry every time an operator refreshed
// the page.
func (b *Budget) Status() BudgetStatus {
	percent := b.percent.Load()
	st := BudgetStatus{Percent: int(percent)}
	if percent <= 0 {
		return st
	}
	// window() may rotate, which is correct: an unbudgeted-looking snapshot of
	// a stale window would be worse than advancing one the next Allow would
	// have advanced anyway.
	epoch := b.now().UnixNano() / int64(retryBudgetWindow)
	b.mu.Lock()
	w := b.windowAtLocked(epoch)
	st.Primaries = w.primaries.Load() + w.prevPrimaries
	st.Retries = w.retries.Load() + w.prevRetries + b.pending.Load()
	b.mu.Unlock()
	if r := st.Primaries*percent/100 + minFreeRetries - st.Retries; r > 0 {
		st.Remaining = r
	}
	return st
}

// Budget returns the pool's retry budget. It never returns nil.
func (p *Pool) Budget() *Budget { return p.budget }

// RetryRequest is the per-call retry configuration, resolved by the adapter
// from the pool policy and any location override.
type RetryRequest struct {
	// MaxAttempts caps total attempts. 0 means every distinct backend once.
	MaxAttempts int
	// Deadline bounds the whole sequence. 0 leaves the caller's context as the
	// only bound.
	Deadline time.Duration
	// BackoffInitial is the first interval, doubling with full jitter. 0 means
	// immediate failover.
	BackoffInitial time.Duration
	// BackoffMax clamps the doubling.
	BackoffMax time.Duration
	// RetryAfterMax bounds accepted upstream Retry-After hints. 0 uses
	// resilience.DefaultRetryAfterMax.
	RetryAfterMax time.Duration
	// SleepBudget, when > 0, caps cumulative backoff / Retry-After sleep across
	// all retry attempts without shortening individual attempt I/O timeouts.
	SleepBudget time.Duration
	// RetryOn is the frozen mask of application outcome classes eligible for
	// retry on this logical operation.
	RetryOn OutcomeMask
	// Replayable records that this request may be sent again at all.
	Replayable bool

	// Key is the request's affinity key (Pool.AffinityKey). Every attempt is
	// placed with it, so a retry lands on the key's next-ranked untried
	// backend rather than on an arbitrary one. The zero Key selects by the
	// pool's ordinary strategy.
	Key affinity.Key

	// OnBackoff reports the interval the driver is about to wait before attempt
	// next. It exists because the wait is the driver's to compute and the span
	// to annotate is the caller's, and a backoff nobody records is latency with
	// no explanation in a trace. It is called on the request goroutine, before
	// sleeping, and must not block.
	OnBackoff func(next int, d time.Duration)
	// OnRetry reports why attempt next (2-based) was scheduled so traces can
	// distinguish transport retries from application-outcome retries.
	OnRetry func(next int, trigger RetryTrigger)
}

// AttemptResult is what an adapter reports after one attempt.
type AttemptResult struct {
	// Err is the failure, nil on success or application response.
	Err error
	// RetryOutcome requests a bounded retry for an application-level outcome
	// when Err is nil. If Do cannot proceed with a retry (commitment,
	// non-replayable, attempt cap, deadline, untried peer, Retry-After envelope
	// or retry budget), RetainOnStop runs and the received response is kept
	// intact. If Do commits to retrying, Abandon runs and the backend slot is
	// released before backoff or selecting the next backend.
	RetryOutcome bool
	// RetryAfter carries any parsed HTTP Retry-After hint when RetryOutcome is
	// true.
	RetryAfter RetryAfterHint
	// Abandon discards an application response and records its single health
	// verdict once Do commits to retrying.
	Abandon func()
	// RetainOnStop finalizes ownership of a kept application response when
	// RetryOutcome was true and Do declined to retry.
	RetainOnStop func()
	// ResponseStarted records that a byte may already have reached the client.
	// Setting it makes the failure terminal regardless of everything else.
	ResponseStarted bool
	// Terminal records a deterministic failure that would repeat identically
	// against any backend, such as a TLS identity mismatch. Retrying one is
	// pure amplification with no chance of a different answer.
	Terminal bool
	// Retain keeps the backend's in-flight slot alive past this call. An HTTP
	// response body outlives the round trip that produced it, so its adapter
	// sets this and then owns exactly one Release.
	Retain bool
	// Release optionally transfers attempt-specific admission cleanup to the
	// adapter for failures and abandoned responses. Invoked exactly once by
	// the driver instead of Release(Backend); retained responses own cleanup.
	Release func()
	// RetainContext receives ownership of the retry driver's deadline cancel
	// function when a successful retained result must keep using that context
	// after Do returns. The caller initializes its variable to a no-op and must
	// invoke the transferred function exactly once with its retained Release.
	// It is ignored unless Retain is true and this request configured a retry
	// deadline.
	RetainContext *context.CancelFunc
}

// AttemptFunc performs one attempt against a chosen backend. n is 1-based.
type AttemptFunc func(ctx context.Context, b Attempt, n int) AttemptResult

// Do drives attempts against the pool's backends until one succeeds or the
// retry rule stops the sequence, and returns why it stopped.
//
// The driver owns backend selection, the overall deadline, backoff and budget
// accounting; the closure owns the protocol. That split is what lets the HTTP
// transport, the CGI adapters and the transcoder share one retry rule instead
// of three that drift.
//
// Every backend the driver hands out is released by the driver, except after a
// successful attempt that asked to retain it.
func (p *Pool) Do(ctx context.Context, rr RetryRequest, fn AttemptFunc) (StopReason, error) {
	return p.do(ctx, rr, nil, fn)
}

// Do uses an already owned first attempt, then runs the normal
// single-pool retry contract. The caller owns the logical admission slot.
func (d DispatchAdmission) Do(ctx context.Context, rr RetryRequest, fn AttemptFunc) (StopReason, error) {
	rr.Key = d.Key
	return d.Pool.do(ctx, rr, &d, fn)
}

func (p *Pool) do(ctx context.Context, rr RetryRequest, owner *DispatchAdmission, fn AttemptFunc) (StopReason, error) {
	deadline := ctx
	var ownedCancel context.CancelFunc
	if rr.Deadline > 0 {
		// WithTimeout already takes the minimum with any deadline the caller
		// brought, so this is exactly min(request deadline, start + retry_deadline).
		deadline, ownedCancel = context.WithTimeout(ctx, rr.Deadline)
		defer func() {
			if ownedCancel != nil {
				ownedCancel()
			}
		}()
	}

	var tried map[BackendIdentity]struct{}
	var lastErr error
	var pendingCommit func(context.Context) error
	var pendingRefund func()
	retriesMade := 0
	sleepRemaining := rr.SleepBudget
	jitter := p.jitterFn()
	for n := 1; ; n++ {
		if n > 1 && deadline.Err() != nil {
			if pendingRefund != nil {
				pendingRefund()
			}
			stop := stopForExpiredContext(ctx, deadline)
			p.observeRetryAttempts(retriesMade, stop)
			return stop, errForExpiredContext(ctx, deadline, lastErr)
		}
		var b Attempt
		var err error
		if n == 1 && owner != nil {
			b = owner.Attempt
			if err := deadline.Err(); err != nil {
				p.ReleaseProbe(b)
				p.Release(b.Backend)
				return stopForExpiredContext(ctx, deadline), errForExpiredContext(ctx, deadline, nil)
			}
		} else if owner != nil {
			b, err = owner.pair.pickRetry(deadline, owner, rr.Key, tried)
		} else {
			b, err = p.PickKeyed(deadline, rr.Key, tried)
		}
		if err != nil {
			if pendingRefund != nil {
				pendingRefund()
			}
			if n > 1 && deadline.Err() != nil {
				stop := stopForExpiredContext(ctx, deadline)
				p.observeRetryAttempts(retriesMade, stop)
				return stop, errForExpiredContext(ctx, deadline, lastErr)
			}
			p.observeRetryAttempts(retriesMade, StopNoBackend)
			if lastErr != nil {
				// The reason the request failed is the upstream failure that
				// started the sequence, not the exhaustion that ended it.
				return StopNoBackend, lastErr
			}
			return StopNoBackend, err
		}
		if n > 1 {
			if err := pendingCommit(deadline); err != nil {
				p.ReleaseProbe(b)
				p.Release(b.Backend)
				if errors.Is(err, errRetryBudgetExhausted) {
					p.observeRetryBudgetDenied()
					p.observeRetryAttempts(retriesMade, StopBudget)
					if lastErr != nil {
						return StopBudget, lastErr
					}
					return StopBudget, err
				}
				stop := stopForExpiredContext(ctx, deadline)
				p.observeRetryAttempts(retriesMade, stop)
				return stop, errForExpiredContext(ctx, deadline, lastErr)
			}
			retriesMade++
		} else {
			p.budget.Primary()
		}

		res := fn(deadline, b, n)
		if res.Err == nil && !res.RetryOutcome {
			if res.Retain {
				if res.RetainContext != nil && ownedCancel != nil {
					*res.RetainContext = ownedCancel
					ownedCancel = nil
				}
			} else {
				p.releaseAttempt(b, res)
			}
			p.observeRetryAttempts(retriesMade, StopSuccess)
			return StopSuccess, nil
		}

		if res.Err == nil && res.RetryOutcome {
			var decisionErr error
			if errors.Is(deadline.Err(), context.Canceled) {
				decisionErr = context.Canceled
			}
			remaining := remainingFor(deadline)
			d := Decision{
				Err:              decisionErr,
				ApplicationRetry: true,
				Attempts:         n,
				MaxAttempts:      rr.MaxAttempts,
				ResponseStarted:  res.ResponseStarted,
				Replayable:       rr.Replayable,
				Terminal:         res.Terminal,
				Remaining:        remaining,
				UntriedBackend:   p.hasUntriedExcluding(deadline, owner, tried, b.Identity()),
				BudgetAllows:     true,
			}
			if stop := Retryable(d); stop != StopNone {
				return p.keepApplicationResponse(b, res, &ownedCancel, retriesMade, stop)
			}
			delay, delayStop := backoffWithinBudgets(n, rr.BackoffInitial, rr.BackoffMax, rr.RetryAfterMax, remaining, rr.SleepBudget, sleepRemaining, res.RetryAfter, jitter)
			if delayStop != StopNone {
				return p.keepApplicationResponse(b, res, &ownedCancel, retriesMade, delayStop)
			}
			allowed, commit, refund := p.budget.Reserve()
			if !allowed {
				p.observeRetryBudgetDenied()
				return p.keepApplicationResponse(b, res, &ownedCancel, retriesMade, StopBudget)
			}

			// Explicit abandonment point: record the attempt's single verdict,
			// discard its response and release the backend slot before backoff
			// or acquiring another backend. Clear any earlier transport error so
			// a subsequent selection/deadline stop reflects this newer attempt.
			if owner != nil && owner.retryRetired() {
				refund()
				return p.keepApplicationResponse(b, res, &ownedCancel, retriesMade, StopNoBackend)
			}
			if res.Abandon != nil {
				res.Abandon()
			}
			pendingCommit, pendingRefund = commit, refund
			if rr.SleepBudget > 0 {
				sleepRemaining -= delay
			}
			lastErr = nil
			p.releaseAttempt(b, res)
			if tried == nil {
				tried = make(map[BackendIdentity]struct{}, 2)
			}
			tried[b.Identity()] = struct{}{}
			if deadline.Err() != nil {
				pendingRefund()
				stop := stopForExpiredContext(ctx, deadline)
				p.observeRetryAttempts(retriesMade, stop)
				return stop, errForExpiredContext(ctx, deadline, lastErr)
			}

			if rr.OnRetry != nil {
				rr.OnRetry(n+1, RetryTriggerApplication)
			}
			if rr.OnBackoff != nil {
				rr.OnBackoff(n+1, delay)
			}
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-deadline.Done():
					timer.Stop()
					pendingRefund()
					stop := stopForExpiredContext(ctx, deadline)
					p.observeRetryAttempts(retriesMade, stop)
					return stop, errForExpiredContext(ctx, deadline, lastErr)
				case <-timer.C:
				}
			}
			continue
		}

		p.releaseAttempt(b, res)
		lastErr = res.Err
		if tried == nil {
			tried = make(map[BackendIdentity]struct{}, 2)
		}
		tried[b.Identity()] = struct{}{}

		remaining := remainingFor(deadline)
		d := Decision{
			Err:             res.Err,
			Attempts:        n,
			MaxAttempts:     rr.MaxAttempts,
			ResponseStarted: res.ResponseStarted,
			Replayable:      rr.Replayable,
			Terminal:        res.Terminal,
			Remaining:       remaining,
			UntriedBackend:  p.hasUntriedExcluding(deadline, owner, tried, BackendIdentity{}),
			// Asking the budget costs an allowance, so the free conditions are
			// asked first and the budget only if they all agree. Retryable
			// evaluates BudgetAllows last precisely so this is sound.
			BudgetAllows: true,
		}
		if reason := Retryable(d); reason != StopNone {
			p.observeRetryAttempts(retriesMade, reason)
			return reason, lastErr
		}
		delay, delayStop := backoffWithinBudgets(n, rr.BackoffInitial, rr.BackoffMax, rr.RetryAfterMax, remaining, rr.SleepBudget, sleepRemaining, RetryAfterHint{}, jitter)
		if delayStop != StopNone {
			p.observeRetryAttempts(retriesMade, delayStop)
			return delayStop, lastErr
		}
		allowed, commit, refund := p.budget.Reserve()
		if !allowed {
			p.observeRetryBudgetDenied()
			p.observeRetryAttempts(retriesMade, StopBudget)
			return StopBudget, lastErr
		}
		pendingCommit = commit
		pendingRefund = refund
		if rr.SleepBudget > 0 {
			sleepRemaining -= delay
		}
		if deadline.Err() != nil {
			pendingRefund()
			stop := stopForExpiredContext(ctx, deadline)
			p.observeRetryAttempts(retriesMade, stop)
			return stop, errForExpiredContext(ctx, deadline, lastErr)
		}

		if rr.OnRetry != nil {
			rr.OnRetry(n+1, RetryTriggerTransport)
		}
		if rr.OnBackoff != nil {
			rr.OnBackoff(n+1, delay)
		}
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-deadline.Done():
				timer.Stop()
				pendingRefund()
				stop := stopForExpiredContext(ctx, deadline)
				p.observeRetryAttempts(retriesMade, stop)
				return stop, errForExpiredContext(ctx, deadline, lastErr)
			case <-timer.C:
			}
		}
	}
}

func (p *Pool) keepApplicationResponse(b Attempt, res AttemptResult, cancel *context.CancelFunc, retriesMade int, stop StopReason) (StopReason, error) {
	if res.RetainOnStop != nil {
		res.RetainOnStop()
	}
	if !res.Retain {
		p.releaseAttempt(b, res)
	} else if res.RetainContext != nil && *cancel != nil {
		*res.RetainContext, *cancel = *cancel, nil
	}
	p.observeRetryAttempts(retriesMade, stop)
	return stop, nil
}

func (p *Pool) releaseAttempt(b Attempt, res AttemptResult) {
	if res.Release != nil {
		res.Release()
		return
	}
	p.Release(b.Backend)
}

func stopForExpiredContext(inbound, deadline context.Context) StopReason {
	if inbound != nil && errors.Is(inbound.Err(), context.Canceled) {
		return StopCancelled
	}
	return StopDeadline
}

func backoffWithinBudgets(
	attempt int,
	initial, maxBackoff, retryAfterMax, remaining, sleepBudget, sleepRemaining time.Duration,
	hint RetryAfterHint,
	jitter func(time.Duration) time.Duration,
) (time.Duration, StopReason) {
	if sleepBudget > 0 {
		if hint.Kind == RetryAfterValid && hint.Delay > sleepRemaining {
			return 0, StopRetryAfter
		}
		if sleepRemaining <= 0 && (initial > 0 || (hint.Kind == RetryAfterValid && hint.Delay > 0)) {
			return 0, StopDeadline
		}
		if maxBackoff <= 0 || sleepRemaining < maxBackoff {
			maxBackoff = sleepRemaining
		}
		if initial > sleepRemaining {
			initial = sleepRemaining
		}
	}
	delay, stop := backoffWithHint(attempt, initial, maxBackoff, retryAfterMax, remaining, hint, jitter)
	if stop == StopNone && sleepBudget > 0 && delay > sleepRemaining {
		return 0, StopDeadline
	}
	return delay, stop
}

func errForExpiredContext(inbound, deadline context.Context, lastErr error) error {
	if lastErr != nil {
		return lastErr
	}
	if inbound != nil && inbound.Err() != nil {
		return inbound.Err()
	}
	if errors.Is(deadline.Err(), context.DeadlineExceeded) {
		return ErrRetryDeadlineExhausted
	}
	return deadline.Err()
}

// noDeadline is the sentinel Remaining for a sequence bounded only by the
// caller's context. It is a duration rather than a flag so the decision rule
// keeps one comparison instead of two.
const noDeadline = time.Duration(1<<63 - 1)

func remainingFor(ctx context.Context) time.Duration {
	dl, ok := ctx.Deadline()
	if !ok {
		if ctx.Err() != nil {
			return 0
		}
		return noDeadline
	}
	return time.Until(dl)
}

// hasUntried reports whether any backend outside excluded is currently
// eligible. It is deliberately a look rather than a claim: selection happens on
// the next iteration, and a backend that becomes ineligible in between simply
// ends the sequence there.
func (p *Pool) hasUntried(ctx context.Context, excluded map[BackendIdentity]struct{}) bool {
	return p.hasUntriedExcluding(ctx, nil, excluded, BackendIdentity{})
}

func (p *Pool) hasUntriedExcluding(ctx context.Context, owner *DispatchAdmission, excluded map[BackendIdentity]struct{}, current BackendIdentity) bool {
	now := time.Now().UnixNano()
	perBackend := p.Policy().MaxActivePerBackend()
	hasCurrent := current != (BackendIdentity{})
	var candidates []*Backend
	if owner != nil {
		owner.pair.publication.RLock()
		retired := owner.retryRetired()
		epoch := p.backends.Load()
		owner.pair.publication.RUnlock()
		if retired || ctx.Err() != nil {
			return false
		}
		candidates = *epoch
		if owner.frozen != nil {
			candidates = dispatchMembers(owner.frozen, epoch)
		}
	} else {
		candidates = p.candidates(ctx)
	}
	eligible := func(b *Backend) bool {
		if owner != nil {
			return b.dispatchEligible(nil)
		}
		return b.available(now)
	}
	// Mirror selection: standbys count only once no other primary is selectable.
	standby := !slices.ContainsFunc(candidates, func(b *Backend) bool {
		id := b.Identity()
		if b.Backup() || (hasCurrent && id == current) {
			return false
		}
		_, tried := excluded[id]
		return !tried && eligible(b)
	})
	for _, b := range candidates {
		if b.Backup() != standby {
			continue
		}
		id := b.Identity()
		if hasCurrent && id == current {
			continue
		}
		if _, ok := excluded[id]; ok {
			continue
		}
		if perBackend > 0 && b.inflight.Load() >= perBackend {
			continue
		}
		if eligible(b) {
			return true
		}
	}
	return false
}

// RetryOverride is the location-scoped half of the retry configuration. A zero
// field inherits the pool policy rather than meaning "unlimited", matching every
// other override in the resilience block.
//
// RetryOnSet distinguishes a location that omitted retry_on (inherits pool
// RetryOn) from a location that explicitly wrote retry_on = [] (disables
// application-status retries on that route).
type RetryOverride struct {
	Attempts       int
	Deadline       time.Duration
	BackoffInitial time.Duration
	BackoffMax     time.Duration
	RetryOn        OutcomeMask
	RetryOnSet     bool
}

// RetryRequestFor merges a location's overrides with the pool's live policy.
//
// It lives here so every adapter resolves the override rule the same way, and
// so the policy is read per request: a resilience reload swaps a pointer, and
// nothing needs rebuilding for it to take effect.
func (p *Pool) RetryRequestFor(o RetryOverride, replayable bool) RetryRequest {
	var policy *resilience.Policy
	if p != nil {
		policy = p.Policy()
	}
	return RetryRequestFromPolicy(policy, o, replayable)
}

// RetryRequestFromPolicy resolves a RetryRequest from an already-loaded
// immutable Policy snapshot so callers that also read Policy.CircuitOn()
// evaluate one consistent policy generation across the logical operation.
func RetryRequestFromPolicy(policy *resilience.Policy, o RetryOverride, replayable bool) RetryRequest {
	rr := RetryRequest{
		MaxAttempts:    o.Attempts,
		Deadline:       o.Deadline,
		BackoffInitial: o.BackoffInitial,
		BackoffMax:     o.BackoffMax,
		Replayable:     replayable,
	}
	if o.BackoffMax > 0 {
		rr.RetryAfterMax = o.BackoffMax
	}
	if o.RetryOnSet {
		rr.RetryOn = o.RetryOn
	}
	if policy == nil {
		return rr
	}
	if rr.MaxAttempts == 0 {
		rr.MaxAttempts = policy.RetryAttempts()
	}
	if rr.Deadline == 0 {
		rr.Deadline = policy.RetryDeadline()
	}
	if rr.BackoffInitial == 0 {
		rr.BackoffInitial = policy.RetryBackoffInitial()
		rr.BackoffMax = policy.RetryBackoffMax()
	} else if rr.BackoffMax == 0 {
		rr.BackoffMax = resilience.DefaultRetryBackoffMax
	}
	if rr.RetryAfterMax == 0 {
		rr.RetryAfterMax = policy.RetryAfterMax()
	}
	if !o.RetryOnSet {
		rr.RetryOn = policy.RetryOn()
	}
	return rr
}

// RetrySafeMethod reports whether an HTTP method may be retried after a
// transport failure.
//
// It is deliberately one definition rather than one per adapter: the HTTP
// proxy, the CGI adapters and the transcoder all gate on it, and a list that
// drifted between them would mean a method retried on one route and not on
// another for no reason anybody could state.
func RetrySafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}
