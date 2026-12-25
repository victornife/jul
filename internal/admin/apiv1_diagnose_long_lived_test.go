// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/buildcaps"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

func TestLongLivedDiagnosisCredentialExpiry(t *testing.T) {
	for _, question := range []string{adminapi.DiagnosisQuestionStream, adminapi.DiagnosisQuestionGRPCStream} {
		t.Run(question, func(t *testing.T) { testNativeDiagnosisCredentialExpiry(t, question) })
	}
}

func TestLongLivedDiagnosisOIDCLogoutDuringDisclosure(t *testing.T) {
	for _, question := range []string{adminapi.DiagnosisQuestionStream, adminapi.DiagnosisQuestionGRPCStream} {
		t.Run(question, func(t *testing.T) {
			testOIDCAdminFlowRBACReloadAndAudit(t, question, `{"question":"`+question+`"}`)
		})
	}
}

func TestDiagnoseGRPCReportsCurrentWithdrawalSeparatelyFromOldCalls(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.BuildCapabilities = func() buildcaps.Flags { return buildcaps.Flags{GRPC: true} }
	route := "withdrawn-route"
	cfg := &f.cfg.Servers[0]
	cfg.Locations[0].GRPC, cfg.Locations[0].Withdrawn = true, true
	cfg.Locations[0].RouteID = &route
	f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{Listen: cfg.Listen, H2C: true})
	store := streamevidence.New()
	live := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.NativeGRPC, snap.ActivationID = store, 4
		snap.Listeners = map[string]server.BoundListenerInfo{cfg.Listen: {}}
		return snap
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	read := func() adminapi.Diagnosis {
		t.Helper()
		_, d, _ := diagnoseRequest(t, s, `{"question":"grpc_stream","route_id":"withdrawn-route"}`, t.Context())
		return d
	}
	if d := read(); d.Code != "stream.route_withdrawn" || len(d.LongLived.Installed) != 1 || !d.LongLived.Installed[0].Withdrawn {
		t.Fatalf("withdrawn route reported quiet: %+v", d)
	}
	old := store.Start(streamevidence.Record{
		Scope:      streamevidence.Scope{Protocol: "grpc", Listen: cfg.Listen, Route: route},
		Activation: 3, Generation: 1,
	}, true)
	old.Finish("upstream_headers", "upstream_status", "")
	if d := read(); d.Code != "stream.route_withdrawn" || len(d.LongLived.Population) != 1 ||
		d.LongLived.Population[0].Freshness != "superseded" {
		t.Fatalf("old call masked current withdrawal: %+v", d)
	}
}

func TestDiagnoseNativeL4KeepsScopesSeparateAndDropsRevokedRead(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.BuildCapabilities = func() buildcaps.Flags { return buildcaps.Flags{StreamProxy: true} }
	first := streamevidence.Scope{Protocol: "tcp", Listen: "127.0.0.1:16000", Route: "tcp-first", Pool: "edge:read"}
	second := streamevidence.Scope{Protocol: "tcp", Listen: "127.0.0.1:16001", Route: "tcp-second", Pool: "second"}
	var s *Server
	var revoke bool
	live := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.ActivationID = 4
		return snap
	}
	deps.TryPinStreamPublication = func(uint64) func() { return func() {} }
	deps.ReadStreamEvidence = func(streamevidence.Scope) streamevidence.Inventory {
		if revoke {
			s.authState.Store(deriveAuthSnapshot(config.AdminConfig{Enabled: true}, nil, "revoked"))
		}
		return streamevidence.Inventory{Activation: 2, Publication: streamevidence.Publication{InstalledUnder: 4}, Snapshot: streamevidence.Snapshot{Records: []streamevidence.Record{
			{Scope: first, Activation: 2, Ended: time.Now(), Stage: "upstream_admission", Outcome: "admission_refused"},
			{Scope: second, Activation: 2, Ended: time.Now(), Stage: "upstream_admission", Outcome: "admission_refused"},
		}}, Installed: []streamevidence.Installed{
			{Scope: first, OccupancyKnown: true, Active: 1, PoolStateKnown: true, Members: 1, PoolActive: 1, PoolCap: 1},
			{Scope: second, OccupancyKnown: true, Active: 1},
		}}
	}
	s = newTestServer(t, config.AdminConfig{}, deps)
	const req = `{"question":"stream","transport":"tcp"}`
	_, observed, _ := diagnoseRequest(t, s, req, t.Context())
	l := observed.LongLived
	if l == nil || l.State != "observed" || len(l.Population) != 2 || l.Population[0].Scope.Pool != first.Pool ||
		l.Population[1].Scope.Pool != "second" || l.Installed[0].PoolState.Active != 1 ||
		!strings.Contains(observed.NextCheck.Confirm, "admission occupancy") {
		t.Fatalf("native populations or operator hint were conflated: %+v", observed)
	}
	selector, err := json.Marshal(adminapi.DiagnoseRequest{Question: "stream", Pool: l.Installed[0].Pool})
	if err != nil {
		t.Fatal(err)
	}
	code, selected, raw := diagnoseRequest(t, s, string(selector), t.Context())
	if code != http.StatusOK || selected.Scope.Pool != first.Pool || selected.LongLived == nil {
		t.Fatalf("discovered pool did not round-trip: %d %s", code, raw)
	}
	revoke = true
	_, denied, raw := diagnoseRequest(t, s, req, t.Context())
	if denied.Code != adminapi.DiagnosisPermissionDenied || denied.LongLived != nil || strings.Contains(raw, "tcp-first") {
		t.Fatalf("read was disclosed after revocation: %s", raw)
	}
}

