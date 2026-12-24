// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"jul/internal/adminapi"
	"jul/internal/diagnose"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/router"
	"jul/internal/server"
)

const (
	changeWindowSeconds           = 10
	maxChangeHistoryMetadataBytes = 8 << 10
)

func validateChangeReferences(sc *adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) string {
	if !validTriageRouteID(sc.RouteID) || sc.WindowSec != 0 || sc.RequestID != "" || sc.IntendedTarget != "" || req.SentUnder != nil {
		return "change diagnosis requires a stable route_id and accepts no request reference or custom window"
	}
	if len(sc.ApplyID) > 64 {
		return "apply_id is limited to 64 bytes"
	}
	if req.Change == nil {
		return ""
	}
	ref := *req.Change
	if len(ref.RecoveryApplyID) > 64 || ref.RecoveryApplyID != "" && (sc.ApplyID == "" || sc.ApplyID == ref.RecoveryApplyID) {
		return "recovery_apply_id must identify a distinct operation from apply_id"
	}
	if ref.RestoredSourceVersion != "" && (len(ref.RestoredSourceVersion) != 16 || strings.Trim(ref.RestoredSourceVersion, "0123456789abcdef") != "") {
		return "restored_source_version must be a canonical source fingerprint"
	}
	if ref.ControlRouteID != "" && (!validTriageRouteID(ref.ControlRouteID) || ref.ControlRouteID == sc.RouteID) {
		return "control_route_id must identify a distinct stable route"
	}
	if ref.ControlRequestID != "" && (ref.ControlRouteID == "" || ref.RouteRequestID == "") {
		return "a control request requires a distinct control route and an affected route request"
	}
	if ref.PriorRequestID != "" && (ref.RouteRequestID == "" || sc.ApplyID == "" && ref.PriorActivation == 0) {
		return "prior traffic requires a current route request and an exact original publication"
	}
	seen := make(map[string]bool, 3)
	for _, id := range []string{ref.RouteRequestID, ref.ControlRequestID, ref.PriorRequestID} {
		if id == "" {
			continue
		}
		if seen[id] || !middleware.ValidRequestID(id) || redact.Global().Overlaps(id) {
			return "traffic references must be distinct valid request IDs"
		}
		seen[id] = true
	}
	if redact.Global().Overlaps(sc.ApplyID) || redact.Global().Overlaps(ref.RecoveryApplyID) {
		return "operation references may not contain sensitive values"
	}
	if ref.PriorActivation != 0 || ref.RestoredActivation != 0 {
		if ref.PriorActivation == 0 || ref.RestoredActivation <= ref.PriorActivation ||
			ref.RestoredActivation-ref.PriorActivation != 1 || req.Target == nil || req.Target.BootID == "" ||
			ref.RestoredSourceVersion == "" || sc.ApplyID != "" {
			return "file-owned recovery requires consecutive prior and restored activations, their boot_id, and the expected restored source version"
		}
	}
	return ""
}

