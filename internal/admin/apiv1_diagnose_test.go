// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/router"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/waf"
)

const (
	diagPortal = "http://127.0.0.1:18082"
	diagAPI    = "http://127.0.0.1:18083"
)

// diagnoseFixtureConfig is the #787 first-proxy fixture's S1 serving state:
// the exact /api/ location wins over the intended prefix /api/ location.
func diagnoseFixtureConfig() *config.Config {
	return &config.Config{Servers: []config.ServerConfig{{
		Listen: "127.0.0.1:18081",
		Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: diagPortal},
			{Match: config.MatchConfig{Type: "prefix", Path: "/api/"}, ProxyPass: diagAPI},
			{Match: config.MatchConfig{Type: "exact", Path: "/api/"}, ProxyPass: diagPortal},
		},
	}}}
}

type diagnoseFixture struct {
	cfg       *config.Config
	activated time.Time
	gen       atomic.Uint64
	logs      []observability.LogEntry
	logReads  atomic.Int32
	bumpOnLog bool
}

func newDiagnoseFixture() *diagnoseFixture {
	f := &diagnoseFixture{cfg: diagnoseFixtureConfig(), activated: time.Now().Add(-time.Minute)}
	f.gen.Store(1)
	return f
}

func (f *diagnoseFixture) record(id string, status int, reason string) {
	f.logs = append(f.logs, observability.LogEntry{
		Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: "/api/",
		Status: status, RequestID: id, UpstreamReason: reason,
	})
}

func (f *diagnoseFixture) deps() Deps {
	return Deps{
		Version: "v-test",
		LiveSnapshot: func() server.LiveSnapshot {
			gen := f.gen.Load()
			return server.LiveSnapshot{EffectiveConfig: f.cfg, RawConfig: f.cfg, EffectiveVersion: "ev1:gen" + string(rune('0'+gen)), Generation: gen, ActivatedAt: f.activated}
		},
		BootID: func() string { return "boot-1" },
		LookupRecentRequest: func(id string) (observability.LogEntry, int) {
			f.logReads.Add(1)
			var entry observability.LogEntry
			count := 0
			for _, candidate := range f.logs {
				if candidate.RequestID == id {
					entry = candidate
					count++
				}
			}
			return entry, count
		},
		RecentLogs: func(limit int) []observability.LogEntry {
			f.logReads.Add(1)
			if f.bumpOnLog {
				f.gen.Add(1)
			}
			if limit < len(f.logs) {
				return f.logs[:limit]
			}
			return f.logs
		},
	}
}

func diagnoseRequest(t *testing.T, s *Server, body string, ctx context.Context) (int, adminapi.Diagnosis, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleV1Diagnose(rec, req)
	var d adminapi.Diagnosis
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode finding: %v\n%s", err, rec.Body.String())
		}
	}
	return rec.Code, d, rec.Body.String()
}

const s1Body = `{"host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s1","intended_target":"` + diagAPI + `"}`

func TestDiagnoseUpstreamUsesBoundPoolEvidence(t *testing.T) {
	const body = `{"question":"upstream","pool":"origin"}`
	f := newDiagnoseFixture()
	for _, tc := range []struct {
		name      string
		body      string
		active    string
		sampleAge time.Duration
		eligible  bool
		total     int
		fenced    bool
		found     bool
		want      string
		observed  bool
	}{
		{"eligible", body, "healthy", time.Millisecond, true, 1, true, true, adminapi.DiagnosisUpstreamEligible, true},
		{"excluded", body, "unhealthy", time.Millisecond, false, 1, true, true, adminapi.DiagnosisUpstreamNoEligible, true},
		{"disabled", body, "disabled", 0, true, 1, true, true, adminapi.DiagnosisUpstreamHealthUnknown, false},
		{"stale", body, "unhealthy", 3 * time.Second, false, 1, true, true, adminapi.DiagnosisStaleGeneration, false},
		{"fenced", body, "healthy", time.Millisecond, true, 1, false, true, adminapi.DiagnosisStaleGeneration, false},
		{"missing", body, "", 0, false, 0, true, false, adminapi.DiagnosisUpstreamHealthUnknown, false},
		{"truncated", body, "healthy", time.Millisecond, true, maxDiagnosisPoolMembers + 1, true, true, adminapi.DiagnosisLimitReached, false},
		{"target mismatch", `{"question":"upstream","pool":"origin","target":{"boot_id":"older"}}`, "", 0, false, 0, true, false, adminapi.DiagnosisTargetMismatch, false},
		{"sent under past boot", `{"question":"upstream","pool":"origin","sent_under":{"boot_id":"older"}}`, "", 0, false, 0, true, false, adminapi.DiagnosisStaleGeneration, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			deps := f.deps()
			deps.PoolHealth = func(gen uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
				reads.Add(1)
				if gen != 1 || key.Name != "origin" || key.Scheme != "http" || limit != maxDiagnosisPoolMembers {
					t.Errorf("unexpected pool read: %d %+v %d", gen, key, limit)
				}
				view := upstream.PoolHealth{Total: tc.total, Interval: time.Second}
				for range min(tc.total, limit) {
					m := upstream.MemberHealth{Identity: upstream.BackendIdentity{Address: "127.0.0.1:12345"},
						Active: tc.active, Circuit: upstream.StateAvailable, Eligible: tc.eligible, ProbePassed: tc.eligible}
					if tc.sampleAge != 0 {
						m.ProbeAt = time.Now().Add(-tc.sampleAge)
						m.ProbeHTTPStatus = http.StatusServiceUnavailable
					}
					view.Members = append(view.Members, m)
				}
				return view, tc.found, func() bool { return tc.fenced }
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			code, d, _ := diagnoseRequest(t, s, tc.body, t.Context())
			if code != http.StatusOK || d.Code != tc.want || (d.Conclusion == adminapi.ConclusionObserved) != tc.observed ||
				d.Scope.Pool != "origin" || d.Provenance.Provider != "not_used" || d.NextCheck.Confirm == "" {
				t.Fatalf("unexpected finding: %d %+v", code, d)
			}
			wantReads := int32(1)
			if tc.want == adminapi.DiagnosisTargetMismatch || tc.name == "sent under past boot" {
				wantReads = 0
			}
			if reads.Load() != wantReads || d.Provenance.EvidenceReads != int(wantReads) || d.Provenance.RecordsRead > maxDiagnosisPoolMembers ||
				d.Provenance.BytesRead > diagnose.MaxBytes || (!tc.fenced && len(d.Evidence) != 0) {
				t.Fatalf("unexpected read or disclosure: %d %+v", reads.Load(), d)
			}
			if tc.name == "excluded" && (len(d.Evidence) != 2 || d.Evidence[1].MemberHealth == nil ||
				d.Evidence[1].MemberHealth.ProbeHTTPStatus != http.StatusServiceUnavailable) {
				t.Fatalf("missing observed HTTP probe status: %+v", d.Evidence)
			}
			if _, err := adminapi.ProjectDiagnosis(d); err == nil {
				t.Fatal("upstream finding must not be accepted for Ask Jul handoff")
			}
		})
	}
}

func TestDiagnoseUpstreamReportsFallbackWithoutReplacingPoolConclusion(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.Upstreams = []config.UpstreamConfig{
		{Name: "origin", FallbackUpstream: "reserve", Discovery: &config.DiscoveryConfig{Type: "kubernetes"}},
		{Name: "reserve", Servers: []config.UpstreamServer{{Address: "127.0.0.1:18084"}}},
	}
	observed := f.activated.Add(30 * time.Second).UTC().Truncate(time.Second)
	activated := observed.Add(-time.Second)
	live := &upstream.FallbackStatus{
		Upstream: "reserve", State: "fallback", ObservedAt: observed, ActivatedAt: activated,
		DiscoveryState: "authoritative_empty", DiscoveryOutcome: upstream.DiscoveryAcceptedEmpty,
	}
	deps := f.deps()
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		return upstream.PoolHealth{Dynamic: true, Fallback: live}, true, func() bool { return true }
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	const body = `{"question":"upstream","pool":"origin"}`
	code, d, _ := diagnoseRequest(t, s, body, t.Context())
	if code != http.StatusOK || d.Code != adminapi.DiagnosisUpstreamNoEligible ||
		d.Conclusion != adminapi.ConclusionObserved || d.Scope.Pool != "origin" {
		t.Fatalf("fallback eligibility replaced the primary's health conclusion: %d %+v", code, d)
	}
	if len(d.Evidence) != 1 || d.Evidence[0].PoolHealth == nil {
		t.Fatalf("expected only pool evidence for the empty primary: %+v", d.Evidence)
	}
	pool := d.Evidence[0].PoolHealth
	want := adminapi.UpstreamFallback{
		Upstream: "reserve", State: "fallback",
		ObservedAt: observed.Format(time.RFC3339), ActivatedAt: activated.Format(time.RFC3339),
		DiscoveryState: "authoritative_empty", DiscoveryOutcome: "accepted_empty",
	}
	if !pool.Dynamic || pool.Members != 0 || pool.Fallback == nil || *pool.Fallback != want {
		t.Fatalf("incorrect installed-empty and prospective dispatch evidence: %+v, fallback=%+v", pool, pool.Fallback)
	}
	if d.NextCheck.Docs != "docs/upstreams.md#dynamic-http-fallback" ||
		!slices.ContainsFunc(d.Limitations, func(s string) bool { return strings.Contains(s, "prospective dispatch") }) {
		t.Fatalf("missing safe interpretation or operator guidance: %+v", d)
	}
}

