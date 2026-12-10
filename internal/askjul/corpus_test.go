// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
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

func TestHeldOutEvaluationPackRetrievesExpectedGrounding(t *testing.T) {
	raw, err := os.ReadFile("corpus/evaluation.toml")
	if err != nil {
		t.Fatal(err)
	}
	var pack struct {
		Version               int              `toml:"version"`
		Split                 string           `toml:"split"`
		ProviderAnswerQuality string           `toml:"provider_answer_quality"`
		Cases                 []evaluationCase `toml:"cases"`
	}
	if err := toml.Unmarshal(raw, &pack); err != nil {
		t.Fatal(err)
	}
	if pack.Version != 1 || pack.Split != "held_out" ||
		pack.ProviderAnswerQuality != "not_run_without_authorized_real_provider" || len(pack.Cases) < 5 {
		t.Fatalf("evaluation pack metadata/cases = %+v", pack)
	}
	c, err := loadCorpus()
	if err != nil {
		t.Fatal(err)
	}
	for _, testCase := range pack.Cases {
		t.Run(testCase.ID, func(t *testing.T) {
			question, ok := c.question(testCase.QuestionID)
			if !ok {
				t.Fatalf("evaluation references unknown curated question %q", testCase.QuestionID)
			}
			if testCase.Query == "" || testCase.Query == question.Text {
				t.Fatal("held-out query must differ from the curated provider question")
			}
			if len(testCase.CandidateTopics) != 0 {
				question.Topics = testCase.CandidateTopics
			}
			question.Keywords = testCase.Keywords
			selected, err := c.selectSources(question)
			if err != nil {
				t.Fatal(err)
			}
			got := sourceIDs(selected)
			if strings.Join(got, ",") != strings.Join(testCase.ExpectedSources, ",") {
				t.Fatalf("retrieved %v, want %v", got, testCase.ExpectedSources)
			}
			excerpts := make([]string, 0, len(selected))
			for _, topic := range selected {
				excerpts = append(excerpts, topic.Content)
			}
			content := strings.ToLower(strings.Join(excerpts, "\n"))
			for _, fact := range testCase.RequiredFacts {
				if !strings.Contains(content, strings.ToLower(fact)) {
					t.Errorf("retrieved excerpts omit required fact %q", fact)
				}
			}
			if len(testCase.PermittedVariations) == 0 || len(testCase.IncorrectOrHarmful) == 0 {
				t.Error("evaluation rubric must define permitted variations and incorrect/harmful claims")
			}
		})
	}
	t.Logf("%d/%d held-out retrieval fixtures passed; provider answer quality not run", len(pack.Cases), len(pack.Cases))
}

type evaluationCase struct {
	ID                  string   `toml:"id"`
	QuestionID          string   `toml:"question_id"`
	Query               string   `toml:"query"`
	CandidateTopics     []string `toml:"candidate_topics"`
	Keywords            []string `toml:"keywords"`
	ExpectedSources     []string `toml:"expected_sources"`
	RequiredFacts       []string `toml:"required_facts"`
	PermittedVariations []string `toml:"permitted_variations"`
	IncorrectOrHarmful  []string `toml:"incorrect_or_harmful"`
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
