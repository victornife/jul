// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/diagnose"
	"jul/internal/middleware"
	"jul/internal/server"
	"jul/internal/versionid"
	"jul/internal/waf"
)

const (
	maxDiagnosisWAFOverrides = 64
	// An exact scan reads each slot's timestamp, truncation flags and event ID;
	// only matching live events are copied out of the ring.
	diagnosisWAFSlotBytes = 128
	// A comparison uses bounded route coordinates (including up to eight
	// 128-byte names) and a compiled digest, not the full policy object.
	diagnosisWAFOverrideBytes = 2 << 10
)

func normalizeWAFDiagnosisScope(sc adminapi.DiagnosisScope) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Host != "" || sc.Path != "" || sc.Scheme != "" || sc.Listen != "" ||
		sc.Pool != "" || sc.PoolScheme != "" || sc.IntendedTarget != "" {
		return sc, "waf diagnosis does not take route or pool selectors"
	}
	n := 0
	if sc.EventID != "" {
		n++
		if suffix, ok := strings.CutPrefix(sc.EventID, "wev_"); !ok || !isWAFHexID(suffix) {
			return sc, "event_id must have the Jul WAF event ID format"
		}
	}
	if sc.RequestID != "" {
		n++
		if !middleware.ValidRequestID(sc.RequestID) {
			return sc, "request_id is not a valid request ID hint"
		}
	}
	if sc.TraceID != "" {
		n++
		if !isWAFHexID(sc.TraceID) {
			return sc, "trace_id must be a 32-character lowercase hexadecimal hint"
		}
	}
	if n != 1 {
		return sc, "waf diagnosis requires exactly one of event_id, request_id or trace_id"
	}
	return sc, ""
}

func isWAFHexID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func (s *Server) readWAFDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	if !s.deps.WAFCompiled {
		d.Code, d.Summary = adminapi.DiagnosisWAFUnavailable, "This build does not include WAF inspection."
		return d
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Find the Jul-issued event ID in X-Jul-WAF-Event, when present, or in the authorized WAF events view. Diagnose using that event ID.",
		Jul:     []adminapi.DiagnosisNativeCheck{{CLI: "jul waf events", API: "GET /api/v1/waf/events", Permission: "observability:read", Purpose: "Inspect retained transaction outcomes."}},
		Docs:    "docs/waf.md",
	}
	if s.deps.WAFInvestigation == nil {
		d.Code, d.Summary = adminapi.DiagnosisWAFDisabled, "The WAF investigation reader is not available."
		return d
	}
	if d.Scope.EventID == "" {
		d.Code, d.Summary = adminapi.DiagnosisWAFUnboundHint, "A client request or trace ID is only a lookup hint and cannot bind a WAF event."
		return d
	}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	snap := s.deps.WAFInvestigation(waf.InvestigationFilter{
		EventID: d.Scope.EventID, Limit: 2, ScanLimit: waf.MaxInvestigationEvents,
	})
	d.Provenance.EvidenceReads = 1
	d.Provenance.RecordsRead = snap.Scanned
	if snap.ScanTruncated || snap.Scanned < len(snap.Events) || snap.Scanned > waf.MaxInvestigationEvents ||
		snap.MaxEventBytes > waf.MaxEventBytes || len(snap.Events) > 2 {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The WAF event search did not complete within its budget."
		return d
	}
	d.Provenance.BytesRead = snap.Scanned*diagnosisWAFSlotBytes + len(snap.Events)*waf.MaxEventBytes
	if !snap.Enabled {
		d.Code, d.Summary = adminapi.DiagnosisWAFDisabled, "WAF investigation event collection is disabled."
		return d
	}
	readPolicy := func() *WAFEffectivePolicy {
		if s.deps.WAFDiagnosisPolicy == nil || ctx.Err() != nil || !authorized() {
			return nil
		}
		d.Provenance.EvidenceReads++
		policy := s.deps.WAFDiagnosisPolicy()
		if policy == nil || policy.Generation != d.Target.Generation {
			return nil
		}
		return policy
	}
	if len(snap.Events) == 0 {
		if policy := readPolicy(); policy != nil && policy.Global == nil && policy.OverrideRoutes == 0 {
			d.Code, d.Summary = adminapi.DiagnosisWAFDisabled, "No WAF policy is enabled in the serving generation."
			return d
		}
		d.Code, d.Summary = adminapi.DiagnosisWAFNoEvent, "No retained event matches this ID. This does not establish what WAF did."
		return d
	}
	if len(snap.Events) != 1 || snap.Events[0].EventID != d.Scope.EventID {
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The evidence does not identify exactly one WAF event with the supplied ID."
		return d
	}
	ev := snap.Events[0]
	raw, err := json.Marshal(ev)
	if err != nil || len(raw) > waf.MaxEventBytes || ev.EventTruncated || ev.MatchesTruncated {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The retained event is incomplete within the evidence budget."
		return d
	}
	if ev.Generation == 0 || ev.Time.IsZero() || ev.Time.After(time.Now()) {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The event has no verifiable serving provenance."
		return d
	}
	if _, ok := versionid.Parse(ev.PolicyDigest); !ok {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The event has no verifiable compiled policy identity."
		return d
	}

	historical := ev.Generation != d.Target.Generation || ev.Time.Before(live.ActivatedAt)
	if !historical {
		policy := readPolicy()
		if policy == nil {
			d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "No compiled policy publication can verify this event."
			return d
		}
		if ev.Route.Scope == "override" {
			n := len(policy.Overrides)
			if ev.Route.RouteID != "" {
				n = 1
			}
			if ev.Route.IdentityTruncated || len(ev.Route.ServerNames) > 8 || n > maxDiagnosisWAFOverrides ||
				n > diagnose.MaxRecords-d.Provenance.RecordsRead ||
				n*diagnosisWAFOverrideBytes > diagnose.MaxBytes-d.Provenance.BytesRead {
				d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The compiled override policy view exceeds its binding budget."
				return d
			}
			d.Provenance.RecordsRead += n
			d.Provenance.BytesRead += n * diagnosisWAFOverrideBytes
		}
		digest, bound := diagnosisWAFPolicyDigest(policy, ev)
		if !bound {
			d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The compiled policy could not be bound to the retained event."
			return d
		}
		historical = digest != ev.PolicyDigest
	}
	projection := projectWAFDiagnosisEvent(ev, historical)
	if projection == nil {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The evidence does not contain a recognized WAF transaction outcome."
		return d
	}
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
		Type: "observed", Source: "waf.investigation", Generation: ev.Generation, Time: ev.Time.UTC().Format(time.RFC3339Nano), WAF: projection,
	})
	if historical {
		d.Code, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "stale"
		d.Summary = "This historical event belongs to a superseded generation or policy. It does not describe the current policy."
		return d
	}
	d.Code, d.Conclusion, d.Freshness.State = adminapi.DiagnosisWAFEventObserved, adminapi.ConclusionObserved, "current"
	d.Summary = "The exact WAF event records " + strings.ReplaceAll(projection.Outcome, "_", " ") + "."
	return d
}