func TestDiagnoseUpstreamBindsScheduledHTTPProbePolicy(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	defer origin.Close()
	check := config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/old-ready",
		Interval: config.Duration(100 * time.Millisecond), Timeout: config.Duration(80 * time.Millisecond),
		HealthyThreshold: 2, UnhealthyThreshold: 3,
		Headers: map[string]string{"Authorization": "private-probe-header"},
	}
	up := config.UpstreamConfig{
		Name: "origin", Strategy: "round_robin", HealthCheck: &check,
		Servers: []config.UpstreamServer{{Address: strings.TrimPrefix(origin.URL, "http://")}},
	}
	pool, err := upstream.NewPool(up, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.StartHealthChecks(check, nil, nil)
	f := newDiagnoseFixture()
	f.cfg.Upstreams = []config.UpstreamConfig{up}
	deps := f.deps()
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		view, current := pool.Snapshot().ReadHealth(1)
		return view, true, current
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	const body = `{"question":"upstream","pool":"origin"}`
	deadline := time.Now().Add(4 * time.Second)
	for {
		_, d, wire := diagnoseRequest(t, s, body, t.Context())
		if strings.Contains(wire, "private-probe-header") || strings.Contains(wire, "/old-ready") {
			t.Fatal("probe policy disclosed nonpublic configuration")
		}
		if len(d.Evidence) == 2 && d.Evidence[1].MemberHealth != nil {
			m := d.Evidence[1].MemberHealth
			if m.ProbePolicyBound && m.ProbeDirectFailures >= 3 {
				if d.Code != adminapi.DiagnosisUpstreamNoEligible || m.ProbeHTTPStatus != http.StatusNotFound ||
					m.ProbeDirectFailSince == "" || m.ProbeDirectPasses != 0 {
					t.Fatalf("unexpected bound probe finding: %+v", d)
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduled probe evidence did not reach its threshold: %+v", d)
		}
		time.Sleep(10 * time.Millisecond)
	}
	changed := check
	changed.Path = "/other"
	f.cfg.Upstreams[0].HealthCheck = &changed
	_, d, _ := diagnoseRequest(t, s, body, t.Context())
	if len(d.Evidence) != 2 || d.Evidence[1].MemberHealth == nil || d.Evidence[1].MemberHealth.ProbePolicyBound {
		t.Fatal("an old policy's response was bound to the changed path")
	}
	f.cfg.Upstreams[0].HealthCheck = &check
	f.activated = time.Now().Add(time.Second)
	_, d, _ = diagnoseRequest(t, s, body, t.Context())
	if d.Code != adminapi.DiagnosisStaleGeneration || len(d.Evidence) != 2 ||
		d.Evidence[1].MemberHealth == nil || d.Evidence[1].MemberHealth.ProbePolicyBound {
		t.Fatal("a probe predating the serving generation was bound as current")
	}
}

func TestDiagnoseUpstreamFencesRevokedAuthority(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	entered, release := make(chan struct{}), make(chan struct{})
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		close(entered)
		<-release
		return upstream.PoolHealth{Members: []upstream.MemberHealth{{Active: "disabled", Identity: upstream.BackendIdentity{Address: "member-must-not-appear"}}}, Total: 1}, true, func() bool { return true }
	}
	const initialToken = "initial-diagnose-test-token-0123456789"
	s := newTestServer(t, config.AdminConfig{Token: initialToken}, deps)
	req := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(
		`{"question":"upstream","pool":"api","host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s1"}`,
	)), "127.0.0.1:43210")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+initialToken)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	handler := s.routes()
	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatalf("request ended before reaching pool reader: %d %s", rec.Code, rec.Body.String())
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("request did not enter pool reader")
	}
	s.UpdateLiveAdminConfig(config.AdminConfig{Token: "new-diagnose-test-token-0123456789"})
	close(release)
	<-done
	var d adminapi.Diagnosis
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || d.Code != adminapi.DiagnosisPermissionDenied ||
		f.logReads.Load() != 0 || len(d.Evidence) != 0 || d.Provenance.EvidenceReads != 0 ||
		strings.Contains(rec.Body.String(), "member-must-not-appear") {
		t.Fatalf("revocation disclosed or read protected state: %d %+v", rec.Code, d)
	}
}

func TestDiagnoseUpstreamDeadlineHoldsReadSlot(t *testing.T) {
	deps := newDiagnoseFixture().deps()
	entered, release := make(chan struct{}), make(chan struct{})
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		close(entered)
		<-release
		return upstream.PoolHealth{}, false, func() bool { return true }
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	prev := diagnoseBudget
	diagnoseBudget = 100 * time.Millisecond
	defer func() { diagnoseBudget = prev }()
	defer func() {
		close(release)
		waitDiagnosesIdle(t, s)
	}()
	const body = `{"question":"upstream","pool":"api"}`
	start := time.Now()
	code, d, _ := diagnoseRequest(t, s, body, t.Context())
	select {
	case <-entered:
	default:
		t.Fatal("did not enter the pool reader")
	}
	if code != http.StatusOK || !strings.Contains(d.Summary, "duration") || d.Code != adminapi.DiagnosisLimitReached ||
		d.Conclusion != adminapi.ConclusionUnknown || time.Since(start) > time.Second {
		t.Fatalf("blocked pool reader did not yield promptly: %d %+v", code, d)
	}
	_, d, _ = diagnoseRequest(t, s, body, t.Context())
	if d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "in progress") {
		t.Fatalf("abandoned pool reader did not keep its principal slot: %+v", d)
	}
}

