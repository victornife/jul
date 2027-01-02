// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/resilience"
)

func buildTestFallbackDispatch(t testing.TB, limits *config.ResilienceConfig) (*FallbackDispatch, *Pool, *Pool) {
	t.Helper()
	p, err := NewPool(config.UpstreamConfig{Name: "primary", Resilience: limits, Discovery: &config.DiscoveryConfig{Type: "dns"}}, "http")
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewPool(config.UpstreamConfig{Name: "fallback", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8200", Weight: 1}}}, "http")
	if err != nil {
		t.Fatal(err)
	}
	d, err := newFallbackDispatch(p, f)
	if err != nil {
		t.Fatal(err)
	}
	d.activate()
	t.Cleanup(p.Close)
	t.Cleanup(f.Close)
	t.Cleanup(d.retire)
	return d, p, f
}

func admitFallback(d *FallbackDispatch, req *http.Request, retire <-chan struct{}) (DispatchAdmission, error) {
	res, err := d.Reserve(req.Context(), retire)
	if err != nil {
		return DispatchAdmission{}, err
	}
	claim, err := res.Claim(req)
	if err != nil {
		res.Release()
	}
	return claim, err
}

func expectFallbackDispatch(t *testing.T, d *FallbackDispatch, want *Pool) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	claim, err := admitFallback(d, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.Pool.Admission().Release()
	_, err = claim.Do(req.Context(), RetryRequest{}, func(_ context.Context, at Attempt, _ int) AttemptResult {
		if claim.Pool != want || at.Backend != want.Backends()[0] {
			t.Errorf("dispatched %s/%s, want %s/%s", claim.Pool.Name(), at.Address, want.Name(), want.Backends()[0].Address)
		}
		claim.Pool.MarkSuccess(at)
		return AttemptResult{}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFallbackDispatchUsesPublishedReadinessAcrossFlaps(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	expectFallbackDispatch(t, d, f)
	targets := []Target{{Address: "127.0.0.1:8100"}}
	p.UpdateTargets(targets)
	first := p.closedSince
	if first.IsZero() {
		t.Fatal("publishing ready membership did not establish continuous eligibility")
	}
	expectFallbackDispatch(t, d, f)

	p.UpdateTargets(nil)
	if !p.closedSince.IsZero() {
		t.Fatal("withdrawal did not clear eligibility without a dispatch")
	}
	p.UpdateTargets(targets)
	latest := p.closedSince
	clock := latest.Add(fallbackStabilization - time.Nanosecond)
	d.now = func() time.Time { return clock }
	expectFallbackDispatch(t, d, f)

	f.publishActiveHealth(f.Backends()[0], false)
	expectFallbackDispatch(t, d, p)
	f.publishActiveHealth(f.Backends()[0], true)
	expectFallbackDispatch(t, d, f)
	clock = latest.Add(fallbackStabilization)
	expectFallbackDispatch(t, d, p)

	p.publishActiveHealth(p.Backends()[0], false)
	expectFallbackDispatch(t, d, f)
	f.publishActiveHealth(f.Backends()[0], false)
	_, err := admitFallback(d, httptest.NewRequest(http.MethodGet, "http://jul.test/", nil), nil)
	if !errors.Is(err, ErrNoAvailableBackend) {
		t.Fatalf("both unavailable: got %v", err)
	}
	for _, pool := range []*Pool{p, f} {
		if pool.Admission().Active() != 0 || pool.Backends()[0].Inflight() != 0 {
			t.Fatalf("pool %s retained ownership after request completion", pool.Name())
		}
	}
}

func TestFallbackDispatchRechecksAfterQueueAndDoesNotSpillSaturation(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1})
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	held, err := admitFallback(d, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	retiredBackend := held.Attempt.Backend
	type result struct {
		claim DispatchAdmission
		err   error
	}
	waiter := make(chan result, 1)
	go func() {
		claim, err := admitFallback(d, req, nil)
		waiter <- result{claim, err}
	}()
	waitPending(t, p.Admission(), 1)
	if _, err := admitFallback(d, req, nil); !errors.Is(err, ErrOverloaded) {
		t.Fatalf("saturated primary did not return its capacity error: %v", err)
	}
	if f.Admission().Active() != 0 || retiredBackend.Inflight() != 1 {
		t.Fatal("saturation spilled to fallback or lost the admitted exchange")
	}

	p.UpdateTargets(nil)
	if retiredBackend.Inflight() != 1 {
		t.Fatal("withdrawal altered already-admitted work")
	}
	held.Pool.Release(held.Attempt.Backend)
	held.Pool.Admission().Release()
	select {
	case got := <-waiter:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.claim.Pool.Admission().Release()
		defer got.claim.Pool.Release(got.claim.Attempt.Backend)
		if got.claim.Pool != f || retiredBackend.Inflight() != 0 || p.Admission().Active() != 0 {
			t.Fatalf("stale queue grant survived withdrawal: granted %s; retired inflight=%d active=%d",
				got.claim.Pool.Name(), retiredBackend.Inflight(), p.Admission().Active())
		}
	case <-time.After(time.Second):
		t.Fatal("queued dispatch did not complete")
	}
}

func TestFallbackDispatchRefusedAdmissionDoesNotActivateRecovery(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	if status := d.status(); status.State != "fallback" || !status.ActivatedAt.IsZero() {
		t.Fatalf("prospective status = %+v", status)
	}
	retired := make(chan struct{})
	close(retired)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	res, err := d.Reserve(req.Context(), retired)
	if !errors.Is(err, ErrRetired) {
		res.Release()
		t.Fatalf("retired handler dispatch returned %v", err)
	}
	if !d.state.activatedAt.IsZero() || f.Admission().Active() != 0 {
		t.Fatal("rejected dispatch activated recovery or leaked admission")
	}
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
	expectFallbackDispatch(t, d, p)
}

func TestFallbackTransferRefusesFullDestinationWithoutQueuing(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	f.SetPolicy(mustPolicy(t, resilience.Options{MaxActiveRequests: 1, MaxPendingRequests: 2}))
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	res, err := d.Reserve(req.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	p.UpdateTargets(nil)
	held, err := admitFallback(d, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Release(held.Attempt.Backend)
	defer f.Admission().Release()

	_, err = res.Claim(req)
	var refusal *DispatchRefusal
	if !errors.Is(err, ErrOverloaded) || !errors.As(err, &refusal) || refusal.Pool != f {
		t.Fatalf("late transfer must report refusal by %s, got %v", f.Name(), err)
	}
	res.Release()
	if p.Admission().Active() != 0 || f.Admission().Active() != 1 || f.Admission().Pending() != 0 || held.Attempt.Inflight() != 1 {
		t.Fatal("refused transfer leaked, queued, or borrowed the occupied slot")
	}
}

func TestFallbackRetriesDoNotUseMembersPublishedAfterAdmission(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	f.strategy = "weighted_round_robin"
	f.balancer = f.newBalancer()
	original := f.Backends()[0].Address
	peer := "127.0.0.1:8201"
	added := "127.0.0.1:8202"
	f.UpdateBackends([]config.UpstreamServer{{Address: original, Weight: 1}, {Address: peer, Weight: 1}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	admitted, err := admitFallback(d, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Admission().Release()
	other := peer
	if admitted.Attempt.Address == peer {
		other = original
	}
	var seen []string
	_, err = admitted.Do(req.Context(), RetryRequest{Replayable: true}, func(_ context.Context, at Attempt, n int) AttemptResult {
		seen = append(seen, at.Address)
		if n == 1 {
			f.UpdateBackends([]config.UpstreamServer{{Address: other, Weight: 1}, {Address: added, Weight: 1}})
			return AttemptResult{Err: errAttempt}
		}
		return AttemptResult{}
	})
	if err != nil || !slices.Equal(seen, []string{admitted.Attempt.Address, other}) {
		t.Fatalf("old request tried %v with error %v, want %s then %s", seen, err, admitted.Attempt.Address, other)
	}
	if p.Admission().Active() != 0 {
		t.Fatal("retry escaped the selected pool")
	}
	if weights := f.balancer.(*weightedRR).weights; len(weights) != 0 {
		t.Fatalf("pinned retry polluted the live balancer with retired members: %v", weights)
	}
}

func TestFallbackRetryCannotClaimAfterWithdrawal(t *testing.T) {
	for _, test := range []struct {
		name        string
		application bool
		retirePair  bool
	}{
		{"peer removal before retry decision keeps the application response", true, false},
		{"peer removal after retry decision preserves the transport error", false, false},
		{"pair retirement before retry decision keeps the application response", true, true},
		{"pair retirement after retry decision preserves the transport error", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, _, f := buildTestFallbackDispatch(t, nil)
			f.UpdateBackends([]config.UpstreamServer{
				{Address: f.Backends()[0].Address},
				{Address: "127.0.0.1:8201"},
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
			admitted, err := admitFallback(d, req, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Admission().Release()

			withdraw := func() {
				if test.retirePair {
					d.retire()
					return
				}
				f.UpdateBackends([]config.UpstreamServer{{Address: admitted.Attempt.Address}, {Address: "127.0.0.1:8202"}})
			}
			var kept bool
			var tries int
			var wantErr error
			if !test.application {
				wantErr = errAttempt
			}
			stop, err := admitted.Do(req.Context(), RetryRequest{
				Replayable: true,
				OnRetry:    func(int, RetryTrigger) { withdraw() },
			}, func(_ context.Context, at Attempt, n int) AttemptResult {
				tries++
				if n != 1 {
					t.Errorf("retry claimed %s after peer withdrawal", at.Address)
					return AttemptResult{}
				}
				if !test.application {
					return AttemptResult{Err: errAttempt}
				}
				withdraw()
				return AttemptResult{
					RetryOutcome: true,
					RetainOnStop: func() { kept = true },
					Abandon:      func() { t.Error("abandoned response with no eligible peer") },
				}
			})
			if !errors.Is(err, wantErr) || stop != StopNoBackend || tries != 1 || kept != test.application || admitted.Attempt.Inflight() != 0 {
				t.Fatalf("stop=%s err=%v tries=%d kept=%t in_flight=%d", stop, err, tries, kept, admitted.Attempt.Inflight())
			}
		})
	}
}

func TestFallbackReservationRemainsAttributedOnRetirement(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	res, err := d.Reserve(req.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Release()
	d.retire()
	_, err = res.Claim(req)
	var refusal *DispatchRefusal
	if !errors.Is(err, ErrRetired) || !errors.As(err, &refusal) || refusal.Pool != f {
		t.Fatalf("retired reservation must report %s, got %v", f.Name(), err)
	}
	res.Release()
	if p.Admission().Active() != 0 || f.Admission().Active() != 0 || f.Backends()[0].Inflight() != 0 {
		t.Fatal("retired reservation leaked a pool or backend claim")
	}
}

func TestFallbackCancellationReleasesOnlyTheOwnedSlot(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1})
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	held, err := d.Reserve(req.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	waiter := make(chan error, 1)
	go func() {
		res, err := d.Reserve(ctx, nil)
		res.Release()
		waiter <- err
	}()
	waitPending(t, p.Admission(), 1)
	cancel()
	checkRefusal := func(err error) {
		t.Helper()
		var refusal *DispatchRefusal
		if !errors.Is(err, context.Canceled) || !errors.As(err, &refusal) || refusal.Pool != p {
			t.Fatalf("canceled request lost primary attribution: %v", err)
		}
	}
	select {
	case err := <-waiter:
		checkRefusal(err)
	case <-time.After(time.Second):
		t.Fatal("canceled queue waiter did not return")
	}
	if p.Admission().Active() != 1 || p.Admission().Pending() != 0 {
		t.Fatal("canceled waiter borrowed the held reservation or leaked a pending slot")
	}
	_, err = held.Claim(req.WithContext(ctx))
	checkRefusal(err)
	held.Release()
	if p.Admission().Active() != 0 || p.Backends()[0].Inflight() != 0 || f.Admission().Active() != 0 {
		t.Fatal("canceled reservation leaked ownership or spilled to the reserve")
	}
	expectFallbackDispatch(t, d, p)
}

func TestFallbackCanceledFirstAttemptReturnsHalfOpenSlot(t *testing.T) {
	d, p, _ := buildTestFallbackDispatch(t, &config.ResilienceConfig{
		MaxFails: 1, FailTimeout: config.Duration(time.Second), CircuitHalfOpenProbes: config.Int(1),
	})
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
	b := p.Backends()[0]
	now := time.Now()
	b.circuit.now = func() time.Time { return now }
	forceOpen(b)
	now = now.Add(time.Second)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://jul.test/", nil)
	admitted, err := admitFallback(d, req, nil)
	if err != nil || admitted.Pool != p || !admitted.Attempt.adm.probe {
		t.Fatalf("expected a primary recovery probe, got %+v, %v", admitted, err)
	}
	defer p.Admission().Release()
	cancel()
	_, err = admitted.Do(ctx, RetryRequest{}, func(context.Context, Attempt, int) AttemptResult {
		t.Fatal("a canceled request reached the origin attempt")
		return AttemptResult{}
	})
	if !errors.Is(err, context.Canceled) || b.Inflight() != 0 {
		t.Fatalf("canceled claim: error %v, in flight %d", err, b.Inflight())
	}
	expectFallbackDispatch(t, d, p)
}

func TestFallbackActiveHealthRecoveryStartsGuardAtThreshold(t *testing.T) {
	d, p, f := buildTestFallbackDispatch(t, nil)
	var code atomic.Int32
	code.Store(http.StatusServiceUnavailable)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(code.Load()))
	}))
	t.Cleanup(origin.Close)
	p.UpdateTargets([]Target{{Address: strings.TrimPrefix(origin.URL, "http://")}})
	b := p.Backends()[0]
	hc := testChecker(p, healthParamsFrom(config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/", HealthyThreshold: 2, UnhealthyThreshold: 1,
	}))
	hc.probeOne(b)
	expectFallbackDispatch(t, d, f)
	forceOpen(b)

	code.Store(http.StatusOK)
	hc.probeOne(b)
	if b.ActiveHealthy() || !d.status().PrimaryReadySince.IsZero() {
		t.Fatal("one successful probe published recovery below healthy_threshold")
	}
	hc.probeOne(b)
	recovered := d.status()
	if !b.ActiveHealthy() || b.circuit.state() != StateAvailable ||
		recovered.PrimaryReadySince.IsZero() || recovered.State != "stabilizing" {
		t.Fatalf("active health did not close the circuit and start guarded recovery: %+v", recovered)
	}
	d.now = func() time.Time { return recovered.PrimaryReadySince.Add(fallbackStabilization) }
	expectFallbackDispatch(t, d, p)
	// A former generation may still take the ordinary pick path on a pool
	// now shared with a paired handler.
	at, err := p.PickCtx(t.Context())
	if err != nil || at.Backend != b {
		t.Fatalf("ordinary pick from an eligible paired pool = %+v, %v", at, err)
	}
	p.Release(at.Backend)
}

func TestFallbackRetainsApplicationResponseAfterHandlerRetirement(t *testing.T) {
	for _, when := range []string{"before eligibility", "during eligibility"} {
		t.Run(when, func(t *testing.T) {
			d, p, f := buildTestFallbackDispatch(t, nil)
			f.UpdateBackends([]config.UpstreamServer{
				{Address: f.Backends()[0].Address, Weight: 1},
				{Address: "127.0.0.1:8201", Weight: 1},
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
			retire := make(chan struct{})
			admitted, err := admitFallback(d, req, retire)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Admission().Release()
			var retained bool
			stop, err := admitted.Do(req.Context(), RetryRequest{Replayable: true}, func(_ context.Context, at Attempt, n int) AttemptResult {
				if n != 1 {
					t.Fatal("retry dispatched after handler retirement")
				}
				if when == "before eligibility" {
					close(retire)
				} else {
					var peer *Backend
					for _, b := range f.Backends() {
						if b != at.Backend {
							peer = b
						}
					}
					peer.circuit.mu.Lock()
					peer.circuit.openLocked(peer.circuit.now())
					closeOnce := sync.OnceFunc(func() { close(retire) })
					peer.circuit.now = func() time.Time {
						closeOnce()
						return time.Now().Add(time.Hour)
					}
					peer.circuit.mu.Unlock()
				}
				return AttemptResult{
					RetryOutcome: true,
					RetainOnStop: func() {
						f.MarkSuccess(at)
						retained = true
					},
					Abandon: func() { t.Error("retirement discarded the origin response") },
				}
			})
			if err != nil || stop != StopNoBackend || !retained || admitted.Attempt.Inflight() != 0 || p.Admission().Active() != 0 {
				t.Fatalf("stop=%s err=%v response retained=%t, inflight=%d", stop, err, retained, admitted.Attempt.Inflight())
			}
		})
	}
}

func TestFallbackCutsOverDiscoveryReplacementAndReserveTogether(t *testing.T) {
	ready := immediateDiscoverer{targets: []Target{{Address: "127.0.0.1:8100"}}}
	empty := new(blockingDiscoverer)
	empty.started, empty.release = make(chan struct{}), make(chan struct{})
	defer close(empty.release)
	var candidates int
	r := NewRegistry(RegistryOptions{NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) {
		candidates++
		if candidates == 1 {
			return ready, nil
		}
		first := true
		return authoritativeEmptyDiscoverer{funcDiscoverer(func() []Target {
			if first {
				first = false
				return nil
			}
			targets, _ := empty.Resolve(context.Background())
			return targets
		})}, nil
	}})
	defer r.CloseAll()
	primary := discoveryCfg("kubernetes", "")
	reserve := config.UpstreamConfig{Name: "reserve", Servers: []config.UpstreamServer{
		{Address: "127.0.0.1:8200", Weight: 1, Maintenance: true},
	}}
	stage := func(egress uint64) (*FallbackDispatch, *Pool, *Pool) {
		t.Helper()
		r.Begin()
		r.SetEgressGeneration(egress, nil)
		p, err := r.For(t.Context(), primary, "http")
		if err != nil {
			t.Fatal(err)
		}
		f, err := r.For(t.Context(), reserve, "http")
		if err != nil {
			t.Fatal(err)
		}
		pair, err := r.StageFallback(p, f)
		if err != nil {
			t.Fatal(err)
		}
		return pair, p, f
	}
	pair, p, f := stage(1)
	r.Commit()
	_, oldEpoch := p.beginDiscoveryGeneration("kubernetes", 1)
	reserve.Servers[0].Maintenance = false
	if next, _, _ := stage(2); next != pair {
		t.Fatal("replacement worker and reserve resume rebuilt the pair")
	}
	cutover := r.CommitForPublication()
	if cutover == nil {
		t.Fatal("paired update did not schedule a cutover")
	}
	r.Activate()
	if p.discoveryGenerationCurrent(oldEpoch) {
		t.Fatal("revoked worker was not fenced before promoting new egress")
	}
	expectFallbackDispatch(t, pair, p)
	key := PoolSnapshotKey{Name: reserve.Name, Scheme: "http"}
	snapshots := r.SnapshotPools([]PoolSnapshotKey{key})
	var published bool
	cutover(snapshots, func() { published = true })
	if !published || len(p.Backends()) != 0 || snapshots[key].Backends()[0].Maintenance() {
		t.Fatal("candidate snapshots did not install authoritative empty membership and reserve resume at cutover")
	}
	expectFallbackDispatch(t, pair, f)
	select {
	case <-empty.started:
	case <-time.After(time.Second):
		t.Fatal("candidate discovery worker did not start after cutover")
	}
}

func TestFallbackRegistryPreservesCompatiblePairAndFencesReplacement(t *testing.T) {
	reg := NewRegistry(RegistryOptions{})
	t.Cleanup(reg.CloseAll)
	primary := config.UpstreamConfig{Name: "primary", Discovery: &config.DiscoveryConfig{Type: "dns", Target: "127.0.0.1:8100"}}
	reserve := config.UpstreamConfig{Name: "reserve", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8200", Weight: 1}}}
	stage := func(fallback config.UpstreamConfig) (*FallbackDispatch, *Pool, *Pool) {
		t.Helper()
		reg.Begin()
		p, err := reg.For(t.Context(), primary, "http")
		if err != nil {
			t.Fatal(err)
		}
		f, err := reg.For(t.Context(), fallback, "http")
		if err != nil {
			t.Fatal(err)
		}
		dispatch, err := reg.StageFallback(p, f)
		if err != nil {
			t.Fatal(err)
		}
		return dispatch, p, f
	}
	d, p, f := stage(reserve)
	reg.Commit()
	p.UpdateTargets(nil)
	expectFallbackDispatch(t, d, f)
	activated := d.status().ActivatedAt
	p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})

	reused, _, _ := stage(reserve)
	reg.Commit()
	if reused != d || reused.status().ActivatedAt != activated || reused.status().State != "stabilizing" {
		t.Fatalf("unrelated commit reset the active guard: %+v", reused.status())
	}
	replacement := reserve
	replacement.Strategy = "least_conn"
	candidate, _, _ := stage(replacement)
	reg.Abort()
	if candidate.status() != nil || d.status().ActivatedAt != activated {
		t.Fatal("aborted publication affected the installed pair")
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
	admitted, err := admitFallback(d, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Admission().Release()
	defer f.Release(admitted.Attempt.Backend)
	newPair, _, _ := stage(replacement)
	cutover := reg.CommitForPublication()
	if cutover == nil || newPair == d {
		t.Fatal("same-name replacement did not stage a new pair and handoff")
	}
	for _, status := range reg.Snapshot() {
		if status.Name == primary.Name && status.Fallback != nil {
			t.Fatalf("registry exposed an unpublished replacement: %+v", status.Fallback)
		}
	}
	expectFallbackDispatch(t, d, f)
	cutover(nil, func() {})
	if _, err := admitFallback(d, req, nil); !errors.Is(err, ErrRetired) {
		t.Fatalf("superseded pair admitted new traffic: %v", err)
	}
	if admitted.Attempt.Inflight() != 1 {
		t.Fatal("publishing a different pair changed admitted work")
	}
	if got := newPair.status(); got == nil || got.State != "primary" {
		t.Fatalf("published replacement did not expose its own status: %+v", got)
	}
	expectFallbackDispatch(t, newPair, p)
}

func TestFallbackRegistryKeepsRemovedReserveUntilHandlerSwap(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	t.Cleanup(r.CloseAll)
	primary := discoveryCfg("dns", "127.0.0.1:8100")
	reserve := config.UpstreamConfig{Name: "reserve", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8200"}}}
	r.Begin()
	p, err := r.For(t.Context(), primary, "http")
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.For(t.Context(), reserve, "http")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := r.StageFallback(p, f)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	p.UpdateTargets(nil)

	r.Begin()
	if next, err := r.For(t.Context(), primary, "http"); err != nil || next != p {
		t.Fatalf("unpairing should preserve primary identity: %p, %v", next, err)
	}
	cutover := r.CommitForPublication()
	if cutover == nil {
		t.Fatal("removing the reserve did not schedule a handoff")
	}
	expectFallbackDispatch(t, pair, f)
	assertReserveOpen := func() {
		t.Helper()
		select {
		case <-f.Done():
			t.Fatal("reserve closed before handler swap")
		default:
		}
	}
	assertReserveOpen()
	cutover(nil, assertReserveOpen)
	select {
	case <-f.Done():
	default:
		t.Fatal("reserve still live after handler swap")
	}
	if _, err := pair.Reserve(t.Context(), nil); !errors.Is(err, ErrRetired) {
		t.Fatalf("superseded pair remained reachable after handoff: %v", err)
	}
}

func TestFallbackRejectsWithdrawnMembersFromOldGenerationAtFirstClaim(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	t.Cleanup(r.CloseAll)
	primary := discoveryCfg("dns", "127.0.0.1:8100")
	reserve := config.UpstreamConfig{Name: "reserve", Servers: []config.UpstreamServer{
		{Address: "127.0.0.1:8200"},
	}}
	stage := func() (*FallbackDispatch, *Pool) {
		t.Helper()
		r.Begin()
		p, err := r.For(t.Context(), primary, "http")
		if err != nil {
			t.Fatal(err)
		}
		f, err := r.For(t.Context(), reserve, "http")
		if err != nil {
			t.Fatal(err)
		}
		pair, err := r.StageFallback(p, f)
		if err != nil {
			t.Fatal(err)
		}
		return pair, p
	}
	pair, p := stage()
	r.Commit()
	p.UpdateTargets(nil)

	key := PoolSnapshotKey{Name: reserve.Name, Scheme: "http"}
	snapshot := r.SnapshotPools([]PoolSnapshotKey{key})
	req := httptest.NewRequestWithContext(WithSnapshot(t.Context(), snapshot), http.MethodGet, "http://jul.test/", nil)
	parked, err := pair.Reserve(req.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer parked.Release()
	owned, err := admitFallback(pair, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer owned.Pool.Admission().Release()
	defer owned.Pool.Release(owned.Attempt.Backend)

	publish := func(servers ...config.UpstreamServer) {
		t.Helper()
		reserve.Servers = servers
		if next, _ := stage(); next != pair {
			t.Fatal("reserve membership change replaced the pair")
		}
		cutover := r.CommitForPublication()
		if cutover == nil {
			t.Fatal("reserve membership change did not schedule a handoff")
		}
		expectFallbackDispatch(t, pair, owned.Pool)
		cutover(nil, func() {})
	}
	replacement := config.UpstreamServer{Address: "127.0.0.1:8201"}
	publish(replacement)
	if claim, err := parked.Claim(req); !errors.Is(err, ErrNoAvailableBackend) {
		if claim.Pool != nil {
			claim.Pool.Release(claim.Attempt.Backend)
		}
		t.Fatalf("reservation from old generation claimed %s, error %v", claim.Attempt.Address, err)
	}
	readded := config.UpstreamServer{Address: owned.Attempt.Address}
	publish(replacement, readded)
	if reservation, err := pair.Reserve(req.Context(), nil); !errors.Is(err, ErrNoAvailableBackend) {
		reservation.Release()
		t.Fatalf("old generation reserved capacity for a withdrawn or re-added member: %v", err)
	}
	if owned.Attempt.Inflight() != 1 {
		t.Fatal("cutover retired an already-owned backend attempt")
	}

	recent := req.WithContext(WithSnapshot(t.Context(), r.SnapshotPools([]PoolSnapshotKey{key})))
	surviving := owned.Pool.Backends()[1]
	publish(readded, config.UpstreamServer{Address: "127.0.0.1:8202"})
	claim, err := admitFallback(pair, recent, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.Pool.Admission().Release()
	defer claim.Pool.Release(claim.Attempt.Backend)
	if claim.Attempt.Backend != surviving || claim.Attempt.Backend == owned.Attempt.Backend {
		t.Fatalf("stale generation selected %s instead of surviving membership", claim.Attempt.Address)
	}
}

func TestFallbackExpiresPrimaryProbeWindowEvenWhenSlotIsHeld(t *testing.T) {
	for _, test := range []struct {
		name string
		hold bool
	}{{"available_slot", false}, {"exhausted_slots", true}} {
		t.Run(test.name, func(t *testing.T) {
			d, p, f := buildTestFallbackDispatch(t, &config.ResilienceConfig{
				MaxFails: 1, FailTimeout: config.Duration(time.Second), CircuitHalfOpenProbes: config.Int(1),
			})
			p.UpdateTargets([]Target{{Address: "127.0.0.1:8100"}})
			circuit := p.Backends()[0].circuit
			now := time.Now()
			circuit.now = func() time.Time { return now }
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://jul.test/", nil)
			first, err := admitFallback(d, req, nil)
			if err != nil || first.Pool != p {
				t.Fatalf("initial dispatch = %+v, %v", first, err)
			}
			p.MarkFailure(first.Attempt)
			p.Release(first.Attempt.Backend)
			p.Admission().Release()

			now = now.Add(time.Second)
			probe, err := admitFallback(d, req, nil)
			if err != nil || probe.Pool != p || !probe.Attempt.adm.probe {
				t.Fatalf("recovery probe = %+v, %v", probe, err)
			}
			defer p.Release(probe.Attempt.Backend)
			defer p.Admission().Release()
			if !test.hold {
				p.ReleaseProbe(probe.Attempt)
			}
			now = now.Add(time.Second)
			if got := d.status(); got.State != "fallback" || circuit.state() != StateCircuitHalfOpen {
				t.Fatalf("expired probe must report fallback without mutating the circuit: %+v", got)
			}
			expectFallbackDispatch(t, d, f)
			if got := circuit.status(); got.State != StateCircuitOpen || !got.OpenUntil.Equal(now.Add(time.Second)) {
				t.Fatalf("expired probe failed to advance cooldown: %+v", got)
			}
			if p.MarkSuccess(probe.Attempt) {
				t.Fatal("stale probe closed the new circuit generation")
			}
			now = now.Add(time.Second)
			expectFallbackDispatch(t, d, p)
		})
	}
}

func BenchmarkFallbackFirstDispatch(b *testing.B) {
	for _, members := range []int{1, 128} {
		for _, paired := range []bool{false, true} {
			b.Run(fmt.Sprintf("members=%d/paired=%t", members, paired), func(b *testing.B) {
				d, p, f := buildTestFallbackDispatch(b, nil)
				targets := make([]Target, members)
				for i := range targets {
					targets[i] = Target{Address: fmt.Sprintf("127.0.0.1:%d", 8100+i)}
				}
				p.UpdateTargets(targets)
				if !paired {
					d.retire()
				}
				req := httptest.NewRequest(http.MethodGet, "http://jul.test/", nil)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if paired {
							reservation, err := d.Reserve(req.Context(), nil)
							if err != nil {
								b.Error(err)
								return
							}
							claim, err := reservation.Claim(req)
							if err != nil {
								reservation.Release()
								b.Error(err)
								return
							}
							p.Release(claim.Attempt.Backend)
							reservation.Release()
						} else {
							if err := p.Admission().Acquire(req.Context(), nil); err != nil {
								b.Error(err)
								return
							}
							at, err := p.PickCtx(req.Context())
							if err != nil {
								p.Admission().Release()
								b.Error(err)
								return
							}
							p.Release(at.Backend)
							p.Admission().Release()
						}
					}
				})
				for _, pool := range []*Pool{p, f} {
					if pool.Admission().Active() != 0 || pool.Admission().Pending() != 0 {
						b.Fatal("admission did not return to idle")
					}
				}
			})
		}
	}
}
