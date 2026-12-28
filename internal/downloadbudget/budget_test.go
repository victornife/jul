// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func makeBudget(t *testing.T, p Policy, waiters, outstanding int) (*Budget, *clock) {
	t.Helper()
	c := &clock{now: time.Unix(1, 0)}
	b, err := newBudget(p, waiters, outstanding, c.read)
	if err != nil {
		t.Fatal(err)
	}
	return b, c
}

func acquire(t *testing.T, b *Budget, n int64) *Grant {
	t.Helper()
	g, err := b.Acquire(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func settle(t *testing.T, g *Grant, n int64) {
	t.Helper()
	if err := g.Settle(n); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for state")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestVirtualClockEnvelopeAndReconfigure(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 10, Burst: 10}, 0, 2)
	g := acquire(t, b, 100)
	if g.Size() != 10 {
		t.Fatalf("initial grant = %d", g.Size())
	}
	settle(t, g, 10)
	c.advance(250 * time.Millisecond)
	g = acquire(t, b, 2)
	if g.Size() != 2 {
		t.Fatalf("fractional refill = %d", g.Size())
	}
	settle(t, g, 2)
	c.advance(50 * time.Millisecond)
	g = acquire(t, b, 1)
	settle(t, g, 1)
	if b.Snapshot().AvailableBytes != 0 {
		t.Fatal("expected exactly 13 bytes over 300ms")
	}
	// Lowering, raising and rolling back cannot mint credit.
	for _, p := range []Policy{{20, 2}, {100, 100}, {10, 10}, {100, 100}} {
		if err := b.Reconfigure(p); err != nil {
			t.Fatal(err)
		}
		if got := b.Snapshot().AvailableBytes; got != 0 {
			t.Fatalf("reconfigure minted %d bytes", got)
		}
	}
	c.advance(time.Second)
	if got := b.Snapshot().AvailableBytes; got != 100 {
		t.Fatalf("new rate refill = %d", got)
	}
	if err := b.Reconfigure(Policy{10, 3}); err != nil {
		t.Fatal(err)
	}
	if got := b.Snapshot().AvailableBytes; got != 3 {
		t.Fatalf("clamped burst = %d", got)
	}
	c.advance(-time.Second)
	if got := b.Snapshot().AvailableBytes; got != 3 {
		t.Fatalf("backwards clock = %d", got)
	}
	c.advance(time.Duration(math.MaxInt64))
	if got := b.Snapshot().AvailableBytes; got != 3 {
		t.Fatalf("long idle = %d", got)
	}
}

func TestFramedGrantAccumulatesCreditBeforeIssuing(t *testing.T) {
	const burst = 16
	const body = 2*burst + 1
	policy := Policy{Rate: 1, Burst: burst}
	b, c := makeBudget(t, policy, 1, 1)
	t.Cleanup(b.Close)
	type result struct {
		grant *Grant
		err   error
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan result, 1)
	go func() {
		grant, err := b.AcquireFramed(ctx, body)
		done <- result{grant, err}
	}()

	for _, held := range []int64{burst, 2 * burst} {
		waitFor(t, func() bool {
			snapshot := b.Snapshot()
			return snapshot.ReservedBytes == held && snapshot.Outstanding == 0
		})
		if held == burst {
			c.advance(burst * time.Second)
		} else {
			c.advance(time.Second)
		}
		if err := b.Reconfigure(policy); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case got := <-done:
		if got.err != nil || got.grant.Size() != body {
			t.Fatalf("framed acquisition = %v, %v", got.grant, got.err)
		}
		settle(t, got.grant, body)
	case <-time.After(time.Second):
		t.Fatal("fully funded framed grant did not complete")
	}
	if got := b.Snapshot(); got.ChargedBytes != body || got.AvailableBytes != 0 ||
		got.ReservedBytes != 0 || got.Outstanding != 0 {
		t.Fatalf("unexpected accounting after settlement: %+v", got)
	}
}

func TestFramedWaitCancellationRefundsCreditAndAdmission(t *testing.T) {
	const burst = 16
	b, _ := makeBudget(t, Policy{Rate: 1, Burst: burst}, 1, 1)
	t.Cleanup(b.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := b.AcquireFramed(ctx, 3*burst)
		done <- err
	}()

	waitFor(t, func() bool {
		got := b.Snapshot()
		return got.ReservedBytes == burst && got.Outstanding == 0
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled acquisition = %v", err)
	}
	if got := b.Snapshot(); got.ChargedBytes != 0 || got.ReservedBytes != 0 ||
		got.AvailableBytes != burst || got.Waiters != 0 {
		t.Fatalf("cancelled waiter did not return its credit: %+v", got)
	}
	g := acquire(t, b, burst)
	settle(t, g, burst)
}

func TestPriorityOwnersPreserveLargeGrantProgress(t *testing.T) {
	policy := Policy{Rate: 1_000_000, Burst: MaxChunk + 16}
	b, c := makeBudget(t, policy, 32, 32)
	b.mu.Lock()
	b.setPriorityModeLocked(true)
	b.mu.Unlock()

	settle(t, acquire(t, b, MaxChunk), MaxChunk)
	settle(t, acquire(t, b, 16), 16)

	type result struct {
		grant *Grant
		err   error
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := make(chan result, 1)
	go func() {
		grant, err := b.acquireScheduled(ctx, MaxChunk, MaxChunk, true, true, "owner", policy.Rate)
		large <- result{grant: grant, err: err}
	}()
	small := make(chan result, 16)
	for range 16 {
		go func() {
			grant, err := b.acquireScheduled(ctx, 1, 0, true, true, "owner", policy.Rate)
			small <- result{grant: grant, err: err}
		}()
	}

	waitFor(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.priorityLarge.Len() == 1 && b.priorityTiny.Len() == 16
	})
	c.advance(100 * time.Millisecond)
	if err := b.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}

	for range shortStreakMax {
		got := <-small
		if got.err != nil || got.grant == nil || got.grant.Size() != 1 {
			t.Fatalf("small priority grant: %+v", got)
		}
		settle(t, got.grant, 1)
	}
	got := <-large
	if got.err != nil || got.grant == nil || got.grant.Size() != MaxChunk {
		t.Fatalf("large priority grant starved: %+v", got)
	}
	settle(t, got.grant, MaxChunk)
}

func TestPriorityReservationsApplyAcrossGrantSizes(t *testing.T) {
	policy := Policy{Rate: 100_000_000, Burst: MaxChunk}
	b, _ := makeBudget(t, policy, 8, 8)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPriorityModeLocked(true)
	short := &waiter{priority: true, class: shortClass, priorityKey: "media", priorityRate: 60_000_000}
	large := &waiter{priority: true, class: largeClass, priorityKey: "exports", priorityRate: 40_000_000}
	short.elem = b.priorityShort.PushBack(short)
	large.elem = b.priorityLarge.PushBack(large)

	// Demand remains ready in both sources; the two sources use different
	// byte quanta on every scheduling decision.
	shortBytes, totalBytes := int64(0), int64(0)
	for range 512 {
		w := b.selected().Value.(*waiter)
		size := int64(MaxChunk)
		if w == short {
			size = 1 << 10
			shortBytes += size
		}
		totalBytes += size
		b.reservePriority(w, size)
		b.settlePriority(b.issueGrant(w, size, ""), size)
		b.served(w)
	}
	if want := totalBytes * 60 / 100; shortBytes < want-MaxChunk || shortBytes > want+MaxChunk {
		t.Fatalf("media got %d/%d bytes, want 60%% within one large grant (%d bytes)", shortBytes, totalBytes, MaxChunk)
	}
}

func TestRefundedPriorityProbeYieldsToAnotherReadySource(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 100_000, Burst: MaxChunk}, 8, 8)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPriorityModeLocked(true)
	probe := &waiter{priority: true, class: tinyClass, priorityKey: "probe", priorityRate: 40_000}
	owner := &waiter{priority: true, class: largeClass, priorityKey: "owner", priorityRate: 60_000}
	probe.elem = b.priorityTiny.PushBack(probe)
	owner.elem = b.priorityLarge.PushBack(owner)
	for range 100 {
		if got := b.selected(); got == owner.elem {
			return
		} else if got != probe.elem {
			t.Fatal("neither ready source was selected")
		}
		b.detachWaiter(probe)
		b.reservePriority(probe, 1)
		b.served(probe)
		b.settlePriority(b.issueGrant(probe, 1, ""), 0)
		probe.elem = b.priorityTiny.PushBack(probe)
	}
	t.Fatal("refunded probes starved a continuously ready owner")
}

