// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"crypto/sha256"
	"net/url"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
)

func normalizeBackendTLSDiagnosisScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" || sc.Listen != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.EventID != "" || sc.TraceID != "" ||
		sc.PoolScheme != "" || req.SentUnder != nil {
		return sc, "backend_tls diagnosis accepts only route_id or pool, and an optional target"
	}
	sc.RouteID = strings.TrimSpace(req.RouteID)
	if (sc.RouteID == "") == (sc.Pool == "") {
		return sc, "backend_tls diagnosis requires exactly one of route_id or pool"
	}
	name := sc.RouteID
	if sc.Pool != "" {
		name = sc.Pool
		sc.PoolScheme = "https"
	}
	if !validDiagnosisTLSName(name) {
		return sc, "backend_tls scope must be a safe native route or pool name"
	}
	return sc, ""
}

func validDiagnosisTLSName(name string) bool {
	return len(name) <= 128 && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == "" &&
		name != "." && name != ".." && !redact.Global().Overlaps(name)
}

func (s *Server) readBackendTLSDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool, mayObserve, mayReadNames bool) adminapi.Diagnosis {
	d.Code = adminapi.DiagnosisObservationUnavailable
	d.Summary = "No installed TLS transport was found for this route or HTTPS probe."
	d.Limitations = []string{
		"Installed client credentials do not prove which certificate was selected, sent, or accepted by a backend.",
		"A peer alert does not identify the backend's trust-store decision. Probe results describe only the configured probe.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Check the selected backend and the installed trust policy. Use the backend's own evidence for its client-certificate decision.",
		Jul:     []adminapi.DiagnosisNativeCheck{{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Verify the serving target."}},
		Docs:    "docs/configuration.md#backend-tls",
	}
	var evidence *backendtls.TransportEvidence
	var pool upstream.PoolSnapshotKey
	var direct string
	policySource, source := "default", "traffic"
	if d.Scope.RouteID != "" {
		si, li, ok := proposalRouteIndex(live.EffectiveConfig, d.Scope.RouteID)
		if !ok || live.BackendTLSEvidence == nil || ctx.Err() != nil || !authorized() {
			return d
		}
		loc := &live.EffectiveConfig.Servers[si].Locations[li]
		evidence = live.BackendTLSEvidence(d.Scope.RouteID)
		if evidence == nil {
			return d
		}
		if loc.BackendTLS != nil {
			policySource = "route"
		}
		switch {
		case loc.GRPCTranscode != nil:
			pool = upstream.PoolSnapshotKey{Name: loc.GRPCTranscode.Target, Scheme: "http"}
		default:
			target, err := url.Parse(loc.ProxyPass)
			if err != nil || target.Scheme != "https" || target.Host == "" {
				return d
			}
			pool = upstream.PoolSnapshotKey{Name: target.Host, Scheme: "https"}
		}
		if i, ok := uniqueUpstreamIndex(live.EffectiveConfig, pool.Name); ok {
			if loc.BackendTLS == nil && live.EffectiveConfig.Upstreams[i].BackendTLS != nil {
				policySource = "pool"
			}
		} else {
			direct = upstream.ServerLabel(pool.Name, pool.Scheme)
			pool = upstream.PoolSnapshotKey{}
		}
	} else {
		pool = upstream.PoolSnapshotKey{Name: d.Scope.Pool, Scheme: d.Scope.PoolScheme}
		source = "probe"
		if i, ok := uniqueUpstreamIndex(live.EffectiveConfig, pool.Name); ok &&
			live.EffectiveConfig.Upstreams[i].BackendTLS != nil {
			policySource = "pool"
		}
	}
	var health upstream.PoolHealth
	var current func() bool
	if pool.Name != "" && (mayObserve || source == "probe") && s.deps.PoolHealth != nil &&
		ctx.Err() == nil && authorized() {
		health, _, current = s.deps.PoolHealth(live.Generation, pool, maxDiagnosisPoolMembers)
		d.Provenance.EvidenceReads++
	}
	if health.Superseded || current != nil && !current() {
		d.Code, d.Summary, d.Freshness.State = adminapi.DiagnosisStaleGeneration, "The pool snapshot changed during the read.", "stale"
		return d
	}
	if source == "probe" && current != nil {
		evidence = health.TLSEvidence
	}
	if evidence == nil || ctx.Err() != nil || !authorized() {
		return d
	}
	installed := evidence.Installed()
	result := &adminapi.DiagnosisBackendTLS{
		State: "not_observed", Source: source, PolicySource: policySource, Transport: installed.Transport,
		CAMode: installed.CAMode, PeerIdentityCount: installed.PeerIdentityCount, MinVersion: installed.MinVersion,
		VerificationDisabled: installed.InsecureSkipVerify, ClientInstalled: installed.ClientInstalled,
		ClientNotBefore: adminapi.Timestamp(installed.ClientNotBefore), ClientNotAfter: adminapi.Timestamp(installed.ClientNotAfter),
	}
	if mayReadNames && len(installed.ServerName) <= 253 && !redact.Global().Overlaps(installed.ServerName) {
		result.ServerName = installed.ServerName
	}
	d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisBackendTLSPolicy, "Read the TLS policy installed by the selected backend transport.", adminapi.ConclusionObserved
	d.Freshness.State = "current"
	d.BackendTLS = result
	d.Provenance.EvidenceReads++
	if !mayObserve {
		result.State = "permission_denied"
		return d
	}
	if pool.Name != "" && (current == nil || health.Dynamic || health.Total != len(health.Members) || len(health.Members) > maxDiagnosisPoolMembers) {
		result.State = "member_scope_unavailable"
		return d
	}
	names := make(map[[sha256.Size]byte]string, len(health.Members)+1)
	addName := func(label string) {
		if label != "" && len(label) <= 261 && !redact.Global().Overlaps(label) {
			names[sha256.Sum256([]byte(label))] = label
		}
	}
	addName(direct)
	for _, member := range health.Members {
		addName(upstream.AttemptLabel(member.Identity))
	}
	records, truncated := evidence.Recent(live.ActivatedAt, time.Now())
	d.Provenance.EvidenceReads++
	// Discard the whole projection rather than carry a stale policy or a
	// previous member's traffic across a concurrent membership publication.
	if current != nil && !current() {
		d.Code, d.Summary, d.Conclusion = adminapi.DiagnosisStaleGeneration, "The pool membership changed during the read.", adminapi.ConclusionUnknown
		d.Freshness.State, d.BackendTLS = "stale", nil
		return d
	}
	result.Truncated = truncated
	for _, record := range records {
		if member := names[record.Member]; member != "" {
			owner := source
			if record.Reflection {
				owner = "reflection"
			}
			result.Observations = append(result.Observations, adminapi.DiagnosisBackendTLSObservation{
				Time: adminapi.Timestamp(record.Ended), Member: member, Outcome: record.Outcome, Source: owner,
			})
		}
	}
	d.Provenance.RecordsRead = len(records)
	if len(result.Observations) > 0 {
		result.State = "observed"
		d.Code, d.Summary = adminapi.DiagnosisBackendTLSObserved, "Read the installed backend policy and recent outcomes from this transport."
	}
	return d
}
