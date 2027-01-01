// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	"jul/internal/upstream"
)

type publishGuardKey struct{}
type pacingTuningProofKey struct{}

// WithPacingTuningProof permits a handler build to borrow unchanged live
// resources for validation. A borrowed build must never be published.
func WithPacingTuningProof(ctx context.Context) context.Context {
	return context.WithValue(ctx, pacingTuningProofKey{}, new(atomic.Bool))
}

func PacingTuningProof(ctx context.Context) bool {
	proof, _ := ctx.Value(pacingTuningProofKey{}).(*atomic.Bool)
	return proof != nil
}

// MarkPacingTuningBorrowed records that a validation build borrowed a live resource.
func MarkPacingTuningBorrowed(ctx context.Context) {
	if proof, _ := ctx.Value(pacingTuningProofKey{}).(*atomic.Bool); proof != nil {
		proof.Store(true)
	}
}

func pacingTuningBorrowed(ctx context.Context) bool {
	proof, _ := ctx.Value(pacingTuningProofKey{}).(*atomic.Bool)
	return proof != nil && proof.Load()
}

type PublishGuard struct {
	mu                sync.Mutex
	checks            []func() (func(), error)
	handlerCutover    func(upstream.SnapshotMap, func())
	paused            bool
	clientAuthChanges map[string]bool
}

func NewPublishGuard() *PublishGuard {
	return &PublishGuard{}
}

func WithPublishGuard(ctx context.Context, guard *PublishGuard) context.Context {
	return context.WithValue(ctx, publishGuardKey{}, guard)
}

// ClientAuthChanged reports whether the prepared listener verifier differs
// from the verifier currently serving that address.
func ClientAuthChanged(ctx context.Context, addr string) bool {
	guard, _ := ctx.Value(publishGuardKey{}).(*PublishGuard)
	if guard == nil {
		return false
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return guard.clientAuthChanges[addr]
}

func (g *PublishGuard) markClientAuthChanged(addr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		panic("client auth change recorded after the publish guard was paused")
	}
	if g.clientAuthChanges == nil {
		g.clientAuthChanges = make(map[string]bool)
	}
	g.clientAuthChanges[addr] = true
}

func RegisterPublishCheck(ctx context.Context, check func() (func(), error)) bool {
	guard, _ := ctx.Value(publishGuardKey{}).(*PublishGuard)
	if guard == nil {
		return false
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.paused {
		panic("publish check registered after the publish guard was paused")
	}
	guard.checks = append(guard.checks, check)
	return true
}

// RegisterHandlerCutover lets the handler factory finalize staged resources
// and snapshots across the no-fail handler swap. It must call publish exactly
// once, synchronously, and must not modify snapshots afterward.
func RegisterHandlerCutover(ctx context.Context, cutover func(upstream.SnapshotMap, func())) bool {
	guard, _ := ctx.Value(publishGuardKey{}).(*PublishGuard)
	if guard == nil {
		return false
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.paused || guard.handlerCutover != nil {
		panic("handler cutover must be registered once before the publish guard is paused")
	}
	guard.handlerCutover = cutover
	return true
}

func (g *PublishGuard) publishHandlers(s *Server, next *handlerGen) {
	if g == nil || g.handlerCutover == nil {
		s.publishHandlerGeneration(next)
		return
	}
	g.handlerCutover(next.snapshots, func() { s.publishHandlerGeneration(next) })
}

func (g *PublishGuard) PauseAndCheck() (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	g.mu.Lock()
	if g.paused {
		g.mu.Unlock()
		return nil, fmt.Errorf("publish guard already used")
	}
	g.paused = true
	checks := append([]func() (func(), error)(nil), g.checks...)
	g.mu.Unlock()

	var releases []func()
	for _, check := range checks {
		release, err := check()
		if release != nil {
			releases = append(releases, release)
		}
		if err != nil {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
			return nil, err
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for i := len(releases) - 1; i >= 0; i-- {
				releases[i]()
			}
		})
	}, nil
}
