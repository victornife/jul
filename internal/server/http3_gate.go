// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"context"
	"sync"

	"github.com/quic-go/quic-go"
)

// h3ErrorNoError is H3_NO_ERROR (RFC 9114 §8.1), used when closing a connection
// that the listener will not serve because it is shutting down.
const h3ErrorNoError = quic.ApplicationErrorCode(0x100)

// h3ConnGate is the QUIC counterpart of dynamicConnLimiter: acquire blocks the
// accept loop while limit connections are being served; 0 is unlimited.
type h3ConnGate struct {
	mu      sync.Mutex
	cond    *sync.Cond
	limit   int
	active  int
	closed  bool
	idle    chan struct{}
	history admissionHistory
}

func newH3ConnGate(limit int) *h3ConnGate {
	idle := make(chan struct{})
	close(idle)
	g := &h3ConnGate{idle: idle}
	g.cond = sync.NewCond(&g.mu)
	g.history.reset()
	g.setLimit(limit)
	return g
}

func (g *h3ConnGate) setLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	g.mu.Lock()
	if g.limit != limit {
		g.history.reset()
	}
	g.limit = limit
	g.cond.Broadcast()
	g.mu.Unlock()
}

// acquire waits for a slot until the queued connection or gate closes.
func (g *h3ConnGate) acquire(ctx context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.closed && ctx.Err() == nil && g.limit > 0 && g.active >= g.limit {
		g.history.wait()
		stop := context.AfterFunc(ctx, func() {
			g.mu.Lock()
			g.cond.Broadcast()
			g.mu.Unlock()
		})
		for !g.closed && ctx.Err() == nil && g.limit > 0 && g.active >= g.limit {
			g.cond.Wait()
		}
		stop()
		g.history.waiting--
	}
	if g.closed || ctx.Err() != nil {
		return false
	}
	if g.active == 0 {
		g.idle = make(chan struct{})
	}
	g.active++
	return true
}

func (g *h3ConnGate) release() {
	g.mu.Lock()
	if g.active > 0 {
		g.active--
		if g.active == 0 {
			close(g.idle)
		}
	}
	g.cond.Broadcast()
	g.mu.Unlock()
}

func (g *h3ConnGate) waitIdle(ctx context.Context) error {
	g.mu.Lock()
	if g.active == 0 {
		g.mu.Unlock()
		return nil
	}
	idle := g.idle
	g.mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *h3ConnGate) close() {
	g.mu.Lock()
	g.closed = true
	g.cond.Broadcast()
	g.mu.Unlock()
}

func (g *h3ConnGate) snapshot() (limit, active int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.limit, g.active
}

func (g *h3ConnGate) admission() (ConnectionAdmission, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return ConnectionAdmission{}, false
	}
	return g.history.snapshot(g.limit, g.active), true
}
