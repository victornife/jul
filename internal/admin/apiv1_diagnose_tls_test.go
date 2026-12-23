// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestDiagnoseTLSRejectsUnscopedRequest(t *testing.T) {
	f := newDiagnoseFixture()
	s := newTestServer(t, config.AdminConfig{}, f.deps())
	for _, body := range []string{
		`{"question":"tls","sni":"safe.example"}`,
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
