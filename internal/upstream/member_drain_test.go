// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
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
			r.MarkMemberDrainUnsupported(p)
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
	publish("round_robin", true, false)
	if st, err = r.MemberDrain("api", address); !errors.Is(err, ErrDrainMember) {
		t.Fatalf("native exclusion lost across replacement: %+v %v", st, err)
	}
	r.Begin()
	r.Commit()
	publish("round_robin", true, false)
	if st, err = r.MemberDrain("api", address); !errors.Is(err, ErrDrainMember) {
		t.Fatalf("native exclusion lost across removal: %+v %v", st, err)
	}
	// Restart clears the process-local exclusion, and an aborted native build
	// must not introduce it on an otherwise qualified pool.
	fresh := NewRegistry(RegistryOptions{})
	defer fresh.CloseAll()
	fresh.Begin()
	p, err := fresh.For(t.Context(), cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	fresh.MarkMemberDrainUnsupported(p)
	fresh.Abort()
	fresh.Begin()
	if _, err := fresh.For(t.Context(), cfg, "http"); err != nil {
		t.Fatal(err)
	}
	fresh.Commit()
	if st, err = fresh.MemberDrain("api", address); err != nil || !st.SafeToStop {
		t.Fatalf("aborted native build affected fresh pool: %+v %v", st, err)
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

func TestMemberDrainPublicationDeadlineAndRestart(t *testing.T) {
	var logs bytes.Buffer
	r := NewRegistry(RegistryOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	defer r.CloseAll()
	const address = "127.0.0.1:8080"
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}, {Address: "127.0.0.1:8081", Weight: 1}}}
	stage := func(reg *Registry) (*Pool, *Pool) {
		t.Helper()
		reg.Begin()
		h1, err := reg.For(t.Context(), cfg, "http")
		if err != nil {
			t.Fatal(err)
		}
		h2, err := reg.For(t.Context(), cfg, "https")
		if err != nil {
			t.Fatal(err)
		}
		return h1, h2
	}
	h1, h2 := stage(r)
	r.Commit()
	a1, e1 := h1.Pick()
	a2, e2 := h2.Pick()
	if e1 != nil || e2 != nil || a1.Address != address || a2.Address != address {
		t.Fatalf("selection %v %v %v %v", a1.Address, a2.Address, e1, e2)
	}
	cfg.Servers[0].Maintenance = true
	stage(r)
	r.Commit()
	st, err := r.MemberDrain("api", address)
	if err != nil || st.Inflight != 2 || st.SafeToStop {
		t.Fatalf("aggregate %+v %v", st, err)
	}
	if _, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainObserve, time.Hour, "bad"); !errors.Is(err, ErrDrainConflict) {
		t.Fatalf("stale previous %v", err)
	}
	op, err := r.StartMemberDrain("api", address, st.Generation, MemberDrainObserve, time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.CancelMemberDrain("api", address, "bad", op.Operation); !errors.Is(err, ErrDrainGeneration) {
		t.Fatalf("stale generation %v", err)
	}
	if _, err := r.CancelMemberDrain("api", address, st.Generation, "bad"); !errors.Is(err, ErrDrainConflict) {
		t.Fatalf("stale operation %v", err)
	}
	cfg.Servers[0].Maintenance = false
	stage(r)
	r.Abort()
	after, err := r.MemberDrain("api", address)
	if err != nil || after.Operation != op.Operation || after.Inflight != 2 {
		t.Fatalf("abort altered operation %+v %v", after, err)
	}
	cfg.Servers[0].Maintenance = true
	stage(r)
	cutover := r.CommitForPublication()
	if cutover == nil {
		t.Fatal("missing publication fence")
	}
	if _, err := r.MemberDrain("api", address); !errors.Is(err, ErrDrainGeneration) {
		t.Fatalf("status during publication %v", err)
	}
	key := drainKey{"api", "tcp", address}
	r.mu.Lock()
	d := r.memberDrains[key]
	d.timer.Stop()
	d.deadline = time.Now().Add(-time.Millisecond)
	r.mu.Unlock()
	r.expireMemberDrain(key, d)
	r.mu.Lock()
	held := d.timer == nil && d.state == "waiting"
	r.mu.Unlock()
	if !held {
		t.Fatal("timer acted before cutover")
	}
	cutover(r.SnapshotPools([]PoolSnapshotKey{{Name: "api", Scheme: "http"}, {Name: "api", Scheme: "https"}}), func() {})
	// Capture late actual completion without allowing it to rewrite the
	// terminal observation result.
	h1.Release(a1.Backend)
	h2.Release(a2.Backend)
	deadline := time.Now().Add(time.Second)
	for {
		after, err = r.MemberDrain("api", address)
		if err != nil {
			t.Fatal(err)
		}
		if after.State == "incomplete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expiry not restored %+v", after)
		}
		time.Sleep(time.Millisecond)
	}
	if !after.SafeToStop || after.Natural != 2 || after.Forced != 0 {
		t.Fatalf("late safe evidence %+v", after)
	}
	if !strings.Contains(logs.String(), "upstream member drain outcome") || !strings.Contains(logs.String(), op.Operation) {
		t.Fatal("terminal log missing correlation")
	}
	fresh := NewRegistry(RegistryOptions{})
	defer fresh.CloseAll()
	stage(fresh)
	fresh.Commit()
	restarted, err := fresh.MemberDrain("api", address)
	if err != nil || !restarted.SafeToStop || restarted.Operation != "" || restarted.Generation == st.Generation {
		t.Fatalf("restart %+v %v", restarted, err)
	}
	if _, err := fresh.StartMemberDrain("api", address, st.Generation, MemberDrainForce, time.Hour, ""); !errors.Is(err, ErrDrainGeneration) {
		t.Fatalf("stale boot force %v", err)
	}
}

