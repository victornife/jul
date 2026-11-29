// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/resilience"
)

func TestParseRetryAfterMatrix(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		values    []string
		wantKind  RetryAfterKind
		wantDelay time.Duration
	}{
		{"absent", nil, RetryAfterAbsent, 0},
		{"duplicate header lines", []string{"1", "2"}, RetryAfterMalformed, 0},
		{"empty value", []string{"   "}, RetryAfterMalformed, 0},
		{"zero seconds", []string{"0"}, RetryAfterValid, 0},
		{"delta seconds", []string{"3"}, RetryAfterValid, 3 * time.Second},
		{"max horizon 24h", []string{"86400"}, RetryAfterValid, 24 * time.Hour},
		{"above horizon", []string{"86401"}, RetryAfterMalformed, 0},
		{"uint64 overflow", []string{"99999999999999999999999999"}, RetryAfterMalformed, 0},
		{"negative number", []string{"-5"}, RetryAfterMalformed, 0},
		{"fractional seconds", []string{"1.5"}, RetryAfterMalformed, 0},
		{"malformed text", []string{"soon"}, RetryAfterMalformed, 0},
		{"future IMF-fixdate", []string{"Sun, 29 Nov 2026 12:00:02 GMT"}, RetryAfterValid, 2 * time.Second},
		{"past IMF-fixdate clamps to zero", []string{"Sun, 29 Nov 2026 11:59:55 GMT"}, RetryAfterValid, 0},
		{"equal IMF-fixdate is zero", []string{"Sun, 29 Nov 2026 12:00:00 GMT"}, RetryAfterValid, 0},
		{"RFC850 date", []string{"Sunday, 29-Nov-26 12:00:04 GMT"}, RetryAfterValid, 4 * time.Second},
		{"ANSIC date", []string{"Sun Nov 29 12:00:01 2026"}, RetryAfterValid, time.Second},
		{"far future HTTP-date beyond 24h", []string{"Tue, 01 Dec 2026 12:00:01 GMT"}, RetryAfterMalformed, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseRetryAfter(tc.values, now)
			if got.Kind != tc.wantKind || got.Delay != tc.wantDelay {
				t.Fatalf("ParseRetryAfter(%v) = %+v, want {Kind:%v Delay:%s}", tc.values, got, tc.wantKind, tc.wantDelay)
			}
		})
	}
}

func TestBackoffWithHintEnvelopeAndFallback(t *testing.T) {
	fixedJitter := func(d time.Duration) time.Duration { return d / 2 }

	// Valid hint acts as lower bound over jittered local backoff.
	delay, stop := backoffWithHint(1, 200*time.Millisecond, time.Second, 2*time.Second, 5*time.Second,
		RetryAfterHint{Kind: RetryAfterValid, Delay: 500 * time.Millisecond}, fixedJitter)
	if stop != StopNone || delay != 500*time.Millisecond {
		t.Fatalf("lower-bound hint: delay=%s stop=%q, want 500ms/none", delay, stop)
	}

	// Larger local jittered backoff wins over smaller Retry-After floor.
	delay, stop = backoffWithHint(1, 800*time.Millisecond, 2*time.Second, 2*time.Second, 5*time.Second,
		RetryAfterHint{Kind: RetryAfterValid, Delay: 100 * time.Millisecond}, fixedJitter)
	if stop != StopNone || delay != 400*time.Millisecond {
		t.Fatalf("larger local backoff: delay=%s stop=%q, want 400ms/none", delay, stop)
	}

	// Hint exceeding policy cap suppresses retry with StopRetryAfter.
	if _, stop = backoffWithHint(1, 50*time.Millisecond, 500*time.Millisecond, 500*time.Millisecond, 5*time.Second,
		RetryAfterHint{Kind: RetryAfterValid, Delay: time.Second}, fixedJitter); stop != StopRetryAfter {
		t.Fatalf("hint > policy cap: stop=%q, want %q", stop, StopRetryAfter)
	}

	// Hint exceeding remaining deadline suppresses retry with StopRetryAfter.
	if _, stop = backoffWithHint(1, 0, 0, 5*time.Second, 800*time.Millisecond,
		RetryAfterHint{Kind: RetryAfterValid, Delay: time.Second}, fixedJitter); stop != StopRetryAfter {
		t.Fatalf("hint >= remaining: stop=%q, want %q", stop, StopRetryAfter)
	}

	// Malformed hint falls back to bounded local backoff instead of failing or sleeping unboundedly.
	delay, stop = backoffWithHint(1, 100*time.Millisecond, 500*time.Millisecond, 500*time.Millisecond, 2*time.Second,
		RetryAfterHint{Kind: RetryAfterMalformed}, fixedJitter)
	if stop != StopNone || delay != 50*time.Millisecond {
		t.Fatalf("malformed fallback: delay=%s stop=%q, want 50ms/none", delay, stop)
	}
}

