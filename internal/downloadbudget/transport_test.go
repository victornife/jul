// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestTransport(t *testing.T, tracker *TransportTracker) *TrackedTransport {
	t.Helper()
	transport, err := tracker.NewTransport()
	if err != nil {
		t.Fatal(err)
	}
	return transport
}

func TestTransportTrackerRetainsConnectionsAcrossLimitChanges(t *testing.T) {
	tracker, err := NewTransportTracker(2)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := newTestTransport(t, tracker), newTestTransport(t, tracker), newTestTransport(t, tracker)
	if err := a.Track(); err != nil {
		t.Fatal(err)
	}
	if err := b.Track(); err != nil {
		t.Fatal(err)
	}
	if err := tracker.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if err := a.Track(); err != nil {
		t.Fatalf("existing connection rejected after reduction: %v", err)
	}
	if err := c.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("new connection after reduction: %v", err)
	}
	a.Close()
	a.Close()
	if err := c.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("new connection while remaining count equals limit: %v", err)
	}
	if err := a.Track(); !errors.Is(err, ErrClosed) {
		t.Fatalf("retired connection admitted: %v", err)
	}
	b.Close()
	if err := c.Track(); err != nil {
		t.Fatalf("new connection after teardown: %v", err)
	}
	tracker.Close()
	if err := c.Track(); !errors.Is(err, ErrClosed) {
		t.Fatalf("claim after shutdown: %v", err)
	}
	if err := tracker.SetLimit(2); !errors.Is(err, ErrClosed) {
		t.Fatalf("reconfigure after shutdown: %v", err)
	}
	c.Close()
}

func TestTransportTrackerConcurrentClaimsAndClose(t *testing.T) {
	const limit, connections = 8, 128
	tracker, err := NewTransportTracker(limit)
	if err != nil {
		t.Fatal(err)
	}
	handles := make([]*TrackedTransport, connections)
	var accepted, unexpected atomic.Int64
	var wg sync.WaitGroup
	for i := range handles {
		handles[i] = newTestTransport(t, tracker)
		wg.Add(1)
		go func(c *TrackedTransport) {
			defer wg.Done()
			err := c.Track()
			if err == nil {
				accepted.Add(1)
			} else if !errors.Is(err, ErrTransportCapacity) {
				unexpected.Add(1)
			}
		}(handles[i])
	}
	wg.Wait()
	if accepted.Load() != limit || unexpected.Load() != 0 {
		t.Fatalf("accepted %d, unexpected %d; want %d, 0", accepted.Load(), unexpected.Load(), limit)
	}
	for _, c := range handles {
		wg.Add(2)
		go func() { defer wg.Done(); c.Close() }()
		go func() { defer wg.Done(); c.Close() }()
	}
	wg.Wait()
	for range limit {
		c := newTestTransport(t, tracker)
		if err := c.Track(); err != nil {
			t.Fatalf("capacity leaked after concurrent close: %v", err)
		}
		defer c.Close()
	}
}

func TestTransportTrackerIncreaseAllowsWaitingConnections(t *testing.T) {
	tracker, err := NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	first, second := newTestTransport(t, tracker), newTestTransport(t, tracker)
	defer first.Close()
	defer second.Close()
	if err := first.Track(); err != nil {
		t.Fatal(err)
	}
	if err := second.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("second connection before increase: %v", err)
	}
	if err := tracker.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	if err := second.Track(); err != nil {
		t.Fatalf("second connection after increase: %v", err)
	}
}

func TestTransportTrackerInvalidLimit(t *testing.T) {
	if _, err := NewTransportTracker(0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero limit: %v", err)
	}
	tracker, err := NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := tracker.SetLimit(-1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative limit: %v", err)
	}
	first, second := newTestTransport(t, tracker), newTestTransport(t, tracker)
	if err := first.Track(); err != nil {
		t.Fatal(err)
	}
	if err := second.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("invalid update changed limit: %v", err)
	}
}

func TestTransportTrackerAdoptsOpenConnectionsTransactionally(t *testing.T) {
	tracker, err := NewTransportTracker(2)
	if err != nil {
		t.Fatal(err)
	}
	first := newTestTransport(t, tracker)
	second := newTestTransport(t, tracker)
	third := newTestTransport(t, tracker)
	defer first.Close()
	defer second.Close()
	defer third.Close()
	if err := first.Track(); err != nil {
		t.Fatal(err)
	}
	called := false
	publish := func() (func(), error) {
		called = true
		return nil, nil
	}
	if _, err := tracker.TryAdoptOpenWithFinalizer(2, publish); !errors.Is(err, ErrTransportCapacity) || called {
		t.Fatalf("over-capacity adoption: %v, publish called %t", err, called)
	}
	third.Close()
	failure := errors.New("publication failed")
	finalized := false
	finalizer, err := tracker.TryAdoptOpenWithFinalizer(3, func() (func(), error) {
		return func() {
			finalized = true
			if err := tracker.SetLimit(2); err != nil {
				t.Errorf("finalizer could not use tracker: %v", err)
			}
		}, failure
	})
	if !errors.Is(err, failure) || finalizer == nil || tracker.limit != 2 {
		t.Fatalf("failed publication: finalizer %v, error %v", finalizer != nil, err)
	}
	finalizer()
	if !finalized || tracker.adopted != 0 || tracker.tracked != 1 || tracker.limit != 2 {
		t.Fatal("failed publication changed tracked state")
	}
	if _, err := tracker.TryAdoptOpenWithFinalizer(2, publish); err != nil || !called {
		t.Fatalf("adoption: %v, publish called %t", err, called)
	}
	if err := second.Track(); err != nil {
		t.Fatalf("adopted connection rejected: %v", err)
	}
	newer := newTestTransport(t, tracker)
	defer newer.Close()
	if err := newer.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("new connection after adoption: %v", err)
	}
	first.Close()
	if err := newer.Track(); err != nil {
		t.Fatalf("new connection after prior teardown: %v", err)
	}
	if _, err := tracker.TryAdoptOpenWithFinalizer(2, publish); err != nil {
		t.Fatalf("second adoption: %v", err)
	}
	second.Close()
	last := newTestTransport(t, tracker)
	defer last.Close()
	if err := last.Track(); err != nil {
		t.Fatalf("capacity leaked after repeated adoption: %v", err)
	}
}

