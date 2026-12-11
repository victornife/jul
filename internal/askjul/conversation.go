// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Conversation state lives with the operator: the CLI process or the browser
// tab keeps the transcript in memory and sends only the carried-forward turns
// the operator kept. Jul stores no conversation.
const (
	maxContextTurns       = 3
	maxCarriedAnswerBytes = 600
	maxContextBytes       = 4 << 10
	maxCarriedTopics      = 6
)

// Request is one question with the operator-reviewed context to carry.
type Request struct {
	// QuestionID selects a suggested starter question; Question is free text.
	// Exactly one is set.
	QuestionID string  `json:"question_id,omitempty"`
	Question   string  `json:"question,omitempty"`
	Context    Context `json:"context"`
}

// Context is what the operator chose to carry into this question.
type Context struct {
	// Turns are earlier questions and short answer excerpts, oldest first.
	Turns []Turn `json:"turns,omitempty"`
	// TopicIDs are corpus topics to keep in view, such as the topic a
	// Console page opens Ask Jul with.
	TopicIDs []string `json:"topic_ids,omitempty"`
}

// Turn is one carried-forward exchange. Jul suggests it in carry_forward;
// the operator may edit or remove it before the next question.
type Turn struct {
	Question string   `json:"question"`
	Answer   string   `json:"answer,omitempty"`
	TopicIDs []string `json:"topic_ids,omitempty"`
}

// conversationTurn is the provider-visible part of a carried turn.
type conversationTurn struct {
	Question string `json:"question"`
	Answer   string `json:"answer,omitempty"`
}

// Starter is a suggested question with a reviewed source mapping.
type Starter struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// validateContext bounds and screens carried context. It returns the topics
// to keep in view and a refusal reason when the context cannot be used.
func (c *corpus) validateContext(ctx Context) ([]string, string) {
	if len(ctx.Turns) > maxContextTurns {
		return nil, "context_too_large"
	}
	total := 0
	var carried []string
	addTopic := func(id string) string {
		if _, ok := c.topics[id]; !ok && id != buildTopicID {
			return "context_topic_unknown"
		}
		if !slices.Contains(carried, id) {
			carried = append(carried, id)
		}
		return ""
	}
	for _, turn := range ctx.Turns {
		if strings.TrimSpace(turn.Question) == "" || len(turn.Question) > maxQuestionBytes ||
			len(turn.Answer) > maxCarriedAnswerBytes ||
			!utf8.ValidString(turn.Question) || !utf8.ValidString(turn.Answer) {
			return nil, "context_invalid"
		}
		total += len(turn.Question) + len(turn.Answer)
		for _, text := range []string{turn.Question, turn.Answer} {
			if reason := screenInput(text); reason != "" {
				return nil, reason
			}
		}
		for _, id := range turn.TopicIDs {
			if reason := addTopic(id); reason != "" {
				return nil, reason
			}
		}
	}
	for _, id := range ctx.TopicIDs {
		if reason := addTopic(id); reason != "" {
			return nil, reason
		}
	}
	if total > maxContextBytes || len(carried) > maxCarriedTopics {
		return nil, "context_too_large"
	}
	return carried, ""
}

func conversationFrom(ctx Context) []conversationTurn {
	if len(ctx.Turns) == 0 {
		return nil
	}
	out := make([]conversationTurn, 0, len(ctx.Turns))
	for _, turn := range ctx.Turns {
		out = append(out, conversationTurn{Question: turn.Question, Answer: turn.Answer})
	}
	return out
}

// carryForward suggests what the next question may carry from this one. The
// suggestion is valid by construction: it passes the same validation and
// screening as operator-edited context, so a follow-up never fails on text Jul
// generated itself. The answer excerpt is one clipped line and is dropped when
// it would be screened; the question and topic IDs still resolve the thread.
func carryForward(question, answer string, cited []citation) *Turn {
	if strings.TrimSpace(question) == "" || len(question) > maxQuestionBytes || screenInput(question) != "" {
		return nil
	}
	answer = clipText(strings.Join(strings.Fields(answer), " "), maxCarriedAnswerBytes)
	if screenInput(answer) != "" {
		answer = ""
	}
	turn := &Turn{Question: question, Answer: answer}
	for _, ref := range cited {
		if !slices.Contains(turn.TopicIDs, ref.TopicID) {
			turn.TopicIDs = append(turn.TopicIDs, ref.TopicID)
		}
	}
	return turn
}

// clipText shortens text to at most limit bytes on a rune boundary, marking
// the cut with an ellipsis.
func clipText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	const ellipsis = "…"
	cut := limit - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut]) + ellipsis
}
