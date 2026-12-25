// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"fmt"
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
		if d.Code != adminapi.DiagnosisPermissionDenied || d.HTTP3 != nil || d.Provenance.EvidenceReads != 0 ||
			d.Target != (adminapi.DiagnosisTarget{}) {
			t.Fatal(raw)
		}
	})
	t.Run("a bounded inventory does not prevent selecting a known listener", func(t *testing.T) {
		for i := 0; i < maxHTTP3Listeners; i++ {
			addr := fmt.Sprintf("127.0.0.1:%d", 15000+i)
			live.Listeners[addr] = server.BoundListenerInfo{}
			defer delete(live.Listeners, addr)
		}
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3"}`, t.Context())
		if d.HTTP3 == nil || !d.HTTP3.MoreListeners || len(d.HTTP3.Listeners) != maxHTTP3Listeners ||
			slices.Contains(d.HTTP3.Listeners, second) {
			t.Fatal(raw)
		}
		_, d, raw = diagnoseRequest(t, s, `{"question":"http3","listen":"`+second+`"}`, t.Context())
		if d.HTTP3 == nil || d.HTTP3.Listener == nil || d.HTTP3.Listener.Listen != second {
			t.Fatal(raw)
		}
	})
	t.Run("mismatched and unbound targets do not expose listener detail", func(t *testing.T) {
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3","target":{"boot_id":"old"}}`, t.Context())
		if d.Code != adminapi.DiagnosisTargetMismatch || d.HTTP3 != nil || d.Provenance.EvidenceReads != 0 {
			t.Fatal(raw)
		}
		_, d, raw = diagnoseRequest(t, s, `{"question":"http3","listen":"127.0.0.1:19001"}`, t.Context())
		if d.Code != adminapi.DiagnosisObservationUnavailable || d.HTTP3 == nil || d.HTTP3.Listener != nil {
			t.Fatal(raw)
		}
		_, d, raw = diagnoseRequest(t, s, `{"question":"http3","host":"two.test.example","listen":"127.0.0.1:19001"}`, t.Context())
		if d.Code != adminapi.DiagnosisObservationUnavailable || d.HTTP3 == nil || d.HTTP3.Listener != nil {
			t.Fatal(raw)
		}
	})
	t.Run("a configured host without a bound listener is unavailable", func(t *testing.T) {
		bound := live.Listeners
		live.Listeners = nil
		defer func() { live.Listeners = bound }()
		_, d, raw := diagnoseRequest(t, s, `{"question":"http3","host":"two.test.example"}`, t.Context())
		if d.Code != adminapi.DiagnosisObservationUnavailable || d.HTTP3 == nil || d.HTTP3.Listener != nil ||
			len(d.HTTP3.Listeners) != 0 {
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

func TestHTTP3CurrentFaultAndAdmissionBeatProtocolSample(t *testing.T) {
	state := server.ListenerHTTP3State{Configured: true, Active: true}
	finding := adminapi.DiagnosisHTTP3Listener{TLS: true, HTTP3Observation: "observed"}
	admission := &adminapi.DiagnosisAdmission{Transports: []adminapi.DiagnosisTransportGate{
		{Transport: "tcp", Queue: &adminapi.DiagnosisConnectionQueue{Waiting: 1}},
		{Transport: "quic", Queue: &adminapi.DiagnosisConnectionQueue{}},
	}}
	if code, _ := classifyHTTP3(&finding, true, state, admission, nil); code != adminapi.DiagnosisHTTP3Observed {
		t.Fatalf("a TCP wait displaced a current HTTP/3 sample: %s", code)
	}
	admission.Transports[1].Queue.Waiting = 1
	if code, _ := classifyHTTP3(&finding, true, state, admission, nil); code != adminapi.DiagnosisHTTP3Queued {
		t.Fatalf("a current QUIC wait was hidden by a prior completion: %s", code)
	}
	state.Active, state.Failure = false, server.HTTP3AcceptLoopFailed
	if code, _ := classifyHTTP3(&finding, true, state, admission, nil); code != adminapi.DiagnosisHTTP3Degraded ||
		finding.HTTP3Observation != "unavailable" {
		t.Fatalf("a QUIC wait or completion hid the accept-loop loss: %s, %+v", code, finding)
	}
}

func TestHTTP3QuietEvidenceCannotVerifyANewConnection(t *testing.T) {
	active := server.ListenerHTTP3State{Configured: true, Active: true}
	finding := adminapi.DiagnosisHTTP3Listener{TLS: true, HTTP3Observation: "fresh_connection_unverified"}
	if code, _ := classifyHTTP3(&finding, true, active, nil, nil); code != adminapi.DiagnosisHTTP3Quiet {
		t.Fatalf("a reused connection verified current acceptance: %s", code)
	}
	finding.HTTP3Observation = "quiet"
	tls := &adminapi.DiagnosisTLS{ClientAuth: &adminapi.DiagnosisClientAuth{
		Observations: []adminapi.DiagnosisClientAuthObservation{{Transport: "tcp", Outcome: "client_revoked"}},
	}}
	if code, _ := classifyHTTP3(&finding, true, active, nil, tls); code != adminapi.DiagnosisHTTP3Quiet {
		t.Fatalf("a TCP refusal was attributed to QUIC: %s", code)
	}
	tls.ClientAuth.Observations[0].Transport = "quic"
	if code, _ := classifyHTTP3(&finding, true, active, nil, tls); code != adminapi.DiagnosisHTTP3TLSRefused {
		t.Fatalf("an attributable QUIC refusal was lost: %s", code)
	}
	active.Active = false
	if code, _ := classifyHTTP3(&finding, true, active, nil, tls); code != adminapi.DiagnosisHTTP3NotActive {
		t.Fatalf("older TLS evidence replaced the inactive listener state: %s", code)
	}
	active.Configured = false
	if code, _ := classifyHTTP3(&finding, true, active, nil, tls); code != adminapi.DiagnosisHTTP3Disabled {
		t.Fatalf("older TLS evidence replaced the disabled listener state: %s", code)
	}
}
