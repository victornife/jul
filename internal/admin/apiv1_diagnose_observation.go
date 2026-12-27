// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
)

type nativeObservationReader func(context.Context, server.LiveSnapshot, adminapi.Diagnosis, func() bool) adminapi.Diagnosis

func (s *Server) diagnoseNativeObservation(ctx context.Context, r *http.Request, scope adminapi.DiagnosisScope, req adminapi.DiagnoseRequest, read nativeObservationReader, ownerPin ...*func() func()) (adminapi.Diagnosis, int, error) {
	auth := s.requestAdminSnapshot(r)
	authorized := func() bool { return s.currentAuth() == auth }
	http3 := scope.Question == adminapi.DiagnosisQuestionHTTP3
	credentialRequired := http3 || scope.Question == adminapi.DiagnosisQuestionWAFVerify ||
		scope.Question == adminapi.DiagnosisQuestionGRPCStream || scope.Question == adminapi.DiagnosisQuestionStream ||
		scope.Question == adminapi.DiagnosisQuestionPacingPool
	mayRead := authorized
	if credentialRequired {
		mayRead = func() bool {
			return authorized() && callerHas(r, rbac.StatusRead) && callerHas(r, rbac.ObservabilityRead) &&
				currentObservationCredential(r, auth, rbac.StatusRead, rbac.ObservabilityRead)
		}
	}
	var live server.LiveSnapshot
	var target adminapi.DiagnosisTarget
	if !http3 || mayRead() {
		live = s.liveSnapshot()
		target = s.diagnosisTarget(live)
	}
	d := adminapi.Diagnosis{
		Schema: adminapi.DiagnosisSchemaV1, Scope: scope, Target: target,
		Conclusion: adminapi.ConclusionUnknown, Attribution: adminapi.AttributionUnknown,
		Simulation: adminapi.DiagnosisSimulation{Intent: "unknown"},
		Evidence:   []adminapi.DiagnosisEvidence{},
		Freshness:  adminapi.DiagnosisFreshness{State: "unknown", ObservedAt: adminapi.Timestamp(time.Now()), GenerationActivatedAt: adminapi.Timestamp(live.ActivatedAt)},
		Provenance: adminapi.DiagnosisProvenance{Producer: "jul", Build: s.deps.Version, Provider: "not_used"},
		NextCheck: adminapi.DiagnosisNextCheck{Confirm: "Verify the serving target and diagnose again.", Jul: []adminapi.DiagnosisNativeCheck{
			{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Verify the serving target."},
		}},
	}
	unknown := func(code, summary string) (adminapi.Diagnosis, int, error) {
		d.Code, d.Summary = code, summary
		if code == adminapi.DiagnosisStaleGeneration {
			d.Freshness.State = "stale"
		}
		if http3 && code == adminapi.DiagnosisPermissionDenied {
			d.Target = adminapi.DiagnosisTarget{}
			d.Freshness.GenerationActivatedAt = ""
		}
		return d, 0, nil
	}
	snapshotScope := scope.Question == adminapi.DiagnosisQuestionAuth || scope.Question == adminapi.DiagnosisQuestionPressure ||
		scope.Question == adminapi.DiagnosisQuestionAdmission || scope.Question == adminapi.DiagnosisQuestionDiscovery ||
		credentialRequired
	if !snapshotScope && diagnose.TargetMismatch(req.Target, d.Target) {
		return unknown(adminapi.DiagnosisTargetMismatch, "The supplied target is not serving. No evidence was read.")
	}
	if !authorized() || !callerHas(r, rbac.StatusRead) {
		return unknown(adminapi.DiagnosisPermissionDenied, "Evidence requires current status:read permission.")
	}
	if scope.Question != adminapi.DiagnosisQuestionTLS && scope.Question != adminapi.DiagnosisQuestionBackendTLS &&
		scope.Question != adminapi.DiagnosisQuestionTriage && scope.Question != adminapi.DiagnosisQuestionChange &&
		!callerHas(r, rbac.ObservabilityRead) {
		return unknown(adminapi.DiagnosisPermissionDenied, "This evidence requires current status:read and observability:read permissions.")
	}
	if credentialRequired && !mayRead() {
		return unknown(adminapi.DiagnosisPermissionDenied, "This evidence requires a current credential. No evidence is disclosed.")
	}
	if snapshotScope && diagnose.TargetMismatch(req.Target, d.Target) {
		return unknown(adminapi.DiagnosisTargetMismatch, "The supplied target is not serving. No evidence was read.")
	}
	if diagnose.TargetMismatch(req.SentUnder, d.Target) {
		return unknown(adminapi.DiagnosisStaleGeneration, "The supplied reference belongs to a superseded serving target.")
	}
	if d.Target.Generation == 0 || d.Target.BootID == "" || d.Target.ServingVersion == "" || live.ActivatedAt.IsZero() {
		return unknown(adminapi.DiagnosisObservationUnavailable, "The evidence cannot be bound to a verifiable serving target.")
	}
	if http3 && live.ListenersChanging {
		return unknown(adminapi.DiagnosisStaleGeneration, "Listener activation or retirement is in progress. Refresh the diagnosis.")
	}
	input := d
	ready := startDiagnosisWorker(s, r, func() adminapi.Diagnosis {
		if ctx.Err() == nil && mayRead() {
			return read(ctx, live, input, mayRead)
		}
		return input
	})
	if ready == nil {
		return unknown(adminapi.DiagnosisLimitReached, "Another diagnosis by this principal is in progress.")
	}
	var observed adminapi.Diagnosis
	select {
	case observed = <-ready:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return unknown(adminapi.DiagnosisLimitReached, "The duration budget ended before the evidence read finished.")
		}
		return adminapi.Diagnosis{}, 0, err
	}
	if !authorized() {
		return unknown(adminapi.DiagnosisPermissionDenied, "Authorization changed during the read. No evidence is disclosed.")
	}
	if (snapshotScope || scope.Question == adminapi.DiagnosisQuestionTraffic) && s.deps.TryPinServingPublication != nil {
		release := s.deps.TryPinServingPublication()
		if release == nil {
			return unknown(adminapi.DiagnosisStaleGeneration, "A serving publication is in progress. Refresh the diagnosis.")
		}
		defer release()
	}
	if len(ownerPin) != 0 && *ownerPin[0] != nil {
		release := (*ownerPin[0])()
		if release == nil {
			return unknown(adminapi.DiagnosisStaleGeneration, "The native evidence owner changed publication during the read. Refresh the diagnosis.")
		}
		defer release()
	}
	end := s.liveSnapshot()
	if snapshotScope && !mayRead() {
		return unknown(adminapi.DiagnosisPermissionDenied, "Authorization changed during the read. No evidence is disclosed.")
	}
	if s.diagnosisTarget(end) != d.Target || end.ActivationID != live.ActivationID || http3 && end.ListenersChanging {
		return unknown(adminapi.DiagnosisStaleGeneration, "The serving target changed while evidence was read.")
	}
	return observed, observed.Provenance.EvidenceReads, nil
}

