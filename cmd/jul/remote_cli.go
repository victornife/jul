// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
)

type remoteCommon struct {
	endpoint   string
	profile    string
	tokenFile  string
	caFile     string
	clientCert string
	clientKey  string
	timeout    time.Duration
	json       bool
	verbose    bool
}

func (c *remoteCommon) bindConnection(fs *flag.FlagSet, defaultTimeout time.Duration) {
	fs.StringVar(&c.endpoint, "endpoint", "", "remote Jul admin endpoint (or JUL_ENDPOINT)")
	fs.StringVar(&c.profile, "profile", "", "named profile from the Jul CLI profile file")
	fs.StringVar(&c.tokenFile, "token-file", "", "bearer token file; use - to read from stdin")
	fs.StringVar(&c.caFile, "ca-file", "", "additional PEM CA bundle")
	fs.StringVar(&c.clientCert, "client-cert", "", "mTLS client certificate file")
	fs.StringVar(&c.clientKey, "client-key", "", "mTLS client private-key file")
	fs.DurationVar(&c.timeout, "timeout", defaultTimeout, "ordinary HTTP request timeout")
}

func (c *remoteCommon) bind(fs *flag.FlagSet) {
	c.bindConnection(fs, adminclient.DefaultTimeout)
	fs.BoolVar(&c.json, "json", false, "emit exactly one machine-readable JSON object")
	fs.BoolVar(&c.verbose, "verbose", false, "show bounded request/phase diagnostics (never credentials or bodies)")
}

func (c remoteCommon) client() (*adminclient.Client, []string, error) {
	cfg, warnings, err := adminclient.ResolveConnection(c.connectionOptions(os.Stdin))
	if err != nil {
		return nil, warnings, err
	}
	client, err := adminclient.New(cfg)
	return client, warnings, err
}

func (c remoteCommon) connectionOptions(input io.Reader) adminclient.ResolveOptions {
	return adminclient.ResolveOptions{
		Endpoint: c.endpoint, ProfileName: c.profile, TokenFile: c.tokenFile,
		CAFile: c.caFile, ClientCertFile: c.clientCert, ClientKeyFile: c.clientKey,
		Timeout: c.timeout, Stdin: input,
	}
}

func dispatchRemoteSubcommand(args []string) (handled bool, code int) {
	if len(args) == 0 {
		return false, 0
	}
	switch args[0] {
	case "plan":
		return true, cmdRemotePlan(args[1:])
	case "diff":
		return true, cmdRemoteDiff(args[1:])
	case "patch":
		return true, cmdRemotePatch(args[1:])
	case "apply":
		return true, cmdRemoteApply(args[1:])
	case "stage":
		return true, cmdRemoteStage(args[1:])
	case "status":
		return true, cmdRemoteStatus(args[1:])
	case "rollback":
		return true, cmdRemoteRollback(args[1:])
	case "export":
		return true, cmdRemoteExport(args[1:])
	case "postcondition":
		return true, cmdRemotePostcondition(args[1:])
	case "diagnostics":
		return true, cmdRemoteDiagnostics(args[1:])
	case "diagnose":
		return true, cmdRemoteDiagnose(args[1:])
	case "propose":
		return true, cmdRemoteProposal(args[1:])
	case "cache":
		return true, cmdRemoteCache(args[1:])
	default:
		return false, 0
	}
}

func remoteContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

func parseRemote(fs *flag.FlagSet, args []string, common *remoteCommon) (*adminclient.Client, int, bool) {
	jsonRequested := false
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			jsonRequested = true
			break
		}
	}
	var errBuf bytes.Buffer
	fs.SetOutput(&errBuf)
	fs.Usage = func() {}
	if fs.Lookup("endpoint") == nil {
		common.bind(fs)
	}
	command := fs.Name()
	topicKey := command
	if command == "cache purge" {
		command = "cache" // preserve the legacy error envelope
	}
	if helpReq, helpErr := scanArgsForHelp(fs, args); helpErr != nil {
		if jsonRequested {
			return nil, renderUsageError(true, command, helpErr.Error()), false
		}
		fmt.Fprintln(stderr, helpErr)
		fmt.Fprintf(stderr, "Run 'jul help %s' for usage.\n", topicKey)
		return nil, 2, false
	} else if helpReq {
		if topicKey == "cache" && hasCommandSpecificFlag(fs) {
			topicKey = "cache purge"
		}
		if !renderHelpTopic(stdout, topicKey) {
			writeOverviewHelp(stdout)
		}
		return nil, 0, false
	}
	if err := fs.Parse(args); err != nil {
		if jsonRequested {
			return nil, renderUsageError(true, command, err.Error()), false
		}
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintln(stderr, msg)
		fmt.Fprintf(stderr, "Run 'jul help %s' for usage.\n", topicKey)
		return nil, 2, false
	}
	if fs.NArg() != 0 {
		return nil, renderUsageError(common.json, command, "unexpected positional arguments"), false
	}
	client, warnings, err := common.client()
	if err != nil {
		return nil, renderRemoteError(common.json, command, err, ""), false
	}
	if !common.json {
		for _, w := range warnings {
			fmt.Fprintln(stderr, w)
		}
	}
	return client, 0, true
}

func readCandidate(filename string) ([]byte, error) {
	if filename == "" {
		return nil, errors.New("--config is required (use - for stdin)")
	}
	if filename == "-" {
		return io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
	}
	return os.ReadFile(filename)
}

type remotePlanFlags struct {
	configFile string
	base       string
}

func newRemotePlanFlagSet() (*flag.FlagSet, *remoteCommon, *remotePlanFlags) {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	common := &remoteCommon{}
	opts := &remotePlanFlags{}
	fs.StringVar(&opts.configFile, "config", "", "candidate TOML file; - reads stdin")
	fs.StringVar(&opts.base, "base-version", "", "optional reviewed canonical base version")
	common.bind(fs)
	return fs, common, opts
}

func cmdRemotePlan(args []string) int {
	fs, commonPtr, opts := newRemotePlanFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	configFile := &opts.configFile
	base := &opts.base
	candidate, err := readCandidate(*configFile)
	if err != nil {
		return renderUsageError(common.json, "plan", err.Error())
	}
	ctx, cancel := remoteContext()
	defer cancel()
	r, err := client.Plan(ctx, candidate, *base)
	if err != nil {
		return renderRemoteError(common.json, "plan", err, r.RequestID)
	}
	return renderRawSuccess(common, "plan", r, "candidate assessed by remote server")
}

type remotePatchFlags struct {
	opsFile      string
	base         string
	mode         string
	idem         string
	apply        bool
	cacheCutover string
	pollTimeout  time.Duration
}

func newRemotePatchFlagSet() (*flag.FlagSet, *remoteCommon, *remotePatchFlags) {
	fs := flag.NewFlagSet("patch", flag.ContinueOnError)
	commonPtr := &remoteCommon{}
	opts := &remotePatchFlags{}
	fs.StringVar(&opts.opsFile, "ops", "", "JSON array of sparse patch operations; - reads stdin")
	fs.StringVar(&opts.base, "base-version", "", "reviewed canonical base version (required)")
	fs.BoolVar(&opts.apply, "apply", false, "apply the reviewed patch batch instead of previewing")
	fs.StringVar(&opts.mode, "mode", "hot", "apply mode: hot or stage_restart")
	fs.StringVar(&opts.idem, "idempotency-key", "", "stable 8-128 byte [A-Za-z0-9_-] automation key")
	fs.StringVar(&opts.cacheCutover, "cache-cutover", "", "one-change cache behavior: retain or invalidate (preview or hot apply)")
	fs.DurationVar(&opts.pollTimeout, "poll-timeout", adminclient.DefaultPollTimeout, "maximum local wait for a terminal transaction")
	commonPtr.bind(fs)
	return fs, commonPtr, opts
}

