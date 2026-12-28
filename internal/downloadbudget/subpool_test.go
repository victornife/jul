// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func makeSubpoolManager(t *testing.T, parent Policy, waiters, outstanding int) (*SubpoolManager, *clock) {
	t.Helper()
	c := &clock{now: time.Unix(1, 0)}
	m, err := newSubpoolManager(parent, waiters, outstanding, c.read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m, c
}

func TestSelectGlobalSharesParentWithTransfersAcrossPoolPublication(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 4, 4)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	flatSlot, err := flat.PacingReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer flatSlot.Release()
	c.advance(time.Second)
	flatGrant, err := flatSlot.Acquire(context.Background(), 60)
	if err != nil {
		t.Fatal(err)
	}

	if err := m.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: parent, ReservedRateBytesPerSecond: parent.Rate},
	}, true); err != nil {
		t.Fatal(err)
	}
	tiered, err := m.SelectGlobal()
	if err != nil || tiered == flat {
		t.Fatalf("published hierarchy was not selected: %T, %v", tiered, err)
	}
	sharedSlot, err := tiered.PacingReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer sharedSlot.Release()
	sharedGrant, err := sharedSlot.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := sharedGrant.Size(); got != 40 {
		t.Fatalf("hierarchy granted %d bytes with 60 held by flat transfer, want 40", got)
	}

	if err := m.ConfigureWithLending(parent, nil, false); err != nil {
		t.Fatal(err)
	}
	restored, err := m.SelectGlobal()
	if err != nil || restored != flat {
		t.Fatalf("did not return to original flat budget: %T, %v", restored, err)
	}
	if err := flatGrant.Settle(60); err != nil {
		t.Fatal(err)
	}
	if err := sharedGrant.Settle(40); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot(); got.ChargedBytes != 100 || got.Outstanding != 0 || got.AvailableBytes != 0 {
		t.Fatalf("outstanding work did not settle on common parent: %+v", got)
	}
}

func TestSubpoolConfigureRetainsIdentityAndAccruedCredit(t *testing.T) {
	m, c := makeSubpoolManager(t, Policy{Rate: 100, Burst: 100}, 8, 8)
	initial := []SubpoolPolicy{{Name: "download", Policy: Policy{Rate: 10, Burst: 50}}}
	if err := m.Configure(Policy{Rate: 100, Burst: 100}, initial); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("download")
	if err != nil {
		t.Fatal(err)
	}
	if got := pool.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("new child started with %d bytes, want zero", got)
	}

	c.advance(time.Second)
	grant, err := pool.Acquire(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(8); err != nil {
		t.Fatal(err)
	}
	global, err := m.Acquire(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	if err := global.Settle(50); err != nil {
		t.Fatal(err)
	}

	c.advance(500 * time.Millisecond)
	beforeParent := m.Snapshot().AvailableBytes
	tuned := []SubpoolPolicy{{Name: "download", Policy: Policy{Rate: 20, Burst: 6}}}
	if err := m.Configure(Policy{Rate: 100, Burst: 100}, tuned); err != nil {
		t.Fatal(err)
	}
	after, err := m.Select("download")
	if err != nil {
		t.Fatal(err)
	}
	if after != pool {
		t.Fatal("tuning replaced the child identity")
	}
	if got := after.Snapshot().AvailableBytes; got != 6 {
		t.Fatalf("old-rate accrual/clamped child credit = %d, want 6", got)
	}
	if got := m.Snapshot().AvailableBytes; got != beforeParent {
		t.Fatalf("publication minted parent credit: before=%d after=%d", beforeParent, got)
	}

	withNew := append(tuned, SubpoolPolicy{Name: "upload", Policy: Policy{Rate: 20, Burst: 20}})
	if err := m.Configure(Policy{Rate: 100, Burst: 100}, withNew); err != nil {
		t.Fatal(err)
	}
	upload, err := m.Select("upload")
	if err != nil {
		t.Fatal(err)
	}
	if got := upload.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("new pool received a burst: %d", got)
	}
	if got := m.Snapshot().AvailableBytes; got != beforeParent {
		t.Fatalf("adding a pool minted parent credit: before=%d after=%d", beforeParent, got)
	}
}

func TestSubpoolRemovalRetainsGrantsAndBoundsRetiringObjects(t *testing.T) {
	parent := Policy{Rate: 1 << 20, Burst: MaxBurst}
	policy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	children := make([]SubpoolPolicy, MaxTieredClasses)
	for i := range children {
		children[i] = SubpoolPolicy{Name: fmt.Sprintf("pool-%02d", i), Policy: policy}
	}
	if err := m.Configure(parent, children); err != nil {
		t.Fatal(err)
	}
	old, err := m.Select(children[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	grant, err := old.Acquire(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}

	replacement := append([]SubpoolPolicy(nil), children[1:]...)
	replacement = append(replacement, SubpoolPolicy{Name: "replacement", Policy: policy})
	nextParent := Policy{Rate: 1, Burst: MaxBurst}
	if err := m.Configure(nextParent, replacement); err != nil {
		t.Fatalf("rename with bounded retirement: %v", err)
	}
	if _, err := m.Select(children[0].Name); !errors.Is(err, ErrUnknownSubpool) {
		t.Fatalf("removed pool still selectable: %v", err)
	}
	if _, err := old.Acquire(context.Background(), 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("retired handle admitted a new acquisition: %v", err)
	}
	if err := grant.Settle(25); err != nil {
		t.Fatalf("settle retired pool grant: %v", err)
	}
	newPool, err := m.Select("replacement")
	if err != nil {
		t.Fatal(err)
	}
	if got := newPool.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("replacement pool received fresh burst: %d", got)
	}
}

func TestSubpoolSetBoundsThirtyTwoLiveAndRetiringPools(t *testing.T) {
	parent := Policy{Rate: 1 << 20, Burst: MaxBurst}
	policy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	children := make([]SubpoolPolicy, MaxTieredClasses)
	for i := range children {
		children[i] = SubpoolPolicy{Name: fmt.Sprintf("pool-%02d", i), Policy: policy}
	}
	if err := m.Configure(parent, children); err != nil {
		t.Fatal(err)
	}

	grants := make([]*SubpoolGrant, MaxTieredClasses)
	for i := range MaxTieredClasses {
		name := fmt.Sprintf("pool-%02d", i)
		pool, err := m.Select(name)
		if err != nil {
			t.Fatal(err)
		}
		c.advance(time.Second)
		grants[i], err = pool.Acquire(context.Background(), 1)
		if err != nil {
			t.Fatalf("acquire %s: %v", name, err)
		}
		next := make([]SubpoolPolicy, 0, MaxTieredClasses)
		for j := i + 1; j < MaxTieredClasses; j++ {
			next = append(next, children[j])
		}
		for j := 0; j < i; j++ {
			next = append(next, SubpoolPolicy{Name: fmt.Sprintf("rename-%02d", j), Policy: policy})
		}
		next = append(next, SubpoolPolicy{Name: fmt.Sprintf("rename-%02d", i), Policy: policy})
		if err := m.Configure(parent, next); err != nil {
			t.Fatalf("retire %s: %v", name, err)
		}
	}

	m.mu.Lock()
	if len(m.live) != MaxTieredClasses || len(m.objects) != MaxSubpoolObjects {
		t.Fatalf("live/total objects = %d/%d", len(m.live), len(m.objects))
	}
	m.mu.Unlock()

	rename := make([]SubpoolPolicy, MaxTieredClasses)
	for i := range rename {
		rename[i] = SubpoolPolicy{Name: fmt.Sprintf("rename-%02d", i), Policy: policy}
	}
	rename[len(rename)-1].Name = "idle-replacement"
	publication, err := m.PrepareConfiguration(parent, rename)
	if err != nil {
		t.Fatalf("prepare replacement of an idle live pool at the object limit: %v", err)
	}
	defer publication.Release()
	if _, err := m.Select(fmt.Sprintf("rename-%02d", MaxTieredClasses-1)); !errors.Is(err, ErrTransition) {
		t.Fatalf("idle pool was not protected from selection during publication: %v", err)
	}
	publication.CommitWith(nil)
	publication.Release()
	rename[len(rename)-1].Name = fmt.Sprintf("rename-%02d", MaxTieredClasses-1)
	publication, err = m.PrepareConfiguration(parent, rename)
	if err != nil {
		t.Fatalf("prepare rollback at the object limit: %v", err)
	}
	defer publication.Release()
	publication.CommitWith(nil)
	publication.Release()

	lastLive, err := m.Select("rename-00")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	extraGrant, err := lastLive.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	candidate := make([]SubpoolPolicy, 0, MaxTieredClasses)
	for i := 1; i < MaxTieredClasses; i++ {
		candidate = append(candidate, SubpoolPolicy{Name: fmt.Sprintf("rename-%02d", i), Policy: policy})
	}
	candidate = append(candidate, SubpoolPolicy{Name: "replacement-33", Policy: policy})
	if err := m.Configure(parent, candidate); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("33rd retiring rename = %v", err)
	}
	if got, err := m.Select("rename-00"); err != nil || got != lastLive {
		t.Fatalf("failed rename was not atomic: %p %v", got, err)
	}

	if err := grants[0].Settle(1); err != nil {
		t.Fatal(err)
	}
	grants[0] = nil
	if err := m.Configure(parent, candidate); err != nil {
		t.Fatalf("rename after one retirement drained: %v", err)
	}
	if err := extraGrant.Settle(1); err != nil {
		t.Fatal(err)
	}
	for _, grant := range grants[1:] {
		if err := grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.live) != MaxTieredClasses || len(m.objects) != MaxTieredClasses {
		t.Fatalf("retiring pools not reclaimed: live/total=%d/%d", len(m.live), len(m.objects))
	}
}

