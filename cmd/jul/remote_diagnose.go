// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/config"
)

type remoteDiagnoseFlags struct {
	method, scheme, host, path, listen, requestID, intended string
	question                                                string
	pool, poolScheme                                        string
	pacingDirection                                         string
	transport, streamRef                                    string
	routeID                                                 string
	windowSeconds                                           int
	eventID, traceID                                        string
	wafVerificationFile                                     string
	applyID                                                 string
	change                                                  adminapi.DiagnosisChangeReferences
	sni                                                     string
	tlsCheck                                                bool
	sentVersion, sentBoot, targetVersion, targetBoot        string
	askJul                                                  bool
	askSettings                                             string
}

func newRemoteDiagnoseFlagSet() (*flag.FlagSet, *remoteCommon, *remoteDiagnoseFlags) {
	fs := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	common := &remoteCommon{}
	f := &remoteDiagnoseFlags{}
	fs.StringVar(&f.sni, "sni", "", "TLS server name for --question tls")
	fs.BoolVar(&f.tlsCheck, "tls-check", false, "explicitly test one eligible local TLS listener without sending HTTP")
	fs.StringVar(&f.host, "host", "", "request Host (or a serving DNS name or IP for --question http3)")
	fs.StringVar(&f.path, "path", "", "request path without a query (required for request questions)")
	fs.StringVar(&f.method, "method", "GET", "request method")
	fs.StringVar(&f.scheme, "scheme", "", "request scheme: http (default) or https for TLS")
	// Empty sends no question, so the route question also works against a
	// server that predates the field.
	fs.StringVar(&f.question, "question", "", "what to diagnose: route (default), cache, upstream, traffic, pacing_pool, waf, waf_verify, reload, disk, tls, backend_tls, grpc, grpc_stream, stream, triage, lifecycle, change, auth, pressure, admission, discovery, or http3")
	fs.StringVar(&f.pool, "pool", "", "named pacing pool for --question pacing_pool, or named serving upstream")
	fs.StringVar(&f.pacingDirection, "pacing-direction", "", "download or upload for --question pacing_pool")
	fs.StringVar(&f.routeID, "route-id", "", "stable route identifier for tls, backend_tls, triage, change, auth, or long-lived diagnosis")
	fs.StringVar(&f.transport, "transport", "", "tcp or udp for L4 stream diagnosis")
	fs.StringVar(&f.streamRef, "stream-ref", "", "Jul-Stream-Reference from a native gRPC call")
	fs.IntVar(&f.windowSeconds, "window-seconds", 0, "triage sample window (5 to 60 seconds; default 10)")
	fs.StringVar(&f.poolScheme, "pool-scheme", "", "upstream transport: http (default) or https")
	fs.StringVar(&f.eventID, "event-id", "", "Jul-issued WAF event ID")
	fs.StringVar(&f.traceID, "trace-id", "", "WAF trace ID hint (not an event identity)")
	fs.StringVar(&f.wafVerificationFile, "waf-verification-file", "", "JSON references for --question waf_verify; see docs/waf.md")
	fs.StringVar(&f.applyID, "apply-id", "", "exact managed apply ID or preflight reference for --question reload or change")
	fs.StringVar(&f.change.RecoveryApplyID, "recovery-apply-id", "", "exact managed rollback receipt for --question change")
	fs.StringVar(&f.change.RestoredSourceVersion, "restored-source-version", "", "expected canonical source fingerprint after separate recovery")
	fs.Uint64Var(&f.change.PriorActivation, "prior-activation", 0, "previous same-boot activation for file-owned recovery")
	fs.Uint64Var(&f.change.RestoredActivation, "restored-activation", 0, "exact expected same-boot activation for file-owned recovery")
	fs.StringVar(&f.change.ControlRouteID, "control-route-id", "", "distinct healthy control route for --question change")
	fs.StringVar(&f.change.RouteRequestID, "route-request-id", "", "completed current request on the affected route")
	fs.StringVar(&f.change.PriorRequestID, "prior-request-id", "", "comparable completed request on the affected route before publication")
	fs.StringVar(&f.change.ControlRequestID, "control-request-id", "", "completed post-recovery request on the control route")
	fs.StringVar(&f.listen, "listen", "", "listener address, when several accept the host")
	fs.StringVar(&f.requestID, "request-id", "", "X-Request-ID the request carried")
	fs.StringVar(&f.intended, "intended-target", "", "location target or upstream name the request should reach")
	fs.StringVar(&f.sentVersion, "sent-under-version", "", "serving_version from 'jul status' before the request was sent")
	fs.StringVar(&f.sentBoot, "sent-under-boot", "", "boot_id from 'jul status' before the request was sent")
	fs.StringVar(&f.targetVersion, "target-version", "", "serving_version the diagnosis must run against")
	fs.StringVar(&f.targetBoot, "target-boot", "", "boot_id the diagnosis must run against")
	fs.BoolVar(&f.askJul, "ask", false, "continue interactively with Ask Jul using a bounded projection of this finding")
	fs.StringVar(&f.askSettings, "ask-settings", "", "private operator-local Ask Jul settings file (requires --ask)")
	common.bind(fs)
	return fs, common, f
}

func optionalTarget(version, boot string) *adminapi.DiagnosisTarget {
	if version == "" && boot == "" {
		return nil
	}
	return &adminapi.DiagnosisTarget{ServingVersion: version, BootID: boot}
}

