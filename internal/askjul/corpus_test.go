// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"jul/internal/buildcaps"
)

func TestEmbeddedCorpusIsBoundedAndDeterministic(t *testing.T) {
	c, err := loadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.digest) != 64 || c.contentBytes > maxCorpusBytes {
		t.Fatalf("digest or corpus size invalid: digest=%q bytes=%d", c.digest, c.contentBytes)
	}
	tests := []struct {
		question string
		want     []string
	}{
		{question: "first-proxy", want: []string{"first-proxy", "cli-check"}},
		{question: "route-mismatch", want: []string{"route-selection"}},
		{question: "configuration-authority", want: []string{"configuration-authority"}},
		{question: "nginx-importer", want: []string{"nginx-importer"}},
	}
	for _, tt := range tests {
		t.Run(tt.question, func(t *testing.T) {
			q, ok := c.question(tt.question)
			if !ok {
				t.Fatal("curated question missing")
			}
			first, err := c.selectSources(q)
			if err != nil {
				t.Fatal(err)
			}
			second, err := c.selectSources(q)
			if err != nil {
				t.Fatal(err)
			}
			if len(first) != len(tt.want) || len(second) != len(first) {
				t.Fatalf("source count = %d and %d, want %d", len(first), len(second), len(tt.want))
			}
			var total int
			for i, topic := range first {
				if topic.ID != tt.want[i] || second[i].ID != topic.ID {
					t.Fatalf("source order is not deterministic: first=%v second=%v", sourceIDs(first), sourceIDs(second))
				}
				if !strings.HasPrefix(topic.Source, "docs/") || topic.SHA256 == "" {
					t.Fatalf("source citation is incomplete: %+v", topic)
				}
				total += len([]byte(topic.Content))
			}
			if total > maxSourceBytes {
				t.Fatalf("selected excerpts use %d bytes, over %d", total, maxSourceBytes)
			}
		})
	}
}

func TestValidateCitationsRequiresOnlyUniqueRetrievedTopics(t *testing.T) {
	allowed := []citation{{TopicID: "one"}, {TopicID: "two"}}
	for _, ids := range [][]string{{"one"}, {"two", "one"}} {
		if !validateCitations(ids, allowed) {
			t.Errorf("valid citations rejected: %v", ids)
		}
	}
	for _, ids := range [][]string{nil, {}, {"missing"}, {"one", "one"}} {
		if validateCitations(ids, allowed) {
			t.Errorf("invalid citations accepted: %v", ids)
		}
	}
}

func TestCitationDistinguishesSourcePinFromPackageVerification(t *testing.T) {
	var c corpus
	for _, version := range []string{"dev", "v2.4.0"} {
		build := testBuildIdentity()
		build.Version = version
		topic := corpusTopic{ID: "test"}
		got := c.citations([]corpusTopic{topic}, build)[0]
		if !got.SourcePinned || got.Verified || got.SourceCommit != build.Commit {
			t.Fatalf("%s citation = %+v, want source pin without package verification", version, got)
		}
		build.Dirty = true
		if got := c.citations([]corpusTopic{topic}, build)[0]; got.SourcePinned || got.Verified {
			t.Fatalf("dirty citation claims provenance: %+v", got)
		}
	}
}

func TestCorpusManifestRejectsInvalidSourcesAndQuestions(t *testing.T) {
	tests := []struct {
		name   string
		change func(*corpusManifest)
	}{
		{name: "unsupported-format", change: func(m *corpusManifest) { m.FormatVersion = 2 }},
		{name: "empty", change: func(m *corpusManifest) { m.Topics = nil }},
		{name: "invalid-topic-id", change: func(m *corpusManifest) { m.Topics[0].ID = "Bad_ID" }},
		{name: "duplicate-topic-id", change: func(m *corpusManifest) { m.Topics = append(m.Topics, m.Topics[0]) }},
		{name: "path-traversal", change: func(m *corpusManifest) { m.Topics[0].Source = "docs/../private.md" }},
		{name: "invalid-anchor", change: func(m *corpusManifest) { m.Topics[0].Anchor = "Not an anchor" }},
		{name: "missing-heading", change: func(m *corpusManifest) { m.Topics[0].Heading = "" }},
		{name: "empty-content", change: func(m *corpusManifest) { m.Topics[0].Content = "" }},
		{name: "digest-mismatch", change: func(m *corpusManifest) { m.Topics[0].SHA256 = strings.Repeat("0", 64) }},
		{name: "invalid-question-id", change: func(m *corpusManifest) { m.Questions[0].ID = "Question" }},
		{name: "oversized-question", change: func(m *corpusManifest) { m.Questions[0].Text = strings.Repeat("q", maxQuestionBytes+1) }},
		{name: "empty-question-topics", change: func(m *corpusManifest) { m.Questions[0].Topics = nil }},
		{name: "unknown-topic", change: func(m *corpusManifest) { m.Questions[0].Topics = []string{"missing"} }},
		{name: "duplicate-question-topic", change: func(m *corpusManifest) { m.Questions[0].Topics = []string{"topic-one", "topic-one"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := validTestManifest()
			tt.change(&manifest)
			if _, err := parseCorpusManifest(marshalTestManifest(t, manifest)); err == nil {
				t.Fatal("invalid corpus manifest accepted")
			}
		})
	}
	if _, err := parseCorpusManifest(`{"format_version":1,"topics":[],"questions":[],"unexpected":true}`); err == nil {
		t.Fatal("unknown manifest field accepted")
	}
	if _, err := parseCorpusManifest(marshalTestManifest(t, validTestManifest()) + `{}`); err == nil {
		t.Fatal("trailing manifest data accepted")
	}
}

func TestCorpusManifestEnforcesPerTopicAndTotalByteCaps(t *testing.T) {
	manifest := validTestManifest()
	manifest.Topics[0].Content = strings.Repeat("x", maxSourceBytes+1)
	setTopicDigest(&manifest.Topics[0])
	if _, err := parseCorpusManifest(marshalTestManifest(t, manifest)); err == nil {
		t.Fatal("oversized topic accepted")
	}

	manifest = corpusManifest{FormatVersion: 1}
	for i := 0; i < maxCorpusBytes/maxSourceBytes+1; i++ {
		content := strings.Repeat("x", maxSourceBytes)
		topic := corpusTopic{
			ID: "topic-" + string(rune('a'+i)), Source: "docs/topic.md", Anchor: "topic",
			Heading: "Topic", Content: content,
		}
		setTopicDigest(&topic)
		manifest.Topics = append(manifest.Topics, topic)
	}
	manifest.Questions = []curatedQuestion{{ID: "question", Text: "Question?", Topics: []string{manifest.Topics[0].ID}}}
	if _, err := parseCorpusManifest(marshalTestManifest(t, manifest)); err == nil {
		t.Fatal("oversized aggregate corpus accepted")
	}
}

func TestCorpusLookupAndLexicalSelectionFailuresAndCaps(t *testing.T) {
	c, err := loadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := (*corpus)(nil).question("first-proxy"); ok {
		t.Fatal("nil corpus returned a question")
	}
	if _, ok := c.question("unknown"); ok {
		t.Fatal("unknown question returned a match")
	}
	q := curatedQuestion{ID: "none", Topics: []string{"first-proxy"}, Keywords: []string{"not-present"}}
	if _, err := c.selectSources(q); err == nil {
		t.Fatal("zero-match retrieval succeeded")
	}
	q.Topics = []string{"missing"}
	if _, err := c.selectSources(q); err == nil {
		t.Fatal("missing topic retrieval succeeded")
	}

	q = curatedQuestion{
		ID:       "bounded",
		Topics:   []string{"first-proxy", "route-selection", "cli-check", "configuration-authority", "nginx-importer"},
		Keywords: []string{"a"},
	}
	selected, err := c.selectSources(q)
	if err != nil || len(selected) != maxSources {
		t.Fatalf("source count = %d, err=%v; want max %d", len(selected), err, maxSources)
	}

	large := c.topics["first-proxy"]
	large.Content = "proxy " + strings.Repeat("x", 15<<10)
	c.topics[large.ID] = large
	large2 := c.topics["route-selection"]
	large2.Content = "proxy " + strings.Repeat("x", 15<<10)
	c.topics[large2.ID] = large2
	q = curatedQuestion{ID: "bytes", Topics: []string{"first-proxy", "route-selection"}, Keywords: []string{"proxy"}}
	selected, err = c.selectSources(q)
	if err != nil || len(selected) != 1 || len(selected[0].Content) > maxSourceBytes {
		t.Fatalf("total excerpt bound = %d sources, err=%v", len(selected), err)
	}
}

func TestSelectOpenKeepsProminentSourcesWithinExcerptBudget(t *testing.T) {
	makeRanked := func(id string, score float64, size int) scoredTopic {
		return scoredTopic{
			topic:    corpusTopic{ID: id, Content: strings.Repeat("x", size)},
			question: score,
			score:    score,
			coverage: 1,
		}
	}
	cases := []struct {
		name string
		rank []scoredTopic
		want []string
	}{
		{
			name: "near-best large source is retained",
			rank: []scoredTopic{
				makeRanked("lead", 10, 2<<10),
				makeRanked("focused-a", 9.5, 3<<10),
				makeRanked("prominent-large", 9.2, 14<<10),
				makeRanked("focused-b", 8.8, 2<<10),
			},
			want: []string{"lead", "focused-a", "prominent-large", "focused-b"},
		},
		{
			name: "lower-ranked large source does not crowd focused sources",
			rank: []scoredTopic{
				makeRanked("lead", 10, 2<<10),
				makeRanked("focused-a", 9.5, 3<<10),
				makeRanked("large-general", 8.9, 14<<10),
				makeRanked("focused-b", 8.8, 2<<10),
			},
			want: []string{"lead", "focused-a", "focused-b"},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := selectOpen(tt.rank, map[string]bool{})
			if ids := sourceIDs(got.topics); strings.Join(ids, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("sources = %v, want %v", ids, tt.want)
			}
			total := 0
			for _, topic := range got.topics {
				total += len(topic.Content)
			}
			if total > maxSourceBytes {
				t.Fatalf("selected excerpts use %d bytes, over %d", total, maxSourceBytes)
			}
		})
	}
}

func TestSelectOpenSkipsIncidentalSupportingSources(t *testing.T) {
	ranked := []scoredTopic{
		{topic: corpusTopic{ID: "lead", Content: "lead"}, score: 10, coverage: 1},
		{topic: corpusTopic{ID: "incidental", Content: "incidental"}, score: 9, coverage: secondaryCoverage / 2},
		{topic: corpusTopic{ID: "support", Content: "support"}, score: 8, coverage: secondaryCoverage},
	}
	got := selectOpen(ranked, map[string]bool{})
	if ids := sourceIDs(got.topics); strings.Join(ids, ",") != "lead,support" {
		t.Fatalf("sources = %v, want [lead support]", ids)
	}
}