func TestSubpoolRuntimeSnapshotTracksPublication(t *testing.T) {
	before := Policy{Rate: 100, Burst: 100}
	after := Policy{Rate: 300, Burst: 200}
	child := SubpoolPolicy{Name: "bulk", Policy: after, ReservedRateBytesPerSecond: 200}
	m, _ := makeSubpoolManager(t, before, 8, 8)
	enable, err := m.PrepareConfigurationWithLending(after, []SubpoolPolicy{child}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer enable.Release()
	enable.SetEnabled(true)
	if got := m.RuntimeSnapshot(); got.Parent.Policy != before || got.Enabled || got.LendUnused || len(got.Subpools) != 0 {
		t.Fatalf("pending policy leaked into runtime sample: %+v", got)
	}
	enable.CommitWith(nil)
	if got := m.RuntimeSnapshot(); got.Parent.Policy != after || !got.Enabled || !got.LendUnused || len(got.Subpools) != 1 ||
		got.Subpools[0].Policy != child.Policy || got.Subpools[0].ReservedRateBytesPerSecond != child.ReservedRateBytesPerSecond {
		t.Errorf("published runtime sample combines different policies: %+v", got)
	}
	enable.Release()
	disable, err := m.PrepareConfigurationWithLending(before, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer disable.Release()
	disable.SetEnabled(false)
	disable.CommitWith(nil)
	if got := m.RuntimeSnapshot(); got.Parent.Policy != before || got.Enabled || got.LendUnused || len(got.Subpools) != 0 {
		t.Fatalf("disabled runtime sample contains an old policy: %+v", got)
	}
}

func TestSubpoolRemovalAllowsExistingGrantToSettle(t *testing.T) {
	parent := Policy{Rate: 1000, Burst: 1000}
	childPolicy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 4, 4)
	if err := m.Configure(parent, []SubpoolPolicy{{Name: "download", Policy: childPolicy}}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("download")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	grant, err := pool.Acquire(context.Background(), 40)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Configure(parent, nil); err != nil {
		t.Fatal(err)
	}
	if got := m.RetiringNames(); len(got) != 1 || got[0] != "download" {
		t.Fatalf("retired pool with retained work was missing from retirement preview: %v", got)
	}
	if _, err := m.Select("download"); !errors.Is(err, ErrUnknownSubpool) {
		t.Fatalf("removed pool still selectable: %v", err)
	}
	if err := grant.Settle(25); err != nil {
		t.Fatalf("settle after removal: %v", err)
	}
	if len(m.objects) != 0 {
		t.Fatalf("retired object retained after settlement: %d", len(m.objects))
	}
}

func TestSubpoolThroughputUsesCompletedWindow(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, policy, 4, 4)
	if err := m.Configure(policy, []SubpoolPolicy{{Name: "media", Policy: policy}}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	settlePartial := func() {
		t.Helper()
		g, err := pool.Acquire(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Settle(60); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(want uint64) {
		t.Helper()
		s := m.LiveSubpoolSnapshots()[0]
		if s.SettledBytesPerSecond == nil || *s.SettledBytesPerSecond != want {
			t.Fatalf("settled throughput = %v, want %d bytes/s", s.SettledBytesPerSecond, want)
		}
	}
	c.advance(time.Second)
	settlePartial()
	if got := m.LiveSubpoolSnapshots()[0].SettledBytesPerSecond; got != nil {
		t.Fatalf("reported a rate before a full window existed: %d", *got)
	}
	c.advance(29 * time.Second)
	expect(2)
	tuned := Policy{Rate: 200, Burst: 100}
	if err := m.Configure(tuned, []SubpoolPolicy{{Name: "media", Policy: tuned}}); err != nil {
		t.Fatal(err)
	}
	retained, err := m.Select("media")
	if err != nil || retained != pool {
		t.Fatalf("tuning replaced the live pool: %v", err)
	}
	settlePartial()
	expect(2)
	c.advance(time.Second)
	expect(4)
	c.advance(time.Second)
	expect(2)
	c.advance(29 * time.Second)
	expect(0)
}

func TestSubpoolRetirementKeepsReservedTransferUsable(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	childPolicy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 4, 4)
	if err := m.Configure(parent, []SubpoolPolicy{{Name: "upload", Policy: childPolicy}}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("upload")
	if err != nil {
		t.Fatal(err)
	}
	slot, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Configure(parent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Acquire(context.Background(), 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("retired pool admitted a new request: %v", err)
	}
	readd := []SubpoolPolicy{{Name: "upload", Policy: childPolicy}}
	if err := m.Configure(parent, readd); !errors.Is(err, ErrTransition) {
		t.Fatalf("re-add with a live retired transfer: %v", err)
	}
	var retiring *RetiringPoolError
	if publication, err := m.PrepareConfiguration(parent, readd); !errors.As(err, &retiring) || retiring.Name != "upload" {
		if publication != nil {
			publication.Release()
		}
		t.Fatalf("prepare re-add with a live retired transfer: %v", err)
	}

	c.advance(time.Second)
	grant, err := slot.AcquireAtLeast(context.Background(), 20, 10)
	if err != nil {
		t.Fatalf("pre-retirement transfer could not continue: %v", err)
	}
	if err := grant.Settle(10); err != nil {
		t.Fatal(err)
	}
	slot.Release()
	slot.Release()
	if got := m.RetiringNames(); len(got) != 0 {
		t.Fatalf("retired name remained visible after its last transfer drained: %v", got)
	}

	if err := m.Configure(parent, []SubpoolPolicy{{Name: "upload", Policy: childPolicy}}); err != nil {
		t.Fatal(err)
	}
	reused, err := m.Select("upload")
	if err != nil {
		t.Fatal(err)
	}
	if reused == pool || reused.Snapshot().AvailableBytes != 0 {
		t.Fatal("re-added pool reused retired identity or received a burst")
	}
}

type subpoolAcquireResult struct {
	grant *SubpoolGrant
	err   error
}

type parentAcquireResult struct {
	grant *TieredGrant
	err   error
}

func startSubpoolAcquire(acquire func() (*SubpoolGrant, error)) <-chan subpoolAcquireResult {
	result := make(chan subpoolAcquireResult, 1)
	go func() {
		grant, err := acquire()
		result <- subpoolAcquireResult{grant: grant, err: err}
	}()
	return result
}

func receiveSubpool(t *testing.T, result <-chan subpoolAcquireResult) subpoolAcquireResult {
	t.Helper()
	select {
	case got := <-result:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for subpool acquisition")
		return subpoolAcquireResult{}
	}
}

func startParentAcquire(acquire func() (*TieredGrant, error)) <-chan parentAcquireResult {
	result := make(chan parentAcquireResult, 1)
	go func() {
		grant, err := acquire()
		result <- parentAcquireResult{grant: grant, err: err}
	}()
	return result
}

func receiveParent(t *testing.T, result <-chan parentAcquireResult) parentAcquireResult {
	t.Helper()
	select {
	case got := <-result:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for parent acquisition")
		return parentAcquireResult{}
	}
}

func refillSubpoolParent(t *testing.T, manager *SubpoolManager, c *clock, policy Policy, elapsed time.Duration) {
	t.Helper()
	c.advance(elapsed)
	if err := manager.budget.parent.Reconfigure(policy); err != nil {
		t.Fatal(err)
	}
}

func TestSubpoolLendingBorrowsIdleCapacityAndPreservesParentCap(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 60},
		{Name: "borrower", Policy: Policy{Rate: 200, Burst: 200}},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, err := manager.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	borrower, err := manager.Select("borrower")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)

	grant, err := borrower.Acquire(context.Background(), 150)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Size() != 100 {
		t.Fatalf("borrowed grant exceeded parent burst: %d", grant.Size())
	}
	if err := grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	if got := owner.Snapshot().AvailableBytes; got != 100 {
		t.Fatalf("idle owner's reservation unexpectedly consumed: %d", got)
	}
	if got := manager.Snapshot(); got.ChargedBytes != 100 || got.Outstanding != 0 {
		t.Fatalf("parent accounting after borrow: %+v", got)
	}
}

func TestSubpoolReservedOwnersReceiveConfiguredShare(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "media", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 60},
		{Name: "exports", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 40},
	}, true); err != nil {
		t.Fatal(err)
	}
	media, err := manager.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	exports, err := manager.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)

	mediaResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return media.AcquireAtLeast(context.Background(), 60, 60)
	})
	exportsResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return exports.AcquireAtLeast(context.Background(), 40, 40)
	})
	waitFor(t, func() bool { return manager.Snapshot().Outstanding == 2 })
	mediaGrant := receiveSubpool(t, mediaResult)
	exportsGrant := receiveSubpool(t, exportsResult)
	if mediaGrant.err != nil || exportsGrant.err != nil ||
		mediaGrant.grant == nil || exportsGrant.grant == nil ||
		mediaGrant.grant.Size() != 60 || exportsGrant.grant.Size() != 40 {
		t.Fatalf("reserved shares: media=%+v exports=%+v", mediaGrant, exportsGrant)
	}
	if err := mediaGrant.grant.Settle(60); err != nil {
		t.Fatal(err)
	}
	if err := exportsGrant.grant.Settle(40); err != nil {
		t.Fatal(err)
	}
}

func TestSubpoolLendingSharesUnreservedParentHeadroom(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{{
		Name: "media", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 60,
	}}, true); err != nil {
		t.Fatal(err)
	}
	media, err := manager.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	if err := manager.budget.parent.Reconfigure(parent); err != nil {
		t.Fatal(err)
	}
	drain, err := manager.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := drain.Settle(100); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mediaResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return media.AcquireAtLeast(ctx, 100, 60)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	globalResult := startParentAcquire(func() (*TieredGrant, error) {
		return manager.AcquireAtLeast(ctx, 100, 40)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })

	c.advance(time.Second)
	if err := manager.budget.parent.Reconfigure(parent); err != nil {
		t.Fatal(err)
	}
	mediaGrant := receiveSubpool(t, mediaResult)
	globalGrant := receiveParent(t, globalResult)
	if mediaGrant.err != nil || mediaGrant.grant == nil || mediaGrant.grant.Size() != 60 ||
		globalGrant.err != nil || globalGrant.grant == nil || globalGrant.grant.Size() != 40 {
		t.Fatalf("reserved and unreserved shares: media=%+v global=%+v", mediaGrant, globalGrant)
	}
	if err := mediaGrant.grant.Settle(60); err != nil {
		t.Fatal(err)
	}
	if err := globalGrant.grant.Settle(40); err != nil {
		t.Fatal(err)
	}
}

func TestReservedWaiterWithoutGrantRoomLeavesGlobalReady(t *testing.T) {
	policy := Policy{Rate: 1000, Burst: 1000}
	m, clock := makeSubpoolManager(t, policy, 8, 5)
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "busy", Policy: policy},
		{Name: "idle", Policy: policy},
		{Name: "owner", Policy: policy, ReservedRateBytesPerSecond: policy.Rate},
	}, true); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	acquire := func(pool *Subpool) *SubpoolGrant {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		grant, err := pool.Acquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = grant.Settle(0) })
		return grant
	}
	busy, err := m.Select("busy")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	borrowed := acquire(busy)
	_ = acquire(busy)
	_ = acquire(owner)
	before := m.LiveSubpoolSnapshots()[2]

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := startSubpoolAcquire(func() (*SubpoolGrant, error) { return owner.Acquire(ctx, 1) })
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	ctxGlobal, cancelGlobal := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancelGlobal()
	global, err := m.Acquire(ctxGlobal, 1)
	if err != nil {
		t.Fatalf("grant-blocked owner stalled Global's protected slot: %v", err)
	}
	defer func() { _ = global.Settle(0) }()
	blocked := m.LiveSubpoolSnapshots()[2]
	if blocked.ReservedDemandReadyEvents != before.ReservedDemandReadyEvents || blocked.LastShareReduction != before.LastShareReduction {
		t.Fatalf("grant-blocked owner published readiness: before=%+v blocked=%+v", before, blocked)
	}
	if err := borrowed.Settle(1); err != nil {
		t.Fatal(err)
	}
	result := receiveSubpool(t, queued)
	if result.err != nil || result.grant == nil {
		t.Fatalf("owner failed to resume after a lane opened: %+v", result)
	}
	defer func() { _ = result.grant.Settle(0) }()
	ready := m.LiveSubpoolSnapshots()[2]
	if ready.ReservedDemandReadyEvents != before.ReservedDemandReadyEvents+1 || ready.LastShareReductionBytesPerSecond != policy.Rate {
		t.Fatalf("newly usable grant lane did not record owner readiness and share reduction: %+v", ready)
	}
}

func TestFullReservationHandoffPausesAndWakesBestEffort(t *testing.T) {
	policy := Policy{Rate: 1_000_000, Burst: MaxChunk}
	m, clock := makeSubpoolManager(t, policy, 8, 8)
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "owner", Policy: policy, ReservedRateBytesPerSecond: policy.Rate},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	grant, err := owner.Acquire(t.Context(), MaxChunk/2)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(grant.Size()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	borrow := startParentAcquire(func() (*TieredGrant, error) { return m.Acquire(ctx, 1) })
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	if snap := m.Snapshot(); snap.AvailableBytes == 0 || snap.Outstanding != 0 {
		t.Fatalf("handoff pause was not isolated from physical capacity: %+v", snap)
	}
	clock.advance(20 * time.Millisecond)
	result := receiveParent(t, borrow)
	if result.err != nil || result.grant == nil {
		t.Fatalf("idle owner did not reopen the excess share without a new scheduler event: %+v", result)
	}
	if err := result.grant.Settle(1); err != nil {
		t.Fatal(err)
	}
}

func TestSettledHandoffCreditSurvivesOwnerQueueTime(t *testing.T) {
	policy := Policy{Rate: 100_000, Burst: MaxChunk}
	m, clock := makeSubpoolManager(t, policy, 8, 8)
	err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "owner", Policy: policy, ReservedRateBytesPerSecond: 60_000},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	a := m.budget.arbiter
	a.parent.mu.Lock()
	defer a.parent.mu.Unlock()
	owner := a.queueForLocked("owner")
	a.noteHandoffLocked("owner", clock.read(), 600) // 10 ms of settled service
	a.refreshBestEffortLocked()
	clock.advance(time.Millisecond)
	owner.waiting = 1
	a.refreshBestEffortLocked()
	clock.advance(time.Second)
	owner.waiting = 0
	a.refreshBestEffortLocked()
	if a.pricingRate != 40_000 {
		t.Fatalf("owner lost paid handoff credit while waiting: Global got %d bytes/s", a.pricingRate)
	}
	clock.advance(9 * time.Millisecond)
	a.refreshBestEffortLocked()
	if a.pricingRate != policy.Rate {
		t.Fatalf("idle owner kept the handoff longer than its remaining credit: Global got %d bytes/s", a.pricingRate)
	}
}

func TestSparseReservedWritesLeaveRoomToBorrow(t *testing.T) {
	policy := Policy{Rate: 1_000_000, Burst: MaxChunk}
	m, clock := makeSubpoolManager(t, policy, 8, 8)
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "owner", Policy: policy, ReservedRateBytesPerSecond: policy.Rate},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	for _, used := range []int64{0, 1, 1, 1} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		grant, err := owner.Acquire(ctx, MaxChunk/2)
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Settle(used); err != nil {
			t.Fatal(err)
		}
		clock.advance(5 * time.Millisecond)
		borrowed, err := m.Acquire(ctx, 1)
		if err != nil {
			t.Fatalf("settling %d bytes kept the excess share paused: %v", used, err)
		}
		if err := borrowed.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReturningBestEffortShareRepricesSettledAndHeldService(t *testing.T) {
	policy := Policy{Rate: 100000, Burst: 65536}
	m, _ := makeSubpoolManager(t, policy, 8, 8)
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "ready", Policy: policy, ReservedRateBytesPerSecond: 50000},
		{Name: "idle", Policy: policy, ReservedRateBytesPerSecond: 49999},
	}, true); err != nil {
		t.Fatal(err)
	}
	a := m.budget.arbiter
	b := a.parent
	b.mu.Lock()
	defer b.mu.Unlock()
	ready, idle := a.queueForLocked("ready"), a.queueForLocked("idle")
	ready.waiting, idle.waiting = 1, 1
	a.refreshBestEffortLocked()
	global := &waiter{source: globalParentSource, priority: true, priorityKey: bestEffortParentSource, priorityRate: 1}
	b.reservePriority(global, 7000)
	b.settlePriority(b.issueGrant(global, 7000, ""), 7000)
	b.reservePriority(global, 3000)
	held := b.issueGrant(global, 3000, "")
	owner := &waiter{source: "ready", priority: true, priorityKey: "ready", priorityRate: 50000}
	b.reservePriority(owner, 50000)
	b.settlePriority(b.issueGrant(owner, 50000, ""), 50000)
	owner.elem = b.priorityTiny.PushBack(owner)
	global.elem = b.priorityTiny.PushBack(global)
	defer b.priorityTiny.Init()
	if got := b.selected(); got != owner.elem {
		t.Fatal("Global should wait while its share is only 1 B/s")
	}
	idle.waiting = 0
	a.refreshBestEffortLocked()
	if got := b.selected(); got != global.elem {
		t.Fatal("Global remained behind the ready owner after the idle share became available")
	}
	b.settlePriority(held, 1500)
	if got := b.selected(); got != global.elem {
		t.Fatal("a pre-change grant settlement restored stale debt")
	}
}

