// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"errors"
	"sync"
)

// ErrTransportCapacity means the process-wide tracked transport limit is full.
var ErrTransportCapacity = errors.New("download budget: transport capacity exhausted")

// ErrTransportBusy means a nonblocking transport publication could not lock.
var ErrTransportBusy = errors.New("download budget: transport tracker busy")

// TransportTracker bounds the number of connections that have carried
// eligible responses. It is dormant: it does not establish a transport-buffer
// bound or connect to a server. Claims survive idle and reloads, so idle
// connections can exhaust capacity and prevent other connections from
// selecting eligible responses. A serving integration must address that
// availability trade-off, connections predating first enable, and every
// source of response streams; HTTP/2 server push is not bounded by the
// server's client-initiated stream limit, and canceled HTTP/3 handlers can
// outlive their stream's slot.
// It must not be copied.
type TransportTracker struct {
	mu      sync.Mutex
	limit   int
	tracked int
	open    int
	serial  uint64
	adopted uint64
	closed  bool
}

// NewTransportTracker constructs a tracker with a positive connection limit.
func NewTransportTracker(limit int) (*TransportTracker, error) {
	if limit <= 0 {
		return nil, ErrInvalid
	}
	return &TransportTracker{limit: limit}, nil
}

// SetLimit changes the capacity without retiring tracked connections. When
// lowering the limit, existing connections remain counted until they close.
func (t *TransportTracker) SetLimit(limit int) error {
	if limit <= 0 {
		return ErrInvalid
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	t.limit = limit
	return nil
}

// NewTransport registers one physical connection, including while pacing is
// disabled. It returns ErrClosed or ErrQueueFull if it cannot be registered.
// The owner must call Close only after that connection can no longer emit buffered body bytes;
// response completion, cancellation and connection idleness are not sufficient.
// In particular, a hijack is not a connection close, and a connection context
// derived from a cancellable parent may end before transport teardown.
func (t *TransportTracker) NewTransport() (*TrackedTransport, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}
	if t.serial == ^uint64(0) || t.open == int(^uint(0)>>1) {
		return nil, ErrQueueFull
	}
	t.serial++
	t.open++
	return &TrackedTransport{tracker: t, serial: t.serial}, nil
}

// TryAdoptOpenWithFinalizer includes every registered connection in the
// tracked count and updates the limit only if publish succeeds. It never waits
// for the tracker lock. publish must be bounded and non-panicking, must not
// wait on another lock or perform I/O, and must not call this tracker. The
// returned finalizer must be run exactly once after releasing all publication
// locks, including when publish returns an error.
//
// The caller must fence and drain all potentially eligible unpaced handlers
// before invoking this method. Adoption does not prove that their server-owned
// finalization or any transport buffers have drained; an independently proven
// bound is still required.
func (t *TransportTracker) TryAdoptOpenWithFinalizer(limit int, publish func() (func(), error)) (func(), error) {
	if limit <= 0 || publish == nil {
		return nil, ErrInvalid
	}
	if !t.mu.TryLock() {
		return nil, ErrTransportBusy
	}
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}
	if t.open > limit {
		return nil, ErrTransportCapacity
	}
	finalize, err := publish()
	if err != nil {
		return finalize, err
	}
	t.limit = limit
	t.adopted = t.serial
	t.tracked = t.open
	return finalize, nil
}

// Close prevents new claims. Existing handles remain releasable.
func (t *TransportTracker) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
}

// TrackedTransport represents one physical connection shared by all its
// requests and generations. It must not be copied.
type TrackedTransport struct {
	tracker *TransportTracker
	serial  uint64
	tracked bool // protected by tracker.mu
	closed  bool // protected by tracker.mu
}

// Track claims capacity once for this connection. A capacity rejection leaves
// the handle untracked and may be retried. Repeated claims on a tracked
// connection do not consume additional slots.
func (c *TrackedTransport) Track() error {
	t := c.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.closed || t.closed {
		return ErrClosed
	}
	if c.tracked || c.serial <= t.adopted {
		return nil
	}
	if t.tracked >= t.limit {
		return ErrTransportCapacity
	}
	c.tracked = true
	t.tracked++
	return nil
}

// Close retires this handle after transport teardown and is idempotent.
func (c *TrackedTransport) Close() {
	t := c.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	t.open--
	if c.tracked || c.serial <= t.adopted {
		t.tracked--
	}
}
