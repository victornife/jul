// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && console

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/askjul"
	"jul/internal/askjul/evalcases"
	"jul/internal/config"
	"jul/internal/rbac"
)

// TestAskJulConsoleConversationEvaluation replays the held-out follow-up and
// topic-switch conversations through the Console's HTTP API, carrying context
// the way the Console's fitConversation does. Every turn must match a direct
// prepare on the same context, and turns written for this build profile must
// match their expectations.
func TestAskJulConsoleConversationEvaluation(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_SETTINGS", "")
	const token = "console-eval-ask-jul-token-32-ch-"
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"ask-only": {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "console-eval-admin-token-32-chars-"},
		{Name: "asker", Role: "ask-only", Token: token},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	runtime, ok := s.askJulRuntime.(*askjul.Runtime)
	if !ok {
		t.Fatal("Console server has no Ask Jul runtime")
	}
	call := func(method, path string, body any, out any) {
		t.Helper()
		var payload bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&payload).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		request := withLocalAddr(httptest.NewRequest(method, path, &payload), "127.0.0.1:43210")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d; body=%s", method, path, recorder.Code, recorder.Body.String())
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var overview askjul.Overview
	call(http.MethodGet, "/api/ask-jul", nil, &overview)

	cases, err := evalcases.Load("../askjul/corpus/evaluation.toml")
	if err != nil {
		t.Fatal(err)
	}
	profile := evalcases.Profile(runtime.BuildInfo().Capabilities)
	checked := 0
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			outcomes, err := evalcases.Replay(c, func(request askjul.Request) (evalcases.Outcome, error) {
				var response struct {
					Result askjul.Result `json:"result"`
				}
				call(http.MethodPost, "/api/ask-jul/prepare", request, &response)
				got := evalcases.OutcomeOf(response.Result)
				_, direct := runtime.PrepareRequest(context.Background(), request, "asker")
				if want := evalcases.OutcomeOf(direct); got.Key() != want.Key() {
					t.Errorf("%q: Console API prepared %s, runtime prepared %s", request.Question, got.Key(), want.Key())
				}
				return got, nil
			}, func(conversation *askjul.Context) { fitConsoleConversation(conversation, overview.Limits) })
			if err != nil {
				t.Fatal(err)
			}
			applyExpectations := c.Applies(profile)
			if c.ID == "console-api-acme-unavailable" {
				hasACME := runtime.BuildInfo().Capabilities["acme"]
				applyExpectations = !hasACME
			}
			if !applyExpectations {
				return
			}
			checked++
			for i, got := range outcomes {
				if problem := evalcases.Mismatch(c.Turns[i], got); problem != "" {
					t.Errorf("turn %d %q: %s", i+1, c.Turns[i].Query, problem)
				}
			}
		})
	}
	if profile != "" && checked == 0 {
		t.Fatalf("no %s conversation cases", profile)
	}
}

// fitConsoleConversation mirrors fitConversation in
// ui/src/features/help/askJulConversation.ts: drop the oldest turns until the
// context is within the published limits.
func fitConsoleConversation(conversation *askjul.Context, limits askjul.Limits) {
	fits := func() bool {
		if len(conversation.Turns) > limits.ContextTurns {
			return false
		}
		total := 0
		topics := map[string]bool{}
		for _, id := range conversation.TopicIDs {
			topics[id] = true
		}
		for _, turn := range conversation.Turns {
			if len(turn.Answer) > limits.CarriedAnswerBytes {
				return false
			}
			total += len(turn.Question) + len(turn.Answer)
			for _, id := range turn.TopicIDs {
				topics[id] = true
			}
		}
		return total <= limits.ContextBytes && len(topics) <= limits.CarriedTopics
	}
	for len(conversation.Turns) > 0 && !fits() {
		conversation.Turns = conversation.Turns[1:]
	}
}