func TestSubpoolPriorityStateStaysBoundedAcrossPoolChurn(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	for i := range 40 {
		name := fmt.Sprintf("pool%d", i)
		if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{{
			Name: name, Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 10,
		}}, true); err != nil {
			t.Fatal(err)
		}
		c.advance(time.Second)
		pool, err := manager.Select(name)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := pool.Acquire(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Settle(1); err != nil {
			t.Fatal(err)
		}
		manager.budget.parent.mu.Lock()
		prioritySources := len(manager.budget.parent.priorityService)
		manager.budget.parent.mu.Unlock()
		if prioritySources > 1 {
			t.Fatalf("priority source state grew to %d after %d pool publications", prioritySources, i+1)
		}
	}
}

func TestSubpoolLendingReclaimsNextGrantWithoutRevokingBlockedBorrower(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 4)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 100},
		{Name: "borrower-a", Policy: Policy{Rate: 200, Burst: 200}},
		{Name: "borrower-b", Policy: Policy{Rate: 200, Burst: 200}},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, _ := manager.Select("owner")
	borrower, _ := manager.Select("borrower-a")
	otherBorrower, _ := manager.Select("borrower-b")
	c.advance(time.Second)

	inFlight, err := borrower.AcquireAtLeast(context.Background(), 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	blockedBorrower := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return otherBorrower.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool {
		queued, _ := manager.budget.arbiter.queueStats()
		return otherBorrower.Snapshot().Outstanding == 1 && queued == 0 &&
			manager.Snapshot().Waiters == 1
	})
	ownerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })

	refillSubpoolParent(t, manager, c, parent, time.Second)
	reclaimed := receiveSubpool(t, ownerResult)
	if reclaimed.err != nil || reclaimed.grant == nil || reclaimed.grant.Size() != 100 {
		t.Fatalf("owner did not reclaim its share: %+v", reclaimed)
	}
	if got := manager.Snapshot(); got.Outstanding != 2 {
		t.Fatalf("reclaim revoked or lost a live grant: %+v", got)
	}
	if err := reclaimed.grant.Settle(100); err != nil {
		t.Fatal(err)
	}

	refillSubpoolParent(t, manager, c, parent, time.Second)
	borrowed := receiveSubpool(t, blockedBorrower)
	if borrowed.err != nil || borrowed.grant == nil || borrowed.grant.Size() != 100 {
		t.Fatalf("borrower did not resume after reclaim: %+v", borrowed)
	}
	if err := inFlight.Settle(100); err != nil {
		t.Fatal(err)
	}
	if err := borrowed.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	if got := manager.Snapshot(); got.Outstanding != 0 || got.ChargedBytes != 300 {
		t.Fatalf("settlement accounting: %+v", got)
	}
}

func TestSubpoolLendingKeepsLaneForReturningOwnerWithReservedBorrowers(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 6, 5)
	if err := m.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "a", Policy: parent, ReservedRateBytesPerSecond: 30},
		{Name: "b", Policy: parent, ReservedRateBytesPerSecond: 30},
		{Name: "returning", Policy: parent, ReservedRateBytesPerSecond: 40},
	}, true); err != nil {
		t.Fatal(err)
	}
	a, _ := m.Select("a")
	b, _ := m.Select("b")
	owner, _ := m.Select("returning")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.advance(time.Second)
	for _, pool := range []*Subpool{a, a, b} {
		grant, err := pool.Acquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = grant.Settle(1) }()
	}
	excess := startSubpoolAcquire(func() (*SubpoolGrant, error) { return b.Acquire(ctx, 1) })
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	grant, err := owner.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("returning owner blocked by reserved borrowers: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if got := receiveSubpool(t, excess); !errors.Is(got.err, context.Canceled) {
		if got.grant != nil {
			_ = got.grant.Settle(0)
		}
		t.Fatalf("additional excess was not held: %+v", got)
	}
}

func TestSubpoolLendingReclaimsRateWithoutRevokingBorrowersPaidCredit(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 3)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: Policy{Rate: 200, Burst: 100}, ReservedRateBytesPerSecond: 100},
		{Name: "borrower", Policy: Policy{Rate: 200, Burst: 200}},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, _ := manager.Select("owner")
	borrower, _ := manager.Select("borrower")
	c.advance(time.Second)
	initial, err := owner.AcquireAtLeast(context.Background(), 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Settle(100); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	borrowerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return borrower.AcquireAtLeast(ctx, 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	refillSubpoolParent(t, manager, c, parent, 500*time.Millisecond)
	waitFor(t, func() bool { return manager.Snapshot().ReservedBytes == 50 })

	ownerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(ctx, 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })
	refillSubpoolParent(t, manager, c, parent, 500*time.Millisecond)
	waitFor(t, func() bool { return manager.Snapshot().ReservedBytes == 100 })
	select {
	case got := <-borrowerResult:
		t.Fatalf("borrower received new credit before the returning owner: %+v", got)
	default:
	}
	// The returning owner gets all new credit; the 50 already paid to
	// the paused borrower is not revoked to satisfy its atomic grant.
	refillSubpoolParent(t, manager, c, parent, 500*time.Millisecond)
	reclaimed := receiveSubpool(t, ownerResult)
	if reclaimed.err != nil || reclaimed.grant == nil || reclaimed.grant.Size() != 100 {
		t.Fatalf("owner did not get the first usable grant: %+v", reclaimed)
	}
	if err := reclaimed.grant.Settle(100); err != nil {
		t.Fatal(err)
	}

	refillSubpoolParent(t, manager, c, parent, 500*time.Millisecond)
	resumed := receiveSubpool(t, borrowerResult)
	if resumed.err != nil || resumed.grant == nil || resumed.grant.Size() != 100 {
		t.Fatalf("borrower did not resume: %+v", resumed)
	}
	if err := resumed.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	if got := manager.Snapshot(); got.ChargedBytes != 300 || got.ReservedBytes != 0 || got.Outstanding != 0 {
		t.Fatalf("parent accounting after reclaim: %+v", got)
	}
	pools := manager.LiveSubpoolSnapshots()
	if len(pools) != 2 || pools[0].Name != "borrower" || pools[0].ReservedDemandReadyEvents != 0 ||
		pools[1].Name != "owner" || pools[1].ReservedDemandReadyEvents != 1 || pools[1].LastReservedDemandReady.IsZero() {
		t.Fatalf("readiness should be visible only for the returning owner: %+v", pools)
	}
	if !pools[0].LastShareReduction.IsZero() || pools[1].LastShareReduction.IsZero() || pools[1].LastShareReductionBytesPerSecond != 100 {
		t.Fatalf("the returning owner should remove 100 B/s of shared scheduling rate: %+v", pools)
	}
}

// Run with -benchtime=100x. The benchmark measures the time from submitting
// ready owner work to its first usable body-byte grant, not transport latency.
func TestReturningOwnerEntersByteQueueBeforeCallerResumes(t *testing.T) {
	parent := Policy{Rate: 100_000_000, Burst: MaxChunk}
	m, clock := makeSubpoolManager(t, parent, 8, 8)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := m.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "media", Policy: parent, ReservedRateBytesPerSecond: 60_000_000},
		{Name: "exports", Policy: Policy{Rate: parent.Rate, Burst: 2 * MaxChunk}, ReservedRateBytesPerSecond: 40_000_000},
	}, true); err != nil {
		t.Fatal(err)
	}
	media, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	exports, err := m.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	held, err := exports.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	borrower := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return exports.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
	})
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	child, err := media.class.budget.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	a := m.budget.arbiter
	req := &parentRequest{ctx: ctx, source: "media", want: MaxChunk, minimum: MaxChunk, ready: make(chan error, 1)}
	a.parent.mu.Lock()
	req.elem = a.queueForLocked(req.source).waiters.PushBack(req)
	a.queued++
	a.pumpLocked()
	element := a.parent.selected()
	var selected string
	if element != nil {
		selected = element.Value.(*waiter).source
	}
	a.parent.mu.Unlock()
	defer a.cancel(req)
	if err := <-req.ready; err != nil || selected != "media" {
		t.Fatalf("returning owner ready but missing from byte selection: selected %q, error %v", selected, err)
	}
	refillSubpoolParent(t, m, clock, parent, time.Millisecond)
	if err := a.start(req); err != nil {
		t.Fatal(err)
	}
	grant, err := a.parent.acquireEnrolled(ctx, MaxChunk, MaxChunk, false, req.source, false, "", 0, false, req.waiter, false)
	a.parentReturned(req.permit, err == nil)
	if err != nil {
		t.Fatalf("Exports obtained the next refill ahead of the returning owner: %v", err)
	}
	if err := errors.Join(grant.Settle(MaxChunk), child.Settle(MaxChunk), held.Settle(MaxChunk)); err != nil {
		t.Fatal(err)
	}
	a.release(req.permit)
	refillSubpoolParent(t, m, clock, parent, time.Millisecond)
	result := <-borrower
	if result.err != nil {
		t.Fatal(result.err)
	}
	if err := result.grant.Settle(MaxChunk); err != nil {
		t.Fatal(err)
	}
}

