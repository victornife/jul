// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/redact"
	"jul/internal/server"
)

const (
	diagPortalAddr = "127.0.0.1:18082"
	diagAPIAddr    = "127.0.0.1:18083"
	diagSpareAddr  = "127.0.0.1:18084"
)

func attempted(n int, backend, outcome string, status int) observability.UpstreamAttemptEntry {
	return observability.UpstreamAttemptEntry{N: n, Backend: backend, Outcome: outcome, Status: status}
}

// attribute gives the newest record the attribution fields a G3 tail writes.
func (f *diagnoseFixture) attribute(gen uint64, responder string, attempts ...observability.UpstreamAttemptEntry) {
	e := &f.logs[len(f.logs)-1]
	e.Generation, e.Attempts, e.AttemptsTotal, e.Responder = gen, attempts, len(attempts), responder
}

func evidenceFacts(d adminapi.Diagnosis, fact string) []adminapi.DiagnosisEvidence {
	var out []adminapi.DiagnosisEvidence
	for _, ev := range d.Evidence {
		if ev.Fact == fact {
			out = append(out, ev)
		}
	}
	return out
}

// retryPoolConfig routes /api/ to a two-member pool, the retry fixture.
func retryPoolConfig() *config.Config {
	cfg := diagnoseFixtureConfig()
	cfg.Upstreams = []config.UpstreamConfig{{Name: "api", Servers: []config.UpstreamServer{{Address: diagAPIAddr}, {Address: diagSpareAddr}}}}
	cfg.Servers[0].Locations = cfg.Servers[0].Locations[:2]
	cfg.Servers[0].Locations[1].ProxyPass = "http://api"
	return cfg
}

