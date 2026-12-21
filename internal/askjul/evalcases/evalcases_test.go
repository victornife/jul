// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package evalcases

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"jul/internal/askjul"
	"jul/internal/buildcaps"
)

func TestProfileNamesLeanFullAndConsole(t *testing.T) {
	lean, full := map[string]bool{"ask_jul": true, "mcp": true}, map[string]bool{}
	for _, flag := range (buildcaps.Flags{}).Named() {
		full[flag.Name] = flag.Name != "ask_jul" && flag.Name != "mcp"
	}
	mixed := map[string]bool{"waf": true}
	console := map[string]bool{"console": true, "ask_jul": true}
	for capabilities, want := range map[*map[string]bool]string{&lean: "lean", &full: "full", &console: "lean+console", &mixed: ""} {
		if got := Profile(*capabilities); got != want {
			t.Errorf("Profile(%v) = %q, want %q", *capabilities, got, want)
		}
	}
	any := Conversation{Build: "any"}
	if !any.Applies("lean") || !any.Applies("full") || any.Applies("") || (Conversation{Build: "lean"}).Applies("full") {
		t.Fatal("Applies matched the wrong profiles")
	}
	if !(Conversation{Build: "lean+console"}).Applies(Profile(console)) ||
		(Conversation{Build: "lean+console"}).Applies("full") || any.Applies("lean+console") {
		t.Fatal("Console-specific cases must match the Console-only profile, not Lean/Full expectations")
	}
}

func TestMismatchRejectsEachCheckedField(t *testing.T) {
	want := Turn{ExpectedStatus: "disabled", ExpectedSources: []string{"b", "a"}, ExpectedMissingCapabilities: []string{"waf"}, ExpectedContextUse: "included"}
	good := Outcome{Status: "disabled", Sources: []string{"a", "b"}, MissingCapabilities: []string{"waf"}, ContextUse: "included"}
	if problem := Mismatch(want, good); problem != "" {
		t.Fatalf("matching outcome rejected: %s", problem)
	}
	for name, edit := range map[string]func(*Outcome){
		"status":  func(o *Outcome) { o.Status = "unsupported" },
		"sources": func(o *Outcome) { o.Sources = []string{"a"} },
		"missing": func(o *Outcome) { o.MissingCapabilities = nil },
		"context": func(o *Outcome) { o.ContextUse = "omitted" },
	} {
		got := good
		edit(&got)
		if Mismatch(want, got) == "" {
			t.Errorf("%s difference accepted", name)
		}
	}
}

func TestOutcomeOfReadsThePreparedResult(t *testing.T) {
	var result askjul.Result
	payload := `{"status":"unsupported","reason":"required_capability_not_compiled",
		"citations":[{"topic_id":"waf-per-location-policy"},{"topic_id":"build-capabilities"}],
		"missing_capabilities":["waf"],"context_use":"none",
		"carry_forward":{"question":"Where is the WAF configured?","topic_ids":["waf-per-location-policy"]}}`
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		t.Fatal(err)
	}
	got := OutcomeOf(result)
	want := Turn{ExpectedStatus: "unsupported", ExpectedSources: []string{"build-capabilities", "waf-per-location-policy"},
		ExpectedMissingCapabilities: []string{"waf"}, ExpectedContextUse: "none"}
	if problem := Mismatch(want, got); problem != "" || got.CarryForward == nil {
		t.Fatalf("outcome %s: %s", got.Key(), problem)
	}
}

func TestReplayCarriesAndFitsContext(t *testing.T) {
	c := Conversation{Turns: []Turn{{Query: "one"}, {Query: "two"}, {Query: "three"}}}
	var seen []int
	outcomes, err := Replay(c, func(request askjul.Request) (Outcome, error) {
		seen = append(seen, len(request.Context.Turns))
		return Outcome{CarryForward: &askjul.Turn{Question: request.Question}}, nil
	}, func(conversation *askjul.Context) {
		if len(conversation.Turns) > 1 {
			conversation.Turns = conversation.Turns[1:]
		}
	})
	if err != nil || len(outcomes) != 3 {
		t.Fatalf("outcomes=%d err=%v", len(outcomes), err)
	}
	if got := seen; len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 1 {
		t.Fatalf("carried turns per request = %v, want [0 1 1]", got)
	}
	if outcomes[0].Key() == (Outcome{}).Key() {
		t.Fatal("Key ignored carry_forward")
	}
	failed, err := Replay(c, func(askjul.Request) (Outcome, error) { return Outcome{}, errors.New("unavailable") }, func(*askjul.Context) {})
	if err == nil || len(failed) != 0 {
		t.Fatalf("failed replay returned %d outcomes, err %v", len(failed), err)
	}
}

func TestLoadRejectsPacksWithoutConversations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pack.toml")
	if err := os.WriteFile(path, []byte("[[open_cases]]\nid = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("pack without conversation cases loaded")
	}
	if err := os.WriteFile(path, []byte("[[conversation_cases]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("malformed pack loaded")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.toml")); err == nil {
		t.Fatal("missing pack loaded")
	}
	if cases, err := Load("../corpus/evaluation.toml"); err != nil || len(cases) == 0 {
		t.Fatalf("evaluation pack: %d cases, %v", len(cases), err)
	}
}