func TestSubpoolReclaimsFullReservationUnderSustainedDemand(t *testing.T) {
	const (
		mediaRate   = 60_000_000
		exportsRate = 40_000_000
		window      = 100 * time.Millisecond
		rateWindow  = 10 * time.Millisecond
		step        = 200 * time.Microsecond
		chunk       = int64(20_000)
	)
	parent := Policy{Rate: mediaRate + exportsRate, Burst: 1 << 20}
	child := Policy{Rate: parent.Rate, Burst: 786_432}
	var baselineFirst, baselineRecovery time.Duration
	for _, scenario := range []string{"no_prior_borrow", "settled_borrow", "blocked_borrow"} {
		t.Run(scenario, func(t *testing.T) {
			manager, c := makeSubpoolManager(t, parent, 16, 16)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
				{Name: "media", Policy: child, ReservedRateBytesPerSecond: mediaRate},
				{Name: "exports", Policy: child, ReservedRateBytesPerSecond: exportsRate},
			}, true); err != nil {
				t.Fatal(err)
			}
			media, err := manager.Select("media")
			if err != nil {
				t.Fatal(err)
			}
			exports, err := manager.Select("exports")
			if err != nil {
				t.Fatal(err)
			}
			c.advance(time.Second)
			for remaining := parent.Burst; remaining > 0; remaining -= MaxChunk {
				drain, err := manager.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
				if err != nil {
					t.Fatal(err)
				}
				if err := drain.Settle(MaxChunk); err != nil {
					t.Fatal(err)
				}
			}
			var borrowed *SubpoolGrant
			var warmedBytes int64
			if scenario != "no_prior_borrow" {
				const warmSteps = 5
				for tick := range warmSteps {
					refillSubpoolParent(t, manager, c, parent, step)
					grant, err := exports.AcquireAtLeast(ctx, chunk, chunk)
					if err != nil {
						t.Fatal(err)
					}
					warmedBytes += grant.Size()
					if tick == warmSteps-1 && scenario == "blocked_borrow" {
						borrowed = grant
					} else if err := grant.Settle(chunk); err != nil {
						t.Fatal(err)
					}
				}
				// The parent burst was empty: this was new rate credit,
				// not a one-off grant from previously accumulated tokens.
				reserved := exportsRate * int64(warmSteps*step) / int64(time.Second)
				if warmedBytes <= reserved {
					t.Fatalf("Exports obtained %d bytes before cutover, want excess over its %d reserved bytes", warmedBytes, reserved)
				}
			}
			excess := startParentAcquire(func() (*TieredGrant, error) {
				return manager.AcquireAtLeast(ctx, chunk, chunk)
			})
			waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
			queue := func(pool *Subpool) <-chan subpoolAcquireResult {
				return startSubpoolAcquire(func() (*SubpoolGrant, error) {
					return pool.AcquireAtLeast(ctx, chunk, chunk)
				})
			}
			// Keep a second ready acquisition per source so that granting one
			// does not temporarily make its reservation idle.
			var mediaReady, exportsReady [2]<-chan subpoolAcquireResult
			for i := range exportsReady {
				exportsReady[i] = queue(exports)
				waitFor(t, func() bool { return manager.Snapshot().Waiters == 2+i })
			}
			for i := range mediaReady {
				mediaReady[i] = queue(media)
				waitFor(t, func() bool { return manager.Snapshot().Waiters == 4+i })
			}
			firstMedia := -1
			var mediaBytes, exportsBytes, lastMediaBytes int64
			var recovery time.Duration
			for tick := range int(window / step) {
				refillSubpoolParent(t, manager, c, parent, step)
				var result subpoolAcquireResult
				var pool *Subpool
				var ready *[2]<-chan subpoolAcquireResult
				select {
				case result = <-mediaReady[0]:
					pool, ready = media, &mediaReady
					mediaBytes += chunk
					if firstMedia == -1 {
						firstMedia = tick
					}
				case result = <-exportsReady[0]:
					pool, ready = exports, &exportsReady
					exportsBytes += chunk
				case extra := <-excess:
					t.Fatalf("direct-global work received competing excess during full reservation demand: %+v", extra)
				case <-time.After(time.Second):
					t.Fatalf("tick %d stalled: parent=%+v", tick, manager.Snapshot())
				}
				if result.err != nil {
					t.Fatal(result.err)
				}
				if err := result.grant.Settle(chunk); err != nil {
					t.Fatal(err)
				}
				ready[0], ready[1] = ready[1], queue(pool)
				waitFor(t, func() bool { return manager.Snapshot().Waiters == 5 })
				elapsed := time.Duration(tick+1) * step
				reservedExports := exportsRate * int64(elapsed) / int64(time.Second)
				if exportsBytes > reservedExports+2*chunk {
					t.Fatalf("Exports still received excess after owner became ready: at %v got %d new bytes, reservation allows %d plus two quanta",
						elapsed, exportsBytes, reservedExports)
				}
				if elapsed%rateWindow == 0 {
					target := mediaRate * int64(rateWindow) / int64(time.Second)
					got := mediaBytes - lastMediaBytes
					lastMediaBytes = mediaBytes
					if got < target-2*chunk || got > target+2*chunk {
						// Measure the beginning of the final run of conforming windows.
						recovery = 0
					} else if recovery == 0 {
						recovery = elapsed
					}
				}
			}
			if firstMedia < 0 || firstMedia > 1 {
				t.Fatalf("no usable Media grant in the first two refills: first tick %d", firstMedia)
			}
			first := time.Duration(firstMedia+1) * step
			if recovery == 0 || recovery > 2*rateWindow {
				t.Fatalf("Media did not return to and maintain its reserved rate within %v: recovery=%v", 2*rateWindow, recovery)
			}
			if scenario == "no_prior_borrow" {
				baselineFirst, baselineRecovery = first, recovery
			} else if first > baselineFirst+step || recovery > baselineRecovery+rateWindow {
				t.Fatalf("recovery lagged baseline: first=%v (baseline %v), rate=%v (baseline %v)", first, baselineFirst, recovery, baselineRecovery)
			}
			t.Logf("warmup Exports=%d bytes; first usable owner grant=%v; reserved rate confirmed=%v; no excess beyond two scheduling quanta from first refill (%v) through %v",
				warmedBytes, first, recovery, step, window)
			if scenario == "blocked_borrow" {
				if got := manager.Snapshot().Outstanding; got != 1 {
					t.Fatalf("outstanding borrower authorization = %d, want 1", got)
				}
				if err := borrowed.Settle(chunk); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			if got := receiveParent(t, excess); !errors.Is(got.err, context.Canceled) {
				t.Fatalf("direct-global waiter did not cancel cleanly: %+v", got)
			}
			for _, ch := range append(mediaReady[:], exportsReady[:]...) {
				if got := receiveSubpool(t, ch); !errors.Is(got.err, context.Canceled) {
					t.Fatalf("named waiter did not cancel cleanly: %+v", got)
				}
			}
			// Permit the initial borrowed grant and two scheduling quanta
			// of skew, but require exact parent/child conservation.
			tolerance := uint64(MaxChunk + 2*chunk)
			if m, e, p := media.Snapshot().ChargedBytes, exports.Snapshot().ChargedBytes, manager.Snapshot().ChargedBytes; m < 6_000_000-tolerance ||
				m > 6_000_000+tolerance || m+e != 10_000_000+uint64(warmedBytes) || p != 10_000_000+uint64(parent.Burst+warmedBytes) {
				t.Fatalf("100ms settled bytes including warm-up: media=%d exports=%d parent=%d", m, e, p)
			}
		})
	}
}

func BenchmarkSubpoolReclaimFirstGrant(b *testing.B) {
	parent := Policy{Rate: 100_000_000, Burst: 1 << 20}
	child := Policy{Rate: parent.Rate, Burst: 786_432}
	policies := []SubpoolPolicy{
		{Name: "media", Policy: child, ReservedRateBytesPerSecond: 60_000_000},
		{Name: "exports", Policy: child, ReservedRateBytesPerSecond: 40_000_000},
	}
	for _, blocked := range []bool{false, true} {
		b.Run(fmt.Sprintf("blocked_borrower=%t", blocked), func(b *testing.B) {
			// Keep the sample bounded even if the benchmark runner calibrates N.
			samples := make([]time.Duration, 0, 1000)
			for i := 0; b.Loop(); i++ {
				manager, err := NewSubpoolManager(parent, 32, 32)
				if err != nil {
					b.Fatal(err)
				}
				if err := manager.ConfigureWithLending(parent, policies, true); err != nil {
					b.Fatal(err)
				}
				media, err := manager.Select("media")
				if err != nil {
					b.Fatal(err)
				}
				exports, err := manager.Select("exports")
				if err != nil {
					b.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				// Consume the burst. The last Exports authorization models
				// already-started I/O and remains outstanding in the blocked case.
				for range parent.Burst/MaxChunk - 1 {
					grant, err := exports.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
					if err != nil {
						b.Fatal(err)
					}
					if err := grant.Settle(MaxChunk); err != nil {
						b.Fatal(err)
					}
				}
				borrowed, err := exports.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
				if err != nil {
					b.Fatal(err)
				}
				if !blocked {
					if err := borrowed.Settle(MaxChunk); err != nil {
						b.Fatal(err)
					}
				}
				for manager.Snapshot().AvailableBytes >= MaxChunk {
					drain, err := manager.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
					if err != nil {
						b.Fatal(err)
					}
					if err := drain.Settle(MaxChunk); err != nil {
						b.Fatal(err)
					}
				}
				ownerCtx, ownerCancel := context.WithTimeout(context.Background(), time.Second)
				started := time.Now()
				grant, err := media.AcquireAtLeast(ownerCtx, MaxChunk, MaxChunk)
				elapsed := time.Since(started)
				ownerCancel()
				if err != nil {
					b.Fatalf("owner acquisition after %s: %v; parent=%+v media=%+v", elapsed, err, manager.Snapshot(), media.Snapshot())
				}
				if i < cap(samples) {
					samples = append(samples, elapsed)
				}
				if err := grant.Settle(MaxChunk); err != nil {
					b.Fatal(err)
				}
				if blocked {
					if got := manager.Snapshot().Outstanding; got != 1 {
						b.Fatalf("blocked grant did not remain outstanding: %d", got)
					}
					if err := borrowed.Settle(MaxChunk); err != nil {
						b.Fatal(err)
					}
				}
				cancel()
				manager.Close()
			}
			slices.Sort(samples)
			p99 := samples[(99*len(samples)+99)/100-1]
			b.ReportMetric(float64(p99)/float64(time.Millisecond), "p99_first_grant_ms")
			if len(samples) >= 100 && p99 > 100*time.Millisecond {
				b.Errorf("p99 first usable grant = %s; reference target is 100ms", p99)
			}
		})
	}
}

func TestSubpoolLendingTransferContinuesAfterReclaim(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 3)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 100},
		{Name: "borrower", Policy: Policy{Rate: 200, Burst: 200}},
	}, true); err != nil {
		t.Fatal(err)
	}
	owner, _ := manager.Select("owner")
	borrower, _ := manager.Select("borrower")
	c.advance(time.Second)
	slot, err := borrower.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()

	first, err := slot.Acquire(context.Background(), 80)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Settle(80); err != nil {
		t.Fatal(err)
	}
	firstContinuation := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return slot.Acquire(context.Background(), 80)
	})
	partial := receiveSubpool(t, firstContinuation)
	if partial.err != nil || partial.grant == nil || partial.grant.Size() != 20 {
		t.Fatalf("same transfer did not use remaining parent credit: %+v", partial)
	}
	if err := partial.grant.Settle(20); err != nil {
		t.Fatal(err)
	}
	nextBorrower := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return slot.Acquire(context.Background(), 80)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	ownerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })

	refillSubpoolParent(t, manager, c, parent, time.Second)
	ownerGrant := receiveSubpool(t, ownerResult)
	if ownerGrant.err != nil || ownerGrant.grant == nil {
		t.Fatalf("owner reclaim: %+v", ownerGrant)
	}
	if err := ownerGrant.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	refillSubpoolParent(t, manager, c, parent, time.Second)
	continued := receiveSubpool(t, nextBorrower)
	if continued.err != nil || continued.grant == nil || continued.grant.Size() != 80 {
		t.Fatalf("same transfer did not continue: %+v", continued)
	}
	if err := continued.grant.Settle(80); err != nil {
		t.Fatal(err)
	}
}

func TestSubpoolLendingDisabledKeepsHardCapQueueOrder(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	if err := manager.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "borrower", Policy: Policy{Rate: 100, Burst: 100}},
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 100},
	}, false); err != nil {
		t.Fatal(err)
	}
	borrower, _ := manager.Select("borrower")
	owner, _ := manager.Select("owner")
	consume, err := manager.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := consume.Settle(100); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	consume, err = manager.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := consume.Settle(100); err != nil {
		t.Fatal(err)
	}
	borrowerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return borrower.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	ownerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })

	refillSubpoolParent(t, manager, c, parent, time.Second)
	first := receiveSubpool(t, borrowerResult)
	if first.err != nil || first.grant == nil {
		t.Fatalf("disabled lending changed hard-cap order: %+v", first)
	}
	if err := first.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	refillSubpoolParent(t, manager, c, parent, time.Second)
	second := receiveSubpool(t, ownerResult)
	if second.err != nil || second.grant == nil {
		t.Fatalf("owner hard-cap grant: %+v", second)
	}
	if err := second.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
}

func TestSubpoolDisablingLendingDemotesUnstartedOwnerRequest(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 8)
	children := []SubpoolPolicy{
		{Name: "borrower", Policy: Policy{Rate: 200, Burst: 200}},
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 100},
	}
	if err := manager.ConfigureWithLending(parent, children, true); err != nil {
		t.Fatal(err)
	}
	consume, err := manager.Acquire(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := consume.Settle(100); err != nil {
		t.Fatal(err)
	}
	borrower, _ := manager.Select("borrower")
	owner, _ := manager.Select("owner")
	c.advance(time.Second)
	inFlight, err := borrower.AcquireAtLeast(context.Background(), 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	ownerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	borrowerResult := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return borrower.AcquireAtLeast(context.Background(), 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 2 })

	candidate, err := manager.PrepareConfigurationWithLending(parent, children, false)
	if err != nil {
		t.Fatal(err)
	}
	candidate.CommitWith(func() {
		slot, err := manager.ReserveTransfer()
		if err != nil {
			t.Fatalf("lending-only publication fenced direct-global admission: %v", err)
		}
		slot.Release()
	})
	candidate.Release()
	refillSubpoolParent(t, manager, c, parent, time.Second)
	first := receiveSubpool(t, borrowerResult)
	if first.err != nil || first.grant == nil {
		t.Fatalf("disabled-lending borrower did not progress: %+v", first)
	}
	if err := first.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	refillSubpoolParent(t, manager, c, parent, time.Second)
	second := receiveSubpool(t, ownerResult)
	if second.err != nil || second.grant == nil {
		t.Fatalf("owner request was not demoted after disable: %+v", second)
	}
	if err := second.grant.Settle(100); err != nil {
		t.Fatal(err)
	}
	if err := inFlight.Settle(100); err != nil {
		t.Fatal(err)
	}
	if err := inFlight.Settle(100); !errors.Is(err, ErrSettled) {
		t.Fatalf("borrowed grant settled more than once: %v", err)
	}
	if got := manager.Snapshot(); got.ChargedBytes != 400 || got.Outstanding != 0 {
		t.Fatalf("rollback lost or duplicated authorization: %+v", got)
	}
}

func TestReservedOwnerAdmittedWhenGlobalHoldsAllSharedTransfers(t *testing.T) {
	parent := Policy{Rate: 10_000, Burst: MaxChunk}
	m, err := NewSubpoolManager(parent, MaxWaiters, MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "owner", Policy: parent, ReservedRateBytesPerSecond: parent.Rate},
	}, true); err != nil {
		t.Fatal(err)
	}
	for i := range MaxTieredTransferSlots - 1 {
		slot, err := m.ReserveTransfer()
		if err != nil {
			t.Fatalf("shared slot %d: %v", i, err)
		}
		defer slot.Release()
	}
	if _, err := m.ReserveTransfer(); !errors.Is(err, ErrQueueFull) || FailureTier(err) != "parent" {
		t.Fatalf("shared source crossed owner boundary: %v", err)
	}
	if got := m.Snapshot().Outstanding; got != 0 {
		t.Fatalf("fixture held %d byte grants, want zero", got)
	}
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		slot, err := owner.ReserveTransfer()
		if err != nil {
			t.Fatalf("returning owner refused: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		grant, err := slot.Acquire(ctx, 1)
		cancel()
		if err != nil {
			slot.Release()
			t.Fatalf("returning owner could not obtain credit: %v", err)
		}
		if err := grant.Settle(1); err != nil {
			t.Error(err)
		}
		slot.Release()
	}
}