func cmdRemoteDiagnose(args []string) int {
	fs, commonPtr, f := newRemoteDiagnoseFlagSet()
	client, code, ok := parseRemote(fs, args, commonPtr)
	if !ok {
		return code
	}
	common := *commonPtr
	question := strings.ToLower(strings.TrimSpace(f.question))
	upstreamQuestion := question == adminapi.DiagnosisQuestionUpstream
	pacingPoolQuestion := question == adminapi.DiagnosisQuestionPacingPool
	if !pacingPoolQuestion && f.pacingDirection != "" {
		return renderUsageError(common.json, "diagnose", "--pacing-direction applies to the pacing_pool question only")
	}
	if pacingPoolQuestion && (strings.TrimSpace(f.pool) == "" || (f.pacingDirection != "download" && f.pacingDirection != "upload")) {
		return renderUsageError(common.json, "diagnose", "pacing_pool requires --pool and --pacing-direction download or upload")
	}
	wafQuestion := question == adminapi.DiagnosisQuestionWAF
	wafVerifyQuestion := question == adminapi.DiagnosisQuestionWAFVerify
	reloadQuestion := question == adminapi.DiagnosisQuestionReload
	diskQuestion := question == adminapi.DiagnosisQuestionDisk
	tlsQuestion := question == adminapi.DiagnosisQuestionTLS
	backendTLSQuestion := question == adminapi.DiagnosisQuestionBackendTLS
	triageQuestion := question == adminapi.DiagnosisQuestionTriage
	changeQuestion := question == adminapi.DiagnosisQuestionChange
	authQuestion := question == adminapi.DiagnosisQuestionAuth
	pressureQuestion := question == adminapi.DiagnosisQuestionPressure
	admissionQuestion := question == adminapi.DiagnosisQuestionAdmission
	discoveryQuestion := question == adminapi.DiagnosisQuestionDiscovery
	http3Question := question == adminapi.DiagnosisQuestionHTTP3
	longLived := question == adminapi.DiagnosisQuestionGRPCStream || question == adminapi.DiagnosisQuestionStream
	if (changeQuestion || authQuestion) && strings.TrimSpace(f.routeID) == "" {
		return renderUsageError(common.json, "diagnose", "--route-id is required for the "+question+" question")
	}
	if !changeQuestion && f.change != (adminapi.DiagnosisChangeReferences{}) {
		return renderUsageError(common.json, "diagnose", "recovery references apply to the change question only")
	}
	if backendTLSQuestion && (strings.TrimSpace(f.routeID) == "") == (strings.TrimSpace(f.pool) == "") {
		return renderUsageError(common.json, "diagnose", "the backend_tls question requires exactly one of --route-id or --pool")
	}
	if !backendTLSQuestion && !tlsQuestion && !triageQuestion && !changeQuestion && !authQuestion && !longLived && strings.TrimSpace(f.routeID) != "" {
		return renderUsageError(common.json, "diagnose", "--route-id applies to tls, backend_tls, triage, change, auth, or long-lived diagnosis")
	}
	if !triageQuestion && f.windowSeconds != 0 {
		return renderUsageError(common.json, "diagnose", "--window-seconds applies to triage only")
	}
	if tlsQuestion && strings.TrimSpace(f.listen) == "" {
		return renderUsageError(common.json, "diagnose", "--listen is required for the tls question")
	}
	if admissionQuestion && strings.TrimSpace(f.listen) == "" {
		return renderUsageError(common.json, "diagnose", "--listen is required for the admission question")
	}
	if f.tlsCheck && strings.TrimSpace(f.sni) == "" {
		return renderUsageError(common.json, "diagnose", "--sni is required for --tls-check")
	}
	if !tlsQuestion && (f.sni != "" || f.tlsCheck) {
		return renderUsageError(common.json, "diagnose", "--sni and --tls-check apply to the tls question only")
	}
	if reloadQuestion {
		methodProvided := false
		fs.Visit(func(flag *flag.Flag) {
			if flag.Name == "method" {
				methodProvided = true
			}
		})
		if strings.TrimSpace(f.applyID) == "" {
			return renderUsageError(common.json, "diagnose", "--apply-id is required for the reload question")
		}
		if f.host != "" || f.path != "" || f.listen != "" || f.requestID != "" || f.intended != "" ||
			f.pool != "" || f.poolScheme != "" || f.eventID != "" || f.traceID != "" ||
			f.sentVersion != "" || f.sentBoot != "" || methodProvided || f.scheme != "" {
			return renderUsageError(common.json, "diagnose", "the reload question accepts only --apply-id and an optional target")
		}
	} else if !changeQuestion && strings.TrimSpace(f.applyID) != "" {
		return renderUsageError(common.json, "diagnose", "--apply-id applies to the reload or change question")
	}
	if diskQuestion && (strings.TrimSpace(f.requestID) != "" || strings.TrimSpace(f.intended) != "" ||
		strings.TrimSpace(f.sentVersion) != "" || strings.TrimSpace(f.sentBoot) != "" ||
		strings.TrimSpace(f.pool) != "" || strings.TrimSpace(f.poolScheme) != "" ||
		strings.TrimSpace(f.eventID) != "" || strings.TrimSpace(f.traceID) != "") {
		return renderUsageError(common.json, "diagnose", "the disk question accepts only a route request and an optional target")
	}
	if (upstreamQuestion || discoveryQuestion) && strings.TrimSpace(f.pool) == "" {
		return renderUsageError(common.json, "diagnose", "--pool is required for the "+question+" question")
	}
	standalone := reloadQuestion || wafQuestion || wafVerifyQuestion || tlsQuestion || backendTLSQuestion || triageQuestion || authQuestion ||
		pressureQuestion || admissionQuestion || discoveryQuestion || http3Question || longLived || pacingPoolQuestion || upstreamQuestion && strings.TrimSpace(f.requestID) == ""
	if !standalone && (strings.TrimSpace(f.host) == "" || strings.TrimSpace(f.path) == "") {
		return renderUsageError(common.json, "diagnose", "--host and --path are required")
	}
	if question == adminapi.DiagnosisQuestionTraffic && strings.TrimSpace(f.requestID) == "" {
		return renderUsageError(common.json, "diagnose", "--request-id is required for the traffic question")
	}
	if question == adminapi.DiagnosisQuestionGRPC && strings.TrimSpace(f.requestID) == "" {
		return renderUsageError(common.json, "diagnose", "--request-id is required for the grpc question")
	}
	if question == adminapi.DiagnosisQuestionLifecycle && (strings.TrimSpace(f.requestID) == "" || f.intended != "") {
		return renderUsageError(common.json, "diagnose", "the lifecycle question requires --request-id and does not take --intended-target")
	}
	if (f.wafVerificationFile != "") != wafVerifyQuestion {
		return renderUsageError(common.json, "diagnose", "--question waf_verify requires --waf-verification-file (and vice versa)")
	}
	if wafQuestion {
		n := 0
		for _, id := range []string{f.eventID, f.traceID, f.requestID} {
			if strings.TrimSpace(id) != "" {
				n++
			}
		}
		if n != 1 {
			return renderUsageError(common.json, "diagnose", "the waf question requires exactly one of --event-id, --request-id or --trace-id")
		}
	}
	if (f.askSettings != "" && !f.askJul) || (f.askJul && common.json) {
		return renderUsageError(common.json, "diagnose", "--ask-settings requires --ask, and --ask cannot be combined with --json")
	}
	req := adminapi.DiagnoseRequest{
		Question: f.question, Method: f.method, Scheme: f.scheme, Host: f.host, Path: f.path, Listen: f.listen,
		RequestID: f.requestID, IntendedTarget: f.intended,
		SentUnder: optionalTarget(f.sentVersion, f.sentBoot),
		Target:    optionalTarget(f.targetVersion, f.targetBoot),
		Pool:      f.pool, PoolScheme: f.poolScheme, PacingDirection: f.pacingDirection,
		EventID: f.eventID, TraceID: f.traceID, ApplyID: f.applyID, SNI: f.sni, TLSCheck: f.tlsCheck,
		RouteID: f.routeID, WindowSec: f.windowSeconds,
		Transport: f.transport, StreamRef: f.streamRef,
	}
	if changeQuestion {
		req.Change = &f.change
	}
	if standalone {
		req.Method = ""
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "method" {
				req.Method = f.Value.String()
			}
		})
	}
	if f.askJul && !adminapi.AllowsDiagnosisHandoff(question) {
		return renderUsageError(common.json, "diagnose", "this question does not support --ask")
	}
	ctx, cancel := remoteContext()
	defer cancel()
	if wafVerifyQuestion {
		raw, readErr := config.ReadBoundedRegularFile(ctx, f.wafVerificationFile, 16<<10, false)
		if readErr != nil || json.Unmarshal(raw, &req.WAFVerification) != nil || req.WAFVerification == nil {
			return renderUsageError(common.json, "diagnose", "cannot read a bounded WAF verification JSON object")
		}
	}
	d, r, err := client.Diagnose(ctx, req)
	if err != nil {
		if errors.Is(err, context.Canceled) && !common.json {
			fmt.Fprintln(stderr, "diagnose: cancelled before a finding was produced; nothing was changed.")
			return 130
		}
		return renderRemoteError(common.json, "diagnose", err, r.RequestID)
	}
	switch question {
	case adminapi.DiagnosisQuestionUpstream, adminapi.DiagnosisQuestionTraffic, adminapi.DiagnosisQuestionPacingPool, adminapi.DiagnosisQuestionWAF, adminapi.DiagnosisQuestionReload, adminapi.DiagnosisQuestionDisk, adminapi.DiagnosisQuestionTLS, adminapi.DiagnosisQuestionBackendTLS, adminapi.DiagnosisQuestionGRPC, adminapi.DiagnosisQuestionTriage, adminapi.DiagnosisQuestionLifecycle, adminapi.DiagnosisQuestionChange, adminapi.DiagnosisQuestionAuth,
		adminapi.DiagnosisQuestionPressure, adminapi.DiagnosisQuestionAdmission, adminapi.DiagnosisQuestionDiscovery,
		adminapi.DiagnosisQuestionHTTP3, adminapi.DiagnosisQuestionWAFVerify, adminapi.DiagnosisQuestionGRPCStream, adminapi.DiagnosisQuestionStream:
		if d.Scope.Question != question {
			return renderRemoteError(common.json, "diagnose", errors.New("the server answered a different diagnosis question"), r.RequestID)
		}
	}
	if pacingPoolQuestion && (d.Scope.Pool != strings.TrimSpace(req.Pool) || d.Scope.PacingDirection != req.PacingDirection) {
		return renderRemoteError(common.json, "diagnose", errors.New("the server described a different pacing pool"), r.RequestID)
	}
	if common.json {
		return writeJSON(map[string]any{"command": "diagnose", "ok": true, "diagnosis": d, "error": nil}, 0)
	}
	renderDiagnosis(stdout, d)
	if f.askJul {
		check := func(ctx context.Context, refresh bool) error {
			return checkAskJulHandoff(ctx, client, d, r, refresh)
		}
		if err := check(ctx, false); err != nil {
			fmt.Fprintln(stderr, "Ask Jul handoff unavailable:", err)
			return 1
		}
		return runAskJulFindingWithCheck(d, f.askSettings, check)
	}
	return 0
}

