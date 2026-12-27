// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package downloadbudget provides a bounded, process-owned byte grant budget.
// Serving tracks unpaced requests and uses the configured budget to pace
// eligible HTTP response bodies.
//
// A budget starts with one burst of credit and accrues at its current rate.
// Reconfiguration accrues at the previous rate and clamps, but never tops up,
// credit. Settled grants refund only bytes not written, capped at the current
// burst. Existing reservations remain charged across policy changes and Close.
// Delayed use means grants alone cannot enforce an exact acceptance-time
// envelope: in addition to the credit and refill available during an interval,
// bytes reserved before that interval may be accepted during it. That exposure
// is bounded by MaxChunk times the sum of the configured outstanding grant
// and waiter limits. If the caller settles when an output writer accepts
// bytes, transport or writer buffering can delay their actual emission; this
// package does not bound that additional exposure.
//
// Requests use bounded tiny-, short- and large-grant FIFO queues. At most
// eight tiny grants overtake a waiting short grant, and at most eight tiny or
// short grants overtake a waiting large grant. A chunk holder must settle before
// requesting another chunk. Progress is conditional on
// holders settling and the clock advancing; stalled holders cannot safely be
// revoked and can occupy every slot indefinitely. Callers must bound their
// write operations and settle all grants. No connection or application-wide
// lock is held while a grant holder performs I/O.
// When credit is depleted, large requests wait for a small rate-dependent
// batch rather than obtaining one byte at a time. At low rates the batch is
// capped to about 100ms of refill, or one byte if that takes longer. Smaller
// requests and bursts are capped by their own sizes. AcquireAtLeast can
// accumulate a larger minimum in fair batches while other waiters progress.
//
// An acquisition that cannot immediately proceed returns ErrQueueFull when
// the bounded queue is full, or waits until granted, its context is cancelled,
// or Close is called. Cancellation removes the waiter but does not revoke a
// grant already returned to its caller. Close wakes all queued callers, rejects
// new acquisitions and reconfiguration, and still accepts grant settlements.
package downloadbudget

