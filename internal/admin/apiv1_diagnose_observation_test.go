// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"jul/internal/adminapi"
	"jul/internal/adminoidc/oidctest"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/versionid"
	"jul/internal/waf"
)

func TestDiagnosisRetainsAndChargesPrivateRateEvidence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := middleware.NewRateLimiterStore(ctx, time.Minute, time.Minute)
	tail := observability.NewLogTail(1)
	limiter := store.ObservedRateLimit("route", 3, 5, middleware.RateOwnerRoute, "route-a", "header:X-Client", nil)
	handler := middleware.RequestID()(middleware.AccessLog(tail)(limiter(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	req.Header.Set("X-Client", "private-value")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	entry := tail.Snapshot(1)[0]
	wire, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "route-a") || strings.Contains(string(wire), "private-value") {
		t.Fatal("private rate evidence leaked into the public log entry")
	}
	record := diagnosisLogRecord(entry)
	if record.RateDecision == nil || !record.RateDecision.MatchesRoute("route-a", 3, 5, "header:X-Client") ||
		!record.RateDecision.Allowed() {
		t.Fatal("diagnosis did not retain the owner-bound decision")
	}
	want := len(wire) + len(entry.ClientPath) + len(entry.ServingListener) + 5 + record.RateDecision.EvidenceBytes()
	if got := diagnosisLogBytes(entry, wire); got != want {
		t.Fatalf("diagnosis evidence budget charge = %d, want %d", got, want)
	}
}

func TestDiagnoseTrafficBindsRouteRatePolicy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	decision := func(owner middleware.RateDecisionOwner, route, key string, allowed bool) *middleware.RateDecision {
		t.Helper()
		store := middleware.NewRateLimiterStore(ctx, time.Minute, time.Minute)
		tail := observability.NewLogTail(2)
		limit := store.ObservedRateLimit("route", 1, 1, owner, route, key, nil)
		handler := middleware.RequestID()(middleware.AccessLog(tail)(limit(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
		for i := 0; i < 2; i++ {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
		}
		for _, entry := range tail.Snapshot(2) {
			if entry.RateDecision != nil && entry.RateDecision.Allowed() == allowed {
				return entry.RateDecision
			}
		}
		t.Fatal("limiter did not record the expected decision")
		return nil
	}
	allowed := decision(middleware.RateOwnerRoute, "route-a", "ip", true)
	refused := decision(middleware.RateOwnerRoute, "route-a", "ip", false)
	global := decision(middleware.RateOwnerGlobal, "", "ip", true)
	preflight := decision(middleware.RateOwnerPreflight, "", "ip", true)
	wrongKey := decision(middleware.RateOwnerRoute, "route-a", "header:X-Client", true)
	wrongRoute := decision(middleware.RateOwnerRoute, "route-b", "ip", true)
	const body = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	for _, tc := range []struct {
		name        string
		decision    *middleware.RateDecision
		status      int
		flag        middleware.TrafficDecision
		alter       func(*diagnoseFixture)
		wantCode    string
		wantOutcome string
		wantBound   bool
	}{
		{"allowed", allowed, 200, 0, nil, adminapi.DiagnosisTrafficObserved, "allowed", true},
		{"allowed with upstream 429", allowed, 429, 0, nil, adminapi.DiagnosisTrafficObserved, "allowed", true},
		{"refused", refused, 429, middleware.TrafficRateRejected, nil, adminapi.DiagnosisTrafficObserved, "refused", true},
		{"unbound refusal", refused, 429, middleware.TrafficRateRejected, func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].RateLimit.Burst = 2
		}, adminapi.DiagnosisTrafficObserved, "refused", false},
		{"different policy", wrongKey, 200, 0, nil, adminapi.DiagnosisTrafficUnknown, "", false},
		{"different route", wrongRoute, 200, 0, nil, adminapi.DiagnosisTrafficUnknown, "", false},
		{"global policy", global, 200, 0, nil, adminapi.DiagnosisTrafficUnknown, "", false},
		{"preflight policy", preflight, 200, 0, nil, adminapi.DiagnosisTrafficUnknown, "", false},
		{"unknown header predicate", allowed, 200, 0, func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].Match.Headers = []config.HeaderMatch{{Name: "X-Selected", Op: "present"}}
		}, adminapi.DiagnosisTrafficUnknown, "", false},
		{"later quota refusal", allowed, 429, middleware.TrafficQuotaRejected, nil, adminapi.DiagnosisTrafficObserved, "refused", false},
		{"disabled policy", allowed, 200, 0, func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].RateLimit.Enabled = false
		}, adminapi.DiagnosisTrafficUnknown, "", false},
		{"duplicate route ID", allowed, 200, 0, func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[1].RouteID = f.cfg.Servers[0].Locations[2].RouteID
		}, adminapi.DiagnosisTrafficUnknown, "", false},
		{"stale generation", allowed, 200, 0, func(f *diagnoseFixture) { f.gen.Add(1) }, adminapi.DiagnosisStaleGeneration, "", false},
		{"conflicting result", allowed, 429, middleware.TrafficRateRejected, nil, adminapi.DiagnosisAmbiguous, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			id := "route-a"
			f.cfg.Servers[0].Locations[2].RouteID = &id
			f.cfg.Servers[0].Locations[2].RateLimit = &config.RateLimitConfig{Enabled: true, Rate: 1, Burst: 1, Key: "ip"}
			f.record("decision", tc.status, "")
			f.logs[0].Generation, f.logs[0].ServingListener = 1, f.cfg.Servers[0].Listen
			f.logs[0].Traffic, f.logs[0].RateDecision = tc.flag, tc.decision
			if tc.alter != nil {
				tc.alter(f)
			}
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, f.deps()), body, t.Context())
			if status != http.StatusOK || d.Code != tc.wantCode {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			if tc.wantOutcome == "" {
				if len(d.Evidence) != 0 {
					t.Fatalf("unexpected evidence: %s", raw)
				}
			} else if len(d.Evidence) != 1 || d.Evidence[0].Traffic == nil ||
				d.Evidence[0].Traffic.Decision != tc.wantOutcome || d.Evidence[0].Traffic.RoutePolicyBound != tc.wantBound {
				t.Fatalf("incorrect rate binding: %s", raw)
			}
		})
	}
}

