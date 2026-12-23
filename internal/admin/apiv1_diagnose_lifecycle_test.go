// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/rbac"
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