// TestDiagnosePermissionsThroughRoutes checks the native gates on the real
// route table: status:read reaches the simulation, request evidence also
// needs observability:read, and ask:use alone reads nothing.
func TestDiagnosePermissionsThroughRoutes(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("diag-s1", 200, "")
	f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", 200))
	deps := f.deps()
	var poolReads atomic.Int32
	var wafReads atomic.Int32
	deps.WAFCompiled = true
	deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
		wafReads.Add(1)
		return waf.InvestigationSnapshot{Enabled: true}
	}
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		poolReads.Add(1)
		return upstream.PoolHealth{Members: []upstream.MemberHealth{{Active: "disabled", Circuit: upstream.StateAvailable}}, Total: 1}, true, func() bool { return true }
	}
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, deps)
	tokens := map[string]string{
		"reader":      "diagnose-reader-token-0123456789ab",
		"status-only": "diagnose-status-token-0123456789ab",
		"ask-only":    "diagnose-askuse-token-0123456789ab",
		"ask-route":   "diagnose-ask-route-token-012345678",
		"ask-cache":   "diagnose-ask-cache-token-012345678",
		"root":        "diagnose-root-token-0123456789abcd",
	}
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"reader":      {string(rbac.StatusRead), string(rbac.ObservabilityRead)},
		"status-only": {string(rbac.StatusRead)},
		"ask-only":    {string(rbac.AskUse)},
		"ask-route":   {string(rbac.AskUse), string(rbac.StatusRead), string(rbac.ObservabilityRead)},
		"ask-cache":   {string(rbac.AskUse), string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.CacheInspect)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: tokens["root"]},
		{Name: "reader", Role: "reader", Token: tokens["reader"]},
		{Name: "status-only", Role: "status-only", Token: tokens["status-only"]},
		{Name: "ask-only", Role: "ask-only", Token: tokens["ask-only"]},
		{Name: "ask-route", Role: "ask-route", Token: tokens["ask-route"]},
		{Name: "ask-cache", Role: "ask-cache", Token: tokens["ask-cache"]},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	callWithBody := func(principal, body string) (int, adminapi.Diagnosis) {
		req := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(body)), "127.0.0.1:43210")
		req.Header.Set("Content-Type", "application/json")
		if principal != "" {
			req.Header.Set("Authorization", "Bearer "+tokens[principal])
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var d adminapi.Diagnosis
		if rec.Code == http.StatusOK {
			_ = json.Unmarshal(rec.Body.Bytes(), &d)
		}
		return rec.Code, d
	}
	call := func(principal string) (int, adminapi.Diagnosis) { return callWithBody(principal, s1Body) }

	code, d := call("reader")
	if code != http.StatusOK || d.Code != adminapi.DiagnosisRouteUnexpectedSelection || d.Attribution != adminapi.AttributionObserved || d.Simulation.Intent != "differs" {
		t.Fatalf("reader: %d %+v", code, d)
	}
	if sel := d.Evidence[0].Selected; sel == nil || sel.MatchType != "exact" || sel.Target != diagPortal {
		t.Fatalf("reader simulation: %+v", d.Evidence[0])
	}
	if f.logReads.Load() != 1 {
		t.Fatalf("reader tail reads = %d, want 1", f.logReads.Load())
	}

	code, d = call("status-only")
	if code != http.StatusOK || d.Code != adminapi.DiagnosisPermissionDenied || d.Evidence[0].Selected == nil {
		t.Fatalf("status-only must get the simulation and permission_denied: %d %+v", code, d)
	}
	for _, ev := range d.Evidence {
		if ev.Type == "observed" || ev.Attempt != nil || ev.Responder != "" {
			t.Fatalf("status-only received request evidence: %+v", ev)
		}
	}
	if d.Attribution != adminapi.AttributionUnattributed || strings.Contains(d.Summary, diagPortalAddr) {
		t.Fatalf("status-only attribution leaked: %s %q", d.Attribution, d.Summary)
	}
	if code, _ = call("ask-only"); code != http.StatusForbidden {
		t.Fatalf("ask-only status = %d, want 403", code)
	}
	if code, _ = call(""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", code)
	}
	if f.logReads.Load() != 1 {
		t.Fatalf("status-only, ask-only and anonymous callers read the tail: %d reads", f.logReads.Load())
	}
	const upstreamRef = `{"question":"upstream","pool":"api","host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s1"}`
	if code, _ := callWithBody("ask-only", upstreamRef); code != http.StatusForbidden || poolReads.Load() != 0 {
		t.Fatalf("status entry gate: status=%d, pool reads=%d", code, poolReads.Load())
	}
	code, d = callWithBody("status-only", upstreamRef)
	if code != http.StatusOK || d.Code != adminapi.DiagnosisPermissionDenied ||
		poolReads.Load() != 1 || f.logReads.Load() != 1 ||
		len(d.Evidence) != 2 || d.Evidence[1].MemberHealth == nil || len(d.NextCheck.Jul) != 1 {
		t.Fatalf("status-only must get the pool without reading request evidence: %d %+v", code, d)
	}
	trafficRef := `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s1"}`
	wafRef := `{"question":"waf","event_id":"wev_0123456789abcdef0123456789abcdef"}`
	for _, body := range []string{trafficRef, wafRef} {
		if code, _ := callWithBody("ask-only", body); code != http.StatusForbidden {
			t.Fatalf("status entry gate: status=%d for %s", code, body)
		}
		code, d := callWithBody("status-only", body)
		if code != http.StatusOK || d.Code != adminapi.DiagnosisPermissionDenied || len(d.Evidence) != 0 ||
			d.Provenance.EvidenceReads != 0 || len(d.NextCheck.Jul) != 1 ||
			d.NextCheck.Jul[0].Permission != "status:read" || wafReads.Load() != 0 || f.logReads.Load() != 1 {
			t.Fatalf("unauthorized source was read or disclosed: %d %+v", code, d)
		}
	}

	for _, tc := range []struct {
		principal                  string
		statusPermission           string
		routeHandoff, cacheHandoff bool
	}{
		{principal: "reader"},
		{principal: "root"},
		{principal: "ask-route", statusPermission: "route", routeHandoff: true},
		{principal: "ask-cache", statusPermission: "allowed", routeHandoff: true, cacheHandoff: true},
	} {
		t.Run(tc.principal+" handoff", func(t *testing.T) {
			request := func(method, path, body string) *httptest.ResponseRecorder {
				t.Helper()
				req := withLocalAddr(httptest.NewRequest(method, path, strings.NewReader(body)), "127.0.0.1:43210")
				req.Header.Set("Authorization", "Bearer "+tokens[tc.principal])
				if body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
				}
				return rec
			}

			reads := f.logReads.Load()
			got := request(http.MethodGet, "/api/v1/status", "")
			if f.logReads.Load() != reads {
				t.Fatal("status reread request evidence")
			}
			header := got.Header()
			wantGeneration, wantActivation := "", ""
			if tc.statusPermission != "" {
				wantGeneration, wantActivation = "1", f.activated.UTC().Format(time.RFC3339Nano)
				if header.Get("Cache-Control") != "no-store" {
					t.Fatal("status attestation must not be cached")
				}
			}
			if header.Get(adminapi.DiagnosisAskJulHandoffHeader) != tc.statusPermission ||
				header.Get(adminapi.DiagnosisHandoffGenerationHeader) != wantGeneration ||
				header.Get(adminapi.DiagnosisHandoffActivatedHeader) != wantActivation {
				t.Fatalf("unexpected status attestation: %v", header)
			}

			for _, q := range []struct {
				question string
				allowed  bool
			}{{"route", tc.routeHandoff}, {"cache", tc.cacheHandoff}, {"traffic", tc.routeHandoff}} {
				body := `{"host":"127.0.0.1:18081","path":"/api/","question":"` + q.question + `"}`
				if q.question == "traffic" {
					body = trafficRef
				}
				got := request(http.MethodPost, "/api/v1/diagnose", body)
				want := ""
				if q.allowed {
					want = "allowed"
				}
				if permission := got.Header().Get(adminapi.DiagnosisAskJulHandoffHeader); permission != want {
					t.Errorf("%s diagnosis attestation = %q, want %q", q.question, permission, want)
				}
			}
			for _, body := range []string{`{"question":"upstream","pool":"api"}`, wafRef} {
				native := request(http.MethodPost, "/api/v1/diagnose", body)
				if native.Header().Get(adminapi.DiagnosisAskJulHandoffHeader) != "" {
					t.Fatalf("native diagnosis must not attest to Ask Jul handoff: %s", body)
				}
			}
		})
	}
}