func checkAskJulHandoff(ctx context.Context, client *adminclient.Client, finding adminapi.Diagnosis, response adminclient.RawResponse, refresh bool) error {
	if !adminapi.AllowsDiagnosisHandoff(finding.Scope.Question) {
		return errors.New("this diagnosis question does not support Ask Jul handoff")
	}
	if finding.Target.Kind != "serving" || finding.Target.BootID == "" || finding.Target.ServingVersion == "" {
		return errors.New("the finding has no verifiable serving target; diagnose again")
	}
	if finding.Freshness.GenerationActivatedAt == "" {
		return errors.New("the finding has no verifiable activation time; diagnose again")
	}
	if !response.AskJulHandoffAuthorized {
		return errors.New("explicit ask:use and full Diagnose evidence permissions are required")
	}
	if finding.Code == adminapi.DiagnosisPermissionDenied {
		return errors.New("the finding lacks permission to access evidence; diagnose again")
	}
	if refresh {
		current, currentResponse, err := client.Status(ctx)
		if err != nil {
			return fmt.Errorf("cannot verify the serving target: %w", err)
		}
		allowed := currentResponse.AskJulHandoffAuthorized ||
			(currentResponse.AskJulHandoffRoute && finding.Scope.Question != adminapi.DiagnosisQuestionCache)
		if !allowed || current.BootID != finding.Target.BootID || current.ServingVersion != finding.Target.ServingVersion ||
			currentResponse.AskJulHandoffGeneration != strconv.FormatUint(finding.Target.Generation, 10) ||
			currentResponse.AskJulHandoffActivated != finding.Freshness.GenerationActivatedAt {
			return errors.New("the serving target or handoff permissions changed; diagnose again")
		}
	}
	return nil
}

