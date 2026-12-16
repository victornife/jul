// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"golang.org/x/term"

	"jul/internal/adminapi"
	"jul/internal/askjul"
)

const askJulBuildTopicID = "build-capabilities"

var (
	askJulInput    io.Reader = os.Stdin
	askJulTerminal           = isAskJulTerminal
	// askJulPreviewed observes each preview shown for review; tests use it to
	// prove a replaced approval can no longer send.
	askJulPreviewed = func(askjul.Preview) {}
	// askJulTurn runs one session turn; tests replace it to make a repeated
	// turn fail.
	askJulTurn = askJulRequest
)

// askJulPendingLineLimit bounds the lines typed ahead of a prompt that a
// session keeps; later ones are dropped and reported.
const askJulPendingLineLimit = 64

// askJulInputLines holds terminal lines as they are entered. Its reader never
// waits for a consumer, so no typed line is left in the terminal or a reader
// buffer where it could later pass for an answer to a review it predates.
type askJulInputLines struct {
	mu      sync.Mutex
	pending []string
	dropped int
	// end is the final read error, or nil at EOF, once ended is set. It is
	// reported once, as the line reader always has: EOF reads as one empty
	// line (so Ctrl+D declines a review) and an error is returned; after
	// that the input reads as closed.
	end      error
	ended    bool
	endTaken bool
	wake     chan struct{}
	// codes holds every confirmation code issued on this input, so an
	// answer meant for one review can never match another.
	codes map[string]bool
}

func newAskJulInputLines() *askJulInputLines {
	return &askJulInputLines{wake: make(chan struct{}, 1), codes: map[string]bool{}}
}

// askJulCodeAlphabet omits characters that are easily confused when read or
// typed (0/O/Q, 1/I/L, 2/Z, 5/S, 6/G, 8/B).
const askJulCodeAlphabet = "ACDEFHJKMNPRTUVWXY3479"

const askJulCodeLength = 4

// issueCode returns a fresh confirmation code for one review. Consent is
// bound to the review that displays the code rather than to the moment an
// answer arrives, so input typed earlier, or delivered late by the terminal,
// cannot confirm a review the operator has not seen.
func (l *askJulInputLines) issueCode() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		var raw [askJulCodeLength]byte
		_, _ = rand.Read(raw[:]) // never fails; see crypto/rand.Read
		code := make([]byte, askJulCodeLength)
		for i, b := range raw {
			code[i] = askJulCodeAlphabet[int(b)%len(askJulCodeAlphabet)]
		}
		if !l.codes[string(code)] {
			l.codes[string(code)] = true
			return string(code)
		}
	}
}

func (l *askJulInputLines) push(line string) {
	l.mu.Lock()
	if len(l.pending) < askJulPendingLineLimit {
		l.pending = append(l.pending, line)
	} else {
		l.dropped++
	}
	l.mu.Unlock()
	l.signal()
}

func (l *askJulInputLines) finish(err error) {
	l.mu.Lock()
	l.end, l.ended = err, true
	l.mu.Unlock()
	l.signal()
}

func (l *askJulInputLines) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// next returns the oldest unread line. ok is false when ctx ends or the input
// has ended; err reports a failed read.
func (l *askJulInputLines) next(ctx context.Context) (string, bool, error) {
	for {
		l.mu.Lock()
		if len(l.pending) > 0 {
			line := l.pending[0]
			l.pending = l.pending[1:]
			l.mu.Unlock()
			return line, true, nil
		}
		if l.ended {
			end, first := l.end, !l.endTaken
			l.endTaken = true
			l.mu.Unlock()
			if first && end == nil {
				return "", true, nil
			}
			if first {
				return "", false, end
			}
			return "", false, nil
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", false, nil
		case <-l.wake:
		}
	}
}

// discard drops every line entered so far, including any dropped for the
// limit, and reports how many there were. End of input is kept.
func (l *askJulInputLines) discard() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.pending) + l.dropped
	l.pending, l.dropped = nil, 0
	return n
}

// takeDropped reports, once, how many lines were dropped for the limit.
func (l *askJulInputLines) takeDropped() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := l.dropped
	l.dropped = 0
	return n
}

type askJulProviderQuestion struct {
	Question       string                 `json:"question"`
	Build          askjul.BuildInfo       `json:"build"`
	FindingContext *askjul.FindingContext `json:"finding_context,omitempty"`
	Conversation   []struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	} `json:"conversation"`
	Sources []struct {
		TopicID string `json:"topic_id"`
		Source  string `json:"source"`
		Anchor  string `json:"anchor"`
		Digest  string `json:"digest"`
		Content string `json:"content"`
	} `json:"sources"`
}

