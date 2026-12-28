// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func makeTiered(t *testing.T, policy Policy, waiters, outstanding int) (*TieredBudget, *clock) {
	t.Helper()
	c := &clock{now: time.Unix(1, 0)}
	h, err := newTieredBudget(policy, waiters, outstanding, c.read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h, c
}

type tieredResult struct {
	grant *TieredGrant
	err   error
}

func startTieredAcquire(acquire func() (*TieredGrant, error)) <-chan tieredResult {
	ch := make(chan tieredResult, 1)
	go func() {
		grant, err := acquire()
		ch <- tieredResult{grant: grant, err: err}
	}()
	return ch
}

func TestTieredChildRefusalDoesNotEnrollParent(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 100, Burst: 100}, 4, 4)
	child, err := h.AddClass("upload", Policy{Rate: 1, Burst: 1})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, child.budget, 1), 1)

	ctx, cancel := context.WithCancel(context.Background())
	waiting := startTieredAcquire(func() (*TieredGrant, error) {
		return child.AcquireAtLeast(ctx, 1, 1)
	})
	waitFor(t, func() bool { return child.Snapshot().Waiters == 1 })
	cancel()
	result := <-waiting
	if result.grant != nil || !errors.Is(result.err, context.Canceled) {
		t.Fatalf("child refusal: %+v", result)
	}
	if got := h.Snapshot(); got.Waiters != 0 || got.AvailableBytes != 100 {
		t.Fatalf("child refusal touched parent: %+v", got)
	}
}

func TestTieredParentRefusalRefundsChild(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 100, Burst: 40}, 4, 4)
	child, err := h.AddClass("download", Policy{Rate: 100, Burst: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := child.AcquireAtLeast(context.Background(), 80, 80); !errors.Is(err, ErrInvalid) {
		t.Fatalf("parent refusal = %v", err)
	}
	if got := child.Snapshot(); got.AvailableBytes != 100 || got.Outstanding != 0 {
		t.Fatalf("child grant was not refunded: %+v", got)
	}
	if got := h.Snapshot(); got.Waiters != 0 || got.Outstanding != 0 || got.AvailableBytes != 40 {
		t.Fatalf("parent refusal changed parent accounting: %+v", got)
	}
}

func TestTieredShortParentGrantRefundsChildBeforeIO(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 100, Burst: 40}, 4, 4)
	child, err := h.AddClass("download", Policy{Rate: 100, Burst: 100})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := child.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := child.budget.Snapshot(); grant.Size() != 40 || got.ReservedBytes != 40 || got.AvailableBytes != 60 {
		t.Fatalf("child held surplus during I/O: grant=%d child=%+v", grant.Size(), got)
	}
	if err := grant.Settle(25); err != nil {
		t.Fatal(err)
	}
	if c, p := child.budget.Snapshot(), h.Snapshot(); c.ChargedBytes != 25 || p.ChargedBytes != 25 || c.ReservedBytes != 0 {
		t.Fatalf("partial settlement: child=%+v parent=%+v", c, p)
	}
}

func TestTieredSettlementChargesBothTiersOnce(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 100, Burst: 100}, 4, 4)
	child, err := h.AddClass("download", Policy{Rate: 100, Burst: 100})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := child.AcquireAtLeast(context.Background(), 80, 80)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Size() != 80 {
		t.Fatalf("grant size = %d", grant.Size())
	}
	if err := grant.Settle(81); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid settlement = %v", err)
	}
	if err := grant.Settle(30); err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(30); !errors.Is(err, ErrSettled) {
		t.Fatalf("duplicate settlement = %v", err)
	}
	for tier, got := range map[string]Snapshot{
		"parent": h.Snapshot(),
		"child":  child.Snapshot(),
	} {
		if got.ChargedBytes != 30 || got.Outstanding != 0 || got.AvailableBytes != 70 {
			t.Errorf("%s accounting = %+v", tier, got)
		}
	}
}

