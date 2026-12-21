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
	"regexp"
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

// askJulAnswerer types each batch of answers only once a confirmation prompt
// has been written, the way an operator answers a review they have seen.
// "{code}" in an answer is replaced with the code that prompt displays;
// codes records each displayed code in order.
type askJulAnswerer struct {
	bytes.Buffer
	typeLine func(string)
	answers  [][]string
	codes    []string
}

var askJulPromptCode = regexp.MustCompile(`Send this request\? Type ([A-Z0-9]+) to send`)

func (a *askJulAnswerer) Write(p []byte) (int, error) {
	n, err := a.Buffer.Write(p)
	if match := askJulPromptCode.FindSubmatch(p); match != nil {
		code := string(match[1])
		a.codes = append(a.codes, code)
		if len(a.answers) > 0 {
			for _, line := range a.answers[0] {
				a.typeLine(strings.ReplaceAll(line, "{code}", code))
			}
			a.answers = a.answers[1:]
		}
	}
	return n, err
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
	waitForAskJulOutput(t, out, " to send, or press Enter to cancel: ", 1)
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
	lines := newAskJulInputLines()
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	result, _, err := askJulRequest(ctx, runtime, overview,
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
	if err := printAskJulConfirmationPrompt(preview, "K7MX", 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "--- build-capabilities · jul capabilities --json ---") ||
		!strings.Contains(out.String(), "Send this request? Type K7MX to send, or press Enter to cancel: ") {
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
	lines := newAskJulInputLines()
	lines.push("y")
	_, _, err = askJulRequest(context.Background(), runtime, runtime.Overview(context.Background()),
		askjul.Request{QuestionID: "first-proxy"}, true, lines)
	if err == nil || lines.discard() != 1 {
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

func TestAskJulPreviewSwitchesEarlierConversationAndRetiresOldApproval(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_SWITCH_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	var previews []askjul.Preview
	oldPreviewed := askJulPreviewed
	askJulPreviewed = func(p askjul.Preview) { previews = append(previews, p) }
	t.Cleanup(func() { askJulPreviewed = oldPreviewed })
	lines := newAskJulInputLines()
	// Jul includes the turn for a follow-up; "c" drops it, a second "c"
	// brings it back, and "n" declines the final review.
	out := &askJulAnswerer{typeLine: lines.push, answers: [][]string{{"c"}, {"c"}, {"n"}}}
	useAskJulStreams(t, out, io.Discard, strings.NewReader(""))
	route := askjul.Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	request := askjul.Request{Question: "How can I tell if that route is checked before a prefix match?", Context: askjul.Context{Turns: []askjul.Turn{route}}}
	overview := runtime.Overview(context.Background())
	if _, _, err := askJulRequest(context.Background(), runtime, overview, request, true, lines); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Earlier conversation: included (chosen by Jul)",
		" to send, c to prepare again without the earlier conversation, or press Enter to cancel: ",
		"Withdrew that review; nothing was sent. Preparing it again without the earlier conversation.",
		"Earlier conversation: not included (chosen by you)",
		" to send, c to prepare again with the earlier conversation, or press Enter to cancel: ",
		"Earlier conversation: included (chosen by you)",
		"Provider request cancelled; nothing was sent.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output omitted %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "Carried turn 1 question: "+route.Question) != 2 {
		t.Errorf("carried turn shown %d times, want only in the two included previews:\n%s",
			strings.Count(text, "Carried turn 1 question:"), text)
	}
	if len(previews) != 3 {
		t.Fatalf("previews = %d, want 3", len(previews))
	}
	for i, want := range []string{"included", "omitted", "included"} {
		if string(previews[i].ContextUse) != want || len(previews[i].Conversation) != map[string]int{"included": 1, "omitted": 0}[want] {
			t.Errorf("preview %d = %s with %d turns, want %s", i, previews[i].ContextUse, len(previews[i].Conversation), want)
		}
		// Every switched-away or declined approval is dead on Jul.
		if stale := runtime.Confirm(context.Background(), previews[i].Token, "operator-local", true, allowAskJul); stale.Reason != "preview_expired_or_unknown" || stale.ProviderEgress != "not_sent" {
			t.Errorf("preview %d confirmed after it was replaced: %+v", i, stale)
		}
	}
}

func TestAskJulChatIncludeAndStandaloneRepeatTheTurn(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"/include\nHow do I validate that?\n/standalone\n/new\nHow do I start and validate a first reverse proxy?\nWhy?\n"+
			"/standalone\n/include\n/context\n/new\nHow do I validate that?\n/standalone\n"+
			"How do I start and validate a first reverse proxy?\nWhy?\n/standalone\n/quit\n"))
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"Nothing to ask again. Ask a question first.",
		"Type /standalone to look this up as a standalone question.",
		// "Why?" has nothing of its own, so Jul includes the earlier turn.
		"Earlier conversation: included (chosen by Jul).",
		"Earlier conversation: not included (chosen by you).",
		"Type /include to ask it again with the earlier conversation.",
		"Earlier conversation: included (chosen by you).",
		// A self-contained question after an earlier turn.
		"Earlier conversation: not included (chosen by Jul).",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output omitted %q:\n%s", want, text)
		}
	}
	// "/standalone" looked the bare question up instead of asking again for context.
	if strings.Count(text, "(ambiguous_reference)") != 2 || strings.Count(text, "(ambiguous_context)") != 0 {
		t.Errorf("clarifications: reference=%d context=%d, want 2 and 0:\n%s",
			strings.Count(text, "(ambiguous_reference)"), strings.Count(text, "(ambiguous_context)"), text)
	}
	// The repeated "Why?" replaced its own turn rather than stacking a duplicate.
	if strings.Count(text, `"question": "Why?"`) != 1 {
		t.Errorf("carried \"Why?\" turns = %d, want 1:\n%s", strings.Count(text, `"question": "Why?"`), text)
	}
}

