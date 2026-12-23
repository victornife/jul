// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/rbac"
)

func TestPreflightDiagnosisReferenceIsPrincipalScopedAndExpires(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	request := func(principal string, permissions ...rbac.Permission) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
		return r.WithContext(rbac.WithIdentity(r.Context(), rbac.Identity{Principal: principal, Permissions: permissions}))
	}
	owner := request("owner", rbac.StatusRead, rbac.ConfigApply)
	reader := request("owner", rbac.StatusRead)
	other := request("other", rbac.StatusRead, rbac.ConfigApply)
	failure := &plugins.ModuleFailureEvidence{Plugin: "candidate", Outcome: plugins.ModuleActivationFailed}
	if ref := s.retainPreflightDiagnosis(reader, failure); ref != "" {
		t.Fatal("read-only caller obtained a reference")
	}
	ref := s.retainPreflightDiagnosis(owner, failure)
	receipt := s.readPreflightDiagnosis(owner, ref, time.Now())
	if receipt == nil || receipt.PluginFailure == nil || receipt.PluginFailure.Plugin != "candidate" ||
		receipt.Persisted || receipt.Published {
		t.Fatalf("unexpected owner receipt: %+v", receipt)
	}
	for _, caller := range []*http.Request{reader, other} {
		if got := s.readPreflightDiagnosis(caller, ref, time.Now()); got != nil {
			t.Fatalf("reference disclosed to %v: %+v", caller.Context(), got)
		}
	}
	if got := s.readPreflightDiagnosis(owner, ref, time.Now().Add(preflightReferenceTTL)); got != nil {
		t.Fatalf("expired reference disclosed: %+v", got)
	}
}
