// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"container/list"
	"context"
	"time"
)

const globalParentSource = "\x00global"
const bestEffortParentSource = "\x00best-effort"

type parentClassQueue struct {
	waiters      list.List
	active       int
	waiting      int
	reservedRate int64
}

type parentRequest struct {
	ctx     context.Context
	source  string
	elem    *list.Element
	permit  *parentPermit
	started bool
	ready   chan error
}

type parentPermit struct {
	arbiter  *parentArbiter
	source   string
	released bool
}

type reservedDemandEvidence struct {
	events uint64
	last   time.Time
}

// parentArbiter admits at most a fair share of parent waiters and grants from
// each source. It rotates across ready named children and direct-global.
type parentArbiter struct {
	// All scheduling state shares parent.mu so readiness changes and parent
	// grants cannot race. No child locks are taken by the scheduler.
	parent         *Budget
	queues         map[string]*parentClassQueue
	order          []string
	next           int
	bestEffortRate int64

	queued         int
	totalActive    int
	totalWaiting   int
	maxActive      int
	maxWaiting     int
	perActive      int
	perWaiting     int
	lendUnused     bool
	reservations   map[string]int64
	reservedDemand map[string]reservedDemandEvidence
	closed         bool
}

func newParentArbiter(parent *Budget) *parentArbiter {
	a := &parentArbiter{
		parent: parent, queues: make(map[string]*parentClassQueue),
		reservations: make(map[string]int64),
		maxActive:    parent.maxOutstanding + parent.maxWaiters,
		maxWaiting:   parent.maxWaiters,
		perActive:    max(1, (parent.maxOutstanding+2)/3),
		perWaiting:   max(1, (parent.maxWaiters+2)/3),
	}
	parent.arbiter = a
	return a
}

func (a *parentArbiter) acquire(ctx context.Context, source string, want, minimum int64, slot *TransferSlot, reservedSlot bool) (*Grant, *parentPermit, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	req := &parentRequest{ctx: ctx, source: source, ready: make(chan error, 1)}
	a.parent.mu.Lock()
	if a.closed {
		a.parent.mu.Unlock()
		return nil, nil, ErrClosed
	}
	queue := a.queueForLocked(source)
	if !reservedSlot && (queue.waiters.Len() >= MaxClassWaiters || a.queued >= MaxTieredWaiters) {
		a.parent.mu.Unlock()
		return nil, nil, ErrQueueFull
	}
	req.elem = queue.waiters.PushBack(req)
	a.queued++
	a.pumpLocked()
	a.parent.mu.Unlock()

	select {
	case <-ctx.Done():
		a.cancel(req)
		return nil, nil, ctx.Err()
	case err := <-req.ready:
		if err != nil {
			return nil, nil, err
		}
		if err := a.start(req); err != nil {
			return nil, nil, err
		}
		grant, err := acquireTier(ctx, a.parent, slot, want, minimum, reservedSlot, source)
		a.parentReturned(req.permit, err == nil)
		if err != nil {
			return nil, nil, err
		}
		return grant, req.permit, nil
	}
}

func (a *parentArbiter) queueForLocked(source string) *parentClassQueue {
	if queue := a.queues[source]; queue != nil {
		return queue
	}
	queue := &parentClassQueue{reservedRate: a.reservations[source]}
	a.queues[source] = queue
	a.order = append(a.order, source)
	return queue
}

func (a *parentArbiter) pumpLocked() {
	defer a.refreshBestEffortLocked()
	if a.closed || len(a.order) == 0 {
		return
	}
	for a.totalWaiting < a.maxWaiting && a.totalActive < a.maxActive && a.queued > 0 {
		dispatched := false
		for checked := 0; checked < len(a.order); checked++ {
			if a.next >= len(a.order) {
				a.next = 0
			}
			index := a.next
			a.next = (a.next + 1) % len(a.order)
			queue := a.queues[a.order[index]]
			if queue == nil || queue.waiters.Len() == 0 ||
				queue.active >= a.perActive || queue.waiting >= a.perWaiting {
				continue
			}
			reserved := a.lendUnused && queue.reservedRate > 0
			if (!reserved || queue.active > 0) && !a.sharedPermitAvailableLocked() {
				continue
			}
			element := queue.waiters.Front()
			req := element.Value.(*parentRequest)
			queue.waiters.Remove(element)
			req.elem = nil
			a.queued--
			if reserved && queue.waiting == 0 && a.totalActive > queue.active {
				evidence := a.reservedDemand[req.source]
				if evidence.events < ^uint64(0) {
					evidence.events++
				}
				evidence.last = a.parent.now()
				a.reservedDemand[req.source] = evidence
			}
			queue.active++
			queue.waiting++
			a.totalActive++
			a.totalWaiting++
			req.permit = &parentPermit{arbiter: a, source: req.source}
			req.ready <- nil
			dispatched = true
			break
		}
		if !dispatched {
			return
		}
	}
}