func TestAskJulChatRequestsClarificationForAmbiguousContext(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"/new\nHow do I start and validate a first reverse proxy?\n"+
			"How do I configure retries for an upstream?\nWhy?\n/quit\n"))
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{
		"Ask Jul: clarification_needed (ambiguous_context)",
		"This question could follow more than one earlier question. Remove the earlier turns it does not refer to, or ask again with more detail.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output omitted %q:\n%s", want, text)
		}
	}
}

func TestAskJulOneShotStandaloneSkipsMissingContextPrompt(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"How do I validate that?"}, "Run `jul ask --standalone QUESTION` to look this up as a standalone question."},
		{[]string{"--standalone", "How do I validate that?"}, "jul check"},
	} {
		var out, errOut bytes.Buffer
		useAskJulStreams(t, &out, &errOut, strings.NewReader(""))
		askJulTerminal = func() bool { return false }
		if code := cmdAskJul(tc.args); code != 0 {
			t.Fatalf("%v: exit code = %d, stderr=%s", tc.args, code, errOut.String())
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%v: output omitted %q:\n%s", tc.args, tc.want, out.String())
		}
		if slices.Contains(tc.args, "--standalone") && strings.Contains(out.String(), "clarification_needed") {
			t.Errorf("--standalone still asked for context:\n%s", out.String())
		}
	}
}

func TestAskJulStandaloneNeedsAQuestionOnATerminal(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader("How do I validate that?\n/quit\n"))
	if code := cmdAskJul([]string{"--standalone"}); code != 2 {
		t.Fatalf("exit code = %d, want 2; stdout=%s", code, out.String())
	}
	if !strings.Contains(errOut.String(), "jul ask --standalone needs a QUESTION") || out.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q", out.String(), errOut.String())
	}
}

func TestAskJulChatIncludeWithNoEarlierConversationSaysSo(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader("How do I validate that?\n/include\n/quit\n"))
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if got := strings.Count(out.String(), "There is no earlier conversation in this session to include."); got != 1 {
		t.Fatalf("notice printed %d times:\n%s", got, out.String())
	}
}

