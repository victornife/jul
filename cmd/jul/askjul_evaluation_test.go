// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"context"
	"testing"

	"jul/internal/askjul"
	"jul/internal/askjul/evalcases"
)

// TestAskJulCLIConversationEvaluation replays the held-out follow-up and
// topic-switch conversations the way jul ask carries them, and checks the
// cases written for this binary's build profile.
func TestAskJulCLIConversationEvaluation(t *testing.T) {
	cases, err := evalcases.Load("../../internal/askjul/corpus/evaluation.toml")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	profile := evalcases.Profile(runtime.BuildInfo().Capabilities)
	if profile == "" {
		t.Skip("conversation cases are written for the Lean and Full build profiles")
	}
	checked := 0
	for _, c := range cases {
		if !c.Applies(profile) {
			continue
		}
		checked++
		t.Run(c.ID, func(t *testing.T) {
			outcomes, err := evalcases.Replay(c, func(request askjul.Request) (evalcases.Outcome, error) {
				_, result := runtime.PrepareRequest(context.Background(), request, "operator")
				return evalcases.OutcomeOf(result), nil
			}, func(conversation *askjul.Context) { fitAskJulContext(conversation, overview) })
			if err != nil {
				t.Fatal(err)
			}
			for i, got := range outcomes {
				if problem := evalcases.Mismatch(c.Turns[i], got); problem != "" {
					t.Errorf("turn %d %q: %s", i+1, c.Turns[i].Query, problem)
				}
			}
		})
	}
	if checked == 0 {
		t.Fatalf("no %s conversation cases", profile)
	}
}
