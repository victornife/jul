// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import "context"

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
	PacingReserveTransfer() (PacingTransferSlot, error)
	PacingProtectMinimumBurst(int64) (PacingBurstLease, error)
	Snapshot() Snapshot
}

type pacingTransferAdapter struct {
	acquire func(context.Context, int64) (PacingGrant, error)
	atLeast func(context.Context, int64, int64) (PacingGrant, error)
	release func()
}

func (s *pacingTransferAdapter) Acquire(ctx context.Context, want int64) (PacingGrant, error) {
	return s.acquire(ctx, want)
}

func (s *pacingTransferAdapter) AcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	return s.atLeast(ctx, want, minimum)
}

func (s *pacingTransferAdapter) Release() { s.release() }

func (b *Budget) PacingAcquire(ctx context.Context, want int64) (PacingGrant, error) {
	grant, err := b.Acquire(ctx, want)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (b *Budget) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	grant, err := b.AcquireAtLeast(ctx, want, minimum)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (b *Budget) PacingReserveTransfer() (PacingTransferSlot, error) {
	slot, err := b.ReserveTransfer()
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
		release: slot.Release,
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
	grant, err := p.Acquire(ctx, want)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (p *Subpool) PacingAcquireAtLeast(ctx context.Context, want, minimum int64) (PacingGrant, error) {
	grant, err := p.AcquireAtLeast(ctx, want, minimum)
	if grant == nil {
		return nil, err
	}
	return grant, err
}

func (p *Subpool) PacingReserveTransfer() (PacingTransferSlot, error) {
	slot, err := p.ReserveTransfer()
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
		release: slot.Release,
	}, nil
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

func (m *SubpoolManager) PacingReserveTransfer() (PacingTransferSlot, error) {
	slot, err := m.ReserveTransfer()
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
		release: slot.Release,
	}, nil
}

func (m *SubpoolManager) PacingProtectMinimumBurst(minimum int64) (PacingBurstLease, error) {
	lease, err := m.ProtectMinimumBurst(minimum)
	if lease == nil {
		return nil, err
	}
	return lease, err
}
