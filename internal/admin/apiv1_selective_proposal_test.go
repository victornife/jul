// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestSelectiveBackendTLSNameReview(t *testing.T) {
	for _, mode := range []string{"managed", "file_owned"} {
		t.Run(mode, func(t *testing.T) {
			f := newDiagnoseFixture()
			loc := &f.cfg.Servers[0].Locations[2]
			loc.RouteID = new("tls-route")
			loc.ProxyPass = "https://" + diagPortalAddr
			loc.BackendTLS = &config.BackendTLSConfig{ServerName: "old.example", MinVersion: "1.3"}
			raw, err := config.Marshal(f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			f.cfg, err = config.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			f.record("review-tls", 502, "upstream_tls_identity")
			at := attempted(1, diagPortalAddr, "upstream_tls_identity", 0)
			at.TLSFailure = backendtls.FailureHostnameMismatch
			f.attribute(1, "", at)
			f.logs[0].RouteID = "tls-route"
			deps := f.deps()
			originalPolicy, err := backendtls.Resolve(f.cfg.Servers[0].Locations[2].BackendTLS.Options(), "")
			if err != nil {
				t.Fatal(err)
			}
			snapshot := deps.LiveSnapshot
			matchesRemaining := -1
			trackLoadedPolicy := true
			deps.LiveSnapshot = func() server.LiveSnapshot {
				live := snapshot()
				if !trackLoadedPolicy {
					return live
				}
				live.BackendTLSMatches = func(id, fingerprint string, roots *x509.CertPool) bool {
					if matchesRemaining == 0 {
						return false
					}
					if matchesRemaining > 0 {
						matchesRemaining--
					}
					return id == "tls-route" && fingerprint == originalPolicy.Fingerprint() &&
						originalPolicy.ClientConfig().RootCAs.Equal(roots)
				}
				return live
			}
			deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(raw), nil }
			deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode, Source: "explicit"} }
			s := newTestServer(t, config.AdminConfig{}, deps)
			status, finding, reply := diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api/","request_id":"review-tls"}`, t.Context())
			if status != 200 || finding.Code != adminapi.DiagnosisUpstreamErrorObserved {
				t.Fatalf("TLS fixture: %d %s", status, reply)
			}
			req := adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
				Selective: &adminapi.SelectiveProposal{Recipe: adminapi.ProposalBackendTLSName,
					Intent: adminapi.ProposalIntent{OwnerReference: "origin-owner", Member: diagPortalAddr, ServerName: "new.example"}},
			}
			review := callRouteProposal(t, s, req)
			if review.Patch != nil || review.Selective.Edit.Field != "backend_tls.server_name" ||
				len(review.Selective.RouteConsumers) != 1 || review.Selective.RouteConsumers[0].RouteID != "tls-route" {
				t.Fatalf("wrong review: %+v", review)
			}
			bound := bindSelectiveReview(req, review)
			export := callRouteProposal(t, s, bound)
			if export.Patch == nil || export.Patch.ServerNames == nil ||
				export.Patch.Op != "route_set_backend_tls_server_name" || export.Patch.ServerName != "new.example" {
				t.Fatalf("wrong export: %+v", export)
			}
			patch := patchApplyRequest{BaseVersion: bound.BaseVersion, Ops: []patchRequest{{
				Op: export.Patch.Op, Listen: export.Patch.Listen, ServerNames: *export.Patch.ServerNames,
				MatchType: export.Patch.MatchType, Path: export.Patch.Path, ServerName: export.Patch.ServerName,
			}}}
			if denied := submitSelectivePatch(t, s, "/api/config/patch/preview", patch); denied.Code != http.StatusBadRequest {
				t.Fatalf("unbound preview: %d %s", denied.Code, denied.Body)
			}
			patch.ProposalReview = &bound
			preview := submitSelectivePatch(t, s, "/api/config/patch/preview", patch)
			var plan patchPreviewResponse
			if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &plan) != nil ||
				!plan.Valid || plan.ProposalSharingAcknowledgement == "" {
				t.Fatalf("bound preview missing native sharing acknowledgement: %d %s", preview.Code, preview.Body)
			}
			trackLoadedPolicy = false
			if got := callRouteProposalError(t, s, bound); got.Error.Code != adminapi.CodeStaleEvidence {
				t.Fatalf("missing installed policy: %+v", got)
			}
			trackLoadedPolicy = true
			unproven := req
			unproven.Finding.Conclusion = adminapi.ConclusionUnknown
			if got := callRouteProposalError(t, s, unproven); got.Error.Code != adminapi.CodeStaleEvidence {
				t.Fatalf("nondecisive finding accepted: %+v", got)
			}
			for _, fact := range []string{"outcome", "attempt", "responder"} {
				bad := req
				bad.Finding.Evidence = slices.Clone(req.Finding.Evidence)
				for _, ev := range req.Finding.Evidence {
					if ev.Fact == fact || fact == "responder" && ev.Fact == "attempt" {
						ev.Fact = fact
						bad.Finding.Evidence = append(bad.Finding.Evidence, ev)
						break
					}
				}
				if got := callRouteProposalError(t, s, bad); got.Error.Code != adminapi.CodeStaleEvidence {
					t.Fatalf("contradictory %s evidence was not refused: %+v", fact, got)
				}
			}
			otherRecipe := *req.Selective
			otherRecipe.Recipe = adminapi.ProposalRouteTarget
			bad := req
			bad.Selective = &otherRecipe
			if got := callRouteProposalError(t, s, bad); got.Error.Code != adminapi.CodeInvalidRequest {
				t.Fatalf("name accepted for non-TLS recipe: %+v", got)
			}
			matchesRemaining = 1
			if got := callRouteProposalError(t, s, bound); got.Error.Code != adminapi.CodeStaleEvidence ||
				!strings.Contains(got.Error.Message, "trust material changed during review") {
				t.Fatalf("rotation during review: %+v", got)
			}
			matchesRemaining = -1
			for _, name := range []string{"", "*.example", "old.example"} {
				invalid := *req.Selective
				invalid.Intent.ServerName = name
				bad := req
				bad.Selective = &invalid
				got := callRouteProposalError(t, s, bad)
				if got.Error.Code != adminapi.CodeInvalidRequest {
					t.Fatalf("invalid server name %q: %+v", name, got)
				}
			}
			wrong := *req.Selective
			wrong.Intent.Member = diagAPIAddr
			req.Selective = &wrong
			if got := callRouteProposalError(t, s, req); got.Error.Code != adminapi.CodeStaleEvidence {
				t.Fatalf("wrong member: %+v", got)
			}
			f.gen.Add(1)
			if got := callRouteProposalError(t, s, bound); got.Error.Code != adminapi.CodeStaleEvidence {
				t.Fatalf("changed generation: %+v", got)
			}
		})
	}
}

