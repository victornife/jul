// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/middleware"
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
		{"cached HTTP success", "recovery_partial", false, func(c *adminapi.DiagnosisChange) { c.RouteCheck.ResponseSource = "" }},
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
				RouteCheck: &adminapi.DiagnosisChangeCheck{Status: 200, ResponseSource: "upstream"}, ControlCheck: &adminapi.DiagnosisChangeCheck{Status: 204, ResponseSource: "upstream"},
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
	live := server.LiveSnapshot{
		Generation: 5, ActivationID: 7, PublishedAt: now.Add(-12 * time.Second),
		PreviousPublication: server.ServingPublication{Generation: 3, ActivationID: 6, At: now.Add(-20 * time.Second)},
	}
	scope := adminapi.DiagnosisScope{RouteID: "api", Host: "example.test:8080", Path: "/api", Method: "GET", Listen: listen}
	ref := adminapi.DiagnosisChangeReferences{PriorRequestID: "before", RouteRequestID: "after", ControlRequestID: "control", ControlRouteID: "other"}
	record := func(id, route, path string, status int, generation uint64, at time.Time) observability.LogEntry {
		return observability.LogEntry{
			RequestID: id, RouteID: route, ServingListener: listen, Method: "GET",
			Host: "example.test", Path: path, Status: status, Generation: generation, Time: at, CompletedAt: at,
		}
	}
	logs := []observability.LogEntry{
		record("before", "api", "/api", 200, 3, now.Add(-13*time.Second)),
		record("after", "api", "/api", 502, 5, now.Add(-5*time.Second)),
		record("control", "other", "/control", 200, 5, now.Add(-4*time.Second)),
	}
	logs[1].Time = now.Add(-11 * time.Second)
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
	logs[0].Generation = 4 // A prepared candidate did not publish.
	if c = read(7); c.PriorCheck != nil || c.RouteCheck == nil {
		t.Fatalf("an allocated but unpublished generation qualified as prior: %+v", c)
	}
	logs[0].Generation = 3
	logs[2].CompletedAt = now.Add(-time.Second)
	if c = read(7); c.ControlCheck != nil || c.RouteCheck == nil {
		t.Fatalf("control completing outside the sample was accepted: %+v", c)
	}
	logs[2].CompletedAt = logs[2].Time
	logs[2].ServingListener = "127.0.0.1:9999"
	if c = read(7); c.ControlCheck != nil || c.RouteCheck == nil {
		t.Fatalf("control from another listener was accepted: %+v", c)
	}
	logs = append(logs, logs[1])
	if c = read(7); c.RouteCheck != nil || c.ControlCheck != nil || c.PriorCheck != nil {
		t.Fatalf("duplicate request reference established a postcondition: %+v", c)
	}
}