func (s *Server) readTrafficDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisTrafficUnknown, "No authoritative local control decision was recorded for this request."
	d.Limitations = []string{
		"A socket can wait at the listener connection cap before an HTTP request ID exists. Use the admission question for the listener; it does not identify this request.",
		"Successful pacing waits and pacing failures outside the recorded admission phase are not classified here.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Check the authorized access-log tail and the listener's traffic-control metrics. A status or a slow response alone cannot establish a local decision.",
		Jul:     []adminapi.DiagnosisNativeCheck{{API: "GET /api/observability/logs", Permission: "observability:read", Purpose: "Inspect the completed request by ID."}},
		Docs:    "docs/ratelimit.md",
	}
	if s.deps.RecentLogs == nil || live.EffectiveConfig == nil || !live.EffectiveConfig.Observability.AccessLog.IsEnabled() {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The completed-request access-log tail is not enabled or available."
		return d
	}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	obs := s.observeTail(ctx, diagnose.ObservationRead, d.Scope.RequestID)
	d.Provenance.EvidenceReads, d.Provenance.RecordsRead, d.Provenance.BytesRead = 1, obs.Records, obs.Bytes
	switch {
	case obs.State == diagnose.ObservationLimit:
		d.Code, d.Summary = adminapi.DiagnosisLimitReached, "The access-log read did not complete within its budget."
	case obs.State != diagnose.ObservationRead:
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The access-log tail could not be read."
	case len(obs.Matches) > 1:
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "Multiple completed requests carry the supplied request ID."
	case obs.Full && len(obs.Matches) == 0:
		d.Limitations = append(d.Limitations, "The tail is full; a completed request may have been evicted.")
	case len(obs.Matches) == 1:
		d = s.classifyTrafficRecord(live, d, obs.Matches[0])
		if d.Code == adminapi.DiagnosisTrafficObserved && ctx.Err() == nil && authorized() {
			s.appendTrafficPoolSample(&d)
		}
	}
	return d
}

