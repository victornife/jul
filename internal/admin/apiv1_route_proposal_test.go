// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestRouteCorrectionProposalReviewAndExportAreReadOnly(t *testing.T) {
	for _, mode := range []string{"managed", "file_owned"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newDiagnoseFixture()
			fixture.record("diag-s1", http.StatusOK, "")
			fixture.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", http.StatusOK))
			source := diagnoseFixtureConfig()
			authority := mode
			var writes, reloads int
			deps := fixture.deps()
			deps.LoadConfig = func() (*config.Config, error) { return source, nil }
			deps.Authority = func() ConfigAuthorityStatus {
				return ConfigAuthorityStatus{Mode: authority, Source: "explicit"}
			}
			deps.WriteConfigRaw = func([]byte) error { writes++; return nil }
			deps.Reload = func() error { reloads++; return nil }
			s := newTestServer(t, config.AdminConfig{}, deps)

			_, finding, _ := diagnoseRequest(t, s, s1Body, context.Background())
			before, err := config.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
			})
			if review.Schema != adminapi.RouteCorrectionProposalSchemaV1 ||
				review.State != "reviewed" || review.Authority.Mode != mode ||
				review.BaseVersion == "" || review.Operation != nil ||
				!review.Assessment.Valid ||
				len(review.Assessment.OperationSummaries) != 1 ||
				len(review.Assessment.Diff.Removals) != 1 ||
				len(review.Assessment.Diff.Additions) != 0 ||
				len(review.Assessment.Diff.Warnings) == 0 ||
				!review.Assessment.Lifecycle.CanApplyHot ||
				!review.Assessment.Lifecycle.CanStageRestart {
				t.Fatalf("review response: %+v", review)
			}
			for _, entry := range review.Assessment.Diff.Modifications {
				if entry.Before != "" || entry.After != "" ||
					!strings.HasPrefix(entry.Name, "servers.*.locations.*.") {
					t.Fatalf("route removal produced an unrelated diff entry: %+v", entry)
				}
			}

			exported := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
				BaseVersion: review.BaseVersion, Authority: &review.Authority,
			})
			want := &adminapi.RouteCorrectionOperation{
				Op: "location_remove", Listen: proposalListen,
				ServerNames: []string{}, MatchType: "exact", Path: proposalPath,
			}
			if exported.State != "exported" || exported.Operation == nil ||
				!reflectProposalOperationEqual(*exported.Operation, *want) {
				t.Fatalf("export response: %+v", exported)
			}
			after, err := config.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) || fixture.gen.Load() != 1 ||
				writes != 0 || reloads != 0 {
				t.Fatalf("proposal mutated state: bytes %t generation %d writes %d reloads %d",
					string(before) != string(after), fixture.gen.Load(), writes, reloads)
			}
		})
	}
}

func TestRouteCorrectionProposalRejectsSourceEditDuringPreview(t *testing.T) {
	for _, mode := range []string{"managed", "file_owned"} {
		for _, action := range []string{adminapi.RouteCorrectionProposalReview, adminapi.RouteCorrectionProposalExport} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				s, fixture, source, finding := newRouteProposalTestServer(t, mode)
				base := server.CanonicalVersion(source)
				current := source
				edited := diagnoseFixtureConfig()
				edited.Global.LogLevel = "debug"
				authority := s.deps.Authority
				reads := 0
				s.deps.LoadConfig = func() (*config.Config, error) {
					snapshot := current
					reads++
					if reads == 2 {
						// The patch executor receives this snapshot while the source changes.
						current = edited
					}
					return snapshot, nil
				}
				req := adminapi.RouteCorrectionProposalRequest{Action: action, Finding: finding}
				if action == adminapi.RouteCorrectionProposalExport {
					binding := proposalAuthority(authority())
					req.BaseVersion, req.Authority = base, &binding
				}
				got := callRouteProposalError(t, s, req)
				if got.Error.Code != adminapi.CodeStaleBaseVersion ||
					got.Error.Details.BaseVersion != base ||
					got.Error.Details.CurrentVersion != server.CanonicalVersion(edited) ||
					fixture.gen.Load() != finding.Target.Generation {
					t.Fatalf("source edit with unchanged serving generation: %+v", got)
				}
			})
		}
	}
}

