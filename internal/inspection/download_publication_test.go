// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package inspection

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"jul/internal/downloadbudget"
)

func TestTryPublicationDoesNotWaitWhileBudgetLocked(t *testing.T) {
	limits := testLimits(Enforce, 1, 0, 100, 1)
	g := newTestGovernor(t, limits, Hooks{})
	version := g.Snapshot().LimitsVersion
	m, err := downloadbudget.NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 100}); err != nil {
		t.Fatal(err)
	}
	guard.Release()
	b := m.Current()

	candidate := limits
	candidate.Mode = Observe
	policy := downloadbudget.Policy{Rate: 1, Burst: 50}
	g.mu.Lock()
	var unlock sync.Once
	defer unlock.Do(g.mu.Unlock)
	result := make(chan error, 1)
	go func() {
		result <- m.ConfigureWithFinalizer(&policy, func() (func(), error) {
			return g.TryPublishLimitsWithFinalizer(version, candidate)
		})
	}()
	select {
	case err := <-result:
		if !errors.Is(err, ErrLimitsBusy) {
			t.Fatalf("contended publication = %v, want busy", err)
		}
	case <-time.After(time.Second):
		t.Fatal("publication waited for inspection mutex while holding budget lock")
	}
	if m.Current() != b || b.Snapshot().AvailableBytes != 100 {
		t.Fatal("busy publication changed the download budget")
	}
	unlock.Do(g.mu.Unlock)
	if g.Snapshot().Limits != limits {
		t.Fatal("busy publication changed inspection limits")
	}
	if err := m.ConfigureWithFinalizer(&policy, func() (func(), error) {
		return g.TryPublishLimitsWithFinalizer(version, candidate)
	}); err != nil {
		t.Fatal(err)
	}
	if b.Snapshot().AvailableBytes != 50 || g.Snapshot().Limits != candidate {
		t.Fatal("retry did not publish both policies")
	}
	if finalize, err := g.TryPublishLimitsWithFinalizer(version, candidate); !errors.Is(err, ErrLimitsVersionConflict) || finalize != nil {
		t.Fatalf("stale publication = %v", err)
	}
	if finalize, err := g.TryPublishLimitsWithFinalizer(version, Limits{}); !errors.Is(err, ErrInvalidLimits) || finalize != nil {
		t.Fatalf("invalid publication = %v", err)
	}
	g.mu.Lock()
	g.limitsVersion = math.MaxUint64
	g.mu.Unlock()
	policy.Burst = 25
	if err := m.ConfigureWithFinalizer(&policy, func() (func(), error) {
		return g.TryPublishLimitsWithFinalizer(math.MaxUint64, limits)
	}); !errors.Is(err, ErrLimitsVersionExhausted) {
		t.Fatalf("exhausted publication = %v", err)
	}
	if b.Snapshot().AvailableBytes != 50 || g.Snapshot().Limits != candidate {
		t.Fatal("exhausted publication changed live policies")
	}
}

