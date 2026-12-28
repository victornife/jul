// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && console

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/askjul"
	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestAskJulHandlersValidateRequestsAndExposeDisabledState(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	s, handler, token := askJulTestHandler(t)
	for _, body := range []string{
		"not-json",
		`{"question_id":""}`,
		`{"question_id":"first-proxy","extra":true}`,
		`{"question_id":"first-proxy"} {}`,
		`{"question":"Explain this","finding_context":{"schema":"jul.diagnosis.v1","code":"evidence.ambiguous","conclusion":"unknown","freshness":"current","evidence":[]}}`,
		`{"question":"Explain this","finding_binding":{"question":"route","target":{"kind":"serving"}}}`,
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

func TestAskJulFindingReviewRequiresPermissionsAndCurrentTarget(t *testing.T) {
	if !testBinaryHasRevision() {
		if os.Getenv("CI") != "" {
			t.Fatal("run with -buildvcs=true")
		}
		t.Skip("needs -buildvcs=true for a usable Ask Jul build identity")
	}
	t.Setenv("ASKJUL_BINDING_TEST_CREDENTIAL", "binding-test-credential")
	path := filepath.Join(t.TempDir(), "settings.toml")
	settings := `enabled = true
	endpoint = "https://api.openai.com/v1/chat/completions"
	allowed_host = "api.openai.com"
	model = "test"
	credential_ref = "${env:ASKJUL_BINDING_TEST_CREDENTIAL}"
	`
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUL_ASK_JUL_SETTINGS", path)
	var generation atomic.Uint64
	generation.Store(1)
	var version atomic.Value
	version.Store("ev1:test")
	var activation atomic.Value
	activation.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{
		BootID: func() string { return "boot-1" },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: cfg, EffectiveVersion: version.Load().(string), Generation: generation.Load(), ActivatedAt: activation.Load().(time.Time)}
		},
	})
	const fullToken = "askjul-full-evidence-token-32--"
	const routeToken = "askjul-route-evidence-token-32-"
	const askToken = "askjul-only-evidence-token-32--"
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"full":  {string(rbac.AskUse), string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.CacheInspect)},
		"route": {string(rbac.AskUse), string(rbac.StatusRead), string(rbac.ObservabilityRead)},
		"ask":   {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "askjul-root-evidence-token-32--"},
		{Name: "full", Role: "full", Token: fullToken},
		{Name: "route", Role: "route", Token: routeToken},
		{Name: "ask", Role: "ask", Token: askToken},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	body := `{"question":"What should I check next?","finding_context":{"schema":"jul.diagnosis.v1","code":"cache.bypass_observed","conclusion":"observed","freshness":"current","evidence":[]},"finding_binding":{"question":"cache","target":{"kind":"serving","serving_version":"ev1:test","boot_id":"boot-1","generation":1},"activated_at":"2026-01-01T00:00:00Z"}}`
	firstFollowUp := strings.Replace(body, `"question":"What should I check next?"`, `"question":"How do I validate that?","context":{"turns":[],"topic_ids":["cache-observed-decisions"]}`, 1)
	t.Run("traffic review projects only request refusal and checks permissions again on confirm", func(t *testing.T) {
		finding, err := adminapi.ProjectDiagnosis(adminapi.Diagnosis{
			Schema: adminapi.DiagnosisSchemaV1, Code: adminapi.DiagnosisTrafficObserved, Conclusion: adminapi.ConclusionObserved,
			Freshness: adminapi.DiagnosisFreshness{State: "current"},
			Scope:     adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionTraffic},
			Evidence: []adminapi.DiagnosisEvidence{
				{Type: "observed", Source: "access_log.tail", RequestID: "private-id", Traffic: &adminapi.DiagnosisTrafficDecision{
					Control: "download_pacing", Tier: "child", Decision: "refused", Pool: "private-pool",
					Reason: "download_admission_queue_full",
				}},
				{Type: "observed", Source: "pacing.runtime", Fact: "pool_sample", Time: "private-time",
					PacingPool: &adminapi.DiagnosisPacingPool{Pool: "private-pool", ReservedDemandReadyEvents: 648131}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(askjul.Request{
			Question: "What should I check next?", FindingContext: &finding,
			FindingBinding: &askjul.FindingBinding{
				Question: "traffic", ActivatedAt: "2026-01-01T00:00:00Z",
				Target: askjul.FindingTarget{Kind: "serving", ServingVersion: "ev1:test", BootID: "boot-1", Generation: 1},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := askJulRequest(handler, askToken, "/api/ask-jul/prepare", string(raw)); got.Code != http.StatusForbidden {
			t.Fatalf("missing traffic evidence permission: %d %s", got.Code, got.Body.String())
		}
		got := askJulRequest(handler, routeToken, "/api/ask-jul/prepare", string(raw))
		var prepared struct {
			Preview askjul.Preview `json:"preview"`
		}
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &prepared) != nil || prepared.Preview.Token == "" ||
			!strings.Contains(got.Body.String(), "pacing_child_refusal") || strings.Contains(got.Body.String(), "private-") ||
			strings.Contains(got.Body.String(), "648131") {
			t.Fatalf("unsafe or unusable traffic review: %d %s", got.Code, got.Body.String())
		}
		spoof := strings.Replace(body, `"question":"cache","target"`, `"question":"traffic","target"`, 1)
		if got := askJulRequest(handler, routeToken, "/api/ask-jul/prepare", spoof); got.Code != http.StatusConflict {
			t.Fatalf("traffic binding bypassed cache permission: %d %s", got.Code, got.Body.String())
		}
		generation.Store(2)
		defer generation.Store(1)
		got = askJulRequest(handler, routeToken, "/api/ask-jul/confirm", `{"token":"`+prepared.Preview.Token+`","confirmed":true}`)
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"provider_egress":"not_sent"`) {
			t.Fatalf("stale traffic review was not refused: %d %s", got.Code, got.Body.String())
		}
	})
	t.Run("first finding follow-up through Console prepare", func(t *testing.T) {
		t.Run("provider enabled", func(t *testing.T) {
			got := askJulRequest(handler, fullToken, "/api/ask-jul/prepare", firstFollowUp)
			var response struct {
				Preview struct {
					Token   string `json:"token"`
					Payload struct {
						Messages []struct {
							Content string `json:"content"`
						} `json:"messages"`
					} `json:"payload"`
				} `json:"preview"`
				Result askjul.Result `json:"result"`
			}
			if err := json.Unmarshal(got.Body.Bytes(), &response); got.Code != http.StatusOK || err != nil ||
				response.Result.Status != "available" || response.Preview.Token == "" || len(response.Preview.Payload.Messages) < 2 ||
				!strings.Contains(response.Preview.Payload.Messages[1].Content, `"finding_context"`) {
				t.Fatalf("finding missing from preview: %d %s", got.Code, got.Body.String())
			}
		})
		t.Run("provider disabled", func(t *testing.T) {
			t.Setenv("JUL_ASK_JUL_SETTINGS", "")
			previous := s.askJulRuntime
			initializeAskJul(s)
			defer func() { s.askJulRuntime = previous }()
			got := askJulRequest(handler, fullToken, "/api/ask-jul/prepare", firstFollowUp)
			var response struct {
				Result askjul.Result `json:"result"`
			}
			if err := json.Unmarshal(got.Body.Bytes(), &response); got.Code != http.StatusOK || err != nil ||
				response.Result.Status != "disabled" || !strings.Contains(response.Result.Answer, "cache.bypass_observed") {
				t.Fatalf("finding missing from local guidance: %d %s", got.Code, got.Body.String())
			}
		})
	})
	for _, token := range []string{routeToken, askToken} {
		if got := askJulRequest(handler, token, "/api/ask-jul/prepare", body); got.Code != http.StatusForbidden {
			t.Fatalf("insufficient evidence permission: %d %s", got.Code, got.Body.String())
		}
	}
	spoof := strings.Replace(body, `"question":"cache","target"`, `"question":"route","target"`, 1)
	if got := askJulRequest(handler, routeToken, "/api/ask-jul/prepare", spoof); got.Code != http.StatusConflict {
		t.Fatalf("cache finding with route binding: %d %s", got.Code, got.Body.String())
	}
	spoofEvidence := strings.Replace(spoof, `"code":"cache.bypass_observed"`, `"code":"evidence.ambiguous"`, 1)
	spoofEvidence = strings.Replace(spoofEvidence, `"evidence":[]`, `"evidence":[{"kind":"unavailable","source_id":"cache.decisions","fact_code":"unavailable"}]`, 1)
	if got := askJulRequest(handler, routeToken, "/api/ask-jul/prepare", spoofEvidence); got.Code != http.StatusConflict {
		t.Fatalf("cache evidence with route binding: %d %s", got.Code, got.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/api/ask-jul/confirm", nil)
	request.Header.Set("Authorization", "Bearer "+routeToken)
	if s.currentAskJulFinding(request, &askjul.FindingBinding{Question: "cache", AuthGeneration: s.currentAuth().gen}) {
		t.Fatal("cache review authorized without cache:inspect")
	}
	prepare := func() string {
		t.Helper()
		got := askJulRequest(handler, fullToken, "/api/ask-jul/prepare", body)
		var response struct {
			Preview struct {
				Token   string `json:"token"`
				Payload struct {
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				} `json:"payload"`
			} `json:"preview"`
		}
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &response) != nil || response.Preview.Token == "" {
			t.Fatalf("prepare: %d %s", got.Code, got.Body.String())
		}
		for _, message := range response.Preview.Payload.Messages {
			if strings.Contains(message.Content, "ev1:test") || strings.Contains(message.Content, "boot-1") {
				t.Fatal("private target leaked into provider payload")
			}
		}
		return response.Preview.Token
	}
	token := prepare()
	generation.Store(2)
	confirmBody := `{"token":"` + token + `","confirmed":true}`
	got := askJulRequest(handler, fullToken, "/api/ask-jul/confirm", confirmBody)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"provider_egress":"not_sent"`) {
		t.Fatalf("changed target confirmation: %d %s", got.Code, got.Body.String())
	}
	generation.Store(1)
	got = askJulRequest(handler, fullToken, "/api/ask-jul/confirm", confirmBody)
	if !strings.Contains(got.Body.String(), `"preview_expired_or_unknown"`) {
		t.Fatalf("retired preview reused: %s", got.Body.String())
	}
	token = prepare()
	version.Store("ev1:changed")
	got = askJulRequest(handler, fullToken, "/api/ask-jul/confirm", `{"token":"`+token+`","confirmed":true}`)
	if !strings.Contains(got.Body.String(), `"provider_egress":"not_sent"`) {
		t.Fatalf("changed version in the same generation: %s", got.Body.String())
	}
	version.Store("ev1:test")
	token = prepare()
	activation.Store(time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
	got = askJulRequest(handler, fullToken, "/api/ask-jul/confirm", `{"token":"`+token+`","confirmed":true}`)
	if !strings.Contains(got.Body.String(), `"provider_egress":"not_sent"`) {
		t.Fatalf("target changed and reverted: %s", got.Body.String())
	}
	activation.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	token = prepare()
	s.UpdatePolicy(policy)
	got = askJulRequest(handler, fullToken, "/api/ask-jul/confirm", `{"token":"`+token+`","confirmed":true}`)
	if !strings.Contains(got.Body.String(), `"provider_egress":"not_sent"`) {
		t.Fatalf("changed authorization generation: %s", got.Body.String())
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
