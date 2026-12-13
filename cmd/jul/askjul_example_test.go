// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAskJulExampleSettingsRunWithoutSecrets runs the committed no-secret
// example through jul ask and its real settings parser, as
// examples/ask-jul/run.sh does, and proves nothing is sent.
func TestAskJulExampleSettingsRunWithoutSecrets(t *testing.T) {
	t.Setenv("JUL_ASK_JUL_CREDENTIAL", "")
	dir := t.TempDir()
	private := func(name string) string {
		data, err := os.ReadFile(filepath.Join("..", "..", "examples", "ask-jul", name))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		useAskJulStreams(t, &out, &errOut, strings.NewReader(""))
		askJulTerminal = func() bool { return false }
		if code := cmdAskJul(args); code != 0 {
			t.Fatalf("jul ask %v exit = %d, stderr=%s, stdout=%s", args, code, errOut.String(), out.String())
		}
		return out.String()
	}
	const question = "How do I validate a configuration with jul check?"

	provider := run("--settings", private("provider.example.toml"), question)
	for _, want := range []string{
		"No provider request was sent: confirmation requires an interactive terminal.",
		"Provider egress: not_sent",
		"docs/cli.md#jul-check",
	} {
		if !strings.Contains(provider, want) {
			t.Fatalf("provider example output lacks %q:\n%s", want, provider)
		}
	}

	disabled := run("--settings", private("disabled.toml"), question)
	if !strings.Contains(disabled, "Ask Jul: disabled (feature_disabled)") || !strings.Contains(disabled, "docs/cli.md#jul-check") {
		t.Fatalf("disabled example did not answer locally:\n%s", disabled)
	}
}
