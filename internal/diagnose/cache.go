// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/middleware"
)

// Cache question constants (#804).
const (
	PermCacheInspect = "cache:inspect"
	// MaxCacheDecisions bounds the decisions shown in one finding.
	MaxCacheDecisions   = 8
	DocsCacheDiagnose   = "docs/cache.md#diagnose-a-cache-outcome"
	DocsCacheConfig     = "docs/configuration.md#cache"
	DecisionSamplesKey  = "cache.decision_samples"
	decisionWindowLabel = "60 seconds"
	// decisionCapacity mirrors cache.DecisionCapacity, the server-wide
	// decision buffer size.
	decisionCapacity = 256
)

// CacheReadState says what the cache decision read produced.
type CacheReadState int

// Cache read states.
const (
	// CacheNotRead means the read was not attempted: no cache question, no
	// cacheable selection, or decision samples are off.
	CacheNotRead CacheReadState = iota
	// CacheRead means the decision samples were read within budget.
	CacheRead
	// CacheDenied means the caller may not inspect the cache.
	CacheDenied
	// CacheUnscoped means cache inspection refuses the host, because no
	// server block names it explicitly.
	CacheUnscoped
	// CacheUnavailable means the cache inspector is absent or failed.
	CacheUnavailable
	// CacheBusy means the shared cache-inspection concurrency budget was in use.
	CacheBusy
)

// CacheDecision is one sampled decision for the diagnosed path.
type CacheDecision struct {
	Reason, Stage string
	// NextStep is the cache catalog's guidance for the reason.
	NextStep string
	Time     time.Time
	HasQuery bool
	// RequestID is the request that made the decision, or "" when none did.
	// It is compared with the diagnosed request ID and never shown.
	RequestID string
	// Exchange privately numbers the request that made the decision, or is 0.
	// Two exchanges under one RequestID are two requests sharing the ID.
	Exchange uint64
	// Refresh marks a decision a background refresh made after the client
	// response was served.
	Refresh bool
	// Method and Listen are the client method and serving listener of the
	// request that made the decision ("" when the cache did not record
	// them). A decision is the diagnosed request's only when both match.
	Method, Listen string
	// Path is the path the cache keyed the decision under, and ClientPath
	// the path its client sent when a location rewrite changed it ("" when
	// Path is that path). Generation is the serving generation that
	// dispatched the request (0 when unknown).
	Path, ClientPath string
	Generation       uint64
	// RecordedHost and RecordedPath are the Host and escaped path exactly
	// as the cache recorded them ("" when unknown). Inspection matches that
	// spelling, so the suggested check names it.
	RecordedHost, RecordedPath string
	// HostUnlisted reports that no host selector names the Host spelling
	// the decision was recorded under, so RecordedHost is the selected host
	// and inspection may not list the decision.
	HostUnlisted bool
}

// CacheInput is the cache question's evidence. Decisions are newest first
// and already restricted to the diagnosed host and path.
type CacheInput struct {
	// Policy is nil when no location was selected.
	Policy    *adminapi.DiagnosisCachePolicy
	State     CacheReadState
	Detail    string
	Decisions []CacheDecision
	// Overwritten reports that the server-wide decision buffer was full and
	// overwrote decisions younger than the sampling window, so some for this
	// path may be missing.
	Overwritten bool
}

type cacheOutcome int

const (
	cacheContext cacheOutcome = iota
	cacheBypass
	cacheNotStored
	cacheStored
	cacheReused
	cacheReuseRefused
)

// cacheOutcomes classifies the cache's decision reasons. A reason absent
// here is context, such as an eviction or a validation step whose outcome a
// companion decision records, and never decides the finding. Stale-if-error
// eligibility is such a step: a purge can still prevent the reuse, which the
// cache then records only when it serves the copy (stale_if_error_reuse).
var cacheOutcomes = map[string]cacheOutcome{
	"request_no_store":             cacheBypass,
	"upgrade_bypass":               cacheBypass,
	"range_bypass":                 cacheBypass,
	"cookie_bypass":                cacheBypass,
	"cookie_bypass_malformed":      cacheBypass,
	"response_no_store":            cacheNotStored,
	"response_private":             cacheNotStored,
	"response_set_cookie":          cacheNotStored,
	"auth_storage_restricted":      cacheNotStored,
	"response_policy_rejected":     cacheNotStored,
	"vary_request_mismatch":        cacheNotStored,
	"vary_star":                    cacheNotStored,
	"vary_sensitive_rejected":      cacheNotStored,
	"vary_proxy_rewrite_rejected":  cacheNotStored,
	"vary_cgi_rewrite_rejected":    cacheNotStored,
	"capture_incomplete":           cacheNotStored,
	"tag_capture_rejected":         cacheNotStored,
	"capture_oversize":             cacheNotStored,
	"capture_budget":               cacheNotStored,
	"capture_not_stored":           cacheNotStored,
	"disk_capture_failed":          cacheNotStored,
	"publication_failed_or_fenced": cacheNotStored,
	"fill_lock_uncacheable":        cacheNotStored,
	"fill_lock_timeout":            cacheNotStored,
	// Recorded when the origin's headers arrive, after the lookup or a validation.
	"sse_bypass":                    cacheNotStored,
	"interim_response_not_captured": cacheNotStored,
	"response_stored":               cacheStored,
	"fresh_hit":                     cacheReused,
	"stale_while_revalidate":        cacheReused,
	"stale_reuse":                   cacheReused,
	"stale_if_error_reuse":          cacheReused,
	"stale_basis_unavailable":       cacheReused,
	"validated_reuse":               cacheReused,
	"auth_reuse_restricted":         cacheReuseRefused,
	"route_ownership_mismatch":      cacheReuseRefused,
	"route_policy_mismatch":         cacheReuseRefused,
	"disk_read_failed":              cacheReuseRefused,
	"fill_lock_not_reusable":        cacheReuseRefused,
}

