// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/waf"
)

func TestDiagnoseLifecycleBindsOneCompletedExchange(t *testing.T) {
	const id = "lifecycle-fixture"
	const body = `{"question":"lifecycle","host":"127.0.0.1","path":"/api/","request_id":"` + id + `"}`
	f := newDiagnoseFixture()
	f.cfg.Servers[0].Locations[2].RouteID = new("api")
	f.record(id, http.StatusOK, "")
	r := &f.logs[0]
	r.Generation, r.ServingListener, r.RouteID = 1, f.cfg.Servers[0].Listen, "api"
	r.Attempts = []observability.UpstreamAttemptEntry{
		{N: 1, Backend: "127.0.0.1:9001", Outcome: "upstream_connect_failed"},
		{N: 2, Backend: "127.0.0.1:9002", Outcome: "response", Status: http.StatusOK},
	}
	r.AttemptsTotal, r.Responder = 2, r.Attempts[1].Backend
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	code, d, _ := diagnoseRequest(t, s, body, t.Context())
	l := d.Lifecycle
	if code != http.StatusOK || d.Code != adminapi.DiagnosisLifecycleObserved || l == nil ||
		l.RouteID != "api" || l.LastStage != "upstream" || l.DispatchState != "observed" ||
		l.Status != http.StatusOK || len(l.Attempts) != 2 || l.Attempts[0].Backend != r.Attempts[0].Backend ||
		l.Responder != r.Responder || d.Scope.Listen != r.ServingListener {
		t.Fatalf("request retry and response lost native evidence: %+v", d)
	}
	if code, d, raw := diagnoseRequest(t, s, `{"question":"lifecycle","host":"127.0.0.1","path":"/wrong","request_id":"`+id+`"}`, t.Context()); code != http.StatusOK || d.Code != adminapi.DiagnosisAmbiguous || d.Lifecycle != nil {
		t.Fatalf("wrong scope exposed record: %d %s", code, raw)
	}
	r.AttemptsTotal, r.AttemptsTruncated = 3, true
	_, d, _ = diagnoseRequest(t, s, body, t.Context())
	if l := d.Lifecycle; l == nil || l.DispatchState != "partial" || l.Responder != "" || l.Status != http.StatusOK {
		t.Fatalf("a truncated attempt list invented a responder or discarded the independent status: %+v", l)
	}
	f.logs = append(f.logs, *r)
	_, d, _ = diagnoseRequest(t, s, body, t.Context())
	if d.Code != adminapi.DiagnosisAmbiguous || d.Lifecycle != nil || len(d.Evidence) != 0 {
		t.Fatalf("duplicate request ID disclosed exact evidence: %+v", d)
	}
	f.logs = f.logs[:1]
	original := f.logs[0]
	for _, tc := range []struct {
		name, want string
		alter      func(*observability.LogEntry)
	}{
		{"missing generation", adminapi.DiagnosisObservationUnavailable, func(e *observability.LogEntry) { e.Generation = 0 }},
		{"previous generation", adminapi.DiagnosisStaleGeneration, func(e *observability.LogEntry) { e.Generation++ }},
		{"unbound route", adminapi.DiagnosisAmbiguous, func(e *observability.LogEntry) { e.RouteID = "wrong" }},
		{"contradictory responder", adminapi.DiagnosisInconsistent, func(e *observability.LogEntry) {
			e.AttemptsTruncated, e.AttemptsTotal, e.Responder = false, 2, "wrong"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.logs[0] = original
			tc.alter(&f.logs[0])
			_, got, raw := diagnoseRequest(t, s, body, t.Context())
			if got.Code != tc.want || got.Lifecycle != nil || len(got.Evidence) != 0 {
				t.Fatalf("inexact exchange was not refused: %s", raw)
			}
		})
	}
	f.logs[0] = original
	reads := f.logReads.Load()
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead}})
	_, d, _ = diagnoseRequest(t, s, body, statusOnly)
	if d.Code != adminapi.DiagnosisPermissionDenied || d.Lifecycle != nil || f.logReads.Load() != reads {
		t.Fatalf("unauthorized read looked up the exchange: %+v", d)
	}
	f.bumpOnLog = true
	_, d, _ = diagnoseRequest(t, s, body, t.Context())
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Lifecycle != nil || len(d.Evidence) != 0 {
		t.Fatalf("live publication superseded the read: %+v", d)
	}
}

