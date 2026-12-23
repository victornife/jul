// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
)

func changeFixtureWindow(route string, activation uint64, start time.Time) *adminapi.DiagnosisTriage {
	return &adminapi.DiagnosisTriage{
		Scope: adminapi.DiagnosisTriageScope{Kind: "route", Name: route}, ActivationID: activation,
		Window: &adminapi.DiagnosisTriageWindow{
			Start: adminapi.Timestamp(start), End: adminapi.Timestamp(start.Add(8 * time.Second)),
			Impact: adminapi.DiagnosisTriageImpact{Requests: 1},
		},
	}
}

func TestDiagnoseChangeRequiresExactCurrentRecovery(t *testing.T) {
	const source = "0000000000000001"
	at := time.Now().Add(-10 * time.Second)
	for _, tc := range []struct {
		name, want string
		file       bool
		change     func(*adminapi.DiagnosisChange)
	}{
		{"managed rollback and fresh control", "recovery_verified", false, nil},
		{"file restore and fresh control", "recovery_verified", true, nil},
		{"fingerprint repeated after competing file reload", "recovery_superseded", true, func(c *adminapi.DiagnosisChange) { c.ActivationID++ }},
		{"source restored before being published", "source_only", true, func(c *adminapi.DiagnosisChange) { c.ActivationID-- }},
		{"rollback pending", "recovery_pending", false, func(c *adminapi.DiagnosisChange) { c.Recovery.Terminal = false }},
		{"rollback timed out", "recovery_timed_out", false, func(c *adminapi.DiagnosisChange) { c.Recovery.TimedOut = true }},
		{"rollback superseded", "recovery_superseded", false, func(c *adminapi.DiagnosisChange) { c.ActivationID++ }},
		{"unrelated apply", "recovery_unknown", false, func(c *adminapi.DiagnosisChange) { c.Recovery.Operation = "apply" }},
		{"serving fingerprint disagrees", "recovery_partial", false, func(c *adminapi.DiagnosisChange) { c.Disk.ServingBaseVersion = "0000000000000002" }},
		{"control missing", "recovery_partial", false, func(c *adminapi.DiagnosisChange) { c.ControlCheck = nil }},
		{"control not healthy", "recovery_partial", false, func(c *adminapi.DiagnosisChange) { c.ControlCheck.Status = 503 }},
		{"aggregate has contrary evidence", "recovery_partial", false, func(c *adminapi.DiagnosisChange) { c.Route.Window.Impact.Affected = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := adminapi.DiagnosisChangeReferences{RestoredSourceVersion: source, ControlRouteID: "control"}
			c := &adminapi.DiagnosisChange{
				ActivationID: 3,
				Disk: &adminapi.DiagnosisDisk{
					Relation: "route_equivalent", SourceVersion: source, ServingBaseVersion: source,
					ServingSelection: &adminapi.DiagnosisSelection{RouteID: "api"},
				},
				Route: changeFixtureWindow("api", 3, at), Control: changeFixtureWindow("control", 3, at),
				RouteCheck: &adminapi.DiagnosisChangeCheck{Status: 200}, ControlCheck: &adminapi.DiagnosisChangeCheck{Status: 204},
			}
			d := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{RouteID: "api"}, Change: c}
			if tc.file {
				ref.PriorActivation, ref.RestoredActivation = 2, 3
			} else {
				d.Scope.ApplyID, ref.RecoveryApplyID = "original", "rollback"
				c.Original = &adminapi.DiagnosisReload{ReceiptAvailable: true, Terminal: true, Published: true, PublicationActivation: 2}
				c.Recovery = &adminapi.DiagnosisReload{
					ReceiptAvailable: true, Terminal: true, Published: true, PublicationActivation: 3, ServingRelation: "current",
					Outcome: adminapi.ReloadOutcome(server.ReloadAppliedLive), Operation: string(ApplyOperationRollback),
				}
			}
			if tc.change != nil {
				tc.change(c)
			}
			classifyChange(&d, ref, tc.file)
			if c.State != tc.want || (d.Code == "change.recovery_verified") != (tc.want == "recovery_verified") {
				t.Fatalf("got %s (%s), want %s", c.State, d.Code, tc.want)
			}
		})
	}
}

