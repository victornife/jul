// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"jul/internal/app"
	"jul/internal/atomicfile"
	"jul/internal/config"
	"jul/internal/signals"
	"jul/internal/versionid"
)

// stdout and stderr are package-level so subcommand handlers are testable: tests
// swap in buffers to capture output. Production code leaves them at the standard
// streams.
var (
	stdout io.Writer = os.Stdout
	stderr io.Writer = os.Stderr
)

// dispatchSubcommand routes the first CLI argument to a subcommand handler. It
// reports whether a subcommand was recognized along with its exit code; when no
// subcommand matches the caller falls back to the legacy flag-based behavior so
// existing invocations (jul, jul -config, jul -check, jul -version) are
// unchanged.
func dispatchSubcommand(args []string) (handled bool, code int) {
	if len(args) == 0 {
		return false, 0
	}
	switch args[0] {
	case "version-key":
		return true, cmdVersionKey(args[1:])
	case "lint":
		return true, cmdLint(args[1:])
	case "fmt":
		return true, cmdFmt(args[1:])
	case "run":
		return true, cmdRun(args[1:])
	case "serve":
		return true, cmdServe(args[1:])
	case "check":
		return true, cmdCheck(args[1:])
	case "route-assert":
		return true, cmdRouteAssert(args[1:])
	case "healthcheck":
		return true, cmdHealthcheck(args[1:])
	case "import":
		return true, cmdImport(args[1:])
	case "version":
		return true, cmdVersion(args[1:])
	case "capabilities":
		return true, cmdCapabilities(args[1:])
	case "completion":
		return true, cmdCompletion(args[1:])
	case "ask":
		return true, cmdAskJul(args[1:])
	case "mcp":
		return true, cmdMCP(args[1:])
	default:
		return false, 0
	}
}

type lintFlags struct {
	configPath string
	strict     bool
	jsonOut    bool
	quiet      bool
}

func newLintFlagSet() (*flag.FlagSet, *lintFlags) {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	opts := &lintFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.BoolVar(&opts.strict, "strict", false, "exit non-zero when warnings are present")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit findings as JSON")
	fs.BoolVar(&opts.quiet, "quiet", false, "suppress warnings (errors still reported)")
	return fs, opts
}

// lintOutput is the shape written by cmdLint when -json is used.
type lintOutput struct {
	Source   string              `json:"source"`
	Errors   []string            `json:"errors,omitempty"`
	Warnings []config.Diagnostic `json:"warnings,omitempty"`
}

