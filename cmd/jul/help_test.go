// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jul/internal/buildcaps"
)

func runWithArgs(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	oldArgs := os.Args
	oldCommandLine := flag.CommandLine
	t.Cleanup(func() {
		os.Args = oldArgs
		flag.CommandLine = oldCommandLine
	})
	flag.CommandLine = flag.NewFlagSet("jul", flag.ContinueOnError)
	os.Args = append([]string{"jul"}, args...)
	return capture(t, run)
}

func TestHelpOverviewParityAndNoConfigRequired(t *testing.T) {
	emptyDir := t.TempDir()
	t.Chdir(emptyDir)
	t.Setenv("JUL_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("JUL_TOKEN_FILE", "/nonexistent/jul-token")

	codeHelp, wantOut, errHelp := runWithArgs(t, "help")
	if codeHelp != 0 {
		t.Fatalf("jul help exit = %d, want 0 (stderr: %s)", codeHelp, errHelp)
	}
	if errHelp != "" {
		t.Fatalf("jul help unexpected stderr: %q", errHelp)
	}

	for _, argv := range [][]string{
		{"--help"},
		{"-h"},
		{"-help"},
		{"-config", "/nonexistent/server.toml", "--help"},
	} {
		code, out, errOut := runWithArgs(t, argv...)
		if code != 0 {
			t.Fatalf("jul %v exit = %d, want 0 (stderr: %s)", argv, code, errOut)
		}
		if errOut != "" {
			t.Fatalf("jul %v unexpected stderr: %q", argv, errOut)
		}
		if out != wantOut {
			t.Fatalf("jul %v output differs from 'jul help':\ngot:\n%s\nwant:\n%s", argv, out, wantOut)
		}
	}

	for _, required := range []string{
		"Quick examples:",
		"jul run --serve ./public",
		"jul check --config server.toml",
		"jul doctor --config server.toml",
		"Serve an app",
		"Validate, format, and migrate config",
		"Diagnose a problem and inspect binary capabilities:",
		"Inspect or preview a running deployment",
		"Change a running deployment",
		"mutates live state",
		"Remote automation exit contract:",
	} {
		if !strings.Contains(wantOut, required) {
			t.Errorf("overview help missing %q:\n%s", required, wantOut)
		}
	}

	// Bare `jul` remains the server entry point (fails with exit 1 when server.toml is absent).
	bareCode, _, _ := runWithArgs(t)
	if bareCode != 1 {
		t.Fatalf("bare jul in empty dir exit = %d, want 1", bareCode)
	}

	// Unknown top-level command or flag exits 2 with a help hint rather than starting the server.
	for _, bad := range [][]string{{"chekc"}, {"--no-such-flag"}} {
		code, out, errOut := runWithArgs(t, bad...)
		if code != 2 {
			t.Fatalf("jul %v exit = %d, want 2 (stdout=%q stderr=%q)", bad, code, out, errOut)
		}
		if !strings.Contains(errOut, "jul help") {
			t.Errorf("jul %v stderr missing 'jul help' hint: %q", bad, errOut)
		}
	}
}

func TestAllHelpTopicsParityAndSideEffectFree(t *testing.T) {
	emptyDir := t.TempDir()
	t.Chdir(emptyDir)
	t.Setenv("JUL_ENDPOINT", "")
	t.Setenv("JUL_TOKEN_FILE", "/nonexistent/jul-token")
	t.Setenv("JUL_ADMIN_TOKEN", "")
	t.Setenv("JUL_EFFECTIVE_VERSION_KEY_FILE", "/nonexistent/dir/version.key")

	topics := allHelpTopics()
	if len(topics) == 0 {
		t.Fatal("no help topics registered")
	}

	for _, topic := range topics {
		t.Run(topic.Key, func(t *testing.T) {
			parts := strings.Fields(topic.Key)

			helpArgs := append([]string{"help"}, parts...)
			codeHelp, wantOut, errHelp := runWithArgs(t, helpArgs...)
			if codeHelp != 0 {
				t.Fatalf("jul %v exit = %d, want 0 (stderr: %s)", helpArgs, codeHelp, errHelp)
			}
			if errHelp != "" {
				t.Fatalf("jul %v unexpected stderr: %q", helpArgs, errHelp)
			}
			for _, section := range []string{"jul " + topic.Key + " — ", "\nUsage:\n", "\nExecution:\n", "\nExamples:\n"} {
				if !strings.Contains(wantOut, section) {
					t.Errorf("help for %q missing section %q:\n%s", topic.Key, section, wantOut)
				}
			}

			// Verify every flag in the topic's shared FlagSet is rendered on the page.
			if topic.FlagSet != nil {
				topic.FlagSet().VisitAll(func(f *flag.Flag) {
					prefix := "--"
					if len(f.Name) == 1 {
						prefix = "-"
					}
					if !strings.Contains(wantOut, prefix+f.Name) {
						t.Errorf("help for %q missing flag %s%s:\n%s", topic.Key, prefix, f.Name, wantOut)
					}
				})
			}

			// Verify `jul <topic> --help`, `-h`, `-help`, and `jul help <topic> --help` match byte-for-byte.
			forms := [][]string{
				append(append([]string(nil), parts...), "--help"),
				append(append([]string(nil), parts...), "-h"),
				append(append([]string(nil), parts...), "-help"),
			}
			if topic.Key != "help" {
				forms = append(forms, append(append([]string{"help"}, parts...), "--help"))
			}
			for _, argv := range forms {
				code, out, errOut := runWithArgs(t, argv...)
				if code != 0 {
					t.Fatalf("jul %v exit = %d, want 0 (stderr: %s)", argv, code, errOut)
				}
				if errOut != "" {
					t.Fatalf("jul %v unexpected stderr: %q", argv, errOut)
				}
				if out != wantOut {
					t.Fatalf("jul %v output differs from 'jul help %s':\ngot:\n%s\nwant:\n%s", argv, topic.Key, out, wantOut)
				}
			}

			entries, err := os.ReadDir(emptyDir)
			if err != nil {
				t.Fatalf("readdir emptyDir: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("help for %q created unexpected files in cwd: %v", topic.Key, entries)
			}
		})
	}
}

func TestHelpBuildProfileReporting(t *testing.T) {
	caps := buildcaps.Compiled()

	_, importOut, _ := runWithArgs(t, "help", "import", "nginx")
	if caps.Importer {
		if !strings.Contains(importOut, `Requires build tag "importer" (-tags importer) — compiled in this binary.`) {
			t.Errorf("expected compiled importer status in:\n%s", importOut)
		}
	} else {
		if !strings.Contains(importOut, `Requires build tag "importer" (-tags importer) — NOT compiled in this binary`) {
			t.Errorf("expected uncompiled importer status in:\n%s", importOut)
		}
	}

	_, wafOut, _ := runWithArgs(t, "help", "waf", "evaluate")
	if caps.WAF {
		if !strings.Contains(wafOut, `Requires build tag "waf" (-tags waf) — compiled in this binary.`) {
			t.Errorf("expected compiled waf status in:\n%s", wafOut)
		}
	} else {
		if !strings.Contains(wafOut, `Requires build tag "waf" (-tags waf) — NOT compiled in this binary`) {
			t.Errorf("expected uncompiled waf status in:\n%s", wafOut)
		}
	}

	if got := buildTagStatus("waf", true); !strings.Contains(got, "compiled in this binary") {
		t.Errorf("buildTagStatus(true) = %q", got)
	}
	if got := buildTagStatus("waf", false); !strings.Contains(got, "NOT compiled in this binary") {
		t.Errorf("buildTagStatus(false) = %q", got)
	}
}

func TestCheckHelpDescribesPreflightLimits(t *testing.T) {
	_, overview, _ := runWithArgs(t, "help")
	for _, line := range strings.Split(overview, "\n") {
		if strings.HasPrefix(line, "  jul check ") && strings.Contains(line, "read-only") {
			t.Fatalf("overview describes the runtime preflight as read-only: %s", line)
		}
	}

	_, checkHelp, _ := runWithArgs(t, "help", "check")
	if !strings.Contains(checkHelp, "Published versions such as v2.3.1 can create configured WAF audit files") ||
		!strings.Contains(checkHelp, "sensitive values before sharing") {
		t.Fatalf("check help omits version-specific preflight limits:\n%s", checkHelp)
	}
}

func TestInvalidFlagsBeforeHelp(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"check", "--definitely-invalid", "--help"}, "flag provided but not defined"},
		{[]string{"healthcheck", "--timeout=invalid", "--help"}, "invalid value"},
		{[]string{"stage", "--cache-cutover=retain", "--help"}, "flag provided but not defined"},
		{[]string{"waf", "--definitely-invalid", "--help"}, "flag provided but not defined"},
		{[]string{"--definitely-invalid", "--help"}, "flag provided but not defined"},
	} {
		code, out, errOut := runWithArgs(t, tc.args...)
		if code != 2 || out != "" || !strings.Contains(errOut, tc.message) {
			t.Errorf("jul %v: exit=%d stdout=%q stderr=%q", tc.args, code, out, errOut)
		}
	}
	code, out, errOut := runWithArgs(t, "stage", "--json", "--cache-cutover=retain", "--help")
	if code != 2 || errOut != "" || !json.Valid([]byte(out)) || !strings.Contains(out, "invalid_request") {
		t.Fatalf("JSON usage error: exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestHelpEdgeCasesAndFlagBoundaries(t *testing.T) {
	t.Chdir(t.TempDir())

	// 1. `-config --help` passes "--help" as the value of -config rather than triggering help.
	code, out, _ := runWithArgs(t, "check", "-config", "--help")
	if code == 0 || strings.Contains(out, "jul check —") {
		t.Fatalf("expected 'jul check -config --help' to treat --help as a filename, got code=%d out=%q", code, out)
	}

	// 2. Arguments after `--` or consumed as a known non-bool flag's value (`--output --help`)
	// are never mistaken for standalone help flags.
	for _, argv := range [][]string{
		{"import", "nginx", "--", "--help"},
		{"import", "nginx", "app.conf", "--", "--help"},
		{"import", "nginx", "app.conf", "--output", "--help"},
	} {
		code, out, _ = runWithArgs(t, argv...)
		if code == 0 || strings.Contains(out, "Usage:\n") {
			t.Fatalf("expected %v not to exit 0 with help, got code=%d out=%q", argv, code, out)
		}
	}

	// 2a. Standalone `--help` after a positional argument MUST show help and exit 0 WITHOUT
	// executing side effects (such as rewriting a file with `fmt -w` or dialing a remote endpoint).
	unformattedPath := filepath.Join(t.TempDir(), "unformatted.toml")
	const unformattedTOML = "# keep-comment\n[compression]\n  enabled = true\n[[servers]]\nlisten = \":8080\"\n[[servers.locations]]\nmatch = { type = \"prefix\", path = \"/\" }\nroot = \"/srv\"\n"
	if err := os.WriteFile(unformattedPath, []byte(unformattedTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runWithArgs(t, "fmt", "--config", unformattedPath, "-w", "ignored", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "jul fmt —") {
		t.Fatalf("fmt -w ignored --help: code=%d stderr=%q out=%q", code, errOut, out)
	}
	afterBytes, err := os.ReadFile(unformattedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != unformattedTOML {
		t.Fatalf("fmt -w ignored --help rewrote config file:\n%s", string(afterBytes))
	}

	// Ambiguous `--flag --help` after an unexpected positional argument must fail with exit 2
	// rather than either executing side effects or masking the invalid positional argument.
	for _, ambig := range [][]string{
		{"fmt", "--config", unformattedPath, "-w", "ignored", "--config", "--help"},
		{"healthcheck", "--url", "http://127.0.0.1:1/healthz", "ignored", "--url", "--help"},
		{"diff", "--endpoint", "http://127.0.0.1:1", "--history-id", "hist_1", "ignored", "--config", "--help"},
		{"rollback", "--endpoint", "http://127.0.0.1:1", "--history-id", "hist_1", "ignored"},
		{"lint", "ignored"},
		{"check", "ignored"},
		{"serve", "ignored"},
		{"run", "--serve", ".", "ignored"},
		{"version", "ignored"},
		{"capabilities", "ignored"},
	} {
		code, _, _ := runWithArgs(t, ambig...)
		if code != 2 {
			t.Fatalf("jul %v exit = %d, want 2", ambig, code)
		}
	}
	afterBytes, err = os.ReadFile(unformattedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != unformattedTOML {
		t.Fatalf("fmt -w ignored --config --help rewrote config file:\n%s", string(afterBytes))
	}

	code, out, errOut = runWithArgs(t, "diff", "--endpoint", "http://127.0.0.1:1", "--history-id", "hist_1", "ignored", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "jul diff —") {
		t.Fatalf("diff ignored --help: code=%d stderr=%q out=%q", code, errOut, out)
	}
	code, out, errOut = runWithArgs(t, "completion", "bash", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "jul completion —") {
		t.Fatalf("completion bash --help: code=%d stderr=%q out=%q", code, errOut, out)
	}

	// 2b. Valued help flags: `--help=true` shows help consistently across leaf and group commands,
	// whereas `--help=false` is rejected with exit 2 (never falsely reporting exit 0).
	for _, okArgv := range [][]string{
		{"--help=true"},
		{"check", "--help=true"},
		{"apply", "--help=true"},
		{"waf", "--help=true"},
		{"version-key", "--help=true"},
		{"import", "--help=true"},
		{"import", "nginx", "--help=true"},
		{"help", "--help=true"},
	} {
		code, out, errOut := runWithArgs(t, okArgv...)
		if code != 0 || errOut != "" || !strings.Contains(out, "Usage:\n") {
			t.Fatalf("jul %v: code=%d stderr=%q out=%q", okArgv, code, errOut, out)
		}
	}
	for _, badHelp := range [][]string{
		{"--help=false"},
		{"check", "--help=false"},
		{"apply", "--help=false"},
		{"apply", "--json", "--help=false"},
		{"waf", "--help=false"},
		{"version-key", "--help=false"},
		{"import", "--help=false"},
		{"import", "nginx", "--help=false"},
		{"help", "--help=false"},
	} {
		code, _, _ := runWithArgs(t, badHelp...)
		if code != 2 {
			t.Fatalf("jul %v exit = %d, want 2", badHelp, code)
		}
	}

	// 2c. Legacy `--version` with trailing positional arguments preserves exit 0.
	code, out, _ = runWithArgs(t, "--version", "ignored")
	if code != 0 {
		t.Fatalf("jul --version ignored: code=%d, want 0 (out=%q)", code, out)
	}

	// 2d. Stage help lists the actual stage flags. Apply-only flags are rejected
	// by the stage parser before it resolves remote credentials.
	_, stageHelp, _ := runWithArgs(t, "help", "stage")
	if !strings.Contains(stageHelp, "--poll-timeout") || !strings.Contains(stageHelp, "-h, --help") {
		t.Errorf("jul help stage missing shared flags or -h, --help:\n%s", stageHelp)
	}
	for _, option := range []string{"--adopt-external", "--adopt-mode", "--cache-cutover"} {
		if strings.Contains(stageHelp, option) {
			t.Errorf("jul help stage advertises apply-only option %s", option)
		}
		code, _, errOut := runWithArgs(t, "stage", option)
		if code != 2 || !strings.Contains(errOut, "flag provided but not defined") {
			t.Errorf("jul stage %s: exit=%d stderr=%q", option, code, errOut)
		}
	}

	// 2e. Help flags inside `jul help` topic components work in any order.
	_, wantCachePurge, _ := runWithArgs(t, "help", "cache", "purge")
	code, gotMidHelp, errOut := runWithArgs(t, "help", "cache", "--help", "purge")
	if code != 0 || errOut != "" || gotMidHelp != wantCachePurge {
		t.Fatalf("jul help cache --help purge mismatch: code=%d stderr=%q", code, errOut)
	}

	// 2f. Shell completions advertise `help` and nested subcommands across all shells.
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		code, out, errOut := runWithArgs(t, "completion", shell)
		if code != 0 || errOut != "" {
			t.Fatalf("completion %s: code=%d stderr=%q", shell, code, errOut)
		}
		for _, token := range []string{
			"help", "posture", "waf", "postcondition", "inspect", "purge",
			"verify-assets", "propose",
		} {
			if !strings.Contains(out, token) {
				t.Errorf("%s completion missing %q", shell, token)
			}
		}
		for _, name := range []string{"diagnosis-file", "review-file", "export"} {
			token := "--" + name
			if shell == "fish" {
				token = "-l " + name
			}
			if !strings.Contains(out, token) {
				t.Errorf("%s completion missing %q", shell, token)
			}
		}
	}

	// 3. `--help` on a remote command with `--json` and `--token-file -` exits 0 without reading stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	oldStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = r.Close()
	})
	code, out, errOut = runWithArgs(t, "status", "--json", "--token-file", "-", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "jul status —") {
		t.Fatalf("status --json --token-file - --help: code=%d stderr=%q out=%q", code, errOut, out)
	}

	// 4. `jul cache --endpoint x --help` resolves to `cache` group help, while
	// `jul cache --preview --help` resolves to `cache purge` help.
	_, wantCacheGroup, _ := runWithArgs(t, "help", "cache")
	for _, args := range [][]string{
		{"cache", "--endpoint", "http://127.0.0.1:1", "--help"},
		{"cache", "--help", "--preview"},
	} {
		code, gotCacheGroup, errOut := runWithArgs(t, args...)
		if code != 0 || errOut != "" || gotCacheGroup != wantCacheGroup {
			t.Fatalf("cache group help mismatch for %v: code=%d stderr=%q", args, code, errOut)
		}
	}
	var wantPurge string
	_, wantPurge, _ = runWithArgs(t, "help", "cache", "purge")
	var gotPurge string
	code, gotPurge, errOut = runWithArgs(t, "cache", "--preview", "--help")
	if code != 0 || errOut != "" || gotPurge != wantPurge {
		t.Fatalf("cache --preview --help mismatch: code=%d stderr=%q", code, errOut)
	}

	// 5. Remote `--json` with a genuinely invalid flag still emits JSON on stdout and nothing on stderr.
	code, out, errOut = runWithArgs(t, "status", "--json", "--definitely-invalid")
	if code != 2 || errOut != "" {
		t.Fatalf("status --json --definitely-invalid: code=%d stderr=%q", code, errOut)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("invalid JSON on stdout: %v\n%s", err, out)
	}

	// 6. Local invalid flag exits 2 and points at `jul help <cmd>`.
	code, _, errOut = runWithArgs(t, "check", "--definitely-invalid")
	if code != 2 || !strings.Contains(errOut, "Run 'jul help check' for usage.") {
		t.Fatalf("check --definitely-invalid: code=%d stderr=%q", code, errOut)
	}

	// 7. Unknown help topics and unknown help flags exit 2.
	for _, bad := range [][]string{
		{"help", "nonexistent"},
		{"help", "cache", "nonexistent"},
		{"help", "cache", "purge", "extra"},
		{"help", "--bogus"},
		{"help", "check", "--bogus"},
	} {
		code, out, errOut := runWithArgs(t, bad...)
		if code != 2 || out != "" || errOut == "" {
			t.Fatalf("jul %v: code=%d stdout=%q stderr=%q", bad, code, out, errOut)
		}
	}

	// 8. Formatting helpers cover default=true bools, -h/--help row, and long flag names (>30 chars).
	fs := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	_ = fs.Bool("enabled-by-default", true, "enabled option")
	_ = fs.String("extremely-long-configuration-flag-name", "abc", "long option")
	var flags []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) { flags = append(flags, f) })
	var buf bytes.Buffer
	writeFlagList(&buf, "Flags", flags, true)
	rendered := buf.String()
	if !strings.Contains(rendered, "(default: true)") || !strings.Contains(rendered, "--extremely-long-configuration-flag-name <string>") || !strings.Contains(rendered, "-h, --help") {
		t.Fatalf("unexpected writeFlagList output:\n%s", rendered)
	}
}

