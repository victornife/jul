// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"jul/internal/admin"
	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/atomicfile"
	"jul/internal/config"
	"jul/internal/versionid"
	"jul/internal/waf"
)

func cmdWAF(args []string) int {
	if len(args) == 0 {
		printWAFUsage()
		return 2
	}
	switch args[0] {
	case "evaluate":
		return cmdWAFEvaluate(args[1:])
	case "manifest":
		return cmdWAFManifest(args[1:])
	case "verify-assets":
		return cmdWAFVerifyAssets(args[1:])
	case "events":
		return cmdWAFEvents(args[1:])
	default:
		if helpReq, helpErr := scanArgsForHelp(nil, args); helpErr != nil {
			fmt.Fprintln(stderr, helpErr)
			fmt.Fprintln(stderr, "Run 'jul help waf' for usage.")
			return 2
		} else if helpReq {
			renderHelpTopic(stdout, "waf")
			return 0
		}
		printWAFUsage()
		return 2
	}
}

func printWAFUsage() {
	fmt.Fprint(stderr, `usage:
  jul waf evaluate [-config f] [-baseline f] [-fixtures f] [-scope s] [-version-key-file f] [-json]
  jul waf manifest [-config f] [-scope s] [-out f] [-version-key-file f] [-json]
  jul waf verify-assets [-config f] -manifest f [-version-key-file f] [-json]
  jul waf events [-url u] [-token t] [-event-id id] [-outcome o] [-rule-id n] [-route-id r] [-limit n] [-json]
`)
}

func loadResolvedCLICandidate(ctx context.Context, path string) (*config.Candidate, error) {
	raw, err := config.NewTOMLSource(path).Load()
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", path, err)
	}
	cand, err := config.NewCandidateContext(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("resolve config %s: %w", path, err)
	}
	if vErr := config.Validate(cand.Effective); vErr != nil {
		return nil, fmt.Errorf("validate config %s: %s", path, cand.Redaction.ApplyQuoted(vErr.Error()))
	}
	return cand, nil
}

func resolveCLIVersionContext(versionKeyPath string) (*versionid.Context, error) {
	p := strings.TrimSpace(versionKeyPath)
	if p != "" {
		return versionid.Load(p)
	}
	defPath, err := versionid.DefaultPath()
	if err == nil && defPath != "" {
		if _, statErr := os.Lstat(defPath); statErr == nil || !os.IsNotExist(statErr) {
			return versionid.Load(defPath)
		}
	}
	return versionid.Process(), nil
}

func resolveWAFScopeConfig(cfg *config.Config, scope string) (config.WAFConfig, string, error) {
	if cfg == nil {
		return config.WAFConfig{}, "", fmt.Errorf("configuration is nil")
	}
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "global" {
		if !cfg.WAF.Enabled {
			return config.WAFConfig{}, "global", fmt.Errorf("global [waf] is not enabled in configuration")
		}
		return cfg.WAF, "global", nil
	}
	// 1. Durable route_id has explicit precedence over path selectors.
	for i := range cfg.Servers {
		for j := range cfg.Servers[i].Locations {
			loc := cfg.Servers[i].Locations[j]
			if loc.RouteID != nil && strings.TrimSpace(*loc.RouteID) == scope {
				wcfg, ok := appEffectiveWAF(cfg, loc)
				if !ok {
					return config.WAFConfig{}, scope, fmt.Errorf("WAF is not enabled on route %q", scope)
				}
				return wcfg, scope, nil
			}
		}
	}
	// 2. Otherwise match by path or qualified <server_name><path> / <listen><path>,
	// rejecting ambiguous path selectors across multiple virtual hosts or routes.
	type matchedRoute struct {
		loc   config.LocationConfig
		label string
	}
	var matches []matchedRoute
	for i := range cfg.Servers {
		srv := cfg.Servers[i]
		for j := range srv.Locations {
			loc := srv.Locations[j]
			matched := loc.Match.Path == scope || (srv.Listen != "" && srv.Listen+loc.Match.Path == scope)
			if !matched {
				for _, sn := range srv.ServerNames {
					if sn != "" && sn+loc.Match.Path == scope {
						matched = true
						break
					}
				}
			}
			if matched {
				label := scope
				if loc.RouteID != nil && strings.TrimSpace(*loc.RouteID) != "" {
					label = strings.TrimSpace(*loc.RouteID)
				}
				matches = append(matches, matchedRoute{loc: loc, label: label})
			}
		}
	}
	if len(matches) > 1 {
		return config.WAFConfig{}, scope, fmt.Errorf("waf scope %q is ambiguous across %d routes; specify a unique route_id or <server_name><path>", scope, len(matches))
	}
	if len(matches) == 1 {
		wcfg, ok := appEffectiveWAF(cfg, matches[0].loc)
		if !ok {
			return config.WAFConfig{}, scope, fmt.Errorf("WAF is not enabled on route %q", scope)
		}
		return wcfg, matches[0].label, nil
	}
	return config.WAFConfig{}, scope, fmt.Errorf("route scope %q not found in configuration", scope)
}