func cmdAskJul(args []string) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	settingsPath := fs.String("settings", "", "private operator-local Ask Jul settings file")
	standalone := fs.Bool("standalone", false, "look the question up as written, without asking for missing context")
	showHelp := fs.Bool("help", false, "show command help")
	fs.BoolVar(showHelp, "h", false, "show command help")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: jul ask [--settings FILE] [--standalone] [QUESTION]")
		fmt.Fprintln(stderr, "Without a question, starts an interactive help session on a terminal.")
		fmt.Fprintln(stderr, "With QUESTION, runs once; provider requests require a terminal confirmation.")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showHelp {
		return cmdHelp([]string{"ask"})
	}
	if fs.NArg() > 0 && strings.HasPrefix(fs.Arg(0), "-") {
		fs.Usage()
		return 2
	}
	question := strings.TrimSpace(strings.Join(fs.Args(), " "))
	runtime, err := askjul.NewOperatorRuntime(*settingsPath)
	if err != nil {
		fmt.Fprintln(stderr, "Ask Jul is unavailable:", safeAskJulText(err.Error()))
		return 1
	}
	terminal := askJulTerminal()
	if question == "" && terminal && *standalone {
		// A session decides per turn with /standalone; reading a terminal to
		// EOF would swallow every later line as one question.
		fmt.Fprintln(stderr, "jul ask --standalone needs a QUESTION. In a session, type /standalone after a turn instead.")
		return 2
	}
	if question == "" && terminal {
		// In a session, Ctrl+C cancels only the request in progress; at the
		// prompt it ends the session.
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		defer signal.Stop(interrupts)
		return runAskJulChat(context.Background(), runtime, interrupts)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if question == "" {
		var err error
		question, err = readAskJulQuestion(askJulInput)
		if err != nil {
			fmt.Fprintln(stderr, "Ask Jul could not read a question:", safeAskJulText(err.Error()))
			return 2
		}
	}
	if question == "" {
		fmt.Fprintln(stderr, "Ask Jul needs a question. Try: jul ask \"How do I start a reverse proxy?\"")
		return 2
	}
	overview := runtime.Overview(ctx)
	var lines *askJulInputLines
	if terminal {
		lines = askJulLines(askJulInput)
	}
	request := askjul.Request{Question: question}
	if *standalone {
		request.ContextUse = askjul.ContextUseOmit
	}
	result, reviewed, err := askJulRequest(ctx, runtime, overview, request, terminal, lines)
	printAskJulContextChoices(result, false, reviewed)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stdout, "Request cancelled.")
			return 130
		}
		fmt.Fprintln(stderr, "Ask Jul request failed:", safeAskJulText(err.Error()))
		return 1
	}
	if result.Status == "available" {
		return 0
	}
	if result.Status == "input_refused" {
		return 2
	}
	if result.Status == "unavailable" || result.Status == "permission_denied" {
		return 1
	}
	return 0
}

func runAskJulFinding(d adminapi.Diagnosis, settingsPath string) int {
	return runAskJulFindingWithCheck(d, settingsPath, nil)
}

type askJulFindingCheckKey struct{}