func cmdRemotePatch(args []string) int {
	fs, commonPtr, opts := newRemotePatchFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	if strings.TrimSpace(opts.base) == "" {
		return renderUsageError(common.json, "patch", "--base-version is required")
	}
	if opts.pollTimeout <= 0 {
		return renderUsageError(common.json, "patch", "--poll-timeout must be positive")
	}
	if !opts.apply && (opts.mode != "hot" || opts.idem != "") {
		return renderUsageError(common.json, "patch", "--mode and --idempotency-key require --apply")
	}
	if opts.apply && opts.mode != "hot" && opts.mode != "stage_restart" {
		return renderUsageError(common.json, "patch", "--mode must be hot or stage_restart")
	}
	raw, err := readPatchOperations(opts.opsFile)
	if err != nil {
		return renderUsageError(common.json, "patch", err.Error())
	}
	var ops []json.RawMessage
	if err := json.Unmarshal(raw, &ops); err != nil || len(ops) == 0 {
		return renderUsageError(common.json, "patch", "--ops must contain a non-empty JSON array of operations")
	}
	for i, op := range ops {
		if len(bytes.TrimSpace(op)) == 0 || bytes.TrimSpace(op)[0] != '{' {
			return renderUsageError(common.json, "patch", fmt.Sprintf("--ops item %d must be a JSON object", i))
		}
	}
	req := adminclient.ConfigPatchRequest{
		BaseVersion: opts.base, Ops: ops, CacheCutover: opts.cacheCutover,
	}
	ctx, cancel := remoteContext()
	defer cancel()
	if !opts.apply {
		preview, err := client.PreviewPatch(ctx, req)
		if err != nil {
			return renderRemoteError(common.json, "patch", err, preview.RequestID)
		}
		return renderRawSuccess(common, "patch", preview, "sparse patch preview")
	}
	prepared, err := client.PreparePatch(req, opts.mode, opts.idem)
	if err != nil {
		return renderUsageError(common.json, "patch", err.Error())
	}
	return executeMutationWithContext(ctx, client, common, "patch", prepared, opts.pollTimeout)
}

