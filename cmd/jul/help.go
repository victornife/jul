// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"strings"

	"jul/internal/buildcaps"
)

// Default NGINX include traversal limits mirrored for `jul import nginx` flag
// definitions so `jul help import nginx` and `jul import nginx --help` render
// identical flags and defaults in both lean (!importer) and full (importer)
// builds without pulling the NGINX parser into lean binaries. A build-tagged
// test in import_test.go asserts equality with nginx.DefaultIncludeLimits().
const (
	importDefaultMaxIncludeDepth       = 16
	importDefaultMaxIncludeFiles       = 256
	importDefaultMaxIncludeFileBytes   = 4 << 20
	importDefaultMaxIncludeTotalBytes  = 32 << 20
	importDefaultMaxIncludeGlobMatches = 1024
)

type importNginxFlags struct {
	outPath               string
	inputPath             string
	strict                bool
	assess                bool
	reportPath            string
	jsonOut               bool
	pathStyleRaw          string
	sourceOrder           bool
	followIncludes        bool
	rootPath              string
	includeRootPath       string
	maxIncludeDepth       int
	maxIncludeFiles       int
	maxIncludeFileBytes   int64
	maxIncludeTotalBytes  int64
	maxIncludeGlobMatches int
}

func newImportNginxFlagSet() (*flag.FlagSet, *importNginxFlags) {
	fs := flag.NewFlagSet("import nginx", flag.ContinueOnError)
	opts := &importNginxFlags{}
	fs.StringVar(&opts.outPath, "o", "", "write the generated config to this file (default: stdout)")
	fs.StringVar(&opts.outPath, "output", "", "write the generated config to this file (alias of -o)")
	fs.StringVar(&opts.inputPath, "input", "", "path to the NGINX configuration file (alternative to the positional argument)")
	fs.BoolVar(&opts.strict, "strict", false, "exit 3 when approximated, ignored, blocking, or Jul lint findings exist")
	fs.BoolVar(&opts.assess, "assess", false, "emit a human migration assessment without writing generated config")
	fs.StringVar(&opts.reportPath, "report", "", "write the versioned JSON assessment to this file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit only the versioned JSON assessment to stdout")
	fs.StringVar(&opts.pathStyleRaw, "path-style", "relative", "render assessment source paths as relative or absolute")
	fs.BoolVar(&opts.sourceOrder, "source-order", false, "render the human assessment in source order (requires --assess)")
	fs.BoolVar(&opts.followIncludes, "follow-includes", false, "resolve includes under a bounded assessment root")
	fs.StringVar(&opts.rootPath, "root", "", "confine include traversal to this directory (default: input file directory)")
	fs.StringVar(&opts.includeRootPath, "include-root", "", "alias of --root")
	fs.IntVar(&opts.maxIncludeDepth, "max-include-depth", importDefaultMaxIncludeDepth, "maximum nested include depth")
	fs.IntVar(&opts.maxIncludeFiles, "max-include-files", importDefaultMaxIncludeFiles, "maximum source files, including the root file")
	fs.Int64Var(&opts.maxIncludeFileBytes, "max-include-file-bytes", importDefaultMaxIncludeFileBytes, "maximum bytes read from one source file")
	fs.Int64Var(&opts.maxIncludeTotalBytes, "max-include-total-bytes", importDefaultMaxIncludeTotalBytes, "maximum bytes read across the source tree")
	fs.IntVar(&opts.maxIncludeGlobMatches, "max-include-glob-matches", importDefaultMaxIncludeGlobMatches, "maximum files matched by one include glob")
	return fs, opts
}

type helpSubcommand struct {
	Name    string
	Summary string
}

type helpTopic struct {
	Key          string
	Summary      string
	Usage        []string
	Scope        string
	BuildProfile func(buildcaps.Flags) string
	Details      []string
	Subcommands  []helpSubcommand
	FlagSet      func() *flag.FlagSet
	RemoteCommon bool
	Examples     []string
}

// scanArgsForHelp inspects args before "--" using fs's flag definitions (when
// non-nil) so flag values such as `-config --help` or `pos --output --help` are
// consumed as values rather than mistaken for help flags. Standalone help
// flags work after positionals, but preceding options must still parse.
func scanArgsForHelp(fs *flag.FlagSet, args []string) (bool, error) {
	var precedingFlags []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false, nil
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		name, val, hasEq := strings.Cut(trimmed, "=")
		var defined *flag.Flag
		if fs != nil {
			defined = fs.Lookup(name)
		}
		if defined == nil && (name == "h" || name == "help") {
			if len(precedingFlags) > 0 {
				if fs == nil {
					fs = flag.NewFlagSet("", flag.ContinueOnError)
				}
				output := fs.Output()
				fs.SetOutput(io.Discard)
				err := fs.Parse(precedingFlags)
				fs.SetOutput(output)
				if err != nil {
					return false, err
				}
			}
			if !hasEq || strings.EqualFold(val, "true") || val == "1" {
				return true, nil
			}
			return false, fmt.Errorf("invalid boolean value %q for -%s", val, name)
		}
		precedingFlags = append(precedingFlags, arg)
		if defined != nil {
			if bf, ok := defined.Value.(boolFlagValue); ok && bf.IsBoolFlag() {
				continue
			}
			if !hasEq && i+1 < len(args) {
				i++ // consume next token as this flag's value
				precedingFlags = append(precedingFlags, args[i])
			}
		}
	}
	return false, nil
}

// hasCommandSpecificFlag reports whether the parsed help prefix contains
// a cache option beyond the shared remote connection flags.
func hasCommandSpecificFlag(fs *flag.FlagSet) bool {
	hasSpecific := false
	fs.Visit(func(f *flag.Flag) {
		if !remoteCommonFlagNames[f.Name] {
			hasSpecific = true
		}
	})
	return hasSpecific
}

// parseCommandFlags parses args with fs, suppressing automatic stderr flag
// chatter so `--help` renders the canonical focused page to stdout and exits 0
// while invalid flags emit a concise error and hint to stderr with exit code 2.
func parseCommandFlags(fs *flag.FlagSet, topicKey string, args []string) (code int, ok bool) {
	if helpReq, helpErr := scanArgsForHelp(fs, args); helpErr != nil {
		fmt.Fprintln(stderr, helpErr)
		fmt.Fprintf(stderr, "Run 'jul help %s' for usage.\n", topicKey)
		return 2, false
	} else if helpReq {
		renderHelpTopic(stdout, topicKey)
		return 0, false
	}
	var errBuf bytes.Buffer
	fs.SetOutput(&errBuf)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintln(stderr, msg)
		fmt.Fprintf(stderr, "Run 'jul help %s' for usage.\n", topicKey)
		return 2, false
	}
	return 0, true
}

// cmdHelp implements `jul help [<command> [subcommand]]`. It never reads
// configuration files, credentials, or network endpoints.
func cmdHelp(args []string) int {
	if len(args) == 0 {
		writeOverviewHelp(stdout)
		return 0
	}

	var parts []string
	sawHelpFlag := false
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			if helpReq, helpErr := scanArgsForHelp(nil, []string{arg}); helpErr != nil {
				fmt.Fprintln(stderr, helpErr)
				fmt.Fprintln(stderr, "Run 'jul help' for usage.")
				return 2
			} else if helpReq {
				sawHelpFlag = true
				continue
			}
			fmt.Fprintf(stderr, "error: unknown help flag %q\nRun 'jul help' for usage.\n", arg)
			return 2
		}
		parts = append(parts, arg)
	}
	if len(parts) == 0 && sawHelpFlag {
		renderHelpTopic(stdout, "help")
		return 0
	}

	key := strings.Join(parts, " ")
	if !renderHelpTopic(stdout, key) {
		fmt.Fprintf(stderr, "error: unknown help topic %q\nRun 'jul help' to list available commands.\n", key)
		return 2
	}
	return 0
}