func TestAtomicBorrowerKeepsPaidProgressAcrossOwnerFlaps(t *testing.T) {
	for _, cancelPaused := range []bool{false, true} {
		name := "settle"
		if cancelPaused {
			name = "cancel_while_paused"
		}
		t.Run(name, func(t *testing.T) {
			const batch = 1_000
			b, c := makeBudget(t, Policy{Rate: 100_000, Burst: MaxChunk}, 8, 8)
			b.mu.Lock()
			a := newParentArbiter(b)
			a.lendUnused = true
			a.reservations["media"], a.reservations["exports"] = 50_000, 50_000
			a.queueForLocked("media").waiting = 1
			flapping := a.queueForLocked("exports")
			b.credit = 0
			b.setPriorityModeLocked(true)
			a.refreshBestEffortLocked()
			b.mu.Unlock()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			type result struct {
				g   *Grant
				err error
			}
			borrower := make(chan result, 1)
			go func() {
				g, err := b.acquireFrom(ctx, 3*batch, 3*batch, false, globalParentSource, false, "", 0, false)
				borrower <- result{g, err}
			}()
			waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
			refill := func() {
				c.advance(10 * time.Millisecond)
				b.mu.Lock()
				b.wakeSelected()
				b.mu.Unlock()
			}
			setOwnerReady := func(ready bool) {
				b.mu.Lock()
				flapping.waiting = 0
				if ready {
					flapping.waiting = 1
				}
				a.refreshBestEffortLocked()
				creditPaused := b.bestEffortPaused()
				borrowerSelected := b.selected() != nil
				b.mu.Unlock()
				if creditPaused != ready || borrowerSelected == ready {
					t.Fatalf("borrower eligibility after owner ready=%t: paused=%t selected=%t", ready, creditPaused, borrowerSelected)
				}
			}
			for part := int64(1); part <= 2; part++ {
				refill()
				waitFor(t, func() bool { return b.Snapshot().ReservedBytes == part*batch })
				setOwnerReady(true)
				refill()
				// The fixture controls Exports readiness directly. Charge
				// its scheduled service without starting an I/O handoff.
				g, err := b.acquireScheduled(ctx, batch, batch, false, true, "exports", 50_000)
				if err != nil {
					t.Fatalf("returning owner could not get the next batch: %v", err)
				}
				settle(t, g, batch)
				if got := b.Snapshot(); got.ReservedBytes != part*batch || got.AvailableBytes != 0 {
					t.Fatalf("pausing changed previously paid progress: %+v", got)
				}
				if cancelPaused {
					cancel()
					if got := <-borrower; got.g != nil || !errors.Is(got.err, context.Canceled) {
						t.Fatalf("canceled borrower received a grant: %+v", got)
					}
					if got := b.Snapshot(); got.ReservedBytes != 0 || got.ChargedBytes != batch || got.AvailableBytes != batch {
						t.Fatalf("cancellation did not refund exactly the paid portion: %+v", got)
					}
					return
				}
				setOwnerReady(false)
			}
			refill()
			got := <-borrower
			if got.err != nil || got.g == nil || got.g.Size() != 3*batch {
				t.Fatalf("borrower did not finish its atomic grant across idle windows: %+v", got)
			}
			settle(t, got.g, 2*batch)
			if got := b.Snapshot(); got.ReservedBytes != 0 || got.ChargedBytes != 4*batch || got.AvailableBytes != batch {
				t.Fatalf("partial settlement changed the byte total: %+v", got)
			}
		})
	}
}

