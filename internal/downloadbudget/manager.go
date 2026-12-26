// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Manager owns one budget for the lifetime of a process. Serving registers
// unpaced requests with it before configuration activates the budget.
//
// Disabling removes the budget from new selections but does not close it:
// already-selected responses can finish using it. Re-enabling reuses that same
// budget, so active generations share credit and configuration changes do not
// create another burst. Scope-changing publications fence selections;
// enabled-to-enabled tuning can reserve a policy without fencing them.
// Manager, UnpacedLease and EnableGuard must not be copied.
type Manager struct {
	mu              sync.Mutex
	current         atomic.Pointer[Budget]
	budget          *Budget
	maxWaiters      int
	maxOutstanding  int
	now             func() time.Time
	closed          bool
	unpaced         uint64
	enabling        bool
	drained         chan struct{}
	publicationDone chan struct{}
	// scoped tracks leases selected with a scope; scopeFence refuses new
	// scoped selections it matches while a scoped publication is prepared,
	// and scopedDraining counts the begun leases that publication waits for.
	scoped         map[*UnpacedLease]struct{}
	scopeFence     func(any) bool
	scopedDraining int
}

// ErrTransition means selection or configuration cannot proceed while an
// enable transition is being prepared or while unpaced responses are active.
var ErrTransition = errors.New("download budget: enable transition in progress")

// UnpacedLease tracks one selection until it is known to be paced or its
// unpaced response finishes. It does not wait for server or transport
// finalization and does not bound later network emission.
type UnpacedLease struct {
	manager *Manager
	once    sync.Once
	// Scoped leases only, protected by manager.mu.
	scope    any
	begun    bool
	draining bool
	pending  bool // unbegun and newly eligible under a prepared candidate
	revoked  bool // unbegun and newly eligible under a committed candidate
}

// Selection carries a serving decision across the handler-generation boundary.
type Selection struct {
	Budget *Budget
	Pacer  PacingBudget
	Lease  *UnpacedLease
	Err    error
}

type selectionContextKey struct{}

// WithSelection records a decision pinned to the serving handler generation.
func WithSelection(ctx context.Context, selection Selection) context.Context {
	return context.WithValue(ctx, selectionContextKey{}, selection)
}

// SelectionFromContext returns the decision made at the serving boundary.
func SelectionFromContext(ctx context.Context) (Selection, bool) {
	selection, ok := ctx.Value(selectionContextKey{}).(Selection)
	return selection, ok
}

type uploadSelectionContextKey struct{}

// WithUploadSelection records the request-body budget decision pinned to the
// serving handler generation. It is independent of the response selection.
func WithUploadSelection(ctx context.Context, selection Selection) context.Context {
	return context.WithValue(ctx, uploadSelectionContextKey{}, selection)
}

// UploadSelectionFromContext returns the request-body decision made at the
// serving boundary.
func UploadSelectionFromContext(ctx context.Context) (Selection, bool) {
	selection, ok := ctx.Value(uploadSelectionContextKey{}).(Selection)
	return selection, ok
}

// Done releases the response's transition lease. It is safe to call repeatedly.
func (l *UnpacedLease) Done() {
	l.once.Do(func() {
		m := l.manager
		m.mu.Lock()
		defer m.mu.Unlock()
		m.unpaced--
		if l.scope != nil {
			delete(m.scoped, l)
			if l.draining {
				l.draining = false
				m.scopedDraining--
				if m.scopedDraining == 0 && m.drained != nil {
					m.signalDrained()
				}
			}
		}
		if m.unpaced == 0 && m.enabling && m.scopeFence == nil {
			m.signalDrained()
		}
	})
}

// Begin marks the start of the lease's body phase, before its first body
// read. It returns ErrTransition, and the caller must refuse the request
// without reading, when a prepared or committed scoped publication makes this
// not-yet-started request newly eligible. Unscoped leases always succeed.
func (l *UnpacedLease) Begin() error {
	m := l.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.scope == nil || l.begun {
		return nil
	}
	if l.revoked || (l.pending && m.scopeFence != nil) {
		return ErrTransition
	}
	l.pending = false
	l.begun = true
	return nil
}

// Select obtains either the active budget or an unpaced lease. Selection fails
// closed while an enable is waiting to publish; callers must not bypass pacing
// in that case. All potentially eligible responses must select before writing,
// including while disabled, and release an unpaced lease on every exit path.
func (m *Manager) Select() (*Budget, *UnpacedLease, error) {
	return m.selectBudget(false, nil)
}

// SelectTracked also tracks selections made while the budget is enabled.
// Release the lease once a selection is known to be paced, or after an
// unpaced response and its middleware finalization finish. This lets a
// scope-changing publication drain responses from the previous scope.
func (m *Manager) SelectTracked() (*Budget, *UnpacedLease, error) {
	return m.selectBudget(true, nil)
}

