// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"time"

	"jul/internal/adminapi"
	"jul/internal/auth"
	"jul/internal/server"
)

func normalizeAuthDiagnosisScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" || sc.Listen != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.Pool != "" || sc.PoolScheme != "" ||
		sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "auth diagnosis accepts only route_id and an optional target"
	}
	if !validTriageRouteID(sc.RouteID) {
		return sc, "auth diagnosis requires a safe stable route_id of at most 64 bytes"
	}
	return sc, ""
}

func (s *Server) readAuthDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The reference does not identify an available serving route."
	if live.ActivationID == 0 || ctx.Err() != nil || !authorized() {
		return d
	}
	si, li, ok := proposalRouteIndex(live.EffectiveConfig, d.Scope.RouteID)
	if !ok {
		return d
	}
	srv := &live.EffectiveConfig.Servers[si]
	loc := &srv.Locations[li]
	if _, bound := live.Listeners[srv.Listen]; !bound || loc.Withdrawn {
		return d
	}
	d.Limitations = []string{
		"Counts include only requests that reached a route auth check, not preflight, mTLS, or other decisions made before auth. They do not attribute an individual exchange.",
		"Checks run in order. A denial can leave a later check unobserved. A JWKS refresh failure is separate from validation with a usable cached key.",
		"Dependency outcomes describe the terminal exchange or refresh, not other clients' traffic, discarded retry attempts, or an exact circuit state.",
	}
	d.NextCheck.Confirm = "Check the installed auth mode. For dependency errors, inspect the auth service or key source through its own tools. For a guarded denial, verify the current egress posture without replaying the request."
	d.NextCheck.Docs = "docs/auth.md#diagnose-route-authentication"
	d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{
		API: "GET /api/security", Permission: "status:read", Purpose: "Review current authentication and egress posture in Console Security.",
	})
	if loc.Auth == nil {
		d.Code, d.Summary = adminapi.DiagnosisAuthNotInstalled, "This route does not configure a supported route authentication check."
		d.Freshness.State = "current"
		return d
	}
	d.Summary = "The installed route authentication evidence is unavailable."
	if live.AuthEvidence == nil {
		return d
	}
	owner := live.AuthEvidence(d.Scope.RouteID)
	if owner.Decisions == nil || ctx.Err() != nil || !authorized() {
		return d
	}
	w := owner.Decisions.Read()
	d.Provenance.EvidenceReads++
	d.Freshness.ObservedAt = adminapi.Timestamp(w.End)
	out := &adminapi.DiagnosisAuth{
		Owner: "auth.route", ActivationID: live.ActivationID,
		WindowStart: adminapi.Timestamp(w.Start), WindowEnd: adminapi.Timestamp(w.End),
		RetentionSeconds: int(auth.DecisionRetention / time.Second),
		Checks:           make([]adminapi.DiagnosisAuthCheck, 0, len(w.Checks)),
	}
	if validTriageListener(srv.Listen) {
		out.Listener = srv.Listen
	}
	if loc.Auth.JWT != nil || loc.Auth.ForwardAuth != nil {
		out.EgressPolicy = "unavailable"
		if owner.EgressGeneration != 0 {
			out.EgressGeneration = owner.EgressGeneration
			out.EgressPolicy = "disabled"
			if owner.EgressEnforced {
				out.EgressPolicy = "enforced"
			}
		}
	}
	for _, check := range w.Checks {
		stage := adminapi.DiagnosisAuthCheck{Stage: check.Stage, State: "not_observed", Outcomes: []adminapi.DiagnosisAuthOutcome{}}
		for _, count := range check.Outcomes {
			// Only attribute egress to an installed, active auth guard.
			if count.Reason == "egress_policy_denied" && out.EgressPolicy != "enforced" {
				count.Reason = "dependency_failure_unattributed"
			}
			stage.Outcomes = append(stage.Outcomes, adminapi.DiagnosisAuthOutcome{Reason: count.Reason, Count: count.Count})
		}
		if len(stage.Outcomes) > 0 {
			stage.State = "observed"
			d.Provenance.RecordsRead += len(stage.Outcomes)
		}
		out.Checks = append(out.Checks, stage)
	}
	d.Auth, d.Conclusion, d.Freshness.State = out, adminapi.ConclusionObserved, "current"
	switch {
	case d.Provenance.RecordsRead != 0:
		out.State = "observed"
		d.Code, d.Summary = adminapi.DiagnosisAuthObserved, "Read recent decisions from the installed route authentication checks."
	case w.Expired:
		out.State = "expired"
		d.Code, d.Summary = adminapi.DiagnosisAuthExpired, "Earlier decisions expired. No auth checks were observed in the retained window."
	default:
		out.State = "quiet"
		d.Code, d.Summary = adminapi.DiagnosisAuthQuiet, "No auth checks were observed in this route's current window."
	}
	return d
}