func TestDiagnoseWAFRevocationStopsSubsequentPolicyRead(t *testing.T) {
	deps := newDiagnoseFixture().deps()
	deps.WAFCompiled = true
	entered, release := make(chan struct{}), make(chan struct{})
	var eventReads, policyReads atomic.Int32
	deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
		eventReads.Add(1)
		close(entered)
		<-release
		return waf.InvestigationSnapshot{Enabled: true}
	}
	deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
		policyReads.Add(1)
		return nil
	}
	const before = "waf-before-revocation-test-token-0123456789"
	const after = "waf-after-revocation-test-token-0123456789"
	s := newTestServer(t, config.AdminConfig{Token: before}, deps)
	h := s.routes()
	req := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(
		`{"question":"waf","event_id":"wev_0123456789abcdef0123456789abcdef"}`,
	)), "127.0.0.1:43210")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+before)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatalf("request ended before reader: %d %s", rec.Code, rec.Body.String())
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("request did not enter reader")
	}
	s.UpdateLiveAdminConfig(config.AdminConfig{Token: after})
	close(release)
	<-done
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), adminapi.DiagnosisPermissionDenied) ||
		strings.Contains(rec.Body.String(), "GET /api/v1/waf/events") ||
		eventReads.Load() != 1 || policyReads.Load() != 0 {
		t.Fatalf("revoked request crossed protected evidence boundary: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDiagnoseTrafficRequiresBoundOwnerDecision(t *testing.T) {
	const body = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	for _, tc := range []struct {
		name, pace, want, control string
		pool, tier                string
		flag                      middleware.TrafficDecision
		alter                     func(*diagnoseFixture)
	}{
		{name: "upstream same status", want: adminapi.DiagnosisTrafficUnknown},
		{name: "rate", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisTrafficObserved, control: "rate_limit"},
		{name: "quota", flag: middleware.TrafficQuotaRejected, want: adminapi.DiagnosisTrafficObserved, control: "application_quota"},
		{name: "admission", flag: middleware.TrafficAdmissionCapacity, want: adminapi.DiagnosisTrafficObserved, control: "early_admission"},
		{name: "download", pace: "download_admission_queue_full", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing"},
		{name: "upload", pace: "upload_admission_timeout", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing"},
		{name: "download queue full status conflict", pace: "download_admission_queue_full", want: adminapi.DiagnosisInconsistent, alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingTier = "download", "parent"
		}},
		{name: "upload timeout status conflict", pace: "upload_admission_timeout", want: adminapi.DiagnosisInconsistent, alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingTier = "upload", "parent"
		}},
		{name: "unavailable status conflict", pace: "upload_admission_unavailable", want: adminapi.DiagnosisInconsistent},
		{name: "upload unavailable", pace: "upload_admission_unavailable", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
		}},
		{name: "download reload fence", pace: "download_transition", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingTier = "download", "parent"
		}},
		{name: "named method refused", pace: "upload_unsupported_method", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusMethodNotAllowed
		}},
		{name: "flat upload compatibility refusal", pace: "upload_unsupported_request", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusBadRequest
		}},
		{name: "upload deadline owner unavailable", pace: "upload_unsupported_deadline", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
		}},
		{name: "named upload compatibility refusal", pace: "upload_unsupported_request", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing", pool: "exports", alter: func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].UploadPacingSubpool = "exports"
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingPool = "upload", "exports"
			f.logs[0].Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
		}},
		{name: "named upload with flat compatibility status", pace: "upload_unsupported_request", want: adminapi.DiagnosisTrafficUnknown, alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusBadRequest
			f.logs[0].PacingDirection, f.logs[0].PacingPool = "upload", "exports"
		}},
		{name: "named compatibility refusal", pace: "download_unsupported_request", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing", pool: "exports", alter: func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingPool = "download", "exports"
			f.logs[0].Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
		}},
		{name: "named publication refusal with no grant tier", pace: "download_transition", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing", pool: "exports", alter: func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingPool = "download", "exports"
			f.logs[0].Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
		}},
		{name: "compatibility refusal with conflicting binding", pace: "download_unsupported_request", want: adminapi.DiagnosisInconsistent, alter: func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].PacingDirection, f.logs[0].PacingPool = "download", "media"
			f.logs[0].Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
		}},
		{name: "pacing status conflict", pace: "download_transition", want: adminapi.DiagnosisTrafficUnknown},
		{name: "upstream admission owner", want: adminapi.DiagnosisTrafficObserved, control: "upstream_admission", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].UpstreamNotAttempted = middleware.UpstreamNotAttemptedAdmission
		}},
		{name: "upstream admission provenance conflict", want: adminapi.DiagnosisTrafficUnknown, alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.logs[0].UpstreamNotAttempted = middleware.UpstreamNotAttemptedAdmission
			f.logs[0].AttemptsTotal = 1
		}},
		{name: "flat download with header predicate", pace: "download_admission_queue_full", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing", alter: func(f *diagnoseFixture) {
			f.cfg.Servers[0].Locations[2].Match.Headers = []config.HeaderMatch{{Name: "X-Selected", Op: "present"}}
		}},
		{name: "named child missing predicate route provenance", pace: "download_admission_queue_full", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: 100, BurstBytes: 1024,
				Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: 50, BurstBytes: 512}},
			}
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
			f.cfg.Servers[0].Locations[2].RouteID = nil
			f.cfg.Servers[0].Locations[2].Match.Headers = []config.HeaderMatch{{Name: "X-Bulk", Op: "present"}}
			f.logs[0].PacingDirection, f.logs[0].PacingTier, f.logs[0].PacingPool = "download", "child", "exports"
		}},
		{name: "named child with recorded predicate route", pace: "download_admission_queue_full", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing", pool: "exports", tier: "child", alter: func(f *diagnoseFixture) {
			f.cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: 100, BurstBytes: 1024,
				Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: 50, BurstBytes: 512}},
			}
			loc := &f.cfg.Servers[0].Locations[2]
			loc.DownloadPacingSubpool = "exports"
			loc.Match.Headers = []config.HeaderMatch{{Name: "X-Selected", Op: "present"}}
			loc.RouteID = nil
			f.logs[0].Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
			f.logs[0].PacingDirection, f.logs[0].PacingTier, f.logs[0].PacingPool = "download", "child", "exports"
		}},
		{name: "named pool without owner attribution", pace: "download_admission_queue_full", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: 100, BurstBytes: 1024,
				Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: 50, BurstBytes: 512}},
			}
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
		}},
		{name: "mismatched named pool", pace: "download_admission_queue_full", want: adminapi.DiagnosisInconsistent, alter: func(f *diagnoseFixture) {
			f.cfg.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: true, RateBytesPerSecond: 100, BurstBytes: 1024,
				Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: 50, BurstBytes: 512}},
			}
			f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
			f.logs[0].PacingDirection, f.logs[0].PacingTier, f.logs[0].PacingPool = "download", "child", "media"
		}},
		{name: "other pacing phase", pace: "download_write_timeout", want: adminapi.DiagnosisTrafficUnknown},
		{name: "stale", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisStaleGeneration, alter: func(f *diagnoseFixture) { f.gen.Add(1) }},
		{name: "listener conflict", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs[0].ServingListener = "other" }},
		{name: "rewritten path matches client path", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisTrafficObserved, control: "rate_limit", alter: func(f *diagnoseFixture) {
			f.logs[0].ClientPath, f.logs[0].Path = "/api/", "/internal/"
		}},
		{name: "rewrite does not bind its destination", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) {
			f.logs[0].ClientPath = "/other/"
		}},
		{name: "unbound provenance", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.logs[0].Generation = 0
		}},
		{name: "no completed request", want: adminapi.DiagnosisTrafficUnknown, alter: func(f *diagnoseFixture) {
			f.logs[0].RequestID = "another-request"
		}},
		{name: "duplicate", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs = append(f.logs, f.logs[0]) }},
		{name: "conflicting decisions", flag: middleware.TrafficRateRejected, pace: "upload_admission_timeout", want: adminapi.DiagnosisAmbiguous},
		{name: "byte budget", want: adminapi.DiagnosisLimitReached, alter: func(f *diagnoseFixture) { f.logs[0].Path = strings.Repeat("a", 1<<20) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.record("decision", 429, "")
			f.logs[0].Generation = 1
			f.logs[0].ServingListener = f.cfg.Servers[0].Listen
			f.logs[0].Traffic, f.logs[0].PacingReason = tc.flag, tc.pace
			if tc.alter != nil {
				tc.alter(f)
			}
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, raw := diagnoseRequest(t, s, body, context.Background())
			if status != http.StatusOK || d.Code != tc.want || d.Provenance.EvidenceReads != 1 || d.NextCheck.Confirm == "" {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			if tc.control != "" {
				if d.Conclusion != adminapi.ConclusionObserved || len(d.Evidence) != 1 ||
					d.Evidence[0].Traffic == nil || d.Evidence[0].Traffic.Control != tc.control {
					t.Fatalf("missing owner evidence: %s", raw)
				}
				if strings.HasSuffix(tc.control, "_pacing") {
					decision := d.Evidence[0].Traffic
					if decision.Direction == "" || (strings.Contains(tc.pace, "_admission_") && decision.Tier == "") || decision.Reason != tc.pace ||
						decision.Freshness != "current" || (tc.pool != "" && (decision.Pool != tc.pool || decision.Tier != tc.tier)) {
						t.Fatalf("pacing attribution was not preserved: %s", raw)
					}
				}
			} else if d.Conclusion != adminapi.ConclusionUnknown || len(d.Evidence) != 0 {
				t.Fatalf("unbound evidence: %s", raw)
			}
		})
	}
}