func diagnosisWAFPolicyDigest(policy *WAFEffectivePolicy, ev waf.TransactionEvent) (string, bool) {
	switch ev.Route.Scope {
	case "global":
		if policy.Global != nil {
			return policy.Global.PolicyDigest, true
		}
	case "override":
		names := canonicalPostureNames(ev.Route.ServerNames)
		matches := func(ov *WAFRouteOverride) bool {
			return ov != nil && ov.Listen == ev.Route.Listen && ov.MatchType == ev.Route.MatchType &&
				ov.Path == ev.Route.PathPattern && ov.MatchOrdinal == ev.Route.MatchOrdinal &&
				ov.RouteID == ev.Route.RouteID && len(ov.ServerNames) == len(ev.Route.ServerNames) &&
				diagnosisWAFNamesMatch(ov.ServerNames, names)
		}
		var found *WAFRouteOverride
		if ev.Route.RouteID != "" {
			if ov := policy.overrideIDs[ev.Route.RouteID]; matches(ov) {
				found = ov
			}
		} else {
			for i := range policy.Overrides {
				ov := &policy.Overrides[i]
				if !matches(ov) {
					continue
				}
				if found != nil {
					return "", false
				}
				found = ov
			}
		}
		if found != nil {
			if !found.Enabled || found.Policy == nil {
				return "", true
			}
			return found.Policy.PolicyDigest, true
		}
	}
	return "", false
}

func diagnosisWAFNamesMatch(candidate, names []string) bool {
	for _, name := range candidate {
		if len(name) > 128 {
			return false
		}
	}
	return slicesEqualStrings(canonicalPostureNames(candidate), names)
}

func projectWAFDiagnosisEvent(ev waf.TransactionEvent, historical bool) *adminapi.DiagnosisWAFEvent {
	switch ev.Outcome {
	case waf.OutcomeMatchedObserved, waf.OutcomeInterruptedRequest, waf.OutcomeInterruptedResponse,
		waf.OutcomeRejectedBodyLimit, waf.OutcomeInspectionRefused, waf.OutcomeInspectionError:
	default:
		return nil
	}
	if ev.Mode != "block" && ev.Mode != "detect" {
		return nil
	}
	p := &adminapi.DiagnosisWAFEvent{
		EventID: ev.EventID, Outcome: ev.Outcome, Mode: ev.Mode, PolicyDigest: ev.PolicyDigest,
		Enforcement: ev.Enforcement, Decision: ev.Decision, RuleBinding: ev.RuleBinding,
		WouldInterrupt: ev.WouldInterrupt, OriginReached: ev.OriginReached, OriginStatus: ev.OriginStatus,
		ClientStatus: ev.ClientStatus, PartialResponse: ev.PartialResponseDelivered, Historical: historical,
		Phases: []string{},
	}
	if !ev.Route.IdentityTruncated && ev.Route.RouteID != "" {
		p.RouteID, p.Listen = ev.Route.RouteID, ev.Route.Listen
	}
	if _, ok := versionid.Parse(ev.ExternalDigest); ok {
		p.ExternalDigest = ev.ExternalDigest
	}
	switch ev.Outcome {
	case waf.OutcomeMatchedObserved, waf.OutcomeInterruptedRequest, waf.OutcomeInterruptedResponse:
		if !historical && !ev.Route.IdentityTruncated {
			switch ev.Route.Scope {
			case "global":
				p.EvaluationScope = "global"
			case "override":
				if ev.Route.RouteID != "global" {
					p.EvaluationScope = ev.Route.RouteID
				}
			}
		}
	}
	for _, phase := range ev.PhasesEvaluated {
		switch phase {
		case "request_headers", "request_body", "response_headers", "response_body", "logging":
			p.Phases = append(p.Phases, phase)
		}
	}
	return p
}
