// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/diagnose"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/waf"
)

// Lifecycle may also scan the WAF and cache rings in addition to the access
// tail. Each keeps its native cap and the combined read keeps the byte budget.
const maxLifecycleRecords = diagnose.MaxRecords * 2

func (s *Server) readLifecycleDiagnosis(ctx context.Context, req *http.Request, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code = adminapi.DiagnosisObservationUnavailable
	d.Summary = "No retained exchange establishes the lifecycle in the supplied request scope."
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Investigate the affected route, pool or listener without a request ID using triage.",
		Jul: []adminapi.DiagnosisNativeCheck{{
			CLI: "jul diagnose --question triage --listen LISTEN --json",
			API: "POST /api/v1/diagnose", Permission: "observability:read", Purpose: "Read bounded observations for a current serving scope.",
		}},
	}
	if live.EffectiveConfig == nil || !live.EffectiveConfig.Observability.AccessLog.IsEnabled() || s.deps.RecentLogs == nil {
		d.Summary = "The completed-request access-log tail is disabled or unavailable."
		return d
	}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	obs := s.observeTail(ctx, diagnose.ObservationRead, d.Scope.RequestID)
	d.Provenance.EvidenceReads, d.Provenance.RecordsRead, d.Provenance.BytesRead = 1, obs.Records, obs.Bytes
	switch {
	case obs.State == diagnose.ObservationLimit:
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The exchange lookup exceeded its evidence budget."
		return d
	case obs.State != diagnose.ObservationRead:
		d.Summary = "The completed-request access-log tail could not be read."
		return d
	case len(obs.Matches) > 1:
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "Multiple retained exchanges carry the request ID."
		return d
	case len(obs.Matches) == 0:
		if obs.Full {
			d.Limitations = append(d.Limitations, "The tail is full; a completed exchange may have been evicted.")
		}
		return d
	}
	r := obs.Matches[0]
	if r.Generation == 0 || r.Time.IsZero() || r.Time.After(time.Now()) {
		d.Summary = "The retained exchange has no verifiable serving identity."
		return d
	}
	if r.Generation != d.Target.Generation || r.Time.Before(live.ActivatedAt) {
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The exchange belongs to a superseded serving target.", "stale"
		return d
	}
	sim, _ := s.simulateServing(live, d.Scope)
	key := diagnosisExchangeKey(d.Scope, sim)
	sentPath := r.Path
	if r.ClientPath != "" {
		sentPath = r.ClientPath
	}
	if key.Inexact != "" || r.Listen == "" || d.Scope.Listen != "" && d.Scope.Listen != r.Listen ||
		r.Method != key.Method || !strings.EqualFold(r.Host, key.Host) || sentPath != key.Path || r.TLS != (d.Scope.Scheme == "https") {
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The retained exchange cannot be identified in the supplied request scope."
		return d
	}

	projection, ok := diagnose.LifecycleTail(r)
	if !ok {
		d.Code, d.Summary = adminapi.DiagnosisInconsistent, "The retained exchange contains conflicting attempt or response evidence."
		return d
	}
	d.Scope.Listen = r.Listen
	if projection.RouteID != "" {
		if si, _, bound := proposalRouteIndex(live.EffectiveConfig, r.RouteID); !bound || live.EffectiveConfig.Servers[si].Listen != r.Listen {
			d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The recorded route ID cannot be bound to one route on the listener."
			return d
		}
	}
	d.Lifecycle = &projection
	d.Code, d.Summary = adminapi.DiagnosisLifecycleObserved, "Read the lifecycle evidence retained for this completed exchange."
	d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
	d.Limitations = append(d.Limitations,
		"The recorded response status does not prove delivery. Absent stages were not observed unless a native owner records that they did not run.")
	d.NextCheck.Confirm = "Use the recorded stage or upstream attempt to select a feature-specific native check."
	diagnose.LifecycleFeatureDetails(&d, diagnose.Input{
		Scope: d.Scope, Simulation: sim, Target: d.Target, GRPCEnabled: s.buildCapabilities().GRPC,
	}, r)
	s.appendLifecycleWAF(ctx, live, &d, r, authorized)
	s.appendLifecycleCache(ctx, req, live, &d, sim, r, authorized)
	return d
}

func diagnosisExchangeKey(scope adminapi.DiagnosisScope, sim diagnose.Simulation) diagnose.Key {
	if !sim.ServesSentPath {
		scope.Path = router.CanonicalPath(scope.Path)
	}
	return diagnoseKey(scope)
}

