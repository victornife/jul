// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
)

type remoteDiagnoseFlags struct {
	method, scheme, host, path, listen, requestID, intended string
	question                                                string
	sentVersion, sentBoot, targetVersion, targetBoot        string
	askJul                                                  bool
	askSettings                                             string
}

func newRemoteDiagnoseFlagSet() (*flag.FlagSet, *remoteCommon, *remoteDiagnoseFlags) {
	fs := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	common := &remoteCommon{}
	f := &remoteDiagnoseFlags{}
	fs.StringVar(&f.host, "host", "", "request Host, with an optional port (required)")
	fs.StringVar(&f.path, "path", "", "request path without a query (required)")
	fs.StringVar(&f.method, "method", "GET", "request method")
	fs.StringVar(&f.scheme, "scheme", "", "request scheme: http (default) or https for TLS")
	// Empty sends no question, so the route question also works against a
	// server that predates the field.
	fs.StringVar(&f.question, "question", "", "what to diagnose: route (routing and upstream; the default) or cache (the response cache's decision)")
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
	if strings.TrimSpace(f.host) == "" || strings.TrimSpace(f.path) == "" {
		return renderUsageError(common.json, "diagnose", "--host and --path are required")
	}
	if (f.askSettings != "" && !f.askJul) || (f.askJul && common.json) {
		return renderUsageError(common.json, "diagnose", "--ask-settings requires --ask, and --ask cannot be combined with --json")
	}
	req := adminapi.DiagnoseRequest{
		Question: f.question, Method: f.method, Scheme: f.scheme, Host: f.host, Path: f.path, Listen: f.listen,
		RequestID: f.requestID, IntendedTarget: f.intended,
		SentUnder: optionalTarget(f.sentVersion, f.sentBoot),
		Target:    optionalTarget(f.targetVersion, f.targetBoot),
	}
	ctx, cancel := remoteContext()
	defer cancel()
	d, r, err := client.Diagnose(ctx, req)
	if err != nil {
		if errors.Is(err, context.Canceled) && !common.json {
			fmt.Fprintln(stderr, "diagnose: cancelled before a finding was produced; nothing was changed.")
			return 130
		}
		return renderRemoteError(common.json, "diagnose", err, r.RequestID)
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
	for _, ev := range d.Evidence {
		switch {
		case ev.Type == "simulated" && ev.Selected != nil:
			s := ev.Selected
			dest := s.Target
			if s.Upstream != "" {
				dest = "upstream " + s.Upstream
			}
			line := fmt.Sprintf("Simulated (%s):  %s %s on %s -> %s %s", ev.Against, s.MatchType, s.Match, s.Listen, s.Action, emptyDash(dest))
			// The cache question takes no intended target, so it has no comparison to show.
			if d.Scope.Question != adminapi.DiagnosisQuestionCache {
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
			} else {
				fmt.Fprintf(w, "  Attempt %d:  %s %s (no response)\n", at.N, at.Backend, at.Outcome)
			}
		case ev.Fact == "responder":
			fmt.Fprintf(w, "  Responded:  %s\n", ev.Responder)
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
				if ev.AttemptsTotal > 0 {
					line += fmt.Sprintf("; %d upstream attempt(s)", ev.AttemptsTotal)
					if ev.AttemptsTruncated {
						line += " (truncated)"
					}
				} else {
					line += "; upstream attempt count unavailable"
				}
			}
			fmt.Fprintln(w, line)
		default:
			fmt.Fprintf(w, "Unavailable (%s):  %s\n", ev.Source, ev.Detail)
		}
	}
	if d.Scope.Question != adminapi.DiagnosisQuestionCache {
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
		if c.CLI != "" {
			name = c.CLI + "  (" + c.API + ")"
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