func TestBackendTLSNameOperationRequiresExactVerifiedRoute(t *testing.T) {
	cfg := newDiagnoseFixture().cfg
	loc := &cfg.Servers[0].Locations[2]
	loc.BackendTLS = &config.BackendTLSConfig{ServerName: "before.example", InsecureSkipVerify: true}
	op := patchRequest{Op: "route_set_backend_tls_server_name", Listen: cfg.Servers[0].Listen,
		MatchType: loc.Match.Type, Path: "/not-a-route", ServerName: "after.example"}
	if _, err := applyPatch(cfg, op); err == nil {
		t.Fatal("patch accepted a missing route")
	}
	op.Path = loc.Match.Path
	if _, err := applyPatch(cfg, op); err == nil || !strings.Contains(err.Error(), "verified route-local policy") {
		t.Fatalf("patch accepted an unverified route: %v", err)
	}
	if loc.BackendTLS.ServerName != "before.example" {
		t.Fatal("ineligible patch mutated the route")
	}
}

func selectiveRouteFixture(t *testing.T, mode string) (*Server, *diagnoseFixture, adminapi.RouteCorrectionProposalRequest) {
	t.Helper()
	f := newDiagnoseFixture()
	f.cfg.Servers[0].Locations[2].RouteID = new("wrong-route")
	f.cfg.Upstreams = []config.UpstreamConfig{{Name: "pool", Servers: []config.UpstreamServer{{Address: diagAPIAddr}}}}
	raw, err := config.Marshal(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg, err = config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f.record("review-route", 200, "")
	f.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", 200))
	f.logs[0].RouteID = "wrong-route"
	deps := f.deps()
	deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(raw), nil }
	deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode, Source: "explicit"} }
	deps.WriteConfigRaw = func([]byte) error { t.Error("proposal wrote configuration"); return nil }
	deps.Reload = func() error { t.Error("proposal reloaded configuration"); return nil }
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, _ int) (upstream.PoolHealth, bool, func() bool) {
		return upstream.PoolHealth{Total: 1, Interval: time.Second, Members: []upstream.MemberHealth{{
			Identity: upstream.BackendIdentity{Address: diagAPIAddr}, Active: "healthy",
			Circuit: upstream.StateAvailable, ProbeAt: time.Now(), ProbePassed: true, Eligible: true,
		}}}, true, func() bool { return true }
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	status, finding, reply := diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api/","request_id":"review-route","intended_target":"http://pool"}`, t.Context())
	if status != 200 || finding.Code != adminapi.DiagnosisRouteUnexpectedSelection {
		t.Fatalf("route fixture: %d %s", status, reply)
	}
	return s, f, adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		Selective: &adminapi.SelectiveProposal{Recipe: adminapi.ProposalRouteTarget,
			Intent: adminapi.ProposalIntent{OwnerReference: "fixture-owner", Pool: "pool"}},
	}
}

func bindSelectiveReview(req adminapi.RouteCorrectionProposalRequest, review routeCorrectionProposalResponse) adminapi.RouteCorrectionProposalRequest {
	selected := *req.Selective
	selected.ReviewID = review.Selective.ReviewID
	req.Selective, req.Action = &selected, adminapi.RouteCorrectionProposalExport
	req.BaseVersion, req.Authority = review.BaseVersion, &review.Authority
	return req
}