func readPatchOperations(filename string) ([]byte, error) {
	if filename == "" {
		return nil, errors.New("--ops is required (use - for stdin)")
	}
	var reader io.Reader
	if filename == "-" {
		reader = os.Stdin
	} else {
		file, err := os.Open(filename)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		reader = file
	}
	raw, err := io.ReadAll(io.LimitReader(reader, (1<<16)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<16 {
		return nil, errors.New("patch operation input exceeds 65536 bytes")
	}
	return raw, nil
}

type remoteDiffFlags struct {
	configFile string
	historyID  string
	base       string
}

func newRemoteDiffFlagSet() (*flag.FlagSet, *remoteCommon, *remoteDiffFlags) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	common := &remoteCommon{}
	opts := &remoteDiffFlags{}
	fs.StringVar(&opts.configFile, "config", "", "candidate TOML file; - reads stdin")
	fs.StringVar(&opts.historyID, "history-id", "", "historical revision to diff against current persisted config")
	fs.StringVar(&opts.base, "base-version", "", "optional base version for candidate assessment")
	common.bind(fs)
	return fs, common, opts
}

func cmdRemoteDiff(args []string) int {
	fs, commonPtr, opts := newRemoteDiffFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	configFile := &opts.configFile
	historyID := &opts.historyID
	base := &opts.base
	if (*configFile == "") == (*historyID == "") {
		return renderUsageError(common.json, "diff", "exactly one of --config or --history-id is required")
	}
	ctx, cancel := remoteContext()
	defer cancel()
	var r adminclient.RawResponse
	var err error
	if *historyID != "" {
		r, err = client.HistoryDiff(ctx, *historyID)
	} else {
		var candidate []byte
		candidate, err = readCandidate(*configFile)
		if err == nil {
			r, err = client.Plan(ctx, candidate, *base)
		}
	}
	if err != nil {
		return renderRemoteError(common.json, "diff", err, r.RequestID)
	}
	return renderRawSuccess(common, "diff", r, "diff calculated by remote server")
}

func newRemoteStatusFlagSet() (*flag.FlagSet, *remoteCommon, *string) {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	common := &remoteCommon{}
	applyID := fs.String("apply-id", "", "show one managed transaction by apply id")
	common.bind(fs)
	return fs, common, applyID
}

func cmdRemoteStatus(args []string) int {
	fs, commonPtr, applyID := newRemoteStatusFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	ctx, cancel := remoteContext()
	defer cancel()
	if *applyID != "" {
		v, r, err := client.ApplyResult(ctx, *applyID)
		if err != nil {
			return renderRemoteError(common.json, "status", err, r.RequestID)
		}
		if common.json {
			return renderJSONMap("status", true, r.Body, nil)
		}
		fmt.Fprintf(stdout, "apply %s: state=%s terminal=%t outcome=%s\n", v.ApplyID, v.State, v.Terminal, emptyDash(string(v.Outcome)))
		fmt.Fprintf(stdout, "serving=%s persisted=%s boot_id=%s\n", emptyDash(v.ServingVersion), emptyDash(v.PersistedVersion), emptyDash(v.BootID))
		if v.CacheCutoverResult != nil {
			fmt.Fprintf(stdout, "cache cutover: %s (effectiveness=%s)\n", v.CacheCutoverState, v.CacheCutoverResult.InvalidationEffective)
			if v.CacheCutoverResult.RecoveryGuidance != "" {
				fmt.Fprintln(stdout, v.CacheCutoverResult.RecoveryGuidance)
			}
		}
		if len(v.Degraded) != 0 {
			fmt.Fprintf(stdout, "degraded: %d condition(s)\n", len(v.Degraded))
		}
		return 0
	}
	v, r, err := client.Status(ctx)
	if err != nil {
		return renderRemoteError(common.json, "status", err, r.RequestID)
	}
	if common.json {
		return renderJSONMap("status", true, r.Body, nil)
	}
	var auditFields struct {
		Inspection struct {
			Usage struct {
				AuditBytes *uint64 `json:"audit_bytes"`
			} `json:"usage"`
			AuditOutput *struct {
				InFlightCalls  *uint64 `json:"in_flight_calls"`
				AbandonedCalls *uint64 `json:"abandoned_calls"`
				AbandonedBytes *uint64 `json:"abandoned_bytes"`
				MaxCalls       *uint64 `json:"max_calls"`
				MaxBytes       *uint64 `json:"max_bytes"`
				Drops          *uint64 `json:"drops"`
			} `json:"audit_output"`
			GuestReservedBytes      *uint64 `json:"plugin_guest_reserved_bytes"`
			GuestCapacityLimitBytes *uint64 `json:"plugin_guest_capacity_limit_bytes"`
			GuestFailedTeardowns    *uint64 `json:"plugin_guest_failed_teardowns"`
			GuestBlockedReason      *string `json:"plugin_guest_admission_blocked_reason"`
			GuestLiveInstances      *uint64 `json:"plugin_guest_live_instances"`
			GuestMaxInstances       *uint64 `json:"plugin_guest_max_instances"`
			GuestActualBytesState   *string `json:"plugin_guest_actual_bytes_state"`
			GuestReservationScope   *string `json:"plugin_guest_reservation_scope"`
		} `json:"inspection"`
	}
	if err := json.Unmarshal(r.Body, &auditFields); err != nil {
		return renderRemoteError(false, "status", &adminclient.TransportError{Phase: "decode", Err: err}, r.RequestID)
	}
	fmt.Fprintf(stdout, "authority: %s (%s)\n", v.ConfigAuthority, v.ConfigAuthoritySource)
	fmt.Fprintf(stdout, "config state: %s\n", emptyDash(v.ConfigState))
	fmt.Fprintf(stdout, "serving: %s\npersisted: %s\n", emptyDash(v.ServingVersion), emptyDash(v.PersistedVersion))
	fmt.Fprintf(stdout, "drift: %t\npending restart: %t\nboot_id: %s\n", v.Drift.Detected, v.PendingRestart.Pending, v.BootID)
	if v.LastApply != nil {
		fmt.Fprintf(stdout, "last apply: %s state=%s outcome=%s\n", v.LastApply.ApplyID, v.LastApply.State, emptyDash(string(v.LastApply.Outcome)))
	}
	if v.Inspection == nil {
		fmt.Fprintln(stdout, "inspection: unavailable")
	} else {
		i := v.Inspection
		fmt.Fprintf(stdout, "inspection: mode=%s byte_limit=%dB response_header_accounting_ceiling=%dB slots=%d (effective %d) queue_timeout=%s body_timeout=%s\n",
			i.Configured.Mode, i.Configured.MaxBufferedBytes, i.Configured.MaxResponseHeaderBytes,
			i.Configured.MaxConcurrentEvaluations, i.Effective.MaxConcurrentEvaluations,
			i.Configured.EvaluationQueueTimeout, i.Configured.BodyTimeout)
		fmt.Fprintf(stdout, "inspection usage: base=%dB buffer=%dB waf_state=%dB leases=%d evaluations=%d waiting=%d draining=%t request_path_integration=%s\n",
			i.Usage.BaseBytes, i.Usage.BufferBytes, i.Usage.WAFStateBytes, i.ActiveLeases,
			i.ActiveEvaluations, i.WaitingEvaluations, i.Draining, i.RequestPathIntegration)
		guest := auditFields.Inspection
		reserved, capacityLimit := "unavailable", "unavailable"
		liveInstances, maxInstances := "unavailable", "unavailable"
		actualState, reservationScope := "unavailable", "unavailable"
		failedTeardowns, blockedReason := "unavailable", "unavailable"
		if guest.GuestReservedBytes != nil {
			reserved = fmt.Sprintf("%dB", *guest.GuestReservedBytes)
		}
		if guest.GuestCapacityLimitBytes != nil {
			capacityLimit = fmt.Sprintf("%dB", *guest.GuestCapacityLimitBytes)
		}
		if guest.GuestLiveInstances != nil {
			liveInstances = fmt.Sprint(*guest.GuestLiveInstances)
		}
		if guest.GuestMaxInstances != nil {
			maxInstances = fmt.Sprint(*guest.GuestMaxInstances)
		}
		if guest.GuestActualBytesState != nil {
			actualState = *guest.GuestActualBytesState
		}
		if guest.GuestReservationScope != nil {
			reservationScope = *guest.GuestReservationScope
		}
		if guest.GuestFailedTeardowns != nil {
			failedTeardowns = fmt.Sprint(*guest.GuestFailedTeardowns)
		}
		if guest.GuestBlockedReason != nil {
			blockedReason = *guest.GuestBlockedReason
			if blockedReason == "" {
				blockedReason = "none"
			}
		}
		fmt.Fprintf(stdout, "inspection guest capacity: reserved=%s limit=%s live_instances=%s max_instances=%s actual_memory=%s\n",
			reserved, capacityLimit, liveInstances, maxInstances, actualState)
		fmt.Fprintf(stdout, "inspection guest admission: failed_teardowns=%s blocked_reason=%s\n", failedTeardowns, blockedReason)
		fmt.Fprintf(stdout, "inspection guest reservation scope: %s\n", reservationScope)
		fmt.Fprintf(stdout, "inspection base charge: %dB (%s)\n", i.BaseChargeBytes, i.BaseChargeScope)
		switch {
		case i.MinimumRequestBytes == nil:
			fmt.Fprintln(stdout, "inspection single-request minimum: unavailable")
		case *i.MinimumRequestBytes == 0:
			fmt.Fprintln(stdout, "inspection single-request minimum: no inspected routes")
		default:
			route := i.MinimumRequestRoute
			if route == "" {
				route = "unavailable or restricted"
			}
			fmt.Fprintf(stdout, "inspection single-request minimum: %dB (limiting route: %s; not a concurrency or process-memory recommendation)\n", *i.MinimumRequestBytes, route)
		}
		if auditFields.Inspection.Usage.AuditBytes == nil {
			fmt.Fprintln(stdout, "inspection audit charge: unavailable")
		} else {
			fmt.Fprintf(stdout, "inspection audit charge: %dB\n", *auditFields.Inspection.Usage.AuditBytes)
		}
		a := auditFields.Inspection.AuditOutput
		if a == nil || a.InFlightCalls == nil || a.AbandonedCalls == nil || a.AbandonedBytes == nil ||
			a.MaxCalls == nil || a.MaxBytes == nil || a.Drops == nil {
			fmt.Fprintln(stdout, "inspection audit output: unavailable")
		} else {
			fmt.Fprintf(stdout, "inspection audit output: in_flight=%d abandoned=%d abandoned_bytes=%dB max_calls=%d byte_threshold=%dB governor_drops_since_start=%d (excludes formatter and writer failures; threshold includes in-flight bytes; one oversized record may exceed it when empty)\n",
				*a.InFlightCalls, *a.AbandonedCalls, *a.AbandonedBytes, *a.MaxCalls, *a.MaxBytes, *a.Drops)
		}
	}
	return 0
}

func cmdRemoteApply(args []string) int { return cmdRemoteMutation(args, "apply", "hot") }
func cmdRemoteStage(args []string) int { return cmdRemoteMutation(args, "stage", "stage_restart") }

type remoteMutationFlags struct {
	configFile    string
	base          string
	idem          string
	confirmAdmin  bool
	adoptExternal bool
	cacheCutover  string
	adoptMode     string
	pollTimeout   time.Duration
}

func newRemoteMutationFlagSet(command string) (*flag.FlagSet, *remoteCommon, *remoteMutationFlags) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	common := &remoteCommon{}
	opts := &remoteMutationFlags{}
	fs.StringVar(&opts.configFile, "config", "", "candidate TOML file; - reads stdin")
	fs.StringVar(&opts.base, "base-version", "", "reviewed canonical base version (required)")
	fs.StringVar(&opts.idem, "idempotency-key", "", "stable 8-128 byte [A-Za-z0-9_-] automation key")
	fs.BoolVar(&opts.confirmAdmin, "confirm-admin", false, "explicitly confirm a control-plane reachability change")
	if command == "apply" {
		fs.BoolVar(&opts.adoptExternal, "adopt-external", false, "preview and adopt the current external configuration")
		fs.StringVar(&opts.cacheCutover, "cache-cutover", "", "one-change cache behavior: retain or invalidate (live apply only)")
		fs.StringVar(&opts.adoptMode, "adopt-mode", "hot", "adoption mode when --adopt-external is set: hot or stage_restart")
	}
	fs.DurationVar(&opts.pollTimeout, "poll-timeout", adminclient.DefaultPollTimeout, "maximum local wait for a terminal transaction")
	common.bind(fs)
	return fs, common, opts
}