func TestDiagnoseAttribution(t *testing.T) {
	s2Body := `{"host":"127.0.0.1:18081","path":"/api/v1","request_id":"diag-s2","intended_target":"` + diagAPI + `"}`
	retryBody := `{"host":"127.0.0.1:18081","path":"/api/v1","request_id":"diag-retry","intended_target":"api"}`
	s2 := func(f *diagnoseFixture) {
		f.record("diag-s2", 502, "upstream_connect_failed")
		f.logs[0].Path = "/api/v1"
	}
	cases := []struct {
		name        string
		setup       func(*diagnoseFixture)
		body        string
		code        string
		conclusion  string
		attribution string
		check       func(*testing.T, adminapi.Diagnosis)
	}{
		{"A35 observed wrong upstream", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", 200))
		}, s1Body, adminapi.DiagnosisRouteUnexpectedSelection, adminapi.ConclusionLikely, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				at, resp := evidenceFacts(d, "attempt"), evidenceFacts(d, "responder")
				if len(at) != 1 || at[0].Attempt.Backend != diagPortalAddr || len(resp) != 1 || resp[0].Responder != diagPortalAddr {
					t.Errorf("attempt/responder evidence: %+v %+v", at, resp)
				}
				if out := evidenceFacts(d, "outcome"); len(out) != 1 || out[0].Generation != 1 || out[0].AttemptsTotal != 1 || out[0].Status != 200 {
					t.Errorf("outcome evidence: %+v", out)
				}
				if !strings.Contains(d.Summary, diagPortalAddr+" produced the response Jul relayed") || !strings.Contains(d.NextCheck.Confirm, "exact location /api/") {
					t.Errorf("summary/next: %q / %q", d.Summary, d.NextCheck.Confirm)
				}
			}},
		{"A36 identified attempt fails without a response", func(f *diagnoseFixture) {
			s2(f)
			f.attribute(1, "", attempted(1, diagAPIAddr, "upstream_connect_failed", 0))
		}, s2Body, adminapi.DiagnosisUpstreamErrorObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if len(evidenceFacts(d, "responder")) != 0 || !strings.Contains(d.Summary, "no upstream response was relayed") {
					t.Errorf("a Jul-generated 502 named a responder: %+v", d)
				}
				if !strings.Contains(d.NextCheck.Confirm, diagAPIAddr+" accepts connections") {
					t.Errorf("next check: %q", d.NextCheck.Confirm)
				}
			}},
		{"correlated backend TLS failure", func(f *diagnoseFixture) {
			s2(f)
			f.logs[0].UpstreamReason = "upstream_tls_identity"
			attempt := attempted(1, diagAPIAddr, "upstream_tls_identity", 0)
			attempt.TLSFailure = backendtls.FailureHostnameMismatch
			f.attribute(1, "", attempt)
		}, s2Body, adminapi.DiagnosisUpstreamErrorObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				at := evidenceFacts(d, "attempt")
				if len(at) != 1 || at[0].Attempt.TLSFailure != backendtls.FailureHostnameMismatch ||
					len(evidenceFacts(d, "responder")) != 0 ||
					!strings.Contains(d.Summary, "backend TLS: hostname_mismatch") ||
					!strings.Contains(d.NextCheck.Confirm, "configured backend TLS policy") {
					t.Errorf("TLS failure was not attributed to the attempt: %+v", d)
				}
			}},
		{"A37 retry: first fails, second responds", func(f *diagnoseFixture) {
			f.cfg = retryPoolConfig()
			f.record("diag-retry", 200, "")
			f.logs[0].Path = "/api/v1"
			f.attribute(1, diagSpareAddr, attempted(1, diagAPIAddr, "upstream_connect_failed", 0), attempted(2, diagSpareAddr, "response", 200))
		}, retryBody, adminapi.DiagnosisRouteSelectionObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				at := evidenceFacts(d, "attempt")
				if len(at) != 2 || at[0].Attempt.N != 1 || at[0].Attempt.Backend != diagAPIAddr || at[1].Attempt.Backend != diagSpareAddr || at[1].Attempt.Status != 200 {
					t.Errorf("attempt order: %+v", at)
				}
				if !strings.Contains(d.Summary, diagAPIAddr+" (upstream_connect_failed), then "+diagSpareAddr+" (response 200)") {
					t.Errorf("summary: %q", d.Summary)
				}
			}},
		{"redacted target query does not produce a wrong-target finding", func(f *diagnoseFixture) {
			f.cfg = retryPoolConfig()
			f.cfg.Servers[0].Locations[1].ProxyPass = "http://api?token=secret"
			f.record("diag-retry", 200, "")
			f.logs[0].Path = "/api/v1"
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", 200))
		}, `{"host":"127.0.0.1:18081","path":"/api/v1","request_id":"diag-retry","intended_target":"http://api?token=secret"}`,
			adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if d.Simulation.Intent != "unknown" {
					t.Errorf("redacted URL comparison intent = %q, want unknown", d.Simulation.Intent)
				}
				if len(d.Limitations) != 1 || !strings.Contains(d.Limitations[0], "cannot be compared") {
					t.Errorf("target comparison limitation: %v", d.Limitations)
				}
			}},
		{"matching pool name remains comparable after target redaction", func(f *diagnoseFixture) {
			f.cfg = retryPoolConfig()
			f.cfg.Servers[0].Locations[1].ProxyPass = "http://api?token=secret"
			f.record("diag-retry", 200, "")
			f.logs[0].Path = "/api/v1"
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", 200))
		}, `{"host":"127.0.0.1:18081","path":"/api/v1","request_id":"diag-retry","intended_target":"api"}`,
			adminapi.DiagnosisRouteSelectionObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if d.Simulation.Intent != "matches" || len(d.Limitations) != 0 {
					t.Errorf("known pool comparison was suppressed: intent=%q limitations=%v", d.Simulation.Intent, d.Limitations)
				}
			}},
		{"A38 request crossing a reload", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", 200))
			f.gen.Store(2)
		}, s1Body, adminapi.DiagnosisStaleGeneration, adminapi.ConclusionUnknown, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if d.Freshness.State != "stale" || len(evidenceFacts(d, "attempt")) != 1 || !strings.Contains(d.Summary, "generation 1 handled it") || !strings.Contains(d.Summary, "not compared") {
					t.Errorf("stale finding: %+v", d)
				}
			}},
		{"removed route still reports known generation mismatch", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", 200))
			f.cfg.Servers[0].Locations = nil
			f.gen.Store(2)
		}, s1Body, adminapi.DiagnosisStaleGeneration, adminapi.ConclusionUnknown, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if d.Evidence[0].Selected != nil || !strings.Contains(d.Summary, "generation 1 handled it") {
					t.Errorf("removed route hid the generation mismatch: %+v", d)
				}
			}},
		{"A39 truncated attempts", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "upstream_connect_failed", 0), attempted(2, diagPortalAddr, "upstream_connect_failed", 0),
				attempted(3, diagPortalAddr, "upstream_connect_failed", 0), attempted(4, diagPortalAddr, "upstream_connect_failed", 0))
			f.logs[0].AttemptsTotal, f.logs[0].AttemptsTruncated = 5, true
		}, s1Body, adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionUnknown,
			func(t *testing.T, d adminapi.Diagnosis) {
				if !strings.Contains(d.Summary, "1 more not recorded") || len(d.Limitations) != 1 || !strings.Contains(d.Limitations[0], "first 4") {
					t.Errorf("truncation not stated: %q %v", d.Summary, d.Limitations)
				}
			}},
		{"A40 responder contradicts the last attempt", func(f *diagnoseFixture) {
			s2(f)
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "upstream_connect_failed", 0))
		}, s2Body, adminapi.DiagnosisInconsistent, adminapi.ConclusionUnknown, adminapi.AttributionUnknown, nil},
		{"A40b attempt outside the simulated target", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
			f.attribute(1, diagAPIAddr, attempted(1, diagAPIAddr, "response", 200))
		}, s1Body, adminapi.DiagnosisInconsistent, adminapi.ConclusionUnknown, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if !strings.Contains(d.Summary, "Backend "+diagAPIAddr+" is not a member") {
					t.Errorf("summary: %q", d.Summary)
				}
			}},
		{"A41 older record without attribution", func(f *diagnoseFixture) {
			f.record("diag-s1", 200, "")
		}, s1Body, adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionUnattributed,
			func(t *testing.T, d adminapi.Diagnosis) {
				for _, ev := range d.Evidence {
					if ev.Fact != "" || ev.Generation != 0 {
						t.Errorf("older record gained attribution fields: %+v", ev)
					}
				}
			}},
		{"empty attempt evidence does not establish no attempt", func(f *diagnoseFixture) {
			f.record("diag-s1", 503, "upstream_unavailable")
			f.attribute(1, "")
		}, s1Body, adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionUnknown,
			func(t *testing.T, d adminapi.Diagnosis) {
				if strings.Contains(d.Summary, "No upstream was attempted") || !strings.Contains(d.Summary, "neither an attempt nor its absence can be established") {
					t.Errorf("empty attempt evidence was treated as proof: %q", d.Summary)
				}
				if len(d.Limitations) != 1 || !strings.Contains(d.Limitations[0], "does not establish that no upstream attempt occurred") {
					t.Errorf("limitation: %v", d.Limitations)
				}
			}},
		{"explicit no eligible backend", func(f *diagnoseFixture) {
			f.record("diag-s1", 503, "upstream_unavailable")
			f.attribute(1, "")
			f.logs[0].ServingListener = f.cfg.Servers[0].Listen
			f.logs[0].UpstreamNotAttempted = middleware.UpstreamNotAttemptedNoBackend
		}, s1Body, adminapi.DiagnosisUpstreamErrorObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				outcome := evidenceFacts(d, "outcome")
				if len(outcome) != 1 || outcome[0].UpstreamNotAttempted != middleware.UpstreamNotAttemptedNoBackend ||
					!strings.Contains(d.Summary, "no backend was eligible") {
					t.Errorf("explicit refusal not attributed: %+v", d)
				}
			}},
		{"A22 upstream error on an unintended target", func(f *diagnoseFixture) {
			f.record("diag-s1", 502, "upstream_connect_failed")
			f.attribute(1, "", attempted(1, diagPortalAddr, "upstream_connect_failed", 0))
		}, s1Body, adminapi.DiagnosisRouteUnexpectedSelection, adminapi.ConclusionLikely, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if len(evidenceFacts(d, "responder")) != 0 || !strings.Contains(d.Summary, "upstream error upstream_connect_failed") {
					t.Errorf("summary: %q", d.Summary)
				}
			}},
		{"masked secret-sourced backend is not compared", func(f *diagnoseFixture) {
			f.cfg = retryPoolConfig()
			f.record("diag-retry", 200, "")
			f.logs[0].Path = "/api/v1"
			f.attribute(1, redact.Mask, attempted(1, diagAPIAddr, "upstream_connect_failed", 0), attempted(2, redact.Mask, "response", 200))
		}, retryBody, adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionUnknown,
			func(t *testing.T, d adminapi.Diagnosis) {
				if len(d.Limitations) != 1 || !strings.Contains(d.Limitations[0], "secret reference") || !strings.Contains(d.NextCheck.Confirm, "upstream logs") {
					t.Errorf("masked backend: %v / %q", d.Limitations, d.NextCheck.Confirm)
				}
			}},
		{"discovered pool is not compared", func(f *diagnoseFixture) {
			f.cfg = retryPoolConfig()
			f.cfg.Upstreams[0].Discovery = &config.DiscoveryConfig{Type: "dns"}
			f.record("diag-retry", 200, "")
			f.logs[0].Path = "/api/v1"
			f.attribute(1, diagSpareAddr, attempted(1, diagSpareAddr, "response", 200))
		}, retryBody, adminapi.DiagnosisTargetUnattributed, adminapi.ConclusionUnknown, adminapi.AttributionObserved,
			func(t *testing.T, d adminapi.Diagnosis) {
				if len(d.Limitations) != 1 || !strings.Contains(d.Limitations[0], "discovered at runtime") {
					t.Errorf("limitations: %v", d.Limitations)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			tc.setup(f)
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			code, d, body := diagnoseRequest(t, s, tc.body, context.Background())
			if code != 200 || d.Code != tc.code || d.Conclusion != tc.conclusion || d.Attribution != tc.attribution {
				t.Fatalf("got %d %s/%s/%s, want %s/%s/%s\n%s", code, d.Code, d.Conclusion, d.Attribution, tc.code, tc.conclusion, tc.attribution, body)
			}
			if d.Provenance.Provider != "not_used" {
				t.Errorf("provider = %q", d.Provenance.Provider)
			}
			if tc.check != nil {
				tc.check(t, d)
			}
		})
	}
}