func (s *Server) appendTrafficPoolSample(d *adminapi.Diagnosis) {
	decision := d.Evidence[0].Traffic
	if decision.Pool == "" {
		return
	}
	d.Limitations = append(d.Limitations, "Pool samples are separate from the completed request. Reserved-demand readiness does not measure reclaimed capacity or recovery time.")
	s.appendPacingPoolSample(d, decision.Direction, decision.Pool, time.Time{})
}

func (s *Server) readPacingPoolDiagnosis(_ context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "There is no current runtime sample for this pacing pool and direction."
	d.Limitations = []string{
		"Pool evidence does not identify any request. Shared scheduler rate reductions do not measure byte delivery, settled grants, or recovery time.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Verify the pool and effective lending state in Traffic Controls. Observe the borrower and returning owner under load and sample the pool again.",
		Docs:    "docs/" + d.Scope.PacingDirection + "-pacing.md",
	}
	if authorized() && s.appendPacingPoolSample(&d, d.Scope.PacingDirection, d.Scope.Pool, live.ActivatedAt) {
		d.Code, d.Conclusion = adminapi.DiagnosisPacingPoolObserved, adminapi.ConclusionObserved
		d.Summary, d.Freshness.State = "Observed for this pool, not for any individual request.", "current"
	}
	return d
}

const pacingShareReductionWindow = 30 * time.Second

func (s *Server) appendPacingPoolSample(d *adminapi.Diagnosis, direction, name string, activated time.Time) bool {
	var snapshot func() observability.DownloadPacingMetricsSnapshot
	switch direction {
	case "download":
		snapshot = s.deps.DownloadPacingSnapshot
	case "upload":
		snapshot = s.deps.UploadPacingSnapshot
	}
	if snapshot == nil {
		return false
	}
	sample := snapshot()
	now := time.Now()
	d.Provenance.EvidenceReads++
	if !sample.Enabled {
		return false
	}
	for _, pool := range sample.Subpools {
		if pool.Name != name {
			continue
		}
		evidence := &adminapi.DiagnosisPacingPool{
			Direction: direction, Pool: pool.Name, LendUnusedCapacity: sample.LendUnusedCapacity,
			ReservedRateBytesPerSecond: pool.ReservedRateBytesPerSecond,
			ReservedDemandReadyEvents:  pool.ReservedDemandReadyEvents,
		}
		if !pool.LastReservedDemandReady.IsZero() {
			evidence.LastReservedDemandReadyAt = adminapi.Timestamp(pool.LastReservedDemandReady)
		}
		if !activated.IsZero() {
			evidence.ShareReductionWindowSec = int(pacingShareReductionWindow / time.Second)
			evidence.ShareReductionFreshness = "unavailable"
			if sample.LendUnusedCapacity && pool.LastShareReductionBytesPerSecond > 0 &&
				!pool.LastShareReduction.IsZero() && !pool.LastShareReduction.After(now) {
				if pool.LastShareReduction.Before(activated) || now.Sub(pool.LastShareReduction) > pacingShareReductionWindow {
					evidence.ShareReductionFreshness = "stale"
				} else {
					evidence.ShareReductionFreshness = "current"
					evidence.LastShareReductionAt = adminapi.Timestamp(pool.LastShareReduction)
					evidence.SharedRateReductionBytesPerSecond = pool.LastShareReductionBytesPerSecond
				}
			}
		}
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
			Type: "observed", Source: "pacing.runtime", Fact: "pool_sample",
			Generation: d.Target.Generation, Time: adminapi.Timestamp(now), PacingPool: evidence,
		})
		return true
	}
	return false
}