func cmdRemoteMutation(args []string, command, fixedMode string) int {
	fs, commonPtr, opts := newRemoteMutationFlagSet(command)
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	configFile := &opts.configFile
	base := &opts.base
	idem := &opts.idem
	confirmAdmin := &opts.confirmAdmin
	adoptExternal := &opts.adoptExternal
	cacheCutover := &opts.cacheCutover
	adoptMode := &opts.adoptMode
	pollTimeout := &opts.pollTimeout
	if *pollTimeout <= 0 {
		return renderUsageError(common.json, command, "--poll-timeout must be positive")
	}
	if *cacheCutover != "" && *adoptExternal {
		return renderUsageError(common.json, command, "--cache-cutover is available only for a live configuration apply; use reload_policy for a staged restart")
	}
	if *adoptExternal {
		if *configFile != "" {
			return renderUsageError(common.json, command, "--config cannot be used with --adopt-external")
		}
		return runAdoption(client, common, *base, *idem, *adoptMode, *pollTimeout)
	}
	if *base == "" {
		return renderUsageError(common.json, command, "--base-version is required")
	}
	candidate, err := readCandidate(*configFile)
	if err != nil {
		return renderUsageError(common.json, command, err.Error())
	}
	prepared, err := client.PrepareApply(candidate, *base, fixedMode, *idem, *confirmAdmin, *cacheCutover)
	if err != nil {
		return renderUsageError(common.json, command, err.Error())
	}
	return executeMutation(client, common, command, prepared, *pollTimeout)
}

func runAdoption(client *adminclient.Client, common remoteCommon, base, idem, mode string, pollTimeout time.Duration) int {
	if mode != "hot" && mode != "stage_restart" {
		return renderUsageError(common.json, "apply", "--adopt-mode must be hot or stage_restart")
	}
	ctx, cancel := remoteContext()
	defer cancel()
	previewReq := adminclient.AdoptRequest{BaseVersion: base, Mode: mode}
	preview, err := client.AdoptPreview(ctx, previewReq)
	if err != nil {
		return renderRemoteError(common.json, "apply", err, preview.RequestID)
	}
	var p struct {
		ObservedDigest  string `json:"observed_digest"`
		BaseVersion     string `json:"base_version"`
		RestartRequired bool   `json:"restart_required"`
		Diff            *struct {
			Warnings []string `json:"warnings"`
		} `json:"diff"`
		Lint []struct {
			Severity string `json:"severity"`
			Summary  string `json:"summary"`
		} `json:"lint"`
	}
	if err := json.Unmarshal(preview.Body, &p); err != nil {
		return renderRemoteError(common.json, "apply", err, preview.RequestID)
	}
	observed := p.ObservedDigest
	previewBase := p.BaseVersion
	if previewBase == "" {
		previewBase = base
	}
	if previewBase == "" || observed == "" {
		return renderUsageError(common.json, "apply", "adoption preview did not return base_version and observed_digest")
	}
	if base != "" && previewBase != base {
		return renderUsageError(common.json, "apply", "adoption preview base_version differs from --base-version; re-review before applying")
	}
	if !common.json {
		fmt.Fprintf(stdout, "adoption preview: base=%s restart_required=%v\n", previewBase, p.RestartRequired)
	}
	if p.Diff != nil {
		for _, warning := range p.Diff.Warnings {
			fmt.Fprintf(stderr, "adoption preview warning: %s\n", warning)
		}
	}
	for _, diagnostic := range p.Lint {
		if diagnostic.Severity == "warning" {
			fmt.Fprintf(stderr, "adoption preview warning: %s\n", diagnostic.Summary)
		}
	}
	prepared, err := client.PrepareAdopt(adminclient.AdoptRequest{BaseVersion: previewBase, ObservedDigest: observed, Mode: mode, Confirm: true}, idem)
	if err != nil {
		return renderUsageError(common.json, "apply", err.Error())
	}
	return executeMutationWithContext(ctx, client, common, "apply", prepared, pollTimeout)
}

type remoteRollbackFlags struct {
	historyID           string
	base                string
	diagnosisVersion    string
	diagnosisBootID     string
	diagnosisGeneration uint64
	idem                string
	confirmAdmin        bool
	cacheCutover        string
	pollTimeout         time.Duration
}

func newRemoteRollbackFlagSet() (*flag.FlagSet, *remoteCommon, *remoteRollbackFlags) {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	common := &remoteCommon{}
	opts := &remoteRollbackFlags{}
	fs.StringVar(&opts.historyID, "history-id", "", "history revision to restore")
	fs.StringVar(&opts.base, "base-version", "", "reviewed canonical base version; must match preview when supplied")
	fs.StringVar(&opts.diagnosisVersion, "diagnosis-serving-version", "", "serving_version from the managed disk diagnosis")
	fs.StringVar(&opts.diagnosisBootID, "diagnosis-boot-id", "", "boot_id from the managed disk diagnosis")
	fs.Uint64Var(&opts.diagnosisGeneration, "diagnosis-generation", 0, "generation from the managed disk diagnosis")
	fs.StringVar(&opts.idem, "idempotency-key", "", "stable 8-128 byte [A-Za-z0-9_-] automation key")
	fs.BoolVar(&opts.confirmAdmin, "confirm-admin", false, "explicitly confirm a control-plane reachability change")
	fs.StringVar(&opts.cacheCutover, "cache-cutover", "", "one-change cache behavior: retain or invalidate")
	fs.DurationVar(&opts.pollTimeout, "poll-timeout", adminclient.DefaultPollTimeout, "maximum local wait for a terminal transaction")
	common.bind(fs)
	return fs, common, opts
}