func (s *Server) readChangeDiagnosis(ctx context.Context, r *http.Request, live server.LiveSnapshot, d adminapi.Diagnosis, req adminapi.DiagnoseRequest, authorized func() bool) adminapi.Diagnosis {
	mode := s.currentAuthority()
	c := &adminapi.DiagnosisChange{Authority: mode.Mode, ActivationID: live.ActivationID, State: "investigation"}
	d.Change = c
	d.Code, d.Summary = "change.investigation", "Publication, persisted source and sampled behavior are independent observations."
	d.Limitations = []string{
		"The current sampled window cannot establish historical causality or what an earlier generation served.",
		"A publication receipt or matching fingerprint alone does not verify recovery.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{Confirm: "Review the native receipt or disk comparison, then observe fresh traffic on the affected route and a distinct control."}
	ref := adminapi.DiagnosisChangeReferences{}
	if req.Change != nil {
		ref = *req.Change
	}
	if mode.IsFileOwned() && (d.Scope.ApplyID != "" || ref.RecoveryApplyID != "") || !mode.IsFileOwned() && ref.PriorActivation != 0 {
		c.State = "authority_mismatch"
		return d
	}

	native := adminapi.DiagnoseRequest{Target: &d.Target}
	charge := func(p adminapi.DiagnosisProvenance) {
		d.Provenance.EvidenceReads += p.EvidenceReads
		d.Provenance.RecordsRead += p.RecordsRead
		d.Provenance.BytesRead += p.BytesRead
	}
	readReceipt := func(id string) *adminapi.DiagnosisReload {
		if id == "" || ctx.Err() != nil || !authorized() {
			return nil
		}
		result, _, err := s.diagnoseReloadRead(ctx, r, adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: id}, native, &atomic.Int32{})
		if err != nil {
			d.Limitations = append(d.Limitations, "The exact receipt could not be read.")
			return nil
		}
		charge(result.Provenance)
		return result.Reload
	}
	c.Original = readReceipt(d.Scope.ApplyID)
	c.Recovery = readReceipt(ref.RecoveryApplyID)
	if callerHas(r, rbac.DiagnoseDisk) && ctx.Err() == nil && authorized() {
		diskScope := d.Scope
		diskScope.Question = adminapi.DiagnosisQuestionDisk
		in, _, err := s.diagnoseDiskRead(ctx, r, diskScope, native, &atomic.Int32{})
		if err == nil {
			charge(in.Provenance)
			c.Disk = in.Disk
		} else {
			d.Limitations = append(d.Limitations, "The current persisted source comparison could not be read.")
		}
	} else {
		d.Limitations = append(d.Limitations, "The persisted source comparison requires diagnose:disk.")
	}
	if callerHas(r, rbac.HistoryRead) && c.Original != nil && c.Original.ReceiptAvailable &&
		s.deps.ManagedApplies != nil && ctx.Err() == nil && authorized() {
		record, ok := s.deps.ManagedApplies.Get(c.Original.ApplyID)
		d.Provenance.EvidenceReads++
		if ok && record.HistorySnapshotID != "" && s.hist.enabled() {
			meta, err := s.hist.readMeta(record.HistorySnapshotID, func(path string) ([]byte, error) {
				f, err := os.Open(path)
				if err != nil {
					return nil, err
				}
				defer f.Close()
				raw, err := io.ReadAll(io.LimitReader(f, maxChangeHistoryMetadataBytes+1))
				d.Provenance.BytesRead += len(raw)
				if len(raw) > maxChangeHistoryMetadataBytes {
					return nil, errors.New("history metadata exceeds the investigation budget")
				}
				return raw, err
			})
			d.Provenance.EvidenceReads++
			if err == nil && meta != nil && meta.ApplyID == c.Original.ApplyID {
				c.History = &adminapi.DiagnosisHistory{SnapshotID: record.HistorySnapshotID, ApplyID: meta.ApplyID}
				d.Provenance.RecordsRead++
			} else {
				d.Limitations = append(d.Limitations, "No retained History metadata binds a snapshot to this operation.")
			}
		}
	} else if c.Original != nil && c.Original.ReceiptAvailable && !callerHas(r, rbac.HistoryRead) {
		d.Limitations = append(d.Limitations, "History metadata requires history:read.")
	}
	readRoute := func(route string) *adminapi.DiagnosisTriage {
		if route == "" || ctx.Err() != nil || !authorized() {
			return nil
		}
		input := adminapi.Diagnosis{
			Target: d.Target, Scope: adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionTriage, RouteID: route, WindowSec: changeWindowSeconds},
		}
		result := s.readTriage(ctx, live, input, authorized, callerHas(r, rbac.ObservabilityRead))
		charge(result.Provenance)
		return result.Triage
	}
	c.Route = readRoute(d.Scope.RouteID)
	c.Control = readRoute(ref.ControlRouteID)
	if access := requestEvidenceAccess(r, ref.RouteRequestID, live.EffectiveConfig, s.deps.RecentLogs != nil); access == diagnose.ObservationRead &&
		ctx.Err() == nil && authorized() {
		obs := s.readChangeRequests(ctx, live, d.Scope, c, ref)
		charge(adminapi.DiagnosisProvenance{EvidenceReads: 1, RecordsRead: obs.Records, BytesRead: obs.Bytes})
		if obs.State != diagnose.ObservationRead {
			d.Limitations = append(d.Limitations, "The completed traffic read was unavailable or exceeded its evidence budget.")
		}
	} else if ref.RouteRequestID != "" {
		d.Limitations = append(d.Limitations, "Completed traffic requires access records and observability:read.")
	}
	if ref.RestoredSourceVersion != "" && (ref.RouteRequestID != "" || ref.ControlRequestID != "") {
		d.Limitations = append(d.Limitations, "A cached or otherwise unattributed success cannot verify a route's upstream recovery.")
	}
	if c.Disk != nil && c.Disk.SourceVersion != "" && ctx.Err() == nil && authorized() {
		source, err := s.deps.LoadConfig()
		d.Provenance.EvidenceReads++
		if err != nil || server.CanonicalVersion(source) != c.Disk.SourceVersion {
			c.Disk = nil
			d.Limitations = append(d.Limitations, "Persisted source became unavailable or changed during the investigation.")
		}
	}
	if d.Provenance.RecordsRead > 4*diagnose.MaxRecords || d.Provenance.BytesRead > diagnose.MaxBytes {
		d.Change, d.Code, d.Summary = nil, adminapi.DiagnosisLimitReached, "The combined investigation evidence exceeded its budget."
		return d
	}
	if after := s.currentAuthority(); after != mode {
		d.Change, d.Code, d.Summary = nil, adminapi.DiagnosisStaleGeneration, "Authority changed during the investigation."
		d.Freshness.State = "stale"
		return d
	}
	classifyChange(&d, ref, mode.IsFileOwned())
	return d
}

