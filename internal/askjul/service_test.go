// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeCredential struct {
	calls int
	data  []byte
	err   error
}

func (f *fakeCredential) Read(context.Context) ([]byte, error) {
	f.calls++
	return append([]byte(nil), f.data...), f.err
}

type credentialFunc func(context.Context) ([]byte, error)

func (f credentialFunc) Read(ctx context.Context) ([]byte, error) { return f(ctx) }

func TestConfirmUsesApprovedBytesAndCitationsDespitePreviewEdits(t *testing.T) {
	helper := &fakeHelper{result: helperResponse{Content: `{"answer":"Grounded.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`}}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
	preview, prepared := s.Prepare("first-proxy", "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared)
	}
	approved, err := json.Marshal(preview.Payload)
	if err != nil {
		t.Fatal(err)
	}
	preview.Payload.Messages[1].Content = "changed after review"
	preview.Sources[0].TopicID = "changed"
	preview.Build.Capabilities["unexpected"] = true
	result := s.Confirm(t.Context(), preview.Token, "operator", true, allow)
	if result.Status != statusAvailable || helper.calls != 1 || !bytes.Equal(approved, helper.request.Payload) {
		t.Fatalf("confirmation did not use approved bytes and citations: %+v", result)
	}
	if result.Build.Capabilities["unexpected"] {
		t.Fatal("preview exposed mutable build facts")
	}
}

func TestConfirmRejectsSettingsChangedDuringCredentialRead(t *testing.T) {
	helper := &fakeHelper{}
	for _, changed := range []settings{{}, {
		Enabled: true, Endpoint: "https://new.example/v1/chat/completions",
		AllowedHost: "new.example", Model: "new-model", CredentialOwner: credentialOwnerDeploymentAdmin,
	}} {
		var s *service
		credential := credentialFunc(func(context.Context) ([]byte, error) {
			if err := s.reconfigure(changed, &fakeCredential{}, "new-settings"); err != nil {
				t.Fatal(err)
			}
			return []byte("old-credential"), nil
		})
		s = testService(t, true, nil, credential, helper)
		preview, prepared := s.Prepare("first-proxy", "operator")
		if prepared.Status != statusAvailable {
			t.Fatal(prepared)
		}
		result := s.Confirm(t.Context(), preview.Token, "operator", true, allow)
		if result.Reason != "settings_changed" || helper.calls != 0 {
			t.Fatalf("stale confirmation = %+v; helper calls = %d", result, helper.calls)
		}
	}
}

func TestConfirmBindsDispatchToSettingsGeneration(t *testing.T) {
	changed := settings{
		Enabled: true, Endpoint: "https://new.example/v1/chat/completions",
		AllowedHost: "new.example", Model: "new-model", CredentialOwner: credentialOwnerDeploymentAdmin,
	}
	t.Run("changed-during-final-reread", func(t *testing.T) {
		helper := &fakeHelper{}
		s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
		preview, _ := s.Prepare("first-proxy", "operator")
		result := s.confirmWithSettingsCheck(t.Context(), preview.Token, "operator", true, allow,
			func(context.Context, string) bool {
				if err := s.reconfigure(changed, &fakeCredential{}, "new-settings"); err != nil {
					t.Fatal(err)
				}
				return true
			})
		if result.Reason != "settings_changed" || result.ProviderEgress != egressNotSent || helper.calls != 0 {
			t.Fatalf("generation change at the send point = %+v; helper calls = %d", result, helper.calls)
		}
	})
	t.Run("changed-after-launch", func(t *testing.T) {
		helper := &cancelAwareHelper{entered: make(chan struct{})}
		s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
		preview, _ := s.Prepare("first-proxy", "operator")
		done := make(chan result, 1)
		go func() { done <- s.Confirm(context.Background(), preview.Token, "operator", true, allow) }()
		select {
		case <-helper.entered:
		case <-time.After(time.Second):
			t.Fatal("provider helper did not start")
		}
		if err := s.reconfigure(changed, &fakeCredential{}, "new-settings"); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-done:
			if result.Reason != "settings_changed" || result.ProviderEgress != egressUnknown {
				t.Fatalf("in-flight settings change = %+v", result)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("settings change did not cancel the in-flight dispatch")
		}
		s.mu.Lock()
		inflight := s.inflight
		s.mu.Unlock()
		if inflight != nil {
			t.Fatal("completed dispatch remained registered")
		}
	})
	t.Run("unchanged-reload-keeps-dispatch", func(t *testing.T) {
		helper := &blockingHelper{entered: make(chan struct{}), release: make(chan struct{})}
		s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
		s.mu.Lock()
		cfg, digest := s.settings, s.settingsDigest
		s.mu.Unlock()
		preview, _ := s.Prepare("first-proxy", "operator")
		done := make(chan result, 1)
		go func() { done <- s.Confirm(context.Background(), preview.Token, "operator", true, allow) }()
		<-helper.entered
		if err := s.reconfigure(cfg, &fakeCredential{data: []byte("secret")}, digest); err != nil {
			t.Fatal(err)
		}
		close(helper.release)
		if result := <-done; result.Status != statusAvailable || result.ProviderEgress != egressSent {
			t.Fatalf("unchanged settings reload cancelled dispatch: %+v", result)
		}
	})
}