func TestDiagnoseUnresolvedIntendedTargetPreservesFailedAttempt(t *testing.T) {
	f := newDiagnoseFixture()
	f.record("diag-s1", 502, "upstream_connect_failed")
	f.attribute(1, "", attempted(1, diagPortalAddr, "upstream_connect_failed", 0))
	raw := diagnoseFixtureConfig()
	raw.Servers[0].Locations[2].ProxyPass = "${env:TARGET_URL}"
	deps := f.deps()
	snapshot := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		live := snapshot()
		live.RawConfig = raw
		return live
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	status, d, out := diagnoseRequest(t, s, s1Body, context.Background())
	if status != 200 || d.Code != adminapi.DiagnosisTargetUnattributed || d.Conclusion != adminapi.ConclusionUnknown ||
		d.Attribution != adminapi.AttributionObserved || d.Simulation.Intent != "unknown" {
		t.Fatalf("incomparable intent must not classify the observed failure: %s", out)
	}
	attempts := evidenceFacts(d, "attempt")
	if len(attempts) != 1 || attempts[0].Attempt == nil || attempts[0].Attempt.Backend != diagPortalAddr ||
		attempts[0].Attempt.Outcome != "upstream_connect_failed" || len(evidenceFacts(d, "responder")) != 0 {
		t.Fatalf("failed attempt was not preserved: %s", out)
	}
}