func (s *Server) readChangeRequests(ctx context.Context, live server.LiveSnapshot, scope adminapi.DiagnosisScope, c *adminapi.DiagnosisChange, ref adminapi.DiagnosisChangeReferences) diagnose.Observation {
	type match struct {
		count int
		entry observability.LogEntry
	}
	entries := map[string]match{ref.RouteRequestID: {}}
	for _, id := range []string{ref.ControlRequestID, ref.PriorRequestID} {
		if id != "" {
			entries[id] = match{}
		}
	}
	obs := s.scanDiagnosisTail(ctx, func(e observability.LogEntry) {
		m, ok := entries[e.RequestID]
		if ok {
			m.entry, m.count = e, m.count+1
			entries[e.RequestID] = m
		}
	})
	if obs.State != diagnose.ObservationRead {
		return obs
	}
	sim, _ := s.simulateServing(live, scope)
	key := diagnosisExchangeKey(scope, sim)
	current := entries[ref.RouteRequestID]
	now := time.Now()
	bound := func(id, route, listen string, matchPath bool) (observability.LogEntry, bool) {
		m := entries[id]
		e := m.entry
		path := e.Path
		if e.ClientPath != "" {
			path = e.ClientPath
		}
		ok := m.count == 1 && e.RouteID == route && e.ServingListener != "" &&
			(listen == "" || e.ServingListener == listen) && e.Generation != 0 &&
			key.Inexact == "" && strings.EqualFold(e.Host, key.Host) && e.Method == key.Method &&
			e.TLS == (scope.Scheme == "https") && (!matchPath || path == key.Path) &&
			e.Status >= http.StatusOK && e.Status <= 599 && !e.Time.IsZero() &&
			!e.CompletedAt.IsZero() && !e.CompletedAt.Before(e.Time) && !e.CompletedAt.After(now)
		return e, ok
	}
	check := func(e observability.LogEntry) *adminapi.DiagnosisChangeCheck {
		return &adminapi.DiagnosisChangeCheck{
			Time: adminapi.Timestamp(e.Time), CompletedAt: adminapi.Timestamp(e.CompletedAt),
			RouteID: e.RouteID, RequestID: e.RequestID, Status: e.Status, Generation: e.Generation,
		}
	}
	inWindow := func(e observability.LogEntry, t *adminapi.DiagnosisTriage) bool {
		if live.PublishedAt.IsZero() || e.Generation != live.Generation || e.Time.Before(live.PublishedAt) ||
			!exactChangeWindow(t, live.ActivationID, e.RouteID) {
			return false
		}
		start, startErr := time.Parse(time.RFC3339Nano, t.Window.Start)
		end, endErr := time.Parse(time.RFC3339Nano, t.Window.End)
		return startErr == nil && endErr == nil && e.CompletedAt.After(start) && !e.CompletedAt.After(end)
	}
	if e, ok := bound(ref.RouteRequestID, scope.RouteID, scope.Listen, true); ok && inWindow(e, c.Route) {
		c.RouteCheck = check(e)
		c.RouteCheck.ResponseSource = changeResponseSource(live, e)
	}
	if e, ok := bound(ref.ControlRequestID, ref.ControlRouteID, current.entry.ServingListener, false); ok &&
		c.RouteCheck != nil && inWindow(e, c.Control) {
		c.ControlCheck = check(e)
		c.ControlCheck.ResponseSource = changeResponseSource(live, e)
	}
	previous := live.PreviousPublication
	publicationMatches := c.Original != nil && c.Original.Published && c.Original.PublicationActivation == live.ActivationID ||
		ref.PriorActivation != 0 && ref.PriorActivation == previous.ActivationID && ref.RestoredActivation == live.ActivationID
	if e, ok := bound(ref.PriorRequestID, scope.RouteID, current.entry.ServingListener, true); ok &&
		publicationMatches && c.RouteCheck != nil && !previous.At.IsZero() &&
		e.Generation == previous.Generation && !e.Time.Before(previous.At) && e.CompletedAt.Before(live.PublishedAt) {
		c.PriorCheck = check(e)
	}
	return obs
}

