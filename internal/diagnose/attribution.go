// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"fmt"
	"slices"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/backendtls"
	"jul/internal/middleware"
	"jul/internal/redact"
)

// attemptEvidence lists the recorded attempts in order, then the responder.
// They are separate facts from the outcome: an attempt is not a response, and
// a status is never a responder.
func attemptEvidence(r Record) []adminapi.DiagnosisEvidence {
	out := make([]adminapi.DiagnosisEvidence, 0, len(r.Attempts)+1)
	for i := range r.Attempts {
		at := r.Attempts[i]
		out = append(out, adminapi.DiagnosisEvidence{Type: "observed", Source: "access_log.tail", Fact: "attempt", Attempt: &at})
	}
	if r.Responder != "" {
		out = append(out, adminapi.DiagnosisEvidence{Type: "observed", Source: "access_log.tail", Fact: "responder", Responder: r.Responder})
	}
	return out
}

// attribution states what the record establishes about the upstreams, and
// why it contradicts itself when it does.
func attribution(r Record) (string, string) {
	if why := selfContradiction(r); why != "" {
		return adminapi.AttributionUnknown, why
	}
	switch {
	case r.AttemptsTotal == 0:
		return adminapi.AttributionUnknown, ""
	case r.AttemptsTruncated:
		return adminapi.AttributionUnknown, ""
	case redactedBackend(r):
		return adminapi.AttributionUnknown, ""
	}
	return adminapi.AttributionObserved, ""
}

// selfContradiction checks the facts one record states about its attempts.
func selfContradiction(r Record) string {
	if r.UpstreamNotAttempted != "" {
		if r.UpstreamNotAttempted != middleware.UpstreamNotAttemptedAdmission &&
			r.UpstreamNotAttempted != middleware.UpstreamNotAttemptedNoBackend {
			return "the record has an unrecognized no-attempt reason"
		}
		if r.AttemptsTotal != 0 || len(r.Attempts) != 0 || r.Responder != "" {
			return "the record reports both a no-attempt reason and upstream attribution"
		}
	}
	if r.AttemptsTotal < len(r.Attempts) || r.AttemptsTruncated != (r.AttemptsTotal > len(r.Attempts)) {
		return fmt.Sprintf("the record counts %d attempts but lists %d", r.AttemptsTotal, len(r.Attempts))
	}
	for i, at := range r.Attempts {
		if at.N != i+1 || at.Backend == "" || at.Outcome == "" {
			return fmt.Sprintf("attempt %d is out of order or incomplete", i+1)
		}
		if (at.Outcome == adminapi.AttemptOutcomeResponse) != (at.Status != 0) {
			return fmt.Sprintf("attempt %d states a status only a response can have", i+1)
		}
		if at.TLSFailure != "" && (at.Outcome == adminapi.AttemptOutcomeResponse || !backendtls.ValidFailureCategory(at.TLSFailure)) {
			return fmt.Sprintf("attempt %d has invalid TLS failure evidence", i+1)
		}
	}
	if r.Responder == "" {
		return ""
	}
	if len(r.Attempts) == 0 {
		return "the record names responder " + r.Responder + " without any attempt"
	}
	if r.AttemptsTruncated {
		return ""
	}
	last := r.Attempts[len(r.Attempts)-1]
	if last.Backend != r.Responder || last.Outcome != adminapi.AttemptOutcomeResponse {
		return "the record names responder " + r.Responder + ", but the last attempt is " + describeAttempt(last)
	}
	return ""
}