func TestDiagnoseTrafficSeparatesPoolSampleFromRequest(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 100, BurstBytes: 1024,
		Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: 50, BurstBytes: 512}},
	}
	f.cfg.Servers[0].Locations[2].DownloadPacingSubpool = "exports"
	f.record("decision", 429, "")
	entry := &f.logs[0]
	entry.Generation, entry.ServingListener = 1, f.cfg.Servers[0].Listen
	entry.Route = middleware.ServingRouteCoordinates{ServerIndex: 0, LocationIndex: 2, Recorded: true}
	entry.PacingDirection, entry.PacingTier, entry.PacingPool = "download", "child", "exports"
	entry.PacingReason = "download_admission_queue_full"
	entry.DownloadDeliveryRefusal = true
	deps := f.deps()
	lastReady := time.Now().Add(-time.Minute)
	deps.DownloadPacingSnapshot = func() observability.DownloadPacingMetricsSnapshot {
		return observability.DownloadPacingMetricsSnapshot{Enabled: true, LendUnusedCapacity: true, Subpools: []downloadbudget.SubpoolSnapshot{
			{Name: "unrelated", ReservedDemandReadyEvents: 99},
			{Name: "exports", ReservedRateBytesPerSecond: 25, ReservedDemandReadyEvents: 3, LastReservedDemandReady: lastReady},
		}}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	status, d, raw := diagnoseRequest(t, s, `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`, context.Background())
	if status != http.StatusOK || d.Code != adminapi.DiagnosisTrafficObserved || d.Provenance.EvidenceReads != 2 ||
		len(d.Evidence) != 2 || d.Evidence[0].RequestID != "decision" || d.Evidence[0].Traffic == nil ||
		d.Evidence[0].Traffic.Phase != "before_response_delivery" {
		t.Fatalf("unexpected request evidence: %d %s", status, raw)
	}
	ev := d.Evidence[1]
	pool := ev.PacingPool
	if ev.RequestID != "" || ev.Generation != d.Target.Generation || ev.Time == "" || ev.Source != "pacing.runtime" ||
		pool == nil || pool.Direction != "download" || pool.Pool != "exports" || !pool.LendUnusedCapacity ||
		pool.ReservedRateBytesPerSecond != 25 || pool.ReservedDemandReadyEvents != 3 ||
		pool.LastReservedDemandReadyAt != adminapi.Timestamp(lastReady) {
		t.Fatalf("invalid pool evidence: %s", raw)
	}
}

func TestDiagnosePacingPoolReportsOnlyBoundAggregateEvidence(t *testing.T) {
	const body = `{"question":"pacing_pool","pool":"media","pacing_direction":"upload"}`
	for _, tc := range []struct {
		name  string
		age   time.Duration
		code  string
		state string
	}{
		{"current", time.Second, adminapi.DiagnosisPacingPoolObserved, "current"},
		{"stale", time.Minute, adminapi.DiagnosisPacingPoolObserved, "stale"},
		{"unavailable", 0, adminapi.DiagnosisPacingPoolObserved, "unavailable"},
		{"wrong direction", time.Second, adminapi.DiagnosisObservationUnavailable, ""},
		{"publication during read", time.Second, adminapi.DiagnosisStaleGeneration, ""},
		{"publication before revision swap", time.Second, adminapi.DiagnosisStaleGeneration, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			deps := f.deps()
			if tc.name == "publication before revision swap" {
				deps.TryPinServingPublication = func() func() { return nil }
			}
			pool := downloadbudget.SubpoolSnapshot{Name: "media", ReservedRateBytesPerSecond: 60, ReservedDemandReadyEvents: 2}
			if tc.age != 0 {
				pool.LastShareReduction = time.Now().Add(-tc.age)
				pool.LastShareReductionBytesPerSecond = 60
			}
			deps.DownloadPacingSnapshot = func() observability.DownloadPacingMetricsSnapshot {
				t.Error("read pool from wrong direction")
				return observability.DownloadPacingMetricsSnapshot{}
			}
			if tc.name != "wrong direction" {
				deps.UploadPacingSnapshot = func() observability.DownloadPacingMetricsSnapshot {
					if tc.name == "publication during read" {
						f.gen.Add(1)
					}
					return observability.DownloadPacingMetricsSnapshot{Enabled: true, LendUnusedCapacity: true, Subpools: []downloadbudget.SubpoolSnapshot{{
						Name: "unrelated", ReservedDemandReadyEvents: 99,
					}, pool}}
				}
			}
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, deps), body, t.Context())
			if status != http.StatusOK || d.Code != tc.code || f.logReads.Load() != 0 || strings.Contains(raw, "unrelated") {
				t.Fatalf("unexpected diagnostic outcome: %d %s", status, raw)
			}
			if tc.state == "" {
				if len(d.Evidence) != 0 || d.Conclusion != adminapi.ConclusionUnknown {
					t.Fatalf("unbound evidence disclosed: %s", raw)
				}
				return
			}
			if len(d.Evidence) != 1 || d.Evidence[0].RequestID != "" || d.Scope.RequestID != "" ||
				d.Evidence[0].Generation != d.Target.Generation || d.Evidence[0].PacingPool == nil ||
				d.Provenance.EvidenceReads != 1 {
				t.Fatalf("expected only one pool sample: %s", raw)
			}
			p := d.Evidence[0].PacingPool
			if p.Direction != "upload" || p.Pool != "media" || !p.LendUnusedCapacity ||
				p.ShareReductionWindowSec != 30 || p.ShareReductionFreshness != tc.state ||
				p.ReservedDemandReadyEvents != 2 {
				t.Fatalf("unexpected pool sample: %s", raw)
			}
			if tc.state == "current" {
				if p.SharedRateReductionBytesPerSecond != 60 || p.LastShareReductionAt != adminapi.Timestamp(pool.LastShareReduction) {
					t.Fatalf("current reduction missing: %s", raw)
				}
			} else if p.SharedRateReductionBytesPerSecond != 0 || p.LastShareReductionAt != "" {
				t.Fatalf("historical reduction should not be projected as current: %s", raw)
			}
		})
	}
}

