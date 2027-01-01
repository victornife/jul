// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/router"
	"jul/internal/upstream"
)

const (
	maxDiagnosisPoolMembers = 32
	diagnosisPoolBytes      = 32 << 10
)

func (s *Server) diagnoseUpstream(ctx context.Context, r *http.Request, scope adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.Diagnosis, int, error) {
	live := s.liveSnapshot()
	target := s.diagnosisTarget(live)
	d := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Conclusion: adminapi.ConclusionUnknown,
		Scope: scope, Target: target, Attribution: adminapi.AttributionUnknown,
		Simulation: adminapi.DiagnosisSimulation{Intent: "unknown"},
		Evidence:   []adminapi.DiagnosisEvidence{},
		Freshness:  adminapi.DiagnosisFreshness{State: "unknown", ObservedAt: adminapi.Timestamp(time.Now()), GenerationActivatedAt: adminapi.Timestamp(live.ActivatedAt)},
		Provenance: adminapi.DiagnosisProvenance{Producer: "jul", Build: s.deps.Version, Provider: "not_used"},
	}
	status := adminapi.DiagnosisNativeCheck{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Verify the serving target."}
	d.NextCheck = adminapi.DiagnosisNextCheck{Confirm: "Verify the serving target and diagnose again.", Jul: []adminapi.DiagnosisNativeCheck{status}}
	if diagnose.TargetMismatch(req.Target, target) {
		d.Code, d.Summary = adminapi.DiagnosisTargetMismatch, "The supplied target is not serving. No evidence was read."
		return d, 0, nil
	}
	auth := s.requestAdminSnapshot(r)
	if auth != s.currentAuth() || !callerHas(r, rbac.StatusRead) {
		d.Code, d.Summary = adminapi.DiagnosisPermissionDenied, "Authorization changed. Diagnose again."
		return d, 0, nil
	}
	if diagnose.TargetMismatch(req.SentUnder, target) {
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The supplied reference belongs to a superseded serving target.", "stale"
		return d, 0, nil
	}
	if target.Generation == 0 || target.BootID == "" || target.ServingVersion == "" || live.ActivatedAt.IsZero() {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The pool cannot be bound to a verifiable serving target."
		return d, 0, nil
	}
	principal := s.callerPrincipal(r)
	if _, busy := s.diagnoses.LoadOrStore(principal, struct{}{}); busy {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "Another diagnosis by this principal is in progress."
		return d, 0, nil
	}
	access := requestEvidenceAccess(r, scope.RequestID, live.EffectiveConfig, s.deps.LookupRecentRequest != nil)
	type result struct {
		read      bool
		health    upstream.PoolHealth
		found     bool
		current   func() bool
		in        diagnose.Input
		duplicate bool
	}
	ready := make(chan result, 1)
	go func() {
		var got result
		if access != diagnose.ObservationRead {
			got.in.Observation.State = access
		}
		if s.deps.PoolHealth != nil && ctx.Err() == nil && s.currentAuth() == auth {
			got.health, got.found, got.current = s.deps.PoolHealth(target.Generation,
				upstream.PoolSnapshotKey{Name: scope.Pool, Scheme: scope.PoolScheme}, maxDiagnosisPoolMembers)
			got.read = true
		}
		if access == diagnose.ObservationRead && got.found && !got.health.Dynamic && !got.health.Superseded &&
			got.health.Total <= maxDiagnosisPoolMembers && ctx.Err() == nil && s.currentAuth() == auth {
			in := &got.in
			in.Scope, in.ActivatedAt, in.Target = scope, live.ActivatedAt, target
			in.Simulation, in.HostListeners = s.simulateServing(live, scope)
			key := scope
			if !in.Simulation.ServesSentPath {
				key.Path = router.CanonicalPath(key.Path)
			}
			in.Key = diagnoseKey(key)
			if ctx.Err() == nil && s.currentAuth() == auth && got.current != nil && got.current() {
				in.Observation, got.duplicate = s.observeExactRetry(scope.RequestID)
			}
		}
		s.diagnoses.Delete(principal)
		ready <- got
	}()
	var got result
	select {
	case got = <-ready:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return adminapi.Diagnosis{}, 0, err
		}
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The duration budget ended before the pool read finished."
		return d, 0, nil
	}
	if s.currentAuth() != auth {
		d.Code, d.Summary = adminapi.DiagnosisPermissionDenied, "Authorization changed during the read. No evidence is disclosed."
		return d, 0, nil
	}
	if got.read {
		d.Provenance.EvidenceReads++
	}
	obs := got.in.Observation
	if obs.State == diagnose.ObservationRead || obs.State == diagnose.ObservationLimit {
		d.Provenance.EvidenceReads += 2
		d.Provenance.RecordsRead = obs.Records
		d.Provenance.BytesRead = obs.Bytes
	}
	if got.health.Superseded || s.diagnosisTarget(s.liveSnapshot()) != target || got.current != nil && !got.current() {
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The serving target or pool membership was superseded; a retired snapshot cannot establish current eligibility.", "stale"
		return d, d.Provenance.EvidenceReads, nil
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Compare live eligibility with configured membership and the probe settings for this pool.",
		Jul:     []adminapi.DiagnosisNativeCheck{{API: "GET /api/v1/upstreams/" + url.PathEscape(scope.Pool), Permission: "status:read", Purpose: "Inspect the named upstream pool."}},
		Docs:    "docs/health.md",
	}
	if !got.found || got.current == nil {
		d.Code, d.Summary = adminapi.DiagnosisUpstreamHealthUnknown, "No serving pool snapshot matches the name and scheme."
		return d, d.Provenance.EvidenceReads, nil
	}
	if got.health.Total < len(got.health.Members) || len(got.health.Members) > maxDiagnosisPoolMembers {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The pool producer did not return a bounded membership view."
		return d, d.Provenance.EvidenceReads, nil
	}
	const source = "upstream.pool"
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{Type: "observed", Source: source, Generation: target.Generation,
		PoolHealth: &adminapi.DiagnosisPoolHealth{
			Members: got.health.Total, Dynamic: got.health.Dynamic, ProbeIntervalMs: got.health.Interval.Milliseconds(),
			Fallback: DescribeUpstreamFallback(got.health.Fallback),
		}})
	if got.health.Fallback != nil {
		d.Limitations = append(d.Limitations, "Fallback evidence describes prospective dispatch; the health conclusion applies only to the named pool.")
		d.NextCheck.Docs = "docs/upstreams.md#dynamic-http-fallback"
	}
	now := time.Now()
	d.Freshness.ObservedAt = adminapi.Timestamp(now)
	var check *config.HealthCheckConfig
	if i, ok := uniqueUpstreamIndex(live.EffectiveConfig, scope.Pool); ok {
		check = live.EffectiveConfig.Upstreams[i].HealthCheck
	}
	eligible, incomplete, stale := false, false, false
	for _, member := range got.health.Members {
		label := upstream.AttemptLabel(member.Identity)
		if len(label) > 261 || redact.Global().Overlaps(label) {
			label = redact.Mask
		}
		ev := adminapi.DiagnosisEvidence{Type: "observed", Source: source, Generation: target.Generation,
			MemberHealth: &adminapi.DiagnosisMemberHealth{Backend: label, Active: member.Active, Circuit: string(member.Circuit), AtCapacity: member.AtCapacity, Maintenance: member.Maintenance, Backup: member.Backup, Eligible: member.Eligible}}
		if !member.ProbeAt.IsZero() {
			if member.ProbeAt.Before(live.ActivatedAt) || member.ProbeAt.After(now) || now.Sub(member.ProbeAt)-got.health.Interval > got.health.Interval {
				ev.MemberHealth.Active = "stale"
				stale = true
			}
			ev.Time = adminapi.Timestamp(member.ProbeAt)
			ev.MemberHealth.ProbePassed = &member.ProbePassed
			ev.MemberHealth.ProbeHTTPStatus = member.ProbeHTTPStatus
			if check != nil && ev.MemberHealth.Active != "stale" && ev.MemberHealth.Active != "pending" &&
				ev.MemberHealth.Active != "disabled" && member.MatchesHTTPProbe(*check) {
				ev.MemberHealth.ProbePolicyBound = true
				ev.MemberHealth.ProbeDirectPasses = member.ProbeDirectPasses
				ev.MemberHealth.ProbeDirectFailures = member.ProbeDirectFailures
				if !member.ProbeDirectPassSince.IsZero() {
					ev.MemberHealth.ProbeDirectPassSince = member.ProbeDirectPassSince.UTC().Format(time.RFC3339Nano)
				}
				if !member.ProbeDirectFailSince.IsZero() {
					ev.MemberHealth.ProbeDirectFailSince = member.ProbeDirectFailSince.UTC().Format(time.RFC3339Nano)
				}
			}
		}
		switch ev.MemberHealth.Active {
		case "disabled", "pending", "stale":
			incomplete = true
		}
		eligible = eligible || member.Eligible
		d.Evidence = append(d.Evidence, ev)
	}
	d.Provenance.RecordsRead += len(got.health.Members)
	raw, err := json.Marshal(d.Evidence)
	if err != nil || len(raw) > diagnosisPoolBytes {
		d.Evidence = d.Evidence[:0]
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The pool evidence exceeded the response budget."
		return d, d.Provenance.EvidenceReads, nil
	}
	d.Provenance.BytesRead += len(raw)
	switch {
	case access == diagnose.ObservationDenied:
		d.Code, d.Summary = adminapi.DiagnosisPermissionDenied, "Pool state is shown; request evidence requires observability:read."
	case got.health.Total > len(got.health.Members):
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "Pool membership exceeds the bounded view. No pool conclusion is drawn."
	case scope.RequestID != "" && got.health.Dynamic:
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The dynamic pool's current members cannot verify which pool handled this request."
	case scope.RequestID != "":
		classifyUpstreamReference(&d, got.in, got.duplicate)
	case stale:
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "Probe evidence predates this generation or exceeds its freshness window.", "stale"
	case incomplete:
		d.Code, d.Summary = adminapi.DiagnosisUpstreamHealthUnknown, "The pool shows selection eligibility, but the active probe view is incomplete."
	case eligible:
		d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisUpstreamEligible, "At least one member was eligible at the time of the read; this does not establish that a request can connect.", adminapi.ConclusionObserved
		d.Freshness.State = "current"
	default:
		d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisUpstreamNoEligible, "The complete serving member view showed no eligible member.", adminapi.ConclusionObserved
		d.Freshness.State = "current"
	}
	if s.currentAuth() != auth {
		d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisPermissionDenied, "Authorization changed during the read. No evidence is disclosed.", adminapi.ConclusionUnknown
		d.Evidence = d.Evidence[:0]
		d.Attribution = adminapi.AttributionUnknown
		d.Freshness.State = "unknown"
		d.NextCheck = adminapi.DiagnosisNextCheck{Confirm: "Verify the serving target and diagnose again.", Jul: []adminapi.DiagnosisNativeCheck{status}}
		d.Provenance.EvidenceReads, d.Provenance.BytesRead, d.Provenance.RecordsRead = 0, 0, 0
	} else if !got.current() || s.diagnosisTarget(s.liveSnapshot()) != target {
		d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisStaleGeneration, "The serving target or pool membership changed during the read.", adminapi.ConclusionUnknown
		d.Evidence = d.Evidence[:0]
		d.Attribution, d.Freshness.State = adminapi.AttributionUnknown, "stale"
		d.NextCheck = adminapi.DiagnosisNextCheck{Confirm: "Verify the serving target and diagnose again.", Jul: []adminapi.DiagnosisNativeCheck{status}}
	}
	return d, d.Provenance.EvidenceReads, nil
}