func cmdRemoteRollback(args []string) int {
	fs, commonPtr, opts := newRemoteRollbackFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	historyID := &opts.historyID
	base := &opts.base
	idem := &opts.idem
	confirmAdmin := &opts.confirmAdmin
	cacheCutover := &opts.cacheCutover
	pollTimeout := &opts.pollTimeout
	if *historyID == "" {
		return renderUsageError(common.json, "rollback", "--history-id is required")
	}
	hasDiagnosisBinding := opts.diagnosisVersion != "" || opts.diagnosisBootID != "" || opts.diagnosisGeneration != 0
	var review *adminapi.HistoryDiagnosisReview
	if hasDiagnosisBinding {
		if strings.TrimSpace(opts.diagnosisVersion) == "" || strings.TrimSpace(opts.diagnosisBootID) == "" ||
			opts.diagnosisGeneration == 0 || strings.TrimSpace(*base) == "" {
			return renderUsageError(common.json, "rollback",
				"diagnosis-bound rollback requires --diagnosis-serving-version, --diagnosis-boot-id, --diagnosis-generation, and --base-version")
		}
		review = &adminapi.HistoryDiagnosisReview{
			ServingVersion: strings.TrimSpace(opts.diagnosisVersion),
			BootID:         strings.TrimSpace(opts.diagnosisBootID),
			Generation:     opts.diagnosisGeneration,
			Authority:      "managed",
		}
	}
	ctx, cancel := remoteContext()
	defer cancel()
	var preview adminclient.RawResponse
	var err error
	if review != nil {
		preview, err = client.HistoryDiffForDiagnosis(ctx, *historyID, *review, *base, *cacheCutover)
	} else {
		preview, err = client.HistoryDiff(ctx, *historyID, *cacheCutover)
	}
	if err != nil {
		return renderRemoteError(common.json, "rollback", err, preview.RequestID)
	}
	var p map[string]any
	if err := json.Unmarshal(preview.Body, &p); err != nil {
		return renderRemoteError(common.json, "rollback", err, preview.RequestID)
	}
	previewBase, _ := p["base_version"].(string)
	if previewBase == "" {
		return renderUsageError(common.json, "rollback", "rollback preview did not return base_version")
	}
	if *base != "" && *base != previewBase {
		return renderUsageError(common.json, "rollback", "preview base_version differs from --base-version; re-review before rollback")
	}
	if !common.json {
		fmt.Fprintf(stdout, "rollback preview for %s against base %s\n", *historyID, previewBase)
	}
	var prepared adminclient.PreparedMutation
	if review != nil {
		prepared, err = client.PrepareRollbackForDiagnosis(
			*historyID, previewBase, *idem, *confirmAdmin, *review, *cacheCutover,
		)
	} else {
		prepared, err = client.PrepareRollback(*historyID, previewBase, *idem, *confirmAdmin, *cacheCutover)
	}
	if err != nil {
		return renderUsageError(common.json, "rollback", err.Error())
	}
	return executeMutationWithContext(ctx, client, common, "rollback", prepared, *pollTimeout)
}

func executeMutation(client *adminclient.Client, common remoteCommon, command string, prepared adminclient.PreparedMutation, pollTimeout time.Duration) int {
	ctx, cancel := remoteContext()
	defer cancel()
	return executeMutationWithContext(ctx, client, common, command, prepared, pollTimeout)
}

func executeMutationWithContext(ctx context.Context, client *adminclient.Client, common remoteCommon, command string, prepared adminclient.PreparedMutation, pollTimeout time.Duration) int {
	status, _, err := client.Status(ctx)
	if err != nil {
		return renderRemoteError(common.json, command, err, "")
	}
	if common.verbose && !common.json {
		fmt.Fprintf(stderr, "operation=%s phase=submit boot_id=%s\n", prepared.Operation.ID, status.BootID)
	}
	v, r, err := client.Mutate(ctx, prepared, status.BootID)
	if err != nil {
		return renderRemoteError(common.json, command, err, r.RequestID)
	}
	if !v.Terminal {
		if v.ApplyID == "" {
			return renderRemoteError(common.json, command, &adminclient.TransportError{Phase: "decode", Err: errors.New("non-terminal response omitted apply_id")}, r.RequestID)
		}
		if common.verbose && !common.json {
			fmt.Fprintf(stderr, "operation=%s phase=poll apply_id=%s\n", prepared.Operation.ID, v.ApplyID)
		}
		terminal, pollRaw, pollErr := client.Poll(ctx, v.ApplyID, status.BootID, pollTimeout)
		if pollErr != nil {
			if !common.json {
				fmt.Fprintf(stderr, "local wait ended; server transaction was not cancelled; inspect with: jul status --apply-id %s --endpoint <endpoint>\n", v.ApplyID)
			}
			return renderMutationWaitError(common.json, command, pollErr, v.ApplyID, prepared.IdempotencyKey, pollRaw.RequestID)
		}
		return renderTerminal(common, command, string(terminal.Outcome), terminal.Restored, terminal.RestoreError, terminal.Degraded, terminal.ApplyID, prepared.IdempotencyKey, terminal.BootID, pollRaw.Body)
	}
	return renderTerminal(common, command, string(v.Outcome), v.Restored, v.RestoreError, v.Degraded, v.ApplyID, prepared.IdempotencyKey, v.BootID, r.Body)
}

func newRemoteExportFlagSet() (*flag.FlagSet, *remoteCommon) {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	common := &remoteCommon{}
	common.bind(fs)
	return fs, common
}

func cmdRemoteExport(args []string) int {
	fs, commonPtr := newRemoteExportFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	ctx, cancel := remoteContext()
	defer cancel()
	r, err := client.Export(ctx)
	if err != nil {
		return renderRemoteError(common.json, "export", err, r.RequestID)
	}
	if common.json {
		return renderJSONMap("export", true, r.Body, nil)
	}
	_, _ = stdout.Write(r.Body)
	if len(r.Body) == 0 || r.Body[len(r.Body)-1] != '\n' {
		fmt.Fprintln(stdout)
	}
	return 0
}

func newRemoteDiagnosticsFlagSet() (*flag.FlagSet, *remoteCommon) {
	fs := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	common := &remoteCommon{}
	common.bind(fs)
	return fs, common
}

func cmdRemoteDiagnostics(args []string) int {
	fs, commonPtr := newRemoteDiagnosticsFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	ctx, cancel := remoteContext()
	defer cancel()
	status, sr, err := client.Status(ctx)
	if err != nil {
		return renderRemoteError(common.json, "diagnostics", err, sr.RequestID)
	}
	caps, cr, err := client.Capabilities(ctx)
	if err != nil {
		return renderRemoteError(common.json, "diagnostics", err, cr.RequestID)
	}
	if common.json {
		obj := map[string]any{"command": "diagnostics", "ok": true, "scope": "status_and_capabilities", "status": status, "capabilities": caps, "error": nil}
		return writeJSON(obj, 0)
	}
	fmt.Fprintln(stdout, "remote diagnostics (v1 reduced scope: status + capabilities; no support-bundle endpoint)")
	fmt.Fprintf(stdout, "authority: %s (%s), config_state=%s, drift=%t, pending_restart=%t\n", status.ConfigAuthority, status.ConfigAuthoritySource, emptyDash(status.ConfigState), status.Drift.Detected, status.PendingRestart.Pending)
	fmt.Fprintf(stdout, "api=%s schema=%d boot_id=%s external_endpoints=%d\n", caps.APIVersion, caps.ConfigSchemaVersion, caps.BootID, len(caps.Endpoints))
	return 0
}

func newRemotePostconditionFlagSet() (*flag.FlagSet, *remoteCommon, *string) {
	fs := flag.NewFlagSet("postcondition", flag.ContinueOnError)
	common := &remoteCommon{}
	file := fs.String("file", "", "postcondition JSON file (or plan JSON containing .sharing.postcondition); - reads stdin")
	common.bind(fs)
	return fs, common, file
}