// cmdLint parses and validates a config and reports best-practice warnings,
// surfacing every error and warning in a single pass. Exit codes: 0 = clean (no
// errors), 1 = validation error(s), 2 = warnings present under -strict.
func cmdLint(args []string) int {
	fs, opts := newLintFlagSet()
	if code, ok := parseCommandFlags(fs, "lint", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "error: unexpected positional arguments")
		fmt.Fprintln(stderr, "Run 'jul help lint' for usage.")
		return 2
	}
	configPath := &opts.configPath
	strict := &opts.strict
	jsonOut := &opts.jsonOut
	quiet := &opts.quiet

	src := config.NewTOMLSource(*configPath)
	cfg, err := src.Load()
	if err != nil {
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(lintOutput{Source: src.Name(), Errors: []string{err.Error()}})
		} else {
			fmt.Fprintln(stderr, config.FormatError(err))
		}
		return 1
	}

	verrs := flattenErrors(config.Validate(cfg))
	// Lint findings carry their own severity. An error-severity finding — today
	// only insecure_skip_verify — fails the command without -strict, because a
	// configuration that disables backend verification should not reach
	// production by accident. -quiet suppresses warnings only, as its help says.
	diags := config.Lint(cfg)
	if raw, err := src.ReadRaw(); err == nil {
		diags = append(diags, config.LintSource(raw)...)
	}
	// ADR 0019 §11.3: managed mode requires a writable, non-symlinked config
	// path. This is a property of the machine, not the configuration document,
	// so it is checked here (where the real path is known) rather than inside
	// config.Lint.
	hasConfigPath := *configPath != ""
	authority, _ := app.ResolveConfigAuthority(cfg.Global.ConfigAuthority, hasConfigPath)
	diags = append(diags, app.CheckManagedFilesystem(*configPath, authority)...)
	diags = append(diags, app.CheckFileOwnedArtifacts(*configPath, authority)...)
	var lintErrs, warns, infos []config.Diagnostic
	for _, d := range diags {
		switch d.Severity {
		case config.SeverityError:
			lintErrs = append(lintErrs, d)
		case config.SeverityInfo:
			infos = append(infos, d)
		default:
			warns = append(warns, d)
		}
	}
	// Quiet controls rendering only. In particular, -strict -quiet must still
	// fail when advisory findings are present.
	visibleWarns := warns
	visibleInfos := infos
	if *quiet {
		visibleWarns = nil
		visibleInfos = nil
	}

	if *jsonOut {
		out := lintOutput{Source: src.Name()}
		for _, e := range verrs {
			out.Errors = append(out.Errors, e.Error())
		}
		// Lint findings stay in warnings whatever their severity, so the JSON
		// shape is unchanged; each carries its own "severity" field, and the
		// exit code reflects the highest one.
		out.Warnings = append(append(append([]config.Diagnostic(nil), lintErrs...), visibleWarns...), visibleInfos...)
		_ = json.NewEncoder(stdout).Encode(out)
	} else {
		color := wantColor(stdout)
		for _, e := range verrs {
			printDiagnostic(stdout, config.Diagnostic{Severity: config.SeverityError, Message: e.Error()}, color)
		}
		for _, d := range lintErrs {
			printDiagnostic(stdout, d, color)
		}
		for _, d := range visibleWarns {
			printDiagnostic(stdout, d, color)
		}
		for _, d := range visibleInfos {
			printDiagnostic(stdout, d, color)
		}
		if !*quiet {
			fmt.Fprintf(stdout, "\n%s: %d error(s), %d warning(s), %d info\n", src.Name(), len(verrs)+len(lintErrs), len(warns), len(infos))
		}
	}

	switch {
	case len(verrs) > 0 || len(lintErrs) > 0:
		return 1
	case *strict && len(warns) > 0:
		return 2
	default:
		if !*jsonOut && !*quiet {
			fmt.Fprintf(stdout, "%s is valid\n", src.Name())
		}
		return 0
	}
}

type fmtFlags struct {
	configPath string
	write      bool
	diff       bool
}

func newFmtFlagSet() (*flag.FlagSet, *fmtFlags) {
	fs := flag.NewFlagSet("fmt", flag.ContinueOnError)
	opts := &fmtFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.BoolVar(&opts.write, "w", false, "write the result back to the file instead of stdout")
	fs.BoolVar(&opts.diff, "diff", false, "show a diff of the changes without writing; exits 1 when changes would be made")
	return fs, opts
}

// cmdFmt rewrites a config into canonical TOML. By default it prints to stdout;
// with -w it writes back to the file in place. Comments and original formatting
// are not preserved (see config.Marshal). Exit codes: 0 = ok, 1 = read/parse
// or semantic-validation error.
func cmdFmt(args []string) int {
	fs, opts := newFmtFlagSet()
	if code, ok := parseCommandFlags(fs, "fmt", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "error: unexpected positional arguments")
		fmt.Fprintln(stderr, "Run 'jul help fmt' for usage.")
		return 2
	}
	configPath := &opts.configPath
	write := &opts.write
	diff := &opts.diff

	orig, err := os.ReadFile(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	cfg, err := config.Parse(orig)
	if err != nil {
		fmt.Fprintln(stderr, config.FormatError(err))
		return 1
	}
	if errs := flattenErrors(config.Validate(cfg)); len(errs) > 0 {
		for _, err := range errs {
			fmt.Fprintln(stderr, err)
		}
		fmt.Fprintf(stderr, "%s: %d error(s)\n", config.NewTOMLSource(*configPath).Name(), len(errs))
		return 1
	}
	out, err := config.Marshal(cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}

	if *diff {
		// Print a simple line-level unified diff to stdout.
		// Exit 0 when no changes would be made, 1 when there are changes.
		if bytes.Equal(orig, out) {
			return 0
		}
		fmt.Fprintf(stdout, "--- %s (original)\n+++ %s (formatted)\n", *configPath, *configPath)
		origLines := splitLines(string(orig))
		outLines := splitLines(string(out))
		writeUnifiedDiff(stdout, origLines, outLines)
		return 1
	}

	if !*write {
		_, _ = stdout.Write(out)
		return 0
	}
	if bytes.Equal(orig, out) {
		return 0
	}
	if err := atomicfile.Write(*configPath, out, 0o600); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "formatted %s\n", *configPath)
	return 0
}