func TestRouteCorrectionProposalRefusesExportWhenSourceCannotBeRead(t *testing.T) {
	for i, phase := range []string{"initial baseline", "patch preview", "final source check"} {
		t.Run(phase, func(t *testing.T) {
			s, fixture, source, finding := newRouteProposalTestServer(t, "file_owned")
			review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
			})
			readErr := errors.New("editable source is unreadable")
			reads := 0
			s.deps.LoadConfig = func() (*config.Config, error) {
				reads++
				if reads >= i+1 {
					return nil, readErr
				}
				return source, nil
			}
			got := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
				BaseVersion: review.BaseVersion, Authority: &review.Authority,
			})
			if reads != i+1 || got.Error.Code != adminapi.CodeInternalError ||
				strings.Contains(got.Error.Message, readErr.Error()) ||
				fixture.gen.Load() != finding.Target.Generation {
				t.Fatalf("source read failure: reads=%d response=%+v", reads, got)
			}
		})
	}
}

func TestRouteCorrectionProposalRejectsMalformedJSONBeforeReadingEvidence(t *testing.T) {
	s, fixture, _, _ := newRouteProposalTestServer(t, "file_owned")
	reads := fixture.logReads.Load()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", strings.NewReader(`{"action":`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	var got adminapi.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode proposal error: %v: %s", err, rec.Body.String())
	}
	if rec.Code != http.StatusBadRequest || got.Error.Code != adminapi.CodeInvalidRequest ||
		fixture.logReads.Load() != reads {
		t.Fatalf("malformed proposal: status=%d response=%s", rec.Code, rec.Body.String())
	}
}

func TestRouteCorrectionProposalRejectsEvidenceChangeDuringFinalSourceRead(t *testing.T) {
	for _, mode := range []string{"managed", "file_owned"} {
		for _, action := range []string{adminapi.RouteCorrectionProposalReview, adminapi.RouteCorrectionProposalExport} {
			for _, change := range []string{"serving generation", "authorization", "authority"} {
				t.Run(mode+"/"+action+"/"+change, func(t *testing.T) {
					s, fixture, source, finding := newRouteProposalTestServer(t, mode)
					review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
						Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
					})
					req := adminapi.RouteCorrectionProposalRequest{Action: action, Finding: finding}
					if action == adminapi.RouteCorrectionProposalExport {
						req.BaseVersion, req.Authority = review.BaseVersion, &review.Authority
					}
					reads := 0
					s.deps.LoadConfig = func() (*config.Config, error) {
						reads++
						if reads == 3 {
							switch change {
							case "serving generation":
								fixture.gen.Add(1)
							case "authorization":
								s.CommitPreparedAuth(PrepareAuth(config.AdminConfig{Token: "changed-authorization"}, nil))
							case "authority":
								s.deps.Authority = func() ConfigAuthorityStatus {
									return ConfigAuthorityStatus{Mode: mode, Source: "changed"}
								}
							}
						}
						return source, nil
					}
					got := callRouteProposalError(t, s, req)
					if reads != 3 || got.Error.Code != adminapi.CodeStaleEvidence ||
						server.CanonicalVersion(source) != review.BaseVersion {
						t.Fatalf("changed evidence with unchanged source: reads=%d response=%+v", reads, got)
					}
				})
			}
		}
	}
}