func TestConfirmRechecksAuthorizationAfterFinalSettingsRead(t *testing.T) {
	helper := &fakeHelper{}
	s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
	preview, _ := s.Prepare("first-proxy", "operator")
	var revoked atomic.Bool
	authorize := func(context.Context, string) bool { return !revoked.Load() }
	result := s.confirmWithSettingsCheck(t.Context(), preview.Token, "operator", true, authorize,
		func(context.Context, string) bool {
			// Permission is revoked while the final settings read is pending.
			revoked.Store(true)
			return true
		})
	if result.Status != statusPermissionDenied || result.Reason != "ask_use_revoked" ||
		result.ProviderEgress != egressNotSent || helper.calls != 0 {
		t.Fatalf("revocation during final settings read = %+v; helper starts = %d", result, helper.calls)
	}
	s.mu.Lock()
	inflight := s.inflight
	s.mu.Unlock()
	if inflight != nil {
		t.Fatal("refused dispatch was registered")
	}
}

func TestConfirmRejectsProviderResponseEchoingCredential(t *testing.T) {
	const secret = "sk-deployment-canary-7f3a"
	for name, content := range map[string]string{
		"plain-answer":   `{"answer":"Your key is ` + secret + `.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`,
		"escaped-answer": `{"answer":"Your key is \u0073k-deployment-canary-7f3a.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`,
		"outside-answer": `{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false,"note":"` + secret + `"}`,
		"insufficient":   `{"answer":"` + secret + `","citation_topic_ids":["first-proxy"],"insufficient_evidence":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			helper := &fakeHelper{result: helperResponse{Content: content, Egress: egressSent}}
			s := testService(t, true, nil, &fakeCredential{data: []byte(secret)}, helper)
			preview, _ := s.Prepare("first-proxy", "operator")
			result := s.Confirm(t.Context(), preview.Token, "operator", true, allow)
			if result.Status != statusUnavailable || result.Reason != "provider_response_unsafe" ||
				result.Answer != "" || result.ProviderEgress != egressSent || helper.calls != 1 {
				t.Fatalf("credential echo result = %+v", result)
			}
			encoded, err := json.Marshal(result)
			if err != nil || bytes.Contains(encoded, []byte(secret)) || bytes.Contains(encoded, []byte("canary")) {
				t.Fatalf("returned JSON disclosed the credential: %s (%v)", encoded, err)
			}
		})
	}
}

func TestConfirmReportsUnknownEgressWhenHelperTimesOutAfterLaunch(t *testing.T) {
	helper := &cancelAwareHelper{entered: make(chan struct{})}
	s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
	preview, _ := s.Prepare("first-proxy", "operator")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-helper.entered
		cancel()
	}()
	result := s.Confirm(ctx, preview.Token, "operator", true, allow)
	if result.Status != statusUnavailable || result.Reason != "request_cancelled" || result.ProviderEgress != egressUnknown {
		t.Fatalf("cancelled launched helper = %+v, want provider_egress=unknown", result)
	}
	if encoded, err := json.Marshal(result); err != nil || !bytes.Contains(encoded, []byte(`"provider_egress":"unknown"`)) {
		t.Fatalf("encoded result = %s, %v", encoded, err)
	}
}

func TestConfirmDoesNotDispatchWhenCredentialReadOutlastsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	helper := &fakeHelper{}
	s := testService(t, true, nil, credentialFunc(func(context.Context) ([]byte, error) {
		cancel()
		return []byte("late-credential"), nil
	}), helper)
	preview, prepared := s.Prepare("first-proxy", "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared)
	}
	result := s.Confirm(ctx, preview.Token, "operator", true, allow)
	if result.Reason != "request_cancelled" || helper.calls != 0 {
		t.Fatalf("cancelled confirmation = %+v; helper calls = %d", result, helper.calls)
	}
}

type fakeHelper struct {
	calls   int
	request helperRequest
	result  helperResponse
}

func (f *fakeHelper) Run(_ context.Context, request helperRequest) helperResponse {
	f.calls++
	request.Credential = append([]byte(nil), request.Credential...)
	f.request = request
	return f.result
}

func TestAskJulPreviewAndConfirmedRequestUseOnlyCuratedPayload(t *testing.T) {
	credential := &fakeCredential{data: []byte("test-secret")}
	helper := &fakeHelper{result: helperResponse{Content: `{"answer":"Use the documented proxy setup.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`, Egress: egressSent}}
	s := testService(t, true, map[string]bool{"importer": false}, credential, helper)
	target := s.build

	p, status := s.prepare("first-proxy", target, "operator-1")
	if status.Status != statusAvailable || p.Token == "" || p.RequestBytes == 0 {
		t.Fatalf("preview = %+v, status = %+v", p, status)
	}
	if p.Destination != "https://api.openai.com/v1/chat/completions" ||
		p.CredentialOwner != "deployment-admin" || p.Model != "qualification-model" {
		t.Fatalf("preview omitted destination or credential owner: %+v", p)
	}
	if credential.calls != 0 || helper.calls != 0 {
		t.Fatal("preview read credentials or contacted the helper")
	}
	if len(p.Payload.Messages) != 2 || p.Payload.Messages[0].Role != "system" ||
		p.Payload.Messages[1].Role != "user" {
		t.Fatalf("unexpected provider payload shape: %+v", p.Payload.Messages)
	}
	var question providerQuestion
	if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &question); err != nil {
		t.Fatal(err)
	}
	if question.Question != "How do I start and validate a first reverse proxy?" ||
		len(question.Sources) != 2 {
		t.Fatalf("provider payload included an unexpected question or sources: %+v", question)
	}
	if p.RequestBytes > maxRequestBytes {
		t.Fatalf("preview payload is %d bytes; maximum %d", p.RequestBytes, maxRequestBytes)
	}

	result := s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return true })
	if result.Status != statusAvailable || result.Answer != "Use the documented proxy setup." ||
		result.ProviderEgress != egressSent || len(result.Citations) != 1 || result.Citations[0].TopicID != "first-proxy" {
		t.Fatalf("confirmed result = %+v", result)
	}
	if credential.calls != 1 || helper.calls != 1 {
		t.Fatalf("credential/helper calls = %d/%d, want one each", credential.calls, helper.calls)
	}
	if helper.request.Endpoint != p.Destination || helper.request.Model != p.Model ||
		string(helper.request.Credential) != "test-secret" {
		t.Fatalf("helper request lost destination/model/credential: %+v", helper.request)
	}
	wantPayload, err := json.Marshal(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if string(helper.request.Payload) != string(wantPayload) {
		t.Fatalf("helper payload differs from the exact previewed payload")
	}
	for _, forbidden := range []string{"operator-1", "deployment-admin", "test-secret", "Authorization"} {
		if bytes.Contains(helper.request.Payload, []byte(forbidden)) {
			t.Errorf("provider payload contains forbidden context %q", forbidden)
		}
	}
}

