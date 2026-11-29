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

// Manager owns one budget for the lifetime of a process. It is not connected
// to serving or configuration.
//
// Disabling removes the budget from new selections but does not close it:
// already-selected responses can finish using it. Re-enabling reuses that same
// budget, so active generations share credit and configuration changes do not
// create another burst. Select and PrepareEnable provide a transition protocol
// for unpaced responses, but serving and publication are not connected to it.
// Manager, UnpacedLease and EnableGuard must not be copied.
type Manager struct {
	mu             sync.Mutex
	current        atomic.Pointer[Budget]
	budget         *Budget
	maxWaiters     int
	maxOutstanding int
	now            func() time.Time
	closed         bool
	unpaced        uint64
	enabling       bool
	drained        chan struct{}
}

// ErrTransition means selection or configuration cannot proceed while an
// enable transition is being prepared or while unpaced responses are active.
var ErrTransition = errors.New("download budget: enable transition in progress")

// UnpacedLease tracks one potentially eligible response selected while pacing
// is disabled. Its owner must release it only after all response writes and
// server-owned finalization have ended.
type UnpacedLease struct {
	manager *Manager
	once    sync.Once
}

// Done releases the response's transition lease. It is safe to call repeatedly.
func (l *UnpacedLease) Done() {
	l.once.Do(func() {
		m := l.manager
		m.mu.Lock()
		defer m.mu.Unlock()
		m.unpaced--
		if m.unpaced == 0 && m.enabling {
			m.signalDrained()
		}
	})
}

// Select obtains either the active budget or an unpaced lease. Selection fails
// closed while an enable is waiting to publish; callers must not bypass pacing
// in that case. All potentially eligible responses must select before writing,
// including while disabled, and release an unpaced lease on every exit path.
func (m *Manager) Select() (*Budget, *UnpacedLease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, nil, ErrClosed
	}
	if m.enabling {
		return nil, nil, ErrTransition
	}
	if budget := m.current.Load(); budget != nil {
		return budget, nil, nil
	}
	if m.unpaced == ^uint64(0) {
		return nil, nil, ErrQueueFull
	}
	m.unpaced++
	return nil, &UnpacedLease{manager: m}, nil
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
// finish. Cancellation leaves the manager disabled and unblocks selections.
// The returned guard must be released after publication or its cancellation.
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
	if m.enabling || m.current.Load() != nil {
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
	if !policy.valid() {
		return ErrInvalid
	}
	m := g.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if !g.active || g.activated {
		return ErrSettled
	}
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if err := m.configureLocked(&policy); err != nil {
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

// Configure updates the active budget; nil disables new selections. Enabling
// requires PrepareEnable and Activate. Invalid policies leave state unchanged.
func (m *Manager) Configure(policy *Policy) error {
	if policy != nil && !policy.valid() {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if m.enabling || (policy != nil && m.current.Load() == nil) {
		return ErrTransition
	}
	return m.configureLocked(policy)
}

// configureLocked holds mu.
func (m *Manager) configureLocked(policy *Policy) error {
	if policy == nil {
		m.current.Store(nil)
		return nil
	}
	if m.budget == nil {
		budget, err := newBudget(*policy, m.maxWaiters, m.maxOutstanding, m.now)
		if err != nil {
			return err
		}
		m.budget = budget
	} else if err := m.budget.Reconfigure(*policy); err != nil {
		return err
	}
	m.current.Store(m.budget)
	return nil
}

// Close rejects future configuration and wakes queued acquisitions. Grants
// already issued remain settleable.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.current.Store(nil)
	if m.enabling {
		m.signalDrained()
	}
	if m.budget != nil {
		m.budget.Close()
	}
}