func pacingAdmissionPhase(record diagnose.Record, direction string) string {
	if direction == "download" && (record.DownloadDeliveryRefusal || record.AttemptsTotal != 0 ||
		len(record.Attempts) != 0 || record.AttemptsTruncated || record.Responder != "") {
		return "before_response_delivery"
	}
	return "before_upstream_dispatch"
}

func (s *Server) classifyTrafficRecord(live server.LiveSnapshot, d adminapi.Diagnosis, record diagnose.Record) adminapi.Diagnosis {
	if record.Generation == 0 || record.Time.IsZero() || record.Time.After(time.Now()) {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The record has no verifiable serving provenance."
		return d
	}
	if record.Generation != d.Target.Generation || record.Time.Before(live.ActivatedAt) {
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The recorded request predates the current serving generation.", "stale"
		return d
	}
	rt, err := s.diagnoseRouters.get(live.Generation, live.EffectiveConfig)
	if err != nil {
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The request listener could not be verified."
		return d
	}
	listeners := rt.ListenersForHost(d.Scope.Host)
	key := diagnoseKey(d.Scope)
	path := record.Path
	if record.ClientPath != "" {
		path = record.ClientPath
	}
	if key.Inexact != "" || record.Listen == "" || !slices.Contains(listeners, record.Listen) ||
		(d.Scope.Listen == "" && len(listeners) != 1) ||
		(d.Scope.Listen != "" && d.Scope.Listen != record.Listen) ||
		record.Method != key.Method || !strings.EqualFold(record.Host, key.Host) || path != key.Path ||
		record.TLS != (d.Scope.Scheme == "https") {
		d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The request ID does not identify a completed record in the supplied request scope."
		return d
	}
	add := func(control, phase, category string) {
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{Type: "observed", Source: "access_log.tail",
			RequestID: d.Scope.RequestID, Generation: record.Generation, Time: adminapi.Timestamp(record.Time), Status: record.Status,
			Traffic: &adminapi.DiagnosisTrafficDecision{Control: control, Phase: phase, Decision: "refused", Category: category}})
	}
	for _, result := range []struct {
		bit               middleware.TrafficDecision
		control, category string
	}{
		{middleware.TrafficRateRejected, "rate_limit", "rate"},
		{middleware.TrafficQuotaRejected, "application_quota", "budget"},
		{middleware.TrafficQuotaCapacity, "application_quota", "operation_capacity"},
		{middleware.TrafficQuotaStale, "application_quota", "stale_authorization"},
		{middleware.TrafficAdmissionRate, "early_admission", "rate"},
		{middleware.TrafficAdmissionCapacity, "early_admission", "capacity"},
		{middleware.TrafficAdmissionStale, "early_admission", "stale_authorization"},
	} {
		if record.Traffic&result.bit != 0 {
			add(result.control, "request", result.category)
		}
	}
	if record.Responder == "" && record.AttemptsTotal == 0 && len(record.Attempts) == 0 && !record.AttemptsTruncated {
		if record.UpstreamNotAttempted == middleware.UpstreamNotAttemptedAdmission &&
			(record.Status == http.StatusServiceUnavailable || record.Status == http.StatusGatewayTimeout) {
			add("upstream_admission", "before_upstream_dispatch", "refused")
			d.Evidence[len(d.Evidence)-1].Traffic.Reason = record.UpstreamNotAttempted
		}
		for _, direction := range []string{"download", "upload"} {
			category, ok := strings.CutPrefix(record.PacingReason, direction+"_")
			if !ok || record.UpstreamNotAttempted != "" {
				continue
			}
			switch category {
			case "transition", "unavailable":
				if record.Status != http.StatusServiceUnavailable {
					continue
				}
			case "unsupported_deadline":
				if direction != "upload" || record.Status != http.StatusServiceUnavailable {
					continue
				}
			case "unsupported_request":
				flatUpload := direction == "upload" && record.PacingPool == "" && record.PacingTier == ""
				if record.Status != http.StatusServiceUnavailable && (!flatUpload || record.Status != http.StatusBadRequest) {
					continue
				}
			case "unsupported_method":
				if record.Status != http.StatusMethodNotAllowed {
					continue
				}
			default:
				continue
			}
			if (record.PacingDirection != "" && record.PacingDirection != direction) ||
				(record.PacingTier != "" && record.PacingTier != "parent") {
				continue
			}
			if record.PacingPool != "" {
				if (category != "unsupported_request" && category != "unsupported_method" && category != "transition") ||
					record.PacingDirection != direction || record.PacingTier != "" {
					continue
				}
				expected, verified := s.trafficPacingBinding(live, d.Scope, record, direction)
				if !verified {
					d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable,
						"The selected route cannot be verified against the current serving generation."
					return d
				}
				if expected != record.PacingPool {
					d.Code, d.Summary = adminapi.DiagnosisInconsistent,
						"The request's recorded pacing pool does not match the selected route's current binding."
					return d
				}
			}
			add(direction+"_pacing", pacingAdmissionPhase(record, direction), category)
			decision := d.Evidence[len(d.Evidence)-1].Traffic
			decision.Direction, decision.Tier, decision.Reason, decision.Freshness =
				direction, record.PacingTier, record.PacingReason, "current"
			decision.Pool = record.PacingPool
			d.NextCheck.Docs = "docs/" + direction + "-pacing.md"
		}
	}
	for _, direction := range []string{"download", "upload"} {
		for _, category := range []string{"queue_full", "timeout", "unavailable"} {
			if record.PacingReason == direction+"_admission_"+category {
				status := http.StatusTooManyRequests
				if category == "unavailable" {
					status = http.StatusServiceUnavailable
				}
				if record.Status != status {
					d.Evidence = nil
					d.Code, d.Summary = adminapi.DiagnosisInconsistent,
						"The request's status conflicts with its recorded pacing refusal."
					return d
				}
				cfg := live.EffectiveConfig
				named := (direction == "download" && cfg.DownloadPacing != nil && len(cfg.DownloadPacing.Subpools) != 0) ||
					(direction == "upload" && cfg.UploadPacing != nil && len(cfg.UploadPacing.Subpools) != 0)
				var expectedPool string
				if named {
					var verified bool
					expectedPool, verified = s.trafficPacingBinding(live, d.Scope, record, direction)
					if !verified {
						d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable,
							"The request is paced, but its selected route cannot be verified against the current serving generation."
						return d
					}
				}
				attributionPresent := record.PacingDirection != "" || record.PacingTier != "" || record.PacingPool != ""
				tier, pool := record.PacingTier, record.PacingPool
				if !attributionPresent {
					if expectedPool != "" {
						d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable,
							"The request record predates named-pool attribution; the pacing tier cannot be identified safely."
						return d
					}
					tier = "parent"
				} else if record.PacingDirection != direction ||
					(tier != "parent" && tier != "child") ||
					(tier == "child" && pool == "") ||
					(tier == "parent" && pool != "" && pool != expectedPool) {
					d.Code, d.Summary = adminapi.DiagnosisInconsistent,
						"The request's pacing reason conflicts with its recorded direction or tier attribution."
					return d
				}
				if (expectedPool == "" && (tier != "parent" || pool != "")) ||
					(expectedPool != "" && pool != expectedPool) {
					d.Code, d.Summary = adminapi.DiagnosisInconsistent,
						"The request's recorded pacing pool does not match the selected route's current binding."
					return d
				}
				add(direction+"_pacing", pacingAdmissionPhase(record, direction), category)
				d.Evidence[len(d.Evidence)-1].Traffic.Direction = direction
				d.Evidence[len(d.Evidence)-1].Traffic.Tier = tier
				d.Evidence[len(d.Evidence)-1].Traffic.Reason = record.PacingReason
				d.Evidence[len(d.Evidence)-1].Traffic.Pool = pool
				d.Evidence[len(d.Evidence)-1].Traffic.Freshness = "current"
				if direction == "download" {
					d.NextCheck.Docs = "docs/download-pacing.md"
				} else {
					d.NextCheck.Docs = "docs/upload-pacing.md"
				}
			}
		}
	}
	bound := s.trafficRoutePolicyBound(live, d.Scope, record)
	if len(d.Evidence) == 0 && record.PacingReason == "" && bound && record.RateDecision.Allowed() {
		add("rate_limit", "request", "rate")
		d.Evidence[0].Traffic.Decision = "allowed"
		d.Evidence[0].Traffic.RoutePolicyBound = true
	}
	if len(d.Evidence) != 0 {
		decision := d.Evidence[0].Traffic
		if len(d.Evidence) != 1 || record.Status < 100 || record.Status > 599 ||
			(decision.Decision == "refused" && record.Status < 400) ||
			(decision.Control == "rate_limit" && bound && record.RateDecision.Allowed() && decision.Decision == "refused") {
			d.Evidence = nil
			d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "The completed record has conflicting refusal evidence."
			return d
		}
		if decision.Control == "rate_limit" && decision.Decision == "refused" && bound && !record.RateDecision.Allowed() {
			decision.RoutePolicyBound = true
		}
		if decision.RoutePolicyBound {
			d.Evidence[0].RouteID = record.RateDecision.RouteID()
		}
		d.Code, d.Conclusion, d.Freshness.State = adminapi.DiagnosisTrafficObserved, adminapi.ConclusionObserved, "current"
		if decision.Decision == "allowed" {
			d.Summary = "The route's current local rate policy allowed this request. The final status may have another cause."
		} else {
			d.Summary = "A Jul traffic control recorded a local refusal for this request."
		}
	}
	return d
}