func TestAskJulContextIsValidatedAndSentOnlyForFollowUps(t *testing.T) {
	s := testService(t, true, map[string]bool{"importer": false}, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	context := Context{
		Turns: []Turn{{
			Question: "How do I start and validate a first reverse proxy?",
			Answer:   "Local guidance: Proxy to a backend",
			TopicIDs: []string{"first-proxy", "cli-check"},
		}},
		TopicIDs: []string{"first-proxy", "cli-check"},
	}

	t.Run("independent question omits old conversation", func(t *testing.T) {
		p, got := s.prepareRequest(Request{
			Question: "How do I configure retries for an upstream?",
			Context: Context{
				Turns:    context.Turns,
				TopicIDs: []string{"unknown-stale-topic"},
			},
		}, s.build, "operator")
		if got.Status != statusAvailable {
			t.Fatalf("status = %s/%s, want available", got.Status, got.Reason)
		}
		if len(p.Conversation) != 0 {
			t.Fatalf("independent preview included prior conversation: %+v", p.Conversation)
		}
		var question providerQuestion
		if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &question); err != nil {
			t.Fatal(err)
		}
		if len(question.Conversation) != 0 {
			t.Fatalf("independent question carried prior conversation: %+v", question.Conversation)
		}
	})

	t.Run("genuine follow-up retains reviewed conversation", func(t *testing.T) {
		p, got := s.prepareRequest(Request{Question: "How do I validate that?", Context: context}, s.build, "operator")
		if got.Status != statusAvailable {
			t.Fatalf("status = %s/%s, want available", got.Status, got.Reason)
		}
		if len(p.Conversation) != 1 || p.Conversation[0].Question != context.Turns[0].Question ||
			p.Conversation[0].Answer != context.Turns[0].Answer {
			t.Fatalf("follow-up preview = %+v, want the reviewed prior turn", p.Conversation)
		}
		var question providerQuestion
		if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &question); err != nil {
			t.Fatal(err)
		}
		if len(question.Conversation) != 1 || question.Conversation[0].Question != context.Turns[0].Question ||
			question.Conversation[0].Answer != context.Turns[0].Answer {
			t.Fatalf("follow-up conversation = %+v, want the reviewed prior turn", question.Conversation)
		}
	})
}

func TestAskJulDemonstrativeRouteFollowUpRetainsContextAndSources(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	prior := Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	p, got := s.prepareRequest(Request{
		Question: "Why does that route have priority?",
		Context:  Context{Turns: []Turn{prior}, TopicIDs: []string{"route-selection"}},
	}, s.build, "operator")
	if got.Status != statusAvailable {
		t.Fatalf("status = %s/%s, want available", got.Status, got.Reason)
	}
	if len(p.Conversation) != 1 || p.Conversation[0].Question != prior.Question {
		t.Fatalf("preview conversation = %+v, want the reviewed prior turn", p.Conversation)
	}
	hasRouteSource := false
	for _, topic := range citedTopics(got) {
		hasRouteSource = hasRouteSource || topic == "route-selection"
	}
	if !hasRouteSource {
		t.Fatalf("sources = %v, want route-selection", citedTopics(got))
	}
	var sent providerQuestion
	if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Conversation) != 1 || sent.Conversation[0].Question != prior.Question {
		t.Fatalf("provider conversation = %+v, want the reviewed prior turn", sent.Conversation)
	}
}

