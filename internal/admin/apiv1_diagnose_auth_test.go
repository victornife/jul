// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/auth"
	"jul/internal/config"
	"jul/internal/egress"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestDiagnoseAuthGatesGuardAttributionOnInstalledPolicy(t *testing.T) {
	f := newDiagnoseFixture()
	loc := &f.cfg.Servers[0].Locations[0]
	loc.RouteID = new("catalog")
	loc.Auth = &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: "http://127.0.0.1:19001/auth"}}
	a, err := auth.New(t.Context(), *loc.Auth, auth.Options{
		Observe: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &egress.BlockError{Subsystem: egress.SubsystemAuth, Host: "fixture-private.example", Reason: egress.ReasonIPNotAllowed}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("guard refusal reached protected handler")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/catalog", nil))
	deps := f.deps()
	live := deps.LiveSnapshot()
	live.ActivationID = 4
	live.Listeners = map[string]server.BoundListenerInfo{f.cfg.Servers[0].Listen: {}}
	owner := server.RouteAuthEvidence{Decisions: a.Evidence()}
	live.AuthEvidence = func(string) server.RouteAuthEvidence { return owner }
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	s := newTestServer(t, config.AdminConfig{}, deps)
	for _, tc := range []struct {
		generation uint64
		enforced   bool
		policy     string
		outcome    string
	}{
		{0, false, "unavailable", "dependency_failure_unattributed"},
		{2, false, "disabled", "dependency_failure_unattributed"},
		{3, true, "enforced", "egress_policy_denied"},
	} {
		owner.EgressGeneration, owner.EgressEnforced = tc.generation, tc.enforced
		status, d, raw := diagnoseRequest(t, s, `{"question":"auth","route_id":"catalog"}`, t.Context())
		if status != http.StatusOK || d.Code != adminapi.DiagnosisAuthObserved || d.Auth == nil ||
			d.Auth.EgressPolicy != tc.policy || d.Auth.EgressGeneration != tc.generation ||
			len(d.Auth.Checks) != 1 || len(d.Auth.Checks[0].Outcomes) != 1 ||
			d.Auth.Checks[0].Outcomes[0] != (adminapi.DiagnosisAuthOutcome{Reason: tc.outcome, Count: 1}) ||
			strings.Contains(raw, "fixture-private.example") {
			t.Fatalf("guard evidence misattributed: %s", raw)
		}
	}
	_, stale, _ := diagnoseRequest(t, s, `{"question":"auth","route_id":"catalog","target":{"boot_id":"expired"}}`, t.Context())
	if stale.Code != adminapi.DiagnosisTargetMismatch || stale.Auth != nil || stale.Provenance.EvidenceReads != 0 {
		t.Fatalf("stale target read guard evidence: %+v", stale)
	}
}

func TestDiagnoseAuthScopeAndOwner(t *testing.T) {
	f := newDiagnoseFixture()
	const listen = "127.0.0.1:18081"
	policy := config.AuthConfig{Allow: []string{"127.0.0.1/32"}}
	a, err := auth.New(t.Context(), policy, auth.Options{Observe: true})
	if err != nil {
		t.Fatal(err)
	}
	a.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("excluded address reached the protected route")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	f.cfg.Servers[0].Locations = []config.LocationConfig{
		{RouteID: new("catalog"), Auth: &policy},
		{RouteID: new("withdrawn"), Auth: &policy, Withdrawn: true},
		{RouteID: new("plain")},
		{RouteID: new("missing-owner"), Auth: &policy},
		{RouteID: new("duplicate"), Auth: &policy},
		{RouteID: new("duplicate"), Auth: &policy},
	}
	f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{
		Listen: "127.0.0.1:9999", Locations: []config.LocationConfig{{RouteID: new("unbound"), Auth: &policy}},
	})
	deps := f.deps()
	live := deps.LiveSnapshot()
	live.ActivationID = 4
	live.Listeners = map[string]server.BoundListenerInfo{listen: {}}
	reads := 0
	live.AuthEvidence = func(id string) server.RouteAuthEvidence {
		reads++
		if id == "catalog" {
			return server.RouteAuthEvidence{Decisions: a.Evidence()}
		}
		return server.RouteAuthEvidence{}
	}
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	s := newTestServer(t, config.AdminConfig{}, deps)
	const query = `{"question":"auth","route_id":"catalog"}`
	for _, body := range []string{
		`{"question":"auth"}`,
		`{"question":"auth","route_id":"../../catalog"}`,
		`{"question":"auth","route_id":"catalog","request_id":"other"}`,
		`{"question":"auth","route_id":"catalog","pool":"other"}`,
		`{"question":"auth","route_id":"catalog","window_seconds":360}`,
		`{"question":"auth","route_id":"catalog","sent_under":{"boot_id":"other"}}`,
	} {
		if code, _, raw := diagnoseRequest(t, s, body, t.Context()); code != http.StatusBadRequest {
			t.Fatalf("invalid scope returned %d: %s", code, raw)
		}
	}
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{
		Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead},
	})
	for _, body := range []string{query, `{"question":"auth","route_id":"absent","target":{"boot_id":"stale"}}`} {
		_, d, _ := diagnoseRequest(t, s, body, statusOnly)
		if d.Code != adminapi.DiagnosisPermissionDenied || d.Auth != nil || reads != 0 {
			t.Fatalf("denied read resolved evidence: %+v", d)
		}
	}
	for _, id := range []string{"withdrawn", "absent", "duplicate", "unbound", "missing-owner", "plain", "catalog"} {
		status, d, _ := diagnoseRequest(t, s, `{"question":"auth","route_id":"`+id+`"}`, t.Context())
		if status != http.StatusOK {
			t.Fatalf("%s: status %d", id, status)
		}
		switch id {
		case "plain":
			if d.Code != adminapi.DiagnosisAuthNotInstalled || d.Auth != nil {
				t.Fatalf("unprotected route: %+v", d)
			}
		case "catalog":
			if d.Code != adminapi.DiagnosisAuthObserved || d.Auth == nil || d.Auth.ActivationID != 4 ||
				d.Auth.Listener != listen || len(d.Auth.Checks) != 1 || len(d.Auth.Checks[0].Outcomes) != 1 ||
				d.Auth.Checks[0].Outcomes[0] != (adminapi.DiagnosisAuthOutcome{Reason: "cidr_denied", Count: 1}) {
				t.Fatalf("installed owner: %+v, auth=%+v", d, d.Auth)
			}
		default:
			if d.Code != adminapi.DiagnosisObservationUnavailable || d.Auth != nil {
				t.Fatalf("%s: unexpected evidence: %+v", id, d)
			}
		}
	}
	if reads != 2 || f.logReads.Load() != 0 {
		t.Fatalf("owner reads=%d, log reads=%d", reads, f.logReads.Load())
	}
}

