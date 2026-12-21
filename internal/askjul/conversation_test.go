// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const firstProxyQuestion = "How do I start and validate a first reverse proxy?"

func citedTopics(r result) []string {
	out := make([]string, 0, len(r.Citations))
	for _, c := range r.Citations {
		out = append(out, c.TopicID)
	}
	slices.Sort(out)
	return out
}

// The follow-up must work with exactly what Jul returned, without manual edits.
func TestFirstProxyFollowUpUsesActualLocalCarryForward(t *testing.T) {
	s := testService(t, false, nil, nil, nil)
	_, first := s.prepareRequest(Request{Question: firstProxyQuestion}, s.build, "operator")
	if first.Status != statusDisabled || first.CarryForward == nil {
		t.Fatalf("first turn = %s/%s carry=%v", first.Status, first.Reason, first.CarryForward)
	}
	if strings.Contains(first.CarryForward.Answer, "\n") || len(first.CarryForward.Answer) > maxCarriedAnswerBytes {
		t.Fatalf("local carry-forward is not a short reference: %q", first.CarryForward.Answer)
	}
	ctx := Context{Turns: []Turn{*first.CarryForward}}
	if _, reason := s.corpus.validateContext(ctx); reason != "" {
		t.Fatalf("generated carry-forward rejected by context validation: %s", reason)
	}
	_, follow := s.prepareRequest(Request{Question: "How do I validate that?", Context: ctx}, s.build, "operator")
	if follow.Status != statusDisabled {
		t.Fatalf("follow-up = %s/%s", follow.Status, follow.Reason)
	}
	if got := citedTopics(follow); !slices.Contains(got, "first-proxy") || !slices.Contains(got, "cli-check") {
		t.Fatalf("follow-up cited %v, want first-proxy and cli-check", got)
	}
}