func TestDiagnoseFindings(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*diagnoseFixture)
		body  string
		code  string
		check func(*testing.T, adminapi.Diagnosis)
	}{
		{"A1 wrong route", func(f *diagnoseFixture) { f.record("diag-s1", 200, "") }, s1Body,
			adminapi.DiagnosisTargetUnattributed, func(t *testing.T, d adminapi.Diagnosis) {
				if d.Provenance.EvidenceReads != 2 || d.Provenance.RecordsRead != 1 || d.Provenance.BytesRead == 0 || d.Provenance.Build != "v-test" {
					t.Errorf("provenance: %+v", d.Provenance)
				}
				if d.Target != (adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:gen1", BootID: "boot-1", Generation: 1}) || d.Freshness.State != "current" {
					t.Errorf("target/freshness: %+v %+v", d.Target, d.Freshness)
				}
			}},
		{"A2 upstream error on the intended route", func(f *diagnoseFixture) {
			f.record("diag-s2", 502, "upstream_connect_failed")
			f.logs[0].Path = "/api/v1"
		}, `{"host":"127.0.0.1:18081","path":"/api/v1","request_id":"diag-s2","intended_target":"` + diagAPI + `"}`,
			adminapi.DiagnosisTargetUnattributed, func(t *testing.T, d adminapi.Diagnosis) {
				if d.Simulation.Intent != "matches" || d.Evidence[1].UpstreamReason != "upstream_connect_failed" {
					t.Errorf("A2: %+v", d)
				}
			}},
		{"A4 no observation", nil, s1Body, adminapi.DiagnosisObservationUnavailable, func(t *testing.T, d adminapi.Diagnosis) {
			if !strings.Contains(d.NextCheck.Request, "X-Request-ID: diag-") {
				t.Errorf("A4 next request: %q", d.NextCheck.Request)
			}
		}},
		{"A6 record before the generation activated", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.logs[0].Time = f.activated.Add(-time.Second)
		}, s1Body, adminapi.DiagnosisStaleGeneration, nil},
		{"reload during the read", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.bumpOnLog = true
		}, s1Body, adminapi.DiagnosisStaleGeneration, nil},
		{"A5 sent under another boot", nil,
			`{"host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s4b","sent_under":{"boot_id":"boot-0"}}`,
			adminapi.DiagnosisStaleGeneration, nil},
		{"A7 duplicate request ID", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.record("diag-s1", 200, "")
		}, s1Body, adminapi.DiagnosisAmbiguous, nil},
		{"A20 same ID on another host", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.logs[0].Host = "other.example"
		}, s1Body, adminapi.DiagnosisAmbiguous, nil},
		{"A8 record without status", func(f *diagnoseFixture) { f.record("diag-s1", 0, "") }, s1Body,
			adminapi.DiagnosisMalformed, nil},
		{"A9 access log disabled", func(f *diagnoseFixture) {
			off := false
			f.cfg.Observability.AccessLog.Enabled = &off
		}, s1Body, adminapi.DiagnosisObservationUnavailable, func(t *testing.T, d adminapi.Diagnosis) {
			if !strings.Contains(d.Summary, diagnose.AccessLogEnabledField) {
				t.Errorf("A9 must name the field: %s", d.Summary)
			}
		}},
		{"A24 no request reference", nil, `{"host":"127.0.0.1:18081","path":"/api/"}`,
			adminapi.DiagnosisObservationUnavailable, func(t *testing.T, d adminapi.Diagnosis) {
				if d.Provenance.EvidenceReads != 1 || !strings.HasPrefix(d.NextCheck.Request, "curl ") {
					t.Errorf("A24: %+v", d)
				}
			}},
		{"no listener accepts the host", func(f *diagnoseFixture) {
			f.cfg.Servers[0].ServerNames = []string{"only.example"}
		}, `{"host":"elsewhere.example","path":"/","listen":"127.0.0.1:9"}`, adminapi.DiagnosisMalformed, nil},
		{"G8 two listeners accept the host", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{Listen: "127.0.0.1:18084", Locations: f.cfg.Servers[0].Locations})
		}, s1Body, adminapi.DiagnosisAmbiguous, nil},
		{"explicit listener among two", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{Listen: "127.0.0.1:18084", Locations: f.cfg.Servers[0].Locations[:1]})
		}, `{"host":"127.0.0.1","path":"/api/","listen":"127.0.0.1:18084"}`, adminapi.DiagnosisObservationUnavailable,
			func(t *testing.T, d adminapi.Diagnosis) {
				if sel := d.Evidence[0].Selected; sel == nil || sel.Listen != "127.0.0.1:18084" || sel.Match != "/" {
					t.Errorf("listener-scoped simulation: %+v", d.Evidence[0])
				}
			}},
		{"no location matches", func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations = f.cfg.Servers[0].Locations[2:]
		}, `{"host":"127.0.0.1","path":"/other"}`, adminapi.DiagnosisMalformed, nil},
		{"A10 wrong target reads nothing", func(f *diagnoseFixture) { f.record("diag-s1", 200, "") },
			`{"host":"127.0.0.1","path":"/api/","request_id":"diag-s1","target":{"serving_version":"ev1:other"}}`,
			adminapi.DiagnosisTargetMismatch, nil},
		{"A10 pinned generation reads nothing", func(f *diagnoseFixture) { f.record("diag-s1", 200, "") },
			`{"host":"127.0.0.1","path":"/api/","request_id":"diag-s1","target":{"serving_version":"ev1:gen1","generation":2}}`,
			adminapi.DiagnosisTargetMismatch, nil},
		{"A14 byte budget", func(f *diagnoseFixture) {
			big := strings.Repeat("x", 4096)
			for i := 0; i < diagnose.MaxRecords; i++ {
				f.logs = append(f.logs, observability.LogEntry{Path: big})
			}
		}, s1Body, adminapi.DiagnosisLimitReached, func(t *testing.T, d adminapi.Diagnosis) {
			if !strings.Contains(d.Summary, "bytes") || d.Provenance.BytesRead > diagnose.MaxBytes {
				t.Errorf("byte budget: %s %+v", d.Summary, d.Provenance)
			}
		}},
		{"full tail without the record", func(f *diagnoseFixture) {
			for i := 0; i < diagnose.MaxRecords+10; i++ {
				f.logs = append(f.logs, observability.LogEntry{Method: "GET", Status: 200})
			}
		}, s1Body, adminapi.DiagnosisObservationUnavailable, func(t *testing.T, d adminapi.Diagnosis) {
			if d.Provenance.RecordsRead != diagnose.MaxRecords || len(d.Limitations) != 2 {
				t.Errorf("record budget: %+v %v", d.Provenance, d.Limitations)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			if c.setup != nil {
				c.setup(f)
			}
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, body := diagnoseRequest(t, s, c.body, context.Background())
			if status != http.StatusOK || d.Code != c.code {
				t.Fatalf("status=%d code=%s, want %s\n%s", status, d.Code, c.code, body)
			}
			if c.code == adminapi.DiagnosisTargetMismatch && f.logReads.Load() != 0 {
				t.Fatal("target.mismatch read the tail")
			}
			if c.check != nil {
				c.check(t, d)
			}
		})
	}
}

func TestDiagnoseConcurrencyDurationAndCancellation(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("diag-s1", 200, "")
	s := newTestServer(t, config.AdminConfig{}, f.deps())

	s.diagnoses.Store("shared", struct{}{})
	_, d, _ := diagnoseRequest(t, s, s1Body, context.Background())
	if d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "concurrency") || f.logReads.Load() != 0 {
		t.Fatalf("a second diagnosis by one principal must stop at the concurrency budget: %+v", d)
	}
	s.diagnoses.Delete("shared")

	prev := diagnoseBudget
	// A zero budget expires synchronously; a 1ns timer can outlive the
	// handler on coarse clocks (Windows).
	diagnoseBudget = 0
	_, d, _ = diagnoseRequest(t, s, s1Body, context.Background())
	diagnoseBudget = prev
	if d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "duration") {
		t.Fatalf("duration budget: %+v", d)
	}
	waitDiagnosesIdle(t, s)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	status, _, body := diagnoseRequest(t, s, s1Body, ctx)
	if status == http.StatusOK || !strings.Contains(body, "no finding was produced") {
		t.Fatalf("cancelled diagnosis: %d %s", status, body)
	}
	waitDiagnosesIdle(t, s)
}

// TestDiagnoseBudgetExpiresDuringRead holds the tail read open past the
// budget: the handler must answer at the deadline with the completed
// simulation, and keep the principal's slot until the abandoned read ends.
func TestDiagnoseBudgetExpiresDuringRead(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("diag-s1", 200, "")
	deps := f.deps()
	entered, release := make(chan struct{}), make(chan struct{})
	deps.RecentLogs = func(limit int) []observability.LogEntry {
		close(entered)
		<-release
		return f.logs
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	prev := diagnoseBudget
	diagnoseBudget = 100 * time.Millisecond
	defer func() { diagnoseBudget = prev }()

	start := time.Now()
	_, d, _ := diagnoseRequest(t, s, s1Body, context.Background())
	<-entered
	if d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "duration") || d.Provenance.EvidenceReads != 1 {
		t.Fatalf("a read in progress at the deadline must yield the duration limit: %+v", d)
	}
	if d.Evidence[0].Selected == nil || d.Evidence[0].Selected.Target != diagPortal {
		t.Fatalf("the completed simulation must still be shown: %+v", d.Evidence)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("handler waited %v for a blocked read", elapsed)
	}
	if _, d, _ = diagnoseRequest(t, s, s1Body, context.Background()); !strings.Contains(d.Summary, "concurrency") {
		t.Fatalf("an abandoned read must keep the principal's slot: %+v", d)
	}
	close(release)
	waitDiagnosesIdle(t, s)
}

func waitDiagnosesIdle(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		busy := false
		s.diagnoses.Range(func(any, any) bool { busy = true; return false })
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a diagnosis slot was not released")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDiagnoseRejectsInvalidScope(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, newDiagnoseFixture().deps())
	for _, body := range []string{
		`{"path":"/"}`,
		`{"host":"a b","path":"/"}`,
		`{"host":"h","path":"api"}`,
		`{"host":"h","path":"/a?b=1"}`,
		`{"host":"h","path":"/","method":"G3T"}`,
		`{"host":"h","path":"/","request_id":"has space"}`,
		`{"host":"h","path":"/","listen":"` + strings.Repeat("x", 300) + `"}`,
		`{"question":"upstream","pool":"../origin"}`,
		`{"question":"upstream","pool":"origin","pool_scheme":"tcp"}`,
		`{"question":"upstream","pool":"origin","host":"a"}`,
		`{"question":"upstream","pool":"origin","request_id":"r1"}`,
		`{"question":"route","pool":"origin","host":"a","path":"/"}`,
		`not json`,
	} {
		if status, _, _ := diagnoseRequest(t, s, body, context.Background()); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, status)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/diagnose", nil)
	rec := httptest.NewRecorder()
	s.handleV1Diagnose(rec, req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET status %d", rec.Code)
	}
}