// renderDiagnosis prints a jul.diagnosis.v1 finding. Simulation, observation,
// attribution and confidence stay on separate lines.
func renderDiagnosis(w io.Writer, d adminapi.Diagnosis) {
	fmt.Fprintf(w, "Diagnosis: %s (conclusion: %s)\n", d.Code, d.Conclusion)
	fmt.Fprintln(w, d.Summary)
	fmt.Fprintln(w)
	if d.Scope.Question == adminapi.DiagnosisQuestionUpstream {
		fmt.Fprintf(w, "Serving pool: %s (%s)\n", d.Scope.Pool, d.Scope.PoolScheme)
	}
	renderDiscoveryFinding(w, d)
	renderHTTP3Finding(w, d.HTTP3)
	renderLongLivedFinding(w, d.LongLived)
	if d.TLS != nil {
		fmt.Fprintf(w, "Listener %s, SNI %s: intent %s; handshake %s\n", d.Scope.Listen, d.Scope.SNI, d.TLS.Intent, d.TLS.Handshake)
		if d.TLS.Fingerprint != "" {
			fmt.Fprintf(w, "Installed leaf SHA-256: %s; validity %s to %s\n", d.TLS.Fingerprint, d.TLS.NotBefore, d.TLS.NotAfter)
		}
		if auth := d.TLS.ClientAuth; auth != nil {
			fmt.Fprintf(w, "Installed client authentication: %s; CA entries %d, CRLs %d, SAN entries %d; shared listener %t; protected locations %t; HTTP/3 %s\n",
				auth.Mode, auth.CAEntries, auth.CRLs, auth.SANEntries, auth.SharedListener, auth.HasProtectedLocations, auth.HTTP3)
			if auth.RouteRequiresClientCert != nil {
				fmt.Fprintf(w, "Route %s requires a client certificate: %t\n", d.Scope.RouteID, *auth.RouteRequiresClientCert)
			}
			fmt.Fprintf(w, "Local client-auth evidence: %s (truncated: %t)\n", auth.State, auth.Truncated)
			for _, event := range auth.Observations {
				fmt.Fprintf(w, "  %s: %s on %s %s: %s\n", event.Time, event.Stage, event.Transport, event.Protocol, event.Outcome)
			}
		}
	}
	if b := d.BackendTLS; b != nil {
		fmt.Fprintf(w, "Backend TLS: %s transport %s; %s policy; trust mode %s; minimum TLS %s; server verification disabled %t\n",
			b.Source, b.Transport, b.PolicySource, b.CAMode, b.MinVersion, b.VerificationDisabled)
		if b.ServerName != "" {
			fmt.Fprintf(w, "Expected server name: %s\n", b.ServerName)
		}
		fmt.Fprintf(w, "Peer identity requirements: %d; client credential installed: %t\n", b.PeerIdentityCount, b.ClientInstalled)
		if b.ClientNotBefore != "" || b.ClientNotAfter != "" {
			fmt.Fprintf(w, "Client credential validity: %s to %s\n", b.ClientNotBefore, b.ClientNotAfter)
		}
		fmt.Fprintf(w, "Recent backend evidence: %s (truncated: %t)\n", b.State, b.Truncated)
		for _, event := range b.Observations {
			fmt.Fprintf(w, "  %s: %s %s: %s\n", event.Time, event.Source, event.Member, event.Outcome)
		}
	}
	if d.Triage != nil {
		renderTriage(w, d.Triage)
	}
	renderPressureAdmission(w, d)
	if a := d.Auth; a != nil {
		fmt.Fprintf(w, "Auth route %s; listener %s; owner %s; activation %d: %s\n",
			d.Scope.RouteID, emptyDash(a.Listener), a.Owner, a.ActivationID, a.State)
		fmt.Fprintf(w, "  Window: %s to %s (up to %ds retained)\n", a.WindowStart, a.WindowEnd, a.RetentionSeconds)
		if a.EgressPolicy != "" {
			fmt.Fprintf(w, "  Egress policy: %s", a.EgressPolicy)
			if a.EgressGeneration != 0 {
				fmt.Fprintf(w, " (generation %d)", a.EgressGeneration)
			}
			fmt.Fprintln(w)
		}
		for _, check := range a.Checks {
			fmt.Fprintf(w, "  %s: %s\n", check.Stage, check.State)
			for _, outcome := range check.Outcomes {
				fmt.Fprintf(w, "    %s: %d\n", outcome.Reason, outcome.Count)
			}
		}
	}
	if c := d.Change; c != nil {
		fmt.Fprintf(w, "Change: %s; %s authority, current activation %d\n", c.State, c.Authority, c.ActivationID)
		for _, r := range []*adminapi.DiagnosisReload{c.Original, c.Recovery} {
			if r != nil {
				fmt.Fprintf(w, "  Operation %s: %s (%s), activation %d\n", r.ApplyID, r.Outcome, r.ServingRelation, r.PublicationActivation)
			}
		}
		if c.Disk != nil {
			fmt.Fprintf(w, "  Persisted source %s; serving source %s; %s\n", c.Disk.SourceVersion, c.Disk.ServingBaseVersion, c.Disk.Relation)
		}
		if c.History != nil {
			fmt.Fprintf(w, "  History snapshot: %s (operation %s)\n", c.History.SnapshotID, c.History.ApplyID)
		}
		for _, t := range []*adminapi.DiagnosisTriage{c.Route, c.Control} {
			if t != nil {
				renderTriage(w, t)
			}
		}
		for _, check := range []*adminapi.DiagnosisChangeCheck{c.PriorCheck, c.RouteCheck, c.ControlCheck} {
			if check != nil {
				at := check.CompletedAt
				if at == "" {
					at = check.Time
				}
				fmt.Fprintf(w, "  Observed %s: HTTP %d at %s (generation %d, request %s)", check.RouteID, check.Status, at, check.Generation, check.RequestID)
				if check.ResponseSource != "" {
					fmt.Fprintf(w, "; %s response", check.ResponseSource)
				}
				fmt.Fprintln(w)
			}
		}
	}
	if l := d.Lifecycle; l != nil {
		fmt.Fprintf(w, "Lifecycle: route %s; last observed %s; dispatch %s; WAF %s; cache %s\n",
			emptyDash(l.RouteID), l.LastStage, l.DispatchState, l.WAFState, l.CacheState)
		fmt.Fprintf(w, "  Terminal: %s", l.TerminalState)
		if l.Status != 0 {
			fmt.Fprintf(w, " (%d)", l.Status)
		}
		fmt.Fprintln(w)
		for _, attempt := range l.Attempts {
			fmt.Fprintf(w, "  Attempt %d: %s %s\n", attempt.N, attempt.Backend, attempt.Outcome)
		}
		if l.Responder != "" {
			fmt.Fprintf(w, "  Responder: %s\n", l.Responder)
		}
	}
	if v := d.WAFVerification; v != nil {
		fmt.Fprintf(w, "WAF verification: %s; %s authority; activation %d\n", v.State, v.Authority, v.Activation)
		fmt.Fprintf(w, "  Evaluation: %s; publication: %s; installed policy: %s; assets: %s\n", v.Evaluation, v.Publication, v.Policy, v.Assets)
		if v.PriorPolicy != "" {
			fmt.Fprintf(w, "  Previous candidate: %s\n", v.PriorPolicy)
		}
		fmt.Fprintf(w, "  Benign exchange: %s; protection control: %s; sibling control: %s\n", v.Benign, v.Protection, v.Sibling)
	}
	for _, ev := range d.Evidence {
		switch {
		case ev.Fact == "apply_receipt" || ev.Fact == "serving_status" || ev.Fact == "pending_restart" ||
			ev.Fact == "certificate_selection" || ev.Fact == "handshake_check" || ev.Fact == "renewal_observation":
			fmt.Fprintf(w, "Observed (%s):  %s\n", ev.Source, ev.Detail)
		case ev.Traffic != nil:
			t := ev.Traffic
			fmt.Fprintf(w, "Observed %s: %s (%s) at %s; client status %d\n", t.Control, t.Decision, t.Category, t.Phase, ev.Status)
			if t.Tier != "" {
				fmt.Fprintf(w, "  Budget tier: %s\n", t.Tier)
			}
			if t.Pool != "" {
				fmt.Fprintf(w, "  Pacing pool: %s\n", t.Pool)
			}
			if t.RoutePolicyBound {
				fmt.Fprintln(w, "  Current route rate policy matched the recorded local decision.")
			}
		case ev.PacingPool != nil:
			p := ev.PacingPool
			lending := "off"
			if p.LendUnusedCapacity {
				lending = "on"
			}
			fmt.Fprintf(w, "Observed %s pool %s at %s: lending %s; configured reservation %d B/s; %d reserved-demand readiness events\n",
				p.Direction, p.Pool, ev.Time, lending, p.ReservedRateBytesPerSecond, p.ReservedDemandReadyEvents)
			if p.ShareReductionFreshness == "current" {
				fmt.Fprintf(w, "  Shared scheduler rate fell by %d B/s at %s.\n", p.SharedRateReductionBytesPerSecond, p.LastShareReductionAt)
			} else if p.ShareReductionFreshness != "" {
				fmt.Fprintf(w, "  Shared scheduler rate reduction evidence: %s (%d-second window).\n", p.ShareReductionFreshness, p.ShareReductionWindowSec)
			}
		case ev.WAF != nil:
			e := ev.WAF
			fmt.Fprintf(w, "WAF event %s: %s, mode %s, policy %s, generation %d at %s\n", e.EventID, e.Outcome, e.Mode, e.PolicyDigest, ev.Generation, ev.Time)
			fmt.Fprintf(w, "  Phases: %s; would interrupt %t; origin reached %t (status %d); client status %d; partial response %t; historical %t\n",
				strings.Join(e.Phases, ", "), e.WouldInterrupt, e.OriginReached, e.OriginStatus, e.ClientStatus, e.PartialResponse, e.Historical)
			if e.Enforcement != "" || e.Decision != "" {
				fmt.Fprintf(w, "  Transaction enforcement: %s; decision: %s\n", emptyDash(e.Enforcement), emptyDash(e.Decision))
			}
		case ev.PoolHealth != nil:
			fmt.Fprintf(w, "Observed (%s): %d serving members (discovery: %t), probe interval %d ms\n",
				ev.Source, ev.PoolHealth.Members, ev.PoolHealth.Dynamic, ev.PoolHealth.ProbeIntervalMs)
		case ev.MemberHealth != nil:
			h := ev.MemberHealth
			fmt.Fprintf(w, "  Member %s: active %s; passive %s; eligible %t", h.Backend, h.Active, h.Circuit, h.Eligible)
			if h.AtCapacity {
				fmt.Fprint(w, " (at capacity)")
			}
			if h.ProbePassed != nil {
				fmt.Fprintf(w, "; last probe passed %t at %s", *h.ProbePassed, ev.Time)
			}
			if h.ProbeHTTPStatus != 0 {
				fmt.Fprintf(w, "; HTTP status %d", h.ProbeHTTPStatus)
			}
			if h.ProbePolicyBound {
				fmt.Fprintf(w, "; current HTTP probe policy matched; direct passes %d since %s; direct failures %d since %s",
					h.ProbeDirectPasses, emptyDash(h.ProbeDirectPassSince), h.ProbeDirectFailures, emptyDash(h.ProbeDirectFailSince))
			}
			fmt.Fprintln(w)
		case ev.Type == "simulated" && ev.Selected != nil:
			s := ev.Selected
			dest := s.Target
			if s.Upstream != "" {
				dest = "upstream " + s.Upstream
			}
			line := fmt.Sprintf("Simulated (%s):  %s %s on %s -> %s %s", ev.Against, s.MatchType, s.Match, s.Listen, s.Action, emptyDash(dest))
			// The cache question takes no intended target, so it has no comparison to show.
			if d.Scope.Question == "" || d.Scope.Question == adminapi.DiagnosisQuestionRoute || d.Scope.Question == adminapi.DiagnosisQuestionUpstream {
				line += " (intended target: " + d.Simulation.Intent + ")"
			}
			fmt.Fprintln(w, line)
		case ev.CachePolicy != nil:
			fmt.Fprintf(w, "Simulated (%s):  %s\n", ev.Against, cachePolicyLine(*ev.CachePolicy))
		case ev.Decision != nil:
			line := fmt.Sprintf("Observed (%s):  %s %s decision %s (%s stage)", ev.Source, ev.Host, ev.Path, ev.Decision.Reason, ev.Decision.Stage)
			if ev.Decision.HasQuery {
				line += " with a query"
			}
			if ev.Time != "" {
				line += " at " + ev.Time
			}
			switch {
			case ev.Decision.Background && ev.Decision.ForRequest:
				line += ", made by a background refresh this request triggered"
			case ev.Decision.Background:
				line += ", made by a background refresh"
			case ev.Decision.ForRequest:
				line += ", made for this request"
			}
			fmt.Fprintln(w, line)
		case ev.Type == "simulated":
			fmt.Fprintf(w, "Simulated (%s):  no route: %s\n", ev.Against, ev.Detail)
		case ev.Fact == "attempt" && ev.Attempt != nil:
			at := ev.Attempt
			if at.Outcome == adminapi.AttemptOutcomeResponse {
				fmt.Fprintf(w, "  Attempt %d:  %s response %d\n", at.N, at.Backend, at.Status)
			} else if at.TLSFailure != "" {
				fmt.Fprintf(w, "  Attempt %d:  %s %s; backend TLS: %s (no response)\n", at.N, at.Backend, at.Outcome, at.TLSFailure)
			} else {
				fmt.Fprintf(w, "  Attempt %d:  %s %s (no response)\n", at.N, at.Backend, at.Outcome)
			}
		case ev.Fact == "responder":
			fmt.Fprintf(w, "  Responded:  %s\n", ev.Responder)
		case ev.GRPC != nil:
			g := ev.GRPC
			fmt.Fprintf(w, "Observed (%s):  %s gRPC %s; route %s; RPC %s; descriptor %s; backend %s; gRPC status %s\n",
				ev.Source, g.Mode, g.Outcome, emptyDash(ev.RouteID), emptyDash(g.RPC),
				emptyDash(g.Descriptor), emptyDash(g.Backend), emptyDash(g.Status))
		case ev.Plugin != nil:
			p := ev.Plugin
			fmt.Fprintf(w, "Observed (%s):  WASM %s; plugin %s; digest %s; ABI %s; %s phase; route %s; generation %d\n",
				ev.Source, p.Outcome, p.Plugin, p.Digest, p.ABI, p.Phase, ev.RouteID, ev.Generation)
		case ev.Type == "observed":
			line := fmt.Sprintf("Observed (%s):  %s %s %s status %d", ev.Source, ev.Method, ev.Host, ev.Path, ev.Status)
			if ev.UpstreamReason != "" {
				line += " upstream_reason " + ev.UpstreamReason
			}
			if ev.Time != "" {
				line += " at " + ev.Time
			}
			if ev.Generation != 0 {
				line += fmt.Sprintf(" in generation %d", ev.Generation)
				if d.Scope.Question == adminapi.DiagnosisQuestionGRPC {
					fmt.Fprintln(w, line)
					continue
				}
				if ev.AttemptsTotal > 0 {
					line += fmt.Sprintf("; %d upstream attempt(s)", ev.AttemptsTotal)
					if ev.AttemptsTruncated {
						line += " (truncated)"
					}
				} else if ev.UpstreamNotAttempted != "" {
					line += "; 0 upstream attempts (" + ev.UpstreamNotAttempted + ")"
				} else {
					line += "; upstream attempt count unavailable"
				}
			}
			fmt.Fprintln(w, line)
		default:
			fmt.Fprintf(w, "Unavailable (%s):  %s\n", ev.Source, ev.Detail)
		}
	}
	if d.Reload != nil {
		receipt := d.Reload
		if receipt.ReceiptAvailable {
			fmt.Fprintf(w, "Apply:  %s; state %s; outcome %s; mode %s\n",
				receipt.ApplyID, receipt.State, emptyDash(string(receipt.Outcome)), emptyDash(receipt.Mode))
			fmt.Fprintf(w, "Persisted:  %t; published: %t; receipt serving_version: %s; current relation: %s\n",
				receipt.Persisted, receipt.Published, emptyDash(receipt.ServingVersion), receipt.ServingRelation)
		} else {
			fmt.Fprintf(w, "Apply:  %s; exact managed receipt unavailable; current relation: %s\n",
				receipt.ApplyID, receipt.ServingRelation)
		}
		if receipt.CurrentAuthority != "" {
			fmt.Fprintf(w, "Current config authority:  %s (%s)", receipt.CurrentAuthority, emptyDash(receipt.AuthoritySource))
			if receipt.AuthorityState != "" {
				fmt.Fprintf(w, " · %s", receipt.AuthorityState)
			}
			fmt.Fprintln(w)
		}
		if receipt.ReceiptAvailable && receipt.Deadline != "" {
			fmt.Fprintf(w, "Deadline:  %s\n", receipt.Deadline)
		}
		if p := receipt.PluginFailure; p != nil {
			fmt.Fprintf(w, "Rejected WASM candidate:  %s; plugin %s; ABI %s; digest %s\n",
				p.Outcome, p.Plugin, emptyDash(p.ABI), emptyDash(p.Digest))
		}
		for _, item := range []struct {
			name  string
			phase *adminapi.DiagnosisReloadPhase
		}{{"http", receipt.HTTP}, {"stream", receipt.Stream}, {"admin", receipt.Admin}} {
			name, phase := item.name, item.phase
			if receipt.ReceiptAvailable && phase != nil {
				fmt.Fprintf(w, "  %s: %s (%d ms)\n", name, phase.Status, phase.DurationMS)
			}
		}
		if receipt.PendingRestart != nil {
			fmt.Fprintf(w, "Current pending restart:  %s", receipt.PendingRestart.State)
			if receipt.PendingRestart.StagedVersion != "" {
				fmt.Fprintf(w, " (staged_version %s)", receipt.PendingRestart.StagedVersion)
			}
			fmt.Fprintln(w)
		}
	}
	if d.Disk != nil {
		fmt.Fprintf(w, "Configured source comparison:  %s (%s, %s)\n",
			d.Disk.Relation, d.Disk.ConfigAuthority, d.Disk.Source)
		fmt.Fprintf(w, "  Source selection:  %s\n", diagnosisDiskSelection(d.Disk.SourceState, d.Disk.SourceSelection))
		fmt.Fprintf(w, "  Serving selection:  %s\n", diagnosisDiskSelection(d.Disk.ServingState, d.Disk.ServingSelection))
		if d.Disk.SourceVersion != "" {
			fmt.Fprintf(w, "  Source version:  %s\n", d.Disk.SourceVersion)
		}
		if d.Disk.ServingBaseVersion != "" {
			fmt.Fprintf(w, "  Serving base version:  %s\n", d.Disk.ServingBaseVersion)
		}
	}
	if d.Scope.Question != adminapi.DiagnosisQuestionCache &&
		d.Scope.Question != adminapi.DiagnosisQuestionReload &&
		d.Scope.Question != adminapi.DiagnosisQuestionTriage &&
		d.Scope.Question != adminapi.DiagnosisQuestionAuth &&
		d.Scope.Question != adminapi.DiagnosisQuestionPressure &&
		d.Scope.Question != adminapi.DiagnosisQuestionAdmission &&
		d.Scope.Question != adminapi.DiagnosisQuestionHTTP3 &&
		d.Scope.Question != adminapi.DiagnosisQuestionLifecycle &&
		d.Scope.Question != adminapi.DiagnosisQuestionDisk {
		fmt.Fprintf(w, "Upstream attribution:  %s\n", d.Attribution)
	}
	gen := ""
	if d.Target.Generation != 0 {
		gen = fmt.Sprintf(", generation %d", d.Target.Generation)
	}
	fmt.Fprintf(w, "Target:  serving_version %s, boot_id %s%s (freshness: %s)\n",
		emptyDash(d.Target.ServingVersion), emptyDash(d.Target.BootID), gen, d.Freshness.State)
	if len(d.Limitations) > 0 {
		fmt.Fprintln(w, "Limitations:")
		for _, l := range d.Limitations {
			fmt.Fprintf(w, "  - %s\n", l)
		}
	}
	fmt.Fprintln(w, "Next check:")
	fmt.Fprintf(w, "  %s\n", d.NextCheck.Confirm)
	if d.NextCheck.Request != "" {
		fmt.Fprintf(w, "  Request (Jul sends nothing):  %s\n", d.NextCheck.Request)
	}
	for _, c := range d.NextCheck.Jul {
		name := c.API
		if c.CLI != "" && c.API != "" {
			name = c.CLI + "  (" + c.API + ")"
		} else if c.CLI != "" {
			name = c.CLI
		}
		fmt.Fprintf(w, "  %s  [%s]: %s\n", name, c.Permission, c.Purpose)
	}
	if d.NextCheck.Docs != "" {
		fmt.Fprintf(w, "  Docs:  %s\n", d.NextCheck.Docs)
	}
	p := d.Provenance
	fmt.Fprintf(w, "Read:  %d evidence reads, %d records, %d bytes, %d ms; provider %s\n",
		p.EvidenceReads, p.RecordsRead, p.BytesRead, p.DurationMs, p.Provider)
}

