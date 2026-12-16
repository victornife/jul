// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"jul/internal/buildcaps"
	"jul/internal/diagnostics"
	"jul/internal/doctor"
	"jul/internal/supportbundle"
)

func dispatchDiagnosticsSubcommand(args []string) (handled bool, code int) {
	if len(args) == 0 {
		return false, 0
	}
	switch args[0] {
	case "doctor":
		return true, cmdDoctor(args[1:])
	case "support-bundle":
		return true, cmdSupportBundle(args[1:])
	case "waf":
		return true, cmdWAF(args[1:])
	case "posture":
		return true, cmdPosture(args[1:])
	default:
		return false, 0
	}
}

func extendedUsage() {
	writeOverviewHelp(stderr)
}

type doctorFlags struct {
	configPath      string
	jsonOutput      bool
	strict          bool
	checkNetwork    bool
	totalTimeout    time.Duration
	perCheckTimeout time.Duration
}

func newDoctorFlagSet() (*flag.FlagSet, *doctorFlags) {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	opts := &doctorFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.BoolVar(&opts.jsonOutput, "json", false, "emit the versioned report as JSON")
	fs.BoolVar(&opts.strict, "strict", false, "exit 2 when warning results are present")
	fs.BoolVar(&opts.checkNetwork, "check-network", false, "enable bounded secret-resolution, runtime preflight and local bind probes")
	fs.DurationVar(&opts.totalTimeout, "timeout", 20*time.Second, "total diagnostic timeout")
	fs.DurationVar(&opts.perCheckTimeout, "per-check-timeout", 5*time.Second, "timeout for each diagnostic check")
	return fs, opts
}

func cmdDoctor(args []string) int {
	fs, opts := newDoctorFlagSet()
	if code, ok := parseCommandFlags(fs, "doctor", args); !ok {
		return code
	}
	configPath := &opts.configPath
	jsonOutput := &opts.jsonOutput
	strict := &opts.strict
	checkNetwork := &opts.checkNetwork
	totalTimeout := &opts.totalTimeout
	perCheckTimeout := &opts.perCheckTimeout
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: jul doctor [-config f] [-json] [-strict] [-check-network]")
		return 2
	}
	if *totalTimeout <= 0 || *perCheckTimeout <= 0 {
		fmt.Fprintln(stderr, "error: diagnostic timeouts must be greater than zero")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	metadata := collectBuildMetadata()
	capabilities := diagnosticCapabilities()
	report := doctor.Run(ctx, doctor.Options{
		ConfigPath:      *configPath,
		CheckNetwork:    *checkNetwork,
		TotalTimeout:    *totalTimeout,
		PerCheckTimeout: *perCheckTimeout,
		Product:         metadata.Product,
		Version:         metadata.Version,
		Commit:          metadata.Commit,
		BuildProfile:    diagnosticBuildProfile(capabilities),
		Capabilities:    capabilities,
	})
	var err error
	if *jsonOutput {
		err = doctor.WriteJSON(stdout, report)
	} else {
		err = doctor.RenderText(stdout, report)
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: write doctor output: %v\n", err)
		return 1
	}
	return doctor.ExitCode(report, *strict)
}

type supportBundleFlags struct {
	configPath           string
	output               string
	jsonOutput           bool
	checkNetwork         bool
	includeLogs          bool
	logTailBytes         int64
	totalTimeout         time.Duration
	perCollectorTimeout  time.Duration
	maxArtifactBytes     int64
	maxUncompressedBytes int64
	maxCompressedBytes   int64
}

func newSupportBundleFlagSet() (*flag.FlagSet, *supportBundleFlags) {
	fs := flag.NewFlagSet("support-bundle", flag.ContinueOnError)
	opts := &supportBundleFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.StringVar(&opts.output, "output", "", "output tar.gz path (default: timestamped file in the current directory)")
	fs.BoolVar(&opts.jsonOutput, "json", false, "emit generation status and manifest as JSON")
	fs.BoolVar(&opts.checkNetwork, "check-network", false, "include bounded network-capable doctor checks")
	fs.BoolVar(&opts.includeLogs, "include-logs", false, "include a bounded tail of the configured Jul access-log file")
	fs.Int64Var(&opts.logTailBytes, "log-tail-bytes", 64<<10, "maximum configured access-log bytes to inspect")
	fs.DurationVar(&opts.totalTimeout, "timeout", 30*time.Second, "total bundle collection timeout")
	fs.DurationVar(&opts.perCollectorTimeout, "per-collector-timeout", 8*time.Second, "timeout for each collector")
	fs.Int64Var(&opts.maxArtifactBytes, "max-artifact-bytes", 2<<20, "maximum uncompressed bytes per artifact")
	fs.Int64Var(&opts.maxUncompressedBytes, "max-uncompressed-bytes", 12<<20, "maximum total uncompressed artifact and manifest bytes")
	fs.Int64Var(&opts.maxCompressedBytes, "max-compressed-bytes", 8<<20, "maximum compressed archive bytes")
	return fs, opts
}

