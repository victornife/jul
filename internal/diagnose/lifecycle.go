// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"jul/internal/adminapi"
	"jul/internal/middleware"
)

// LifecycleTail projects an already bound record. An absent attempt is not
// evidence of a non-dispatch, and an incomplete prefix identifies no responder.
func LifecycleTail(r Record) (adminapi.DiagnosisLifecycle, bool) {
	if len(r.Attempts) > middleware.MaxRecordedAttempts || selfContradiction(r) != "" || r.Status != 0 && (r.Status < 100 || r.Status > 599) {
		return adminapi.DiagnosisLifecycle{}, false
	}
	l := adminapi.DiagnosisLifecycle{
		RouteID: r.RouteID, LastStage: "request", Status: r.Status, TerminalState: "unknown",
		DispatchState: "not_observed", AttemptsTotal: r.AttemptsTotal, WAFState: "not_observed", CacheState: "not_observed",
	}
	if l.RouteID != "" {
		l.LastStage = "route"
	}
	if r.Status != 0 {
		l.TerminalState = "response_status_recorded"
	}
	switch {
	case r.UpstreamNotAttempted != "":
		l.DispatchState = "not_run"
	case r.AttemptsTruncated || redactedBackend(r):
		l.LastStage, l.DispatchState = "upstream", "partial"
		l.Attempts = r.Attempts
	case r.AttemptsTotal > 0:
		l.LastStage, l.DispatchState = "upstream", "observed"
		l.Attempts, l.Responder = r.Attempts, r.Responder
	}
	return l, true
}

// LifecycleCache joins decisions already selected by the native inspector for
// the cache host and rewritten path. A background decision never joins.
func LifecycleCache(d *adminapi.Diagnosis, in CacheInput, r Record) {
	l := d.Lifecycle
	if in.Overwritten {
		d.Limitations = append(d.Limitations, "The node-wide cache decision buffer overwrote recent entries; other decisions for this exchange may be missing.")
	}
	var candidates []CacheDecision
	for _, c := range in.Decisions {
		if c.Exchange != r.CacheExchange || c.Refresh {
			continue
		}
		if c.Generation != r.Generation || c.Listen != r.Listen || c.Method != r.Method ||
			c.ClientPath != r.ClientPath || c.HostUnlisted || middleware.CanonicalHTTPHost(c.RecordedHost) != r.Host ||
			c.Time.Before(r.Time) || c.RequestID != d.Scope.RequestID {
			l.CacheState = "conflicting"
			return
		}
		if cacheOutcomes[c.Reason] != cacheContext {
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		if in.Overwritten {
			l.CacheState = "partial"
		}
		return
	}
	if len(candidates) > MaxCacheDecisions {
		l.CacheState = "partial"
		return
	}
	freshHit, reused := false, false
	for _, c := range candidates {
		if cacheOutcomes[c.Reason] == cacheReused {
			if r.Responder != "" {
				l.CacheState = "conflicting"
				return
			}
			reused = true
		}
		if c.Reason == "fresh_hit" {
			if freshHit || l.AttemptsTotal != 0 || l.DispatchState != "not_observed" {
				l.CacheState = "conflicting"
				return
			}
			freshHit = true
		}
	}
	if freshHit {
		if len(candidates) != 1 {
			l.CacheState = "conflicting"
			return
		}
		l.DispatchState = "not_run"
	}
	l.CacheState = "observed"
	if reused && r.Plugin.Phase != "response" {
		l.LastStage = "cache"
	}
	// The inspector orders decisions newest first. That order does not prove
	// how those decisions interleaved with the attempt list.
	for i := len(candidates) - 1; i >= 0; i-- {
		c := candidates[i]
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "observed", Source: "cache.decisions", Fact: "decision", Time: adminapi.Timestamp(c.Time),
			Generation: r.Generation, Host: d.Scope.Host, Path: c.Path, RouteID: r.RouteID,
			Decision: &adminapi.DiagnosisCacheDecision{Reason: c.Reason, Stage: c.Stage, HasQuery: c.HasQuery, ForRequest: true},
		})
	}
}

// LifecycleFeatureDetails preserves the existing typed interpretation of the
// route-bound plugin and protocol evidence without redoing the tail lookup.
func LifecycleFeatureDetails(d *adminapi.Diagnosis, in Input, r Record) {
	sel := in.Simulation.Selected
	if sel == nil || sel.RouteID == "" || sel.RouteID != r.RouteID {
		return
	}
	if in.GRPCEnabled {
		grpc := adminapi.Diagnosis{}
		grpcFinding(&grpc, in, sel, &r)
		if len(grpc.Evidence) != 0 {
			l := d.Lifecycle
			switch r.GRPC.Outcome {
			case "mapping_rejected", "no_eligible_backend":
				if l.AttemptsTotal != 0 || r.Responder != "" {
					d.Limitations = append(d.Limitations, "The gRPC non-dispatch outcome conflicts with the recorded upstream evidence.")
					break
				}
				l.LastStage, l.DispatchState = "grpc", "not_run"
				d.Evidence = append(d.Evidence, grpc.Evidence...)
			case "application_status", "transport_failure":
				if l.DispatchState == "not_run" {
					d.Limitations = append(d.Limitations, "The recorded gRPC outcome conflicts with upstream non-dispatch evidence.")
					break
				}
				l.LastStage = "grpc"
				if l.DispatchState == "not_observed" {
					l.DispatchState = "observed"
				}
				d.Evidence = append(d.Evidence, grpc.Evidence...)
			default:
				d.Evidence = append(d.Evidence, grpc.Evidence...)
			}
		}
	}
	if p := r.Plugin; p.Outcome != "" {
		l := d.Lifecycle
		if p.Phase == "response" || l.LastStage == "route" || l.LastStage == "request" {
			l.LastStage = "wasm"
		}
		d.Evidence = append(d.Evidence, pluginEvidence(in.Scope.RequestID, r))
	}
}

func pluginEvidence(id string, r Record) adminapi.DiagnosisEvidence {
	p := r.Plugin
	return adminapi.DiagnosisEvidence{
		Type: "observed", Source: "access_log.tail", Fact: "plugin_outcome",
		RequestID: id, RouteID: r.RouteID, Generation: r.Generation, Time: adminapi.Timestamp(r.Time),
		Plugin: &adminapi.DiagnosisPluginOutcome{
			Plugin: p.Plugin, Digest: p.Digest, ABI: p.ABI, Phase: p.Phase, Outcome: p.Outcome,
		},
	}
}