func TestSelectiveProposalBindsStaleAndConflictingInputs(t *testing.T) {
	for _, mode := range []string{"managed", "file_owned"} {
		for _, tc := range []struct {
			name   string
			change func(*Server, *diagnoseFixture, *adminapi.RouteCorrectionProposalRequest)
			code   adminapi.Code
		}{
			{"changed boot", func(_ *Server, f *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) { f.gen.Add(1) }, adminapi.CodeStaleEvidence},
			{"raw edit not reflected in serving", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				read := s.deps.ReadConfigRaw
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					raw, err := read()
					return append(raw, []byte("\n# updated source comment\n")...), err
				}
			}, adminapi.CodeStaleBaseVersion},
			{"source and drift changed", func(s *Server, _ *diagnoseFixture, req *adminapi.RouteCorrectionProposalRequest) {
				s.deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode, Drift: true} }
				req.BaseVersion = "other"
			}, adminapi.CodeDriftDetected},
			{"authority changed", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				s.deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode, Source: "changed"} }
			}, adminapi.CodeStaleEvidence},
			{"owner confirmation changed", func(_ *Server, _ *diagnoseFixture, req *adminapi.RouteCorrectionProposalRequest) {
				req.Selective.Intent.OwnerReference = "another-owner"
			}, adminapi.CodeStaleEvidence},
			{"review expired", func(s *Server, _ *diagnoseFixture, req *adminapi.RouteCorrectionProposalRequest) {
				id := req.Selective.ReviewID
				expired := s.proposalReviews.reviews[id]
				expired.expires = time.Now().Add(-time.Second)
				s.proposalReviews.reviews[id] = expired
			}, adminapi.CodeStaleEvidence},
			{"interleaved source edit", func(s *Server, f *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				sourceRead := s.deps.ReadConfigRaw
				calls := 0
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					calls++
					if calls == 2 {
						cfg := cloneProposalScope(t, f.cfg)
						cfg.Global.LogLevel = "debug"
						return config.Marshal(cfg)
					}
					return sourceRead()
				}
			}, adminapi.CodeStaleBaseVersion},
			{"log evidence lost at final source read", func(s *Server, f *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				sourceRead := s.deps.ReadConfigRaw
				calls := 0
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					calls++
					if calls == 2 {
						f.logs = nil
					}
					return sourceRead()
				}
			}, adminapi.CodeStaleEvidence},
			{"final authorization revoked", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				s.deps.AuthorityForConfig = func(*config.Config) ConfigAuthorityStatus {
					s.CommitPreparedAuth(PrepareAuth(config.AdminConfig{Token: "new-auth-generation"}, nil))
					return s.deps.Authority()
				}
			}, adminapi.CodeStaleEvidence},
			{"authority changes at source recheck", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				s.deps.AuthorityForConfig = func(*config.Config) ConfigAuthorityStatus {
					return ConfigAuthorityStatus{Mode: mode, Source: "changed"}
				}
			}, adminapi.CodeStaleEvidence},
			{"drift discovered at source recheck", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				s.deps.AuthorityForConfig = func(*config.Config) ConfigAuthorityStatus {
					return ConfigAuthorityStatus{Mode: mode, Source: "explicit", Drift: true}
				}
			}, adminapi.CodeDriftDetected},
			{"source unreadable", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				s.deps.ReadConfigRaw = func() ([]byte, error) { return nil, errors.New("private path") }
			}, adminapi.CodeOperationFailed},
			{"native preview completes but source recheck fails", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				rawReader := s.deps.ReadConfigRaw
				calls := 0
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					calls++
					if calls == 2 {
						return nil, errors.New("private path")
					}
					return rawReader()
				}
			}, adminapi.CodeOperationFailed},
			{"last source read unavailable", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				rawReader := s.deps.ReadConfigRaw
				calls := 0
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					calls++
					if calls == 3 {
						return nil, errors.New("private path")
					}
					return rawReader()
				}
			}, adminapi.CodeOperationFailed},
			{"source changed during final evidence read", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				rawReader, readLogs := s.deps.ReadConfigRaw, s.deps.RecentLogs
				calls := 0
				s.deps.RecentLogs = func(limit int) []observability.LogEntry {
					calls++
					if calls == 2 {
						s.deps.ReadConfigRaw = func() ([]byte, error) {
							data, err := rawReader()
							return append(data, []byte("\n# edit during final diagnostic read\n")...), err
						}
					}
					return readLogs(limit)
				}
			}, adminapi.CodeStaleBaseVersion},
			{"authority changed during final evidence read", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				readLogs := s.deps.RecentLogs
				calls := 0
				s.deps.RecentLogs = func(limit int) []observability.LogEntry {
					calls++
					if calls == 2 {
						s.deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode, Source: "changed"} }
					}
					return readLogs(limit)
				}
			}, adminapi.CodeStaleEvidence},
			{"drift discovered during final evidence read", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				readLogs := s.deps.RecentLogs
				calls := 0
				s.deps.RecentLogs = func(limit int) []observability.LogEntry {
					calls++
					if calls == 2 {
						s.deps.Authority = func() ConfigAuthorityStatus {
							return ConfigAuthorityStatus{Mode: mode, Source: "explicit", Drift: true}
						}
					}
					return readLogs(limit)
				}
			}, adminapi.CodeDriftDetected},
			{"authorization revoked during final source read", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
				read := s.deps.ReadConfigRaw
				calls := 0
				s.deps.ReadConfigRaw = func() ([]byte, error) {
					calls++
					if calls == 3 {
						s.CommitPreparedAuth(PrepareAuth(config.AdminConfig{Token: "new-during-final-source-read"}, nil))
					}
					return read()
				}
			}, adminapi.CodeStaleEvidence},
			{"unreviewed base", func(_ *Server, _ *diagnoseFixture, req *adminapi.RouteCorrectionProposalRequest) {
				req.BaseVersion = ""
			}, adminapi.CodeInvalidRequest},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				s, f, req := selectiveRouteFixture(t, mode)
				review := callRouteProposal(t, s, req)
				req = bindSelectiveReview(req, review)
				tc.change(s, f, &req)
				rejected := callRouteProposalError(t, s, req)
				if rejected.Error.Code != tc.code || strings.Contains(rejected.Error.Message, "private path") {
					t.Fatalf("error = %+v, want %s", rejected.Error, tc.code)
				}
				if tc.name == "source changed during final evidence read" &&
					rejected.Error.Details.CurrentVersion != review.BaseVersion {
					t.Fatalf("comment-only edit returned the wrong canonical identity: %+v", rejected.Error.Details)
				}
			})
		}
	}
}

