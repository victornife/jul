// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import "context"

// Publication fences selections and reserves the candidate policy without
// changing the live budget. Release must be called on every path.
type Publication struct {
	manager   *Manager
	budget    *Budget
	policy    *Policy
	done      chan struct{}
	committed bool
	released  bool
}

// PreparePublication fences selections, drains unpaced requests on enable and
// reserves the budget against conflicting changes and closure. No live policy
// changes until Commit. The caller must serialize configuration publications.
func (m *Manager) PreparePublication(ctx context.Context, policy *Policy) (*Publication, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if policy != nil {
		candidate := *policy
		if !candidate.valid() {
			return nil, ErrInvalid
		}
		policy = &candidate
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if m.enabling {
		m.mu.Unlock()
		return nil, ErrTransition
	}
	m.enabling = true
	m.drained = make(chan struct{})
	drained := m.drained
	mustDrain := policy != nil && m.current.Load() == nil
	if !mustDrain || m.unpaced == 0 {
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
	budget := m.budget
	if budget == nil && policy != nil {
		var err error
		budget, err = newBudget(*policy, m.maxWaiters, m.maxOutstanding, m.now)
		if err != nil {
			m.enabling = false
			m.drained = nil
			return nil, err
		}
	}
	done := make(chan struct{})
	if budget != nil {
		budget.mu.Lock()
		if budget.closed || budget.pendingDone != nil || (policy != nil && policy.Burst < budget.minimumBurst) {
			closed := budget.closed
			budget.mu.Unlock()
			m.enabling = false
			m.drained = nil
			if closed {
				return nil, ErrClosed
			}
			return nil, ErrInvalid
		}
		budget.pendingDone = done
		if policy != nil {
			budget.pendingBurst = policy.Burst
		}
		budget.mu.Unlock()
	}
	m.publicationDone = done
	return &Publication{manager: m, budget: budget, policy: policy, done: done}, nil
}

// Commit is the no-fail policy publication. Call only once, after all fallible
// publication steps, and before releasing the selection fence.
func (p *Publication) Commit() {
	m := p.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.released || p.committed {
		panic("download budget: invalid publication commit")
	}
	if p.policy == nil {
		m.current.Store(nil)
	} else {
		p.budget.mu.Lock()
		if m.budget == nil {
			m.budget = p.budget
		} else {
			p.budget.reconfigureLocked(*p.policy)
		}
		m.current.Store(p.budget)
		p.budget.mu.Unlock()
	}
	p.committed = true
}

// Release aborts an uncommitted candidate or completes a committed one.
func (p *Publication) Release() {
	m := p.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.released {
		return
	}
	if p.budget != nil {
		p.budget.mu.Lock()
		p.budget.pendingDone = nil
		p.budget.pendingBurst = 0
		p.budget.mu.Unlock()
	}
	p.released = true
	m.publicationDone = nil
	m.enabling = false
	m.drained = nil
	close(p.done)
}