func TestRouteCorrectionProposalRejectsChangeDuringFinalAuthorityCheck(t *testing.T) {
	for _, action := range []string{adminapi.RouteCorrectionProposalReview, adminapi.RouteCorrectionProposalExport} {
		for _, snapshotAuthority := range []bool{false, true} {
			for _, change := range []string{"serving generation", "authorization", "authority"} {
				t.Run(action+"/"+fmt.Sprint(snapshotAuthority)+"/"+change, func(t *testing.T) {
					s, fixture, source, finding := newRouteProposalTestServer(t, "file_owned")
					review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
						Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
					})
					req := adminapi.RouteCorrectionProposalRequest{Action: action, Finding: finding}
					if action == adminapi.RouteCorrectionProposalExport {
						req.BaseVersion, req.Authority = review.BaseVersion, &review.Authority
					}
					finalSource := diagnoseFixtureConfig()
					reads, finalChecks := 0, 0
					s.deps.LoadConfig = func() (*config.Config, error) {
						reads++
						if reads == 3 {
							return finalSource, nil
						}
						return source, nil
					}
					authority := s.deps.Authority
					finalAuthority := func() ConfigAuthorityStatus {
						finalChecks++
						status := authority()
						switch change {
						case "serving generation":
							fixture.gen.Add(1)
						case "authorization":
							s.CommitPreparedAuth(PrepareAuth(config.AdminConfig{Token: "changed-authorization"}, nil))
						case "authority":
							status.Source = "changed"
						}
						return status
					}
					if snapshotAuthority {
						s.deps.AuthorityForConfig = func(got *config.Config) ConfigAuthorityStatus {
							if reads != 3 || got != finalSource {
								t.Fatal("authority did not receive the final source snapshot")
							}
							return finalAuthority()
						}
					} else {
						s.deps.Authority = func() ConfigAuthorityStatus {
							if reads == 3 {
								return finalAuthority()
							}
							return authority()
						}
					}
					got := callRouteProposalError(t, s, req)
					if reads != 3 || finalChecks != 1 || got.Error.Code != adminapi.CodeStaleEvidence ||
						server.CanonicalVersion(finalSource) != review.BaseVersion {
						t.Fatalf("final authority fence: reads=%d checks=%d response=%+v", reads, finalChecks, got)
					}
				})
			}
		}
	}
}

func TestRouteCorrectionProposalRejectsStaleAndUnsafeTargets(t *testing.T) {
	t.Run("stale base", func(t *testing.T) {
		s, fixture, source, finding := newRouteProposalTestServer(t, "file_owned")
		review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		source.Global.LogLevel = "debug"
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
			BaseVersion: review.BaseVersion, Authority: &review.Authority,
		})
		if response.Error.Code != adminapi.CodeStaleBaseVersion || fixture.gen.Load() != 1 {
			t.Fatalf("stale base response: %+v", response)
		}
	})

	t.Run("stale authority", func(t *testing.T) {
		s, _, _, finding := newRouteProposalTestServer(t, "managed")
		review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		s.deps.Authority = func() ConfigAuthorityStatus {
			return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit"}
		}
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
			BaseVersion: review.BaseVersion, Authority: &review.Authority,
		})
		if response.Error.Code != adminapi.CodeStaleEvidence {
			t.Fatalf("stale authority response: %+v", response)
		}
	})

	t.Run("stale serving generation", func(t *testing.T) {
		s, fixture, _, finding := newRouteProposalTestServer(t, "managed")
		review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		fixture.gen.Add(1)
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
			BaseVersion: review.BaseVersion, Authority: &review.Authority,
		})
		if response.Error.Code != adminapi.CodeStaleEvidence {
			t.Fatalf("stale generation response: %+v", response)
		}
	})

	t.Run("durable route identity", func(t *testing.T) {
		s, _, source, finding := newRouteProposalTestServer(t, "managed")
		id := "r-01234567890123456789012345"
		source.Servers[0].Locations[2].RouteID = &id
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		if response.Error.Code != adminapi.CodeStaleEvidence {
			t.Fatalf("route identity response: %+v", response)
		}
	})

	t.Run("does not produce intended candidate", func(t *testing.T) {
		s, _, source, finding := newRouteProposalTestServer(t, "managed")
		source.Servers[0].Locations[1].ProxyPass = "http://127.0.0.1:18084"
		review := callRouteProposal(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		if review.State != "blocked" || review.Operation != nil || !review.Assessment.Valid {
			t.Fatalf("unsafe candidate response: %+v", review)
		}
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
			BaseVersion: review.BaseVersion, Authority: &review.Authority,
		})
		if response.Error.Code != adminapi.CodeValidationFailed {
			t.Fatalf("unsafe export response: %+v", response)
		}
	})

	t.Run("unsupported finding", func(t *testing.T) {
		s, _, _, finding := newRouteProposalTestServer(t, "managed")
		finding.Code = adminapi.DiagnosisRouteSelectionObserved
		response := callRouteProposalError(t, s, adminapi.RouteCorrectionProposalRequest{
			Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		})
		if response.Error.Code != adminapi.CodeInvalidRequest {
			t.Fatalf("unsupported finding response: %+v", response)
		}
	})
}