// writeOverviewHelp writes the shared Level-1 overview used by `jul help`,
// `jul --help`, `jul -h`, and the legacy usage helpers.
func writeOverviewHelp(w io.Writer) {
	fmt.Fprintf(w, `%s %s — HTTP/HTTPS reverse proxy and static/application server

Usage:
  jul [--config server.toml] [--effective-version-key-file path]   Start server from TOML
  jul <command> [flags]                                            Run a CLI command
  jul help [<command> [subcommand]]                                Show command help
  (Deprecated root flags --check and --version remain supported; prefer 'jul check' and 'jul version'.)

Quick examples:
  jul run --serve ./public --listen 127.0.0.1:8080   Serve static files without a config file
  jul check --config server.toml                     Validate config and runtime preflight locally
  jul doctor --config server.toml                    Diagnose config, capabilities, and environment

Serve an app (local server process):
  jul run               Start a zero-config static file or reverse-proxy server
  jul serve             Start the server from a TOML config file (explicit form of bare jul)

Validate, format, and migrate config (local; does not contact an admin endpoint):
  jul check             Validate structure, runtime preflight, and static roots
  jul route-assert      Run offline routing assertions against an explicit candidate
  jul lint              Report validation errors, deprecations, and best-practice warnings
  jul fmt               Format config into canonical TOML (-w rewrites local file; --diff checks)
  jul posture           Evaluate the 7-area gateway security posture offline
  jul import nginx      Translate or assess an NGINX config tree [requires -tags importer]
  jul version-key init  Create a protected 32-byte key file for effective-version HMACs

Diagnose a problem and inspect binary capabilities:
  jul ask               Ask version-aware documentation questions [requires -tags askjul]
  jul doctor            Diagnose locally (--check-network adds runtime preflight and bind probes)
  jul support-bundle    Write a bounded, secret-safe local .tar.gz diagnostic archive
  jul healthcheck       Probe /healthz or /readyz on an admin listener (container/service probe)
  jul waf <subcmd>      Evaluate policies, build manifests, or verify assets [requires -tags waf]
  jul capabilities      Report compiled build features and the automation exit-code contract
  jul version           Print version, VCS commit, Go toolchain, and target platform
  jul completion        Print shell tab-completion script (bash, zsh, fish, powershell)
  jul help              Show this overview or detailed help for any command

Inspect or preview a running deployment (remote — requires admin endpoint; read-only):
  jul status            Show active/persisted config version, drift, reload state, and budget
  jul plan              Dry-run a candidate TOML against the live server (/api/v1/config/plan)
  jul diff              Compare a candidate TOML or history revision against active state
  jul patch             Preview or apply a sparse server-owned configuration batch
  jul propose           Review or export one bounded correction from a qualifying diagnosis
  jul export            Export the redacted structured configuration from the live server
  jul diagnostics       Fetch live remote status and capabilities (/api/v1)
  jul diagnose          Explain one request against the serving routes and access-log tail
  jul mcp               Expose bounded inspection and diagnosis over stdio [requires -tags mcp]
  jul cache inspect     Inspect cached HTTP resources without mutating cache state
  jul waf events        Query bounded runtime WAF events (/api/v1/waf/events; --url/--token-file)
  jul postcondition     Evaluate a sharing postcondition (/api/sharing/postcondition/evaluate)

Change a running deployment (remote /api/v1 — requires admin endpoint; mutates live state):
  jul apply             Validate and activate a candidate config live (or --adopt-external)
  jul patch             Apply reviewed sparse operations without replacing a whole TOML file
  jul stage             Validate and stage a candidate config for next restart (stage_restart)
  jul rollback          Preview and roll back active config to a prior history revision
  jul cache purge       Purge cached HTTP responses (pass --preview for a read-only dry run)

Remote connection flags (shared by remote commands except 'jul waf events'):
  --endpoint URL | --profile NAME | JUL_ENDPOINT   --token-file PATH|- | JUL_TOKEN_FILE
  --ca-file PATH   --client-cert PATH   --client-key PATH   --timeout 15s   --json   --verbose

Remote automation exit contract:
  0  successful live/read/ordinary operation
  1  validation/configuration failure
  2  usage/request error
  3  successful operation requiring restart/convergence
  4  successful degraded outcome
  5  conflict or uncertain state after failed restoration
  6  configuration-authority denial
  7  authentication/authorization/insecure-transport refusal
  8  connectivity/TLS/rate-limit failure
  9  server/capability/storage/operation-timeout/internal failure

Run 'jul help <command>' (for example 'jul help check' or 'jul help cache purge') for flags and examples.
`, productName, version)
}

func buildTagStatus(tag string, compiled bool) string {
	if compiled {
		return fmt.Sprintf("Requires build tag %q (-tags %s) — compiled in this binary.", tag, tag)
	}
	return fmt.Sprintf("Requires build tag %q (-tags %s) — NOT compiled in this binary (use the full release profile or rebuild with -tags %s).", tag, tag, tag)
}

var remoteCommonFlagNames = map[string]bool{
	"endpoint":    true,
	"profile":     true,
	"token-file":  true,
	"ca-file":     true,
	"client-cert": true,
	"client-key":  true,
	"timeout":     true,
	"json":        true,
	"verbose":     true,
}

type boolFlagValue interface {
	flag.Value
	IsBoolFlag() bool
}

func formatFlagSpec(f *flag.Flag) (spec, desc string) {
	prefix := "--"
	if len(f.Name) == 1 {
		prefix = "-"
	}
	argName, usage := flag.UnquoteUsage(f)
	if bf, ok := f.Value.(boolFlagValue); ok && bf.IsBoolFlag() {
		spec = prefix + f.Name
		usage += fmt.Sprintf(" (default: %s)", f.DefValue)
		return spec, usage
	}
	if argName == "" {
		argName = "value"
	}
	spec = fmt.Sprintf("%s%s <%s>", prefix, f.Name, argName)
	if f.DefValue != "" {
		usage += fmt.Sprintf(" (default: %s)", f.DefValue)
	}
	return spec, usage
}

type renderedFlagRow struct {
	spec string
	desc string
}

func writeFlagList(w io.Writer, heading string, flags []*flag.Flag, includeHelpRow bool) {
	if len(flags) == 0 && !includeHelpRow {
		return
	}
	rows := make([]renderedFlagRow, 0, len(flags)+1)
	maxSpec := 0
	for _, f := range flags {
		spec, desc := formatFlagSpec(f)
		if len(spec) > maxSpec {
			maxSpec = len(spec)
		}
		rows = append(rows, renderedFlagRow{spec: spec, desc: desc})
	}
	if includeHelpRow {
		const helpSpec = "-h, --help"
		if len(helpSpec) > maxSpec {
			maxSpec = len(helpSpec)
		}
		rows = append(rows, renderedFlagRow{spec: helpSpec, desc: "show help for this command and exit"})
	}
	if maxSpec > 30 {
		maxSpec = 30
	}
	fmt.Fprintf(w, "\n%s:\n", heading)
	for _, r := range rows {
		if len(r.spec) > maxSpec {
			fmt.Fprintf(w, "  %s\n  %s  %s\n", r.spec, strings.Repeat(" ", maxSpec), r.desc)
			continue
		}
		fmt.Fprintf(w, "  %-*s  %s\n", maxSpec, r.spec, r.desc)
	}
}