// Each follow-up must ask for clarification in a fresh session and carry the
// reviewed turn into the preview and payload in an ongoing one; each
// standalone control must reach retrieval and carry no prior turn.
func TestAskJulReferenceDecisionReachesPreviewAndPayload(t *testing.T) {
	prior := Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	tests := []struct {
		question    string
		wantCarry   bool
		wantPreview bool // the row must reach the preview and payload
	}{
		{question: "How can I tell if that route is checked before a prefix match?", wantCarry: true},
		{question: "How do I configure that route for HTTPS traffic?", wantCarry: true},
		{question: "How do I configure that upstream with health checks enabled?", wantCarry: true},
		{question: "Is it configured to accept gRPC?", wantCarry: true},
		{question: "Is it set to cache redirects?", wantCarry: true},
		{question: "Can I use the same upstream for WebSocket traffic?", wantCarry: true},
		{question: "Can I use the same upstream and enable retries?", wantCarry: true},
		{question: "Can I use the same upstream as before?", wantCarry: true},
		{question: "How do I validate that", wantCarry: true},
		{question: "How do I validate that.", wantCarry: true},
		{question: "How do I validate that?", wantCarry: true},
		{question: "How do I verify that retries are enabled?", wantCarry: false},
		{question: "How do I check that gRPC is enabled?", wantCarry: false},
		{question: "How do I confirm that WASM is enabled?", wantCarry: false},
		{question: "How can I be sure that TLS is enabled?", wantCarry: false},
		{question: "How do I check that HTTP/3 is enabled?", wantCarry: false},
		{question: "Is it possible to validate a configuration?", wantCarry: false},
		{question: "Can two routes use the same port?", wantCarry: false},
		{question: "How do I check that requests with a trailing slash are redirected?", wantCarry: false},
		// The word after "to" is never the clause's finite verb.
		{question: "How do I configure that route to have a 5s timeout?", wantCarry: true, wantPreview: true},
		{question: "How do I configure that upstream to be used as a fallback?", wantCarry: true, wantPreview: true},
		{question: "How do I check that requests to the upstream are retried?", wantCarry: false, wantPreview: true},
		// A finite verb agrees with its subject's head, across a phrase.
		{question: "How can I confirm that requests with a trailing slash reach the upstream?", wantCarry: false, wantPreview: true},
		{question: "Can I make that route match the upstream?", wantCarry: true, wantPreview: true},
		// "and" joins nouns within a phrase or clause, but a predicate ends it.
		{question: "Can I use the same upstream for WebSocket and enable retries?", wantCarry: true, wantPreview: true},
		{question: "Can I use the same port for HTTP and HTTPS?", wantCarry: false},
		{question: "How do I check that gRPC and WASM are enabled?", wantCarry: false, wantPreview: true},
	}
	available := map[bool]int{}
	for _, tt := range tests {
		t.Run(tt.question, func(t *testing.T) {
			fresh := testService(t, false, nil, nil, nil)
			if _, first := fresh.prepareRequest(Request{Question: tt.question}, fresh.build, "operator"); (first.Status == statusClarification) != tt.wantCarry {
				t.Fatalf("fresh status = %s/%s, want clarification=%t", first.Status, first.Reason, tt.wantCarry)
			}
			s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
			p, got := s.prepareRequest(Request{
				Question: tt.question,
				Context:  Context{Turns: []Turn{prior}, TopicIDs: []string{"route-selection"}},
			}, s.build, "operator")
			if got.Status == statusClarification {
				t.Fatalf("ongoing session requested clarification: %s", got.Reason)
			}
			if got.Status != statusAvailable {
				if tt.wantPreview {
					t.Fatalf("status = %s/%s, want a preview to check the carried turns", got.Status, got.Reason)
				}
				if len(p.Conversation) != 0 || len(p.Payload.Messages) != 0 {
					t.Fatalf("no preview expected for %s/%s, got %+v", got.Status, got.Reason, p)
				}
				return
			}
			available[tt.wantCarry]++
			var sent providerQuestion
			if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &sent); err != nil {
				t.Fatal(err)
			}
			if tt.wantCarry {
				if len(p.Conversation) != 1 || p.Conversation[0].Question != prior.Question ||
					len(sent.Conversation) != 1 || sent.Conversation[0].Question != prior.Question {
					t.Fatalf("preview=%+v sent=%+v, want the reviewed prior turn", p.Conversation, sent.Conversation)
				}
			} else if len(p.Conversation) != 0 || len(sent.Conversation) != 0 {
				t.Fatalf("preview=%+v sent=%+v, want no carried turns", p.Conversation, sent.Conversation)
			}
		})
	}
	if available[true] == 0 || available[false] == 0 {
		t.Fatalf("previews reached: follow-ups=%d standalone=%d, want both exercised", available[true], available[false])
	}
}