// attributedFinding classifies a current record that carries attribution.
func attributedFinding(d *adminapi.Diagnosis, in Input, r Record, contradiction string) {
	sel := in.Simulation.Selected
	outcome := fmt.Sprintf("Request %s returned %d", in.Scope.RequestID, r.Status)
	if r.UpstreamReason != "" {
		outcome += " with upstream error " + r.UpstreamReason
	}
	outcome += ". " + describeHistory(r)
	selection := "The serving configuration selects " + describeSelection(sel)
	switch d.Simulation.Intent {
	case "differs":
		selection += ", not the intended target " + in.Scope.IntendedTarget
	case "matches":
		selection += ", the intended target"
	}
	selection += "."

	if contradiction != "" {
		d.Code = adminapi.DiagnosisInconsistent
		d.Summary = fmt.Sprintf("%s %s The record contradicts itself: %s. No conclusion is drawn.", outcome, selection, contradiction)
		d.NextCheck = next("Read the record directly and compare its attempts with the upstream logs.", logsCheck(), statusCheck())
		return
	}
	if r.UpstreamNotAttempted != "" && sel.Action == "proxy" && r.Listen != "" &&
		r.Listen == in.Simulation.ServingListen && r.TLS == (in.Scope.Scheme == "https") &&
		(sel.RouteID == "" || r.RouteID == sel.RouteID) {
		d.Code, d.Conclusion, d.Attribution = adminapi.DiagnosisUpstreamErrorObserved, adminapi.ConclusionObserved, adminapi.AttributionObserved
		if r.UpstreamNotAttempted == middleware.UpstreamNotAttemptedNoBackend {
			d.Summary = fmt.Sprintf("For request %s, no backend was eligible and Jul made no upstream connection attempt; the request returned %d.", in.Scope.RequestID, r.Status)
			d.NextCheck = next("Inspect the pool's eligibility and health for a fresh request.", statusCheck())
		} else {
			d.Summary = fmt.Sprintf("For request %s, proxy admission rejected the upstream work before any connection attempt; the request returned %d.", in.Scope.RequestID, r.Status)
			d.NextCheck = next("Inspect the proxy admission limits and the request's bounded refusal reason.", statusCheck(), logsCheck())
		}
		return
	}
	if redactedBackend(r) {
		d.Code = adminapi.DiagnosisTargetUnattributed
		d.Limitations = append(d.Limitations, "A backend address comes from a secret reference and is masked, so the attempts are not compared with the simulation.")
		d.Summary = fmt.Sprintf("%s %s A masked backend cannot be identified from Diagnose.", outcome, selection)
		d.NextCheck = next("Read the upstream logs for X-Request-ID "+in.Scope.RequestID+" to identify the backend.", statusCheck(), logsCheck())
		return
	}
	switch d.Attribution {
	case adminapi.AttributionUnknown:
		d.Code = adminapi.DiagnosisTargetUnattributed
		if r.AttemptsTotal == 0 {
			d.Limitations = append(d.Limitations, "The access-log record contains no upstream attempt details; this does not establish that no upstream attempt occurred.")
			d.Summary = fmt.Sprintf("%s %s The record contains no upstream attempt details, so neither an attempt nor its absence can be established.", outcome, selection)
			if check, ok := terminalActionCheck(sel.Action); ok {
				d.NextCheck = check
			} else {
				d.NextCheck = next("Read the upstream logs for X-Request-ID "+in.Scope.RequestID+" to establish whether an upstream was attempted.", logsCheck())
			}
			return
		}
		d.Summary = fmt.Sprintf("%s %s Not every attempt is recorded, so no target is concluded.", outcome, selection)
		d.NextCheck = next("Read the upstream logs for X-Request-ID "+in.Scope.RequestID+" to see every attempt.", logsCheck())
		return
	}
	if !in.Simulation.BackendsKnown {
		d.Code = adminapi.DiagnosisTargetUnattributed
		d.Limitations = append(d.Limitations, "The selected upstream's members are discovered at runtime, so the attempts are not compared with the simulation.")
		d.Summary = fmt.Sprintf("%s %s The attempted backends cannot be compared with a discovered member set.", outcome, selection)
		d.NextCheck = next("Compare the attempted backends with the upstream's current members in status.", statusCheck(), logsCheck())
		return
	}
	for _, at := range r.Attempts {
		if !slices.Contains(in.Simulation.Backends, at.Backend) {
			d.Code = adminapi.DiagnosisInconsistent
			d.Summary = fmt.Sprintf("%s %s Backend %s is not a member of that target in this generation, so the record and the simulation disagree. No conclusion is drawn.", outcome, selection, at.Backend)
			d.NextCheck = next("Compare the serving configuration's upstream members with the record.", statusCheck(), logsCheck())
			return
		}
	}

	if strings.TrimSpace(in.Scope.IntendedTarget) != "" && d.Simulation.Intent == "unknown" {
		d.Code = adminapi.DiagnosisTargetUnattributed
		d.Limitations = append(d.Limitations, "The published target cannot be compared with the supplied intended target.")
		d.Summary = fmt.Sprintf("%s %s The recorded attempts agree with the serving simulation, but the intended target cannot be confirmed.", outcome, selection)
		d.NextCheck = next("Check the configured target and the upstream logs for X-Request-ID "+in.Scope.RequestID+".", statusCheck(), logsCheck())
		return
	}

	last := r.Attempts[len(r.Attempts)-1]
	switch {
	case d.Simulation.Intent == "differs":
		d.Code = adminapi.DiagnosisRouteUnexpectedSelection
		d.Conclusion = adminapi.ConclusionLikely
		d.Summary = fmt.Sprintf("%s %s", outcome, selection)
		d.NextCheck = next(fmt.Sprintf("Change the %s location %s, or add a more specific one, so %s reaches %s; then send the request again.",
			sel.MatchType, sel.Match, in.Scope.Path, in.Scope.IntendedTarget), statusCheck())
		d.NextCheck.Docs = DocsLocations
	case r.UpstreamReason != "" || last.TLSFailure != "":
		d.Code = adminapi.DiagnosisUpstreamErrorObserved
		d.Conclusion = adminapi.ConclusionObserved
		d.Summary = fmt.Sprintf("%s %s", outcome, selection)
		if last.TLSFailure != "" {
			d.NextCheck = next("Inspect the configured backend TLS policy and the certificate or handshake logs for this backend.", statusCheck(), logsCheck())
			d.NextCheck.Docs = "docs/upstreams.md"
		} else {
			d.NextCheck = next(fmt.Sprintf("Check whether %s accepts connections, and its own log for X-Request-ID %s.", last.Backend, in.Scope.RequestID), statusCheck(), logsCheck())
		}
	default:
		d.Code = adminapi.DiagnosisRouteSelectionObserved
		d.Conclusion = adminapi.ConclusionObserved
		d.Summary = fmt.Sprintf("%s %s The recorded attempts agree with it.", outcome, selection)
		confirm := fmt.Sprintf("Check %s's own log for X-Request-ID %s.", last.Backend, in.Scope.RequestID)
		if r.Responder != "" {
			confirm = fmt.Sprintf("Check %s's own log for X-Request-ID %s.", r.Responder, in.Scope.RequestID)
		}
		d.NextCheck = next(confirm, logsCheck())
	}
	d.NextCheck.Request = copyableRequest(in)
}

