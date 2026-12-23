// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
)

const maxTriageRanking = 5

func validDiagnosisPool(s string) bool {
	return s != "" && s != "." && s != ".." && len(s) <= 128 &&
		strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == "" && !redact.Global().Overlaps(s)
}

func validTriageRouteID(s string) bool {
	return s != "" && len(s) <= 64 && s[0] != '_' && s[0] != '-' &&
		strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-_") == "" && !redact.Global().Overlaps(s)
}

func validTriageListener(s string) bool {
	_, port, err := net.SplitHostPort(s)
	return err == nil && port != "" && len(s) <= 261 && !strings.ContainsAny(s, "/?#@\x00 \t\r\n") && !redact.Global().Overlaps(s)
}

func normalizeTriageScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "triage accepts only a route_id, pool, listen or node scope, a window and an optional target"
	}
	selectors := 0
	if sc.RouteID != "" {
		if !validTriageRouteID(sc.RouteID) {
			return sc, "route_id must be a safe stable route ID of at most 64 bytes"
		}
		selectors++
	}
	if sc.Listen != "" {
		if !validTriageListener(sc.Listen) {
			return sc, "listen must be a safe listener address of at most 261 bytes"
		}
		selectors++
	}
	if sc.Pool != "" {
		if !validDiagnosisPool(sc.Pool) {
			return sc, "pool must be a safe upstream name of at most 128 bytes"
		}
		if sc.PoolScheme == "" {
			sc.PoolScheme = "http"
		}
		selectors++
	}
	if selectors > 1 || sc.Pool == "" && sc.PoolScheme != "" {
		return sc, "choose at most one of route_id, pool or listen; pool_scheme requires pool"
	}
	if sc.PoolScheme != "" && sc.PoolScheme != "http" && sc.PoolScheme != "https" {
		return sc, "pool_scheme must be http or https"
	}
	if sc.WindowSec == 0 {
		sc.WindowSec = 10
	}
	if sc.WindowSec < int(observability.TriageSampleInterval/time.Second) ||
		sc.WindowSec > int(observability.TriageMaxWindow/time.Second) ||
		sc.WindowSec%int(observability.TriageSampleInterval/time.Second) != 0 {
		return sc, "window_seconds must be 5 to 60 in steps of five seconds"
	}
	return sc, ""
}