func TestAskJulDoesNotCallHelperWithoutConsentOrCurrentPermission(t *testing.T) {
	credential := &fakeCredential{data: []byte("test-secret")}
	helper := &fakeHelper{result: helperResponse{Content: `{"answer":"A","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`, Egress: egressSent}}
	s := testService(t, true, nil, credential, helper)
	p, status := s.prepare("first-proxy", s.build, "operator-1")
	if status.Status != statusAvailable {
		t.Fatalf("preview: %+v", status)
	}

	notConfirmed := s.confirm(context.Background(), p.Token, "operator-1", false, func(context.Context, string) bool { return true })
	if notConfirmed.Status != statusConsentRequired || helper.calls != 0 || credential.calls != 0 {
		t.Fatalf("unconfirmed request was sent: result=%+v helper=%d credential=%d", notConfirmed, helper.calls, credential.calls)
	}
	denied := s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return false })
	if denied.Status != statusPermissionDenied || helper.calls != 0 || credential.calls != 0 {
		t.Fatalf("unauthorized request was sent: result=%+v helper=%d credential=%d", denied, helper.calls, credential.calls)
	}
}

func TestAskJulRejectsMismatchedTargetAndUnsupportedBuild(t *testing.T) {
	credential := &fakeCredential{data: []byte("test-secret")}
	helper := &fakeHelper{}
	s := testService(t, true, map[string]bool{"importer": false}, credential, helper)

	mismatch := s.build
	mismatch.Version = "other-release"
	_, result := s.prepare("first-proxy", mismatch, "operator-1")
	if result.Status != statusInsufficient || result.Reason != "target_build_mismatch" {
		t.Fatalf("mismatched target: %+v", result)
	}
	_, result = s.prepare("nginx-importer", s.build, "operator-1")
	if result.Status != statusUnsupported || result.Reason != "required_capability_not_compiled" {
		t.Fatalf("unsupported question: %+v", result)
	}
	_, result = s.prepare("free text supplied by caller", s.build, "operator-1")
	if result.Status != statusInsufficient || result.Reason != "question_not_curated" {
		t.Fatalf("unrecognized question: %+v", result)
	}
	if helper.calls != 0 || credential.calls != 0 {
		t.Fatal("preflight failure called provider or read credentials")
	}
}

func TestAskJulRejectsOversizedSerializedRequestWithoutTruncation(t *testing.T) {
	helper := &fakeHelper{}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
	topic := s.corpus.topics["first-proxy"]
	topic.Content = "proxy " + strings.Repeat("\x01", 10_000)
	sum := sha256.Sum256([]byte(topic.Content))
	topic.SHA256 = hex.EncodeToString(sum[:])
	s.corpus.topics[topic.ID] = topic

	_, result := s.prepare("first-proxy", s.build, "operator-1")
	if result.Status != statusInsufficient || result.Reason != "request_too_large" || helper.calls != 0 {
		t.Fatalf("oversized request was truncated or sent: result=%+v helper=%d", result, helper.calls)
	}
}

func TestAskJulRejectsMalformedAnswersAndReportsInsufficientEvidence(t *testing.T) {
	tests := []struct {
		name       string
		content    string
		wantStatus resultStatus
		wantReason string
	}{
		{name: "malformed", content: "not-json", wantStatus: statusInsufficient, wantReason: "provider_response_invalid"},
		{name: "unknown-citation", content: `{"answer":"A","citation_topic_ids":["not-retrieved"],"insufficient_evidence":false}`, wantStatus: statusInsufficient, wantReason: "provider_citations_invalid"},
		{name: "insufficient", content: `{"answer":"The supplied documentation is insufficient.","citation_topic_ids":["first-proxy"],"insufficient_evidence":true}`, wantStatus: statusInsufficient, wantReason: "provider_reported_insufficient_evidence"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			helper := &fakeHelper{result: helperResponse{Content: tt.content, Egress: egressSent}}
			s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
			p, status := s.prepare("first-proxy", s.build, "operator-1")
			if status.Status != statusAvailable {
				t.Fatalf("prepare: %+v", status)
			}
			result := s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return true })
			if result.Status != tt.wantStatus || result.Reason != tt.wantReason || result.ProviderEgress != egressSent {
				t.Fatalf("result = %+v, want status=%s reason=%s provider_egress=sent", result, tt.wantStatus, tt.wantReason)
			}
		})
	}
}

func TestAskJulDisabledAndCredentialFailuresStayExplicit(t *testing.T) {
	credential := &fakeCredential{err: errCredentialMissing}
	helper := &fakeHelper{}
	s := testService(t, false, nil, credential, helper)
	_, result := s.prepare("first-proxy", s.build, "operator-1")
	if result.Status != statusDisabled || result.Reason != "feature_disabled" {
		t.Fatalf("disabled status: %+v", result)
	}

	s = testService(t, true, nil, credential, helper)
	p, _ := s.prepare("first-proxy", s.build, "operator-1")
	result = s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return true })
	if result.Status != statusUnavailable || result.Reason != "credential_missing" ||
		helper.calls != 0 {
		t.Fatalf("missing credential status: %+v helper calls=%d", result, helper.calls)
	}
}

