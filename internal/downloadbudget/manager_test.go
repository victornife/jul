// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestManagerPreservesCreditAcrossDisableAndReenable(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(2, 2, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.Current() != nil {
		t.Fatal("new manager must be disabled")
	}
	first := Policy{Rate: 10, Burst: 10}
	if err := m.Configure(&first); err != nil {
		t.Fatal(err)
	}
	old := m.Current()
	grant := acquire(t, old, 10)
	settle(t, grant, 8)
	if err := m.Configure(nil); err != nil || m.Current() != nil {
		t.Fatalf("disable: error %v, current %p", err, m.Current())
	}
	c.advance(200 * time.Millisecond)
	second := Policy{Rate: 20, Burst: 20}
	if err := m.Configure(&second); err != nil {
		t.Fatal(err)
	}
	if m.Current() != old {
		t.Fatal("re-enable replaced a budget retained by an old response")
	}
	if got := old.Snapshot().AvailableBytes; got != 4 {
		t.Fatalf("credit after re-enable = %d, want 2 remaining + 2 old-rate refill", got)
	}
	settle(t, acquire(t, old, 4), 4)
	for i := 0; i < 10; i++ {
		if err := m.Configure(nil); err != nil {
			t.Fatal(err)
		}
		if err := m.Configure(&second); err != nil {
			t.Fatal(err)
		}
	}
	if got := old.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("toggles minted %d bytes", got)
	}
	c.advance(250 * time.Millisecond)
	if got := old.Snapshot().AvailableBytes; got != 5 {
		t.Fatalf("new-rate refill = %d, want 5", got)
	}
}

func TestManagerDisablePreservesWaitersAndCloseWakesThem(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 1}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	old := m.Current()
	grant := acquire(t, old, 1)
	result := make(chan error, 1)
	go func() {
		_, err := old.Acquire(context.Background(), 1)
		result <- err
	}()
	waitFor(t, func() bool { return old.Snapshot().Waiters == 1 })
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	if old.Snapshot().Closed || m.Current() != nil {
		t.Fatal("disable closed the old budget or left it selected")
	}
	m.Close()
	if err := <-result; !errors.Is(err, ErrClosed) {
		t.Fatalf("waiter error = %v, want closed", err)
	}
	settle(t, grant, 0)
	if err := m.Configure(&p); !errors.Is(err, ErrClosed) {
		t.Fatalf("configure after close = %v", err)
	}
	m.Close()
}

func TestManagerDisabledWaiterContinuesOnSameBudget(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 1}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	old := m.Current()
	held := acquire(t, old, 1)
	result := make(chan *Grant, 1)
	errs := make(chan error, 1)
	go func() {
		grant, err := old.Acquire(context.Background(), 1)
		if err != nil {
			errs <- err
			return
		}
		result <- grant
	}()
	waitFor(t, func() bool { return old.Snapshot().Waiters == 1 })
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	settle(t, held, 0)
	var granted *Grant
	select {
	case granted = <-result:
	case err := <-errs:
		t.Fatalf("disabled waiter failed: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("disabled waiter did not resume")
	}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	if m.Current() != old || old.Snapshot().Outstanding != 1 || old.Snapshot().AvailableBytes != 0 {
		t.Fatalf("re-enable lost outstanding grant: %+v", old.Snapshot())
	}
	settle(t, granted, 1)
}

func TestManagerReenableClampsRefundFromOldGrant(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(0, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 10}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	old := m.Current()
	grant := acquire(t, old, 10)
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	reduced := Policy{Rate: 1, Burst: 3}
	if err := m.Configure(&reduced); err != nil {
		t.Fatal(err)
	}
	settle(t, grant, 0)
	if m.Current() != old || old.Snapshot().AvailableBytes != 3 {
		t.Fatalf("refund across re-enable = %+v, want three bytes", old.Snapshot())
	}
}

func TestManagerRejectsInvalidConfigurationWithoutChangingState(t *testing.T) {
	for _, limits := range [][2]int{{-1, 1}, {MaxWaiters + 1, 1}, {0, 0}, {0, MaxOutstanding + 1}} {
		if _, err := NewManager(limits[0], limits[1]); !errors.Is(err, ErrInvalid) {
			t.Fatalf("limits %v: %v", limits, err)
		}
	}
	if _, err := newManager(0, 1, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil clock: %v", err)
	}
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	invalid := Policy{Rate: 0, Burst: 4}
	if err := m.Configure(&invalid); !errors.Is(err, ErrInvalid) || m.Current() != nil {
		t.Fatalf("invalid initial update: error %v, current %p", err, m.Current())
	}
	p := Policy{Rate: 1, Burst: 2}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	old := m.Current()
	if err := m.Configure(&invalid); !errors.Is(err, ErrInvalid) || m.Current() != old {
		t.Fatalf("invalid update: error %v, current %p", err, m.Current())
	}
	if got := old.Snapshot().AvailableBytes; got != 2 {
		t.Fatalf("invalid update changed available credit to %d", got)
	}
}

func TestManagerConcurrentSelectionsAndReconfiguration(t *testing.T) {
	m, err := NewManager(0, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: MaxRate, Burst: 1024}
	if err := m.Configure(&p); err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 300 {
				if budget := m.Current(); budget != nil {
					grant, err := budget.Acquire(context.Background(), 1)
					if err != nil {
						if !errors.Is(err, ErrQueueFull) {
							t.Errorf("acquire: %v", err)
						}
						continue
					}
					if err := grant.Settle(1); err != nil {
						t.Errorf("settle: %v", err)
					}
				}
			}
		})
	}
	for range 300 {
		if err := m.Configure(nil); err != nil {
			t.Fatal(err)
		}
		if err := m.Configure(&p); err != nil {
			t.Fatal(err)
		}
	}
	workers.Wait()
}
