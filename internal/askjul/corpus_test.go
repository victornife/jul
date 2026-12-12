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
	"sort"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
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

type evaluationPack struct {
	Version               int                   `toml:"version"`
	ProviderAnswerQuality string                `toml:"provider_answer_quality"`
	PrepareCases          []prepareEvaluation   `toml:"prepare_cases"`
	RankerFixtures        []rankerFixture       `toml:"ranker_fixtures"`
	OpenCases             []openEvaluation      `toml:"open_cases"`
	MultiTurnCases        []multiTurnEvaluation `toml:"multi_turn_cases"`
	ReferenceCases        []referenceEvaluation `toml:"reference_cases"`
}

type referenceEvaluation struct {
	Query      string `toml:"query"`
	RefersBack bool   `toml:"refers_back"`
}

type openEvaluation struct {
	ID                          string   `toml:"id"`
	Query                       string   `toml:"query"`
	ContextQuestions            []string `toml:"context_questions"`
	ContextTopicIDs             []string `toml:"context_topic_ids"`
	ExpectedStatus              string   `toml:"expected_status"`
	ExpectedSources             []string `toml:"expected_sources"`
	ExpectedMissingCapabilities []string `toml:"expected_missing_capabilities"`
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
	s := testService(t, false, nil, nil, nil)
	for _, testCase := range pack.OpenCases {
		t.Run(testCase.ID, func(t *testing.T) {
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
			if strings.Join(got.MissingCapabilities, ",") != strings.Join(testCase.ExpectedMissingCapabilities, ",") {
				t.Fatalf("missing capabilities = %v, want %v", got.MissingCapabilities, testCase.ExpectedMissingCapabilities)
			}
			if got.Status == statusUnsupported && len(got.Guidance) == 0 {
				t.Fatal("unsupported feature omitted local guidance")
			}
		})
	}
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
		if !testCase.RefersBack {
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
	prior := Context{
		Turns:    []Turn{{Question: "A broader route wins when I expected an exact match. Why?", Answer: "The exact route is checked first."}},
		TopicIDs: []string{"route-selection"},
	}
	for _, testCase := range pack.ReferenceCases {
		t.Run(testCase.Query, func(t *testing.T) {
			// Operators end questions with "?", ".", "!" or nothing.
			stem := strings.TrimRight(testCase.Query, "?.! ")
			for _, variant := range []string{stem, stem + ".", stem + "?", stem + "!"} {
				if got := refersBack(variant); got != testCase.RefersBack {
					t.Errorf("refersBack(%q) = %t, want %t", variant, got, testCase.RefersBack)
				}
			}
			if got := refersBack(testCase.Query); got != testCase.RefersBack {
				word, _ := danglingReference(testCase.Query)
				t.Fatalf("refersBack = %t (word %q), want %t", got, word, testCase.RefersBack)
			}
			carried := effectiveContext(testCase.Query, prior)
			if testCase.RefersBack != (len(carried.Turns) == 1) {
				t.Fatalf("carried turns = %d, want carried=%t", len(carried.Turns), testCase.RefersBack)
			}
			_, fresh := s.prepareRequest(Request{Question: testCase.Query}, s.build, "evaluation")
			if (fresh.Status == statusClarification) != testCase.RefersBack {
				t.Fatalf("fresh status = %s/%s, want clarification=%t", fresh.Status, fresh.Reason, testCase.RefersBack)
			}
			if testCase.RefersBack {
				word, _ := danglingReference(testCase.Query)
				if !strings.Contains(fresh.Answer, `"`+word+`"`) {
					t.Fatalf("clarification %q does not name %q", fresh.Answer, word)
				}
			}
		})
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
		word, ok := danglingReference(question)
		if ok != (word != "") {
			t.Fatalf("danglingReference(%q) = %q, %t", question, word, ok)
		}
	})
}