// redactedBackend reports whether the record masks a backend because its
// address came from a secret reference.
func redactedBackend(r Record) bool {
	if r.Responder == redact.Mask {
		return true
	}
	return slices.ContainsFunc(r.Attempts, func(at adminapi.DiagnosisAttempt) bool { return at.Backend == redact.Mask })
}

// describeHistory renders the attempts and responder as the record states
// them; an empty responder is stated, never filled from a status.
func describeHistory(r Record) string {
	if r.AttemptsTotal == 0 {
		return "The record contains no upstream attempt details; this does not establish that no attempt occurred."
	}
	parts := make([]string, len(r.Attempts))
	for i, at := range r.Attempts {
		parts[i] = describeAttempt(at)
	}
	s := "Jul attempted " + strings.Join(parts, ", then ")
	if r.AttemptsTruncated {
		s += fmt.Sprintf(", and %d more not recorded", r.AttemptsTotal-len(r.Attempts))
	}
	if r.Responder != "" {
		return s + "; " + r.Responder + " produced the response Jul relayed."
	}
	return s + "; no upstream response was relayed."
}

func describeAttempt(at adminapi.DiagnosisAttempt) string {
	if at.Outcome == adminapi.AttemptOutcomeResponse {
		return fmt.Sprintf("%s (response %d)", at.Backend, at.Status)
	}
	if backendtls.ValidFailureCategory(at.TLSFailure) {
		return fmt.Sprintf("%s (%s; backend TLS: %s)", at.Backend, at.Outcome, at.TLSFailure)
	}
	return fmt.Sprintf("%s (%s)", at.Backend, at.Outcome)
}
