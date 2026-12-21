// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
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
			switch tc.want {
			case adminapi.DiagnosisWAFEventObserved, adminapi.DiagnosisStaleGeneration:
				if len(d.Evidence) != 1 || d.Evidence[0].WAF == nil ||
					d.Evidence[0].WAF.Historical != (tc.want == adminapi.DiagnosisStaleGeneration) ||
					d.Evidence[0].WAF.OriginStatus != 200 || d.Evidence[0].WAF.ClientStatus != 403 ||
					d.Provenance.BytesRead != tc.records*waf.MaxEventBytes {
					t.Fatalf("incorrect event projection: %s", raw)
				}
			default:
				if len(d.Evidence) != 0 || d.Conclusion != adminapi.ConclusionUnknown {
					t.Fatalf("unexpected evidence: %s", raw)
				}
			}
			if (tc.want == adminapi.DiagnosisWAFUnavailable || tc.want == adminapi.DiagnosisWAFUnboundHint) && read != 0 {
				t.Fatal("unavailable or hint-only request read the ring")
			}
		})
	}
}