// splitLines splits s into lines, preserving whether each line ends with \n.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	// strings.Split on a trailing newline produces an empty final element;
	// drop it so we do not emit a spurious empty line in the diff.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// writeUnifiedDiff writes a minimal unified diff (no context lines) of two
// line slices to w. It is intentionally simple: it outputs changed blocks
// with hunk headers so operators can see what fmt would change.
func writeUnifiedDiff(w io.Writer, a, b []string) {
	// Build a simple LCS-free diff: scan both slices and emit changed regions.
	// This is not a full Myers diff, but it is correct and readable for
	// configuration files where entire blocks change between canonical forms.
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		if i < len(a) && j < len(b) && a[i] == b[j] {
			i++
			j++
			continue
		}
		// Find the end of the changed region in both slices.
		ai, bj := i, j
		for i < len(a) && (j >= len(b) || a[i] != b[j]) {
			i++
		}
		for j < len(b) && (i >= len(a) || a[i] != b[j]) {
			j++
		}
		// Emit the hunk.
		fmt.Fprintf(w, "@@ -%d,%d +%d,%d @@\n",
			ai+1, i-ai,
			bj+1, j-bj,
		)
		for k := ai; k < i; k++ {
			fmt.Fprintf(w, "-%s\n", a[k])
		}
		for k := bj; k < j; k++ {
			fmt.Fprintf(w, "+%s\n", b[k])
		}
	}
}

type runFlags struct {
	versionKeyPath string
	serveDir       string
	proxyTarget    string
	listen         string
}

func newRunFlagSet() (*flag.FlagSet, *runFlags) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	opts := &runFlags{}
	fs.StringVar(&opts.versionKeyPath, "effective-version-key-file", "", "startup protected effective-version key file")
	fs.StringVar(&opts.serveDir, "serve", "", "serve this directory of static files")
	fs.StringVar(&opts.proxyTarget, "proxy", "", "reverse-proxy all requests to this target (URL, host:port, or :port)")
	fs.StringVar(&opts.listen, "listen", config.DefaultZeroConfigListen, "address to listen on")
	return fs, opts
}

