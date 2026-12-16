// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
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

func TestAskJulWelcomeAndResultFormatting(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	overview.Provider.Destination = "https://provider.example.test/v1"
	overview.Provider.Model = "test-model"

	var out bytes.Buffer
	oldOut := stdout
	stdout = &out
	t.Cleanup(func() { stdout = oldOut })
	printAskJulWelcome(overview)
	if !strings.Contains(out.String(), "https://provider.example.test/v1 · test-model") {
		t.Fatalf("configured provider destination omitted: %s", out.String())
	}

	out.Reset()
	_, result := runtime.PrepareRequest(context.Background(), askjul.Request{Question: "How do I do that?"}, "operator-local")
	if result.Status != "clarification_needed" || result.Answer == "" || len(result.Suggestions) == 0 {
		t.Fatalf("expected a local clarification with suggestions, got %+v", result)
	}
	overview.Provider.State = "enabled"
	printAskJulResult(result, overview)
	if !strings.Contains(out.String(), result.Answer) || !strings.Contains(out.String(), "Try one of these:") {
		t.Fatalf("answer or suggestions omitted: %s", out.String())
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
	var errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	out := &askJulAnswerer{typeLine: func(line string) { _, _ = io.WriteString(writer, line+"\n") }, answers: [][]string{{"no"}}}
	stdout, stderr = out, &errOut
	askJulInput = reader
	askJulTerminal = func() bool { return true }

	if code := cmdAskJul([]string{"--settings", path, "How do I start and validate a first reverse proxy?"}); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), " to send, or press Enter to cancel: ") ||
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
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("preview omitted %q: %s", expected, out.String())
		}
	}
	var request askJulProviderQuestion
	if err := json.Unmarshal([]byte(preview.Payload.Messages[1].Content), &request); err != nil {
		t.Fatal(err)
	}
	request.Conversation = append(request.Conversation, struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}{Question: "Earlier question", Answer: "Earlier answer"})
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	preview.Payload.Messages[1].Content = string(encoded)
	out.Reset()
	if err := printAskJulPreview(preview); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Carried turn 1 question: Earlier question") ||
		!strings.Contains(out.String(), "Carried turn 1 answer: Earlier answer") {
		t.Fatalf("preview omitted carried conversation: %s", out.String())
	}
}

