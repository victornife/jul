// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul || mcp

// Package docscorpus owns the validated, generated operator documentation
// shared by Ask Jul and the stdio MCP interface.
package docscorpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	MaxCorpusBytes   = 512 << 10
	MaxTopicBytes    = 24 << 10
	MaxQuestionBytes = 2 << 10
)

type Manifest struct {
	FormatVersion int        `json:"format_version"`
	Topics        []Topic    `json:"topics"`
	Questions     []Question `json:"questions"`
}

type Topic struct {
	ID           string   `json:"id"`
	Source       string   `json:"source"`
	Anchor       string   `json:"anchor"`
	Heading      string   `json:"heading"`
	Capabilities []string `json:"capabilities"`
	SHA256       string   `json:"sha256"`
	Content      string   `json:"content"`
}

type Question struct {
	ID           string   `json:"id"`
	Text         string   `json:"text"`
	Topics       []string `json:"topics"`
	Keywords     []string `json:"keywords"`
	Capabilities []string `json:"capabilities"`
}

type Corpus struct {
	manifest     Manifest
	ordered      []Topic
	topics       map[string]Topic
	questions    map[string]Question
	digest       string
	contentBytes int
}

func ParseManifest(raw string) (*Corpus, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("embedded corpus manifest is not valid UTF-8")
	}
	var manifest Manifest
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("decode embedded corpus manifest: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("embedded corpus manifest has trailing data")
	}
	if manifest.FormatVersion != 1 {
		return nil, fmt.Errorf("unsupported embedded corpus format %d", manifest.FormatVersion)
	}
	if len(manifest.Topics) == 0 || len(manifest.Questions) == 0 {
		return nil, fmt.Errorf("embedded corpus is empty")
	}
	c := &Corpus{
		manifest:  manifest,
		topics:    make(map[string]Topic, len(manifest.Topics)),
		questions: make(map[string]Question, len(manifest.Questions)),
	}
	c.manifest.Questions = nil
	for _, topic := range manifest.Topics {
		if !ValidID(topic.ID) || c.topics[topic.ID].ID != "" {
			return nil, fmt.Errorf("invalid or duplicate topic id %q", topic.ID)
		}
		if !strings.HasPrefix(topic.Source, "docs/") || path.Clean(topic.Source) != topic.Source ||
			strings.Contains(topic.Source, "\\") || !ValidAnchor(topic.Anchor) || topic.Heading == "" {
			return nil, fmt.Errorf("invalid source reference for topic %q", topic.ID)
		}
		content := []byte(topic.Content)
		if len(content) == 0 || len(content) > MaxTopicBytes {
			return nil, fmt.Errorf("topic %q has invalid content length %d", topic.ID, len(content))
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != topic.SHA256 {
			return nil, fmt.Errorf("topic %q content digest does not match manifest", topic.ID)
		}
		c.contentBytes += len(content)
		topic = cloneTopic(topic)
		c.topics[topic.ID] = topic
		c.ordered = append(c.ordered, topic)
	}
	if c.contentBytes > MaxCorpusBytes {
		return nil, fmt.Errorf("embedded corpus is %d bytes; maximum is %d", c.contentBytes, MaxCorpusBytes)
	}
	for _, question := range manifest.Questions {
		if !ValidID(question.ID) || c.questions[question.ID].ID != "" {
			return nil, fmt.Errorf("invalid or duplicate question id %q", question.ID)
		}
		if question.Text == "" || len(question.Text) > MaxQuestionBytes {
			return nil, fmt.Errorf("invalid curated question %q", question.ID)
		}
		if len(question.Topics) == 0 || len(question.Topics) > len(manifest.Topics) {
			return nil, fmt.Errorf("question %q has invalid topic set", question.ID)
		}
		seenTopics := make(map[string]struct{}, len(question.Topics))
		for _, topicID := range question.Topics {
			if _, ok := c.topics[topicID]; !ok {
				return nil, fmt.Errorf("question %q references unknown topic %q", question.ID, topicID)
			}
			if _, duplicate := seenTopics[topicID]; duplicate {
				return nil, fmt.Errorf("question %q repeats topic %q", question.ID, topicID)
			}
			seenTopics[topicID] = struct{}{}
		}
		question = cloneQuestion(question)
		c.questions[question.ID] = question
		c.manifest.Questions = append(c.manifest.Questions, question)
	}
	c.manifest.Topics = c.Topics()
	sum := sha256.Sum256([]byte(raw))
	c.digest = hex.EncodeToString(sum[:])
	return c, nil
}