func appEffectiveWAF(c *config.Config, loc config.LocationConfig) (config.WAFConfig, bool) {
	if loc.WAF != nil {
		return *loc.WAF, loc.WAF.Enabled
	}
	return c.WAF, c.WAF.Enabled
}

type wafEvaluateFlags struct {
	configPath     string
	baselinePath   string
	fixturesPath   string
	scope          string
	contextPath    string
	reviewOut      string
	versionKeyFile string
	jsonOut        bool
	timeout        time.Duration
}

func readWAFEvaluationContext(ctx context.Context, path string) (adminapi.WAFEvaluationContext, error) {
	var out adminapi.WAFEvaluationContext
	raw, err := config.ReadBoundedRegularFile(ctx, path, 4096, false)
	if err != nil {
		return out, fmt.Errorf("read WAF evaluation context: %w", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("invalid WAF evaluation context JSON: %w", err)
	}
	_, hasPolicy := versionid.Parse(out.PolicyDigest)
	expires, timeErr := time.Parse(time.RFC3339Nano, out.ExpiresAt)
	if out.Schema != adminapi.WAFEvaluationContextSchema || out.Scope == "" || out.EventID == "" ||
		!hasPolicy || timeErr != nil || !expires.After(time.Now()) {
		return out, fmt.Errorf("WAF evaluation context is invalid or expired; export a fresh context")
	}
	return out, nil
}

func newWAFEvaluateFlagSet() (*flag.FlagSet, *wafEvaluateFlags) {
	fs := flag.NewFlagSet("waf evaluate", flag.ContinueOnError)
	opts := &wafEvaluateFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the candidate TOML configuration file")
	fs.StringVar(&opts.baselinePath, "baseline", "", "optional path to the baseline TOML configuration file")
	fs.StringVar(&opts.fixturesPath, "fixtures", "", "optional path to a custom JSON fixture pack (default: built-in pack)")
	fs.StringVar(&opts.scope, "scope", "global", "policy scope: 'global', route_id, or location path")
	fs.StringVar(&opts.contextPath, "diagnosis-context", "", "path to a WAF evaluation context exported from Diagnose")
	fs.StringVar(&opts.reviewOut, "verification-review-out", "", "write a signed review for Diagnose; requires -diagnosis-context, -baseline and -fixtures")
	fs.StringVar(&opts.versionKeyFile, "version-key-file", "", "optional path to the server's protected effective-version key file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit machine-readable JSON evaluation report")
	fs.DurationVar(&opts.timeout, "timeout", 30*time.Second, "evaluation timeout")
	return fs, opts
}

func cmdWAFEvaluate(args []string) int {
	fs, opts := newWAFEvaluateFlagSet()
	if code, ok := parseCommandFlags(fs, "waf evaluate", args); !ok {
		return code
	}
	configPath := &opts.configPath
	baselinePath := &opts.baselinePath
	fixturesPath := &opts.fixturesPath
	scope := &opts.scope
	versionKeyFile := &opts.versionKeyFile
	jsonOut := &opts.jsonOut
	timeout := &opts.timeout
	if fs.NArg() != 0 {
		printWAFUsage()
		return 2
	}
	if opts.reviewOut != "" && (opts.contextPath == "" || *baselinePath == "" || *fixturesPath == "") {
		return writeWAFCLIError(*jsonOut, 2, "-verification-review-out requires -diagnosis-context, -baseline and -fixtures")
	}

	if !waf.Compiled {
		return writeWAFCLIError(*jsonOut, 1, "this binary was built without -tags waf; rebuild with -tags waf to evaluate WAF policies")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	vctx, err := resolveCLIVersionContext(*versionKeyFile)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}

	cand, err := loadResolvedCLICandidate(ctx, *configPath)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	var expectedDigest string
	var reviewContext *adminapi.WAFEvaluationContext
	if opts.contextPath != "" {
		var explicitScope bool
		fs.Visit(func(f *flag.Flag) { explicitScope = explicitScope || f.Name == "scope" })
		if explicitScope {
			return writeWAFCLIError(*jsonOut, 2, "-scope cannot override -diagnosis-context")
		}
		bound, boundErr := readWAFEvaluationContext(ctx, opts.contextPath)
		if boundErr != nil {
			return writeWAFCLIError(*jsonOut, 1, boundErr.Error())
		}
		binding, bindingErr := bound.BindingBytes()
		if bindingErr != nil ||
			subtle.ConstantTimeCompare([]byte(vctx.Digest(adminapi.WAFEvaluationBindingDomain, binding)), []byte(bound.Binding)) != 1 {
			return writeWAFCLIError(*jsonOut, 1, "WAF evaluation context binding does not match; export a fresh context and use the node version key")
		}

		if opts.reviewOut != "" {
			if bound.Before == nil {
				return writeWAFCLIError(*jsonOut, 1, "the exported context does not bind an exact pre-origin interruption on a stable serving route")
			}
			before, beforeErr := bound.BeforeBindingBytes()
			if beforeErr != nil ||
				subtle.ConstantTimeCompare([]byte(vctx.Digest(adminapi.WAFBeforeBindingDomain, before)), []byte(bound.BeforeBinding)) != 1 {
				return writeWAFCLIError(*jsonOut, 1, "the original policy binding does not match; export a fresh context")
			}
			reviewContext = &bound
		} else if vctx.Config(cand.Effective) != bound.Target.ServingVersion {
			return writeWAFCLIError(*jsonOut, 1, "local effective configuration does not match the reviewed serving target; use the exact source and node version key")
		}
		*scope, expectedDigest = bound.Scope, bound.PolicyDigest
	}
	var baseCand *config.Candidate
	redactErr := func(msg string) string {
		msg = cand.Redaction.ApplyQuoted(msg)
		if baseCand != nil {
			msg = baseCand.Redaction.ApplyQuoted(msg)
		}
		return msg
	}
	candWAF, resolvedScope, err := resolveWAFScopeConfig(cand.Effective, *scope)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, redactErr(err.Error()))
	}

	var baseWAF *config.WAFConfig
	if strings.TrimSpace(*baselinePath) != "" {
		var bErr error
		baseCand, bErr = loadResolvedCLICandidate(ctx, *baselinePath)
		if bErr != nil {
			return writeWAFCLIError(*jsonOut, 1, redactErr(bErr.Error()))
		}
		if reviewContext != nil && (vctx.Config(baseCand.Effective) != reviewContext.Target.ServingVersion ||
			vctx.Config(baseCand.Raw) != reviewContext.Before.RawVersion) {
			return writeWAFCLIError(*jsonOut, 1, "the baseline config does not match the reviewed serving configuration")
		}
		bw, _, bErr := resolveWAFScopeConfig(baseCand.Effective, *scope)
		if bErr != nil {
			return writeWAFCLIError(*jsonOut, 1, redactErr(fmt.Sprintf("baseline scope: %v", bErr)))
		}
		baseWAF = &bw
	}

	var pack *waf.WAFFixturePack
	if strings.TrimSpace(*fixturesPath) != "" {
		var rawPack []byte
		var fErr error
		if reviewContext != nil {
			rawPack, fErr = config.ReadBoundedRegularFile(ctx, *fixturesPath, 256<<10, false)
		} else {
			rawPack, fErr = os.ReadFile(*fixturesPath)
		}
		if fErr != nil {
			return writeWAFCLIError(*jsonOut, 1, redactErr(fmt.Sprintf("read fixtures file: %v", fErr)))
		}
		pack, fErr = waf.ParseFixturePack(rawPack)
		if fErr != nil {
			return writeWAFCLIError(*jsonOut, 1, redactErr(fErr.Error()))
		}
	}

	var rep *waf.WAFEvaluationReport
	if reviewContext != nil {
		rep, err = waf.EvaluatePolicyForReview(ctx, resolvedScope, candWAF, *baseWAF, pack, vctx,
			reviewContext.PolicyDigest, reviewContext.Before.ExternalDigest, reviewContext.Before.AssetSet)
	} else {
		rep, err = waf.EvaluatePolicyForDigest(ctx, resolvedScope, candWAF, baseWAF, pack, vctx, expectedDigest)
	}
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, redactErr(err.Error()))
	}
	if reviewContext != nil {
		state, benign, restoredBenign, protection := wafVerificationEvaluation(rep, *reviewContext)
		at := time.Now().UTC()
		review := adminapi.WAFVerificationReview{
			Context: *reviewContext, CandidateVersion: vctx.Config(cand.Effective), CandidateRaw: vctx.Config(cand.Raw),
			CandidatePolicy: rep.Summary.PolicyDigest, CandidateExternal: rep.Summary.ExternalDigest,
			CandidateAssetState: rep.Summary.AssetState, CandidateAssetSet: rep.Summary.AssetSet,
			BenignControl: benign, RestoredBenignControl: restoredBenign, ProtectionControl: protection,
			Evaluation: state, EvaluatedAt: at.Format(time.RFC3339Nano), ExpiresAt: at.Add(adminapi.WAFReviewLifetime).Format(time.RFC3339Nano),
		}
		review.Binding = review.Sign(vctx)
		if err := writeWAFVerificationArtifact(opts.reviewOut, review); err != nil {
			return writeWAFCLIError(*jsonOut, 1, redactErr(err.Error()))
		}
		if state != "verified" && rep.Summary.FailedCases == 0 {
			if state == "incident_rule_mismatch" {
				return writeWAFCLIError(*jsonOut, 1, "the baseline benign control was denied by a different rule than the original incident")
			}
			return writeWAFCLIError(*jsonOut, 1, "the review needs resolved asset provenance and distinct supported, enforced benign and still-interrupted protection controls")
		}
	}
	rep.Summary.Scope = redactErr(rep.Summary.Scope)
	for i := range rep.Summary.Warnings {
		rep.Summary.Warnings[i] = redactErr(rep.Summary.Warnings[i])
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		fmt.Fprintf(stdout, "WAF Evaluation (%s) — pack %s\n", rep.Summary.Scope, rep.Summary.PackID)
		fmt.Fprintf(stdout, "  Engine: Coraza %s · CRS %s · Completeness: %s\n", rep.Summary.EngineVersion, rep.Summary.EmbeddedCRSVersion, rep.Summary.AnalysisCompleteness)
		fmt.Fprintf(stdout, "  Cases: %d/%d passed (%d legitimate blocked, %d malicious allowed, %d changed from baseline)\n",
			rep.Summary.PassedCases, rep.Summary.TotalCases, rep.Summary.LegitimateBlocked, rep.Summary.MaliciousAllowed, rep.Summary.ChangedFromBaseline)
		for _, c := range rep.Cases {
			verdict := "PASS"
			if !c.PassedExpectation {
				verdict = "FAIL"
			}
			fmt.Fprintf(stdout, "  [%s] %s (%s): outcome=%s status=%d origin_reached=%v\n",
				verdict, c.ID, c.Category, c.CandidateOutcome, c.CandidateStatus, c.CandidateOriginReached)
		}
	}
	if rep.Summary.FailedCases > 0 {
		return 1
	}
	return 0
}

