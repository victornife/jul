// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestPreflightDiagnosisReferenceIsPrincipalScopedAndExpires(t *testing.T) {
	cfg := config.ProxyTarget("127.0.0.1:8000", ":8080")
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	failure := &plugins.ModuleFailureEvidence{Plugin: "candidate", Outcome: plugins.ModuleActivationFailed}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		Authority:     func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "managed"} },
		LoadConfig:    func() (*config.Config, error) { return cfg, nil },
		ReadConfigRaw: func() ([]byte, error) { return raw, nil },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: cfg, EffectiveVersion: "ev1:installed", Generation: 1}
		},
		ApplyConfigRaw: func(ApplyRequestContext, []byte, string) (ConfigApplyResult, error) {
			return ConfigApplyResult{Mode: "hot", ValidationErrors: []string{"module rejected"}, PreflightPluginFailure: failure}, nil
		},
	})
	request := func(principal string, permissions ...rbac.Permission) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
		return r.WithContext(rbac.WithIdentity(r.Context(), rbac.Identity{Principal: principal, Permissions: permissions}))
	}
	owner := request("owner", rbac.StatusRead, rbac.ConfigApply, rbac.AdminManage)
	reader := request("owner", rbac.StatusRead)
	other := request("other", rbac.StatusRead, rbac.ConfigApply)
	if ref := s.retainPreflightDiagnosis(reader, failure); ref != "" {
		t.Fatal("read-only caller obtained a reference")
	}
	apply := httptest.NewRequest(http.MethodPost, "/api/v1/config/apply?confirm_admin=true&base_version="+configVersion(raw), strings.NewReader(string(raw)))
	apply.Header.Set("Content-Type", "application/toml")
	w := httptest.NewRecorder()
	s.handleV1ConfigApply(w, apply.WithContext(owner.Context()))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("apply status %d: %s", w.Code, w.Body)
	}
	denied := decodeInto[adminapi.Envelope](t, w)
	if strings.Contains(w.Body.String(), `"apply_id"`) || denied.Error.Code != adminapi.CodeInvalidRequest ||
		!strings.HasPrefix(denied.Error.Details.DiagnosisRef, preflightReferencePrefix) {
		t.Fatalf("unexpected validation response: %+v", denied)
	}
	ref := denied.Error.Details.DiagnosisRef
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: ref}
	lookup := func(r *http.Request) adminapi.Diagnosis {
		t.Helper()
		got, _, err := s.diagnoseReload(t.Context(), r, scope, adminapi.DiagnoseRequest{ApplyID: ref})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := lookup(owner)
	if got.Code != "reload.preflight_rejected" || got.Reload == nil || got.Reload.PluginFailure == nil ||
		got.Reload.PluginFailure.Plugin != "candidate" || got.Reload.Persisted || got.Reload.Published {
		t.Fatalf("unexpected owner finding: %+v", got)
	}
	for _, caller := range []*http.Request{reader, other} {
		if got := lookup(caller); got.Reload == nil || got.Reload.PluginFailure != nil {
			t.Fatalf("unexpected unauthorized finding: %+v", got)
		}
	}
	if got := s.readPreflightDiagnosis(owner, ref, time.Now().Add(preflightReferenceTTL)); got != nil {
		t.Fatalf("expired reference disclosed: %+v", got)
	}
}
