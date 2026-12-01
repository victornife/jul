// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import "context"

// Publication reserves a candidate policy without changing the live budget.
// Scope changes also fence selections. Release must be called on every path.
type Publication struct {
	manager   *Manager
	budget    *Budget
	policy    *Policy
	done      chan struct{}
	committed bool
	released  bool
}

// PreparePublication fences selections and reserves the budget against
// conflicting changes and closure. Only enabled candidates drain tracked
// unpaced requests. No live policy changes until Commit. The caller must
// serialize configuration publications.
func (m *Manager) PreparePublication(ctx context.Context, policy *Policy) (*Publication, error) {
	return m.preparePublication(ctx, policy, true, policy != nil)
}

// PrepareTuning reserves an enabled policy update without fencing selections.
// The caller must prove that the publication does not change serving scope.
func (m *Manager) PrepareTuning(ctx context.Context, policy Policy) (*Publication, error) {
	return m.preparePublication(ctx, &policy, false, false)
}

// PrepareUnchangedScopePublication fences new selections without waiting for
// existing ones. The caller must prove that eligibility is unchanged; the
// manager verifies that the enabled budget policy itself is unchanged.
func (m *Manager) PrepareUnchangedScopePublication(ctx context.Context, policy Policy) (*Publication, error) {
	return m.preparePublication(ctx, &policy, true, false)
}

func (m *Manager) preparePublication(ctx context.Context, policy *Policy, fence, drain bool) (*Publication, error) {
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
	if m.enabling || m.publicationDone != nil || (!fence && m.current.Load() == nil) {
		m.mu.Unlock()
		return nil, ErrTransition
	}
	if fence && !drain && policy != nil {
		current := m.current.Load()
		if current == nil {
			m.mu.Unlock()
			return nil, ErrTransition
		}
		current.mu.Lock()
		unchanged := policy != nil && current.policy == *policy
		current.mu.Unlock()
		if !unchanged {
			m.mu.Unlock()
			return nil, ErrInvalid
		}
	}
	if fence {
		m.enabling = true
		m.drained = make(chan struct{})
		drained := m.drained
		if !drain || m.unpaced == 0 {
			m.signalDrained()
		}
		m.mu.Unlock()

		select {
		case <-ctx.Done():
		case <-drained:
		}
		m.mu.Lock()
	}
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
// publication steps and before Release.
func (p *Publication) Commit() {
	p.CommitWith(nil)
}

// CommitWith publishes related state while budget selections and accounting
// are locked. publish must not block, perform I/O, fail, or call the manager
// or budget.
func (p *Publication) CommitWith(publish func()) {
	m := p.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.released || p.committed {
		panic("download budget: invalid publication commit")
	}
	if p.budget != nil {
		p.budget.mu.Lock()
		defer p.budget.mu.Unlock()
	}
	if p.policy == nil {
		m.current.Store(nil)
	} else {
		if m.budget == nil {
			m.budget = p.budget
		} else {
			p.budget.reconfigureLocked(*p.policy)
		}
		m.current.Store(p.budget)
	}
	if publish != nil {
		publish()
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