func (s *Server) readTriage(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool, readTraffic bool) (result adminapi.Diagnosis) {
	scope, pool, ok := resolveTriageScope(live, d.Scope)
	if !ok {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The selector does not identify a unique serving route, named pool or bound listener."
		return d
	}
	triage := &adminapi.DiagnosisTriage{Owner: "observability.http", ActivationID: live.ActivationID, State: "unavailable"}
	setTriageScope(triage, scope)
	d.Triage = triage
	d.Limitations = []string{
		"Sampled counts describe completed HTTP exchanges at Jul's metrics boundary, not individual requests, active probes or pre-HTTP traffic.",
		"Only owner-classified outcomes identify a failure stage; an HTTP status alone does not.",
	}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	if pool.Name != "" && s.deps.PoolHealth != nil {
		health, found, current := s.deps.PoolHealth(live.Generation, pool, maxDiagnosisPoolMembers)
		d.Provenance.EvidenceReads++
		if health.Superseded || current != nil && !current() {
			d.Triage = nil
			d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The pool membership changed during the read.", "stale"
			return d
		}
		if found && current != nil {
			triage.Pool = projectTriagePool(pool, health)
			d.Provenance.RecordsRead += len(health.Members)
			defer func() {
				if !current() {
					result.Triage = nil
					result.Code, result.Summary = adminapi.DiagnosisStaleGeneration, "The pool membership changed during the read."
					result.Conclusion, result.Freshness.State = adminapi.ConclusionUnknown, "stale"
					result.NextCheck = adminapi.DiagnosisNextCheck{Confirm: "Verify the serving target and diagnose again."}
				}
			}()
		}
	}
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The completed HTTP exchange telemetry is not available."
	switch {
	case !readTraffic:
		triage.State = "denied"
		d.Code, d.Summary = adminapi.DiagnosisPermissionDenied, "Sampled traffic evidence requires observability:read. Any shown pool gauges are current state only."
		if scope.Kind == "route" {
			scope, triage.Fallback = fallbackTriageScope(scope, pool), "route_telemetry_denied"
			setTriageScope(triage, scope)
		}
		d.NextCheck = triageNextCheck(triage, "")
		return d
	case s.deps.HTTPTriage == nil || ctx.Err() != nil || !authorized():
		if scope.Kind == "route" {
			setTriageScope(triage, fallbackTriageScope(scope, pool))
			triage.Fallback = "route_series_unavailable"
		}
		d.NextCheck = triageNextCheck(triage, "")
		return d
	}
	window := s.deps.HTTPTriage(live.Generation, time.Duration(d.Scope.WindowSec)*time.Second)
	d.Provenance.EvidenceReads++
	d.Provenance.RecordsRead += len(window.Rows)
	triage.State = window.State
	if window.State == "superseded" {
		d.Triage = nil
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The counter inventory no longer belongs to the serving target.", "stale"
		return d
	}
	if scope.Kind == "route" {
		switch {
		case window.State == "unavailable":
			scope, triage.Fallback = fallbackTriageScope(scope, pool), "route_series_unavailable"
		case !window.RouteLabels:
			scope, triage.Fallback = fallbackTriageScope(scope, pool), "route_labels_disabled"
		}
	}
	if window.State == "sampled" && window.Start.Before(live.ActivatedAt) {
		window.State, triage.State = "insufficient_samples", "insufficient_samples"
	}
	if window.State != "sampled" {
		setTriageScope(triage, scope)
		d.Summary = "No compatible recent sample window is available. This does not mean there was no traffic."
		d.NextCheck = triageNextCheck(triage, "")
		return d
	}
	index := triageRowIndex(window.Rows, scope)
	if index < 0 && scope.Kind == "route" {
		scope, triage.Fallback = fallbackTriageScope(scope, pool), "route_series_unavailable"
		index = triageRowIndex(window.Rows, scope)
	}
	if index < 0 && scope.Kind == "pool" {
		if scope.Listener != "" {
			scope = observability.HTTPTriageScope{Kind: "listener", Name: scope.Listener}
		} else {
			scope = observability.HTTPTriageScope{Kind: "node"}
		}
		triage.Fallback = "pool_series_unavailable"
		index = triageRowIndex(window.Rows, scope)
	}
	setTriageScope(triage, scope)
	if index < 0 {
		triage.State = "scope_unavailable"
		d.Summary = "The bounded counter inventory has no series for the selected scope."
		d.NextCheck = triageNextCheck(triage, "")
		return d
	}
	w := &adminapi.DiagnosisTriageWindow{
		Start: adminapi.Timestamp(window.Start), End: adminapi.Timestamp(window.End),
		Impact: projectTriageImpact(window.Rows[index].Counts),
	}
	triage.Window = w
	if scope.Kind == "node" || scope.Kind == "listener" {
		rankTriage(window, scope, w)
	}
	d.Code, d.Conclusion = adminapi.DiagnosisTriageObserved, adminapi.ConclusionObserved
	d.Freshness.State, d.Freshness.ObservedAt = "sampled", w.End
	switch {
	case w.Impact.Requests == 0:
		triage.State = "no_traffic"
		d.Summary = "No completed exchanges were counted in the sampled population."
	case w.Impact.Affected == 0:
		d.Summary = "Completed exchanges were observed without an HTTP 5xx or classified refusal in this window."
	default:
		d.Summary = fmt.Sprintf("%d of %d completed exchanges returned an HTTP 5xx or had an owner-classified failure.", w.Impact.Affected, w.Impact.Requests)
	}
	d.NextCheck = triageNextCheck(triage, w.Impact.LastClassifiedFailure)
	return d
}

func resolveTriageScope(live server.LiveSnapshot, sc adminapi.DiagnosisScope) (observability.HTTPTriageScope, upstream.PoolSnapshotKey, bool) {
	var pool upstream.PoolSnapshotKey
	var scope observability.HTTPTriageScope
	cfg := live.EffectiveConfig
	switch {
	case sc.RouteID != "":
		i, j, ok := proposalRouteIndex(cfg, sc.RouteID)
		if !ok {
			return scope, pool, false
		}
		srv := cfg.Servers[i]
		if _, bound := live.Listeners[srv.Listen]; !bound || !validTriageListener(srv.Listen) {
			return scope, pool, false
		}
		pool = triageRoutePool(cfg, srv.Locations[j])
		scope = observability.HTTPTriageScope{Kind: "route", Name: sc.RouteID, Listener: srv.Listen}
	case sc.Pool != "":
		if _, ok := uniqueUpstreamIndex(cfg, sc.Pool); !ok {
			return scope, pool, false
		}
		pool = upstream.PoolSnapshotKey{Name: sc.Pool, Scheme: sc.PoolScheme}
		scope = observability.HTTPTriageScope{Kind: "pool", Name: sc.Pool, Scheme: sc.PoolScheme}
	case sc.Listen != "":
		if _, bound := live.Listeners[sc.Listen]; !bound {
			return scope, pool, false
		}
		scope = observability.HTTPTriageScope{Kind: "listener", Name: sc.Listen}
	default:
		scope.Kind = "node"
	}
	return scope, pool, true
}