func TestAskJulFindingStaysAttachedUntilExplicitlyCleared(t *testing.T) {
	runtime, err := askjul.NewOperatorRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"Why did this request select an unexpected route?\n/finding clear\nHow do I validate that?\n/quit\n"))
	finding := &askjul.FindingContext{
		Schema: "jul.diagnosis.v1", Code: "route.unexpected_selection",
		Conclusion: "likely", Freshness: "current",
		Evidence: []askjul.FindingEvidence{{Kind: "simulated", SourceID: "router.explain", FactCode: "route_selection"}},
	}
	var requests []askjul.Request
	old := askJulTurn
	t.Cleanup(func() { askJulTurn = old })
	askJulTurn = func(_ context.Context, _ *askjul.Runtime, _ askjul.Overview, request askjul.Request,
		_ bool, _ *askJulInputLines) (askjul.Result, bool, error) {
		requests = append(requests, request)
		return askjul.Result{
			Status: "disabled", ProviderEgress: "not_sent",
			CarryForward: &askjul.Turn{
				Question: request.Question, Answer: "Local documentation guidance.",
				TopicIDs: []string{"route-selection"},
			},
		}, false, nil
	}
	if code := runAskJulChatWithFinding(context.Background(), runtime, make(chan os.Signal), finding); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	if len(requests) != 2 || requests[0].FindingContext == nil || requests[1].FindingContext != nil {
		t.Fatalf("finding attachment across requests = %+v", requests)
	}
	if !strings.Contains(out.String(), "Detached the Diagnose finding") {
		t.Fatalf("explicit detach was not reported:\n%s", out.String())
	}
	if len(requests[1].Context.Turns) != 1 {
		t.Fatalf("detaching finding changed the carried conversation: %+v", requests[1].Context)
	}
}

func TestAskJulChatKeepsTheCorrectedTurnWhenItsRepeatFails(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"How do I start and validate a first reverse proxy?\nWhy?\n/standalone\n/context\n/quit\n"))
	old := askJulTurn
	t.Cleanup(func() { askJulTurn = old })
	askJulTurn = func(ctx context.Context, runtime *askjul.Runtime, overview askjul.Overview, request askjul.Request,
		allow bool, lines *askJulInputLines) (askjul.Result, bool, error) {
		if request.ContextUse != "" {
			return askjul.Result{ProviderEgress: "not_sent"}, false, errors.New("injected repeat failure")
		}
		return old(ctx, runtime, overview, request, allow, lines)
	}
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	if !strings.Contains(text, "Ask Jul request failed: injected repeat failure") {
		t.Fatalf("repeat did not fail:\n%s", text)
	}
	// /context lists both turns: the failed /standalone did not drop "Why?".
	if !strings.Contains(text, `"question": "Why?"`) {
		t.Errorf("corrected turn was lost after its repeat failed:\n%s", text)
	}
}

func TestAskJulReviewDoesNotRepeatTheContextDecision(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_REVIEWED_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := newAskJulInputLines()
	out := &askJulAnswerer{typeLine: lines.push, answers: [][]string{{"n"}}}
	useAskJulStreams(t, out, io.Discard, strings.NewReader(""))
	route := askjul.Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	request := askjul.Request{Question: "Why does that route have priority?", Context: askjul.Context{Turns: []askjul.Turn{route}}}
	result, reviewed, err := askJulRequest(context.Background(), runtime, runtime.Overview(context.Background()),
		request, true, lines)
	if err != nil || !reviewed {
		t.Fatalf("reviewed = %v, err = %v", reviewed, err)
	}
	printAskJulContextChoices(result, true, reviewed)
	text := out.String()
	if n := strings.Count(text, "Earlier conversation: included (chosen by Jul)"); n != 1 {
		t.Errorf("decision shown %d times, want once in the review:\n%s", n, text)
	}
	if !strings.Contains(text, "Type /standalone to ask it again without the earlier conversation.") {
		t.Errorf("missing reversal step:\n%s", text)
	}
}