func TestPriorityReservationsRefundUnwrittenService(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 100, Burst: 100}, 8, 8)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.setPriorityModeLocked(true)
	w := &waiter{priority: true, priorityKey: "media", priorityRate: 100}
	b.reservePriority(w, 100)
	g := b.issueGrant(w, 100, "")
	if g.service.provisional != 1 {
		t.Fatalf("in-flight authorization was not counted: %+v", g.service)
	}
	b.settlePriority(g, 25)
	if g.service.finish != 0.25 || g.service.provisional != 0 {
		t.Fatalf("partial settlement retained unconsumed service: %+v", g.service)
	}
	b.reservePriority(w, 75)
	w.reserved = 75
	w.elem = b.priorityTiny.PushBack(w)
	b.reserved = 75
	b.remove(w)
	if g.service.finish != 0.25 || g.service.provisional != 0 {
		t.Fatalf("canceled waiter retained unconsumed service: %+v", g.service)
	}
}

func TestChargedBytesCountOnlySettledConsumption(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 10, Burst: 10}, 0, 1)
	grant := acquire(t, b, 10)
	if err := grant.Settle(11); !errors.Is(err, ErrInvalid) || b.Snapshot().ChargedBytes != 0 {
		t.Fatalf("invalid settlement changed the charge: %v, %+v", err, b.Snapshot())
	}
	settle(t, grant, 3)
	if err := grant.Settle(3); !errors.Is(err, ErrSettled) {
		t.Fatalf("duplicate settlement = %v", err)
	}
	settle(t, acquire(t, b, 5), 0)
	grant = acquire(t, b, 2)
	b.Close()
	settle(t, grant, 2)
	if got := b.Snapshot().ChargedBytes; got != 5 {
		t.Fatalf("charged bytes = %d, want 5", got)
	}
}

func TestMinimumBurstProtection(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 10, Burst: 100}, 0, 1)
	for _, invalid := range []int64{0, MaxChunk + 1, 101} {
		if _, err := b.ProtectMinimumBurst(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("require %d: %v", invalid, err)
		}
	}
	high, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	low, err := b.ProtectMinimumBurst(40)
	if err != nil {
		t.Fatal(err)
	}
	high2, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Reconfigure(Policy{Rate: 20, Burst: 79}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsafe reduction: %v", err)
	}
	if got := b.Snapshot().AvailableBytes; got != 100 {
		t.Fatalf("rejected reduction changed credit: %d", got)
	}
	high.Release()
	high.Release()
	if err := b.Reconfigure(Policy{Rate: 20, Burst: 79}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second high lease not protected: %v", err)
	}
	high2.Release()
	if err := b.Reconfigure(Policy{Rate: 20, Burst: 40}); err != nil {
		t.Fatal(err)
	}
	if err := b.Reconfigure(Policy{Rate: 20, Burst: 39}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("low lease not protected: %v", err)
	}
	low.Release()
	if err := b.Reconfigure(Policy{Rate: 20, Burst: 39}); err != nil {
		t.Fatalf("reduction after release: %v", err)
	}
	last, err := b.ProtectMinimumBurst(39)
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	last.Release()
	last.Release()
	if _, err := b.ProtectMinimumBurst(39); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed budget: %v", err)
	}
}

func TestMinimumBurstProtectionConcurrentReconfigure(t *testing.T) {
	for range 100 {
		b, _ := makeBudget(t, Policy{Rate: 10, Burst: 100}, 0, 1)
		start := make(chan struct{})
		type protection struct {
			lease *BurstLease
			err   error
		}
		protected, changed := make(chan protection, 1), make(chan error, 1)
		go func() {
			<-start
			lease, err := b.ProtectMinimumBurst(80)
			protected <- protection{lease, err}
		}()
		go func() { <-start; changed <- b.Reconfigure(Policy{Rate: 10, Burst: 50}) }()
		close(start)
		result, changeErr := <-protected, <-changed
		if result.err == nil && !errors.Is(changeErr, ErrInvalid) ||
			result.err != nil && (!errors.Is(result.err, ErrInvalid) || changeErr != nil) {
			t.Fatalf("protection = %v, reconfiguration = %v", result.err, changeErr)
		}
		if result.lease != nil {
			result.lease.Release()
			if err := b.Reconfigure(Policy{Rate: 10, Burst: 50}); err != nil {
				t.Fatalf("reduction after release: %v", err)
			}
		}
	}
}

func TestRefillBatchesLargeRequestsAndRechecksOnReconfigure(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 100000, Burst: 2000}, 1, 1)
	settle(t, acquire(t, b, 2000), 2000)
	c.advance(9900 * time.Microsecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := start(b, ctx, 2000)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	select {
	case r := <-waiting:
		if r.grant != nil {
			settle(t, r.grant, 0)
		}
		t.Fatal("large request received a sub-batch grant")
	default:
	}
	c.advance(100 * time.Microsecond)
	if err := b.Reconfigure(Policy{Rate: 100000, Burst: 2000}); err != nil {
		t.Fatal(err)
	}
	r := <-waiting
	if r.err != nil || r.grant.Size() != 1000 {
		t.Fatalf("batch grant: %+v", r)
	}
	settle(t, r.grant, 1000)

	// A smaller burst after a reload lowers the waiting threshold rather than
	// leaving a request waiting for credit the bucket can never hold.
	waiting = start(b, ctx, 2000)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	c.advance(500 * time.Microsecond)
	if err := b.Reconfigure(Policy{Rate: 100000, Burst: 50}); err != nil {
		t.Fatal(err)
	}
	r = <-waiting
	if r.err != nil || r.grant.Size() != 50 {
		t.Fatalf("clamped batch grant: %+v", r)
	}
	settle(t, r.grant, 50)
	c.advance(10 * time.Microsecond)
	g := acquire(t, b, 1)
	settle(t, g, 1)
}