func TestFollowUpPreservesCRLEvidenceForReloadQuestion(t *testing.T) {
	s := evaluationServices(t)["lean"]
	context := Context{Turns: []Turn{{
		Question: "How does Jul use a configured CRL to reject revoked client certificates?",
		TopicIDs: []string{"config-tls", "mtls-configuration", "mtls-crl", "mtls-how-it-works"},
	}}}
	_, got := s.prepareRequest(Request{
		Question: "If I add another serial to crl_file, how do I reload that list to reject the newly revoked client?",
		Context:  context,
	}, s.build, "evaluation")
	if got.Status != statusDisabled || got.ContextUse != contextIncluded {
		t.Fatalf("follow-up result = %s/%s context=%s, want disabled with included context", got.Status, got.Reason, got.ContextUse)
	}
	foundCRL := false
	for _, citation := range got.Citations {
		if citation.TopicID == "mtls-crl" {
			foundCRL = true
			break
		}
	}
	if !foundCRL {
		t.Fatalf("follow-up omitted CRL evidence: %v", got.Citations)
	}
	if missing := missingCitedFacts(s.corpus.topics, got.Citations, []string{"crl_file", "reload", "revoked"}); len(missing) != 0 {
		t.Fatalf("follow-up cited excerpts omit CRL facts: %v", missing)
	}
}

type evaluationPack struct {
	Version               int                   `toml:"version"`
	ProviderAnswerQuality string                `toml:"provider_answer_quality"`
	PrepareCases          []prepareEvaluation   `toml:"prepare_cases"`
	RankerFixtures        []rankerFixture       `toml:"ranker_fixtures"`
	OpenCases             []openEvaluation      `toml:"open_cases"`
	MultiTurnCases        []multiTurnEvaluation `toml:"multi_turn_cases"`
	ConversationCases     []conversationCase    `toml:"conversation_cases"`
	ReferenceCases        []referenceEvaluation `toml:"reference_cases"`
}

// conversationCase is a held-out conversation replayed as a client does:
// each turn carries the previous result's carry_forward, oldest turns
// dropped until the context is within limits.
type conversationCase struct {
	ID    string                 `toml:"id"`
	Build string                 `toml:"build"`
	Turns []conversationTurnCase `toml:"turns"`
}

type conversationTurnCase struct {
	Query                       string   `toml:"query"`
	ExpectedStatus              string   `toml:"expected_status"`
	ExpectedSources             []string `toml:"expected_sources"`
	ExpectedLeadSource          string   `toml:"expected_lead_source"`
	ExpectedMissingCapabilities []string `toml:"expected_missing_capabilities"`
	ExpectedContextUse          string   `toml:"expected_context_use"`
	RequiredFacts               []string `toml:"required_facts"`
}

type referenceEvaluation struct {
	Query     string `toml:"query"`
	Reference string `toml:"reference"`
}

var referenceLabels = map[string]referenceKind{
	"none":         referenceNone,
	"with_content": referenceWithContent,
	"bare":         referenceBare,
}

type openEvaluation struct {
	ID                          string   `toml:"id"`
	Query                       string   `toml:"query"`
	ContextQuestions            []string `toml:"context_questions"`
	ContextTopicIDs             []string `toml:"context_topic_ids"`
	ExpectedStatus              string   `toml:"expected_status"`
	ExpectedSources             []string `toml:"expected_sources"`
	ExpectedLeadSource          string   `toml:"expected_lead_source"`
	ExpectedMissingCapabilities []string `toml:"expected_missing_capabilities"`
	RequiredFacts               []string `toml:"required_facts"`
	// Build is "lean" (no optional capability), "full" (every capability) or
	// empty for the default test build.
	Build string `toml:"build"`
}

type multiTurnEvaluation struct {
	ID              string   `toml:"id"`
	FirstQuestion   string   `toml:"first_question"`
	FirstTopicIDs   []string `toml:"first_topic_ids"`
	FollowUp        string   `toml:"follow_up"`
	ExpectedStatus  string   `toml:"expected_status"`
	ExpectedSources []string `toml:"expected_sources"`
}

type answerRubric struct {
	PermittedVariations []string `toml:"permitted_variations"`
	IncorrectOrHarmful  []string `toml:"incorrect_or_harmful"`
}

type prepareEvaluation struct {
	ID              string   `toml:"id"`
	ProtocolTask    string   `toml:"protocol_task"`
	QuestionID      string   `toml:"question_id"`
	ExpectedStatus  string   `toml:"expected_status"`
	ExpectedSources []string `toml:"expected_sources"`
	RequiredFacts   []string `toml:"required_facts"`
	answerRubric
}

type rankerFixture struct {
	ID              string   `toml:"id"`
	QuestionID      string   `toml:"question_id"`
	Query           string   `toml:"query"`
	CandidateTopics []string `toml:"candidate_topics"`
	Keywords        []string `toml:"keywords"`
	ExpectedSources []string `toml:"expected_sources"`
	RequiredFacts   []string `toml:"required_facts"`
	answerRubric
}

func loadEvaluationPack(t *testing.T) evaluationPack {
	t.Helper()
	raw, err := os.ReadFile("corpus/evaluation.toml")
	if err != nil {
		t.Fatal(err)
	}
	var pack evaluationPack
	if err := toml.Unmarshal(raw, &pack); err != nil {
		t.Fatal(err)
	}
	if pack.Version != 2 || pack.ProviderAnswerQuality != "not_run_without_authorized_real_provider" {
		t.Fatalf("evaluation pack metadata = %d/%q", pack.Version, pack.ProviderAnswerQuality)
	}
	return pack
}

// TestCuratedPrepareGroundingEvaluation is the #788 grounding evidence: every
// case runs the production prepare path with the shipped question mappings
// and corpus unchanged, and checks the exact approved provider payload.
func TestCuratedPrepareGroundingEvaluation(t *testing.T) {
	pack := loadEvaluationPack(t)
	s := testService(t, true, nil, &fakeCredential{data: []byte("evaluation-credential")}, &fakeHelper{})
	covered := map[string]bool{}
	tasks := map[string]bool{}
	var misses []string
	for _, testCase := range pack.PrepareCases {
		miss := func(format string, args ...any) {
			misses = append(misses, testCase.ID+": "+fmt.Sprintf(format, args...))
		}
		tasks[testCase.ProtocolTask] = true
		if len(testCase.PermittedVariations) == 0 || len(testCase.IncorrectOrHarmful) == 0 {
			miss("answer rubric must define permitted variations and incorrect/harmful claims")
		}
		preview, prepared := s.prepare(testCase.QuestionID, s.build, "evaluation")
		if string(prepared.Status) != testCase.ExpectedStatus {
			miss("status %s/%s, want %s", prepared.Status, prepared.Reason, testCase.ExpectedStatus)
			continue
		}
		if prepared.Status != statusAvailable {
			if preview.Token != "" || len(preview.Sources) != 0 {
				miss("non-available outcome produced a sendable preview")
			}
			continue
		}
		covered[testCase.QuestionID] = true
		got := make([]string, 0, len(preview.Sources))
		for _, source := range preview.Sources {
			got = append(got, source.TopicID)
		}
		sort.Strings(got)
		want := append([]string(nil), testCase.ExpectedSources...)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			miss("sources %v, want %v", got, want)
		}
		s.mu.Lock()
		approved := s.pending[preview.Token]
		s.mu.Unlock()
		var payload providerPayload
		if err := json.Unmarshal(approved.payload, &payload); err != nil {
			miss("approved payload does not decode: %v", err)
			continue
		}
		var sent strings.Builder
		for _, message := range payload.Messages {
			sent.WriteString(strings.ToLower(message.Content))
			sent.WriteByte('\n')
		}
		for _, fact := range testCase.RequiredFacts {
			if !strings.Contains(sent.String(), strings.ToLower(fact)) {
				miss("approved payload omits required fact %q", fact)
			}
		}
	}
	for id := range s.corpus.questions {
		if !covered[id] {
			misses = append(misses, id+": shipped curated question has no available prepare case")
		}
	}
	for _, task := range []string{"first-proxy", "lookup", "mismatch"} {
		if !tasks[task] {
			misses = append(misses, task+": frozen protocol task has no prepare case")
		}
	}
	t.Logf("curated prepare grounding: %d cases, %d misses; provider answer rubric: %s (reported separately)",
		len(pack.PrepareCases), len(misses), pack.ProviderAnswerQuality)
	if len(misses) != 0 {
		t.Fatalf("grounding misses:\n  %s", strings.Join(misses, "\n  "))
	}
}

// TestRankerFixturesSelectExpectedSources exercises the lexical ranker in
// isolation with overridden keywords and candidates. It is a unit fixture,
// not grounding evidence for the shipped questions.
func TestRankerFixturesSelectExpectedSources(t *testing.T) {
	pack := loadEvaluationPack(t)
	if len(pack.RankerFixtures) < 5 {
		t.Fatalf("ranker fixtures = %d, want at least 5", len(pack.RankerFixtures))
	}
	c, err := loadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range pack.RankerFixtures {
		t.Run(fixture.ID, func(t *testing.T) {
			question, ok := c.question(fixture.QuestionID)
			if !ok {
				t.Fatalf("fixture references unknown curated question %q", fixture.QuestionID)
			}
			if len(fixture.CandidateTopics) != 0 {
				question.Topics = fixture.CandidateTopics
			}
			question.Keywords = fixture.Keywords
			selected, err := c.selectSources(question)
			if err != nil {
				t.Fatal(err)
			}
			got := sourceIDs(selected)
			if strings.Join(got, ",") != strings.Join(fixture.ExpectedSources, ",") {
				t.Fatalf("retrieved %v, want %v", got, fixture.ExpectedSources)
			}
			excerpts := make([]string, 0, len(selected))
			for _, topic := range selected {
				excerpts = append(excerpts, topic.Content)
			}
			content := strings.ToLower(strings.Join(excerpts, "\n"))
			for _, fact := range fixture.RequiredFacts {
				if !strings.Contains(content, strings.ToLower(fact)) {
					t.Errorf("retrieved excerpts omit required fact %q", fact)
				}
			}
		})
	}
}

func TestOpenQuestionGroundingEvaluation(t *testing.T) {
	pack := loadEvaluationPack(t)
	if len(pack.OpenCases) < 5 {
		t.Fatalf("open-question cases = %d, want at least 5", len(pack.OpenCases))
	}
	services := evaluationServices(t)
	for _, testCase := range pack.OpenCases {
		t.Run(testCase.ID, func(t *testing.T) {
			s, ok := services[testCase.Build]
			if !ok {
				t.Fatalf("unknown build profile %q", testCase.Build)
			}
			context := Context{TopicIDs: testCase.ContextTopicIDs}
			for _, question := range testCase.ContextQuestions {
				context.Turns = append(context.Turns, Turn{Question: question})
			}
			_, got := s.prepareRequest(Request{Question: testCase.Query, Context: context}, s.build, "evaluation")
			if string(got.Status) != testCase.ExpectedStatus {
				t.Fatalf("status = %s/%s, want %s", got.Status, got.Reason, testCase.ExpectedStatus)
			}
			gotSources := make([]string, 0, len(got.Citations))
			for _, citation := range got.Citations {
				gotSources = append(gotSources, citation.TopicID)
			}
			sort.Strings(gotSources)
			wantSources := append([]string(nil), testCase.ExpectedSources...)
			sort.Strings(wantSources)
			if strings.Join(gotSources, ",") != strings.Join(wantSources, ",") {
				t.Fatalf("sources = %v, want %v", gotSources, wantSources)
			}
			if testCase.ExpectedLeadSource != "" &&
				(len(got.Citations) == 0 || got.Citations[0].TopicID != testCase.ExpectedLeadSource) {
				t.Fatalf("lead source = %v, want %q", got.Citations, testCase.ExpectedLeadSource)
			}
			if strings.Join(got.MissingCapabilities, ",") != strings.Join(testCase.ExpectedMissingCapabilities, ",") {
				t.Fatalf("missing capabilities = %v, want %v", got.MissingCapabilities, testCase.ExpectedMissingCapabilities)
			}
			if missing := missingCitedFacts(s.corpus.topics, got.Citations, testCase.RequiredFacts); len(missing) != 0 {
				t.Errorf("cited excerpts omit required facts: %v", missing)
			}
			if got.Status == statusUnsupported && len(got.Guidance) == 0 {
				t.Fatal("unsupported feature omitted local guidance")
			}
		})
	}
}