func TestRouteCorrectionProposalRequiresDiagnoseAndRawPermissions(t *testing.T) {
	for _, permissions := range [][]string{
		{string(rbac.ObservabilityRead), string(rbac.ConfigRaw), string(rbac.ConfigWrite)},
		{string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.ConfigRaw)},
		{string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.ConfigWrite)},
		{string(rbac.StatusRead), string(rbac.ConfigRaw), string(rbac.ConfigWrite)},
	} {
		fixture := newDiagnoseFixture()
		fixture.record("diag-s1", http.StatusOK, "")
		fixture.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", http.StatusOK))
		deps := fixture.deps()
		deps.LoadConfig = func() (*config.Config, error) { return diagnoseFixtureConfig(), nil }
		s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, deps)
		policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
			"proposal": permissions,
		}, []rbac.PrincipalDef{
			{Name: "root", Role: rbac.RoleAdmin, Token: "proposal-root-token-0123456789ab"},
			{Name: "proposal", Role: "proposal", Token: "proposal-token-0123456789ab"},
		}, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		s.UpdatePolicy(policy)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer proposal-token-0123456789ab")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("permissions %v produced %d: %s", permissions, rec.Code, rec.Body.String())
		}
		if fixture.logReads.Load() != 0 {
			t.Fatalf("permissions %v allowed evidence reads: %d", permissions, fixture.logReads.Load())
		}
	}
}

func TestRouteCorrectionProposalRefusesChangedSourceAndInvalidBindings(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Server, *config.Config, *adminapi.RouteCorrectionProposalRequest)
		code   adminapi.Code
	}{
		{"missing export binding", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Action = adminapi.RouteCorrectionProposalExport
		}, adminapi.CodeInvalidRequest},
		{"partial review binding", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.BaseVersion = "reviewed-source"
		}, adminapi.CodeInvalidRequest},
		{"unsupported action", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Action = "apply"
		}, adminapi.CodeInvalidRequest},
		{"invalid scope", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Finding.Scope.RequestID = "invalid\nrequest"
		}, adminapi.CodeInvalidRequest},
		{"upstream route fallback", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Finding.Scope.Question = adminapi.DiagnosisQuestionUpstream
		}, adminapi.CodeInvalidRequest},
		{"traffic route fallback", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Finding.Scope.Question = adminapi.DiagnosisQuestionTraffic
		}, adminapi.CodeInvalidRequest},
		{"waf route fallback", func(_ *Server, _ *config.Config, req *adminapi.RouteCorrectionProposalRequest) {
			req.Finding.Scope.Question = adminapi.DiagnosisQuestionWAF
		}, adminapi.CodeInvalidRequest},
		{"preview unavailable", func(s *Server, _ *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			s.deps.LoadConfig = nil
		}, adminapi.CodeNotImplemented},
		{"authority unavailable", func(s *Server, _ *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			s.deps.Authority = func() ConfigAuthorityStatus {
				return ConfigAuthorityStatus{Mode: "controller_owned", Source: "explicit"}
			}
		}, adminapi.CodeOperationFailed},
		{"authority missing", func(s *Server, _ *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			s.deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{} }
		}, adminapi.CodeOperationFailed},
		{"drifted source", func(s *Server, _ *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			s.deps.Authority = func() ConfigAuthorityStatus {
				return ConfigAuthorityStatus{Mode: "managed", Source: "explicit", Drift: true}
			}
		}, adminapi.CodeDriftDetected},
		{"ambiguous route", func(_ *Server, source *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			source.Servers[0].Locations = append(source.Servers[0].Locations, source.Servers[0].Locations[2])
		}, adminapi.CodeStaleEvidence},
		{"removed route", func(_ *Server, source *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			source.Servers[0].Locations = source.Servers[0].Locations[:2]
		}, adminapi.CodeStaleEvidence},
		{"route carries controls", func(_ *Server, source *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			source.Servers[0].Locations[2].Withdrawn = true
		}, adminapi.CodeStaleEvidence},
		{"authority changed during preview", func(s *Server, _ *config.Config, _ *adminapi.RouteCorrectionProposalRequest) {
			calls := 0
			s.deps.Authority = func() ConfigAuthorityStatus {
				calls++
				mode := "managed"
				if calls > 1 {
					mode = "file_owned"
				}
				return ConfigAuthorityStatus{Mode: mode, Source: "explicit"}
			}
		}, adminapi.CodeStaleEvidence},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, fixture, source, finding := newRouteProposalTestServer(t, "managed")
			req := adminapi.RouteCorrectionProposalRequest{
				Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
			}
			tt.change(s, source, &req)
			response := callRouteProposalError(t, s, req)
			if response.Error.Code != tt.code {
				t.Fatalf("code = %s, want %s: %+v", response.Error.Code, tt.code, response)
			}
			if fixture.gen.Load() != 1 {
				t.Fatal("refusal changed the serving generation")
			}
		})
	}
}