// cacheFinding completes d for the cache question. d already carries the
// simulated route evidence; the rule order is in docs/specs/ask-jul-diagnose.md.
func cacheFinding(d *adminapi.Diagnosis, in Input) {
	obs := in.Observation
	if obs.State == ObservationLimit {
		d.Code = adminapi.DiagnosisLimitReached
		d.Evidence = append(d.Evidence, unavailable("budget reached: "+obs.Limit))
		d.Summary = "Diagnosis stopped at the " + obs.Limit + " budget before the evidence was complete. No conclusion is drawn."
		d.NextCheck = nextWithInspect(in, "Retry once your other diagnosis finishes, or inspect the cache directly.", "Retry once your other diagnosis finishes.")
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}
	if in.Cache.State == CacheBusy {
		d.Code = adminapi.DiagnosisLimitReached
		d.Evidence = append(d.Evidence, cacheUnavailable("budget reached: cache inspection concurrency"))
		d.Summary = "Diagnosis stopped at the cache inspection concurrency budget before the evidence was complete. No conclusion is drawn."
		d.NextCheck = next("Retry once the other cache inspections finish.", cacheInspectCheck(in))
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}
	if p := in.Cache.Policy; p != nil {
		d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{Type: "simulated", Source: "cache.policy", Against: "serving", CachePolicy: p})
	}

	// The request record is optional context for the cache question: a
	// source the caller cannot read is reported but does not stop it.
	var rec *Record
	switch obs.State {
	case ObservationDenied:
		d.Evidence = append(d.Evidence, unavailable("missing permission "+PermObservabilityRead))
	case ObservationUnreadable:
		d.Evidence = append(d.Evidence, unavailable("the access-log tail is not available in this process"))
	case ObservationDisabled:
		d.Evidence = append(d.Evidence, unavailable("access records are disabled by "+AccessLogEnabledField))
	case ObservationRead:
		for _, r := range obs.Matches {
			d.Evidence = append(d.Evidence, observedEvidence(in.Scope.RequestID, r))
		}
		if len(obs.Matches) == 0 {
			d.Evidence = append(d.Evidence, unavailable("no record carries request ID "+in.Scope.RequestID))
		} else if why := ambiguity(in, obs.Matches); why != "" {
			d.Code = adminapi.DiagnosisAmbiguous
			d.Summary = fmt.Sprintf("Request %s cannot be correlated to one record: %s. No conclusion is drawn.", in.Scope.RequestID, why)
			d.NextCheck = next("Send the request again with a unique X-Request-ID and diagnose that ID; name the listener if several accept the host.", logsCheck())
			d.NextCheck.Request = copyableRequest(in)
			return
		} else {
			rec = &obs.Matches[0]
			if rec.attributed() {
				d.Evidence = append(d.Evidence, attemptEvidence(*rec)...)
				d.Attribution, _ = attribution(*rec)
			}
		}
	}

	if why := staleness(in); why != "" {
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Freshness.State = "stale"
		d.Summary = "The request reference predates the serving target: " + why + ". The cache policy describes the current target, not necessarily the one that handled the request."
		d.NextCheck = next("Send the request again under the current target and diagnose it.", statusCheck(), cacheInspectCheck(in))
		d.NextCheck.Request = copyableRequest(in)
		return
	}
	if len(in.Simulation.Indeterminate) > 0 {
		d.Code = adminapi.DiagnosisRouteIndeterminate
		d.Summary = fmt.Sprintf("The cache policy depends on the selected location, and the selection depends on request headers or query parameters, which a diagnosis does not take (%s). No cache conclusion is drawn.",
			strings.Join(in.Simulation.Indeterminate, ", "))
		d.NextCheck = nextWithInspect(in, "Compare the client headers and query string with the named routing conditions, then inspect the cache for the path.",
			"Compare the client headers and query string with the named routing conditions.", statusCheck())
		d.NextCheck.Docs = DocsPredicates
		return
	}
	sel := in.Simulation.Selected
	p := in.Cache.Policy
	if sel == nil || p == nil {
		d.Code = adminapi.DiagnosisMalformed
		problem := in.Simulation.Problem
		if problem == "" {
			problem = "the serving cache policy for the selection is not available."
		}
		d.Summary = "No route was simulated: " + problem + " No cache conclusion is drawn."
		d.NextCheck = next("Compare the host, path and listener with the serving configuration's server blocks.", statusCheck())
		d.NextCheck.Docs = DocsLocations
		return
	}

	if why := cacheIneligible(*p, sel, in.Scope.Method); why != "" {
		d.Code = adminapi.DiagnosisCacheDisabled
		d.Conclusion = adminapi.ConclusionLikely
		d.Summary = fmt.Sprintf("The serving configuration selects %s, and the response cache does not handle this request: %s.", describeSelection(sel), why)
		if rec != nil && rec.Responder != "" {
			d.Summary += fmt.Sprintf(" The record for request %s also names the upstream that responded.", in.Scope.RequestID)
		}
		d.NextCheck = next("If this response should be cached, change the named setting in the serving configuration; otherwise no cache action is needed.", statusCheck())
		d.NextCheck.Docs = DocsCacheConfig
		return
	}

	switch in.Cache.State {
	case CacheDenied:
		d.Code = adminapi.DiagnosisPermissionDenied
		detail := in.Cache.Detail
		if detail == "" {
			detail = "missing permission " + PermCacheInspect
		}
		d.Evidence = append(d.Evidence, cacheUnavailable(detail))
		d.Summary = "The serving cache policy is shown, but reading cache decisions needs " + PermCacheInspect + ", which this caller does not hold (" + detail + ")."
		d.NextCheck = next("Ask an administrator for "+PermCacheInspect+", or have a holder diagnose the request.", statusCheck())
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	case CacheUnavailable:
		d.Code = adminapi.DiagnosisMalformed
		d.Evidence = append(d.Evidence, cacheUnavailable(orDefault(in.Cache.Detail, "the cache inspector is not available in this process")))
		d.Summary = "The cache decision samples could not be read, so no cache conclusion is drawn."
		d.NextCheck = nextWithInspect(in, "Inspect the cache directly.", "Check that the cache is available, then diagnose again.", statusCheck())
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	case CacheUnscoped:
		d.Code = adminapi.DiagnosisCacheNoEvidence
		d.Evidence = append(d.Evidence, cacheUnavailable(orDefault(in.Cache.Detail, "cache inspection needs a server block that names the host explicitly")))
		d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles, but cache inspection does not read decisions for host %s because no server block names it explicitly.", describeSelection(sel), in.Scope.Host)
		d.NextCheck = next("Diagnose the request with the host as a server block names it.", statusCheck())
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	case CacheNotRead:
		d.Code = adminapi.DiagnosisCacheNoEvidence
		d.Evidence = append(d.Evidence, cacheUnavailable("decision samples are disabled by "+DecisionSamplesKey))
		d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles, but decision samples are off (%s = false), so no cache decision for this path is recorded.", describeSelection(sel), DecisionSamplesKey)
		d.NextCheck = next("Enable "+DecisionSamplesKey+" in the serving configuration, send the request again, and diagnose it within "+decisionWindowLabel+".", statusCheck())
		d.NextCheck.Request = copyableRequest(in)
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}

	decisionFinding(d, in, sel, rec)
}