func cmdRemotePostcondition(args []string) int {
	fs, commonPtr, file := newRemotePostconditionFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	if strings.TrimSpace(*file) == "" {
		return renderUsageError(common.json, "postcondition", "--file is required (use - for stdin)")
	}
	raw, err := readCandidate(*file)
	if err != nil {
		return renderUsageError(common.json, "postcondition", err.Error())
	}
	payload, err := extractPostconditionPayload(raw)
	if err != nil {
		return renderUsageError(common.json, "postcondition", err.Error())
	}
	ctx, cancel := remoteContext()
	defer cancel()
	r, err := client.EvaluatePostcondition(ctx, payload)
	if err != nil {
		return renderRemoteError(common.json, "postcondition", err, r.RequestID)
	}
	if common.json {
		return renderJSONMap("postcondition", true, r.Body, nil)
	}
	var obj map[string]any
	if err := json.Unmarshal(r.Body, &obj); err == nil {
		fmt.Fprintf(stdout, "result: %v\n", obj["result"])
		fmt.Fprintf(stdout, "candidate: %v — %v\n", obj["candidate"], obj["candidate_summary"])
		fmt.Fprintf(stdout, "access: %v — %v\n", obj["access"], obj["access_summary"])
		if sv, ok := obj["serving_version"].(string); ok && sv != "" {
			fmt.Fprintf(stdout, "serving version: %s\n", sv)
		}
		if s, ok := obj["summary"].(string); ok && s != "" {
			fmt.Fprintf(stdout, "summary: %s\n", s)
		}
		if g, ok := obj["recovery_guidance"].(string); ok && g != "" {
			fmt.Fprintf(stdout, "next step: %s\n", g)
		}
	}
	return 0
}

func extractPostconditionPayload(raw []byte) ([]byte, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("invalid postcondition JSON: %w", err)
	}
	// Accept either a direct postcondition object or a plan output carrying .sharing.postcondition.
	if sharing, ok := top["sharing"].(map[string]any); ok {
		if post, ok := sharing["postcondition"].(map[string]any); ok {
			top = post
		}
	} else if post, ok := top["postcondition"].(map[string]any); ok {
		top = post
	}
	if status, _ := top["status"].(string); status == "unavailable" {
		reason, _ := top["unavailable_reason"].(string)
		return nil, fmt.Errorf("postcondition is unavailable (%s)", reason)
	}
	keyID, _ := top["key_id"].(string)
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("postcondition JSON is missing key_id")
	}
	clean := map[string]any{
		"postcondition_version":   top["postcondition_version"],
		"key_id":                  top["key_id"],
		"base_config_digest":      top["base_config_digest"],
		"candidate_config_digest": top["candidate_config_digest"],
		"repeatable":              top["repeatable"],
		"entries":                 top["entries"],
	}
	return json.Marshal(clean)
}

func renderTerminal(common remoteCommon, command, outcome string, restored bool, restoreError string, degraded []adminapi.Degradation, applyID, idemKey, bootID string, raw []byte) int {
	exit, terminal := adminclient.OutcomeExit(outcome, restored, restoreError, degraded)
	if !terminal {
		return renderRemoteError(common.json, command, &adminclient.TransportError{Phase: "decode", Err: fmt.Errorf("unknown or non-terminal outcome %q", outcome)}, "")
	}
	if common.json {
		var obj map[string]any
		_ = json.Unmarshal(raw, &obj)
		if obj == nil {
			obj = map[string]any{}
		}
		obj["command"] = command
		obj["ok"] = exit == 0 || exit == 3 || exit == 4
		obj["idempotency_key"] = idemKey
		obj["error"] = nil
		return writeJSON(obj, exit)
	}
	fmt.Fprintf(stdout, "%s: outcome=%s apply_id=%s\n", command, outcome, emptyDash(applyID))
	var cutover adminapi.ConfigApplyResponse
	if json.Unmarshal(raw, &cutover) == nil && cutover.CacheCutoverResult != nil {
		fmt.Fprintf(stdout, "cache cutover: %s (effectiveness=%s, failed=%d, remaining=%d)\n", cutover.CacheCutoverState, cutover.CacheCutoverResult.InvalidationEffective, cutover.CacheCutoverResult.FailedEntries, cutover.CacheCutoverResult.RemainingEntries)
		if cutover.CacheCutoverResult.RecoveryGuidance != "" {
			fmt.Fprintln(stdout, cutover.CacheCutoverResult.RecoveryGuidance)
		}
	}
	if outcome == "no_change" {
		fmt.Fprintln(stdout, "Configuration is already effective; no runtime generation change was required.")
	}
	if len(degraded) != 0 {
		fmt.Fprintf(stdout, "degraded: %d condition(s); inspect JSON/status before continuing\n", len(degraded))
	}
	if exit == 3 {
		fmt.Fprintln(stdout, "configuration is not yet serving; restart/convergence is required")
	}
	if bootID != "" && common.verbose {
		fmt.Fprintf(stderr, "operation=%s phase=terminal boot_id=%s\n", command, bootID)
	}
	return exit
}

func renderRawSuccess(common remoteCommon, command string, r adminclient.RawResponse, summary string) int {
	if common.json {
		return renderJSONMap(command, true, r.Body, nil)
	}
	fmt.Fprintln(stdout, summary)
	var obj map[string]any
	if json.Unmarshal(r.Body, &obj) == nil {
		for _, key := range []string{"base_version", "current_version", "valid", "restart_required", "config_state", "outcome"} {
			if value, ok := obj[key]; ok {
				fmt.Fprintf(stdout, "%s: %v\n", strings.ReplaceAll(key, "_", " "), value)
			}
		}
		renderConfigLifecycle(obj["lifecycle"])
		if diff, ok := obj["diff"].(map[string]any); ok {
			if summary, ok := diff["summary"].(string); ok && summary != "" {
				fmt.Fprintf(stdout, "diff: %s\n", summary)
			}
			if warnings, ok := diff["warnings"].([]any); ok {
				for _, warning := range warnings {
					if message, ok := warning.(string); ok && message != "" {
						fmt.Fprintf(stdout, "warning: %s\n", message)
					}
				}
			}
			if affected, ok := diff["affected"].([]any); ok && len(affected) > 0 {
				const visibleAffectedLimit = 20
				visible := affected
				if len(visible) > visibleAffectedLimit {
					visible = visible[:visibleAffectedLimit]
				}
				names := make([]string, 0, len(visible))
				for _, item := range visible {
					if name, ok := item.(string); ok && name != "" {
						names = append(names, name)
					}
				}
				fmt.Fprintf(stdout, "affected: %s", strings.Join(names, ", "))
				if len(affected) > len(visible) {
					fmt.Fprintf(stdout, " (and %d more)", len(affected)-len(visible))
				}
				fmt.Fprintln(stdout)
			}
			renderConfigExplanations(diff)
		}
		if findings, ok := obj["validation_errors"].([]any); ok && len(findings) != 0 {
			fmt.Fprintf(stdout, "validation findings: %d\n", len(findings))
		}
		if sharing, ok := obj["sharing"].(map[string]any); ok {
			if entries, ok := sharing["entries"].([]any); ok && len(entries) != 0 {
				fmt.Fprintf(stdout, "sharing entries affected: %d (requires acknowledgement: %v)\n", len(entries), sharing["requires_acknowledgement"])
			}
			if post, ok := sharing["postcondition"].(map[string]any); ok {
				if st, _ := post["status"].(string); st == "available" {
					fmt.Fprintf(stdout, "postcondition: available (key_id=%v)\n", post["key_id"])
				} else if st != "" {
					fmt.Fprintf(stdout, "postcondition: %s (%v)\n", st, post["unavailable_reason"])
				}
			}
		}
	}
	if common.verbose && r.RequestID != "" {
		fmt.Fprintf(stderr, "operation=%s request_id=%s\n", command, r.RequestID)
	}
	return 0
}

