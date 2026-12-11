// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

type providerAnswer struct {
	Answer               string   `json:"answer"`
	CitationTopicIDs     []string `json:"citation_topic_ids"`
	InsufficientEvidence *bool    `json:"insufficient_evidence"`
	NeedsClarification   *bool    `json:"needs_clarification,omitempty"`
}

func parseAnswer(content string) (providerAnswer, error) {
	if len(content) == 0 || len([]byte(content)) > maxAnswerBytes || !utf8.ValidString(content) {
		return providerAnswer{}, fmt.Errorf("invalid answer size or encoding")
	}
	var answer providerAnswer
	decoder := json.NewDecoder(bytes.NewBufferString(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return providerAnswer{}, fmt.Errorf("decode answer: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return providerAnswer{}, fmt.Errorf("answer has trailing data")
	}
	if strings.TrimSpace(answer.Answer) == "" || !utf8.ValidString(answer.Answer) ||
		len([]byte(answer.Answer)) > maxAnswerBytes || answer.InsufficientEvidence == nil ||
		(len(answer.CitationTopicIDs) == 0 && (answer.NeedsClarification == nil || !*answer.NeedsClarification)) {
		return providerAnswer{}, fmt.Errorf("answer fields are invalid")
	}
	return answer, nil
}

func citationsFor(ids []string, allowed []citation) []citation {
	byID := make(map[string]citation, len(allowed))
	for _, item := range allowed {
		byID[item.TopicID] = item
	}
	out := make([]citation, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out
}
