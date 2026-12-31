// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestDiagnoseDiscoveryScopeAndEvidence(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	live := deps.LiveSnapshot()
	live.ActivationID = 4
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	const query = `{"question":"discovery","pool":"catalog"}`
	scheme := "http"
	readCount, fenceCount := 0, 0
	stale := false
	now := time.Now()
	health := upstream.PoolHealth{Dynamic: true, Total: 2, Members: []upstream.MemberHealth{
		{Active: "healthy", Circuit: upstream.StateCircuitHalfOpen, Eligible: true},
		{Active: "unhealthy"},
	}, Discovery: upstream.DiscoveryProgress{
		Provider: "consul", Worker: 6, EgressGeneration: 3, MemberSource: "worker",
		AcceptedAt: now.Add(-time.Minute), FinishedAt: now, Outcome: upstream.DiscoveryFailed,
	}}
	deps.DiscoveryHealth = func(generation uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
		readCount++
		if generation != live.Generation || key.Name != "catalog" || key.Scheme != scheme || limit != maxDiagnosisPoolMembers {
			t.Errorf("wrong lookup: %d %+v %d", generation, key, limit)
		}
		return health, true, func() bool {
			fenceCount++
			return !stale || fenceCount == 1
		}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	for _, body := range []string{
		`{"question":"discovery"}`,
		`{"question":"discovery","pool":"..","pool_scheme":"http"}`,
		`{"question":"discovery","pool":"catalog","pool_scheme":"ftp"}`,
		`{"question":"discovery","pool":"catalog","request_id":"not-a-pool"}`,
		`{"question":"discovery","pool":"catalog","sent_under":{"boot_id":"expired"}}`,
	} {
		if code, _, raw := diagnoseRequest(t, s, body, t.Context()); code != http.StatusBadRequest {
			t.Fatalf("invalid scope returned %d: %s", code, raw)
		}
	}
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{
		Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead},
	})
	_, denied, _ := diagnoseRequest(t, s, query, statusOnly)
	_, expired, _ := diagnoseRequest(t, s, `{"question":"discovery","pool":"catalog","target":{"boot_id":"expired"}}`, t.Context())
	if denied.Code != adminapi.DiagnosisPermissionDenied || expired.Code != adminapi.DiagnosisTargetMismatch || readCount != 0 {
		t.Fatalf("denied or expired lookup consulted pool: %+v; %+v; reads %d", denied, expired, readCount)
	}

	for _, tc := range []struct {
		outcome   upstream.DiscoveryOutcome
		recovered bool
		code      string
	}{
		{upstream.DiscoveryFailed, false, adminapi.DiagnosisDiscoveryFailed},
		{upstream.DiscoveryEmpty, false, adminapi.DiagnosisDiscoveryEmpty},
		{upstream.DiscoveryDenied, false, adminapi.DiagnosisDiscoveryDenied},
		{upstream.DiscoveryPermissionDenied, false, adminapi.DiagnosisDiscoveryPermissionDenied},
		{upstream.DiscoveryAccepted, false, adminapi.DiagnosisDiscoveryAccepted},
		{upstream.DiscoveryAccepted, true, adminapi.DiagnosisDiscoveryRecovered},
	} {
		health.Discovery.Outcome = tc.outcome
		if tc.recovered {
			health.Discovery.RecoveredAt = now
		}
		status, d, raw := diagnoseRequest(t, s, query, t.Context())
		if status != http.StatusOK || d.Code != tc.code || d.Discovery == nil ||
			d.Discovery.Source != "upstream.discovery_worker" || d.Discovery.AcceptedAgeMS == nil ||
			*d.Discovery.AcceptedAgeMS < 60000 || d.Discovery.EgressGeneration != 3 {
			t.Fatalf("wrong worker finding: %s", raw)
		}
		if m := d.Discovery.Membership; m == nil || m.Eligible == nil || *m.Eligible != 1 ||
			m.OrdinaryEligible == nil || *m.OrdinaryEligible != 0 || m.ProbeEligible == nil || *m.ProbeEligible != 1 ||
			m.Retained != (tc.outcome != upstream.DiscoveryAccepted) || len(m.Sampled) != 2 || m.Sampled[1].Active != "unhealthy" {
			t.Fatalf("wrong independent membership result: %s", raw)
		}
	}
	savedHealth := health
	health.Total, health.Members = 0, nil
	health.Discovery.Provider, health.Discovery.EmptyInstalledAt = "kubernetes", now
	for _, outcome := range []upstream.DiscoveryOutcome{upstream.DiscoveryAcceptedEmpty, upstream.DiscoveryFailed} {
		health.Discovery.Outcome = outcome
		_, d, raw := diagnoseRequest(t, s, query, t.Context())
		wantCode := adminapi.DiagnosisDiscoveryAcceptedEmpty
		if outcome == upstream.DiscoveryFailed {
			wantCode = adminapi.DiagnosisDiscoveryFailed
		}
		if m := d.Discovery.Membership; d.Code != wantCode || m.Total != 0 || m.Eligible == nil || *m.Eligible != 0 ||
			m.EmptyInstalledAt != adminapi.Timestamp(now) || m.Retained != (outcome == upstream.DiscoveryFailed) {
			t.Fatalf("wrong empty membership projection: %s", raw)
		}
	}
	health = savedHealth
	health.Discovery = upstream.DiscoveryProgress{Provider: "consul", Worker: 7, Refreshing: true, MemberSource: "previous_worker"}
	health.Total = 3
	_, pending, _ := diagnoseRequest(t, s, query, t.Context())
	if p := pending.Discovery; pending.Code != adminapi.DiagnosisDiscoveryPending || p == nil ||
		!p.Refreshing || p.AcceptedAgeMS != nil || p.Membership.Source != "previous_worker" ||
		!p.Membership.Retained || !p.Membership.Truncated || p.Membership.Eligible != nil ||
		p.Membership.OrdinaryEligible != nil || p.Membership.ProbeEligible != nil {
		t.Fatalf("replacement inherited acceptance or a partial total: %+v", p)
	}
	health.Dynamic = false
	health.Total = 2
	health.Members[0].Circuit = upstream.StateAvailable
	_, static, _ := diagnoseRequest(t, s, query, t.Context())
	if p := static.Discovery; static.Code != adminapi.DiagnosisDiscoveryStatic || p == nil ||
		p.Source != "upstream.serving_pool" || p.Worker != 0 || p.Provider != "static" ||
		p.Membership == nil || p.Membership.Source != "configured" {
		t.Fatalf("static pool claimed a worker: %+v", p)
	}
	if m := static.Discovery.Membership; m.Eligible == nil || *m.Eligible != 1 ||
		m.OrdinaryEligible == nil || *m.OrdinaryEligible != 1 || m.ProbeEligible == nil || *m.ProbeEligible != 0 {
		t.Fatalf("ordinary traffic eligibility was not reported separately: %+v", m)
	}
	scheme = "https"
	_, secure, raw := diagnoseRequest(t, s, `{"question":"discovery","pool":"catalog","pool_scheme":"https"}`, t.Context())
	if len(secure.NextCheck.Jul) == 0 || secure.NextCheck.Jul[0].API != "GET /api/upstreams/catalog/resilience?scheme=https" {
		t.Fatalf("handoff did not retain the selected scheme: %s", raw)
	}
	scheme = "http"
	stale, fenceCount = true, 0
	_, d, raw := diagnoseRequest(t, s, query, t.Context())
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Discovery != nil || strings.Contains(raw, "/upstreams/catalog") {
		t.Fatalf("superseded lookup leaked evidence or pool-specific handoff: %s", raw)
	}
}

