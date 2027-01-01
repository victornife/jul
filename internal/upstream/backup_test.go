// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"jul/internal/affinity"
	"jul/internal/config"
)

const (
	primaryA = "10.0.0.1:80"
	primaryB = "10.0.0.2:80"
	standbyC = "10.0.0.3:80"
)

func backupServers(backupC bool) []config.UpstreamServer {
	return []config.UpstreamServer{
		{Address: primaryA, Weight: 1},
		{Address: primaryB, Weight: 1},
		{Address: standbyC, Weight: 1, Backup: backupC},
	}
}

func backupPool(t *testing.T, cfg config.UpstreamConfig) *Pool {
	t.Helper()
	cfg.Name, cfg.Servers, cfg.MaxFails = "api", backupServers(true), 1
	if cfg.FailTimeout == 0 {
		cfg.FailTimeout = config.Duration(time.Hour)
	}
	if cfg.Strategy == "consistent_hash" {
		cfg.Hash = &config.HashConfig{Key: "client_ip"}
	}
	p, err := NewPool(cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func backend(t *testing.T, p *Pool, address string) *Backend {
	t.Helper()
	for _, b := range p.Backends() {
		if b.Address == address {
			return b
		}
	}
	t.Fatalf("no member %s", address)
	return nil
}

// picks returns how often each address was selected across 32 keyed requests.
func picks(t *testing.T, p *Pool) map[string]int {
	t.Helper()
	got := map[string]int{}
	for i := range 32 {
		at, err := p.pickKeyed(affinity.KeyOf(fmt.Sprint(i)), nil)
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		got[at.Address]++
		p.Release(at.Backend)
	}
	return got
}

func TestBackupServesOnlyWithoutAnEligiblePrimary(t *testing.T) {
	for _, strategy := range []string{"round_robin", "least_conn", "weighted_round_robin", "consistent_hash"} {
		t.Run(strategy, func(t *testing.T) {
			p := backupPool(t, config.UpstreamConfig{Strategy: strategy})
			group := func(want string) {
				t.Helper()
				if got := ServingGroup(p.Backends()); got != want {
					t.Fatalf("serving group = %q, want %q", got, want)
				}
			}
			if got := picks(t, p); got[primaryA]+got[primaryB] != 32 {
				t.Fatalf("healthy primaries: %v", got)
			}
			group(ServingPrimary)

			backend(t, p, primaryA).setActiveHealthy(false)
			if got := picks(t, p); got[primaryB] != 32 {
				t.Fatalf("one primary down: %v", got)
			}
			group(ServingPrimary)

			backend(t, p, primaryB).setActiveHealthy(false)
			if got := picks(t, p); got[standbyC] != 32 {
				t.Fatalf("both primaries down: %v", got)
			}
			group(ServingStandby)

			backend(t, p, standbyC).setActiveHealthy(false)
			if _, err := p.Pick(); err == nil {
				t.Fatal("selected a member with every group unavailable")
			}
			group(ServingNone)

			backend(t, p, standbyC).setActiveHealthy(true)
			backend(t, p, primaryA).setActiveHealthy(true)
			if got := picks(t, p); got[primaryA] != 32 {
				t.Fatalf("after failback: %v", got)
			}
			group(ServingPrimary)
		})
	}
}

func TestBackupDoesNotAbsorbSaturatedPrimaries(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{Resilience: &config.ResilienceConfig{MaxActivePerBackend: 1}})
	for range 2 {
		at, err := p.Pick()
		if err != nil || at.Address == standbyC {
			t.Fatalf("pick = %v, %v", at.Backend, err)
		}
		defer p.Release(at.Backend)
	}
	if at, err := p.Pick(); !errors.Is(err, ErrBackendAtCapacity) {
		t.Fatalf("saturated primaries: pick = %v, %v", at.Backend, err)
	}
}

func TestBackupTakesPermittedRetries(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{})
	tried := map[BackendIdentity]struct{}{backend(t, p, primaryA).Identity(): {}}
	at, err := p.pickExcluding(tried)
	if err != nil || at.Address != primaryB {
		t.Fatalf("first retry = %v, %v", at.Backend, err)
	}
	p.Release(at.Backend)

	tried[backend(t, p, primaryB).Identity()] = struct{}{}
	if !p.hasUntried(t.Context(), tried) {
		t.Fatal("standby was not offered as a retry candidate")
	}
	at, err = p.pickExcluding(tried)
	if err != nil || at.Address != standbyC {
		t.Fatalf("second retry = %v, %v", at.Backend, err)
	}
	p.Release(at.Backend)
}