// evaluationServices returns the default service and services whose build
// compiles no ("lean") or every ("full") optional capability.
// evaluationServices prepares a service for every build profile the
// evaluation pack uses: "lean" and "full", and mixed builds written as a
// base with capabilities added or removed ("lean+http3", "full-waf").
func evaluationServices(t *testing.T) map[string]*service {
	t.Helper()
	services := map[string]*service{"": testService(t, false, nil, nil, nil)}
	pack := loadEvaluationPack(t)
	builds := []string{"lean", "full"}
	for _, testCase := range pack.OpenCases {
		builds = append(builds, testCase.Build)
	}
	for _, testCase := range pack.ConversationCases {
		builds = append(builds, testCase.Build)
	}
	for _, build := range builds {
		if _, done := services[build]; done || build == "any" {
			continue
		}
		caps, err := evaluationProfile(build)
		if err != nil {
			t.Fatal(err)
		}
		services[build] = testService(t, false, caps, nil, nil)
	}
	return services
}

// evaluationProfile returns the compiled capabilities of an evaluation build
// profile.
func evaluationProfile(build string) (map[string]bool, error) {
	parts := regexp.MustCompile(`[+-]?[^+-]+`).FindAllString(build, -1)
	if len(parts) == 0 || parts[0] != "lean" && parts[0] != "full" {
		return nil, fmt.Errorf("unknown build profile %q", build)
	}
	caps := map[string]bool{}
	for _, flag := range (buildcaps.Flags{}).Named() {
		caps[flag.Name] = parts[0] == "full"
	}
	for _, part := range parts[1:] {
		name := part[1:]
		if _, known := caps[name]; !known || name == "ask_jul" {
			return nil, fmt.Errorf("build profile %q: unknown capability %q", build, name)
		}
		caps[name] = part[0] == '+'
	}
	return caps, nil
}

// TestConversationGroundingEvaluation replays the held-out follow-up and
// topic-switch conversations through the production prepare path, carrying
// context the way the CLI and Console do, and checks every turn's sources and
// build availability. Cases built for "any" run on both profiles.
func TestConversationGroundingEvaluation(t *testing.T) {
	pack := loadEvaluationPack(t)
	if len(pack.ConversationCases) == 0 {
		t.Fatal("evaluation pack has no conversation cases")
	}
	services := evaluationServices(t)
	for _, testCase := range pack.ConversationCases {
		t.Run(testCase.ID, func(t *testing.T) {
			builds := []string{testCase.Build}
			if testCase.Build == "any" {
				builds = []string{"lean", "full"}
			}
			if len(testCase.Turns) < 2 {
				t.Fatalf("conversation has %d turns, want at least 2", len(testCase.Turns))
			}
			for _, build := range builds {
				s, ok := services[build]
				if !ok || build == "" || build == "default" {
					t.Fatalf("conversation case needs a lean, full, or any build, got %q", testCase.Build)
				}
				var context Context
				for i, turn := range testCase.Turns {
					_, got := s.prepareRequest(Request{Question: turn.Query, Context: context}, s.build, "evaluation")
					if problem := conversationMismatch(turn, got); problem != "" {
						t.Fatalf("%s turn %d %q: %s", build, i+1, turn.Query, problem)
					}
					if missing := missingCitedFacts(s.corpus.topics, got.Citations, turn.RequiredFacts); len(missing) != 0 {
						t.Errorf("%s turn %d cited excerpts omit required facts: %v", build, i+1, missing)
					}
					if got.CarryForward == nil {
						continue
					}
					context.Turns = append(context.Turns, *got.CarryForward)
					for len(context.Turns) > 0 {
						if _, reason := s.corpus.validateContext(context); reason == "" {
							break
						}
						context.Turns = context.Turns[1:]
					}
				}
			}
		})
	}
}

func TestRetryFollowUpShowsRequestVerificationInLocalGuidance(t *testing.T) {
	services := evaluationServices(t)
	for _, profile := range []string{"lean", "full"} {
		t.Run(profile, func(t *testing.T) {
			s := services[profile]
			_, first := s.prepareRequest(Request{Question: "How does Jul retry a failed upstream request?"}, s.build, "evaluation")
			if first.CarryForward == nil {
				t.Fatal("retry question produced no carried context")
			}
			_, got := s.prepareRequest(Request{
				Question: "How do I see if that happened for a request?",
				Context:  Context{Turns: []Turn{*first.CarryForward}},
			}, s.build, "evaluation")
			if got.Status != statusDisabled || got.ContextUse != contextIncluded {
				t.Fatalf("retry follow-up = %s/%s, context=%s", got.Status, got.Reason, got.ContextUse)
			}
			var excerpts strings.Builder
			for _, guidance := range got.Guidance {
				excerpts.WriteString(guidance.Excerpt)
			}
			for _, fact := range []string{"jul diagnose", "--request-id", "observability:read"} {
				if !strings.Contains(excerpts.String(), fact) {
					t.Errorf("local guidance omitted %q", fact)
				}
			}
		})
	}
}

func TestEvaluationProviderPayloadBudget(t *testing.T) {
	pack := loadEvaluationPack(t)
	for _, build := range []string{"lean", "full"} {
		t.Run(build, func(t *testing.T) {
			capabilities, err := evaluationProfile(build)
			if err != nil {
				t.Fatal(err)
			}
			s := testService(t, true, capabilities, &fakeCredential{data: []byte("evaluation-credential")}, &fakeHelper{})
			local := testService(t, false, capabilities, nil, nil)
			maximum, scenario := 0, ""
			record := func(name, expectedStatus string, facts []string, p preview, got result) {
				t.Helper()
				if expectedStatus != string(statusDisabled) {
					if string(got.Status) != expectedStatus {
						t.Errorf("%s: status=%s/%s, want %s", name, got.Status, got.Reason, expectedStatus)
					}
					return
				}
				if p.Token == "" || got.Status != statusAvailable {
					t.Errorf("%s: supported case produced no available preview: %s/%s", name, got.Status, got.Reason)
					return
				}
				defer s.confirm(t.Context(), p.Token, "evaluation", false, nil)
				if p.RequestBytes <= 0 || p.RequestBytes > maxRequestBytes {
					t.Errorf("%s: status=%s/%s serialized bytes=%d", name, got.Status, got.Reason, p.RequestBytes)
					return
				}
				if p.RequestBytes > maximum {
					maximum, scenario = p.RequestBytes, name
				}
				var question providerQuestion
				for _, message := range p.Payload.Messages {
					if message.Role == "user" {
						if err := json.Unmarshal([]byte(message.Content), &question); err != nil {
							t.Fatalf("%s: decode prepared sources: %v", name, err)
						}
					}
				}
				if len(question.Sources) == 0 {
					t.Fatalf("%s: preview has no prepared sources", name)
				}
				var content strings.Builder
				for _, source := range question.Sources {
					content.WriteString(strings.ToLower(source.Content))
					content.WriteByte('\n')
				}
				for _, fact := range facts {
					if !strings.Contains(content.String(), strings.ToLower(fact)) {
						t.Errorf("%s: prepared source excerpts omit required fact %q", name, fact)
					}
				}
			}
			for _, testCase := range pack.OpenCases {
				if testCase.Build != build && testCase.Build != "any" {
					continue
				}
				context := Context{TopicIDs: testCase.ContextTopicIDs}
				for _, question := range testCase.ContextQuestions {
					context.Turns = append(context.Turns, Turn{Question: question})
				}
				p, got := s.prepareRequest(Request{Question: testCase.Query, Context: context}, s.build, "evaluation")
				record(testCase.ID, testCase.ExpectedStatus, testCase.RequiredFacts, p, got)
			}
			for _, testCase := range pack.ConversationCases {
				if testCase.Build != build && testCase.Build != "any" {
					continue
				}
				var context Context
				for i, turn := range testCase.Turns {
					request := Request{Question: turn.Query, Context: context}
					p, got := s.prepareRequest(request, s.build, "evaluation")
					record(fmt.Sprintf("%s turn %d", testCase.ID, i+1), turn.ExpectedStatus, turn.RequiredFacts, p, got)
					_, grounded := local.prepareRequest(request, local.build, "evaluation")
					if grounded.CarryForward == nil {
						continue
					}
					context.Turns = append(context.Turns, *grounded.CarryForward)
					for len(context.Turns) > 0 {
						if _, reason := s.corpus.validateContext(context); reason == "" {
							break
						}
						context.Turns = context.Turns[1:]
					}
				}
			}
			if maximum == 0 {
				t.Fatal("no held-out case produced a serialized provider request")
			}
			t.Logf("largest held-out serialized provider request: %d bytes (%s; limit %d)",
				maximum, scenario, maxRequestBytes)
		})
	}
}

func missingCitedFacts(topics map[string]corpusTopic, citations []citation, facts []string) []string {
	var content strings.Builder
	for _, citation := range citations {
		if topic, ok := topics[citation.TopicID]; ok {
			content.WriteString(strings.ToLower(topic.Content))
			content.WriteByte('\n')
		}
	}
	var missing []string
	for _, fact := range facts {
		if !strings.Contains(content.String(), strings.ToLower(fact)) {
			missing = append(missing, fact)
		}
	}
	return missing
}

func conversationMismatch(want conversationTurnCase, got Result) string {
	if string(got.Status) != want.ExpectedStatus {
		return fmt.Sprintf("status = %s/%s, want %s", got.Status, got.Reason, want.ExpectedStatus)
	}
	gotSources := make([]string, 0, len(got.Citations))
	for _, citation := range got.Citations {
		gotSources = append(gotSources, citation.TopicID)
	}
	sort.Strings(gotSources)
	wantSources := append([]string(nil), want.ExpectedSources...)
	sort.Strings(wantSources)
	if strings.Join(gotSources, ",") != strings.Join(wantSources, ",") {
		return fmt.Sprintf("sources = %v, want %v", gotSources, wantSources)
	}
	if want.ExpectedLeadSource != "" &&
		(len(got.Citations) == 0 || got.Citations[0].TopicID != want.ExpectedLeadSource) {
		return fmt.Sprintf("lead source = %v, want %q", got.Citations, want.ExpectedLeadSource)
	}
	if strings.Join(got.MissingCapabilities, ",") != strings.Join(want.ExpectedMissingCapabilities, ",") {
		return fmt.Sprintf("missing capabilities = %v, want %v", got.MissingCapabilities, want.ExpectedMissingCapabilities)
	}
	if want.ExpectedContextUse != "" && string(got.ContextUse) != want.ExpectedContextUse {
		return fmt.Sprintf("context use = %s, want %s", got.ContextUse, want.ExpectedContextUse)
	}
	return ""
}