func (s *Server) trafficPacingBinding(live server.LiveSnapshot, scope adminapi.DiagnosisScope, record diagnose.Record, direction string) (string, bool) {
	cfg := live.EffectiveConfig
	var location *config.LocationConfig
	if record.Route.Recorded {
		si, li := record.Route.ServerIndex, record.Route.LocationIndex
		if si >= 0 && si < len(cfg.Servers) && cfg.Servers[si].Listen == record.Listen &&
			li >= 0 && li < len(cfg.Servers[si].Locations) {
			selected := &cfg.Servers[si].Locations[li]
			if record.RouteID == "" || routeID(selected) == record.RouteID {
				location = selected
			}
		}
	} else if record.RouteID != "" {
		si, li, unique := proposalRouteIndex(cfg, record.RouteID)
		if unique && cfg.Servers[si].Listen == record.Listen {
			location = &cfg.Servers[si].Locations[li]
		}
	} else if simulation, _ := s.simulateServing(live, scope); simulation.Selected != nil {
		location = simulation.Location
	}
	if location == nil {
		return "", false
	}
	if direction == "upload" {
		return location.UploadPacingSubpool, true
	}
	return location.DownloadPacingSubpool, true
}

func (s *Server) trafficRoutePolicyBound(live server.LiveSnapshot, scope adminapi.DiagnosisScope, record diagnose.Record) bool {
	if record.RateDecision == nil {
		return false
	}
	simulation, _ := s.simulateServing(live, scope)
	loc := simulation.Location
	if simulation.Selected == nil || loc == nil || loc.RouteID == nil || loc.RateLimit == nil || !loc.RateLimit.Enabled {
		return false
	}
	if _, _, unique := proposalRouteIndex(live.EffectiveConfig, *loc.RouteID); !unique {
		return false
	}
	return record.RateDecision.MatchesRoute(*loc.RouteID, loc.RateLimit.Rate, loc.RateLimit.Burst, loc.RateLimit.Key)
}