func TestDiagnoseLifecycleDistinguishesMissingAndBoundedTailEvidence(t *testing.T) {
	const body = `{"question":"lifecycle","host":"127.0.0.1","path":"/api/","request_id":"missing"}`
	for _, tc := range []struct {
		name, want, detail string
		disabled           bool
		entries            []observability.LogEntry
	}{
		{
			name: "disabled", want: adminapi.DiagnosisObservationUnavailable,
			detail: "disabled or unavailable", disabled: true,
		},
		{
			name: "full with no match", want: adminapi.DiagnosisObservationUnavailable,
			detail: "may have been evicted", entries: make([]observability.LogEntry, diagnose.MaxRecords),
		},
		{
			name: "over byte budget", want: adminapi.DiagnosisLimitReached,
			detail: "exceeded its evidence budget", entries: []observability.LogEntry{{Path: strings.Repeat("a", diagnose.MaxBytes)}},
		},
		{
			name: "unreadable timestamp", want: adminapi.DiagnosisObservationUnavailable,
			detail: "could not be read", entries: []observability.LogEntry{{Time: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg.Observability.AccessLog.Enabled = new(!tc.disabled)
			deps := f.deps()
			deps.RecentLogs = func(int) []observability.LogEntry {
				if tc.disabled {
					t.Error("the disabled access tail was read")
				}
				return tc.entries
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			status, d, raw := diagnoseRequest(t, s, body, t.Context())
			if status != http.StatusOK || d.Code != tc.want || !strings.Contains(raw, tc.detail) ||
				d.Lifecycle != nil || len(d.Evidence) != 0 || !strings.Contains(d.NextCheck.Confirm, "triage") {
				t.Fatalf("unavailable exact evidence did not refuse with a triage fallback: %d %s", status, raw)
			}
		})
	}
}

func TestDiagnoseLifecycleCacheUsesNativeScopeAndGrant(t *testing.T) {
	const id, route, listen = "cache-fixture", "cached", "127.0.0.1:18081"
	body := `{"question":"lifecycle","host":"example.com","path":"/app/page","request_id":"` + id + `"}`
	for _, tc := range []struct {
		name, want              string
		token                   string
		samples, many, wantTool bool
		reads                   int
	}{
		{name: "verified exact decision", want: "observed", token: cacheLegacyToken, samples: true, wantTool: true, reads: 1},
		{name: "disabled cache samples", want: "unavailable", token: cacheLegacyToken},
		{name: "no inspection credential", want: "not_authorized", samples: true},
		{name: "combined evidence exceeds budget", want: "partial", token: cacheLegacyToken, samples: true, many: true, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(tc.samples)
			cfg.Servers[0].Locations[1].RouteID = new(route)
			now := time.Now().Add(-time.Second)
			decision := cache.CacheDecision{
				Reason: "fresh_hit", Stage: "reuse", Host: "example.com", Path: "/app/page",
				ObservedAt: now.Add(time.Millisecond), RequestID: id, Exchange: 17, Method: http.MethodGet,
				Listen: listen, Generation: 1, HasQuery: true,
			}
			inspector := &countingInspector{decisions: []cache.CacheDecision{decision}}
			if tc.many {
				filler := decision
				filler.Exchange++
				filler.ClientPath = "/" + strings.Repeat("a", 4095)
				for range diagnose.MaxBytes / len(filler.ClientPath) {
					inspector.decisions = append(inspector.decisions, filler)
				}
			}
			deps := cacheDiagnoseDeps(cfg, inspector)
			deps.RecentLogs = func(int) []observability.LogEntry {
				return []observability.LogEntry{{
					Time: now, Method: http.MethodGet, Host: "example.com", Path: "/app/page",
					Status: http.StatusOK, RequestID: id, RouteID: route, CacheExchange: 17,
					ServingListener: listen, Generation: 1,
				}}
			}
			s := newTestServer(t, config.AdminConfig{Token: tc.token}, deps)
			var status int
			var d adminapi.Diagnosis
			var raw string
			if tc.token == "" {
				status, d, raw = diagnoseRequest(t, s, body, t.Context())
			} else {
				status, d, raw = cacheDiagnose(t, s.routes(), tc.token, body)
			}
			if status != http.StatusOK || d.Lifecycle == nil || d.Lifecycle.CacheState != tc.want || inspector.calls != tc.reads {
				t.Fatalf("cache scope = %d %s, reads=%d", status, raw, inspector.calls)
			}
			if tc.wantTool {
				if d.CacheTool == nil || d.CacheTool.Host != "example.com" || d.CacheTool.RouteID != route ||
					d.CachePurge != nil || d.Lifecycle.DispatchState != "not_run" || len(d.Evidence) != 1 ||
					d.Evidence[0].Decision == nil || !d.Evidence[0].Decision.HasQuery {
					t.Fatalf("native cache correlation did not yield display-only context: %s", raw)
				}
				cacheBody := strings.Replace(body, `"question":"lifecycle"`, `"question":"cache"`, 1)
				_, direct, raw := cacheDiagnose(t, s.routes(), tc.token, cacheBody)
				if direct.Code != adminapi.DiagnosisCacheReuseObserved || direct.CacheTool == nil ||
					*direct.CacheTool != *d.CacheTool || direct.CachePurge != nil {
					t.Fatalf("cache finding lost native display context or offered a purge: %s", raw)
				}
				inspector.decisions[0].Exchange++
				_, direct, raw = cacheDiagnose(t, s.routes(), tc.token, cacheBody)
				if direct.CacheTool != nil {
					t.Fatalf("another cache exchange offered context: %s", raw)
				}
			} else if d.CacheTool != nil || len(d.Evidence) != 0 || d.Lifecycle.DispatchState == "not_run" {
				t.Fatalf("unverified cache context affected the result: %s", raw)
			}
		})
	}
}

func TestDiagnoseLifecycleWAFRejectsContradictoryOwnerEvidence(t *testing.T) {
	const id = "lifecycle-waf"
	const body = `{"question":"lifecycle","host":"127.0.0.1","path":"/api/","request_id":"` + id + `"}`
	const event = "wev_0123456789abcdef0123456789abcdef"
	digest := "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64)
	for _, tc := range []struct {
		name, want                  string
		eventStatus                 int
		attempt, missing, truncated bool
	}{
		{name: "owner proves a stop", want: "blocked", eventStatus: 403},
		{name: "contradictory status", want: "conflicting", eventStatus: 406},
		{name: "contradictory attempt", want: "conflicting", eventStatus: 403, attempt: true},
		{name: "event evicted", want: "not_observed", missing: true},
		{name: "event search truncated", want: "partial", truncated: true, eventStatus: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg.Servers[0].Locations[2].RouteID = new("api")
			f.record(id, http.StatusForbidden, "")
			r := &f.logs[0]
			r.Generation, r.ServingListener, r.RouteID, r.WAFEventID = 1, f.cfg.Servers[0].Listen, "api", event
			if tc.attempt {
				r.AttemptsTotal = 1
				r.Attempts = []observability.UpstreamAttemptEntry{{N: 1, Backend: "127.0.0.1:9001", Outcome: "upstream_connect_failed"}}
			}
			deps := f.deps()
			deps.WAFCompiled = true
			deps.WAFInvestigation = func(filter waf.InvestigationFilter) waf.InvestigationSnapshot {
				if filter.EventID != event {
					t.Errorf("wrong native event lookup: %+v", filter)
				}
				if tc.missing {
					return waf.InvestigationSnapshot{Enabled: true}
				}
				return waf.InvestigationSnapshot{Enabled: true, Scanned: 1, ScanTruncated: tc.truncated, Events: []waf.TransactionEvent{{
					EventID: event, Time: r.Time, Generation: 1, Mode: "block", Outcome: waf.OutcomeInterruptedRequest,
					PolicyDigest: digest, ClientStatus: tc.eventStatus, Route: waf.RouteAttribution{Scope: "global"},
				}}}
			}
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
				return &WAFEffectivePolicy{Generation: 1, Global: &WAFPolicySummary{PolicyDigest: digest}}
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			status, d, raw := diagnoseRequest(t, s, body, t.Context())
			if status != http.StatusOK || d.Lifecycle == nil || d.Lifecycle.WAFState != tc.want {
				t.Fatalf("WAF scope = %d %s", status, raw)
			}
			if tc.want == "blocked" {
				if d.Lifecycle.DispatchState != "not_run" || len(d.Evidence) != 1 || d.Evidence[0].WAF == nil {
					t.Fatalf("a retained stop did not establish non-dispatch: %s", raw)
				}
			} else if d.Lifecycle.DispatchState == "not_run" || len(d.Evidence) != 0 {
				t.Fatalf("insufficient WAF evidence affected dispatch: %s", raw)
			}
		})
	}
}