func triageRoutePool(cfg *config.Config, loc config.LocationConfig) upstream.PoolSnapshotKey {
	u, err := url.Parse(loc.ProxyPass)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || !validDiagnosisPool(u.Host) {
		return upstream.PoolSnapshotKey{}
	}
	if _, ok := uniqueUpstreamIndex(cfg, u.Host); !ok {
		return upstream.PoolSnapshotKey{}
	}
	return upstream.PoolSnapshotKey{Name: u.Host, Scheme: u.Scheme}
}

func fallbackTriageScope(scope observability.HTTPTriageScope, pool upstream.PoolSnapshotKey) observability.HTTPTriageScope {
	if pool.Name != "" {
		return observability.HTTPTriageScope{Kind: "pool", Name: pool.Name, Scheme: pool.Scheme, Listener: scope.Listener}
	}
	return observability.HTTPTriageScope{Kind: "listener", Name: scope.Listener}
}

func triageRowIndex(rows []observability.HTTPTriageRow, scope observability.HTTPTriageScope) int {
	if scope.Kind == "pool" {
		scope.Listener = ""
	}
	return slices.IndexFunc(rows, func(row observability.HTTPTriageRow) bool { return row.Scope == scope })
}

func projectTriageScope(scope observability.HTTPTriageScope) adminapi.DiagnosisTriageScope {
	if scope.Kind == "pool" {
		scope.Listener = ""
	}
	return adminapi.DiagnosisTriageScope{Kind: scope.Kind, Name: scope.Name, Scheme: scope.Scheme, Listener: scope.Listener}
}

func setTriageScope(d *adminapi.DiagnosisTriage, scope observability.HTTPTriageScope) {
	d.Scope = projectTriageScope(scope)
	d.Population = "completed_http_exchanges"
	if scope.Kind == "pool" {
		d.Population = "completed_http_exchanges_entering_named_proxy_pool"
	}
}

func triageFailureClass(outcome middleware.HTTPOutcome) string {
	switch outcome {
	case middleware.HTTPAdmissionRefused:
		return "pre_dispatch_admission_refused"
	case middleware.HTTPPoolAdmissionRefused:
		return "pool_admission_refused"
	case middleware.HTTPNoEligibleBackend:
		return "no_eligible_backend"
	case middleware.HTTPUpstreamConnectionFailed:
		return "upstream_connection_failed"
	case middleware.HTTPUpstreamTimeout:
		return "upstream_timeout"
	case middleware.HTTPRelayedBackend5xx:
		return "relayed_backend_5xx"
	default:
		return ""
	}
}

func projectTriageImpact(c observability.HTTPTriageCounts) adminapi.DiagnosisTriageImpact {
	out := adminapi.DiagnosisTriageImpact{Requests: c.Requests, HTTP5xx: c.Errors, Affected: c.Affected,
		Failures: []adminapi.DiagnosisTriageFailure{}, LastFailureAt: adminapi.Timestamp(c.LastFailureAt), LastClassifiedFailure: triageFailureClass(c.LastFailure)}
	for i, count := range c.Outcomes {
		if class := triageFailureClass(middleware.HTTPOutcome(i)); count != 0 && class != "" {
			out.Failures = append(out.Failures, adminapi.DiagnosisTriageFailure{Class: class, Requests: count})
		}
	}
	return out
}

func projectTriagePool(key upstream.PoolSnapshotKey, health upstream.PoolHealth) *adminapi.DiagnosisTriagePool {
	out := &adminapi.DiagnosisTriagePool{
		Name: key.Name, Scheme: key.Scheme, Owner: "upstream.pool", CapturedAt: adminapi.Timestamp(time.Now()),
		State: "current", Members: health.Total, Active: health.ActiveRequests, Pending: health.PendingRequests,
		MaxActive: health.MaxActiveRequests, MaxPending: health.MaxPendingRequests,
	}
	if health.Total != len(health.Members) || len(health.Members) > maxDiagnosisPoolMembers {
		out.State = "membership_incomplete"
		return out
	}
	eligible := 0
	for _, member := range health.Members {
		if member.Eligible {
			eligible++
		}
	}
	out.Eligible = &eligible
	return out
}