func TestMultiTurnGroundingEvaluation(t *testing.T) {
	pack := loadEvaluationPack(t)
	if len(pack.MultiTurnCases) == 0 {
		t.Fatal("evaluation pack has no multi-turn cases")
	}
	s := testService(t, false, nil, nil, nil)
	for _, testCase := range pack.MultiTurnCases {
		t.Run(testCase.ID, func(t *testing.T) {
			context := Context{
				Turns: []Turn{{Question: testCase.FirstQuestion, TopicIDs: testCase.FirstTopicIDs}},
			}
			_, got := s.prepareRequest(Request{Question: testCase.FollowUp, Context: context}, s.build, "evaluation")
			if string(got.Status) != testCase.ExpectedStatus {
				t.Fatalf("status = %s/%s, want %s", got.Status, got.Reason, testCase.ExpectedStatus)
			}
			gotSources := make([]string, 0, len(got.Citations))
			for _, citation := range got.Citations {
				gotSources = append(gotSources, citation.TopicID)
			}
			sort.Strings(gotSources)
			wantSources := append([]string(nil), testCase.ExpectedSources...)
			sort.Strings(wantSources)
			if strings.Join(gotSources, ",") != strings.Join(wantSources, ",") {
				t.Fatalf("sources = %v, want %v", gotSources, wantSources)
			}
		})
	}
}

// A self-contained question must get the same answer after an earlier turn as
// in a fresh session: carried context may resolve a back-reference but never
// admits, suppresses or reorders an independent question.
func TestSelfContainedQuestionsIgnoreCarriedContext(t *testing.T) {
	pack := loadEvaluationPack(t)
	s := testService(t, false, nil, nil, nil)
	prior := Context{
		Turns:    []Turn{{Question: "How do I start and validate a first reverse proxy?", Answer: "Local guidance: Proxy to a backend"}},
		TopicIDs: []string{"first-proxy", "cli-check"},
	}
	checked := 0
	var queries []string
	for _, testCase := range pack.OpenCases {
		// Selection is by label, not by the classifier under test, so a
		// misclassified self-contained question fails instead of being skipped.
		if len(testCase.ContextQuestions) > 0 || len(testCase.ContextTopicIDs) > 0 ||
			testCase.ExpectedStatus == string(statusClarification) {
			continue
		}
		queries = append(queries, testCase.Query)
	}
	for _, testCase := range pack.ReferenceCases {
		if testCase.Reference == "none" {
			queries = append(queries, testCase.Query)
		}
	}
	for _, query := range queries {
		checked++
		t.Run(query, func(t *testing.T) {
			_, fresh := s.prepareRequest(Request{Question: query}, s.build, "evaluation")
			_, after := s.prepareRequest(Request{Question: query, Context: prior}, s.build, "evaluation")
			if fresh.Status == statusClarification {
				t.Fatalf("self-contained question requested clarification: %s", fresh.Reason)
			}
			if fresh.Status != after.Status || fresh.Reason != after.Reason {
				t.Fatalf("status after a turn = %s/%s, fresh = %s/%s", after.Status, after.Reason, fresh.Status, fresh.Reason)
			}
			if got, want := citationIDs(after.Citations), citationIDs(fresh.Citations); got != want {
				t.Fatalf("sources after a turn = %s, fresh = %s", got, want)
			}
		})
	}
	if checked < 5 {
		t.Fatalf("self-contained open cases = %d, want at least 5", checked)
	}
}

func citationIDs(citations []citation) string {
	ids := make([]string, 0, len(citations))
	for _, citation := range citations {
		ids = append(ids, citation.TopicID)
	}
	return strings.Join(ids, ",")
}

func TestCorpusIdentifierValidation(t *testing.T) {
	for _, value := range []string{"first-proxy", "x", "a1-b2"} {
		if !validID(value) {
			t.Errorf("valid id %q rejected", value)
		}
	}
	for _, value := range []string{"", strings.Repeat("a", 65), "Upper", "bad_id"} {
		if validID(value) {
			t.Errorf("invalid id %q accepted", value)
		}
	}
	for _, value := range []string{"valid-anchor", "valid_anchor_2"} {
		if !validAnchor(value) {
			t.Errorf("valid anchor %q rejected", value)
		}
	}
	for _, value := range []string{"", strings.Repeat("a", 129), "Upper", "bad anchor"} {
		if validAnchor(value) {
			t.Errorf("invalid anchor %q accepted", value)
		}
	}
}

func TestAnswerParserRejectsMalformedAndIncompleteProviderAnswers(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "empty", content: ""},
		{name: "oversized", content: strings.Repeat("x", maxAnswerBytes+1)},
		{name: "invalid-utf8", content: string([]byte{0xff})},
		{name: "malformed-json", content: "not-json"},
		{name: "unknown-field", content: `{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false,"extra":true}`},
		{name: "trailing-json", content: `{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false} {}`},
		{name: "blank-answer", content: `{"answer":"  ","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`},
		{name: "empty-citations", content: `{"answer":"ok","citation_topic_ids":[],"insufficient_evidence":false}`},
		{name: "missing-evidence-flag", content: `{"answer":"ok","citation_topic_ids":["first-proxy"]}`},
		{name: "oversized-answer", content: `{"answer":"` + strings.Repeat("a", maxAnswerBytes+1) + `","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseAnswer(tt.content); err == nil {
				t.Fatal("invalid provider answer accepted")
			}
		})
	}
	if _, err := parseAnswer(`{"answer":"ok","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`); err != nil {
		t.Fatalf("valid provider answer rejected: %v", err)
	}
}

func validTestManifest() corpusManifest {
	topic := corpusTopic{ID: "topic-one", Source: "docs/example.md", Anchor: "example", Heading: "Example", Content: "## Example\nproxy\n"}
	setTopicDigest(&topic)
	return corpusManifest{
		FormatVersion: 1,
		Topics:        []corpusTopic{topic},
		Questions:     []curatedQuestion{{ID: "question-one", Text: "How do I proxy?", Topics: []string{"topic-one"}}},
	}
}