func wafVerificationEvaluation(rep *waf.WAFEvaluationReport, reviewed adminapi.WAFEvaluationContext) (state, benign, restoredBenign, protection string) {
	if rep.Summary.FailedCases != 0 {
		return "failed", "", "", ""
	}
	if rep.Summary.AssetSet == "" {
		return "asset_provenance_unavailable", "", "", ""
	}
	if reviewed.Before == nil || reviewed.Before.RuleBinding == "" || reviewed.Before.RouteBinding == "" {
		return "incident_rule_unavailable", "", "", ""
	}
	differentRule := false
	for _, c := range rep.Cases {
		before, after := c.BaselineVerification, c.CandidateVerification
		if before.ControlBinding == "" || after.ControlBinding == "" ||
			before.Enforcement != "enforced" || after.Enforcement != "enforced" ||
			before.Decision != "policy_interruption" {
			continue
		}
		if benign == "" && c.Category == "legitimate" && c.BaselineOutcome == reviewed.Before.Outcome &&
			c.BaselineStatus == reviewed.Before.Status && c.CandidateOriginReached &&
			(c.CandidateOutcome == waf.OutcomeClean || c.CandidateOutcome == waf.OutcomeMatchedObserved) &&
			(before.ControlBinding == after.ControlBinding || before.ControlBinding == after.RequestHeadBinding) &&
			c.CandidateStatus >= 200 && c.CandidateStatus < 400 {
			if before.RuleBinding == reviewed.Before.RuleBinding {
				benign = after.ControlBinding
				if before.ControlBinding != benign {
					restoredBenign = before.ControlBinding
				}
			} else if before.RuleBinding != "" {
				differentRule = true
			}
		}
		if protection == "" && before.ControlBinding == after.ControlBinding &&
			c.Category == "malicious" && c.BaselineOutcome == waf.OutcomeInterruptedRequest &&
			c.CandidateOutcome == waf.OutcomeInterruptedRequest && after.Decision == "policy_interruption" && !c.CandidateOriginReached {
			protection = after.ControlBinding
		}
	}
	if benign == "" && differentRule {
		return "incident_rule_mismatch", "", "", ""
	}
	if benign == "" || protection == "" || benign == protection || restoredBenign == protection {
		return "fixture_coverage_missing", "", "", ""
	}
	return "verified", benign, restoredBenign, protection
}