func TestClassifyApplicationOutcomeAndBodyPrecedence(t *testing.T) {
	retryMask, _ := resilience.ParseOutcomes("retry_on", []string{"http_503", "http_429"})
	circuitMask, _ := resilience.ParseOutcomes("circuit_on", []string{"http_500", "http_503"})

	// 429: retryable, NOT circuit failure -> HealthNeutral so it neither trips CLOSED nor falsely closes HALF_OPEN.
	d429 := ClassifyApplicationOutcome(HTTPOutcomeClass(http.StatusTooManyRequests), retryMask, circuitMask)
	if !d429.Retryable || d429.Classification.Health() != HealthNeutral {
		t.Fatalf("429 classification = %+v, want retryable HealthNeutral", d429)
	}
	// 500: NOT retryable, IS circuit failure.
	d500 := ClassifyApplicationOutcome(HTTPOutcomeClass(http.StatusInternalServerError), retryMask, circuitMask)
	if d500.Retryable || d500.Classification.Health() != HealthFailure || d500.Classification.Reason() != ReasonUpstreamApplicationFailure {
		t.Fatalf("500 classification = %+v, want non-retryable HealthFailure", d500)
	}
	// 401/403/200: OutcomeNone -> neither retryable nor circuit failure.
	for _, code := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		dc := ClassifyApplicationOutcome(HTTPOutcomeClass(code), retryMask, circuitMask)
		if dc.Class != OutcomeNone || dc.Retryable || dc.Classification.Health() != HealthSuccess {
			t.Fatalf("status %d = %+v, want OutcomeNone HealthSuccess", code, dc)
		}
	}
	if HTTPOutcomeClass(http.StatusBadGateway) != OutcomeBadGateway || HTTPOutcomeClass(http.StatusGatewayTimeout) != OutcomeGatewayTimeout {
		t.Fatal("502/504 outcome classes did not map")
	}
	if neu := ApplicationNeutral(); neu.Health() != HealthNeutral || neu.Origin() != OriginBackendApplication {
		t.Fatalf("ApplicationNeutral = %+v", neu)
	}
	if len(StopReasons()) != 10 {
		t.Fatalf("StopReasons count = %d, want 10", len(StopReasons()))
	}

	live := context.Background()
	canceledCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	healthyDec := ClassifyApplicationOutcome(OutcomeUnavailable, retryMask, 0)
	failDec := ClassifyApplicationOutcome(OutcomeUnavailable, retryMask, circuitMask)
	for _, rc := range []struct {
		stop StopReason
		dec  ApplicationDecision
		ctx  context.Context
		want Reason
	}{
		{StopSuccess, healthyDec, live, ""},
		{StopSuccess, failDec, live, ReasonUpstreamApplicationFailure},
		{StopBudget, healthyDec, live, ReasonRetryBudgetExhausted},
		{StopRetryAfter, healthyDec, live, ReasonRetryAfterExceeded},
		{StopNotRetryable, healthyDec, live, ReasonRequestNotReplayable},
		{StopResponseStarted, healthyDec, live, ReasonRequestNotReplayable},
		{StopDeadline, healthyDec, live, ReasonRetryDeadlineExhausted},
		{StopCancelled, healthyDec, canceledCtx, ReasonClientCancelled},
		{StopCancelled, healthyDec, live, ReasonRetryDeadlineExhausted},
		{StopAttempts, healthyDec, live, ReasonUpstreamApplicationFailure},
		{StopNoBackend, healthyDec, live, ReasonUpstreamApplicationFailure},
		{StopTerminalError, healthyDec, live, ReasonUpstreamApplicationFailure},
		{StopReason("unknown"), healthyDec, live, ""},
	} {
		if got := ReasonForApplicationStop(rc.stop, rc.dec, rc.ctx); got != rc.want {
			t.Fatalf("ReasonForApplicationStop(%q) = %q, want %q", rc.stop, got, rc.want)
		}
	}
	if got := ReasonForStop(StopRetryAfter, nil, live); got != ReasonRetryAfterExceeded {
		t.Fatalf("ReasonForStop(StopRetryAfter) = %q", got)
	}

	// RetryRequestFromPolicy nil policy and explicit BackoffMax override.
	rrNil := RetryRequestFromPolicy(nil, RetryOverride{BackoffMax: 3 * time.Second, RetryOn: retryMask, RetryOnSet: true}, true)
	if rrNil.RetryAfterMax != 3*time.Second || rrNil.RetryOn != retryMask {
		t.Fatalf("RetryRequestFromPolicy(nil) = %+v", rrNil)
	}

	// Retained response with initial HealthFailure (circuit_on) preserves HealthFailure
	// even on clean EOF or client cancellation, and invokes complete exactly once.
	for _, mode := range []string{"clean_eof", "client_cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			var verdicts int
			var got AttemptClassification
			w := WrapAttemptBodyWithClassification(
				io.NopCloser(strings.NewReader("error-body")),
				int64(len("error-body")),
				BackendApplicationFailure(),
				ctx,
				ctx,
				func(c AttemptClassification, _ error) {
					verdicts++
					got = c
				},
			)
			if mode == "clean_eof" {
				_, _ = io.ReadAll(w)
			} else {
				cancel()
			}
			_ = w.Close()
			cancel()
			if verdicts != 1 {
				t.Fatalf("verdicts = %d, want exactly 1", verdicts)
			}
			if got.Health() != HealthFailure || got.Origin() != OriginBackendApplication {
				t.Fatalf("verdict = %+v, want BackendApplicationFailure", got)
			}
		})
	}
}