func TestChangeResponseSourceRequiresNativeUpstreamEvidence(t *testing.T) {
	const listen = "127.0.0.1:8080"
	live := server.LiveSnapshot{EffectiveConfig: &config.Config{Servers: []config.ServerConfig{{
		Listen: listen, Locations: []config.LocationConfig{
			{RouteID: new("api"), ProxyPass: "http://origin"},
			{RouteID: new("rpc"), GRPCTranscode: &config.GRPCTranscodeConfig{Target: "origin:443"}},
			{RouteID: new("local"), Return: http.StatusOK},
		},
	}}}}
	for _, tc := range []struct {
		name, want string
		entry      observability.LogEntry
	}{
		{"relayed proxy response", "upstream", observability.LogEntry{RouteID: "api", Responder: "origin"}},
		{"cache hit", "", observability.LogEntry{RouteID: "api", Status: http.StatusOK}},
		{"local proxy refusal", "", observability.LogEntry{RouteID: "api", Responder: "origin", UpstreamNotAttempted: "admission"}},
		{"local return", "", observability.LogEntry{RouteID: "local", Status: http.StatusOK}},
		{"gRPC application success", "upstream", observability.LogEntry{RouteID: "rpc", GRPC: middleware.GRPCRequestOutcome{
			Outcome: "application_status", Status: "OK", Backend: "origin:443",
		}}},
		{"gRPC transport failure", "", observability.LogEntry{RouteID: "rpc", GRPC: middleware.GRPCRequestOutcome{
			Outcome: "transport_error", Status: "Internal", Backend: "origin:443",
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.entry.ServingListener = listen
			if got := changeResponseSource(live, tc.entry); got != tc.want {
				t.Fatalf("response source = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDiagnoseChangeDistinguishesStagedSourceFromRestoredRejection(t *testing.T) {
	const previous, candidate = "0000000000000001", "0000000000000002"
	for _, tc := range []struct {
		name, finalDisk, currentDisk, want string
	}{
		{"candidate still on disk", candidate, candidate, "source_only"},
		{"candidate rejected and restored", previous, previous, "not_published"},
		{"staged source subsequently replaced", candidate, previous, "not_published"},
		{"disk unavailable", candidate, "", "not_published"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &adminapi.DiagnosisChange{Original: &adminapi.DiagnosisReload{
				ReceiptAvailable: true, Terminal: true, Persisted: true, DesiredVersion: candidate, PersistedVersion: tc.finalDisk,
			}}
			if tc.currentDisk != "" {
				c.Disk = &adminapi.DiagnosisDisk{SourceVersion: tc.currentDisk}
			}
			d := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{ApplyID: "original"}, Change: c}
			classifyChange(&d, adminapi.DiagnosisChangeReferences{}, false)
			if c.State != tc.want {
				t.Fatalf("got %s, want %s", c.State, tc.want)
			}
		})
	}
}

func TestDiagnoseChangeProjectsOnlyCurrentAuthorizedOwners(t *testing.T) {
	const id, listen = "rl_abcdef123456_4", "127.0.0.1:18081"
	for _, tc := range []struct {
		name                                string
		denied, oversized, wrong, drift     bool
		overBudget, superseded, unpublished bool
	}{
		{name: "current failure and its retained History"},
		{name: "unrelated snapshot metadata", wrong: true},
		{name: "bounded History sidecar", oversized: true},
		{name: "History permission withheld", denied: true},
		{name: "disk replaced between reads", drift: true},
		{name: "serving publication during lookup", superseded: true},
		{name: "combined evidence budget", overBudget: true},
		{name: "rejected candidate restored source", unpublished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg.Servers[0].Locations[2].RouteID = new("api")
			now := time.Now().Add(-time.Second)
			f.logs = []observability.LogEntry{{
				RequestID: "failure", Time: now, CompletedAt: now, Host: "127.0.0.1", Method: http.MethodGet,
				Path: "/rewritten", ClientPath: "/api/", RouteID: "api", ServingListener: listen,
				Status: http.StatusBadGateway, Generation: 1,
			}}
			if tc.overBudget {
				filler := f.logs[0]
				filler.RequestID, filler.ClientPath = "other", strings.Repeat("a", 4096)
				for range diagnose.MaxBytes / len(filler.ClientPath) {
					f.logs = append(f.logs, filler)
				}
			}
			f.bumpOnLog = tc.superseded
			deps := f.deps()
			snapshot := deps.LiveSnapshot
			deps.LiveSnapshot = func() server.LiveSnapshot {
				live := snapshot()
				live.ActivationID = 2
				live.PublishedAt = now.Add(-2 * time.Second)
				live.Listeners = map[string]server.BoundListenerInfo{listen: {}}
				return live
			}
			deps.BootID = func() string { return "abcdef123456" }
			deps.ManagedApplies = NewManagedApplyRegistry(0, 0)
			deps.HTTPTriage = func(uint64, time.Duration) observability.HTTPTriageWindow {
				return observability.HTTPTriageWindow{
					State: "sampled", RouteLabels: true, Start: now.Add(-time.Second), End: now.Add(time.Second),
					Rows: []observability.HTTPTriageRow{{
						Scope:  observability.HTTPTriageScope{Kind: "route", Name: "api", Listener: listen},
						Counts: observability.HTTPTriageCounts{Requests: 1, Affected: 1, Errors: 1},
					}},
				}
			}
			var sourceReads int
			deps.LoadConfig = func() (*config.Config, error) {
				sourceReads++
				if tc.drift && sourceReads > 2 {
					return diskSourceConfig(), nil
				}
				return f.cfg, nil
			}
			s := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 5}, deps)
			meta := HistoryMetadata{ApplyID: id}
			if tc.wrong {
				meta.ApplyID = "rl_abcdef123456_5"
			}
			if tc.oversized || tc.overBudget {
				meta.Actor = strings.Repeat("a", maxChangeHistoryMetadataBytes)
			}
			snapshotID, metaErr, err := s.hist.snapshotWithMeta([]byte("# previous source\n"), &meta)
			if err != nil || metaErr != nil || snapshotID == "" {
				t.Fatalf("create native snapshot: %v, %v", err, metaErr)
			}
			version := server.CanonicalVersion(f.cfg)
			reload := &server.ReloadResult{
				Outcome: server.ReloadAppliedLive, Published: true, Persisted: true, PublicationActivation: 2, ServingVersion: "ev1:gen1",
			}
			desired := version
			if tc.unpublished {
				reload.Outcome, reload.Published, reload.PublicationActivation = server.ReloadNotApplied, false, 0
				desired = server.CanonicalVersion(diskSourceConfig())
			}
			if err := deps.ManagedApplies.Complete(ManagedApplyRecord{
				ID: id, HistorySnapshotID: snapshotID, Operation: ApplyOperationConfigApply,
				Result: ConfigApplyResult{ApplyID: id, Persisted: true, FinalDiskVersion: version, DesiredVersion: desired, Reload: reload},
			}); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if tc.denied {
				ctx = rbac.WithIdentity(ctx, rbac.Identity{Principal: "no-history", Permissions: []rbac.Permission{
					rbac.StatusRead, rbac.DiagnoseDisk, rbac.ObservabilityRead,
				}})
			}
			body := `{"question":"change","route_id":"api","host":"127.0.0.1","path":"/api/","apply_id":"` + id +
				`","change":{"route_request_id":"failure"}}`
			code, d, raw := diagnoseRequest(t, s, body, ctx)
			if code != http.StatusOK {
				t.Fatalf("change response %d: %s", code, raw)
			}
			if tc.superseded {
				if d.Code != adminapi.DiagnosisStaleGeneration || d.Change != nil {
					t.Fatalf("superseded investigation disclosed evidence: %s", raw)
				}
				return
			}
			if tc.overBudget {
				if d.Code != adminapi.DiagnosisLimitReached || d.Change != nil {
					t.Fatalf("over-budget investigation disclosed evidence: %s", raw)
				}
				return
			}
			c := d.Change
			want := "failure_observed_after_publication"
			if tc.unpublished {
				want = "not_published"
			}
			if c == nil || c.State != want || c.Original == nil || c.Original.ApplyID != id ||
				c.RouteCheck == nil || c.RouteCheck.RequestID != "failure" || c.RouteCheck.Status != http.StatusBadGateway {
				t.Fatalf("receipt and exact traffic were not projected independently: %s", raw)
			}
			if tc.drift {
				if c.Disk != nil {
					t.Fatalf("source changed after its comparison: %s", raw)
				}
			} else if c.Disk == nil || c.Disk.SourceVersion != version {
				t.Fatalf("missing canonical source observation: %s", raw)
			}
			if tc.oversized || tc.denied || tc.wrong {
				if c.History != nil {
					t.Fatalf("unverified History reference was disclosed: %s", raw)
				}
			} else if c.History == nil || c.History.SnapshotID != snapshotID || c.History.ApplyID != id {
				t.Fatalf("matching authorized History reference missing: %s", raw)
			}
		})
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

func TestDiagnoseChangeRefusesUnboundRecoveryReferences(t *testing.T) {
	const scope = `{"question":"change","route_id":"api","host":"127.0.0.1","path":"/api/","change":`
	for _, tc := range []struct {
		name, refs, problem string
	}{
		{"rollback without original", `{"recovery_apply_id":"rollback"}`, "distinct operation from apply_id"},
		{"effective version is not source identity", `{"restored_source_version":"ev1:runtime"}`, "canonical source fingerprint"},
		{"affected route as its own control", `{"control_route_id":"api"}`, "distinct stable route"},
		{"control request without current request", `{"control_route_id":"other","control_request_id":"control"}`, "requires a distinct control route and an affected route request"},
		{"historical request without publication", `{"prior_request_id":"before","route_request_id":"after"}`, "exact original publication"},
		{"same request as affected and control", `{"route_request_id":"after","control_route_id":"other","control_request_id":"after"}`, "distinct valid request IDs"},
		{"file restore without boot", `{"prior_activation":2,"restored_activation":3,"restored_source_version":"0000000000000001"}`, "their boot_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, _, raw := diagnoseRequest(t, s, scope+tc.refs+"}", t.Context())
			if status != http.StatusBadRequest || !strings.Contains(raw, tc.problem) || f.logReads.Load() != 0 {
				t.Fatalf("unbound recovery references read traffic or returned the wrong refusal: HTTP %d %s", status, raw)
			}
		})
	}
}