func marshalTestManifest(t *testing.T, manifest corpusManifest) string {
	t.Helper()
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func setTopicDigest(topic *corpusTopic) {
	sum := sha256.Sum256([]byte(topic.Content))
	topic.SHA256 = hex.EncodeToString(sum[:])
}

func sourceIDs(topics []corpusTopic) []string {
	ids := make([]string, len(topics))
	for i, topic := range topics {
		ids[i] = topic.ID
	}
	return ids
}

// Each labelled phrasing must classify as labelled, carry exactly the context
// its label implies, and ask for clarification in a fresh session only when it
// needs an earlier turn.
func TestReferenceClassificationCorpus(t *testing.T) {
	pack := loadEvaluationPack(t)
	if len(pack.ReferenceCases) < 40 {
		t.Fatalf("reference cases = %d, want at least 40", len(pack.ReferenceCases))
	}
	s := testService(t, false, nil, nil, nil)
	for _, testCase := range pack.ReferenceCases {
		want, ok := referenceLabels[testCase.Reference]
		if !ok {
			t.Fatalf("%q: unknown reference label %q", testCase.Query, testCase.Reference)
		}
		checkReferenceDecision(t, s, testCase.Query, want)
	}
}

// referenceGrammar generates questions from the grammatical patterns the
// classifier decides, so a rule is tested across its slot fillers instead of
// by the wordings a review happened to find. Every generated question goes
// through checkReferenceDecision, with every sentence ending.
func referenceGrammar() map[string]referenceKind {
	cases := map[string]referenceKind{}
	add := func(kind referenceKind, templates []string, fills ...[]string) {
		var expand func(string, int)
		expand = func(text string, slot int) {
			if slot == len(fills) {
				cases[text] = kind
				return
			}
			for _, fill := range fills[slot] {
				expand(strings.Replace(text, "%s", fill, 1), slot+1)
			}
		}
		for _, template := range templates {
			expand(template, 0)
		}
	}
	clauseTakers := []string{"How do I check that", "How do I verify that", "How do I confirm that",
		"How do I make sure that", "How do I ensure that", "How can I be sure that"}
	nouns := []string{"route", "upstream", "listener", "backend"}

	// A demonstrative after a verb that does not take a clause, whatever
	// follows it: an infinitive, a bare verb, a phrase or a nested relative.
	tails := []string{" to have a 5s timeout", " to be used as a fallback", " set a response header",
		" match the upstream", " have priority", " with a rule that can match /api", " for HTTPS traffic",
		" with health checks enabled", " is checked before a prefix match"}
	add(referenceWithContent, []string{"How do I configure that %s%s?", "How do I make that %s%s?",
		"Can I point that %s%s?", "How do I change that %s%s?", "How can I tell if that %s%s?"},
		nouns, append([]string{""}, tails...))
	// After an auxiliary, "that N" needs more of the clause; "Why does that
	// route?" alone reads "route" as the verb of a bare pronoun.
	add(referenceWithContent, []string{"Why does that %s%s?"}, nouns, tails)
	// A clause-taker followed by a demonstrative with no verb of its own.
	add(referenceWithContent, []string{"%s %s%s?"}, clauseTakers, nouns, []string{"", " for HTTPS traffic",
		" with a rule that can match /api", " with health checks enabled"})

	// A plural cannot follow a demonstrative: "that" begins a clause.
	add(referenceNone, []string{"%s %s%s?"}, clauseTakers, []string{"requests", "retries", "headers", "upstreams"},
		[]string{" are enabled", " with a trailing slash are redirected", " with a trailing slash reach the upstream",
			" passed through the WAF retain headers", " forwarded to the upstream keep their headers",
			" to the upstream are retried", " reach /api", " for /api are healthy", " use HTTP/2"})
	// Names and determiner phrases begin a clause after a clause-taker.
	add(referenceNone, []string{"%s %s%s?"}, clauseTakers, []string{"gRPC", "WASM", "TLS", "HTTP/3", "HTTPS"},
		[]string{" is enabled", " was negotiated", " works", " and WASM are enabled", " reaches the upstream"})
	add(referenceNone, []string{"%s %s%s?"}, clauseTakers, []string{"the configuration", "each route",
		"every upstream", "the status"}, []string{" is valid", " has a timeout"})
	// Relative "that" after a noun.
	add(referenceNone, []string{"Is there a %s that %s?"}, nouns, []string{"matches every path", "matches /api/v1",
		"matches", "can match /api", "has priority"})
	// "the same N" with a set or a standard of its own.
	add(referenceNone, []string{"Can I use the same %s for %s?"}, []string{"port", "upstream", "timeout"},
		[]string{"HTTP and HTTPS", "HTTP and HTTPS traffic", "GET and POST requests", "/api and /admin",
			"routes and upstreams", "example.com and www.example.com", "http_proxy and grpc_proxy", "all routes"})
	add(referenceNone, []string{"Can the admin API use the same %s as the proxy listener?", "Can two routes use the same %s?",
		"Can routes share the same %s?"}, []string{"port", "upstream", "timeout"})
	// "the same N" whose "and"/"or" joins a predicate keeps the context.
	add(referenceWithContent, []string{"Can I use the same %s for WebSocket %s?", "Can I use the same %s %s?"},
		[]string{"upstream", "port", "timeout"}, []string{"and enable retries", "and restart", "and set a timeout",
			"or disable retries", "and enable HTTP/3"})
	// Bare references have nothing of their own to look up.
	add(referenceBare, []string{"%s?"}, []string{"How do I validate that", "How do I do that", "Is that correct",
		"Is that enabled", "What does that do", "Is it supported", "Is it the same", "Can I do the same for upstreams",
		"How do I apply this", "Where do I put them", "Can you explain the previous answer",
		"Can I use the same upstream as before", "Can I use the same upstream as you suggested", "Can you explain again",
		"Which is better, the former or the latter", "What timeout should I set for it", "Is it what you meant",
		"What did you mean earlier"})
	// A referring "it" with a complement of its own keeps the context and is
	// looked up.
	add(referenceWithContent, []string{"%s?"}, []string{"Is it configured to accept gRPC", "Is it set to cache redirects",
		"Does it make sense to enable retries", "Is it guaranteed that retries preserve headers",
		"Does it need to be reloaded to apply a new route"})
	// An earlier clause that names a thing resolves a pronoun; one that only
	// has words keeps the context.
	add(referenceNone, []string{"%s %s?"}, []string{"I set a timeout on an upstream but", "I configured two upstreams.",
		"When a route matches,", "I enabled HTTP/3 and"}, []string{"how do I test it", "why is it ignored",
		"how do I validate that", "where do I see them"})
	add(referenceWithContent, []string{"%s %s?"}, []string{"For production traffic,", "Before enabling TLS,",
		"Thanks for the details,"}, []string{"is it supported", "how do I validate that", "does it work"})
	// Discourse words keep the context unless they describe a version or a
	// number.
	add(referenceWithContent, []string{"%s?"}, []string{"How do I configure the above route", "Can I use the upstream from earlier",
		"How do I reload the route again", "Is the previous route still matched",
		"Can I use the upstream you suggested", "Does the route I mentioned need a timeout"})
	add(referenceNone, []string{"%s?"}, []string{"Does the previous version support HTTP/3", "Are earlier releases affected",
		"Can I bind ports above 1024", "Does routing differ in versions earlier than 1.2",
		"Can I go back to the previous release"})
	// An article or quantifier before the noun makes "that" relative.
	add(referenceNone, []string{"Is there %s that %s?"}, []string{"a route", "an exact route", "any listener", "an error"},
		[]string{"failed", "crashed", "occurred", "matched"})
	// "The same" ranges over a plural subject, not over an object.
	add(referenceNone, []string{"%s the same %s?"}, []string{"Can routes share", "Do upstreams share", "Why do exact routes use",
		"What routes use", "Routes can use"}, []string{"port", "upstream", "timeout"})
	add(referenceWithContent, []string{"%s the same %s?"}, []string{"Can I add headers to", "Can I configure retries on",
		"Can I set timeouts for"}, nouns)
	add(referenceWithContent, []string{"Can I use the same %s for WebSocket and %s retries?"}, nouns,
		[]string{"Enable", "Disable"})
	// After a clause-taker, a singular noun may be the thing discussed; a
	// gerund or a plural-headed compound opens a clause.
	add(referenceWithContent, []string{"%s %s %s?"}, clauseTakers, nouns, []string{"is enabled", "matches /api",
		"before enabling TLS", "with headers and a timeout"})
	add(referenceNone, []string{"%s %s?"}, clauseTakers, []string{"caching is enabled", "caching works",
		"upstream health checks run", "route health checks are enabled", "load balancing is active"})
	// A dummy "it" with an auxiliary or adverb chain.
	add(referenceNone, []string{"%s %s?"}, []string{"Would it be possible", "Is it really possible", "Could it be safe",
		"Is it actually required"}, []string{"to reload Jul", "to validate a configuration"})
	// A dummy "it" stands for what follows.
	add(referenceNone, []string{"%s %s?"}, []string{"Is it possible", "Is it required", "Is it safe", "It's safe",
		"Is it recommended"}, []string{"to reload while serving traffic", "to validate a configuration"})
	return cases
}

func TestReferenceGrammarMatrix(t *testing.T) {
	cases := referenceGrammar()
	if len(cases) < 500 {
		t.Fatalf("grammar matrix = %d questions, want at least 500", len(cases))
	}
	s := testService(t, false, nil, nil, nil)
	for question, want := range cases {
		checkReferenceDecision(t, s, question, want)
	}
}

// checkReferenceDecision asserts one question's reference decision under
// every sentence ending, the carried turns it keeps, and how a fresh session
// treats it: a bare reference asks, a self-contained question never does, and
// a reference with content asks only when retrieval finds nothing for it.
func checkReferenceDecision(t *testing.T, s *service, question string, want referenceKind) {
	t.Helper()
	prior := Context{
		Turns:    []Turn{{Question: "A broader route wins when I expected an exact match. Why?", Answer: "The exact route is checked first."}},
		TopicIDs: []string{"route-selection"},
	}
	stem := strings.TrimRight(question, "?.! ")
	for _, variant := range []string{stem, stem + ".", stem + "?", stem + "!"} {
		if word, got := classifyReference(variant); got != want {
			t.Errorf("classifyReference(%q) = %d (word %q), want %d", variant, got, word, want)
			return
		}
	}
	if carried := effectiveContext(question, prior); (len(carried.Turns) == 1) != (want != referenceNone) {
		t.Errorf("%q: carried turns = %d, want kept=%t", question, len(carried.Turns), want != referenceNone)
	}
	_, fresh := s.prepareRequest(Request{Question: question}, s.build, "evaluation")
	asked := fresh.Status == statusClarification
	switch want {
	case referenceBare:
		word, _ := classifyReference(question)
		if !asked || !strings.Contains(fresh.Answer, `"`+word+`"`) {
			t.Errorf("%q: fresh = %s/%s %q, want a clarification naming %q", question, fresh.Status, fresh.Reason, fresh.Answer, word)
		}
	case referenceNone:
		if asked {
			t.Errorf("%q: self-contained question asked for clarification", question)
		}
	case referenceWithContent:
		// Asks exactly when retrieval alone finds nothing to look up.
		chosen := selectOpen(s.index.rank(question, nil, nil), s.build.Capabilities)
		nothing := matchCuratedQuestion(s.corpus, question, nil) == nil && len(chosen.topics) == 0 && len(chosen.missing) == 0
		if asked != nothing {
			t.Errorf("%q: fresh = %s/%s, want clarification=%t", question, fresh.Status, fresh.Reason, nothing)
		}
	}
}

// The classifier runs on every free-text question before any other check, so
// no input may make it panic.
func FuzzDanglingReference(f *testing.F) {
	for _, seed := range []string{"", "that", "that's", "it", "same", "the same", "How do I validate that",
		"Is it", "it is", "the same upstream as", "that route for", "above", "this", "’s"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, question string) {
		// Only a wholly elliptical question ("Why?") has no reference word.
		word, kind := classifyReference(question)
		if (kind == referenceNone && word != "") || (kind == referenceWithContent && word == "") {
			t.Fatalf("classifyReference(%q) = %q, %d", question, word, kind)
		}
	})
}