// decisionFinding classifies the newest decision that records an outcome.
// With a request ID only that request's own decisions decide; a background
// refresh it triggered, and other requests to the path, are context.
func decisionFinding(d *adminapi.Diagnosis, in Input, sel *adminapi.DiagnosisSelection, rec *Record) {
	ds := in.Cache.Decisions
	id := in.Scope.RequestID
	// A decision describes the diagnosed request only when the request it
	// was made for had the same method, resolved serving listener and client
	// path; with a request ID, that ID too. The ID alone may name another
	// request, and a rewrite may send several client paths to one cache path.
	listen := in.Simulation.ServingListen
	routed := in.routedPath()
	cachePath := orDefault(in.Simulation.CachePath, routed)
	sentTo := func(c CacheDecision) string {
		if c.ClientPath != "" {
			return c.ClientPath
		}
		return orDefault(c.Path, cachePath)
	}
	bound := func(c CacheDecision) bool {
		return c.Method == in.Scope.Method && c.Listen != "" && c.Listen == listen && sentTo(c) == routed
	}
	mine := func(c CacheDecision) bool { return id != "" && c.RequestID == id && bound(c) }

	deciding, others, refreshes, unbound := -1, 0, 0, 0
	exchanges := map[uint64]bool{}
	var steps []string
	stepNext := ""
	for i, c := range ds {
		if mine(c) && c.Exchange != 0 {
			exchanges[c.Exchange] = true
		}
		if mine(c) && !c.Refresh && cacheOutcomes[c.Reason] == cacheContext && !slices.Contains(steps, c.Reason) {
			steps = append(steps, c.Reason)
			if stepNext == "" {
				stepNext = c.NextStep
			}
		}
		if id != "" && c.RequestID == id && !bound(c) {
			unbound++
		}
		if deciding >= 0 || cacheOutcomes[c.Reason] == cacheContext {
			continue
		}
		switch {
		case !bound(c) || id != "" && !mine(c):
			others++
		case c.Refresh:
			refreshes++
		default:
			deciding = i
		}
	}

	generic := -1
	if specific := specificCause(ds, deciding); specific != deciding {
		generic, deciding = deciding, specific
	}

	shown := shownDecisions(ds, deciding, mine)
	refreshShown := false
	for _, c := range shown {
		ev := adminapi.DiagnosisEvidence{Type: "observed", Source: "cache.decisions", Fact: "decision",
			Host: in.Scope.Host, Path: orDefault(c.Path, cachePath),
			Decision: &adminapi.DiagnosisCacheDecision{Reason: c.Reason, Stage: c.Stage, HasQuery: c.HasQuery,
				ForRequest: mine(c), Background: c.Refresh}}
		if !c.Time.IsZero() {
			ev.Time = c.Time.UTC().Format(time.RFC3339Nano)
		}
		refreshShown = refreshShown || c.Refresh
		d.Evidence = append(d.Evidence, ev)
	}
	switch {
	case len(shown) == len(ds):
	case id == "":
		d.Limitations = append(d.Limitations, fmt.Sprintf("%d cache decisions match the path; the newest %d are shown.", len(ds), len(shown)))
	default:
		d.Limitations = append(d.Limitations, fmt.Sprintf("%d cache decisions match the path; the %d shown keep the deciding one and the newest made for request %s, then the newest for the path.", len(ds), len(shown), id))
	}
	if routed != in.Scope.Path {
		d.Limitations = append(d.Limitations, fmt.Sprintf("The router serves %s as %s, so decisions are read for %s.", in.Scope.Path, routed, routed))
	}
	if cachePath != routed {
		d.Limitations = append(d.Limitations, fmt.Sprintf("The selected location rewrites %s to %s before the cache, so decisions are read for %s; only those made for requests sent to %s describe this one.", routed, cachePath, cachePath, routed))
	}
	if id == "" {
		d.Limitations = append(d.Limitations, fmt.Sprintf(
			"Cache decisions are sampled per host and path for up to %s; without a request ID the newest decision for a %s request on %s may belong to any such request to the same path, and decisions for other methods or listeners are context.", decisionWindowLabel, in.Scope.Method, sel.Listen))
	} else {
		d.Limitations = append(d.Limitations,
			"Cache decisions are sampled per host and path for up to "+decisionWindowLabel+"; only decisions the cache made for request "+id+" decide the finding, and the others are shown as path-level context.")
	}
	if refreshShown {
		d.Limitations = append(d.Limitations, "A background refresh runs after the client response is served; its decisions are context and never decide how that response was served.")
	}
	if in.Cache.Overwritten {
		d.Limitations = append(d.Limitations, fmt.Sprintf("The server keeps at most %d cache decisions across all hosts and paths; it was full and overwrote decisions younger than %s, so decisions for this path may be missing.", decisionCapacity, decisionWindowLabel))
	}
	d.Limitations = append(d.Limitations, "Aggregate cache counters are not used.")

	if len(exchanges) > 1 {
		// One client-chosen ID, several requests: their decisions cannot be
		// told apart from the ID, so none decides.
		d.Code = adminapi.DiagnosisAmbiguous
		d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. %d requests to this path used request ID %s in the last %s, and the cache recorded decisions for each, so they cannot say which request you mean.",
			describeSelection(sel), len(exchanges), id, decisionWindowLabel)
		d.NextCheck = next("Send the request again with a unique X-Request-ID and diagnose that ID within "+decisionWindowLabel+".", cacheInspectCheck(in))
		d.NextCheck.Request = copyableRequest(in)
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}
	if deciding < 0 && unbound > 0 {
		// The ID was seen, but not for this method and listener: the cache
		// evidence describes a different request, so none decides.
		d.Code = adminapi.DiagnosisAmbiguous
		d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The cache recorded %d decision(s) under request ID %s in the last %s, but none for a %s request on %s, so they describe a different request and decide nothing for this one.",
			describeSelection(sel), unbound, id, decisionWindowLabel, in.Scope.Method, sel.Listen)
		d.NextCheck = next("Check the method and listener the request used, or send it again with a unique X-Request-ID, and diagnose it within "+decisionWindowLabel+".", cacheInspectCheck(in))
		d.NextCheck.Request = copyableRequest(in)
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}
	if deciding < 0 {
		d.Code = adminapi.DiagnosisCacheNoEvidence
		switch {
		case refreshes > 0 && id != "":
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The cache recorded only background refresh decisions for request %s in the last %s; the refresh ran after the client response was served, so they do not say how that response was served.",
				describeSelection(sel), id, decisionWindowLabel)
		case len(steps) > 0:
			// The request's own decisions are steps, such as stale-if-error
			// eligibility during validation, and no completed outcome followed.
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. For request %s the cache recorded only %s in the last %s, steps that do not show whether the response was stored or reused; no completed cache outcome was recorded for it.",
				describeSelection(sel), id, strings.Join(steps, ", "), decisionWindowLabel)
		case others > 0 && id == "":
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The cache recorded %d outcome decision(s) for this path in the last %s, but none for a %s request on %s to %s, so they describe other requests and decide nothing for this one.",
				describeSelection(sel), others, decisionWindowLabel, in.Scope.Method, sel.Listen, in.Scope.Path)
		case others > 0:
			// Path samples exist, but none was made for this request: reporting
			// the newest would answer for another request to the same path.
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The cache recorded %d outcome decision(s) for this path in the last %s, but none for request %s, so they may describe other requests and decide nothing for this one.",
				describeSelection(sel), others, decisionWindowLabel, id)
		case refreshes > 0:
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The recorded decisions for this path come from background refreshes, which do not say how a client response was served.", describeSelection(sel))
		case len(ds) == 0 && in.Cache.Overwritten:
			d.Evidence = append(d.Evidence, cacheUnavailable("no decision for this path remains; the full decision buffer overwrote recent decisions"))
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles, but no cache decision for this path remains. The server-wide buffer of %d decisions was full and overwrote recent ones, so a decision for this path may have been dropped.", describeSelection(sel), decisionCapacity)
		case len(ds) == 0:
			d.Evidence = append(d.Evidence, cacheUnavailable("no decision for this path in the last "+decisionWindowLabel))
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles, but no cache decision for this path was recorded in the last %s.", describeSelection(sel), decisionWindowLabel)
		default:
			d.Summary = fmt.Sprintf("The serving configuration selects %s, which the cache handles. The recorded decisions for this path (evictions or validation steps) do not show whether a response was stored or reused.", describeSelection(sel))
		}
		window := decisionWindowLabel
		if in.Cache.Overwritten {
			window = "a few seconds, before other traffic overwrites the decision"
		}
		confirm := "Send the request again and diagnose it within " + window + "."
		switch {
		case len(steps) > 0 && stepNext != "":
			confirm = stepNext + " Then send the request again and diagnose it within " + window + "."
		case others > 0:
			confirm = "Send the request again with a unique X-Request-ID and diagnose that ID within " + window + "."
		}
		d.NextCheck = next(confirm, cacheInspectCheck(in))
		d.NextCheck.Request = copyableRequest(in)
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}
	newest, outcome := &ds[deciding], cacheOutcomes[ds[deciding].Reason]
	if g, current := newest.Generation, in.Simulation.Generation; g != 0 && current != 0 && g != current {
		// The cache recorded the generation that dispatched the request; a
		// request in flight across a reload records after the activation but
		// was handled by the earlier generation.
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Freshness.State = "stale"
		d.Summary = fmt.Sprintf("The request reference predates the serving target: serving generation %d handled the request the deciding cache decision (%s) was made for, and the simulation describes generation %d. The cache policy describes the current target, not necessarily the one that handled the request.", g, newest.Reason, current)
		d.NextCheck = next("Send the request again under the current target and diagnose it.", statusCheck(), cacheInspectCheck(in))
		d.NextCheck.Request = copyableRequest(in)
		d.NextCheck.Docs = DocsCacheDiagnose
		return
	}

	d.Conclusion = adminapi.ConclusionLikely
	d.Freshness.State = "current"
	what := "the newest cache decision for this path"
	if id != "" {
		what = "the newest cache decision for request " + id
	}
	if newest.HasQuery {
		what += " (a request with a query string)"
	}
	head := fmt.Sprintf("The serving configuration selects %s, which the cache handles. %s is %s (%s stage)",
		describeSelection(sel), capitalize(what), newest.Reason, newest.Stage)
	switch outcome {
	case cacheBypass:
		d.Code = adminapi.DiagnosisCacheBypassObserved
		d.Summary = head + ": the request skipped cache lookup and storage."
	case cacheNotStored:
		d.Code = adminapi.DiagnosisCacheNotStored
		d.Summary = head + ": the response was not stored."
		if newest.Reason == "sse_bypass" {
			d.Summary = head + ": the origin answered with a live event stream, which was served without being captured or stored."
			if validated(ds, deciding) {
				d.Summary = head + ": the cached response needed validation and the origin answered with a live event stream, which was served without being captured or stored."
			}
		}
		if newest.Reason == fillLockTimeout {
			// No cached response existed yet: the request stopped waiting
			// for another request's fill and went to the origin uncached.
			d.Summary = head + ": the request stopped waiting for another request's fill and was served from the origin without being stored."
		}
	case cacheStored:
		d.Code = adminapi.DiagnosisCacheStoredObserved
		d.Summary = head + ": the response came from the upstream and was stored."
	case cacheReused:
		d.Code = adminapi.DiagnosisCacheReuseObserved
		d.Summary = head + ": a cached response was reused."
	case cacheReuseRefused:
		d.Code = adminapi.DiagnosisCacheReuseRefused
		d.Summary = head + ": a cached response existed but was not reused."
	}
	switch {
	case generic >= 0 && ds[generic].Reason == rangeFallback:
		d.Summary += " The cache then passed the range request to the origin whole (range_bypass)."
	case generic >= 0:
		d.Summary += fmt.Sprintf(" The cache then recorded the summary decision %s for the same request; this is its specific cause.", ds[generic].Reason)
	}
	if id != "" {
		for _, c := range ds[:deciding] {
			if c.Refresh && mine(c) && cacheOutcomes[c.Reason] != cacheContext {
				d.Summary += fmt.Sprintf(" A background refresh this request triggered then recorded %s (%s stage); it updates the cache for later requests and did not serve this one.", c.Reason, c.Stage)
				break
			}
		}
	}
	if !in.ActivatedAt.IsZero() && newest.Time.Before(in.ActivatedAt) {
		d.Conclusion = adminapi.ConclusionUnknown
		d.Freshness.State = "stale"
		d.Summary += " That decision predates the serving generation's activation, so it may describe an earlier configuration."
	}
	if outcome == cacheReused && rec != nil && rec.Responder != "" {
		d.Conclusion = adminapi.ConclusionUnknown
		d.Summary += fmt.Sprintf(" The record for request %s names upstream %s as the responder, so that request was not served from the cache.", in.Scope.RequestID, rec.Responder)
	}
	confirm := newest.NextStep
	if confirm == "" {
		confirm = "Inspect the cache for the path."
	}
	d.NextCheck = next(confirm, cacheInspectCheckFor(in, newest))
	if d.Conclusion == adminapi.ConclusionUnknown {
		d.NextCheck.Request = copyableRequest(in)
	}
	d.NextCheck.Docs = DocsCacheDiagnose
	if d.Freshness.State == "current" && d.Conclusion != adminapi.ConclusionUnknown &&
		rec != nil && rec.Generation == in.Target.Generation && rec.RouteID != "" &&
		rec.RouteID == sel.RouteID && rec.Listen == sel.Listen && rec.TLS == (in.Simulation.Scheme == "https") &&
		newest.Exchange != 0 && newest.Exchange == rec.CacheExchange && newest.Generation == rec.Generation &&
		!newest.HostUnlisted && middleware.CanonicalHTTPHost(newest.RecordedHost) == rec.Host &&
		!rec.Time.IsZero() && !newest.Time.Before(rec.Time) {
		d.CacheTool = &adminapi.DiagnosisCacheToolContext{Host: in.Scope.Host, RouteID: rec.RouteID}
	}
	reviewDecision := newest
	if outcome == cacheNotStored && id != "" && newest.Exchange != 0 {
		for i := deciding + 1; i < len(ds); i++ {
			c := &ds[i]
			if c.Exchange == newest.Exchange && c.Generation == newest.Generation &&
				!c.Refresh && mine(*c) && cacheOutcomes[c.Reason] == cacheReuseRefused {
				d.Summary += fmt.Sprintf(" Before fetching this response, the cache refused to reuse an existing representation (%s).", c.Reason)
				reviewDecision = c
				break
			}
		}
	}
	if selector, ok := cachePurgeReviewSelector(in, d, reviewDecision, rec); ok {
		d.CachePurge = &adminapi.DiagnosisCachePurgeReview{Selector: selector}
		d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{
			CLI: "jul cache purge --preview --url " + shellQuote(selector.URL) + " --route-id " + shellQuote(selector.RouteID) + " --diagnosis-token <diagnosis-token>",
			API: "POST /api/v1/cache/purge/preview", Permission: "cache:purge",
			Purpose: "Confirm the exact URL and review the native preview before separately approving invalidation. Purge removes cached representations, not the rule that refused reuse.",
		})
	}
}