func TestSelectiveProposalReviewOnlyAndCrossPrincipal(t *testing.T) {
	adminToken := "selective-admin-fixture-token"
	reviewToken := "selective-review-fixture-token"
	for _, mode := range []string{"managed", "file_owned"} {
		t.Run(mode, func(t *testing.T) {
			s, fixture, req := selectiveRouteFixture(t, mode)
			grants := []string{"status:read", "observability:read", "config:write", "config:raw"}
			roles := map[string][]string{"review": grants}
			principals := []rbac.PrincipalDef{{Name: "admin", Role: rbac.RoleAdmin, Token: adminToken},
				{Name: "reviewer", Role: "review", Token: reviewToken}}
			for i := range grants {
				role := "no-" + strings.ReplaceAll(grants[i], ":", "-")
				roles[role] = slices.Delete(slices.Clone(grants), i, i+1)
				principals = append(principals, rbac.PrincipalDef{Name: role, Role: role, Token: role + "-fixture-token"})
			}
			policy, err := rbac.Build(true, rbac.RoleViewer, roles, principals, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			s.UpdatePolicy(policy)
			call := func(token string, proposal adminapi.RouteCorrectionProposalRequest, code int) []byte {
				t.Helper()
				body, err := json.Marshal(proposal)
				if err != nil {
					t.Fatal(err)
				}
				r := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", bytes.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				s.routes().ServeHTTP(w, r)
				if w.Code != code {
					t.Fatalf("HTTP %d, want %d: %s", w.Code, code, w.Body)
				}
				return w.Body.Bytes()
			}
			for _, p := range principals[2:] {
				reads := fixture.logReads.Load()
				call(p.Token, req, http.StatusForbidden)
				if fixture.logReads.Load() != reads {
					t.Fatal("entry denial read restricted request evidence")
				}
			}
			var review routeCorrectionProposalResponse
			if err := json.Unmarshal(call(reviewToken, req, http.StatusOK), &review); err != nil {
				t.Fatal(err)
			}
			req = bindSelectiveReview(req, review)
			native := call(reviewToken, req, http.StatusOK)
			if !bytes.Contains(native, []byte(adminapi.NativeSharingIntentSchema)) || bytes.Contains(native, []byte(`"ops"`)) {
				t.Fatalf("invalid review-only intent: %s", native)
			}
			reads := fixture.logReads.Load()
			if raw := call(adminToken, req, http.StatusConflict); !bytes.Contains(raw, []byte(`"stale_evidence"`)) ||
				bytes.Contains(raw, []byte(`"assessment"`)) || fixture.logReads.Load() != reads {
				t.Fatalf("cross-principal reuse: %s", raw)
			}
		})
	}
}

func TestSelectiveProposalRejectsAdditionalNativeAssessment(t *testing.T) {
	s, _, req := selectiveRouteFixture(t, "managed")
	review := callRouteProposal(t, s, req)
	edit := review.Selective.Edit
	makeRecipe := proposalRecipe{edit: edit, warning: review.Assessment.Diff.Warnings[0]}
	for _, change := range []func(*patchPreviewResponse){
		func(a *patchPreviewResponse) { a.Diff.Warnings = append(a.Diff.Warnings, "unrelated warning") },
		func(a *patchPreviewResponse) {
			a.Diff.Explanations = append(a.Diff.Explanations, ConfigExplanation{Code: "trust.changed", Kind: "warning"})
		},
		func(a *patchPreviewResponse) { a.Sharing.Entries[0].AudienceReasonCode = "" },
		func(a *patchPreviewResponse) {
			a.Sharing.Entries[0].Reasons = append(a.Sharing.Entries[0].Reasons, "another reason")
		},
		func(a *patchPreviewResponse) { a.Lifecycle.Changes[0].Reserved = true },
		func(a *patchPreviewResponse) { a.Diff.Modifications[0].After = "***" },
		func(a *patchPreviewResponse) { a.Diff.Modifications[0].Before, a.Diff.Modifications[0].After = "", "" },
		func(a *patchPreviewResponse) { a.Sharing.AcknowledgementEntries = nil },
	} {
		raw, err := json.Marshal(review.Assessment)
		if err != nil {
			t.Fatal(err)
		}
		var assessment patchPreviewResponse
		if err := json.Unmarshal(raw, &assessment); err != nil {
			t.Fatal(err)
		}
		change(&assessment)
		if proposalAssessmentAllowed(assessment, makeRecipe, adminapi.ProposalRouteTarget) {
			t.Fatalf("broader or undisclosable native assessment accepted: %+v", assessment)
		}
	}
}

func TestSelectiveProposalRefusesAmbiguousSelectorAtReview(t *testing.T) {
	s, fixture, req := selectiveRouteFixture(t, "managed")
	configured := cloneProposalScope(t, fixture.cfg)
	routes := &configured.Servers[0].Locations
	sibling := (*routes)[2]
	sibling.RouteID = new("post-sibling")
	sibling.Match.Methods = []string{"POST"}
	*routes = append(*routes, sibling)
	raw, err := config.Marshal(configured)
	if err != nil {
		t.Fatal(err)
	}
	fixture.cfg, err = config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(raw), nil }
	status, finding, reply := diagnoseRequest(t, s, `{"host":"127.0.0.1:18081","path":"/api/","request_id":"review-route","intended_target":"http://pool"}`, t.Context())
	if status != 200 || finding.Code != adminapi.DiagnosisRouteUnexpectedSelection {
		t.Fatalf("route fixture: %d %s", status, reply)
	}
	req.Finding = finding
	got := callRouteProposalError(t, s, req)
	if got.Error.Code != adminapi.CodeInvalidRequest || !strings.Contains(got.Error.Message, "unique native selector") {
		t.Fatalf("ambiguous source selector advanced to export: %+v", got.Error)
	}
}

func TestSelectiveProposalWithholdsUnsafeNativePlan(t *testing.T) {
	for _, tc := range []struct {
		name, reviewHint, exportHint string
		change                       func(*config.Config)
		code                         adminapi.Code
	}{
		{"different destination trust", "TLS trust", "TLS trust", func(c *config.Config) {
			c.Upstreams[0].BackendTLS = &config.BackendTLSConfig{ServerName: "another-service.test"}
		}, adminapi.CodeInvalidRequest},
		{"candidate resets an unrelated effective field", "does not change exactly", "no longer matches the reviewed edit", func(c *config.Config) {
			c.Global.LogLevel = "debug"
		}, adminapi.CodeValidationFailed},
	} {
		for _, phase := range []string{"review", "export"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				s, fixture, req := selectiveRouteFixture(t, "managed")
				want, hint := tc.code, tc.reviewHint
				if phase == "export" {
					req = bindSelectiveReview(req, callRouteProposal(t, s, req))
					want, hint = adminapi.CodeStaleEvidence, tc.exportHint
				}
				live := s.deps.LiveSnapshot
				s.deps.LiveSnapshot = func() server.LiveSnapshot {
					snapshot := live()
					resolved := cloneProposalScope(t, fixture.cfg)
					tc.change(resolved)
					snapshot.EffectiveConfig = resolved
					return snapshot
				}
				got := callRouteProposalError(t, s, req)
				if got.Error.Code != want || !strings.Contains(got.Error.Message, hint) {
					t.Fatalf("unsafe plan did not withhold the handoff: %+v", got.Error)
				}
			})
		}
	}
}

func TestSelectiveProposalReviewCapacityReturnsTypedRefusal(t *testing.T) {
	s, _, req := selectiveRouteFixture(t, "managed")
	review := callRouteProposal(t, s, req)
	entry := s.proposalReviews.reviews[review.Selective.ReviewID]
	for i := 1; i < proposalReviewCapacity; i++ {
		s.proposalReviews.reviews[fmt.Sprintf("prv2_%064x", i)] = entry
	}
	got := callRouteProposalError(t, s, req)
	if got.Error.Code != adminapi.CodeRateLimited || !strings.Contains(got.Error.Message, "active proposal review limit") {
		t.Fatalf("unexpected exhausted review response: %+v", got.Error)
	}
}