func runAskJulFindingWithCheck(d adminapi.Diagnosis, settingsPath string, check func(context.Context, bool) error) int {
	finding, err := findingContextFromDiagnosis(d)
	if err != nil {
		fmt.Fprintln(stderr, "Ask Jul cannot use this finding:", err)
		return 2
	}
	if !askJulTerminal() {
		fmt.Fprintln(stderr, "Ask Jul finding handoff requires an interactive terminal. Run `jul ask` separately to continue.")
		return 2
	}
	runtime, err := askjul.NewOperatorRuntime(settingsPath)
	if err != nil {
		fmt.Fprintln(stderr, "Ask Jul is unavailable:", safeAskJulText(err.Error()))
		return 1
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	ctx := context.WithValue(context.Background(), askJulFindingCheckKey{}, check)
	return runAskJulChatWithFinding(ctx, runtime, interrupts, &finding)
}

func findingContextFromDiagnosis(d adminapi.Diagnosis) (askjul.FindingContext, error) {
	if d.Schema != adminapi.DiagnosisSchemaV1 || d.Freshness.State != "current" || len(d.Evidence) > 8 {
		return askjul.FindingContext{}, errors.New("finding is stale, invalid, or has too many evidence entries; diagnose again")
	}
	finding := askjul.FindingContext{
		Schema:     d.Schema,
		Code:       d.Code,
		Conclusion: d.Conclusion,
		Freshness:  d.Freshness.State,
		Evidence:   make([]askjul.FindingEvidence, 0, len(d.Evidence)),
	}
	for _, ev := range d.Evidence {
		fact := ""
		switch {
		case ev.Type == "unavailable":
			fact = "unavailable"
		case ev.CachePolicy != nil:
			fact = "cache_policy"
		case ev.Decision != nil:
			fact = "cache_decision"
		case ev.Fact == "outcome":
			fact = "response_outcome"
		case ev.Fact == "attempt":
			fact = "upstream_attempt"
		case ev.Fact == "responder":
			fact = "upstream_responder"
		case ev.Type == "simulated" && ev.Selected != nil:
			fact = "route_selection"
		case ev.Type == "simulated":
			fact = "route_unavailable"
		}
		if fact == "" {
			return askjul.FindingContext{}, errors.New("finding contains unsupported evidence; diagnose again")
		}
		finding.Evidence = append(finding.Evidence, askjul.FindingEvidence{
			Kind: ev.Type, SourceID: ev.Source, FactCode: fact,
		})
	}
	if err := finding.Validate(); err != nil {
		if err.Error() == "finding_stale" {
			return askjul.FindingContext{}, errors.New("finding is stale; diagnose again")
		}
		return askjul.FindingContext{}, errors.New("finding is invalid; diagnose again")
	}
	return finding, nil
}

// withAskJulInterrupt scopes the next interrupt to one step of a session. The
// returned stop function reports whether that step was interrupted.
func withAskJulInterrupt(parent context.Context, interrupts <-chan os.Signal) (context.Context, func() bool) {
	ctx, cancel := context.WithCancel(parent)
	done, finished := make(chan struct{}), make(chan struct{})
	var interrupted atomic.Bool
	go func() {
		defer close(finished)
		select {
		case <-interrupts:
			interrupted.Store(true)
			cancel()
		case <-done:
		}
	}()
	return ctx, func() bool {
		close(done)
		<-finished
		cancel()
		return interrupted.Load()
	}
}

// askJulRestore is the session as it was before /include or /standalone
// replaced the last turn.
type askJulRestore struct {
	conversation askjul.Context
	retry        *askjul.Request
	result       askjul.Result
}

func runAskJulChat(ctx context.Context, runtime *askjul.Runtime, interrupts <-chan os.Signal) int {
	return runAskJulChatWithFinding(ctx, runtime, interrupts, nil)
}

func runAskJulChatWithFinding(
	ctx context.Context,
	runtime *askjul.Runtime,
	interrupts <-chan os.Signal,
	finding *askjul.FindingContext,
) int {
	printAskJulWelcome(runtime.Overview(ctx))
	if finding != nil {
		fmt.Fprintf(stdout, "Diagnose finding attached: %s (%s, freshness %s). Its bounded categories appear in each provider review.\n",
			safeAskJulText(finding.Code), safeAskJulText(finding.Conclusion), safeAskJulText(finding.Freshness))
	}
	lines := askJulLines(askJulInput)
	var conversation askjul.Context
	// retry is the last turn that can be asked again with the other context
	// choice; it holds the conversation as it was before that turn.
	var retry *askjul.Request
	// retryResult is the result of the turn retry repeats, so a kept turn can
	// show its own decision again.
	var retryResult askjul.Result
	var restore *askJulRestore
	for {
		if n := lines.takeDropped(); n > 0 {
			fmt.Fprintf(stdout, "Ignored %d line(s) typed while Jul was busy; at most %d are kept.\n", n, askJulPendingLineLimit)
		}
		fmt.Fprint(stdout, "ask> ")
		promptCtx, stopPrompt := withAskJulInterrupt(ctx, interrupts)
		line, ok, err := nextAskJulLine(promptCtx, lines)
		if stopPrompt() {
			fmt.Fprintln(stdout, "\nAsk Jul ended.")
			return 130
		}
		if err != nil {
			fmt.Fprintln(stderr, "Ask Jul input error:", safeAskJulText(err.Error()))
			return 2
		}
		if !ok {
			return 0
		}
		input := strings.TrimSpace(line)
		if input == "" {
			continue
		}
		switch {
		case input == "/quit":
			return 0
		case input == "/new":
			conversation = askjul.Context{}
			retry, retryResult = nil, askjul.Result{}
			detached := finding != nil
			finding = nil
			if detached {
				fmt.Fprintln(stdout, "Started a new conversation and detached the Diagnose finding.")
			} else {
				fmt.Fprintln(stdout, "Started a new conversation.")
			}
			continue
		case input == "/finding clear":
			if finding == nil {
				fmt.Fprintln(stdout, "No Diagnose finding is attached.")
				continue
			}
			finding = nil
			retry, retryResult, restore = nil, askjul.Result{}, nil
			fmt.Fprintln(stdout, "Detached the Diagnose finding; future requests will not include it.")
			continue
		case input == "/include" || input == "/standalone":
			if retry == nil {
				fmt.Fprintln(stdout, "Nothing to ask again. Ask a question first.")
				continue
			}
			again := *retry
			again.Context = cloneAskJulContext(retry.Context)
			again.ContextUse = askjul.ContextUseOmit
			if input == "/include" {
				again.ContextUse = askjul.ContextUseInclude
			}
			// The repeated turn replaces the one it corrects; the corrected
			// turn is put back if the repeat is cancelled or fails. A turn
			// that added nothing (a clarification) has nothing to keep, so
			// the repeat's own result stands.
			restore = nil
			if retryResult.CarryForward != nil {
				restore = &askJulRestore{conversation: conversation, retry: retry, result: retryResult}
			}
			conversation = cloneAskJulContext(again.Context)
			input = again.Question
			retry = &again
		case strings.HasPrefix(input, "/context"):
			retry = nil
			updated := cloneAskJulContext(conversation)
			if err := editAskJulContext(input, &updated); err != nil {
				fmt.Fprintln(stdout, "Context unchanged:", safeAskJulText(err.Error()))
			} else if err := validateAskJulContext(updated, runtime.Overview(ctx)); err != nil {
				fmt.Fprintln(stdout, "Context unchanged:", safeAskJulText(err.Error()))
			} else {
				conversation = updated
			}
			continue
		case strings.HasPrefix(input, "/"):
			fmt.Fprintln(stdout, askJulCommands)
			continue
		default:
			retry = &askjul.Request{
				Question: input, Context: cloneAskJulContext(conversation), FindingContext: finding,
			}
			retryResult = askjul.Result{}
		}
		overview := runtime.Overview(ctx)
		request := askjul.Request{
			Question: input, Context: conversation, ContextUse: retry.ContextUse, FindingContext: finding,
		}
		turnCtx, stopTurn := withAskJulInterrupt(ctx, interrupts)
		result, reviewed, err := askJulTurn(turnCtx, runtime, overview, request, true, lines)
		interrupted := stopTurn()
		// The corrected turn is put back unless the repeat replaces it with a
		// new carried turn: cancelled, failed, declined or unanswered repeats
		// leave the conversation as it was.
		restored := restore != nil && (interrupted || err != nil || result.CarryForward == nil)
		kept := askjul.Result{}
		if restored {
			conversation, retry, kept = restore.conversation, restore.retry, restore.result
		}
		restore = nil
		if interrupted {
			egress := result.ProviderEgress
			if egress == "" || err != nil {
				egress = "not_sent"
			}
			fmt.Fprintf(stdout, "\nRequest cancelled. Provider egress: %s. Your conversation is kept; ask again or type /quit.\n",
				safeAskJulText(string(egress)))
			continue
		}
		if err != nil {
			fmt.Fprintln(stdout, "Ask Jul request failed:", safeAskJulText(err.Error()))
			continue
		}
		if restored {
			// The repeat's own state, then the kept turn's decision and the
			// step that reverses it.
			printAskJulContextState(result, reviewed)
			fmt.Fprintln(stdout, "The repeat added no turn, so the earlier turn is kept.")
			printAskJulContextChoices(kept, true, false)
			continue
		}
		retryResult = result
		printAskJulContextChoices(result, true, reviewed)
		if result.CarryForward != nil {
			conversation.Turns = append(conversation.Turns, *result.CarryForward)
			if dropped := fitAskJulContext(&conversation, overview); dropped > 0 {
				fmt.Fprintf(stdout, "Dropped the %d oldest carried turn(s) to keep follow-up context within its limits.\n", dropped)
			}
		}
	}
}

// fitAskJulContext drops the oldest carried turns until the context is within
// the published limits, so generated follow-up context is always sendable.
func fitAskJulContext(context *askjul.Context, overview askjul.Overview) int {
	dropped := 0
	for len(context.Turns) > 0 && validateAskJulContext(*context, overview) != nil {
		context.Turns = context.Turns[1:]
		dropped++
	}
	return dropped
}

// askJulRequest prepares request and, when a provider would be used, shows
// the exact review before asking for confirmation. reviewed reports whether
// the returned result followed a review, which already showed its context
// decision.
func askJulRequest(
	ctx context.Context,
	runtime *askjul.Runtime,
	overview askjul.Overview,
	request askjul.Request,
	allowConfirmation bool,
	lines *askJulInputLines,
) (askjul.Result, bool, error) {
	for {
		check, _ := ctx.Value(askJulFindingCheckKey{}).(func(context.Context, bool) error)
		if request.FindingContext != nil && check != nil {
			if err := check(ctx, true); err != nil {
				return askjul.Result{ProviderEgress: "not_sent"}, false, err
			}
		}
		preview, result := runtime.PrepareRequest(ctx, request, "operator-local")
		if result.Status != "available" {
			printAskJulResult(result, overview)
			return result, false, nil
		}
		if preview.Token == "" {
			return result, false, errors.New("available result did not include a confirmation preview")
		}
		if !allowConfirmation {
			fmt.Fprintln(stdout, "No provider request was sent: confirmation requires an interactive terminal.")
			printAskJulResult(result, overview)
			return result, false, nil
		}
		if err := printAskJulPreview(preview); err != nil {
			return result, false, fmt.Errorf("could not review the exact provider request; nothing was sent: %w", err)
		}
		askJulPreviewed(preview)
		// Consent names the review it answers: only the fresh code printed
		// with this prompt sends. Lines already typed are dropped first, so a
		// stale "n" or "c" cannot decide a review the operator has not seen,
		// and anything delivered later that is not the code declines.
		switchable := preview.ContextUse != "none"
		code := lines.issueCode()
		if err := printAskJulConfirmationPrompt(preview, code, lines.discard()); err != nil {
			runtime.Confirm(context.WithoutCancel(ctx), preview.Token, "operator-local", false, allowAskJul)
			result.ProviderEgress = "not_sent"
			return result, true, fmt.Errorf("could not ask for confirmation; nothing was sent: %w", err)
		}
		answer, err := readAskJulConfirmation(ctx, lines, switchable, code)
		if err != nil {
			// Retire the preview so it can never be confirmed later.
			runtime.Confirm(context.WithoutCancel(ctx), preview.Token, "operator-local", false, allowAskJul)
			result.ProviderEgress = "not_sent"
			return result, true, err
		}
		switch answer {
		case askJulSwitch:
			// The reviewed approval covers only that exact request, so it is
			// withdrawn before the other choice is prepared and reviewed.
			retired := runtime.Confirm(context.WithoutCancel(ctx), preview.Token, "operator-local", false, allowAskJul)
			if retired.ProviderEgress != "not_sent" {
				return retired, true, errors.New("could not withdraw the reviewed request; nothing new was prepared")
			}
			request.ContextUse = askjul.ContextUseInclude
			if preview.ContextUse == "included" {
				request.ContextUse = askjul.ContextUseOmit
			}
			fmt.Fprintln(stdout, "Withdrew that review; nothing was sent. Preparing it again "+askJulContextAction(string(preview.ContextUse))+".")
			continue
		case askJulDecline, askJulMismatch:
			result = runtime.Confirm(context.WithoutCancel(ctx), preview.Token, "operator-local", false, allowAskJul)
			fmt.Fprintln(stdout, "Provider request cancelled; nothing was sent.")
			if answer == askJulMismatch {
				fmt.Fprintf(stdout, "That answer was not this review's code (%s). To send, ask again and type the code shown with the new review.\n", code)
			}
			return result, true, nil
		}
		if request.FindingContext != nil && check != nil {
			if err := check(ctx, true); err != nil {
				runtime.Confirm(context.WithoutCancel(ctx), preview.Token, "operator-local", false, allowAskJul)
				return askjul.Result{ProviderEgress: "not_sent"}, true, err
			}
		}
		result = runtime.Confirm(ctx, preview.Token, "operator-local", true, allowAskJul)
		printAskJulResult(result, overview)
		return result, true, nil
	}
}

// printAskJulContextState prints how the earlier conversation was used,
// unless a review already showed it.
func printAskJulContextState(result askjul.Result, reviewed bool) {
	switch use := string(result.ContextUse); {
	case reviewed || use == "":
	case use != "none":
		fmt.Fprintf(stdout, "Earlier conversation: %s.\n", askJulContextState(use, string(result.ContextUseSource)))
	case result.ContextUseSource == "operator" && result.Reason == "ambiguous_reference":
		fmt.Fprintln(stdout, "There is no earlier conversation in this session to include.")
	}
}

// askJulCommands lists the interactive session commands.
const askJulCommands = "Commands: /new, /context, /include, /standalone, /finding clear, /quit"

// askJulContextState describes how a turn used the earlier conversation.
func askJulContextState(use, source string) string {
	by := "chosen by Jul"
	if source == "operator" {
		by = "chosen by you"
	}
	switch use {
	case "included":
		return "included (" + by + ")"
	case "omitted":
		return "not included (" + by + ")"
	default:
		return "none in this session"
	}
}

// askJulContextAction names the opposite of the current choice.
func askJulContextAction(use string) string {
	if use == "included" {
		return "without the earlier conversation"
	}
	return "with the earlier conversation"
}

// printAskJulContextChoices reports how a turn used the earlier conversation
// and the one step that reverses it. A reviewed turn already showed the
// decision in its review, so only the step is printed.
func printAskJulContextChoices(result askjul.Result, chat, reviewed bool) {
	use := string(result.ContextUse)
	if use == "" {
		return
	}
	printAskJulContextState(result, reviewed)
	switch {
	case result.Reason == "ambiguous_context":
		fmt.Fprintln(stdout, "Remove the earlier turns it does not follow with /context drop N, or type /standalone to ask it on its own.")
	case result.Reason == "ambiguous_reference" && chat:
		fmt.Fprintln(stdout, "Type /standalone to look this up as a standalone question.")
	case result.Reason == "ambiguous_reference":
		fmt.Fprintln(stdout, "Run `jul ask --standalone QUESTION` to look this up as a standalone question.")
	case !chat || use == "none":
	case use == "included":
		fmt.Fprintln(stdout, "Type /standalone to ask it again without the earlier conversation.")
	default:
		fmt.Fprintln(stdout, "Type /include to ask it again with the earlier conversation.")
	}
}

func printAskJulWelcome(overview askjul.Overview) {
	fmt.Fprintf(stdout, "Ask Jul — %s %s (%s/%s)\n",
		safeAskJulText(overview.Build.Product), safeAskJulText(overview.Build.Version),
		safeAskJulText(overview.Build.OS), safeAskJulText(overview.Build.Arch))
	fmt.Fprintf(stdout, "Provider: %s", safeAskJulText(overview.Provider.State))
	if overview.Provider.Destination != "" {
		fmt.Fprintf(stdout, " · %s · %s", safeAskJulText(overview.Provider.Destination), safeAskJulText(overview.Provider.Model))
	}
	fmt.Fprintf(stdout, " · credential owner: %s\n", safeAskJulText(overview.Provider.CredentialOwner))
	fmt.Fprintln(stdout, "Nothing is sent unless you review and confirm each request.")
	fmt.Fprintln(stdout, "Suggested questions:")
	for _, starter := range overview.Starters {
		fmt.Fprintf(stdout, "  %s — %s\n", safeAskJulText(starter.ID), safeAskJulText(starter.Text))
	}
	fmt.Fprintln(stdout, askJulCommands+". Use `jul ask --settings FILE` to configure provider help.")
}

func printAskJulResult(result askjul.Result, overview askjul.Overview) {
	fmt.Fprintf(stdout, "Provider egress: %s\n", safeAskJulText(string(result.ProviderEgress)))
	if result.Answer != "" {
		fmt.Fprintln(stdout, safeAskJulText(result.Answer))
	}
	if result.Status != "available" {
		fmt.Fprintf(stdout, "Ask Jul: %s", safeAskJulText(string(result.Status)))
		if result.Reason != "" {
			fmt.Fprintf(stdout, " (%s)", safeAskJulText(result.Reason))
		}
		fmt.Fprintln(stdout)
	}
	if len(result.MissingCapabilities) > 0 {
		fmt.Fprintf(stdout, "This build does not include: %s.\n", safeAskJulText(strings.Join(result.MissingCapabilities, ", ")))
	}
	for _, item := range result.Guidance {
		fmt.Fprintf(stdout, "\n%s — %s\n", safeAskJulText(item.Heading), askJulSourceRef(item.Source, item.Anchor))
		fmt.Fprintln(stdout, safeAskJulText(item.Excerpt))
	}
	for _, item := range result.Citations {
		fmt.Fprintf(stdout, "Source: %s (%s)\n", askJulSourceRef(item.Source, item.Anchor),
			askJulProvenance(item.TopicID, item.Release, item.SourceCommit, item.SourcePinned, item.Verified))
	}
	for _, item := range result.NativeHelp {
		fmt.Fprintf(stdout, "Local help: %s (%s)\n", safeAskJulText(item.Command), safeAskJulText(item.Source))
	}
	if len(result.Suggestions) > 0 {
		fmt.Fprintln(stdout, "Try one of these:")
		for _, suggestion := range result.Suggestions {
			fmt.Fprintf(stdout, "  %s — %s\n", safeAskJulText(suggestion.ID), safeAskJulText(suggestion.Text))
		}
	}
	if result.Status == "disabled" || overview.Provider.State == "not_configured" {
		fmt.Fprintln(stdout, "Provider help is optional. Configure a private settings file and run `jul ask --settings FILE`.")
	}
}

func askJulSourceRef(source, anchor string) string {
	if anchor == "" {
		return safeAskJulText(source)
	}
	return safeAskJulText(source) + "#" + safeAskJulText(anchor)
}

// askJulProvenance states only what the build can establish: a dirty build's
// excerpt is a local reference and is never presented as pinned to a commit.
func askJulProvenance(topicID, release, commit string, pinned, verified bool) string {
	release = safeAskJulText(release)
	switch {
	case topicID == askJulBuildTopicID:
		return "generated from this binary, Jul " + release
	case verified:
		return "Jul " + release + ", package verified"
	case pinned:
		return "Jul " + release + ", source pinned to commit " + safeAskJulText(commit) + "; package not verified"
	default:
		return "Jul " + release + ", local source reference; this build is not pinned to a clean commit"
	}
}

// askJulCheckedWriter records the first write failure so a preview that could
// not be fully shown is never followed by a confirmation prompt.
type askJulCheckedWriter struct {
	w   io.Writer
	err error
}

func (c *askJulCheckedWriter) Write(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	c.err = err
	return n, err
}

func printAskJulPreview(preview askjul.Preview) error {
	if preview.Payload.Model == "" || preview.Payload.Model != preview.Model ||
		len(preview.Payload.Messages) != 2 || preview.Payload.Messages[0].Role != "system" ||
		preview.Payload.Messages[1].Role != "user" {
		return errors.New("provider payload has an unexpected shape")
	}
	var prepared askJulProviderQuestion
	decoder := json.NewDecoder(strings.NewReader(preview.Payload.Messages[1].Content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&prepared); err != nil {
		return fmt.Errorf("decode user request: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("provider request contains trailing data")
	}
	if prepared.Question == "" || prepared.Question != preview.Question ||
		preview.Destination == "" || preview.CredentialOwner == "" ||
		prepared.Build.Product == "" || prepared.Build.Version == "" ||
		prepared.Build.Commit == "" || prepared.Build.OS == "" || prepared.Build.Arch == "" ||
		prepared.Build.ManifestDigest == "" || !sameAskJulBuild(prepared.Build, preview.Build) ||
		len(prepared.Sources) == 0 {
		return errors.New("provider request does not match the reviewed question, build or sources")
	}
	for _, source := range prepared.Sources {
		// Only the generated build topic has no documentation anchor.
		if source.TopicID == "" || source.Source == "" || source.Content == "" ||
			(source.Anchor == "" && source.TopicID != askJulBuildTopicID) {
			return errors.New("provider request contains an incomplete source")
		}
	}
	out := &askJulCheckedWriter{w: stdout}
	if prepared.FindingContext != nil {
		if err := prepared.FindingContext.Validate(); err != nil {
			return errors.New("provider request contains an invalid Diagnose projection")
		}
		fmt.Fprintf(out, "Diagnose finding projection: schema %s, code %s, conclusion %s, freshness %s\n",
			safeAskJulText(prepared.FindingContext.Schema), safeAskJulText(prepared.FindingContext.Code),
			safeAskJulText(prepared.FindingContext.Conclusion), safeAskJulText(prepared.FindingContext.Freshness))
		for _, evidence := range prepared.FindingContext.Evidence {
			fmt.Fprintf(out, "  %s · %s · %s\n", safeAskJulText(evidence.Kind),
				safeAskJulText(evidence.SourceID), safeAskJulText(evidence.FactCode))
		}
	}
	fmt.Fprintf(out, "\nProvider: %s\nModel: %s\nCredential owner: %s\n",
		safeAskJulText(preview.Destination), safeAskJulText(preview.Model), safeAskJulText(preview.CredentialOwner))
	fmt.Fprintf(out, "Build: %s %s, commit %s, %s/%s\n",
		safeAskJulText(prepared.Build.Product), safeAskJulText(prepared.Build.Version),
		safeAskJulText(prepared.Build.Commit), safeAskJulText(prepared.Build.OS), safeAskJulText(prepared.Build.Arch))
	fmt.Fprintf(out, "Documentation manifest: %s\n", safeAskJulText(prepared.Build.ManifestDigest))
	capabilities := make([]string, 0, len(prepared.Build.Capabilities))
	for name := range prepared.Build.Capabilities {
		capabilities = append(capabilities, name)
	}
	sort.Strings(capabilities)
	fmt.Fprintln(out, "Build capabilities sent:")
	for _, name := range capabilities {
		state := "not included"
		if prepared.Build.Capabilities[name] {
			state = "included"
		}
		fmt.Fprintf(out, "  %s: %s\n", safeAskJulText(name), state)
	}
	fmt.Fprintf(out, "Earlier conversation: %s\n", askJulContextState(string(preview.ContextUse), string(preview.ContextUseSource)))
	fmt.Fprintf(out, "Exact question: %s\n", reviewAskJulInput(prepared.Question))
	for i, turn := range prepared.Conversation {
		fmt.Fprintf(out, "Carried turn %d question: %s\n", i+1, reviewAskJulInput(turn.Question))
		if turn.Answer != "" {
			fmt.Fprintf(out, "Carried turn %d answer: %s\n", i+1, reviewAskJulInput(turn.Answer))
		}
	}
	fmt.Fprintf(out, "Sources (%d bytes):\n", preview.RequestBytes)
	for _, source := range prepared.Sources {
		fmt.Fprintf(out, "\n--- %s · %s ---\n%s\n", safeAskJulText(source.TopicID),
			askJulSourceRef(source.Source, source.Anchor), safeAskJulText(source.Content))
	}
	if out.err != nil {
		return fmt.Errorf("preview could not be displayed: %w", out.err)
	}
	return nil
}

// printAskJulConfirmationPrompt asks about the review just shown, first
// reporting any lines that were typed before it and ignored. code is the
// review's own confirmation code; only typing it sends.
func printAskJulConfirmationPrompt(preview askjul.Preview, code string, ignored int) error {
	out := &askJulCheckedWriter{w: stdout}
	if ignored > 0 {
		fmt.Fprintf(out, "\nIgnored %d line(s) typed before this review was shown. Only an answer typed now counts.\n", ignored)
	}
	switch preview.ContextUse {
	case "included", "omitted":
		fmt.Fprintf(out, "Send this request? Type %s to send, c to prepare again %s, or press Enter to cancel: ", code, askJulContextAction(string(preview.ContextUse)))
	default:
		fmt.Fprintf(out, "Send this request? Type %s to send, or press Enter to cancel: ", code)
	}
	return out.err
}

func sameAskJulBuild(left, right askjul.BuildInfo) bool {
	return left.Product == right.Product && left.Version == right.Version &&
		left.Commit == right.Commit && left.Dirty == right.Dirty &&
		left.OS == right.OS && left.Arch == right.Arch &&
		left.ManifestDigest == right.ManifestDigest &&
		maps.Equal(left.Capabilities, right.Capabilities)
}

type askJulAnswer int

const (
	askJulDecline askJulAnswer = iota
	askJulSend
	askJulSwitch
	// askJulMismatch is any other answer, such as "yes" or another review's
	// code. It declines, and the operator is told how to send.
	askJulMismatch
)

func readAskJulConfirmation(ctx context.Context, lines *askJulInputLines, switchable bool, code string) (askJulAnswer, error) {
	line, ok, err := nextAskJulLine(ctx, lines)
	if err != nil {
		return askJulDecline, err
	}
	if !ok {
		return askJulDecline, errors.New("confirmation input ended or was cancelled")
	}
	answer := strings.TrimSpace(line)
	switch {
	case code != "" && strings.EqualFold(answer, code):
		return askJulSend, nil
	case strings.EqualFold(answer, "c") && switchable:
		return askJulSwitch, nil
	case answer == "", strings.EqualFold(answer, "n"), strings.EqualFold(answer, "no"):
		return askJulDecline, nil
	}
	return askJulMismatch, nil
}

// askJulLines reads input line by line for the life of the process.
func askJulLines(input io.Reader) *askJulInputLines {
	lines := newAskJulInputLines()
	go func() {
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 1024), askJulQuestionLimit()+1)
		for scanner.Scan() {
			lines.push(scanner.Text())
		}
		lines.finish(scanner.Err())
	}()
	return lines
}

func nextAskJulLine(ctx context.Context, lines *askJulInputLines) (string, bool, error) {
	if ctx.Err() != nil {
		return "", false, nil
	}
	return lines.next(ctx)
}

func readAskJulQuestion(input io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(input, int64(askJulQuestionLimit()+1)))
	if err != nil {
		return "", err
	}
	if len(data) > askJulQuestionLimit() {
		return "", errors.New("question exceeds the 2 KiB limit")
	}
	return strings.TrimSpace(string(data)), nil
}

