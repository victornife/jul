// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"strings"

	"jul/internal/docscorpus"
)

const (
	maxCorpusBytes   = docscorpus.MaxCorpusBytes
	maxSourceBytes   = docscorpus.MaxTopicBytes
	maxQuestionBytes = docscorpus.MaxQuestionBytes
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

type buildIdentity = docscorpus.BuildIdentity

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
	shared, err := docscorpus.LoadEmbedded()
	if err != nil {
		return nil, err
	}
	return convertCorpus(shared), nil
}

func parseCorpusManifest(raw string) (*corpus, error) {
	shared, err := docscorpus.ParseManifest(raw)
	if err != nil {
		return nil, err
	}
	return convertCorpus(shared), nil
}

func (c *corpus) question(id string) (curatedQuestion, bool) {
	if c == nil {
		return curatedQuestion{}, false
	}
	q, ok := c.questions[id]
	return q, ok
}

func (c *corpus) selectSources(q curatedQuestion) ([]corpusTopic, error) {
	shared, err := docscorpus.SelectSourcesFrom(sharedTopics(c.topics), docscorpus.Question{
		ID: q.ID, Text: q.Text, Topics: q.Topics, Keywords: q.Keywords, Capabilities: q.Capabilities,
	}, maxSources, maxSourceBytes)
	if err != nil {
		return nil, err
	}
	selected := make([]corpusTopic, 0, len(shared))
	for _, topic := range shared {
		selected = append(selected, toAskJulTopic(topic))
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
	return docscorpus.ValidID(s)
}

func validAnchor(s string) bool {
	return docscorpus.ValidAnchor(s)
}

func convertCorpus(shared *docscorpus.Corpus) *corpus {
	converted := &corpus{
		manifest: corpusManifest{
			FormatVersion: 1,
			Topics:        make([]corpusTopic, 0),
			Questions:     make([]curatedQuestion, 0),
		},
		topics:       make(map[string]corpusTopic),
		questions:    make(map[string]curatedQuestion),
		digest:       shared.Digest(),
		contentBytes: shared.ContentBytes(),
	}
	for _, topic := range shared.Topics() {
		convertedTopic := toAskJulTopic(topic)
		converted.ordered = append(converted.ordered, convertedTopic)
		converted.topics[convertedTopic.ID] = convertedTopic
		converted.manifest.Topics = append(converted.manifest.Topics, convertedTopic)
	}
	for _, question := range shared.Questions() {
		convertedQuestion := curatedQuestion{
			ID: question.ID, Text: question.Text, Topics: question.Topics,
			Keywords: question.Keywords, Capabilities: question.Capabilities,
		}
		converted.questions[convertedQuestion.ID] = convertedQuestion
		converted.manifest.Questions = append(converted.manifest.Questions, convertedQuestion)
	}
	return converted
}

func toAskJulTopic(topic docscorpus.Topic) corpusTopic {
	return corpusTopic{
		ID: topic.ID, Source: topic.Source, Anchor: topic.Anchor, Heading: topic.Heading,
		Capabilities: topic.Capabilities, SHA256: topic.SHA256, Content: topic.Content,
	}
}

func toSharedTopic(topic corpusTopic) docscorpus.Topic {
	return docscorpus.Topic{
		ID: topic.ID, Source: topic.Source, Anchor: topic.Anchor, Heading: topic.Heading,
		Capabilities: topic.Capabilities, SHA256: topic.SHA256, Content: topic.Content,
	}
}

func sharedTopics(topics map[string]corpusTopic) map[string]docscorpus.Topic {
	shared := make(map[string]docscorpus.Topic, len(topics))
	for id, topic := range topics {
		shared[id] = toSharedTopic(topic)
	}
	return shared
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