// SelectTrackedWith pins related serving state while holding the same lock as
// Publication.CommitWith. pin runs even on refusal so the serving generation can
// attribute the refusal. It must not block or call the manager or budget.
func (m *Manager) SelectTrackedWith(pin func()) (*Budget, *UnpacedLease, error) {
	return m.selectBudget(true, pin)
}

// SelectScopedWith is SelectTrackedWith for a request described by scope, a
// non-nil immutable value that scoped publications evaluate to decide whether
// to fence or drain it. Its lease must Begin before the first body read and be
// released once the body phase ends.
func (m *Manager) SelectScopedWith(pin func(), scope any) (*Budget, *UnpacedLease, error) {
	if scope == nil {
		return nil, nil, ErrInvalid
	}
	return m.selectScoped(pin, scope)
}

func (m *Manager) selectScoped(pin func(), scope any) (*Budget, *UnpacedLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pin != nil {
		defer pin()
	}
	if m.closed {
		return nil, nil, ErrClosed
	}
	if m.enabling || (m.scopeFence != nil && m.scopeFence(scope)) {
		return nil, nil, ErrTransition
	}
	if m.unpaced == ^uint64(0) {
		return nil, nil, ErrQueueFull
	}
	m.unpaced++
	lease := &UnpacedLease{manager: m, scope: scope}
	if m.scoped == nil {
		m.scoped = make(map[*UnpacedLease]struct{})
	}
	m.scoped[lease] = struct{}{}
	return m.current.Load(), lease, nil
}

func (m *Manager) selectBudget(trackEnabled bool, pin func()) (*Budget, *UnpacedLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pin != nil {
		defer pin()
	}
	if m.closed {
		return nil, nil, ErrClosed
	}
	if m.enabling {
		return nil, nil, ErrTransition
	}
	budget := m.current.Load()
	if budget != nil && !trackEnabled {
		return budget, nil, nil
	}
	if m.unpaced == ^uint64(0) {
		return nil, nil, ErrQueueFull
	}
	m.unpaced++
	return budget, &UnpacedLease{manager: m}, nil
}

// EnableGuard blocks new selections until Release. Publication must be
// serialized with other configuration changes by its caller.
type EnableGuard struct {
	manager   *Manager
	ctx       context.Context
	active    bool // protected by manager.mu
	activated bool
}

// PrepareEnable blocks new selections and waits for disabled selections to
// finish. It does not account for output still queued after their leases end.
// Cancellation leaves the manager disabled and unblocks selections. The
// returned guard must be released after publication or its cancellation.
func (m *Manager) PrepareEnable(ctx context.Context) (*EnableGuard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if m.enabling || m.publicationDone != nil || m.current.Load() != nil {
		m.mu.Unlock()
		return nil, ErrTransition
	}
	m.enabling = true
	m.drained = make(chan struct{})
	drained := m.drained
	if m.unpaced == 0 {
		m.signalDrained()
	}
	m.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-drained:
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		m.enabling = false
		m.drained = nil
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		m.enabling = false
		m.drained = nil
		return nil, err
	}
	return &EnableGuard{manager: m, ctx: ctx, active: true}, nil
}

// Activate installs a policy while selections remain fenced. It is the first
// live commit: no fallible step or cancellation check may follow it.
func (g *EnableGuard) Activate(policy Policy) error {
	return g.ActivateWith(policy, func() error { return nil })
}

// ActivateWith validates and locks the budget before invoking publish. A
// failing publish must leave its own live state unchanged. After publish
// succeeds, activation cannot fail, even if the guard's context is cancelled.
// Publish must be bounded and non-panicking, must not wait on another lock or
// perform I/O, and must not call this manager or its budget.
func (g *EnableGuard) ActivateWith(policy Policy, publish func() error) error {
	if publish == nil {
		return ErrInvalid
	}
	return g.ActivateWithFinalizer(policy, func() (func(), error) {
		return nil, publish()
	})
}

// ActivateWithFinalizer runs the publication's finalizer after releasing the
// manager and budget locks. A non-nil finalizer is called once even when
// publish returns an error. Publish must meet ActivateWith's requirements.
func (g *EnableGuard) ActivateWithFinalizer(policy Policy, publish func() (func(), error)) error {
	if !policy.valid() || publish == nil {
		return ErrInvalid
	}
	var finalize func()
	m := g.manager
	m.mu.Lock()
	defer func() {
		m.mu.Unlock()
		if finalize != nil {
			finalize()
		}
	}()
	if m.closed {
		return ErrClosed
	}
	if !g.active || g.activated {
		return ErrSettled
	}
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if err := m.configureWithLocked(&policy, func() error {
		if err := g.ctx.Err(); err != nil {
			return err
		}
		var err error
		finalize, err = publish()
		return err
	}); err != nil {
		return err
	}
	g.activated = true
	return nil
}