func renderTriage(w io.Writer, d *adminapi.DiagnosisTriage) {
	fmt.Fprintf(w, "Triage: %s; %s, %s (activation %d, owner %s)\n",
		triageScopeText(d.Scope), d.State, d.Population, d.ActivationID, d.Owner)
	if d.Fallback != "" {
		fmt.Fprintf(w, "Scope fallback: %s\n", d.Fallback)
	}
	if d.Window != nil {
		fmt.Fprintf(w, "Sampled window: %s to %s\n", d.Window.Start, d.Window.End)
		renderTriageImpact(w, d.Window.Impact)
		if d.Window.RankingState != "" {
			fmt.Fprintf(w, "Ranking: %s\n", d.Window.RankingState)
		}
		for _, rows := range [][]adminapi.DiagnosisTriageRank{d.Window.Ranked, d.Window.Buckets} {
			for _, row := range rows {
				fmt.Fprintf(w, "  %s: ", triageScopeText(row.Scope))
				renderTriageImpact(w, row.Impact)
			}
		}
	}
	if d.Pool != nil {
		eligible := "unknown"
		if d.Pool.Eligible != nil {
			eligible = strconv.Itoa(*d.Pool.Eligible)
		}
		activeLimit, pendingLimit := "unlimited", "no queue"
		if d.Pool.MaxActive != 0 {
			activeLimit = fmt.Sprintf("limit %d", d.Pool.MaxActive)
		}
		if d.Pool.MaxPending != 0 {
			pendingLimit = fmt.Sprintf("limit %d", d.Pool.MaxPending)
		}
		fmt.Fprintf(w, "Current pool %s (%s) at %s (%s, %s): %s eligible of %d; active %d (%s), pending %d (%s)\n",
			d.Pool.Name, d.Pool.Scheme, d.Pool.CapturedAt, d.Pool.Owner, d.Pool.State, eligible, d.Pool.Members,
			d.Pool.Active, activeLimit, d.Pool.Pending, pendingLimit)
	}
}

