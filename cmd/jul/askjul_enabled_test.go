// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jul/internal/askjul"
)

func TestAskJulOneShotWithoutProviderUsesLocalHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader("")
	askJulTerminal = func() bool { return false }

	if code := cmdAskJul([]string{"How do I start and validate a first reverse proxy?"}); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "disabled") || !strings.Contains(out.String(), "jul run --proxy") ||
		!strings.Contains(out.String(), "jul check") || strings.Contains(out.String(), "Send this request?") {
		t.Fatalf("local-help output = %s", out.String())
	}
}

func TestAskJulReadsPipedQuestionWithoutSending(t *testing.T) {
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader("How do I start and validate a first reverse proxy?\n")
	askJulTerminal = func() bool { return false }

	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "disabled") || strings.Contains(out.String(), "Send this request?") {
		t.Fatalf("piped-question output = %s", out.String())
	}
}

func TestAskJulRejectsOversizedPipedQuestion(t *testing.T) {
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader(strings.Repeat("x", askJulQuestionLimit()+1))
	askJulTerminal = func() bool { return false }
	if code := cmdAskJul(nil); code != 2 || !strings.Contains(errOut.String(), "2 KiB") {
		t.Fatalf("oversized input = code %d, stderr=%s", code, errOut.String())
	}
}

func TestAskJulNonTTYWithConfiguredProviderNeverSends(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_NONTTY_MISSING_CREDENTIAL}"`)
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader("")
	askJulTerminal = func() bool { return false }

	if code := cmdAskJul([]string{"--settings", path, "How do I start and validate a first reverse proxy?"}); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "No provider request was sent") ||
		!strings.Contains(out.String(), "jul run --proxy") || strings.Contains(errOut.String(), "credential") {
		t.Fatalf("non-TTY output = %s; stderr=%s", out.String(), errOut.String())
	}
}

func TestAskJulInteractiveCancelDoesNotResolveCredential(t *testing.T) {
	t.Setenv("ASKJUL_CANCEL_CREDENTIAL", "")
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_CANCEL_CREDENTIAL}"`)
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader("no\n")
	askJulTerminal = func() bool { return true }

	if code := cmdAskJul([]string{"--settings", path, "How do I start and validate a first reverse proxy?"}); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Send this request? [y/N]:") ||
		!strings.Contains(out.String(), "Provider request cancelled; nothing was sent.") ||
		strings.Contains(errOut.String(), "credential") {
		t.Fatalf("cancel output = %s; stderr=%s", out.String(), errOut.String())
	}
}

func TestAskJulInteractiveConversationCommandsAndCarry(t *testing.T) {
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	stdout, stderr = &out, &errOut
	askJulInput = strings.NewReader("How do I start and validate a first reverse proxy?\n/context\n/new\n/quit\n")
	askJulTerminal = func() bool { return true }

	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	for _, expected := range []string{"Suggested questions:", "jul run --proxy", "first-proxy", "Started a new conversation."} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("interactive output omitted %q: %s", expected, out.String())
		}
	}
}

func TestAskJulContextEditsPreserveTextAndRejectOversize(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	conversation := askjul.Context{
		Turns: []askjul.Turn{{Question: "Old question", Answer: "Old answer", TopicIDs: []string{"first-proxy"}}},
	}
	if err := editAskJulContext("/context question 1 How do I validate that?", &conversation); err != nil {
		t.Fatal(err)
	}
	if err := editAskJulContext("/context answer 1 Run jul check before serving", &conversation); err != nil {
		t.Fatal(err)
	}
	if conversation.Turns[0].Question != "How do I validate that?" ||
		conversation.Turns[0].Answer != "Run jul check before serving" {
		t.Fatalf("edited context = %+v", conversation)
	}
	if err := validateAskJulContext(conversation, overview); err != nil {
		t.Fatalf("valid edited context rejected: %v", err)
	}
	original := cloneAskJulContext(conversation)
	oversized := strings.Repeat("x", overview.Limits.CarriedAnswerBytes+1)
	if err := editAskJulContext("/context answer 1 "+oversized, &conversation); err != nil {
		t.Fatal(err)
	}
	if err := validateAskJulContext(conversation, overview); err == nil {
		t.Fatal("oversized edited context accepted")
	}
	if original.Turns[0].Answer == conversation.Turns[0].Answer {
		t.Fatal("oversized context test did not change the answer")
	}
}

func TestAskJulPreviewRejectsMalformedPayloadBeforePrompt(t *testing.T) {
	var out bytes.Buffer
	oldOut := stdout
	stdout = &out
	t.Cleanup(func() { stdout = oldOut })

	if err := printAskJulPreview(askjul.Preview{}); err == nil {
		t.Fatal("malformed preview was accepted")
	}
	if strings.Contains(out.String(), "Send this request?") {
		t.Fatalf("malformed preview displayed a send prompt: %s", out.String())
	}
}

func TestAskJulPreviewShowsTheBuildFactsSentToProvider(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_PREVIEW_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	preview, result := runtime.Prepare(context.Background(), "first-proxy", "operator-local")
	if result.Status != "available" {
		t.Fatalf("prepare status = %q", result.Status)
	}

	var out bytes.Buffer
	oldOut := stdout
	stdout = &out
	t.Cleanup(func() { stdout = oldOut })
	if err := printAskJulPreview(preview); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"Build capabilities sent:",
		"Documentation manifest:",
		"Exact question:",
		"Send this request? [y/N]:",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("preview omitted %q: %s", expected, out.String())
		}
	}
}

func askJulSettingsFile(t *testing.T, credential string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ask-jul.toml")
	data := `enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "test-model"
` + credential + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
