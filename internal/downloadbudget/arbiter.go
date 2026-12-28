// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"container/list"
	"context"
	"maps"
	"time"
)

const globalParentSource = "\x00global"
const bestEffortParentSource = "\x00best-effort"

type parentClassQueue struct {
	waiters       list.List
	active        int
	waiting       int
	reservedRate  int64
	reservedReady bool
}

type parentRequest struct {
	ctx     context.Context
	source  string
	elem    *list.Element
	permit  *parentPermit
	started bool
	ready   chan error
	want    int64
	minimum int64
	framed  bool
	waiter  *waiter
}

type parentPermit struct {
	arbiter  *parentArbiter
	source   string
	released bool
}

type reservedDemandEvidence struct {
	events             uint64
	last               time.Time
	lastShareReduction time.Time
	lastRateReduction  int64
}

type handoffCredit struct {
	remaining time.Duration
	until     time.Time
}

func (h handoffCredit) available(now time.Time) time.Duration {
	if h.until.IsZero() {
		return h.remaining
	}
	return max(0, h.until.Sub(now))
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
	pricingRate    int64
	pricingRefresh time.Time
	handoffs       map[string]handoffCredit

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
	issuedBySource map[string]int
	globalIssued   int
	grantOwners    map[string]struct{}
	pendingGrants  map[string]struct{}
	idleOwners     int
	pendingIdle    int
	waiterRoom     chan struct{}
	closed         bool
}

func (a *parentArbiter) idleGrantOwnersLocked(owners map[string]struct{}) int {
	idle := 0
	for owner := range owners {
		if a.sourceGrantCountLocked(owner) == 0 {
			idle++
		}
	}
	return idle
}

func (a *parentArbiter) stageOwnersLocked(owners map[string]struct{}) {
	a.pendingGrants = owners
	a.pendingIdle = a.idleGrantOwnersLocked(owners)
	a.refreshBestEffortLocked()
	a.signalWaiterRoomLocked()
	a.parent.wakeSelected()
}

func (a *parentArbiter) sourceHasWaiterLocked(source string) bool {
	if source == globalParentSource && a.parent.legacyWaiters > 0 {
		return true
	}
	queue := a.queues[source]
	return queue != nil && queue.waiting > 0
}

func (a *parentArbiter) idleWaiterOwnersLocked(owners map[string]struct{}, except string) int {
	idle := 0
	for name := range owners {
		if name == except {
			continue
		}
		if !a.sourceHasWaiterLocked(name) {
			idle++
		}
	}
	return idle
}

func (a *parentArbiter) waiterRoomLocked(source string) bool {
	if source == "" {
		source = globalParentSource
	}
	used := a.parent.legacyWaiters + a.totalWaiting
	maxLanes := max(len(a.pendingGrants), len(a.grantOwners))
	if used < a.maxWaiting-maxLanes {
		return true
	}
	owner := ""
	if !a.sourceHasWaiterLocked(source) {
		owner = source
	}
	headroom := max(a.idleWaiterOwnersLocked(a.grantOwners, owner), a.idleWaiterOwnersLocked(a.pendingGrants, owner))
	return used < a.maxWaiting-headroom
}

func (a *parentArbiter) canStageWaiterOwnersLocked(owners map[string]struct{}) bool {
	return a.parent.legacyWaiters+a.totalWaiting+a.idleWaiterOwnersLocked(owners, "") <= a.maxWaiting
}

func (a *parentArbiter) waiterRoomChangedLocked() <-chan struct{} {
	if a.waiterRoom == nil {
		a.waiterRoom = make(chan struct{})
	}
	return a.waiterRoom
}

func (a *parentArbiter) signalWaiterRoomLocked() {
	if a.waiterRoom != nil {
		close(a.waiterRoom)
		a.waiterRoom = nil
	}
}

