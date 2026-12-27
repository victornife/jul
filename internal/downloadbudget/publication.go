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

// PrepareFlatFence preserves the global download fence when the byte budget
// belongs to the subpool manager, rather than the selection tracker.
func (m *Manager) PrepareFlatFence(ctx context.Context, drain bool) (*Publication, error) {
	return m.preparePublication(ctx, nil, true, drain)
}

// PrepareFlatScopedFence fences the entire listener but drains only matching
// in-flight selections, using the same pending-lease rules as a scoped fence.
func (m *Manager) PrepareFlatScopedFence(ctx context.Context, drain func(any) bool) (*Publication, error) {
	return m.prepareScopedPublication(ctx, nil, func(any) bool { return false }, drain, scopedPublicationOptions{global: true})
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
// Begin while prepared and permanently once committed. A scope matched by
// drain must also match fence. Both predicates run outside the manager lock
// and must be safe to call concurrently.
func (m *Manager) PrepareScopedPublication(ctx context.Context, policy *Policy, fence, drain func(any) bool) (*Publication, error) {
	return m.prepareScopedPublication(ctx, policy, fence, drain, scopedPublicationOptions{})
}

// PrepareFlatUploadPublication retains admitted Global uploads on the same
// parent while draining newly eligible unpaced bodies.
func (m *Manager) PrepareFlatUploadPublication(ctx context.Context, fence, drain func(any) bool) (*Publication, error) {
	return m.prepareScopedPublication(ctx, nil, fence, drain, scopedPublicationOptions{retainPaced: true})
}

// PrepareUploadDisable revokes affected selections that have not begun reading
// without draining uploads that already own the body phase.
func (m *Manager) PrepareUploadDisable(ctx context.Context, fence func(any) bool) (*Publication, error) {
	return m.prepareScopedPublication(ctx, nil, fence, fence, scopedPublicationOptions{revokeOnly: true})
}

type scopedPublicationOptions struct {
	global, retainPaced, revokeOnly bool
}

func (m *Manager) prepareScopedPublication(ctx context.Context, policy *Policy, fence, affectedScope func(any) bool, opts scopedPublicationOptions) (*Publication, error) {
	if fence == nil || affectedScope == nil {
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
	if m.enabling || m.publicationDone != nil || m.scopeFence.Load() != nil {
		m.mu.Unlock()
		return nil, ErrTransition
	}
	p := &Publication{manager: m, policy: policy, scoped: true}
	m.enabling = opts.global
	m.scopeFence.Store(&scopedFence{matches: fence})
	m.drained = make(chan struct{})
	drained := m.drained
	snapshot := make([]*UnpacedLease, 0, len(m.scoped))
	for lease := range m.scoped {
		snapshot = append(snapshot, lease)
	}
	m.mu.Unlock()
	affected := snapshot[:0]
	for _, lease := range snapshot {
		if ctx.Err() != nil {
			break
		}
		if affectedScope(lease.scope) {
			affected = append(affected, lease)
		}
	}
	m.mu.Lock()
	abort := func() {
		m.clearScopedLocked(p)
		m.drained = nil
	}
	if m.closed || ctx.Err() != nil {
		abort()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			return nil, ErrClosed
		}
		return nil, ctx.Err()
	}
	for _, lease := range affected {
		if _, live := m.scoped[lease]; !live || opts.retainPaced && lease.paced {
			continue
		}
		if lease.begun {
			if opts.revokeOnly {
				continue
			}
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
	m.enabling = false
	m.scopeFence.Store(nil)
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
	if m.enabling || m.publicationDone != nil || m.scopeFence.Load() != nil || (!fence && m.current.Load() == nil) {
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
			if lease.cancelAdmission != nil {
				lease.cancelAdmission(ErrTransition)
			}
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
