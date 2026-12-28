// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"sync"
)

// PacingGrant is a settled body-byte reservation from one pacing hierarchy.
type PacingGrant interface {
	Size() int64
	Settle(int64) error
}

// PacingTransferSlot keeps one transfer admitted while it requests successive
// grants. A slot acquired before a child retires may finish on that child.
type PacingTransferSlot interface {
	Acquire(context.Context, int64) (PacingGrant, error)
	AcquireAtLeast(context.Context, int64, int64) (PacingGrant, error)
	AcquireFramed(context.Context, int64) (PacingGrant, error)
	Release()
}

// PacingBurstLease keeps a budget's burst large enough for an atomic write.
type PacingBurstLease interface {
	Release()
}

// PacingBudget is the middleware-facing API shared by flat and two-tier
// budgets. Flat budgets and named subpools adapt their concrete grant types
// without changing the exactly-once settlement path.
type PacingBudget interface {
	PacingAcquire(context.Context, int64) (PacingGrant, error)
	PacingAcquireAtLeast(context.Context, int64, int64) (PacingGrant, error)
	PacingAcquireFramed(context.Context, int64) (PacingGrant, error)
	PacingReserveTransfer() (PacingTransferSlot, error)
	PacingProtectMinimumBurst(int64) (PacingBurstLease, error)
	Snapshot() Snapshot
}

type pacingTransferAdapter struct {
	acquire func(context.Context, int64) (PacingGrant, error)
	atLeast func(context.Context, int64, int64) (PacingGrant, error)
	framed  func(context.Context, int64) (PacingGrant, error)
	release func()
	parent  *Budget
}

type namedPacingTransferAdapter struct {
	pacingTransferAdapter
	subpool *Subpool
}

func (s *pacingTransferAdapter) Acquire(ctx context.Context, want int64) (PacingGrant, error) {
	return s.acquire(ctx, want)
}

func (s *pacingTransferAdapter) AcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	return s.atLeast(ctx, want, minimum)
}

func (s *pacingTransferAdapter) AcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	return s.framed(ctx, want)
}

func (s *pacingTransferAdapter) Release() { s.release() }

// RetainDeferredResponse preserves the budget selected by a successful probe
// without keeping its transfer slot. Call while the probe slot is held, then
// release the returned reference after the response's transfer slot.
func RetainDeferredResponse(slot PacingTransferSlot) (PacingBudget, func(), error) {
	if probe, ok := slot.(*pacingTransferAdapter); ok && probe.parent != nil && probe.parent.subpools != nil {
		return retainedParentBudget{probe.parent}, nil, nil
	}
	probe, ok := slot.(*namedPacingTransferAdapter)
	if !ok {
		return nil, nil, nil
	}
	pool := probe.subpool
	if err := pool.manager.pin(pool, true, responseReference); err != nil {
		return nil, nil, err
	}
	budget, release := pool.retainedResponse()
	return budget, release, nil
}

// SelectResponse pins a named child without occupying a transfer slot. If
// pinning fails, the returned handle is usable only for refusal attribution.
func (m *SubpoolManager) SelectResponse(name string) (PacingBudget, func(), error) {
	return m.SelectResponseFromBindings(name, nil)
}

func (m *SubpoolManager) SelectResponseFromBindings(name string, bindings *PoolBindings) (PacingBudget, func(), error) {
	if !ValidSubpoolName(name) {
		return nil, nil, ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pool, err := m.selectFromBindingsLocked(name, bindings)
	if err != nil {
		return nil, nil, err
	}
	if err := m.pinLocked(pool, false, responseReference); err != nil {
		return pool, nil, err
	}
	budget, release := pool.retainedResponse()
	return budget, release, nil
}

func (p *Subpool) retainedResponse() (PacingBudget, func()) {
	return retainedResponseBudget{p}, sync.OnceFunc(func() { p.manager.unpin(p, responseReference) })
}

type retainedResponseBudget struct{ *Subpool }

type retainedParentBudget struct{ *Budget }

func (b retainedParentBudget) PacingReserveTransfer() (PacingTransferSlot, error) {
	return b.pacingReserveTransfer(true)
}

func (b retainedResponseBudget) PacingAcquire(ctx context.Context, want int64) (PacingGrant, error) {
	return b.pacingAcquire(ctx, want, 0, true)
}

func (b retainedResponseBudget) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return b.pacingAcquire(ctx, want, minimum, true)
}

func (b retainedResponseBudget) PacingAcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	return b.pacingAcquireFramed(ctx, want, true)
}

func (b retainedResponseBudget) PacingReserveTransfer() (PacingTransferSlot, error) {
	return b.pacingReserveTransfer(true)
}

func (b *Budget) PacingAcquire(ctx context.Context, want int64) (PacingGrant, error) {
	return b.pacingAcquire(ctx, nil, want, 0)
}

func (b *Budget) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return b.pacingAcquire(ctx, nil, want, minimum)
}

func (b *Budget) PacingAcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	return b.pacingAcquireFramed(ctx, want)
}