func TestDiagnoseNativeL4ReportsMissingEvidenceAtCapacity(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.BuildCapabilities = func() buildcaps.Flags { return buildcaps.Flags{StreamProxy: true} }
	live := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.ActivationID = 4
		return snap
	}
	store := streamevidence.New()
	selected := streamevidence.Scope{Protocol: "tcp", Pool: "_stream:edge"}
	other := streamevidence.Scope{Protocol: "tcp", Pool: "other"}
	now := time.Now
	deps.TryPinStreamPublication = func(uint64) func() { return func() {} }
	deps.ReadStreamEvidence = func(scope streamevidence.Scope) streamevidence.Inventory {
		return streamevidence.Inventory{
			Activation: 2, Publication: streamevidence.Publication{InstalledUnder: 4},
			Installed: []streamevidence.Installed{{Scope: selected}},
			Snapshot:  store.Read(scope, "", now()),
		}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	read := func() adminapi.Diagnosis {
		t.Helper()
		status, d, raw := diagnoseRequest(t, s, `{"question":"stream","transport":"tcp","pool":"_stream:edge"}`, t.Context())
		if status != http.StatusOK || d.LongLived == nil || len(d.LongLived.Installed) != 1 {
			t.Fatalf("unexpected diagnosis: HTTP %d %s", status, raw)
		}
		return d
	}
	assertUnknown := func(d adminapi.Diagnosis, limitation string) {
		t.Helper()
		if d.LongLived.State != "unverified" || d.Code != adminapi.DiagnosisObservationUnavailable ||
			d.Conclusion != adminapi.ConclusionUnknown || d.Freshness.State != "unknown" ||
			len(d.LongLived.Population) != 0 || !strings.Contains(strings.Join(d.Limitations, "\n"), limitation) {
			t.Fatalf("missing capacity uncertainty: %+v", d)
		}
	}

	if d := read(); d.LongLived.State != "quiet" {
		t.Fatalf("empty store with no capacity loss: %+v", d)
	}
	for range streamevidence.Capacity {
		store.Start(streamevidence.Record{Scope: other}, false)
	}
	omitted := store.Start(streamevidence.Record{Scope: selected, Activation: 2}, false)
	assertUnknown(read(), "omitted active units at capacity")
	omitted.Finish("relay", "peer_read_eof", "")
	if d := read(); d.LongLived.State != "observed" || len(d.LongLived.Population) != 1 {
		t.Fatalf("omitted active work not observable on completion: %+v", d)
	}
	for range streamevidence.Capacity {
		store.Note(streamevidence.Record{Scope: other})
	}
	assertUnknown(read(), "overwrote terminal observations within the retention window")
	now = func() time.Time { return time.Now().Add(2 * streamevidence.Window) }
	if d := read(); d.LongLived.State != "quiet" || !d.LongLived.RecentRingWrapped {
		t.Fatalf("historical wrap limits a newer retention window: %+v", d)
	}
}