func writeWAFVerificationArtifact(path string, artifact any) error {
	data, err := json.MarshalIndent(artifact, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

type wafManifestFlags struct {
	configPath     string
	scope          string
	outPath        string
	versionKeyFile string
	jsonOut        bool
	timeout        time.Duration
}

func newWAFManifestFlagSet() (*flag.FlagSet, *wafManifestFlags) {
	fs := flag.NewFlagSet("waf manifest", flag.ContinueOnError)
	opts := &wafManifestFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.StringVar(&opts.scope, "scope", "global", "policy scope: 'global', route_id, or location path")
	fs.StringVar(&opts.outPath, "out", "", "optional file path to write the JSON manifest atomically")
	fs.StringVar(&opts.versionKeyFile, "version-key-file", "", "optional path to the server's protected effective-version key file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit manifest as JSON to stdout")
	fs.DurationVar(&opts.timeout, "timeout", 30*time.Second, "manifest build timeout")
	return fs, opts
}

func cmdWAFManifest(args []string) int {
	fs, opts := newWAFManifestFlagSet()
	if code, ok := parseCommandFlags(fs, "waf manifest", args); !ok {
		return code
	}
	configPath := &opts.configPath
	scope := &opts.scope
	outPath := &opts.outPath
	versionKeyFile := &opts.versionKeyFile
	jsonOut := &opts.jsonOut
	timeout := &opts.timeout
	if fs.NArg() != 0 {
		printWAFUsage()
		return 2
	}
	if !waf.Compiled {
		return writeWAFCLIError(*jsonOut, 1, "this binary was built without -tags waf; rebuild with -tags waf to generate WAF policy manifests")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	vctx, err := resolveCLIVersionContext(*versionKeyFile)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}

	cand, err := loadResolvedCLICandidate(ctx, *configPath)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	wcfg, resolvedScope, err := resolveWAFScopeConfig(cand.Effective, *scope)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
	}

	m, fw, err := waf.BuildPolicyManifest(ctx, resolvedScope, wcfg, vctx)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
	}
	_ = fw.Close()

	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
	}
	encoded = append(encoded, '\n')
	if strings.TrimSpace(*outPath) != "" {
		if err := atomicfile.Write(*outPath, encoded, 0o600); err != nil {
			return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(fmt.Sprintf("write manifest %s: %v", *outPath, err)))
		}
	}
	if *jsonOut || strings.TrimSpace(*outPath) == "" {
		_, _ = stdout.Write(encoded)
	} else {
		fmt.Fprintf(stdout, "Wrote WAF policy manifest (%s, %d external assets) to %s\n", m.Scope, len(m.ExternalAssets), *outPath)
	}
	return 0
}