// TestDiagnoseRedirectRecordKeepsTheSentPath: a server that redirects to
// HTTPS answers before the router canonicalizes, so its record keeps
// /api//x and a request ID binds to it as sent; any other server's record
// is canonical.
func TestDiagnoseRedirectRecordKeepsTheSentPath(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.Servers[0].RedirectHTTPS = 443
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: "/api//x", Status: 301, RequestID: "r1"})
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	_, d, body := diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api//x","request_id":"r1"}`, context.Background())
	if d.Code == adminapi.DiagnosisAmbiguous || d.Scope.Scheme != "http" {
		t.Fatalf("redirect record: %s", body)
	}
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: "/api/x", Status: 200, RequestID: "r2"})
	_, d, body = diagnoseRequest(t, s, `{"scheme":"https","host":"127.0.0.1:18081","path":"/api//x","request_id":"r2"}`, context.Background())
	if d.Code == adminapi.DiagnosisAmbiguous || d.Scope.Scheme != "https" ||
		d.Evidence[0].Selected == nil || d.Evidence[0].Selected.Action == adminapi.DiagnosisActionRedirectHTTPS {
		t.Fatalf("TLS request: %s", body)
	}

	// Configurations out of step still route through a canonicalizing
	// server, so its /api/x record binds to /api//x as it does to /api/x.
	f = newDiagnoseFixture()
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: "/api/x", Status: 200, RequestID: "r1"})
	deps := f.deps()
	short := diagnoseFixtureConfig()
	short.Servers[0].Locations = short.Servers[0].Locations[:2]
	deps.LiveSnapshot = func() server.LiveSnapshot {
		return server.LiveSnapshot{EffectiveConfig: f.cfg, RawConfig: short, Generation: 1}
	}
	s = newTestServer(t, config.AdminConfig{}, deps)
	_, want, _ := diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api/x","request_id":"r1"}`, context.Background())
	if _, d, body = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api//x","request_id":"r1"}`, context.Background()); d.Code != want.Code || d.Code == adminapi.DiagnosisAmbiguous {
		t.Fatalf("out of step: %s, want %s", body, want.Code)
	}

	// A serving HTTPS redirect keeps the sent path even when alignment
	// prevents the diagnosis from showing its selection.
	f = newDiagnoseFixture()
	f.cfg.Servers[0].RedirectHTTPS = 443
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: "/api//x", Status: 301, RequestID: "r1"})
	deps = f.deps()
	short = diagnoseFixtureConfig()
	short.Servers[0].Locations = short.Servers[0].Locations[:2]
	deps.LiveSnapshot = func() server.LiveSnapshot {
		return server.LiveSnapshot{EffectiveConfig: f.cfg, RawConfig: short, Generation: 1}
	}
	s = newTestServer(t, config.AdminConfig{}, deps)
	_, d, body = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api//x","request_id":"r1"}`, context.Background())
	if d.Code == adminapi.DiagnosisAmbiguous || d.Evidence[0].Selected != nil {
		t.Fatalf("misaligned redirect: %s", body)
	}
}

func TestDiagnoseRejectsInvalidScheme(t *testing.T) {
	f := newDiagnoseFixture()
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	status, _, body := diagnoseRequest(t, s, `{"scheme":"ftp","host":"127.0.0.1:18081","path":"/api/"}`, context.Background())
	if status != http.StatusBadRequest || !strings.Contains(body, "scheme must be http or https") {
		t.Fatalf("invalid scheme: status %d, body %s", status, body)
	}
}

func TestDiagnoseWithoutTailOrConfig(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.RecentLogs = nil
	s := newTestServer(t, config.AdminConfig{}, deps)
	if _, d, _ := diagnoseRequest(t, s, s1Body, context.Background()); d.Code != adminapi.DiagnosisMalformed {
		t.Fatalf("no tail: %s", d.Code)
	}
	s = newTestServer(t, config.AdminConfig{}, Deps{RecentLogs: f.deps().RecentLogs})
	if _, d, _ := diagnoseRequest(t, s, s1Body, context.Background()); d.Code != adminapi.DiagnosisMalformed || !strings.Contains(d.Summary, "no serving configuration") {
		t.Fatalf("no snapshot: %s %s", d.Code, d.Summary)
	}
}