func TestLowRateLargeGrantDoesNotBlockSmallRequestsForWholeMinimumBatch(t *testing.T) {
	p := Policy{Rate: 1, Burst: 128}
	b, c := makeBudget(t, p, 2, 1)
	defer b.Close()
	settle(t, acquire(t, b, 128), 128)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := start(b, ctx, 128)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	for range shortStreakMax {
		small := start(b, ctx, 1)
		waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
		c.advance(time.Second)
		if err := b.Reconfigure(p); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-small:
			if result.err != nil || result.grant == nil || result.grant.Size() != 1 {
				t.Fatalf("small grant: %+v", result)
			}
			settle(t, result.grant, 1)
		case <-time.After(time.Second):
			t.Fatal("small grant did not progress")
		}
	}
	small := start(b, ctx, 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
	c.advance(time.Second)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-large:
		if result.err != nil || result.grant == nil || result.grant.Size() != 1 {
			t.Fatalf("large grant: %+v", result)
		}
		settle(t, result.grant, 1)
	case <-time.After(time.Second):
		t.Fatal("large grant blocked small work waiting for a 64-byte batch at one byte/second")
	}
	c.advance(time.Second)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-small:
		if result.err != nil || result.grant == nil || result.grant.Size() != 1 {
			t.Fatalf("small grant after large: %+v", result)
		}
		settle(t, result.grant, 1)
	case <-time.After(time.Second):
		t.Fatal("small grant did not resume after large work")
	}
}

func TestLowRateBatchRefillsWithinOneTenthSecond(t *testing.T) {
	for _, rate := range []int64{10, 19, 100, 639, 640} {
		t.Run(fmt.Sprint(rate), func(t *testing.T) {
			p := Policy{Rate: rate, Burst: 128}
			b, c := makeBudget(t, p, 1, 1)
			defer b.Close()
			settle(t, acquire(t, b, 128), 128)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting := start(b, ctx, 128)
			waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
			c.advance(100 * time.Millisecond)
			if err := b.Reconfigure(p); err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-waiting:
				if result.err != nil || result.grant == nil || result.grant.Size() == 0 {
					t.Fatalf("batch grant: %+v", result)
				}
				settle(t, result.grant, result.grant.Size())
			case <-time.After(time.Second):
				t.Fatal("batch did not progress within a tenth second of credit")
			}
		})
	}
}

func TestMinimumGrantAccumulatesWithoutBlockingSmallWaiters(t *testing.T) {
	p := Policy{Rate: 1, Burst: 8192}
	b, c := makeBudget(t, p, 2, 1)
	defer b.Close()
	settle(t, acquire(t, b, 8192), 8192)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := make(chan result, 1)
	go func() {
		grant, err := b.AcquireAtLeast(ctx, 8192, 64)
		large <- result{grant, err}
	}()
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	for range shortStreakMax {
		small := start(b, ctx, 1)
		waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
		c.advance(time.Second)
		if err := b.Reconfigure(p); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-small:
			if result.err != nil || result.grant == nil {
				t.Fatalf("small grant: %+v", result)
			}
			settle(t, result.grant, 1)
		case <-time.After(time.Second):
			t.Fatal("small grant did not progress")
		}
	}
	small := start(b, ctx, 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
	c.advance(time.Second)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return b.Snapshot().ReservedBytes == 1 })
	c.advance(time.Second)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-small:
		if result.err != nil || result.grant == nil {
			t.Fatalf("small grant after partial reservation: %+v", result)
		}
		settle(t, result.grant, 1)
	case <-time.After(time.Second):
		t.Fatal("small grant blocked behind minimum-grant accumulation")
	}
	cancel()
	if result := <-large; !errors.Is(result.err, context.Canceled) || result.grant != nil {
		t.Fatalf("cancelled minimum grant: %+v", result)
	}
	if snapshot := b.Snapshot(); snapshot.Waiters != 0 || snapshot.ReservedBytes != 0 || snapshot.AvailableBytes != 1 {
		t.Fatalf("cancelled partial reservation not refunded: %+v", snapshot)
	}
}

func TestMinimumGrantPartialReservationRefundOnCloseOrShrink(t *testing.T) {
	for _, shrink := range []bool{false, true} {
		t.Run(map[bool]string{false: "close", true: "shrink"}[shrink], func(t *testing.T) {
			p := Policy{Rate: 100, Burst: 128}
			b, c := makeBudget(t, p, 1, 1)
			defer b.Close()
			settle(t, acquire(t, b, 128), 128)
			waiting := make(chan result, 1)
			go func() {
				grant, err := b.AcquireAtLeast(context.Background(), 128, 64)
				waiting <- result{grant, err}
			}()
			waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
			c.advance(200 * time.Millisecond)
			if err := b.Reconfigure(p); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return b.Snapshot().ReservedBytes == 20 })
			wantErr, wantCredit := ErrClosed, int64(20)
			if shrink {
				wantErr, wantCredit = ErrInvalid, 10
				if err := b.Reconfigure(Policy{Rate: 100, Burst: 10}); err != nil {
					t.Fatal(err)
				}
			} else {
				b.Close()
			}
			r := <-waiting
			if !errors.Is(r.err, wantErr) || r.grant != nil {
				t.Fatalf("interrupted grant: %+v", r)
			}
			if snapshot := b.Snapshot(); snapshot.Waiters != 0 || snapshot.ReservedBytes != 0 || snapshot.AvailableBytes != wantCredit {
				t.Fatalf("partial refund: %+v, want credit %d", snapshot, wantCredit)
			}
		})
	}
}