var (
	embeddedOnce sync.Once
	embedded     *Corpus
	embeddedErr  error
)

func LoadEmbedded() (*Corpus, error) {
	embeddedOnce.Do(func() {
		embedded, embeddedErr = ParseManifest(generatedCorpusJSON)
	})
	return embedded, embeddedErr
}

func (c *Corpus) Digest() string {
	if c == nil {
		return ""
	}
	return c.digest
}

func (c *Corpus) ContentBytes() int {
	if c == nil {
		return 0
	}
	return c.contentBytes
}

func (c *Corpus) Topics() []Topic {
	if c == nil {
		return nil
	}
	out := make([]Topic, 0, len(c.ordered))
	for _, topic := range c.ordered {
		out = append(out, cloneTopic(topic))
	}
	return out
}

func (c *Corpus) Topic(id string) (Topic, bool) {
	if c == nil {
		return Topic{}, false
	}
	topic, ok := c.topics[id]
	return cloneTopic(topic), ok
}

func (c *Corpus) Questions() []Question {
	if c == nil {
		return nil
	}
	out := make([]Question, 0, len(c.manifest.Questions))
	for _, question := range c.manifest.Questions {
		out = append(out, cloneQuestion(question))
	}
	return out
}

func (c *Corpus) Question(id string) (Question, bool) {
	if c == nil {
		return Question{}, false
	}
	question, ok := c.questions[id]
	return cloneQuestion(question), ok
}

func (c *Corpus) SelectSources(question Question) ([]Topic, error) {
	if c == nil {
		return nil, fmt.Errorf("embedded corpus is unavailable")
	}
	return SelectSourcesFrom(c.topics, question, 4, MaxTopicBytes)
}

func SelectSourcesFrom(topics map[string]Topic, question Question, maxSources, maxBytes int) ([]Topic, error) {
	if maxSources < 1 || maxBytes < 1 {
		return nil, fmt.Errorf("source limits must be positive")
	}
	type scored struct {
		topic Topic
		score int
	}
	candidates := make([]scored, 0, len(question.Topics))
	for _, id := range question.Topics {
		topic, ok := topics[id]
		if !ok {
			return nil, fmt.Errorf("curated question %q references missing topic %q", question.ID, id)
		}
		text := strings.ToLower(topic.Heading + "\n" + topic.Content + "\n" + topic.ID)
		score := 0
		for _, keyword := range question.Keywords {
			if strings.Contains(text, strings.ToLower(keyword)) {
				score++
			}
		}
		if score > 0 {
			candidates = append(candidates, scored{topic: topic, score: score})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].topic.ID < candidates[j].topic.ID
	})
	selected := make([]Topic, 0, min(maxSources, len(candidates)))
	total := 0
	for _, candidate := range candidates {
		if len(selected) == maxSources {
			break
		}
		size := len([]byte(candidate.topic.Content))
		if total+size > maxBytes {
			continue
		}
		selected = append(selected, cloneTopic(candidate.topic))
		total += size
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no curated source matched question %q", question.ID)
	}
	return selected, nil
}

func ValidID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func ValidAnchor(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func TopicAllowed(topic Topic, compiled map[string]bool) bool {
	return len(MissingCapabilities(topic.Capabilities, compiled)) == 0
}

func MissingCapabilities(required []string, compiled map[string]bool) []string {
	seen := make(map[string]struct{}, len(required))
	out := make([]string, 0, len(required))
	for _, capability := range required {
		if capability == "" || compiled[capability] {
			continue
		}
		if _, ok := seen[capability]; ok {
			continue
		}
		seen[capability] = struct{}{}
		out = append(out, capability)
	}
	sort.Strings(out)
	return out
}

func CoversCapabilities(topics []Topic, required []string) bool {
	for _, capability := range required {
		found := false
		for _, topic := range topics {
			if slicesContains(topic.Capabilities, capability) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func GatedOn(topic Topic, capabilities []string) bool {
	for _, capability := range topic.Capabilities {
		if slicesContains(capabilities, capability) {
			return true
		}
	}
	return false
}

func cloneTopic(topic Topic) Topic {
	topic.Capabilities = append([]string(nil), topic.Capabilities...)
	return topic
}

func cloneQuestion(question Question) Question {
	question.Topics = append([]string(nil), question.Topics...)
	question.Keywords = append([]string(nil), question.Keywords...)
	question.Capabilities = append([]string(nil), question.Capabilities...)
	return question
}

func slicesContains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