func (s *Server) appendLifecycleCache(ctx context.Context, req *http.Request, live server.LiveSnapshot, d *adminapi.Diagnosis, sim diagnose.Simulation, r diagnose.Record, authorized func() bool) {
	if r.CacheExchange == 0 || r.RouteID == "" || sim.Selected == nil || sim.Selected.RouteID != r.RouteID ||
		sim.Selected.Listen != r.Listen || ctx.Err() != nil || !authorized() {
		return
	}
	access, detail := s.cacheDecisionAccess(req)
	if access != diagnose.CacheRead {
		d.Lifecycle.CacheState = "not_authorized"
		return
	}
	in, read := s.observeCache(ctx, live.EffectiveConfig, sim, d.Scope, access, detail)
	if !read {
		d.Lifecycle.CacheState = "unavailable"
		return
	}
	d.Provenance.EvidenceReads++
	for _, c := range in.Decisions {
		d.Provenance.RecordsRead++
		d.Provenance.BytesRead += 72 + len(c.Reason) + len(c.Stage) + len(c.NextStep) + len(c.RequestID) +
			len(c.Method) + len(c.Listen) + len(c.Path) + len(c.ClientPath) + len(c.RecordedHost) + len(c.RecordedPath)
	}
	if d.Provenance.RecordsRead > maxLifecycleRecords || d.Provenance.BytesRead > diagnose.MaxBytes {
		d.Lifecycle.CacheState = "partial"
		return
	}
	if ctx.Err() != nil || !authorized() {
		return
	}
	s.confirmCacheDecisions(req, s.requestAdminSnapshot(req), &in)
	if in.State != diagnose.CacheRead {
		d.Lifecycle.CacheState = "not_authorized"
		return
	}
	diagnose.LifecycleCache(d, in, r)
	if d.Lifecycle.CacheState == "observed" && s.verifyLiveCacheReview(req) {
		d.CacheTool = &adminapi.DiagnosisCacheToolContext{
			Host: d.Scope.Host, RouteID: r.RouteID, TagIngestionEnabled: len(live.EffectiveConfig.Cache.TagHeaders) != 0,
		}
	}
}

func (s *Server) appendLifecycleWAF(ctx context.Context, live server.LiveSnapshot, d *adminapi.Diagnosis, r diagnose.Record, authorized func() bool) {
	l := d.Lifecycle
	hexID, nativeID := strings.CutPrefix(r.WAFEventID, "wev_")
	switch {
	case !s.deps.WAFCompiled, s.deps.WAFInvestigation == nil:
		l.WAFState = "unavailable"
		return
	case !nativeID || !isWAFHexID(hexID), ctx.Err() != nil, !authorized():
		return
	}
	separate := adminapi.Diagnosis{
		Target: d.Target, Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionWAF, EventID: r.WAFEventID},
	}
	w := s.readWAFDiagnosis(ctx, live, separate, authorized)
	d.Provenance.EvidenceReads += w.Provenance.EvidenceReads
	d.Provenance.RecordsRead += w.Provenance.RecordsRead
	d.Provenance.BytesRead += w.Provenance.BytesRead
	if d.Provenance.RecordsRead > maxLifecycleRecords || d.Provenance.BytesRead > diagnose.MaxBytes ||
		w.Code == adminapi.DiagnosisLimitReached {
		l.WAFState = "partial"
		return
	}
	if w.Code != adminapi.DiagnosisWAFEventObserved || len(w.Evidence) != 1 || w.Evidence[0].WAF == nil {
		return
	}
	ev := w.Evidence[0]
	if ev.WAF.EvaluationScope != "" && ev.WAF.EvaluationScope != "global" && ev.WAF.EvaluationScope != r.RouteID ||
		ev.WAF.ClientStatus != 0 && r.Status != 0 && ev.WAF.ClientStatus != r.Status {
		l.WAFState = "conflicting"
		return
	}
	blocked := !ev.WAF.OriginReached && (ev.WAF.Outcome == waf.OutcomeInterruptedRequest || ev.WAF.Outcome == waf.OutcomeRejectedBodyLimit)
	if blocked && (r.AttemptsTotal != 0 || r.CacheExchange != 0 || len(d.Evidence) != 0) {
		l.WAFState = "conflicting"
		return
	}
	l.WAFState = "observed"
	if blocked {
		l.WAFState, l.LastStage, l.DispatchState = "blocked", "waf", "not_run"
	}
	d.Evidence = append(d.Evidence, ev)
}