import (
	"container/list"
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

const (
	// Limits bound arithmetic and per-grant and queue resource consumption.
	MaxRate        int64 = 1 << 30
	MaxBurst       int64 = 16 << 20
	MaxChunk       int64 = 64 << 10
	MaxWaiters           = 1024
	MaxOutstanding       = 1024
	minBatch       int64 = 64
	shortGrant     int64 = 4 << 10
	shortStreakMax       = 8
	scale          int64 = int64(time.Second)
)

var (
	ErrInvalid   = errors.New("download budget: invalid argument")
	ErrQueueFull = errors.New("download budget: waiter queue full")
	ErrClosed    = errors.New("download budget: closed")
	ErrSettled   = errors.New("download budget: grant already settled")
)

// Policy specifies whole body bytes per second and burst bytes.
type Policy struct {
	Rate  int64
	Burst int64
}

func (p Policy) valid() bool {
	return p.Rate > 0 && p.Rate <= MaxRate && p.Burst > 0 && p.Burst <= MaxBurst
}

// Budget is one stable process-owned bucket. It must not be copied.
//
// Grants are reservations, not evidence that bytes were emitted. A caller
// must settle every grant, including on cancellation and write errors. A
// stalled holder retains its slot indefinitely; if all slots are held,
// waiters cannot progress until a holder settles. The owner must bound write
// duration and settle grants; this package never revokes in-flight writes.
type Budget struct {
	mu              sync.Mutex
	policy          Policy
	minimumBurst    int64
	burstHolders    map[int64]uint64
	credit          int64 // bytes scaled by one second, including fractions
	last            time.Time
	now             func() time.Time
	tinyWaiters     list.List
	shortWaiters    list.List
	largeWaiters    list.List
	priorityTiny    list.List
	priorityShort   list.List
	priorityLarge   list.List
	priorityMode    bool
	arbiter         *parentArbiter
	priorityService map[string]*priorityService
	priorityTime    float64
	tinyStreak      int
	shortStreak     int
	maxWaiters      int
	maxOutstanding  int
	outstanding     int
	transfers       int // admitted transfers holding a TransferSlot
	reserved        int64
	chargedBytes    uint64
	recentCharges   *pacingChargeWindow
	waits           uint64
	queueRejected   uint64
	pendingDone     <-chan struct{}
	pendingBurst    int64
	closed          bool
}

type waiter struct {
	wake          chan struct{}
	elem          *list.Element
	class         grantClass
	priority      bool
	ownerPriority bool
	source        string
	priorityKey   string
	priorityRate  int64
	reserved      int64
	service       *priorityService
	provisional   float64
	virtualStart  float64
}

type priorityService struct {
	finish      float64
	provisional float64
	tinyStreak  int
	shortStreak int
}

func (b *Budget) setPriorityModeLocked(enabled bool) {
	if b.priorityMode == enabled {
		return
	}
	if enabled {
		for _, queue := range []*list.List{&b.tinyWaiters, &b.shortWaiters, &b.largeWaiters} {
			for element := queue.Front(); element != nil; {
				next := element.Next()
				w := element.Value.(*waiter)
				if w.ownerPriority {
					queue.Remove(element)
					w.elem = b.priorityQueue(w.class).PushBack(w)
					w.priority = true
				}
				element = next
			}
		}
	} else if b.priorityMode != enabled {
		b.refill(b.now())
		for _, queue := range []*list.List{&b.priorityTiny, &b.priorityShort, &b.priorityLarge} {
			for element := queue.Front(); element != nil; {
				next := element.Next()
				w := element.Value.(*waiter)
				queue.Remove(element)
				w.priority = false
				if w.reserved > 0 {
					b.credit = min(b.policy.Burst*scale, b.credit+w.reserved*scale)
					b.reserved -= w.reserved
					w.reserved = 0
					w.service, w.provisional = nil, 0
				}
				switch w.class {
				case tinyClass:
					w.elem = b.tinyWaiters.PushBack(w)
				case shortClass:
					w.elem = b.shortWaiters.PushBack(w)
				case largeClass:
					w.elem = b.largeWaiters.PushBack(w)
				}
				element = next
			}
		}
	}
	b.priorityMode = enabled
	b.priorityService = make(map[string]*priorityService)
	b.priorityTime = 0
	b.wakeSelected()
}

func (b *Budget) retainPriorityKeysLocked(allowed map[string]struct{}) {
	for key := range b.priorityService {
		if key == globalParentSource || key == bestEffortParentSource {
			continue
		}
		if _, ok := allowed[key]; !ok {
			delete(b.priorityService, key)
		}
	}
}

func (b *Budget) refreshParentPriorityLocked() {
	for _, queue := range []*list.List{
		&b.tinyWaiters, &b.shortWaiters, &b.largeWaiters,
		&b.priorityTiny, &b.priorityShort, &b.priorityLarge,
	} {
		for element := queue.Front(); element != nil; {
			next := element.Next()
			w := element.Value.(*waiter)
			if w.source != "" {
				key, rate := b.arbiter.priorityLocked(w.source)
				if priority := rate > 0; w.priority != priority || w.priorityKey != key {
					b.detachWaiter(w)
					w.priority = priority
					if priority {
						w.elem = b.priorityQueue(w.class).PushBack(w)
					} else {
						w.elem = b.normalQueue(w.class).PushBack(w)
					}
				}
				w.priorityKey, w.priorityRate = key, rate
			}
			element = next
		}
	}
	b.wakeSelected()
}

func (b *Budget) normalQueue(class grantClass) *list.List {
	switch class {
	case tinyClass:
		return &b.tinyWaiters
	case shortClass:
		return &b.shortWaiters
	default:
		return &b.largeWaiters
	}
}

func (b *Budget) priorityQueue(class grantClass) *list.List {
	switch class {
	case tinyClass:
		return &b.priorityTiny
	case shortClass:
		return &b.priorityShort
	default:
		return &b.priorityLarge
	}
}

func (b *Budget) reservePriority(w *waiter, bytes int64) {
	if !w.priority || w.priorityRate <= 0 || bytes <= 0 {
		return
	}
	service := b.priorityService[w.priorityKey]
	if service == nil {
		service = &priorityService{}
		b.priorityService[w.priorityKey] = service
	}
	if w.service != service {
		if w.service != nil {
			w.service.provisional = max(0, w.service.provisional-w.provisional)
			w.provisional = 0
		}
		w.virtualStart = max(b.priorityTime, service.finish+service.provisional)
	}
	// Anchor this reservation once. Outstanding bytes count as service,
	// but must not keep moving ahead of a source as the other sources run.
	service.finish = max(service.finish, b.priorityTime-service.provisional)
	charge := float64(bytes) / float64(w.priorityRate)
	w.service = service
	w.provisional += charge
	service.provisional += charge
}

type grantClass uint8

const (
	tinyClass grantClass = iota
	shortClass
	largeClass
)

// New starts with one full burst. Limits cannot be changed after creation.
func New(policy Policy, maxWaiters, maxOutstanding int) (*Budget, error) {
	return newBudget(policy, maxWaiters, maxOutstanding, time.Now)
}

func newBudget(policy Policy, maxWaiters, maxOutstanding int, now func() time.Time) (*Budget, error) {
	if !policy.valid() || maxWaiters < 0 || maxWaiters > MaxWaiters ||
		maxOutstanding < 1 || maxOutstanding > MaxOutstanding {
		return nil, ErrInvalid
	}
	return &Budget{
		policy: policy, credit: policy.Burst * scale, last: now(), now: now,
		maxWaiters: maxWaiters, maxOutstanding: maxOutstanding,
	}, nil
}

// refill holds mu. It caps elapsed time before multiplying, avoiding overflow
// even after a very long idle period or with a clock that moves backwards.
func (b *Budget) refill(now time.Time) {
	if !now.After(b.last) {
		return
	}
	elapsed := now.Sub(b.last)
	b.last = now
	capacity := b.policy.Burst * scale
	missing := capacity - b.credit
	if missing <= 0 {
		return
	}
	untilFull := (missing-1)/b.policy.Rate + 1
	if int64(elapsed) >= untilFull {
		b.credit = capacity
	} else {
		b.credit += int64(elapsed) * b.policy.Rate
	}
}

func (b *Budget) selected() *list.Element {
	if b.priorityTiny.Len()+b.priorityShort.Len()+b.priorityLarge.Len() > 0 {
		// Weight sources by bytes first; otherwise size-class streaks can
		// overrule a source's configured share for the entire busy period.
		queues := [...]*list.List{&b.priorityTiny, &b.priorityShort, &b.priorityLarge}
		key, earliest := "", math.Inf(1)
		var heads [3]*list.Element
		for class, queue := range queues {
			for element := queue.Front(); element != nil; element = element.Next() {
				w := element.Value.(*waiter)
				if w.priorityKey != key || heads[class] == nil {
					start := b.priorityTime
					if service := b.priorityService[w.priorityKey]; service != nil {
						start = max(start, service.finish+service.provisional)
					}
					if start < earliest {
						key, earliest = w.priorityKey, start
						heads = [3]*list.Element{}
					}
					if key == w.priorityKey && heads[class] == nil {
						heads[class] = element
					}
				}
			}
		}
		service := b.priorityService[key]
		if service == nil {
			service = &priorityService{}
		}
		return heads[selectGrantClass(heads[tinyClass] != nil, heads[shortClass] != nil, heads[largeClass] != nil,
			service.tinyStreak, service.shortStreak)]
	}
	if b.bestEffortPaused() {
		return nil
	}
	return selectGrantQueue(&b.tinyWaiters, &b.shortWaiters, &b.largeWaiters, b.tinyStreak, b.shortStreak).Front()
}

func (b *Budget) bestEffortPaused() bool {
	return b.arbiter != nil && b.arbiter.lendUnused && b.arbiter.bestEffortRate == 0
}

func selectGrantQueue(tiny, short, large *list.List, tinyStreak, shortStreak int) *list.List {
	queues := [...]*list.List{tiny, short, large}
	return queues[selectGrantClass(tiny.Len() > 0, short.Len() > 0, large.Len() > 0, tinyStreak, shortStreak)]
}

func selectGrantClass(tiny, short, large bool, tinyStreak, shortStreak int) grantClass {
	switch {
	case large && shortStreak >= shortStreakMax:
		return largeClass
	case tiny && (!short || tinyStreak < shortStreakMax):
		return tinyClass
	case short:
		return shortClass
	default:
		return largeClass
	}
}

func (b *Budget) waiterCount() int {
	return b.tinyWaiters.Len() + b.shortWaiters.Len() + b.largeWaiters.Len() +
		b.priorityTiny.Len() + b.priorityShort.Len() + b.priorityLarge.Len()
}

func (b *Budget) wakeSelected() {
	if e := b.selected(); e != nil {
		select {
		case e.Value.(*waiter).wake <- struct{}{}:
		default:
		}
	}
}

func (b *Budget) wakeAll() {
	for _, q := range []*list.List{
		&b.priorityTiny, &b.priorityShort, &b.priorityLarge,
		&b.tinyWaiters, &b.shortWaiters, &b.largeWaiters,
	} {
		for e := q.Front(); e != nil; e = e.Next() {
			select {
			case e.Value.(*waiter).wake <- struct{}{}:
			default:
			}
		}
	}
}

// Reconfigure accrues at the old rate, then clamps credit to the new burst.
// Increasing the burst or rolling back never adds credit. Outstanding grants
// remain valid and continue to count against the same budget.
func (b *Budget) Reconfigure(policy Policy) error {
	if !policy.valid() {
		return ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrClosed
	}
	if b.pendingDone != nil {
		return ErrTransition
	}
	if policy.Burst < b.minimumBurst {
		return ErrInvalid
	}
	b.reconfigureLocked(policy)
	return nil
}

func (b *Budget) reconfigureLocked(policy Policy) {
	b.refill(b.now())
	b.policy = policy
	if capacity := policy.Burst * scale; b.credit > capacity {
		b.credit = capacity
	}
	b.wakeAll()
}

// BurstLease protects an active writer's minimum burst until Release. It must
// not be copied.
type BurstLease struct {
	budget  *Budget
	minimum int64
	once    sync.Once
}

// ProtectMinimumBurst prevents reconfiguration below minimum while the lease
// is held. Selection and policy changes are serialized by the budget lock.
func (b *Budget) ProtectMinimumBurst(minimum int64) (*BurstLease, error) {
	if minimum <= 0 || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	if b.policy.Burst < minimum || (b.pendingBurst != 0 && b.pendingBurst < minimum) {
		return nil, ErrInvalid
	}
	if b.burstHolders == nil {
		b.burstHolders = make(map[int64]uint64)
	}
	if b.burstHolders[minimum] == ^uint64(0) {
		return nil, ErrQueueFull
	}
	b.burstHolders[minimum]++
	b.minimumBurst = max(b.minimumBurst, minimum)
	return &BurstLease{budget: b, minimum: minimum}, nil
}

// Release is idempotent and remains valid after the budget is closed.
func (l *BurstLease) Release() {
	l.once.Do(func() {
		b := l.budget
		b.mu.Lock()
		defer b.mu.Unlock()
		b.burstHolders[l.minimum]--
		if b.burstHolders[l.minimum] == 0 {
			delete(b.burstHolders, l.minimum)
			if b.minimumBurst == l.minimum {
				b.minimumBurst = 0
				for minimum := range b.burstHolders {
					b.minimumBurst = max(b.minimumBurst, minimum)
				}
			}
		}
	})
}

// Acquire reserves up to want bytes, at most MaxChunk and the current burst.
// Requests are FIFO within tiny, short and large classes, not per response: callers
// rejoin at the tail for each chunk. Available whole bytes may yield a short grant once at least
// a bounded batch is available. The batch is about 10ms of refill, with a
// normal minimum of 64 bytes and maximum of MaxChunk; at low rates the minimum
// is reduced so it takes no more than about 100ms to refill, or one byte if
// that takes longer. It is also capped by want and the current burst. An already
// cancelled context is never admitted; after return the caller owns the grant
// even if the context subsequently expires.
func (b *Budget) Acquire(ctx context.Context, want int64) (*Grant, error) {
	return b.acquire(ctx, want, 0, false)
}

// TransferSlot reserves one place in the waiter queue for an admitted
// transfer, so its later chunk waits never fail with ErrQueueFull. Each slot
// has at most one waiter at a time, and the number of slots is capped by the
// budget's waiter limit, so the queue stays bounded at twice that limit.
// Release must be called once the transfer ends; it is idempotent.
type TransferSlot struct {
	budget *Budget
	once   sync.Once
}

// ReserveTransfer returns ErrQueueFull when every transfer slot is in use and
// ErrClosed after the budget is closed.
func (b *Budget) ReserveTransfer() (*TransferSlot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserveTransferLocked(max(1, b.maxWaiters))
}

func (b *Budget) reserveTransferLocked(limit int) (*TransferSlot, error) {
	if b.closed {
		return nil, ErrClosed
	}
	if b.transfers >= limit {
		if b.queueRejected < ^uint64(0) {
			b.queueRejected++
		}
		return nil, ErrQueueFull
	}
	b.transfers++
	return &TransferSlot{budget: b}, nil
}

// Acquire waits like Budget.Acquire but is never refused for a full queue.
// The caller bounds the wait with ctx.
func (s *TransferSlot) Acquire(ctx context.Context, want int64) (*Grant, error) {
	return s.budget.acquire(ctx, want, 0, true)
}

// AcquireAtLeast is Acquire with a minimum grant size.
func (s *TransferSlot) AcquireAtLeast(ctx context.Context, want, minimum int64) (*Grant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return s.budget.acquire(ctx, want, minimum, true)
}

// Release frees the slot. It remains valid after the budget is closed.
func (s *TransferSlot) Release() {
	s.once.Do(func() {
		s.budget.mu.Lock()
		s.budget.transfers--
		s.budget.mu.Unlock()
	})
}

// AcquireAtLeast reserves a grant of at least minimum bytes. It returns
// ErrInvalid if the minimum exceeds want, MaxChunk, or the current burst,
// including if a reconfiguration reduces the burst while the caller waits.
// A queued waiter accumulates credit in fair batches until its minimum is
// met, rejoining its class queue after each incomplete batch. Cancellation,
// close or an invalidating policy change refunds any accumulated credit,
// capped by the current burst.
func (b *Budget) AcquireAtLeast(ctx context.Context, want, minimum int64) (*Grant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return b.acquire(ctx, want, minimum, false)
}

func (b *Budget) acquire(ctx context.Context, want, minimum int64, reservedSlot bool) (*Grant, error) {
	return b.acquirePriority(ctx, want, minimum, reservedSlot, false)
}

func (b *Budget) acquirePriority(ctx context.Context, want, minimum int64, reservedSlot, priority bool) (*Grant, error) {
	return b.acquireScheduled(ctx, want, minimum, reservedSlot, priority, "", 0)
}

func (b *Budget) acquireScheduled(ctx context.Context, want, minimum int64, reservedSlot bool, priority bool, priorityKey string, priorityRate int64) (*Grant, error) {
	return b.acquireFrom(ctx, want, minimum, reservedSlot, "", priority, priorityKey, priorityRate)
}

func (b *Budget) acquireFrom(ctx context.Context, want, minimum int64, reservedSlot bool, source string, priority bool, priorityKey string, priorityRate int64) (*Grant, error) {
	if ctx == nil || want <= 0 {
		return nil, ErrInvalid
	}
	if want > MaxChunk {
		want = MaxChunk
	}
	b.mu.Lock()
	var w *waiter
	for {
		if err := ctx.Err(); err != nil {
			b.remove(w)
			b.mu.Unlock()
			return nil, err
		}
		if b.closed {
			b.remove(w)
			b.mu.Unlock()
			return nil, ErrClosed
		}
		if minimum > b.policy.Burst {
			b.remove(w)
			b.mu.Unlock()
			return nil, ErrInvalid
		}
		if source != "" {
			priorityKey, priorityRate = b.arbiter.priorityLocked(source)
			priority = priorityRate > 0
		}
		b.refill(b.now())
		lowRateMinimum := min(minBatch, max(1, b.policy.Rate/10))
		batch := min(want, b.policy.Burst, max(lowRateMinimum, min(MaxChunk, b.policy.Rate/100)))
		if minimum > 0 {
			if w == nil {
				batch = max(minimum, batch)
			} else {
				batch = min(batch, minimum-w.reserved)
			}
		}
		head := b.selected()
		threshold := batch * scale
		if head == nil && b.maxWaiters == 0 {
			threshold = max(1, minimum) * scale
		}
		selected := (head == nil && (priority || !b.bestEffortPaused())) || (head != nil && w != nil && head == w.elem)
		if selected && b.outstanding < b.maxOutstanding && b.credit >= threshold {
			if w != nil && minimum > 0 {
				n := min(minimum-w.reserved, b.credit/scale)
				competing := w.priority && b.hasCompetingPrioritySource(w)
				if competing {
					n = min(n, batch)
				}
				b.credit -= n * scale
				b.reserved += n
				w.reserved += n
				b.reservePriority(w, n)
				if w.reserved < minimum {
					b.served(w)
					b.moveToBack(w)
					b.wakeSelected()
					continue
				}
				extra := int64(0)
				if !competing {
					extra = min(want-w.reserved, b.policy.Burst-w.reserved, b.credit/scale)
				}
				b.credit -= extra * scale
				b.reserved += extra
				n = w.reserved + extra
				w.reserved = 0
				b.outstanding++
				b.reservePriority(w, extra)
				grant := b.issueGrant(w, n)
				b.served(w)
				b.remove(w)
				b.mu.Unlock()
				return grant, nil
			}
			n := min(want, b.credit/scale)
			if w != nil && w.priority && b.hasCompetingPrioritySource(w) {
				n = min(n, batch)
			}
			b.credit -= n * scale
			b.outstanding++
			b.reserved += n
			var grant *Grant
			if w == nil && priority && b.priorityMode {
				p := waiter{
					priority: true, priorityKey: priorityKey, priorityRate: priorityRate,
				}
				b.reservePriority(&p, n)
				grant = b.issueGrant(&p, n)
			} else {
				if w != nil {
					b.reservePriority(w, n)
				}
				grant = b.issueGrant(w, n)
			}
			if w != nil {
				b.served(w)
			}
			b.remove(w)
			b.mu.Unlock()
			return grant, nil
		}
		if w == nil {
			if !reservedSlot && b.waiterCount() >= b.maxWaiters {
				if b.queueRejected < ^uint64(0) {
					b.queueRejected++
				}
				b.mu.Unlock()
				return nil, ErrQueueFull
			}
			if b.waits < ^uint64(0) {
				b.waits++
			}
			w = &waiter{
				wake: make(chan struct{}, 1), ownerPriority: priority,
				source: source, priorityKey: priorityKey, priorityRate: priorityRate,
			}
			switch {
			case want <= minBatch:
				w.class = tinyClass
			case want <= shortGrant:
				w.class = shortClass
			default:
				w.class = largeClass
			}

			w.priority = priority && b.priorityMode
			if w.priority {
				w.elem = b.priorityQueue(w.class).PushBack(w)
			} else {
				w.elem = b.normalQueue(w.class).PushBack(w)
			}
			continue
		}
		// Only the selected waiter needs a timer; state changes wake it.
		var timer *time.Timer
		var tick <-chan time.Time
		if b.selected() == w.elem && b.outstanding < b.maxOutstanding && b.credit < batch*scale {
			missing := batch*scale - b.credit
			delay := time.Duration((missing-1)/b.policy.Rate + 1)
			timer = time.NewTimer(delay)
			tick = timer.C
		}
		b.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-tick:
		}
		if timer != nil {
			timer.Stop()
		}
		b.mu.Lock()
	}
}