// cmdRun starts the server from a synthesized zero-config profile: --serve runs
// a static file server for a directory, --proxy reverse-proxies to a target. No
// config file is involved. Exactly one of --serve/--proxy is required.
func cmdRun(args []string) int {
	fs, opts := newRunFlagSet()
	if code, ok := parseCommandFlags(fs, "run", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "error: unexpected positional arguments")
		fmt.Fprintln(stderr, "Run 'jul help run' for usage.")
		return 2
	}
	versionKeyPath := &opts.versionKeyPath
	serveDir := &opts.serveDir
	proxyTarget := &opts.proxyTarget
	listen := &opts.listen

	var (
		cfg  *config.Config
		name string
	)
	switch {
	case *serveDir != "" && *proxyTarget != "":
		fmt.Fprintln(stderr, "error: --serve and --proxy are mutually exclusive")
		return 2
	case *serveDir != "":
		cfg = config.ServeDir(*serveDir, *listen)
		name = fmt.Sprintf("<zero-config: serve %s>", *serveDir)
	case *proxyTarget != "":
		cfg = config.ProxyTarget(*proxyTarget, *listen)
		name = fmt.Sprintf("<zero-config: proxy %s>", *proxyTarget)
	default:
		fmt.Fprintln(stderr, "error: provide --serve <dir> or --proxy <target>")
		fmt.Fprintln(stderr, "Run 'jul help run' for usage.")
		return 2
	}

	if err := config.Validate(cfg); err != nil {
		fmt.Fprintf(stderr, "error: synthesized configuration is invalid: %v\n", err)
		return 1
	}
	versions, ephemeral, err := runEffectiveVersions(*versionKeyPath, cfg.Servers[0].Listen)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if ephemeral {
		fmt.Fprintln(stderr, "notice: using a process-only effective-version context; identifiers are incomparable across launches")
	}
	noticeExposedListen(stderr, cfg.Servers[0].Listen)

	ctx, reloadSig, stop := signals.Listen(context.Background())
	defer stop()
	return app.Serve(ctx, reloadSig, memorySource{name: name, cfg: cfg}, cfg, productName, version, app.WithEffectiveVersions(versions))
}

func runEffectiveVersions(flagPath, listen string) (*versionid.Context, bool, error) {
	if flagPath != "" {
		versions, err := versionid.Load(flagPath)
		return versions, false, err
	}
	if os.Getenv(versionid.Environment) != "" {
		versions, err := versionid.LoadDefault()
		return versions, false, err
	}
	versions, err := versionid.LoadPlatformDefault()
	if err == nil {
		return versions, false, nil
	}
	if !errors.Is(err, versionid.ErrPlatformDefaultMissing) {
		return nil, false, fmt.Errorf(
			"cannot load the protected platform-default effective-version key: %w; check its path and protection, or provision, select, or restore a protected key",
			err,
		)
	}
	if !numericLoopbackListen(listen) {
		return nil, false, fmt.Errorf(
			"no protected platform-default effective-version key exists; for first run, pass --listen 127.0.0.1:8080, or provision, select, or restore a protected key for listener %q",
			listen,
		)
	}
	versions, err = versionid.Random()
	return versions, true, err
}

func numericLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// noticeExposedListen prints one line when `jul run` binds beyond loopback:
// the zero-config profile has no TLS and no admin authentication (#511). The
// default stays :8080 until the next major version.
func noticeExposedListen(w io.Writer, listen string) {
	if !config.IsLoopbackListen(listen) {
		fmt.Fprintf(w, "notice: listening on %s, reachable from other hosts, with no TLS; pass --listen 127.0.0.1:8080 to stay local\n", listen)
	}
}

// serve starts the composition root with the given context, reload signal,
// configuration source, and initial configuration. It returns an exit code
// suitable for os.Exit. It exists as a separate entry point so tests can
// exercise the full boot → serve → shutdown lifecycle without going through
// the CLI flag parser.
func serve(ctx context.Context, reload <-chan struct{}, src config.Source, cfg *config.Config) int {
	return app.Serve(ctx, reload, src, cfg, productName, version)
}

// memorySource adapts a synthesized Config to the config.Source interface for
// the zero-config run path. Reloads re-serve the same in-memory config; file
// watching is skipped because there is no file (see serve).
type memorySource struct {
	name string
	cfg  *config.Config
}

func (m memorySource) Load() (*config.Config, error) { return m.cfg, nil }
func (m memorySource) ReadRaw() ([]byte, error)      { return config.Marshal(m.cfg) }
func (m memorySource) Name() string                  { return m.name }

// flattenErrors expands an errors.Join tree into a flat slice so each problem
// prints on its own line.
func flattenErrors(err error) []error {
	if err == nil {
		return nil
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, e := range u.Unwrap() {
			out = append(out, flattenErrors(e)...)
		}
		return out
	}
	return []error{err}
}