func TestDiagnoseChangeBindsComparableRequestsWithOneTailRead(t *testing.T) {
	const listen = "127.0.0.1:8080"
	now := time.Now()
	live := server.LiveSnapshot{Generation: 5, ActivationID: 7, ActivatedAt: now.Add(-12 * time.Second)}
	scope := adminapi.DiagnosisScope{RouteID: "api", Host: "example.test:8080", Path: "/api", Method: "GET", Listen: listen}
	ref := adminapi.DiagnosisChangeReferences{PriorRequestID: "before", RouteRequestID: "after", ControlRequestID: "control", ControlRouteID: "other"}
	record := func(id, route, path string, status int, generation uint64, at time.Time) observability.LogEntry {
		return observability.LogEntry{
			RequestID: id, RouteID: route, ServingListener: listen, Method: "GET",
			Host: "example.test", Path: path, Status: status, Generation: generation, Time: at,
		}
	}
	logs := []observability.LogEntry{
		record("before", "api", "/api", 200, 4, now.Add(-13*time.Second)),
		record("after", "api", "/api", 502, 5, now.Add(-5*time.Second)),
		record("control", "other", "/control", 200, 5, now.Add(-4*time.Second)),
	}
	reads := 0
	s := newTestServer(t, config.AdminConfig{}, Deps{RecentLogs: func(_ int) []observability.LogEntry {
		reads++
		return logs
	}})
	read := func(originalActivation uint64) *adminapi.DiagnosisChange {
		c := &adminapi.DiagnosisChange{
			Original: &adminapi.DiagnosisReload{Published: true, PublicationActivation: originalActivation},
			Route:    changeFixtureWindow("api", 7, now.Add(-10*time.Second)), Control: changeFixtureWindow("other", 7, now.Add(-10*time.Second)),
		}
		_ = s.readChangeRequests(t.Context(), live, scope, c, ref)
		return c
	}
	c := read(7)
	if reads != 1 || c.PriorCheck == nil || c.PriorCheck.Status != 200 || c.RouteCheck == nil ||
		c.RouteCheck.Status != 502 || c.ControlCheck == nil || c.ControlCheck.Status != 200 {
		t.Fatalf("did not bind comparable native traffic: %+v (reads %d)", c, reads)
	}
	if c = read(6); c.PriorCheck != nil || c.RouteCheck == nil {
		t.Fatalf("historical receipt authorized a before/after comparison: %+v", c)
	}
	logs[2].ServingListener = "127.0.0.1:9999"
	if c = read(7); c.ControlCheck != nil || c.RouteCheck == nil {
		t.Fatalf("control from another listener was accepted: %+v", c)
	}
	logs = append(logs, logs[1])
	if c = read(7); c.RouteCheck != nil || c.ControlCheck != nil || c.PriorCheck != nil {
		t.Fatalf("duplicate request reference established a postcondition: %+v", c)
	}
}

func TestDiagnoseChangeGuardsDeniedAndDifferentBoot(t *testing.T) {
	f := newDiagnoseFixture()
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	const input = `{"question":"change","route_id":"api","host":"127.0.0.1","path":"/api/","change":{"route_request_id":"post-reload"}}`
	status := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead}})
	code, d, _ := diagnoseRequest(t, s, input, status)
	if code != http.StatusOK || d.Change == nil || d.Change.Disk != nil || d.Change.RouteCheck != nil || f.logReads.Load() != 0 {
		t.Fatalf("change read crossed an evidence owner grant: %+v", d)
	}
	_, d, _ = diagnoseRequest(t, s, `{"question":"change","route_id":"api","host":"127.0.0.1","path":"/api/","target":{"boot_id":"old-boot"}}`, t.Context())
	if d.Code != adminapi.DiagnosisTargetMismatch || d.Change != nil || d.Provenance.EvidenceReads != 0 {
		t.Fatalf("different boot disclosed current evidence: %+v", d)
	}
}