func TestDiagnoseAuthDiscardsReplacedOwner(t *testing.T) {
	for _, change := range []string{"publication", "activation", "permission"} {
		t.Run(change, func(t *testing.T) {
			f := newDiagnoseFixture()
			loc := &f.cfg.Servers[0].Locations[0]
			loc.RouteID, loc.Auth = new("catalog"), &config.AuthConfig{Deny: []string{"127.0.0.1/32"}}
			a, err := auth.New(t.Context(), *loc.Auth, auth.Options{Observe: true})
			if err != nil {
				t.Fatal(err)
			}
			deps := f.deps()
			live := deps.LiveSnapshot()
			live.ActivationID = 1
			live.Listeners = map[string]server.BoundListenerInfo{f.cfg.Servers[0].Listen: {}}
			var s *Server
			var publication bool
			live.AuthEvidence = func(string) server.RouteAuthEvidence {
				switch change {
				case "publication":
					publication = true
				case "activation":
					live.ActivationID++
				case "permission":
					s.UpdatePolicy(nil)
				}
				return server.RouteAuthEvidence{Decisions: a.Evidence()}
			}
			deps.LiveSnapshot = func() server.LiveSnapshot { return live }
			deps.TryPinServingPublication = func() func() {
				if publication {
					return nil
				}
				return func() {}
			}
			s = newTestServer(t, config.AdminConfig{}, deps)
			code, d, _ := diagnoseRequest(t, s, `{"question":"auth","route_id":"catalog"}`, t.Context())
			want := adminapi.DiagnosisStaleGeneration
			if change == "permission" {
				want = adminapi.DiagnosisPermissionDenied
			}
			if code != http.StatusOK || d.Code != want || d.Auth != nil || d.Provenance.EvidenceReads != 0 {
				t.Fatalf("replaced owner disclosed evidence: %d %+v", code, d)
			}
		})
	}
}
