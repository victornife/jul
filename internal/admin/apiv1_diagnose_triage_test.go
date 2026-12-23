// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestTriageRejectsIncompatibleSelectors(t *testing.T) {
	for _, req := range []adminapi.DiagnoseRequest{
		{Question: "route", RouteID: "api"},
		{Question: "triage", RouteID: "_unidentified"},
		{Question: "triage", RouteID: "api", Pool: "origin"},
		{Question: "triage", Pool: "origin:8443"},
		{Question: "triage", Listen: "127.0.0.1:8443/path"},
		{Question: "triage", PoolScheme: "https"},
		{Question: "triage", Pool: "origin", PoolScheme: "tcp"},
		{Question: "triage", WindowSec: 7},
		{Question: "triage", WindowSec: 65},
		{Question: "triage", RequestID: "client-hint"},
		{Question: "triage", SentUnder: &adminapi.DiagnosisTarget{BootID: "boot"}},
	} {
		if _, msg := normalizeDiagnoseScope(req); msg == "" {
			t.Errorf("accepted %+v", req)
		}
	}
}

func TestTriageRanksOnlyAuthorizedScopeAndFallsBackWhenSeriesAreAbsent(t *testing.T) {
	const listen, other = "127.0.0.1:8080", "127.0.0.1:9090"
	start := time.Now().Add(-10 * time.Second)
	live := server.LiveSnapshot{
		Generation: 1, ActivatedAt: start.Add(-time.Second),
		Listeners: map[string]server.BoundListenerInfo{listen: {}, other: {}},
		EffectiveConfig: &config.Config{
			Upstreams: []config.UpstreamConfig{{Name: "origin"}},
			Servers: []config.ServerConfig{{Listen: listen, Locations: []config.LocationConfig{
				{RouteID: new("api"), ProxyPass: "http://origin"},
				{RouteID: new("direct"), ProxyPass: "http://direct.example"},
			}}},
		},
	}
	row := func(kind, name, listener string, impacted uint64, failure middleware.HTTPOutcome) observability.HTTPTriageRow {
		return observability.HTTPTriageRow{
			Scope:  observability.HTTPTriageScope{Kind: kind, Name: name, Listener: listener},
			Counts: observability.HTTPTriageCounts{Requests: impacted, Affected: impacted, LastFailure: failure},
		}
	}
	window := observability.HTTPTriageWindow{State: "sampled", RouteLabels: true, Start: start, End: start.Add(5 * time.Second)}
	deps := Deps{
		PoolHealth: func(_ uint64, key upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
			if key.Name != "origin" || key.Scheme != "http" {
				t.Errorf("scope read an unrelated pool: %+v", key)
			}
			return upstream.PoolHealth{Total: 2, Members: []upstream.MemberHealth{{Eligible: true}}}, true, func() bool { return true }
		},
	}
	read := func(s *Server, req adminapi.DiagnoseRequest) adminapi.Diagnosis {
		t.Helper()
		req.Question = "triage"
		scope, message := normalizeDiagnoseScope(req)
		if message != "" {
			t.Fatal(message)
		}
		return s.readTriage(t.Context(), live, adminapi.Diagnosis{Scope: scope, Conclusion: adminapi.ConclusionUnknown}, func() bool { return true }, true)
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	d := read(s, adminapi.DiagnoseRequest{RouteID: "direct"})
	if d.Triage.Scope.Kind != "listener" || d.Triage.Fallback != "route_series_unavailable" ||
		d.Triage.Window != nil || d.Conclusion != adminapi.ConclusionUnknown {
		t.Fatalf("missing sampler cannot prove no traffic: %+v", d.Triage)
	}
	deps.HTTPTriage = func(uint64, time.Duration) observability.HTTPTriageWindow { return window }
	s = newTestServer(t, config.AdminConfig{}, deps)
	for _, selector := range []adminapi.DiagnoseRequest{{RouteID: "unknown"}, {Pool: "unknown"}, {Listen: "127.0.0.1:9999"}} {
		d = read(s, selector)
		if d.Code != adminapi.DiagnosisObservationUnavailable || d.Triage != nil || d.Provenance.EvidenceReads != 0 {
			t.Fatalf("unknown selector disclosed another scope: %+v", d)
		}
	}
	window.Rows = []observability.HTTPTriageRow{
		row("listener", listen, "", 15, middleware.HTTPUpstreamTimeout),
		row("node", "", "", 21, middleware.HTTPUpstreamConnectionFailed),
		row("route", "b", listen, 5, middleware.HTTPUpstreamTimeout),
		row("route", "a", listen, 5, middleware.HTTPNoEligibleBackend),
		row("route", "outside", other, 6, middleware.HTTPAdmissionRefused),
		row("route", "_unidentified", listen, 3, middleware.HTTPPoolAdmissionRefused),
		row("bucket", "_unidentified", listen, 3, middleware.HTTPPoolAdmissionRefused),
	}
	d = read(s, adminapi.DiagnoseRequest{Listen: listen})
	var names []string
	for _, ranked := range d.Triage.Window.Ranked {
		names = append(names, ranked.Scope.Name)
	}
	if !slices.Equal(names, []string{"a", "b"}) || d.Triage.Window.RankingState != "partial" ||
		len(d.Triage.Window.Buckets) != 1 || d.Triage.Window.Buckets[0].Scope.Name != "_unidentified" ||
		!strings.Contains(d.NextCheck.Confirm, "timeouts") {
		t.Fatalf("ranking leaked, dropped or mislabeled scoped evidence: %+v", d)
	}
	d = read(s, adminapi.DiagnoseRequest{RouteID: "api"})
	if d.Triage.Scope.Kind != "listener" || d.Triage.Fallback != "pool_series_unavailable" ||
		d.Triage.Pool.State != "membership_incomplete" || d.Triage.Pool.Eligible != nil {
		t.Fatalf("route or incomplete pool was mistaken for sampled evidence: %+v", d.Triage)
	}
	d = read(s, adminapi.DiagnoseRequest{Pool: "origin"})
	if d.Triage.Scope.Kind != "node" || d.Triage.Fallback != "pool_series_unavailable" ||
		!strings.Contains(d.NextCheck.Confirm, "reachability") {
		t.Fatalf("a missing pool should fall back to node evidence: %+v", d)
	}
	window.RouteLabels = false
	d = read(s, adminapi.DiagnoseRequest{Listen: other})
	if d.Triage.State != "scope_unavailable" || d.Triage.Window != nil {
		t.Fatalf("missing listener series produced a sampled result: %+v", d.Triage)
	}
	d = read(s, adminapi.DiagnoseRequest{Listen: listen})
	if d.Triage.Window.RankingState != "route_labels_disabled" || len(d.Triage.Window.Ranked) != 0 {
		t.Fatalf("disabled listener labels still produced a ranking: %+v", d.Triage.Window)
	}
	window.State = "superseded"
	d = read(s, adminapi.DiagnoseRequest{})
	if d.Triage != nil || d.Code != adminapi.DiagnosisStaleGeneration || d.Freshness.State != "stale" {
		t.Fatalf("obsolete inventory produced evidence: %+v", d)
	}
}

func TestTriageSeparatesPoolGaugeFromSampledImpact(t *testing.T) {
	const listen = "127.0.0.1:8080"
	route := "api"
	start := time.Now().Add(-5 * time.Second)
	live := server.LiveSnapshot{
		Generation: 1, EffectiveVersion: "ev1:test", ActivatedAt: start.Add(-time.Second), ActivationID: 2,
		Listeners: map[string]server.BoundListenerInfo{listen: {}},
		EffectiveConfig: &config.Config{
			Upstreams: []config.UpstreamConfig{{Name: "origin"}},
			Servers: []config.ServerConfig{{Listen: listen, Locations: []config.LocationConfig{
				{RouteID: &route, ProxyPass: "http://origin"},
			}}},
		},
	}
	window := observability.HTTPTriageWindow{State: "sampled", Start: start, End: start.Add(5 * time.Second), RouteLabels: true}
	counts := observability.HTTPTriageCounts{Requests: 3, Errors: 3, Affected: 3, LastFailure: middleware.HTTPRelayedBackend5xx, LastFailureAt: start.Add(time.Second)}
	counts.Outcomes[middleware.HTTPRelayedBackend5xx] = 1
	window.Rows = []observability.HTTPTriageRow{
		{Scope: observability.HTTPTriageScope{Kind: "route", Name: route, Listener: listen}, Counts: counts},
		{Scope: observability.HTTPTriageScope{Kind: "pool", Name: "origin", Scheme: "http"}},
		{Scope: observability.HTTPTriageScope{Kind: "listener", Name: listen}, Counts: counts},
		{Scope: observability.HTTPTriageScope{Kind: "node"}, Counts: counts},
	}
	current := true
	supersedeDuringRead := false
	reads := 0
	s := newTestServer(t, config.AdminConfig{}, Deps{
		HTTPTriage: func(gen uint64, duration time.Duration) observability.HTTPTriageWindow {
			reads++
			if gen != 1 || duration != 5*time.Second {
				t.Errorf("unexpected sample bound %d %s", gen, duration)
			}
			if supersedeDuringRead {
				current = false
			}
			return window
		},
		PoolHealth: func(gen uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
			if gen != 1 || key.Name != "origin" || key.Scheme != "http" || limit != maxDiagnosisPoolMembers {
				t.Errorf("unexpected pool bound %d %+v %d", gen, key, limit)
			}
			return upstream.PoolHealth{Members: []upstream.MemberHealth{{Eligible: true}}, Total: 1, ActiveRequests: 3, MaxActiveRequests: 4}, true, func() bool { return current }
		},
	})
	scope, _ := normalizeDiagnoseScope(adminapi.DiagnoseRequest{Question: "triage", RouteID: route, WindowSec: 5})
	input := adminapi.Diagnosis{Scope: scope, Conclusion: adminapi.ConclusionUnknown}
	d := s.readTriage(context.Background(), live, input, func() bool { return true }, true)
	if d.Code != adminapi.DiagnosisTriageObserved || d.Triage.Window.Impact.Failures[0].Requests != 1 ||
		d.Triage.Window.Impact.HTTP5xx != 3 || d.Triage.Pool.Active != 3 || *d.Triage.Pool.Eligible != 1 ||
		!strings.Contains(d.NextCheck.Confirm, "backend application's health") {
		t.Fatalf("unexpected scoped diagnosis: %+v", d)
	}
	window.RouteLabels = false
	d = s.readTriage(context.Background(), live, input, func() bool { return true }, true)
	if d.Triage.Scope.Kind != "pool" || d.Triage.Fallback != "route_labels_disabled" || d.Triage.State != "no_traffic" ||
		d.Triage.Population != "completed_http_exchanges_entering_named_proxy_pool" || d.Triage.Window.Impact.Requests != 0 {
		t.Fatalf("missing pool fallback: %+v", d.Triage)
	}
	d = s.readTriage(context.Background(), live, input, func() bool { return true }, false)
	if d.Code != adminapi.DiagnosisPermissionDenied || d.Triage.Window != nil || d.Triage.Pool == nil || reads != 2 {
		t.Fatalf("denied read leaked evidence: %+v", d)
	}
	supersedeDuringRead = true
	d = s.readTriage(context.Background(), live, input, func() bool { return true }, true)
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Conclusion != adminapi.ConclusionUnknown ||
		d.Freshness.State != "stale" || d.Triage != nil || reads != 3 {
		t.Fatalf("pool changed during traffic read: %+v", d)
	}
	d = s.readTriage(context.Background(), live, input, func() bool { return true }, true)
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Triage != nil || reads != 3 {
		t.Fatalf("read traffic for an already superseded pool: %+v", d)
	}
}

func TestTriageMissingRouteSeriesFallsBackWithoutInventingTraffic(t *testing.T) {
	const listen = "127.0.0.1:8080"
	route := "api"
	live := server.LiveSnapshot{
		ActivatedAt: time.Now().Add(-time.Minute),
		Listeners:   map[string]server.BoundListenerInfo{listen: {}},
		EffectiveConfig: &config.Config{Servers: []config.ServerConfig{
			{Listen: listen, Locations: []config.LocationConfig{{RouteID: &route}}},
		}},
	}
	window := observability.HTTPTriageWindow{State: "unavailable"}
	scope, _ := normalizeDiagnoseScope(adminapi.DiagnoseRequest{Question: "triage", RouteID: route})
	s := newTestServer(t, config.AdminConfig{}, Deps{
		HTTPTriage: func(uint64, time.Duration) observability.HTTPTriageWindow { return window },
	})
	read := func() adminapi.Diagnosis {
		return s.readTriage(t.Context(), live, adminapi.Diagnosis{Scope: scope, Conclusion: adminapi.ConclusionUnknown}, func() bool { return true }, true)
	}
	d := read()
	if d.Triage.State != "unavailable" || d.Triage.Fallback != "route_series_unavailable" ||
		d.Triage.Scope.Kind != "listener" || d.Triage.Window != nil || d.Conclusion != adminapi.ConclusionUnknown {
		t.Fatalf("unavailable: %+v, triage %+v", d, d.Triage)
	}
	window = observability.HTTPTriageWindow{
		State: "sampled", RouteLabels: true, InventoryCap: true,
		Start: time.Now().Add(-10 * time.Second), End: time.Now(),
		Rows: []observability.HTTPTriageRow{{
			Scope:  observability.HTTPTriageScope{Kind: "listener", Name: listen},
			Counts: observability.HTTPTriageCounts{Requests: 8, Errors: 3, Affected: 3},
		}},
	}
	d = read()
	if d.Conclusion != adminapi.ConclusionObserved || d.Triage.Scope.Kind != "listener" || d.Triage.Fallback != "route_series_unavailable" ||
		d.Triage.Window.RankingState != "partial" || len(d.Triage.Window.Ranked) != 0 ||
		d.Triage.Window.Impact.HTTP5xx != 3 || len(d.Triage.Window.Impact.Failures) != 0 {
		t.Fatalf("ranked an unavailable route series: %+v, triage %+v", d, d.Triage)
	}
}

func TestTriageDiscardsSupersededAndRevokedAsyncSnapshots(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(map[bool]string{false: "publication", true: "authorization"}[revoke], func(t *testing.T) {
			f := newDiagnoseFixture()
			deps := f.deps()
			var s *Server
			deps.HTTPTriage = func(uint64, time.Duration) observability.HTTPTriageWindow {
				if revoke {
					s.UpdatePolicy(nil)
				} else {
					f.gen.Add(1)
				}
				return observability.HTTPTriageWindow{State: "sampled", Start: time.Now().Add(-5 * time.Second), End: time.Now(),
					Rows: []observability.HTTPTriageRow{{Scope: observability.HTTPTriageScope{Kind: "node"}, Counts: observability.HTTPTriageCounts{Requests: 17}}}}
			}
			s = newTestServer(t, config.AdminConfig{}, deps)
			status, d, _ := diagnoseRequest(t, s, `{"question":"triage"}`, t.Context())
			want := adminapi.DiagnosisStaleGeneration
			if revoke {
				want = adminapi.DiagnosisPermissionDenied
			}
			if status != 200 || d.Code != want || d.Triage != nil || len(d.Evidence) != 0 || f.logReads.Load() != 0 {
				t.Fatalf("stale authorization/publication leaked data: %d %+v", status, d)
			}
		})
	}
}

func TestTriageCancellationWithholdsFinding(t *testing.T) {
	f := newDiagnoseFixture()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deps := f.deps()
	deps.HTTPTriage = func(uint64, time.Duration) observability.HTTPTriageWindow {
		cancel()
		return observability.HTTPTriageWindow{State: "sampled", Rows: []observability.HTTPTriageRow{
			{Scope: observability.HTTPTriageScope{Kind: "node"}, Counts: observability.HTTPTriageCounts{Requests: 17}},
		}}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	status, d, body := diagnoseRequest(t, s, `{"question":"triage"}`, ctx)
	if status == 200 || d.Triage != nil || !strings.Contains(body, "no finding was produced") || f.logReads.Load() != 0 {
		t.Fatalf("cancelled worker returned evidence: %d %s", status, body)
	}
}