func rankTriage(window observability.HTTPTriageWindow, scope observability.HTTPTriageScope, out *adminapi.DiagnosisTriageWindow) {
	var rows []observability.HTTPTriageRow
	incomplete := window.InventoryCap
	kind := "route"
	if !window.RouteLabels && scope.Kind == "node" {
		kind = "pool"
	}
	for _, row := range window.Rows {
		key := row.Scope
		inScope := scope.Kind == "node" || key.Listener == scope.Name
		switch {
		case key.Kind == "bucket" && inScope && (scope.Kind != "node" || key.Listener == ""):
			out.Buckets = append(out.Buckets, adminapi.DiagnosisTriageRank{Scope: projectTriageScope(key), Impact: projectTriageImpact(row.Counts)})
		case key.Kind == kind && (window.RouteLabels || kind == "pool") && inScope && row.Counts.Affected > 0:
			if (kind == "pool" && validDiagnosisPool(key.Name)) ||
				(kind == "route" && validTriageRouteID(key.Name) && validTriageListener(key.Listener)) {
				rows = append(rows, row)
			} else {
				incomplete = true
			}
		}
	}
	slices.SortFunc(rows, func(a, b observability.HTTPTriageRow) int {
		return cmp.Or(cmp.Compare(b.Counts.Affected, a.Counts.Affected), cmp.Compare(a.Scope.Name, b.Scope.Name), cmp.Compare(a.Scope.Scheme, b.Scope.Scheme))
	})
	for _, row := range rows[:min(len(rows), maxTriageRanking)] {
		out.Ranked = append(out.Ranked, adminapi.DiagnosisTriageRank{Scope: projectTriageScope(row.Scope), Impact: projectTriageImpact(row.Counts)})
	}
	switch {
	case incomplete || len(rows) > maxTriageRanking:
		out.RankingState = "partial"
	case !window.RouteLabels && scope.Kind == "listener":
		out.RankingState = "route_labels_disabled"
	default:
		out.RankingState = "top_" + kind + "s"
	}
}

func triageNextCheck(d *adminapi.DiagnosisTriage, failure string) adminapi.DiagnosisNextCheck {
	check := adminapi.DiagnosisNextCheck{
		Confirm: "Read a fresh sampled window for the same scope after the next sampling interval.",
		Jul:     []adminapi.DiagnosisNativeCheck{{API: "POST /api/v1/diagnose", Permission: "status:read + observability:read", Purpose: "Refresh read-only triage for the same scope."}},
		Docs:    "docs/ask-jul.md",
	}
	switch failure {
	case "pre_dispatch_admission_refused":
		check.Confirm = "Check the early admission policy's active slots and attempt budgets; these are separate from upstream pool admission."
		check.Jul = []adminapi.DiagnosisNativeCheck{{API: "GET /api/stats", Permission: "status:read", Purpose: "Inspect current admission policy pressure separately from the sampled refusals."}}
	case "pool_admission_refused":
		check.Confirm = "Compare current active and pending slot pressure with the configured admission limits."
		check.Jul = []adminapi.DiagnosisNativeCheck{{API: "GET /api/stats", Permission: "status:read", Purpose: "Inspect current admission pressure separately from the sampled refusals."}}
	case "upstream_connection_failed":
		check.Confirm = "Compare current pool eligibility with the backend's reachability and connection policy."
	case "upstream_timeout":
		check.Confirm = "Compare configured upstream timeouts with backend response latency."
	case "relayed_backend_5xx":
		check.Confirm = "Check the backend application's health; the sampled HTTP 5xx was relayed, not generated by Jul."
	case "no_eligible_backend":
		check.Confirm = "Check current eligibility, active probes and circuit state; this does not reconstruct past pool membership."
	}
	if d.State == "denied" {
		check.Confirm = "Ask for observability:read to inspect sampled traffic, or use the existing status-only upstream view."
		check.Jul = nil
	}
	if d.Pool != nil {
		check.Jul = append(check.Jul, adminapi.DiagnosisNativeCheck{API: "GET /api/v1/upstreams/" + url.PathEscape(d.Pool.Name), Permission: "status:read", Purpose: "Inspect the named pool's current members and resilience limits."})
	}
	return check
}