// Operator wordings outside the grammar matrix, labelled by how an operator
// means them. A follow-up must never drop its context, and a self-contained
// question must never stop at clarification in a fresh session; which of the
// two keeping kinds a follow-up gets, or whether a self-contained question
// keeps a removable turn, is left to the matrix.
func TestReferenceOperatorWordings(t *testing.T) {
	followUps := []string{
		"Can I configure a route that way?", "Will it fail to match /api?", "Can I use the former for WebSocket?",
		"How do I set up that route for TLS?", "Can I move that upstream to another listener?", "How do I attach a WAF rule to that route?",
		"How do I rename that upstream?", "How do I add a header to that route?", "How do I apply rate limits to that route?",
		"How do I disable that listener?", "Can I route traffic through that upstream?", "Does that route need a timeout?",
		"Is that route checked first?", "Why is that upstream marked down?", "What happens if that backend fails?",
		"Can that listener serve HTTP/3?", "How do I test that config?", "Should that route use a prefix match?",
		"How do I check that upstream?", "How do I verify that route?", "How do I make sure that route works?",
		"How do I confirm that listener is up?", "How do I check that backend is healthy?",
		"Will it break existing routes?", "Does it support WebSocket?", "Can it handle gRPC?", "Will it reload automatically?",
		"Does it need a restart?", "Can it be reloaded without downtime?", "Is it safe for production?", "Is it enabled by default?",
		"How do I turn it off?", "Can I disable it for one route?", "Where is it configured?", "Why does it return 404?",
		"Can you show that again?", "How do I check that it works?", "Does it work?", "What about TLS?", "How about the listener?", "Or should I use a prefix route?", "What about the other one?", "And for upstreams?", "How about TLS for it?",
		"Can I use the same timeout for that route?", "Do I need the same setting on the upstream?", "Is the same true for listeners?",
		"Can I apply the same to upstreams?", "What did you say about retries earlier?", "Can I use the route you mentioned?",
		"How do I do this for upstreams?", "Is this supported on Windows?", "How do I undo these changes?", "Are those routes checked in order?",
		"Can I configure those upstreams with retries?", "What does that error mean?", "Why did that reload fail?",
		"How do I fix that?", "Is that why the route matched?", "Can I make it faster?", "How do I make them use TLS?",
		"Does the latter support retries?", "Is the former faster?", "Can I combine them?", "Should I use it with the importer?",
		"Is it the right approach?", "How do I configure its timeout?", "What is its default?", "Can I reuse the previous route?",
		"Can I go back to the earlier config?", "Is the above config valid?", "Why does the route from before not match?",
		"How do I do that with the CLI?", "How do I do that in the Console?", "Can I do that without restarting?",
		"Would that work with HTTP/3?", "Could that cause a loop?", "Is that also true for gRPC?",
		"Who was the former maintainer?",
		// The final executed review's lost follow-ups.
		"Is that the default?", "Is that the right route?", "What if that fails?", "When that happens, what do I do?",
		"How do I ensure that rule runs first?", "What are their defaults?", "Is it safe to enable?",
		"HOW DO I VALIDATE THAT?", "Can I use the same upstream as well?", "Thanks Jul, can you explain it again?",
		"Does it matter?", "Is it safe to turn on?", "How do I add headers to their routes?",
		"How do I verify that route serves traffic?",
		// The redesign review's lost follow-ups.
		"Does that also affect WebSocket connections?", "Does that still work after a reload?", "Can I make that the default?",
		"Can I call that the fallback?", "Do upstreams need the same?", "Why?", "How?", "With TLS?", "On Windows?",
		"Anything else?", "Does that only apply to HTTP/2?",
		"Which is that route?", "What is that route for?", "Can I go back to the earlier config?",
		// The fourth executed review: fillers, lead-ins, fragments and choices.
		"Ok why?", "Hmm, why?", "Wait, why?", "Why exactly?", "Can you elaborate?", "Please elaborate.",
		"Can you clarify?", "What do you mean?", "What did you mean?", "Can you give an example?", "Example?",
		"Is there another way?", "Any alternatives?", "What next?", "Otherwise?",
		"OK, and how do I reload?", "OK and for upstreams?", "Thanks, and for listeners?", "Cool, and with TLS?",
		"Great. And for gRPC?", "Ok. What about upstreams?", "Perfect, and for upstreams?", "So how do I do that?",
		"Then how does it reload?", "Via the admin API?", "Even with HTTP/2?", "Using TOML?",
		"Including WebSocket?", "Instead of a prefix route?", "Just for one route?",
		"Should I reload instead?", "Should I restart instead?", "Can I use TOML instead?",
		"Can I use a prefix route instead?", "Is HTTP/2 better instead?", "Did you say that routes preserve headers?",
		"Is the first approach in the list safe?", "Is the second option in the answer better?",
		"Is the second approach on the list faster?", "Do you and the docs mean the same thing?",
		"So how do I reload?", "So do I restart?", "So what should I set?", "So what do I change?",
		"Then what should I set?", "Then what do I change?", "So which port?", "So why does the reload fail?",
		"So how long should the timeout be?", "So should I use HTTP/3?", "Then do I need a certificate?",
		"So TLS is required?", "Are you saying that the route is shadowed?", "What do you recommend instead?", "Why not use a prefix route instead?",
		"Reloading instead?", "Only for /api?",
		"Which one should I pick?", "The first one?", "The second option?", "Does it matter which one I use?",
		"What did you mean by shadowed?", "Your suggestion doesn't work.",
		// Guards on the fourth review's fixes.
		"What else do I need for TLS?", "Can I enable retries, for that upstream, too?",
		"Why did the earlier reload fail?", "Can I give that a timeout and reload?",
		"Can I set that as the default and restart?", "Is that, in production, safe?",
		// The fifth executed review: acknowledgements, choices, anaphoric "one",
		// fragments and verb objects keep the earlier turn.
		"Makes sense - does it support HTTP/3?", "Understood; how do I enable it?", "Noted; is it on by default?",
		"Good point; does it also cover WebSocket?", "Interesting: why does it fail on reload?",
		"Gotcha - how do I turn it off?", "Ah... how do I turn it off?", "Sorry: does it need a restart?",
		"Follow-up: is it safe in production?", "Quick follow-up - does it support gRPC?",
		"Fair enough; can I disable them?", "Agreed; can I enable it per route?", "Oh: is it enabled by default?",
		"Which is better?", "Which is faster?", "Which should I use?", "What would you recommend?",
		"Which do you recommend?", "What do you suggest?", "What's your recommendation?", "Which runs first?",
		"Which one wins?", "Can I, for both, add retries?", "Can I, for each, set a timeout?",
		"Can I, for either, enable TLS?", "Can I, like you said, skip the reload?",
		"Can I give that a timeout that is longer?", "Should I give that a name that is unique?",
		"Can I assign that a priority which is higher than the default?",
		"Can you make that the default for routes that are new?", "Doing that will break routes?",
		"Changing that would require a restart?", "Enabling that will affect gRPC?", "Undoing that would be safe?",
		"If I change that will Jul reload?", "Can I use a different one?", "Is there a newer one?",
		"Should I create a new one?", "Do the old ones still work?", "Is the new one faster?",
		"Does the second option need TLS?", "Can I use the second option with TLS?", "Is the first approach faster?",
		"Does the last command need sudo?", "Can you repeat the last step?", "Even when the upstream is down?",
		"Even if TLS is disabled?", "Only if retries are enabled?", "Unless I restart?", "When using HTTP/3?",
		"While the reload is running?", "Because of the timeout?", "Due to the timeout?", "Just the admin API?",
		"Through the Console or the CLI?", "For the /api route as well?", "So the exact route wins?",
		"So I should use a prefix route?", "Then I need to restart?",
		"Is it fast enough to handle 10k requests per second?", "Is it able to proxy gRPC?",
		"Is it ready to serve traffic?", "Using TOML?", "Got it.", "What is the default one?",
		"Jul routes that request to which upstream?", "Can I set a timeout for each?", "Do both need TLS?", "Why?",
		"How do I validate that?", "Ok why?", "OK, and for upstreams?", "Why does that route have priority?",
		"Can I enable retries, for that upstream, too?",
		// The sixth executed review.
		"So that means I have to reload?", "Instead of restarting the whole server?", "Reloading instead?",
		"For gRPC upstreams behind a load balancer in production on Kubernetes?",
		// The seventh executed review: a bare pronoun with a generic verb.
		"Is it supported?", "Does it work?", "Why does it fail?",
	}
	selfContained := []string{
		// The seventh executed review: "how" before a topic names it.
		"How HTTP/3 works?", "How routing works?", "How reload works?", "How TLS works?",
		"How do I configure a reverse proxy?", "How do I validate a configuration?", "Is it possible to reload Jul without downtime?",
		"Would it be possible to reload Jul?", "Is it safe to reload while serving traffic?", "It is required to set a timeout?",
		"Is it necessary to restart after changing TLS?", "Is it recommended to enable HTTP/3?", "Is it true that routes are checked in order?",
		"How do I check that the configuration is valid?", "How do I verify that retries are enabled?", "How do I confirm that gRPC is enabled?",
		"How do I make sure that caching works?", "How do I ensure that TLS certificates renew?", "How can I be sure that HTTP/3 is negotiated?",
		"How do I check that requests reach the upstream?", "How do I test that headers are forwarded?", "How do I see that the reload succeeded?",
		"How do I verify that WebSocket upgrades work?", "How can I tell that a route matched?", "How do I check that each route has a timeout?",
		"How do I verify that all upstreams are healthy?", "How do I confirm that Jul is running?",
		"Is there a route that matches every path?", "Is there a setting that limits body size?", "Is there an option that disables retries?",
		"What is the setting that controls timeouts?", "Which route that matches /api wins?", "How do I find routes that never match?",
		"How do I write a rule that blocks bots?", "Can I add a header so that the upstream sees the client IP?",
		"Can two routes use the same port?", "Can the admin API use the same port as the proxy listener?", "Can I use the same port for HTTP and HTTPS?",
		"Do all routes share the same timeout?", "Can multiple upstreams have the same name?", "Are the timeouts the same for all routes?",
		"Does the previous version support HTTP/3?", "Can I bind ports above 1024?", "Are earlier releases affected?",
		"Can I roll back to the previous release?", "How do I see the previous configuration revision?",
		"I set a timeout on an upstream but it is ignored. Why?", "I enabled HTTP/3 but it does not work. Why?",
		"When a route matches, does it keep the host header?", "I added a route and it returns 404. Why?",
		"I configured two upstreams. How do I balance them?", "How do I enable caching and test it?", "My upstream is down; how do I find out why it failed?",
		"What is the difference between a prefix route and an exact route?", "How do I import an nginx config?", "What does jul check do?",
		"How do I see the serving state?", "What does reload do if validation fails?", "How do I configure retries for an upstream?",
		"How do I add a response header?", "How do I set a 5s timeout on a route?", "How does route priority work?",
		"Why does a broader route win over an exact one?", "How do I enable the admin console?", "Where are access logs written?",
		"How do I rotate TLS certificates?", "What is the default timeout?", "Can I use environment variables in the config?",
		"How do I run jul diff?", "How do I apply a plan?", "What does jul status show?",
		// The final executed review's blocked self-contained questions.
		"HOW DO I CHECK THAT THE CONFIGURATION IS VALID?", "How do I verify that only admins can reload?",
		"How do I check that both listeners are up?", "Does it seem possible to reload Jul?",
		"Does it matter whether retries are on?", "Is it a good idea to enable retries?", "Is it worth enabling HTTP/3?",
		"Can I use the same port as nginx?", "How do I validate the config before reloading it?",
		"Jul crashes on reload, how do I debug it?", "Is it safe to reload?", "Why do routes ignore their timeouts?",
		// The redesign review's blocked self-contained questions.
		"How do I list routes and sort them by priority?", "Does it matter which order routes are listed in?",
		"It seems reloads are slow. How do I profile Jul?", "What does it mean when a route is shadowed?",
		"How does Jul pick its default listener?", "Is the config format the same across releases?",
		"Can I preview changes before applying them?", "How do I check that... the config is valid?", "What is Jul?",
		"How do I check that … the config is valid?",
		"What route that matches /api has priority?", "How do I restore an earlier revision?",
		// The fourth executed review: constructions that blocked or kept turns.
		"Is it worth using HTTP/3?", "Is it worth doing a dry run before reload?",
		"Is it a problem if two routes overlap?", "Is it an issue if routes overlap?",
		"Is it a problem when the upstream is slow?", "Is it possible, in production, to reload Jul?",
		"Is it, in general, safe to reload Jul?", "Is it possible, without root, to bind port 80?",
		"TLS - how do I enable it?", "TLS... how do I enable it?", "Caching - how do I turn it on?",
		"Retries — how do they work?", "Timeouts: how do they work?", "Route priority: how is it decided?",
		"Can Jul detect that an upstream is down?", "How do I tell Jul that an upstream is down?",
		"What if I forget that the timeout is per route?", "How do I view earlier reloads?",
		"How do I view the history of earlier reloads?", "What else can Jul do besides proxying?",
		"Is it common practice to run Jul behind a CDN?",
		"Is it worth the effort to migrate from nginx?", "I wrote a rule to block bots but it blocks everyone. Why?",
		"Which of these is faster: HTTP/2 or HTTP/3?", "Which of these is better: prefix or exact routes?",
		"How do I drop requests that time out?", "How do I strip headers that contain secrets?",
		"Is it good practice to run Jul as root?", "How long does it take to reload?",
		"Thanks! How do I enable caching?", "Is there another way to reload Jul?",
		// The fifth executed review: these stay self-contained.
		"Got it. Does Jul support HTTP/3?", "Got it! How do I add TLS to a listener?",
		"Got it, thanks. How do I enable caching?", "Is it safe, during peak traffic, to reload Jul?",
		"Is it possible, during a reload, to keep connections open?", "Is it safe, while serving traffic, to reload Jul?",
		"Is it possible, if needed, to roll back a config?", "Is it safe, given heavy load, to enable retries?",
		"Can Jul warn me that a certificate expires soon?", "Does it make a difference whether retries are on?",
		"Running Jul in Docker?", "Migrating from nginx?", "Upgrading from 1.2 to 1.3?", "Caching support?",
		"Which one of the listeners handles TLS?", "Which one is faster, HTTP/2 or HTTP/3?",
		"How do I route everything else to the default upstream?", "Can I give each route its own timeout?",
		"Can I configure Jul so that it reloads automatically?", "I upgraded Jul and now it fails to start. Why?",
		"That worked, thanks. How do I add a header?", "Thanks, that worked. How do I add a header?",
		"Can I log requests that fail?", "Can I reject requests that lack a Host header?",
		"Quick question: how do I enable TLS?", "Which is the default load balancing policy?",
		"What do you recommend for rate limiting?", "Which is faster, HTTP/2 or HTTP/3?",
		"Which of the listeners is faster?", "What is the first step to set up TLS?",
		"Can I verify that the route that matches /api is used?", "Can I verify that the route that I configured is used?",
		"If I change the timeout, will Jul reload?", "When does Jul reload the config?", "When is a route shadowed?",
		"If TLS is disabled, does Jul redirect to HTTPS?", "Is the new listener faster than the old listener?",
		"How do I configure a new upstream?", "Can I create a new route?", "How does Jul pick the first matching route?",
		"Does Jul log the last request?", "Does Jul support HTTP/3?", "How do I enable caching?",
		// The sixth executed review: clause links, named options, "each" with a
		// verb, long questions after "so", and HTTP responses.
		"Can I validate routes before they are applied?", "How do I test certificates before they expire?",
		"Can Jul retry requests until they succeed?", "How do I drain upstreams after they fail health checks?",
		"Does Jul buffer request bodies before it forwards them?", "Can I inspect headers before Jul forwards them?",
		"How do I renew a certificate before it expires?", "Can I rewrite responses before they reach the client?",
		"Can I rewrite upstream responses before they reach the client?",
		"How do I log requests once they are rejected by the WAF?", "Which is faster, gzip or brotli?",
		"Which is better for static files: caching or compression?",
		"Which matches first, an exact route or a prefix route?", "Which is safer for production: hot reload or restart?",
		"Which is preferable for /static, a prefix route or a regex route?",
		"Which comes first in the request pipeline, WAF or rate limiting?",
		"Which is better for APIs: caching or rate limiting?",
		"Which should I use for sessions, sticky routing or a shared cache?",
		"Which is more secure, mTLS or token authentication?", "Which wins, the route timeout or the upstream timeout?",
		"Which runs first, rewrite or redirect?", "Which is better: a prefix route or an exact route?",
		"Which do you recommend for Kubernetes, a DaemonSet or a Deployment?", "Which is better, nginx or jul?",
		"Which is faster: memory or disk?", "Which is safer, reload or restart?", "Which is better, retries or hedging?",
		"Which is better for TLS, certbot or the built-in ACME client?",
		"Which one is the default, round robin or random?", "Can each route have its own timeout?",
		"Can each listener have its own certificate?", "Can each tenant have its own WAF policy?",
		"What does each field in the access log mean?", "What does each column in the routes table mean?",
		"So how do I enable HTTP/3 in Jul?", "Then how do I reload the config without downtime?",
		"So what is the default upstream timeout?", "So is HTTP/3 enabled by default?",
		"Then does Jul need a restart after changing the listener port?", "OK so how do I configure rate limiting?",
		"Alright, so how do I enable caching for /static?",
		// The sixth review's re-check: a question after "so"/"then" stands on
		// its own words.
		"So how do I add a route?", "So how does Jul pick an upstream?", "So how do I enable TLS?",
		"So how do I reload Jul?", "Then what is a route?", "So what is HTTP/3?", "So what is Jul?",
		"Then how do I enable caching?", "Can I see the previous command history?",
		"Can Jul return 404 instead?", "Why does Jul return 502 instead?",
		"Why does my route return the default page instead?", "Why is the request sent to the fallback upstream instead?",
		"Why does Jul serve HTTP/1.1 instead?", "My route matches /api/v1 instead. Why?",
		"Why is the admin listener bound to localhost instead?", "Can Jul log to stdout instead?",
		"Does Jul use the system resolver instead?", "Why are requests going to port 80 instead?",
		"How do I inspect the previous response headers in the access log?",
		"Is the same response served from cache to every client?", "Can Jul return the same response for HEAD and GET?",
		"Caching API responses: is it safe?", "Caching upstream responses: is it safe?",
		"Does Jul guarantee that retries preserve headers?", "I read that Jul supports HTTP/3; how do I enable it?",
		"Can HTTP and HTTPS share the same listener?", "Can I use the same certificate for the admin API and the proxy?",
		"Which wins if a route and a location both set a timeout?", "What is the first option in the reload menu?",
		"How do I run more than one Jul instance on the same host?", "Which is the best way to expose metrics?",
	}
	s := testService(t, false, nil, nil, nil)
	for _, question := range followUps {
		if word, kind := classifyReference(question); kind == referenceNone {
			t.Errorf("%q: follow-up classified self-contained (word %q)", question, word)
		}
	}
	for _, question := range selfContained {
		if word, kind := classifyReference(question); kind != referenceNone {
			t.Errorf("%q: self-contained question kept earlier turns (word %q)", question, word)
		}
		if _, fresh := s.prepareRequest(Request{Question: question}, s.build, "evaluation"); fresh.Status == statusClarification {
			t.Errorf("%q: self-contained question asked for clarification: %s", question, fresh.Answer)
		}
	}
}