func cachePurgeReviewSelector(in Input, d *adminapi.Diagnosis, decision *CacheDecision, rec *Record) (adminapi.CacheSelector, bool) {
	sel := in.Simulation.Selected
	host, path := decision.RecordedHost, decision.RecordedPath
	if in.CanPreviewCachePurge == nil || in.TargetChanged || in.Scope.RequestID == "" ||
		cacheOutcomes[decision.Reason] != cacheReuseRefused || d.Conclusion == adminapi.ConclusionUnknown ||
		decision.Reason == "route_ownership_mismatch" ||
		decision.Refresh || decision.HasQuery || decision.HostUnlisted || decision.Exchange == 0 ||
		decision.Generation == 0 || decision.Generation != in.Target.Generation ||
		decision.Time.IsZero() || in.ActivatedAt.IsZero() || decision.Time.Before(in.ActivatedAt) ||
		rec == nil || rec.Generation != decision.Generation ||
		sel == nil || sel.RouteID == "" || rec.RouteID != sel.RouteID || rec.Listen != sel.Listen ||
		rec.TLS != (in.Simulation.Scheme == "https") ||
		host == "" || !validHostHeader(host) || path == "" || path != decision.Path || path != in.Scope.Path ||
		strings.ContainsAny(path, "?#") {
		return adminapi.CacheSelector{}, false
	}
	u, err := url.ParseRequestURI(path)
	if err != nil || u.Host != "" || u.IsAbs() || u.Path == "" || u.EscapedPath() != path {
		return adminapi.CacheSelector{}, false
	}
	u.Host, u.Scheme = host, in.Simulation.Scheme
	if u.Scheme != "http" && u.Scheme != "https" {
		return adminapi.CacheSelector{}, false
	}
	selector := adminapi.CacheSelector{Kind: "exact_url", URL: u.String(), RouteID: sel.RouteID}
	return selector, in.CanPreviewCachePurge(selector)
}

