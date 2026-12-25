// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"slices"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestDiagnoseHTTP3ListenerSelectionAndFences(t *testing.T) {
	f := newDiagnoseFixture()
	first, second := f.cfg.Servers[0].Listen, "127.0.0.1:18082"
	f.cfg.Servers[0].ServerNames = []string{"*.test.example", "[::1]"}
	f.cfg.Servers = append(f.cfg.Servers, config.ServerConfig{Listen: second, ServerNames: []string{"two.test.example"}})
	deps := f.deps()
	live := deps.LiveSnapshot()
	live.ActivationID = 5
	live.Listeners = map[string]server.BoundListenerInfo{first: {}, second: {}, "invalid": {}}
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	canPin := true
	deps.TryPinServingPublication = func() func() {
		if !canPin {
			return nil
		}
		return func() {}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	t.Run("inventory is ordered and filtered", func(t *testing.T) {
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3"}`, t.Context())
		if d.Code != adminapi.DiagnosisHTTP3Listeners || d.HTTP3 == nil ||
			!slices.Equal(d.HTTP3.Listeners, []string{first, second}) || d.HTTP3.Listener != nil {
			t.Fatal(raw)
		}
	})
	t.Run("host lookup never chooses among multiple live listeners", func(t *testing.T) {
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3","host":"two.test.example"}`, t.Context())
		if d.Code != adminapi.DiagnosisAmbiguous || d.HTTP3 == nil || d.HTTP3.Listener != nil || len(d.HTTP3.Listeners) != 2 {
			t.Fatal(raw)
		}
		_, d, raw = diagnoseRequest(t, s, `{"question":"http3","host":"ONE.test.example."}`, t.Context())
		if d.Code != adminapi.DiagnosisHTTP3Unavailable || d.Scope.Listen != first || d.HTTP3 == nil ||
			d.HTTP3.Listener == nil || d.HTTP3.Listener.AltSvc != "none" || d.HTTP3.Listener.TCPObservation != "unavailable" {
			t.Fatal(raw)
		}
		_, d, raw = diagnoseRequest(t, s, `{"question":"http3","host":"one.test.example","listen":"`+second+`"}`, t.Context())
		if d.Scope.Listen != second || d.HTTP3 == nil || d.HTTP3.Listener == nil {
			t.Fatal(raw)
		}
		for _, host := range []string{"::1", "[::1]"} {
			_, d, raw = diagnoseRequest(t, s, `{"question":"http3","host":"`+host+`"}`, t.Context())
			if d.Scope.Listen != first || d.Scope.SNI != "" || d.Scope.Host != "[::1]" {
				t.Fatal(raw)
			}
		}
	})
	t.Run("selectors fail closed", func(t *testing.T) {
		for _, body := range []string{
			`{"question":"http3","host":"*.example.com"}`,
			`{"question":"http3","listen":"https://localhost:443"}`,
			`{"question":"http3","tls_check":true}`,
			`{"question":"http3","request_id":"not-a-listener-sample"}`,
		} {
			if status, _, raw := diagnoseRequest(t, s, body, t.Context()); status != http.StatusBadRequest {
				t.Fatalf("invalid scope returned %d: %s", status, raw)
			}
		}
	})
	t.Run("permission precedes target lookup and wins over mismatches", func(t *testing.T) {
		statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{
			Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead},
		})
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3","target":{"boot_id":"old"}}`, statusOnly)
		if d.Code != adminapi.DiagnosisPermissionDenied || d.HTTP3 != nil || d.Provenance.EvidenceReads != 0 {
			t.Fatal(raw)
		}
	})
	t.Run("racing publication discards all listener evidence", func(t *testing.T) {
		canPin = false
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3","listen":"`+first+`"}`, t.Context())
		if d.Code != adminapi.DiagnosisStaleGeneration || d.HTTP3 != nil || d.Provenance.EvidenceReads != 0 {
			t.Fatal(raw)
		}
	})
	t.Run("same-activation listener transition never exposes interim inventory", func(t *testing.T) {
		canPin = true
		live.ListenersChanging = true
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3"}`, t.Context())
		if d.Code != adminapi.DiagnosisStaleGeneration || d.HTTP3 != nil || d.Provenance.EvidenceReads != 0 {
			t.Fatal(raw)
		}
	})
}