func TestAllHelpTopicExamplesParseCleanly(t *testing.T) {
	for _, topic := range allHelpTopics() {
		if topic.FlagSet == nil {
			continue
		}
		prefix := "jul " + topic.Key
		for _, ex := range topic.Examples {
			idx := strings.Index(ex, prefix)
			if idx < 0 {
				continue
			}
			tail := ex[idx+len(prefix):]
			if cut := strings.IndexAny(tail, ")|"); cut >= 0 {
				tail = tail[:cut]
			}
			args := strings.Fields(tail)
			if topic.Key == "import nginx" {
				fs, opts := newImportNginxFlagSet()
				fs.SetOutput(os.Stderr)
				if err := fs.Parse(args); err != nil {
					t.Fatalf("example %q failed flag parse: %v", ex, err)
				}
				if (opts.jsonOut && opts.assess) || ((opts.jsonOut || opts.assess) && opts.outPath != "") || (opts.jsonOut && opts.reportPath != "") {
					t.Fatalf("example %q uses mutually exclusive import nginx flags", ex)
				}
				continue
			}
			fs := topic.FlagSet()
			if err := fs.Parse(args); err != nil {
				t.Fatalf("topic %q example %q failed flag parse: %v", topic.Key, ex, err)
			}
		}
	}
}

func TestHelpSubprocessEmptyDirNoConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary build in -short mode")
	}
	bin := buildJulProcess(t)
	emptyDir := t.TempDir()

	runInEmpty := func(args ...string) (int, string, string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = emptyDir
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err == nil {
			return 0, outBuf.String(), errBuf.String()
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("exec %v: %v", args, err)
		}
		return exitErr.ExitCode(), outBuf.String(), errBuf.String()
	}

	code1, out1, err1 := runInEmpty("help")
	code2, out2, err2 := runInEmpty("--help")
	if code1 != 0 || code2 != 0 || err1 != "" || err2 != "" || out1 != out2 {
		t.Fatalf("subprocess overview mismatch: code1=%d code2=%d err1=%q err2=%q", code1, code2, err1, err2)
	}

	code3, out3, err3 := runInEmpty("help", "cache", "purge")
	code4, out4, err4 := runInEmpty("cache", "purge", "--help")
	if code3 != 0 || code4 != 0 || err3 != "" || err4 != "" || out3 != out4 {
		t.Fatalf("subprocess cache purge help mismatch: code3=%d code4=%d err3=%q err4=%q", code3, code4, err3, err4)
	}

	t.Run("invalid rollback does not read stdin", func(t *testing.T) {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		defer writer.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "rollback", "--endpoint", "http://127.0.0.1:1",
			"--token-file", "-", "--history-id", "hist_1", "--json", "unexpected")
		cmd.Dir = emptyDir
		cmd.Stdin = reader
		out, err := cmd.Output()
		exitErr, ok := err.(*exec.ExitError)
		if ctx.Err() != nil || !ok || exitErr.ExitCode() != 2 || len(exitErr.Stderr) != 0 ||
			!json.Valid(out) || !strings.Contains(string(out), "unexpected positional arguments") {
			t.Fatalf("rollback attempted credential resolution or returned the wrong error: context=%v exit=%v stdout=%q", ctx.Err(), err, out)
		}
	})
}
