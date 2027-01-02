// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
)

func TestMemberDrainOperationLifecycle(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	t.Cleanup(r.CloseAll)
	const address = "127.0.0.1:8080"
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}}}
	publish := func(maintenance, backup bool) *Pool {
		t.Helper()
		cfg.Servers[0].Maintenance, cfg.Servers[0].Backup = maintenance, backup
		r.Begin()
		p, err := r.For(context.Background(), cfg, "http")
		if err != nil {
			t.Fatal(err)
		}
		r.Commit()
		return p
	}
	p := publish(false, false)
	at, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	var forced atomic.Int64
	detach, completeOwner, _ := at.TrackHTTPDrain(func(time.Time, time.Time) { forced.Add(1) })
	if _, err := r.MemberDrain("api", address); !errors.Is(err, ErrDrainMember) {
		t.Fatalf("available member: %v", err)
	}
	publish(true, false)
	status := func() MemberDrainStatus {
		t.Helper()
		s, err := r.MemberDrain("api", address)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	start := func(gen, mode string, wait time.Duration) MemberDrainStatus {
		t.Helper()
		s, err := r.StartMemberDrain("api", address, gen, mode, wait, "")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// Drive the timer callback without wall-clock sleeps. Stop the actual
	// timer before invoking the exact callback used in production.
	expire := func() {
		t.Helper()
		key := drainKey{"api", "tcp", address}
		r.mu.Lock()
		d := r.memberDrains[key]
		d.timer.Stop()
		r.mu.Unlock()
		r.expireMemberDrain(key, d)
	}
	s := status()
	if s.State != "graceful" || s.Inflight != 1 || s.SafeToStop {
		t.Fatalf("graceful: %+v", s)
	}
	if _, err := r.StartMemberDrain("api", address, "stale", MemberDrainForce, time.Hour, ""); !errors.Is(err, ErrDrainGeneration) {
		t.Fatalf("stale: %v", err)
	}
	for _, wait := range []time.Duration{0, -1, MemberDrainMaximumWait + 1} {
		if _, err := r.StartMemberDrain("api", address, s.Generation, MemberDrainForce, wait, ""); !errors.Is(err, ErrDrainRequest) {
			t.Fatalf("wait %v: %v", wait, err)
		}
	}
	observe := start(s.Generation, MemberDrainObserve, time.Hour)
	if observe.Operation == "" || observe.State != "waiting" || observe.RemainingMS == nil {
		t.Fatalf("observation: %+v", observe)
	}
	if rep := start(s.Generation, MemberDrainObserve, time.Hour); rep.Operation != observe.Operation || *rep.RemainingMS > *observe.RemainingMS {
		t.Fatalf("repeat: %+v", rep)
	}
	if _, err := r.StartMemberDrain("api", address, s.Generation, MemberDrainForce, time.Hour, ""); !errors.Is(err, ErrDrainConflict) {
		t.Fatalf("change of mode: %v", err)
	}
	expire()
	if found := status(); found.State != "incomplete" || found.Reason != "deadline_exceeded" || found.SafeToStop || forced.Load() != 0 {
		t.Fatalf("bounded observation: %+v force=%d", found, forced.Load())
	}
	publish(false, false)
	publish(true, false)
	second := status()
	if second.Generation == s.Generation {
		t.Fatal("resume/re-drain reused generation")
	}
	force := start(second.Generation, MemberDrainForce, time.Hour)
	publish(true, false)
	if current := status(); current.Generation != second.Generation || current.Operation != force.Operation {
		t.Fatalf("unrelated reload: %+v", current)
	}
	expire()
	if current := status(); current.State != "closing" || current.SafeToStop || forced.Load() != 1 {
		t.Fatalf("expiry: %+v forced=%d", current, forced.Load())
	}
	if _, err := r.CancelMemberDrain("api", address, second.Generation, force.Operation); !errors.Is(err, ErrDrainConflict) {
		t.Fatalf("cancel after expiry: %v", err)
	}
	detach()
	if before := status(); before.Forced != 0 || before.Inflight != 1 {
		t.Fatalf("disarming retirement released admission: %+v", before)
	}
	completeOwner()
	completeOwner()
	if complete := status(); !complete.SafeToStop || complete.State != "complete" || complete.Forced != 1 || complete.Natural != 0 {
		t.Fatalf("complete: %+v", complete)
	}
	publish(false, false)
	publish(true, true)
	if st := status(); st.Generation == second.Generation || st.State != "drained" {
		t.Fatalf("new role generation: %+v", st)
	}
}

func TestMemberDrainCancelAndLateAttachment(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	defer r.CloseAll()
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8080", Weight: 1}}}
	publish := func(maintenance bool) *Pool {
		t.Helper()
		cfg.Servers[0].Maintenance = maintenance
		r.Begin()
		p, err := r.For(t.Context(), cfg, "http")
		if err != nil {
			t.Fatal(err)
		}
		r.Commit()
		return p
	}
	p := publish(false)
	at, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	publish(true)
	s, err := r.MemberDrain("api", cfg.Servers[0].Address)
	if err != nil {
		t.Fatal(err)
	}
	arm, err := r.StartMemberDrain("api", cfg.Servers[0].Address, s.Generation, MemberDrainForce, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	key := drainKey{"api", "tcp", cfg.Servers[0].Address}
	r.mu.Lock()
	old := r.memberDrains[key]
	r.mu.Unlock()
	cancelled, err := r.CancelMemberDrain("api", cfg.Servers[0].Address, s.Generation, arm.Operation)
	if err != nil || cancelled.State != "cancelled" {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
	r.expireMemberDrain(key, old)
	var count atomic.Int64
	detach, completeOwner, _ := at.TrackHTTPDrain(func(time.Time, time.Time) { count.Add(1) })
	if count.Load() != 0 {
		t.Fatal("cancelled operation forced late attachment")
	}
	detach()
	completeOwner()
	publish(false)
	at, err = p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	publish(true)
	s, err = r.MemberDrain("api", cfg.Servers[0].Address)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.StartMemberDrain("api", cfg.Servers[0].Address, s.Generation, MemberDrainForce, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	d := r.memberDrains[key]
	d.timer.Stop()
	r.mu.Unlock()
	r.expireMemberDrain(key, d)
	detach, completeOwner, wasForced := at.TrackHTTPDrain(func(time.Time, time.Time) { count.Add(1) })
	if !wasForced() || count.Load() != 1 {
		t.Fatal("expiry did not target late attachment")
	}
	detach()
	completeOwner()
	s, err = r.MemberDrain("api", cfg.Servers[0].Address)
	if err != nil || !s.SafeToStop || s.Forced != 1 {
		t.Fatalf("completion: %+v %v", s, err)
	}
}

func TestMemberDrainRetiredOwnersAndNativeExclusion(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	defer r.CloseAll()
	const address = "127.0.0.1:8080"
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}}}
	publish := func(strategy string, maintenance, native bool) *Pool {
		t.Helper()
		cfg.Strategy, cfg.Servers[0].Maintenance = strategy, maintenance
		r.Begin()
		p, err := r.For(t.Context(), cfg, "http")
		if err != nil {
			t.Fatal(err)
		}
		if native {
			r.MarkDrainForceUnsupported(p)
		}
		r.Commit()
		return p
	}
	old := publish("round_robin", false, false)
	at, err := old.Pick()
	if err != nil {
		t.Fatal(err)
	}
	stale := old.Snapshot()
	current := publish("least_conn", true, false)
	if current == old {
		t.Fatal("expected replacement")
	}
	if _, err := stale.Pick(); err == nil {
		t.Fatal("old serving snapshot admitted removed member")
	}
	st, err := r.MemberDrain("api", address)
	if err != nil || st.Inflight != 1 || st.SafeToStop || st.ForceSupported {
		t.Fatalf("retired owner evidence: %+v %v", st, err)
	}
	if _, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Minute, ""); !errors.Is(err, ErrDrainMember) {
		t.Fatalf("force with retired owner: %v", err)
	}
	old.Release(at.Backend)
	st, err = r.MemberDrain("api", address)
	if err != nil || !st.SafeToStop || !st.ForceSupported {
		t.Fatalf("retired owner released: %+v %v", st, err)
	}
	publish("least_conn", true, true)
	st, err = r.MemberDrain("api", address)
	if !errors.Is(err, ErrDrainMember) {
		t.Fatalf("native exclusion: %+v %v", st, err)
	}
	publish("least_conn", true, false)
	st, err = r.MemberDrain("api", address)
	if !errors.Is(err, ErrDrainMember) {
		t.Fatalf("native exclusion lost across reuse: %+v %v", st, err)
	}
}