func TestDiagnoseDiscoveryUnavailableEvidence(t *testing.T) {
	const query = `{"question":"discovery","pool":"catalog","pool_scheme":"https"}`
	for _, tc := range []struct {
		name   string
		found  bool
		health upstream.PoolHealth
		code   string
	}{
		{name: "missing scheme", code: adminapi.DiagnosisObservationUnavailable},
		{
			name: "superseded membership", found: true,
			health: upstream.PoolHealth{Superseded: true},
			code:   adminapi.DiagnosisStaleGeneration,
		},
		{
			name: "inconsistent total", found: true,
			health: upstream.PoolHealth{Members: []upstream.MemberHealth{{Active: "healthy", Eligible: true}}},
			code:   adminapi.DiagnosisLimitReached,
		},
		{
			name: "dynamic pool without a worker", found: true,
			health: upstream.PoolHealth{Dynamic: true, Total: 1, Members: []upstream.MemberHealth{{Active: "healthy", Eligible: true}}},
			code:   adminapi.DiagnosisObservationUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := newDiagnoseFixture().deps()
			live := deps.LiveSnapshot()
			live.ActivationID = 4
			deps.LiveSnapshot = func() server.LiveSnapshot { return live }
			deps.DiscoveryHealth = func(_ uint64, key upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
				if key != (upstream.PoolSnapshotKey{Name: "catalog", Scheme: "https"}) {
					t.Fatalf("unexpected lookup: %+v", key)
				}
				return tc.health, tc.found, func() bool { return true }
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			status, d, raw := diagnoseRequest(t, s, query, t.Context())
			if status != http.StatusOK || d.Code != tc.code || d.Conclusion == adminapi.ConclusionObserved {
				t.Fatalf("unexpected finding: HTTP %d %s", status, raw)
			}
			switch {
			case !tc.found:
				if d.Discovery == nil || d.Discovery.Membership != nil || strings.Contains(raw, "/upstreams/catalog") {
					t.Fatalf("an unmatched scheme reported member evidence or a handoff: %s", raw)
				}
			case tc.health.Dynamic:
				p := d.Discovery
				if p == nil || p.Source != "upstream.serving_pool" || p.Worker != 0 || p.LatestOutcome != "" ||
					p.Membership == nil || p.Membership.Source != "none" || p.Membership.Eligible == nil || *p.Membership.Eligible != 1 {
					t.Fatalf("missing worker hid live membership or claimed a refresh: %s", raw)
				}
			default:
				if d.Discovery != nil || strings.Contains(raw, "/upstreams/catalog") {
					t.Fatalf("unusable sample disclosed membership or a handoff: %s", raw)
				}
			}
		})
	}
}
