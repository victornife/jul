// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

// Package evalcases replays the held-out Ask Jul conversations in
// internal/askjul/corpus/evaluation.toml through a client: the CLI's
// in-process runtime or the Console's HTTP API. It lets each client's tests
// check the same turns the corpus gate checks, carried the way that client
// carries them.
package evalcases

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"jul/internal/askjul"
	"jul/internal/buildcaps"
)

// Turn is one question and what Jul must prepare for it.
type Turn struct {
	Query                       string   `toml:"query"`
	ExpectedStatus              string   `toml:"expected_status"`
	ExpectedSources             []string `toml:"expected_sources"`
	ExpectedMissingCapabilities []string `toml:"expected_missing_capabilities"`
	ExpectedContextUse          string   `toml:"expected_context_use"`
}

// Conversation is a held-out conversation for one build profile.
type Conversation struct {
	ID    string `toml:"id"`
	Build string `toml:"build"`
	Turns []Turn `toml:"turns"`
}

// Load reads the conversation cases from an evaluation pack.
func Load(path string) ([]Conversation, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var pack struct {
		ConversationCases []Conversation `toml:"conversation_cases"`
	}
	if err := toml.Unmarshal(raw, &pack); err != nil {
		return nil, err
	}
	if len(pack.ConversationCases) == 0 {
		return nil, fmt.Errorf("%s has no conversation cases", path)
	}
	return pack.ConversationCases, nil
}

// Profile names the evaluation profile a binary's capabilities match: "lean"
// when it compiles no optional capability, "lean+console" for Console alone,
// "full" when it compiles all of them, and "" otherwise. The optional Ask Jul
// and MCP interfaces do not count.
func Profile(capabilities map[string]bool) string {
	compiled, total := 0, 0
	for _, flag := range (buildcaps.Flags{}).Named() {
		if flag.Name == "ask_jul" || flag.Name == "mcp" {
			continue
		}
		total++
		if capabilities[flag.Name] {
			compiled++
		}
	}
	switch compiled {
	case 0:
		return "lean"
	case total:
		return "full"
	}
	if compiled == 1 && capabilities["console"] {
		return "lean+console"
	}
	return ""
}

// Applies reports whether the conversation is written for profile; "any"
// conversations apply to both.
func (c Conversation) Applies(profile string) bool {
	return profile != "" && (c.Build == profile || c.Build == "any" && (profile == "lean" || profile == "full"))
}

// Outcome is the part of a prepared result the cases check.
type Outcome struct {
	Status              string
	Reason              string
	Sources             []string
	MissingCapabilities []string
	ContextUse          string
	CarryForward        *askjul.Turn
}

// OutcomeOf extracts the checked fields from a result.
func OutcomeOf(result askjul.Result) Outcome {
	out := Outcome{
		Status:              string(result.Status),
		Reason:              result.Reason,
		MissingCapabilities: result.MissingCapabilities,
		ContextUse:          string(result.ContextUse),
		CarryForward:        result.CarryForward,
	}
	for _, citation := range result.Citations {
		out.Sources = append(out.Sources, citation.TopicID)
	}
	return out
}

// Key is a comparable rendering of the outcome, carry_forward included.
func (o Outcome) Key() string {
	carried := "none"
	if o.CarryForward != nil {
		carried = fmt.Sprintf("%q/%q/%s", o.CarryForward.Question, o.CarryForward.Answer, strings.Join(o.CarryForward.TopicIDs, ","))
	}
	return fmt.Sprintf("%s/%s sources=%s missing=%s use=%s carry=%s", o.Status, o.Reason,
		strings.Join(o.Sources, ","), strings.Join(o.MissingCapabilities, ","), o.ContextUse, carried)
}

// Mismatch describes how an outcome differs from the expected turn, or
// returns "" when it matches.
func Mismatch(want Turn, got Outcome) string {
	if got.Status != want.ExpectedStatus {
		return fmt.Sprintf("status = %s/%s, want %s", got.Status, got.Reason, want.ExpectedStatus)
	}
	gotSources := append([]string(nil), got.Sources...)
	wantSources := append([]string(nil), want.ExpectedSources...)
	sort.Strings(gotSources)
	sort.Strings(wantSources)
	if strings.Join(gotSources, ",") != strings.Join(wantSources, ",") {
		return fmt.Sprintf("sources = %v, want %v", gotSources, wantSources)
	}
	if strings.Join(got.MissingCapabilities, ",") != strings.Join(want.ExpectedMissingCapabilities, ",") {
		return fmt.Sprintf("missing capabilities = %v, want %v", got.MissingCapabilities, want.ExpectedMissingCapabilities)
	}
	if want.ExpectedContextUse != "" && got.ContextUse != want.ExpectedContextUse {
		return fmt.Sprintf("context use = %s, want %s", got.ContextUse, want.ExpectedContextUse)
	}
	return ""
}

// Replay asks each turn through prepare, carrying the previous result's
// carry_forward and letting fit drop the oldest turns as the client does.
func Replay(c Conversation, prepare func(askjul.Request) (Outcome, error), fit func(*askjul.Context)) ([]Outcome, error) {
	var conversation askjul.Context
	outcomes := make([]Outcome, 0, len(c.Turns))
	for i, turn := range c.Turns {
		got, err := prepare(askjul.Request{Question: turn.Query, Context: conversation})
		if err != nil {
			return outcomes, fmt.Errorf("turn %d %q: %w", i+1, turn.Query, err)
		}
		outcomes = append(outcomes, got)
		if got.CarryForward != nil {
			conversation.Turns = append(conversation.Turns, *got.CarryForward)
			fit(&conversation)
		}
	}
	return outcomes, nil
}