// genericOutcomes are summary decisions the cache records after a more
// specific companion for the same exchange, such as capture_not_stored after
// response_no_store.
var genericOutcomes = map[string]bool{"capture_not_stored": true, "stale_reuse": true}

// rangeFallback is recorded when a range request, after its lookup and fill,
// is passed to the origin whole. The older decision of any stage for the same
// exchange (response_no_store, vary_request_mismatch, fill_lock_timeout)
// says what the cache did; the fallback does not mean lookup was skipped.
const rangeFallback = "range_bypass"

const fillLockTimeout = "fill_lock_timeout"

// specificCause returns the older companion of a generic deciding decision
// that names its specific cause: same exchange and refresh, same outcome. It
// returns i when there is none.
func specificCause(ds []CacheDecision, i int) int {
	fallback := i >= 0 && ds[i].Reason == rangeFallback
	if i < 0 || ds[i].Exchange == 0 || !genericOutcomes[ds[i].Reason] && !fallback {
		return i
	}
	want := cacheOutcomes[ds[i].Reason]
	for j := i + 1; j < len(ds); j++ {
		c := ds[j]
		_, outcome := cacheOutcomes[c.Reason]
		if c.Exchange == ds[i].Exchange && c.Refresh == ds[i].Refresh && !genericOutcomes[c.Reason] && c.Reason != rangeFallback &&
			(cacheOutcomes[c.Reason] == want || fallback && outcome && cacheOutcomes[c.Reason] != cacheContext) {
			return j
		}
	}
	return i
}

