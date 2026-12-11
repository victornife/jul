// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package main

import (
	"bufio"
	"context"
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
	"unicode"

	"jul/internal/askjul"
)

var (
	askJulInput    io.Reader = os.Stdin
	askJulTerminal           = isAskJulTerminal
)

type askJulLine struct {
	text string
	err  error
}

type askJulProviderQuestion struct {
	Question     string           `json:"question"`
	Build        askjul.BuildInfo `json:"build"`
	Conversation []struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	} `json:"conversation"`
	Sources []struct {
		TopicID string `json:"topic_id"`
		Source  string `json:"source"`
		Anchor  string `json:"anchor"`
		Content string `json:"content"`
	} `json:"sources"`
}

func cmdAskJul(args []string) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(stderr)
	settingsPath := fs.String("settings", "", "private operator-local Ask Jul settings file")
	showHelp := fs.Bool("help", false, "show command help")
	fs.BoolVar(showHelp, "h", false, "show command help")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: jul ask [--settings FILE] [QUESTION]")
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	terminal := askJulTerminal()
	if question == "" && terminal {
		return runAskJulChat(ctx, runtime)
	}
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
	var lines <-chan askJulLine
	if terminal {
		lines = askJulLines(askJulInput)
	}
	result, err := askJulRequest(ctx, runtime, overview, askjul.Request{Question: question}, terminal, lines)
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

func runAskJulChat(ctx context.Context, runtime *askjul.Runtime) int {
	printAskJulWelcome(runtime.Overview(ctx))
	lines := askJulLines(askJulInput)
	var conversation askjul.Context
	for {
		fmt.Fprint(stdout, "ask> ")
		line, ok, err := nextAskJulLine(ctx, lines)
		if err != nil {
			fmt.Fprintln(stderr, "Ask Jul input error:", safeAskJulText(err.Error()))
			return 2
		}
		if !ok {
			if ctx.Err() != nil {
				fmt.Fprintln(stdout, "\nAsk Jul cancelled.")
				return 130
			}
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
			fmt.Fprintln(stdout, "Started a new conversation.")
			continue
		case strings.HasPrefix(input, "/context"):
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
			fmt.Fprintln(stdout, "Commands: /new, /context, /quit")
			continue
		}
		overview := runtime.Overview(ctx)
		request := askjul.Request{Question: input, Context: conversation}
		result, err := askJulRequest(ctx, runtime, overview, request, true, lines)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(stdout, "Request cancelled.")
				return 130
			}
			fmt.Fprintln(stdout, "Ask Jul request failed:", safeAskJulText(err.Error()))
			continue
		}
		if result.CarryForward != nil {
			if len(conversation.Turns) == maxConversationTurns(overview) {
				conversation.Turns = conversation.Turns[1:]
				fmt.Fprintln(stdout, "The oldest turn was dropped to keep follow-up context bounded.")
			}
			conversation.Turns = append(conversation.Turns, *result.CarryForward)
		}
	}
}