// printDiagnostic writes one finding, optionally colorized, with an indented
// hint line when present.
func printDiagnostic(w io.Writer, d config.Diagnostic, color bool) {
	label := d.Severity.String()
	if color {
		c := "\x1b[33m" // yellow for warnings
		switch d.Severity {
		case config.SeverityError:
			c = "\x1b[31m" // red for errors
		case config.SeverityInfo:
			c = "\x1b[36m" // cyan for informational suggestions
		}
		label = c + label + "\x1b[0m"
	}
	if d.Field != "" {
		fmt.Fprintf(w, "%s: %s: %s\n", label, d.Field, d.Message)
	} else {
		fmt.Fprintf(w, "%s: %s\n", label, d.Message)
	}
	if d.Hint != "" {
		fmt.Fprintf(w, "    hint: %s\n", d.Hint)
	}
}

// wantColor reports whether ANSI color should be used for w: only when it is a
// terminal (character device) and NO_COLOR is unset.
func wantColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return isTTY(w)
}

// isTTY reports whether w is connected to a character device (terminal),
// regardless of the NO_COLOR preference. Use this for auto-detecting whether
// output should be machine-readable (JSON/structured) vs human-readable.
func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

type serveFlags struct {
	versionKeyPath string
	configPath     string
}

func newServeFlagSet() (*flag.FlagSet, *serveFlags) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	opts := &serveFlags{}
	fs.StringVar(&opts.versionKeyPath, "effective-version-key-file", "", "startup protected effective-version key file")
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	return fs, opts
}

// cmdServe starts the server from a configuration file. It is the explicit,
// discoverable form of the default bare `jul` invocation — `jul serve` and
// `jul` are equivalent — provided so tab-completion and help text surface the
// command grammar naturally. Exit codes: 0 clean shutdown, 1 error.
func cmdServe(args []string) int {
	fs, opts := newServeFlagSet()
	if code, ok := parseCommandFlags(fs, "serve", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "error: unexpected positional arguments")
		fmt.Fprintln(stderr, "Run 'jul help serve' for usage.")
		return 2
	}
	versionKeyPath := &opts.versionKeyPath
	configPath := &opts.configPath
	src := config.NewTOMLSource(*configPath)
	cfg, err := src.Load()
	if err != nil {
		if _, statErr := os.Stat(*configPath); os.IsNotExist(statErr) {
			fmt.Fprintf(stderr, "error: no configuration file at %q\n\n", *configPath)
			fmt.Fprintln(stderr, "Start without a config file using zero-config mode:")
			fmt.Fprintln(stderr, "  jul run --serve .              # serve the current directory")
			fmt.Fprintln(stderr, "  jul run --proxy http://:3000   # reverse-proxy a local app")
			fmt.Fprintln(stderr, "\nOr create a server.toml and run `jul`. See `jul --help` and docs/getting-started.md.")
			return 1
		}
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	preflightCtx, stopPreflight := preflightContext()
	err = app.ValidateRuntimeConfig(preflightCtx, cfg)
	stopPreflight()
	if err != nil {
		fmt.Fprintf(stderr, "invalid configuration in %s:\n%v\n", src.Name(), err)
		return 1
	}
	ctx, reloadSig, stop := signals.Listen(context.Background())
	defer stop()
	return app.Serve(ctx, reloadSig, src, cfg, productName, version, app.WithEffectiveVersionKeyFile(*versionKeyPath))
}

type checkFlags struct {
	configPath      string
	jsonOut         bool
	quiet           bool
	skipStaticRoots bool
}

func newCheckFlagSet() (*flag.FlagSet, *checkFlags) {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	opts := &checkFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit result as JSON")
	fs.BoolVar(&opts.quiet, "quiet", false, "suppress non-error output")
	fs.BoolVar(&opts.skipStaticRoots, "skip-static-roots", false, "validate template configuration without opening static content directories")
	return fs, opts
}

// cmdCheck validates structure, stateless runtime prerequisites, and the
// configured static roots with immediate-close directory handles. It does not
// prepare handlers, probe listeners or check live backends; startup can still
// fail after a successful check. Exit codes: 0 = ok, 1 = validation error.
func preflightContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