func triageScopeText(s adminapi.DiagnosisTriageScope) string {
	parts := []string{s.Kind, s.Name, s.Scheme, s.Listener}
	var nonempty []string
	for _, p := range parts {
		if p != "" {
			nonempty = append(nonempty, p)
		}
	}
	return strings.Join(nonempty, " ")
}

func renderTriageImpact(w io.Writer, impact adminapi.DiagnosisTriageImpact) {
	fmt.Fprintf(w, "%d completed, %d affected, %d HTTP 5xx\n", impact.Requests, impact.Affected, impact.HTTP5xx)
	for _, failure := range impact.Failures {
		fmt.Fprintf(w, "  %s: %d\n", failure.Class, failure.Requests)
	}
	if impact.LastClassifiedFailure != "" {
		fmt.Fprintf(w, "  Last classified failure: %s at %s\n", impact.LastClassifiedFailure, impact.LastFailureAt)
	}
}

func diagnosisDiskSelection(state string, selection *adminapi.DiagnosisSelection) string {
	if selection == nil {
		if state == "no_match" {
			return "no route selected"
		}
		return state
	}
	parts := []string{selection.Listen, selection.MatchType, selection.Match, selection.Action}
	if selection.Upstream != "" {
		parts = append(parts, selection.Upstream)
	} else if selection.Target != "" {
		parts = append(parts, selection.Target)
	}
	return strings.Join(parts, " · ")
}

// cachePolicyLine names each switch the cache handler checks, in the order a
// request meets them.
func cachePolicyLine(p adminapi.DiagnosisCachePolicy) string {
	onOff := func(b bool, on, off string) string {
		if b {
			return on
		}
		return off
	}
	return strings.Join([]string{
		"cache policy: cache " + onOff(p.Enabled, "enabled", "disabled"),
		"location cache " + onOff(p.Route, "on", "off"),
		"action " + onOff(p.ActionCacheable, "cacheable", "not cacheable"),
		"method " + onOff(p.MethodCacheable, "cacheable", "not cacheable"),
		onOff(p.CookieBypass, "cookie bypass configured", "no cookie bypass"),
		"decision samples " + onOff(p.DecisionSamples, "on", "off"),
	}, ", ")
}
