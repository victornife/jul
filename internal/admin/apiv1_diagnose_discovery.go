// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/url"
	"time"

	"jul/internal/adminapi"
	"jul/internal/server"
	"jul/internal/upstream"
)

func normalizeDiscoveryScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" || sc.Listen != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "discovery diagnosis accepts only a pool, optional pool_scheme and optional target"
	}
	if !validDiagnosisPool(sc.Pool) {
		return sc, "discovery diagnosis requires a safe pool name of at most 128 bytes"
	}
	if sc.PoolScheme == "" {
		sc.PoolScheme = "http"
	}
	if sc.PoolScheme != "http" && sc.PoolScheme != "https" {
		return sc, "pool_scheme must be http or https"
	}
	return sc, ""
}

func (s *Server) readDiscoveryDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "No installed pool view matches this name and scheme."
	if live.ActivationID == 0 || ctx.Err() != nil || !authorized() {
		return d
	}
	flags := s.buildCapabilities()
	out := &adminapi.DiagnosisDiscovery{
		Source: "upstream.serving_pool", ActivationID: live.ActivationID, SampledAt: adminapi.Timestamp(time.Now()),
		ConsulCompiled: flags.Consul, KubeCompiled: flags.Kubernetes,
	}
	if s.deps.DiscoveryHealth == nil {
		d.Discovery = out
		return d
	}
	key := upstream.PoolSnapshotKey{Name: d.Scope.Pool, Scheme: d.Scope.PoolScheme}
	health, found, current := s.deps.DiscoveryHealth(live.Generation, key, maxDiagnosisPoolMembers)
	d.Provenance.EvidenceReads++
	if current == nil || !current() || health.Superseded {
		return staleDiscovery(d)
	}
	if !found {
		d.Discovery = out
		return d
	}
	if health.Total < len(health.Members) || len(health.Members) > maxDiagnosisPoolMembers {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The pool producer did not return a bounded membership sample."
		return d
	}
	input := d
	now := time.Now()
	out.SampledAt = adminapi.Timestamp(now)
	d.Limitations = []string{
		"Discovery reads the worker's latest local result without refreshing the provider. Age alone does not prove stale membership.",
		"Eligibility is a separate current sample, not an observation of any request. Member addresses and provider identities are not disclosed.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Compare the refresh result with current pool health and check the provider separately if refresh failed.",
		Docs:    "docs/service-discovery.md#diagnose-discovery",
		Jul: []adminapi.DiagnosisNativeCheck{
			{API: "GET /api/upstreams/" + url.PathEscape(key.Name) + "/resilience?scheme=" + key.Scheme, Permission: "status:read", Purpose: "Inspect live membership and health for the selected upstream scheme."},
			{API: "GET /api/runtime/overview", Permission: "status:read", Purpose: "Open native upstream health in Overview."},
		},
	}
	p := health.Discovery
	members := projectDiscoveryMembers(health)
	out.Membership = &members
	out.Fallback = DescribeUpstreamFallback(health.Fallback)
	if !health.Dynamic {
		out.Provider, members.Source = "static", "configured"
		d.Code, d.Summary = adminapi.DiagnosisDiscoveryStatic, "This serving pool is static; no discovery worker is expected."
	} else if p.Worker == 0 || p.Provider == "" {
		d.Summary = "The dynamic pool is installed, but current discovery worker evidence is unavailable."
	} else {
		out.Source = "upstream.discovery_worker"
		out.Provider, out.Worker, out.EgressGeneration = p.Provider, p.Worker, p.EgressGeneration
		out.Refreshing, out.LatestOutcome = p.Refreshing, string(p.Outcome)
		if !p.FinishedAt.IsZero() {
			out.LatestFinishedAt = adminapi.Timestamp(p.FinishedAt)
		}
		if !p.AcceptedAt.IsZero() {
			out.AcceptedAt = adminapi.Timestamp(p.AcceptedAt)
			out.AcceptedAgeMS = new(max(int64(0), now.Sub(p.AcceptedAt).Milliseconds()))
			out.AcceptedChanged = new(p.Changed)
		}
		if !p.RecoveredAt.IsZero() {
			out.RecoveredAt = adminapi.Timestamp(p.RecoveredAt)
		}
		members.Retained = (health.Total > 0 || !p.EmptyInstalledAt.IsZero()) &&
			(p.MemberSource == "previous_worker" || p.Outcome != "" && !p.Outcome.Accepted())
		switch p.Outcome {
		case upstream.DiscoveryAccepted:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryAccepted, "The worker accepted a non-empty refresh. Current member eligibility is reported separately."
			if out.RecoveredAt != "" {
				d.Code, d.Summary = adminapi.DiagnosisDiscoveryRecovered, "The worker recovered from a failed or non-authoritative empty refresh. Its latest accepted result contains targets."
			}
		case upstream.DiscoveryAcceptedEmpty:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryAcceptedEmpty, "A complete Kubernetes refresh installed zero ready targets. This pool has no discovered backend for new selections."
		case upstream.DiscoveryEmpty:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryEmpty, "The latest refresh returned no targets and did not replace serving membership."
		case upstream.DiscoveryFailed:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryFailed, "The latest refresh failed and did not replace serving membership."
		case upstream.DiscoveryDenied:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryDenied, "The installed discovery worker's guarded request was denied by egress policy."
		case upstream.DiscoveryPermissionDenied:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryPermissionDenied, "The Kubernetes API denied the list request. The worker did not replace serving membership."
		default:
			d.Code, d.Summary = adminapi.DiagnosisDiscoveryPending, "No refresh has finished for this installed worker."
		}
	}
	if !current() {
		return staleDiscovery(input)
	}
	d.Discovery = out
	d.Provenance.RecordsRead += len(members.Sampled)
	if d.Code != adminapi.DiagnosisObservationUnavailable {
		d.Conclusion = adminapi.ConclusionObserved
		d.Freshness.State, d.Freshness.ObservedAt = "current", out.SampledAt
	}
	return d
}

func staleDiscovery(d adminapi.Diagnosis) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisStaleGeneration, "The serving pool or discovery worker changed during the read. Refresh the diagnosis."
	d.Freshness.State = "stale"
	return d
}

func projectDiscoveryMembers(health upstream.PoolHealth) adminapi.DiagnosisDiscoveryMembers {
	source := health.Discovery.MemberSource
	if source == "" {
		source = "none"
	}
	out := adminapi.DiagnosisDiscoveryMembers{
		Source: source, Total: health.Total, Truncated: health.Total > len(health.Members),
		Sampled: make([]adminapi.DiagnosisDiscoveryMember, 0, len(health.Members)),
	}
	if !health.Discovery.EmptyInstalledAt.IsZero() {
		out.EmptyInstalledAt = adminapi.Timestamp(health.Discovery.EmptyInstalledAt)
	}
	ordinary, probes := 0, 0
	for _, m := range health.Members {
		out.Sampled = append(out.Sampled, adminapi.DiagnosisDiscoveryMember{
			Active: m.Active, Circuit: string(m.Circuit), AtCapacity: m.AtCapacity, Eligible: m.Eligible,
		})
		if m.Eligible {
			if m.Circuit == upstream.StateCircuitHalfOpen {
				probes++
			} else {
				ordinary++
			}
		}
	}
	if !out.Truncated {
		out.Eligible = new(ordinary + probes)
		out.OrdinaryEligible, out.ProbeEligible = new(ordinary), new(probes)
	}
	return out
}
