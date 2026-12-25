// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

func testNativeDiagnosisCredentialExpiry(t *testing.T, question string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		cfg := config.AdminConfig{Enabled: true, RBAC: config.AdminRBACConfig{Enabled: true}}
		token := strings.Repeat("a", 32)
		policy, err := rbac.Build(true, "", nil, []rbac.PrincipalDef{{
			Name: "operator", Role: "viewer", Token: token, ExpiresAt: time.Now().Add(time.Minute),
		}, {
			Name: "admin", Role: "admin", Token: strings.Repeat("b", 32),
		}}, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		deps := newDiagnoseFixture().deps()
		deps.TryPinServingPublication = func() func() {
			time.Sleep(time.Minute + time.Nanosecond)
			return func() {}
		}
		s := newTestServer(t, cfg, deps)
		s.UpdateAuth(cfg, policy)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		id, err := policy.Authenticate(adminAuthorization(req), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(rbac.WithIdentity(t.Context(), id))
		d, reads, err := s.diagnoseNativeObservation(req.Context(), req, adminapi.DiagnosisScope{Question: question},
			adminapi.DiagnoseRequest{}, func(_ context.Context, _ server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
				if !authorized() {
					t.Error("valid credential denied before read")
				}
				d.Provenance.EvidenceReads = 1
				d.Summary = "protected evidence"
				return d
			})
		if err != nil || reads != 0 || d.Code != adminapi.DiagnosisPermissionDenied || d.Provenance.EvidenceReads != 0 {
			t.Fatalf("expired credential disclosed evidence: reads=%d, err=%v, finding=%+v", reads, err, d)
		}
	})
}

func TestHTTP3DiagnosisCredentialExpiry(t *testing.T) {
	testNativeDiagnosisCredentialExpiry(t, adminapi.DiagnosisQuestionHTTP3)
}
