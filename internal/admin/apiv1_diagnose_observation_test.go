// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/upstream"
	"jul/internal/waf"
)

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
		flag                      middleware.TrafficDecision
		alter                     func(*diagnoseFixture)
	}{
		{name: "upstream same status", want: adminapi.DiagnosisTrafficUnknown},
		{name: "rate", flag: middleware.TrafficRateRejected, want: adminapi.DiagnosisTrafficObserved, control: "rate_limit"},
		{name: "quota", flag: middleware.TrafficQuotaRejected, want: adminapi.DiagnosisTrafficObserved, control: "application_quota"},
		{name: "admission", flag: middleware.TrafficAdmissionCapacity, want: adminapi.DiagnosisTrafficObserved, control: "early_admission"},
		{name: "download", pace: "download_admission_queue_full", want: adminapi.DiagnosisTrafficObserved, control: "download_pacing"},
		{name: "upload", pace: "upload_admission_timeout", want: adminapi.DiagnosisTrafficObserved, control: "upload_pacing"},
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
			} else if d.Conclusion != adminapi.ConclusionUnknown || len(d.Evidence) != 0 {
				t.Fatalf("unbound evidence: %s", raw)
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
	disabled := match
	disabled.Enabled, disabled.Policy = false, nil
	for _, tc := range []struct {
		name, want string
		overrides  []WAFRouteOverride
	}{
		{"exact", adminapi.DiagnosisWAFEventObserved, []WAFRouteOverride{otherHost, match}},
		{"different host", adminapi.DiagnosisObservationUnavailable, []WAFRouteOverride{otherHost}},
		{"ambiguous publication", adminapi.DiagnosisObservationUnavailable, []WAFRouteOverride{match, match}},
		{"disabled now", adminapi.DiagnosisStaleGeneration, []WAFRouteOverride{disabled}},
		{"override count beyond bound", adminapi.DiagnosisLimitReached, make([]WAFRouteOverride, 65)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := newDiagnoseFixture().deps()
			deps.WAFCompiled = true
			deps.WAFInvestigation = func(waf.InvestigationFilter) waf.InvestigationSnapshot {
				return waf.InvestigationSnapshot{Enabled: true, Scanned: 1, Events: []waf.TransactionEvent{{
					EventID: id, Time: time.Now(), Generation: 1, Mode: "block", Outcome: waf.OutcomeInspectionRefused,
					PolicyDigest: digest, Route: route, ClientStatus: 503,
				}}}
			}
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
				return &WAFEffectivePolicy{Generation: 1, Overrides: tc.overrides}
			}
			status, d, raw := diagnoseRequest(t, newTestServer(t, config.AdminConfig{}, deps), body, context.Background())
			if status != http.StatusOK || d.Code != tc.want {
				t.Fatalf("unexpected finding: %d %s", status, raw)
			}
			if tc.want == adminapi.DiagnosisWAFEventObserved {
				if len(d.Evidence) != 1 || d.Evidence[0].WAF == nil || d.Evidence[0].WAF.Outcome != waf.OutcomeInspectionRefused {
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
	}{
		{name: "real retry and responder", want: adminapi.DiagnosisUpstreamRetryObserved},
		{name: "other listener", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs[0].ServingListener = "elsewhere" }},
		{name: "other scheme", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs[0].TLS = true }},
		{name: "stale retry", want: adminapi.DiagnosisStaleGeneration, alter: func(f *diagnoseFixture) { f.gen.Add(1) }},
		{name: "duplicate ID", want: adminapi.DiagnosisAmbiguous, alter: func(f *diagnoseFixture) { f.logs = append(f.logs, f.logs[0]) }},
		{name: "no exact record", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) { f.logs[0].RequestID = "elsewhere" }},
		{name: "no retry", want: adminapi.DiagnosisObservationUnavailable, alter: func(f *diagnoseFixture) {
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", 200))
		}},
		{name: "dynamic membership is not history", want: adminapi.DiagnosisObservationUnavailable, dynamic: true, noTail: true},
		{name: "bounded tail cannot use a partial scan", want: adminapi.DiagnosisLimitReached, alter: func(f *diagnoseFixture) {
			f.logs = append(f.logs, make([]observability.LogEntry, 510)...)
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
			if tc.want == adminapi.DiagnosisUpstreamRetryObserved {
				if len(attempts) != 2 || d.Conclusion != adminapi.ConclusionObserved || d.Attribution != adminapi.AttributionObserved {
					t.Fatalf("missing retry evidence: %s", raw)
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
					d.Provenance.BytesRead != tc.records*waf.MaxEventBytes {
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
		`{"question":"traffic","host":"127.0.0.1","path":"/"}`,
		`{"question":"traffic","host":"127.0.0.1","path":"/","request_id":"abc","trace_id":"0123456789abcdef0123456789abcdef"}`,
		`{"question":"upstream","pool":"api","trace_id":"0123456789abcdef0123456789abcdef"}`,
		`{"question":"upstream","pool":"api","pool_scheme":"grpcs"}`,
		`{"question":"upstream","pool":"api","host":"127.0.0.1"}`,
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
