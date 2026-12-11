// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Command jul is an NGINX-inspired HTTP edge server configured via TOML.
//
// The composition root (handler factory, per-reload handler tree, process-
// lifetime subsystem init, preflight gate, admin wiring) lives in
// internal/app so it can be unit-tested without a full process boot.
// See docs/architecture.md#composition-root-helpers and ADR-0007.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"jul/internal/app"
	"jul/internal/buildmeta"
	"jul/internal/config"
	"jul/internal/signals"
)

// version is overridable at build time through the shared build metadata.
var version = buildmeta.Version

// productName is the commercial product name shown to users.
const productName = "Jul.IA"

func main() {
	if handled, code := runAskJulHelper(os.Args[1:]); handled {
		os.Exit(code)
	}
	// When launched by the Windows Service Control Manager, run under the
	// service protocol; otherwise fall through to normal foreground execution.
	if handled, code := runService(); handled {
		os.Exit(code)
	}
	os.Exit(run())
}

func run() int {
	if handled, code := runAskJulHelper(os.Args[1:]); handled {
		return code
	}
	if len(os.Args) > 1 && os.Args[1] == "help" {
		return cmdHelp(os.Args[2:])
	}
	// AUTO-04 remote automation commands are isolated behind their own dispatch
	// seam. They are additive and never fall through into the local file-based
	// command/legacy flag paths.
	if handled, code := dispatchRemoteSubcommand(os.Args[1:]); handled {
		return code
	}
	// Local diagnostics are kept in a separate dispatch seam so doctor and
	// support-bundle remain local even though `jul diagnostics` is remote.
	if handled, code := dispatchDiagnosticsSubcommand(os.Args[1:]); handled {
		return code
	}
	// Subcommands (lint/fmt/run) are additive; when none matches we fall back to
	// the original flag-based behavior so existing invocations are unchanged.
	if handled, code := dispatchSubcommand(os.Args[1:]); handled {
		return code
	}

	var (
		configPath     string
		versionKeyPath string
		checkOnly      bool
		showVersion    bool
	)
	flag.Usage = remoteExtendedUsage
	srvFS := flag.NewFlagSet("jul", flag.ContinueOnError)
	var parseErr bytes.Buffer
	srvFS.SetOutput(&parseErr)
	srvFS.Usage = func() {}
	srvFS.StringVar(&configPath, "config", "server.toml", "path to the TOML configuration file")
	srvFS.StringVar(&versionKeyPath, "effective-version-key-file", "", "startup protected effective-version key file")
	srvFS.BoolVar(&checkOnly, "check", false, "validate the configuration and exit")
	srvFS.BoolVar(&showVersion, "version", false, "print version and exit")
	if helpReq, helpErr := scanArgsForHelp(srvFS, os.Args[1:]); helpErr != nil {
		fmt.Fprintln(stderr, helpErr)
		fmt.Fprintln(stderr, "Run 'jul help' for usage.")
		return 2
	} else if helpReq {
		writeOverviewHelp(stdout)
		return 0
	}
	if err := srvFS.Parse(os.Args[1:]); err != nil {
		msg := strings.TrimSpace(parseErr.String())
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintln(stderr, msg)
		fmt.Fprintln(stderr, "Run 'jul help' for usage.")
		return 2
	}
	if !showVersion && srvFS.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unknown command %q\nRun 'jul help' to list available commands.\n", srvFS.Arg(0))
		return 2
	}

	if showVersion {
		// Legacy flag: prefer `jul version` (see usage).
		fmt.Fprintln(os.Stderr, "Deprecation notice: `jul --version` is kept for compatibility; prefer `jul version`.")
		fmt.Printf("%s %s\n", productName, version)
		return 0
	}

	src := config.NewTOMLSource(configPath)
	cfg, err := src.Load()
	if err != nil {
		// A missing config file on a bare `jul` is the most common first-run
		// stumble; point the operator at zero-config mode and the docs instead of
		// only surfacing a raw open error.
		if _, statErr := os.Stat(configPath); os.IsNotExist(statErr) {
			fmt.Fprintf(os.Stderr, "error: no configuration file at %q\n\n", configPath)
			fmt.Fprintln(os.Stderr, "Start without a config file using zero-config mode:")
			fmt.Fprintln(os.Stderr, "  jul run --serve . --listen 127.0.0.1:8080")
			fmt.Fprintln(os.Stderr, "  jul run --proxy 127.0.0.1:3000 --listen 127.0.0.1:8080")
			fmt.Fprintln(os.Stderr, "\nOr create a server.toml and run `jul`. See `jul --help` and docs/getting-started.md.")
			return 1
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	preflightCtx, stopPreflight := preflightContext()
	targetCfg := cfg
	var redaction config.StateAlias
	if !config.IsResolved(cfg) {
		var resolveErr error
		targetCfg, redaction, _, resolveErr = config.ResolveContext(preflightCtx, cfg)
		if resolveErr != nil {
			stopPreflight()
			fmt.Fprintf(os.Stderr, "invalid configuration in %s:\n%v\n", src.Name(), resolveErr)
			return 1
		}
	}
	if err := config.RedactError(redaction, app.ValidateRuntimeConfig(preflightCtx, targetCfg)); err != nil {
		stopPreflight()
		fmt.Fprintf(os.Stderr, "invalid configuration in %s:\n%v\n", src.Name(), err)
		return 1
	}
	if checkOnly {
		defer stopPreflight()
		// Legacy flag: prefer `jul check` (see usage).
		fmt.Fprintln(os.Stderr, "Deprecation notice: `jul --check` is kept for compatibility; prefer `jul check`.")
		budgetWarning, err := app.CheckInspectionBudget(preflightCtx, targetCfg)
		budgetWarning = config.RedactError(redaction, budgetWarning)
		if err = config.RedactError(redaction, err); err != nil {
			fmt.Fprintf(os.Stderr, "invalid configuration in %s:\n%v\n", src.Name(), err)
			return 1
		}
		if budgetWarning != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", budgetWarning)
		}
		if err := config.RedactError(redaction, checkStaticRoots(targetCfg, false)); err != nil {
			fmt.Fprintf(os.Stderr, "resource check: %v\n", err)
			return 1
		}
		fmt.Printf("configuration %s is valid\n", src.Name())
		return 0
	}
	stopPreflight()

	ctx, reloadSig, stop := signals.Listen(context.Background())
	defer stop()
	return app.Serve(ctx, reloadSig, src, cfg, productName, version, app.WithEffectiveVersionKeyFile(versionKeyPath))
}
