// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxCorpusBytes   = 512 << 10
	maxSourceBytes   = 24 << 10
	maxQuestionBytes = 2 << 10
	maxSources       = 4
	maxAnswerBytes   = 8 << 10
)

type resultStatus string

const (
	statusAvailable        resultStatus = "available"
	statusUnsupported      resultStatus = "unsupported"
	statusInsufficient     resultStatus = "insufficient_evidence"
	statusUnavailable      resultStatus = "unavailable"
	statusDisabled         resultStatus = "disabled"
	statusPermissionDenied resultStatus = "permission_denied"
	statusConsentRequired  resultStatus = "consent_required"
	statusBusy             resultStatus = "busy"
	statusRateLimited      resultStatus = "rate_limited"
	// statusClarification asks the operator what an ambiguous reference means.
	statusClarification resultStatus = "clarification_needed"
	// statusInputRefused means the local input guard kept the text from being
	// previewed or sent.
	statusInputRefused resultStatus = "input_refused"
)

type buildIdentity struct {
	Product        string          `json:"product"`
	Version        string          `json:"version"`
	Commit         string          `json:"commit"`
	Dirty          bool            `json:"dirty"`
	OS             string          `json:"os"`
	Arch           string          `json:"arch"`
	ManifestDigest string          `json:"manifest_digest"`
	Capabilities   map[string]bool `json:"capabilities"`
}

type corpusManifest struct {
	FormatVersion int               `json:"format_version"`
	Topics        []corpusTopic     `json:"topics"`
	Questions     []curatedQuestion `json:"questions"`
}

type corpusTopic struct {
	ID           string   `json:"id"`
	Source       string   `json:"source"`
	Anchor       string   `json:"anchor"`
	Heading      string   `json:"heading"`
	Capabilities []string `json:"capabilities"`
	SHA256       string   `json:"sha256"`
	Content      string   `json:"content"`
}

type curatedQuestion struct {
	ID           string   `json:"id"`
	Text         string   `json:"text"`
	Topics       []string `json:"topics"`
	Keywords     []string `json:"keywords"`
	Capabilities []string `json:"capabilities"`
}

type corpus struct {
	manifest     corpusManifest
	ordered      []corpusTopic
	topics       map[string]corpusTopic
	questions    map[string]curatedQuestion
	digest       string
	contentBytes int
}

type citation struct {
	TopicID      string `json:"topic_id"`
	Heading      string `json:"heading"`
	Source       string `json:"source"`
	Anchor       string `json:"anchor"`
	SourceDigest string `json:"source_digest"`
	SourceCommit string `json:"source_commit"`
	SourcePinned bool   `json:"source_pinned"`
	Release      string `json:"release"`
	Verified     bool   `json:"verified_release"` // No package attestation is available in this foundation.
}

type excerpt struct {
	TopicID string `json:"topic_id"`
	Source  string `json:"source"`
	Anchor  string `json:"anchor"`
	Digest  string `json:"digest"`
	Content string `json:"content"`
}

// guidance is a deterministic, locally rendered pointer into the matched
// documentation. It is returned whether or not a provider is configured.
type guidance struct {
	TopicID string `json:"topic_id"`
	Heading string `json:"heading"`
	Source  string `json:"source"`
	Anchor  string `json:"anchor,omitempty"`
	Excerpt string `json:"excerpt"`
}

type nativeHelp struct {
	Command string `json:"command"`
	Source  string `json:"source"`
	Anchor  string `json:"anchor,omitempty"`
}

type result struct {
	Status         resultStatus   `json:"status"`
	Reason         string         `json:"reason,omitempty"`
	QuestionID     string         `json:"question_id,omitempty"`
	Question       string         `json:"question,omitempty"`
	Build          buildIdentity  `json:"build"`
	ManifestDigest string         `json:"manifest_digest,omitempty"`
	Answer         string         `json:"answer,omitempty"`
	Citations      []citation     `json:"citations,omitempty"`
	NativeHelp     []nativeHelp   `json:"native_help"`
	ProviderEgress providerEgress `json:"provider_egress"`
	// Guidance lists the matched documentation sections for local reading.
	Guidance []guidance `json:"guidance,omitempty"`
	// MissingCapabilities names build tags this build lacks: those a better-
	// matching source needs when the status is unsupported, or those the
	// question wants only optionally ("optionally with WAF") on an answer.
	MissingCapabilities []string `json:"missing_capabilities,omitempty"`
	// CarryForward is the suggested context for a follow-up question.
	CarryForward *Turn `json:"carry_forward,omitempty"`
	// Suggestions are starter questions offered when Jul cannot match.
	Suggestions []Starter `json:"suggestions,omitempty"`
	// ContextUse states how carried context was used to prepare this turn
	// and ContextUseSource whether Jul or the operator decided it. Neither
	// says anything about egress.
	ContextUse       contextUse       `json:"context_use,omitempty"`
	ContextUseSource contextUseSource `json:"context_use_source,omitempty"`
}

// providerEgress reports what Jul can establish about the provider send.
type providerEgress string

const (
	// egressNotSent means Jul established that no provider request was issued.
	egressNotSent providerEgress = "not_sent"
	// egressSent means the provider returned an HTTP response.
	egressSent providerEgress = "sent"
	// egressUnknown means a request may have been sent but Jul cannot confirm it.
	egressUnknown providerEgress = "unknown"
)

func normalizeEgress(e providerEgress) providerEgress {
	switch e {
	case egressNotSent, egressSent:
		return e
	default:
		return egressUnknown
	}
}

type providerMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type providerPayload struct {
	Model     string            `json:"model"`
	Messages  []providerMessage `json:"messages"`
	Stream    bool              `json:"stream"`
	MaxTokens int               `json:"max_tokens"`
}