// validated reports whether the exchange of ds[i] validated a cached response
// before its outcome: an older validation-stage decision of the same exchange.
func validated(ds []CacheDecision, i int) bool {
	for _, c := range ds[i+1:] {
		if c.Exchange != 0 && c.Exchange == ds[i].Exchange && c.Refresh == ds[i].Refresh && c.Stage == "validation" {
			return true
		}
	}
	return false
}

// shownDecisions bounds the evidence to MaxCacheDecisions. It keeps the
// deciding decision, then the newest made for the diagnosed request, then the
// newest for the path, in their original newest-first order.
func shownDecisions(ds []CacheDecision, deciding int, mine func(CacheDecision) bool) []CacheDecision {
	if len(ds) <= MaxCacheDecisions {
		return ds
	}
	keep := make([]bool, len(ds))
	n := 0
	if deciding >= 0 {
		keep[deciding], n = true, 1
	}
	for _, own := range []bool{true, false} {
		for i := range ds {
			if n < MaxCacheDecisions && !keep[i] && (!own || mine(ds[i])) {
				keep[i] = true
				n++
			}
		}
	}
	out := make([]CacheDecision, 0, MaxCacheDecisions)
	for i, k := range keep {
		if k {
			out = append(out, ds[i])
		}
	}
	return out
}

