// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"math"
	"time"

	"jul/internal/adminapi"
	"jul/internal/inspection"
	"jul/internal/observability"
	"jul/internal/server"
)

func normalizePressureScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.Pool != "" || sc.PoolScheme != "" ||
		sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "pressure and admission diagnosis take no HTTP request evidence"
	}
	if sc.Question == adminapi.DiagnosisQuestionPressure && sc.Listen != "" {
		return sc, "pressure diagnosis accepts only an optional target"
	}
	if sc.Question == adminapi.DiagnosisQuestionAdmission && !validTriageListener(sc.Listen) {
		return sc, "admission diagnosis requires a safe configured listener address"
	}
	return sc, ""
}

func (s *Server) readPressure(ctx context.Context, _ server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "No local process or inspection measurements were available."
	d.Limitations = []string{
		"Process RSS is not an RSS limit, an OOM observation, container headroom or a host-wide memory sample.",
		"Charged inspection bytes are a logical budget, not process RSS. Governor events are process-lifetime counts across limit changes, not a rate or attribution to a route.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Compare these measurements with Overview capacity and local jul doctor. Verify OS and container limits separately.",
		Docs:    "docs/diagnostics.md#diagnose-resource-pressure",
		Jul:     []adminapi.DiagnosisNativeCheck{{API: "GET /api/runtime/overview", Permission: "status:read", Purpose: "Open native runtime capacity in Overview."}},
	}
	out := &adminapi.DiagnosisPressure{}
	if ctx.Err() != nil || !authorized() {
		return d
	}
	if s.deps.ProcessCapacity != nil {
		out.Process = projectProcessCapacity(s.deps.ProcessCapacity())
		d.Provenance.EvidenceReads++
	}
	if s.deps.InspectionSnapshot != nil && ctx.Err() == nil && authorized() {
		snap := s.deps.InspectionSnapshot()
		if snap.LimitsVersion != 0 {
			out.Inspection = projectInspectionPressure(snap)
		}
		d.Provenance.EvidenceReads++
	}
	d.Pressure = out
	if out.Inspection != nil || out.Process != nil && (out.Process.RSSBytes != nil || out.Process.OpenDescriptors != nil || out.Process.DescriptorLimit != nil) {
		d.Code, d.Summary = adminapi.DiagnosisPressureSampled, "Read current process and inspection measurements where available."
		d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
		d.Freshness.ObservedAt = adminapi.Timestamp(time.Now())
	}
	return d
}

func projectProcessCapacity(s observability.ProcessCapacity) *adminapi.DiagnosisProcessCapacity {
	p := &adminapi.DiagnosisProcessCapacity{
		Source: "process.collector", SampledAt: adminapi.Timestamp(s.SampledAt), RSSBytes: s.RSSBytes,
		DescriptorKind: s.DescriptorKind, OpenDescriptors: s.Descriptors,
		DescriptorState: "measurement_unavailable", DescriptorLimitSource: "unavailable",
	}
	if s.Limit != nil && *s.Limit > 0 {
		p.DescriptorLimit, p.DescriptorLimitSource = s.Limit, "process_soft_limit"
	}
	if s.Descriptors == nil {
		return p
	}
	if p.DescriptorLimit == nil {
		p.DescriptorState = "limit_unavailable"
		return p
	}
	p.DescriptorHeadroom = new(*s.Limit - min(*s.Descriptors, *s.Limit))
	p.DescriptorState = "below_threshold"
	if float64(*s.Descriptors)/float64(*s.Limit) >= observability.DescriptorNearLimit {
		p.DescriptorState = "near_limit"
	}
	return p
}

