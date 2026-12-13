// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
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
			return server.LiveSnapshot{EffectiveConfig: f.cfg, EffectiveVersion: "ev1:gen" + string(rune('0'+gen)), Generation: gen, ActivatedAt: f.activated}
		},
		BootID: func() string { return "boot-1" },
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

// TestDiagnosePermissionsThroughRoutes checks the native gates on the real
// route table: status:read reaches the simulation, request evidence also
// needs observability:read, and ask:use alone reads nothing.
func TestDiagnosePermissionsThroughRoutes(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("diag-s1", 200, "")
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, f.deps())
	tokens := map[string]string{
		"reader":      "diagnose-reader-token-0123456789ab",
		"status-only": "diagnose-status-token-0123456789ab",
		"ask-only":    "diagnose-askuse-token-0123456789ab",
	}
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"reader":      {string(rbac.StatusRead), string(rbac.ObservabilityRead)},
		"status-only": {string(rbac.StatusRead)},
		"ask-only":    {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "diagnose-root-token-0123456789abcd"},
		{Name: "reader", Role: "reader", Token: tokens["reader"]},
		{Name: "status-only", Role: "status-only", Token: tokens["status-only"]},
		{Name: "ask-only", Role: "ask-only", Token: tokens["ask-only"]},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	call := func(principal string) (int, adminapi.Diagnosis) {
		req := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(s1Body)), "127.0.0.1:43210")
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

	code, d := call("reader")
	if code != http.StatusOK || d.Code != adminapi.DiagnosisTargetUnattributed || d.Simulation.Intent != "differs" {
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
	if code, _ = call("ask-only"); code != http.StatusForbidden {
		t.Fatalf("ask-only status = %d, want 403", code)
	}
	if code, _ = call(""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", code)
	}
	if f.logReads.Load() != 1 {
		t.Fatalf("status-only, ask-only and anonymous callers read the tail: %d reads", f.logReads.Load())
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
				if d.Target != (adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:gen1", BootID: "boot-1"}) || d.Freshness.State != "current" {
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

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	status, _, body := diagnoseRequest(t, s, s1Body, ctx)
	if status == http.StatusOK || !strings.Contains(body, "no finding was produced") {
		t.Fatalf("cancelled diagnosis: %d %s", status, body)
	}
	if _, busy := s.diagnoses.Load("shared"); busy {
		t.Fatal("the principal's slot was not released")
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