func TestMinimumGrantRotatesWithinItsWaiterClass(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policy      Policy
		minimum     int64
		other       int64
		refill      time.Duration
		reservation int64
	}{
		{"tiny", Policy{Rate: 1, Burst: 64}, 64, 1, time.Second, 1},
		{"short", Policy{Rate: 1000, Burst: 1024}, 512, 65, 64 * time.Millisecond, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, c := makeBudget(t, tc.policy, 2, 1)
			defer b.Close()
			settle(t, acquire(t, b, tc.policy.Burst), tc.policy.Burst)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			waiting := make(chan result, 1)
			go func() {
				grant, err := b.AcquireAtLeast(ctx, tc.minimum, tc.minimum)
				waiting <- result{grant, err}
			}()
			waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
			other := start(b, ctx, tc.other)
			waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
			c.advance(tc.refill)
			if err := b.Reconfigure(tc.policy); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return b.Snapshot().ReservedBytes == tc.reservation })
			c.advance(tc.refill)
			if err := b.Reconfigure(tc.policy); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-other:
				if r.err != nil || r.grant == nil {
					t.Fatalf("same-class grant: %+v", r)
				}
				settle(t, r.grant, r.grant.Size())
			case <-time.After(time.Second):
				t.Fatal("minimum reservation did not rotate within its class")
			}
			cancel()
			if r := <-waiting; !errors.Is(r.err, context.Canceled) {
				t.Fatalf("cancelled minimum grant: %+v", r)
			}
		})
	}
}

func TestMinimumGrantRespectsBurstReducedDuringAccumulation(t *testing.T) {
	p := Policy{Rate: 100, Burst: 128}
	b, c := makeBudget(t, p, 1, 1)
	defer b.Close()
	settle(t, acquire(t, b, 128), 128)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := make(chan result, 1)
	go func() {
		grant, err := b.AcquireAtLeast(ctx, 128, 64)
		waiting <- result{grant, err}
	}()
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	c.advance(200 * time.Millisecond)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return b.Snapshot().ReservedBytes == 20 })
	// Reduce the burst while the grant is still accumulating. Advancing
	// first could let the waiter finish under the old burst.
	reduced := Policy{Rate: 100, Burst: 64}
	if err := b.Reconfigure(reduced); err != nil {
		t.Fatal(err)
	}
	c.advance(2 * time.Second)
	if err := b.Reconfigure(reduced); err != nil {
		t.Fatal(err)
	}
	r := <-waiting
	if r.err != nil || r.grant == nil {
		t.Fatalf("grant after burst reduction: %+v", r)
	}
	if got := r.grant.Size(); got != 64 {
		t.Fatalf("grant size after burst reduction = %d, want 64", got)
	}
	settle(t, r.grant, 64)
}

func TestMinimumReservationsShareCredit(t *testing.T) {
	p := Policy{Rate: 1000, Burst: 100}
	b, c := makeBudget(t, p, 3, 1)
	defer b.Close()
	settle(t, acquire(t, b, 100), 100)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make([]<-chan result, 3)
	for i := range results {
		resultCh := make(chan result, 1)
		results[i] = resultCh
		go func() {
			grant, err := b.AcquireAtLeast(ctx, 100, 100)
			resultCh <- result{grant, err}
		}()
		waitFor(t, func() bool { return b.Snapshot().Waiters == i+1 })
	}
	for i := range results {
		c.advance(64 * time.Millisecond)
		if err := b.Reconfigure(p); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return b.Snapshot().ReservedBytes == int64(i+1)*64 })
	}
	for _, resultCh := range results {
		c.advance(36 * time.Millisecond)
		if err := b.Reconfigure(p); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-resultCh:
			if r.err != nil || r.grant == nil || r.grant.Size() != 100 {
				t.Fatalf("minimum grant: %+v", r)
			}
			settle(t, r.grant, 100)
		case <-time.After(time.Second):
			t.Fatal("minimum grants failed to progress in FIFO batch order")
		}
	}
	if snapshot := b.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 || snapshot.AvailableBytes != 0 {
		t.Fatalf("credit conservation after grants: %+v", snapshot)
	}
}

func TestMinimumReservationProgressesOnTimers(t *testing.T) {
	b, err := New(Policy{Rate: 100000, Burst: 8192}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	settle(t, acquire(t, b, 8192), 8192)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	g, err := b.AcquireAtLeast(ctx, 8192, 4096)
	if err != nil || g == nil || g.Size() < 4096 {
		t.Fatalf("timer-driven minimum grant: %v, %v", g, err)
	}
	settle(t, g, g.Size())
}

func TestMinimumReservationCancellationReconfigureCloseRace(t *testing.T) {
	p := Policy{Rate: 1000, Burst: 100}
	b, c := makeBudget(t, p, 16, 1)
	settle(t, acquire(t, b, 100), 100)
	const count = 8
	cancels := make([]context.CancelFunc, count)
	results := make([]<-chan result, count)
	for i := range count {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		ch := make(chan result, 1)
		results[i] = ch
		go func() {
			grant, err := b.AcquireAtLeast(ctx, 100, 100)
			ch <- result{grant, err}
		}()
	}
	waitFor(t, func() bool { return b.Snapshot().Waiters == count })
	c.advance(64 * time.Millisecond)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return b.Snapshot().ReservedBytes == 64 })

	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		for _, cancel := range cancels {
			cancel()
		}
	}()
	go func() {
		defer workers.Done()
		for i := range 100 {
			err := b.Reconfigure(Policy{Rate: 1000, Burst: int64(i%100 + 1)})
			if err != nil && !errors.Is(err, ErrClosed) {
				t.Errorf("reconfigure: %v", err)
			}
		}
	}()
	go func() {
		defer workers.Done()
		b.Close()
	}()
	workers.Wait()
	for _, ch := range results {
		r := <-ch
		if r.grant != nil {
			settle(t, r.grant, 0)
			t.Fatalf("unexpected grant: %+v", r)
		}
		if !errors.Is(r.err, context.Canceled) && !errors.Is(r.err, ErrClosed) && !errors.Is(r.err, ErrInvalid) {
			t.Fatalf("unexpected result: %v", r.err)
		}
	}
	if snapshot := b.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
		t.Fatalf("minimum reservations not drained: %+v", snapshot)
	}
}