func (s *Server) observeExactRetry(id string) (diagnose.Observation, bool) {
	entry, matches := s.deps.LookupRecentRequest(id)
	obs := diagnose.Observation{State: diagnose.ObservationRead}
	if matches != 1 {
		return obs, matches > 1
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return diagnose.Observation{State: diagnose.ObservationUnreadable}, false
	}
	size := diagnosisLogBytes(entry, raw)
	if size > diagnose.MaxBytes-diagnosisPoolBytes {
		return diagnose.Observation{State: diagnose.ObservationLimit, Limit: "bytes"}, false
	}
	obs.Records, obs.Bytes = 1, size
	obs.Matches = []diagnose.Record{diagnosisLogRecord(entry)}
	return obs, false
}

func classifyUpstreamReference(d *adminapi.Diagnosis, in diagnose.Input, duplicate bool) {
	obs := in.Observation
	d.NextCheck.Confirm = "Check the correlated attempts and responding backend in the access-log tail. Pool health now cannot explain an older request."
	d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{API: "GET /api/observability/logs", Permission: "observability:read", Purpose: "Inspect the request record."})
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "No complete request evidence establishes an upstream failure, application error, or retry for this pool."
	if obs.State == diagnose.ObservationDisabled {
		d.NextCheck.Confirm = "Enable access logging and check the records for a fresh request ID; pool health does not establish retry behavior."
		d.NextCheck.Docs = diagnose.DocsAccessLog
		return
	}
	if duplicate {
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "Multiple completed requests carry the supplied request ID."
		return
	}
	if obs.State == diagnose.ObservationLimit {
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The request record set was incomplete within the read budget."
		return
	}
	in.Now = time.Now()
	finding := diagnose.Diagnose(in)
	switch finding.Code {
	case adminapi.DiagnosisStaleGeneration:
		d.Code, d.Summary, d.Freshness.State = finding.Code, "The request record is historical, not evidence about the current pool.", "stale"
	case adminapi.DiagnosisAmbiguous, adminapi.DiagnosisInconsistent:
		d.Code, d.Summary = finding.Code, "Conflicting or ambiguous request evidence cannot establish a retry and responder."
	default:
		if finding.Conclusion != adminapi.ConclusionObserved || finding.Attribution != adminapi.AttributionObserved ||
			in.Simulation.Selected == nil || in.Simulation.Selected.Upstream != d.Scope.Pool ||
			in.Simulation.Location == nil || len(obs.Matches) != 1 {
			return
		}
		dst, err := url.Parse(in.Simulation.Location.ProxyPass)
		if err != nil || dst.Host != d.Scope.Pool || dst.Scheme != d.Scope.PoolScheme {
			return
		}
		record := obs.Matches[0]
		if record.Listen == "" || record.Listen != in.Simulation.ServingListen || record.TLS != (d.Scope.Scheme == "https") {
			d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The record's serving listener or scheme does not match the selected pool."
			return
		}
		switch {
		case record.AttemptsTotal >= 2 && record.Responder != "":
			d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisUpstreamRetryObserved, "The correlated request retried and received an upstream response.", adminapi.ConclusionObserved
		case finding.Code == adminapi.DiagnosisUpstreamErrorObserved && record.Responder == "",
			record.AttemptsTotal == 1 && record.Responder != "" && record.Attempts[0].Status >= http.StatusBadRequest:
			d.Code, d.Summary, d.Conclusion, d.NextCheck = finding.Code, finding.Summary, finding.Conclusion, finding.NextCheck
			d.Simulation = finding.Simulation
		default:
			return
		}
		for _, ev := range finding.Evidence {
			if ev.Fact == "attempt" || ev.Fact == "responder" || ev.Fact == "outcome" && ev.UpstreamNotAttempted != "" {
				d.Evidence = append(d.Evidence, ev)
			}
		}
		d.Freshness.State, d.Attribution = "current", adminapi.AttributionObserved
	}
}