func cmdCheck(args []string) int {
	fs, opts := newCheckFlagSet()
	if code, ok := parseCommandFlags(fs, "check", args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "error: unexpected positional arguments")
		fmt.Fprintln(stderr, "Run 'jul help check' for usage.")
		return 2
	}
	configPath := &opts.configPath
	jsonOut := &opts.jsonOut
	quiet := &opts.quiet
	skipStaticRoots := &opts.skipStaticRoots

	src := config.NewTOMLSource(*configPath)
	cfg, err := src.Load()
	if err != nil {
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "error": err.Error()})
		} else {
			fmt.Fprintln(stderr, config.FormatError(err))
		}
		return 1
	}

	ctx, stop := preflightContext()
	defer stop()

	targetCfg := cfg
	var redaction config.StateAlias
	if !config.IsResolved(cfg) {
		var resolveErr error
		targetCfg, redaction, _, resolveErr = config.ResolveContext(ctx, cfg)
		if resolveErr != nil {
			if *jsonOut {
				_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "error": resolveErr.Error()})
			} else {
				fmt.Fprintf(stderr, "runtime check: %v\n", resolveErr)
			}
			return 1
		}
	}

	if errs := flattenErrors(config.RedactError(redaction, config.Validate(targetCfg))); len(errs) > 0 {
		errStrs := make([]string, len(errs))
		for i, e := range errs {
			errStrs[i] = e.Error()
		}
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "errors": errStrs})
		} else {
			for _, e := range errStrs {
				fmt.Fprintln(stderr, e)
			}
			fmt.Fprintf(stderr, "%s: %d error(s)\n", src.Name(), len(errStrs))
		}
		return 1
	}
	if err := config.RedactError(redaction, app.ValidateRuntimeConfig(ctx, targetCfg)); err != nil {
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "runtime check: %v\n", err)
		}
		return 1
	}
	budgetWarning, err := app.CheckInspectionBudget(ctx, targetCfg)
	budgetWarning = config.RedactError(redaction, budgetWarning)
	if err = config.RedactError(redaction, err); err != nil {
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "runtime check: %v\n", err)
		}
		return 1
	}
	if err := config.RedactError(redaction, checkStaticRoots(targetCfg, *skipStaticRoots)); err != nil {
		if *jsonOut {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"source": src.Name(), "ok": false, "error": err.Error()})
		} else {
			fmt.Fprintf(stderr, "resource check: %v\n", err)
		}
		return 1
	}
	if *jsonOut {
		result := map[string]any{"source": src.Name(), "ok": true}
		if budgetWarning != nil {
			result["warnings"] = []string{budgetWarning.Error()}
		}
		_ = json.NewEncoder(stdout).Encode(result)
	} else {
		if budgetWarning != nil {
			fmt.Fprintf(stderr, "warning: %v\n", budgetWarning)
		}
		if *quiet {
			return 0
		}
		fmt.Fprintf(stdout, "%s is valid (structural + runtime)\n", src.Name())
	}
	return 0
}

// checkStaticRoots mirrors the startup open for static locations without
// retaining a handle or making filesystem changes. A later removal or
// permission change can still make startup fail.
func checkStaticRoots(cfg *config.Config, skip bool) error {
	if skip {
		return nil
	}
	for i, srv := range cfg.Servers {
		for j, loc := range srv.Locations {
			if loc.Root == "" {
				continue
			}
			root, err := os.OpenRoot(loc.Root)
			if err != nil {
				return fmt.Errorf("server %d location %d static root %q: %w", i+1, j+1, loc.Root, err)
			}
			if err := root.Close(); err != nil {
				return fmt.Errorf("server %d location %d static root %q: close: %w", i+1, j+1, loc.Root, err)
			}
		}
	}
	return nil
}