func TestShortRequestsProgressWithoutStarvingLargeRequests(t *testing.T) {
	p := Policy{Rate: 1000000, Burst: MaxChunk + 4000}
	b, c := makeBudget(t, p, 16, 1)
	held := acquire(t, b, MaxChunk)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := start(b, ctx, MaxChunk)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	short := make([]<-chan result, shortStreakMax+1)
	for i := range short {
		short[i] = start(b, ctx, 1)
		waitFor(t, func() bool { return b.Snapshot().Waiters == i+2 })
	}
	settle(t, held, MaxChunk)
	for i := range shortStreakMax {
		r := <-short[i]
		if r.err != nil || r.grant.Size() != 1 {
			t.Fatalf("short grant %d: %+v", i, r)
		}
		settle(t, r.grant, 1)
	}
	select {
	case r := <-short[shortStreakMax]:
		if r.grant != nil {
			settle(t, r.grant, 0)
		}
		t.Fatal("short grants starved the waiting large grant")
	default:
	}
	c.advance(7 * time.Millisecond)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	r := <-large
	if r.err != nil || r.grant.Size() < 10000 {
		t.Fatalf("large grant: %+v", r)
	}
	settle(t, r.grant, 0)
	r = <-short[shortStreakMax]
	if r.err != nil || r.grant.Size() != 1 {
		t.Fatalf("remaining short grant: %+v", r)
	}
	settle(t, r.grant, 1)
}

func TestNoQueueUsesAvailablePartialCredit(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 100000, Burst: 2000}, 0, 1)
	settle(t, acquire(t, b, 2000), 2000)
	c.advance(9900 * time.Microsecond)
	g := acquire(t, b, 2000)
	if g.Size() != 990 {
		t.Fatalf("partial grant = %d, want 990", g.Size())
	}
	settle(t, g, g.Size())
}

func TestNewShortWaiterCanUseAvailableCredit(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 1000, Burst: 8192}, 2, 1)
	settle(t, acquire(t, b, 8192), 8192)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := start(b, ctx, 8192)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	c.advance(10 * time.Millisecond)
	short := start(b, ctx, 1)
	select {
	case r := <-short:
		if r.err != nil || r.grant.Size() != 1 {
			t.Fatalf("short grant: %+v", r)
		}
		settle(t, r.grant, 1)
	case <-time.After(time.Second):
		t.Fatal("selected short waiter failed to use available credit")
	}
	cancel()
	if r := <-large; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("large cancellation: %+v", r)
	}
}

func TestMinimumGrantAndBurstShrink(t *testing.T) {
	p := Policy{Rate: 1000, Burst: 1024}
	b, c := makeBudget(t, p, 2, 1)
	settle(t, acquire(t, b, 1024), 1024)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startMinimum := func() <-chan result {
		ch := make(chan result, 1)
		go func() {
			g, err := b.AcquireAtLeast(ctx, 800, 512)
			ch <- result{g, err}
		}()
		return ch
	}
	waiting := startMinimum()
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	c.advance(10 * time.Millisecond)
	short := start(b, ctx, 1)
	r := <-short
	if r.err != nil || r.grant.Size() != 1 {
		t.Fatalf("tiny grant: %+v", r)
	}
	settle(t, r.grant, 1)
	c.advance(502 * time.Millisecond)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-waiting:
		if r.grant != nil {
			settle(t, r.grant, 0)
		}
		t.Fatal("minimum grant returned too early")
	default:
	}
	c.advance(time.Millisecond)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	r = <-waiting
	if r.err != nil || r.grant.Size() != 512 {
		t.Fatalf("minimum grant: %+v", r)
	}
	settle(t, r.grant, 512)
	waiting = startMinimum()
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	if err := b.Reconfigure(Policy{Rate: 1000, Burst: 50}); err != nil {
		t.Fatal(err)
	}
	if r := <-waiting; !errors.Is(r.err, ErrInvalid) {
		t.Fatalf("shrunk burst: %+v", r)
	}
	for _, minimum := range []int64{0, -1, 801, MaxChunk + 1} {
		if _, err := b.AcquireAtLeast(ctx, 800, minimum); !errors.Is(err, ErrInvalid) {
			t.Fatalf("minimum %d: %v", minimum, err)
		}
	}
	noQueue, now := makeBudget(t, p, 0, 1)
	settle(t, acquire(t, noQueue, 1024), 1024)
	now.advance(511 * time.Millisecond)
	if _, err := noQueue.AcquireAtLeast(ctx, 800, 512); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("no-queue minimum: %v", err)
	}
}