func TestSelectiveProposalRefusesLostDestination(t *testing.T) {
	for _, phase := range []string{"before preview", "during preview", "native review", "membership changes during preview", "membership changes after review"} {
		t.Run(phase, func(t *testing.T) {
			s, _, req := selectiveRouteFixture(t, "managed")
			if phase == "native review" || phase == "membership changes after review" {
				req = bindSelectiveReview(req, callRouteProposal(t, s, req))
				req.Action = adminapi.ProposalNativeReview
			}
			snapshot := s.deps.PoolHealth
			reads := 0
			s.deps.PoolHealth = func(gen uint64, key upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
				reads++
				pool, found, current := snapshot(gen, key, limit)
				switch phase {
				case "membership changes during preview":
					if reads > 1 {
						pool.Members[0].Identity.Address = diagPortalAddr
					}
				case "membership changes after review":
					pool.Members[0].Identity.Address = diagPortalAddr
				default:
					if phase != "during preview" || reads > 1 {
						pool.Members[0].Eligible = false
					}
				}
				return pool, found, current
			}
			hint := "eligible, identifiable membership"
			switch phase {
			case "membership changes during preview":
				hint = "eligible membership changed during review"
			case "membership changes after review":
				hint = "reviewed evidence or native assessment changed"
			}
			got := callRouteProposalError(t, s, req)
			if got.Error.Code != adminapi.CodeStaleEvidence || !strings.Contains(got.Error.Message, hint) {
				t.Fatalf("lost destination eligibility did not withhold the handoff: %+v", got.Error)
			}
		})
	}
}

func TestSelectiveProposalHealthEvidenceProbePrecision(t *testing.T) {
	second := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	now := second.Add(2 * time.Second)
	args := adminapi.SelectiveProposal{Recipe: adminapi.ProposalHealthPath, Intent: adminapi.ProposalIntent{Member: diagPortalAddr}}
	generation := uint64(1)
	finding := func(start, probe time.Time, failures uint64) adminapi.Diagnosis {
		passed := false
		return adminapi.Diagnosis{
			Code:       adminapi.DiagnosisUpstreamNoEligible,
			Conclusion: adminapi.ConclusionObserved,
			Target:     adminapi.DiagnosisTarget{Generation: generation},
			Freshness:  adminapi.DiagnosisFreshness{State: "current", GenerationActivatedAt: adminapi.Timestamp(second.Add(-time.Minute))},
			Provenance: adminapi.DiagnosisProvenance{Producer: "jul", Provider: "not_used"},
			Evidence: []adminapi.DiagnosisEvidence{
				{Type: "observed", Source: "upstream.pool", Generation: generation, PoolHealth: &adminapi.DiagnosisPoolHealth{Members: 1}},
				{Type: "observed", Source: "upstream.pool", Generation: generation, Time: adminapi.Timestamp(probe),
					MemberHealth: &adminapi.DiagnosisMemberHealth{
						Backend: diagPortalAddr, Active: "unhealthy", ProbePolicyBound: true,
						ProbePassed: &passed, ProbeHTTPStatus: http.StatusNotFound, ProbeDirectFailures: failures,
						ProbeDirectFailSince: start.Format(time.RFC3339Nano),
					}},
			},
		}
	}
	start := second.Add(100 * time.Millisecond)
	probe := second.Add(850 * time.Millisecond)
	reviewed, _, ok := proposalEvidence(finding(start, probe, 2), args, now)
	if !ok {
		t.Fatal("a producer-rounded probe in the failure streak's first second must support review")
	}
	for _, tc := range []struct {
		name      string
		start     time.Time
		probe     time.Time
		wantValid bool
		wantSame  bool
	}{
		{"probe advances during same streak", start, probe.Add(time.Second), true, true},
		{"recovery followed by a new streak in the same second", second.Add(600 * time.Millisecond), probe, true, false},
		{"probe before the failure streak's second", start, second.Add(-time.Millisecond), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed, _, valid := proposalEvidence(finding(tc.start, tc.probe, 3), args, now)
			if valid != tc.wantValid {
				t.Fatalf("evidence valid = %t, want %t", valid, tc.wantValid)
			}
			if valid {
				if got := proposalDigest(reviewed) == proposalDigest(observed); got != tc.wantSame {
					t.Fatalf("review digest match = %t, want %t", got, tc.wantSame)
				}
			}
		})
	}
}