// healthcheckOutput is the shape written by cmdHealthcheck when -json is used.
type healthcheckOutput struct {
	Target string `json:"target,omitempty"`
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

type healthcheckFlags struct {
	configPath string
	urlFlag    string
	addr       string
	caFile     string
	clientCert string
	clientKey  string
	ready      bool
	timeout    time.Duration
	jsonOut    bool
	quiet      bool
}

func newHealthcheckFlagSet() (*flag.FlagSet, *healthcheckFlags) {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	opts := &healthcheckFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "config file used to discover the admin listen address")
	fs.StringVar(&opts.urlFlag, "url", "", "probe this full URL instead of discovering it from the config")
	fs.StringVar(&opts.addr, "addr", "", "override the admin host:port to probe (keeps the endpoint path)")
	fs.StringVar(&opts.caFile, "ca-file", "", "additional PEM CA bundle for an HTTPS probe")
	fs.StringVar(&opts.clientCert, "client-cert", "", "mTLS client certificate for an HTTPS probe")
	fs.StringVar(&opts.clientKey, "client-key", "", "mTLS client private key for an HTTPS probe")
	fs.BoolVar(&opts.ready, "ready", false, "probe readiness (/readyz) instead of liveness (/healthz)")
	fs.DurationVar(&opts.timeout, "timeout", 3*time.Second, "overall request timeout")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit the result as JSON")
	fs.BoolVar(&opts.quiet, "quiet", false, "suppress output; report only via the exit code")
	return fs, opts
}