func TestAskJulChatKeepsTheCorrectedTurnWhenItsRepeatAddsNothing(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader(
		"How do I start and validate a first reverse proxy?\nWhy?\n/standalone\n/context\n/quit\n"))
	old := askJulTurn
	t.Cleanup(func() { askJulTurn = old })
	askJulTurn = func(ctx context.Context, runtime *askjul.Runtime, overview askjul.Overview, request askjul.Request,
		allow bool, lines *askJulInputLines) (askjul.Result, bool, error) {
		if request.ContextUse != "" {
			// A declined or unanswered repeat returns no carried turn.
			return askjul.Result{Status: "cancelled", ProviderEgress: "not_sent",
				ContextUse: "omitted", ContextUseSource: "operator"}, true, nil
		}
		return old(ctx, runtime, overview, request, allow, lines)
	}
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	_, after, found := strings.Cut(text, "The repeat added no turn, so the earlier turn is kept.\n")
	if !found {
		t.Fatalf("missing restore notice:\n%s", text)
	}
	// The kept turn's decision and reversal follow, not the declined repeat's.
	if !strings.HasPrefix(after, "Earlier conversation: included (chosen by Jul).\n"+
		"Type /standalone to ask it again without the earlier conversation.\n") {
		t.Errorf("kept turn's decision not shown after the notice:\n%s", after)
	}
	if !strings.Contains(text, `"question": "Why?"`) {
		t.Errorf("corrected turn was lost after its repeat added nothing:\n%s", text)
	}
}

// A clarification adds no turn, so looking it up as a standalone question
// shows that lookup's own result instead of restoring the clarification.
func TestAskJulChatShowsTheStandaloneResultAfterAClarification(t *testing.T) {
	var out, errOut bytes.Buffer
	useAskJulStreams(t, &out, &errOut, strings.NewReader("Why?\n/standalone\n/quit\n"))
	if code := cmdAskJul(nil); code != 0 {
		t.Fatalf("exit code = %d, stderr=%s", code, errOut.String())
	}
	text := out.String()
	_, after, found := strings.Cut(text, "Type /standalone to look this up as a standalone question.\n")
	if !found {
		t.Fatalf("missing standalone lookup:\n%s", text)
	}
	if strings.Contains(after, "The repeat added no turn") || strings.Contains(after, "/standalone") {
		t.Errorf("standalone lookup restored the clarification:\n%s", after)
	}
	if !strings.Contains(after, "Ask Jul: insufficient_evidence (no_matching_sources)") {
		t.Errorf("standalone lookup result not shown:\n%s", after)
	}
}