func TestFirstProxyFollowUpUsesActualProviderCarryForward(t *testing.T) {
	// A realistic provider answer: multi-line, fenced TOML and commands. Left as
	// is it would trip the line and config guards on the next turn.
	answer := "Start the upstream, then Jul:\n\n```toml\n[[servers]]\nlisten = \"127.0.0.1:8081\"\n" +
		"[[servers.locations]]\nproxy_pass = \"http://127.0.0.1:3000\"\n```\n\n" +
		strings.Repeat("Then run `jul check -config jul.toml`.\n", 14)
	content, err := json.Marshal(map[string]any{
		"answer": answer, "citation_topic_ids": []string{"first-proxy"}, "insufficient_evidence": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	helper := &fakeHelper{result: helperResponse{Content: string(content), Egress: egressSent}}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
	preview, prepared := s.prepareRequest(Request{Question: firstProxyQuestion}, s.build, "operator")
	if prepared.Status != statusAvailable {
		t.Fatalf("first prepare = %s/%s", prepared.Status, prepared.Reason)
	}
	first := s.confirm(t.Context(), preview.Token, "operator", true, allow)
	if first.Status != statusAvailable || first.CarryForward == nil {
		t.Fatalf("first turn = %s/%s", first.Status, first.Reason)
	}
	ctx := Context{Turns: []Turn{*first.CarryForward}}
	if _, reason := s.corpus.validateContext(ctx); reason != "" {
		t.Fatalf("generated carry-forward rejected: %s (%q)", reason, first.CarryForward.Answer)
	}
	next, follow := s.prepareRequest(Request{Question: "How do I validate that?", Context: ctx}, s.build, "operator")
	if follow.Status != statusAvailable {
		t.Fatalf("follow-up = %s/%s", follow.Status, follow.Reason)
	}
	if len(next.Conversation) != 1 || next.Conversation[0].Question != firstProxyQuestion ||
		next.Conversation[0].Answer != first.CarryForward.Answer {
		t.Fatalf("preview does not show the carried turn that will be sent: %+v", next.Conversation)
	}
	var sent providerQuestion
	if err := json.Unmarshal([]byte(next.Payload.Messages[1].Content), &sent); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent.Conversation, next.Conversation) {
		t.Fatal("previewed conversation differs from the payload")
	}
}

func TestCarryForwardDropsAnswerThatWouldBeScreened(t *testing.T) {
	turn := carryForward("How do I set a provider token?", "Set token = abcdefgh1234 in the file.", nil)
	if turn == nil || turn.Answer != "" || turn.Question == "" {
		t.Fatalf("screened answer was carried: %+v", turn)
	}
	if carryForward("api_key = abcdefgh1234", "answer", nil) != nil {
		t.Fatal("screened question was carried")
	}
}

func TestUnrelatedQuestionIsNotQualifiedByEarlierTopic(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	unrelated := "What is the capital of France?"
	for name, ctx := range map[string]Context{
		"fresh":         {},
		"after-turn":    {Turns: []Turn{{Question: firstProxyQuestion, Answer: "Local guidance: Proxy to a backend", TopicIDs: []string{"first-proxy", "cli-check"}}}},
		"carried-topic": {TopicIDs: []string{"first-proxy"}},
	} {
		t.Run(name, func(t *testing.T) {
			p, got := s.prepareRequest(Request{Question: unrelated, Context: ctx}, s.build, "operator")
			if got.Status != statusInsufficient || p.Token != "" || len(got.Citations) != 0 {
				t.Fatalf("unrelated question = %s/%s sources=%v token=%q", got.Status, got.Reason, citedTopics(got), p.Token)
			}
		})
	}
}

func TestSelfContainedRetryQuestionDoesNotRequestClarification(t *testing.T) {
	s := testService(t, false, nil, nil, nil)
	_, got := s.prepareRequest(
		Request{Question: "How do I verify that retries are enabled?"},
		s.build,
		"operator",
	)
	if got.Status == statusClarification {
		t.Fatalf("self-contained question requested clarification: %s/%s", got.Status, got.Reason)
	}
}

func TestBuildCapabilityQuestion(t *testing.T) {
	const question = "Does this build include the NGINX importer?"
	if refersBack(question) {
		t.Fatal("a question about this build was treated as a dangling reference")
	}
	t.Run("with-importer", func(t *testing.T) {
		helper := &fakeHelper{result: helperResponse{
			Content: `{"answer":"Yes, importer is compiled.","citation_topic_ids":["build-capabilities"],"insufficient_evidence":false}`,
			Egress:  egressSent,
		}}
		s := testService(t, true, map[string]bool{"importer": true}, &fakeCredential{data: []byte("test-secret")}, helper)
		p, prepared := s.prepareRequest(Request{Question: question}, s.build, "operator")
		if prepared.Status != statusAvailable || !slices.Contains(citedTopics(prepared), buildTopicID) {
			t.Fatalf("prepare = %s/%s sources=%v", prepared.Status, prepared.Reason, citedTopics(prepared))
		}
		var sent providerQuestion
		if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &sent); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, source := range sent.Sources {
			if source.TopicID == buildTopicID {
				found = source.Anchor == "" && strings.Contains(source.Content, "importer (importer): compiled")
			}
		}
		if !found {
			t.Fatal("build-capabilities source missing or not anchor-free")
		}
		for _, c := range prepared.Citations {
			if c.TopicID == buildTopicID && c.SourcePinned {
				t.Fatal("generated build topic claimed a pinned documentation source")
			}
		}
		got := s.confirm(t.Context(), p.Token, "operator", true, allow)
		if got.Status != statusAvailable || got.ProviderEgress != egressSent || helper.calls != 1 {
			t.Fatalf("confirm = %s/%s egress=%s", got.Status, got.Reason, got.ProviderEgress)
		}
	})
	t.Run("without-importer", func(t *testing.T) {
		helper := &fakeHelper{}
		s := testService(t, true, map[string]bool{"importer": false}, &fakeCredential{data: []byte("test-secret")}, helper)
		p, got := s.prepareRequest(Request{Question: question}, s.build, "operator")
		if got.Status != statusUnsupported || p.Token != "" || !slices.Equal(got.MissingCapabilities, []string{"importer"}) ||
			!slices.Equal(citedTopics(got), []string{buildTopicID}) || len(got.Guidance) == 0 || helper.calls != 0 {
			t.Fatalf("result = %s/%s missing=%v sources=%v", got.Status, got.Reason, got.MissingCapabilities, citedTopics(got))
		}
	})
}