func TestBackupCoversAHalfOpenPrimaryBeyondItsProbe(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{FailTimeout: config.Duration(20 * time.Millisecond)})
	backend(t, p, primaryB).setActiveHealthy(false)
	at, err := p.Pick()
	if err != nil || at.Address != primaryA {
		t.Fatalf("pick = %v, %v", at.Backend, err)
	}
	p.MarkFailure(at)
	p.Release(at.Backend)
	if got := picks(t, p); got[standbyC] != 32 {
		t.Fatalf("open circuit: %v", got)
	}

	time.Sleep(30 * time.Millisecond)
	probe, err := p.Pick()
	if err != nil || probe.Address != primaryA {
		t.Fatalf("probe = %v, %v", probe.Backend, err)
	}
	spare, err := p.Pick()
	if err != nil || spare.Address != standbyC {
		t.Fatalf("request beside the probe = %v, %v", spare.Backend, err)
	}
	p.Release(spare.Backend)
	p.MarkSuccess(probe)
	p.Release(probe.Backend)
	if got := picks(t, p); got[primaryA] != 32 {
		t.Fatalf("after recovery: %v", got)
	}
}

func TestBackupRoleChangeKeepsMemberState(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{})
	member := backend(t, p, standbyC)
	at, err := p.pickExcluding(map[BackendIdentity]struct{}{
		backend(t, p, primaryA).Identity(): {}, backend(t, p, primaryB).Identity(): {},
	})
	if err != nil || at.Backend != member {
		t.Fatalf("pick = %v, %v", at.Backend, err)
	}

	p.UpdateBackends(backupServers(false))
	if backend(t, p, standbyC) != member || member.Backup() || member.Inflight() != 1 {
		t.Fatalf("promotion replaced or reset the member: backup=%t in flight=%d", member.Backup(), member.Inflight())
	}
	p.Release(member)
	if got := ServingGroup(p.Backends()); got != "" {
		t.Fatalf("serving group without standby members = %q", got)
	}
	if got := picks(t, p); got[standbyC] == 0 {
		t.Fatalf("promoted member never selected: %v", got)
	}
}

func TestBackupEligibilityEvidenceRespectsServingTier(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{Resilience: &config.ResilienceConfig{MaxActivePerBackend: 1}})
	check := func(wantGroup string, wantEligible int, wantBackup bool) {
		t.Helper()
		view, _ := p.Snapshot().ReadHealth(3)
		count := 0
		for _, m := range view.Members {
			if m.Eligible {
				count++
			}
			if m.Backup && m.Eligible != wantBackup {
				t.Fatalf("standby eligibility=%t want %t", m.Eligible, wantBackup)
			}
		}
		res, stats := p.Resilience(), p.Stats()
		if count != wantEligible || stats.Eligible != wantEligible || res.Eligible != wantEligible || res.ServingGroup != wantGroup {
			t.Fatalf("diagnose=%d stats=%d resilience=%d group=%q; want %d %q", count, stats.Eligible, res.Eligible, res.ServingGroup, wantEligible, wantGroup)
		}
	}
	check(ServingPrimary, 2, false)
	first, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	check(ServingPrimary, 0, false)
	p.Release(first.Backend)
	p.Release(second.Backend)
	backend(t, p, primaryA).setActiveHealthy(false)
	backend(t, p, primaryB).setActiveHealthy(false)
	check(ServingStandby, 1, true)
	backend(t, p, primaryB).setActiveHealthy(true)
	check(ServingPrimary, 1, false)
}
func TestBackupBoundedEvidenceDoesNotInferFailoverFromPartialView(t *testing.T) {
	p := backupPool(t, config.UpstreamConfig{})
	p.UpdateBackends([]config.UpstreamServer{{Address: standbyC, Weight: 1, Backup: true}, {Address: primaryA, Weight: 1}})
	view, _ := p.Snapshot().ReadHealth(1)
	if view.Total != 2 || len(view.Members) != 1 || !view.Members[0].Backup || view.Members[0].Eligible {
		t.Fatalf("partial view must not infer standby eligibility: %+v", view)
	}
}