func TestAskJulPreviewMakesUnicodeFormatCharactersVisible(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_PREVIEW_UNICODE_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}

	question := "How do I start and validate a first reverse proxy? 👩‍💻"
	preview, result := runtime.PrepareRequest(
		context.Background(),
		askjul.Request{Question: question},
		"operator-local",
	)
	if result.Status != "available" {
		t.Fatalf("prepare status = %q/%q", result.Status, result.Reason)
	}
	var prepared askJulProviderQuestion
	if err := json.Unmarshal([]byte(preview.Payload.Messages[1].Content), &prepared); err != nil {
		t.Fatal(err)
	}
	if prepared.Question != question {
		t.Fatalf("prepared question = %q, want %q", prepared.Question, question)
	}

	var out bytes.Buffer
	oldOut := stdout
	stdout = &out
	t.Cleanup(func() { stdout = oldOut })
	if err := printAskJulPreview(preview); err != nil {
		t.Fatal(err)
	}
	reviewed := "Exact question: " + strconv.QuoteToGraphic(prepared.Question) + "\n"
	if !strings.Contains(out.String(), reviewed) || !strings.Contains(reviewed, `\u200d`) {
		t.Fatalf("review did not visibly represent the exact provider question: %s", out.String())
	}

	priorQuestion := "A broader route wins when I expected an exact match. Why? 👩‍💻"
	priorAnswer := "The exact route is checked first. 👩‍💻"
	preview, result = runtime.PrepareRequest(context.Background(), askjul.Request{
		Question: "Why does that route have priority?",
		Context: askjul.Context{
			Turns: []askjul.Turn{{
				Question: priorQuestion,
				Answer:   priorAnswer,
				TopicIDs: []string{"route-selection"},
			}},
			TopicIDs: []string{"route-selection"},
		},
	}, "operator-local")
	if result.Status != "available" {
		t.Fatalf("follow-up prepare status = %q/%q", result.Status, result.Reason)
	}
	if err := json.Unmarshal([]byte(preview.Payload.Messages[1].Content), &prepared); err != nil {
		t.Fatal(err)
	}
	if len(prepared.Conversation) != 1 || prepared.Conversation[0].Question != priorQuestion ||
		prepared.Conversation[0].Answer != priorAnswer {
		t.Fatalf("prepared conversation = %+v, want the exact carried turn", prepared.Conversation)
	}
	out.Reset()
	if err := printAskJulPreview(preview); err != nil {
		t.Fatal(err)
	}
	for _, reviewedTurn := range []string{
		"Carried turn 1 question: " + strconv.QuoteToGraphic(prepared.Conversation[0].Question) + "\n",
		"Carried turn 1 answer: " + strconv.QuoteToGraphic(prepared.Conversation[0].Answer) + "\n",
	} {
		if !strings.Contains(out.String(), reviewedTurn) || !strings.Contains(reviewedTurn, `\u200d`) {
			t.Errorf("review omitted the exact carried text %q: %s", reviewedTurn, out.String())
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

type askJulErrorReader struct{}

func (askJulErrorReader) Read([]byte) (int, error) {
	return 0, errors.New("injected input error")
}

func runAskJulForTest(t *testing.T, args []string, input io.Reader, terminal bool) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	stdout, stderr = &out, &errOut
	askJulInput = input
	askJulTerminal = func() bool { return terminal }
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
	code := cmdAskJul(args)
	return code, out.String(), errOut.String()
}

func TestAskJulCommandFlagsErrorsAndInputRefusal(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		input      io.Reader
		terminal   bool
		wantCode   int
		wantOutput string
		wantError  string
	}{
		{name: "help", args: []string{"--help"}, wantOutput: "Usage:"},
		{name: "unknown flag", args: []string{"--unknown"}, wantCode: 2, wantError: "flag provided but not defined"},
		{name: "positional flag", args: []string{"--", "-not-a-question"}, wantCode: 2, wantError: "Usage: jul ask"},
		{name: "bad settings", args: []string{"--settings", filepath.Join(t.TempDir(), "missing.toml"), "question"}, wantCode: 1, wantOutput: "settings_invalid"},
		{name: "empty piped question", input: strings.NewReader(""), wantCode: 2, wantError: "needs a question"},
		{name: "question read error", input: askJulErrorReader{}, wantCode: 2, wantError: "could not read a question"},
		{name: "unsafe question", args: []string{"password=example-secret"}, wantCode: 2, wantOutput: "input_refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := runAskJulForTest(t, tt.args, tt.input, tt.terminal)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d; stdout=%s; stderr=%s", code, tt.wantCode, out, errOut)
			}
			if tt.wantOutput != "" && !strings.Contains(out, tt.wantOutput) {
				t.Errorf("stdout omitted %q: %s", tt.wantOutput, out)
			}
			if tt.wantError != "" && !strings.Contains(errOut, tt.wantError) {
				t.Errorf("stderr omitted %q: %s", tt.wantError, errOut)
			}
		})
	}
}

func TestAskJulChatReportsInputErrorsAndContextCommands(t *testing.T) {
	code, _, errOut := runAskJulForTest(t, nil, askJulErrorReader{}, true)
	if code != 2 || !strings.Contains(errOut, "Ask Jul input error") {
		t.Fatalf("chat input failure = code %d, stderr=%s", code, errOut)
	}

	input := strings.NewReader("\n/context\n/context drop\n/context topic add first-proxy\n/context topic add first-proxy\n/context topic drop missing\n/context mystery\n/context topic add a\n/context topic add b\n/context topic add c\n/context topic add d\n/context topic add e\n/context topic add f\n/context topic add g\n/unknown\n/quit\n")
	code, out, errOut := runAskJulForTest(t, nil, input, true)
	for _, expected := range []string{
		"Edit with /context clear",
		"Context unchanged: usage: /context drop N",
		`topic "missing" is not in the carried context`,
		"Context unchanged: carried context exceeds its size or topic limit",
		"use /context, /context clear",
		"Commands: /new, /context, /include, /standalone, /finding clear, /quit",
	} {
		if !strings.Contains(out, expected) {
			t.Errorf("chat output omitted %q: %s", expected, out)
		}
	}
	if code != 0 || errOut != "" {
		t.Fatalf("chat exit = %d, stderr=%s", code, errOut)
	}
	code, _, errOut = runAskJulForTest(t, nil, strings.NewReader(""), true)
	if code != 0 || errOut != "" {
		t.Fatalf("empty chat exit = %d, stderr=%s", code, errOut)
	}
}