func TestPoolDoApplicationOutcomeOwnershipRacesAndHooks(t *testing.T) {
	p, err := NewPool(config.UpstreamConfig{
		Name:     "app-do",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9101", Weight: 1},
			{Address: "127.0.0.1:9102", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			MaxFails:           1,
			FailTimeout:        config.Duration(time.Hour),
			RetryBudgetPercent: 10,
			RetryOn:            []string{"http_503"},
			CircuitOn:          []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer p.Close()

	var retryHookCalls, budgetDeniedCalls atomic.Int64
	var lastStop StopReason
	p.SetRetryHooks(
		func(_ string, stop StopReason) {
			retryHookCalls.Add(1)
			lastStop = stop
		},
		func(_ string) { budgetDeniedCalls.Add(1) },
	)

	// Case 1: Retry-After exceeding policy cap invokes RetainOnStop (not Abandon) and spends zero budget.
	beforeRemaining := p.Budget().Status().Remaining
	var retained, abandoned bool
	stop, derr := p.Do(context.Background(), RetryRequest{
		Replayable:    true,
		RetryAfterMax: 500 * time.Millisecond,
	}, func(_ context.Context, b Attempt, _ int) AttemptResult {
		return AttemptResult{
			RetryOutcome: true,
			RetryAfter:   RetryAfterHint{Kind: RetryAfterValid, Delay: 2 * time.Second},
			Retain:       true,
			RetainOnStop: func() {
				retained = true
				p.Release(b.Backend)
			},
			Abandon: func() { abandoned = true },
		}
	})
	if derr != nil || stop != StopRetryAfter || !retained || abandoned {
		t.Fatalf("Retry-After suppression: stop=%q err=%v retained=%t abandoned=%t", stop, derr, retained, abandoned)
	}
	if got := p.Budget().Status().Remaining; got != beforeRemaining {
		t.Fatalf("suppressed Retry-After spent budget: remaining=%d want %d", got, beforeRemaining)
	}

	// Case 2: Eligibility race after abandoning response 1 — peer trips during backoff before PickKeyed on n=2.
	p.jitter = func(d time.Duration) time.Duration { return d }
	stop, derr = p.Do(context.Background(), RetryRequest{
		Replayable:     true,
		BackoffInitial: 5 * time.Millisecond,
		BackoffMax:     10 * time.Millisecond,
	}, func(_ context.Context, b Attempt, n int) AttemptResult {
		if n == 1 {
			return AttemptResult{
				RetryOutcome: true,
				Abandon: func() {
					other := p.Backends()[0]
					if other == b.Backend {
						other = p.Backends()[1]
					}
					at2, ok := other.admit()
					if ok {
						other.acquire()
						p.MarkFailure(at2)
						p.Release(other)
					}
					p.MarkFailure(b)
				},
			}
		}
		t.Fatal("attempt 2 should not have dispatched to an open peer")
		return AttemptResult{}
	})
	if stop != StopNoBackend || !errors.Is(derr, ErrNoAvailableBackend) {
		t.Fatalf("eligibility race: stop=%q err=%v, want StopNoBackend/ErrNoAvailableBackend", stop, derr)
	}
	if retryHookCalls.Load() != 0 {
		t.Fatalf("undispatched n=2 PickKeyed failure emitted %d retry hook calls, want 0", retryHookCalls.Load())
	}
	for _, b := range p.Backends() {
		if b.Inflight() != 0 {
			t.Fatalf("backend %s leaked inflight=%d", b.Address, b.Inflight())
		}
	}

	// When retry attempt 2 actually dispatches and attempt 3 loses the peer race before PickKeyed,
	// exactly 1 dispatched retry is observed with StopNoBackend.
	pThree, err := NewPool(config.UpstreamConfig{
		Name:     "app-three",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9211", Weight: 1},
			{Address: "127.0.0.1:9212", Weight: 1},
			{Address: "127.0.0.1:9213", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			MaxFails:      1,
			FailTimeout:   config.Duration(time.Hour),
			RetryAttempts: 3,
			RetryOn:       []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pThree.Close()
	pThree.jitter = func(d time.Duration) time.Duration { return d }
	pThree.SetRetryHooks(func(_ string, s StopReason) {
		retryHookCalls.Add(1)
		lastStop = s
	}, nil)
	stop, derr = pThree.Do(context.Background(), RetryRequest{
		Replayable:     true,
		MaxAttempts:    3,
		BackoffInitial: time.Millisecond,
		BackoffMax:     2 * time.Millisecond,
	}, func(_ context.Context, b Attempt, n int) AttemptResult {
		if n == 1 {
			return AttemptResult{RetryOutcome: true, Abandon: func() { pThree.MarkFailure(b) }}
		}
		if n == 2 {
			return AttemptResult{
				RetryOutcome: true,
				Abandon: func() {
					for _, cand := range pThree.Backends() {
						if cand != b.Backend && cand.Available() {
							if at3, ok := cand.admit(); ok {
								cand.acquire()
								pThree.MarkFailure(at3)
								pThree.Release(cand)
							}
						}
					}
					pThree.MarkFailure(b)
				},
			}
		}
		t.Fatal("attempt 3 should not have dispatched")
		return AttemptResult{}
	})
	if stop != StopNoBackend || retryHookCalls.Load() != 1 || lastStop != StopNoBackend || !errors.Is(derr, ErrNoAvailableBackend) {
		t.Fatalf("3-backend race: stop=%q calls=%d lastStop=%q err=%v", stop, retryHookCalls.Load(), lastStop, derr)
	}

	// Case 3: Retry deadline expiring during backoff after abandonment returns ErrRetryDeadlineExhausted.
	p2, err := NewPool(config.UpstreamConfig{
		Name:     "app-dl",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9201", Weight: 1},
			{Address: "127.0.0.1:9202", Weight: 1},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	p2.jitter = func(d time.Duration) time.Duration { return d }
	stop, derr = p2.Do(context.Background(), RetryRequest{
		Replayable:     true,
		Deadline:       25 * time.Millisecond,
		BackoffInitial: 15 * time.Millisecond,
		BackoffMax:     20 * time.Millisecond,
	}, func(_ context.Context, _ Attempt, n int) AttemptResult {
		if n == 1 {
			time.Sleep(15 * time.Millisecond)
			return AttemptResult{
				RetryOutcome: true,
				RetryAfter:   RetryAfterHint{Kind: RetryAfterValid, Delay: 5 * time.Millisecond},
				Abandon:      func() {},
			}
		}
		return AttemptResult{}
	})
	if !errors.Is(derr, ErrRetryDeadlineExhausted) && stop != StopDeadline && stop != StopRetryAfter {
		t.Fatalf("deadline expiry: stop=%q err=%v", stop, derr)
	}
	if ReasonFor(ErrRetryDeadlineExhausted, context.Background()) != ReasonRetryDeadlineExhausted {
		t.Fatal("ErrRetryDeadlineExhausted did not map to ReasonRetryDeadlineExhausted")
	}

	// Case 4: Retired pool-name suppresses retry metric hooks so deleted series are not recreated.
	var postCloseHooks atomic.Int64
	p2.SetRetryHooks(func(string, StopReason) { postCloseHooks.Add(1) }, func(string) { postCloseHooks.Add(1) })
	p2.Budget().SetPercent(10)
	p2.retireMetrics()
	p2.Close()
	_, _ = p2.Do(context.Background(), RetryRequest{Replayable: true}, func(_ context.Context, _ Attempt, n int) AttemptResult {
		if n == 1 {
			return AttemptResult{RetryOutcome: true, Abandon: func() {}}
		}
		return AttemptResult{}
	})
	if postCloseHooks.Load() != 0 {
		t.Fatalf("retired pool emitted %d metric hook calls, want 0", postCloseHooks.Load())
	}
	if p2.Dynamic() || (*Pool)(nil).Dynamic() {
		t.Fatal("static or nil pool reported Dynamic=true")
	}

	// Case 5: Budget denial hook fires on both application and transport retries,
	// and client cancellation during backoff returns context.Canceled / StopCancelled.
	p3, err := NewPool(config.UpstreamConfig{
		Name:     "app-cancel-budget",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9401", Weight: 1},
			{Address: "127.0.0.1:9402", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			RetryBudgetPercent: 1,
			RetryOn:            []string{"http_503"},
			CircuitOn:          []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer p3.Close()
	p3.jitter = func(d time.Duration) time.Duration { return d }
	var denied atomic.Int64
	p3.SetRetryHooks(nil, func(string) { denied.Add(1) })
	for p3.Budget().Allow() {
	}
	stop, _ = p3.Do(context.Background(), RetryRequest{Replayable: true}, func(_ context.Context, _ Attempt, _ int) AttemptResult {
		return AttemptResult{RetryOutcome: true, RetainOnStop: func() {}}
	})
	if stop != StopBudget || denied.Load() != 1 {
		t.Fatalf("app budget denied: stop=%q denied=%d", stop, denied.Load())
	}
	stop, _ = p3.Do(context.Background(), RetryRequest{Replayable: true}, func(_ context.Context, _ Attempt, _ int) AttemptResult {
		return AttemptResult{Err: errors.New("dial reset")}
	})
	if stop != StopBudget || denied.Load() != 2 {
		t.Fatalf("transport budget denied: stop=%q denied=%d", stop, denied.Load())
	}

	// Resilience() exposes canonical RetryOn and CircuitOn slices.
	resView := p3.Resilience()
	if len(resView.Limits.RetryOn) != 1 || len(resView.Limits.CircuitOn) != 1 {
		t.Fatalf("Resilience() limits = %+v", resView.Limits)
	}

	// Client cancellation during application-retry backoff and transport-retry backoff.
	p3.Budget().SetPercent(0)
	for _, kind := range []string{"app", "transport"} {
		cctx, cancel := context.WithCancel(context.Background())
		stop, derr = p3.Do(cctx, RetryRequest{
			Replayable:     true,
			BackoffInitial: 50 * time.Millisecond,
			BackoffMax:     100 * time.Millisecond,
		}, func(_ context.Context, _ Attempt, _ int) AttemptResult {
			go func() {
				time.Sleep(5 * time.Millisecond)
				cancel()
			}()
			if kind == "app" {
				return AttemptResult{RetryOutcome: true, Abandon: func() {}}
			}
			return AttemptResult{Err: errors.New("dial reset")}
		})
		if stop != StopCancelled || (!errors.Is(derr, context.Canceled) && kind == "app") {
			t.Fatalf("%s cancel in backoff: stop=%q err=%v", kind, stop, derr)
		}
	}
}

func TestApplicationStatusAmplificationBoundedUnderShedding(t *testing.T) {
	p, err := NewPool(config.UpstreamConfig{
		Name:     "shed-amp",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9301", Weight: 1},
			{Address: "127.0.0.1:9302", Weight: 1},
			{Address: "127.0.0.1:9303", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			RetryAttempts:      3,
			RetryBudgetPercent: 10,
			RetryOn:            []string{"http_503", "http_429"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	const inbound = 5000
	rr := p.RetryRequestFor(RetryOverride{}, true)
	attempts := 0
	for range inbound {
		_, _ = p.Do(context.Background(), rr, func(_ context.Context, _ Attempt, _ int) AttemptResult {
			attempts++
			return AttemptResult{
				RetryOutcome: true,
				Abandon:      func() {},
				RetainOnStop: func() {},
			}
		})
	}
	retries := attempts - inbound
	ceiling := inbound*10/100 + 2*minFreeRetries
	if retries > ceiling || attempts <= inbound {
		t.Fatalf("inbound=%d attempts=%d retries=%d, want (0, %d]", inbound, attempts, retries, ceiling)
	}
	for _, b := range p.Backends() {
		if b.Inflight() != 0 || !b.Available() {
			t.Fatalf("backend %s state after shedding: inflight=%d available=%t", b.Address, b.Inflight(), b.Available())
		}
	}
}

func TestCircuitStaleProbeDoesNotFreeNewEpochSlot(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	c := newCircuit(1, time.Second, 1)
	c.now = func() time.Time { return now }

	// Trip into OPEN (epoch advances).
	a0 := c.admit()
	if !a0.ok() || !c.failure(a0) {
		t.Fatal("expected initial failure to open circuit")
	}

	// Advance past failTimeout and admit probe P1 in HALF_OPEN.
	now = now.Add(2 * time.Second)
	p1 := c.admit()
	if !p1.ok() || !p1.probe {
		t.Fatalf("expected HALF_OPEN probe P1, got %+v", p1)
	}

	// Simulate an intervening active-health/epoch transition to OPEN and into a new HALF_OPEN window.
	c.mu.Lock()
	c.openLocked(now)
	c.mu.Unlock()
	now = now.Add(2 * time.Second)
	p2 := c.admit()
	if !p2.ok() || !p2.probe {
		t.Fatalf("expected new-epoch HALF_OPEN probe P2, got %+v", p2)
	}

	// Stale P1 completing (success or failure) in an older epoch must NOT free P2's probe slot!
	c.success(p1)
	c.failure(p1)
	if extra := c.admit(); extra.ok() {
		t.Fatalf("stale probe completion freed new-epoch probe slot, allowing concurrent probe %+v", extra)
	}

	// P2 itself cleanly closes the circuit.
	if !c.success(p2) {
		t.Fatal("expected current-epoch probe P2 to close circuit")
	}
}

func TestPoolDoHasUntriedRespectsMaxActivePerBackendAndRetryCount(t *testing.T) {
	p, err := NewPool(config.UpstreamConfig{
		Name:     "sat-peer",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9501", Weight: 1},
			{Address: "127.0.0.1:9502", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			MaxActivePerBackend: 1,
			RetryAttempts:       2,
			RetryOn:             []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	var retryMetrics atomic.Int64
	p.SetRetryHooks(func(string, StopReason) { retryMetrics.Add(1) }, nil)

	// Hold backend[1] at its max_active_per_backend = 1 cap.
	p.Backends()[1].acquire()
	defer p.Release(p.Backends()[1])

	abandoned := false
	retained := false
	stop, derr := p.Do(context.Background(), p.RetryRequestFor(RetryOverride{}, true), func(_ context.Context, b Attempt, _ int) AttemptResult {
		if b.Address != "127.0.0.1:9501" {
			t.Fatalf("picked saturated backend %s", b.Address)
		}
		return AttemptResult{
			RetryOutcome: true,
			Abandon:      func() { abandoned = true },
			RetainOnStop: func() { retained = true },
		}
	})
	if derr != nil || stop != StopNoBackend || abandoned || !retained {
		t.Fatalf("saturated peer stop=%q err=%v abandoned=%t retained=%t, want StopNoBackend retained without abandon", stop, derr, abandoned, retained)
	}
	if retryMetrics.Load() != 0 {
		t.Fatalf("undispatched retry recorded %d retry metric events, want 0", retryMetrics.Load())
	}

	// Also verify transport failure followed by failed PickKeyed on n=2 emits 0 retry metric events.
	pFail, err := NewPool(config.UpstreamConfig{
		Name:     "pick-fail",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9601", Weight: 1},
			{Address: "127.0.0.1:9602", Weight: 1},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pFail.Close()
	var failRetries atomic.Int64
	pFail.SetRetryHooks(func(string, StopReason) { failRetries.Add(1) }, nil)
	_, derr = pFail.Do(context.Background(), pFail.RetryRequestFor(RetryOverride{}, true), func(_ context.Context, _ Attempt, n int) AttemptResult {
		if n == 1 {
			// Mark peer unhealthy before n=2 PickKeyed runs.
			pFail.Backends()[0].setActiveHealthy(false)
			pFail.Backends()[1].setActiveHealthy(false)
			return AttemptResult{Err: errors.New("dial reset")}
		}
		return AttemptResult{}
	})
	if derr == nil || failRetries.Load() != 0 {
		t.Fatalf("failed n=2 PickKeyed err=%v retries=%d, want err!=nil and 0 dispatched retries", derr, failRetries.Load())
	}
}

func TestRegistryRetirePoolFencesRemovedNameWhileRebuiltLiveNameStillCounts(t *testing.T) {
	var eventsMu sync.Mutex
	counts := map[string]int{}
	retired := map[string]bool{}
	reg := NewRegistry(RegistryOptions{
		OnPoolRetired: func(name string) {
			eventsMu.Lock()
			retired[name] = true
			delete(counts, name)
			eventsMu.Unlock()
		},
	})
	defer reg.CloseAll()

	wireHooks := func(pool *Pool) {
		pool.SetRetryHooks(func(name string, _ StopReason) {
			eventsMu.Lock()
			counts[name]++
			eventsMu.Unlock()
		}, func(name string) {
			eventsMu.Lock()
			counts[name]++
			eventsMu.Unlock()
		})
	}

	reg.Begin()
	keepOld, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "keep",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9701"}, {Address: "127.0.0.1:9702"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	wireHooks(keepOld)
	dropOld, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "drop",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9703"}, {Address: "127.0.0.1:9704"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	wireHooks(dropOld)
	reg.Commit()

	// Rebuild "keep" with a new strategy (old pool closes, name stays live) and remove "drop".
	// Also rebuild "drop" once before removing it so two generations (dropGen1 and dropGen2) drain concurrently!
	reg.Begin()
	dropGen2, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "drop",
		Strategy: "least_conn",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9703"}, {Address: "127.0.0.1:9704"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	wireHooks(dropGen2)
	keepMid, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "keep",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9701"}, {Address: "127.0.0.1:9702"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	wireHooks(keepMid)
	reg.Commit()

	reg.Begin()
	keepNew, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "keep",
		Strategy: "least_conn",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9701"}, {Address: "127.0.0.1:9702"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	wireHooks(keepNew)
	reg.Commit()

	// Draining completion on keepOld still counts because "keep" is still a live upstream name;
	// draining completions on BOTH dropOld (gen 1) AND dropGen2 (gen 2) are fenced!
	keepOld.observeRetryAttempts(1, StopSuccess)
	dropOld.observeRetryAttempts(1, StopSuccess)
	dropGen2.observeRetryAttempts(1, StopSuccess)
	dropOld.observeRetryBudgetDenied()
	dropGen2.observeRetryBudgetDenied()

	eventsMu.Lock()
	if counts["keep"] != 1 {
		eventsMu.Unlock()
		t.Fatalf("rebuilt live pool draining retry count = %d, want 1", counts["keep"])
	}
	if !retired["drop"] || counts["drop"] != 0 {
		eventsMu.Unlock()
		t.Fatalf("retired pool resurrected series: retired=%t count=%d", retired["drop"], counts["drop"])
	}
	eventsMu.Unlock()

	// Mixed transport -> abandoned application retry clears stale lastErr on later PickKeyed failure.
	pMix, err := NewPool(config.UpstreamConfig{
		Name:     "mix-err",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9801", Weight: 1},
			{Address: "127.0.0.1:9802", Weight: 1},
			{Address: "127.0.0.1:9803", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			RetryAttempts: 3,
			RetryOn:       []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pMix.Close()
	staleErr := errors.New("stale-attempt-1-conn-refused")
	stop, mixErr := pMix.Do(context.Background(), pMix.RetryRequestFor(RetryOverride{}, true), func(_ context.Context, _ Attempt, n int) AttemptResult {
		if n == 1 {
			return AttemptResult{Err: staleErr}
		}
		if n == 2 {
			return AttemptResult{
				RetryOutcome: true,
				Abandon: func() {
					for _, b := range pMix.Backends() {
						b.setActiveHealthy(false)
					}
				},
			}
		}
		return AttemptResult{}
	})
	if stop != StopNoBackend || !errors.Is(mixErr, ErrNoAvailableBackend) || errors.Is(mixErr, staleErr) {
		t.Fatalf("mixed retry returned stale error: stop=%q err=%v", stop, mixErr)
	}

	// Budget rotation under concurrent Allow() never double-spends across epoch boundary.
	b := NewBudget(10)
	var nowNano atomic.Int64
	nowNano.Store(time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC).UnixNano())
	b.now = func() time.Time { return time.Unix(0, nowNano.Load()) }
	for range 20 {
		b.Primary()
	}
	// Total budget across epoch N and N+1 with 20 primaries at 10% + minFreeRetries(3) is 5.
	var granted atomic.Int64
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if id == 8 {
				nowNano.Add(int64(retryBudgetWindow))
			}
			for range 4 {
				if b.Allow() {
					granted.Add(1)
				}
			}
		}(g)
	}
	wg.Wait()
	if granted.Load() != 5 {
		t.Fatalf("concurrent budget rotation granted %d retries, want exact 5", granted.Load())
	}

	// Backward clock step between epoch read and windowAt never spins indefinitely.
	var calls atomic.Int64
	bStep := NewBudget(10)
	baseT := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	bStep.win.Store(&budgetWindow{epoch: baseT.UnixNano() / int64(retryBudgetWindow)})
	bStep.now = func() time.Time {
		if calls.Add(1) == 1 {
			return baseT.Add(2 * retryBudgetWindow)
		}
		return baseT
	}
	bStep.Primary()
	calls.Store(0)
	bStep.win.Store(&budgetWindow{epoch: baseT.UnixNano() / int64(retryBudgetWindow)})
	_ = bStep.Allow()

	// Aborted candidate builds do not leak entries in Registry.metricGates, and retry callbacks
	// querying Registry.Stats() concurrent with Commit() retirement do not deadlock.
	reg.Begin()
	abortedPool, err := reg.For(context.Background(), config.UpstreamConfig{
		Name:     "never-committed",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9901"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.Abort()
	if _, leaked := reg.metricGates["never-committed"]; leaked {
		t.Fatal("aborted build leaked metricGates entry")
	}
	abortedPool.observeRetryAttempts(1, StopSuccess)

	// Aborting a candidate rebuild of an ALREADY-LIVE upstream name ("keep") must NOT silence
	// retry metrics on the live pool or on a subsequent committed replacement!
	reg.Begin()
	_, err = reg.For(context.Background(), config.UpstreamConfig{
		Name:     "keep",
		Strategy: "consistent_hash",
		Hash:     &config.HashConfig{Key: "header", Name: "X-Key"},
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9701"}, {Address: "127.0.0.1:9702"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg.Abort()
	keepNew.observeRetryAttempts(1, StopSuccess)
	eventsMu.Lock()
	afterAbortKeep := counts["keep"]
	eventsMu.Unlock()
	if afterAbortKeep != 2 {
		t.Fatalf("aborting candidate replacement silenced live pool metrics: got %d, want 2", afterAbortKeep)
	}
}

func TestPoolDoDoesNotDispatchSecondAttemptAfterCancellation(t *testing.T) {
	for _, mode := range []string{"application_zero_backoff", "transport_zero_backoff"} {
		t.Run(mode, func(t *testing.T) {
			p, err := NewPool(config.UpstreamConfig{
				Name:     "cancel-zero-" + mode,
				Strategy: "round_robin",
				Servers: []config.UpstreamServer{
					{Address: "127.0.0.1:9911", Weight: 1},
					{Address: "127.0.0.1:9912", Weight: 1},
				},
				Resilience: &config.ResilienceConfig{
					RetryAttempts: 2,
					RetryOn:       []string{"http_503"},
				},
			}, "http")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			p.jitter = func(time.Duration) time.Duration { return 0 }

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var callbacks atomic.Int64
			var retryMetricCalls atomic.Int64
			p.SetRetryHooks(func(string, StopReason) { retryMetricCalls.Add(1) }, nil)

			stop, derr := p.Do(ctx, RetryRequest{
				Replayable:     true,
				MaxAttempts:    2,
				BackoffInitial: 0,
				BackoffMax:     0,
			}, func(_ context.Context, _ Attempt, n int) AttemptResult {
				callbacks.Add(1)
				if mode == "application_zero_backoff" {
					return AttemptResult{
						RetryOutcome: true,
						RetryAfter:   RetryAfterHint{Kind: RetryAfterValid, Delay: 0},
						Abandon: func() {
							// Cancel after retry decision scheduled zero-backoff retry, before next dispatch.
							cancel()
						},
					}
				}
				return AttemptResult{Err: errors.New("dial reset")}
			})
			if mode == "transport_zero_backoff" {
				// Re-run transport case canceling inside OnRetry (after Retryable passed, before dispatch).
				callbacks.Store(0)
				retryMetricCalls.Store(0)
				ctx2, cancel2 := context.WithCancel(context.Background())
				defer cancel2()
				stop, derr = p.Do(ctx2, RetryRequest{
					Replayable:     true,
					MaxAttempts:    2,
					BackoffInitial: 0,
					BackoffMax:     0,
					OnRetry:        func(int, RetryTrigger) { cancel2() },
				}, func(_ context.Context, _ Attempt, _ int) AttemptResult {
					callbacks.Add(1)
					return AttemptResult{Err: errors.New("dial reset")}
				})
			}
			if callbacks.Load() != 1 {
				t.Fatalf("%s invoked attempt callback %d times after cancellation, want 1 (stop=%q err=%v)", mode, callbacks.Load(), stop, derr)
			}
			if stop != StopCancelled {
				t.Fatalf("%s stop = %q, want %q", mode, stop, StopCancelled)
			}
			if retryMetricCalls.Load() != 0 {
				t.Fatalf("%s recorded %d dispatched retries after cancellation, want 0", mode, retryMetricCalls.Load())
			}
		})
	}

	// Budget allowance is refunded when cancellation aborts backoff before dispatch,
	// and draining circuit/health/affinity hooks on retired pool names are suppressed.
	pRefund, err := NewPool(config.UpstreamConfig{
		Name:     "refund-on-cancel",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:9921", Weight: 1},
			{Address: "127.0.0.1:9922", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			RetryBudgetPercent: 1,
			RetryOn:            []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pRefund.Close()
	pRefund.jitter = func(d time.Duration) time.Duration { return d }
	beforeRem := pRefund.Budget().Status().Remaining
	cctx, cancel := context.WithCancel(context.Background())
	_, _ = pRefund.Do(cctx, RetryRequest{
		Replayable:     true,
		BackoffInitial: 50 * time.Millisecond,
		BackoffMax:     50 * time.Millisecond,
	}, func(_ context.Context, _ Attempt, _ int) AttemptResult {
		go func() {
			time.Sleep(5 * time.Millisecond)
			cancel()
		}()
		return AttemptResult{RetryOutcome: true, Abandon: func() {}}
	})
	// Only the primary was added (+0 retries spent because the cancelled retry refunded its slot).
	if st := pRefund.Budget().Status(); st.Retries != 0 || st.Remaining < beforeRem {
		t.Fatalf("cancelled backoff consumed budget without dispatch: %+v (beforeRemaining=%d)", st, beforeRem)
	}

	var postRetireSeries atomic.Int64
	reg2 := NewRegistry(RegistryOptions{
		OnCircuitTransition: func(string, BackendState) { postRetireSeries.Add(1) },
		OnBackendsHealthy:   func(string, int) { postRetireSeries.Add(1) },
		OnAffinityKey:       func(string, string) { postRetireSeries.Add(1) },
		OnPoolRetired:       func(string) { postRetireSeries.Store(0) },
	})
	defer reg2.CloseAll()
	reg2.Begin()
	ephem, err := reg2.For(context.Background(), config.UpstreamConfig{
		Name:     "ephem-all-hooks",
		Strategy: "consistent_hash",
		Hash:     &config.HashConfig{Key: "header", Name: "X-K"},
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9931"}},
		Resilience: &config.ResilienceConfig{
			MaxFails:  1,
			CircuitOn: []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	reg2.Commit()
	atEphem, err := ephem.Pick()
	if err != nil {
		t.Fatal(err)
	}
	// Retire "ephem-all-hooks" while atEphem is still draining!
	reg2.Begin()
	reg2.Commit()
	ephem.RecordApplicationAttempt(atEphem, OutcomeUnavailable, BackendApplicationResult())
	ephem.Release(atEphem.Backend)
	reqK, _ := http.NewRequest(http.MethodGet, "http://edge/", nil)
	reqK.Header.Set("X-K", "v1")
	_ = ephem.AffinityKey(reqK)
	if postRetireSeries.Load() != 0 {
		t.Fatalf("draining retired pool resurrected %d metric hook calls, want 0", postRetireSeries.Load())
	}

	// Budget.Reserve refund across window rotation restores Remaining, and OnCircuitTransition
	// querying Registry.Stats / Pool.Stats never self-deadlocks on circuit.mu or policyMu.
	bRot := NewBudget(10)
	tRot := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	bRot.now = func() time.Time { return tRot }
	bRot.win.Store(&budgetWindow{epoch: tRot.UnixNano() / int64(retryBudgetWindow)})
	okRes, _, refundRes := bRot.Reserve()
	if !okRes {
		t.Fatal("expected Reserve to succeed")
	}
	tRot = tRot.Add(retryBudgetWindow)
	if got := bRot.Status().Remaining; got != minFreeRetries-1 {
		t.Fatalf("Remaining with in-flight reservation across rotation = %d, want %d", got, minFreeRetries-1)
	}
	refundRes()
	if got := bRot.Status().Remaining; got != minFreeRetries {
		t.Fatalf("Remaining after post-rotation refund = %d, want %d", got, minFreeRetries)
	}

	// SleepBudget equality (1s == 1s) allows Retry-After: 1s while rejecting 2s.
	dEq, sEq := backoffWithinBudgets(1, 0, time.Second, 5*time.Second, 5*time.Second, time.Second, time.Second, RetryAfterHint{Kind: RetryAfterValid, Delay: time.Second}, func(d time.Duration) time.Duration { return d })
	if sEq != StopNone || dEq != time.Second {
		t.Fatalf("SleepBudget equality: delay=%s stop=%q, want 1s/none", dEq, sEq)
	}
	if _, sGt := backoffWithinBudgets(1, 0, time.Second, 5*time.Second, 5*time.Second, time.Second, time.Second, RetryAfterHint{Kind: RetryAfterValid, Delay: 2 * time.Second}, func(d time.Duration) time.Duration { return d }); sGt != StopRetryAfter {
		t.Fatalf("SleepBudget exceeded: stop=%q, want %q", sGt, StopRetryAfter)
	}

	var regStats *Registry
	regStats = NewRegistry(RegistryOptions{
		OnCircuitTransition: func(string, BackendState) {
			_ = regStats.Stats()
		},
	})
	defer regStats.CloseAll()
	regStats.Begin()
	pNoDeadlock, err := regStats.For(context.Background(), config.UpstreamConfig{
		Name:    "no-deadlock",
		Servers: []config.UpstreamServer{{Address: "127.0.0.1:9941"}},
		Resilience: &config.ResilienceConfig{
			MaxFails:  1,
			CircuitOn: []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	regStats.Commit()
	atND, err := pNoDeadlock.Pick()
	if err != nil {
		t.Fatal(err)
	}
	pNoDeadlock.RecordApplicationAttempt(atND, OutcomeUnavailable, BackendApplicationResult())
	pNoDeadlock.Release(atND.Backend)

	// Cover nil-pool guard, HALF_OPEN HealthSuccess/HealthNeutral branches in RecordApplicationAttempt,
	// forceClose with transition hook, post-rotation Reserve commit, and backoffWithinBudgets bounds.
	_, _ = (*Pool)(nil).RecordApplicationAttempt(Attempt{}, OutcomeUnavailable, BackendApplicationResult())
	pHO, err := NewPool(config.UpstreamConfig{
		Name:    "ho-app",
		Servers: []config.UpstreamServer{{Address: "127.0.0.1:9951"}},
		Resilience: &config.ResilienceConfig{
			MaxFails:    1,
			FailTimeout: config.Duration(10 * time.Millisecond),
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pHO.Close()
	pHO.SetCircuitHook(func(string, BackendState) {})
	atHO, _ := pHO.Pick()
	pHO.MarkFailure(atHO)
	pHO.Release(atHO.Backend)
	pHO.Backends()[0].circuit.forceClose()
	atHO2, _ := pHO.Pick()
	pHO.MarkFailure(atHO2)
	pHO.Release(atHO2.Backend)
	time.Sleep(20 * time.Millisecond)
	probeNeutral, _ := pHO.Pick()
	pHO.RecordApplicationAttempt(probeNeutral, OutcomeUnavailable, ApplicationNeutral())
	pHO.Release(probeNeutral.Backend)
	probeSucc, _ := pHO.Pick()
	pHO.RecordApplicationAttempt(probeSucc, OutcomeUnavailable, BackendApplicationResult())
	pHO.Release(probeSucc.Backend)

	// Post-rotation Reserve commit charges the rotated window cleanly.
	bCom := NewBudget(10)
	tCom := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	bCom.now = func() time.Time { return tCom }
	bCom.win.Store(&budgetWindow{epoch: tCom.UnixNano() / int64(retryBudgetWindow)})
	okCom, commitFn, _ := bCom.Reserve()
	if !okCom {
		t.Fatal("expected Reserve to succeed")
	}
	tCom = tCom.Add(retryBudgetWindow)
	commitFn(context.Background())
	if st := bCom.Status(); st.Retries != 1 {
		t.Fatalf("post-rotation commit Retries = %d, want 1", st.Retries)
	}
	canceledCtx, cancelImm := context.WithCancel(context.Background())
	cancelImm()
	okCanc, commitCanc, _ := bCom.Reserve()
	if !okCanc || !errors.Is(commitCanc(canceledCtx), context.Canceled) {
		t.Fatal("commit with cancelled context should return cancellation and refund")
	}
	if st := bCom.Status(); st.Retries != 1 {
		t.Fatalf("cancelled commit left Retries = %d, want 1", st.Retries)
	}

	// Cover nil-metricGate fallback, failureQuiet on already-open circuit, and Registry healthHookFor OnBackendsHealthy.
	barePool := &Pool{name: "bare"}
	barePool.SetRetryHooks(func(string, StopReason) {}, nil)
	barePool.observeRetryAttempts(1, StopSuccess)

	cOpen := newCircuit(2, time.Second, 1)
	aSame1 := cOpen.admit()
	aSame2 := cOpen.admit()
	cOpen.failure(aSame1)
	cOpen.failure(aSame2) // opens circuit
	// Another request admitted in the old epoch arrives vs same-epoch non-probe while phase != phaseClosed:
	cOpen.mu.Lock()
	sameEpochOpen := admission{epoch: cOpen.epoch}
	cOpen.mu.Unlock()
	cOpen.failure(sameEpochOpen)

	var healthyReported atomic.Int64
	regHealth := NewRegistry(RegistryOptions{
		OnHealth:          func(string, string, bool) {},
		OnBackendsHealthy: func(string, int) { healthyReported.Add(1) },
	})
	defer regHealth.CloseAll()
	regHealth.Begin()
	pRegH, err := regHealth.For(context.Background(), config.UpstreamConfig{
		Name:    "reg-health",
		Servers: []config.UpstreamServer{{Address: "127.0.0.1:9961"}},
		Resilience: &config.ResilienceConfig{
			MaxFails: 1,
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	regHealth.Commit()
	atRH, _ := pRegH.Pick()
	pRegH.MarkFailure(atRH)
	pRegH.Release(atRH.Backend)
	if healthyReported.Load() == 0 {
		t.Fatal("expected OnBackendsHealthy callback via healthHookFor")
	}

	// Concurrent Reserve + commit/refund contention never exceeds budget ceiling (ABA guard).
	bABA := NewBudget(10)
	for range 20 {
		bABA.Primary()
	}
	var abaCommitted atomic.Int64
	var abaWG sync.WaitGroup
	for range 32 {
		abaWG.Add(1)
		go func() {
			defer abaWG.Done()
			for range 20 {
				ok, commitABA, refundABA := bABA.Reserve()
				if !ok {
					continue
				}
				if commitABA(context.Background()) == nil {
					abaCommitted.Add(1)
				} else {
					refundABA()
				}
			}
		}()
	}
	abaWG.Wait()
	if abaCommitted.Load() != 5 {
		t.Fatalf("concurrent Reserve/commit committed %d retries, want exact 5", abaCommitted.Load())
	}

	// backoffWithinBudgets clamps initial > sleepRemaining and stops when sleepRemaining == 0 with initial > 0.
	if d, s := backoffWithinBudgets(1, 500*time.Millisecond, time.Second, 5*time.Second, 5*time.Second, 200*time.Millisecond, 200*time.Millisecond, RetryAfterHint{}, func(d time.Duration) time.Duration { return d }); s != StopNone || d != 200*time.Millisecond {
		t.Fatalf("clamped initial: d=%s stop=%q, want 200ms/none", d, s)
	}
	if _, s := backoffWithinBudgets(1, 50*time.Millisecond, 100*time.Millisecond, 5*time.Second, 5*time.Second, 200*time.Millisecond, 0, RetryAfterHint{}, func(d time.Duration) time.Duration { return d }); s != StopDeadline {
		t.Fatalf("zero sleepRemaining with initial>0: stop=%q, want %q", s, StopDeadline)
	}
}

func FuzzParseRetryAfter(f *testing.F) {
	for _, seed := range []string{
		"",
		"0",
		"5",
		"86400",
		"86401",
		"-1",
		"99999999999999999999999999999",
		"Sun, 29 Nov 2026 12:00:05 GMT",
		"Sunday, 29-Nov-26 12:00:05 GMT",
		"Sun Nov 29 12:00:05 2026",
		"invalid",
	} {
		f.Add(seed)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, raw string) {
		h := ParseRetryAfter([]string{raw}, now)
		if h.Kind == RetryAfterValid && (h.Delay < 0 || h.Delay > resilience.MaxRetryAfterHorizon) {
			t.Fatalf("ParseRetryAfter(%q) produced out-of-bounds valid delay %s", raw, h.Delay)
		}
		if h.Kind != RetryAfterValid && h.Delay != 0 {
			t.Fatalf("ParseRetryAfter(%q) non-valid kind %v had non-zero delay %s", raw, h.Kind, h.Delay)
		}
	})
}
