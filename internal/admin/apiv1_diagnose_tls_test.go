// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestDiagnoseTLSReadsBoundPreHTTPEvidence(t *testing.T) {
	addr := adminFreeAddr(t)
	cert, key := writeAdminTestCert(t, t.TempDir(), "listener")
	_, _, caFile := writeAdminTestCA(t, t.TempDir())
	pem, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid fixture server certificate")
	}
	cfg := &config.Config{
		Global: config.GlobalConfig{ShutdownTimeout: config.Duration(time.Second)},
		Servers: []config.ServerConfig{{
			Listen: addr,
			TLS: &config.TLSConfig{Enabled: true, Cert: cert, Key: key,
				ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: caFile}},
			Locations: []config.LocationConfig{
				{RouteID: new("guarded"), RequireClientCert: true},
				{RouteID: new("public")},
			},
		}},
	}
	serving := server.New(cfg, cfg, lifecycle.ComputeFingerprint(cfg), slog.New(slog.DiscardHandler),
		func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
			return map[string]http.Handler{addr: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("a missing client certificate reached HTTP")
				w.WriteHeader(http.StatusNoContent)
			})}, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, nil, nil
		}, nil, nil)
	ready := make(chan struct{})
	serving.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serving.Run(ctx, nil, redact.State{}) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("TLS listener did not publish")
	}
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: "localhost", RootCAs: roots},
	}}
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get("https://" + addr + "/")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatal("a required-client listener accepted an anonymous connection")
	}
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.LiveSnapshot = serving.LiveSnapshot
	s := newTestServer(t, config.AdminConfig{}, deps)
	body := `{"question":"tls","listen":"` + addr + `"}`
	for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
		code, d, raw := diagnoseRequest(t, s, body, t.Context())
		if code != http.StatusOK || d.TLS == nil || d.TLS.ClientAuth == nil {
			t.Fatalf("listener finding = %d %+v", code, d)
		}
		r := d.TLS.ClientAuth
		if d.Code != adminapi.DiagnosisTLSClientAuthObserved || r.Mode != "require" || !r.HasProtectedLocations || d.TLS.Fingerprint != "" {
			t.Fatalf("did not read the installed listener policy without SNI: %+v", d)
		}
		if len(r.Observations) != 0 {
			if len(r.Observations) != 1 || r.Observations[0].Outcome != "client_certificate_missing" ||
				r.Observations[0].Stage != "handshake" || r.Observations[0].Transport != "tcp" {
				t.Fatalf("missing typed TLS owner evidence: %+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("did not read the real TLS failure: %s", raw)
		}
	}
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead}})
	_, denied, _ := diagnoseRequest(t, s, body, statusOnly)
	if denied.TLS == nil || denied.TLS.ClientAuth == nil || denied.TLS.ClientAuth.State != "permission_denied" ||
		len(denied.TLS.ClientAuth.Observations) != 0 {
		t.Fatalf("status-only scope disclosed handshake history: %+v", denied)
	}
	for _, route := range []string{"guarded", "public", "not-on-listener"} {
		_, d, _ := diagnoseRequest(t, s, `{"question":"tls","listen":"`+addr+`","route_id":"`+route+`"}`, t.Context())
		if route == "not-on-listener" {
			if d.Code != adminapi.DiagnosisObservationUnavailable || d.TLS == nil || d.TLS.ClientAuth != nil {
				t.Fatalf("unbound route must not get listener policy: %+v", d)
			}
		} else if d.TLS == nil || d.TLS.ClientAuth == nil ||
			d.TLS.ClientAuth.RouteRequiresClientCert == nil || *d.TLS.ClientAuth.RouteRequiresClientCert != (route == "guarded") {
			t.Fatalf("incorrect client-auth policy for %s: %+v", route, d)
		}
	}
}

func TestDiagnoseTLSRejectsUnscopedRequest(t *testing.T) {
	f := newDiagnoseFixture()
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	for _, body := range []string{
		`{"question":"tls","sni":"safe.example"}`,
		`{"question":"tls","listen":"127.0.0.1:8443","tls_check":true}`,
		`{"question":"tls","listen":"127.0.0.1:8443","sni":"127.0.0.1"}`,
		`{"question":"tls","listen":"127.0.0.1:8443","sni":"safe.example:8443"}`,
		`{"question":"tls","listen":"127.0.0.1:8443","sni":"*.example"}`,
		`{"question":"tls","listen":"127.0.0.1:8443","sni":"safe.example","request_id":"old"}`,
		`{"host":"safe.example","path":"/","tls_check":true}`,
	} {
		if got, _, raw := diagnoseRequest(t, s, body, t.Context()); got != http.StatusBadRequest {
			t.Fatalf("invalid request %s returned %d: %s", body, got, raw)
		}
		if got, _, raw := diagnoseRequest(t, s, `{"question":"tls","listen":"127.0.0.1:8443","sni":"safe.example","tls_check":true}`, t.Context()); got != http.StatusForbidden {
			t.Fatalf("unauthenticated admin mode allowed a local check: %d %s", got, raw)
		}
	}
}

