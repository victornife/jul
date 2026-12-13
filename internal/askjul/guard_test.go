// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestScreenInputRefusesPrivateAndPastedOperationalMaterial(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "credential",
			text: "Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345",
			want: refusedCredential,
		},
		{
			name: "configuration",
			text: "listen = \"127.0.0.1:8080\"\nproxy_pass = \"http://backend\"",
			want: refusedConfig,
		},
		{
			name: "logs",
			text: "2026-12-11T12:00:00Z level=error msg=\"failed\"\n2026-12-11T12:00:01Z level=info msg=\"retry\"",
			want: refusedLog,
		},
		{
			name: "support bundle",
			text: "Support bundle export\nmanifest.json\nredaction report",
			want: refusedBundle,
		},
		{
			name: "long paste",
			text: strings.Repeat("ordinary question\n", maxQuestionLines),
			want: refusedTooManyLns,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := screenInput(tt.text); got != tt.want {
				t.Fatalf("screenInput() = %q, want %q", got, tt.want)
			}
		})
	}
	if got := screenInput("How can I check a route before sending traffic?"); got != "" {
		t.Fatalf("ordinary help question refused with %q", got)
	}
}

func TestPrepareRefusesQuestionAndCarriedCredentialBeforePreview(t *testing.T) {
	credential := &fakeCredential{data: []byte("never-read-on-input-refusal")}
	helper := &fakeHelper{}
	s := testService(t, true, nil, credential, helper)
	for _, request := range []Request{
		{Question: "token=abc123def456ghi789"},
		{Question: "How do I validate that?", Context: Context{Turns: []Turn{{
			Question: "Earlier question", Answer: "Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345",
		}}}},
	} {
		preview, result := s.prepareRequest(request, s.build, "operator")
		if result.Status != statusInputRefused || preview.Token != "" ||
			credential.calls != 0 || helper.calls != 0 {
			t.Fatalf("unsafe input was prepared: preview=%+v result=%+v credential reads=%d helper calls=%d",
				preview, result, credential.calls, helper.calls)
		}
	}
}

func TestContextBoundsAndCarryForwardAreEditableAndUTF8Safe(t *testing.T) {
	c, err := loadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	for name, context := range map[string]Context{
		"too-many-turns": {Turns: []Turn{
			{Question: "one"}, {Question: "two"}, {Question: "three"}, {Question: "four"},
		}},
		"answer-too-long": {Turns: []Turn{{Question: "prior", Answer: strings.Repeat("x", maxCarriedAnswerBytes+1)}}},
		"unknown-topic":   {TopicIDs: []string{"not-a-topic"}},
		"too-many-topics": {TopicIDs: []string{"first-proxy", "cli-check", "route-selection", "configuration-authority", "nginx-importer", "health-active-health-checks", "upstreams-retry"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, reason := c.validateContext(context); reason == "" {
				t.Fatal("invalid context accepted")
			}
		})
	}
	if _, reason := c.validateContext(Context{Turns: []Turn{{Question: "prior", TopicIDs: []string{"first-proxy"}}}}); reason != "" {
		t.Fatalf("valid carried context refused with %q", reason)
	}
	carry := carryForward("follow up", strings.Repeat("é", 400), []citation{{TopicID: "first-proxy"}, {TopicID: "first-proxy"}})
	if carry == nil || len(carry.Answer) > maxCarriedAnswerBytes || !utf8.ValidString(carry.Answer) ||
		len(carry.TopicIDs) != 1 || carry.TopicIDs[0] != "first-proxy" {
		t.Fatalf("carry-forward exceeded bounds or retained duplicate topics: %+v", carry)
	}
}
