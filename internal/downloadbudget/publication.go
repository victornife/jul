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
	// Scoped publications only.
	scoped   bool
	pending  []*UnpacedLease
	draining []*UnpacedLease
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

// PrepareScopedPublication fences and drains only the scoped selections that
// a publication affects. fence reports whether a request's eligibility could
// change, from the current or candidate configuration; new selections it
// matches are refused with ErrTransition until Release. drain reports whether
// the candidate makes an unpaced request newly eligible: such leases that have
// begun their body phase are drained, and those that have not are refused at
// Begin while prepared and permanently once committed. Both predicates run
// under the manager lock and must be fast, non-blocking and must not call the
// manager or budget. Cancellation lifts the fence and keeps every lease.
func (m *Manager) PrepareScopedPublication(ctx context.Context, policy *Policy, fence, drain func(any) bool) (*Publication, error) {
	if fence == nil || drain == nil {
		return nil, ErrInvalid
	}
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
	if m.enabling || m.publicationDone != nil || m.scopeFence != nil {
		m.mu.Unlock()
		return nil, ErrTransition
	}
	p := &Publication{manager: m, policy: policy, scoped: true}
	m.scopeFence = fence
	m.drained = make(chan struct{})
	drained := m.drained
	for lease := range m.scoped {
		if !drain(lease.scope) {
			continue
		}
		if lease.begun {
			lease.draining = true
			m.scopedDraining++
			p.draining = append(p.draining, lease)
		} else if !lease.revoked {
			lease.pending = true
			p.pending = append(p.pending, lease)
		}
	}
	if m.scopedDraining == 0 {
		m.signalDrained()
	}
	m.mu.Unlock()

	select {
	case <-ctx.Done():
	case <-drained:
	}
	m.mu.Lock()
	abort := func() {
		m.clearScopedLocked(p)
		m.drained = nil
	}
	if m.closed {
		abort()
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		abort()
		m.mu.Unlock()
		return nil, err
	}
	m.mu.Unlock()
	reserved, err := m.reservePublication(policy)
	if err != nil {
		m.mu.Lock()
		abort()
		m.mu.Unlock()
		return nil, err
	}
	p.budget, p.done = reserved.budget, reserved.done
	return p, nil
}

// reservePublication reserves the budget for policy without fencing.
func (m *Manager) reservePublication(policy *Policy) (*Publication, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if m.publicationDone != nil {
		return nil, ErrTransition
	}
	budget := m.budget
	if budget == nil && policy != nil {
		var err error
		budget, err = newBudget(*policy, m.maxWaiters, m.maxOutstanding, m.now)
		if err != nil {
			return nil, err
		}
	}
	done := make(chan struct{})
	if budget != nil {
		budget.mu.Lock()
		if budget.closed || budget.pendingDone != nil || (policy != nil && policy.Burst < budget.minimumBurst) {
			closed := budget.closed
			budget.mu.Unlock()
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
	return &Publication{budget: budget, done: done}, nil
}

// clearScopedLocked lifts a scoped fence. Leases still pending become
// revocable again only through a later publication.
func (m *Manager) clearScopedLocked(p *Publication) {
	m.scopeFence = nil
	for _, lease := range p.draining {
		if lease.draining {
			lease.draining = false
			m.scopedDraining--
		}
	}
	for _, lease := range p.pending {
		lease.pending = false
	}
	p.draining, p.pending = nil, nil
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
	for _, lease := range p.pending {
		if lease.pending {
			lease.revoked = true
		}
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
	if p.scoped {
		m.clearScopedLocked(p)
	} else {
		m.enabling = false
	}
	m.drained = nil
	close(p.done)
}
