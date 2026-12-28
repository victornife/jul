// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// MaxTieredClasses bounds the number of configured named child budgets per
	// direction.
	MaxTieredClasses = 32
	// MinimumParentWaiters and MinimumParentOutstanding leave separate parent
	// admission capacity for a direct-global request and two child classes.
	MinimumParentWaiters     = 3
	MinimumParentOutstanding = 3
	// MaxClassWaiters and MaxClassOutstanding bound each named child queue
	// and its grants. The parent separately bounds its own queue and grants.
	MaxClassWaiters     = 64
	MaxClassOutstanding = 64
	// MaxTieredWaiters bounds parent scheduler lanes and ordinary acquisition
	// admission. First-source transfer slots may park additional acquisitions
	// outside those lanes; they do not expand the MaxTieredGrants physical cap.
	MaxTieredWaiters = MaxWaiters
	MaxTieredGrants  = MaxOutstanding
	// MaxTieredTransferSlots is the ordinary transfer admission limit across
	// the parent and all children. First-source admission can temporarily exceed
	// it by at most MaxSubpoolObjects+1 for one transfer per live or
	// retiring source, including direct Global. An admitted transfer may have
	// one parked acquisition outside the parent scheduler lanes.
	MaxTieredTransferSlots = MaxWaiters
	maxClassNameBytes      = 32
)

// TieredBudget accounts a request against one named child and a shared
// parent. A bounded parent arbiter rotates ready named-child queues and the
// direct-global queue before requests enter Budget's size-class queues. Each
// source can hold at most ceil(parent.maxOutstanding/3) parent reservations
// and ceil(parent.maxWaiters/3) parent waiters, leaving capacity for other
// sources. The parent Budget then applies its existing bounded small/large
// fairness. Parent limits must be at least three waiters and three grants so
// the source shares are meaningful. TieredBudget must not be copied.
//
// Each named child has at most MaxClassWaiters queued requests and
// MaxClassOutstanding grants. Names must match [a-z][a-z0-9_-]{0,31}.
// The hierarchy admits at most MaxTieredGrants unsettled composite grants and
// MaxTieredWaiters parent scheduler lanes. Ordinary acquisitions and transfer
// reservations share admission; extra first-source slots can park until a lane
// opens, bounded by MaxSubpoolObjects+1. At most MaxTieredClasses names
// are configured per direction. Child limits apply independently; the parent
// remains the hard byte cap across children and direct-global traffic.
type TieredBudget struct {
	mu          sync.Mutex
	parent      *Budget
	arbiter     *parentArbiter
	classes     map[string]*ClassBudget
	sourceSlots map[string]int
	active      int
	slots       int
	closed      bool
}

// ClassBudget identifies one child class whose usage must also fit the shared
// parent budget. It must not be copied.
type ClassBudget struct {
	hierarchy *TieredBudget
	name      string
	budget    *Budget
}

// NewTieredBudget creates a shared parent with explicit waiter and grant
// bounds. Classes added later receive independent child buckets.
func NewTieredBudget(policy Policy, maxWaiters, maxOutstanding int) (*TieredBudget, error) {
	return newTieredBudget(policy, maxWaiters, maxOutstanding, time.Now)
}

func newTieredBudget(policy Policy, maxWaiters, maxOutstanding int, now func() time.Time) (*TieredBudget, error) {
	if now == nil || maxWaiters < MinimumParentWaiters || maxOutstanding < MinimumParentOutstanding {
		return nil, ErrInvalid
	}
	parent, err := newBudget(policy, maxWaiters, maxOutstanding, now)
	if err != nil {
		return nil, err
	}
	return &TieredBudget{
		parent: parent, arbiter: newParentArbiter(parent), classes: make(map[string]*ClassBudget),
		sourceSlots: make(map[string]int),
	}, nil
}

// AddClass creates a named child with its own burst and rate. Names must match
// [a-z][a-z0-9_-]{0,31}; duplicate or excess classes are refused.
func (h *TieredBudget) AddClass(name string, policy Policy) (*ClassBudget, error) {
	if !ValidSubpoolName(name) || !policy.valid() {
		return nil, ErrInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrClosed
	}
	if _, exists := h.classes[name]; exists {
		return nil, ErrInvalid
	}
	if len(h.classes) >= MaxTieredClasses {
		return nil, ErrQueueFull
	}
	budget, err := newChildBudget(policy, h.parent.now)
	if err != nil {
		return nil, err
	}
	class := &ClassBudget{hierarchy: h, name: name, budget: budget}
	h.classes[name] = class
	return class, nil
}