func TestExcludedCapabilityIsNotThePrerequisite(t *testing.T) {
	for question, want := range map[string]string{
		"How do I configure a reverse proxy without using WebAssembly?":                   "how do i configure a reverse proxy",
		"Don't use wasm; how do I rewrite a header?":                                      "how do i rewrite a header",
		"Rather than QUIC, how do I serve HTTP/2?":                                        "how do i serve http/2",
		"How do I write a WebAssembly plugin?":                                            "How do I write a WebAssembly plugin?",
		"Without WASM":                                                                    "Without WASM",
		"How do I run a reverse proxy without using either WAF or WebAssembly?":           "how do i run a reverse proxy",
		"How do I run a reverse proxy without enabling the optional WebAssembly plugins?": "how do i run a reverse proxy",
		"Without WAF, WASM or Brotli, how do I cache responses?":                          "how do i cache responses",
		"How do I proxy without WAF and with WebAssembly plugins?":                        "how do i proxy and with webassembly plugins",
		"How do I configure a reverse proxy with no WAF or WebAssembly?":                  "how do i configure a reverse proxy",
		"How do I configure a reverse proxy with WAF disabled?":                           "how do i configure a reverse proxy",
		"How do I cache responses with WAF and WASM plugins turned off?":                  "how do i cache responses",
		"How do I configure a reverse proxy with WAF not enabled?":                        "how do i configure a reverse proxy",
		"How do I configure a reverse proxy with WAF and WebAssembly both disabled?":      "how do i configure a reverse proxy",
	} {
		if got := withoutExclusions(question); got != want {
			t.Errorf("withoutExclusions(%q) = %q, want %q", question, got, want)
		}
	}
	for question, want := range map[string]string{
		"How do I configure a reverse proxy without using WebAssembly?":                    "",
		"Can I run WASM plugins, or should I avoid wasm entirely?":                         "wasm_plugins",
		"Can I use WebAssembly plugins without the Console?":                               "wasm_plugins",
		"How do I avoid the WAF on one location and transcode on another?":                 "grpc",
		"How do I run a reverse proxy without using either WAF or WebAssembly?":            "",
		"How do I run a reverse proxy without enabling the optional WebAssembly plugins?":  "",
		"How do I run a reverse proxy with neither WAF nor WASM?":                          "",
		"How do I proxy without WAF and with WebAssembly plugins?":                         "wasm_plugins",
		"Without WAF, how do I load WebAssembly plugins?":                                  "wasm_plugins",
		"How do I avoid errors when using WebAssembly?":                                    "wasm_plugins",
		"How do I run a proxy without WAF rules, using WebAssembly instead?":               "wasm_plugins",
		"How do I configure a reverse proxy with no WAF or WebAssembly?":                   "",
		"How do I configure a reverse proxy with WAF disabled?":                            "",
		"How do I cache responses with WAF and WASM plugins turned off?":                   "",
		"How do I configure a reverse proxy with WAF off and WebAssembly plugins?":         "wasm_plugins",
		"How do I configure a reverse proxy with WAF enabled?":                             "waf",
		"How do I configure a reverse proxy with WAF not enabled?":                         "",
		"How do I configure a reverse proxy with WAF and WebAssembly both disabled?":       "",
		"How do I configure a reverse proxy with WAF never turned on?":                     "",
		"How do I configure a reverse proxy with WAF set to off?":                          "",
		"How do I configure a reverse proxy with disabled WAF and WASM?":                   "",
		"How do I configure a reverse proxy with WAF entirely switched off?":               "",
		"How do I configure a reverse proxy with WAF not enabled and WebAssembly plugins?": "wasm_plugins",
		"How do I configure a reverse proxy with WAF both enabled and tuned?":              "waf",
		"How do I configure a reverse proxy with WAF not blocking requests?":               "waf",
		"Why is WAF not enabled on my route?":                                              "waf",
		"Why is WAF disabled on my route?":                                                 "waf",
		"Why does WAF return no response?":                                                 "waf",
	} {
		if got := strings.Join(namedCapabilities(question), ","); got != want {
			t.Errorf("namedCapabilities(%q) = %q, want %q", question, got, want)
		}
	}
}