func TestMemberDrainEscalationCAS(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	defer r.CloseAll()
	const address = "127.0.0.1:8080"
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}}}
	r.Begin()
	p, err := r.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	at, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release(at.Backend)
	cfg.Servers[0].Maintenance = true
	r.Begin()
	if _, err := r.For(t.Context(), cfg, "http"); err != nil {
		t.Fatal(err)
	}
	r.Commit()
	st, err := r.MemberDrain("api", address)
	if err != nil {
		t.Fatal(err)
	}
	observe, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainObserve, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Hour, observe.Operation); !errors.Is(err, ErrDrainConflict) {
		t.Fatalf("active observation escalated: %v", err)
	}
	k := drainKey{"api", "tcp", address}
	r.mu.Lock()
	prior := r.memberDrains[k]
	r.mu.Unlock()
	if _, err := r.CancelMemberDrain("api", address, st.Generation, observe.Operation); err != nil {
		t.Fatal(err)
	}
	for _, prev := range []string{"", "stale"} {
		if _, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Hour, prev); !errors.Is(err, ErrDrainConflict) {
			t.Fatalf("stale escalation approved: %v", err)
		}
	}
	force, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Hour, observe.Operation)
	if err != nil || force.Operation == observe.Operation || force.Generation != observe.Generation {
		t.Fatalf("escalation: %+v %v", force, err)
	}
	r.expireMemberDrain(k, prior)
	retry, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Hour, observe.Operation)
	if err != nil || retry.Operation != force.Operation || retry.State != "waiting" || *retry.RemainingMS > *force.RemainingMS {
		t.Fatalf("retry rearmed or stale timer fired: %+v %v", retry, err)
	}
}