func TestDiagnoseTerminalActionWithMissingAttempts(t *testing.T) {
	for _, tt := range []struct {
		action, check string
		status        int
		configure     func(*config.ServerConfig)
	}{
		{adminapi.DiagnosisActionRedirectHTTPS, "redirect_https", 308, func(s *config.ServerConfig) {
			s.RedirectHTTPS = 308
		}},
		{adminapi.DiagnosisActionRewriteRedirect, "rewrite rules", 302, func(s *config.ServerConfig) {
			s.Locations[2].Rewrites = []config.RewriteConfig{{Pattern: "^/api/$", Replacement: "/login", Flag: "redirect"}}
		}},
		{adminapi.DiagnosisActionWithdrawn, "withdrawn", 403, func(s *config.ServerConfig) {
			s.Locations[2].Withdrawn = true
		}},
	} {
		t.Run(tt.action, func(t *testing.T) {
			f := newDiagnoseFixture()
			tt.configure(&f.cfg.Servers[0])
			f.record("diag-s1", tt.status, "")
			f.attribute(1, "")
			s := newTestServer(t, config.AdminConfig{}, f.deps())
			status, d, out := diagnoseRequest(t, s, s1Body, context.Background())
			if status != 200 || d.Code != adminapi.DiagnosisTargetUnattributed ||
				d.Attribution != adminapi.AttributionUnknown || !strings.Contains(d.NextCheck.Confirm, tt.check) ||
				strings.Contains(d.NextCheck.Confirm, "upstream logs") {
				t.Fatalf("terminal action must retain its next check: %s", out)
			}
		})
	}
}

func TestServingBackends(t *testing.T) {
	cfg := retryPoolConfig()
	cfg.Upstreams = append(cfg.Upstreams, config.UpstreamConfig{Name: "sock", Servers: []config.UpstreamServer{{Address: "unix:/run/app.sock"}}})
	cases := []struct {
		pass  string
		want  []string
		known bool
	}{
		{"", nil, true},
		{"http://api", []string{diagAPIAddr, diagSpareAddr}, true},
		{"http://127.0.0.1:18082/x", []string{diagPortalAddr}, true},
		{"%zz", nil, true},
	}
	for _, tc := range cases {
		got, known := servingBackends(cfg, &config.LocationConfig{ProxyPass: tc.pass})
		if known != tc.known || strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%q: %v %v, want %v %v", tc.pass, got, known, tc.want, tc.known)
		}
	}
	got, _ := servingBackends(cfg, &config.LocationConfig{ProxyPass: "http://sock"})
	if len(got) != 1 || !strings.HasPrefix(got[0], "unix:") || strings.Contains(got[0], "app.sock") {
		t.Errorf("unix label = %v, want an opaque unix:<hash>", got)
	}
}