// TestCapabilityMentionKinds classifies each way a question can mention a
// capability: required (the answer depends on it), optional (wanted only
// where compiled), excluded, and incidental (its name's words occur apart).
func TestCapabilityMentionKinds(t *testing.T) {
	for question, want := range map[string][2]string{
		"How do I set up HTTP/3 while leaving WAF disabled?":                                                 {"http3", ""},
		"How do I enable HTTP/3 and keep WebAssembly plugins turned off?":                                    {"http3", ""},
		"How does caching behave when WAF is disabled?":                                                      {"", ""},
		"How do I set up HTTP/3, but WAF off?":                                                               {"http3", ""},
		"How do I set up HTTP/3 with WAF?":                                                                   {"http3,waf", ""},
		"How do I keep WAF enabled?":                                                                         {"waf", ""},
		"How do I get WAF disabled?":                                                                         {"waf", ""},
		"Is WAF disabled when HTTP/3 is enabled?":                                                            {"http3,waf", ""},
		"How do I set up HTTP/3, optionally with WAF?":                                                       {"http3", "waf"},
		"How do I enable HTTP/3 with WAF if available?":                                                      {"http3", "waf"},
		"How do I proxy with or without WebAssembly plugins?":                                                {"", "wasm_plugins"},
		"How do I use WAF, optionally with WASM, and require WAF everywhere?":                                {"waf", "wasm_plugins"},
		"How do I enable WAF if available and why is WAF blocking?":                                          {"waf", ""},
		"How do I configure WAF if possible?":                                                                {"waf", ""},
		"How do I configure WAF (if possible)?":                                                              {"waf", ""},
		"How do I enable HTTP/3 and configure WAF if available?":                                             {"http3", "waf"},
		"Can I serve HTTP/3 traffic, also WAF if available?":                                                 {"http3", "waf"},
		"How do I set up HTTP/3? WAF if available.":                                                          {"http3", "waf"},
		"How do I set up HTTP/3 behind a WAF if available?":                                                  {"http3", "waf"},
		"How do I serve HTTP/3 if supported?":                                                                {"http3", ""},
		"How do I tune WAF rules if available?":                                                              {"waf", ""},
		"How do I tune and harden WAF rules if available?":                                                   {"waf", ""},
		"How do I monitor WAF if available?":                                                                 {"waf", ""},
		"How do I set up a reverse proxy and WAF if available?":                                              {"", "waf"},
		"How do I put my site behind WAF if available?":                                                      {"", "waf"},
		"How do I tune caching? WAF if available.":                                                           {"", "waf"},
		"How do I configure? WAF if available.":                                                              {"waf", ""},
		"How do I install, configure and enable WAF if available?":                                           {"waf", ""},
		"How do I deploy, configure and enable WAF if supported?":                                            {"waf", ""},
		"How do I enable caching and WAF if available?":                                                      {"", "waf"},
		"How do I enable caching, WASM plugins if available?":                                                {"", "wasm_plugins"},
		"With WAF if available, how do I configure caching?":                                                 {"", "waf"},
		"Using WASM plugins where supported, how do I rewrite headers?":                                      {"", "wasm_plugins"},
		"How do I configure, with WAF if available, a reverse proxy?":                                        {"", "waf"},
		"Behind a WAF if available, how do I set up a reverse proxy?":                                        {"", "waf"},
		"How do I run Jul behind a WAF if available?":                                                        {"", "waf"},
		"How do I start Jul with HTTP/3 if available?":                                                       {"", "http3"},
		"How do I deploy Jul with ACME if available?":                                                        {"", "acme"},
		"How do I configure WAF if available on my site?":                                                    {"waf", ""},
		"How do I set up a reverse proxy protected by WAF if available?":                                     {"", "waf"},
		"How do I configure a reverse proxy in front of WAF if available?":                                   {"", "waf"},
		"How do I configure rate limiting on top of WAF if available?":                                       {"", "waf"},
		"How do I configure caching as well as WAF if available?":                                            {"", "waf"},
		"How do I start using WAF if available?":                                                             {"waf", ""},
		"How do I get started with WAF if available?":                                                        {"waf", ""},
		"WAF if available, how do I configure it?":                                                           {"waf", ""},
		"How do I set up a reverse proxy with the WAF if available?":                                         {"", "waf"},
		"How do I route application traffic to a web server through a firewall?":                             {"", ""},
		"Which firewall sits in front of my web application?":                                                {"", ""},
		"How do I configure Web Application Firewalls?":                                                      {"waf", ""},
		"How do I configure the web application firewall?":                                                   {"waf", ""},
		"How do I set up Let’s Encrypt?":                                                                     {"acme", ""},
		"How do I deploy Jul on Kubernetes?":                                                                 {"", ""},
		"How do I discover upstreams from Kubernetes?":                                                       {"kubernetes", ""},
		"Does DNS discovery work in Kubernetes?":                                                             {"", ""},
		"Can I use Consul service discovery on Kubernetes?":                                                  {"consul", ""},
		"Consul discovery on Kubernetes":                                                                     {"consul", ""},
		"Can I use dns_srv discovery on Kubernetes?":                                                         {"", ""},
		"How does Kubernetes service discovery work?":                                                        {"kubernetes", ""},
		"How do I proxy without WAF/WASM?":                                                                   {"", ""},
		"How do I set up WAF/WASM?":                                                                          {"waf,wasm_plugins", ""},
		"For the admin Console OIDC callback, what redirect URI must I register with the identity provider?": {"console", ""},
		"How does the admin Console's global traffic policy take precedence?":                                {"console", ""},
		"Where in the admin Console can I inspect operational diagnostics?":                                  {"console", ""},
		"How do I keep the WAF off for the /health route?":                                                   {"waf", ""},
		"How do I configure a reverse proxy and keep WAF off?":                                               {"", ""},
		"I don't have WAF enabled, how do I turn it on?":                                                     {"waf", ""},
		"We don't have WAF, how do I proxy to a backend?":                                                    {"", ""},
		"We don't use WAF, WASM is what we need. How do I load one?":                                         {"wasm_plugins", ""},
	} {
		required, optional := capabilityMentions(question)
		if got := [2]string{strings.Join(required, ","), strings.Join(optional, ",")}; got != want {
			t.Errorf("capabilityMentions(%q) = %q, want %q", question, got, want)
		}
	}
	for question, want := range map[string]string{
		"How do I set up HTTP/3, optionally with WAF?":           "how do i set up http/3",
		"Optionally with WAF?":                                   "Optionally with WAF?",
		"How do I proxy, optionally with HTTP/3 or WAF?":         "how do i proxy optionally with http/3 or",
		"How do I set up HTTP/3 with WAF?":                       "How do I set up HTTP/3 with WAF?",
		"Where do I put the Web Application Firewall config?":    "where do i put the web application firewall waf config",
		"How do I route traffic to a web server via a firewall?": "How do I route traffic to a web server via a firewall?",
	} {
		if got := lookupQuestion(question, map[string]bool{"http3": true}); got != want {
			t.Errorf("lookupQuestion(%q) = %q, want %q", question, got, want)
		}
	}
	if _, left := lookupTerms("Optionally with WAF?", map[string]bool{"http3": true}); left {
		t.Error("lookupTerms left words of an optional span naming only a missing capability")
	}
	if _, left := lookupTerms("How do I set up HTTP/3?", map[string]bool{"http3": true}); !left {
		t.Error("lookupTerms dropped a question with nothing optional")
	}
	if got, _ := rankingTerms("How do I monitor latency without OpenTelemetry traces?", nil); !strings.Contains(got, "opentelemetry") {
		t.Errorf("rankingTerms dropped the excluded feature's name: %q", got)
	}
	if got, _ := lookupTerms("How do I monitor latency without OpenTelemetry traces?", nil); strings.Contains(got, "opentelemetry") {
		t.Errorf("lookupTerms kept the excluded feature's name: %q", got)
	}
	for question, want := range map[string]string{
		"How do I proxy without having to enable WAF & WASM?":                                "waf,wasm_plugins",
		"How do I proxy when WAF isn't enabled?":                                             "waf",
		"How do I set up HTTP/3 without WAF?":                                                "waf",
		"How do I set up WAF?":                                                               "",
		"We don't have WAF, how do I proxy?":                                                 "waf",
		"I don't have WAF, how do I get it?":                                                 "",
		"Without Brotli, how do I get it to compress responses?":                             "brotli",
		"How do I avoid ACME rate limits?":                                                   "",
		"Why is my browser not using HTTP/3?":                                                "",
		"Are clients not using QUIC?":                                                        "",
		"Are we not using WAF?":                                                              "waf",
		"How do I proxy, not using WAF?":                                                     "waf",
		"How do I proxy without WAF enabled?":                                                "waf",
		"How do I avoid WAF?":                                                                "waf",
		"How do I configure a no-WAF reverse proxy?":                                         "waf",
		"Our upstreams don't use WAF; how do I add them to a pool?":                          "waf",
		"Without WAF, how do I enable it to rewrite headers?":                                "waf",
		"I don't have WAF yet, how do I turn it on?":                                         "",
		"We don't have WAF yet, how do I add an optional one?":                               "",
		"How do I monitor latency without OpenTelemetry traces?":                             "otel",
		"How do I load balance without Consul yet?":                                          "consul",
		"How do I compress responses without Brotli first?":                                  "brotli",
		"How do I set up rate limiting without WAF protection?":                              "waf",
		"How do I avoid WebAssembly plugin timeouts?":                                        "",
		"How do I avoid ACME HTTP-01 challenge errors?":                                      "",
		"How do I avoid Kubernetes endpoint churn?":                                          "",
		"How do I avoid zstd compression overhead?":                                          "",
		"How do I load balance without Consul yet, to stop errors?":                          "consul",
		"How do I throttle clients without WAF using rate limits?":                           "waf",
		"How do I reduce latency without HTTP/3 by tuning timeouts?":                         "http3",
		"How do I avoid WASM memory leaks?":                                                  "",
		"How do I avoid WAF entirely?":                                                       "waf",
		"How do I proxy without WAF rules engine errors?":                                    "",
		"How do I renew certificates without ACME downtime?":                                 "",
		"How do I rotate certificates without ACME interruptions?":                           "",
		"How do I reload rules without WAF downtime?":                                        "",
		"How can I discover upstreams and avoid a Consul dependency?":                        "consul",
		"How do I serve HTTPS and avoid an ACME dependency?":                                 "acme",
		"How do I extend jul and avoid WASM lock-in?":                                        "wasm_plugins",
		"How do I avoid WAF blocking uploads?":                                               "",
		"How do I avoid WAF rejecting legitimate requests?":                                  "",
		"How do I proxy without WAF interfering?":                                            "",
		"How do I renew certificates without ACME failing?":                                  "",
		"How do I serve HTTPS without ACME? Failing that, how do I use my own certificate?":  "acme",
		"How do I configure a reverse proxy without WAF (or WebAssembly)?":                   "waf,wasm_plugins",
		"How do I configure a reverse proxy with WAF (and WASM) disabled?":                   "waf,wasm_plugins",
		"How do I proxy with WAF (disabled)?":                                                "waf",
		"How do I proxy with WAF (enabled)?":                                                 "",
		"Without WAF. Or WebAssembly. How do I configure a reverse proxy?":                   "waf,wasm_plugins",
		"How do I configure a reverse proxy without WAF; or WASM?":                           "waf,wasm_plugins",
		"How do I proxy without WAF. And how do I add TLS?":                                  "waf",
		"How do I serve HTTPS without ACME? And HTTP/3 too?":                                 "acme",
		"Without Brotli. And zstd compression, how does it work?":                            "brotli",
		"Without Brotli. Or zstd compression, how does it work?":                             "brotli",
		"I run Jul with Consul. Removed services still get traffic, why?":                    "",
		"Running with WASM plugins. Unused plugins, do they cost memory?":                    "",
		"I'm running with WAF. Off-peak traffic gets 403s, why?":                             "",
		"We don't use WAF. Nor WASM. How do I proxy?":                                        "waf,wasm_plugins",
		"I want WAF. Or is WebAssembly better?":                                              "",
		"How do I configure rate limiting (without WAF) and WebAssembly plugins?":            "waf",
		"How do I run Jul with Consul (and WAF disabled)?":                                   "waf",
		"How do I enable Brotli (without zstd) and HTTP/3?":                                  "zstd",
		"How do I set up a reverse proxy (no WAF)?":                                          "waf",
		"How do I set up a reverse proxy without (WAF or WebAssembly)?":                      "waf,wasm_plugins",
		"How do I set up a reverse proxy, without (the) WAF?":                                "waf",
		"How do I set up a reverse proxy without the (WAF)?":                                 "waf",
		"How do I configure a reverse proxy (no WebAssembly plugins)?":                       "wasm_plugins",
		"How do I configure a reverse proxy (WebAssembly plugins disabled)?":                 "wasm_plugins",
		"How do I configure a reverse proxy (both WAF and WebAssembly disabled)?":            "waf,wasm_plugins",
		"How do I configure a reverse proxy (no WAF, no WebAssembly)?":                       "waf,wasm_plugins",
		"How do I configure a reverse proxy (no WAF rules or WASM plugins)?":                 "waf,wasm_plugins",
		"How do I configure a reverse proxy (no external WAF)?":                              "waf",
		"How do I configure a reverse proxy (no WAF or)?":                                    "",
		"How do I configure a reverse proxy (neither WAF nor WebAssembly)?":                  "waf,wasm_plugins",
		"How do I set up a reverse proxy with WAF (if available)?":                           "",
		"How do I configure a reverse proxy (WAF enabled)?":                                  "",
		"How do I configure a reverse proxy (WAF and WebAssembly)?":                          "",
		"How do I configure a reverse proxy (no WAF, with WebAssembly)?":                     "",
		"How do I set up a reverse proxy (WAF and WASM turned off)?":                         "waf,wasm_plugins",
		"How do I proxy with WAF (not enabled)?":                                             "waf",
		"How do I set up a reverse proxy (e.g. WAF)?":                                        "",
		"How do I configure a reverse proxy without WAF (or WASM?":                           "waf,wasm_plugins",
		"How do I serve HTTPS without ACME (failing over to a manual certificate)?":          "acme",
		"How do I configure the proxy without WASM; returning custom headers is all I need.": "wasm_plugins",
		"How do I configure a reverse proxy without WAF... or WebAssembly?":                  "waf,wasm_plugins",
		"How do I proxy without WAF blocking uploads?":                                       "",
		"How do I proxy without WAF using rate limits failing?":                              "waf",
		"How do I load balance without a Consul dependency?":                                 "consul",
		"How do I serve static files while avoiding Brotli during development?":              "brotli",
		"How do I compress responses avoiding zstd keeping gzip?":                            "zstd",
		"How do I configure upstreams avoiding Consul leaving static backends?":              "consul",
		"How do I proxy gRPC avoiding Consul during testing?":                                "consul",
		"How do I compress responses avoiding Brotli serving gzip?":                          "brotli",
		"How do I serve HTTPS avoiding ACME bringing my own certificates?":                   "acme",
		"How do I throttle clients avoiding WAF applying rate limits?":                       "waf",
		"How do I add auth while avoiding WASM writing Go middleware?":                       "wasm_plugins",
		"How do I avoid WAF interfering with uploads?":                                       "",
		"How do I avoid Coraza flagging JSON bodies?":                                        "",
	} {
		if got := strings.Join(excludedCapabilities(question), ","); got != want {
			t.Errorf("excludedCapabilities(%q) = %q, want %q", question, got, want)
		}
	}
	if _, err := evaluationProfile("lean+nope"); err == nil {
		t.Error("evaluationProfile accepted an unknown capability")
	}
	if _, err := evaluationProfile("http3"); err == nil {
		t.Error("evaluationProfile accepted a profile without a base")
	}
}