func TestDormantReservationLeavesAllSharedSlotsAvailable(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	m, _ := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	policies := []SubpoolPolicy{{Name: "owner", Policy: parent, ReservedRateBytesPerSecond: parent.Rate}}
	if err := m.ConfigureWithLending(parent, policies, false); err != nil {
		t.Fatal(err)
	}
	shared := make([]*TieredTransferSlot, 0, MaxWaiters)
	for i := range MaxWaiters {
		slot, err := m.ReserveTransfer()
		if err != nil {
			t.Fatalf("dormant reservation refused shared slot %d: %v", i+1, err)
		}
		defer slot.Release()
		shared = append(shared, slot)
	}

	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := owner.ReserveTransfer()
	if err != nil {
		t.Fatalf("named sibling refused despite idle child and parent credit: %v", err)
	}
	sibling.Release()
	if err := m.ConfigureWithLending(parent, policies, true); err != nil {
		t.Fatal(err)
	}
	slot, err := owner.ReserveTransfer()
	if err != nil {
		t.Fatalf("owner refused after reenabling lending with full shared admission: %v", err)
	}
	defer slot.Release()
	if err := m.ConfigureWithLending(parent, policies, false); err != nil {
		t.Fatal(err)
	}
	shared[0].Release()
	rejected := m.Snapshot().QueueRejected
	if extra, err := m.ReserveTransfer(); !errors.Is(err, ErrQueueFull) {
		if extra != nil {
			extra.Release()
		}
		t.Fatalf("off-switch granted new admission before excess drained: %v", err)
	}
	if got := m.Snapshot().QueueRejected; got != rejected+1 {
		t.Fatalf("parent saturation counted %d refusals, want 1", got-rejected)
	}
	slot.Release()
	replacement, err := m.ReserveTransfer()
	if err != nil {
		t.Fatalf("ordinary slot not restored after excess drained: %v", err)
	}
	replacement.Release()
}

