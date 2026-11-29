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
		result <- m.ConfigureWith(&policy, func() error {
			return g.TryPublishLimitsIfVersion(version, candidate)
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
	if err := m.ConfigureWith(&policy, func() error {
		return g.TryPublishLimitsIfVersion(version, candidate)
	}); err != nil {
		t.Fatal(err)
	}
	if b.Snapshot().AvailableBytes != 50 || g.Snapshot().Limits != candidate {
		t.Fatal("retry did not publish both policies")
	}
	if err := g.TryPublishLimitsIfVersion(version, candidate); !errors.Is(err, ErrLimitsVersionConflict) {
		t.Fatalf("stale publication = %v", err)
	}
	if err := g.TryPublishLimitsIfVersion(version, Limits{}); !errors.Is(err, ErrInvalidLimits) {
		t.Fatalf("invalid publication = %v", err)
	}
	g.mu.Lock()
	g.limitsVersion = math.MaxUint64
	g.mu.Unlock()
	policy.Burst = 25
	if err := m.ConfigureWith(&policy, func() error {
		return g.TryPublishLimitsIfVersion(math.MaxUint64, limits)
	}); !errors.Is(err, ErrLimitsVersionExhausted) {
		t.Fatalf("exhausted publication = %v", err)
	}
	if b.Snapshot().AvailableBytes != 50 || g.Snapshot().Limits != candidate {
		t.Fatal("exhausted publication changed live policies")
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
		if err := g.TryPublishLimitsIfVersion(1, candidate); err != nil {
			b.Fatal(err)
		}
	}
}