func (b *Budget) pacingAcquire(ctx context.Context, slot *TransferSlot, want, minimum int64) (PacingGrant, error) {
	// A serving request can retain the flat parent across a first-pool
	// publication. Schedule its next chunk as direct Global, but leave
	// already-issued grants and reserved transfer slots settleable.
	// Slotless responses already dispatched as flat traffic continue on
	// the parent queue. It classifies them as Global after publication
	// and protects other sources' waiter and grant lanes.
	if slot != nil && b.hasSubpools.Load() {
		grant, err := b.subpools.budget.acquire(ctx, nil, nil, globalParentSource, want, minimum, true)
		if grant == nil {
			return nil, err
		}
		return grant, err
	}
	grant, err := b.acquire(ctx, want, minimum, slot != nil)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (b *Budget) pacingAcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	if b.hasSubpools.Load() {
		grant, err := b.subpools.budget.AcquireFramed(ctx, want)
		if grant == nil {
			return nil, err
		}
		return grant, err
	}
	grant, err := b.AcquireFramed(ctx, want)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (b *Budget) pacingAcquireFramedWithSlot(ctx context.Context, slot *TransferSlot, want int64) (PacingGrant, error) {
	if b.hasSubpools.Load() {
		return b.subpools.budget.acquireMode(ctx, nil, nil, globalParentSource, want, want, true, true)
	}
	return slot.AcquireFramed(ctx, want)
}

func (b *Budget) PacingReserveTransfer() (PacingTransferSlot, error) {
	return b.pacingReserveTransfer(false)
}

func (b *Budget) pacingReserveTransfer(retained bool) (PacingTransferSlot, error) {
	if b.hasSubpools.Load() {
		if retained {
			return b.subpools.pacingTransferSlot(b.subpools.budget.ReserveTransfer())
		}
		return b.subpools.PacingReserveTransfer()
	}
	slot, err := b.ReserveTransfer()
	if err != nil {
		return nil, err
	}
	return &pacingTransferAdapter{
		acquire: func(ctx context.Context, want int64) (PacingGrant, error) {
			return b.pacingAcquire(ctx, slot, want, 0)
		},
		atLeast: func(ctx context.Context, want, minimum int64) (PacingGrant, error) {
			if minimum <= 0 || minimum > want || minimum > MaxChunk {
				return nil, ErrInvalid
			}
			return b.pacingAcquire(ctx, slot, want, minimum)
		},
		framed: func(ctx context.Context, want int64) (PacingGrant, error) {
			return b.pacingAcquireFramedWithSlot(ctx, slot, want)
		},
		release: slot.Release,
		parent:  b,
	}, nil
}

func (b *Budget) PacingProtectMinimumBurst(minimum int64) (PacingBurstLease, error) {
	lease, err := b.ProtectMinimumBurst(minimum)
	if lease == nil {
		return nil, err
	}
	return lease, err
}

func (p *Subpool) PacingAcquire(ctx context.Context, want int64) (PacingGrant, error) {
	return p.pacingAcquire(ctx, want, 0, false)
}

func (p *Subpool) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	if minimum <= 0 || minimum > want || minimum > MaxChunk {
		return nil, ErrInvalid
	}
	return p.pacingAcquire(ctx, want, minimum, false)
}

func (p *Subpool) PacingAcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	return p.pacingAcquireFramed(ctx, want, false)
}

func (p *Subpool) pacingAcquire(ctx context.Context, want, minimum int64, retained bool) (PacingGrant, error) {
	grant, err := p.acquire(ctx, want, minimum, retained)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (p *Subpool) pacingAcquireFramed(ctx context.Context, want int64, retained bool) (PacingGrant, error) {
	grant, err := p.acquireFramed(ctx, want, retained)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (p *Subpool) PacingReserveTransfer() (PacingTransferSlot, error) {
	return p.pacingReserveTransfer(false)
}

func (p *Subpool) pacingReserveTransfer(retained bool) (PacingTransferSlot, error) {
	slot, err := p.reserveTransfer(retained)
	if err != nil {
		return nil, err
	}
	return &namedPacingTransferAdapter{pacingTransferAdapter: pacingTransferAdapter{
		acquire: func(ctx context.Context, want int64) (PacingGrant, error) {
			grant, err := slot.Acquire(ctx, want)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		atLeast: func(ctx context.Context, want, minimum int64) (PacingGrant, error) {
			grant, err := slot.AcquireAtLeast(ctx, want, minimum)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		framed: func(ctx context.Context, want int64) (PacingGrant, error) {
			grant, err := slot.AcquireFramed(ctx, want)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		release: slot.Release,
	}, subpool: p}, nil
}

func (p *Subpool) PacingProtectMinimumBurst(minimum int64) (PacingBurstLease, error) {
	lease, err := p.ProtectMinimumBurst(minimum)
	if lease == nil {
		return nil, err
	}
	return lease, err
}

func (m *SubpoolManager) PacingAcquire(ctx context.Context, want int64) (PacingGrant, error) {
	grant, err := m.Acquire(ctx, want)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (m *SubpoolManager) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	grant, err := m.AcquireAtLeast(ctx, want, minimum)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (m *SubpoolManager) PacingAcquireFramed(ctx context.Context, want int64) (PacingGrant, error) {
	grant, err := m.AcquireFramed(ctx, want)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (m *SubpoolManager) PacingReserveTransfer() (PacingTransferSlot, error) {
	return m.pacingTransferSlot(m.ReserveTransfer())
}

func (m *SubpoolManager) pacingTransferSlot(slot *TieredTransferSlot, err error) (PacingTransferSlot, error) {
	if err != nil {
		return nil, err
	}
	return &pacingTransferAdapter{
		acquire: func(ctx context.Context, want int64) (PacingGrant, error) {
			grant, err := slot.Acquire(ctx, want)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		atLeast: func(ctx context.Context, want, minimum int64) (PacingGrant, error) {
			grant, err := slot.AcquireAtLeast(ctx, want, minimum)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		framed: func(ctx context.Context, want int64) (PacingGrant, error) {
			grant, err := slot.AcquireFramed(ctx, want)
			if grant == nil {
				return nil, err
			}
			return grant, err
		},
		release: slot.Release,
		parent:  m.budget.parent,
	}, nil
}

func (m *SubpoolManager) PacingProtectMinimumBurst(minimum int64) (PacingBurstLease, error) {
	lease, err := m.ProtectMinimumBurst(minimum)
	if lease == nil {
		return nil, err
	}
	return lease, err
}