func TestAskJulContextCommandsAndValidation(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	conversation := askjul.Context{
		Turns:    []askjul.Turn{{Question: "Old question", Answer: "Old answer", TopicIDs: []string{"first-proxy"}}},
		TopicIDs: []string{"first-proxy"},
	}
	if err := editAskJulContext("/context topic add first-proxy", &conversation); err != nil {
		t.Fatal(err)
	}
	if len(conversation.TopicIDs) != 1 {
		t.Fatalf("duplicate topic add changed context: %+v", conversation)
	}
	if err := editAskJulContext("/context topic add configuration-check", &conversation); err != nil {
		t.Fatal(err)
	}
	if err := editAskJulContext("/context topic drop first-proxy", &conversation); err != nil {
		t.Fatal(err)
	}
	if err := editAskJulContext("/context drop 1", &conversation); err != nil {
		t.Fatal(err)
	}
	if len(conversation.Turns) != 0 || len(conversation.TopicIDs) != 1 || conversation.TopicIDs[0] != "configuration-check" {
		t.Fatalf("valid context edits = %+v", conversation)
	}

	cloneSource := askjul.Context{Turns: []askjul.Turn{{Question: "q", TopicIDs: []string{"first-proxy"}}}, TopicIDs: []string{"first-proxy"}}
	clone := cloneAskJulContext(cloneSource)
	clone.Turns[0].TopicIDs[0] = "changed"
	clone.TopicIDs[0] = "changed"
	if cloneSource.Turns[0].TopicIDs[0] != "first-proxy" || cloneSource.TopicIDs[0] != "first-proxy" {
		t.Fatal("context clone aliases source topic slices")
	}

	invalidCommands := []string{
		"/context drop",
		"/context drop nope",
		"/context drop 2",
		"/context question",
		"/context question nope replacement",
		"/context answer 2 replacement",
		"/context topic",
		"/context topic remove first-proxy",
		"/context topic drop missing",
		"/context unknown",
	}
	for _, command := range invalidCommands {
		t.Run(command, func(t *testing.T) {
			value := askjul.Context{Turns: []askjul.Turn{{Question: "q", Answer: "a"}}, TopicIDs: []string{"first-proxy"}}
			if err := editAskJulContext(command, &value); err == nil {
				t.Fatalf("invalid command %q succeeded", command)
			}
		})
	}
	var cleared askjul.Context
	cleared.Turns = []askjul.Turn{{Question: "q"}}
	cleared.TopicIDs = []string{"first-proxy"}
	if err := editAskJulContext("/context clear", &cleared); err != nil || len(cleared.Turns)+len(cleared.TopicIDs) != 0 {
		t.Fatalf("clear context = %+v, err=%v", cleared, err)
	}

	for name, value := range map[string]askjul.Context{
		"too many turns": {Turns: []askjul.Turn{{Question: "1"}, {Question: "2"}, {Question: "3"}, {Question: "4"}}},
		"empty question": {Turns: []askjul.Turn{{Question: " "}}},
		"question limit": {Turns: []askjul.Turn{{Question: strings.Repeat("q", overview.Limits.QuestionBytes+1)}}},
		"answer limit":   {Turns: []askjul.Turn{{Question: "q", Answer: strings.Repeat("a", overview.Limits.CarriedAnswerBytes+1)}}},
		"context bytes":  {Turns: []askjul.Turn{{Question: strings.Repeat("q", overview.Limits.QuestionBytes), Answer: strings.Repeat("a", overview.Limits.CarriedAnswerBytes)}, {Question: strings.Repeat("r", overview.Limits.QuestionBytes)}}},
		"topic limit":    {TopicIDs: []string{"a", "b", "c", "d", "e", "f", "g"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateAskJulContext(value, overview); err == nil {
				t.Fatalf("invalid context %+v was accepted", value)
			}
		})
	}
	if maxConversationTurns(askjul.Overview{}) != 3 || maxConversationTurns(overview) != overview.Limits.ContextTurns {
		t.Fatal("conversation turn limit did not use configured value or fallback")
	}
}

