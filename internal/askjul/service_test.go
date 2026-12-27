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
	"reflect"
	"slices"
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

func TestAskJulFindingContextIsBoundedAndProviderReviewed(t *testing.T) {
	finding := FindingContext{
		Schema: "jul.diagnosis.v1", Code: "route.unexpected_selection",
		Conclusion: "likely", Freshness: "current",
		Evidence: []FindingEvidence{
			{Kind: "simulated", SourceID: "router.explain", FactCode: "route_selection"},
			{Kind: "observed", SourceID: "access_log.tail", FactCode: "response_outcome"},
		},
	}
	credential := &fakeCredential{data: []byte("test-secret")}
	helper := &fakeHelper{}
	s := testService(t, true, nil, credential, helper)
	preview, prepared := s.prepareRequest(Request{
		Question:       "Why did this request select an unexpected route?",
		FindingContext: &finding,
	}, s.build, "operator")
	if prepared.Status != statusAvailable || preview.Token == "" {
		t.Fatalf("prepared result = %+v, preview = %+v", prepared, preview)
	}
	var payload providerQuestion
	if err := json.Unmarshal([]byte(preview.Payload.Messages[1].Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.FindingContext == nil || !reflect.DeepEqual(*payload.FindingContext, finding) {
		t.Fatalf("provider finding projection = %+v, want %+v", payload.FindingContext, finding)
	}
	raw := []byte(preview.Payload.Messages[1].Content)
	rawFinding, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, rawFinding) {
		t.Fatal("provider payload did not contain exactly the bounded finding projection")
	}
	if err := finding.Validate(); err != nil {
		t.Fatalf("invalid finding: %v", err)
	}
	if credential.calls != 0 || helper.calls != 0 {
		t.Fatal("preparing the reviewed finding read credentials or contacted the provider")
	}

	for name, invalid := range map[string]FindingContext{
		"stale": func() FindingContext {
			copy := finding
			copy.Freshness = "stale"
			return copy
		}(),
		"unknown evidence": func() FindingContext {
			copy := finding
			copy.Evidence = []FindingEvidence{{Kind: "observed", SourceID: "access_log.tail", FactCode: "private_path"}}
			return copy
		}(),
		"too many evidence entries": func() FindingContext {
			copy := finding
			copy.Evidence = make([]FindingEvidence, 9)
			return copy
		}(),
	} {
		_, refused := s.prepareRequest(Request{Question: "How do I fix this?", FindingContext: &invalid}, s.build, "operator")
		if refused.Status != statusInputRefused || refused.ProviderEgress != egressNotSent {
			t.Errorf("%s finding result = %+v", name, refused)
		}
	}
	if credential.calls != 0 || helper.calls != 0 {
		t.Fatal("invalid finding reached credential or provider handling")
	}
	for _, tc := range []struct {
		name    string
		finding FindingContext
		want    string
	}{
		{"valid", finding, ""},
		{"stale", FindingContext{Schema: finding.Schema, Code: finding.Code, Conclusion: finding.Conclusion, Freshness: "stale"}, "finding_stale"},
		{"invalid code", FindingContext{Schema: finding.Schema, Code: "private", Conclusion: finding.Conclusion, Freshness: "current"}, "finding_invalid"},
		{"invalid kind", FindingContext{Schema: finding.Schema, Code: finding.Code, Conclusion: finding.Conclusion, Freshness: "current", Evidence: []FindingEvidence{{Kind: "private"}}}, "finding_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.finding.Validate()
			if (err == nil && tc.want != "") || (err != nil && err.Error() != tc.want) {
				t.Fatalf("Validate() = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAskJulProviderOffKeepsFindingLocal(t *testing.T) {
	finding := FindingContext{
		Schema: "jul.diagnosis.v1", Code: "cache.bypass_observed",
		Conclusion: "likely", Freshness: "current",
		Evidence: []FindingEvidence{{Kind: "observed", SourceID: "cache.decisions", FactCode: "cache_decision"}},
	}
	s := testService(t, false, nil, nil, nil)
	_, result := s.prepareRequest(Request{
		Question:       "What does this cache finding mean?",
		FindingContext: &finding,
	}, s.build, "operator")
	if result.Status != statusDisabled || result.ProviderEgress != egressNotSent {
		t.Fatalf("provider-off result = %+v", result)
	}
}

func TestAskJulFindingGroundsFirstFollowUp(t *testing.T) {
	for _, tc := range []struct {
		code, conclusion, topic, localCheck string
	}{
		{"route.unexpected_selection", "likely", "route-selection", "Compare the selected route"},
		{"cache.bypass_observed", "observed", "cache-observed-decisions", "Review the cache decision"},
		{"upstream.error_observed", "observed", "route-selection", "Check the upstream attempt"},
		{"cache.stored_observed", "observed", "cache-observed-decisions", "Review the observed cache decision"},
		{"cache.disabled", "unknown", "cache-observed-decisions", "Check whether caching"},
		{"evidence.ambiguous", "unknown", "diagnose-first-use", "Review the finding's limitations"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			finding := FindingContext{
				Schema: "jul.diagnosis.v1", Code: tc.code,
				Conclusion: tc.conclusion, Freshness: "current",
			}
			req := Request{Question: "What should I check next?", FindingContext: &finding}
			local := testService(t, false, nil, nil, nil)
			_, got := local.prepareRequest(req, local.build, "operator")
			if got.Status != statusDisabled || got.ProviderEgress != egressNotSent ||
				!strings.Contains(got.Answer, tc.localCheck) || !strings.Contains(got.Answer, tc.conclusion) ||
				!slices.Contains(citedTopics(got), tc.topic) {
				t.Fatalf("local result = %+v", got)
			}
			provider := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, &fakeHelper{})
			preview, prepared := provider.prepareRequest(req, provider.build, "operator")
			if prepared.Status != statusAvailable || preview.Token == "" ||
				!strings.Contains(preview.Payload.Messages[0].Content, "categorical finding_context") ||
				!slices.Contains(citedTopics(prepared), tc.topic) {
				t.Fatalf("provider preview = %+v, result = %+v", preview, prepared)
			}
		})
	}
}

func TestAskJulPacingFollowUpUsesRefusalTier(t *testing.T) {
	for _, test := range []struct{ fact, nextCheck string }{
		{"pacing_parent_refusal", "Check the shared directional parent budget"},
		{"pacing_child_refusal", "Check the route's named child binding"},
	} {
		t.Run(test.fact, func(t *testing.T) {
			req := Request{Question: "What should I check next?", FindingContext: &FindingContext{
				Schema: "jul.diagnosis.v1", Code: "traffic.decision_observed", Conclusion: "observed", Freshness: "current",
				Evidence: []FindingEvidence{{Kind: "observed", SourceID: "access_log.tail", FactCode: test.fact}},
			}, FindingBinding: &FindingBinding{Target: FindingTarget{BootID: "private-boot"}}}
			local := testService(t, false, nil, nil, nil)
			_, got := local.prepareRequest(req, local.build, "operator")
			if got.Status != statusDisabled || !strings.Contains(got.Answer, test.nextCheck) {
				t.Fatalf("local pacing answer = %+v", got)
			}
			provider := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, &fakeHelper{})
			preview, candidate := provider.prepareRequest(req, provider.build, "operator")
			if candidate.Status != statusAvailable ||
				!slices.Contains(citedTopics(candidate), "download-named-pool-setup") ||
				!slices.Contains(citedTopics(candidate), "upload-named-pool-setup") {
				t.Fatalf("provider lacks pacing sources: %+v", candidate)
			}
			var found bool
			for _, message := range preview.Payload.Messages {
				found = found || strings.Contains(message.Content, test.fact)
				if strings.Contains(message.Content, "private-boot") {
					t.Fatal("private finding binding escaped into the provider payload")
				}
			}
			if !found {
				t.Fatal("provider payload lost its categorical pacing tier")
			}
		})
	}
}

func TestAskJulFindingBindingIsPrivateAndPrincipalScoped(t *testing.T) {
	s := testService(t, true, nil, &fakeCredential{data: []byte("secret")}, &fakeHelper{})
	runtime := &Runtime{service: s}
	finding := &FindingContext{Schema: "jul.diagnosis.v1", Code: "evidence.ambiguous", Conclusion: "unknown", Freshness: "current",
		Evidence: []FindingEvidence{{Kind: "unavailable", SourceID: "cache.decisions", FactCode: "unavailable"}}}
	binding := &FindingBinding{Question: "cache", AuthGeneration: "private-generation", Target: FindingTarget{BootID: "private-boot"}}
	preview, result := s.prepareRequest(Request{Question: "What should I check next?", FindingContext: finding, FindingBinding: binding}, s.build, "operator")
	if result.Status != statusAvailable || !slices.Contains(citedTopics(result), "cache-observed-decisions") {
		t.Fatalf("cache evidence follow-up: %+v", result)
	}
	if runtime.FindingBinding(preview.Token, "other") != nil || runtime.FindingBinding("unknown", "operator") != nil {
		t.Fatal("binding exposed to another principal or unknown token")
	}
	got := runtime.FindingBinding(preview.Token, "operator")
	if got == nil || got.Target.BootID != "private-boot" {
		t.Fatalf("missing private binding: %+v", got)
	}
	got.Target.BootID = "changed"
	if runtime.FindingBinding(preview.Token, "operator").Target.BootID != "private-boot" {
		t.Fatal("caller mutated the pending binding")
	}
	for _, message := range preview.Payload.Messages {
		if strings.Contains(message.Content, "private-boot") || strings.Contains(message.Content, "private-generation") {
			t.Fatal("private binding leaked into provider payload")
		}
	}
}

func TestAskJulFindingDoesNotOverrideUnrelatedQuestion(t *testing.T) {
	finding := FindingContext{Schema: "jul.diagnosis.v1", Code: "cache.bypass_observed", Conclusion: "observed", Freshness: "current"}
	s := testService(t, false, nil, nil, nil)
	_, result := s.prepareRequest(Request{
		Question: "How do I configure TLS certificates?", FindingContext: &finding,
	}, s.build, "operator")
	_, without := s.prepareRequest(Request{Question: "How do I configure TLS certificates?"}, s.build, "operator")
	if result.Status != without.Status || !slices.Equal(citedTopics(result), citedTopics(without)) {
		t.Fatalf("unrelated question was overridden: %+v", result)
	}
}

func TestAskJulFindingDoesNotOverrideConversationReferent(t *testing.T) {
	finding := FindingContext{Schema: "jul.diagnosis.v1", Code: "cache.bypass_observed", Conclusion: "observed", Freshness: "current"}
	local := testService(t, false, map[string]bool{"acme": true}, nil, nil)
	_, first := local.prepareRequest(Request{Question: "How do I configure TLS certificates?"}, local.build, "operator")
	if first.CarryForward == nil {
		t.Fatalf("no TLS context: %+v", first)
	}
	for _, enabled := range []bool{false, true} {
		s := testService(t, enabled, map[string]bool{"acme": true}, &fakeCredential{data: []byte("secret")}, &fakeHelper{})
		req := Request{Question: "How do I validate that?", Context: Context{Turns: []Turn{*first.CarryForward}}}
		_, without := s.prepareRequest(req, s.build, "operator")
		req.FindingContext = &finding
		preview, got := s.prepareRequest(req, s.build, "operator")
		if got.Status != without.Status || got.Answer != without.Answer || !slices.Equal(citedTopics(got), citedTopics(without)) {
			t.Fatalf("provider enabled=%t: finding overrode conversation: got=%+v want=%+v", enabled, got, without)
		}
		if enabled && strings.Contains(preview.Payload.Messages[1].Content, `"finding_context"`) {
			t.Fatal("unrelated finding reached the provider")
		}
		req.Question = "What does this finding mean?"
		explicit, got := s.prepareRequest(req, s.build, "operator")
		if !enabled && !strings.Contains(got.Answer, finding.Code) {
			t.Fatalf("explicit finding reference was lost: %+v", got)
		}
		if enabled && (got.Status != statusAvailable || !strings.Contains(explicit.Payload.Messages[1].Content, `"finding_context"`)) {
			t.Fatalf("explicit finding was not sent: %+v", got)
		}
	}
}

func TestAskJulFindingGroundsSpecificFollowUp(t *testing.T) {
	finding := FindingContext{Schema: "jul.diagnosis.v1", Code: "route.unexpected_selection", Conclusion: "likely", Freshness: "current"}
	s := testService(t, false, nil, nil, nil)
	_, result := s.prepareRequest(Request{
		Question: "How do I configure that route to have a 5s timeout?", FindingContext: &finding,
	}, s.build, "operator")
	if result.Status != statusDisabled || !strings.Contains(result.Answer, finding.Code) || len(result.Guidance) == 0 {
		t.Fatalf("specific follow-up lost its finding or documentation: %+v", result)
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

// The reference decision must reach what the operator reviews and what would
// be sent: a reference keeps the reviewed turn in the preview and payload, a
// self-contained question carries none. The named rows are the wordings from
// earlier reviews and must reach a preview; the grammar matrix and corpus add
// every generated pattern, with a floor on previews reached per kind.
func TestAskJulReferenceDecisionReachesPreviewAndPayload(t *testing.T) {
	prior := Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	named := map[string]referenceKind{
		"How do I configure that route to have a 5s timeout?":                       referenceWithContent,
		"How do I configure that upstream to be used as a fallback?":                referenceWithContent,
		"How do I make that route set a response header?":                           referenceWithContent,
		"How do I configure that route with a rule that can match /api?":            referenceWithContent,
		"Can I make that route match the upstream?":                                 referenceWithContent,
		"Can I use the same upstream for WebSocket and enable retries?":             referenceWithContent,
		"Can I use the same upstream for WebSocket and restart?":                    referenceWithContent,
		"How can I tell if that route is checked before a prefix match?":            referenceWithContent,
		"How do I check that requests to the upstream are retried?":                 referenceNone,
		"How can I confirm that requests with a trailing slash reach the upstream?": referenceNone,
		"How do I check that requests passed through the WAF retain headers?":       referenceNone,
		"How do I check that gRPC and WASM are enabled?":                            referenceNone,
	}
	cases := referenceGrammar()
	for _, testCase := range loadEvaluationPack(t).ReferenceCases {
		cases[testCase.Query] = referenceLabels[testCase.Reference]
	}
	for question, kind := range named {
		cases[question] = kind
	}
	// The named rows mention gRPC, WASM and the WAF; a build without them
	// answers unsupported, which TestOpenQuestionGroundingEvaluation covers.
	s := testService(t, true, map[string]bool{"grpc": true, "wasm_plugins": true, "waf": true},
		&fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	reached := map[referenceKind]int{}
	for question, kind := range cases {
		p, got := s.prepareRequest(Request{
			Question: question,
			Context:  Context{Turns: []Turn{prior}, TopicIDs: []string{"route-selection"}},
		}, s.build, "operator")
		if got.Status == statusClarification {
			t.Errorf("%q: ongoing session requested clarification: %s", question, got.Reason)
			continue
		}
		if got.Status != statusAvailable {
			if _, ok := named[question]; ok {
				t.Errorf("%q: status = %s/%s, want a preview to check the carried turns", question, got.Status, got.Reason)
			} else if len(p.Conversation) != 0 || len(p.Payload.Messages) != 0 {
				t.Errorf("%q: no preview expected for %s/%s, got %+v", question, got.Status, got.Reason, p)
			}
			continue
		}
		reached[kind]++
		// Withdrawing frees the slot for the next question.
		if declined := s.confirm(context.Background(), p.Token, "operator", false, nil); declined.Status == statusAvailable {
			t.Fatalf("%q: withdrawal = %s/%s", question, declined.Status, declined.Reason)
		}
		var sent providerQuestion
		if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &sent); err != nil {
			t.Fatal(err)
		}
		if kind != referenceNone {
			if len(p.Conversation) != 1 || p.Conversation[0] != (conversationTurn{Question: prior.Question, Answer: prior.Answer}) ||
				len(sent.Conversation) != 1 || sent.Conversation[0].Question != prior.Question ||
				sent.Conversation[0].Answer != prior.Answer {
				t.Errorf("%q: preview=%+v sent=%+v, want the reviewed prior turn", question, p.Conversation, sent.Conversation)
			}
		} else if len(p.Conversation) != 0 || len(sent.Conversation) != 0 {
			t.Errorf("%q: preview=%+v sent=%+v, want no carried turns", question, p.Conversation, sent.Conversation)
		}
	}
	for kind, floor := range map[referenceKind]int{referenceNone: 150, referenceWithContent: 150, referenceBare: 10} {
		if reached[kind] < floor {
			t.Errorf("previews reached for kind %d = %d, want at least %d", kind, reached[kind], floor)
		}
	}
	t.Logf("previews reached: none=%d with_content=%d bare=%d of %d questions",
		reached[referenceNone], reached[referenceWithContent], reached[referenceBare], len(cases))
}

func TestAskJulOperatorContextChoiceShapesPreviewAndPayload(t *testing.T) {
	route := Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	proxy := Turn{
		Question: "How do I start a first reverse proxy?",
		Answer:   "Write a minimal config and run jul check.",
		TopicIDs: []string{"first-proxy"},
	}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	type want struct {
		status resultStatus
		reason string
		use    contextUse
		source contextUseSource
		turns  []Turn // carried turns expected in both preview and payload
		topic  string // a source the preview must include
	}
	cases := []struct {
		name string
		req  Request
		want want
	}{
		{"why after one turn, included by operator",
			Request{Question: "Why?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusAvailable, "", contextIncluded, contextByOperator, []Turn{route}, "route-selection"}},
		{"why after one turn, omitted by operator",
			Request{Question: "Why?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseOmit},
			want{statusInsufficient, "no_matching_sources", contextOmitted, contextByOperator, nil, ""}},
		{"with TLS after one turn, included by operator",
			Request{Question: "With TLS?", Context: Context{Turns: []Turn{proxy}}, ContextUse: ContextUseInclude},
			want{statusAvailable, "", contextIncluded, contextByOperator, []Turn{proxy}, ""}},
		{"standalone topic switch, decided by Jul",
			Request{Question: "How do I configure upstream retries?", Context: Context{Turns: []Turn{route}}},
			want{statusAvailable, "", contextOmitted, contextByJul, nil, ""}},
		{"follow-up, decided by Jul",
			Request{Question: "Why does that route have priority?", Context: Context{Turns: []Turn{route}}},
			want{statusAvailable, "", contextIncluded, contextByJul, []Turn{route}, "route-selection"}},
		{"follow-up, omitted by operator",
			Request{Question: "Why does that route have priority?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseOmit},
			want{statusAvailable, "", contextOmitted, contextByOperator, nil, "route-selection"}},
		{"unrelated question cannot borrow the earlier topic",
			Request{Question: "What is the weather in Paris tomorrow?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusInsufficient, "no_matching_sources", contextIncluded, contextByOperator, nil, ""}},
		{"why after two different exchanges asks which one",
			Request{Question: "Why?", Context: Context{Turns: []Turn{proxy, route}}, ContextUse: ContextUseInclude},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByOperator, nil, ""}},
		{"generic follow-up, included by operator, resolves to the earlier sources",
			Request{Question: "What should I change?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusAvailable, "", contextIncluded, contextByOperator, []Turn{route}, "route-selection"}},
		{"generic follow-up, decided by Jul",
			Request{Question: "What should I change?", Context: Context{Turns: []Turn{route}}},
			want{statusAvailable, "", contextIncluded, contextByJul, []Turn{route}, "route-selection"}},
		{"question that finds nothing alone, included by operator, uses the earlier sources",
			Request{Question: "Is prefix length the tiebreaker?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusAvailable, "", contextIncluded, contextByOperator, []Turn{route}, "route-selection"}},
		{"question that finds nothing alone, decided by Jul",
			Request{Question: "Is prefix length the tiebreaker?", Context: Context{Turns: []Turn{route}}},
			want{statusInsufficient, "no_matching_sources", contextOmitted, contextByJul, nil, ""}},
		{"choice after two different exchanges asks which one",
			Request{Question: "Which is better?", Context: Context{Turns: []Turn{proxy, route}}},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByJul, nil, ""}},
		{"choice after two different exchanges, included by operator, asks which one",
			Request{Question: "Which is better?", Context: Context{Turns: []Turn{proxy, route}}, ContextUse: ContextUseInclude},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByOperator, nil, ""}},
		{"unrelated question sharing one word cannot borrow an included topic",
			Request{Question: "What is the best route for a hiking trip in Patagonia?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusInsufficient, "no_matching_sources", contextIncluded, contextByOperator, nil, ""}},
		{"unrelated question sharing one word, decided by Jul",
			Request{Question: "What is the best route for a hiking trip in Patagonia?", Context: Context{Turns: []Turn{route}}},
			want{statusInsufficient, "no_matching_sources", contextOmitted, contextByJul, nil, ""}},
		{"another unrelated question sharing one word cannot borrow an included topic",
			Request{Question: "Can a route be too long for my commute?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusInsufficient, "no_matching_sources", contextIncluded, contextByOperator, nil, ""}},
		{"bare pronoun after two different exchanges asks which one",
			Request{Question: "Is it supported?", Context: Context{Turns: []Turn{proxy, route}}},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByJul, nil, ""}},
		{"bare pronoun after two different exchanges, included by operator, asks which one",
			Request{Question: "Is it supported?", Context: Context{Turns: []Turn{proxy, route}}, ContextUse: ContextUseInclude},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByOperator, nil, ""}},
		{"reference whose words fit neither earlier exchange asks which one",
			Request{Question: "Is that the default?", Context: Context{Turns: []Turn{proxy, route}}},
			want{statusClarification, "ambiguous_context", contextIncluded, contextByJul, nil, ""}},
		{"reference whose words point to one earlier exchange goes on",
			Request{Question: "Why does that route have priority?", Context: Context{Turns: []Turn{proxy, route}}},
			want{statusAvailable, "", contextIncluded, contextByJul, []Turn{proxy, route}, "route-selection"}},
		{"bare reference whose words point to one earlier exchange goes on",
			Request{Question: "Does it also apply to regex routes?", Context: Context{Turns: []Turn{proxy, route}}},
			want{statusAvailable, "", contextIncluded, contextByJul, []Turn{proxy, route}, "route-selection"}},
		{"unrelated question with a pronoun cannot borrow the earlier topic",
			Request{Question: "Will it rain in Paris tomorrow?", Context: Context{Turns: []Turn{route}}},
			want{statusInsufficient, "no_matching_sources", contextIncluded, contextByJul, nil, ""}},
		{"unrelated question with a pronoun cannot borrow an included topic",
			Request{Question: "Is it snowing in Patagonia?", Context: Context{Turns: []Turn{route}}, ContextUse: ContextUseInclude},
			want{statusInsufficient, "no_matching_sources", contextIncluded, contextByOperator, nil, ""}},
		{"short how-question in a fresh session looks itself up",
			Request{Question: "How routing works?"},
			want{statusAvailable, "", contextNone, contextByJul, nil, "route-selection"}},
		{"short how-question about an absent capability looks itself up",
			Request{Question: "How HTTP/3 works?"},
			want{statusUnsupported, "required_capability_not_compiled", contextNone, contextByJul, nil, ""}},
		{"short how-question after another exchange stands alone",
			Request{Question: "How reload works?", Context: Context{Turns: []Turn{route}}},
			want{statusAvailable, "", contextOmitted, contextByJul, nil, ""}},
		{"generic question in a fresh session asks for detail",
			Request{Question: "What should I change?"},
			want{statusClarification, "ambiguous_reference", contextNone, contextByJul, nil, ""}},
		{"bare reference in a fresh session asks for detail",
			Request{Question: "How do I validate that?"},
			want{statusClarification, "ambiguous_reference", contextNone, contextByJul, nil, ""}},
		{"include with nothing to include reports none",
			Request{Question: "How do I validate that?", ContextUse: ContextUseInclude},
			want{statusClarification, "ambiguous_reference", contextNone, contextByOperator, nil, ""}},
		{"standalone path skips the clarification",
			Request{Question: "How do I validate that?", ContextUse: ContextUseOmit},
			want{statusAvailable, "", contextNone, contextByOperator, nil, ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, got := s.prepareRequest(tc.req, s.build, "operator")
			if got.Status != tc.want.status || got.Reason != tc.want.reason ||
				got.ContextUse != tc.want.use || got.ContextUseSource != tc.want.source {
				t.Fatalf("result = %s/%s context %s/%s missing=%v citations=%v, want %s/%s context %s/%s",
					got.Status, got.Reason, got.ContextUse, got.ContextUseSource, got.MissingCapabilities,
					got.Citations, tc.want.status, tc.want.reason, tc.want.use, tc.want.source)
			}
			if got.Status != statusAvailable {
				if p.Token != "" || len(p.Payload.Messages) != 0 {
					t.Fatalf("unexpected preview %+v", p)
				}
				return
			}
			defer s.confirm(context.Background(), p.Token, "operator", false, nil)
			if p.ContextUse != tc.want.use || p.ContextUseSource != tc.want.source {
				t.Fatalf("preview context = %s/%s", p.ContextUse, p.ContextUseSource)
			}
			var sent providerQuestion
			if err := json.Unmarshal([]byte(p.Payload.Messages[1].Content), &sent); err != nil {
				t.Fatal(err)
			}
			if len(p.Conversation) != len(tc.want.turns) || len(sent.Conversation) != len(tc.want.turns) {
				t.Fatalf("preview=%+v sent=%+v, want %d carried turns", p.Conversation, sent.Conversation, len(tc.want.turns))
			}
			for i, turn := range tc.want.turns {
				carried := conversationTurn{Question: turn.Question, Answer: turn.Answer}
				if p.Conversation[i] != carried || sent.Conversation[i] != carried {
					t.Fatalf("turn %d: preview=%+v sent=%+v, want %+v", i, p.Conversation[i], sent.Conversation[i], carried)
				}
			}
			if len(tc.want.turns) == 0 && len(p.CarriedTopics) != 0 {
				t.Fatalf("carried topics %v leaked into an independent question", p.CarriedTopics)
			}
			if tc.want.topic != "" && !slices.ContainsFunc(p.Sources, func(c citation) bool { return c.TopicID == tc.want.topic }) {
				t.Fatalf("sources %+v, want %s", p.Sources, tc.want.topic)
			}
		})
	}

	for _, req := range []Request{
		{Question: "Why?", ContextUse: "sometimes"},
		{QuestionID: "not-a-curated-question", ContextUse: "Include"},
	} {
		if _, invalid := s.prepareRequest(req, s.build, "operator"); invalid.Status != statusInputRefused ||
			invalid.Reason != "context_use_invalid" {
			t.Fatalf("invalid choice %+v = %s/%s", req, invalid.Status, invalid.Reason)
		}
	}
}

// Including earlier turns for a question Jul reads as self-contained sends
// them for review, but must not change which sources the question gets.
func TestAskJulIncludedContextDoesNotCrowdOutOwnSources(t *testing.T) {
	route := Turn{Question: "A broader route wins when I expected an exact match. Why?",
		Answer: "The exact route is checked before the prefix route.", TopicIDs: []string{"route-selection"}}
	proxy := Turn{Question: "How do I start a first reverse proxy?",
		Answer: "Write a minimal config and run jul check.", TopicIDs: []string{"first-proxy", "cli-check"}}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, &fakeHelper{})
	for _, question := range []string{"How do I configure upstream retries?", "How do I enable HTTP/3?",
		"How do I enable caching?", "How do I rotate TLS certificates?", "How do I configure health checks?"} {
		for _, turn := range []Turn{route, proxy} {
			fresh, freshResult := s.prepareRequest(Request{Question: question}, s.build, "operator")
			included, includedResult := s.prepareRequest(Request{Question: question,
				Context: Context{Turns: []Turn{turn}}, ContextUse: ContextUseInclude}, s.build, "operator")
			s.confirm(context.Background(), fresh.Token, "operator", false, nil)
			s.confirm(context.Background(), included.Token, "operator", false, nil)
			if freshResult.Status != includedResult.Status || freshResult.Reason != includedResult.Reason {
				t.Errorf("%q after %q: status %s/%s, fresh %s/%s", question, turn.Question,
					includedResult.Status, includedResult.Reason, freshResult.Status, freshResult.Reason)
				continue
			}
			if got, want := citationIDs(includedResult.Citations), citationIDs(freshResult.Citations); got != want {
				t.Errorf("%q after %q: sources %s, fresh %s", question, turn.Question, got, want)
			}
			if includedResult.Status == statusAvailable && len(included.Conversation) != 1 {
				t.Errorf("%q: the included turn is missing from the preview", question)
			}
		}
	}
}

// The answer to a confirmed or declined preview reports how its turn was
// prepared, so both clients can show the decision after sending.
func TestAskJulConfirmReportsContextUse(t *testing.T) {
	route := Turn{Question: "A broader route wins when I expected an exact match. Why?",
		Answer: "The exact route is checked before the prefix route.", TopicIDs: []string{"route-selection"}}
	helper := &fakeHelper{result: helperResponse{Content: `{"answer":"A","citation_topic_ids":["route-selection"],"insufficient_evidence":false}`, Egress: egressSent}}
	s := testService(t, true, nil, &fakeCredential{data: []byte("test-secret")}, helper)
	allow := func(context.Context, string) bool { return true }
	for _, confirmed := range []bool{true, false} {
		p, prepared := s.prepareRequest(Request{Question: "Why?", Context: Context{Turns: []Turn{route}}}, s.build, "operator")
		if prepared.Status != statusAvailable {
			t.Fatalf("prepare = %s/%s", prepared.Status, prepared.Reason)
		}
		got := s.confirm(context.Background(), p.Token, "operator", confirmed, allow)
		if got.ContextUse != contextIncluded || got.ContextUseSource != contextByJul {
			t.Fatalf("confirmed=%t: context = %q/%q", confirmed, got.ContextUse, got.ContextUseSource)
		}
	}
	if unknown := s.confirm(context.Background(), "unknown", "operator", true, allow); unknown.ContextUse != "" {
		t.Fatalf("an unknown token reported context %q", unknown.ContextUse)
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