func (b *Budget) remove(w *waiter) {
	if w == nil || w.elem == nil {
		return
	}
	b.detachWaiter(w)
	b.wakeSelected()
}

func (b *Budget) detachWaiter(w *waiter) {
	if w == nil || w.elem == nil {
		return
	}
	if w.reserved > 0 {
		if w.service != nil {
			w.service.provisional = max(0, w.service.provisional-w.provisional)
			w.service, w.provisional = nil, 0
		}
		b.refill(b.now())
		b.credit = min(b.policy.Burst*scale, b.credit+w.reserved*scale)
		b.reserved -= w.reserved
		w.reserved = 0
	}
	if w.priority {
		b.priorityQueue(w.class).Remove(w.elem)
		w.elem = nil
		return
	}
	switch w.class {
	case tinyClass:
		b.tinyWaiters.Remove(w.elem)
	case shortClass:
		b.shortWaiters.Remove(w.elem)
		if b.shortWaiters.Len() == 0 {
			b.tinyStreak = 0
		}
	case largeClass:
		b.largeWaiters.Remove(w.elem)
		if b.largeWaiters.Len() == 0 {
			b.shortStreak = 0
		}
	}
	w.elem = nil
}

func (b *Budget) served(w *waiter) {
	if w.priority {
		service := b.priorityService[w.priorityKey]
		if service == nil {
			service = &priorityService{}
			b.priorityService[w.priorityKey] = service
		}
		switch w.class {
		case tinyClass:
			service.tinyStreak = min(service.tinyStreak+1, shortStreakMax)
		case shortClass:
			service.tinyStreak = 0
		}
		if w.class == largeClass {
			service.shortStreak = 0
		} else {
			service.shortStreak = min(service.shortStreak+1, shortStreakMax)
		}
		return
	}
	if w.class == tinyClass && b.shortWaiters.Len() > 0 {
		b.tinyStreak++
	} else if w.class == shortClass {
		b.tinyStreak = 0
	}
	if w.class != largeClass && b.largeWaiters.Len() > 0 {
		b.shortStreak++
	} else if w.class == largeClass {
		b.shortStreak = 0
	}
}