func TestRouteCorrectionProposalDoesNotRequireApplyPermission(t *testing.T) {
	s, _, _, finding := newRouteProposalTestServer(t, "file_owned")
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"reviewer": {"status:read", "observability:read", "config:write", "config:raw"},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "proposal-root-token-0123456789ab"},
		{Name: "reviewer", Role: "reviewer", Token: "proposal-review-token-0123456789ab"},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	call := func(request adminapi.RouteCorrectionProposalRequest) routeCorrectionProposalResponse {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer proposal-review-token-0123456789ab")
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("review-only principal: %d: %s", rec.Code, rec.Body.String())
		}
		var response routeCorrectionProposalResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	review := call(adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
	})
	exported := call(adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalExport, Finding: finding,
		BaseVersion: review.BaseVersion, Authority: &review.Authority,
	})
	if exported.State != "exported" || exported.Operation == nil {
		t.Fatalf("export = %+v", exported)
	}
}

func newRouteProposalTestServer(t *testing.T, mode string) (*Server, *diagnoseFixture, *config.Config, adminapi.Diagnosis) {
	t.Helper()
	fixture := newDiagnoseFixture()
	fixture.record("diag-s1", http.StatusOK, "")
	fixture.attribute(1, diagPortalAddr, attempted(1, diagPortalAddr, "response", http.StatusOK))
	source := diagnoseFixtureConfig()
	deps := fixture.deps()
	deps.LoadConfig = func() (*config.Config, error) { return source, nil }
	deps.Authority = func() ConfigAuthorityStatus {
		return ConfigAuthorityStatus{Mode: mode, Source: "explicit"}
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	_, finding, _ := diagnoseRequest(t, s, s1Body, context.Background())
	return s, fixture, source, finding
}

func callRouteProposal(t *testing.T, s *Server, request adminapi.RouteCorrectionProposalRequest) routeCorrectionProposalResponse {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proposal status %d: %s", rec.Code, rec.Body.String())
	}
	var response routeCorrectionProposalResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode proposal response: %v: %s", err, rec.Body.String())
	}
	return response
}

func callRouteProposalError(t *testing.T, s *Server, request adminapi.RouteCorrectionProposalRequest) adminapi.Envelope {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose/proposal", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("proposal status %d: %s", rec.Code, rec.Body.String())
	}
	var response adminapi.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode proposal error: %v: %s", err, rec.Body.String())
	}
	return response
}

func reflectProposalOperationEqual(left, right adminapi.RouteCorrectionOperation) bool {
	return left.Op == right.Op &&
		left.Listen == right.Listen &&
		len(left.ServerNames) == len(right.ServerNames) &&
		left.MatchType == right.MatchType &&
		left.Path == right.Path
}