type wafVerifyAssetsFlags struct {
	configPath     string
	manifestPath   string
	versionKeyFile string
	jsonOut        bool
	timeout        time.Duration
	reviewPath     string
	proofOut       string
}

func newWAFVerifyAssetsFlagSet() (*flag.FlagSet, *wafVerifyAssetsFlags) {
	fs := flag.NewFlagSet("waf verify-assets", flag.ContinueOnError)
	opts := &wafVerifyAssetsFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.StringVar(&opts.manifestPath, "manifest", "", "path to the saved WAF policy manifest JSON file")
	fs.StringVar(&opts.reviewPath, "verification-review", "", "path to the signed candidate review")
	fs.StringVar(&opts.proofOut, "verification-proof-out", "", "write a redacted signed asset proof for Diagnose recovery")
	fs.StringVar(&opts.versionKeyFile, "version-key-file", "", "optional path to the server's protected effective-version key file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit verification result as JSON")
	fs.DurationVar(&opts.timeout, "timeout", 30*time.Second, "asset verification timeout")
	return fs, opts
}

func cmdWAFVerifyAssets(args []string) int {
	fs, opts := newWAFVerifyAssetsFlagSet()
	if code, ok := parseCommandFlags(fs, "waf verify-assets", args); !ok {
		return code
	}
	configPath := &opts.configPath
	manifestPath := &opts.manifestPath
	versionKeyFile := &opts.versionKeyFile
	jsonOut := &opts.jsonOut
	timeout := &opts.timeout
	if fs.NArg() != 0 || strings.TrimSpace(*manifestPath) == "" {
		printWAFUsage()
		return 2
	}
	if (opts.reviewPath == "") != (opts.proofOut == "") {
		return writeWAFCLIError(*jsonOut, 2, "-verification-review and -verification-proof-out must be used together")
	}
	if !waf.Compiled {
		return writeWAFCLIError(*jsonOut, 1, "this binary was built without -tags waf; rebuild with -tags waf to verify WAF policy assets")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	started := time.Now().UTC()
	vctx, err := resolveCLIVersionContext(*versionKeyFile)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}

	rawManifest, err := os.ReadFile(*manifestPath)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, fmt.Sprintf("read manifest: %v", err))
	}
	manifest, err := waf.ParsePolicyManifest(rawManifest)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}

	cand, err := loadResolvedCLICandidate(ctx, *configPath)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	wcfg, _, err := resolveWAFScopeConfig(cand.Effective, manifest.Scope)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
	}

	res, err := waf.VerifyPolicyAssets(ctx, wcfg, manifest, vctx)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
	}
	if opts.reviewPath != "" {
		data, readErr := config.ReadBoundedRegularFile(ctx, opts.reviewPath, 8192, false)
		var review adminapi.WAFVerificationReview
		if readErr != nil || json.Unmarshal(data, &review) != nil || !review.Valid(vctx) || review.Context.Before == nil {
			return writeWAFCLIError(*jsonOut, 1, "cannot authenticate the WAF verification review")
		}
		expires, timeErr := time.Parse(time.RFC3339Nano, review.ExpiresAt)
		before := review.Context.Before
		if timeErr != nil || !expires.After(time.Now()) || manifest.Scope != review.Context.Scope ||
			manifest.PolicyDigest != review.Context.PolicyDigest || manifest.ExternalDigest != before.ExternalDigest ||
			manifest.AssetSet != before.AssetSet || manifest.AssetState != before.AssetState || before.AssetSet == "" ||
			vctx.Config(cand.Raw) != before.RawVersion || vctx.Config(cand.Effective) != review.Context.Target.ServingVersion {
			return writeWAFCLIError(*jsonOut, 1, "the review expired or the manifest and restored config do not identify its original policy")
		}
		if res.Verified && (res.CurrentPolicyDigest != review.Context.PolicyDigest || res.CurrentExternalDigest != before.ExternalDigest) {
			return writeWAFCLIError(*jsonOut, 1, "the compiled assets do not identify the reviewed original policy")
		}
		if res.Verified && (res.CurrentAssetSet == "" || res.CurrentAssetState != before.AssetState || res.CurrentAssetSet != before.AssetSet) {
			res.Status, res.Verified = "deployment_asset_set_unverified", false
		}
		proof := adminapi.WAFAssetProof{ReviewBinding: review.Binding, StartedAt: started.Format(time.RFC3339Nano),
			CheckedAt: time.Now().UTC().Format(time.RFC3339Nano), State: res.Status,
			AssetState: res.CurrentAssetState, AssetSet: res.CurrentAssetSet}
		proof.Binding = proof.Sign(vctx)
		if err := writeWAFVerificationArtifact(opts.proofOut, proof); err != nil {
			return writeWAFCLIError(*jsonOut, 1, cand.Redaction.ApplyQuoted(err.Error()))
		}
	}
	res.Scope = cand.Redaction.ApplyQuoted(res.Scope)
	for i := range res.Mismatches {
		res.Mismatches[i] = cand.Redaction.ApplyQuoted(res.Mismatches[i])
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	} else {
		fmt.Fprintf(stdout, "WAF Asset Verification (%s): status=%s verified=%v\n", res.Scope, res.Status, res.Verified)
		for _, mm := range res.Mismatches {
			fmt.Fprintf(stdout, "  - %s\n", mm)
		}
	}
	if !res.Verified {
		return 1
	}
	return 0
}