func (b *Budget) hasCompetingPrioritySource(w *waiter) bool {
	for _, queue := range []*list.List{
		&b.priorityTiny, &b.priorityShort, &b.priorityLarge,
		&b.tinyWaiters, &b.shortWaiters, &b.largeWaiters,
	} {
		for element := queue.Front(); element != nil; element = element.Next() {
			candidate := element.Value.(*waiter)
			if candidate != w && (!candidate.priority || candidate.priorityKey != w.priorityKey) {
				return true
			}
		}
	}
	return false
}

func (b *Budget) moveToBack(w *waiter) {
	if w.priority {
		b.priorityQueue(w.class).MoveToBack(w.elem)
		return
	}
	switch w.class {
	case tinyClass:
		b.tinyWaiters.MoveToBack(w.elem)
	case shortClass:
		b.shortWaiters.MoveToBack(w.elem)
	case largeClass:
		b.largeWaiters.MoveToBack(w.elem)
	}
}

// Close rejects future acquisitions and wakes all queued callers. Existing
// grants remain settleable; Close never assumes an in-progress write stopped.
func (b *Budget) Close() {
	b.mu.Lock()
	for b.pendingDone != nil {
		done := b.pendingDone
		b.mu.Unlock()
		<-done
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	b.wakeAll()
}

// Snapshot exposes bounded internal accounting, not an HTTP traffic metric.
// ReservedBytes includes credit accumulated by queued minimum-grant waiters.
type Snapshot struct {
	Policy         Policy
	AvailableBytes int64
	Waiters        int
	Outstanding    int
	ReservedBytes  int64
	ChargedBytes   uint64
	Waits          uint64
	QueueRejected  uint64
	Closed         bool
	// Transfers counts admitted uploads holding a transfer slot.
	Transfers int
}

func (b *Budget) Snapshot() Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshotLocked(b.now())
}