// cacheIneligible names the first serving switch that keeps the cache from
// handling the request, or "" when the cache wraps it.
func cacheIneligible(p adminapi.DiagnosisCachePolicy, sel *adminapi.DiagnosisSelection, method string) string {
	switch {
	case !p.Enabled:
		return "the response cache is disabled ([cache].enabled = false)"
	case !p.ActionCacheable:
		return "the cache wraps only proxy, FastCGI and plugin locations, and this selection " + actionPhrase(sel)
	case !p.Route:
		return "the location does not enable caching (cache = false)"
	case !p.MethodCacheable:
		return "only GET and HEAD responses are cached, and the method is " + method
	}
	return ""
}

func actionPhrase(sel *adminapi.DiagnosisSelection) string {
	switch sel.Action {
	case adminapi.DiagnosisActionRedirectHTTPS:
		return "redirects HTTP to HTTPS"
	case adminapi.DiagnosisActionRewriteRedirect:
		return "redirects through a rewrite"
	case adminapi.DiagnosisActionWithdrawn:
		return "is withdrawn"
	case adminapi.DiagnosisActionPacingMethodRefusal:
		return "only runs route policy checks for a pacing method refusal"
	}
	return "uses the " + sel.Action + " action"
}

func cacheUnavailable(detail string) adminapi.DiagnosisEvidence {
	return adminapi.DiagnosisEvidence{Type: "unavailable", Source: "cache.decisions", Detail: detail}
}