func newChildBudget(policy Policy, now func() time.Time) (*Budget, error) {
	budget, err := newBudget(policy, MaxClassWaiters, MaxClassOutstanding, now)
	if err != nil {
		return nil, err
	}
	budget.sharedLanes = true
	return budget, nil
}

// Name returns the immutable class name.
func (c *ClassBudget) Name() string { return c.name }

// Snapshot reports the parent's accounting state.
func (h *TieredBudget) Snapshot() Snapshot { return h.parent.Snapshot() }

// Snapshot reports this child's accounting state.
func (c *ClassBudget) Snapshot() Snapshot { return c.budget.Snapshot() }

// Close rejects new acquisitions and wakes waiters at both tiers. Existing
// composite grants, leases and slots remain settleable or releasable.
func (h *TieredBudget) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	classes := make([]*ClassBudget, 0, len(h.classes))
	for _, class := range h.classes {
		classes = append(classes, class)
	}
	h.mu.Unlock()
	h.arbiter.close()
	h.parent.Close()
	for _, class := range classes {
		class.budget.Close()
	}
}

// Acquire reserves from the shared parent directly, without a child debit.
func (h *TieredBudget) Acquire(ctx context.Context, want int64) (*TieredGrant, error) {
	return h.acquire(ctx, nil, nil, globalParentSource, want, 0, false)
}

// AcquireAtLeast is Acquire with a minimum parent grant.
func (h *TieredBudget) AcquireAtLeast(ctx context.Context, want, minimum int64) (*TieredGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return h.acquire(ctx, nil, nil, globalParentSource, want, minimum, false)
}

func (h *TieredBudget) AcquireFramed(ctx context.Context, want int64) (*TieredGrant, error) {
	return h.acquireMode(ctx, nil, nil, globalParentSource, want, want, false, true)
}

func (c *ClassBudget) Acquire(ctx context.Context, want int64) (*TieredGrant, error) {
	return c.hierarchy.acquire(ctx, c.budget, nil, c.name, want, 0, false)
}

func (c *ClassBudget) AcquireAtLeast(ctx context.Context, want, minimum int64) (*TieredGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return c.hierarchy.acquire(ctx, c.budget, nil, c.name, want, minimum, false)
}

func (c *ClassBudget) AcquireFramed(ctx context.Context, want int64) (*TieredGrant, error) {
	return c.hierarchy.acquireMode(ctx, c.budget, nil, c.name, want, want, false, true)
}

func (h *TieredBudget) acquire(ctx context.Context, child *Budget, childSlot *TransferSlot, source string, want, minimum int64, reservedSlot bool) (*TieredGrant, error) {
	return h.acquireMode(ctx, child, childSlot, source, want, minimum, reservedSlot, false)
}

func (h *TieredBudget) acquireMode(ctx context.Context, child *Budget, childSlot *TransferSlot, source string, want, minimum int64, reservedSlot, framed bool) (*TieredGrant, error) {
	if ctx == nil || want <= 0 || minimum < 0 || minimum > want ||
		(!framed && minimum > MaxChunk) || (framed && (minimum != want || want > MaxBurst)) {
		return nil, ErrInvalid
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ErrClosed
	}
	if !reservedSlot && !h.admitSharedAcquire() {
		h.mu.Unlock()
		return nil, &tierError{"parent", ErrQueueFull}
	}
	if !reservedSlot {
		h.active++
	}
	h.mu.Unlock()
	failed := true
	defer func() {
		if failed && !reservedSlot {
			h.releaseActive()
		}
	}()

	var childGrant *Grant
	var err error
	if child != nil {
		childGrant, err = acquireTier(ctx, child, childSlot, want, minimum, reservedSlot, "", false, framed)
		if err != nil {
			return nil, &tierError{"child", err}
		}
		want = childGrant.Size()
	}

	var parentGrant *Grant
	var parentPermit *parentPermit
	if framed {
		parentGrant, parentPermit, err = h.arbiter.acquireFramed(ctx, source, want, reservedSlot)
	} else {
		parentGrant, parentPermit, err = h.arbiter.acquire(ctx, source, want, minimum, reservedSlot)
	}
	if err != nil {
		if childGrant != nil {
			_ = childGrant.Settle(0)
		}
		return nil, &tierError{"parent", err}
	}
	if childGrant != nil {
		childGrant.trim(parentGrant.reservationSize())
	}
	failed = false
	return &TieredGrant{
		hierarchy: h, child: childGrant, parent: parentGrant, parentPermit: parentPermit,
		size: parentGrant.Size(), active: !reservedSlot,
	}, nil
}

type tierError struct {
	tier string
	err  error
}

func (e *tierError) Error() string { return e.tier + " pacing budget: " + e.err.Error() }
func (e *tierError) Unwrap() error { return e.err }