type wafEventsFlags struct {
	adminURL  string
	token     string
	tokenFile string
	eventID   string
	outcome   string
	ruleID    int
	routeID   string
	limit     int
	jsonOut   bool
}

func newWAFEventsFlagSet() (*flag.FlagSet, *wafEventsFlags) {
	fs := flag.NewFlagSet("waf events", flag.ContinueOnError)
	opts := &wafEventsFlags{}
	fs.StringVar(&opts.adminURL, "url", "http://127.0.0.1:9090", "admin API base URL")
	fs.StringVar(&opts.token, "token", "", "admin bearer token (or set JUL_ADMIN_TOKEN or -token-file)")
	fs.StringVar(&opts.tokenFile, "token-file", "", "path to file containing admin bearer token")
	fs.StringVar(&opts.eventID, "event-id", "", "filter by server-owned event_id (wev_...)")
	fs.StringVar(&opts.outcome, "outcome", "", "filter by transaction outcome")
	fs.IntVar(&opts.ruleID, "rule-id", 0, "filter by matched or interrupting rule_id (default: all rules)")
	fs.StringVar(&opts.routeID, "route-id", "", "filter by durable route_id")
	fs.IntVar(&opts.limit, "limit", 50, "maximum number of events to return (1..256)")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit events response as JSON")
	return fs, opts
}