func TestTieredCancellationUsesOneContextAcrossTiers(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1, Burst: 100}, 4, 4)
	child, err := h.AddClass("upload", Policy{Rate: 100, Burst: 100})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, h.parent, 100), 100)
	ctx, cancel := context.WithCancel(context.Background())
	waiting := startTieredAcquire(func() (*TieredGrant, error) {
		return child.AcquireAtLeast(ctx, 80, 80)
	})
	waitFor(t, func() bool { return h.Snapshot().Waiters == 1 })
	cancel()
	result := <-waiting
	if result.grant != nil || !errors.Is(result.err, context.Canceled) {
		t.Fatalf("parent cancellation: %+v", result)
	}
	if got := child.Snapshot(); got.AvailableBytes != 100 || got.Outstanding != 0 {
		t.Fatalf("cancellation did not refund child: %+v", got)
	}
	if got := h.Snapshot(); got.Waiters != 0 || got.Outstanding != 0 {
		t.Fatalf("parent waiter not removed: %+v", got)
	}
}

func TestTieredParentFairnessAcrossClassesAndDirectGlobal(t *testing.T) {
	policy := Policy{Rate: 1024, Burst: 1024}
	h, c := makeTiered(t, policy, 8, 4)
	largeClass, err := h.AddClass("atomic", policy)
	if err != nil {
		t.Fatal(err)
	}
	smallClass, err := h.AddClass("small", policy)
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, h.parent, 1024), 1024)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	large := startTieredAcquire(func() (*TieredGrant, error) {
		return largeClass.AcquireAtLeast(ctx, 512, 512)
	})
	waitFor(t, func() bool { return h.Snapshot().Waiters == 1 })
	small := startTieredAcquire(func() (*TieredGrant, error) {
		return smallClass.AcquireAtLeast(ctx, 64, 64)
	})
	waitFor(t, func() bool { return h.Snapshot().Waiters == 2 })
	global := startTieredAcquire(func() (*TieredGrant, error) {
		return h.AcquireAtLeast(ctx, 1, 1)
	})
	waitFor(t, func() bool { return h.Snapshot().Waiters == 3 })

	// Reconfigure is also a deterministic virtual-clock wake-up for the
	// parent's timer; same-policy reconfiguration cannot mint additional credit.
	c.advance(63 * time.Millisecond)
	if err := h.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
	smallGrant := <-small
	if smallGrant.err != nil || smallGrant.grant == nil || smallGrant.grant.Size() != 64 {
		t.Fatalf("sibling failed to progress: %+v", smallGrant)
	}
	if err := smallGrant.grant.Settle(64); err != nil {
		t.Fatal(err)
	}

	c.advance(time.Millisecond)
	if err := h.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
	globalGrant := <-global
	if globalGrant.err != nil || globalGrant.grant == nil || globalGrant.grant.Size() != 1 {
		t.Fatalf("direct-global failed to progress: %+v", globalGrant)
	}
	if err := globalGrant.grant.Settle(1); err != nil {
		t.Fatal(err)
	}

	c.advance(512 * time.Millisecond)
	if err := h.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
	largeGrant := <-large
	if largeGrant.err != nil || largeGrant.grant == nil || largeGrant.grant.Size() != 512 {
		t.Fatalf("atomic larger grant failed to progress: %+v", largeGrant)
	}
	if err := largeGrant.grant.Settle(512); err != nil {
		t.Fatal(err)
	}
}