// cmdHealthcheck probes a running server's admin health endpoint and reports a
// deterministic exit status suited to container, systemd, and Kubernetes
// liveness/readiness checks. The admin listener serves the unauthenticated
// /healthz (liveness) and /readyz (readiness) endpoints; this command is the
// shell-free way to poll them from a distroless image.
//
// Exit codes:
//
//	0  healthy    — the endpoint returned HTTP 2xx.
//	1  unhealthy  — the endpoint returned a non-2xx status, or was unreachable
//	                (connection refused, DNS failure, or the timeout elapsed).
//	2  usage/config error — invalid flags, the config file could not be read, or
//	                the admin listener is disabled / has no address to probe.
//
// The health verdict is strictly 0 or 1, so the command is safe to use directly
// in a Docker HEALTHCHECK: exit code 2 is reserved by Docker and only occurs
// here on a misconfigured invocation, which surfaces at deploy time rather than
// as a steady-state health result.
func cmdHealthcheck(args []string) int {
	fs, opts := newHealthcheckFlagSet()
	if code, ok := parseCommandFlags(fs, "healthcheck", args); !ok {
		return code
	}
	configPath := &opts.configPath
	urlFlag := &opts.urlFlag
	addr := &opts.addr
	caFile := &opts.caFile
	clientCert := &opts.clientCert
	clientKey := &opts.clientKey
	ready := &opts.ready
	timeout := &opts.timeout
	jsonOut := &opts.jsonOut
	quiet := &opts.quiet
	if fs.NArg() != 0 {
		return healthcheckFail(2, *jsonOut, *quiet, "", 0, fmt.Errorf("unexpected positional arguments"))
	}
	if *timeout <= 0 {
		return healthcheckFail(2, *jsonOut, *quiet, "", 0, fmt.Errorf("timeout must be positive"))
	}

	target, err := healthcheckTarget(*urlFlag, *addr, *ready, *configPath)
	if err != nil {
		return healthcheckFail(2, *jsonOut, *quiet, "", 0, err)
	}
	client, closeIdle, err := healthcheckClient(*timeout, *caFile, *clientCert, *clientKey)
	if err != nil {
		return healthcheckFail(2, *jsonOut, *quiet, target, 0, err)
	}
	defer closeIdle()

	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return healthcheckFail(2, *jsonOut, *quiet, target, 0, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return healthcheckFail(1, *jsonOut, *quiet, target, 0, fmt.Errorf("unreachable: %w", err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return healthcheckFail(1, *jsonOut, *quiet, target, resp.StatusCode, fmt.Errorf("unhealthy: HTTP %d", resp.StatusCode))
	}

	if *jsonOut {
		_ = json.NewEncoder(stdout).Encode(healthcheckOutput{Target: target, OK: true, Status: resp.StatusCode})
	} else if !*quiet {
		fmt.Fprintf(stdout, "healthy: %s %d\n", target, resp.StatusCode)
	}
	return 0
}

// healthcheckClient keeps normal certificate and hostname verification. A
// redirected probe is not health evidence for the configured admin endpoint;
// refusing redirects also prevents forwarding a client certificate to another
// origin. TLS options are explicit so a local operator can trust a private CA
// and authenticate to an mTLS-protected admin listener without disabling TLS.
func healthcheckClient(timeout time.Duration, caFile, clientCert, clientKey string) (*http.Client, func(), error) {
	if (clientCert == "") != (clientKey == "") {
		return nil, nil, fmt.Errorf("client certificate and key must be supplied together")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil // probe the named admin endpoint directly, not through an environment proxy
	if caFile != "" || clientCert != "" {
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
		if caFile != "" {
			pem, err := os.ReadFile(caFile)
			if err != nil {
				return nil, nil, fmt.Errorf("read CA file: %w", err)
			}
			roots, err := x509.SystemCertPool()
			if err != nil || roots == nil {
				roots = x509.NewCertPool()
			}
			if !roots.AppendCertsFromPEM(pem) {
				return nil, nil, fmt.Errorf("CA file contains no usable certificates")
			}
			tlsConfig.RootCAs = roots
		}
		if clientCert != "" {
			cert, err := tls.LoadX509KeyPair(clientCert, clientKey)
			if err != nil {
				return nil, nil, fmt.Errorf("load client certificate: %w", err)
			}
			tlsConfig.Certificates = []tls.Certificate{cert}
		}
		transport.TLSClientConfig = tlsConfig
	}
	return &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}, transport.CloseIdleConnections, nil
}

// healthcheckFail reports a failed probe on the requested output channel and
// returns the given exit code, so every failure path stays consistent.
func healthcheckFail(code int, jsonOut, quiet bool, target string, status int, err error) int {
	if jsonOut {
		_ = json.NewEncoder(stdout).Encode(healthcheckOutput{Target: target, OK: false, Status: status, Error: err.Error()})
	} else if !quiet {
		fmt.Fprintf(stderr, "%v\n", err)
	}
	return code
}

// healthcheckTarget resolves the URL to probe. Precedence: an explicit -url is
// used verbatim; otherwise -addr, or the [admin] listen address from the config
// file, supplies the host:port, and -ready selects /readyz over /healthz.
func healthcheckTarget(urlFlag, addr string, ready bool, configPath string) (string, error) {
	if urlFlag != "" {
		u, err := url.Parse(urlFlag)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return "", fmt.Errorf("-url must be a full HTTP(S) URL with a host and no userinfo")
		}
		return urlFlag, nil
	}
	hostPort := addr
	scheme := "http"
	if hostPort == "" {
		cfg, err := config.NewTOMLSource(configPath).Load()
		if err != nil {
			return "", fmt.Errorf("load config: %w", err)
		}
		if !cfg.Admin.Enabled || cfg.Admin.Listen == "" {
			return "", fmt.Errorf("admin listener is not enabled in %s; pass -addr host:port or -url to probe a specific endpoint", configPath)
		}
		hostPort = cfg.Admin.Listen
		if cfg.Admin.TLS != nil && cfg.Admin.TLS.Enabled {
			scheme = "https"
		}
	}
	path := "/healthz"
	if ready {
		path = "/readyz"
	}
	return scheme + "://" + probeHostPort(hostPort) + path, nil
}

// probeHostPort rewrites an unspecified bind host (empty, 0.0.0.0, or ::) to a
// loopback address so the probe can actually connect; other addresses are
// returned unchanged.
func probeHostPort(hostPort string) string {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return hostPort // not host:port shaped; let the request surface any error
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}