func TestAskJulInputAndOutputHelpers(t *testing.T) {
	ctx := context.Background()
	ready := newAskJulInputLines()
	ready.push("question")
	ready.finish(nil)
	if line, ok, err := nextAskJulLine(ctx, ready); !ok || err != nil || line != "question" {
		t.Fatalf("line read = %q, %t, %v", line, ok, err)
	}
	// EOF reads once as an empty line, then as closed.
	closed := newAskJulInputLines()
	closed.finish(nil)
	if line, ok, err := nextAskJulLine(ctx, closed); !ok || err != nil || line != "" {
		t.Fatalf("EOF line = %q, %t, %v", line, ok, err)
	}
	if _, ok, err := nextAskJulLine(ctx, closed); ok || err != nil {
		t.Fatalf("closed line channel = %t, %v", ok, err)
	}
	readFailure := newAskJulInputLines()
	readFailure.finish(errors.New("line failure"))
	if _, ok, err := nextAskJulLine(ctx, readFailure); ok || err == nil {
		t.Fatalf("line error was lost: %t, %v", ok, err)
	}
	if _, ok, err := nextAskJulLine(ctx, readFailure); ok || err != nil {
		t.Fatalf("line error was reported twice: %t, %v", ok, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, ok, err := nextAskJulLine(cancelled, nil); ok || err != nil {
		t.Fatalf("cancelled line read = %t, %v", ok, err)
	}

	scanned := askJulLines(strings.NewReader("line\n"))
	if line, ok, err := nextAskJulLine(ctx, scanned); !ok || err != nil || line != "line" {
		t.Fatalf("scanned line = %q, %t, %v", line, ok, err)
	}
	tooLong := askJulLines(strings.NewReader(strings.Repeat("x", askJulQuestionLimit()+2)))
	if _, ok, err := nextAskJulLine(ctx, tooLong); ok || err == nil {
		t.Fatalf("oversized scanner input = %t, %v", ok, err)
	}
	if _, err := readAskJulQuestion(askJulErrorReader{}); err == nil {
		t.Fatal("question reader error was discarded")
	}
	for _, tc := range []struct {
		input      string
		switchable bool
		want       askJulAnswer
	}{
		{"k7mx\n", false, askJulSend},
		{" K7MX \n", true, askJulSend},
		{"\n", true, askJulDecline},
		{"no\n", true, askJulDecline},
		{"N\n", false, askJulDecline},
		{"c\n", true, askJulSwitch},
		{"c\n", false, askJulMismatch},
		{"y\n", true, askJulMismatch},
		{"YES\n", false, askJulMismatch},
		{"K7M\n", false, askJulMismatch},
	} {
		if answer, err := readAskJulConfirmation(ctx, askJulLines(strings.NewReader(tc.input)), tc.switchable, "K7MX"); err != nil || answer != tc.want {
			t.Fatalf("confirmation %q (switchable %t) = %d, %v", tc.input, tc.switchable, answer, err)
		}
	}
	if answer, err := readAskJulConfirmation(ctx, closed, true, "K7MX"); err == nil || answer != askJulDecline {
		t.Fatalf("closed confirmation = %d, %v", answer, err)
	}
	confirmationFailure := newAskJulInputLines()
	confirmationFailure.finish(errors.New("confirmation input failed"))
	if answer, err := readAskJulConfirmation(ctx, confirmationFailure, true, "K7MX"); err == nil || answer != askJulDecline {
		t.Fatalf("confirmation read error = %d, %v", answer, err)
	}
	// Codes are drawn from the unambiguous alphabet and never repeat on one
	// input, so no answer meant for one review can match another.
	issued := newAskJulInputLines()
	seen := map[string]bool{}
	for i := 0; i < 2000; i++ {
		code := issued.issueCode()
		if len(code) != askJulCodeLength || strings.Trim(code, askJulCodeAlphabet) != "" || seen[code] {
			t.Fatalf("code %d = %q (repeat %t)", i, code, seen[code])
		}
		seen[code] = true
	}
	// Lines beyond the limit are dropped, reported once, and counted by a
	// review that discards what was typed before it; end of input survives.
	flood := newAskJulInputLines()
	for i := 0; i <= askJulPendingLineLimit; i++ {
		flood.push("y")
	}
	flood.finish(nil)
	if dropped := flood.takeDropped(); dropped != 1 || flood.takeDropped() != 0 {
		t.Fatalf("dropped lines = %d, want 1 reported once", dropped)
	}
	flood.push("y")
	if discarded := flood.discard(); discarded != askJulPendingLineLimit+1 {
		t.Fatalf("discarded lines = %d, want %d", discarded, askJulPendingLineLimit+1)
	}
	if line, ok, err := nextAskJulLine(ctx, flood); !ok || err != nil || line != "" {
		t.Fatalf("input end was lost by discard: %q, %t, %v", line, ok, err)
	}
	if !allowAskJul(ctx, "operator-local") || allowAskJul(ctx, "viewer") {
		t.Fatal("local CLI authorization accepted an unexpected principal")
	}
	if safe := safeAskJulText("safe\x00text\u200b\nline\t"); safe != "safetext\nline\t" {
		t.Fatalf("unsafe control characters were retained: %q", safe)
	}
}

func TestAskJulTerminalDetectionRejectsRedirectedStreams(t *testing.T) {
	stdin, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutReader, stdout, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdinWriter.Close()
		t.Fatal(err)
	}
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdin, stdout
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldStdin, oldStdout
		_ = stdin.Close()
		_ = stdinWriter.Close()
		_ = stdoutReader.Close()
		_ = stdout.Close()
	})
	if isAskJulTerminal() {
		t.Fatal("redirected pipe streams were mistaken for an interactive terminal")
	}
}