func TestTieredSaturatedClassLeavesParentSlotsForSiblingAndGlobal(t *testing.T) {
	policy := Policy{Rate: 1000, Burst: 1024}
	h, c := makeTiered(t, policy, 6, 6)
	classA, err := h.AddClass("class-a", Policy{Rate: 1 << 20, Burst: 4096})
	if err != nil {
		t.Fatal(err)
	}
	classB, err := h.AddClass("class-b", Policy{Rate: 1 << 20, Burst: 1024})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, h.parent, 1024), 1024)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	aResults := make(chan tieredResult, 8)
	for range 8 {
		go func() {
			grant, err := classA.AcquireAtLeast(ctx, 512, 512)
			aResults <- tieredResult{grant: grant, err: err}
		}()
	}
	waitFor(t, func() bool {
		queued, waiting := h.arbiter.queueStats()
		return classA.Snapshot().Outstanding == 8 && h.parent.Snapshot().Waiters == 8 &&
			queued == 6 && waiting == 2
	})

	bResult := startTieredAcquire(func() (*TieredGrant, error) {
		return classB.Acquire(ctx, 1)
	})
	globalResult := startTieredAcquire(func() (*TieredGrant, error) {
		return h.Acquire(ctx, 1)
	})
	waitFor(t, func() bool {
		queued, waiting := h.arbiter.queueStats()
		return classB.Snapshot().Outstanding == 1 && h.parent.Snapshot().Waiters == 10 &&
			queued == 6 && waiting == 4
	})

	c.advance(2 * time.Millisecond)
	if err := h.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]<-chan tieredResult{"sibling": bResult, "global": globalResult} {
		result := receiveTiered(t, ch)
		if result.err != nil || result.grant == nil || result.grant.Size() != 1 {
			t.Fatalf("%s failed to make progress: %+v", name, result)
		}
		if err := result.grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	}

	c.advance(512 * time.Millisecond)
	if err := h.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
	large := receiveTiered(t, aResults)
	if large.err != nil || large.grant == nil || large.grant.Size() != 512 {
		t.Fatalf("atomic class request failed to progress: %+v", large)
	}
	if err := large.grant.Settle(512); err != nil {
		t.Fatal(err)
	}

	cancel()
	for range 7 {
		result := receiveTiered(t, aResults)
		if result.grant != nil {
			if err := result.grant.Settle(0); err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("saturated class result: %+v", result)
		}
	}
	waitFor(t, func() bool {
		return classA.Snapshot().Waiters == 0 && classA.Snapshot().Outstanding == 0 &&
			h.parent.Snapshot().Waiters == 0
	})
}

func TestTieredSustainedMixedSmallAndAtomicGrants(t *testing.T) {
	policy := Policy{Rate: 1 << 20, Burst: MaxChunk + 64}
	h, c := makeTiered(t, policy, 32, 32)
	largeClass, err := h.AddClass("atomic", Policy{Rate: 1 << 20, Burst: MaxChunk * 2})
	if err != nil {
		t.Fatal(err)
	}
	smallClass, err := h.AddClass("small", Policy{Rate: 1 << 20, Burst: 1024})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, h.parent, MaxChunk), MaxChunk)
	settle(t, acquire(t, h.parent, 64), 64)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	largeResults := make(chan tieredResult, 2)
	for range 2 {
		go func() {
			grant, err := largeClass.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
			largeResults <- tieredResult{grant: grant, err: err}
		}()
	}
	smallResults := make(chan tieredResult, 16)
	for range 16 {
		go func() {
			grant, err := smallClass.Acquire(ctx, 1)
			smallResults <- tieredResult{grant: grant, err: err}
		}()
	}
	waitFor(t, func() bool {
		return largeClass.Snapshot().Outstanding == 2 && smallClass.Snapshot().Outstanding == 16 &&
			h.parent.Snapshot().Waiters == 18
	})

	takeSmall := func(count int) {
		t.Helper()
		for range count {
			result := receiveTiered(t, smallResults)
			if result.err != nil || result.grant == nil || result.grant.Size() != 1 {
				t.Fatalf("small grant: %+v", result)
			}
			if err := result.grant.Settle(1); err != nil {
				t.Fatal(err)
			}
		}
	}
	refill := func(bytes int64) {
		t.Helper()
		d := time.Duration((bytes*int64(time.Second) + policy.Rate - 1) / policy.Rate)
		c.advance(d)
		if err := h.parent.Reconfigure(policy); err != nil {
			t.Fatal(err)
		}
	}

	refill(MaxChunk + 8)
	takeSmall(8)
	firstLarge := receiveTiered(t, largeResults)
	if firstLarge.err != nil || firstLarge.grant == nil || firstLarge.grant.Size() != MaxChunk {
		t.Fatalf("first atomic grant starved: %+v", firstLarge)
	}
	if err := firstLarge.grant.Settle(MaxChunk); err != nil {
		t.Fatal(err)
	}

	refill(MaxChunk + 8)
	takeSmall(8)
	secondLarge := receiveTiered(t, largeResults)
	if secondLarge.err != nil || secondLarge.grant == nil || secondLarge.grant.Size() != MaxChunk {
		t.Fatalf("second atomic grant starved: %+v", secondLarge)
	}
	if err := secondLarge.grant.Settle(MaxChunk); err != nil {
		t.Fatal(err)
	}
}

