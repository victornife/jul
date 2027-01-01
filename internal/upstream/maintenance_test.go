// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/affinity"
	"jul/internal/config"
)

func maintenanceServers(drainA, drainB bool) []config.UpstreamServer {
	return []config.UpstreamServer{
		{Address: "10.0.0.1:80", Weight: 1, Maintenance: drainA},
		{Address: "10.0.0.2:80", Weight: 1, Maintenance: drainB},
	}
}

func maintenancePool(t *testing.T, strategy string) *Pool {
	t.Helper()
	cfg := config.UpstreamConfig{Name: "api", Strategy: strategy, Servers: maintenanceServers(false, false),
		MaxFails: 1, FailTimeout: config.Duration(time.Hour)}
	if strategy == "consistent_hash" {
		cfg.Hash = &config.HashConfig{Key: "client_ip"}
	}
	p, err := NewPool(cfg, "http")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestMaintenanceExcludesMemberFromAffinityAndRetry(t *testing.T) {
	for _, strategy := range []string{"round_robin", "least_conn", "weighted_round_robin", "consistent_hash"} {
		t.Run(strategy, func(t *testing.T) {
			p := maintenancePool(t, strategy)
			p.UpdateBackends(maintenanceServers(true, false))
			for i := range 32 {
				at, err := p.pickKeyed(affinity.KeyOf(fmt.Sprint(i)), nil)
				if err != nil || at.Address != "10.0.0.2:80" {
					t.Fatalf("pick %d = %v, %v", i, at.Backend, err)
				}
				p.Release(at.Backend)
			}
			peerOnly := map[BackendIdentity]struct{}{p.Backends()[1].Identity(): {}}
			if _, err := p.pickExcluding(peerOnly); err == nil {
				t.Fatal("retry fell back to the draining member")
			}
			if p.hasUntried(t.Context(), peerOnly) {
				t.Fatal("draining member counted as an untried retry candidate")
			}
		})
	}
}

func TestMaintenancePreservesMemberStateAcrossResume(t *testing.T) {
	p := maintenancePool(t, "round_robin")
	at, err := p.Pick()
	if err != nil {
		t.Fatal(err)
	}
	member := at.Backend
	p.MarkFailure(at)

	drainA := member.Address == "10.0.0.1:80"
	p.UpdateBackends(maintenanceServers(drainA, !drainA))
	if st := member.CircuitStatus(); st.State != StateMaintenance || !st.OpenUntil.IsZero() {
		t.Fatalf("status while drained = %+v", st)
	}
	if member.Inflight() != 1 {
		t.Fatalf("in flight = %d, want the admitted request", member.Inflight())
	}
	health, _ := p.Snapshot().ReadHealth(8)
	for _, m := range health.Members {
		if m.Maintenance != (m.Identity == member.Identity()) || m.Eligible == m.Maintenance {
			t.Fatalf("diagnosis member = %+v", m)
		}
	}
	p.Release(member)

	p.UpdateBackends(maintenanceServers(false, false))
	if got := member.State(); got != StateCircuitOpen {
		t.Fatalf("state after resume = %s, want the circuit evidence kept", got)
	}
	for _, b := range p.Backends() {
		if b.Identity() == member.Identity() && b != member {
			t.Fatal("resume replaced the member")
		}
	}
}

func TestMaintenanceBoundaryUnderConcurrentDispatch(t *testing.T) {
	p := maintenancePool(t, "least_conn")
	// Odd while a published drain is in force.
	var epoch atomic.Uint64
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				before := epoch.Load()
				at, err := p.Pick()
				if err != nil {
					t.Error(err)
					return
				}
				if before%2 == 1 && epoch.Load() == before && at.Address == "10.0.0.1:80" {
					t.Error("member selected after the drain was published")
				}
				p.Release(at.Backend)
			}
		}()
	}
	for range 200 {
		p.UpdateBackends(maintenanceServers(true, false))
		epoch.Add(1)
		time.Sleep(50 * time.Microsecond)
		epoch.Add(1)
		p.UpdateBackends(maintenanceServers(false, false))
	}
	stop.Store(true)
	wg.Wait()
}
