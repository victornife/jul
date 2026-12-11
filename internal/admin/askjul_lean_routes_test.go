// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && !console

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/buildcaps"
	"jul/internal/config"
	"jul/internal/rbac"
)

// Lean+askjul supplies CLI documentation help only. The admin API must not
// expose Ask Jul routes even to an explicitly granted principal.
func TestLeanAskJulBuildRegistersNoAdminRoutes(t *testing.T) {
	if !buildcaps.Compiled().AskJul {
		t.Fatal("Lean+askjul must still report the ask_jul capability")
	}
	const token = "explicit-ask-jul-token-32-chars--"
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"ask-only": {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "wildcard-admin-ask-jul-token-32--"},
		{Name: "explicit", Role: "ask-only", Token: token},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	for _, path := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/ask-jul"},
		{method: http.MethodPost, path: "/api/ask-jul/prepare"},
		{method: http.MethodPost, path: "/api/ask-jul/confirm"},
	} {
		request := withLocalAddr(httptest.NewRequest(path.method, path.path, strings.NewReader(`{}`)), "127.0.0.1:43210")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404; body=%s", path.path, recorder.Code, recorder.Body.String())
		}
	}
	for _, spec := range Catalog {
		if spec.Pattern == "/api/ask-jul" || strings.HasPrefix(spec.Pattern, "/api/ask-jul/") {
			t.Fatalf("Lean+askjul route catalog contains %s", spec.Pattern)
		}
	}
}