func TestDiagnoseNativeLongLivedCapabilitiesAndDenial(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	var caps buildcaps.Flags
	live := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.ActivationID = 4
		return snap
	}
	deps.TryPinStreamPublication = func(uint64) func() { return func() {} }
	deps.BuildCapabilities = func() buildcaps.Flags { return caps }
	reads := 0
	deps.ReadStreamEvidence = func(streamevidence.Scope) streamevidence.Inventory {
		reads++
		return streamevidence.Inventory{Activation: 1, Publication: streamevidence.Publication{InstalledUnder: 4}}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{
		Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead},
	})
	for _, question := range []string{"grpc_stream", "stream"} {
		body := `{"question":"` + question + `"}`
		_, d, _ := diagnoseRequest(t, s, body, statusOnly)
		if d.Code != adminapi.DiagnosisPermissionDenied || d.LongLived != nil || reads != 0 {
			t.Fatalf("denied %s leaked evidence: %+v", question, d)
		}
		_, d, _ = diagnoseRequest(t, s, body, t.Context())
		if d.Code != "stream.capability_unavailable" || d.LongLived == nil || d.LongLived.State != "unsupported" || reads != 0 {
			t.Fatalf("missing capability not isolated: %+v", d)
		}
	}
	caps.GRPC = true
	_, d, _ := diagnoseRequest(t, s, `{"question":"stream","transport":"udp"}`, t.Context())
	if d.Code != "stream.capability_unavailable" || reads != 0 {
		t.Fatal("gRPC-only build used L4 evidence")
	}
	caps.GRPC, caps.StreamProxy = false, true
	_, d, _ = diagnoseRequest(t, s, `{"question":"grpc_stream"}`, t.Context())
	if d.Code != "stream.capability_unavailable" || reads != 0 {
		t.Fatal("L4-only build used gRPC evidence")
	}
	_, d, _ = diagnoseRequest(t, s, `{"question":"stream","target":{"boot_id":"wrong"}}`, t.Context())
	if d.Code != adminapi.DiagnosisTargetMismatch || reads != 0 {
		t.Fatal("wrong target did not fence the owner read")
	}
	_, d, _ = diagnoseRequest(t, s, `{"question":"stream","transport":"udp"}`, t.Context())
	if d.Code != "stream.not_installed" || d.LongLived.State != "uninstalled" || reads != 1 {
		t.Fatalf("expected one independently scoped native read: %+v", d)
	}
	for _, body := range []string{
		`{"question":"stream","transport":"http"}`,
		`{"question":"stream","stream_ref":"gs_0123456789abcdef_1"}`,
		`{"question":"grpc_stream","request_id":"caller-id"}`,
		`{"question":"grpc_stream","stream_ref":"gs_0123456789abcdef_01"}`,
		`{"question":"triage","transport":"udp"}`,
	} {
		if code, _, raw := diagnoseRequest(t, s, body, t.Context()); code != http.StatusBadRequest {
			t.Fatalf("invalid scope returned %d: %s", code, raw)
		}
	}
}