func TestAskJulUsesOneGlobalProviderSlotAndFiveStartsPerMinute(t *testing.T) {
	credential := &fakeCredential{data: []byte("test-secret")}
	helper := &fakeHelper{result: helperResponse{Content: `{"answer":"A","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`, Egress: egressSent}}
	s := testService(t, true, nil, credential, helper)
	now := time.Now()
	s.now = func() time.Time { return now }

	for range maxStartsPerMinute {
		p, result := s.prepare("first-proxy", s.build, "operator-1")
		if result.Status != statusAvailable {
			t.Fatalf("prepare: %+v", result)
		}
		result = s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return true })
		if result.Status != statusAvailable {
			t.Fatalf("start %d: %+v", helper.calls, result)
		}
	}
	p, _ := s.prepare("first-proxy", s.build, "operator-1")
	result := s.confirm(context.Background(), p.Token, "operator-1", true, func(context.Context, string) bool { return true })
	if result.Status != statusRateLimited || helper.calls != maxStartsPerMinute {
		t.Fatalf("sixth start = %+v, provider calls=%d", result, helper.calls)
	}
}

func TestPublicServiceWrappersAndConstructionValidation(t *testing.T) {
	s, err := NewService(Settings{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.BuildInfo().Product != "Jul.IA" {
		t.Fatalf("service build identity = %+v", s.BuildInfo())
	}
	_, result := s.Prepare("first-proxy", "operator")
	if result.Status != statusDisabled || result.Reason != "feature_disabled" {
		t.Fatalf("disabled public prepare = %+v", result)
	}
	result = s.Confirm(context.Background(), "", "operator", false, nil)
	if result.Status != statusConsentRequired {
		t.Fatalf("public confirm = %+v", result)
	}
	if _, err := NewService(Settings{Enabled: true}, nil, nil); err == nil {
		t.Fatal("enabled service accepted missing provider dependencies")
	}
	for _, cfg := range []settings{
		{Enabled: true, Endpoint: "https://api.openai.com/v1/chat/completions", AllowedHost: "api.openai.com", Model: "m", CredentialOwner: "other"},
		{Enabled: true, Endpoint: "https://api.openai.com/v1/chat/completions", AllowedHost: "api.openai.com", CredentialOwner: "deployment-admin"},
		{Enabled: true, Endpoint: "https://api.openai.com/v1/chat/completions", AllowedHost: "api.openai.com", Model: strings.Repeat("m", 129), CredentialOwner: "deployment-admin"},
	} {
		if err := validateSettings(cfg); err == nil {
			t.Fatalf("invalid settings accepted: %+v", cfg)
		}
	}
}

func TestPrepareRejectsIdentityCapabilitiesAndServiceLimits(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{}, &fakeHelper{})
	originalBuild := s.build
	originalQuestion, ok := s.corpus.question("first-proxy")
	if !ok {
		t.Fatal("first-proxy question missing")
	}
	s.build.Version = "unknown"
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Reason != "target_build_mismatch" {
		t.Fatalf("unusable identity = %+v", result)
	}
	s.build = originalBuild

	topic := s.corpus.topics["first-proxy"]
	topic.Capabilities = []string{"not-compiled"}
	s.corpus.topics[topic.ID] = topic
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Status != statusUnsupported {
		t.Fatalf("topic capability result = %+v", result)
	}
	topic.Capabilities = nil
	s.corpus.topics[topic.ID] = topic

	if _, result := s.prepare("first-proxy", s.build, ""); result.Reason != "principal_missing" {
		t.Fatalf("missing principal result = %+v", result)
	}
	s.settings.Endpoint = "http://invalid.example"
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Reason != "destination_refused" {
		t.Fatalf("invalid provider destination = %+v", result)
	}
	s.settings.Endpoint = "https://api.openai.com/v1/chat/completions"

	s.corpus.questions["first-proxy"] = curatedQuestion{
		ID: "first-proxy", Text: "No known matching source", Topics: []string{"first-proxy"}, Keywords: []string{"never-matches"},
	}
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Reason != "matching_sources_unavailable" {
		t.Fatalf("no matching sources = %+v", result)
	}
	if err := s.reconfigure(s.settings, s.credentials, "changed"); err != nil {
		t.Fatal(err)
	}
	s.corpus.questions["first-proxy"] = originalQuestion
	s.now = func() time.Time {
		if err := s.reconfigure(s.settings, s.credentials, "changed-again"); err != nil {
			t.Errorf("reconfigure: %v", err)
		}
		return time.Now()
	}
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Reason != "settings_changed" {
		t.Fatalf("concurrent settings change = %+v", result)
	}
}

func TestPrepareBoundsPendingPreviewCountAndPrunesExpiredEntries(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{}, &fakeHelper{})
	now := time.Now()
	s.now = func() time.Time { return now }
	for i := 0; i < 64; i++ {
		if _, result := s.prepare("first-proxy", s.build, "operator"); result.Status != statusAvailable {
			t.Fatalf("preview %d: %+v", i, result)
		}
	}
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Status != statusBusy || result.Reason != "preview_limit_reached" {
		t.Fatalf("preview cap result = %+v", result)
	}
	now = now.Add(previewLifetime)
	if _, result := s.prepare("first-proxy", s.build, "operator"); result.Status != statusAvailable {
		t.Fatalf("expired previews were not pruned: %+v", result)
	}
}