func cmdSupportBundle(args []string) int {
	fs, opts := newSupportBundleFlagSet()
	if code, ok := parseCommandFlags(fs, "support-bundle", args); !ok {
		return code
	}
	configPath := &opts.configPath
	output := &opts.output
	jsonOutput := &opts.jsonOutput
	checkNetwork := &opts.checkNetwork
	includeLogs := &opts.includeLogs
	logTailBytes := &opts.logTailBytes
	totalTimeout := &opts.totalTimeout
	perCollectorTimeout := &opts.perCollectorTimeout
	maxArtifactBytes := &opts.maxArtifactBytes
	maxUncompressedBytes := &opts.maxUncompressedBytes
	maxCompressedBytes := &opts.maxCompressedBytes
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: jul support-bundle [-config f] [-output file] [-json] [-include-logs]")
		return 2
	}
	if *totalTimeout <= 0 || *perCollectorTimeout <= 0 || *maxArtifactBytes <= 0 || *maxUncompressedBytes <= 0 || *maxCompressedBytes <= 0 || *logTailBytes < 0 {
		fmt.Fprintln(stderr, "error: time and size limits must be positive (log-tail-bytes may be zero for the default)")
		return 2
	}
	if *output == "" {
		*output = "jul-support-" + time.Now().UTC().Format("20060102T150405Z") + ".tar.gz"
	}

	limits := supportbundle.DefaultLimits()
	limits.TotalTimeout = *totalTimeout
	limits.PerCollectorTimeout = *perCollectorTimeout
	limits.MaxArtifactBytes = *maxArtifactBytes
	limits.MaxUncompressedBytes = *maxUncompressedBytes
	limits.MaxCompressedBytes = *maxCompressedBytes
	metadata := collectBuildMetadata()
	capabilities := diagnosticCapabilities()
	generator := supportbundle.NewGenerator(supportbundle.DefaultCollectors(), limits, 1)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	result, err := generator.WriteFile(ctx, *output, supportbundle.Snapshot{
		Product:      metadata.Product,
		Version:      metadata.Version,
		Commit:       metadata.Commit,
		BuildProfile: diagnosticBuildProfile(capabilities),
		ConfigPath:   *configPath,
		Capabilities: capabilities,
		CheckNetwork: *checkNetwork,
		IncludeLogs:  *includeLogs,
		LogTailBytes: *logTailBytes,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: %s\n", diagnostics.SanitizeErrorString(err.Error()))
		return 1
	}
	if *jsonOutput {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			fmt.Fprintf(stderr, "error: write support-bundle output: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "support bundle written to %s (%d compressed bytes)\n", result.Path, result.CompressedBytes)
		fmt.Fprintln(stdout, "review every artifact before sharing; the bundle has not been uploaded")
	}
	for _, collector := range result.Manifest.Collectors {
		if collector.Status == supportbundle.CollectorError {
			return 1
		}
	}
	return 0
}

func diagnosticCapabilities() map[string]bool {
	out := make(map[string]bool, 13)
	for _, f := range buildcaps.Compiled().Named() {
		out[f.Name] = f.Enabled
	}
	return out
}

func diagnosticBuildProfile(capabilities map[string]bool) string {
	anyEnabled := false
	allEnabled := true
	for _, f := range buildcaps.Compiled().Named() {
		enabled := capabilities[f.Name]
		anyEnabled = anyEnabled || enabled
		// The MCP interface is independent of the existing Full build profile.
		if f.Name != "mcp" {
			allEnabled = allEnabled && enabled
		}
	}
	if allEnabled {
		return "full"
	}
	if anyEnabled {
		return "custom"
	}
	return "lean"
}