func TestDiagnoseWAFOverrideNeedsUniquePolicyBinding(t *testing.T) {
	const id = "wev_0123456789abcdef0123456789abcdef"
	const body = `{"question":"waf","event_id":"` + id + `"}`
	digest := "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64)
	route := waf.RouteAttribution{Scope: "override", RouteID: "route-id", Listen: "127.0.0.1:18081",
		MatchType: "exact", PathPattern: "/api/", ServerNames: []string{"vhost.test"}}
	match := WAFRouteOverride{RouteID: route.RouteID, Listen: route.Listen, MatchType: route.MatchType,
		Path: route.PathPattern, ServerNames: route.ServerNames, Enabled: true, Policy: &WAFPolicySummary{PolicyDigest: digest}}
	otherHost := match
	otherHost.ServerNames = []string{"other.test"}
	unrelated := otherHost
	unrelated.RouteID = "unrelated"
	oversizedHost := match
	oversizedHost.ServerNames = []string{strings.Repeat("a", 129)}
	disabled := match
	disabled.Enabled, disabled.Policy = false, nil
	for _, tc := range []struct {
		name, want string
		overrides  []WAFRouteOverride
		scanned    int
		truncated  bool
	}{
		{"exact", adminapi.DiagnosisWAFEventObserved, []WAFRouteOverride{unrelated, match}, 1, false},
		{"different host", adminapi.DiagnosisObservationUnavailable, []WAFRouteOverride{otherHost}, 1, false},
		{"oversized host", adminapi.DiagnosisObservationUnavailable, []WAFRouteOverride{oversizedHost}, 1, false},
		{"ambiguous publication", adminapi.DiagnosisObservationUnavailable, []WAFRouteOverride{match, match}, 1, false},
		{"disabled now", adminapi.DiagnosisStaleGeneration, []WAFRouteOverride{disabled}, 1, false},
		{"truncated coordinates", adminapi.DiagnosisLimitReached, []WAFRouteOverride{match}, 1, true},
		{"full ring and large override inventory", adminapi.DiagnosisWAFEventObserved, append(make([]WAFRouteOverride, 65), match), waf.MaxInvestigationEvents, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			deps := f.deps()
			deps.WAFCompiled = true
			coordinates := route
			coordinates.IdentityTruncated = tc.truncated
			deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
				return waf.InvestigationSnapshot{Enabled: true, Scanned: tc.scanned, Events: []waf.TransactionEvent{{
					EventID: id, Time: time.Now(), Generation: 1, Mode: "block", Outcome: waf.OutcomeInspectionRefused,
					PolicyDigest: digest, Route: coordinates, ClientStatus: 503,
				}}}
			}
			installed := &WAFEffectivePolicy{Generation: 1, Overrides: tc.overrides}
			installed.IndexRouteIDs(f.cfg)
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy { return installed }
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, deps), body, context.Background())
			if status != http.StatusOK || d.Code != tc.want {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			if tc.want == adminapi.DiagnosisWAFEventObserved {
				if len(d.Evidence) != 1 || d.Evidence[0].WAF == nil || d.Evidence[0].WAF.Outcome != waf.OutcomeInspectionRefused ||
					d.Provenance.RecordsRead != tc.scanned+1 ||
					d.Provenance.BytesRead != tc.scanned*diagnosisWAFSlotBytes+waf.MaxEventBytes+diagnosisWAFOverrideBytes {
					t.Fatalf("missing refusal evidence: %s", raw)
				}
			} else if d.Conclusion != adminapi.ConclusionUnknown {
				t.Fatalf("ambiguous or stale policy established an outcome: %s", raw)
			}
		})
	}
}