func cmdWAFEvents(args []string) int {
	fs, opts := newWAFEventsFlagSet()
	if code, ok := parseCommandFlags(fs, "waf events", args); !ok {
		return code
	}
	adminURL := &opts.adminURL
	token := &opts.token
	tokenFile := &opts.tokenFile
	eventID := &opts.eventID
	outcome := &opts.outcome
	ruleID := &opts.ruleID
	routeID := &opts.routeID
	limit := &opts.limit
	jsonOut := &opts.jsonOut
	if fs.NArg() != 0 {
		printWAFUsage()
		return 2
	}
	parsedEndpoint, err := adminclient.ParseEndpoint(*adminURL)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	baseURL := strings.TrimRight(parsedEndpoint.String(), "/")
	q := url.Values{}
	if strings.TrimSpace(*eventID) != "" {
		q.Set("event_id", strings.TrimSpace(*eventID))
	}
	if strings.TrimSpace(*outcome) != "" {
		q.Set("outcome", strings.TrimSpace(*outcome))
	}
	if *ruleID > 0 {
		q.Set("rule_id", strconv.Itoa(*ruleID))
	}
	if strings.TrimSpace(*routeID) != "" {
		q.Set("route_id", strings.TrimSpace(*routeID))
	}
	if *limit > 0 {
		q.Set("limit", strconv.Itoa(*limit))
	}
	endpoint := baseURL + "/api/v1/waf/events"
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	tok := strings.TrimSpace(*token)
	if tf := strings.TrimSpace(*tokenFile); tf != "" {
		rawTok, readErr := os.ReadFile(tf)
		if readErr != nil {
			return writeWAFCLIError(*jsonOut, 1, fmt.Sprintf("read token-file: %v", readErr))
		}
		tok = strings.TrimSpace(string(rawTok))
	}
	if tok == "" {
		tok = strings.TrimSpace(os.Getenv("JUL_ADMIN_TOKEN"))
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, fmt.Sprintf("request %s: %v", endpoint, err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return writeWAFCLIError(*jsonOut, 1, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
	}
	var parsed adminapi.WAFEventsResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return writeWAFCLIError(*jsonOut, 1, fmt.Sprintf("decode response: %v", err))
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(parsed)
		return 0
	}
	fmt.Fprintf(stdout, "WAF Investigation (%s): retained=%d/%d recorded=%d truncated=%d dropped=%d\n",
		parsed.CollectionState, parsed.Stats.RetainedEvents, parsed.Retention.MaxEvents,
		parsed.Stats.RecordedTotal, parsed.Stats.TruncatedTotal, parsed.Stats.DroppedTotal)
	for _, ev := range parsed.Events {
		fmt.Fprintf(stdout, "  - %s  %-20s  mode=%-6s  status=%d (origin=%v)  %s %s  route=%s  rules=%d\n",
			ev.EventID, ev.Outcome, ev.Mode, ev.ClientStatus, ev.OriginReached,
			ev.Method, ev.Path, ev.Route.RouteID, ev.TotalMatchedRules)
	}
	return 0
}

type postureFlags struct {
	configPath string
	jsonOut    bool
	timeout    time.Duration
}

func newPostureFlagSet() (*flag.FlagSet, *postureFlags) {
	fs := flag.NewFlagSet("posture", flag.ContinueOnError)
	opts := &postureFlags{}
	fs.StringVar(&opts.configPath, "config", "server.toml", "path to the TOML configuration file")
	fs.BoolVar(&opts.jsonOut, "json", false, "emit posture report as JSON")
	fs.DurationVar(&opts.timeout, "timeout", 30*time.Second, "posture evaluation timeout")
	return fs, opts
}

func cmdPosture(args []string) int {
	fs, opts := newPostureFlagSet()
	if code, ok := parseCommandFlags(fs, "posture", args); !ok {
		return code
	}
	configPath := &opts.configPath
	jsonOut := &opts.jsonOut
	timeout := &opts.timeout
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: jul posture [-config f] [-json]")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	cand, err := loadResolvedCLICandidate(ctx, *configPath)
	if err != nil {
		return writeWAFCLIError(*jsonOut, 1, err.Error())
	}
	report := admin.EvaluateSecurityPostureOffline(cand.Raw, cand.Effective, waf.Compiled)
	var outBuf strings.Builder
	if *jsonOut {
		enc := json.NewEncoder(&outBuf)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Fprintf(&outBuf, "Gateway Security Posture: status=%s (errors=%d warnings=%d info=%d)\n",
			report.OverallStatus, report.ErrorCount, report.WarningCount, report.InfoCount)
		for _, a := range report.Areas {
			fmt.Fprintf(&outBuf, "  [%-12s] %-11s (%s) — %s\n", a.Area, a.Status, a.EpistemicState, a.Summary)
		}
		for _, f := range report.Findings {
			fmt.Fprintf(&outBuf, "  * [%s/%s] %s (%s): %s\n", f.Area, f.Severity, f.Code, f.EpistemicState, f.Summary)
		}
	}
	_, _ = io.WriteString(stdout, cand.Redaction.ApplyQuoted(outBuf.String()))
	if report.ErrorCount > 0 {
		return 1
	}
	return 0
}

func writeWAFCLIError(jsonOut bool, code int, msg string) int {
	if jsonOut {
		_ = json.NewEncoder(stdout).Encode(map[string]any{
			"status": "error",
			"error":  msg,
		})
	} else {
		fmt.Fprintf(stderr, "error: %s\n", msg)
	}
	return code
}