func TestBuildCapabilityQuestionPhrasings(t *testing.T) {
	for _, question := range []string{
		"Does this build have the NGINX importer?",
		"Are Brotli and Zstandard available in the current binary?",
		"Which optional features are compiled into this build?",
		"Does this binary support HTTP/3?",
	} {
		if !asksAboutBuildCapabilities(question) {
			t.Errorf("asksAboutBuildCapabilities(%q) = false", question)
		}
	}
	for _, question := range []string{
		"How do I build a binary with the NGINX importer?",
		"How do I build a binary that includes the NGINX importer?",
		"How can I compile a binary that supports ACME?",
		"How to build a binary that includes ACME?",
		"Does building the Admin Console automatically include Ask Jul?",
		"Does this build include a configuration file?",
		"How do I configure WAF in the current build?",
	} {
		if asksAboutBuildCapabilities(question) {
			t.Errorf("asksAboutBuildCapabilities(%q) = true", question)
		}
	}

	helper := &fakeHelper{result: helperResponse{
		Content: `{"answer":"The importer is compiled into this build.","citation_topic_ids":["build-capabilities"],"insufficient_evidence":false}`,
		Egress:  egressSent,
	}}
	s := testService(t, true, map[string]bool{"importer": true}, &fakeCredential{data: []byte("test-secret")}, helper)
	_, got := s.prepareRequest(Request{Question: "Does this build have the NGINX importer?"}, s.build, "operator")
	if got.Status != statusAvailable || !slices.Contains(citedTopics(got), buildTopicID) {
		t.Fatalf("alternate capability question = %s/%s sources=%v", got.Status, got.Reason, citedTopics(got))
	}
	_, got = s.prepareRequest(Request{Question: "How do I build a binary that includes the NGINX importer?"}, s.build, "operator")
	if got.Status != statusAvailable || slices.Contains(citedTopics(got), buildTopicID) {
		t.Fatalf("procedural build question = %s/%s sources=%v", got.Status, got.Reason, citedTopics(got))
	}
}

func TestDeclineRetiresPreparedToken(t *testing.T) {
	helper := &fakeHelper{}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
	p, prepared := s.prepareRequest(Request{Question: firstProxyQuestion}, s.build, "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared.Reason)
	}
	if got := s.confirm(t.Context(), p.Token, "someone-else", false, allow); got.Status != statusConsentRequired {
		t.Fatal(got.Status)
	}
	if got := s.confirm(t.Context(), p.Token, "operator", false, allow); got.Status != statusConsentRequired {
		t.Fatal(got.Status)
	}
	got := s.confirm(t.Context(), p.Token, "operator", true, allow)
	if got.Status != statusUnavailable || got.Reason != "preview_expired_or_unknown" || helper.calls != 0 {
		t.Fatalf("declined preview was confirmable: %s/%s calls=%d", got.Status, got.Reason, helper.calls)
	}
}

func TestDirtyAndCleanBuildCitationProvenance(t *testing.T) {
	s := testService(t, false, nil, nil, nil)
	topic := s.corpus.ordered[0]
	clean := s.corpus.citations([]corpusTopic{topic}, s.build)[0]
	dirtyBuild := s.build
	dirtyBuild.Dirty = true
	dirty := s.corpus.citations([]corpusTopic{topic}, dirtyBuild)[0]
	if !clean.SourcePinned || clean.Verified || dirty.SourcePinned || dirty.Verified {
		t.Fatalf("clean=%+v dirty=%+v", clean, dirty)
	}
}