func TestDiagnoseNativeGRPCExactProvenanceAndRecovery(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	store := streamevidence.New()
	deps.BuildCapabilities = func() buildcaps.Flags { return buildcaps.Flags{GRPC: true} }
	cfg := &f.cfg.Servers[0]
	cfg.Locations[0].GRPC = true
	cfg.Locations[0].ProxyPass = "http://native-pool"
	f.cfg.Upstreams = []config.UpstreamConfig{{Name: "native-pool"}}
	routeID := "native-example"
	cfg.Locations[0].RouteID = &routeID
	f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{Listen: cfg.Listen, H2C: true})
	poolCurrent := true
	deps.PoolHealth = func(generation uint64, key upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		if generation != 1 || key.Name != "native-pool" || key.Scheme != "http" {
			return upstream.PoolHealth{}, false, func() bool { return false }
		}
		return upstream.PoolHealth{Total: 2, ActiveRequests: 1, MaxActiveRequests: 2}, true, func() bool { return poolCurrent }
	}
	live := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.NativeGRPC, snap.ActivationID = store, 4
		snap.Listeners = map[string]server.BoundListenerInfo{cfg.Listen: {}}
		return snap
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	old := store.Start(streamevidence.Record{
		Scope:      streamevidence.Scope{Protocol: "grpc", Listen: cfg.Listen, Route: routeID, Scheme: "http"},
		Activation: 3, Generation: 1, Stage: "upstream_headers", Dispatched: true, Headers: true,
	}, true)
	old.Progress(false, 1)
	read := func(t *testing.T, ref, route string) adminapi.Diagnosis {
		t.Helper()
		request, _ := json.Marshal(adminapi.DiagnoseRequest{Question: "grpc_stream", StreamRef: ref, RouteID: route})
		_, d, raw := diagnoseRequest(t, s, string(request), t.Context())
		if strings.Contains(raw, "access_log.tail") {
			t.Fatal("native answer consulted legacy access evidence")
		}
		return d
	}
	if d := read(t, old.Reference(), routeID); d.Code != adminapi.DiagnosisStaleGeneration ||
		d.LongLived.Exact.Down != 1 || d.LongLived.Exact.Activation != 3 || d.LongLived.Activation != 4 || len(d.LongLived.Installed) != 1 {
		t.Fatalf("old stream incorrectly rebound: %+v", d)
	}
	unbound := store.Start(streamevidence.Record{Scope: streamevidence.Scope{Protocol: "grpc", Listen: cfg.Listen, Route: routeID}}, true)
	if d := read(t, unbound.Reference(), routeID); d.Code != adminapi.DiagnosisObservationUnavailable ||
		d.LongLived.Exact.Freshness != "unknown" || d.Freshness.State != "unknown" {
		t.Fatalf("unknown native provenance reported current: %+v", d)
	}
	if d := read(t, old.Reference(), "different-route"); d.Code != adminapi.DiagnosisObservationUnavailable || d.LongLived.Exact != nil {
		t.Fatalf("different route leaked exact evidence: %+v", d)
	}
	foreign := streamevidence.New().Start(streamevidence.Record{}, true)
	if d := read(t, foreign.Reference(), routeID); d.Code != adminapi.DiagnosisStaleGeneration || d.LongLived.Exact != nil {
		t.Fatalf("foreign boot leaked exact evidence: %+v", d)
	}
	for _, tc := range []struct {
		outcome, stage, status, hint string
		dispatched                   bool
	}{
		{"admission_refused", "route_admission", "", "admission and eligibility", false},
		{"admission_retired", "route_admission", "", "retired waiter did not dispatch", false},
		{"local_dispatch_failure", "upstream_dispatch", "", "resource pressure", true},
		{"local_context_canceled", "upstream_headers", "", "local context observation", true},
		{"local_context_deadline", "upstream_headers", "", "local context observation", true},
		{"local_request_body_limit", "request_body_limit", "", "client_max_body_size", false},
		{"route_withdrawn", "upstream_headers", "", "route's withdrawal", true},
		{"upstream_transport_failure", "upstream_dispatch", "", "backend_tls", true},
		{"upstream_status", "upstream_headers", "Unavailable", "recorded application status", true},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			call := store.Start(streamevidence.Record{
				Scope:      streamevidence.Scope{Protocol: "grpc", Listen: cfg.Listen, Route: routeID, Pool: "native-pool", Scheme: "http"},
				Activation: 4, Generation: 1, Status: tc.status, Dispatched: tc.dispatched,
			}, true)
			call.Finish(tc.stage, tc.outcome, "")
			d := read(t, call.Reference(), routeID)
			if d.LongLived == nil {
				t.Fatalf("missing native terminal evidence: %+v", d)
			}
			exact := d.LongLived.Exact
			if d.Code != streamObserved || exact == nil || exact.Freshness != "current" || exact.Phase != "terminal" ||
				exact.Outcome != tc.outcome || exact.Stage != tc.stage || exact.Dispatched != tc.dispatched ||
				exact.Status != tc.status || exact.EndedAt == "" ||
				!strings.Contains(d.NextCheck.Confirm, tc.hint) || !strings.Contains(d.NextCheck.Confirm, "healthy control") {
				t.Fatalf("lost native terminal attribution or follow-up: %+v", d)
			}
			if tc.outcome == "admission_refused" {
				native := d.NextCheck.Jul[len(d.NextCheck.Jul)-1]
				if native.CLI != "jul diagnose --question upstream --pool native-pool --pool-scheme http --json" ||
					native.Permission != "status:read" {
					t.Fatalf("pool handoff is not scoped and authorized: %+v", native)
				}
			}
		})
	}
	t.Run("pool occupancy requires the current pool owner", func(t *testing.T) {
		readPool := func() *adminapi.DiagnosisStreamPoolState {
			t.Helper()
			_, d, raw := diagnoseRequest(t, s, `{"question":"grpc_stream","pool":"native-pool","pool_scheme":"http"}`, t.Context())
			if d.LongLived == nil || len(d.LongLived.Installed) != 1 || d.LongLived.Installed[0].RouteID != routeID {
				t.Fatal(raw)
			}
			return d.LongLived.Installed[0].PoolState
		}
		if p := readPool(); p == nil || p.Active != 1 || p.Cap != 2 || p.Members != 2 {
			t.Fatalf("native pool occupancy unavailable: %+v", p)
		}
		poolCurrent = false
		if p := readPool(); p != nil {
			t.Fatalf("superseded pool occupancy was disclosed: %+v", p)
		}
	})
}