func TestTieredLimitsSlotsAndBurstLeases(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1 << 20, Burst: MaxChunk}, 3, 3)
	child, err := h.AddClass("upload", Policy{Rate: 1 << 20, Burst: MaxChunk})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := h.AddClass("upload", Policy{Rate: 1, Burst: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate class = %v", err)
	}
	lease, err := child.ProtectMinimumBurst(1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.parent.Reconfigure(Policy{Rate: 1 << 20, Burst: 512}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("parent burst lease not applied: %v", err)
	}
	lease.Release()
	lease.Release()

	slot, err := child.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := slot.AcquireAtLeast(context.Background(), 1024, 512)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(512); err != nil {
		t.Fatal(err)
	}
	slot.Release()
	slot.Release()
	if got := h.parent.Snapshot().Transfers; got != 0 {
		t.Fatalf("parent transfer slots remain: %d", got)
	}
	if got := child.Snapshot().Transfers; got != 0 {
		t.Fatalf("child transfer slots remain: %d", got)
	}
	for range 3 {
		slot, err := h.ReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(slot.Release)
	}
	if _, err := child.ReserveTransfer(); !errors.Is(err, ErrQueueFull) || FailureTier(err) != "parent" {
		t.Fatalf("parent transfer saturation did not report the failing tier: %v", err)
	}
	if got := child.Snapshot().Transfers; got != 0 {
		t.Fatalf("failed parent admission consumed a child slot: %d", got)
	}
}

func TestTieredClassAndTransferSlotLimits(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1, Burst: 1}, 3, 3)
	for i := range MaxTieredClasses {
		name := fmt.Sprintf("pool-%02d", i)
		if _, err := h.AddClass(name, Policy{Rate: 1, Burst: 1}); err != nil {
			t.Fatalf("add class %d: %v", i, err)
		}
	}
	if _, err := h.AddClass("overflow", Policy{Rate: 1, Burst: 1}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("class limit = %v", err)
	}
}

func TestTieredRequiresFairParentCapacity(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	for _, limits := range [][2]int{{2, 3}, {3, 2}} {
		if _, err := NewTieredBudget(policy, limits[0], limits[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("limits %v accepted without all source lanes: %v", limits, err)
		}
	}
}

func TestTieredTransferSlotSerializesWaiters(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1, Burst: 1}, 3, 3)
	child, err := h.AddClass("upload", Policy{Rate: 1, Burst: 1})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, acquire(t, child.budget, 1), 1)
	slot, err := child.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiting := startTieredAcquire(func() (*TieredGrant, error) {
		return slot.Acquire(ctx, 1)
	})
	waitFor(t, func() bool { return child.Snapshot().Waiters == 1 })
	if _, err := slot.Acquire(context.Background(), 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("concurrent slot acquisition = %v", err)
	}
	slot.Release()
	if _, err := slot.Acquire(context.Background(), 1); !errors.Is(err, ErrSettled) {
		t.Fatalf("released slot accepted new work: %v", err)
	}
	if got := child.Snapshot().Transfers; got != 1 {
		t.Fatalf("released slot was freed while its acquisition was in progress: %d", got)
	}
	cancel()
	result := <-waiting
	if result.grant != nil || !errors.Is(result.err, context.Canceled) {
		t.Fatalf("cancelled slot acquisition: %+v", result)
	}
	slot.Release()
	if got := child.Snapshot(); got.Transfers != 0 || got.Waiters != 0 {
		t.Fatalf("slot not released: %+v", got)
	}
}