func (a *parentArbiter) grantRoomLocked(source string) bool {
	free := a.parent.maxOutstanding - a.parent.outstanding
	if free <= 0 {
		return false
	}
	if free > max(a.pendingIdle, a.idleOwners) {
		return true
	}
	// An idle owner can spend its own lane, but not another owner's.
	if source == "" {
		source = globalParentSource
	}
	idle := a.sourceGrantCountLocked(source) == 0
	_, pending := a.pendingGrants[source]
	_, live := a.grantOwners[source]
	return (free > a.pendingIdle || (idle && pending)) &&
		(free > a.idleOwners || (idle && live))
}

func (a *parentArbiter) sourceGrantCountLocked(source string) int {
	if source == globalParentSource {
		return a.globalIssued
	}
	return a.issuedBySource[source]
}

func (a *parentArbiter) changeGrantCountLocked(source string, delta int) {
	before := a.sourceGrantCountLocked(source)
	after := before + delta
	if source == globalParentSource {
		a.globalIssued = after
	} else if after == 0 {
		delete(a.issuedBySource, source)
	} else {
		if a.issuedBySource == nil {
			a.issuedBySource = make(map[string]int)
		}
		a.issuedBySource[source] = after
	}
	if before != 0 && after != 0 {
		return
	}
	if _, ok := a.grantOwners[source]; ok {
		a.idleOwners -= delta
	}
	if _, ok := a.pendingGrants[source]; ok {
		a.pendingIdle -= delta
	}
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

func (a *parentArbiter) acquire(ctx context.Context, source string, want, minimum int64, reservedSlot bool) (*Grant, *parentPermit, error) {
	return a.acquireMode(ctx, source, want, minimum, reservedSlot, false)
}

func (a *parentArbiter) acquireFramed(ctx context.Context, source string, want int64, reservedSlot bool) (*Grant, *parentPermit, error) {
	return a.acquireMode(ctx, source, want, want, reservedSlot, true)
}

func (a *parentArbiter) acquireMode(ctx context.Context, source string, want, minimum int64, reservedSlot, framed bool) (*Grant, *parentPermit, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	req := &parentRequest{
		ctx: ctx, source: source, want: want, minimum: minimum,
		framed: framed, ready: make(chan error, 1),
	}
	if !framed {
		req.want = min(req.want, MaxChunk)
	}
	a.parent.mu.Lock()
	if a.closed {
		a.parent.mu.Unlock()
		return nil, nil, ErrClosed
	}
	queue := a.queueForLocked(source)
	if !reservedSlot && (queue.waiters.Len() >= MaxClassWaiters || a.queued >= MaxTieredWaiters) {
		a.parent.rejectQueueLocked()
		a.parent.mu.Unlock()
		return nil, nil, ErrQueueFull
	}
	req.elem = queue.waiters.PushBack(req)
	a.queued++
	a.pumpLocked()
	waitCounted := req.elem != nil
	if waitCounted {
		a.parent.countWaitLocked()
	}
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
		grant, err := a.parent.acquireEnrolled(ctx, req.want, minimum, reservedSlot, source, false, "", 0, waitCounted, req.waiter, framed)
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
	a.refreshBestEffortLocked()
	if a.closed || len(a.order) == 0 {
		return
	}
	for a.totalWaiting+a.parent.legacyWaiters < a.maxWaiting && a.totalActive < a.maxActive && a.queued > 0 {
		dispatched := false
		for checked := 0; checked < len(a.order); checked++ {
			if a.next >= len(a.order) {
				a.next = 0
			}
			index := a.next
			a.next = (a.next + 1) % len(a.order)
			queue := a.queues[a.order[index]]
			if queue == nil || queue.waiters.Len() == 0 ||
				queue.active >= a.perActive || queue.waiting >= a.perWaiting ||
				!a.waiterRoomLocked(a.order[index]) {
				continue
			}
			reserved := a.lendUnused && queue.reservedRate > 0
			if !a.sharedPermitAvailableLocked() && (queue.active != 0 ||
				(!reserved && !a.firstPhysicalGrantAvailableLocked(a.order[index]))) {
				continue
			}
			element := queue.waiters.Front()
			req := element.Value.(*parentRequest)
			queue.waiters.Remove(element)
			req.elem = nil
			a.queued--
			if err := req.ctx.Err(); err != nil {
				req.ready <- err
				a.pruneLocked(req.source)
				dispatched = true
				break
			}
			waitMinimum := req.minimum
			waitWant := req.want
			if req.framed {
				waitMinimum = min(waitMinimum, a.parent.policy.Burst)
				waitWant = min(waitWant, a.parent.policy.Burst)
			}
			if waitMinimum > a.parent.policy.Burst {
				req.ready <- ErrInvalid
				a.pruneLocked(req.source)
				dispatched = true
				break
			}
			queue.active++
			queue.waiting++
			a.totalActive++
			a.totalWaiting++
			// Enroll in byte arbitration before publishing readiness or
			// waking the caller; neither peer may spend the refill first.
			key, rate := a.priorityLocked(req.source)
			req.waiter = a.parent.enqueueWaiterLocked(waitWant, req.source, key, rate, rate > 0, false, false)
			if req.framed {
				req.waiter.framedLimit = req.want
			}
			req.waiter.arbitrated = true
			if reserved {
				a.refreshBestEffortLocked()
			}
			a.parent.wakeSelected()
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

func (a *parentArbiter) firstPhysicalGrantAvailableLocked(source string) bool {
	_, live := a.grantOwners[source]
	_, pending := a.pendingGrants[source]
	// Waiting requests can exhaust the shared permit limit without holding
	// any physical grants. Let an idle source use its protected grant lane.
	return (live || pending) && a.sourceGrantCountLocked(source) == 0 && a.grantRoomLocked(source)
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
	now := a.parent.now()
	var ready, previouslyReady, newlyReadyRate, recentlyReady int64
	var newlyReady [MaxTieredClasses]string
	events := newlyReady[:0]
	var next time.Time
	for source, rate := range a.reservations {
		queue := a.queues[source]
		canGrant := queue != nil && queue.waiting > 0 && a.grantRoomLocked(source)
		if queue != nil && queue.reservedReady {
			previouslyReady += rate
		}
		if canGrant {
			ready += rate
			if !queue.reservedReady {
				newlyReadyRate += rate
				if a.totalActive > queue.active {
					events = append(events, source)
				}
			}
		}
		if h, ok := a.handoffs[source]; ok {
			left := h.available(now)
			switch {
			case left == 0:
				delete(a.handoffs, source)
			case queue != nil && queue.waiting > 0:
				// A queued waiter does not spend handoff credit. Save it
				// for the gap between issuing a grant and the next wait.
				a.handoffs[source] = handoffCredit{remaining: left}
			default:
				until := now.Add(left)
				a.handoffs[source] = handoffCredit{until: until}
				recentlyReady += rate
				if next.IsZero() || until.Before(next) {
					next = until
				}
			}
		}
		if queue != nil {
			queue.reservedReady = canGrant
		}
	}
	price := a.parent.policy.Rate - ready - recentlyReady
	for _, source := range events {
		evidence := a.reservedDemand[source]
		if evidence.events < ^uint64(0) {
			evidence.events++
		}
		evidence.last = now
		// Attribute a reduction only when no other owner's loss of
		// readiness offsets it in the same scheduling update.
		if ready-previouslyReady == newlyReadyRate && a.pricingRate-price == newlyReadyRate {
			evidence.lastShareReduction = now
			evidence.lastRateReduction = a.reservations[source]
		}
		a.reservedDemand[source] = evidence
	}
	previousRefresh := a.pricingRefresh
	a.pricingRefresh = next
	if a.pricingRate != price {
		a.pricingRate = price
		if service := a.parent.priorityService[bestEffortParentSource]; service != nil {
			service.rebase(price, a.parent.priorityTime)
		}
		a.parent.refreshParentPriorityLocked()
	} else if previousRefresh != next {
		a.parent.wakePricingWaiter()
	}
}

func (a *parentArbiter) priorityLocked(source string) (string, int64) {
	if !a.lendUnused {
		return "", 0
	}
	if rate := a.reservations[source]; rate > 0 {
		return source, rate
	}
	return bestEffortParentSource, a.pricingRate
}

func (a *parentArbiter) configureLocked(reservations map[string]int64, grantOwners map[string]struct{}, lendUnused, parentRateChanged bool) {
	if a.reservedDemand == nil {
		a.reservedDemand = make(map[string]reservedDemandEvidence)
	}
	for name := range a.reservedDemand {
		if _, retained := reservations[name]; !retained {
			delete(a.reservedDemand, name)
		}
	}
	if a.lendUnused && lendUnused && (parentRateChanged || !maps.Equal(a.reservations, reservations)) {
		// Old grants still settle their bytes, but their virtual debt was
		// computed at the old weights and cannot carry into the new epoch.
		a.parent.priorityService = make(map[string]*priorityService)
		a.parent.priorityTime = 0
	}
	if !a.lendUnused || !lendUnused || parentRateChanged || !maps.Equal(a.reservations, reservations) {
		clear(a.handoffs)
		a.pricingRefresh = time.Time{}
	}
	a.reservations = reservations
	a.grantOwners = grantOwners
	a.idleOwners = a.idleGrantOwnersLocked(grantOwners)
	a.lendUnused = lendUnused
	for name, queue := range a.queues {
		queue.reservedRate = a.reservations[name]
		if !lendUnused || queue.reservedRate == 0 {
			queue.reservedReady = false
		}
	}
	a.parent.setPriorityModeLocked(lendUnused)
	a.pumpLocked()
	a.signalWaiterRoomLocked()
	a.parent.refreshParentPriorityLocked()
}

func (a *parentArbiter) start(req *parentRequest) error {
	a.parent.mu.Lock()
	defer a.parent.mu.Unlock()
	if req.permit == nil || req.permit.released {
		return ErrClosed
	}
	if a.closed {
		a.parent.remove(req.waiter)
		a.releaseLocked(req.permit)
		a.pruneLocked(req.source)
		a.pumpLocked()
		return ErrClosed
	}
	if err := req.ctx.Err(); err != nil {
		a.parent.remove(req.waiter)
		a.releaseLocked(req.permit)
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
		a.parent.remove(req.waiter)
		a.releaseLocked(req.permit)
		a.pruneLocked(req.source)
		a.pumpLocked()
	}
	a.parent.mu.Unlock()
}

func (a *parentArbiter) parentReturned(permit *parentPermit, granted bool) {
	a.parent.mu.Lock()
	if !granted {
		a.releaseLocked(permit)
	}
	a.pruneLocked(permit.source)
	a.pumpLocked()
	a.parent.mu.Unlock()
}

func (a *parentArbiter) noteHandoffLocked(source string, now time.Time, written int64) {
	rate := a.reservations[source]
	if !a.lendUnused || rate == 0 {
		return
	}
	if a.handoffs == nil {
		a.handoffs = make(map[string]handoffCredit)
	}
	// Only settled service buys handoff time; small writes and refunded
	// grants cannot keep the owner's full weight continuously active.
	earned := time.Duration((written*int64(time.Second)-1)/rate + 1)
	credit := min(20*time.Millisecond, a.handoffs[source].available(now)+earned)
	a.handoffs[source] = handoffCredit{remaining: credit}
}

func (a *parentArbiter) release(permit *parentPermit) {
	a.parent.mu.Lock()
	a.releaseLocked(permit)
	a.pruneLocked(permit.source)
	a.pumpLocked()
	a.parent.mu.Unlock()
}

// releaseLocked removes a dispatched permit after its byte waiter leaves.
func (a *parentArbiter) releaseLocked(permit *parentPermit) {
	if permit.released {
		return
	}
	permit.released = true
	queue := a.queues[permit.source]
	queue.active--
	a.totalActive--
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