func TestDiagnoseTLSInstalledListener(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, sni, code     string
		notBefore, notAfter time.Time
	}{
		{"valid", "localhost", adminapi.DiagnosisTLSMaterialObserved, now.Add(-time.Hour), now.Add(time.Hour)},
		{"wrong name", "other.example", adminapi.DiagnosisTLSNameMismatch, now.Add(-time.Hour), now.Add(time.Hour)},
		{"expired", "localhost", adminapi.DiagnosisTLSExpired, now.Add(-2 * time.Hour), now.Add(-time.Hour)},
		{"not yet valid", "localhost", adminapi.DiagnosisTLSNotYetValid, now.Add(time.Hour), now.Add(2 * time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tlsAddr, plainAddr = "127.0.0.1:0", "0.0.0.0:0"
			cert, key := writeTestCertWindow(t, t.TempDir(), "diag", tc.notBefore, tc.notAfter)
			cfg := &config.Config{
				Global: config.GlobalConfig{ShutdownTimeout: config.Duration(time.Second)},
				Servers: []config.ServerConfig{
					{Listen: plainAddr},
					{Listen: tlsAddr, TLS: &config.TLSConfig{Enabled: true, Cert: cert, Key: key}},
				},
			}
			h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("TLS diagnosis sent HTTP")
				w.WriteHeader(http.StatusNoContent)
			})
			srv := server.New(cfg, cfg, lifecycle.ComputeFingerprint(cfg), slog.New(slog.DiscardHandler),
				func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
					return map[string]http.Handler{tlsAddr: h, plainAddr: h}, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, nil, nil
				}, nil, nil)
			ready := make(chan struct{})
			srv.OnInitialGenerationReady = func() { close(ready) }
			done := make(chan struct{})
			var runErr error
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				defer close(done)
				runErr = srv.Run(ctx, nil, redact.State{})
			}()
			t.Cleanup(func() {
				cancel()
				<-done
				if runErr != nil {
					t.Error(runErr)
				}
			})
			select {
			case <-ready:
			case <-done:
				t.Fatal("server exited before publication", runErr)
			case <-time.After(5 * time.Second):
				t.Fatal("listener publication timed out")
			}

			live := srv.LiveSnapshot()
			s := newTestServer(t, config.AdminConfig{}, Deps{LiveSnapshot: func() server.LiveSnapshot { return live }})
			input := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{Listen: tlsAddr, SNI: tc.sni}}
			authorized := func() bool { return true }
			got := s.readTLSDiagnosis(t.Context(), live, input, authorized, true, false)
			if got.Code != tc.code || got.TLS.Intent != "file" || len(got.TLS.Fingerprint) != 64 ||
				got.TLS.Handshake != "not_observed" || len(got.NextCheck.Jul) != 2 {
				t.Fatalf("passive finding = %+v, TLS = %+v", got, got.TLS)
			}
			listenerOnly := input
			listenerOnly.Scope.SNI = ""
			whole := s.readTLSDiagnosis(t.Context(), live, listenerOnly, authorized, true, false)
			if whole.Code != adminapi.DiagnosisTLSClientAuthObserved || whole.TLS.ClientAuth.Mode != "none" ||
				whole.TLS.Fingerprint != "" || whole.TLS.Handshake != "not_observed" || len(whole.NextCheck.Jul) != 1 {
				t.Fatalf("listener-only diagnosis selected or checked a leaf: %+v", whole.TLS)
			}
			input.Scope.TLSCheck = true
			stale := live
			stale.ActivationID++
			got = s.readTLSDiagnosis(t.Context(), stale, input, authorized, true, false)
			if got.Code != tc.code || got.TLS.Handshake != "not_observed" {
				t.Fatalf("a stale listener was probed: %+v", got.TLS)
			}
			checkCtx, stop := context.WithTimeout(t.Context(), 2*time.Second)
			defer stop()
			got = s.readTLSDiagnosis(checkCtx, live, input, authorized, true, false)
			if got.Code != adminapi.DiagnosisTLSHandshakeObserved || len(got.Evidence) != 2 ||
				got.Evidence[1].Fact != "handshake_check" || got.TLS.Handshake == "verified" {
				t.Fatalf("explicit check = %+v, TLS = %+v", got, got.TLS)
			}
			withClientAuth := live
			effective := *live.EffectiveConfig
			effective.Servers = append([]config.ServerConfig(nil), effective.Servers...)
			policy := *effective.Servers[1].TLS
			policy.ClientAuth = &config.ClientAuthConfig{Mode: "require"}
			effective.Servers[1].TLS = &policy
			withClientAuth.EffectiveConfig = &effective
			got = s.readTLSDiagnosis(checkCtx, withClientAuth, input, authorized, true, false)
			if got.Code != tc.code || got.TLS.Handshake != "unsupported_listener" || len(got.Evidence) != 1 {
				t.Fatalf("client-auth listener = %+v, TLS = %+v", got, got.TLS)
			}
			input.Scope.Listen = plainAddr
			if got := s.readTLSDiagnosis(t.Context(), live, input, authorized, true, false); got.TLS.Intent != "plaintext" {
				t.Fatalf("plain listener reported %+v", got.TLS)
			}
			input.Scope.Listen = "127.0.0.1:9"
			if got := s.readTLSDiagnosis(t.Context(), live, input, authorized, true, false); got.TLS.Intent != "unknown" {
				t.Fatalf("unbound address reported %+v", got.TLS)
			}
			cancel()
			<-done
			input.Scope.Listen = tlsAddr
			got = s.readTLSDiagnosis(checkCtx, live, input, authorized, true, false)
			if got.Code != tc.code || got.TLS.Handshake != "connection_failed" {
				t.Fatalf("stopped listener = %+v, TLS = %+v", got, got.TLS)
			}
		})
	}
}