// Release unblocks selections after publication or abort. It is idempotent.
func (g *EnableGuard) Release() {
	m := g.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if g.active {
		g.active = false
		m.enabling = false
		m.drained = nil
	}
}

// signalDrained holds mu.
func (m *Manager) signalDrained() {
	select {
	case <-m.drained:
	default:
		close(m.drained)
	}
}

// NewManager constructs a disabled manager with fixed queue and grant bounds.
func NewManager(maxWaiters, maxOutstanding int) (*Manager, error) {
	return newManager(maxWaiters, maxOutstanding, time.Now)
}

func newManager(maxWaiters, maxOutstanding int, now func() time.Time) (*Manager, error) {
	if maxWaiters < 0 || maxWaiters > MaxWaiters ||
		maxOutstanding < 1 || maxOutstanding > MaxOutstanding || now == nil {
		return nil, ErrInvalid
	}
	return &Manager{maxWaiters: maxWaiters, maxOutstanding: maxOutstanding, now: now}, nil
}

// Current observes the current budget. It does not participate in transition
// fencing and must not be used to select a serving response; use Select.
func (m *Manager) Current() *Budget {
	return m.current.Load()
}

// Snapshot reports the retained budget even while new selections are disabled.
func (m *Manager) Snapshot() (Snapshot, bool) {
	m.mu.Lock()
	budget, enabled := m.budget, m.current.Load() != nil
	m.mu.Unlock()
	if budget == nil {
		return Snapshot{}, enabled
	}
	return budget.Snapshot(), enabled
}

// Configure updates the active budget; nil disables new selections. Enabling
// requires PrepareEnable and Activate. Invalid policies leave state unchanged.
func (m *Manager) Configure(policy *Policy) error {
	return m.ConfigureWith(policy, func() error { return nil })
}

// ConfigureWith checks the new policy before invoking publish. Publish has the
// same failure, boundedness and non-reentrancy requirements as ActivateWith.
func (m *Manager) ConfigureWith(policy *Policy, publish func() error) error {
	if publish == nil {
		return ErrInvalid
	}
	return m.ConfigureWithFinalizer(policy, func() (func(), error) {
		return nil, publish()
	})
}

// ConfigureWithFinalizer runs the publication's finalizer after releasing the
// manager and budget locks. A non-nil finalizer is called once even when
// publish returns an error. Publish must meet ConfigureWith's requirements.
func (m *Manager) ConfigureWithFinalizer(policy *Policy, publish func() (func(), error)) error {
	if publish == nil {
		return ErrInvalid
	}
	if policy != nil {
		candidate := *policy
		if !candidate.valid() {
			return ErrInvalid
		}
		policy = &candidate
	}
	var finalize func()
	m.mu.Lock()
	defer func() {
		m.mu.Unlock()
		if finalize != nil {
			finalize()
		}
	}()
	if m.closed {
		return ErrClosed
	}
	if m.enabling || m.publicationDone != nil || (policy != nil && m.current.Load() == nil) {
		return ErrTransition
	}
	return m.configureWithLocked(policy, func() error {
		var err error
		finalize, err = publish()
		return err
	})
}

// configureWithLocked holds the manager mutex.
func (m *Manager) configureWithLocked(policy *Policy, publish func() error) error {
	if policy == nil {
		if err := publish(); err != nil {
			return err
		}
		m.current.Store(nil)
		return nil
	}
	budget := m.budget
	created := budget == nil
	if created {
		var err error
		budget, err = newBudget(*policy, m.maxWaiters, m.maxOutstanding, m.now)
		if err != nil {
			return err
		}
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.closed {
		return ErrClosed
	}
	if policy.Burst < budget.minimumBurst {
		return ErrInvalid
	}
	if err := publish(); err != nil {
		return err
	}
	if created {
		m.budget = budget
	} else {
		budget.reconfigureLocked(*policy)
	}
	m.current.Store(budget)
	return nil
}

// Close rejects future configuration and wakes queued acquisitions. Grants
// already issued remain settleable.
func (m *Manager) Close() {
	m.mu.Lock()
	for m.publicationDone != nil {
		done := m.publicationDone
		m.mu.Unlock()
		<-done
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.current.Store(nil)
	// Wake an enable or scoped drain so its publication aborts with ErrClosed.
	if m.enabling || (m.scopeFence != nil && m.drained != nil) {
		m.signalDrained()
	}
	if m.budget != nil {
		m.budget.Close()
	}
}