func projectInspectionPressure(s inspection.Snapshot) *adminapi.DiagnosisInspectionPressure {
	var bytes uint64
	for _, used := range s.Usage {
		bytes += min(math.MaxUint64-bytes, used)
	}
	p := &adminapi.DiagnosisInspectionPressure{
		Source: "inspection.governor", SampledAt: adminapi.Timestamp(time.Now()), LimitsVersion: s.LimitsVersion,
		Mode: string(s.Limits.Mode), MaxBytes: s.Limits.MaxBytes, UsedBytes: bytes,
		MaxEvaluations: s.Limits.EvaluationSlots, ActiveEvaluations: s.ActiveEvaluations, QueuedEvaluations: s.WaitingEvaluations,
		Decisions: []adminapi.DiagnosisInspectionDecision{},
	}
	for _, r := range []struct {
		id     int
		reason inspection.Outcome
	}{
		{inspection.RejectBytes, inspection.ByteSaturated},
		{inspection.RejectWAFState, inspection.WAFStateSaturated},
		{inspection.RejectEvaluation, inspection.EvaluationSaturated},
		{inspection.RejectAudit, inspection.AuditSaturated},
		{inspection.RejectGuestCapacity, inspection.GuestCapacitySaturated},
	} {
		count := s.Rejections[r.id]
		p.Decisions = append(p.Decisions, adminapi.DiagnosisInspectionDecision{Reason: string(r.reason), Refused: count[0], WouldRefuse: count[1]})
	}
	return p
}

func (s *Server) readAdmission(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The reference does not identify an available serving listener."
	if live.ActivationID == 0 || ctx.Err() != nil || !authorized() {
		return d
	}
	bound, ok := live.Listeners[d.Scope.Listen]
	if !ok {
		return d
	}
	d.Limitations = []string{
		"The TCP cap queues a socket before handing it to HTTP or TLS. The QUIC cap queues an accepted QUIC connection before HTTP/3 serving. Neither cap reports a refusal.",
		"A changed cap starts a new count period. A connection already waiting can still appear in current occupancy without a new wait in this period.",
		"Socket backlog drops, TLS or QUIC handshake failures, HTTP quotas and backend refusals are outside these owners. No route or individual connection is identified.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Inspect Overview listener connections. Compare current occupancy with the cap, and check HTTP traffic controls separately.",
		Docs:    "docs/ratelimit.md#diagnose-listener-admission",
		Jul:     []adminapi.DiagnosisNativeCheck{{API: "GET /api/runtime/overview", Permission: "status:read", Purpose: "Open Overview listener connections."}},
	}
	tcp, tcpOK := bound.TCPAdmission()
	quic, quicOK := bound.QUICAdmission()
	tcpFinding := projectGate("tcp", "listener.tcp_cap", tcp, tcpOK, "unavailable")
	quicState := "unavailable"
	if !s.deps.HTTP3Compiled {
		quicState = "capability_unavailable"
	} else if !bound.H3 {
		quicState = "not_installed"
	} else if bound.QUICAdmissionDegraded() {
		quicState = "degraded"
	}
	quicFinding := projectGate("quic", "listener.quic_cap", quic, quicOK, quicState)
	d.Admission = &adminapi.DiagnosisAdmission{ActivationID: live.ActivationID, Transports: []adminapi.DiagnosisTransportGate{tcpFinding, quicFinding}}
	if !tcpOK && !quicOK {
		d.Summary = "Neither transport has available admission evidence for this listener."
		return d
	}
	for _, gate := range d.Admission.Transports {
		if gate.Queue != nil {
			d.Provenance.EvidenceReads++
		}
	}
	d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
	d.Freshness.ObservedAt = adminapi.Timestamp(time.Now())
	switch {
	case tcp.Queued > 0 || quic.Queued > 0:
		d.Code, d.Summary = adminapi.DiagnosisAdmissionQueued, "The installed connection cap queued connections in its current measurement period."
	case tcp.Limit > 0 || quic.Limit > 0:
		d.Code, d.Summary = adminapi.DiagnosisAdmissionQuiet, "No new wait began since the current connection cap was installed."
	default:
		d.Code, d.Summary = adminapi.DiagnosisAdmissionUncapped, "The measured transports do not have a connection cap."
	}
	return d
}

func projectGate(transport, source string, sample server.ConnectionAdmission, ok bool, unavailable string) adminapi.DiagnosisTransportGate {
	d := adminapi.DiagnosisTransportGate{Transport: transport, Source: source, State: unavailable}
	if !ok {
		return d
	}
	d.State = "capped"
	if sample.Limit == 0 {
		d.State = "disabled"
	}
	d.Queue = &adminapi.DiagnosisConnectionQueue{
		WindowStart: adminapi.Timestamp(sample.Since), SampledAt: adminapi.Timestamp(sample.SampledAt),
		Limit: sample.Limit, Active: sample.Active, Waiting: sample.Waiting, Queued: sample.Queued,
	}
	return d
}
