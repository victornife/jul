// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul || mcp

package docscorpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func testCorpus(t *testing.T, topics []Topic) *Corpus {
	t.Helper()
	manifest := testManifest(topics)
	raw := encodeManifest(t, manifest)
	corpus, err := ParseManifest(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return corpus
}

func testManifest(topics []Topic) Manifest {
	manifest := Manifest{
		FormatVersion: 1,
		Topics:        topics,
		Questions: []Question{{
			ID: "proxy-question", Text: "How do I start a proxy?", Topics: []string{"proxy"},
			Keywords: []string{"proxy"},
		}},
	}
	for i := range manifest.Topics {
		sum := sha256.Sum256([]byte(manifest.Topics[i].Content))
		manifest.Topics[i].SHA256 = hex.EncodeToString(sum[:])
	}
	return manifest
}

func encodeManifest(t *testing.T, manifest Manifest) []byte {
	t.Helper()
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseManifestRejectsBadDigestAndTrailingData(t *testing.T) {
	if _, err := ParseManifest(string([]byte{0xff})); err == nil {
		t.Fatal("accepted invalid UTF-8 manifest bytes")
	}
	corpus := testCorpus(t, []Topic{{
		ID: "proxy", Source: "docs/proxy.md", Anchor: "first-proxy",
		Heading: "First proxy", Content: "## First proxy\n\nStart here.\n",
	}})
	encoded, err := json.Marshal(corpus.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(string(encoded) + "{}"); err == nil {
		t.Fatal("accepted trailing JSON")
	}
	var manifest Manifest
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Topics[0].Content += "tampered"
	encoded, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(string(encoded)); err == nil {
		t.Fatal("accepted topic content whose digest differs from the manifest")
	}
}

func TestSelectSourcesIsStableAndBounded(t *testing.T) {
	topics := []Topic{
		{ID: "proxy-b", Source: "docs/proxy.md", Anchor: "proxy-b", Heading: "Proxy", Content: "proxy backend setup"},
		{ID: "proxy-a", Source: "docs/proxy.md", Anchor: "proxy-a", Heading: "Proxy", Content: "proxy backend setup"},
	}
	selected, err := SelectSourcesFrom(map[string]Topic{"proxy-a": topics[1], "proxy-b": topics[0]}, Question{
		ID: "proxy", Topics: []string{"proxy-b", "proxy-a"}, Keywords: []string{"proxy", "backend"},
	}, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || selected[0].ID != "proxy-a" {
		t.Fatalf("selection = %+v, want stable proxy-a", selected)
	}
	if _, err := SelectSourcesFrom(map[string]Topic{}, Question{ID: "bad", Topics: []string{"missing"}}, 1, 100); err == nil {
		t.Fatal("accepted an unknown source topic")
	}
}

func TestSearchSuppressesUnavailableFeatureAndRanksSupportedDocs(t *testing.T) {
	index := NewSearchIndex([]Topic{
		{ID: "proxy", Heading: "Reverse proxy", Content: "Configure a reverse proxy and backend route."},
		{ID: "http2", Heading: "HTTP/2", Content: "Configure HTTP/2 connections and enable HTTP/2."},
		{ID: "http3", Heading: "HTTP/3", Content: "Enable HTTP/3 over QUIC.", Capabilities: []string{"http3"}},
		{ID: "waf", Heading: "WAF", Content: "Configure a web application firewall.", Capabilities: []string{"waf"}},
	})
	hits, missing := index.Search("How do I enable HTTP/3?", 3, map[string]bool{})
	if len(hits) != 0 || len(missing) != 1 || missing[0] != "http3" {
		t.Fatalf("unavailable feature search = hits %v, missing %v", hitIDs(hits), missing)
	}
	hits, missing = index.Search("How do I enable HTTP/2 or HTTP/3?", 4, map[string]bool{})
	if len(hits) == 0 || hits[0].Topic.ID != "http2" || len(missing) != 1 || missing[0] != "http3" {
		t.Fatalf("supported protocol alternative was lost: hits %v, missing %v", hitIDs(hits), missing)
	}
	hits, missing = index.Search("How do I configure a reverse proxy without WAF?", 3, map[string]bool{})
	if len(missing) != 0 || len(hits) == 0 || hits[0].Topic.ID != "proxy" {
		t.Fatalf("supported search = hits %v, missing %v", hitIDs(hits), missing)
	}
	for _, hit := range hits {
		if hit.Topic.ID == "waf" {
			t.Fatalf("excluded feature source was returned: %v", hitIDs(hits))
		}
	}
	if got := NamedCapabilities("How do I configure WAF if possible?"); len(got) != 1 || got[0] != "waf" {
		t.Fatalf("feature asked as the subject was treated as optional: %v", got)
	}
	if got := NamedCapabilities("HTTP/3, optionally with WAF"); len(got) != 1 || got[0] != "http3" {
		t.Fatalf("optional add-on changed the required feature: %v", got)
	}
	if got := NamedCapabilities("DNS discovery in Kubernetes"); containsString(got, "kubernetes") {
		t.Fatalf("DNS discovery was incorrectly attributed to Kubernetes: %v", got)
	}
	if got := NamedCapabilities("Where can I inspect admin Console diagnostics?"); len(got) != 1 || got[0] != "console" {
		t.Fatalf("admin Console was not classified as a build capability: %v", got)
	}
	if got := NamedCapabilities("How does the admin Console's global policy work?"); len(got) != 1 || got[0] != "console" {
		t.Fatalf("possessive admin Console was not classified as a build capability: %v", got)
	}
}

func TestSearchRejectsWeakActionWordMatches(t *testing.T) {
	index := NewSearchIndex([]Topic{
		{ID: "service-discovery", Heading: "Service discovery", Content: "Enable service discovery for upstreams."},
		{ID: "reload", Heading: "Reload configuration", Content: "Enable a reload after configuration changes."},
	})
	hits, missing := index.Search("How do I enable GPU scheduling?", 4, map[string]bool{})
	if len(hits) != 0 || len(missing) != 0 {
		t.Fatalf("unrelated action-word matches returned %v, missing %v", hitIDs(hits), missing)
	}
}

func TestEmbeddedSearchFindsNaturalLanguageProxyIntent(t *testing.T) {
	corpus, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	hits, missing := NewSearchIndex(corpus.Topics(), corpus.Questions()...).Search(
		"Can Jul act as a reverse proxy for a local development server?",
		4,
		map[string]bool{},
	)
	if len(missing) != 0 {
		t.Fatalf("unexpected missing capabilities: %v", missing)
	}
	for _, hit := range hits {
		if hit.Topic.ID == "first-proxy" {
			return
		}
	}
	t.Fatalf("natural-language proxy query omitted first-proxy from %+v", hits)
}

func TestSearchAndAskJulShareLexicalPrimitives(t *testing.T) {
	text := "How do I validate config_authority for HTTP/3?"
	tokens := strings.Join(Tokenize(text), ",")
	for _, expected := range []string{"validat", "config_authority", "http/3"} {
		if !strings.Contains(tokens, expected) {
			t.Errorf("shared tokenization %q does not include %q", tokens, expected)
		}
	}
	if got := Stem("validated"); got != "validat" {
		t.Fatalf("Stem(validated) = %q", got)
	}
	if got := NamedCapabilities("How do I configure a reverse proxy without WAF?"); len(got) != 0 {
		t.Fatalf("excluded capability was treated as required: %v", got)
	}
	if got := Synonyms("validat"); len(got) == 0 || !IsStopword("the") || IsStopword("proxy") {
		t.Fatalf("shared lexical helpers returned unexpected values: synonyms=%v", got)
	}
	names := CapabilityNames()
	names["waf"][0] = "changed"
	if CapabilityNames()["waf"][0] != "waf" || len(NamedCapabilities("!!!")) != 0 {
		t.Fatal("capability aliases are mutable or punctuation matched a feature")
	}
}

func TestTruncateUTF8AndSourcePinning(t *testing.T) {
	text := strings.Repeat("é", 5)
	truncated := TruncateUTF8(text, 7)
	if len(truncated) > 7 || !isValidUTF8(truncated) {
		t.Fatalf("invalid UTF-8 truncation %q (%d bytes)", truncated, len(truncated))
	}
	topic := Topic{ID: "proxy", Source: "docs/proxy.md", Anchor: "proxy", Heading: "Proxy", SHA256: "digest"}
	identity := BuildIdentity{Commit: strings.Repeat("a", 40), SourcePinned: true}
	ref := SourceReferenceForTopic(topic, identity)
	if !ref.SourcePinned || ref.SourceCommit != identity.Commit {
		t.Fatalf("pinned citation = %+v", ref)
	}
	identity.Dirty = true
	ref = SourceReferenceForTopic(topic, identity)
	if ref.SourcePinned || ref.SourceCommit != "" {
		t.Fatalf("dirty citation contains a source commit: %+v", ref)
	}
}

func TestParseManifestRejectsInvalidReferencesAndBounds(t *testing.T) {
	base := testManifest([]Topic{{
		ID: "proxy", Source: "docs/proxy.md", Anchor: "first-proxy",
		Heading: "First proxy", Content: "## First proxy\n\nStart here.\n",
	}})
	tests := []struct {
		name   string
		change func(*Manifest)
	}{
		{"unsupported version", func(m *Manifest) { m.FormatVersion = 2 }},
		{"empty corpus", func(m *Manifest) { m.Topics = nil }},
		{"invalid topic ID", func(m *Manifest) { m.Topics[0].ID = "Proxy" }},
		{"duplicate topic ID", func(m *Manifest) { m.Topics = append(m.Topics, m.Topics[0]) }},
		{"non-doc source", func(m *Manifest) { m.Topics[0].Source = "../proxy.md" }},
		{"invalid anchor", func(m *Manifest) { m.Topics[0].Anchor = "../proxy" }},
		{"empty heading", func(m *Manifest) { m.Topics[0].Heading = "" }},
		{"empty content", func(m *Manifest) {
			m.Topics[0].Content = ""
			sum := sha256.Sum256(nil)
			m.Topics[0].SHA256 = hex.EncodeToString(sum[:])
		}},
		{"topic byte limit", func(m *Manifest) {
			m.Topics[0].Content = strings.Repeat("x", MaxTopicBytes+1)
			sum := sha256.Sum256([]byte(m.Topics[0].Content))
			m.Topics[0].SHA256 = hex.EncodeToString(sum[:])
		}},
		{"invalid question ID", func(m *Manifest) { m.Questions[0].ID = "Bad ID" }},
		{"empty question text", func(m *Manifest) { m.Questions[0].Text = "" }},
		{"unknown topic reference", func(m *Manifest) { m.Questions[0].Topics = []string{"missing"} }},
		{"duplicate topic reference", func(m *Manifest) { m.Questions[0].Topics = []string{"proxy", "proxy"} }},
		{"empty question topics", func(m *Manifest) { m.Questions[0].Topics = nil }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			manifest := base
			manifest.Topics = append([]Topic(nil), base.Topics...)
			manifest.Questions = append([]Question(nil), base.Questions...)
			manifest.Questions[0] = cloneQuestion(manifest.Questions[0])
			tc.change(&manifest)
			if _, err := ParseManifest(string(encodeManifest(t, manifest))); err == nil {
				t.Fatal("accepted invalid manifest")
			}
		})
	}
}

func TestCorpusAccessorsAndCapabilityHelpers(t *testing.T) {
	var absent *Corpus
	if absent.Digest() != "" || absent.ContentBytes() != 0 || absent.Topics() != nil ||
		absent.Questions() != nil {
		t.Fatal("nil corpus accessors returned data")
	}
	if _, ok := absent.Topic("topic"); ok {
		t.Fatal("nil corpus returned a topic")
	}
	if _, ok := absent.Question("question"); ok {
		t.Fatal("nil corpus returned a question")
	}
	if _, err := absent.SelectSources(Question{}); err == nil {
		t.Fatal("nil corpus selected sources")
	}

	corpus := testCorpus(t, []Topic{{
		ID: "proxy", Source: "docs/proxy.md", Anchor: "first-proxy",
		Heading: "First proxy", Content: "## First proxy\n\nStart here.\n",
	}})
	topic, ok := corpus.Topic("proxy")
	if !ok {
		t.Fatal("missing topic")
	}
	topic.Capabilities = append(topic.Capabilities, "waf")
	again, _ := corpus.Topic("proxy")
	if len(again.Capabilities) != 0 {
		t.Fatal("topic accessor returned a mutable alias")
	}
	question, ok := corpus.Question("proxy-question")
	if !ok {
		t.Fatal("missing question")
	}
	question.Topics[0] = "changed"
	againQuestion, _ := corpus.Question("proxy-question")
	if againQuestion.Topics[0] != "proxy" {
		t.Fatal("question accessor returned a mutable alias")
	}
	if TopicAllowed(topic, map[string]bool{"waf": false}) ||
		!TopicAllowed(topic, map[string]bool{"waf": true}) {
		t.Fatal("topic capability gate returned the wrong result")
	}
	if !CoversCapabilities([]Topic{{Capabilities: []string{"waf"}}}, []string{"waf"}) ||
		CoversCapabilities(nil, []string{"waf"}) {
		t.Fatal("capability coverage returned the wrong result")
	}
	if got := MissingCapabilities([]string{"waf", "waf", "acme"}, map[string]bool{"acme": true}); len(got) != 1 || got[0] != "waf" {
		t.Fatalf("missing capabilities = %v", got)
	}
	if _, err := SelectSourcesFrom(corpus.topics, question, 0, 100); err == nil {
		t.Fatal("accepted a zero source limit")
	}
	if _, err := SelectSourcesFrom(corpus.topics, question, 1, 1); err == nil {
		t.Fatal("accepted a source budget too small for every match")
	}
}

func TestSearchIndexEmptyAndFeatureAvailability(t *testing.T) {
	var absent *SearchIndex
	if hits, missing := absent.Search("proxy", 1, nil); hits != nil || missing != nil {
		t.Fatalf("nil index returned %v, %v", hits, missing)
	}
	index := NewSearchIndex(nil)
	if hits, missing := index.Search("proxy", 1, nil); hits != nil || missing != nil {
		t.Fatalf("empty index returned %v, %v", hits, missing)
	}
	if hits, missing := NewSearchIndex([]Topic{{ID: "proxy", Heading: "Proxy"}}).Search("!!!", 1, nil); hits != nil || missing != nil {
		t.Fatalf("punctuation search returned %v, %v", hits, missing)
	}
	index = NewSearchIndex([]Topic{{
		ID: "http3", Heading: "HTTP/3", Content: "Enable HTTP/3.",
		Capabilities: []string{"http3"},
	}})
	hits, missing := index.Search("Enable QUIC", 1, map[string]bool{})
	if len(hits) != 0 || len(missing) != 1 || missing[0] != "http3" {
		t.Fatalf("implicit disabled feature match = %v, %v", hitIDs(hits), missing)
	}
	hits, missing = index.Search("Enable HTTP/3", 1, map[string]bool{"http3": true})
	if len(hits) != 1 || len(missing) != 0 {
		t.Fatalf("compiled feature match = %v, %v", hitIDs(hits), missing)
	}
}

func hitIDs(hits []SearchHit) []string {
	out := make([]string, 0, len(hits))
	for _, hit := range hits {
		out = append(out, hit.Topic.ID)
	}
	return out
}

func isValidUTF8(s string) bool {
	return strings.ToValidUTF8(s, "") == s
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