func TestSelectiveProposalHealthBindsNativePreviewAndCandidate(t *testing.T) {
	var probeStatus atomic.Int32
	probeStatus.Store(http.StatusNotFound)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/old" || r.Host != "probe.example.test" || r.Header.Get("X-Probe-Policy") != "fixture" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(int(probeStatus.Load()))
	}))
	t.Cleanup(origin.Close)
	f := newDiagnoseFixture()
	cfg := proposalScopeFixture(t)
	cfg.Servers[0].Locations[0].ProxyPass = "http://pool"
	member := strings.TrimPrefix(origin.URL, "http://")
	cfg.Upstreams[0].Servers[0].Address = member
	hc := cfg.Upstreams[0].HealthCheck
	hc.Host = "probe.example.test"
	hc.Headers = map[string]string{"X-Probe-Policy": "fixture"}
	hc.Interval = config.Duration(1 * time.Second)
	hc.Timeout = config.Duration(100 * time.Millisecond)
	hc.ExpectStatus = []int{http.StatusAccepted}
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg, err = config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := upstream.NewPool(f.cfg.Upstreams[0], "http")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	pool.StartHealthChecks(*f.cfg.Upstreams[0].HealthCheck, nil, nil)
	deps := f.deps()
	deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(raw), nil }
	deps.WriteConfigRaw = func([]byte) error { t.Error("health review wrote source"); return nil }
	deps.Reload = func() error { t.Error("health review reloaded configuration"); return nil }
	deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit"} }
	deps.PoolHealth = func(_ uint64, _ upstream.PoolSnapshotKey, limit int) (upstream.PoolHealth, bool, func() bool) {
		view, current := pool.Snapshot().ReadHealth(limit)
		return view, true, current
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	diagnoseProbe := func(wantStatus int) adminapi.Diagnosis {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			status, finding, reply := diagnoseRequest(t, s, `{"question":"upstream","pool":"pool","pool_scheme":"http"}`, t.Context())
			if status != http.StatusOK {
				t.Fatalf("Diagnose status %d: %s", status, reply)
			}
			if finding.Code == adminapi.DiagnosisUpstreamNoEligible && len(finding.Evidence) == 2 {
				m := finding.Evidence[1].MemberHealth
				if m != nil && m.ProbePolicyBound && m.ProbeHTTPStatus == wantStatus {
					return finding
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("scheduled probe did not reach status %d: %s", wantStatus, reply)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	req := adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: diagnoseProbe(http.StatusNotFound),
		Selective: &adminapi.SelectiveProposal{Recipe: adminapi.ProposalHealthPath,
			Intent: adminapi.ProposalIntent{OwnerReference: "service-owner", Member: member, ReadinessPath: "/new"}},
	}
	for _, tc := range []struct {
		name string
		edit func(*adminapi.RouteCorrectionProposalRequest)
		code adminapi.Code
	}{
		{"URL instead of literal path", func(p *adminapi.RouteCorrectionProposalRequest) {
			p.Selective.Intent.ReadinessPath = "http://probe.example.test/new"
		}, adminapi.CodeInvalidRequest},
		{"wrong member", func(p *adminapi.RouteCorrectionProposalRequest) {
			p.Selective.Intent.Member = "127.0.0.1:9999"
		}, adminapi.CodeStaleEvidence},
		{"historical evidence", func(p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Evidence[1].Generation--
		}, adminapi.CodeStaleEvidence},
		{"probe time before failure streak", func(p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Evidence[1].Time = adminapi.Timestamp(f.activated)
		}, adminapi.CodeStaleEvidence},
		{"new failure streak", func(p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Evidence[1].MemberHealth.ProbeDirectFailSince =
				f.activated.Add(250 * time.Millisecond).Format(time.RFC3339Nano)
		}, adminapi.CodeStaleEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := req
			args := *req.Selective
			candidate.Selective = &args
			candidate.Finding.Evidence = slices.Clone(req.Finding.Evidence)
			if len(candidate.Finding.Evidence) > 1 && candidate.Finding.Evidence[1].MemberHealth != nil {
				memberHealth := *candidate.Finding.Evidence[1].MemberHealth
				candidate.Finding.Evidence[1].MemberHealth = &memberHealth
			}
			tc.edit(&candidate)
			if got := callRouteProposalError(t, s, candidate); got.Error.Code != tc.code {
				t.Fatalf("want %s, got %+v", tc.code, got.Error)
			}
		})
	}
	review := callRouteProposal(t, s, req)
	wantEdit := adminapi.ProposalEdit{Resource: "pool", Field: "health_check.path", Before: "/old", After: "/new"}
	if review.State != "reviewed" || review.Patch != nil || review.Selective.Edit != wantEdit ||
		len(review.Selective.RouteConsumers) != 1 || review.Selective.RouteConsumers[0].RouteID != "route-a" {
		t.Fatalf("health review did not disclose exactly the intended edit and consumer: %+v", review)
	}
	req = bindSelectiveReview(req, review)
	exported := callRouteProposal(t, s, req)
	if exported.State != "exported" || exported.Patch == nil || exported.Patch.HealthCheck == nil ||
		exported.Patch.HealthCheck.Path != "/new" {
		t.Fatalf("health export lost the reviewed operation: %+v", exported)
	}
	data, err := json.Marshal(exported.Patch)
	if err != nil {
		t.Fatal(err)
	}
	var op patchRequest
	if err := json.Unmarshal(data, &op); err != nil {
		t.Fatal(err)
	}
	patch := patchApplyRequest{BaseVersion: review.BaseVersion, Ops: []patchRequest{op}, ProposalReview: &req}
	preview := submitSelectivePatch(t, s, "/api/config/patch/preview", patch)
	var assessment patchPreviewResponse
	if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &assessment) != nil ||
		!assessment.Valid || len(assessment.Diff.Modifications) != 1 ||
		assessment.Diff.Modifications[0].After != "/new" {
		t.Fatalf("invalid bound preview: %d %s", preview.Code, preview.Body)
	}
	candidate := submitSelectivePatch(t, s, "/api/config/patch/candidate", patch)
	var wire patchCandidateResponse
	if candidate.Code != http.StatusOK || json.Unmarshal(candidate.Body.Bytes(), &wire) != nil {
		t.Fatalf("invalid bound candidate: %d %s", candidate.Code, candidate.Body)
	}
	parsed, err := config.Parse([]byte(wire.Candidate))
	if err != nil {
		t.Fatal(err)
	}
	want := *f.cfg.Upstreams[0].HealthCheck
	want.Path = "/new"
	if !reflect.DeepEqual(parsed.Upstreams[0].HealthCheck, &want) || !reflect.DeepEqual(wire.Diff, assessment.Diff) {
		t.Fatal("native candidate changed another probe field or differed from native preview")
	}
	reject := func(path string, patch patchApplyRequest) {
		t.Helper()
		rec := submitSelectivePatch(t, s, path, patch)
		var envelope adminapi.Envelope
		if rec.Code != http.StatusConflict || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil ||
			envelope.Error.Code != adminapi.CodeStaleEvidence || bytes.Contains(rec.Body.Bytes(), []byte(`"candidate"`)) {
			t.Fatalf("unreviewed operation or stale probe returned native output: %d %s", rec.Code, rec.Body)
		}
	}
	changed := *op.HealthCheck
	changed.Timeout = "80ms"
	tampered := patch
	tampered.Ops = slices.Clone(patch.Ops)
	tampered.Ops[0].HealthCheck = &changed
	reject("/api/config/patch/candidate", tampered)

	probeStatus.Store(http.StatusServiceUnavailable)
	diagnoseProbe(http.StatusServiceUnavailable)
	if got := callRouteProposalError(t, s, req); got.Error.Code != adminapi.CodeStaleEvidence {
		t.Fatalf("changed probe at the same base did not invalidate export: %+v", got.Error)
	}
	reject("/api/config/patch/preview", patch)
	reject("/api/config/patch/candidate", patch)
}