func TestBuildComparisonAndStartPruning(t *testing.T) {
	build := testBuildIdentity()
	if !sameBuild(build, build) {
		t.Fatal("identical build identities differ")
	}
	mutations := []func(*buildIdentity){
		func(b *buildIdentity) { b.Product = "different" },
		func(b *buildIdentity) { b.Version = "different" },
		func(b *buildIdentity) { b.Commit = "different" },
		func(b *buildIdentity) { b.Dirty = true },
		func(b *buildIdentity) { b.OS = "different" },
		func(b *buildIdentity) { b.Arch = "different" },
		func(b *buildIdentity) { b.ManifestDigest = "different" },
		func(b *buildIdentity) { b.Capabilities["importer"] = false },
		func(b *buildIdentity) { delete(b.Capabilities, "importer") },
	}
	for i, mutate := range mutations {
		other := testBuildIdentity()
		mutate(&other)
		if sameBuild(build, other) {
			t.Errorf("build mutation %d was ignored", i)
		}
	}

	s := testService(t, false, nil, nil, nil)
	now := time.Now()
	s.global = []time.Time{now.Add(-time.Minute), now}
	s.starts = map[string][]time.Time{
		"expired": {now.Add(-time.Minute)},
		"active":  {now.Add(-time.Minute), now},
	}
	s.pruneStartsLocked(now)
	if len(s.global) != 1 || len(s.starts) != 1 || len(s.starts["active"]) != 1 {
		t.Fatalf("start pruning left stale data: global=%v starts=%v", s.global, s.starts)
	}
	if _, ok := s.starts["expired"]; ok {
		t.Fatal("empty principal start history was not removed")
	}
}

func TestConfirmRejectsUnknownExpiredChangedAndDisabledPreviews(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name   string
		change func(*service, preview)
		reason string
		status resultStatus
	}{
		{name: "unknown", change: func(*service, preview) {}, reason: "preview_expired_or_unknown", status: statusUnavailable},
		{name: "expired", change: func(s *service, _ preview) { s.now = func() time.Time { return now.Add(previewLifetime) } }, reason: "preview_expired", status: statusUnavailable},
		{name: "changed", change: func(s *service, _ preview) { _ = s.reconfigure(s.settings, s.credentials, "changed") }, reason: "settings_changed", status: statusUnavailable},
		{name: "disabled", change: func(s *service, _ preview) { s.settings.Enabled = false }, reason: "feature_disabled", status: statusDisabled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			helper := &fakeHelper{}
			s := testService(t, true, nil, &fakeCredential{}, helper)
			s.now = func() time.Time { return now }
			p, status := s.prepare("first-proxy", s.build, "operator")
			if status.Status != statusAvailable && tt.name != "unknown" {
				t.Fatalf("prepare: %+v", status)
			}
			tt.change(s, p)
			token := p.Token
			if tt.name == "unknown" {
				token = "unknown"
			}
			result := s.confirm(context.Background(), token, "operator", true, func(context.Context, string) bool { return true })
			if result.Status != tt.status || result.Reason != tt.reason || helper.calls != 0 {
				t.Fatalf("confirm = %+v, helper calls=%d", result, helper.calls)
			}
		})
	}
}

func TestConfirmRejectsPreviewOwnedByAnotherPrincipal(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{}, &fakeHelper{})
	p, _ := s.prepare("first-proxy", s.build, "operator-one")
	result := s.confirm(context.Background(), p.Token, "operator-two", true, allow)
	if result.Status != statusUnavailable || result.Reason != "preview_expired_or_unknown" {
		t.Fatalf("cross-principal confirmation = %+v", result)
	}
}