func changeResponseSource(live server.LiveSnapshot, e observability.LogEntry) string {
	si, li, ok := proposalRouteIndex(live.EffectiveConfig, e.RouteID)
	if !ok || live.EffectiveConfig.Servers[si].Listen != e.ServingListener {
		return ""
	}
	loc := live.EffectiveConfig.Servers[si].Locations[li]
	action, err := router.ActionOf(loc)
	if err != nil {
		return ""
	}
	switch {
	case action == router.ActionGRPCTranscode || action == router.ActionProxy && loc.GRPC:
		if e.GRPC.Outcome == "application_status" && e.GRPC.Status == "OK" && e.GRPC.Backend != "" {
			return "upstream"
		}
	case action == router.ActionProxy:
		if e.Responder != "" && e.UpstreamNotAttempted == "" {
			return "upstream"
		}
	}
	return ""
}

func classifyChange(d *adminapi.Diagnosis, ref adminapi.DiagnosisChangeReferences, fileOwned bool) {
	c := d.Change
	if c.Original != nil && c.Original.ReceiptAvailable || c.Disk != nil || c.Route != nil && c.Route.Window != nil {
		d.Conclusion = adminapi.ConclusionObserved
	}
	switch o := c.Original; {
	case d.Scope.ApplyID != "" && (o == nil || !o.ReceiptAvailable):
		c.State = "unknown_operation"
	case o != nil && !o.Terminal:
		c.State = "pending"
	case o != nil && o.TimedOut:
		c.State = "timed_out"
	case changeSourceOnly(o, c.Disk):
		c.State = "source_only"
	case o != nil && !o.Published:
		c.State = "not_published"
	case o != nil && (o.ServingRelation != "current" || o.PublicationActivation != c.ActivationID):
		c.State = "superseded"
	case o != nil && exactChangeWindow(c.Route, c.ActivationID, d.Scope.RouteID) &&
		c.Route.Window.Impact.Affected != 0:
		c.State = "failure_observed_after_publication"
		d.Summary = "The exact publication is current and its scoped sample contains failures. This does not attribute the failures to the change."
	}
	if ref.RestoredSourceVersion == "" && ref.RecoveryApplyID == "" {
		return
	}
	c.State = "recovery_unknown"
	if fileOwned {
		if ref.PriorActivation == 0 || c.ActivationID < ref.RestoredActivation {
			if c.Disk != nil && c.Disk.SourceVersion == ref.RestoredSourceVersion {
				c.State = "source_only"
			}
			return
		}
		if c.ActivationID != ref.RestoredActivation {
			c.State = "recovery_superseded"
			return
		}
	} else {
		r := c.Recovery
		if r != nil && r.ReceiptAvailable && !r.Terminal {
			c.State = "recovery_pending"
			return
		}
		if r != nil && r.ReceiptAvailable && r.TimedOut {
			c.State = "recovery_timed_out"
			return
		}
		if changeSourceOnly(r, c.Disk) {
			c.State = "source_only"
			return
		}
		if r != nil && r.ReceiptAvailable && r.Published && r.PublicationActivation != 0 &&
			r.PublicationActivation < c.ActivationID {
			c.State = "recovery_superseded"
			return
		}
		if r == nil || !r.ReceiptAvailable || !r.Terminal || r.TimedOut || !r.Published ||
			r.Operation != string(ApplyOperationRollback) || r.ServingRelation != "current" ||
			r.PublicationActivation == 0 || r.PublicationActivation != c.ActivationID ||
			c.Original == nil || !c.Original.ReceiptAvailable || !c.Original.Terminal ||
			!c.Original.Published || c.Original.PublicationActivation == 0 ||
			c.Original.PublicationActivation >= r.PublicationActivation {
			return
		}
		if r.Outcome != adminapi.ReloadOutcome(server.ReloadAppliedLive) {
			c.State = "recovery_partial"
			return
		}
	}
	if c.Disk == nil || ref.RestoredSourceVersion == "" || c.Disk.SourceVersion != ref.RestoredSourceVersion ||
		c.Disk.ServingBaseVersion != ref.RestoredSourceVersion || c.Disk.Relation != "route_equivalent" ||
		c.Disk.ServingSelection == nil || c.Disk.ServingSelection.RouteID != d.Scope.RouteID {
		c.State = "recovery_partial"
		return
	}
	if !exactChangeWindow(c.Route, c.ActivationID, d.Scope.RouteID) || !exactChangeWindow(c.Control, c.ActivationID, ref.ControlRouteID) ||
		c.Route.Window.Start != c.Control.Window.Start || c.Route.Window.End != c.Control.Window.End ||
		c.Route.Window.Impact.Affected != 0 || c.Control.Window.Impact.Affected != 0 ||
		!healthyChangeCheck(c.RouteCheck) || !healthyChangeCheck(c.ControlCheck) {
		c.State = "recovery_partial"
		return
	}
	c.State, d.Code, d.Conclusion = "recovery_verified", "change.recovery_verified", adminapi.ConclusionObserved
	d.Summary = "The intended source is serving on a later activation. Fresh observations recorded successful upstream responses without classified failures in their shared sample window."
}

func changeSourceOnly(r *adminapi.DiagnosisReload, disk *adminapi.DiagnosisDisk) bool {
	// Persisted records a write, not whether that write survived restoration.
	return r != nil && r.ReceiptAvailable && r.Persisted && !r.Published &&
		r.DesiredVersion != "" && r.PersistedVersion == r.DesiredVersion &&
		disk != nil && disk.SourceVersion == r.DesiredVersion
}

func healthyChangeCheck(c *adminapi.DiagnosisChangeCheck) bool {
	return c != nil && c.ResponseSource == "upstream" && c.Status >= http.StatusOK && c.Status < http.StatusMultipleChoices
}

func exactChangeWindow(t *adminapi.DiagnosisTriage, activation uint64, route string) bool {
	return t != nil && t.Scope.Kind == "route" && t.Scope.Name == route && t.ActivationID == activation &&
		t.Window != nil && t.Window.Impact.Requests > 0
}