func (b *Budget) snapshotLocked(now time.Time) Snapshot {
	b.refill(now)
	return Snapshot{
		Policy: b.policy, AvailableBytes: b.credit / scale, Waiters: b.waiterCount(),
		Outstanding: b.outstanding, ReservedBytes: b.reserved, ChargedBytes: b.chargedBytes, Waits: b.waits,
		QueueRejected: b.queueRejected, Closed: b.closed, Transfers: b.transfers,
	}
}

// Grant represents a single exclusive reservation. It must not be copied.
type Grant struct {
	budget       *Budget
	size         int64
	service      *priorityService
	serviceKey   string
	provisional  float64
	virtualStart float64
	settled      bool // guarded by budget.mu
}

func (b *Budget) issueGrant(w *waiter, size int64) *Grant {
	g := &Grant{budget: b, size: size}
	if w != nil {
		g.service, g.serviceKey, g.provisional = w.service, w.priorityKey, w.provisional
		g.virtualStart = w.virtualStart
		w.service, w.provisional = nil, 0
	}
	return g
}

func (g *Grant) Size() int64 { return g.size }

// trim refunds unused authorization before the grant is handed to the caller.
func (g *Grant) trim(size int64) {
	refund := g.size - size
	if refund <= 0 {
		return
	}
	b := g.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(b.now())
	b.credit = min(b.policy.Burst*scale, b.credit+refund*scale)
	b.reserved -= refund
	if g.service != nil {
		refundService := g.provisional * float64(refund) / float64(g.size)
		g.service.provisional = max(0, g.service.provisional-refundService)
		g.provisional -= refundService
	}
	g.size = size
	b.wakeSelected()
}

