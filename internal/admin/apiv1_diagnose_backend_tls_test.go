// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestDiagnoseBackendTLSBindsOwnersAndGrants(t *testing.T) {
	f := newDiagnoseFixture()
	f.cfg.Servers[0].Locations = []config.LocationConfig{
		{RouteID: new("direct"), ProxyPass: "https://127.0.0.1:8443"},
		{RouteID: new("pooled"), ProxyPass: "https://origin", BackendTLS: &config.BackendTLSConfig{}},
	}

	t.Run("refuses unbound or cross-question evidence", func(t *testing.T) {
		f := newDiagnoseFixture()
		f.cfg.Servers[0].Locations = []config.LocationConfig{
			{RouteID: new("discovered"), ProxyPass: "https://dynamic"},
			{RouteID: new("plaintext"), ProxyPass: "http://dynamic"},
		}
		f.cfg.Upstreams = []config.UpstreamConfig{{Name: "dynamic"}}
		evidence := backendtls.NewTransportEvidence(nil, "https")
		evidence.Record("127.0.0.1:8443", time.Now(), &tls.ConnectionState{HandshakeComplete: true}, nil)
		deps := f.deps()
		snapshot := deps.LiveSnapshot()
		snapshot.BackendTLSEvidence = func(id string) *backendtls.TransportEvidence {
			if id == "discovered" {
				return evidence
			}
			return nil
		}
		deps.LiveSnapshot = func() server.LiveSnapshot { return snapshot }
		deps.PoolHealth = func(uint64, upstream.PoolSnapshotKey, int) (upstream.PoolHealth, bool, func() bool) {
			return upstream.PoolHealth{Dynamic: true, Total: 1, Members: []upstream.MemberHealth{
				{Identity: upstream.BackendIdentity{Address: "127.0.0.1:8443"}},
			}}, true, func() bool { return true }
		}
		s := newTestServer(t, config.AdminConfig{}, deps)
		for _, body := range []string{
			`{"question":"backend_tls"}`,
			`{"question":"backend_tls","route_id":"discovered","pool":"dynamic"}`,
			`{"question":"backend_tls","route_id":"discovered","request_id":"untrusted"}`,
			`{"question":"backend_tls","pool":"../../outside"}`,
			`{"question":"backend_tls","pool":"dynamic","tls_check":true}`,
			`{"question":"route","host":"test","path":"/","route_id":"discovered"}`,
		} {
			if code, _, raw := diagnoseRequest(t, s, body, t.Context()); code != http.StatusBadRequest {
				t.Fatalf("invalid TLS observation scope %s returned %d: %s", body, code, raw)
			}
		}
		_, d, _ := diagnoseRequest(t, s, `{"question":"backend_tls","route_id":"discovered"}`, t.Context())
		if d.BackendTLS == nil || d.BackendTLS.State != "member_scope_unavailable" || len(d.BackendTLS.Observations) != 0 {
			t.Fatalf("an address alone cannot identify a discovered workload: %+v", d.BackendTLS)
		}
		for _, body := range []string{
			`{"question":"backend_tls","route_id":"plaintext"}`,
			`{"question":"backend_tls","route_id":"unknown"}`,
			`{"question":"backend_tls","pool":"dynamic"}`,
		} {
			_, d, _ = diagnoseRequest(t, s, body, t.Context())
			if d.Code != adminapi.DiagnosisObservationUnavailable || d.BackendTLS != nil {
				t.Fatalf("non-TLS or nonexistent transport acquired evidence: %s %+v", body, d)
			}
		}
	})
	f.cfg.Upstreams = []config.UpstreamConfig{{Name: "origin", BackendTLS: &config.BackendTLSConfig{}}}
	policy, err := backendtls.Resolve(backendtls.Options{ServerName: "origin.example"}, "origin")
	if err != nil {
		t.Fatal(err)
	}
	direct := backendtls.NewTransportEvidence(policy, "https")
	traffic := backendtls.NewTransportEvidence(policy, "https")
	probe := backendtls.NewTransportEvidence(policy, "https")
	const member = "127.0.0.1:9443"
	state := &tls.ConnectionState{HandshakeComplete: true, VerifiedChains: [][]*x509.Certificate{{}}}
	direct.Record("127.0.0.1:8443", time.Now(), state, nil)
	traffic.Record(member, f.activated.Add(-time.Second), state, nil)
	traffic.Record("127.0.0.1:7000", time.Now(), state, nil)
	traffic.Record(member, time.Now(), nil, x509.HostnameError{Host: "not-disclosed"})
	probe.Record(member, time.Now(), state, nil)

	deps := f.deps()
	snapshot := deps.LiveSnapshot()
	snapshot.BackendTLSEvidence = func(id string) *backendtls.TransportEvidence {
		switch id {
		case "direct":
			return direct
		case "pooled":
			return traffic
		default:
			t.Errorf("unexpected TLS evidence lookup of %q", id)
			return nil
		}
	}
	deps.LiveSnapshot = func() server.LiveSnapshot { return snapshot }
	reads, fenced := 0, true
	fenceReads, loseMembership := 0, false
	deps.PoolHealth = func(gen uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
		reads++
		if gen != snapshot.Generation || key.Name != "origin" || key.Scheme != "https" || limit != maxDiagnosisPoolMembers {
			t.Errorf("invalid pool lookup: %d %+v %d", gen, key, limit)
		}
		return upstream.PoolHealth{
			Members: []upstream.MemberHealth{{Identity: upstream.BackendIdentity{Address: member}}},
			Total:   1, TLSEvidence: probe,
		}, true, func() bool {
			fenceReads++
			return fenced && (!loseMembership || fenceReads == 1)
		}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead}})
	observe := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "observe", Permissions: []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead}})
	configRead := rbac.WithIdentity(t.Context(), rbac.Identity{Principal: "config", Permissions: []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead, rbac.ConfigRead}})
	const (
		pooled = `{"question":"backend_tls","route_id":"pooled"}`
		pool   = `{"question":"backend_tls","pool":"origin"}`
	)
	code, d, _ := diagnoseRequest(t, s, pooled, statusOnly)
	if code != http.StatusOK || d.BackendTLS == nil || d.BackendTLS.State != "permission_denied" ||
		d.BackendTLS.ServerName != "" || len(d.BackendTLS.Observations) != 0 || reads != 0 {
		t.Fatalf("status-only scope must not disclose traffic or names: %d %+v", code, d.BackendTLS)
	}
	_, d, _ = diagnoseRequest(t, s, pooled, observe)
	if d.Code != adminapi.DiagnosisBackendTLSObserved || d.BackendTLS == nil ||
		d.BackendTLS.PolicySource != "route" || d.BackendTLS.ServerName != "" ||
		len(d.BackendTLS.Observations) != 1 || d.BackendTLS.Observations[0].Outcome != backendtls.FailureHostnameMismatch ||
		d.BackendTLS.Observations[0].Source != "traffic" || d.BackendTLS.Observations[0].Member != member {
		t.Fatalf("route must use only fresh, current member evidence: %+v", d.BackendTLS)
	}
	_, d, _ = diagnoseRequest(t, s, pool, configRead)
	if d.BackendTLS == nil || d.BackendTLS.PolicySource != "pool" || d.BackendTLS.ServerName != "origin.example" ||
		len(d.BackendTLS.Observations) != 1 || d.BackendTLS.Observations[0].Outcome != "verified_server" ||
		d.BackendTLS.Observations[0].Source != "probe" {
		t.Fatalf("pool must use only its probe ownership: %+v", d.BackendTLS)
	}
	fenced = false
	_, d, _ = diagnoseRequest(t, s, pooled, observe)
	if d.Code != adminapi.DiagnosisStaleGeneration || d.BackendTLS != nil {
		t.Fatalf("a superseded pool disclosed evidence: %+v", d)
	}
	fenced, loseMembership, fenceReads = true, true, 0
	_, d, _ = diagnoseRequest(t, s, pooled, observe)
	if d.Code != adminapi.DiagnosisStaleGeneration || d.BackendTLS != nil || fenceReads != 2 {
		t.Fatalf("pool changed after the first fence check but still disclosed evidence: %+v", d)
	}
	_, d, _ = diagnoseRequest(t, s, `{"question":"backend_tls","route_id":"direct"}`, observe)
	if d.BackendTLS == nil || d.BackendTLS.PolicySource != "default" || len(d.BackendTLS.Observations) != 1 ||
		d.BackendTLS.Observations[0].Outcome != "verified_server" {
		t.Fatalf("another pool's state influenced an independent direct route: %+v", d)
	}
	if f.logReads.Load() != 0 {
		t.Fatal("TLS diagnosis consulted access records")
	}
}
