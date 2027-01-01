// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
)

type blockingDiscoverer struct {
	started chan struct{}
	release chan struct{}
	targets []Target
	once    sync.Once
}

func (d *blockingDiscoverer) Resolve(context.Context) ([]Target, error) {
	d.once.Do(func() { close(d.started) })
	<-d.release // deliberately ignore cancellation to prove epoch fencing
	return d.targets, nil
}
func (*blockingDiscoverer) Describe() string { return "blocking" }

type immediateDiscoverer struct{ targets []Target }

func (d immediateDiscoverer) Resolve(context.Context) ([]Target, error) { return d.targets, nil }
func (immediateDiscoverer) Describe() string                            { return "immediate" }

type authoritativeEmptyDiscoverer struct{ Discoverer }

func (authoritativeEmptyDiscoverer) acceptsEmptySnapshot() bool { return true }

type funcDiscoverer func() []Target

func (f funcDiscoverer) Resolve(context.Context) ([]Target, error) { return f(), nil }
func (funcDiscoverer) Describe() string                            { return "func" }

func TestStaleEmptyPreflightCannotReplaceNewerAcceptedMembership(t *testing.T) {
	up := discoveryCfg("kubernetes", "")
	ready := []Target{{Address: "127.0.0.1:8081"}}
	var during func()
	d := authoritativeEmptyDiscoverer{funcDiscoverer(func() []Target {
		if during == nil {
			return ready
		}
		during()
		return nil
	})}
	r := NewRegistry(RegistryOptions{
		NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) { return d, nil },
	})
	defer r.CloseAll()
	build := func(egress uint64) *Pool {
		t.Helper()
		r.Begin()
		r.SetEgressGeneration(egress, nil)
		p, err := r.For(t.Context(), up, "http")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := build(1)
	r.Commit()
	_, epoch := p.beginDiscoveryGeneration("kubernetes", 1)

	// The old worker accepts a result while the candidate is being prepared.
	during = func() {
		p.applyDiscoveryTargets(epoch, discoveryMembership{targets: ready}, time.Now(), DiscoveryHooks{})
	}
	build(2)
	r.Commit()
	if len(p.Backends()) != 1 {
		t.Fatal("superseded empty preflight withdrew a newer membership")
	}

	during = func() {}
	build(3)
	r.Commit()
	if len(p.Backends()) != 0 {
		t.Fatal("current empty preflight was not installed")
	}
}

func TestLateAuthoritativeEmptyCannotWithdrawNewWorkerMembership(t *testing.T) {
	p, err := NewPool(discoveryCfg("kubernetes", ""), "http")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	oldCtx, oldEpoch := p.beginDiscoveryGeneration("kubernetes", 11)
	resolved, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var oldPublished atomic.Bool
	go func() {
		defer close(done)
		p.refreshOnce(oldCtx, oldEpoch, authoritativeEmptyDiscoverer{immediateDiscoverer{}}, DiscoveryHooks{
			Now: func() time.Time {
				close(resolved)
				<-resume
				return time.Now()
			},
			OnBackends: func(string, int) { oldPublished.Store(true) },
		}, nil)
	}()
	defer close(resume)
	select {
	case <-resolved:
	case <-time.After(time.Second):
		t.Fatal("old result did not reach publication")
	}
	newCtx, newEpoch := p.beginDiscoveryGeneration("kubernetes", 12)
	p.refreshOnce(newCtx, newEpoch, immediateDiscoverer{targets: []Target{{Address: "127.0.0.1:8081"}}}, DiscoveryHooks{}, nil)
	// Advance the old goroutine all the way through its publication attempt.
	resume <- struct{}{}
	<-done
	h, _ := p.Snapshot().ReadDiscoveryHealth(4)
	if h.Total != 1 || h.Discovery.Outcome != DiscoveryAccepted || !h.Discovery.EmptyInstalledAt.IsZero() || oldPublished.Load() {
		t.Fatalf("retired worker changed membership or telemetry: %+v", h)
	}
}

func TestDiscoveryResultFromRetiredEgressGenerationCannotOverwriteNewGeneration(t *testing.T) {
	p, err := NewPool(config.UpstreamConfig{
		Name:      "svc",
		Servers:   []config.UpstreamServer{{Address: "127.0.0.1:8000", Weight: 1}},
		Discovery: &config.DiscoveryConfig{Type: "consul"},
	}, "http")
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer p.Close()

	old := &blockingDiscoverer{
		started: make(chan struct{}),
		release: make(chan struct{}),
		targets: []Target{{Address: "127.0.0.1:8001", Weight: 1}},
	}
	p.startDiscovery(old, time.Hour, DiscoveryHooks{}, nil, "consul", 11)
	select {
	case <-old.started:
	case <-time.After(time.Second):
		t.Fatal("old discovery generation did not start")
	}
	snap := p.Snapshot()
	before, stillBefore := snap.ReadDiscoveryHealth(8)
	if !stillBefore() || !before.Discovery.Refreshing || before.Discovery.EgressGeneration != 11 ||
		before.Discovery.MemberSource != "configured_seed" || !before.Discovery.AcceptedAt.IsZero() {
		t.Fatalf("unexpected pending worker evidence: %+v", before.Discovery)
	}

	// This is the Publish boundary for the discovery worker. Generation A is
	// cancelled/fenced, then B is installed. The A provider deliberately ignores
	// cancellation and returns later; its result must be dropped.
	p.StopDiscovery()
	if got := p.DiscoveryLastSuccess(); stillBefore() || !got.IsZero() {
		t.Fatalf("stopped generation retained evidence or freshness at %v", got)
	}
	newSuccessAt := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	p.startDiscovery(immediateDiscoverer{targets: []Target{{Address: "127.0.0.1:8002", Weight: 1}}}, time.Hour, DiscoveryHooks{
		Now: func() time.Time { return newSuccessAt },
	}, nil, "consul", 12)

	// The worker installs targets before it stores freshness, so wait for
	// both to be published.
	deadline := time.Now().Add(time.Second)
	for {
		backends := p.Backends()
		success := p.DiscoveryLastSuccess()
		if len(backends) == 1 && backends[0].Address == "127.0.0.1:8002" && success.Equal(newSuccessAt) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("new generation not applied: targets %+v, freshness %v, want %v", backends, success, newSuccessAt)
		}
		time.Sleep(time.Millisecond)
	}

	close(old.release)
	time.Sleep(20 * time.Millisecond)
	backends := p.Backends()
	if len(backends) != 1 || backends[0].Address != "127.0.0.1:8002" {
		t.Fatalf("late generation-A result overwrote B: %+v", backends)
	}
	if got := p.DiscoveryLastSuccess(); !got.Equal(newSuccessAt) {
		t.Fatalf("late generation-A result changed freshness to %v, want %v", got, newSuccessAt)
	}
	after, current := snap.ReadDiscoveryHealth(8)
	if !current() || after.Discovery.EgressGeneration != 12 || after.Discovery.Worker == before.Discovery.Worker ||
		after.Discovery.Outcome != DiscoveryAccepted || after.Discovery.AcceptedAt != newSuccessAt ||
		!after.Discovery.RecoveredAt.IsZero() || !after.Discovery.Changed || after.Total != 1 {
		t.Fatalf("late generation-A result altered worker evidence: %+v", after)
	}
}