// A discovery refresh can remove a backend from Backends while its admitted
// work still owns the old Backend pointer. A later static declaration of that
// address must not turn missing history into a safe-to-stop assertion.
func TestMemberDrainDiscoveryHistoryExclusion(t *testing.T) {
	const address = "127.0.0.1:8080"
	for _, removed := range []bool{false, true} {
		name := "installed"
		if removed {
			name = "removed-by-refresh"
		}
		t.Run(name, func(t *testing.T) {
			discoverer := &fakeDiscoverer{targets: []Target{{Address: address, Weight: 1}}}
			r := NewRegistry(RegistryOptions{NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) {
				return discoverer, nil
			}})
			defer r.CloseAll()
			dynamic := discoveryCfg("dns", "svc.local:80")
			static := config.UpstreamConfig{Name: dynamic.Name, Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1, Maintenance: true}}}
			publish := func(cfg config.UpstreamConfig, commit bool) *Pool {
				t.Helper()
				r.Begin()
				p, err := r.For(t.Context(), cfg, "http")
				if err != nil {
					t.Fatal(err)
				}
				if commit {
					r.Commit()
				} else {
					r.Abort()
				}
				return p
			}
			// A never-published discovery candidate must not taint static
			// evidence, and a restart starts with a clean history.
			publish(dynamic, false)
			publish(static, true)
			s, err := r.MemberDrain(static.Name, address)
			if err != nil || !s.SafeToStop || !s.ForceSupported {
				t.Fatalf("aborted discovery: %+v %v", s, err)
			}
			p := publish(dynamic, true)
			at, err := p.Pick()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if at.Backend.Inflight() != 0 {
					p.Release(at.Backend)
				}
			}()
			if removed {
				if !p.applyDiscoveryTargets(p.discoveryEpoch.Load(), discoveryMembership{targets: []Target{{Address: "127.0.0.1:8081", Weight: 1}}}, time.Now(), DiscoveryHooks{}) {
					t.Fatal("refresh result rejected")
				}
				if len(p.Backends()) != 1 || p.Backends()[0] == at.Backend {
					t.Fatal("refresh did not remove the admitted backend")
				}
			}
			publish(static, true)
			if at.Backend.Inflight() != 1 {
				t.Fatal("historical attempt no longer held")
			}
			assertExcluded := func() {
				t.Helper()
				s, err := r.MemberDrain(static.Name, address)
				if !errors.Is(err, ErrDrainMember) || s.SafeToStop || s.ForceSupported {
					t.Errorf("discovery history advertised drain: %+v %v", s, err)
				}
				for _, mode := range []string{MemberDrainForce, MemberDrainObserve} {
					if s, err := r.StartMemberDrain(static.Name, address, s.Generation, mode, time.Minute, ""); !errors.Is(err, ErrDrainMember) || s.SafeToStop {
						t.Errorf("%s accepted discovery history: %+v %v", mode, s, err)
					}
				}
			}
			assertExcluded()
			p.Release(at.Backend)
			// Even when this known owner releases, incomplete discovery
			// history cannot distinguish other removed owners from zero.
			assertExcluded()
			r.Begin()
			r.Commit()
			publish(static, true)
			assertExcluded()
		})
	}
}

// A pending force authorized for ordinary HTTP must be revoked if a newly
// published consumer no longer qualifies the logical pool for bounded drain.
func TestMemberDrainConsumerExclusionCancelsPendingForce(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	defer r.CloseAll()
	const address = "127.0.0.1:8080"
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: address, Weight: 1}}}
	stage := func(exclude bool) *Pool {
		t.Helper()
		r.Begin()
		p, err := r.For(t.Context(), cfg, "http")
		if err != nil {
			t.Fatal(err)
		}
		if exclude {
			r.MarkMemberDrainUnsupported(p)
		}
		return p
	}
	p := stage(false)
	r.Commit()
	at, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	_, complete, _ := at.TrackHTTPDrain(func(time.Time, time.Time) { calls.Add(1) })
	defer complete()
	cfg.Servers[0].Maintenance = true
	stage(false)
	r.Commit()
	s, err := r.MemberDrain(cfg.Name, address)
	if err != nil {
		t.Fatal(err)
	}
	op, err := r.StartMemberDrain(cfg.Name, address, s.Generation, MemberDrainForce, time.Hour, "")
	if err != nil || op.State != "waiting" {
		t.Fatalf("arm: %+v %v", op, err)
	}
	key := drainKey{cfg.Name, "tcp", address}
	r.mu.Lock()
	d := r.memberDrains[key]
	r.mu.Unlock()
	stage(true)
	r.Abort()
	if still, err := r.MemberDrain(cfg.Name, address); err != nil || still.Operation != op.Operation || still.State != "waiting" {
		t.Fatalf("aborted consumer publication: %+v %v", still, err)
	}
	stage(true)
	r.Commit()
	r.expireMemberDrain(key, d)
	if _, err := r.MemberDrain(cfg.Name, address); calls.Load() != 0 || !errors.Is(err, ErrDrainMember) {
		t.Fatal("unqualified consumer published without revoking pending force")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.memberDrains[key] != nil || d.state != "cancelled" || d.reason != "unsupported_consumer" || d.timer != nil {
		t.Fatalf("pending operation not revoked: %s %s", d.state, d.reason)
	}
}
