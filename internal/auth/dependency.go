// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"jul/internal/upstream"
)

// dependency is an outbound authentication dependency — the forward-auth
// service or the JWKS endpoint — reached through the shared upstream
// primitives rather than through a bare http.Client.
//
// Both dependencies are on the request path of every authenticated request, so
// an unbounded number of subrequests to a struggling auth service is the same
// amplification the rest of this programme bounds for backends. They get the
// same admission, balancing, passive health and retry, with one rule that
// overrides all of them: **every failure denies**. A resilience control may
// never become an authentication bypass.
type dependency struct {
	// pool is nil when the URL names no configured upstream and resolution was
	// not requested, in which case the client is used directly and behaviour is
	// exactly what it was before this type existed.
	pool   *upstream.Pool
	client *http.Client
	now    func() time.Time
}

func (d *dependency) nowTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

type authPolicyError struct {
	msg string
}

func (e authPolicyError) Error() string { return e.msg }

type redirectTrackKey struct{}

func withRedirectTracker(ctx context.Context) (context.Context, *atomic.Bool) {
	var flag atomic.Bool
	return context.WithValue(ctx, redirectTrackKey{}, &flag), &flag
}

func setCrossHostRedirect(ctx context.Context, crossHost bool) {
	if flag, _ := ctx.Value(redirectTrackKey{}).(*atomic.Bool); flag != nil {
		flag.Store(crossHost)
	}
}

type authAttemptEvaluation struct {
	classification upstream.AttemptClassification
	retryOutcome   bool
	retryAfter     upstream.RetryAfterHint
	transportErr   error
	// onRetain runs only when the response is kept (non-retryable or RetryOutcome
	// stopped by Retryable/backoff/budget), allowing retryable status attempts to
	// abandon without blocking on discarded response bodies.
	onRetain func() (upstream.AttemptClassification, error)
}

func (d *dependency) admit(ctx context.Context) (func(), error) {
	admitCtx := ctx
	var cancel context.CancelFunc
	if d.client != nil && d.client.Timeout > 0 {
		admitCtx, cancel = context.WithTimeout(ctx, d.client.Timeout)
	}
	release, err := d.pool.Admission().Admit(admitCtx, nil)
	if cancel != nil {
		cancel()
	}
	return release, err
}

// doEvaluated executes an outbound authentication exchange through the shared
// pool resilience engine, evaluating both HTTP status and bounded payload
// semantics inside the attempt so exactly one health verdict is recorded per
// backend attempt and no failed refresh can be miscounted as a recovery.
func (d *dependency) doEvaluated(
	req *http.Request,
	evaluate func(attemptCtx context.Context, attemptHost string, resp *http.Response, retryOn, circuitOn upstream.OutcomeMask) (authAttemptEvaluation, error),
) error {
	if d.pool == nil {
		resp, err := d.client.Do(req)
		if err != nil {
			return err
		}
		if resp.Body == nil {
			resp.Body = http.NoBody
		}
		ev, evalErr := evaluate(req.Context(), req.URL.Host, resp, 0, 0)
		if ev.transportErr != nil {
			return ev.transportErr
		}
		if ev.onRetain != nil {
			if _, retainErr := ev.onRetain(); retainErr != nil {
				return retainErr
			}
		}
		return evalErr
	}

	releaseAdmission, err := d.admit(req.Context())
	if err != nil {
		return err
	}
	defer releaseAdmission()

	policy := d.pool.Policy()
	rr := upstream.RetryRequestFromPolicy(policy, upstream.RetryOverride{}, upstream.RetrySafeMethod(req.Method))
	// Keep d.client.Timeout strictly per-attempt so a stalled replica times out
	// as HealthFailure and fails over to peers; clamp RetryAfterMax and track
	// cumulative backoff sleep so Retry-After hints cannot sleep longer than the
	// configured dependency timeout across attempts.
	hasSleepBudget := d.client != nil && d.client.Timeout > 0
	opStart := time.Now()
	if hasSleepBudget {
		if rr.RetryAfterMax <= 0 || d.client.Timeout < rr.RetryAfterMax {
			rr.RetryAfterMax = d.client.Timeout
		}
		if rr.BackoffMax > d.client.Timeout {
			rr.BackoffMax = d.client.Timeout
		}
		if rr.BackoffInitial > d.client.Timeout {
			rr.BackoffInitial = d.client.Timeout
		}
	}
	circuitOn := policy.CircuitOn()

	var lastEvalErr error
	_, err = d.pool.Do(req.Context(), rr, func(actx context.Context, b upstream.Attempt, _ int) upstream.AttemptResult {
		trackedCtx, crossHost := withRedirectTracker(actx)
		out := req.Clone(trackedCtx)
		out.URL.Host = b.Address
		r, aerr := d.client.Do(out)
		if aerr != nil {
			var policyErr authPolicyError
			if errors.As(aerr, &policyErr) || crossHost.Load() {
				d.pool.RecordAttempt(b, upstream.JulPolicyFailure(""))
				return upstream.AttemptResult{Err: aerr, Terminal: true}
			}
			c := upstream.ClassifyAttemptError(aerr, req.Context(), actx)
			d.pool.RecordAttempt(b, c)
			return upstream.AttemptResult{Err: aerr, Terminal: c.Origin() == upstream.OriginBackendIdentity}
		}
		if r.Body == nil {
			r.Body = http.NoBody
		}
		ev, evalErr := evaluate(actx, b.Address, r, rr.RetryOn, circuitOn)
		if ev.transportErr != nil {
			if crossHost.Load() {
				d.pool.RecordAttempt(b, upstream.ApplicationNeutral())
				return upstream.AttemptResult{Err: ev.transportErr, Terminal: true}
			}
			c := upstream.ClassifyAttemptError(ev.transportErr, req.Context(), actx)
			d.pool.RecordAttempt(b, c)
			return upstream.AttemptResult{Err: ev.transportErr, Terminal: c.Origin() == upstream.OriginBackendIdentity}
		}
		lastEvalErr = evalErr
		if ev.retryOutcome {
			hint := ev.retryAfter
			if hasSleepBudget {
				rem := d.client.Timeout - time.Since(opStart)
				if rem <= 0 || (hint.Kind == upstream.RetryAfterValid && hint.Delay > rem) {
					hint = upstream.RetryAfterHint{
						Kind:  upstream.RetryAfterValid,
						Delay: rr.RetryAfterMax + time.Nanosecond,
					}
				}
			}
			return upstream.AttemptResult{
				RetryOutcome: true,
				RetryAfter:   hint,
				Abandon: func() {
					_ = r.Body.Close()
					d.pool.RecordAttempt(b, ev.classification)
				},
				RetainOnStop: func() {
					cls := ev.classification
					if ev.onRetain != nil {
						var retainErr error
						cls, retainErr = ev.onRetain()
						if retainErr != nil {
							lastEvalErr = retainErr
						}
					}
					d.pool.RecordAttempt(b, cls)
				},
			}
		}
		if ev.onRetain != nil {
			cls, retainErr := ev.onRetain()
			if retainErr != nil {
				var policyErr authPolicyError
				if errors.As(retainErr, &policyErr) {
					d.pool.RecordAttempt(b, cls)
					return upstream.AttemptResult{Err: retainErr, Terminal: true}
				}
				c := upstream.ClassifyAttemptError(retainErr, req.Context(), actx)
				d.pool.RecordAttempt(b, c)
				return upstream.AttemptResult{Err: retainErr, Terminal: c.Origin() == upstream.OriginBackendIdentity}
			}
			ev.classification = cls
		}
		d.pool.RecordAttempt(b, ev.classification)
		return upstream.AttemptResult{}
	})
	if err != nil {
		return err
	}
	return lastEvalErr
}