func renderConfigExplanations(diff map[string]any) {
	entries, ok := diff["explanations"].([]any)
	if !ok {
		fmt.Fprintln(stdout, "No consequence explanations were returned; this does not establish that the candidate has no consequences.")
		return
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind, _ := entry["kind"].(string)
		scope, _ := entry["scope"].(string)
		message, _ := entry["message"].(string)
		if message == "" {
			continue
		}
		if kind == "" {
			kind = "information"
		}
		if scope != "" {
			fmt.Fprintf(stdout, "consequence (%s, %s): %s\n", kind, scope, message)
		} else {
			fmt.Fprintf(stdout, "consequence (%s): %s\n", kind, message)
		}
		if state, _ := entry["evidence_state"].(string); state == "not_observed" {
			fmt.Fprintln(stdout, "  evidence: not observed")
		}
		if action, _ := entry["next_action"].(string); action != "" {
			fmt.Fprintf(stdout, "  next: %s\n", action)
		}
		if documentation, _ := entry["documentation"].(string); documentation != "" {
			fmt.Fprintf(stdout, "  docs: %s\n", documentation)
		}
	}
}

func renderConfigLifecycle(raw any) {
	lifecycle, ok := raw.(map[string]any)
	if !ok {
		return
	}
	canHot, _ := lifecycle["can_apply_hot"].(bool)
	canStage, _ := lifecycle["can_stage_restart"].(bool)
	switch {
	case canHot && canStage:
		fmt.Fprintln(stdout, "apply mode: hot apply or stage_restart is available; lifecycle applies to the whole candidate")
	case canHot:
		fmt.Fprintln(stdout, "apply mode: hot apply is available")
	case canStage:
		fmt.Fprintln(stdout, "apply mode: stage_restart; the saved candidate is not serving until restart")
	default:
		fmt.Fprintln(stdout, "apply mode: unavailable; review validation and lifecycle findings")
	}
}

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ",") }

func (m *multiStringFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

type remoteCachePurgeFlags struct {
	preview        bool
	operationID    string
	kind           string
	urlFlag        string
	hostFlag       string
	uriFlag        string
	prefixFlag     string
	globFlag       string
	tags           multiStringFlag
	tagMatch       string
	routeID        string
	keyFlag        string
	allFlag        bool
	previewToken   string
	diagnosisToken string
	confirmBroad   bool
	retryOpID      string
	idem           string
	includeSamples bool
	maxScan        int
	timeoutMS      int
}

func newRemoteCachePurgeFlagSet(name string) (*flag.FlagSet, *remoteCommon, *remoteCachePurgeFlags) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	common := &remoteCommon{}
	opts := &remoteCachePurgeFlags{}
	fs.BoolVar(&opts.preview, "preview", false, "non-destructively preview the cache invalidation scope")
	fs.BoolVar(&opts.preview, "preview-only", false, "alias for --preview")
	fs.StringVar(&opts.operationID, "operation-id", "", "look up a cache invalidation operation by id")
	fs.StringVar(&opts.kind, "kind", "", "explicit selector kind (exact_url, prefix, glob, tag, host, key, all)")
	fs.StringVar(&opts.urlFlag, "url", "", "exact public URL (http(s)://host[:port]/path[?query])")
	fs.StringVar(&opts.hostFlag, "host", "", "target host authority (host[:port])")
	fs.StringVar(&opts.uriFlag, "uri", "", "exact origin-form /path[?query] (with --host)")
	fs.StringVar(&opts.prefixFlag, "prefix", "", "segment-bounded path prefix starting with '/' (with --host)")
	fs.StringVar(&opts.globFlag, "glob", "", "bounded anchored path glob starting with '/' (with --host)")
	fs.Var(&opts.tags, "tag", "grouping tag (repeatable or comma-separated; with --host)")
	fs.StringVar(&opts.tagMatch, "tag-match", "", "multi-tag match mode: any (default) or all")
	fs.StringVar(&opts.routeID, "route-id", "", "optional durable route_id scope")
	fs.StringVar(&opts.keyFlag, "key", "", "legacy exact internal cache key (METHOD\\nhost\\nrequest_uri)")
	fs.BoolVar(&opts.allFlag, "all", false, "purge the entire node cache")
	fs.StringVar(&opts.previewToken, "preview-token", "", "bind execution to a reviewed preview_token")
	fs.StringVar(&opts.diagnosisToken, "diagnosis-token", "", "bind --preview to a cache diagnosis review token")
	fs.BoolVar(&opts.confirmBroad, "confirm-broad", false, "explicitly confirm a broad (>= 100 matched resources, truncated scan, host, or all) cache purge")
	fs.StringVar(&opts.retryOpID, "retry-operation-id", "", "retry an incomplete/canceled operation at its original fence")
	fs.StringVar(&opts.idem, "idempotency-key", "", "optional 8-128 byte [A-Za-z0-9_-] automation key (must be original key on an operation-ID retry)")
	fs.BoolVar(&opts.includeSamples, "include-samples", false, "include bounded resource samples in preview")
	fs.IntVar(&opts.maxScan, "max-scan-entries", 0, "optional preview scan limit (0 uses server default)")
	fs.IntVar(&opts.timeoutMS, "operation-timeout-ms", 0, "optional server operation timeout in milliseconds (0 uses server default)")
	common.bind(fs)
	return fs, common, opts
}