func TestHardCapDirectTrafficGetsAdmissionWhenNamedSourcesFillParent(t *testing.T) {
	parent := Policy{Rate: 10_000, Burst: MaxChunk}
	m, c := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	var policies []SubpoolPolicy
	for i := range MaxWaiters/MaxClassWaiters + 1 {
		policies = append(policies, SubpoolPolicy{Name: fmt.Sprintf("pool%d", i), Policy: parent})
	}
	if err := m.ConfigureWithLending(parent, policies, false); err != nil {
		t.Fatal(err)
	}
	for _, policy := range policies[:len(policies)-1] {
		pool, err := m.Select(policy.Name)
		if err != nil {
			t.Fatal(err)
		}
		for range MaxClassWaiters {
			slot, err := pool.ReserveTransfer()
			if err != nil {
				t.Fatal(err)
			}
			defer slot.Release()
		}
	}
	sibling, err := m.Select(policies[len(policies)-1].Name)
	if err != nil {
		t.Fatal(err)
	}
	siblingSlot, err := sibling.ReserveTransfer()
	if err != nil {
		t.Fatalf("idle named sibling refused when other named sources filled parent: %v", err)
	}
	defer siblingSlot.Release()
	c.advance(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	siblingGrant, err := siblingSlot.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("idle named sibling could not obtain a grant: %v", err)
	}
	if err := siblingGrant.Settle(1); err != nil {
		t.Fatal(err)
	}
	slot, err := m.ReserveTransfer()
	if err != nil {
		t.Fatalf("direct-global source refused despite idle parent credit: %v", err)
	}
	defer slot.Release()
	grant, err := slot.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("direct-global grant refused: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
}

func TestPacingProtectsPhysicalGrantRoomUnderSaturation(t *testing.T) {
	t.Run("hard cap", func(t *testing.T) { testProtectedPhysicalGrantRoom(t, false) })
	t.Run("lending", func(t *testing.T) { testProtectedPhysicalGrantRoom(t, true) })
}

func testProtectedPhysicalGrantRoom(t *testing.T, lend bool) {
	t.Helper()
	parent := Policy{Rate: 100_000, Burst: MaxChunk}
	m, c := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	const busyPools = MaxOutstanding / MaxClassOutstanding
	policies := make([]SubpoolPolicy, busyPools+1)
	for i := range policies {
		policies[i] = SubpoolPolicy{Name: fmt.Sprintf("pool-%02d", i), Policy: parent}
	}
	const owner = "returning-owner"
	if lend {
		policies = append(policies, SubpoolPolicy{Name: owner, Policy: parent, ReservedRateBytesPerSecond: 20_000})
	}
	if err := m.ConfigureWithLending(parent, policies, lend); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	settle := func(g PacingGrant) {
		if err := g.Settle(1); err != nil {
			t.Error(err)
		}
	}
	saturated, err := m.Select(policies[busyPools-1].Name)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := saturated.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Release()
	for i := range busyPools {
		pool, err := m.Select(policies[i].Name)
		if err != nil {
			t.Fatal(err)
		}
		n := MaxClassOutstanding
		if i == busyPools-1 {
			n -= 2
			if lend {
				n--
			}
		}
		for range n {
			grant, err := pool.Acquire(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer settle(grant)
		}
	}
	if lend {
		grant, err := m.Acquire(ctx, 1)
		if err != nil {
			t.Fatalf("holding the direct-Global grant: %v", err)
		}
		defer settle(grant)
	}
	if got := m.Snapshot().Outstanding; got != MaxOutstanding-2 {
		t.Fatalf("parent has %d grants, want %d", got, MaxOutstanding-2)
	}
	blockCtx, stop := context.WithCancel(ctx)
	defer stop()
	blockResult := make(chan error, 1)
	go func() {
		g, err := blocked.Acquire(blockCtx, 1)
		if g != nil {
			_ = g.Settle(0)
		}
		blockResult <- err
	}()
	for m.Snapshot().Waiters == 0 {
		select {
		case err := <-blockResult:
			t.Fatalf("another busy-source grant consumed protected headroom: %v", err)
		case <-ctx.Done():
			t.Fatal("busy-source grant never queued")
		case <-time.After(time.Millisecond):
		}
	}
	idle, err := m.Select(policies[busyPools].Name)
	if err != nil {
		t.Fatal(err)
	}
	reservePeer := m.PacingReserveTransfer
	if lend {
		returning, err := m.Select(owner)
		if err != nil {
			t.Fatal(err)
		}
		reservePeer = returning.PacingReserveTransfer
	}
	for _, reserve := range []func() (PacingTransferSlot, error){idle.PacingReserveTransfer, reservePeer} {
		slot, err := reserve()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
		grant, err := slot.Acquire(ctx, 1)
		if err != nil {
			t.Fatalf("idle source could not obtain its first grant: %v", err)
		}
		defer settle(grant)
	}
	if got := m.Snapshot().Outstanding; got != MaxOutstanding {
		t.Fatalf("parent has %d grants, want %d", got, MaxOutstanding)
	}
	stop()
	if err := <-blockResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("busy-source wait ended with %v", err)
	}
}

func TestFirstHardCapPoolProtectsGrantRoomWhileFlatGrantsDrain(t *testing.T) {
	parent := Policy{Rate: 100_000, Burst: MaxChunk}
	m, c := makeSubpoolManager(t, parent, 4, 4)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	settle := func(g PacingGrant) {
		if err := g.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
	acquire := func(pacer PacingBudget) PacingGrant {
		t.Helper()
		g, err := pacer.PacingAcquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	defer settle(acquire(flat))
	defer settle(acquire(flat))
	defer settle(acquire(flat))
	fourth := acquire(flat)
	policies := []SubpoolPolicy{{Name: "media", Policy: parent}}
	pub, err := m.PrepareConfigurationWithLending(parent, policies, false)
	if pub != nil {
		pub.Release()
	}
	if !errors.Is(err, ErrGrantHeadroom) {
		t.Fatalf("activation without a free slot for the idle pool: %v", err)
	}
	settle(fourth)
	pub, err = m.PrepareConfigurationWithLending(parent, policies, false)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Release()
	pub.CommitWith(nil)
	media, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	defer settle(acquire(media))
	if got := m.Snapshot().Outstanding; got != 4 {
		t.Fatalf("parent has %d grants, want three flat and one Media", got)
	}
}

func TestActivationProtectsGrantRoomAcrossOutstandingFlatGrants(t *testing.T) {
	parent := Policy{Rate: 100_000, Burst: MaxChunk}
	m, c := makeSubpoolManager(t, parent, MaxWaiters, MaxOutstanding)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	grants := make([]PacingGrant, 0, MaxOutstanding)
	for range MaxOutstanding {
		grant, err := flat.PacingAcquire(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, grant)
	}
	defer func() {
		for _, grant := range grants {
			if grant != nil {
				_ = grant.Settle(1)
			}
		}
	}()
	policies := []SubpoolPolicy{
		{Name: "owner", Policy: parent, ReservedRateBytesPerSecond: parent.Rate},
		{Name: "best-effort", Policy: parent},
	}
	if err := m.ConfigureWithLending(parent, policies, true); !errors.Is(err, ErrGrantHeadroom) {
		t.Fatalf("immediate activation with all grants occupied: %v", err)
	}
	if publication, err := m.PrepareConfigurationWithLending(parent, policies, true); !errors.Is(err, ErrGrantHeadroom) {
		if publication != nil {
			publication.Release()
		}
		t.Fatalf("staged activation with all grants occupied: %v", err)
	}
	if m.LendingEnabled() || m.Snapshot().Outstanding != MaxOutstanding {
		t.Fatal("rejected activation changed live policy or invalidated old grants")
	}
	for i := range 2 {
		if err := grants[i].Settle(1); err != nil {
			t.Fatal(err)
		}
		grants[i] = nil
	}
	publication, err := m.PrepareConfigurationWithLending(parent, policies, true)
	if err != nil {
		t.Fatal(err)
	}
	defer publication.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if grant, err := flat.PacingAcquire(ctx, 1); !errors.Is(err, context.DeadlineExceeded) {
		if grant != nil {
			_ = grant.Settle(0)
		}
		cancel()
		t.Fatalf("admitted flat path reused the staged owner's grant slot: %v", err)
	}
	cancel()
	publication.CommitWith(nil)
	publication.Release()
	c.advance(time.Second)
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	sibling, err := m.Select("best-effort")
	if err != nil {
		t.Fatal(err)
	}
	siblingGrant, err := sibling.PacingAcquire(ctx, 1)
	if err != nil {
		t.Fatalf("best-effort pool could not use idle parent credit: %v", err)
	}
	defer func() {
		if err := siblingGrant.Settle(1); err != nil {
			t.Error(err)
		}
	}()
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	slot, err := owner.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	grant, err := slot.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("owner did not progress with all remaining old grants still outstanding: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedReservationChangePreservesLiveOwnerGrant(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 8, 3)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	acquire := func(pacer PacingBudget) PacingGrant {
		t.Helper()
		g, err := pacer.PacingAcquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	settle := func(g PacingGrant) {
		t.Helper()
		if err := g.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
	legacy := acquire(flat)
	defer settle(legacy)
	old := []SubpoolPolicy{
		{Name: "media", Policy: parent, ReservedRateBytesPerSecond: 100},
		{Name: "exports", Policy: parent},
	}
	if err := m.ConfigureWithLending(parent, old, true); err != nil {
		t.Fatal(err)
	}
	next := []SubpoolPolicy{
		{Name: "media", Policy: parent},
		{Name: "exports", Policy: parent, ReservedRateBytesPerSecond: 100},
	}
	p, err := m.PrepareConfigurationWithLending(parent, next, true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release()
	media, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	defer settle(acquire(media))
	p.CommitWith(nil)
	exports, err := m.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	defer settle(acquire(exports))
	if got := m.Snapshot().Outstanding; got != 3 {
		t.Fatalf("got %d outstanding grants, want legacy and both owners", got)
	}
}

func TestLendingRestoresGrantHeadroomWhenAnOwnerSettles(t *testing.T) {
	const limit = 4
	parent := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 8, limit)
	if err := m.ConfigureWithLending(parent, []SubpoolPolicy{
		{Name: "media", Policy: parent, ReservedRateBytesPerSecond: 60},
		{Name: "exports", Policy: parent, ReservedRateBytesPerSecond: 40},
	}, true); err != nil {
		t.Fatal(err)
	}
	media, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	exports, err := m.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c.advance(time.Second)
	acquire := func(pacer PacingBudget) PacingGrant {
		t.Helper()
		grant, err := pacer.PacingAcquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	settle := func(grant PacingGrant) {
		t.Helper()
		if err := grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
	for range limit - 2 {
		shared := acquire(m)
		defer settle(shared)
	}
	first := acquire(media)
	defer settle(acquire(exports))
	settle(first)

	wait, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if grant, err := exports.PacingAcquire(wait, 1); !errors.Is(err, context.DeadlineExceeded) {
		if grant != nil {
			_ = grant.Settle(0)
		}
		t.Fatalf("exports consumed the slot restored to media: %v", err)
	}
	returning := acquire(media)
	defer settle(returning)
	if got := m.Snapshot().Outstanding; got != limit {
		t.Fatalf("outstanding = %d, want %d", got, limit)
	}
}

func TestSubpoolLendingCancellationCloseAndValidation(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, c := makeSubpoolManager(t, parent, 8, 3)
	children := []SubpoolPolicy{
		{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 100},
		{Name: "borrower", Policy: Policy{Rate: 200, Burst: 200}},
	}
	for _, invalid := range [][]SubpoolPolicy{
		{{Name: "owner", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 101}},
		{
			{Name: "first", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 60},
			{Name: "second", Policy: Policy{Rate: 100, Burst: 100}, ReservedRateBytesPerSecond: 41},
		},
	} {
		if err := manager.ConfigureWithLending(parent, invalid, true); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid reservation accepted: %v", err)
		}
	}
	if manager.LendingEnabled() {
		t.Fatal("invalid publication changed lending mode")
	}
	if err := manager.ConfigureWithLending(parent, children, true); err != nil {
		t.Fatal(err)
	}
	owner, _ := manager.Select("owner")
	borrower, _ := manager.Select("borrower")
	c.advance(time.Second)
	inFlight, err := borrower.AcquireAtLeast(context.Background(), 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiting := startSubpoolAcquire(func() (*SubpoolGrant, error) {
		return owner.AcquireAtLeast(ctx, 100, 100)
	})
	waitFor(t, func() bool { return manager.Snapshot().Waiters == 1 })
	cancel()
	cancelled := receiveSubpool(t, waiting)
	if cancelled.grant != nil || !errors.Is(cancelled.err, context.Canceled) {
		t.Fatalf("owner cancellation: %+v", cancelled)
	}
	manager.Close()
	if err := inFlight.Settle(40); err != nil {
		t.Fatal(err)
	}
	if got := manager.Snapshot(); got.Outstanding != 0 || got.ChargedBytes != 40 || !got.Closed {
		t.Fatalf("close/accounting with lent grants: %+v", got)
	}
}

func TestSubpoolConfigureRejectsBurstLeaseAtomically(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	child := SubpoolPolicy{Name: "download", Policy: Policy{Rate: 10, Burst: 100}}
	m, _ := makeSubpoolManager(t, parent, 4, 4)
	if err := m.Configure(parent, []SubpoolPolicy{child}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select(child.Name)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := pool.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	err = m.Configure(Policy{Rate: 200, Burst: 100}, []SubpoolPolicy{{
		Name: child.Name, Policy: Policy{Rate: 20, Burst: 50},
	}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsafe child burst update = %v", err)
	}
	if _, err := m.PrepareConfiguration(Policy{Rate: 200, Burst: 100}, []SubpoolPolicy{{
		Name: child.Name, Policy: Policy{Rate: 20, Burst: 50},
	}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("prepared publication ignored the held child burst lease: %v", err)
	}
	if got := m.Snapshot().Policy; got != parent {
		t.Fatalf("failed publication changed parent policy: %+v", got)
	}
	if got := pool.Snapshot().Policy; got != child.Policy {
		t.Fatalf("failed publication changed child policy: %+v", got)
	}
}

func TestPacingPoolCloseRejectsNewWorkAndRetainsSettlement(t *testing.T) {
	ctx := context.Background()
	parent := Policy{Rate: 100, Burst: 100}
	child := SubpoolPolicy{Name: "media", Policy: Policy{Rate: 200, Burst: 200}}
	m, c := makeSubpoolManager(t, parent, 4, 4)
	if err := m.Configure(parent, []SubpoolPolicy{child}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select(child.Name)
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := pool.PacingProtectMinimumBurst(101); lease != nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("child accepted an atomic grant larger than the parent burst: %v, %v", lease, err)
	}
	c.advance(time.Second)
	slot, err := pool.PacingReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(slot.Release)
	grant, err := slot.AcquireAtLeast(ctx, 30, 30)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	if _, err := m.Select(child.Name); !errors.Is(err, ErrClosed) {
		t.Fatalf("select after shutdown = %v", err)
	}
	if err := m.Configure(parent, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("configure after shutdown = %v", err)
	}
	if _, err := m.PrepareConfiguration(parent, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("prepare after shutdown = %v", err)
	}
	for name, budget := range map[string]PacingBudget{"direct-global": m, "named": pool} {
		if got, err := budget.PacingAcquire(ctx, 1); got != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s acquire after shutdown = %v, %v", name, got, err)
		}
		if got, err := budget.PacingAcquireAtLeast(ctx, 1, 1); got != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s atomic acquire after shutdown = %v, %v", name, got, err)
		}
		if got, err := budget.PacingAcquireFramed(ctx, 1); got != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s framed acquire after shutdown = %v, %v", name, got, err)
		}
		if got, err := budget.PacingReserveTransfer(); got != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s reserve transfer after shutdown = %v, %v", name, got, err)
		}
		if got, err := budget.PacingProtectMinimumBurst(1); got != nil || !errors.Is(err, ErrClosed) {
			t.Errorf("%s burst protection after shutdown = %v, %v", name, got, err)
		}
	}
	if got, err := slot.Acquire(ctx, 1); got != nil || !errors.Is(err, ErrClosed) {
		t.Errorf("retained slot admitted new work after shutdown: %v, %v", got, err)
	}
	if err := grant.Settle(20); err != nil {
		t.Fatal(err)
	}
	if p, global := pool.Snapshot(), m.Snapshot(); p.ChargedBytes != 20 || global.ChargedBytes != 20 || global.Outstanding != 0 {
		t.Fatalf("outstanding grant did not settle on both closed budgets: child=%+v parent=%+v", p, global)
	}
}

func TestPreparedSubpoolConfigurationProtectsCandidateBurst(t *testing.T) {
	current := Policy{Rate: 100, Burst: 100}
	candidate := Policy{Rate: 100, Burst: 50}
	m, _ := makeSubpoolManager(t, current, 4, 4)
	if err := m.Configure(current, []SubpoolPolicy{{Name: "media", Policy: current}}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		prepared, err := m.PrepareConfiguration(candidate, []SubpoolPolicy{{Name: "media", Policy: candidate}})
		if err != nil {
			t.Fatal(err)
		}
		defer prepared.Release()
		if err := m.Configure(current, []SubpoolPolicy{{Name: "media", Policy: current}}); !errors.Is(err, ErrTransition) {
			t.Fatalf("immediate configuration bypassed prepared publication: %v", err)
		}
		if _, err := m.PrepareConfiguration(current, []SubpoolPolicy{{Name: "media", Policy: current}}); !errors.Is(err, ErrTransition) {
			t.Fatalf("second preparation bypassed held publication: %v", err)
		}
		if lease, err := m.ProtectMinimumBurst(80); !errors.Is(err, ErrInvalid) {
			if lease != nil {
				lease.Release()
			}
			t.Errorf("parent admitted a lease above the proposed burst: %v", err)
		}
		if lease, err := pool.ProtectMinimumBurst(80); !errors.Is(err, ErrInvalid) {
			if lease != nil {
				lease.Release()
			}
			t.Errorf("child admitted a lease above the proposed burst: %v", err)
		}
		lease, err := pool.ProtectMinimumBurst(50)
		if err != nil {
			t.Fatal(err)
		}
		if commit {
			prepared.CommitWith(func() {
				ctx := context.Background()
				// The new parent cap must not be usable directly before its
				// generation is visible. An existing child lease stays held.
				if grant, err := m.PacingAcquire(ctx, 1); grant != nil || !errors.Is(err, ErrTransition) {
					t.Errorf("direct acquisition crossed publication: %v, %v", grant, err)
				}
				if grant, err := m.PacingAcquireAtLeast(ctx, 1, 1); grant != nil || !errors.Is(err, ErrTransition) {
					t.Errorf("direct atomic acquisition crossed publication: %v, %v", grant, err)
				}
				if grant, err := m.PacingAcquireFramed(ctx, 1); grant != nil || !errors.Is(err, ErrTransition) {
					t.Errorf("direct framed acquisition crossed publication: %v, %v", grant, err)
				}
				if slot, err := m.PacingReserveTransfer(); slot != nil || !errors.Is(err, ErrTransition) {
					t.Errorf("direct transfer crossed publication: %v, %v", slot, err)
				}
				if lease, err := m.PacingProtectMinimumBurst(1); lease != nil || !errors.Is(err, ErrTransition) {
					t.Errorf("direct burst lease crossed publication: %v, %v", lease, err)
				}
			})
		}
		prepared.Release()
		lease.Release()
		if !commit {
			restored, err := pool.ProtectMinimumBurst(80)
			if err != nil {
				t.Fatalf("aborted publication left the child burst constrained: %v", err)
			}
			restored.Release()
		}
	}
	if got := pool.Snapshot().Policy; got != candidate {
		t.Fatalf("committed child policy = %+v, want %+v", got, candidate)
	}
}

func TestSubpoolReferencesAreBounded(t *testing.T) {
	policy := Policy{Rate: 1, Burst: 1}
	m, c := makeSubpoolManager(t, policy, 3, 3)
	if err := m.Configure(policy, []SubpoolPolicy{{Name: "bounded", Policy: policy}}); err != nil {
		t.Fatal(err)
	}

	pool, err := m.Select("bounded")
	if err != nil {
		t.Fatal(err)
	}
	leases := make([]*SubpoolBurstLease, MaxSubpoolReferences)
	for i := range leases {
		leases[i], err = pool.ProtectMinimumBurst(1)
		if err != nil {
			t.Fatalf("lease %d: %v", i, err)
		}
	}
	if _, err := pool.ProtectMinimumBurst(1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("reference overflow = %v", err)
	}
	slot, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatalf("first transfer blocked by unrelated references: %v", err)
	}
	c.advance(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	grant, err := slot.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("first transfer grant blocked by unrelated references: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
	slot.Release()
	for _, lease := range leases {
		lease.Release()
	}
	last, err := pool.ProtectMinimumBurst(1)
	if err != nil {
		t.Fatalf("references did not drain: %v", err)
	}
	last.Release()
}

func TestAdmittedTransfersShareOneReferencePerTransfer(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, policy, 9, 9)
	if err := m.Configure(policy, []SubpoolPolicy{{Name: "bulk", Policy: policy}}); err != nil {
		t.Fatal(err)
	}
	pool, err := m.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	first, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	for i := 0; i < MaxSubpoolReferences-2; i++ {
		lease, err := pool.ProtectMinimumBurst(1)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
	}
	c.advance(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	a, err := first.Acquire(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := second.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("second admitted slot raced for another reference: %v", err)
	}
	first.Release()
	if err := a.Settle(1); err != nil {
		t.Fatal(err)
	}
	if err := b.Settle(1); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot(); got.ChargedBytes != 2 || got.Outstanding != 0 {
		t.Fatalf("both slots did not settle independently: %+v", got)
	}
}

func TestSubpoolChildHardCapAndSharedParentWithDirectTraffic(t *testing.T) {
	parent := Policy{Rate: 1000, Burst: 100}
	m, c := makeSubpoolManager(t, parent, 8, 8)
	if err := m.Configure(parent, []SubpoolPolicy{
		{Name: "limited", Policy: Policy{Rate: 10, Burst: 10}},
		{Name: "alpha", Policy: Policy{Rate: 100, Burst: 100}},
		{Name: "beta", Policy: Policy{Rate: 100, Burst: 100}},
	}); err != nil {
		t.Fatal(err)
	}
	limited, err := m.Select("limited")
	if err != nil {
		t.Fatal(err)
	}
	alpha, err := m.Select("alpha")
	if err != nil {
		t.Fatal(err)
	}
	beta, err := m.Select("beta")
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)

	childGrant, err := limited.Acquire(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if childGrant.Size() != 10 {
		t.Fatalf("child grant = %d, want burst cap 10", childGrant.Size())
	}
	if err := childGrant.Settle(10); err != nil {
		t.Fatal(err)
	}
	c.advance(10 * time.Second)
	childGrant, err = limited.Acquire(context.Background(), 11)
	if err != nil {
		t.Fatal(err)
	}
	if childGrant.Size() != 10 {
		t.Fatalf("child exceeded its burst cap: grant=%d", childGrant.Size())
	}
	if err := childGrant.Settle(10); err != nil {
		t.Fatal(err)
	}

	c.advance(10 * time.Second)
	childGrant, err = alpha.Acquire(context.Background(), 70)
	if err != nil {
		t.Fatal(err)
	}
	if err := childGrant.Settle(70); err != nil {
		t.Fatal(err)
	}
	globalGrant, err := m.Acquire(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := globalGrant.Settle(30); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("aggregate parent available=%d, want exhausted", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if grant, err := beta.Acquire(ctx, 1); err == nil {
		if grant != nil {
			_ = grant.Settle(0)
		}
		t.Fatal("sibling class acquired beyond the aggregate parent cap")
	}
}

func TestPreparedSubpoolConfigurationDoesNotExposeCandidateMembership(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	child := Policy{Rate: 50, Burst: 50}
	m, _ := makeSubpoolManager(t, parent, 8, 8)
	if err := m.Configure(parent, []SubpoolPolicy{{Name: "old", Policy: child}}); err != nil {
		t.Fatal(err)
	}
	old, err := m.Select("old")
	if err != nil {
		t.Fatal(err)
	}
	slot, err := old.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()

	candidate, err := m.PrepareConfiguration(parent, []SubpoolPolicy{{Name: "new", Policy: child}})
	if err != nil {
		t.Fatal(err)
	}
	defer candidate.Release()
	if _, err := m.Select("new"); !errors.Is(err, ErrTransition) {
		t.Fatalf("candidate membership visible before publication: %v", err)
	}
	if _, err := m.PrepareConfiguration(parent, []SubpoolPolicy{{Name: "new", Policy: child}}); !errors.Is(err, ErrTransition) {
		t.Fatalf("same name was reserved twice: %v", err)
	}
	if _, err := old.ReserveTransfer(); !errors.Is(err, ErrTransition) {
		t.Fatalf("stale child acquired a new transfer while fenced: %v", err)
	}
	published := false
	candidate.CommitWith(func() {
		if _, err := m.Select("new"); !errors.Is(err, ErrTransition) {
			t.Fatalf("candidate membership visible before generation publish: %v", err)
		}
		published = true
	})
	if !published {
		t.Fatal("publication callback was not run")
	}
	if _, err := m.Select("new"); err != nil {
		t.Fatalf("published child not selectable: %v", err)
	}
	if _, err := old.ReserveTransfer(); !errors.Is(err, ErrClosed) {
		t.Fatalf("retired child allowed a fresh transfer: %v", err)
	}
}

func TestPreparedSubpoolTuningKeepsRetainedIdentitySelectable(t *testing.T) {
	parent := Policy{Rate: 100, Burst: 100}
	manager, _ := makeSubpoolManager(t, parent, 8, 8)
	initial := []SubpoolPolicy{{
		Name: "retained", Policy: Policy{Rate: 50, Burst: 50},
		ReservedRateBytesPerSecond: 10,
	}}
	if err := manager.ConfigureWithLending(parent, initial, false); err != nil {
		t.Fatal(err)
	}
	pool, err := manager.Select("retained")
	if err != nil {
		t.Fatal(err)
	}

	tuned := []SubpoolPolicy{{
		Name: "retained", Policy: Policy{Rate: 60, Burst: 60},
		ReservedRateBytesPerSecond: 20,
	}}
	candidate, err := manager.PrepareConfigurationWithLending(parent, tuned, true)
	if err != nil {
		t.Fatal(err)
	}
	defer candidate.Release()
	selected, err := manager.Select("retained")
	if err != nil || selected != pool {
		t.Fatalf("retained identity was fenced or replaced: %p %v", selected, err)
	}
	slot, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatalf("retained pool could not reserve during tuning: %v", err)
	}
	slot.Release()
	if manager.LendingEnabled() {
		t.Fatal("unpublished lending mode became visible")
	}
	candidate.CommitWith(nil)
	if !manager.LendingEnabled() {
		t.Fatal("published lending mode was not applied")
	}
	if selected, err := manager.Select("retained"); err != nil || selected != pool {
		t.Fatalf("tuning replaced retained identity: %p %v", selected, err)
	}
}

func TestPreparedSubpoolFirstEnableStartsFullWithoutRefillingLater(t *testing.T) {
	initial, enabled := Policy{Rate: 1, Burst: 64}, Policy{Rate: 1, Burst: 128}
	m, _ := makeSubpoolManager(t, initial, 8, 8)
	publish := func(policy Policy, active bool, callback func()) {
		t.Helper()
		prepared, err := m.PrepareConfiguration(policy, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer prepared.Release()
		prepared.SetEnabled(active)
		prepared.CommitWith(callback)
	}
	publish(enabled, true, nil)
	if available := m.Snapshot().AvailableBytes; available != enabled.Burst {
		t.Fatalf("first enable had %d of %d byte credit", available, enabled.Burst)
	}
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := flat.PacingAcquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
	publish(enabled, false, nil)
	publish(enabled, true, nil)
	if available := m.Snapshot().AvailableBytes; available != enabled.Burst-1 {
		t.Fatalf("reenable refilled parent credit: %d", available)
	}
}

func TestPreparedSubpoolContinuousParentTuningKeepsGlobalAdmission(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	m, _ := makeSubpoolManager(t, policy, 8, 8)
	children := []SubpoolPolicy{{Name: "retained", Policy: policy}}
	if err := m.Configure(policy, children); err != nil {
		t.Fatal(err)
	}
	next := Policy{Rate: 200, Burst: 100}
	prepared, err := m.PrepareConfiguration(next, children)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Release()
	prepared.KeepAdmissionOpen()
	prepared.CommitWith(func() {
		selected, err := m.SelectGlobal()
		if err != nil {
			t.Fatal(err)
		}
		slot, err := selected.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
		grant, err := slot.Acquire(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFlatHandlesJoinGlobalGrantQueueOnFirstPoolPublication(t *testing.T) {
	for _, lending := range []bool{false, true} {
		t.Run(fmt.Sprint(lending), func(t *testing.T) {
			policy := Policy{Rate: 1000, Burst: 100}
			m, _ := makeSubpoolManager(t, policy, 9, 9)
			flat, err := m.SelectGlobal()
			if err != nil {
				t.Fatal(err)
			}
			slot, err := flat.PacingReserveTransfer()
			if err != nil {
				t.Fatal(err)
			}
			defer slot.Release()
			old, err := slot.Acquire(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.ConfigureWithLending(policy, []SubpoolPolicy{{
				Name: "owner", Policy: policy, ReservedRateBytesPerSecond: 600,
			}}, lending); err != nil {
				t.Fatal(err)
			}
			if err := old.Settle(1); err != nil {
				t.Fatal(err)
			}
			global, err := m.SelectGlobal()
			if err != nil {
				t.Fatal(err)
			}
			for range m.budget.arbiter.perActive {
				grant, err := global.PacingAcquire(context.Background(), 1)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := grant.Settle(1); err != nil {
						t.Error(err)
					}
				}()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if grant, err := slot.AcquireAtLeast(ctx, 1, 1); !errors.Is(err, context.DeadlineExceeded) {
				if grant != nil {
					_ = grant.Settle(0)
				}
				t.Fatalf("old flat slot bypassed the active global limit: %v", err)
			}
		})
	}
}

func TestRetainedFlatGrantUsesGlobalHeadroomOnActivation(t *testing.T) {
	for _, lending := range []bool{false, true} {
		t.Run(fmt.Sprint(lending), func(t *testing.T) {
			policy := Policy{Rate: 1000, Burst: 100}
			m, _ := makeSubpoolManager(t, policy, MaxTieredWaiters, MaxTieredGrants)
			flat, err := m.SelectGlobal()
			if err != nil {
				t.Fatal(err)
			}
			var children []SubpoolPolicy
			for i := range MaxTieredTransferSlots / MaxClassWaiters {
				children = append(children, SubpoolPolicy{Name: fmt.Sprintf("owner-%d", i), Policy: policy})
			}
			if err := m.ConfigureWithLending(policy, children, lending); err != nil {
				t.Fatal(err)
			}
			global, err := m.SelectGlobal()
			if err != nil {
				t.Fatal(err)
			}
			globalSlot, err := global.PacingReserveTransfer()
			if err != nil {
				t.Fatal(err)
			}
			defer globalSlot.Release()
			for _, child := range children {
				pool, err := m.Select(child.Name)
				if err != nil {
					t.Fatal(err)
				}
				slots := MaxClassWaiters
				if child.Name == children[0].Name {
					slots--
				}
				for range slots {
					slot, err := pool.PacingReserveTransfer()
					if err != nil {
						t.Fatal(err)
					}
					defer slot.Release()
				}
			}
			if slot, err := global.PacingReserveTransfer(); !errors.Is(err, ErrQueueFull) {
				if slot != nil {
					slot.Release()
				}
				t.Fatalf("new Global transfer = %v, want queue full", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			grant, err := flat.PacingAcquireAtLeast(ctx, 1, 1)
			if err != nil {
				t.Fatalf("retained flat GET could not reach the Global grant lane: %v", err)
			}
			if err := grant.Settle(1); err != nil {
				t.Fatal(err)
			}
			if got := m.Snapshot(); got.Transfers != MaxTieredTransferSlots || got.Outstanding != 0 {
				t.Fatalf("retained flat grant changed admission or failed to settle: %+v", got)
			}
		})
	}
}

func TestRetainedFlatGrantContinuesWithFullGlobalArbiterQueue(t *testing.T) {
	policy := Policy{Rate: 1000, Burst: 100}
	m, _ := makeSubpoolManager(t, policy, MaxTieredWaiters, 9)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	original, err := flat.PacingAcquire(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := original.Settle(1); err != nil {
		t.Fatal(err)
	}
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{{Name: "media", Policy: policy}}, false); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		grant, err := m.Acquire(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = grant.Settle(0) }()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pending := make([]<-chan parentAcquireResult, MaxClassWaiters)
	for i := range pending {
		pending[i] = startParentAcquire(func() (*TieredGrant, error) { return m.Acquire(ctx, 1) })
	}
	a := m.budget.arbiter
	waitFor(t, func() bool {
		a.parent.mu.Lock()
		defer a.parent.mu.Unlock()
		return a.queued == MaxClassWaiters
	})
	grant, err := flat.PacingAcquire(t.Context(), 1)
	if err != nil {
		t.Fatalf("retained flat response could not continue despite available parent credit: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
	cancel()
	for _, result := range pending {
		if got := receiveParent(t, result); !errors.Is(got.err, context.Canceled) {
			t.Fatalf("queued Global grant = %+v, want cancellation", got)
		}
	}
}

func TestRetainedFlatGrantUsesGlobalWaiterLane(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	m, c := makeSubpoolManager(t, policy, 3, 8)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{
		{Name: "media", Policy: policy}, {Name: "exports", Policy: policy},
	}, false); err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	held, err := flat.PacingAcquire(t.Context(), policy.Burst)
	if err != nil || held.Size() != policy.Burst {
		t.Fatalf("exhaust parent credit: grant %v, error %v", held, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiters := make([]<-chan subpoolAcquireResult, 0, 2)
	for _, name := range []string{"media", "exports"} {
		pool, err := m.Select(name)
		if err != nil {
			t.Fatal(err)
		}
		waiters = append(waiters, startSubpoolAcquire(func() (*SubpoolGrant, error) {
			return pool.Acquire(ctx, 1)
		}))
	}
	b := m.budget.parent
	waitFor(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.waiterCount() == 2
	})
	flatResult := make(chan error, 1)
	go func() {
		grant, err := flat.PacingAcquire(ctx, 1)
		if err == nil {
			err = grant.Settle(1)
		}
		flatResult <- err
	}()
	waitFor(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		select {
		case err := <-flatResult:
			t.Fatalf("flat acquisition left its waiter lane before credit was returned: %v", err)
		default:
		}
		return b.waiterCount() == 3
	})
	if _, err := flat.PacingAcquire(ctx, 1); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("fourth waiter: got %v, want queue full", err)
	}
	if err := held.Settle(0); err != nil {
		t.Fatal(err)
	}
	for _, result := range waiters {
		got := receiveSubpool(t, result)
		if got.err != nil {
			t.Fatal(got.err)
		}
		if err := got.grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-flatResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("flat response failed to resume after credit was returned")
	}
}

func TestPoolRolloverPreservesFirstTransferAdmission(t *testing.T) {
	policy := Policy{Rate: 1000, Burst: 100}
	m, clock := makeSubpoolManager(t, policy, MaxTieredWaiters, MaxTieredGrants)
	old, replacement := make([]SubpoolPolicy, MaxTieredClasses), make([]SubpoolPolicy, MaxTieredClasses)
	for i := range old {
		old[i] = SubpoolPolicy{Name: fmt.Sprintf("old-%d", i), Policy: policy}
		replacement[i] = SubpoolPolicy{Name: fmt.Sprintf("new-%d", i), Policy: policy}
	}
	if err := m.ConfigureWithLending(policy, old, false); err != nil {
		t.Fatal(err)
	}
	var slots []PacingTransferSlot
	acquire := func(b PacingBudget) {
		t.Helper()
		slot, err := b.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(slot.Release)
		slots = append(slots, slot)
	}
	global, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	for range MaxTieredTransferSlots {
		acquire(global)
	}
	admit := func(policies []SubpoolPolicy) {
		t.Helper()
		for _, child := range policies {
			pool, err := m.Select(child.Name)
			if err != nil {
				t.Fatal(err)
			}
			acquire(pool)
		}
	}
	admit(old)
	if err := m.ConfigureWithLending(policy, replacement, false); err != nil {
		t.Fatal(err)
	}
	admit(replacement)
	if got := m.Snapshot(); got.Transfers != MaxTieredTransferSlots+2*MaxTieredClasses || got.Outstanding != 0 {
		t.Fatalf("rollover admission: %+v", got)
	}
	clock.advance(time.Second)
	initial, err := slots[0].AcquireAtLeast(t.Context(), policy.Burst, policy.Burst)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Settle(initial.Size()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, len(slots))
	for _, slot := range slots {
		go func() {
			grant, err := slot.Acquire(ctx, 1)
			if grant != nil {
				err = errors.Join(err, grant.Settle(0))
			}
			done <- err
		}()
	}
	waitFor(t, func() bool { return m.Snapshot().Waiters == len(slots) })
	a := m.budget.arbiter
	a.parent.mu.Lock()
	scheduled := a.totalWaiting + a.parent.legacyWaiters
	parked := a.queued
	a.parent.mu.Unlock()
	if scheduled > MaxTieredWaiters || parked < len(slots)-MaxTieredWaiters {
		t.Fatalf("rollover waiters: scheduled=%d parked=%d transfers=%d", scheduled, parked, len(slots))
	}
	cancel()
	for range slots {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("parked acquisition did not cancel: %v", err)
		}
	}
}

func TestQueuedFlatWaiterGetsBestEffortHeadroomOnActivation(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 1}
	m, clock := makeSubpoolManager(t, policy, 9, 9)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	initial, err := flat.PacingAcquire(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Settle(1); err != nil {
		t.Fatal(err)
	}
	legacy := make(chan error, 1)
	go func() {
		grant, err := flat.PacingAcquireAtLeast(ctx, 1, 1)
		if err == nil {
			err = grant.Settle(1)
		}
		legacy <- err
	}()
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	if err := m.ConfigureWithLending(policy, []SubpoolPolicy{{
		Name: "owner", Policy: policy, ReservedRateBytesPerSecond: 60,
	}}, true); err != nil {
		t.Fatal(err)
	}
	parent := m.budget.parent
	parent.mu.Lock()
	// One ready owner leaves 40 B/s to the best-effort queue.
	owner := m.budget.arbiter.queueForLocked("owner")
	owner.waiting++
	m.budget.arbiter.refreshBestEffortLocked()
	element := parent.priorityTiny.Front()
	if element == nil {
		parent.mu.Unlock()
		t.Fatal("queued flat waiter was left behind the reservation queues")
	}
	w := element.Value.(*waiter)
	source, key, rate := w.source, w.priorityKey, w.priorityRate
	owner.waiting--
	parent.mu.Unlock()
	if source != globalParentSource || key != bestEffortParentSource || rate != 40 {
		t.Fatalf("legacy waiter has source=%q key=%q rate=%d; want direct Global with 40 B/s headroom", source, key, rate)
	}
	refillSubpoolParent(t, m, clock, policy, 10*time.Millisecond)
	if err := <-legacy; err != nil {
		t.Fatal(err)
	}
}

func TestFirstPoolSharesParentWaiterLimitWithFlatWaiters(t *testing.T) {
	const limit = 4
	parent := Policy{Rate: 100, Burst: 2}
	m, clock := makeSubpoolManager(t, parent, limit, limit)
	flat, err := m.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range limit - 2 {
		g, err := flat.PacingAcquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer g.Settle(1)
	}
	legacy := make(chan error, limit)
	var stops []context.CancelFunc
	for i := range limit {
		waitCtx, stop := context.WithCancel(ctx)
		defer stop()
		stops = append(stops, stop)
		go func() {
			g, err := flat.PacingAcquire(waitCtx, 1)
			if err == nil {
				defer g.Settle(1)
				<-waitCtx.Done()
			}
			legacy <- err
		}()
		waitFor(t, func() bool { return m.Snapshot().Waiters == i+1 })
	}
	children := []SubpoolPolicy{{Name: "owner", Policy: parent, ReservedRateBytesPerSecond: 100}}
	for _, lending := range []bool{false, true} {
		pub, err := m.PrepareConfigurationWithLending(parent, children, lending)
		if pub != nil {
			pub.Release()
		}
		if !errors.Is(err, errWaiterHeadroom) {
			t.Fatalf("activation at full legacy waiter cap (lending=%t): %v", lending, err)
		}
	}
	for _, stop := range stops[:2] {
		stop()
		if err := <-legacy; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceling original waiter: %v", err)
		}
	}
	publication, err := m.PrepareConfigurationWithLending(parent, children, false)
	if err != nil {
		t.Fatal(err)
	}
	publication.CommitWith(nil)
	publication.Release()
	slot, err := m.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	global := make(chan error, 1)
	go func() {
		g, err := slot.Acquire(ctx, 1)
		if err == nil {
			err = g.Settle(1)
		}
		global <- err
	}()
	waitFor(t, func() bool {
		queued, running := m.budget.arbiter.queueStats()
		return queued == 0 && running == 1
	})
	if got := m.Snapshot(); got.Waiters != limit-1 || got.Outstanding != limit-2 {
		t.Fatalf("unexpected starting combined pressure: %+v", got)
	}
	owner, err := m.Select("owner")
	if err != nil {
		t.Fatal(err)
	}
	refillSubpoolParent(t, m, clock, parent, time.Second)
	grant, err := owner.Acquire(ctx, 1)
	if err != nil {
		t.Fatalf("named source could not reach protected grant through full Global wait lanes: %v", err)
	}
	if err := grant.Settle(1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-global; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for range stops[2:] {
		if err := <-legacy; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

func TestPacingReservationIncreaseDropsOldVirtualDebt(t *testing.T) {
	const rate = 100_000
	parent := Policy{Rate: rate, Burst: MaxChunk}
	m, clock := makeSubpoolManager(t, parent, 9, 9)
	children := []SubpoolPolicy{
		{Name: "media", Policy: parent, ReservedRateBytesPerSecond: 1},
		{Name: "exports", Policy: parent, ReservedRateBytesPerSecond: rate / 2},
	}
	if err := m.ConfigureWithLending(parent, children, true); err != nil {
		t.Fatal(err)
	}
	media, err := m.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	exports, err := m.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	borrowed, err := media.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	if err := borrowed.Settle(MaxChunk); err != nil {
		t.Fatal(err)
	}
	children[0].ReservedRateBytesPerSecond = rate / 2
	if err := m.ConfigureWithLending(parent, children, true); err != nil {
		t.Fatal(err)
	}
	type served struct {
		pool string
		err  error
	}
	events := make(chan served, 3)
	queue := func(name string, pool *Subpool) {
		go func() {
			g, err := pool.AcquireAtLeast(ctx, MaxChunk, MaxChunk)
			if err == nil {
				err = g.Settle(MaxChunk)
			}
			events <- served{name, err}
		}()
	}
	queue("exports", exports)
	waitFor(t, func() bool { return m.Snapshot().Waiters == 1 })
	refillSubpoolParent(t, m, clock, parent, time.Second)
	first := <-events
	if first.err != nil || first.pool != "exports" {
		t.Fatalf("first competing grant = %s, err=%v; want exports", first.pool, first.err)
	}
	queue("media", media)
	queue("exports", exports)
	waitFor(t, func() bool { return m.Snapshot().Waiters == 2 })
	refillSubpoolParent(t, m, clock, parent, time.Second)
	second := <-events
	if second.err != nil || second.pool != "media" {
		t.Fatalf("raised reservation did not receive the next quantum: %s, err=%v", second.pool, second.err)
	}
}

func TestSubpoolNamesAreCanonicalAtManagerBoundaries(t *testing.T) {
	policy := Policy{Rate: 1, Burst: 1}
	m, _ := makeSubpoolManager(t, policy, 3, 3)
	valid := "a" + strings.Repeat("b", 31)
	if err := m.Configure(policy, []SubpoolPolicy{{Name: valid, Policy: policy}}); err != nil {
		t.Fatalf("valid maximum-length name: %v", err)
	}
	for _, name := range []string{"", "A", "1pool", "pool.name", "pool/name", strings.Repeat("a", 33)} {
		err := m.Configure(policy, []SubpoolPolicy{{Name: name, Policy: policy}})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q accepted: %v", name, err)
		}
		if _, err := m.Select(name); !errors.Is(err, ErrInvalid) {
			t.Errorf("Select(%q) validation = %v", name, err)
		}
	}
	h, err := NewTieredBudget(policy, 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := h.AddClass("Upper", policy); !errors.Is(err, ErrInvalid) {
		t.Fatalf("TieredBudget.AddClass accepted noncanonical name: %v", err)
	}
}
func TestTieredFramedGrantAccumulatesPastBurst(t *testing.T) {
	const burst = MaxChunk + 1000
	const written = 160 << 10
	parent := Policy{Rate: 10 << 20, Burst: burst}
	manager, err := NewSubpoolManager(parent, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Configure(parent, []SubpoolPolicy{{
		Name: "media", Policy: parent,
	}}); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"global", "named"} {
		t.Run(scope, func(t *testing.T) {
			var budget PacingBudget
			var err error
			if scope == "global" {
				budget, err = manager.SelectGlobal()
			} else {
				budget, err = manager.Select("media")
			}
			if err != nil {
				t.Fatal(err)
			}
			grant, err := budget.PacingAcquireFramed(t.Context(), written)
			if err != nil {
				t.Fatal(err)
			}
			if grant.Size() != written {
				t.Fatalf("size=%d want=%d", grant.Size(), written)
			}
			if reserved := budget.Snapshot().ReservedBytes; reserved != written {
				t.Fatalf("reserved=%d want=%d", reserved, written)
			}
			if reserved := manager.Snapshot().ReservedBytes; reserved != written {
				t.Fatalf("parent reserved=%d want=%d", reserved, written)
			}
			if err := grant.Settle(written); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFramedPacingReservationsAcrossPoolPublication(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	manager, clock := makeSubpoolManager(t, policy, 8, 8)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	flat, err := manager.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(budget PacingBudget) PacingTransferSlot {
		t.Helper()
		slot, err := budget.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(slot.Release)
		return slot
	}
	settle := func(acquire func(context.Context, int64) (PacingGrant, error), want, written int64) {
		t.Helper()
		grant, err := acquire(ctx, want)
		if err != nil {
			t.Fatal(err)
		}
		if grant.Size() != want {
			t.Fatalf("framed grant size = %d, want %d", grant.Size(), want)
		}
		if err := grant.Settle(written); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(acquire func(context.Context, int64) (PacingGrant, error), want int64) {
		t.Helper()
		if grant, err := acquire(ctx, want); grant != nil || !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid framed acquisition = %v, %v", grant, err)
		}
	}

	flatSlot := reserve(flat)
	settle(flat.PacingAcquireFramed, 10, 5)
	settle(flatSlot.AcquireFramed, 10, 6)
	reject(flat.PacingAcquireFramed, MaxFramedWrite+1)
	if err := manager.Configure(policy, []SubpoolPolicy{{Name: "media", Policy: policy}}); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	settle(flat.PacingAcquireFramed, 10, 7)
	settle(flatSlot.AcquireFramed, 10, 8)
	reject(flat.PacingAcquireFramed, MaxFramedWrite+1)

	global, err := manager.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	globalSlot := reserve(global)
	reject(globalSlot.AcquireFramed, MaxFramedWrite+1)
	settle(globalSlot.AcquireFramed, 10, 9)

	pool, err := manager.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	namedSlot := reserve(pool)
	reject(namedSlot.AcquireFramed, MaxFramedWrite+1)
	settle(namedSlot.AcquireFramed, 10, 10)
	if got := pool.Snapshot(); got.ChargedBytes != 10 || got.ReservedBytes != 0 {
		t.Fatalf("named settlement = %+v, want 10 charged and 0 reserved", got)
	}
	if got := manager.Snapshot(); got.ChargedBytes != 45 || got.ReservedBytes != 0 {
		t.Fatalf("shared settlement = %+v, want 45 charged and 0 reserved", got)
	}
}

func TestFramedResponsePinSurvivesPoolRetirement(t *testing.T) {
	policy := Policy{Rate: 100, Burst: 100}
	manager, clock := makeSubpoolManager(t, policy, 8, 8)
	if err := manager.Configure(policy, []SubpoolPolicy{{Name: "media", Policy: policy}}); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	pool, err := manager.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if grant, err := pool.AcquireFramed(ctx, MaxFramedWrite+1); grant != nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid named acquisition = %v, %v", grant, err)
	}
	response, release, err := manager.SelectResponse("media")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if err := manager.Configure(policy, nil); err != nil {
		t.Fatal(err)
	}
	if grant, err := pool.AcquireFramed(ctx, 10); grant != nil || !errors.Is(err, ErrClosed) {
		t.Fatalf("retired pool admitted an unpinned acquisition: %v, %v", grant, err)
	}
	grant, err := response.PacingAcquireFramed(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if grant.Size() != 10 {
		t.Fatalf("retained framed size = %d, want 10", grant.Size())
	}
	if err := grant.Settle(7); err != nil {
		t.Fatal(err)
	}
	if got := pool.Snapshot(); got.ChargedBytes != 7 || got.ReservedBytes != 0 {
		t.Fatalf("retained settlement = %+v, want 7 charged and 0 reserved", got)
	}
}
