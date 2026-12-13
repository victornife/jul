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

	"jul/internal/askjul"
	"jul/internal/config"
	"jul/internal/rbac"
)

func TestAskJulHandlersValidateRequestsAndExposeDisabledState(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	s, handler, token := askJulTestHandler(t)
	for _, body := range []string{
		"not-json",
		`{"question_id":""}`,
		`{"question_id":"first-proxy","extra":true}`,
		`{"question_id":"first-proxy"} {}`,
		strings.Repeat("x", 4096),
	} {
		response := askJulRequest(handler, token, "/api/ask-jul/prepare", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("prepare body %q: status=%d, body=%s", body, response.Code, response.Body.String())
		}
	}
	prepare := askJulRequest(handler, token, "/api/ask-jul/prepare", `{"question_id":"first-proxy"}`)
	if prepare.Code != http.StatusOK || strings.Contains(prepare.Body.String(), `"preview"`) ||
		!strings.Contains(prepare.Body.String(), `"feature_disabled"`) ||
		!strings.Contains(prepare.Body.String(), `"first-proxy"`) {
		t.Fatalf("disabled prepare response = %d %s", prepare.Code, prepare.Body.String())
	}
	openQuestion := askJulRequest(handler, token, "/api/ask-jul/prepare",
		`{"question":"How do I validate a configuration before starting Jul?","context":{"turns":[{"question":"I am setting up a first proxy","topic_ids":["first-proxy"]}]}}`)
	if openQuestion.Code != http.StatusOK || !strings.Contains(openQuestion.Body.String(), `"feature_disabled"`) ||
		!strings.Contains(openQuestion.Body.String(), `"guidance"`) {
		t.Fatalf("open-question response = %d %s", openQuestion.Code, openQuestion.Body.String())
	}
	overview := askJulGet(handler, token, "/api/ask-jul")
	if overview.Code != http.StatusOK || !strings.Contains(overview.Body.String(), `"not_configured"`) ||
		strings.Contains(overview.Body.String(), "credential_ref") || strings.Contains(overview.Body.String(), "JUL_ASK_JUL_SETTINGS") {
		t.Fatalf("overview response = %d %s", overview.Code, overview.Body.String())
	}
	for _, body := range []string{
		"not-json",
		`{"token":""}`,
		`{"token":"x","confirmed":true,"extra":true}`,
		`{"token":"x","confirmed":true} {}`,
	} {
		response := askJulRequest(handler, token, "/api/ask-jul/confirm", body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("confirm body %q: status=%d, body=%s", body, response.Code, response.Body.String())
		}
	}
	confirm := askJulRequest(handler, token, "/api/ask-jul/confirm", `{"token":"unknown","confirmed":true}`)
	if confirm.Code != http.StatusOK || !strings.Contains(confirm.Body.String(), `"feature_disabled"`) {
		t.Fatalf("disabled confirm response = %d %s", confirm.Code, confirm.Body.String())
	}

	s.askJulRuntime = nil
	unavailable := askJulRequest(handler, token, "/api/ask-jul/prepare", `{"question_id":"first-proxy"}`)
	if unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable runtime status = %d", unavailable.Code)
	}
	if unavailable := askJulGet(handler, token, "/api/ask-jul"); unavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable overview status = %d", unavailable.Code)
	}
}

func TestAskJulPrincipalMustHaveExactPermission(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	s, _, token := askJulTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/ask-jul/confirm", strings.NewReader(`{"token":"x","confirmed":true}`))
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Authorization", "Bearer "+token)
	if !s.currentAskJulPrincipal(request, "explicit") {
		t.Fatal("explicit ask:use grant was not accepted")
	}
	if s.currentAskJulPrincipal(request, "other") {
		t.Fatal("authorization accepted a different principal")
	}
	request.Header.Set("Authorization", "Bearer viewer-ask-jul-token-32-chars----")
	if s.currentAskJulPrincipal(request, "viewer") {
		t.Fatal("viewer without ask:use was accepted")
	}
	if hasExplicitAskUse(rbac.Identity{Permissions: []rbac.Permission{rbac.StatusRead}}) ||
		!hasExplicitAskUse(rbac.Identity{Permissions: []rbac.Permission{rbac.AskUse}}) {
		t.Fatal("exact permission check returned an unexpected result")
	}
	if optionalAskJulPreview(askjul.Preview{}) != nil ||
		optionalAskJulPreview(askjul.Preview{Token: "preview"}) == nil {
		t.Fatal("preview omission did not follow token state")
	}
}

func TestAskJulOutcomeAuditLabelsAndUnavailableAuthorization(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	s, _, _ := askJulTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/ask-jul/confirm", nil)
	s.recordAskJulOutcome(request, "askjul.test", askjul.Result{Status: "available"})
	s.recordAskJulOutcome(request, "askjul.test", askjul.Result{Status: "unavailable", Reason: "credential_missing"})

	noPolicy := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{})
	if noPolicy.currentAskJulPrincipal(request, "operator") {
		t.Fatal("authorization without a policy succeeded")
	}
}

func askJulTestHandler(t *testing.T) (*Server, http.Handler, string) {
	t.Helper()
	const token = "explicit-ask-jul-token-32-chars--"
	s := newTestServer(t, config.AdminConfig{
		Token: "legacy-ask-jul-token-32-chars----",
		RBAC:  config.AdminRBACConfig{Enabled: true},
	}, Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"ask-only": {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "wildcard-admin-ask-jul-token-32--"},
		{Name: "explicit", Role: "ask-only", Token: token},
	}, s.cfg.Token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	return s, s.routes(), token
}

func askJulRequest(handler http.Handler, token, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func askJulGet(handler http.Handler, token, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
