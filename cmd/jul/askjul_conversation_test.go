// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"jul/internal/askjul"
)

// lockedBuffer lets a test observe session output while the session runs.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func useAskJulStreams(t *testing.T, out, errOut io.Writer, input io.Reader) {
	t.Helper()
	oldOut, oldErr, oldInput, oldTerminal := stdout, stderr, askJulInput, askJulTerminal
	stdout, stderr, askJulInput = out, errOut, input
	askJulTerminal = func() bool { return true }
	t.Cleanup(func() {
		stdout, stderr, askJulInput, askJulTerminal = oldOut, oldErr, oldInput, oldTerminal
	})
}

func waitForAskJulOutput(t *testing.T, out *lockedBuffer, text string, count int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for strings.Count(out.String(), text) < count {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %q (x%d): %s", text, count, out.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAskJulChatFollowUpUsesGeneratedContextWithoutEditing(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"How do I start and validate a first reverse proxy?\nHow do I validate that?\n/context\n/quit\n"))

	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	if strings.Contains(text, "pasted_text_too_long") || strings.Contains(text, "insufficient_evidence") ||
		strings.Contains(text, "Ask Jul request failed") {
		t.Fatalf("follow-up was refused: %s", text)
	}
	if strings.Count(text, "docs/getting-started.md#proxy-to-a-backend") < 2 || !strings.Contains(text, "jul check") {
		t.Fatalf("follow-up did not return cited validation guidance: %s", text)
	}
	if !strings.Contains(text, "Local guidance: ") {
		t.Fatalf("/context did not show the generated carried reference: %s", text)
	}
}

func TestAskJulChatInterruptCancelsOnlyTheCurrentTurn(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_INTERRUPT_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	out := &lockedBuffer{}
	useAskJulStreams(t, out, io.Discard, reader)
	interrupts := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() { done <- runAskJulChat(context.Background(), runtime, interrupts) }()

	write := func(line string) {
		t.Helper()
		if _, err := io.WriteString(writer, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	waitForAskJulOutput(t, out, "ask> ", 1)
	write("How do I start and validate a first reverse proxy?")
	waitForAskJulOutput(t, out, "Send this request? [y/N]: ", 1)
	interrupts <- os.Interrupt
	waitForAskJulOutput(t, out, "Request cancelled. Provider egress: not_sent. Your conversation is kept", 1)
	waitForAskJulOutput(t, out, "ask> ", 2)

	// The session is still usable after the cancelled turn.
	write("/context")
	waitForAskJulOutput(t, out, "ask> ", 3)
	interrupts <- os.Interrupt
	select {
	case code := <-done:
		if code != 130 {
			t.Fatalf("idle interrupt exit = %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("idle interrupt did not end the session")
	}
	if !strings.Contains(out.String(), "Ask Jul ended.") {
		t.Fatalf("missing session end notice: %s", out.String())
	}
}

func TestAskJulCancelledConfirmationRetiresPreview(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_RETIRE_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	useAskJulStreams(t, io.Discard, io.Discard, strings.NewReader(""))
	ctx, cancel := context.WithCancel(context.Background())
	lines := make(chan askJulLine)
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	result, err := askJulRequest(ctx, runtime, overview,
		askjul.Request{Question: "How do I start and validate a first reverse proxy?"}, true, lines)
	if err == nil || result.ProviderEgress != "not_sent" {
		t.Fatalf("cancelled confirmation = %+v, %v", result, err)
	}
	// The preview token is retired, so a fresh preparation is the only way forward.
	preview, prepared := runtime.PrepareRequest(context.Background(),
		askjul.Request{Question: "How do I start and validate a first reverse proxy?"}, "operator-local")
	if prepared.Status != "available" || preview.Token == "" {
		t.Fatalf("fresh preparation = %+v", prepared)
	}
}

func TestAskJulBuildQuestionPreviewsGeneratedBuildSource(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_BUILD_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	const question = "Does this build include the NGINX importer?"
	preview, result := runtime.PrepareRequest(context.Background(), askjul.Request{Question: question}, "operator-local")
	hasImporter := runtime.BuildInfo().Capabilities["importer"]
	if !hasImporter {
		if result.Status != "unsupported" || !slices.Contains(result.MissingCapabilities, "importer") {
			t.Fatalf("build without importer = %+v", result)
		}
		var out bytes.Buffer
		useAskJulStreams(t, &out, io.Discard, strings.NewReader(""))
		printAskJulResult(result, runtime.Overview(context.Background()))
		if !strings.Contains(out.String(), "This build does not include: importer.") ||
			!strings.Contains(out.String(), "generated from this binary") {
			t.Fatalf("unsupported build answer = %s", out.String())
		}
		return
	}
	if result.Status != "available" {
		t.Fatalf("build question status = %+v", result)
	}
	var out bytes.Buffer
	useAskJulStreams(t, &out, io.Discard, strings.NewReader(""))
	if err := printAskJulPreview(preview); err != nil {
		t.Fatalf("build source preview rejected: %v", err)
	}
	if !strings.Contains(out.String(), "--- build-capabilities · jul capabilities --json ---") ||
		!strings.Contains(out.String(), "Send this request? [y/N]: ") {
		t.Fatalf("build source preview = %s", out.String())
	}
}

type askJulFailingWriter struct{ after int }

func (w *askJulFailingWriter) Write(p []byte) (int, error) {
	if w.after <= 0 {
		return 0, errors.New("terminal closed")
	}
	w.after--
	return len(p), nil
}

func TestAskJulPreviewWriteFailureStopsBeforeConfirmation(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_WRITE_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	preview, result := runtime.Prepare(context.Background(), "first-proxy", "operator-local")
	if result.Status != "available" {
		t.Fatalf("prepare status = %q", result.Status)
	}
	useAskJulStreams(t, &askJulFailingWriter{after: 3}, io.Discard, strings.NewReader(""))
	if err := printAskJulPreview(preview); err == nil || !strings.Contains(err.Error(), "preview could not be displayed") {
		t.Fatalf("preview write failure = %v", err)
	}
	lines := make(chan askJulLine, 1)
	lines <- askJulLine{text: "y"}
	_, err = askJulRequest(context.Background(), runtime, runtime.Overview(context.Background()),
		askjul.Request{QuestionID: "first-proxy"}, true, lines)
	if err == nil || len(lines) != 1 {
		t.Fatalf("confirmation was read after a failed preview: %v", err)
	}
}

func TestAskJulProvenanceLabels(t *testing.T) {
	cases := map[string]string{
		askJulProvenance("build-capabilities", "1.0", "abc", false, false): "generated from this binary, Jul 1.0",
		askJulProvenance("first-proxy", "1.0", "abc", true, true):          "Jul 1.0, package verified",
		askJulProvenance("first-proxy", "1.0", "abc", true, false):         "Jul 1.0, source pinned to commit abc; package not verified",
		askJulProvenance("first-proxy", "1.0", "abc", false, false):        "Jul 1.0, local source reference; this build is not pinned to a clean commit",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("provenance = %q, want %q", got, want)
		}
	}
	if askJulSourceRef("jul capabilities --json", "") != "jul capabilities --json" ||
		askJulSourceRef("docs/cli.md", "check") != "docs/cli.md#check" {
		t.Fatal("source reference formatting is wrong")
	}
}

func TestAskJulContextFitDropsOldestTurns(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(context.Background())
	long := strings.Repeat("a", overview.Limits.CarriedAnswerBytes)
	conversation := askjul.Context{}
	for i := 0; i < maxConversationTurns(overview)+1; i++ {
		conversation.Turns = append(conversation.Turns, askjul.Turn{Question: strings.Repeat("q", 900), Answer: long})
	}
	dropped := fitAskJulContext(&conversation, overview)
	if dropped < 2 || validateAskJulContext(conversation, overview) != nil || len(conversation.Turns) == 0 {
		t.Fatalf("fit dropped %d, left %d turns", dropped, len(conversation.Turns))
	}
}