func cmdRemoteCache(args []string) int {
	if len(args) > 0 && args[0] == "inspect" {
		return cmdRemoteCacheInspect(args[1:])
	}
	command := "cache"
	if len(args) > 0 && args[0] == "purge" {
		command = "cache purge"
		args = args[1:]
	}
	fs, commonPtr, opts := newRemoteCachePurgeFlagSet(command)
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	if opts.diagnosisToken != "" && (!opts.preview || opts.operationID != "") {
		return renderUsageError(common.json, "cache", "--diagnosis-token requires --preview")
	}
	preview := &opts.preview
	operationID := &opts.operationID
	kind := &opts.kind
	urlFlag := &opts.urlFlag
	hostFlag := &opts.hostFlag
	uriFlag := &opts.uriFlag
	prefixFlag := &opts.prefixFlag
	globFlag := &opts.globFlag
	tags := opts.tags
	tagMatch := &opts.tagMatch
	routeID := &opts.routeID
	keyFlag := &opts.keyFlag
	allFlag := &opts.allFlag
	previewToken := &opts.previewToken
	confirmBroad := &opts.confirmBroad
	retryOpID := &opts.retryOpID
	idem := &opts.idem
	includeSamples := &opts.includeSamples
	maxScan := &opts.maxScan
	timeoutMS := &opts.timeoutMS

	ctx, cancel := remoteContext()
	defer cancel()

	if strings.TrimSpace(*operationID) != "" {
		if *preview || *urlFlag != "" || *hostFlag != "" || *uriFlag != "" || *prefixFlag != "" || *globFlag != "" || len(tags) > 0 || *keyFlag != "" || *routeID != "" || *allFlag {
			return renderUsageError(common.json, "cache", "--operation-id cannot be combined with selector or --preview flags")
		}
		v, r, err := client.CachePurgeOperation(ctx, strings.TrimSpace(*operationID))
		if err != nil {
			return renderRemoteError(common.json, "cache", err, r.RequestID)
		}
		exit := adminclient.CachePurgeExit(v)
		if common.json {
			return renderCacheJSON("cache", exit == 0 || exit == 4, exit, r.Body)
		}
		renderCachePurgeHuman(v)
		return exit
	}

	resolvedKind := strings.ToLower(strings.TrimSpace(*kind))
	if resolvedKind == "" {
		switch {
		case *allFlag:
			resolvedKind = "all"
		case *keyFlag != "":
			resolvedKind = "key"
		case *urlFlag != "" || *uriFlag != "":
			resolvedKind = "exact_url"
		case *prefixFlag != "":
			resolvedKind = "prefix"
		case *globFlag != "":
			resolvedKind = "glob"
		case len(tags) > 0:
			resolvedKind = "tag"
		case *hostFlag != "" || *routeID != "":
			resolvedKind = "host"
		default:
			return renderUsageError(common.json, "cache", "a cache selector is required (--url, --host with --prefix/--glob/--tag, --host, --key, or --all)")
		}
	}

	sel := adminapi.CacheSelector{
		Kind:     resolvedKind,
		Host:     *hostFlag,
		URL:      *urlFlag,
		URI:      *uriFlag,
		Prefix:   *prefixFlag,
		Pattern:  *globFlag,
		Tags:     tags,
		TagMatch: *tagMatch,
		Key:      *keyFlag,
		RouteID:  *routeID,
		All:      *allFlag || resolvedKind == "all",
	}

	if *preview {
		v, r, err := client.CachePurgePreview(ctx, adminapi.CachePurgePreviewRequest{
			Selector:       sel,
			MaxScanEntries: *maxScan,
			IncludeSamples: *includeSamples,
			DiagnosisToken: opts.diagnosisToken,
		})
		if err != nil {
			return renderRemoteError(common.json, "cache", err, r.RequestID)
		}
		if common.json {
			return renderCacheJSON("cache", true, 0, r.Body)
		}
		fmt.Fprintf(stdout, "cache purge preview: kind=%s host=%s matched_resources=%d matched_representations=%d (accuracy=%s)\n",
			v.Selector.Kind, emptyDash(v.Selector.Host), v.MatchedResources, v.MatchedRepresentations, v.CountAccuracy)
		fmt.Fprintf(stdout, "tiers: memory=%d (%d B) disk=%d (%d B) inflight_fills=%d broad=%t\n",
			v.MemoryEntries, v.MemoryBytes, v.DiskEntries, v.DiskBytes, v.InflightFillsMatched, v.BroadScope)
		fmt.Fprintf(stdout, "preview_token: %s\n", v.PreviewToken)
		for _, w := range v.Warnings {
			fmt.Fprintf(stdout, "warning [%s/%s]: %s\n", w.Severity, w.Code, w.Summary)
		}
		return 0
	}

	v, r, err := client.CachePurge(ctx, adminapi.CachePurgeRequest{
		Selector:         sel,
		PreviewToken:     *previewToken,
		ConfirmBroad:     *confirmBroad,
		RetryOperationID: *retryOpID,
		TimeoutMS:        *timeoutMS,
	}, *idem)
	if err != nil {
		return renderRemoteError(common.json, "cache", err, r.RequestID)
	}
	exit := adminclient.CachePurgeExit(v)
	if common.json {
		return renderCacheJSON("cache", exit == 0 || exit == 4, exit, r.Body)
	}
	renderCachePurgeHuman(v)
	return exit
}

func renderCacheJSON(command string, ok bool, exitCode int, raw []byte) int {
	var obj map[string]any
	if len(raw) != 0 {
		_ = json.Unmarshal(raw, &obj)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	obj["command"] = command
	obj["ok"] = ok
	obj["error"] = nil
	return writeJSON(obj, exitCode)
}

func renderCachePurgeHuman(v adminapi.CachePurgeResponse) {
	fmt.Fprintf(stdout, "cache purge %s: state=%s outcome=%s effective=%s\n",
		v.OperationID, v.State, v.Outcome, v.InvalidationEffective)
	fmt.Fprintf(stdout, "invalidated: resources=%d representations=%d memory_entries=%d disk_entries=%d failed=%d remaining=%d\n",
		v.InvalidatedResources, v.InvalidatedRepresentations, v.MemoryEntriesRemoved, v.DiskEntriesRemoved, v.FailedEntries, v.RemainingEntries)
	if v.RecoveryGuidance != "" {
		fmt.Fprintf(stdout, "recovery: %s\n", v.RecoveryGuidance)
	}
}

func renderJSONMap(command string, ok bool, raw []byte, errObj any) int {
	var obj map[string]any
	if len(raw) != 0 {
		_ = json.Unmarshal(raw, &obj)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	obj["command"] = command
	obj["ok"] = ok
	obj["error"] = errObj
	return writeJSON(obj, 0)
}

func renderUsageError(jsonMode bool, command, message string) int {
	if jsonMode {
		return writeJSON(map[string]any{"command": command, "ok": false, "outcome": nil, "error": map[string]any{"code": "invalid_request", "message": message}}, 2)
	}
	fmt.Fprintf(stderr, "error: %s\n", message)
	return 2
}

func renderMutationWaitError(jsonMode bool, command string, err error, applyID, idemKey, requestID string) int {
	if jsonMode {
		return writeJSON(map[string]any{"command": command, "ok": false, "outcome": nil, "apply_id": applyID, "idempotency_key": idemKey, "error": localErrorObject(err, requestID)}, localErrorExit(err))
	}
	return renderRemoteError(false, command, err, requestID)
}

func renderRemoteError(jsonMode bool, command string, err error, requestID string) int {
	exit := localErrorExit(err)
	if jsonMode {
		return writeJSON(map[string]any{"command": command, "ok": false, "outcome": nil, "error": localErrorObject(err, requestID)}, exit)
	}
	var apiErr *adminclient.APIError
	if errors.As(err, &apiErr) {
		fmt.Fprintf(stderr, "%s: %s\n", apiErr.Envelope.Error.Code, apiErr.Envelope.Error.Message)
		if ref := apiErr.Envelope.Error.Details.DiagnosisRef; ref != "" {
			fmt.Fprintf(stderr, "diagnosis_ref: %s (jul diagnose --question reload --apply-id %s)\n", ref, ref)
		}
		if apiErr.Envelope.Error.RequestID != "" {
			fmt.Fprintf(stderr, "request_id: %s\n", apiErr.Envelope.Error.RequestID)
		}
		return exit
	}
	fmt.Fprintf(stderr, "error: %v\n", err)
	return exit
}

func localErrorExit(err error) int {
	var apiErr *adminclient.APIError
	if errors.As(err, &apiErr) {
		if exit, ok := adminclient.ErrorExit(apiErr.Envelope.Error.Code); ok {
			return exit
		}
		return 9
	}
	var boot *adminclient.BootChangedError
	if errors.As(err, &boot) {
		return 5
	}
	var transport *adminclient.TransportError
	if errors.As(err, &transport) {
		if transport.Phase == "decode" {
			return 9
		}
		return 8
	}
	return 2
}

func localErrorObject(err error, requestID string) any {
	var apiErr *adminclient.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Envelope.Error
	}
	var boot *adminclient.BootChangedError
	if errors.As(err, &boot) {
		return map[string]any{"code": "boot_changed", "message": boot.Error(), "apply_id": boot.ApplyID, "previous_boot_id": boot.Previous, "current_boot_id": boot.Current}
	}
	var transport *adminclient.TransportError
	if errors.As(err, &transport) {
		return map[string]any{"code": "transport_error", "message": "remote operation failed", "phase": transport.Phase, "request_id": requestID}
	}
	return map[string]any{"code": "invalid_request", "message": err.Error()}
}

func writeJSON(v any, exit int) int {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return exit
}
func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