type providerQuestion struct {
	Question       string             `json:"question"`
	Conversation   []conversationTurn `json:"conversation,omitempty"`
	FindingContext *FindingContext    `json:"finding_context,omitempty"`
	Build          buildIdentity      `json:"build"`
	Sources        []excerpt          `json:"sources"`
}

func loadCorpus() (*corpus, error) {
	return parseCorpusManifest(generatedCorpusJSON)
}

func parseCorpusManifest(raw string) (*corpus, error) {
	var manifest corpusManifest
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
	c := &corpus{
		manifest:  manifest,
		topics:    make(map[string]corpusTopic, len(manifest.Topics)),
		questions: make(map[string]curatedQuestion, len(manifest.Questions)),
	}
	for _, topic := range manifest.Topics {
		if !validID(topic.ID) || c.topics[topic.ID].ID != "" {
			return nil, fmt.Errorf("invalid or duplicate topic id %q", topic.ID)
		}
		if !strings.HasPrefix(topic.Source, "docs/") || path.Clean(topic.Source) != topic.Source ||
			strings.Contains(topic.Source, "\\") || !validAnchor(topic.Anchor) || topic.Heading == "" {
			return nil, fmt.Errorf("invalid source reference for topic %q", topic.ID)
		}
		if !utf8.ValidString(topic.Content) {
			return nil, fmt.Errorf("topic %q is not valid UTF-8", topic.ID)
		}
		content := []byte(topic.Content)
		if len(content) == 0 || len(content) > maxSourceBytes {
			return nil, fmt.Errorf("topic %q has invalid content length %d", topic.ID, len(content))
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != topic.SHA256 {
			return nil, fmt.Errorf("topic %q content digest does not match manifest", topic.ID)
		}
		c.contentBytes += len(content)
		c.topics[topic.ID] = topic
		c.ordered = append(c.ordered, topic)
	}
	if c.contentBytes > maxCorpusBytes {
		return nil, fmt.Errorf("embedded corpus is %d bytes; maximum is %d", c.contentBytes, maxCorpusBytes)
	}
	for _, question := range manifest.Questions {
		if !validID(question.ID) || c.questions[question.ID].ID != "" {
			return nil, fmt.Errorf("invalid or duplicate question id %q", question.ID)
		}
		if question.Text == "" || len(question.Text) > maxQuestionBytes || !utf8.ValidString(question.Text) {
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
		c.questions[question.ID] = question
	}
	sum := sha256.Sum256([]byte(raw))
	c.digest = hex.EncodeToString(sum[:])
	return c, nil
}

func (c *corpus) question(id string) (curatedQuestion, bool) {
	if c == nil {
		return curatedQuestion{}, false
	}
	q, ok := c.questions[id]
	return q, ok
}

func (c *corpus) selectSources(q curatedQuestion) ([]corpusTopic, error) {
	type scored struct {
		topic corpusTopic
		score int
	}
	candidates := make([]scored, 0, len(q.Topics))
	for _, id := range q.Topics {
		topic, ok := c.topics[id]
		if !ok {
			return nil, fmt.Errorf("curated question %q references missing topic %q", q.ID, id)
		}
		text := strings.ToLower(topic.Heading + "\n" + topic.Content + "\n" + topic.ID)
		score := 0
		for _, keyword := range q.Keywords {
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
	selected := make([]corpusTopic, 0, maxSources)
	total := 0
	for _, candidate := range candidates {
		if len(selected) == maxSources {
			break
		}
		size := len([]byte(candidate.topic.Content))
		if total+size > maxSourceBytes {
			continue
		}
		selected = append(selected, candidate.topic)
		total += size
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no curated source matched question %q", q.ID)
	}
	return selected, nil
}

func (c *corpus) starters() []Starter {
	out := make([]Starter, 0, len(c.manifest.Questions))
	for _, q := range c.manifest.Questions {
		out = append(out, Starter{ID: q.ID, Text: q.Text})
	}
	return out
}

func (c *corpus) citations(topics []corpusTopic, identity buildIdentity) []citation {
	out := make([]citation, 0, len(topics))
	for _, topic := range topics {
		out = append(out, citation{
			TopicID:      topic.ID,
			Heading:      topic.Heading,
			Source:       topic.Source,
			Anchor:       topic.Anchor,
			SourceDigest: topic.SHA256,
			SourceCommit: identity.Commit,
			Release:      identity.Version,
			// The generated build topic has no documentation file to pin.
			SourcePinned: topic.ID != buildTopicID && identity.Commit != "" && identity.Commit != "unknown" && !identity.Dirty,
		})
	}
	return out
}

func validateCitations(answer []string, allowed []citation) bool {
	if len(answer) == 0 {
		return false
	}
	allowedIDs := make(map[string]struct{}, len(allowed))
	for _, ref := range allowed {
		allowedIDs[ref.TopicID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(answer))
	for _, id := range answer {
		if _, ok := allowedIDs[id]; !ok {
			return false
		}
		if _, ok := seen[id]; ok {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}

func validID(s string) bool {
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

func validAnchor(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

const maxGuidanceExcerptBytes = 700

func guidanceFor(topics []corpusTopic) []guidance {
	out := make([]guidance, 0, len(topics))
	for _, topic := range topics {
		body := topic.Content
		if strings.HasPrefix(body, "#") {
			if newline := strings.IndexByte(body, '\n'); newline >= 0 {
				body = body[newline+1:]
			}
		}
		out = append(out, guidance{
			TopicID: topic.ID,
			Heading: topic.Heading,
			Source:  topic.Source,
			Anchor:  topic.Anchor,
			Excerpt: clipText(body, maxGuidanceExcerptBytes),
		})
	}
	return out
}