func TestSelectiveProposalRateRejectsCloseMatchesAndLostEvidence(t *testing.T) {
	for _, name := range []string{"upstream 429", "other control", "ambiguous request", "no rate decrease", "preserve burst", "lost evidence"} {
		t.Run(name, func(t *testing.T) {
			s, fixture, _ := selectiveRouteFixture(t, "file_owned")
			cfg := cloneProposalScope(t, fixture.cfg)
			cfg.Servers[0].Locations[2].RateLimit = &config.RateLimitConfig{Enabled: true, Rate: 2, Burst: 3, Key: "ip"}
			raw, err := config.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			fixture.cfg, err = config.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			s.deps.ReadConfigRaw = func() ([]byte, error) { return slices.Clone(raw), nil }
			store := middleware.NewRateLimiterStore(t.Context(), time.Minute, time.Minute)
			tail := observability.NewLogTail(1)
			limiter := store.ObservedRateLimit("route", 2, 3, middleware.RateOwnerRoute, "wrong-route", "ip", nil)
			handler := middleware.RequestID()(middleware.AccessLog(tail)(limiter(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
			log := &fixture.logs[0]
			log.RateDecision = tail.Snapshot(1)[0].RateDecision
			log.ServingListener = cfg.Servers[0].Listen
			switch name {
			case "upstream 429":
				log.Status = 429
			case "other control":
				log.Status = 429
				log.Traffic = middleware.TrafficQuotaRejected
			case "ambiguous request":
				fixture.logs = append(fixture.logs, *log)
			}
			status, finding, reply := diagnoseRequest(t, s, `{"question":"traffic","host":"127.0.0.1:18081","path":"/api/","request_id":"review-route"}`, t.Context())
			if status != 200 {
				t.Fatalf("rate finding: %d %s", status, reply)
			}
			req := adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
				Selective: &adminapi.SelectiveProposal{Recipe: adminapi.ProposalRouteRate,
					Intent: adminapi.ProposalIntent{OwnerReference: "fixture-owner", Rate: 1}},
			}
			switch name {
			case "no rate decrease":
				req.Selective.Intent.Rate = 2
				if e := callRouteProposalError(t, s, req); e.Error.Code != adminapi.CodeInvalidRequest ||
					!strings.Contains(e.Error.Message, "positive decrease") {
					t.Fatalf("non-tightening rate was not refused: %+v", e.Error)
				}
			case "preserve burst", "lost evidence":
				review := callRouteProposal(t, s, req)
				req = bindSelectiveReview(req, review)
				exported := callRouteProposal(t, s, req)
				if p := exported.Patch; p == nil || p.RateLimit == nil || p.RateLimit.Burst != 3 || p.RateLimit.Key != "ip" {
					t.Fatalf("did not preserve exact limiter intent: %+v", p)
				}
				if name == "lost evidence" {
					fixture.logs = nil
					if e := callRouteProposalError(t, s, req); e.Error.Code != adminapi.CodeStaleEvidence {
						t.Fatal(e.Error)
					}
					break
				}
				data, err := json.Marshal(exported.Patch)
				if err != nil {
					t.Fatal(err)
				}
				var op patchRequest
				if err := json.Unmarshal(data, &op); err != nil {
					t.Fatal(err)
				}
				op.RateLimit.Burst = new(1)
				var response adminapi.Envelope
				rec := submitSelectivePatch(t, s, "/api/v1/config/patch", patchApplyRequest{
					BaseVersion: review.BaseVersion, Ops: []patchRequest{op}, ProposalReview: &req,
				})
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if rec.Code != http.StatusConflict || response.Error.Code != adminapi.CodeStaleEvidence {
					t.Fatalf("unsafe handoff: %d %s", rec.Code, rec.Body)
				}
			default:
				if e := callRouteProposalError(t, s, req); e.Error.Code != adminapi.CodeStaleEvidence {
					t.Fatal(e.Error)
				}
			}
		})
	}
}

func submitSelectivePatch(t *testing.T, s *Server, path string, patch patchApplyRequest) *httptest.ResponseRecorder {
	t.Helper()
	type operation struct {
		patchRequest
		ServerNames *[]string `json:"server_names,omitempty"`
	}
	wire := struct {
		patchApplyRequest
		Ops []operation `json:"ops"`
	}{patchApplyRequest: patch}
	for _, op := range patch.Ops {
		selected := operation{patchRequest: op}
		if op.ServerNames != nil {
			selected.ServerNames = &op.ServerNames
		}
		wire.Ops = append(wire.Ops, selected)
	}
	body, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	return w
}

func TestSelectiveProposalRejectsInvalidRequestsAndUncertainSources(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Server, *diagnoseFixture, *adminapi.RouteCorrectionProposalRequest)
		code adminapi.Code
	}{
		{"review with foreign base", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.BaseVersion = "other"
		}, adminapi.CodeInvalidRequest},
		{"unrecognized action", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Action = "apply"
		}, adminapi.CodeInvalidRequest},
		{"unrecognized recipe", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Selective.Recipe = "cache"
		}, adminapi.CodeInvalidRequest},
		{"unbound exposed owner data", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Selective.Intent.OwnerReference = "https://auth.example/?token=unreviewed"
		}, adminapi.CodeInvalidRequest},
		{"unnormalized finding", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Scope.Host = " " + p.Finding.Scope.Host
		}, adminapi.CodeInvalidRequest},
		{"intent differs from diagnosed pool", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Selective.Intent.Pool = "another-pool"
		}, adminapi.CodeInvalidRequest},
		{"too many evidence records", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Evidence = make([]adminapi.DiagnosisEvidence, maxDiagnosisPoolMembers+2)
		}, adminapi.CodeInvalidRequest},
		{"cache finding presented as health", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Scope.Question = adminapi.DiagnosisQuestionCache
			p.Finding.Scope.IntendedTarget = ""
			p.Selective.Recipe = adminapi.ProposalHealthPath
			p.Selective.Intent = adminapi.ProposalIntent{OwnerReference: "service-owner", Member: diagAPIAddr, ReadinessPath: "/ready"}
		}, adminapi.CodeInvalidRequest},
		{"borrowed evidence", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Provenance.Provider = "different"
		}, adminapi.CodeStaleEvidence},
		{"historical request", func(_ *Server, _ *diagnoseFixture, p *adminapi.RouteCorrectionProposalRequest) {
			p.Finding.Freshness.State = "stale"
		}, adminapi.CodeStaleEvidence},
		{"unmatched route", func(_ *Server, f *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
			f.logs[0].RequestID = "another-id"
		}, adminapi.CodeStaleEvidence},
		{"authority unavailable", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
			s.deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "unknown"} }
		}, adminapi.CodeOperationFailed},
		{"serving differs from authoritative source", func(s *Server, f *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
			source := cloneProposalScope(t, f.cfg)
			source.Global.LogLevel = "debug"
			s.deps.ReadConfigRaw = func() ([]byte, error) { return config.Marshal(source) }
		}, adminapi.CodeDriftDetected},
		{"log read revoked", func(s *Server, _ *diagnoseFixture, _ *adminapi.RouteCorrectionProposalRequest) {
			read := s.deps.RecentLogs
			s.deps.RecentLogs = func(limit int) []observability.LogEntry {
				s.CommitPreparedAuth(PrepareAuth(config.AdminConfig{Token: "new-during-evidence-read"}, nil))
				return read(limit)
			}
		}, adminapi.CodeStaleEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fixture, request := selectiveRouteFixture(t, "managed")
			tc.edit(s, fixture, &request)
			if got := callRouteProposalError(t, s, request); got.Error.Code != tc.code {
				t.Fatalf("want %s, got %+v", tc.code, got.Error)
			}
		})
	}
}