func TestDiagnoseTLSHistoryIsScopedAndDoesNotProveMaterial(t *testing.T) {
	const addr = "127.0.0.1:8443"
	const body = `{"question":"tls","listen":"` + addr + `","sni":"acme.example"}`
	f := newDiagnoseFixture()
	deps := f.deps()
	snapshot := deps.LiveSnapshot()
	snapshot.Listeners = map[string]server.BoundListenerInfo{addr: {Addr: addr, TLSEnabled: true}}
	f.cfg.Servers = []config.ServerConfig{{Listen: addr, TLS: &config.TLSConfig{
		Enabled: true, ACME: &config.ACMEConfig{Enabled: true, Domains: []string{"acme.example"}},
	}}}
	deps.LiveSnapshot = func() server.LiveSnapshot { return snapshot }
	seen := make(chan string, 2)
	deps.CertRenewalObservation = func(sni string) (time.Time, bool) {
		seen <- sni
		return time.Now().Add(-time.Minute), false
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	reader := func(perms ...rbac.Permission) rbac.Identity {
		return rbac.Identity{Principal: "reader", Permissions: perms}
	}
	statusOnly := rbac.WithIdentity(t.Context(), reader(rbac.StatusRead))
	_, d, _ := diagnoseRequest(t, s, body, statusOnly)
	if d.Code != adminapi.DiagnosisObservationUnavailable || d.TLS == nil || d.TLS.Intent != "acme" ||
		d.TLS.Handshake != "not_observed" || len(d.Evidence) != 0 || len(seen) != 0 {
		t.Fatalf("status-only scope disclosed history or material: %+v", d)
	}
	check := strings.TrimSuffix(body, "}") + `,"tls_check":true}`
	if got, _, raw := diagnoseRequest(t, s, check, statusOnly); got != http.StatusForbidden {
		t.Fatalf("local check without permission returned %d: %s", got, raw)
	}
	eligible := rbac.WithIdentity(t.Context(), reader(rbac.StatusRead, rbac.ObservabilityRead))
	_, d, _ = diagnoseRequest(t, s, body, eligible)
	if len(d.Evidence) != 1 || d.Evidence[0].Source != "tls.renewal_history" ||
		d.Conclusion != adminapi.ConclusionUnknown || d.TLS.Fingerprint != "" || len(seen) != 1 || <-seen != "acme.example" {
		t.Fatalf("renewal evidence was not scoped: %+v", d)
	}
	_, d, _ = diagnoseRequest(t, s, strings.Replace(body, "acme.example", "other.example", 1), eligible)
	if len(d.Evidence) != 0 || len(seen) != 0 {
		t.Fatalf("unrelated domain history was read: %+v", d)
	}
}