func TestTinyRequestsCannotStarveShortRequests(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 1000, Burst: 1024}, 16, 1)
	held := acquire(t, b, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	short := start(b, ctx, 512)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	tiny := make([]<-chan result, shortStreakMax+1)
	for i := range tiny {
		tiny[i] = start(b, ctx, 1)
		waitFor(t, func() bool { return b.Snapshot().Waiters == i+2 })
	}
	settle(t, held, 1)
	for i := range shortStreakMax {
		r := <-tiny[i]
		if r.err != nil || r.grant.Size() != 1 {
			t.Fatalf("tiny grant %d: %+v", i, r)
		}
		settle(t, r.grant, 1)
	}
	r := <-short
	if r.err != nil {
		t.Fatalf("short grant: %+v", r)
	}
	select {
	case r := <-tiny[shortStreakMax]:
		if r.grant != nil {
			settle(t, r.grant, 0)
		}
		t.Fatal("tiny grant overtook the selected short grant")
	default:
	}
	settle(t, r.grant, r.grant.Size())
	r = <-tiny[shortStreakMax]
	if r.err != nil {
		t.Fatalf("remaining tiny grant: %+v", r)
	}
	settle(t, r.grant, r.grant.Size())
}

func TestRefundsAndOutstandingAcrossPolicyChanges(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 1, Burst: 8}, 0, 2)
	g := acquire(t, b, 8)
	if got := b.Snapshot(); got.Outstanding != 1 || got.ReservedBytes != 8 || got.AvailableBytes != 0 {
		t.Fatalf("reservation = %+v", got)
	}
	if err := g.Settle(9); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid settle = %v", err)
	}
	c.advance(2 * time.Second)
	if err := b.Reconfigure(Policy{Rate: 1, Burst: 3}); err != nil {
		t.Fatal(err)
	}
	settle(t, g, 2)
	if got := b.Snapshot(); got.AvailableBytes != 3 || got.Outstanding != 0 || got.ReservedBytes != 0 {
		t.Fatalf("clamped refund = %+v", got)
	}
	if err := g.Settle(0); !errors.Is(err, ErrSettled) {
		t.Fatalf("double settle = %v", err)
	}
	g = acquire(t, b, 2)
	settle(t, g, 1)
	if got := b.Snapshot().AvailableBytes; got != 2 {
		t.Fatalf("partial refund = %d", got)
	}
}

type result struct {
	grant *Grant
	err   error
}

func start(b *Budget, ctx context.Context, n int64) <-chan result {
	ch := make(chan result, 1)
	go func() {
		g, err := b.Acquire(ctx, n)
		ch <- result{g, err}
	}()
	return ch
}

func TestFIFOQueueCancellationAndStalledHolder(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 1, Burst: 10}, 2, 1)
	held := acquire(t, b, 1)
	ctx, cancel := context.WithCancel(context.Background())
	first := start(b, ctx, 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	second := start(b, context.Background(), 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
	if _, err := b.Acquire(context.Background(), 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full queue = %v", err)
	}
	select {
	case <-first:
		t.Fatal("stalled holder must prevent grant")
	default:
	}
	cancel()
	if r := <-first; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("cancel = %v", r.err)
	}
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	settle(t, held, 1)
	r := <-second
	if r.err != nil {
		t.Fatal(r.err)
	}
	settle(t, r.grant, 1)
	if got := b.Snapshot(); got.Waiters != 0 || got.Outstanding != 0 || got.Waits != 2 || got.QueueRejected != 1 {
		t.Fatalf("not drained: %+v", got)
	}
}

func TestFIFORequeueAndClose(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 1, Burst: 8}, 3, 1)
	held := acquire(t, b, 1)
	first := start(b, context.Background(), 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	second := start(b, context.Background(), 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
	settle(t, held, 1)
	r1 := <-first
	if r1.err != nil {
		t.Fatal(r1.err)
	}
	requeue := start(b, context.Background(), 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 2 })
	settle(t, r1.grant, 1)
	r2 := <-second
	if r2.err != nil {
		t.Fatal(r2.err)
	}
	select {
	case <-requeue:
		t.Fatal("new request bypassed older waiter")
	default:
	}
	b.Close()
	b.Close()
	if r := <-requeue; !errors.Is(r.err, ErrClosed) {
		t.Fatalf("close waiter = %v", r.err)
	}
	if _, err := b.Acquire(context.Background(), 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("close acquire = %v", err)
	}
	if err := b.Reconfigure(Policy{1, 1}); !errors.Is(err, ErrClosed) {
		t.Fatalf("close reconfigure = %v", err)
	}
	settle(t, r2.grant, 0)
	if got := b.Snapshot(); !got.Closed || got.Waiters != 0 || got.Outstanding != 0 {
		t.Fatalf("close drain = %+v", got)
	}
}