// inspectablePath escapes a decoded path only where cache inspection refuses
// the raw byte (non-ASCII, control, space, '%' or backslash); other bytes stay
// as clients usually send them.
func inspectablePath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if c := p[i]; c <= 0x20 || c >= 0x7f || c == '%' || c == '\\' {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// nextWithInspect adds the cache inspection to checks, confirming with
// without when inspection cannot select the host.
func nextWithInspect(in Input, with, without string, checks ...adminapi.DiagnosisNativeCheck) adminapi.DiagnosisNextCheck {
	check := cacheInspectCheck(in)
	if check.CLI == "" {
		return next(without, checks...)
	}
	return next(with, append(checks, check)...)
}

// cacheInspectCheck names the read-only cache inspection for the path the
// cache keys: a location rewrite stores under the rewritten path, not the one
// the client sent.
func cacheInspectCheck(in Input) adminapi.DiagnosisNativeCheck {
	if len(in.Cache.Decisions) > 0 {
		return cacheInspectCheckFor(in, &in.Cache.Decisions[0])
	}
	return fallbackInspectCheck(in)
}

// fallbackInspectCheck names the inspection of the diagnosed path when no
// decision says how the cache recorded it, or nothing when inspection
// selects no spelling of the host.
func fallbackInspectCheck(in Input) adminapi.DiagnosisNativeCheck {
	t := in.CacheInspect
	if t.Refused {
		return adminapi.DiagnosisNativeCheck{}
	}
	host := t.Host
	if host == "" {
		host = inspectHost(in.Scope.Host)
	}
	check := inspectCheck(host, inspectablePath(orDefault(in.Simulation.CachePath, in.routedPath())), false)
	if t.Routed {
		check.Purpose += "; inspection refuses the Host spelling " + in.Scope.Host + ", so it may not list entries stored under it"
	}
	return check
}

// cacheInspectCheckFor names the inspection that shows decision c: the Host
// (with any port) and escaped path the cache recorded it under, which
// diagnosis matched on any port and decoded.
func cacheInspectCheckFor(in Input, c *CacheDecision) adminapi.DiagnosisNativeCheck {
	if c.RecordedHost == "" || c.RecordedPath == "" {
		return fallbackInspectCheck(in)
	}
	check := inspectCheck(c.RecordedHost, escapedPath(c.RecordedPath), c.HasQuery)
	if c.HostUnlisted {
		check.Purpose += "; the decision's Host spelling cannot be selected, so inspection may not list it"
	}
	return check
}

// inspectHost is the spelling of host that cache inspection selects: the
// router serves "example.com." and "example.com:080" as example.com, which
// a host selector refuses.
func inspectHost(host string) string {
	if canonical := middleware.CanonicalHTTPHost(host); canonical != "" {
		return canonical
	}
	return host
}

// escapedPath keeps an already escaped path's escapes and escapes only the
// bytes a request URI cannot carry.
func escapedPath(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if c := p[i]; c <= 0x20 || c >= 0x7f || c == '\\' {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// inspectCheck takes path in the escaped form inspection selectors match.
// query reports that the decision to show was for a request with a query
// string.
func inspectCheck(host, path string, query bool) adminapi.DiagnosisNativeCheck {
	// A prefix selector also shows query variants; it refuses "/", "*"
	// and "//", where the exact URI is inspected instead. An exact URI
	// cannot name a query the cache did not record, and no selector can
	// name a path the selector syntax refuses, so those decisions are shown
	// by inspecting the whole host.
	selector, scope := " --prefix "+shellQuote(path), "path"
	if path == "/" || strings.Contains(path, "*") || strings.Contains(path, "//") {
		selector = " --uri " + shellQuote(path)
		if query {
			selector = ""
		}
	}
	if !selectablePath(path) {
		selector = ""
	}
	if selector == "" {
		scope = "host"
	}
	return adminapi.DiagnosisNativeCheck{
		CLI:        "jul cache inspect --host " + shellQuote(host) + selector + " --json",
		API:        "POST /api/v1/cache/inspect",
		Permission: PermCacheInspect,
		Purpose:    "read the cached representations and the sampled decisions for the " + scope + "; inspection changes nothing",
	}
}

// selectablePath reports whether a cache selector accepts the escaped path,
// mirroring the cache's own URI rules: no control, space, non-ASCII,
// backslash, query or fragment byte, raw or percent-encoded, no malformed
// escape, no dot segment, and at most 2048 bytes.
func selectablePath(path string) bool {
	if path == "" || path[0] != '/' || len(path) > 2048 || strings.ContainsAny(path, "?#") {
		return false
	}
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c <= 0x20 || c >= 0x7f || c == '\\' {
			return false
		}
		if c == '%' {
			if i+2 >= len(path) {
				return false
			}
			b, err := strconv.ParseUint(path[i+1:i+3], 16, 8)
			if err != nil || b <= 0x1f || b == 0x7f || b == '\\' {
				return false
			}
		}
	}
	for _, seg := range strings.Split(path[1:], "/") {
		switch strings.ToLower(seg) {
		case ".", "..", "%2e", "%2e.", ".%2e", "%2e%2e":
			return false
		}
	}
	return true
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