func (a *parentArbiter) sharedPermitAvailableLocked() bool {
	if !a.lendUnused {
		return true
	}
	owners, shared := 0, a.totalActive
	for source, rate := range a.reservations {
		if rate > 0 {
			owners++
			if queue := a.queues[source]; queue != nil && queue.active > 0 {
				shared--
			}
		}
	}
	// Count excess permits from reserved sources too. Their first permit has
	// an owner lane; excess must leave room for idle owners to return.
	return owners == 0 || shared < max(1, min(a.parent.maxOutstanding, a.maxWaiting)-owners)
}

func (a *parentArbiter) refreshBestEffortLocked() {
	if !a.lendUnused {
		return
	}
	reservedReady := int64(0)
	for _, queue := range a.queues {
		if queue.waiting > 0 {
			reservedReady += queue.reservedRate
		}
	}
	rate := a.parent.policy.Rate - reservedReady
	if a.bestEffortRate != rate {
		a.bestEffortRate = rate
		a.parent.refreshParentPriorityLocked()
	}
}

func (a *parentArbiter) priorityLocked(source string) (string, int64) {
	if !a.lendUnused {
		return "", 0
	}
	if rate := a.reservations[source]; rate > 0 {
		return source, rate
	}
	return bestEffortParentSource, a.bestEffortRate
}

func (a *parentArbiter) configureLocked(reservations map[string]int64, lendUnused bool) {
	if a.reservedDemand == nil {
		a.reservedDemand = make(map[string]reservedDemandEvidence)
	}
	for name := range a.reservedDemand {
		if _, retained := reservations[name]; !retained {
			delete(a.reservedDemand, name)
		}
	}
	a.reservations = reservations
	a.lendUnused = lendUnused
	for name, queue := range a.queues {
		queue.reservedRate = a.reservations[name]
	}
	a.parent.setPriorityModeLocked(lendUnused)
	a.pumpLocked()
	a.parent.refreshParentPriorityLocked()
}

func (a *parentArbiter) start(req *parentRequest) error {
	a.parent.mu.Lock()
	defer a.parent.mu.Unlock()
	if req.permit == nil || req.permit.released {
		return ErrClosed
	}
	if a.closed {
		a.releaseLocked(req.permit, true)
		a.pruneLocked(req.source)
		a.pumpLocked()
		return ErrClosed
	}
	if err := req.ctx.Err(); err != nil {
		a.releaseLocked(req.permit, true)
		a.pruneLocked(req.source)
		a.pumpLocked()
		return err
	}
	req.started = true
	return nil
}

func (a *parentArbiter) cancel(req *parentRequest) {
	a.parent.mu.Lock()
	if req.elem != nil {
		queue := a.queues[req.source]
		queue.waiters.Remove(req.elem)
		req.elem = nil
		a.queued--
		a.pruneLocked(req.source)
		a.pumpLocked()
	} else if req.permit != nil && !req.started {
		a.releaseLocked(req.permit, true)
		a.pruneLocked(req.source)
		a.pumpLocked()
	}
	a.parent.mu.Unlock()
}

func (a *parentArbiter) parentReturned(permit *parentPermit, granted bool) {
	a.parent.mu.Lock()
	queue := a.queues[permit.source]
	queue.waiting--
	a.totalWaiting--
	if !granted {
		a.releaseLocked(permit, false)
	}
	a.pruneLocked(permit.source)
	a.pumpLocked()
	a.parent.mu.Unlock()
}

func (a *parentArbiter) release(permit *parentPermit) {
	a.parent.mu.Lock()
	a.releaseLocked(permit, false)
	a.pruneLocked(permit.source)
	a.pumpLocked()
	a.parent.mu.Unlock()
}

// releaseLocked removes one dispatched parent reservation. waiting indicates
// that the parent Acquire call has not returned yet.
func (a *parentArbiter) releaseLocked(permit *parentPermit, waiting bool) {
	if permit.released {
		return
	}
	permit.released = true
	queue := a.queues[permit.source]
	queue.active--
	a.totalActive--
	if waiting {
		queue.waiting--
		a.totalWaiting--
	}
}

func (a *parentArbiter) pruneLocked(source string) {
	queue := a.queues[source]
	if queue == nil || queue.waiters.Len() != 0 || queue.active != 0 {
		return
	}
	delete(a.queues, source)
	for i, name := range a.order {
		if name != source {
			continue
		}
		a.order = append(a.order[:i], a.order[i+1:]...)
		if i < a.next {
			a.next--
		}
		if a.next >= len(a.order) {
			a.next = 0
		}
		break
	}
}

func (a *parentArbiter) close() {
	a.parent.mu.Lock()
	if a.closed {
		a.parent.mu.Unlock()
		return
	}
	a.closed = true
	for _, queue := range a.queues {
		for element := queue.waiters.Front(); element != nil; {
			next := element.Next()
			req := element.Value.(*parentRequest)
			queue.waiters.Remove(element)
			req.elem = nil
			req.ready <- ErrClosed
			element = next
		}
	}
	a.queued = 0
	a.order = nil
	a.next = 0
	a.parent.mu.Unlock()
}

func (a *parentArbiter) queueStats() (queued, waiting int) {
	a.parent.mu.Lock()
	defer a.parent.mu.Unlock()
	return a.queued, a.totalWaiting
}