func TestAskJulPreviewRejectsMismatchedRequestDetails(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_PREVIEW_GUARD_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	preview, result := runtime.Prepare(context.Background(), "first-proxy", "operator-local")
	if result.Status != "available" {
		t.Fatalf("prepare status = %q", result.Status)
	}

	clone := func() askjul.Preview {
		copy := preview
		copy.Payload.Messages = append(copy.Payload.Messages[:0:0], preview.Payload.Messages...)
		return copy
	}
	invalid := []struct {
		name   string
		mutate func(*askjul.Preview)
	}{
		{name: "missing model", mutate: func(value *askjul.Preview) { value.Payload.Model = "" }},
		{name: "wrong message count", mutate: func(value *askjul.Preview) { value.Payload.Messages = nil }},
		{name: "wrong system role", mutate: func(value *askjul.Preview) { value.Payload.Messages[0].Role = "user" }},
		{name: "wrong user role", mutate: func(value *askjul.Preview) { value.Payload.Messages[1].Role = "system" }},
		{name: "invalid payload json", mutate: func(value *askjul.Preview) { value.Payload.Messages[1].Content = "{" }},
		{name: "question mismatch", mutate: func(value *askjul.Preview) {
			var request askJulProviderQuestion
			if err := json.Unmarshal([]byte(value.Payload.Messages[1].Content), &request); err != nil {
				t.Fatal(err)
			}
			request.Question = "different question"
			encoded, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			value.Payload.Messages[1].Content = string(encoded)
		}},
		{name: "missing destination", mutate: func(value *askjul.Preview) { value.Destination = "" }},
		{name: "missing credential owner", mutate: func(value *askjul.Preview) { value.CredentialOwner = "" }},
		{name: "build mismatch", mutate: func(value *askjul.Preview) { value.Build.Version += "-different" }},
		{name: "missing sources", mutate: func(value *askjul.Preview) {
			var request askJulProviderQuestion
			if err := json.Unmarshal([]byte(value.Payload.Messages[1].Content), &request); err != nil {
				t.Fatal(err)
			}
			request.Sources = nil
			encoded, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			value.Payload.Messages[1].Content = string(encoded)
		}},
		{name: "incomplete source", mutate: func(value *askjul.Preview) {
			var request askJulProviderQuestion
			if err := json.Unmarshal([]byte(value.Payload.Messages[1].Content), &request); err != nil {
				t.Fatal(err)
			}
			request.Sources[0].Content = ""
			encoded, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			value.Payload.Messages[1].Content = string(encoded)
		}},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			oldOut := stdout
			stdout = &out
			t.Cleanup(func() { stdout = oldOut })
			value := clone()
			tt.mutate(&value)
			if err := printAskJulPreview(value); err == nil {
				t.Fatal("invalid provider request was accepted")
			}
			if strings.Contains(out.String(), "Send this request?") {
				t.Fatalf("invalid request displayed a confirmation prompt: %s", out.String())
			}
		})
	}
}

func TestAskJulEndOfInputAtTheReviewDeclines(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_EOF_CREDENTIAL}"`)
	reader, writer := io.Pipe()
	var errOut bytes.Buffer
	// Ctrl+D at the prompt ends input after the review is shown.
	out := &askJulAnswerer{typeLine: func(string) { _ = writer.Close() }, answers: [][]string{{""}}}
	useAskJulStreams(t, out, &errOut, reader)
	if code := cmdAskJul([]string{"--settings", path, "How do I start and validate a first reverse proxy?"}); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Provider request cancelled; nothing was sent.") {
		t.Fatalf("end of input did not decline the review:\n%s", out.String())
	}
}