func TestDiagnoseNativeL4FencesOwnerInstallation(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	live := deps.LiveSnapshot
	var httpActivation, revision atomic.Uint64
	httpActivation.Store(10)
	revision.Store(1)
	deps.LiveSnapshot = func() server.LiveSnapshot {
		snap := live()
		snap.ActivationID = httpActivation.Load()
		return snap
	}
	deps.BuildCapabilities = func() buildcaps.Flags { return buildcaps.Flags{StreamProxy: true} }
	old := streamevidence.Scope{Listen: "old", Protocol: "tcp"}
	inventory := streamevidence.Inventory{Activation: 5,
		Publication: streamevidence.Publication{Revision: 1, AttemptedUnder: 10, InstalledUnder: 10},
		Installed:   []streamevidence.Installed{{Scope: old}},
		Snapshot: streamevidence.Snapshot{Records: []streamevidence.Record{
			{Scope: old, Activation: 5, DecisionUncertain: true, Stage: "backend_dial"},
		}},
	}
	deps.ReadStreamEvidence = func(streamevidence.Scope) streamevidence.Inventory { return inventory }
	deps.TryPinStreamPublication = func(readRevision uint64) func() {
		if readRevision != revision.Load() {
			return nil
		}
		return func() {}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	read := func() adminapi.Diagnosis {
		t.Helper()
		_, d, _ := diagnoseRequest(t, s, `{"question":"stream","transport":"tcp"}`, t.Context())
		return d
	}
	if d := read(); d.LongLived.State != "observed" || len(d.LongLived.Installed) != 1 {
		t.Fatalf("initial L4 result unbound: %+v", d)
	}
	httpActivation.Store(11)
	for _, want := range []string{"pending", "degraded"} {
		if want == "degraded" {
			inventory.Publication.AttemptedUnder, inventory.Publication.Failed = 11, true
			inventory.Publication.Revision = revision.Add(1)
		}
		d := read()
		l := d.LongLived
		if l.State != want || len(l.Installed) != 0 || d.Freshness.State != "stale" ||
			l.Population[0].Freshness != "superseded" || l.Population[0].Activation != 5 ||
			l.Population[0].DecisionProvenance != "unknown" {
			t.Fatalf("previous inventory misrepresented during %s: %+v", want, d)
		}
	}
	revision.Add(1) // an owner commit after inventory but before disclosure
	if d := read(); d.Code != adminapi.DiagnosisStaleGeneration || d.LongLived != nil {
		t.Fatalf("a superseded L4 read was disclosed: %+v", d)
	}
}