func TestTryPublicationWithLiveWaitersAndCancellation(t *testing.T) {
	const waiters = 32
	limits := testLimits(Enforce, 2, 10*time.Second, 1000, 1)
	g := newTestGovernor(t, limits, Hooks{})
	m, err := downloadbudget.NewManager(0, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	policy := downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: 1024}
	if err := guard.Activate(policy); err != nil {
		t.Fatal(err)
	}
	guard.Release()
	budget := m.Current()

	heldLeases := make([]*Lease, 2)
	held := make([]*Evaluation, 2)
	for i := range held {
		heldLeases[i] = acquireTestLease(t, g)
		held[i], _, err = g.AcquireEvaluation(context.Background(), heldLeases[i])
		if err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leases := make([]*Lease, waiters)
	results := make(chan error, waiters)
	for i := range leases {
		leases[i] = acquireTestLease(t, g)
		waitCtx := ctx
		if i%2 == 0 {
			waitCtx = context.Background()
		}
		go func(ctx context.Context, lease *Lease) {
			evaluation, outcome, err := g.AcquireEvaluation(ctx, lease)
			if err != nil {
				if outcome == Cancelled {
					results <- nil
				} else {
					results <- err
				}
				return
			}
			results <- evaluation.Release()
		}(waitCtx, leases[i])
	}
	waitForWaiters(t, g, waiters)

	start := make(chan struct{})
	cancelled := make(chan struct{})
	go func() {
		<-start
		cancel()
		close(cancelled)
	}()
	budgetResults := make(chan error, 8)
	for range 8 {
		go func() {
			<-start
			grant, err := budget.Acquire(context.Background(), 1)
			if err == nil {
				err = grant.Settle(1)
			}
			budgetResults <- err
		}()
	}
	candidate := limits
	candidate.Mode = Observe
	policy.Burst = 512
	close(start)
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = m.ConfigureWithFinalizer(&policy, func() (func(), error) {
			return g.TryPublishLimitsWithFinalizer(1, candidate)
		})
		if !errors.Is(err, ErrLimitsBusy) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("publication remained busy under live contention")
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	<-cancelled
	for range waiters {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	for range 8 {
		if err := <-budgetResults; err != nil {
			t.Fatal(err)
		}
	}
	for _, evaluation := range held {
		if err := evaluation.Release(); err != nil {
			t.Fatal(err)
		}
	}
	for _, lease := range append(heldLeases, leases...) {
		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := g.Snapshot()
	if snapshot.Limits != candidate || snapshot.LimitsVersion != 2 ||
		snapshot.WaitingEvaluations != 0 || snapshot.ActiveEvaluations != 0 ||
		snapshot.ActiveLeases != 0 {
		t.Fatalf("unexpected inspection state after publication: %+v", snapshot)
	}
	if snapshot := budget.Snapshot(); snapshot.AvailableBytes > policy.Burst ||
		snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
		t.Fatalf("unexpected budget state after publication: %+v", snapshot)
	}
}

func TestPublicationFinalizesOutsideDownloadLocks(t *testing.T) {
	limits := testLimits(Enforce, 1, 0, 100, 1)
	g := newTestGovernor(t, limits, Hooks{})
	m, err := downloadbudget.NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 100}); err != nil {
		t.Fatal(err)
	}
	guard.Release()
	budget := m.Current()
	policy := downloadbudget.Policy{Rate: 1, Burst: 50}
	candidate := limits
	candidate.Mode = Observe
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	result := make(chan error, 1)
	go func() {
		result <- m.ConfigureWithFinalizer(&policy, func() (func(), error) {
			finalize, err := g.TryPublishLimitsWithFinalizer(1, candidate)
			if err != nil {
				return nil, err
			}
			return func() {
				close(entered)
				<-release
				finalize()
			}, nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("publication did not reach finalization")
	}
	available := make(chan int64, 1)
	go func() {
		current, lease, err := m.Select()
		if err != nil || lease != nil || current != budget {
			if lease != nil {
				lease.Done()
			}
			available <- 0
			return
		}
		available <- budget.Snapshot().AvailableBytes
	}()
	select {
	case got := <-available:
		if got != 50 {
			t.Fatalf("committed budget credit = %d, want 50", got)
		}
	case <-time.After(time.Second):
		t.Fatal("download locks remained held during finalization")
	}
	if _, err := g.TryPublishLimitsWithFinalizer(2, limits); !errors.Is(err, ErrLimitsBusy) {
		t.Fatalf("concurrent inspection publication = %v, want busy", err)
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("publication did not finish")
	}
	if snapshot := g.Snapshot(); snapshot.Limits != candidate || snapshot.LimitsVersion != 2 {
		t.Fatalf("inspection publication = %+v", snapshot)
	}
	finalize, err := g.TryPublishLimitsWithFinalizer(2, candidate)
	if err != nil || finalize != nil {
		t.Fatalf("no-op publication: finalizer present %t, error %v", finalize != nil, err)
	}
}

func TestGrantWaitersRetainsUnservedFIFO(t *testing.T) {
	g := newTestGovernor(t, testLimits(Enforce, 1, 0, 100, 1), Hooks{})
	firstLease := acquireTestLease(t, g)
	secondLease := acquireTestLease(t, g)
	first := &evaluationWaiter{ready: make(chan struct{}), lease: firstLease}
	second := &evaluationWaiter{ready: make(chan struct{}), lease: secondLease}
	closed := &evaluationWaiter{ready: make(chan struct{}), lease: &Lease{g: g, closed: true}}

	g.mu.Lock()
	g.waiters = []*evaluationWaiter{closed, first, second}
	g.grantWaitersLocked()
	if len(g.waiters) != 1 || g.waiters[0] != second || first.granted == nil || closed.outcome != LeaseClosed {
		g.mu.Unlock()
		t.Fatal("grant did not remove the closed and first waiters in order")
	}
	g.mu.Unlock()
	select {
	case <-second.ready:
		t.Fatal("second waiter woke before the slot was released")
	default:
	}
	if err := first.granted.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.ready:
	case <-time.After(time.Second):
		t.Fatal("second waiter did not receive the released slot")
	}
	if second.granted == nil {
		t.Fatal("second waiter was not granted")
	}
	if err := second.granted.Release(); err != nil {
		t.Fatal(err)
	}
	if err := firstLease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := secondLease.Close(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkTryPublicationQueuedWaiters(b *testing.B) {
	const queued = 16 * 1024
	limits := testLimits(Enforce, 1024, time.Second, 100, 1)
	candidate := limits
	candidate.Mode = Observe
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		g, err := New(limits, Hooks{})
		if err != nil {
			b.Fatal(err)
		}
		lease := &Lease{g: g}
		g.active = 1024
		g.waiters = make([]*evaluationWaiter, queued)
		for i := range g.waiters {
			g.waiters[i] = &evaluationWaiter{ready: make(chan struct{}), lease: lease}
		}
		b.StartTimer()
		finalize, err := g.TryPublishLimitsWithFinalizer(1, candidate)
		if err != nil {
			b.Fatal(err)
		}
		finalize()
	}
}
