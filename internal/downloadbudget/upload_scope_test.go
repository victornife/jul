// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Transfer slots bound admitted uploads; a slot waits for grants without
// counting against the waiter queue and releases exactly once.
func TestTransferSlotsBoundAdmittedUploads(t *testing.T) {
	b, err := newBudget(Policy{Rate: 1 << 20, Burst: MaxChunk}, 1, 4, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := b.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReserveTransfer(); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("second slot: %v", err)
	}
	if got := b.Snapshot().QueueRejected; got != 1 {
		t.Fatalf("queue rejections = %d", got)
	}
	grant, err := slot.Acquire(t.Context(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(grant.Size()); err != nil {
		t.Fatal(err)
	}
	slot.Release()
	slot.Release()
	next, err := b.ReserveTransfer()
	if err != nil {
		t.Fatalf("slot not released: %v", err)
	}
	b.Close()
	next.Release()
	if _, err := b.ReserveTransfer(); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed budget: %v", err)
	}
}

// A scoped enable creates the budget once its newly eligible body drains; a
// later scoped tuning reuses it, refuses unbegun newly eligible leases and
// rejects a burst below a protected minimum.
func TestScopedPublicationEnableTuneAndRevoke(t *testing.T) {
	all := func(any) bool { return true }
	m, err := NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := WithUploadSelection(t.Context(), Selection{Err: ErrTransition})
	if got, ok := UploadSelectionFromContext(ctx); !ok || !errors.Is(got.Err, ErrTransition) {
		t.Fatalf("upload selection = %+v %t", got, ok)
	}

	pinned := false
	_, begun, err := m.SelectScopedWith(func() { pinned = true }, "PUT")
	if err != nil || !pinned {
		t.Fatalf("scoped selection err=%v pinned=%t", err, pinned)
	}
	if err := begun.Begin(); err != nil {
		t.Fatal(err)
	}
	if err := begun.Begin(); err != nil {
		t.Fatalf("repeated Begin: %v", err)
	}
	policy := &Policy{Rate: 1 << 20, Burst: 1 << 20}
	result := make(chan error, 1)
	var enable *Publication
	go func() {
		var err error
		enable, err = m.PrepareScopedPublication(t.Context(), policy, all, all)
		result <- err
	}()
	for { // wait for the fence, so the begun lease is draining
		_, probe, err := m.SelectScopedWith(nil, "GET")
		if errors.Is(err, ErrTransition) {
			break
		}
		probe.Done()
		time.Sleep(time.Millisecond)
	}
	begun.Done() // ends the drain
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	enable.Commit()
	enable.Release()
	budget := m.Current()
	if budget == nil {
		t.Fatal("scoped enable did not install a budget")
	}

	_, pending, err := m.SelectScopedWith(nil, "PATCH")
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Done()
	tune, err := m.PrepareScopedPublication(t.Context(), &Policy{Rate: 2 << 20, Burst: 1 << 20}, all, all)
	if err != nil {
		t.Fatal(err)
	}
	if err := pending.Begin(); !errors.Is(err, ErrTransition) {
		t.Fatalf("pending Begin while prepared: %v", err)
	}
	tune.Commit()
	tune.Release()
	if err := pending.Begin(); !errors.Is(err, ErrTransition) {
		t.Fatalf("revoked Begin after commit: %v", err)
	}
	if m.Current() != budget {
		t.Fatal("scoped tuning replaced the budget")
	}

	protected, err := budget.ProtectMinimumBurst(MaxChunk)
	if err != nil {
		t.Fatal(err)
	}
	defer protected.Release()
	if _, err := m.PrepareScopedPublication(context.Background(), &Policy{Rate: 1 << 20, Burst: MaxChunk / 2}, all, all); !errors.Is(err, ErrInvalid) {
		t.Fatalf("burst below protected minimum: %v", err)
	}
	if _, _, err := m.SelectScopedWith(nil, "PUT"); err != nil {
		t.Fatalf("fence not lifted after refused publication: %v", err)
	}
}