func renderHelpTopic(w io.Writer, key string) bool {
	topic, ok := lookupHelpTopic(key)
	if !ok {
		return false
	}
	fmt.Fprintf(w, "jul %s — %s\n", topic.Key, topic.Summary)
	fmt.Fprintf(w, "\nUsage:\n")
	for _, u := range topic.Usage {
		fmt.Fprintf(w, "  %s\n", u)
	}
	fmt.Fprintf(w, "\nExecution:\n  %s\n", topic.Scope)
	if topic.BuildProfile != nil {
		if note := topic.BuildProfile(buildcaps.Compiled()); note != "" {
			fmt.Fprintf(w, "\nBuild profile:\n  %s\n", note)
		}
	}
	if len(topic.Details) > 0 {
		fmt.Fprintln(w)
		for _, line := range topic.Details {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
	if len(topic.Subcommands) > 0 {
		maxName := 0
		for _, sub := range topic.Subcommands {
			if len(sub.Name) > maxName {
				maxName = len(sub.Name)
			}
		}
		fmt.Fprintf(w, "\nSubcommands:\n")
		for _, sub := range topic.Subcommands {
			fmt.Fprintf(w, "  %-*s  %s\n", maxName, sub.Name, sub.Summary)
		}
		fmt.Fprintf(w, "\nRun 'jul help %s <subcommand>' for subcommand flags and examples.\n", topic.Key)
	}
	if topic.FlagSet != nil {
		fs := topic.FlagSet()
		var cmdFlags, remoteFlags []*flag.Flag
		fs.VisitAll(func(f *flag.Flag) {
			if topic.RemoteCommon && remoteCommonFlagNames[f.Name] {
				remoteFlags = append(remoteFlags, f)
				return
			}
			cmdFlags = append(cmdFlags, f)
		})
		if topic.RemoteCommon {
			writeFlagList(w, "Command flags", cmdFlags, false)
			writeFlagList(w, "Remote connection flags", remoteFlags, true)
		} else {
			writeFlagList(w, "Flags", cmdFlags, true)
		}
	} else {
		writeFlagList(w, "Flags", nil, true)
	}
	if len(topic.Examples) > 0 {
		fmt.Fprintf(w, "\nExamples:\n")
		for _, ex := range topic.Examples {
			fmt.Fprintf(w, "  %s\n", ex)
		}
	}
	return true
}

func lookupHelpTopic(key string) (helpTopic, bool) {
	for _, t := range allHelpTopics() {
		if t.Key == key {
			return t, true
		}
	}
	return helpTopic{}, false
}

func allHelpTopics() []helpTopic {
	return []helpTopic{
		{
			Key:     "help",
			Summary: "show the CLI overview or focused help for a command",
			Usage: []string{
				"jul help",
				"jul help <command> [subcommand]",
			},
			Scope: "Local · read-only help output (never loads server.toml, credentials, or endpoints).",
			Details: []string{
				"'jul help' and 'jul --help' print the same command overview.",
				"'jul help <command>' and 'jul <command> --help' print the same command page (both --flag and -flag forms are accepted).",
			},
			Examples: []string{
				"jul help",
				"jul help check",
				"jul help cache purge",
				"jul help waf evaluate",
			},
		},
		{
			Key:     "run",
			Summary: "start a zero-config static file or reverse-proxy server",
			Usage: []string{
				"jul run --serve <dir> [--listen addr] [--effective-version-key-file path]",
				"jul run --proxy <target> [--listen addr] [--effective-version-key-file path]",
			},
			Scope: "Local · starts a foreground server process without reading a TOML config file (does not contact an admin endpoint).",
			Details: []string{
				"Exactly one of --serve or --proxy is required.",
				"Pass --listen 127.0.0.1:8080 to keep the zero-config listener local-only.",
				"--effective-version-key-file overrides JUL_EFFECTIVE_VERSION_KEY_FILE, which overrides the protected platform-default key.",
				"If no protected default key exists, an explicitly numeric loopback listener may use a process-only context; identifiers are incomparable across launches.",
				"Other listeners require a protected key. The published v2.3.1 binary also requires a key for jul run.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newRunFlagSet(); return fs },
			Examples: []string{
				"jul run --serve ./public --listen 127.0.0.1:8080",
				"jul run --proxy http://127.0.0.1:3000 --listen 127.0.0.1:8080",
			},
		},
		{
			Key:     "serve",
			Summary: "start the server from a TOML configuration file",
			Usage: []string{
				"jul serve [--config server.toml] [--effective-version-key-file path]",
				"jul [--config server.toml] [--effective-version-key-file path]",
			},
			Scope: "Local · starts the foreground server process (equivalent to bare 'jul'; does not contact a remote admin endpoint).",
			Details: []string{
				"Requires a protected effective-version key (provision once with 'jul version-key init', or restore an existing deployment's key).",
				"Exit codes: 0 clean shutdown, 1 configuration or startup error, 2 flag usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newServeFlagSet(); return fs },
			Examples: []string{
				"jul serve --config server.toml",
				"jul serve --config /etc/jul/server.toml --effective-version-key-file /etc/jul/version.key",
			},
		},
		{
			Key:     "check",
			Summary: "validate configuration structure, runtime preflight, and static roots",
			Usage: []string{
				"jul check [--config server.toml] [--json] [--quiet] [--skip-static-roots]",
			},
			Scope: "Local · validates configuration without starting the server or contacting an admin endpoint.",
			Details: []string{
				"Published versions such as v2.3.1 can create configured WAF audit files during preflight.",
				"Preflight resolves secret references. Review text and JSON diagnostics for sensitive values before sharing.",
				"Exit codes: 0 valid, 1 validation or runtime preflight failure, 2 flag usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newCheckFlagSet(); return fs },
			Examples: []string{
				"jul check --config server.toml",
				"jul check --config server.toml --json",
				"jul check --config candidate.toml --skip-static-roots",
			},
		},
		{
			Key:     "route-assert",
			Summary: "run checked-in route assertions against an explicit candidate",
			Usage:   []string{"jul route-assert --config candidate.toml --fixtures assertions.toml [--json]"},
			Scope:   "Local · no listener, upstream, admin endpoint, or secret resolution.",
			Details: []string{
				"Tests route selection and configured actions only. Specify listen in a fixture case when multiple HTTP listeners can accept the host.",
				"Exit codes: 0 all assertions pass, 1 assertion mismatch, 2 invalid input or indeterminate selection.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newRouteAssertFlagSet(); return fs },
			Examples: []string{
				"jul route-assert --config candidate.toml --fixtures assertions.toml --json",
			},
		},
		{
			Key:     "lint",
			Summary: "validate configuration and report deprecations and best-practice warnings",
			Usage: []string{
				"jul lint [--config server.toml] [--strict] [--json] [--quiet]",
			},
			Scope: "Local · read-only static analysis and managed-filesystem checks (does not contact an admin endpoint).",
			Details: []string{
				"Exit codes: 0 clean, 1 validation or error-severity finding, 2 flag usage error or warnings with --strict.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newLintFlagSet(); return fs },
			Examples: []string{
				"jul lint --config server.toml",
				"jul lint --config server.toml --strict --json",
			},
		},
		{
			Key:     "fmt",
			Summary: "format a configuration file into canonical TOML",
			Usage: []string{
				"jul fmt [--config server.toml] [-w | --diff]",
			},
			Scope: "Local · prints canonical TOML to stdout by default; -w atomically rewrites the local config file (does not contact an admin endpoint).",
			Details: []string{
				"Runs semantic validation before formatting so invalid configs are never persisted with -w.",
				"Comments and original whitespace are not preserved. Exit codes: 0 ok, 1 validation/IO error or --diff found changes, 2 usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newFmtFlagSet(); return fs },
			Examples: []string{
				"jul fmt --config server.toml --diff",
				"jul fmt --config server.toml -w",
			},
		},
		{
			Key:     "posture",
			Summary: "evaluate the 7-area gateway security posture for a local configuration",
			Usage: []string{
				"jul posture [--config server.toml] [--json] [--timeout 30s]",
			},
			Scope: "Local · read-only offline security posture evaluation (does not contact an admin endpoint).",
			Details: []string{
				"Redacts resolved secrets before rendering text or JSON findings.",
				"Exit codes: 0 no error-severity posture findings, 1 error-severity findings or invalid config, 2 usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newPostureFlagSet(); return fs },
			Examples: []string{
				"jul posture --config server.toml",
				"jul posture --config server.toml --json",
			},
		},
		{
			Key:     "import",
			Summary: "translate or assess foreign proxy configurations into Jul TOML",
			Usage: []string{
				"jul import nginx [flags] (<nginx.conf> | --input <nginx.conf>)",
			},
			Scope: "Local · reads local source configs; writes TOML/report files only when -o/--output or --report is given.",
			BuildProfile: func(f buildcaps.Flags) string {
				return buildTagStatus("importer", f.Importer)
			},
			Subcommands: []helpSubcommand{
				{Name: "nginx", Summary: "Translate an NGINX configuration or emit a migration assessment"},
			},
			Examples: []string{
				"jul import nginx --assess /etc/nginx/nginx.conf",
				"jul import nginx -o server.toml /etc/nginx/nginx.conf",
			},
		},
		{
			Key:     "import nginx",
			Summary: "translate an NGINX configuration into Jul TOML or assess migration fidelity",
			Usage: []string{
				"jul import nginx [-o server.toml] [--strict] (<nginx.conf> | --input <nginx.conf>)",
				"jul import nginx --assess [--follow-includes] [--root dir] (<nginx.conf> | --input <nginx.conf>)",
				"jul import nginx --json [--path-style relative|absolute] (<nginx.conf> | --input <nginx.conf>)",
			},
			Scope: "Local · prints generated TOML or assessment to stdout unless -o/--output or --report writes a local file (does not contact an admin endpoint).",
			BuildProfile: func(f buildcaps.Flags) string {
				return buildTagStatus("importer", f.Importer)
			},
			Details: []string{
				"Exit codes: 0 ok, 1 internal/missing-tag error, 2 usage, 3 blocking/strict findings, 4 NGINX parse error, 5 candidate validation error, 6 file I/O error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newImportNginxFlagSet(); return fs },
			Examples: []string{
				"jul import nginx --assess --follow-includes --root /etc/nginx /etc/nginx/nginx.conf",
				"jul import nginx -o server.toml --strict /etc/nginx/nginx.conf",
				"jul import nginx -o server.toml --report migration-report.json /etc/nginx/nginx.conf",
			},
		},
		{
			Key:     "version-key",
			Summary: "manage the protected key file used for HMAC-scoped effective configuration versions",
			Usage: []string{
				"jul version-key init [--file path]",
			},
			Scope: "Local · creates or verifies a local 0600 key file (does not contact an admin endpoint).",
			Subcommands: []helpSubcommand{
				{Name: "init", Summary: "Create or verify the 32-byte effective-version key file"},
			},
			Examples: []string{
				"jul version-key init",
				"jul version-key init --file /etc/jul/version.key",
			},
		},
		{
			Key:     "version-key init",
			Summary: "create or verify the protected 32-byte effective-version key file",
			Usage: []string{
				"jul version-key init [--file path]",
			},
			Scope: "Local · creates the key file with 0600 permissions if absent; preserves an existing valid key (does not contact an admin endpoint).",
			Details: []string{
				"Defaults to JUL_EFFECTIVE_VERSION_KEY_FILE when set; otherwise $XDG_STATE_HOME/jul/effective-version.key (~/.local/state/jul/effective-version.key) on Linux/Unix, or <UserConfigDir>/jul/effective-version.key on macOS and Windows.",
				"Back up this key file alongside server state so effective-version IDs stay stable across restarts.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newVersionKeyInitFlagSet(); return fs },
			Examples: []string{
				"jul version-key init",
				"jul version-key init --file /etc/jul/version.key",
			},
		},
		{
			Key:     "doctor",
			Summary: "diagnose configuration, build capabilities, and the local environment",
			Usage: []string{
				"jul doctor [--config server.toml] [--json] [--strict] [--check-network]",
			},
			Scope: "Local · diagnostics run without network checks by default. --check-network enables secret resolution, runtime preflight, and local bind probes.",
			Details: []string{
				"Published versions such as v2.3.1 can create configured WAF audit files during runtime preflight.",
				"Exit codes: 0 healthy, 1 failed checks, 2 usage error or warnings with --strict.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newDoctorFlagSet(); return fs },
			Examples: []string{
				"jul doctor --config server.toml",
				"jul doctor --config server.toml --check-network --strict",
				"jul doctor --config server.toml --json",
			},
		},
		{
			Key:     "support-bundle",
			Summary: "collect a bounded, redacted local diagnostic archive (.tar.gz)",
			Usage: []string{
				"jul support-bundle [--config server.toml] [--output bundle.tar.gz] [--include-logs] [--json]",
			},
			Scope: "Local · writes a secret-redacted .tar.gz archive on disk without contacting a remote control plane.",
			Details: []string{
				"Enforces strict artifact, uncompressed, and compressed byte ceilings.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newSupportBundleFlagSet(); return fs },
			Examples: []string{
				"jul support-bundle --config server.toml",
				"jul support-bundle --config server.toml --include-logs --output /tmp/jul-bundle.tar.gz",
			},
		},
		{
			Key:     "healthcheck",
			Summary: "probe /healthz or /readyz on a running Jul admin listener",
			Usage: []string{
				"jul healthcheck [--config server.toml | --addr 127.0.0.1:9090] [--ready] [--timeout 3s]",
				"jul healthcheck --url https://host:9090/readyz [--ca-file ca.pem] [--timeout 3s]",
			},
			Scope: "Network · read-only HTTP GET to /healthz or /readyz on an admin listener (does not mutate server state).",
			Details: []string{
				"--config and --addr select /healthz by default or /readyz with --ready; --url probes the exact URL given (ignoring --ready).",
				"Exit codes: 0 HTTP 2xx healthy, 1 unhealthy or unreachable, 2 invalid flags or missing admin address.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newHealthcheckFlagSet(); return fs },
			Examples: []string{
				"jul healthcheck --config server.toml",
				"jul healthcheck --addr 127.0.0.1:9090 --ready --quiet",
				"jul healthcheck --url https://jul-admin.internal:9090/readyz --ca-file /etc/jul/ca.pem",
			},
		},
		{
			Key:     "waf",
			Summary: "evaluate WAF policies, manage policy asset manifests, or query runtime WAF events",
			Usage: []string{
				"jul waf <evaluate|manifest|verify-assets|events> [flags]",
			},
			Scope: "Mixed · 'evaluate', 'manifest', and 'verify-assets' run locally; 'events' queries a running admin endpoint.",
			BuildProfile: func(f buildcaps.Flags) string {
				return "Local policy subcommands (evaluate, manifest, verify-assets): " + buildTagStatus("waf", f.WAF) + " Subcommand 'events' works in all CLI builds against a WAF-enabled server."
			},
			Subcommands: []helpSubcommand{
				{Name: "evaluate", Summary: "Evaluate a WAF policy offline against built-in or custom fixtures [requires -tags waf]"},
				{Name: "manifest", Summary: "Build a WAF policy and external-asset integrity manifest [requires -tags waf]"},
				{Name: "verify-assets", Summary: "Verify external WAF rule files against a saved manifest [requires -tags waf]"},
				{Name: "events", Summary: "Query recent runtime WAF events from an admin endpoint (GET /api/v1/waf/events)"},
			},
			Examples: []string{
				"jul waf evaluate --config server.toml",
				"jul waf manifest --config server.toml --out waf-manifest.json",
				"jul waf verify-assets --config server.toml --manifest waf-manifest.json",
				"jul waf events --url http://127.0.0.1:9090 --token-file /etc/jul/admin.token",
			},
		},
		{
			Key:     "waf evaluate",
			Summary: "evaluate a configured WAF policy offline against attack and benign fixtures",
			Usage: []string{
				"jul waf evaluate [--config server.toml] [--baseline prev.toml] [--fixtures pack.json] [--scope global|route_id] [--json]",
			},
			Scope: "Local · read-only offline Coraza/CRS policy evaluation (does not contact an admin endpoint or mutate live state).",
			BuildProfile: func(f buildcaps.Flags) string {
				return buildTagStatus("waf", f.WAF)
			},
			Details: []string{
				"Exit codes: 0 all fixture expectations passed, 1 failed expectations or config/build error, 2 usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newWAFEvaluateFlagSet(); return fs },
			Examples: []string{
				"jul waf evaluate --config server.toml",
				"jul waf evaluate --config candidate.toml --baseline current.toml --scope api-route --json",
			},
		},
		{
			Key:     "waf manifest",
			Summary: "build a manifest of effective WAF policy and external rule asset hashes",
			Usage: []string{
				"jul waf manifest [--config server.toml] [--scope global|route_id] [--out manifest.json] [--json]",
			},
			Scope: "Local · prints JSON manifest to stdout or writes atomically to --out (does not contact an admin endpoint).",
			BuildProfile: func(f buildcaps.Flags) string {
				return buildTagStatus("waf", f.WAF)
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newWAFManifestFlagSet(); return fs },
			Examples: []string{
				"jul waf manifest --config server.toml --out waf-manifest.json",
				"jul waf manifest --config server.toml --scope global --json",
			},
		},
		{
			Key:     "waf verify-assets",
			Summary: "verify external WAF rule/data files on disk against a saved policy manifest",
			Usage: []string{
				"jul waf verify-assets [--config server.toml] --manifest waf-manifest.json [--json]",
			},
			Scope: "Local · read-only integrity check of local WAF policy assets (does not contact an admin endpoint).",
			BuildProfile: func(f buildcaps.Flags) string {
				return buildTagStatus("waf", f.WAF)
			},
			Details: []string{
				"--manifest is required. Exit codes: 0 verified, 1 mismatch or error, 2 usage error.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newWAFVerifyAssetsFlagSet(); return fs },
			Examples: []string{
				"jul waf verify-assets --config server.toml --manifest waf-manifest.json",
				"jul waf verify-assets --config server.toml --manifest waf-manifest.json --json",
			},
		},
		{
			Key:     "waf events",
			Summary: "query bounded runtime WAF security events from a running admin endpoint",
			Usage: []string{
				"jul waf events [--url http://127.0.0.1:9090] [--token-file path] [--outcome interrupted_request] [--rule-id n] [--route-id id] [--limit 50] [--json]",
			},
			Scope: "Remote · read-only GET /api/v1/waf/events against an admin endpoint (does not mutate live state).",
			BuildProfile: func(f buildcaps.Flags) string {
				if f.WAF {
					return "CLI query works in all builds; target server requires -tags waf (compiled in this binary)."
				}
				return "CLI query works in all builds; target server requires -tags waf to record WAF events."
			},
			Details: []string{
				"Uses --url and --token-file / JUL_ADMIN_TOKEN (rather than --profile); prefer --token-file over --token so credentials stay off argv.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newWAFEventsFlagSet(); return fs },
			Examples: []string{
				"jul waf events --url http://127.0.0.1:9090 --token-file /etc/jul/admin.token",
				"jul waf events --url http://127.0.0.1:9090 --token-file /etc/jul/admin.token --outcome interrupted_request --limit 20 --json",
			},
		},
		{
			Key:     "ask",
			Summary: "ask version-aware documentation questions with optional, explicitly confirmed provider help",
			Usage: []string{
				"jul ask [--settings FILE] [--standalone] [QUESTION]",
			},
			Scope: "Local · uses the current binary's embedded documentation; contacts a provider only after an interactive per-request confirmation.",
			BuildProfile: func(flags buildcaps.Flags) string {
				if !flags.AskJul {
					return "This command requires a binary built with the askjul tag. Ordinary jul help, check, and capabilities remain available without it."
				}
				return "Provider help is optional. Without configured settings, Ask Jul returns local documentation guidance."
			},
			Details: []string{
				"With no question on a terminal, starts a short in-memory conversation. Ask a follow-up such as \"How do I validate that?\"; Jul carries a short reference to earlier turns. Use /new, /context, /finding clear, and /quit; carried context is editable and is never saved by Jul.",
				"A current Diagnose finding can be attached by `jul diagnose --ask`; use /finding clear to detach it or /new to clear the finding and conversation. The provider projection is categorical and is shown in every exact request review.",
				"Jul decides whether each question uses the earlier conversation and shows that decision on every turn. At a provider review, answer c to prepare the same question again with the opposite choice; the earlier review is withdrawn and needs no further action. After any other result, /include or /standalone asks that turn again with or without the earlier conversation.",
				"Use --standalone with QUESTION, or a question piped on standard input, to look it up as written instead of being asked which earlier question it follows. It sends no earlier turns; if the documentation has nothing on it, Jul says so. In a session, use /standalone instead.",
				"Ctrl+C during a request cancels only that request and keeps the conversation; Ctrl+C at the prompt ends the session.",
				"With QUESTION, runs once. Non-interactive use reads local guidance only and never sends a provider request.",
				"Use --settings FILE to select a private operator-local settings file. Each provider request shows the destination, exact question, carried context, optional bounded finding categories, build, and excerpts before confirmation.",
				"Ask Jul itself never reads deployment configuration, logs, support bundles, or clipboard contents, and never executes model output. An explicit Diagnose handoff may include only allowlisted categorical finding data.",
				"First-time guide for the CLI and Console: docs/ask-jul.md.",
			},
			Examples: []string{
				"jul ask",
				"jul ask \"How do I start and validate a first reverse proxy?\"",
				"jul ask --settings ~/.config/jul/ask-jul.toml",
				"jul ask --standalone \"Does it support TLS?\"",
			},
		},
		{
			Key:     "mcp",
			Summary: "serve local Jul documentation or connected read-only operations over stdio",
			Usage: []string{
				"jul mcp --docs-only",
				"jul mcp (--profile NAME | --endpoint URL) [--token-file FILE] [--allow-diagnose]",
			},
			Scope: "Local documentation, or one connected Jul admin target · stdio is reserved for MCP.",
			BuildProfile: func(flags buildcaps.Flags) string {
				if !flags.MCP {
					return "This command requires a binary built with the mcp tag."
				}
				return "The documentation catalog is local and offline; connected tools read the configured target."
			},
			Details: []string{
				"Use --docs-only for local documentation search, resources and curated prompts without a profile or credentials. Do not combine it with connection flags.",
				"Connected mode exposes status and capabilities by default. --allow-diagnose grants the connected host access to bounded native route and cache findings.",
				"Use a dedicated read-only role and a token file or mTLS credentials. The selected profile or explicit flags own the connection.",
				"For a team HTTPS endpoint, configure [mcp] in the running Jul server instead.",
				"See docs/mcp.md for client setup and the data shared with the host.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _, _ := newMCPFlagSet(); return fs },
			Examples: []string{
				"jul mcp --docs-only",
				"jul mcp --profile dev",
				"jul mcp --profile dev --allow-diagnose",
			},
		},
		{
			Key:     "capabilities",
			Summary: "report compiled optional build features and the CLI exit-code contract",
			Usage: []string{
				"jul capabilities [--json]",
			},
			Scope: "Local · inspects only the running binary (never loads server.toml or contacts an endpoint).",
			Details: []string{
				"Emits JSON automatically when stdout is not a TTY, or explicitly with --json.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newCapabilitiesFlagSet(); return fs },
			Examples: []string{
				"jul capabilities",
				"jul capabilities --json",
			},
		},
		{
			Key:     "version",
			Summary: "print product version, VCS commit, Go toolchain, and platform metadata",
			Usage: []string{
				"jul version [--json]",
			},
			Scope:   "Local · inspects only embedded build metadata (never loads server.toml or contacts an endpoint).",
			FlagSet: func() *flag.FlagSet { fs, _ := newVersionFlagSet(); return fs },
			Examples: []string{
				"jul version",
				"jul version --json",
			},
		},
		{
			Key:     "completion",
			Summary: "print a shell tab-completion script",
			Usage: []string{
				"jul completion <bash|zsh|fish|powershell>",
			},
			Scope:   "Local · writes completion script text to stdout (never loads server.toml or contacts an endpoint).",
			FlagSet: newCompletionFlagSet,
			Examples: []string{
				"source <(jul completion bash)",
				"source <(jul completion zsh)",
				"jul completion fish > ~/.config/fish/completions/jul.fish",
				"jul completion powershell | Out-String | Invoke-Expression",
			},
		},
		{
			Key:     "status",
			Summary: "inspect remote configuration authority, active version, drift, and inspection budget",
			Usage: []string{
				"jul status [--endpoint <url> | --profile <name>] [--apply-id id] [--token-file path] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · read-only (does not change a running deployment).",
			RemoteCommon: true,
			Details: []string{
				"Endpoint resolves from --endpoint, --profile, or JUL_ENDPOINT.",
				"Without --apply-id, queries GET /api/v1/status. With --apply-id, inspects one transaction via GET /api/v1/config/applies/{id}.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteStatusFlagSet(); return fs },
			Examples: []string{
				"jul status --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token",
				"jul status --profile prod --apply-id ap_01JXYZ --json",
			},
		},
		{
			Key:     "plan",
			Summary: "dry-run a candidate TOML against a live server without applying it",
			Usage: []string{
				"jul plan [--endpoint <url> | --profile <name>] --config <candidate.toml|-> [--base-version v] [--token-file path] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · read-only dry run (does not mutate live or staged config).",
			RemoteCommon: true,
			Details: []string{
				"Submits candidate TOML to POST /api/v1/config/plan for server-authoritative validation, lifecycle classification, and diff preview.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemotePlanFlagSet(); return fs },
			Examples: []string{
				"jul plan --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --config candidate.toml",
				"jul plan --profile prod --config candidate.toml --json",
			},
		},
		{
			Key:     "diff",
			Summary: "compare a candidate TOML or historical revision against the live server configuration",
			Usage: []string{
				"jul diff [--endpoint <url> | --profile <name>] --config <candidate.toml|-> [--base-version v] [--json]",
				"jul diff [--endpoint <url> | --profile <name>] --history-id <id> [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · read-only (does not mutate live state).",
			RemoteCommon: true,
			Details: []string{
				"Provide exactly one of --config (candidate diff) or --history-id (historical revision diff).",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteDiffFlagSet(); return fs },
			Examples: []string{
				"jul diff --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --config candidate.toml",
				"jul diff --profile prod --history-id hist_01JXYZ --json",
			},
		},
		{
			Key:     "export",
			Summary: "export the redacted structured configuration source from a running server",
			Usage: []string{
				"jul export [--endpoint <url> | --profile <name>] [--token-file path] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · read-only (secrets are redacted by the server).",
			RemoteCommon: true,
			Details: []string{
				"The export is the configuration source (saved configuration when managed, the configuration file when file-owned), not the serving generation.",
				"Its provenance object names the source; when serving_base_version differs from source_version, the exported configuration is not live yet.",
			},
			FlagSet: func() *flag.FlagSet { fs, _ := newRemoteExportFlagSet(); return fs },
			Examples: []string{
				"jul export --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token",
				"jul export --profile prod --json",
			},
		},
		{
			Key:     "diagnostics",
			Summary: "fetch live remote control-plane status and compiled capabilities",
			Usage: []string{
				"jul diagnostics [--endpoint <url> | --profile <name>] [--token-file path] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · read-only (for local host checks, use 'jul doctor' or 'jul support-bundle').",
			RemoteCommon: true,
			FlagSet:      func() *flag.FlagSet { fs, _ := newRemoteDiagnosticsFlagSet(); return fs },
			Examples: []string{
				"jul diagnostics --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token",
				"jul diagnostics --profile prod --json",
			},
		},
		{
			Key:     "diagnose",
			Summary: "explain a serving route, affected scope, cache, upstream pool, traffic refusal, WAF event, or exact reload receipt",
			Usage: []string{
				"jul diagnose [--endpoint <url> | --profile <name>] --host <host[:port]> --path <path> [--question route|cache] [--method GET] [--scheme http|https] [--listen addr] [--request-id id] [--intended-target target] [--ask [--ask-settings FILE]] [--json]",
				"jul diagnose --question upstream --pool NAME [--pool-scheme http|https] [--request-id id --host HOST --path PATH] [--json]",
				"jul diagnose --question traffic --host HOST --path PATH --request-id ID [--method METHOD] [--scheme http|https] [--listen ADDR] [--json]",
				"jul diagnose --question waf (--event-id ID | --request-id HINT | --trace-id HINT) [--json]",
				"jul diagnose --question waf_verify --waf-verification-file FILE [--json]",
				"jul diagnose --question reload --apply-id ID [--target-version VERSION] [--target-boot BOOT_ID] [--json]",
				"jul diagnose --question tls --listen LISTEN --sni NAME [--tls-check] [--json]",
				"jul diagnose --question grpc --host HOST --path PATH --request-id ID [--json]",
				"jul diagnose --question grpc_stream [--route-id ID] [--pool NAME [--pool-scheme http|https]] [--listen ADDR] [--stream-ref REF] [--json]",
				"jul diagnose --question stream [--transport tcp|udp] [--listen ADDR] [--route-id ID] [--pool NAME] [--json]",
				"jul diagnose --question triage [--route-id ID | --pool NAME [--pool-scheme http|https] | --listen ADDR] [--window-seconds N] [--json]",
				"jul diagnose --question auth --route-id ID [--target-version V --target-boot ID] [--json]",
				"jul diagnose --question pressure [--target-version V --target-boot ID] [--json]",
				"jul diagnose --question admission --listen ADDR [--target-version V --target-boot ID] [--json]",
				"jul diagnose --question http3 [--host NAME] [--listen ADDR] [--target-version V --target-boot ID] [--json]",
				"jul diagnose --question discovery --pool NAME [--pool-scheme http|https] [--target-version V --target-boot ID] [--json]",
				"Use --scheme https when the diagnosed request arrived over TLS; the default is http.",
			},
			Scope:        "Remote (/api/v1/diagnose) · requires status:read. Request evidence needs observability:read and cache decisions need cache:inspect. Only --tls-check opens a connection and requires diagnose:tls-check.",
			RemoteCommon: true,
			Details: []string{
				"Simulates the request against the serving snapshot (never the file on disk) and correlates one --request-id with the bounded access-log tail (512 records, 1 MiB, 2 s, one diagnosis per principal).",
				"The finding (jul.diagnosis.v1) keeps the simulated route, the observed status and upstream_reason, each upstream attempt the access record holds (in order), the upstream that responded, attribution and the conclusion separate. A Jul-generated error names no responder. Truncated, masked or older records leave attribution unknown or unattributed.",
				"Pass --sent-under-version and --sent-under-boot from 'jul status' taken before sending the request; a later reload or restart then makes the reference stale instead of misattributed.",
				"Without observability:read the simulation is still shown and the finding is evidence.permission_denied. ask:use grants no evidence.",
				"Every unknown route finding names a next check that needs only status:read or observability:read.",
				"--question cache shows whether the serving configuration lets the cache handle the request, then reads the cache's own sampled decisions for that host and path (cache:inspect; [cache].decision_samples, kept 60 s). With --request-id, only a decision the cache made for that request ID, method and listener decides, and a decision for no such request leaves the outcome unknown with the samples as path context; without it, the newest decision for the method, listener and path is likely, not certain, to be the request's. --intended-target applies to the route question only and is refused with --question cache. Walkthrough: docs/cache.md#diagnose-a-cache-outcome.",
				"--ask prints the finding and opens an interactive Ask Jul session (requires the askjul build tag); only the finding schema, allowlisted code, conclusion, freshness and up to eight categorical evidence entries can be included in a provider review. The free-form finding and request details stay local. Every send still requires exact review and confirmation. --ask-settings FILE selects the private operator settings file; --ask cannot be combined with --json.",
				"Upstream, traffic and WAF findings are native-only. The pool uses status:read; exact request observations and WAF events use observability:read. WAF requires a waf server build and only its Jul-issued event ID can establish an outcome.",
				"The reload question reads one exact managed-apply ledger receipt and independently checks the current serving identity. It never substitutes the global latest apply; pending and saved_not_live remain provisional, and a differing serving fingerprint is historical. Requires status:read and does not support --ask.",
				"The triage question reads recent completed HTTP traffic without a request ID or access records. Use one selector or omit it for node scope. Choose 5 to 60 seconds in increments of five (default 10). Sampled impact needs observability:read; current pool pressure needs status:read. Triage sends no traffic and does not support --ask.",
				"The auth question reads recent decisions from an installed route's CIDR, Basic, JWT or forward-auth checks. It needs status:read and observability:read, but no request ID or access log. It sends no traffic and does not support --ask.",
				"The grpc_stream and stream questions discover native serving scopes and read bounded, logs-off lifecycle evidence. Omit selectors for discovery; use Jul-Stream-Reference for one retained native gRPC call. L4 has no exact reference. Both require status:read and observability:read and never send traffic.",
				"Pressure reads process capacity and the inspection governor. Admission reads separate TCP and QUIC connection-cap waits, not refusals or HTTP request outcomes. Both need status:read and observability:read. Neither sends traffic or supports --ask.",
				"Without --ask, exits 0 whenever a finding is produced, whatever its code, and 130 when cancelled first. With --ask, the subsequent Ask Jul session uses its own exit codes; the finding was already printed. Walkthrough: docs/ask-jul.md#diagnose-a-request.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteDiagnoseFlagSet(); return fs },
			Examples: []string{
				"jul diagnose --profile lab --host 127.0.0.1:18081 --path /api/ --request-id diag-s1 --intended-target http://127.0.0.1:18083",
				"jul diagnose --profile lab --host 127.0.0.1:18081 --path /api/ --ask --ask-settings ~/.config/jul/ask-jul.toml",
				"jul diagnose --profile lab --host 127.0.0.1:18081 --path /api/ --json",
				"jul diagnose --profile lab --question cache --host 127.0.0.1:18081 --path /api/",
			},
		},
		{
			Key:     "postcondition",
			Summary: "evaluate a sharing postcondition artifact against the live server",
			Usage: []string{
				"jul postcondition [--endpoint <url> | --profile <name>] --file <postcondition.json|plan.json|-> [--token-file path] [--json]",
			},
			Scope:        "Remote (/api/sharing/postcondition/evaluate) · requires admin endpoint · read-only.",
			RemoteCommon: true,
			Details: []string{
				"Accepts either a standalone postcondition JSON object or 'jul plan --json' output containing .sharing.postcondition.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemotePostconditionFlagSet(); return fs },
			Examples: []string{
				"jul postcondition --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --file plan.json",
				"jul postcondition --profile prod --file postcondition.json --json",
			},
		},
		{
			Key:     "propose",
			Summary: "review or export one bounded correction from a qualifying diagnosis",
			Usage: []string{
				"jul propose [--endpoint <url> | --profile <name>] --diagnosis-file <finding.json> [--recipe <name> --owner-reference <reference>] [--json]",
				"jul propose --diagnosis-file <finding.json> --review-file <review.json> (--export | --native-review) [--json]",
			},
			Scope:        "Remote (/api/v1/diagnose/proposal) · read-only; requires status:read, observability:read, config:write and config:raw.",
			RemoteCommon: true,
			Details: []string{
				"Omit --recipe for the existing fixed S1 route-removal pilot. Selective recipes are route_target (--pool), http_health_path (--member and --readiness-path), and route_rate_limit (--rate).",
				"Save and inspect the native assessment with --json, then use --export --review-file. Jul revalidates the finding, evidence, principal, authority and source. Review and export never write, apply, stage or reload configuration.",
				"A route_target export is a non-executable sharing-review intent. Use --native-review to revalidate it at handoff; it cannot acknowledge the warning or authorize apply.",
				"Use 'jul diagnose --json' to create the input file. Walkthrough: docs/ask-jul.md#review-a-selective-correction.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteProposalFlagSet(); return fs },
			Examples: []string{
				"jul diagnose --profile lab --host 127.0.0.1:18081 --path /api/ --request-id diag-s1 --intended-target http://127.0.0.1:18083 --json > finding.json",
				"jul propose --profile lab --diagnosis-file finding.json --json > review.json",
				"jul propose --profile lab --diagnosis-file finding.json --export --review-file review.json",
			},
		},
		{
			Key:     "patch",
			Summary: "preview or apply a sparse, server-validated configuration patch batch",
			Usage: []string{
				"jul patch [--endpoint <url> | --profile <name>] --ops <operations.json|-> --base-version <ver> [--json]",
				"jul patch [--endpoint <url> | --profile <name>] --ops <operations.json|-> --base-version <ver> --apply [--mode hot|stage_restart] [--idempotency-key key] [--json]",
			},
			Scope:        "Remote (/api/v1) · preview is read-only; --apply mutates the managed configuration and polls for its terminal result.",
			RemoteCommon: true,
			Details: []string{
				"--ops is a non-empty JSON array of sparse versioned operations. The server validates the complete candidate and reports lifecycle, diff, and affected routes.",
				"Without --apply, submits POST /api/v1/config/patch. With --apply, submits POST /api/v1/config/patch/apply and polls the apply result.",
				"Pass the same --cache-cutover=retain|invalidate to preview and hot apply to review the intended one-change cache behavior.",
				"Always preview against the displayed base_version before applying. File-owned authority does not permit this managed mutation; edit the source TOML and reload instead.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemotePatchFlagSet(); return fs },
			Examples: []string{
				"jul patch --profile prod --ops pools.json --base-version ver_01JXYZ --json",
				"jul patch --profile prod --ops pools.json --base-version ver_01JXYZ --apply --mode hot --idempotency-key pool-edit-20260420",
			},
		},
		{
			Key:     "apply",
			Summary: "validate and activate a candidate configuration live on a running server",
			Usage: []string{
				"jul apply [--endpoint <url> | --profile <name>] --config <candidate.toml|-> --base-version <ver> [--idempotency-key key] [--json]",
				"jul apply [--endpoint <url> | --profile <name>] --adopt-external [--base-version ver] [--adopt-mode hot|stage_restart] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · MUTATES RUNNING DEPLOYMENT (hot-applies and persists config).",
			RemoteCommon: true,
			Details: []string{
				"--base-version is required for candidate apply (discover via 'jul status' or 'jul plan') to prevent lost updates.",
				"Run 'jul plan' first to preview lifecycle and diff without mutating the deployment.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteMutationFlagSet("apply"); return fs },
			Examples: []string{
				"jul apply --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --config candidate.toml --base-version ver_01JXYZ",
				"jul apply --profile prod --config candidate.toml --base-version ver_01JXYZ --idempotency-key deploy-20260420 --json",
				"jul apply --profile prod --adopt-external --adopt-mode hot",
			},
		},
		{
			Key:     "stage",
			Summary: "validate and persist a candidate configuration for activation on next restart",
			Usage: []string{
				"jul stage [--endpoint <url> | --profile <name>] --config <candidate.toml|-> --base-version <ver> [--idempotency-key key] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · MUTATES PERSISTED DEPLOYMENT CONFIG (serves after restart; exits 3, or 4 if degraded).",
			RemoteCommon: true,
			Details: []string{
				"Used when listener, TLS, or process-lifetime changes require restart convergence instead of hot reload.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteMutationFlagSet("stage"); return fs },
			Examples: []string{
				"jul stage --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --config candidate.toml --base-version ver_01JXYZ",
				"jul stage --profile prod --config candidate.toml --base-version ver_01JXYZ --idempotency-key stage-20260420 --json",
			},
		},
		{
			Key:     "rollback",
			Summary: "preview and roll back a running server to a previous configuration history revision",
			Usage: []string{
				"jul rollback [--endpoint <url> | --profile <name>] --history-id <id> [--base-version ver] [--diagnosis-serving-version <ev1-version> --diagnosis-boot-id <id> --diagnosis-generation <n>] [--idempotency-key key] [--json]",
			},
			Scope:        "Remote (/api/v1) · requires admin endpoint · MUTATES RUNNING DEPLOYMENT.",
			RemoteCommon: true,
			Details: []string{
				"Fetches the history diff preview first, verifies --base-version when provided, and polls until terminal state.",
				"Diagnosis-bound rollback requires all three --diagnosis-* flags and --base-version; the review binds the managed serving target and generation to preview and submission.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteRollbackFlagSet(); return fs },
			Examples: []string{
				"jul rollback --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --history-id hist_01JXYZ",
				"jul rollback --profile prod --history-id hist_01JXYZ --idempotency-key rb-20260420 --json",
				"jul rollback --profile prod --history-id hist_01JXYZ --base-version sha256:REVIEWED --diagnosis-serving-version ev1:REVIEWED --diagnosis-boot-id boot-123 --diagnosis-generation 42 --json",
			},
		},
		{
			Key:     "cache",
			Summary: "inspect or purge entries in a running server's HTTP response cache",
			Usage: []string{
				"jul cache inspect [--endpoint <url> | --profile <name>] [selector flags] [--json]",
				"jul cache purge [--endpoint <url> | --profile <name>] [selector flags] [--preview] [--confirm-broad] [--json]",
			},
			Scope: "Remote (/api/v1) · requires admin endpoint · 'cache inspect' and 'cache purge --preview' are read-only; 'cache purge' mutates live cache state.",
			Subcommands: []helpSubcommand{
				{Name: "inspect", Summary: "List cached resources matching a host, URL, prefix, glob, tag, or route (read-only)"},
				{Name: "purge", Summary: "Preview (--preview) or invalidate cached HTTP responses on a live node"},
			},
			Examples: []string{
				"jul cache inspect --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --host example.com --prefix /assets/",
				"jul cache purge --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --url https://example.com/index.html --preview",
				"jul cache purge --profile prod --host example.com --tag release-42",
			},
		},
		{
			Key:     "cache inspect",
			Summary: "inspect cached HTTP resources on a running server without mutating cache state",
			Usage: []string{
				"jul cache inspect [--endpoint <url> | --profile <name>] (--url u | --key k | --host h [--uri u | --prefix p | --glob g | --tag t] | --route-id id) [--route-id id] [--cursor c] [--page-size 50] [--json]",
			},
			Scope:        "Remote (/api/v1/cache/inspect) · requires admin endpoint · read-only (query string values are redacted).",
			RemoteCommon: true,
			FlagSet:      func() *flag.FlagSet { fs, _, _ := newRemoteCacheInspectFlagSet(); return fs },
			Examples: []string{
				"jul cache inspect --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --host example.com",
				"jul cache inspect --profile prod --host example.com --prefix /static/ --page-size 25 --json",
			},
		},
		{
			Key:     "cache purge",
			Summary: "preview or execute scoped HTTP response-cache invalidation on a running server",
			Usage: []string{
				"jul cache purge [--endpoint <url> | --profile <name>] (--url u | --host h [--uri u | --prefix p | --glob g | --tag t] | --route-id id | --key k | --all) [--route-id id] [--preview] [--confirm-broad] [--json]",
				"jul cache purge [--endpoint <url> | --profile <name>] --operation-id <op_id> [--json]",
			},
			Scope:        "Remote (/api/v1/cache/purge) · requires admin endpoint · MUTATES LIVE CACHE unless --preview or --operation-id is used.",
			RemoteCommon: true,
			Details: []string{
				"Use --preview first to count matched entries and obtain a --preview-token without evicting cached responses.",
				"--route-id alone resolves to a broad host-level purge for the route's host; combine with --host and --prefix/--glob/--tag to narrow scope, and always verify with --preview first.",
				"Broad purges (host, route-only host resolution, all, truncated scans, or >= 100 matched resources) require --confirm-broad.",
			},
			FlagSet: func() *flag.FlagSet { fs, _, _ := newRemoteCachePurgeFlagSet("cache purge"); return fs },
			Examples: []string{
				"jul cache purge --endpoint http://127.0.0.1:9090 --token-file /etc/jul/admin.token --url https://example.com/app.js --preview",
				"jul cache purge --profile prod --url https://example.com/app.js --idempotency-key purge-appjs-1",
				"jul cache purge --profile prod --host example.com --prefix /docs/ --confirm-broad --json",
			},
		},
	}
}