// FailureTier reports the budget tier that refused a hierarchical operation.
func FailureTier(err error) string {
	var failure *tierError
	if errors.As(err, &failure) {
		return failure.tier
	}
	return ""
}

func acquireTier(ctx context.Context, budget *Budget, slot *TransferSlot, want, minimum int64, reservedSlot bool, source string, waitCounted, framed bool) (*Grant, error) {
	if minimum > 0 && (minimum > want || (!framed && minimum > MaxChunk) || (framed && minimum != want)) {
		return nil, ErrInvalid
	}
	if slot != nil {
		budget = slot.budget
		reservedSlot = true
	}
	if framed {
		return budget.acquireEnrolled(ctx, want, minimum, reservedSlot, source, false, "", 0, waitCounted, nil, true)
	}
	return budget.acquireFrom(ctx, want, minimum, reservedSlot, source, false, "", 0, waitCounted)
}

func (h *TieredBudget) releaseActive() {
	h.mu.Lock()
	h.active--
	h.mu.Unlock()
}

// TieredGrant holds both reservations. It must not be copied.
type TieredGrant struct {
	hierarchy    *TieredBudget
	child        *Grant
	parent       *Grant
	parentPermit *parentPermit
	transfer     *TieredTransferSlot
	size         int64
	mu           sync.Mutex
	settled      bool
	active       bool
}

func (g *TieredGrant) Size() int64 { return g.size }

