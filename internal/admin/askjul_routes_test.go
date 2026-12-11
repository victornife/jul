// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && console

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/rbac"
)

func TestAskJulRequiresExplicitRBACAskUse(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	const (
		legacyToken = "legacy-ask-jul-token-32-chars----"
		adminToken  = "wildcard-admin-ask-jul-token-32--"
		viewerToken = "viewer-ask-jul-token-32-chars----"
		explicitTok = "explicit-ask-jul-token-32-chars--"
	)
	s := newTestServer(t, config.AdminConfig{
		Token: legacyToken,
		RBAC:  config.AdminRBACConfig{Enabled: true},
	}, Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"ask-only": {string(rbac.AskUse)},
		"empty":    {},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: adminToken},
		{Name: "viewer", Role: rbac.RoleViewer, Token: viewerToken},
		{Name: "explicit", Role: "ask-only", Token: explicitTok},
	}, legacyToken, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()

	cases := []struct {
		name       string
		token      string
		wantStatus int
	}{
		{name: "unauthenticated", wantStatus: http.StatusUnauthorized},
		{name: "legacy-shared", token: legacyToken, wantStatus: http.StatusForbidden},
		{name: "wildcard-admin-is-not-explicit", token: adminToken, wantStatus: http.StatusForbidden},
		{name: "viewer", token: viewerToken, wantStatus: http.StatusForbidden},
		{name: "explicit-grant", token: explicitTok, wantStatus: http.StatusOK},
	}
	openServer := newTestServer(t, config.AdminConfig{}, Deps{})
	openRequest := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/ask-jul/prepare", strings.NewReader(`{"question_id":"first-proxy"}`)), "127.0.0.1:43210")
	openRequest.Header.Set("Content-Type", "application/json")
	openResponse := httptest.NewRecorder()
	openServer.routes().ServeHTTP(openResponse, openRequest)
	if openResponse.Code != http.StatusForbidden {
		t.Fatalf("open admin mode status = %d, want forbidden", openResponse.Code)
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			request := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/ask-jul/prepare", strings.NewReader(`{"question_id":"first-proxy"}`)), "127.0.0.1:43210")
			request.Header.Set("Content-Type", "application/json")
			if tt.token != "" {
				request.Header.Set("Authorization", "Bearer "+tt.token)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
		})
	}
}