func askJulRequest(
	ctx context.Context,
	runtime *askjul.Runtime,
	overview askjul.Overview,
	request askjul.Request,
	allowConfirmation bool,
	lines <-chan askJulLine,
) (askjul.Result, error) {
	preview, result := runtime.PrepareRequest(ctx, request, "operator-local")
	if result.Status != "available" {
		printAskJulResult(result, overview)
		return result, nil
	}
	if preview.Token == "" {
		return result, errors.New("available result did not include a confirmation preview")
	}
	if !allowConfirmation {
		fmt.Fprintln(stdout, "No provider request was sent: confirmation requires an interactive terminal.")
		printAskJulResult(result, overview)
		return result, nil
	}
	if err := printAskJulPreview(preview); err != nil {
		return result, fmt.Errorf("could not review the exact provider request; nothing was sent: %w", err)
	}
	confirmed, err := readAskJulConfirmation(ctx, lines)
	if err != nil {
		return result, err
	}
	if !confirmed {
		result = runtime.Confirm(ctx, preview.Token, "operator-local", false, allowAskJul)
		fmt.Fprintln(stdout, "Provider request cancelled; nothing was sent.")
		return result, nil
	}
	result = runtime.Confirm(ctx, preview.Token, "operator-local", true, allowAskJul)
	printAskJulResult(result, overview)
	return result, nil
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
	fmt.Fprintln(stdout, "Commands: /new, /context, /quit. Use `jul ask --settings FILE` to configure provider help.")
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
	for _, item := range result.Guidance {
		fmt.Fprintf(stdout, "\n%s — %s#%s\n", safeAskJulText(item.Heading), safeAskJulText(item.Source), safeAskJulText(item.Anchor))
		fmt.Fprintln(stdout, safeAskJulText(item.Excerpt))
	}
	for _, item := range result.Citations {
		fmt.Fprintf(stdout, "Source: %s#%s (Jul %s, source %s)\n",
			safeAskJulText(item.Source), safeAskJulText(item.Anchor),
			safeAskJulText(item.Release), safeAskJulText(item.SourceCommit))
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

func printAskJulPreview(preview askjul.Preview) error {
	if preview.Payload.Model == "" || preview.Payload.Model != preview.Model ||
		len(preview.Payload.Messages) != 2 || preview.Payload.Messages[0].Role != "system" ||
		preview.Payload.Messages[1].Role != "user" {
		return errors.New("provider payload has an unexpected shape")
	}
	var prepared askJulProviderQuestion
	if err := json.Unmarshal([]byte(preview.Payload.Messages[1].Content), &prepared); err != nil {
		return fmt.Errorf("decode user request: %w", err)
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
		if source.TopicID == "" || source.Source == "" || source.Anchor == "" || source.Content == "" {
			return errors.New("provider request contains an incomplete source")
		}
	}
	fmt.Fprintf(stdout, "\nProvider: %s\nModel: %s\nCredential owner: %s\n",
		safeAskJulText(preview.Destination), safeAskJulText(preview.Model), safeAskJulText(preview.CredentialOwner))
	fmt.Fprintf(stdout, "Build: %s %s, commit %s, %s/%s\n",
		safeAskJulText(prepared.Build.Product), safeAskJulText(prepared.Build.Version),
		safeAskJulText(prepared.Build.Commit), safeAskJulText(prepared.Build.OS), safeAskJulText(prepared.Build.Arch))
	fmt.Fprintf(stdout, "Documentation manifest: %s\n", safeAskJulText(prepared.Build.ManifestDigest))
	capabilities := make([]string, 0, len(prepared.Build.Capabilities))
	for name := range prepared.Build.Capabilities {
		capabilities = append(capabilities, name)
	}
	sort.Strings(capabilities)
	fmt.Fprintln(stdout, "Build capabilities sent:")
	for _, name := range capabilities {
		state := "not included"
		if prepared.Build.Capabilities[name] {
			state = "included"
		}
		fmt.Fprintf(stdout, "  %s: %s\n", safeAskJulText(name), state)
	}
	fmt.Fprintf(stdout, "Exact question: %s\n", safeAskJulText(prepared.Question))
	for i, turn := range prepared.Conversation {
		fmt.Fprintf(stdout, "Carried turn %d question: %s\n", i+1, safeAskJulText(turn.Question))
		if turn.Answer != "" {
			fmt.Fprintf(stdout, "Carried turn %d answer: %s\n", i+1, safeAskJulText(turn.Answer))
		}
	}
	fmt.Fprintf(stdout, "Sources (%d bytes):\n", preview.RequestBytes)
	for _, source := range prepared.Sources {
		fmt.Fprintf(stdout, "\n--- %s · %s#%s ---\n%s\n", safeAskJulText(source.TopicID),
			safeAskJulText(source.Source), safeAskJulText(source.Anchor), safeAskJulText(source.Content))
	}
	fmt.Fprint(stdout, "Send this request? [y/N]: ")
	return nil
}

func sameAskJulBuild(left, right askjul.BuildInfo) bool {
	return left.Product == right.Product && left.Version == right.Version &&
		left.Commit == right.Commit && left.Dirty == right.Dirty &&
		left.OS == right.OS && left.Arch == right.Arch &&
		left.ManifestDigest == right.ManifestDigest &&
		maps.Equal(left.Capabilities, right.Capabilities)
}

func readAskJulConfirmation(ctx context.Context, lines <-chan askJulLine) (bool, error) {
	line, ok, err := nextAskJulLine(ctx, lines)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errors.New("confirmation input ended or was cancelled")
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

func askJulLines(input io.Reader) <-chan askJulLine {
	lines := make(chan askJulLine, 1)
	go func() {
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 1024), askJulQuestionLimit()+1)
		for scanner.Scan() {
			lines <- askJulLine{text: scanner.Text()}
		}
		lines <- askJulLine{err: scanner.Err()}
		close(lines)
	}()
	return lines
}

func nextAskJulLine(ctx context.Context, lines <-chan askJulLine) (string, bool, error) {
	select {
	case <-ctx.Done():
		return "", false, nil
	case item, ok := <-lines:
		if !ok {
			return "", false, nil
		}
		if item.err != nil {
			return "", false, item.err
		}
		return item.text, true, nil
	}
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

func isAskJulTerminal() bool {
	in, inErr := os.Stdin.Stat()
	out, outErr := os.Stdout.Stat()
	return inErr == nil && outErr == nil &&
		in.Mode()&os.ModeCharDevice != 0 && out.Mode()&os.ModeCharDevice != 0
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