// Settle charges actualBytes to both tiers and refunds the unused reservation.
// Invalid counts leave the grant available for a corrected settlement.
func (g *TieredGrant) Settle(actualBytes int64) error {
	if actualBytes < 0 || actualBytes > g.size {
		return ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.settled {
		return ErrSettled
	}
	if err := g.parent.Settle(actualBytes); err != nil {
		return err
	}
	if g.child != nil {
		if err := g.child.Settle(actualBytes); err != nil {
			return err
		}
	}
	g.settled = true
	g.parentPermit.arbiter.release(g.parentPermit)
	if g.transfer != nil {
		g.transfer.finish()
	} else if g.active {
		g.hierarchy.releaseActive()
	}
	return nil
}

// TransferSlot reserves one child and one parent transfer slot. It must not be
// copied; Release is idempotent.
type TieredTransferSlot struct {
	hierarchy *TieredBudget
	child     *TransferSlot
	parent    *TransferSlot
	source    string
	mu        sync.Mutex
	busy      bool
	released  bool
	freed     bool
	onFree    func()
}

func (h *TieredBudget) ReserveTransfer() (*TieredTransferSlot, error) {
	return h.reserveTransfer(nil, globalParentSource)
}

func (c *ClassBudget) ReserveTransfer() (*TieredTransferSlot, error) {
	return c.hierarchy.reserveTransfer(c.budget, c.name)
}

func (h *TieredBudget) reserveTransfer(child *Budget, source string) (*TieredTransferSlot, error) {
	var childSlot *TransferSlot
	var err error
	if child != nil {
		childSlot, err = child.ReserveTransfer()
		if err != nil {
			return nil, &tierError{"child", err}
		}
	}
	h.mu.Lock()
	parentSlot, err := h.reserveParentTransfer(source)
	h.mu.Unlock()
	if err != nil {
		if childSlot != nil {
			childSlot.Release()
		}
		return nil, &tierError{"parent", err}
	}
	return &TieredTransferSlot{hierarchy: h, child: childSlot, parent: parentSlot, source: source}, nil
}

func (h *TieredBudget) reserveParentTransfer(source string) (*TransferSlot, error) {
	if h.closed {
		return nil, ErrClosed
	}
	h.parent.mu.Lock()
	defer h.parent.mu.Unlock()
	headroom := h.transferHeadroomLocked(source)
	extra := 0
	if h.parent.hasSubpools.Load() && h.sourceSlots[source] == 0 {
		// Existing transfers cannot be revoked to make room. Only a source's
		// first transfer may use this bounded excess; the parent byte limits
		// and grant scheduler remain unchanged.
		extra = MaxSubpoolObjects + 1
	}
	if h.slots >= MaxTieredTransferSlots+extra || h.active+h.slots >= min(MaxTieredWaiters, MaxTieredGrants)-headroom+extra {
		h.parent.rejectQueueLocked()
		return nil, ErrQueueFull
	}
	slot, err := h.parent.reserveTransferLocked(max(1, h.parent.maxWaiters) - headroom + extra)
	if err != nil {
		return nil, err
	}
	h.slots++
	h.sourceSlots[source]++
	return slot, nil
}

func (h *TieredBudget) admitSharedAcquire() bool {
	h.parent.mu.Lock()
	defer h.parent.mu.Unlock()
	if h.active+h.slots >= min(MaxTieredWaiters, MaxTieredGrants)-h.transferHeadroomLocked("") {
		h.parent.rejectQueueLocked()
		return false
	}
	return true
}

// Reserve one place for each owner without a transfer while leaving a shared
// lane even for hierarchies configured with very small parent limits.
func (h *TieredBudget) transferHeadroomLocked(source string) int {
	if !h.arbiter.lendUnused {
		return 0
	}
	count := 0
	for name, rate := range h.arbiter.reservations {
		if rate > 0 && name != source && h.sourceSlots[name] == 0 {
			count++
		}
	}
	return min(count, h.parent.maxWaiters-1)
}

func (s *TieredTransferSlot) Acquire(ctx context.Context, want int64) (*TieredGrant, error) {
	return s.acquire(ctx, want, 0)
}

func (s *TieredTransferSlot) AcquireAtLeast(ctx context.Context, want, minimum int64) (*TieredGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return s.acquire(ctx, want, minimum)
}

func (s *TieredTransferSlot) AcquireFramed(ctx context.Context, want int64) (*TieredGrant, error) {
	return s.acquireMode(ctx, want, want, true)
}

func (s *TieredTransferSlot) acquire(ctx context.Context, want, minimum int64) (*TieredGrant, error) {
	return s.acquireMode(ctx, want, minimum, false)
}

func (s *TieredTransferSlot) acquireMode(ctx context.Context, want, minimum int64, framed bool) (*TieredGrant, error) {
	s.mu.Lock()
	if s.released {
		s.mu.Unlock()
		return nil, ErrSettled
	}
	if s.busy {
		s.mu.Unlock()
		s.hierarchy.mu.Lock()
		closed := s.hierarchy.closed
		s.hierarchy.mu.Unlock()
		if closed {
			return nil, ErrClosed
		}
		return nil, ErrQueueFull
	}
	s.busy = true
	s.mu.Unlock()

	var child *Budget
	if s.child != nil {
		child = s.child.budget
	}
	grant, err := s.hierarchy.acquireMode(ctx, child, s.child, s.source, want, minimum, true, framed)
	if err != nil {
		s.finish()
	} else {
		grant.transfer = s
	}
	return grant, err
}

func (s *TieredTransferSlot) finish() {
	s.mu.Lock()
	s.busy = false
	free := s.released && !s.freed
	if free {
		s.freed = true
	}
	s.mu.Unlock()
	if free {
		s.free()
	}
}

func (h *TieredBudget) releaseSlot(source string, parent *TransferSlot) {
	h.mu.Lock()
	parent.Release()
	h.slots--
	h.sourceSlots[source]--
	if h.sourceSlots[source] == 0 {
		delete(h.sourceSlots, source)
	}
	h.mu.Unlock()
}

func (s *TieredTransferSlot) Release() {
	s.mu.Lock()
	if s.released {
		s.mu.Unlock()
		return
	}
	s.released = true
	free := !s.busy && !s.freed
	if free {
		s.freed = true
	}
	s.mu.Unlock()
	if free {
		s.free()
	}
}

func (s *TieredTransferSlot) free() {
	if s.child != nil {
		s.child.Release()
	}
	s.hierarchy.releaseSlot(s.source, s.parent)
	if s.onFree != nil {
		s.onFree()
	}
}

// TieredBurstLease protects the minimum burst at both tiers. Release is
// idempotent and remains valid after Close.
type TieredBurstLease struct {
	child  *BurstLease
	parent *BurstLease
	once   sync.Once
}

func (h *TieredBudget) ProtectMinimumBurst(minimum int64) (*TieredBurstLease, error) {
	return h.protectMinimumBurst(nil, minimum)
}

func (c *ClassBudget) ProtectMinimumBurst(minimum int64) (*TieredBurstLease, error) {
	return c.hierarchy.protectMinimumBurst(c.budget, minimum)
}

func (h *TieredBudget) protectMinimumBurst(child *Budget, minimum int64) (*TieredBurstLease, error) {
	var childLease *BurstLease
	var err error
	if child != nil {
		childLease, err = child.ProtectMinimumBurst(minimum)
		if err != nil {
			return nil, err
		}
	}
	parentLease, err := h.parent.ProtectMinimumBurst(minimum)
	if err != nil {
		if childLease != nil {
			childLease.Release()
		}
		return nil, err
	}
	return &TieredBurstLease{child: childLease, parent: parentLease}, nil
}

func (l *TieredBurstLease) Release() {
	l.once.Do(func() {
		if l.child != nil {
			l.child.Release()
		}
		l.parent.Release()
	})
}