// Consent is bound to the review that displays it, not to when an answer
// arrives: whatever is typed before a review, or delivered late by the
// terminal after it appears, sends only if it is that review's own code.
func TestAskJulConfirmationIsBoundToTheReviewItAnswers(t *testing.T) {
	t.Setenv("ASKJUL_BOUND_CREDENTIAL", "")
	const ignoredNotice = "Ignored 1 line(s) typed before this review was shown. Only an answer typed now counts.\nSend this request?"
	const mismatch = "That answer was not this review's code"
	cases := []struct {
		name string
		// typedAhead is entered while Jul prepares the first review.
		typedAhead string
		// answers are delivered once each review's prompt is shown; "{code}"
		// is that review's code and "{first}" the first review's code.
		answers  [][]string
		previews int
		reason   string
		output   []string
		ignored  int
	}{
		{
			name:       "typed-ahead yes is ignored and a late yes declines",
			typedAhead: "yes",
			answers:    [][]string{{"yes"}},
			previews:   1, reason: "operator_confirmation_required",
			output:  []string{"Provider request cancelled; nothing was sent.", mismatch},
			ignored: 1,
		},
		{
			name:     "an earlier review's code cannot send a later review",
			answers:  [][]string{{"c"}, {"{first}"}},
			previews: 2, reason: "operator_confirmation_required",
			output: []string{"Withdrew that review; nothing was sent.", mismatch},
		},
		{
			name:       "a decision typed before the next review is ignored",
			typedAhead: "yes",
			answers:    [][]string{{"c", "{code}"}, {"n"}},
			previews:   2, reason: "operator_confirmation_required",
			output:  []string{"Provider request cancelled; nothing was sent."},
			ignored: 2,
		},
		{
			name:     "the review's own code sends, in any case",
			answers:  [][]string{{"c"}, {"{lower}"}},
			previews: 2, reason: "credential_unavailable",
		},
	}
	route := askjul.Turn{
		Question: "A broader route wins when I expected an exact match. Why?",
		Answer:   "The exact route is checked before the prefix route.",
		TopicIDs: []string{"route-selection"},
	}
	request := askjul.Request{Question: "How can I tell if that route is checked before a prefix match?", Context: askjul.Context{Turns: []askjul.Turn{route}}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime, err := askjul.NewOperatorRuntime(askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_BOUND_CREDENTIAL}"`))
			if err != nil {
				t.Fatal(err)
			}
			var previews []askjul.Preview
			oldPreviewed := askJulPreviewed
			askJulPreviewed = func(p askjul.Preview) { previews = append(previews, p) }
			t.Cleanup(func() { askJulPreviewed = oldPreviewed })
			lines := newAskJulInputLines()
			if tc.typedAhead != "" {
				lines.push(tc.typedAhead)
			}
			out := &askJulAnswerer{}
			out.typeLine = func(line string) {
				line = strings.ReplaceAll(line, "{first}", out.codes[0])
				lines.push(strings.ReplaceAll(line, "{lower}", strings.ToLower(out.codes[len(out.codes)-1])))
			}
			out.answers = tc.answers
			useAskJulStreams(t, out, io.Discard, strings.NewReader(""))
			result, reviewed, err := askJulRequest(context.Background(), runtime, runtime.Overview(context.Background()), request, true, lines)
			if err != nil || !reviewed || result.Reason != tc.reason || result.ProviderEgress != "not_sent" {
				t.Fatalf("result = %+v, reviewed = %v, err = %v\n%s", result, reviewed, err, out.String())
			}
			text := out.String()
			for _, want := range tc.output {
				if !strings.Contains(text, want) {
					t.Errorf("output omitted %q:\n%s", want, text)
				}
			}
			if tc.reason == "credential_unavailable" && strings.Contains(text, mismatch) {
				t.Errorf("the review's own code was refused:\n%s", text)
			}
			if n := strings.Count(text, ignoredNotice); n != tc.ignored {
				t.Errorf("typed-ahead notice shown %d times, want %d:\n%s", n, tc.ignored, text)
			}
			if len(previews) != tc.previews || len(out.codes) != tc.previews {
				t.Fatalf("previews = %d with %d codes, want %d", len(previews), len(out.codes), tc.previews)
			}
			if len(out.codes) == 2 && out.codes[0] == out.codes[1] {
				t.Errorf("two reviews shared code %s", out.codes[0])
			}
			for i, preview := range previews {
				if stale := runtime.Confirm(context.Background(), preview.Token, "operator-local", true, allowAskJul); stale.Reason != "preview_expired_or_unknown" {
					t.Errorf("preview %d is still sendable: %+v", i, stale)
				}
			}
		})
	}
}

func TestAskJulChatConfirmationIgnoresTypeAhead(t *testing.T) {
	path := askJulSettingsFile(t, `credential_ref = "${env:ASKJUL_CHAT_TYPEAHEAD_CREDENTIAL}"`)
	runtime, err := askjul.NewOperatorRuntime(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	out := &lockedBuffer{}
	useAskJulStreams(t, out, io.Discard, reader)
	done := make(chan int, 1)
	go func() { done <- runAskJulChat(context.Background(), runtime, make(chan os.Signal)) }()

	waitForAskJulOutput(t, out, "ask> ", 1)
	// The question and a "y" arrive together, before Jul shows the review.
	if _, err := io.WriteString(writer, "How do I start and validate a first reverse proxy?\ny\n"); err != nil {
		t.Fatal(err)
	}
	waitForAskJulOutput(t, out, "Ignored 1 line(s) typed before this review was shown. Only an answer typed now counts.\nSend this request? Type ", 1)
	if strings.Contains(out.String(), "Provider egress: sent") || strings.Contains(out.String(), "Provider request cancelled") {
		t.Fatalf("the typed-ahead line answered the review:\n%s", out.String())
	}
	if _, err := io.WriteString(writer, "n\n/quit\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit = %d:\n%s", code, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("session did not end")
	}
	if !strings.Contains(out.String(), "Provider request cancelled; nothing was sent.") {
		t.Fatalf("the answer typed after the review did not decide it:\n%s", out.String())
	}
}