// do sends req through the dependency.
//
// The returned error is the fail-closed signal: admission rejection, a spent
// retry budget, an exhausted pool and — when the breaker lands — an open
// circuit all arrive here as errors, and every caller denies on error. That is
// why the fail-closed property is a consequence of the shape rather than a rule
// each call site has to remember.
func (d *dependency) do(req *http.Request) (*http.Response, error) {
	if d.pool == nil {
		return d.client.Do(req)
	}

	// Admission first, as everywhere else: the subrequest is upstream work and
	// is counted as such. The slot covers the exchange; both callers read the
	// bounded response body immediately after this returns.
	releaseAdmission, err := d.admit(req.Context())
	if err != nil {
		return nil, err
	}

	var resp *http.Response
	finishRetryContext := context.CancelFunc(func() {})
	rr := d.pool.RetryRequestFor(upstream.RetryOverride{}, upstream.RetrySafeMethod(req.Method))
	if d.client != nil && d.client.Timeout > 0 && (rr.RetryAfterMax <= 0 || d.client.Timeout < rr.RetryAfterMax) {
		rr.RetryAfterMax = d.client.Timeout
	}
	_, err = d.pool.Do(req.Context(),
		rr,
		func(ctx context.Context, b upstream.Attempt, n int) upstream.AttemptResult {
			out := req.Clone(ctx)
			out.URL.Host = b.Address
			r, aerr := d.client.Do(out)
			if aerr != nil {
				d.pool.RecordAttempt(b, upstream.ClassifyAttemptError(aerr, req.Context(), ctx))
				return upstream.AttemptResult{Err: aerr}
			}
			// A completed response is success whatever its application status.
			// Keep the attempt and admission slot through the bounded body read so
			// a caller cancellation after headers cannot clear prior failures.
			if r.Body == nil {
				r.Body = http.NoBody
			}
			r.Body = upstream.WrapAttemptBody(r.Body, upstream.OwedBodyLength(r), req.Context(), ctx,
				func(classification upstream.AttemptClassification, _ error) {
					d.pool.RecordAttempt(b, classification)
					d.pool.Release(b.Backend)
					finishRetryContext()
					releaseAdmission()
				})
			resp = r
			return upstream.AttemptResult{Retain: true, RetainContext: &finishRetryContext}
		})
	if err != nil {
		releaseAdmission()
		return nil, err
	}
	return resp, nil
}

// DefaultDependencyTimeout bounds an auth dependency call when no timeout is
// configured. It is the value both clients hardcoded before it was
// configurable, so an unset field changes nothing.
const DefaultDependencyTimeout = 10 * time.Second
