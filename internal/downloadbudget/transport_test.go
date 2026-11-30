// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTransportTrackerRetainsConnectionsAcrossLimitChanges(t *testing.T) {
	tracker, err := NewTransportTracker(2)
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := tracker.NewTransport(), tracker.NewTransport(), tracker.NewTransport()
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
		handles[i] = tracker.NewTransport()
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
		c := tracker.NewTransport()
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
	first, second := tracker.NewTransport(), tracker.NewTransport()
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
	first, second := tracker.NewTransport(), tracker.NewTransport()
	if err := first.Track(); err != nil {
		t.Fatal(err)
	}
	if err := second.Track(); !errors.Is(err, ErrTransportCapacity) {
		t.Fatalf("invalid update changed limit: %v", err)
	}
}