// Settle records consumed bytes and refunds the unused part. When a caller
// counts output-writer acceptance, that does not imply emission to the network.
// Refunds are clamped to the current burst. Invalid counts do not settle the
// grant, allowing the caller to correct the mistake. Concurrent calls settle
// exactly once.
func (g *Grant) Settle(written int64) error {
	if written < 0 || written > g.size {
		return ErrInvalid
	}
	b := g.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if g.settled {
		return ErrSettled
	}
	g.settled = true
	b.settlePriority(g, written)
	b.chargedBytes += uint64(written)
	now := b.now()
	if b.recentCharges != nil && written > 0 {
		b.recentCharges.add(now, uint64(written))
	}
	b.refill(now)
	b.credit = min(b.policy.Burst*scale, b.credit+(g.size-written)*scale)
	b.outstanding--
	b.reserved -= g.size
	b.wakeSelected()
	return nil
}

func (b *Budget) settlePriority(g *Grant, written int64) {
	if g.service != nil {
		g.service.provisional = max(0, g.service.provisional-g.provisional)
		if written > 0 && b.priorityService[g.serviceKey] == g.service {
			g.service.finish += g.provisional * float64(written) / float64(g.size)
			b.priorityTime = max(b.priorityTime, g.virtualStart)
		}
	}
}