func editAskJulContext(command string, context *askjul.Context) error {
	fields := strings.Fields(command)
	if len(fields) == 1 {
		encoded, err := json.MarshalIndent(context, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, string(encoded))
		fmt.Fprintln(stdout, "Edit with /context clear, /context drop N, /context question N TEXT, /context answer N TEXT, /context topic add|drop ID.")
		return nil
	}
	switch fields[1] {
	case "clear":
		*context = askjul.Context{}
		return nil
	case "drop":
		if len(fields) != 3 {
			return errors.New("usage: /context drop N")
		}
		index, err := askJulTurnIndex(fields[2], len(context.Turns))
		if err != nil {
			return err
		}
		context.Turns = append(context.Turns[:index], context.Turns[index+1:]...)
		return nil
	case "question", "answer":
		parts := strings.SplitN(strings.TrimSpace(command), " ", 4)
		if len(parts) != 4 {
			return fmt.Errorf("usage: /context %s N TEXT", fields[1])
		}
		index, err := askJulTurnIndex(parts[2], len(context.Turns))
		if err != nil {
			return err
		}
		text := strings.TrimSpace(parts[3])
		if text == "" {
			return errors.New("edited context text must not be empty")
		}
		if fields[1] == "question" {
			context.Turns[index].Question = text
		} else {
			context.Turns[index].Answer = text
		}
		return nil
	case "topic":
		if len(fields) != 4 || (fields[2] != "add" && fields[2] != "drop") {
			return errors.New("usage: /context topic add|drop ID")
		}
		if fields[2] == "add" {
			if !containsAskJulTopic(context.TopicIDs, fields[3]) {
				context.TopicIDs = append(context.TopicIDs, fields[3])
			}
			return nil
		}
		for i, id := range context.TopicIDs {
			if id == fields[3] {
				context.TopicIDs = append(context.TopicIDs[:i], context.TopicIDs[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("topic %q is not in the carried context", fields[3])
	default:
		return errors.New("use /context, /context clear, /context drop, /context question, /context answer, or /context topic")
	}
}

func cloneAskJulContext(context askjul.Context) askjul.Context {
	clone := askjul.Context{
		TopicIDs: slices.Clone(context.TopicIDs),
		Turns:    slices.Clone(context.Turns),
	}
	for i := range clone.Turns {
		clone.Turns[i].TopicIDs = slices.Clone(clone.Turns[i].TopicIDs)
	}
	return clone
}

func validateAskJulContext(context askjul.Context, overview askjul.Overview) error {
	limits := overview.Limits
	if len(context.Turns) > maxConversationTurns(overview) {
		return errors.New("too many carried turns")
	}
	total, topicIDs := 0, make(map[string]bool)
	for _, turn := range context.Turns {
		if strings.TrimSpace(turn.Question) == "" || len(turn.Question) > limits.QuestionBytes ||
			len(turn.Answer) > limits.CarriedAnswerBytes {
			return errors.New("a carried question or answer exceeds its limit")
		}
		total += len(turn.Question) + len(turn.Answer)
		for _, id := range turn.TopicIDs {
			topicIDs[id] = true
		}
	}
	for _, id := range context.TopicIDs {
		topicIDs[id] = true
	}
	if total > limits.ContextBytes || len(topicIDs) > limits.CarriedTopics {
		return errors.New("carried context exceeds its size or topic limit")
	}
	return nil
}

func askJulTurnIndex(value string, length int) (int, error) {
	index, err := strconv.Atoi(value)
	if err != nil || index < 1 || index > length {
		return 0, errors.New("turn number is out of range")
	}
	return index - 1, nil
}

func containsAskJulTopic(topics []string, value string) bool {
	for _, topic := range topics {
		if topic == value {
			return true
		}
	}
	return false
}

func allowAskJul(_ context.Context, principal string) bool {
	return principal == "operator-local"
}

// isAskJulTerminal requires interactive terminals on both streams: a character
// device such as /dev/null cannot show the preview or take a confirmation.
func isAskJulTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func askJulQuestionLimit() int {
	return 2 << 10
}

func maxConversationTurns(overview askjul.Overview) int {
	if overview.Limits.ContextTurns > 0 {
		return overview.Limits.ContextTurns
	}
	return 3
}

func safeAskJulText(value string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (!unicode.IsControl(r) && !unicode.Is(unicode.Cf, r)) {
			return r
		}
		return -1
	}, value)
}

func reviewAskJulInput(value string) string {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return strconv.QuoteToGraphic(value)
		}
	}
	return value
}
