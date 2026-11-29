// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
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
// create another burst. This does not account for responses selected before
// the budget was first enabled; integration must handle that transition.
type Manager struct {
	mu             sync.Mutex
	current        atomic.Pointer[Budget]
	budget         *Budget
	maxWaiters     int
	maxOutstanding int
	now            func() time.Time
	closed         bool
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

// Current returns the budget for a new selection, or nil while disabled.
// Callers that already obtained a budget may continue using it after disable.
// Only the manager may reconfigure or close this budget.
func (m *Manager) Current() *Budget {
	return m.current.Load()
}

// Configure enables or updates the budget; nil disables new selections.
// Invalid policies leave the current state unchanged.
func (m *Manager) Configure(policy *Policy) error {
	if policy != nil && !policy.valid() {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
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
	if m.budget != nil {
		m.budget.Close()
	}
}