func TestTieredClassQueueIsBounded(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1, Burst: 1}, 3, 3)
	child, err := h.AddClass("slow", Policy{Rate: 1, Burst: 1})
	if err != nil {
		t.Fatal(err)
	}

	settle(t, acquire(t, child.budget, 1), 1)
	ctx, cancel := context.WithCancel(context.Background())
	waiting := make([]<-chan tieredResult, MaxClassWaiters)
	for i := range waiting {
		waiting[i] = startTieredAcquire(func() (*TieredGrant, error) {
			return child.Acquire(ctx, 1)
		})
		waitFor(t, func() bool { return child.Snapshot().Waiters == i+1 })
	}
	if _, err := child.Acquire(context.Background(), 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("class queue overflow = %v", err)
	}
	if slot, err := child.ReserveTransfer(); !errors.Is(err, ErrQueueFull) {
		if slot != nil {
			slot.Release()
		}
		t.Fatalf("slotless waiters left room for an extra child transfer: %v", err)
	}
	cancel()
	for _, result := range waiting {
		got := <-result
		if got.grant != nil || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("cancelled class waiter: %+v", got)
		}
		slot, err := child.ReserveTransfer()
		if err != nil {
			t.Fatalf("canceled waiters did not release child lanes: %v", err)
		}
		slot.Release()
	}
	if got := child.Snapshot(); got.Waiters != 0 || got.Outstanding != 0 {
		t.Fatalf("queue did not drain: %+v", got)
	}
}

func TestTieredReservedTransferSurvivesFullParentSourceQueue(t *testing.T) {
	h, _ := makeTiered(t, Policy{Rate: 1, Burst: 1}, 3, 3)
	slot, err := h.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	initial, err := slot.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := slot.Acquire(context.Background(), 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("slot accepted work before settlement: %v", err)
	}
	if err := initial.Settle(1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	occupantCtx, releaseOccupant := context.WithCancel(ctx)
	defer releaseOccupant()
	occupant := startTieredAcquire(func() (*TieredGrant, error) { return h.Acquire(occupantCtx, 1) })
	waitFor(t, func() bool { return h.Snapshot().Waiters == 1 })
	ordinary := []<-chan tieredResult{occupant}
	for len(ordinary) < MaxClassWaiters+h.arbiter.perWaiting {
		ordinary = append(ordinary, startTieredAcquire(func() (*TieredGrant, error) {
			return h.Acquire(ctx, 1)
		}))
	}
	waitFor(t, func() bool {
		queued, _ := h.arbiter.queueStats()
		return queued == MaxClassWaiters
	})
	if _, err := h.Acquire(ctx, 1); !errors.Is(err, ErrQueueFull) || FailureTier(err) != "parent" {
		t.Fatalf("ordinary acquisition did not see the full parent queue: %v", err)
	}
	next := startTieredAcquire(func() (*TieredGrant, error) { return slot.Acquire(ctx, 1) })
	waitFor(t, func() bool {
		queued, _ := h.arbiter.queueStats()
		return queued == MaxClassWaiters+1
	})
	want := len(ordinary) + 1
	if got := h.Snapshot(); got.Waiters != want || got.Waits != uint64(want) {
		t.Fatalf("parent snapshot omitted arbiter waiters: %+v, want %d waiting", got, want)
	}
	releaseOccupant()
	if got := receiveTiered(t, occupant); got.grant != nil || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("cancelled bucket waiter: %+v", got)
	}
	waitFor(t, func() bool {
		queued, _ := h.arbiter.queueStats()
		return queued == MaxClassWaiters && h.Snapshot().Waiters == want-1
	})
	if got := h.Snapshot(); got.Waits != uint64(want) {
		t.Fatalf("moving from arbiter to bucket counted the same wait twice: %+v", got)
	}
	cancel()
	for _, done := range append(ordinary[1:], next) {
		if got := receiveTiered(t, done); got.grant != nil || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("cancelled acquisition: grant=%v error=%v", got.grant, got.err)
		}
	}
	slot.Release()
	if got := h.parent.Snapshot(); got.Transfers != 0 || got.Waiters != 0 || got.Outstanding != 0 {
		t.Fatalf("parent retained cancelled work: %+v", got)
	}
}

func receiveTiered(t *testing.T, ch <-chan tieredResult) tieredResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tiered acquisition")
		return tieredResult{}
	}
}