func TestRealTimerAndValidation(t *testing.T) {
	for _, p := range []Policy{{0, 1}, {-1, 1}, {MaxRate + 1, 1}, {1, 0}, {1, MaxBurst + 1}} {
		if _, err := New(p, 1, 1); !errors.Is(err, ErrInvalid) {
			t.Fatalf("policy %+v: %v", p, err)
		}
	}
	for _, limits := range [][2]int{{-1, 1}, {MaxWaiters + 1, 1}, {0, 0}, {0, MaxOutstanding + 1}} {
		if _, err := New(Policy{1, 1}, limits[0], limits[1]); !errors.Is(err, ErrInvalid) {
			t.Fatalf("limits %+v: %v", limits, err)
		}
	}
	b, err := New(Policy{Rate: 100, Burst: 1}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	g := acquire(t, b, 1)
	settle(t, g, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	g, err = b.Acquire(ctx, 1)
	if err != nil || g.Size() != 1 {
		t.Fatalf("timer refill: %v", err)
	}
	settle(t, g, 1)
	if _, err := b.Acquire(ctx, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero want = %v", err)
	}
	if err := b.Reconfigure(Policy{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid policy = %v", err)
	}
}

func TestVirtualClockWakesWaitingHeadOnReconfigure(t *testing.T) {
	p := Policy{Rate: 1, Burst: 2}
	b, c := makeBudget(t, p, 1, 1)
	g := acquire(t, b, 2)
	settle(t, g, 2)
	waiting := start(b, context.Background(), 1)
	waitFor(t, func() bool { return b.Snapshot().Waiters == 1 })
	c.advance(time.Second)
	if err := b.Reconfigure(p); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-waiting:
		if r.err != nil || r.grant.Size() != 1 {
			t.Fatalf("waiting grant: %+v", r)
		}
		settle(t, r.grant, 1)
	case <-time.After(3 * time.Second):
		t.Fatal("reconfigure failed to wake head")
	}
}

func TestEmissionCanLagReservation(t *testing.T) {
	b, c := makeBudget(t, Policy{Rate: 10, Burst: 10}, 0, 2)
	// This reservation may be written after a full refill, so it remains
	// additional to the next interval's burst even though it was charged.
	stalled := acquire(t, b, 10)
	c.advance(time.Second)
	current := acquire(t, b, 10)
	if got := b.Snapshot(); got.Outstanding != 2 || got.ReservedBytes != 20 {
		t.Fatalf("late emission exposure = %+v", got)
	}
	settle(t, stalled, 10)
	settle(t, current, 10)
}

func TestLowRateOutstandingGrantsAccumulateOverRefills(t *testing.T) {
	const rate = 256 << 10
	b, c := makeBudget(t, Policy{Rate: rate, Burst: MaxChunk}, 0, MaxOutstanding)
	grants := make([]*Grant, 0, MaxOutstanding)
	for range MaxOutstanding {
		grants = append(grants, acquire(t, b, MaxChunk))
		c.advance(250 * time.Millisecond)
	}
	snapshot := b.Snapshot()
	if snapshot.Outstanding != MaxOutstanding || snapshot.ReservedBytes != 64<<20 {
		t.Fatalf("accumulated reservations = %+v, want 1024 grants and 64 MiB", snapshot)
	}
	if _, err := b.Acquire(context.Background(), 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("acquire while all grant slots are held = %v, want queue full", err)
	}
	for _, grant := range grants {
		settle(t, grant, grant.Size())
	}
	if snapshot = b.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 ||
		snapshot.ChargedBytes != 64<<20 {
		t.Fatalf("settled reservations = %+v", snapshot)
	}
}

func TestChunkAndConcurrentSettlement(t *testing.T) {
	b, _ := makeBudget(t, Policy{MaxRate, MaxBurst}, 1, 1)
	g := acquire(t, b, math.MaxInt64)
	if g.Size() != MaxChunk {
		t.Fatalf("chunk = %d", g.Size())
	}
	const n = 32
	results := make(chan error, n)
	for range n {
		go func() { results <- g.Settle(1) }()
	}
	var success, duplicate int
	for range n {
		switch err := <-results; {
		case err == nil:
			success++
		case errors.Is(err, ErrSettled):
			duplicate++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || duplicate != n-1 {
		t.Fatalf("settlements %d/%d", success, duplicate)
	}
	if got := b.Snapshot(); got.AvailableBytes != MaxBurst-1 || got.ReservedBytes != 0 {
		t.Fatalf("settlement = %+v", got)
	}
}

func TestVirtualClockConservationWithOutstandingAndRollback(t *testing.T) {
	p := Policy{Rate: 37, Burst: 19}
	b, c := makeBudget(t, p, 0, 4)
	allowance := p.Burst * scale
	var written int64
	var grants []*Grant
	for step := 0; step < 1000; step++ {
		d := time.Duration((step%7)+1) * time.Millisecond
		c.advance(d)
		allowance += int64(d) * p.Rate
		if step%13 == 0 {
			// Includes both lower limits and rollback to an earlier policy.
			p = []Policy{{37, 19}, {11, 5}, {73, 31}, {37, 19}}[(step/13)%4]
			if err := b.Reconfigure(p); err != nil {
				t.Fatal(err)
			}
		}
		if len(grants) > 0 && step%3 == 0 {
			g := grants[0]
			grants = grants[1:]
			n := g.Size() / 2
			settle(t, g, n)
			written += n
		}
		g, err := b.Acquire(context.Background(), 7)
		if err == nil {
			grants = append(grants, g)
		} else if !errors.Is(err, ErrQueueFull) {
			t.Fatal(err)
		}
		s := b.Snapshot()
		if s.Outstanding != len(grants) || s.Outstanding > 4 ||
			(written+s.ReservedBytes)*scale > allowance {
			t.Fatalf("step %d: written=%d snapshot=%+v allowance=%d", step, written, s, allowance)
		}
	}
	for _, g := range grants {
		settle(t, g, 0)
	}
}

func TestCancellationReconfigurationAndShutdownRace(t *testing.T) {
	b, _ := makeBudget(t, Policy{Rate: 100, Burst: 100}, 128, 1)
	held := acquire(t, b, 1)
	const count = 64
	contexts := make([]context.CancelFunc, count)
	results := make([]<-chan result, count)
	for i := range count {
		ctx, cancel := context.WithCancel(context.Background())
		contexts[i] = cancel
		results[i] = start(b, ctx, 1)
	}
	waitFor(t, func() bool { return b.Snapshot().Waiters == count })
	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		for _, cancel := range contexts {
			cancel()
		}
	}()
	go func() {
		defer workers.Done()
		for i := 0; i < 100; i++ {
			err := b.Reconfigure(Policy{int64(i%100 + 1), int64(i%100 + 1)})
			if err != nil && !errors.Is(err, ErrClosed) {
				t.Errorf("reconfigure: %v", err)
			}
		}
	}()
	go func() {
		defer workers.Done()
		b.Close()
	}()
	workers.Wait()
	settle(t, held, 0)
	for _, ch := range results {
		r := <-ch
		if !errors.Is(r.err, context.Canceled) && !errors.Is(r.err, ErrClosed) {
			t.Fatalf("unexpected result: %v", r.err)
		}
	}
	if s := b.Snapshot(); s.Waiters != 0 || s.Outstanding != 0 || s.ReservedBytes != 0 {
		t.Fatalf("not drained: %+v", s)
	}
}