func TestSelectiveProposalManagedNativeFenceSerializesCompetingApply(t *testing.T) {
	s, _, req := selectiveRouteFixture(t, "managed")
	review := callRouteProposal(t, s, req)
	req = bindSelectiveReview(req, review)
	req.Action = adminapi.ProposalNativeReview
	op := patchRequest{
		Op: "route_set_target", Listen: "127.0.0.1:18081", ServerNames: []string{},
		MatchType: "exact", Path: "/api/", Target: "http://pool",
	}
	path := "/api/v1/config/patch/apply"
	patch := patchApplyRequest{BaseVersion: review.BaseVersion, Ops: []patchRequest{op}, ProposalReview: &req}
	got := submitSelectivePatch(t, s, "/api/v1/config/patch", patch)
	var nativePreview patchPreviewResponse
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &nativePreview) != nil ||
		!strings.HasPrefix(nativePreview.ProposalSharingAcknowledgement, "psa1_") {
		t.Fatalf("bound preview: %d %s", got.Code, got.Body)
	}
	otherRequest := req
	otherRequest.Selective = new(*req.Selective)
	otherRequest.Selective.ReviewID = ""
	otherRequest.Action = adminapi.RouteCorrectionProposalReview
	otherRequest.BaseVersion, otherRequest.Authority = "", nil
	otherRequest = bindSelectiveReview(otherRequest, callRouteProposal(t, s, otherRequest))
	otherRequest.Action = adminapi.ProposalNativeReview
	for _, applyPath := range []string{"/api/config/patch/apply", path} {
		for _, rejected := range []patchApplyRequest{
			patch,
			{BaseVersion: patch.BaseVersion, Ops: patch.Ops, ProposalReview: &otherRequest,
				ProposalSharingAcknowledgement: nativePreview.ProposalSharingAcknowledgement},
		} {
			refused := submitSelectivePatch(t, s, applyPath, rejected)
			var envelope adminapi.Envelope
			if refused.Code != http.StatusBadRequest || json.Unmarshal(refused.Body.Bytes(), &envelope) != nil ||
				envelope.Error.Code != adminapi.CodeInvalidRequest || envelope.Error.Details.Field != "proposal_sharing_acknowledgement" {
				t.Fatalf("missing or wrong-review acknowledgement was accepted: %d %s", refused.Code, refused.Body)
			}
		}
	}
	patch.ProposalSharingAcknowledgement = nativePreview.ProposalSharingAcknowledgement
	for _, tc := range []struct {
		path  string
		patch patchApplyRequest
		code  string
	}{
		{"/api/v1/config/patch?mode=stage_restart", patch, "invalid_request"},
		{"/api/config/patch/preview?mode=stage_restart", patch, "hot apply"},
		{"/api/v1/config/patch", patchApplyRequest{BaseVersion: "other", Ops: patch.Ops, ProposalReview: &req}, "invalid_request"},
	} {
		if got := submitSelectivePatch(t, s, tc.path, tc.patch); got.Code != 400 || !strings.Contains(got.Body.String(), tc.code) {
			t.Fatalf("invalid draft %s: %d %s", tc.path, got.Code, got.Body)
		}
	}
	badPatch := patch
	badPatch.Ops = slices.Clone(patch.Ops)
	badPatch.Ops[0].Target = "http://wrong"
	if got := submitSelectivePatch(t, s, path, badPatch); got.Code != http.StatusConflict ||
		!strings.Contains(got.Body.String(), `"stale_evidence"`) {
		t.Fatalf("v1 lost the selective error: %d %s", got.Code, got.Body)
	}

	var persisted atomic.Pointer[[]byte]
	source := s.deps.ReadConfigRaw
	s.deps.ReadConfigRaw = func() ([]byte, error) {
		if raw := persisted.Load(); raw != nil {
			return slices.Clone(*raw), nil
		}
		return source()
	}
	entered, commit := make(chan struct{}), make(chan struct{})
	var applied atomic.Int32
	s.deps.ApplyConfig = func(_ ApplyRequestContext, cfg *config.Config, mode string) (ConfigApplyResult, error) {
		if applied.Add(1) != 1 {
			return ConfigApplyResult{}, errors.New("stale native apply reached publication")
		}
		raw, err := config.Marshal(cfg)
		if err != nil {
			return ConfigApplyResult{}, err
		}
		close(entered)
		select {
		case <-commit:
		case <-t.Context().Done():
			return ConfigApplyResult{}, t.Context().Err()
		}
		persisted.Store(&raw)
		return ConfigApplyResult{OK: true, Mode: mode, Version: configVersion(raw)}, nil
	}
	winner, loser := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { winner <- submitSelectivePatch(t, s, path, patch) }()
	select {
	case <-entered:
	case got := <-winner:
		t.Fatalf("bound apply failed before publication: %d %s", got.Code, got.Body)
	case <-time.After(2 * time.Second):
		t.Fatal("bound apply did not reach publication")
	}
	unbound := patch
	unbound.ProposalReview = nil
	unbound.ProposalSharingAcknowledgement = ""
	go func() { loser <- submitSelectivePatch(t, s, path, unbound) }()
	close(commit)
	if got := <-winner; got.Code != http.StatusOK {
		t.Fatalf("bound publication failed: %d %s", got.Code, got.Body)
	}
	if got := <-loser; got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), `"stale_base_version"`) || applied.Load() != 1 {
		t.Fatalf("native base fence did not refuse competing apply: %d %s", got.Code, got.Body)
	}
}