// TestDiagnoseNeverShowsResolvedSecrets routes on a configuration whose
// targets carry an expanded secret and checks that the finding shows only
// the published, unresolved form, with literal URL credentials redacted.
func TestDiagnoseNeverShowsResolvedSecrets(t *testing.T) {
	const canary = "diag-canary-7f3a9c"
	raw := diagnoseFixtureConfig()
	raw.Servers[0].Locations[2].ProxyPass = "http://${env:DIAG_TARGET}"
	raw.Servers[0].Locations[0].ProxyPass = "http://ops:" + canary + "@127.0.0.1:18082/?key=" + canary
	eff := diagnoseFixtureConfig()
	eff.Servers[0].Locations[2].ProxyPass = "http://" + canary + ".internal:18082"
	eff.Servers[0].Locations[0].ProxyPass = raw.Servers[0].Locations[0].ProxyPass
	// A pool reference carrying a query, and absolute-path and
	// protocol-relative redirects carrying credentials, query and fragment.
	extra := []config.LocationConfig{
		{Match: config.MatchConfig{Type: "exact", Path: "/pool/"}, ProxyPass: "http://backend?token=" + canary},
		{Match: config.MatchConfig{Type: "exact", Path: "/go/"}, Redirect: "/login?next=" + canary + "#" + canary},
		{Match: config.MatchConfig{Type: "exact", Path: "/away/"}, Redirect: "//ops:" + canary + "@example.test/x?k=" + canary},
	}
	for _, c := range []*config.Config{raw, eff} {
		c.Servers[0].Locations = append(c.Servers[0].Locations, extra...)
		c.Upstreams = []config.UpstreamConfig{{Name: "backend", Servers: []config.UpstreamServer{{Address: "127.0.0.1:18083"}}}}
	}
	f := newDiagnoseFixture()
	f.record("diag-s1", 200, "")
	f.record("diag-root", 502, "upstream_connect_failed")
	f.logs[1].Path = "/"
	deps := f.deps()
	deps.LiveSnapshot = func() server.LiveSnapshot {
		return server.LiveSnapshot{EffectiveConfig: eff, RawConfig: raw, EffectiveVersion: "ev1:gen1", Generation: 1, ActivatedAt: f.activated}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	for _, body := range []string{
		s1Body,
		`{"host":"127.0.0.1:18081","path":"/api/","intended_target":"http://` + canary + `.internal:18082"}`,
		`{"host":"127.0.0.1:18081","path":"/","request_id":"diag-root"}`,
		`{"host":"127.0.0.1:18081","path":"/pool/"}`,
		`{"host":"127.0.0.1:18081","path":"/go/"}`,
		`{"host":"127.0.0.1:18081","path":"/away/"}`,
	} {
		_, d, out := diagnoseRequest(t, s, body, context.Background())
		// The caller's own intended_target is echoed in the scope; nothing else
		// may carry the canary.
		out = strings.ReplaceAll(out, `"intended_target":"http://`+canary+`.internal:18082"`, "")
		if strings.Contains(out, canary) {
			t.Fatalf("finding discloses the canary:\n%s", out)
		}
		if d.Simulation.Intent == "matches" {
			t.Fatalf("intent must not compare against the resolved target: %+v", d.Simulation)
		}
	}
	queryTarget := `{"host":"127.0.0.1:18081","path":"/pool/","intended_target":"http://backend?token=` + canary + `"}`
	_, d, out := diagnoseRequest(t, s, queryTarget, context.Background())
	out = strings.ReplaceAll(out, `"intended_target":"http://backend?token=`+canary+`"`, "")
	if strings.Contains(out, canary) || d.Simulation.Intent != "unknown" {
		t.Fatalf("redaction must prevent an intent comparison without exposing the target: %s", out)
	}
	_, d, _ = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/pool/","intended_target":"backend"}`, context.Background())
	if d.Simulation.Intent != "matches" {
		t.Fatalf("a known pool name remains comparable after target redaction: %+v", d.Simulation)
	}
	_, d, _ = diagnoseRequest(t, s, s1Body, context.Background())
	if got := d.Evidence[0].Selected.Target; got != "http://${env:DIAG_TARGET}" {
		t.Fatalf("selection shows %q, want the unresolved reference", got)
	}
	_, d, _ = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/","request_id":"diag-root"}`, context.Background())
	if got := d.Evidence[0].Selected.Target; got != "http://REDACTED@127.0.0.1:18082/?REDACTED" {
		t.Fatalf("literal credentials: %q", got)
	}
	for path, want := range map[string]adminapi.DiagnosisSelection{
		"/pool/": {Target: "http://backend?REDACTED", Upstream: "backend"},
		"/go/":   {Target: "/login?REDACTED"},
		"/away/": {Target: "//REDACTED@example.test/x?REDACTED"},
	} {
		_, d, _ = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"`+path+`"}`, context.Background())
		if sel := d.Evidence[0].Selected; sel == nil || sel.Target != want.Target || sel.Upstream != want.Upstream {
			t.Fatalf("%s selection = %+v, want target %q upstream %q", path, sel, want.Target, want.Upstream)
		}
	}

	// Misaligned published and serving configurations show no selection.
	short := diagnoseFixtureConfig()
	short.Servers[0].Locations = short.Servers[0].Locations[:2]
	deps.LiveSnapshot = func() server.LiveSnapshot {
		return server.LiveSnapshot{EffectiveConfig: eff, RawConfig: short, Generation: 2}
	}
	s = newTestServer(t, config.AdminConfig{}, deps)
	if _, d, out := diagnoseRequest(t, s, s1Body, context.Background()); d.Evidence[0].Selected != nil || strings.Contains(out, canary) {
		t.Fatalf("misaligned configs must withhold the selection: %s", out)
	}
}

func TestDiagnoseUnresolvedTargetIntent(t *testing.T) {
	for _, tc := range []struct {
		name, raw, effective, intended string
	}{
		{"whole environment reference", "${env:TARGET_URL}", diagPortal, diagPortal},
		{"embedded environment reference", "http://${env:TARGET_HOST}:18082", diagPortal, diagPortal},
		{"file reference", "http://${file:/target-host}:18082", diagPortal, diagPortal},
		{"different intended target", "${env:TARGET_URL}", diagPortal, diagAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			raw, effective := diagnoseFixtureConfig(), diagnoseFixtureConfig()
			raw.Servers[0].Locations[2].ProxyPass = tc.raw
			effective.Servers[0].Locations[2].ProxyPass = tc.effective
			f.record("diag-s1", 200, "")
			deps := f.deps()
			deps.LiveSnapshot = func() server.LiveSnapshot {
				return server.LiveSnapshot{EffectiveConfig: effective, RawConfig: raw, EffectiveVersion: "ev1:gen1", Generation: 1, ActivatedAt: f.activated}
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			body := `{"host":"127.0.0.1:18081","path":"/api/","request_id":"diag-s1","intended_target":"` + tc.intended + `"}`
			status, d, out := diagnoseRequest(t, s, body, context.Background())
			if status != 200 || d.Simulation.Intent != "unknown" || d.Code != adminapi.DiagnosisTargetUnattributed {
				t.Fatalf("unresolved target must not be compared: %s", out)
			}
			if d.Evidence[0].Selected == nil || d.Evidence[0].Selected.Target != tc.raw {
				t.Fatalf("selection does not retain the published target: %s", out)
			}
		})
	}
}

// TestDiagnoseHeaderAndQueryPredicatesAreIndeterminate covers routes the
// diagnosis cannot decide: it takes no headers or query, so a predicate on a
// visited candidate could change the winner.
func TestDiagnoseHeaderAndQueryPredicatesAreIndeterminate(t *testing.T) {
	v := "canary"
	cases := map[string]config.MatchConfig{
		"header":  {Type: "exact", Path: "/api/", Headers: []config.HeaderMatch{{Name: "X-Tenant", Op: "exact", Value: &v}}},
		"query":   {Type: "exact", Path: "/api/", Query: []config.QueryMatch{{Name: "tenant", Op: "exact", Value: &v}}},
		"present": {Type: "exact", Path: "/api/", Headers: []config.HeaderMatch{{Name: "X-Tenant", Op: "present"}}},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg.Servers[0].Locations = append(f.cfg.Servers[0].Locations, config.LocationConfig{Match: m, ProxyPass: diagAPI})
			f.cfg.Servers[0].Locations[2], f.cfg.Servers[0].Locations[3] = f.cfg.Servers[0].Locations[3], f.cfg.Servers[0].Locations[2]
			f.record("diag-s1", 200, "")
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			_, d, out := diagnoseRequest(t, s, s1Body, context.Background())
			if d.Code != adminapi.DiagnosisRouteIndeterminate || d.Conclusion != adminapi.ConclusionUnknown || d.Evidence[0].Selected != nil {
				t.Fatalf("got %s: %s", d.Code, out)
			}
			if !strings.Contains(d.Summary, "exact location /api/ match.") || d.NextCheck.Docs != diagnose.DocsPredicates || strings.Contains(out, v) {
				t.Fatalf("summary/next check: %s", out)
			}
			if len(d.Evidence) != 2 || d.Evidence[1].Status != 200 {
				t.Fatalf("the observed outcome must still be shown: %+v", d.Evidence)
			}
		})
	}
	// A method predicate is evaluated, because the scope carries the method.
	f := newDiagnoseFixture()
	f.cfg.Servers[0].Locations[2].Match.Methods = []string{"POST"}
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	if _, d, _ := diagnoseRequest(t, s, s1Body, context.Background()); d.Code == adminapi.DiagnosisRouteIndeterminate || d.Evidence[0].Selected.Match != "/api/" || d.Evidence[0].Selected.MatchType != "prefix" {
		t.Fatalf("method predicate: %+v", d)
	}
}

func TestRouteTestAndDiagnoseExplainNamedDownloadHEADRefusal(t *testing.T) {
	for _, tc := range []struct {
		name           string
		explicitHEAD   bool
		requiredHeader bool
		wantAction     string
	}{
		{name: "pacing policy only", wantAction: adminapi.DiagnosisActionPacingMethodRefusal},
		{name: "normal HEAD wins", explicitHEAD: true, wantAction: "proxy"},
		{name: "POST lookup depends on a header", requiredHeader: true, wantAction: adminapi.DiagnosisActionPacingMethodRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536,
				Subpools: map[string]config.PacingSubpoolConfig{"media": {RateBytesPerSecond: 500, BurstBytes: 65536}},
			}
			match := config.MatchConfig{Type: "exact", Path: "/submit", Methods: []string{http.MethodPost, http.MethodOptions}}
			if tc.requiredHeader {
				match.Headers = []config.HeaderMatch{{Name: "X-Tenant", Op: "present"}}
			}
			f.cfg.Servers[0].Locations = []config.LocationConfig{
				{Match: match, ProxyPass: diagAPI, DownloadPacingSubpool: "media", DownloadPacingPost: true},
			}
			if tc.explicitHEAD {
				f.cfg.Servers[0].Locations = append(f.cfg.Servers[0].Locations, config.LocationConfig{
					Match: config.MatchConfig{Type: "exact", Path: "/submit", Methods: []string{http.MethodHead}}, ProxyPass: diagPortal,
				})
			}
			deps := f.deps()
			deps.LoadConfig = func() (*config.Config, error) { return f.cfg, nil }
			s := newTestServer(t, config.AdminConfig{}, deps)
			out := postRouteTest(t, s, `{"method":"HEAD","path":"/submit","host":"127.0.0.1","headers":{"X-Tenant":"sample"}}`)
			if !out.Matched || out.Action != tc.wantAction {
				t.Fatalf("unexpected Route Test resolution: %+v", out)
			}
			if !tc.explicitHEAD && (out.Target != "" || out.Upstream != "" || !strings.Contains(out.Explanation, "405 with Allow: POST")) {
				t.Fatalf("Route Test portrayed refusal as application dispatch: %+v", out)
			}
			status, d, body := diagnoseRequest(t, s, `{"method":"HEAD","path":"/submit","host":"127.0.0.1"}`, t.Context())
			if status != http.StatusOK || len(d.Evidence) == 0 {
				t.Fatalf("Diagnose status %d: %s", status, body)
			}
			selected := d.Evidence[0].Selected
			if tc.requiredHeader {
				if d.Code != adminapi.DiagnosisRouteIndeterminate || selected != nil || !strings.Contains(d.Summary, "match.headers") {
					t.Fatalf("Diagnose ignored fallback predicate: %s", body)
				}
				return
			}
			if selected == nil || selected.Action != tc.wantAction {
				t.Fatalf("Diagnose lost policy-only route or HEAD precedence: %s", body)
			}
			if tc.explicitHEAD {
				if selected.LocationIndex != 1 || selected.Target != diagPortal {
					t.Fatalf("Diagnose did not select the explicit HEAD proxy: %s", body)
				}
			} else if selected.Target != "" || selected.Upstream != "" ||
				!strings.Contains(d.Summary, "405 with Allow: POST") || d.Freshness.State == "current" {
				t.Fatalf("Diagnose portrayed simulated refusal as dispatch or observation: %s", body)
			}
		})
	}
}

func TestRouteTestAndDiagnoseExplainNamedUploadMethodRefusal(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{"media": {RateBytesPerSecond: 500, BurstBytes: 65536}},
	}
	f.cfg.Servers[0].Locations = []config.LocationConfig{{
		Match: config.MatchConfig{Type: "exact", Path: "/upload"}, ProxyPass: diagAPI,
		UploadPacingSubpool: "media", UploadPacingMethods: []string{http.MethodPut},
		CORS: &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}, AllowedMethods: []string{http.MethodPut}},
	}}
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return f.cfg, nil }
	s := newTestServer(t, config.AdminConfig{}, deps)
	const get = `{"method":"GET","path":"/upload","host":"127.0.0.1"}`
	out := postRouteTest(t, s, get)
	if !out.Matched || out.Action != adminapi.DiagnosisActionPacingMethodRefusal || out.Target != "" ||
		!strings.Contains(out.Explanation, "GET receives 405 with Allow: PUT") {
		t.Fatalf("Route Test portrayed named upload refusal as proxy dispatch: %+v", out)
	}
	if out := postRouteTest(t, s, `{"method":"PUT","path":"/upload","host":"127.0.0.1"}`); out.Action != "proxy" {
		t.Fatalf("the allowed method lost its proxy action: %+v", out)
	}
	status, d, body := diagnoseRequest(t, s, get, t.Context())
	if status != http.StatusOK || len(d.Evidence) == 0 || d.Evidence[0].Selected == nil ||
		d.Evidence[0].Selected.Action != adminapi.DiagnosisActionPacingMethodRefusal ||
		!strings.Contains(d.Summary, "GET receives 405 with Allow: PUT") {
		t.Fatalf("Diagnose lost the named upload refusal: %d %s", status, body)
	}
	out = postRouteTest(t, s, `{"method":"OPTIONS","path":"/upload","host":"127.0.0.1","headers":{"Origin":"https://example.test","Access-Control-Request-Method":"PUT"}}`)
	if out.Target != "" || !strings.Contains(out.Explanation, "Approved, bodyless CORS preflight") {
		t.Fatalf("Route Test hid the preflight exception: %+v", out)
	}
	status, d, body = diagnoseRequest(t, s, `{"method":"OPTIONS","path":"/upload","host":"127.0.0.1"}`, t.Context())
	if status != http.StatusOK || d.Code != adminapi.DiagnosisRouteIndeterminate ||
		!strings.Contains(d.Summary, "CORS preflight") {
		t.Fatalf("Diagnose assumed an outcome without preflight headers: %d %s", status, body)
	}
}

func TestDiagnoseOPTIONSWithPotentialCORSPreflight(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "CORS disabled"
		if enabled {
			name = "CORS enabled"
		}
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture()
			srv := &f.cfg.Servers[0]
			srv.Locations[2].Match.Methods = []string{http.MethodGet}
			srv.Locations[2].CORS = &config.CORSConfig{
				Enabled: enabled, AllowedOrigins: []string{"https://app.example.test"},
			}
			rt, err := router.New(f.cfg, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodOptions, "http://"+srv.Listen+"/api/", nil)
			r.Header.Set("Origin", "https://app.example.test")
			r.Header.Set("Access-Control-Request-Method", http.MethodGet)
			wantLocation := 1
			if enabled {
				wantLocation = 2
			}
			if _, loc, ok := rt.Select(srv.Listen, r); !ok || loc != wantLocation {
				t.Fatalf("serving router selected location %d (matched %v), want %d", loc, ok, wantLocation)
			}
			f.record("diag-options", http.StatusNoContent, "")
			f.logs[0].Method = http.MethodOptions
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, out := diagnoseRequest(t, s, `{"method":"OPTIONS","host":"127.0.0.1:18081","path":"/api/","request_id":"diag-options"}`, context.Background())
			if status != http.StatusOK || len(d.Evidence) != 2 || d.Evidence[1].Status != http.StatusNoContent {
				t.Fatalf("missing observed outcome: %d %s", status, out)
			}
			sel := d.Evidence[0].Selected
			if enabled {
				if d.Code != adminapi.DiagnosisRouteIndeterminate || d.Conclusion != adminapi.ConclusionUnknown ||
					sel != nil || !strings.Contains(d.Summary, "CORS preflight (Origin and Access-Control-Request-Method)") {
					t.Fatalf("expected indeterminate preflight selection: %s", out)
				}
			} else if sel == nil || sel.MatchType != "prefix" || sel.Target != diagAPI {
				t.Fatalf("expected determinate fallback with CORS disabled: %s", out)
			}
		})
	}
}

func TestDiagnoseReportsListenerHTTPSRedirect(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			f := newDiagnoseFixture()
			srv := &f.cfg.Servers[0]
			srv.RedirectHTTPS = code
			called := false
			rt, err := router.New(f.cfg, map[string]router.Builder{
				router.ActionProxy: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
					return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						called = true
						w.WriteHeader(http.StatusOK)
					}), nil
				},
			}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			rt.For(srv.Listen).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+srv.Listen+"/api/", nil))
			if rec.Code != code || rec.Header().Get("Location") != "https://127.0.0.1/api/" || called {
				t.Fatalf("serving response: status=%d location=%q proxy called=%v", rec.Code, rec.Header().Get("Location"), called)
			}
			f.record("diag-s1", rec.Code, "")
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, out := diagnoseRequest(t, s, s1Body, context.Background())
			if status != http.StatusOK || len(d.Evidence) != 2 || d.Evidence[1].Status != code {
				t.Fatalf("missing observed redirect: %d %s", status, out)
			}
			sel := d.Evidence[0].Selected
			if sel == nil || sel.Listen != srv.Listen || sel.MatchType != "listener" || sel.Match != "" ||
				sel.Action != adminapi.DiagnosisActionRedirectHTTPS || sel.Target != "" || sel.Upstream != "" ||
				d.Evidence[0].Candidates != 0 || d.Simulation.Intent != "unknown" {
				t.Fatalf("expected listener redirect, not proxy selection: %s", out)
			}
			if !strings.Contains(d.Summary, "redirects HTTP to HTTPS before selecting a location") ||
				!strings.Contains(d.NextCheck.Confirm, "redirect_https") || strings.Contains(out, diagPortal) {
				t.Fatalf("expected listener redirect explanation: %s", out)
			}
		})
	}

	t.Run("redirect precedes unevaluated predicates", func(t *testing.T) {
		f := newDiagnoseFixture()
		f.cfg.Servers[0].RedirectHTTPS = http.StatusPermanentRedirect
		f.cfg.Servers[0].Locations[2].Match.Headers = []config.HeaderMatch{{Name: "X-Tenant", Op: "present"}}
		s := newTestServer(t, config.AdminConfig{}, f.deps())
		_, d, out := diagnoseRequest(t, s, s1Body, context.Background())
		if d.Code == adminapi.DiagnosisRouteIndeterminate || d.Evidence[0].Selected == nil ||
			d.Evidence[0].Selected.Action != adminapi.DiagnosisActionRedirectHTTPS {
			t.Fatalf("listener redirect must precede location predicates: %s", out)
		}
	})
}

func TestDiagnoseReportsRedirectingRewrite(t *testing.T) {
	redirect := config.RewriteConfig{Pattern: "^/api/$", Replacement: "/login", Flag: "redirect"}
	permanent := redirect
	permanent.Flag = "permanent"
	for _, tt := range []struct {
		name      string
		rules     []config.RewriteConfig
		withdrawn bool
		status    int
		action    string
	}{
		{"redirect", []config.RewriteConfig{redirect}, false, http.StatusFound, adminapi.DiagnosisActionRewriteRedirect},
		{"permanent", []config.RewriteConfig{permanent}, false, http.StatusMovedPermanently, adminapi.DiagnosisActionRewriteRedirect},
		{"unmatched", []config.RewriteConfig{{Pattern: "^/other$", Replacement: "/login", Flag: "redirect"}}, false, http.StatusNoContent, "proxy"},
		{"internal then redirect", []config.RewriteConfig{
			{Pattern: "^/api/$", Replacement: "/stage"},
			{Pattern: "^/stage$", Replacement: "/login", Flag: "redirect"},
		}, false, http.StatusFound, adminapi.DiagnosisActionRewriteRedirect},
		{"break stops rewriting", []config.RewriteConfig{
			{Pattern: "^/api/$", Replacement: "/stage", Flag: "break"},
			{Pattern: "^/stage$", Replacement: "/login", Flag: "redirect"},
		}, false, http.StatusNoContent, "proxy"},
		{"last stops rewriting", []config.RewriteConfig{
			{Pattern: "^/api/$", Replacement: "/stage", Flag: "last"},
			{Pattern: "^/stage$", Replacement: "/login", Flag: "redirect"},
		}, false, http.StatusNoContent, "proxy"},
		{"withdrawal precedes rewrite", []config.RewriteConfig{redirect}, true, http.StatusForbidden, adminapi.DiagnosisActionWithdrawn},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			srv := &f.cfg.Servers[0]
			srv.Locations[2].Rewrites = tt.rules
			srv.Locations[2].Withdrawn = tt.withdrawn
			called := false
			rt, err := router.New(f.cfg, map[string]router.Builder{
				router.ActionProxy: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
					return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						called = true
						w.WriteHeader(http.StatusNoContent)
					}), nil
				},
			}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			rt.For(srv.Listen).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+srv.Listen+"/api/", nil))
			if rec.Code != tt.status || called != (tt.action == "proxy") {
				t.Fatalf("serving status=%d proxy called=%v", rec.Code, called)
			}
			if tt.action == adminapi.DiagnosisActionRewriteRedirect && rec.Header().Get("Location") != "/login" {
				t.Fatalf("redirect location=%q", rec.Header().Get("Location"))
			}
			f.record("diag-s1", rec.Code, "")
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, out := diagnoseRequest(t, s, s1Body, context.Background())
			if status != http.StatusOK || len(d.Evidence) != 2 || d.Evidence[1].Status != tt.status {
				t.Fatalf("missing observed response: %d %s", status, out)
			}
			sel := d.Evidence[0].Selected
			if sel == nil || sel.MatchType != "exact" || sel.Match != "/api/" || sel.Action != tt.action {
				t.Fatalf("incorrect effective action: %s", out)
			}
			if tt.action == adminapi.DiagnosisActionRewriteRedirect {
				if sel.Target != "" || sel.Upstream != "" || d.Simulation.Intent != "unknown" ||
					strings.Contains(out, diagPortal) || strings.Contains(d.Summary, "proxies") ||
					!strings.Contains(d.NextCheck.Confirm, "rewrite") {
					t.Fatalf("rewrite must not be reported as proxying: %s", out)
				}
			} else if tt.action == "proxy" && sel.Target != diagPortal {
				t.Fatalf("non-redirecting rewrite must retain proxy target: %s", out)
			}
		})
	}
}

func TestDiagnoseReportsEffectiveWithdrawal(t *testing.T) {
	f := newDiagnoseFixture()
	srv := &f.cfg.Servers[0]
	srv.Locations[2].Withdrawn = true
	rt, err := router.New(f.cfg, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	rt.For(srv.Listen).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+srv.Listen+"/api/", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("serving router returned %d, want 403", rec.Code)
	}
	f.record("diag-s1", rec.Code, "")
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	status, d, out := diagnoseRequest(t, s, s1Body, context.Background())
	if status != http.StatusOK || len(d.Evidence) != 2 || d.Evidence[1].Status != http.StatusForbidden {
		t.Fatalf("missing observed outcome: %d %s", status, out)
	}
	sel := d.Evidence[0].Selected
	if sel == nil || sel.Action != "withdrawn" || sel.MatchType != "exact" || sel.Match != "/api/" ||
		sel.Listen != srv.Listen || sel.Target != "" || sel.Upstream != "" || d.Simulation.Intent != "unknown" {
		t.Fatalf("expected matched withdrawal without an upstream target: %s", out)
	}
	if !strings.Contains(d.Summary, "withdrawn and returns 403") ||
		!strings.Contains(d.NextCheck.Confirm, "intentionally withdrawn") || strings.Contains(out, diagPortal) {
		t.Fatalf("expected withdrawal summary and next check: %s", out)
	}
}

// TestDiagnoseLossyTailFormsAreAmbiguous checks that equality on a redacted
// path or a truncated IPv6 host is not treated as a correlation.
func TestDiagnoseLossyTailFormsAreAmbiguous(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.Servers[0].Listen = "[::1]:18081"
	f.cfg.Servers[0].ServerNames = nil
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	host, path := observability.TailForm("[::1]:18081", "/api/")
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: host, Path: path, Status: 200, RequestID: "diag-v6"})
	_, d, out := diagnoseRequest(t, s, `{"host":"[::1]:18081","path":"/api/","request_id":"diag-v6"}`, context.Background())
	if d.Code != adminapi.DiagnosisAmbiguous || !strings.Contains(d.Summary, "other hosts share") {
		t.Fatalf("IPv6 host: %s", out)
	}

	f = newDiagnoseFixture()
	s = newTestServer(t, config.AdminConfig{}, f.deps())
	const id = "/api/550e8400-e29b-41d4-a716-446655440000"
	_, redacted := observability.TailForm("h", id)
	if redacted == id {
		t.Fatal("the fixture path is not redacted by the tail")
	}
	f.logs = append(f.logs, observability.LogEntry{Time: time.Now(), Method: "GET", Host: "127.0.0.1", Path: redacted, Status: 200, RequestID: "diag-r"})
	_, d, out = diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"`+id+`","request_id":"diag-r"}`, context.Background())
	if d.Code != adminapi.DiagnosisAmbiguous || !strings.Contains(d.Summary, "other paths share") {
		t.Fatalf("redacted path: %s", out)
	}
}