func TestDiagnoseUpstreamRetryRejectsUnboundRequestRecords(t *testing.T) {
	const body = `{"question":"upstream","pool":"api","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	for _, tc := range []struct {
		name, want string
		alter      func(*diagnoseFixture)
		dynamic    bool
		noTail     bool
		noLookup   bool
		attempts   int
		noAttempt  string
	}{
		{name: "real retry and responder", want: adminapi.DiagnosisUpstreamRetryObserved, attempts: 2},
		{name: "connection failed without a responder", want: adminapi.DiagnosisUpstreamErrorObserved, attempts: 1, alter: func(f *diagnoseFixture) {
			f.logs[0].Status, f.logs[0].UpstreamReason = http.StatusBadGateway, "upstream_connect_failed"
			f.attribute(1, "", attempted(1, diagAPIAddr, "upstream_connect_failed", 0))
		}},
		{name: "no eligible backend", want: adminapi.DiagnosisUpstreamErrorObserved, noAttempt: "no_eligible_backend", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.attribute(1, "")
			f.logs[0].UpstreamNotAttempted = "no_eligible_backend"
		}},
		{name: "admission rejected", want: adminapi.DiagnosisUpstreamErrorObserved, noAttempt: "admission_rejected", alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.attribute(1, "")
			f.logs[0].UpstreamNotAttempted = "admission_rejected"
		}},
		{name: "single application error from a responder", want: adminapi.DiagnosisRouteSelectionObserved, attempts: 1, alter: func(f *diagnoseFixture) {
			f.logs[0].Status = http.StatusServiceUnavailable
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", http.StatusServiceUnavailable))
		}},
		{name: "other listener", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs[0].ServingListener = "elsewhere" }},
		{name: "other scheme", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs[0].TLS = true }},
		{name: "stale retry", want: adminapi.DiagnosisStaleGeneration, alter: func(f *diagnoseFixture) { f.gen.Add(1) }},
		{name: "duplicate ID", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs = append(f.logs, f.logs[0]) }},
		{name: "no exact record", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) { f.logs[0].RequestID = "elsewhere" }},
		{name: "no exact lookup reader", want: adminapi.DiagnosisObservationUnavailable, noLookup: true, noTail: true},
		{name: "unserializable matched record", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.logs[0].Time = time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC)
		}},
		{name: "no retry", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", 200))
		}},
		{name: "dynamic membership is not history", want: adminapi.DiagnosisObservationUnavailable, dynamic: true, noTail: true},
		{name: "matched record exceeds byte budget", want: adminapi.DiagnosisLimitReached, alter: func(f *diagnoseFixture) {
			f.logs[0].ClientPath = strings.Repeat("a", 1<<20)
		}},
		{name: "access logging is disabled", want: adminapi.DiagnosisObservationUnavailable, noTail: true, alter: func(f *diagnoseFixture) {
			f.cfg.Observability.AccessLog.Enabled = new(false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			f.cfg = retryPoolConfig()
			f.record("decision", 200, "")
			f.logs[0].ServingListener = f.cfg.Servers[0].Listen
			f.attribute(1, diagAPIAddr, attempted(1, diagSpareAddr, "transport_error", 0), attempted(2, diagAPIAddr, "response", 200))
			if tc.alter != nil {
				tc.alter(f)
			}
			deps := f.deps()
			deps.RecentLogs = nil
			if tc.noLookup {
				deps.LookupRecentRequest = nil
			}
			deps.PoolHealth = func(uint64, upstream.PoolSnapshotKey, int) (upstream.PoolHealth, bool, func() bool) {
				return upstream.PoolHealth{Total: 2, Dynamic: tc.dynamic, Members: []upstream.MemberHealth{
					{Identity: upstream.BackendIdentity{Address: diagSpareAddr}, Active: "disabled", Circuit: upstream.StateAvailable, Eligible: true},
					{Identity: upstream.BackendIdentity{Address: diagAPIAddr}, Active: "disabled", Circuit: upstream.StateAvailable, Eligible: true},
				}}, true, func() bool { return true }
			}
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, deps), body, context.Background())
			if status != http.StatusOK || d.Code != tc.want || (f.logReads.Load() == 0) != tc.noTail {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			attempts := evidenceFacts(d, "attempt")
			if tc.attempts > 0 {
				if len(attempts) != tc.attempts || d.Conclusion != adminapi.ConclusionObserved || d.Attribution != adminapi.AttributionObserved {
					t.Fatalf("missing correlated evidence: %s", raw)
				}
			} else if tc.noAttempt != "" {
				outcome := evidenceFacts(d, "outcome")
				if len(attempts) != 0 || len(outcome) != 1 || outcome[0].UpstreamNotAttempted != tc.noAttempt ||
					d.Conclusion != adminapi.ConclusionObserved || d.Attribution != adminapi.AttributionObserved {
					t.Fatalf("missing explicit zero-attempt evidence: %s", raw)
				}
			} else if len(attempts) != 0 || d.Conclusion != adminapi.ConclusionUnknown {
				t.Fatalf("unbound retry was attributed: %s", raw)
			}
		})
	}
}

func TestDiagnoseWAFRequiresExactCurrentEvent(t *testing.T) {
	const id = "wev_0123456789abcdef0123456789abcdef"
	const body = `{"question":"waf","event_id":"` + id + `"}`
	digest := "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64)
	for _, tc := range []struct {
		name, input, want string
		compiled, enabled bool
		event             func(*waf.TransactionEvent)
		records           int
	}{
		{"not compiled", body, adminapi.DiagnosisWAFUnavailable, false, true, nil, 0},
		{"disabled", body, adminapi.DiagnosisWAFDisabled, true, false, nil, 0},
		{"missing", body, adminapi.DiagnosisWAFNoEvent, true, true, nil, 0},
		{"hint", `{"question":"waf","request_id":"client-reference"}`, adminapi.DiagnosisWAFUnboundHint, true, true, nil, 0},
		{"trace hint", `{"question":"waf","trace_id":"0123456789abcdef0123456789abcdef"}`, adminapi.DiagnosisWAFUnboundHint, true, true, nil, 0},
		{"target mismatch", `{"question":"waf","event_id":"` + id + `","target":{"boot_id":"old"}}`, adminapi.DiagnosisTargetMismatch, true, true, nil, 0},
		{"sent under past boot", `{"question":"waf","event_id":"` + id + `","sent_under":{"boot_id":"old"}}`, adminapi.DiagnosisStaleGeneration, true, true, nil, 0},
		{"wrong ID", body, adminapi.DiagnosisAmbiguous, true, true, func(e *waf.TransactionEvent) {
			e.EventID = "wev_ffffffffffffffffffffffffffffffff"
		}, 1},
		{"invalid provenance", body, adminapi.DiagnosisObservationUnavailable, true, true, func(e *waf.TransactionEvent) {
			e.Generation = 0
		}, 1},
		{"invalid digest", body, adminapi.DiagnosisObservationUnavailable, true, true, func(e *waf.TransactionEvent) {
			e.PolicyDigest = "unbound"
		}, 1},
		{"invalid outcome", body, adminapi.DiagnosisObservationUnavailable, true, true, func(e *waf.TransactionEvent) {
			e.Outcome = "unbound"
		}, 1},
		{"invalid mode", body, adminapi.DiagnosisObservationUnavailable, true, true, func(e *waf.TransactionEvent) {
			e.Mode = "unbound"
		}, 1},
		{"current full ring", body, adminapi.DiagnosisWAFEventObserved, true, true, func(*waf.TransactionEvent) {}, waf.MaxInvestigationEvents},
		{"over budget", body, adminapi.DiagnosisLimitReached, true, true, nil, waf.MaxInvestigationEvents + 1},
		{"truncated", body, adminapi.DiagnosisLimitReached, true, true, func(e *waf.TransactionEvent) { e.EventTruncated = true }, 1},
		{"superseded policy", body, adminapi.DiagnosisStaleGeneration, true, true, func(e *waf.TransactionEvent) {
			e.PolicyDigest = strings.ReplaceAll(e.PolicyDigest, "2", "3")
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := newDiagnoseFixture().deps()
			deps.WAFCompiled = tc.compiled
			read := 0
			deps.WAFInvestigation = func(filter waf.InvestigationFilter) waf.InvestigationSnapshot {
				read++
				if filter.EventID != id || filter.ScanLimit != waf.MaxInvestigationEvents {
					t.Errorf("unbounded or inexact selector: %+v", filter)
				}

				snap := waf.InvestigationSnapshot{Enabled: tc.enabled, Scanned: tc.records}
				if tc.event != nil {
					e := waf.TransactionEvent{EventID: id, Time: time.Now(), Generation: 1, Mode: "block",
						Outcome: waf.OutcomeInterruptedResponse, PolicyDigest: digest, OriginReached: true,
						OriginStatus: 200, ClientStatus: 403, PhasesEvaluated: []string{"response_headers"},
						Route: waf.RouteAttribution{Scope: "global"}}
					tc.event(&e)
					snap.Events = []waf.TransactionEvent{e}
				}
				return snap
			}
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
				return &WAFEffectivePolicy{Generation: 1, Global: &WAFPolicySummary{PolicyDigest: digest}}
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			status, d, raw := diagnoseRequest(t, s, tc.input, context.Background())
			if status != http.StatusOK || d.Code != tc.want || d.NextCheck.Confirm == "" {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			if tc.event != nil && (tc.want == adminapi.DiagnosisWAFEventObserved || tc.want == adminapi.DiagnosisStaleGeneration) {
				if len(d.Evidence) != 1 || d.Evidence[0].WAF == nil ||
					d.Evidence[0].WAF.Historical != (tc.want == adminapi.DiagnosisStaleGeneration) ||
					d.Evidence[0].WAF.OriginStatus != 200 || d.Evidence[0].WAF.ClientStatus != 403 ||
					d.Provenance.BytesRead != tc.records*diagnosisWAFSlotBytes+waf.MaxEventBytes {
					t.Fatalf("incorrect event projection: %s", raw)
				}
			} else {
				if len(d.Evidence) != 0 || d.Conclusion != adminapi.ConclusionUnknown {
					t.Fatalf("unexpected evidence: %s", raw)
				}
			}
			if slices.Contains([]string{"not compiled", "hint", "trace hint", "target mismatch", "sent under past boot"}, tc.name) && read != 0 {
				t.Fatal("unavailable or hint-only request read the ring")
			}
		})
	}
}

func TestWAFEvaluationContextRequiresCurrentBenignClassification(t *testing.T) {
	const id = "wev_0123456789abcdef0123456789abcdef"
	digest := "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64)
	for _, tc := range []struct {
		name                                                                    string
		disabled, unclassified, expired, future, stalePolicy, noEvent, nonMatch bool
		denied, incomplete, noDenialProof, publishing, largeOverrideInventory   bool
		want                                                                    int
	}{
		{name: "scoped", want: http.StatusOK},
		{name: "exact override with 65 unrelated overrides", largeOverrideInventory: true, want: http.StatusOK},
		{name: "context without original interruption identity", noDenialProof: true, want: http.StatusOK},
		{name: "publication cannot be pinned", publishing: true, want: http.StatusConflict},
		{name: "capability absent", disabled: true, want: http.StatusNotImplemented},
		{name: "missing write permission", denied: true, want: http.StatusForbidden},
		{name: "incomplete target", incomplete: true, want: http.StatusBadRequest},
		{name: "no classification", unclassified: true, want: http.StatusBadRequest},
		{name: "expired", expired: true, want: http.StatusConflict},
		{name: "future timestamp cannot extend review", future: true, want: http.StatusConflict},
		{name: "changed policy", stalePolicy: true, want: http.StatusConflict},
		{name: "event evicted", noEvent: true, want: http.StatusConflict},
		{name: "not a rule match", nonMatch: true, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			route := "affected"
			f.cfg.Servers[0].Locations[0].RouteID = &route
			listen := f.cfg.Servers[0].Listen
			attribution := waf.RouteAttribution{Scope: "global", RouteID: route, Listen: listen}
			wantScope := "global"
			if tc.largeOverrideInventory {
				loc := &f.cfg.Servers[0].Locations[0]
				loc.WAF = &config.WAFConfig{Enabled: true, Mode: "block"}
				attribution.Scope, attribution.MatchType, attribution.PathPattern = "override", loc.Match.Type, loc.Match.Path
				attribution.ServerNames = f.cfg.Servers[0].ServerNames
				wantScope = route
			}
			deps := f.deps()
			deps.WAFCompiled = !tc.disabled
			deps.EffectiveVersions = versionid.Process()
			snapshot := deps.LiveSnapshot()
			snapshot.ActivationID, snapshot.PublishedAt = 4, f.activated
			deps.LiveSnapshot = func() server.LiveSnapshot { return snapshot }
			deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "managed"} }
			deps.TryPinServingPublication = func() func() {
				if tc.publishing {
					return nil
				}
				return func() {}
			}
			at := time.Now().Add(-time.Second)
			if tc.expired {
				at = at.Add(-proposalEvidenceLifetime)
			}
			if tc.future {
				at = at.Add(time.Hour)
			}
			deps.WAFInvestigation = func(filter waf.InvestigationFilter) waf.InvestigationSnapshot {
				if tc.denied || tc.incomplete {
					t.Error("request reached the native event reader without authorization or a complete target")
				}
				if filter.EventID != id || filter.Limit != 2 {
					t.Fatalf("unexpected event selector: %+v", filter)
				}
				if tc.noEvent {
					return waf.InvestigationSnapshot{Enabled: true}
				}
				outcome := waf.OutcomeInterruptedRequest
				if tc.nonMatch {
					outcome = waf.OutcomeInspectionRefused
				}
				rule := "original-interruption"
				if tc.noDenialProof {
					rule = ""
				}
				return waf.InvestigationSnapshot{Enabled: true, Scanned: 1, Events: []waf.TransactionEvent{{
					EventID: id, Time: at, Generation: 1, Mode: "block",
					Outcome: outcome, PolicyDigest: digest, Route: attribution,
					Enforcement: "enforced", Decision: "policy_interruption", RuleBinding: rule, WouldInterrupt: true, ClientStatus: 403,
				}}}
			}
			current := digest
			if tc.stalePolicy {
				current = strings.ReplaceAll(digest, "2", "3")
			}
			policy := &WAFPolicySummary{Mode: "block", PolicyDigest: current, AssetState: "present", AssetSet: "deployment-assets"}
			installed := &WAFEffectivePolicy{Generation: 1, Global: policy}
			if tc.largeOverrideInventory {
				for i := range 65 {
					installed.Overrides = append(installed.Overrides, WAFRouteOverride{RouteID: "unrelated-" + strconv.Itoa(i)})
				}
				installed.Overrides = append(installed.Overrides, WAFRouteOverride{RouteID: route, Listen: listen, MatchType: attribution.MatchType,
					Path: attribution.PathPattern, ServerNames: attribution.ServerNames, Enabled: true, Policy: policy})
				installed.Global = nil
			}
			installed.IndexRouteIDs(f.cfg)
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy { return installed }
			s := newTestServer(t, config.AdminConfig{}, deps)
			target := s.diagnosisTarget(s.liveSnapshot())
			if tc.incomplete {
				target.BootID = ""
			}
			const path = "/api/v1/diagnose/waf-evaluation-context"
			payload := adminapi.WAFEvaluationContextRequest{
				EventID: id, Target: target, PolicyDigest: digest, OperatorBenign: !tc.unclassified,
			}
			var rec *httptest.ResponseRecorder
			if tc.denied {
				req := httptest.NewRequest(http.MethodPost, path, nil)
				req = req.WithContext(rbac.WithIdentity(t.Context(), rbac.Identity{
					Principal: "status-and-events", Permissions: []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead},
				}))
				rec = httptest.NewRecorder()
				s.handleV1WAFEvaluationContext(rec, req)
			} else {
				rec = postV1JSON(t, s, path, "", "", payload)
			}
			if rec.Code != tc.want {
				t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body)
			}
			if tc.want == http.StatusOK {
				var got adminapi.WAFEvaluationContext
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil ||
					got.Schema != adminapi.WAFEvaluationContextSchema || got.Scope != wantScope ||
					got.EventID != id || got.Target != target || got.PolicyDigest != digest ||
					got.ExpiresAt != adminapi.Timestamp(at.Add(proposalEvidenceLifetime)) || got.Binding == "" {
					t.Fatalf("unexpected retained context: %+v, %v", got, err)
				}
				if tc.noDenialProof {
					if got.Before != nil || got.BeforeBinding != "" {
						t.Fatal("signed an unverifiable before-state")
					}
				} else if got.Before == nil || got.BeforeBinding == "" || got.Before.Activation != snapshot.ActivationID ||
					got.Before.RouteID != route || got.Before.Listen != listen || got.Before.AssetSet != "deployment-assets" ||
					got.Before.RuleBinding != "original-interruption" || got.Before.Status != 403 || got.Before.Authority != "managed" {
					t.Fatalf("native policy before-state was not preserved: %+v", got.Before)
				}
			}
		})
	}
}

func wafEvaluationCredentialFixture() (Deps, adminapi.WAFEvaluationContextRequest) {
	f := newDiagnoseFixture()
	deps := f.deps()
	live := deps.LiveSnapshot()
	digest := versionid.Process().Digest("test-policy", nil)
	event := waf.TransactionEvent{
		EventID: "wev_0123456789abcdef0123456789abcdef", Time: time.Now(), Generation: live.Generation,
		Mode: "block", PolicyDigest: digest, Outcome: waf.OutcomeInterruptedRequest,
		Route: waf.RouteAttribution{Scope: "global"},
	}
	deps.WAFCompiled, deps.EffectiveVersions = true, versionid.Process()
	deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
		return &WAFEffectivePolicy{Generation: live.Generation, Global: &WAFPolicySummary{PolicyDigest: digest}}
	}
	deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
		return waf.InvestigationSnapshot{Enabled: true, Scanned: 1, Events: []waf.TransactionEvent{event}}
	}
	return deps, adminapi.WAFEvaluationContextRequest{
		EventID: event.EventID, PolicyDigest: digest, OperatorBenign: true,
		Target: adminapi.DiagnosisTarget{Kind: "serving", BootID: deps.BootID(), Generation: live.Generation, ServingVersion: live.EffectiveVersion},
	}
}

func TestWAFEvaluationContextCredentialExpiryDuringDisclosure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := config.AdminConfig{Enabled: true, RBAC: config.AdminRBACConfig{Enabled: true}}
		token := strings.Repeat("a", 32)
		policy, err := rbac.Build(true, "", nil, []rbac.PrincipalDef{
			{Name: "operator", Role: "admin", Token: token, ExpiresAt: time.Now().Add(time.Millisecond)},
			{Name: "another-admin", Role: "admin", Token: strings.Repeat("b", 32)},
		}, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		deps, payload := wafEvaluationCredentialFixture()
		pinned, expired := false, false
		snapshot := deps.LiveSnapshot
		readsAfterPin := 0
		deps.LiveSnapshot = func() server.LiveSnapshot {
			if pinned {
				readsAfterPin++
				if readsAfterPin == 2 {
					time.Sleep(2 * time.Millisecond)
					expired = true
				}
			}
			return snapshot()
		}
		deps.TryPinServingPublication = func() func() {
			pinned = true
			return func() {}
		}
		s := newTestServer(t, cfg, deps)
		s.UpdateAuth(cfg, policy)
		rec := postV1JSON(t, s, "/api/v1/diagnose/waf-evaluation-context", token, "", payload)
		if !expired || rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), `"binding"`) {
			t.Fatalf("expired credential reached signed context: expired=%t, %d %s", expired, rec.Code, rec.Body)
		}
	})
}

func TestWAFEvaluationContextOIDCLogoutDuringDisclosure(t *testing.T) {
	provider, err := oidctest.New()
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	deps, payload := wafEvaluationCredentialFixture()
	deps.OIDCClient = provider.Server.Client()
	var beforeDisclosure atomic.Pointer[func()]
	deps.TryPinServingPublication = func() func() {
		if hook := beforeDisclosure.Load(); hook != nil {
			(*hook)()
		}
		return func() {}
	}
	cfg := config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: strings.Repeat("r", 32), RBAC: config.AdminRBACConfig{Enabled: true}}
	s := New(cfg, testLogger(t), deps)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	cfg.OIDC = config.AdminOIDCConfig{
		Enabled: true, Issuer: provider.URL(), ClientID: "jul", CallbackURL: srv.URL + "/auth/oidc/callback",
		Subjects: []config.AdminOIDCSubject{{Subject: "operator-1", Principal: "alice", Role: "admin"}},
	}
	if err := provider.RegisterClient(cfg.OIDC.ClientID, cfg.OIDC.CallbackURL); err != nil {
		t.Fatal(err)
	}
	s.UpdateAuth(cfg, oidcPolicy(t, "viewer"))
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method, url, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("X-Jul-Console", "1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	start := call(http.MethodPost, srv.URL+"/auth/oidc/login", "")
	authorize := call(http.MethodGet, start.Header.Get("Location"), "")
	if call(http.MethodGet, authorize.Header.Get("Location"), "").Header.Get("Location") != "/" {
		t.Fatal("OIDC fixture could not sign in")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	export := srv.URL + "/api/v1/diagnose/waf-evaluation-context"
	if got := call(http.MethodPost, export, string(body)); got.StatusCode != http.StatusOK {
		t.Fatalf("valid session cannot export: %d", got.StatusCode)
	}
	var logoutStatus atomic.Int32
	logout := func() { logoutStatus.Store(int32(call(http.MethodPost, srv.URL+"/auth/oidc/logout", "").StatusCode)) }
	beforeDisclosure.Store(&logout)
	got := call(http.MethodPost, export, string(body))
	var response map[string]json.RawMessage
	if err := json.NewDecoder(got.Body).Decode(&response); err != nil || got.StatusCode != http.StatusForbidden ||
		response["binding"] != nil || logoutStatus.Load() != http.StatusNoContent {
		t.Fatalf("revoked session reached signed context: export=%d logout=%d response=%+v err=%v", got.StatusCode, logoutStatus.Load(), response, err)
	}
}

func TestWAFEvaluationContextRejectsInvalidTransportInput(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, newDiagnoseFixture().deps())
	for _, tc := range []struct {
		method, body string
		status       int
	}{
		{http.MethodGet, "", http.StatusBadRequest},
		{http.MethodPost, `{"event_id":`, http.StatusBadRequest},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/diagnose/waf-evaluation-context", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.handleV1WAFEvaluationContext(rec, r)
		if rec.Code != tc.status {
			t.Errorf("%s: got %d %s, want %d", tc.method, rec.Code, rec.Body, tc.status)
		}
	}
}

func TestWAFEvaluationContextBoundsStalledEvidenceReader(t *testing.T) {
	deps := newDiagnoseFixture().deps()
	deps.WAFCompiled = true
	release := make(chan struct{})
	defer close(release)
	var reads atomic.Int32
	deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
		reads.Add(1)
		<-release
		return waf.InvestigationSnapshot{Enabled: true}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	const path = "/api/v1/diagnose/waf-evaluation-context"
	const id = "wev_0123456789abcdef0123456789abcdef"
	req := adminapi.WAFEvaluationContextRequest{
		EventID: id, OperatorBenign: true, Target: s.diagnosisTarget(s.liveSnapshot()),
		PolicyDigest: "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64),
	}
	prev := diagnoseBudget
	diagnoseBudget = 150 * time.Millisecond
	defer func() { diagnoseBudget = prev }()
	for range 2 {
		rec := postV1JSON(t, s, path, "", "", req)
		var envelope struct {
			Error adminapi.Error `json:"error"`
		}
		if rec.Code != http.StatusGatewayTimeout || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil ||
			envelope.Error.Code != adminapi.CodeOperationTimeout || reads.Load() != 1 {
			t.Fatalf("stalled evidence must retain the caller slot without exporting context: %d %s; reads=%d", rec.Code, rec.Body, reads.Load())
		}
	}
}

func TestDiagnoseRejectsIncompatibleSelectorsBeforeReaders(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.WAFCompiled = true
	deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
		t.Error("invalid selector reached WAF reader")
		return waf.InvestigationSnapshot{}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	for _, body := range []string{
		`{"question":"pacing_pool","pool":"../media","pacing_direction":"download"}`,
		`{"question":"pacing_pool","pool":"media","pacing_direction":"download","request_id":"decision"}`,
		`{"question":"pacing_pool","pool":"media","pacing_direction":"download","pool_scheme":"https"}`,
		`{"question":"upstream","pool":"media","pacing_direction":"download"}`,
		`{"question":"traffic","host":"127.0.0.1","path":"/"}`,
		`{"question":"traffic","host":"127.0.0.1","path":"/","request_id":"abc","trace_id":"0123456789abcdef0123456789abcdef"}`,
		`{"question":"upstream","pool":"api","trace_id":"0123456789abcdef0123456789abcdef"}`,
		`{"question":"upstream","pool":"api","pool_scheme":"grpcs"}`,
		`{"question":"upstream","pool":"api","host":"127.0.0.1"}`,
		`{"question":"upstream","pool":"api","intended_target":"other"}`,
		`{"question":"waf","host":"127.0.0.1","request_id":"abc"}`,
		`{"question":"waf","event_id":"client-id"}`,
		`{"question":"waf","request_id":"bad id"}`,
		`{"question":"waf","trace_id":"not-a-trace"}`,
		`{"question":"waf","request_id":"abc","trace_id":"0123456789abcdef0123456789abcdef"}`,
	} {
		if status, _, raw := diagnoseRequest(t, s, body, context.Background()); status != http.StatusBadRequest || f.logReads.Load() != 0 {
			t.Fatalf("invalid selector %s: %d %s", body, status, raw)
		}
	}
}

func TestDiagnoseNativeObservationFailsClosedWithoutCurrentSources(t *testing.T) {
	const traffic = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	const event = `{"question":"waf","event_id":"wev_0123456789abcdef0123456789abcdef"}`
	for _, tc := range []struct {
		name, body, want string
		configure        func(*diagnoseFixture, *Deps)
	}{
		{"no tail", traffic, adminapi.DiagnosisObservationUnavailable, func(_ *diagnoseFixture, d *Deps) { d.RecentLogs = nil }},
		{"missing boot", traffic, adminapi.DiagnosisObservationUnavailable, func(_ *diagnoseFixture, d *Deps) { d.BootID = func() string { return "" } }},
		{"reload during read", traffic, adminapi.DiagnosisStaleGeneration, func(f *diagnoseFixture, _ *Deps) { f.bumpOnLog = true }},
		{"excess records", traffic, adminapi.DiagnosisLimitReached, func(_ *diagnoseFixture, d *Deps) {
			d.RecentLogs = func(limit int) []observability.LogEntry { return make([]observability.LogEntry, limit+1) }
		}},
		{"no investigation reader", event, adminapi.DiagnosisWAFDisabled, func(_ *diagnoseFixture, d *Deps) { d.WAFCompiled = true }},
		{"no serving policy", event, adminapi.DiagnosisWAFDisabled, func(_ *diagnoseFixture, d *Deps) {
			d.WAFCompiled = true
			d.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
				return waf.InvestigationSnapshot{Enabled: true}
			}
			d.WAFDiagnosisPolicy = func() *WAFEffectivePolicy { return &WAFEffectivePolicy{Generation: 1} }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			deps := f.deps()
			tc.configure(f, &deps)
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, deps), tc.body, t.Context())
			if status != http.StatusOK || d.Code != tc.want || d.Conclusion != adminapi.ConclusionUnknown || len(d.Evidence) != 0 {
				t.Fatalf("unexpected diagnostic outcome: %d %s", status, raw)
			}
		})
	}
}

func TestDiagnoseWAFHonorsOwnerRetention(t *testing.T) {
	f := newDiagnoseFixture()
	now := time.Now()
	store := waf.NewInvestigationStore(waf.MaxInvestigationEvents, time.Minute)
	for range waf.MaxInvestigationEvents - 2 {
		if _, ok := store.Record(waf.TransactionEvent{Time: now.Add(-2 * time.Minute)}); !ok {
			t.Fatal("owner refused a filler event")
		}
	}
	digest := "ev1:" + strings.Repeat("1", 32) + ":" + strings.Repeat("2", 64)
	makeEvent := func(path string) string {
		t.Helper()
		id := store.NewEventID()
		if _, ok := store.Record(waf.TransactionEvent{
			EventID: id, Time: now, Generation: 1, Mode: "block",
			Outcome: waf.OutcomeInspectionError, PolicyDigest: digest, ClientStatus: 500,
			Route: waf.RouteAttribution{Scope: "override", PathPattern: path},
		}); !ok {
			t.Fatal("owner refused the event")
		}
		return id
	}
	path := "/" + strings.Repeat("a", 255)
	id := makeEvent(path)
	truncated := makeEvent(path + "a")
	readAt := now.Add(time.Minute)
	deps := f.deps()
	deps.WAFCompiled = true
	deps.WAFInvestigation = func(filter waf.InvestigationFilter) waf.InvestigationSnapshot {
		return store.Snapshot(readAt, filter)
	}
	deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
		return &WAFEffectivePolicy{Generation: 1, OverrideRoutes: 1, Overrides: []WAFRouteOverride{{
			Path: path, Enabled: true, Policy: &WAFPolicySummary{PolicyDigest: digest},
		}}}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	find := func(id string) adminapi.Diagnosis {
		t.Helper()
		status, d, _ := diagnoseRequest(t, s, `{"question":"waf","event_id":"`+id+`"}`, t.Context())
		if status != http.StatusOK {
			t.Fatalf("HTTP %d", status)
		}
		return d
	}
	if d := find(id); d.Code != adminapi.DiagnosisWAFEventObserved || len(d.Evidence) != 1 ||
		d.Evidence[0].WAF == nil || d.Evidence[0].WAF.Outcome != waf.OutcomeInspectionError ||
		d.Provenance.RecordsRead != waf.MaxInvestigationEvents+1 {
		t.Fatalf("event at the retention boundary: %+v", d)
	}
	if d := find(truncated); d.Code != adminapi.DiagnosisLimitReached || len(d.Evidence) != 0 {
		t.Fatalf("truncated event matched a shorter override: %+v", d)
	}
	readAt = readAt.Add(time.Nanosecond)
	if d := find(id); d.Code != adminapi.DiagnosisWAFNoEvent || len(d.Evidence) != 0 {
		t.Fatalf("expired event supported an outcome: %+v", d)
	}
}

func TestDiagnoseTrafficDeadlineDoesNotReleaseReaderSlot(t *testing.T) {
	deps := newDiagnoseFixture().deps()
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	deps.RecentLogs = func(int) []observability.LogEntry {
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	prev := diagnoseBudget
	diagnoseBudget = 100 * time.Millisecond
	defer func() { diagnoseBudget = prev }()
	const body = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	status, d, _ := diagnoseRequest(t, s, body, context.Background())
	closeOnFailure := true
	defer func() {
		if closeOnFailure {
			close(release)
		}
	}()
	if status != http.StatusOK || d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "duration") {
		t.Fatalf("deadline did not bound the evidence read: %d %+v", status, d)
	}
	select {
	case <-entered:
	default:
		t.Fatal("reader never entered")
	}
	status, d, _ = diagnoseRequest(t, s, body, context.Background())
	if status != http.StatusOK || d.Code != adminapi.DiagnosisLimitReached || !strings.Contains(d.Summary, "principal") || reads.Load() != 1 {
		t.Fatalf("deadline released the principal's reader: %d %+v", status, d)
	}
	closeOnFailure = false
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status, d, _ = diagnoseRequest(t, s, body, context.Background())
		if status == http.StatusOK && d.Code == adminapi.DiagnosisTrafficUnknown && reads.Load() == 2 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("reader slot did not drain: %d %+v", status, d)
}

func TestDiagnoseTrafficCancelledReadIsIsolatedByPrincipal(t *testing.T) {
	deps := newDiagnoseFixture().deps()
	entered, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	deps.RecentLogs = func(int) []observability.LogEntry {
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	t.Cleanup(func() {
		close(release)
		waitDiagnosesIdle(t, s)
	})
	identity := func(principal string) context.Context {
		return rbac.WithIdentity(t.Context(), rbac.Identity{
			Principal: principal, Permissions: []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead},
		})
	}
	const body = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	ctx, cancel := context.WithCancel(identity("first"))
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleV1Diagnose(rec, req)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler waited for cancelled reader")
	}
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "no finding was produced") {
		t.Fatalf("cancelled request returned a finding: %d %s", rec.Code, rec.Body.String())
	}
	if _, d, _ := diagnoseRequest(t, s, body, identity("first")); d.Code != adminapi.DiagnosisLimitReached || reads.Load() != 1 {
		t.Fatalf("cancelled reader released its own slot: %+v", d)
	}
	if _, d, _ := diagnoseRequest(t, s, body, identity("second")); d.Code != adminapi.DiagnosisTrafficUnknown || reads.Load() != 2 {
		t.Fatalf("cancelled reader affected another principal: %+v", d)
	}
}

func TestDiagnoseTrafficChargesInternalCorrelationFields(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("decision", 429, "")
	entry := &f.logs[0]
	entry.Generation = 1
	entry.ServingListener = f.cfg.Servers[0].Listen
	entry.ClientPath = entry.Path
	entry.Traffic = middleware.TrafficRateRejected
	// Fill the rest of the byte budget without changing the selected record.
	filler := observability.LogEntry{}
	first, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := json.Marshal(filler)
	if err != nil {
		t.Fatal(err)
	}
	filler.Path = strings.Repeat("a", diagnose.MaxBytes-len(first)-len(empty)-len(entry.ClientPath)-len(entry.ServingListener)-10)
	f.logs = append(f.logs, filler)
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	const body = `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"decision"}`
	if _, d, raw := diagnoseRequest(t, s, body, t.Context()); d.Code != adminapi.DiagnosisTrafficObserved || d.Provenance.BytesRead != diagnose.MaxBytes {
		t.Fatalf("exact budget did not complete: %s", raw)
	}
	f.logs[1].Path += "a"
	if _, d, raw := diagnoseRequest(t, s, body, t.Context()); d.Code != adminapi.DiagnosisLimitReached || len(d.Evidence) != 0 {
		t.Fatalf("over-budget scan retained a conclusion: %s", raw)
	}
}