func TestTransportTrackerAdoptionValidationAndRegistration(t *testing.T) {
	tracker, err := NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	publish := func() (func(), error) { return nil, nil }
	for _, tc := range []struct {
		limit   int
		publish func() (func(), error)
	}{
		{0, publish},
		{1, nil},
	} {
		if _, err := tracker.TryAdoptOpenWithFinalizer(tc.limit, tc.publish); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid adoption: %v", err)
		}
	}
	tracker.mu.Lock()
	_, err = tracker.TryAdoptOpenWithFinalizer(1, publish)
	tracker.mu.Unlock()
	if !errors.Is(err, ErrTransportBusy) {
		t.Fatalf("contended adoption: %v", err)
	}
	tracker.serial = ^uint64(0)
	if _, err := tracker.NewTransport(); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("serial exhaustion: %v", err)
	}
	tracker.serial = 0
	tracker.open = int(^uint(0) >> 1)
	if _, err := tracker.NewTransport(); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("open-count exhaustion: %v", err)
	}
	tracker.open = 0
	tracker.Close()
	if _, err := tracker.NewTransport(); !errors.Is(err, ErrClosed) {
		t.Fatalf("registration after close: %v", err)
	}
	if _, err := tracker.TryAdoptOpenWithFinalizer(1, publish); !errors.Is(err, ErrClosed) {
		t.Fatalf("adoption after close: %v", err)
	}
}

func TestTransportTrackerConcurrentRegistrationAdoptionAndRetirement(t *testing.T) {
	const connections = 32
	tracker, err := NewTransportTracker(connections)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	errorsFound := make(chan error, connections)
	var wg sync.WaitGroup
	for range connections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			transport, err := tracker.NewTransport()
			if err == nil {
				err = transport.Track()
				transport.Close()
				transport.Close()
			}
			errorsFound <- err
		}()
	}
	close(start)
	for range connections {
		if _, err := tracker.TryAdoptOpenWithFinalizer(connections, func() (func(), error) {
			return nil, nil
		}); err != nil && !errors.Is(err, ErrTransportBusy) {
			t.Errorf("concurrent adoption: %v", err)
		}
	}
	wg.Wait()
	for range connections {
		if err := <-errorsFound; err != nil {
			t.Errorf("connection registration or claim: %v", err)
		}
	}
	if tracker.open != 0 || tracker.tracked != 0 {
		t.Fatalf("capacity leaked after retirement: open %d, tracked %d", tracker.open, tracker.tracked)
	}
}

func TestTransportTrackerAdoptionInsideManagerPublication(t *testing.T) {
	manager, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := Policy{Rate: 1, Burst: 1}
	initial, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Activate(policy); err != nil {
		t.Fatal(err)
	}
	initial.Release()
	budget := manager.Current()
	if err := manager.Configure(nil); err != nil {
		t.Fatal(err)
	}
	tracker, err := NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	transport := newTestTransport(t, tracker)
	defer transport.Close()
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	failure := errors.New("publication failed")
	finalized := false
	tracker.mu.Lock()
	err = guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return tracker.TryAdoptOpenWithFinalizer(1, func() (func(), error) {
			t.Error("contended tracker invoked publication")
			return nil, nil
		})
	})
	tracker.mu.Unlock()
	if !errors.Is(err, ErrTransportBusy) || manager.Current() != nil {
		t.Fatalf("contended activation: %v", err)
	}
	err = guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return tracker.TryAdoptOpenWithFinalizer(1, func() (func(), error) {
			return func() {
				finalized = true
				if err := tracker.SetLimit(1); err != nil {
					t.Errorf("finalizer could not acquire tracker: %v", err)
				}
				if manager.Current() != nil {
					t.Error("failed publication activated budget")
				}
				if _, _, err := manager.Select(); !errors.Is(err, ErrTransition) {
					t.Errorf("selection during transition: %v", err)
				}
				_ = budget.Snapshot()
			}, failure
		})
	})
	if !errors.Is(err, failure) || !finalized || tracker.tracked != 0 || manager.Current() != nil {
		t.Fatalf("failed activation: %v, finalized %t", err, finalized)
	}
	err = guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return tracker.TryAdoptOpenWithFinalizer(1, func() (func(), error) { return nil, nil })
	})
	if err != nil || manager.Current() == nil || tracker.tracked != 1 {
		t.Fatalf("successful activation: %v, tracked %d", err, tracker.tracked)
	}
}