func TestDiagnoseRouterCompiledOncePerGeneration(t *testing.T) {
	var c diagnoseRouterCache
	cfg := diagnoseFixtureConfig()
	a, err := c.get(1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := c.get(1, cfg); b != a {
		t.Fatal("one generation must reuse its routing table")
	}
	if b, _ := c.get(2, diagnoseFixtureConfig()); b == a {
		t.Fatal("a new generation must compile its own routing table")
	}
	bad := diagnoseFixtureConfig()
	bad.Servers[0].Locations[0].Match = config.MatchConfig{Type: "regex", Path: "("}
	if _, err := c.get(3, bad); err == nil {
		t.Fatal("an invalid regex must fail the build")
	}
}

func TestRedactTarget(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:18082":                 "http://127.0.0.1:18082",
		"http://${env:HOST}:80/p":                "http://${env:HOST}:80/p",
		"http://u:p{w@h:80/p?k=v#f":              "http://REDACTED@h:80/p?REDACTED",
		"http://u:${env:PW}@h":                   "http://REDACTED@h",
		"https://h/p#frag":                       "https://h/p?REDACTED",
		"grpc://user@h:9000?token=secret-canary": "grpc://REDACTED@h:9000?REDACTED",
		"http://pool?token=x":                    "http://pool?REDACTED",
		"/login?next=x#y":                        "/login?REDACTED",
		"login#x":                                "login?REDACTED",
		"//u:p@h/x?y":                            "//REDACTED@h/x?REDACTED",
		"/a/b?c=http://u:p@h":                    "/a/b?REDACTED",
		"127.0.0.1:9000?x=1":                     "127.0.0.1:9000?REDACTED",
		"unix:/run/app.sock":                     "unix:/run/app.sock",
		"/srv/www":                               "/srv/www",
		"302":                                    "302",
	} {
		if got := redactTarget(in); got != want {
			t.Errorf("redactTarget(%q) = %q, want %q", in, got, want)
		}
	}
	raw := &config.Config{Upstreams: []config.UpstreamConfig{{Name: "pool"}}}
	for _, tc := range []struct{ action, target, want string }{
		{"proxy", "http://pool?token=x", "pool"},
		{"grpc", "grpc://pool/svc", "pool"},
		{"proxy", "http://u:p@pool", ""},
		{"proxy", "http://other", ""},
		{"redirect", "http://pool", ""},
		{"proxy", "/pool", ""},
	} {
		if _, got, _ := diagnoseTarget(raw, tc.action, tc.target); got != tc.want {
			t.Errorf("diagnoseTarget(%s, %q) upstream = %q, want %q", tc.action, tc.target, got, tc.want)
		}
	}
}