func TestConfirmRejectsCredentialAndAuthorizationFailures(t *testing.T) {
	tests := []struct {
		name            string
		credential      *fakeCredential
		authorize       func(context.Context, string) bool
		wantStatus      resultStatus
		wantReason      string
		wantHelperCalls int
	}{
		{name: "missing", credential: &fakeCredential{err: errCredentialMissing}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_missing"},
		{name: "unavailable", credential: &fakeCredential{err: errors.New("secret source failure")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_unavailable"},
		{name: "empty", credential: &fakeCredential{}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "oversized", credential: &fakeCredential{data: []byte(strings.Repeat("x", 8<<10+1))}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "invalid-utf8", credential: &fakeCredential{data: []byte{0xff}}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "trailing-space", credential: &fakeCredential{data: []byte("sk-token ")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "trailing-tab", credential: &fakeCredential{data: []byte("sk-token\t")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "leading-space", credential: &fakeCredential{data: []byte(" sk-token")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "inner-space", credential: &fakeCredential{data: []byte("sk token")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "control", credential: &fakeCredential{data: []byte("sk-token\x7f")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "non-ascii", credential: &fakeCredential{data: []byte("sk-tokén")}, authorize: allow, wantStatus: statusUnavailable, wantReason: "credential_invalid"},
		{name: "revoked-before-read", credential: &fakeCredential{data: []byte("secret")}, authorize: func(context.Context, string) bool { return false }, wantStatus: statusPermissionDenied, wantReason: "ask_use_not_granted"},
		{name: "revoked-after-read", credential: &fakeCredential{data: []byte("secret")}, authorize: func() func(context.Context, string) bool {
			calls := 0
			return func(context.Context, string) bool { calls++; return calls < 2 }
		}(), wantStatus: statusPermissionDenied, wantReason: "ask_use_revoked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			helper := &fakeHelper{}
			s := testService(t, true, nil, tt.credential, helper)
			p, _ := s.prepare("first-proxy", s.build, "operator")
			result := s.confirm(context.Background(), p.Token, "operator", true, tt.authorize)
			if result.Status != tt.wantStatus || result.Reason != tt.wantReason || helper.calls != tt.wantHelperCalls ||
				result.ProviderEgress != egressNotSent {
				t.Fatalf("confirm = %+v, helper calls=%d", result, helper.calls)
			}
		})
	}
	if got := testService(t, true, nil, &fakeCredential{}, &fakeHelper{}).confirm(context.Background(), "x", "operator", true, nil); got.Reason != "ask_use_not_granted" {
		t.Fatalf("missing authorizer result = %+v", got)
	}
}

func TestConfirmReturnsBusyWhileAnotherProviderCallIsActive(t *testing.T) {
	helper := &blockingHelper{entered: make(chan struct{}), release: make(chan struct{})}
	s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
	first, _ := s.prepare("first-proxy", s.build, "operator-one")
	second, _ := s.prepare("first-proxy", s.build, "operator-two")
	firstDone := make(chan result, 1)
	go func() {
		firstDone <- s.confirm(context.Background(), first.Token, "operator-one", true, allow)
	}()
	select {
	case <-helper.entered:
	case <-time.After(time.Second):
		t.Fatal("provider call did not start")
	}
	result := s.confirm(context.Background(), second.Token, "operator-two", true, allow)
	if result.Status != statusBusy || result.Reason != "provider_busy" {
		t.Fatalf("concurrent confirmation = %+v", result)
	}
	close(helper.release)
	select {
	case result := <-firstDone:
		if result.Status != statusAvailable {
			t.Fatalf("first confirmation = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("first provider call did not finish")
	}
}

func TestConfirmAuthorizationRevocationCancelsActiveHelper(t *testing.T) {
	helper := &cancelAwareHelper{entered: make(chan struct{})}
	s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, helper)
	p, _ := s.prepare("first-proxy", s.build, "operator")
	var mu sync.Mutex
	authorizationCalls := 0
	authorize := func(context.Context, string) bool {
		mu.Lock()
		defer mu.Unlock()
		authorizationCalls++
		// Calls 1-4 precede launch; the fifth comes from the in-flight watcher.
		return authorizationCalls < 5
	}
	done := make(chan result, 1)
	go func() { done <- s.confirm(context.Background(), p.Token, "operator", true, authorize) }()
	select {
	case <-helper.entered:
	case <-time.After(time.Second):
		select {
		case result := <-done:
			t.Fatalf("provider helper did not start; confirmation returned %+v", result)
		default:
			t.Fatal("provider helper did not start")
		}
	}
	select {
	case result := <-done:
		if result.Status != statusPermissionDenied || result.Reason != "ask_use_revoked" {
			t.Fatalf("revoked confirmation = %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("authorization revocation did not cancel helper")
	}
}

func allow(context.Context, string) bool { return true }

type blockingHelper struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *blockingHelper) Run(ctx context.Context, _ helperRequest) helperResponse {
	h.once.Do(func() { close(h.entered) })
	select {
	case <-h.release:
		return helperResponse{Content: `{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`, Egress: egressSent}
	case <-ctx.Done():
		return helperResponse{Reason: "request_cancelled", Egress: egressUnknown}
	}
}

type cancelAwareHelper struct{ entered chan struct{} }

func (h *cancelAwareHelper) Run(ctx context.Context, _ helperRequest) helperResponse {
	close(h.entered)
	<-ctx.Done()
	return helperResponse{Reason: "request_cancelled", Egress: egressUnknown}
}

func testService(t *testing.T, enabled bool, overrides map[string]bool, credential CredentialSource, helper HelperRunner) *service {
	t.Helper()
	caps := map[string]bool{"importer": true}
	for key, value := range overrides {
		caps[key] = value
	}
	s, err := newService(buildIdentity{
		Product:      "Jul.IA",
		Version:      "test-version",
		Commit:       "0123456789abcdef0123456789abcdef01234567",
		OS:           "linux",
		Arch:         "amd64",
		Capabilities: caps,
	}, settings{
		Enabled:         enabled,
		Endpoint:        "https://api.openai.com/v1/chat/completions",
		Model:           "qualification-model",
		AllowedHost:     "api.openai.com",
		CredentialOwner: "deployment-admin",
	}, credential, helper)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
