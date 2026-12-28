// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package diagnose classifies one request against the serving simulation and
// the evidence Jul already records, producing a jul.diagnosis.v1 finding. It is
// pure: callers read the sources, apply the budgets and pass the results in.
// The rule order mirrors the reference oracle in
// scripts/askjul-diagnose-fixture.py (docs/specs/ask-jul-diagnose.md).
package diagnose

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
)

// Budgets approved for the #792 pilot.
const (
	MaxRecords  = 512
	MaxBytes    = 1 << 20
	MaxDuration = 2 * time.Second
)

// Native reads and documentation a next check may name.
const (
	PermStatusRead        = "status:read"
	PermObservabilityRead = "observability:read"
	DocsLocations         = "docs/configuration.md#serverslocations"
	DocsPredicates        = "docs/configuration.md#request-predicates"
	DocsAccessLog         = "docs/configuration.md#observabilityaccess_log"
	DocsDiagnose          = "docs/ask-jul.md#diagnose-a-request"
	AccessLogEnabledField = "observability.access_log.enabled"
)

// Simulation is the serving-snapshot dry run of the request.
type Simulation struct {
	Selected   *adminapi.DiagnosisSelection
	Candidates int
	// PacingAllow is the effective Allow header for a simulated named-method refusal.
	PacingAllow string
	// Determinate means the router established either a selected route or a
	// conclusive no-route result; missing inputs and unstable configs are false.
	Determinate bool
	// TargetRedacted means the displayed target differs from the configured
	// value, so intent cannot be compared against that display.
	TargetRedacted bool
	// Scheme is "https" when the selected server terminates TLS.
	Scheme string
	// Problem explains why no route was simulated; empty when Selected is set.
	Problem string
	// Indeterminate names the missing header and query inputs on visited
	// locations. A diagnosis takes no request headers or query, so when any
	// exist the real winner may differ and Selected is nil.
	Indeterminate []string
	// Generation is the serving handler generation simulated.
	Generation uint64
	// Backends are the attempt labels the selected location can reach in that
	// generation. BackendsKnown is false when the set is discovered at
	// runtime, so an attempt cannot be compared with it.
	Backends      []string
	BackendsKnown bool
	// Location is the selected effective location; never shown.
	Location *config.LocationConfig
	// ServingListen is the selected server block's resolved listener, the
	// address the cache records with each decision. Selected.Listen shows the
	// published value, which may be an unexpanded ${ENV} reference; never
	// shown.
	ServingListen string
	// CachePath is the path the selected location's rewrites hand the
	// cache, or "" when they do not change the diagnosed path. The cache
	// records decisions under this path.
	CachePath string
	// ServesSentPath reports that the router answers before canonicalizing
	// the path, so the access log records it as sent: a server that
	// redirects to HTTPS, or no server for the host; never shown.
	ServesSentPath bool
}

// ObservationState says what the access-log tail read produced.
type ObservationState int

// Observation states.
const (
	// ObservationNotRequested means no request reference was supplied.
	ObservationNotRequested ObservationState = iota
	// ObservationRead means the tail was read within budget.
	ObservationRead
	// ObservationDenied means the caller lacks observability:read.
	ObservationDenied
	// ObservationDisabled means the serving config disables access records.
	ObservationDisabled
	// ObservationUnreadable means the tail source is absent.
	ObservationUnreadable
	// ObservationLimit means a budget stopped the read.
	ObservationLimit
)

// Record is one access-log tail entry carrying the request reference.
type Record struct {
	Time           time.Time
	Method         string
	Host           string
	Path           string
	Status         int
	UpstreamReason string
	// Generation, Attempts, AttemptsTotal, AttemptsTruncated and Responder
	// are absent from records written before attribution existed.
	Generation           uint64
	Attempts             []adminapi.DiagnosisAttempt
	AttemptsTotal        int
	AttemptsTruncated    bool
	UpstreamNotAttempted string
	Responder            string
	RouteID              string
	Route                middleware.ServingRouteCoordinates
	GRPC                 middleware.GRPCRequestOutcome
	Plugin               middleware.PluginInvocationOutcome
	// ClientPath is the path the client sent when a location rewrite changed
	// it to Path, or "". The request is correlated by the path it was sent to.
	ClientPath              string
	Traffic                 middleware.TrafficDecision
	RateDecision            *middleware.RateDecision
	PacingReason            string
	PacingDirection         string
	PacingTier              string
	PacingPool              string
	DownloadDeliveryRefusal bool
	Listen                  string
	TLS                     bool
	CacheExchange           uint64
	WAFEventID              string
}

// sentTo is the path the client sent the recorded request to.
func (r Record) sentTo() string { return orDefault(r.ClientPath, r.Path) }

// attributed reports whether the record carries the attribution fields.
func (r Record) attributed() bool { return r.Generation != 0 }

// Observation is the result of the bounded tail read.
type Observation struct {
	State ObservationState
	// Matches are the records carrying the request ID, newest first.
	Matches []Record
	// Full reports that the tail was at capacity, so an older record may have
	// been evicted.
	Full bool
	// Limit names the budget that stopped the read.
	Limit string
	// Records and Bytes measure what the read consumed.
	Records, Bytes int
}

// Key is the request as the tail records it: the tail strips the port from
// the host and redacts the path, so correlation compares those forms.
type Key struct {
	Method, Host, Path string
	// Inexact explains why the tail form cannot distinguish the supplied
	// request from others, for example a redacted path; empty when it can.
	Inexact string
}

// Input is everything the classifier consumes. It performs no reads.
type Input struct {
	Scope       adminapi.DiagnosisScope
	Key         Key
	Simulation  Simulation
	Target      adminapi.DiagnosisTarget
	ActivatedAt time.Time
	// TargetChanged reports the serving target changed while evidence was read.
	TargetChanged bool
	// HostListeners are the listeners that would accept Scope.Host. The tail
	// records no listener, so a record for a host served by several is ambiguous.
	HostListeners []string
	SentUnder     *adminapi.DiagnosisTarget
	Expected      *adminapi.DiagnosisTarget
	Observation   Observation
	Provenance    adminapi.DiagnosisProvenance
	Now           time.Time
	// FreshRequestID is used in a copyable request when one is offered.
	FreshRequestID string
	// Cache is the cache question's evidence; unused for the route question.
	Cache       CacheInput
	GRPCEnabled bool
	// CacheInspect is the host a cache inspection for Scope selects, known
	// before any evidence is read.
	CacheInspect CacheInspectTarget
	// CanPreviewCachePurge checks the selector against the pinned native
	// configuration. Nil means this caller cannot review a purge.
	CanPreviewCachePurge func(adminapi.CacheSelector) bool
	// RoutedPath is Scope.Path as the router serves it, dot segments removed
	// and repeated slashes merged, when that differs; the cache records
	// decisions under it.
	RoutedPath string
}

func (in Input) routedPath() string { return orDefault(in.RoutedPath, in.Scope.Path) }

// CacheInspectTarget is how cache inspection selects the diagnosed host.
type CacheInspectTarget struct {
	// Host is the selected spelling; empty when not worked out, in which
	// case the routed form of Scope.Host is named.
	Host string
	// Routed reports that inspection refuses the client's spelling, so Host
	// is the routed host and may not list entries stored under the spelling.
	Routed bool
	// Refused reports that inspection selects no spelling of the host.
	Refused bool
}

// Diagnose classifies in and returns the finding.
func Diagnose(in Input) adminapi.Diagnosis {
	d := adminapi.Diagnosis{
		Schema:      adminapi.DiagnosisSchemaV1,
		Conclusion:  adminapi.ConclusionUnknown,
		Scope:       in.Scope,
		Simulation:  adminapi.DiagnosisSimulation{Intent: intent(in)},
		Attribution: "unattributed",
		Target:      in.Target,
		Evidence:    []adminapi.DiagnosisEvidence{},
		Freshness: adminapi.DiagnosisFreshness{
			ObservedAt: in.Now.UTC().Format(time.RFC3339Nano),
			State:      "unknown",
		},
		Provenance: in.Provenance,
	}
	if !in.ActivatedAt.IsZero() {
		d.Freshness.GenerationActivatedAt = in.ActivatedAt.UTC().Format(time.RFC3339Nano)
	}
	d.Provenance.Producer = "jul"
	d.Provenance.RecordsRead = in.Observation.Records
	d.Provenance.BytesRead = in.Observation.Bytes
	d.Provenance.Provider = "not_used"

	if TargetMismatch(in.Expected, in.Target) {
		d.Code = adminapi.DiagnosisTargetMismatch
		d.Summary = fmt.Sprintf("The supplied target (%s) is not the serving target (%s). No evidence was read.",
			describeTarget(*in.Expected), describeTarget(in.Target))
		d.NextCheck = next("Read the current target and diagnose again against it.", statusCheck())
		return d
	}

	if in.Scope.Question == adminapi.DiagnosisQuestionGRPC && !in.GRPCEnabled {
		d.Code = "grpc.capability_unavailable"
		d.Summary = "This Jul binary does not include the grpc capability."
		d.NextCheck = next("Check the build capabilities on the intended target.", statusCheck())
		return d
	}
	d.Evidence = append(d.Evidence, simulatedEvidence(in.Simulation))
	if in.Scope.Question == adminapi.DiagnosisQuestionCache {
		cacheFinding(&d, in)
		return d
	}

	obs := in.Observation
	switch obs.State {
	case ObservationDenied:
		d.Code = adminapi.DiagnosisPermissionDenied
		d.Evidence = append(d.Evidence, unavailable("missing permission "+PermObservabilityRead))
		d.Summary = "The serving simulation is shown, but reading request evidence needs " + PermObservabilityRead + ", which this principal does not hold."
		d.NextCheck = next("Ask an administrator for "+PermObservabilityRead+", or have a holder diagnose the request.", statusCheck())
		return d
	case ObservationLimit:
		d.Code = adminapi.DiagnosisLimitReached
		d.Evidence = append(d.Evidence, unavailable("budget reached: "+obs.Limit))
		d.Summary = "Diagnosis stopped at the " + obs.Limit + " budget before the evidence was complete. No conclusion is drawn."
		d.NextCheck = next("Retry once your other diagnosis finishes, or read the recent records directly.", logsCheck())
		return d
	case ObservationUnreadable:
		d.Code = adminapi.DiagnosisMalformed
		d.Evidence = append(d.Evidence, unavailable("the access-log tail is not available in this process"))
		d.Summary = "The access-log tail could not be read, so no conclusion is drawn."
		d.NextCheck = next("Read the recent records directly.", statusCheck(), logsCheck())
		return d
	}

	for _, r := range obs.Matches {
		d.Evidence = append(d.Evidence, observedEvidence(in.Scope.RequestID, r))
	}
	if len(obs.Matches) > 0 {
		if why := ambiguity(in, obs.Matches); why != "" {
			d.Code = adminapi.DiagnosisAmbiguous
			d.Summary = fmt.Sprintf("Request %s cannot be correlated to one record: %s. No conclusion is drawn.", in.Scope.RequestID, why)
			d.NextCheck = next("Send the request again with a unique X-Request-ID and diagnose that ID; name the listener if several accept the host.", logsCheck())
			d.NextCheck.Request = copyableRequest(in)
			return d
		}
	}
	var rec *Record
	if len(obs.Matches) == 1 {
		rec = &obs.Matches[0]
	}
	contradiction := ""
	switch {
	case in.Scope.Question == adminapi.DiagnosisQuestionGRPC:
		// Protocol evidence is distinct from generic HTTP upstream attribution.
	case rec == nil || !rec.attributed():
		d.Limitations = append(d.Limitations, "The access-log tail does not record which upstream was attempted or responded, so the target is unattributed.")
	default:
		d.Evidence = append(d.Evidence, attemptEvidence(*rec)...)
		d.Attribution, contradiction = attribution(*rec)
		if rec.AttemptsTruncated {
			d.Limitations = append(d.Limitations, fmt.Sprintf("The request made %d upstream attempts; the record keeps the first %d, so no target is concluded.", rec.AttemptsTotal, len(rec.Attempts)))
		}
	}

	if why := staleness(in); why != "" {
		d.Code = adminapi.DiagnosisStaleGeneration
		d.Freshness.State = "stale"
		d.Summary = "The request reference predates the serving target: " + why + ". The simulation describes the current target, not necessarily the one that handled the request."
		if rec != nil && rec.attributed() && len(rec.Attempts) > 0 {
			d.Summary += " The recorded attempts are shown as observed but are not compared with the simulation."
		}
		d.NextCheck = next("Send the request again under the current target and diagnose the new request ID.", statusCheck(), logsCheck())
		d.NextCheck.Request = copyableRequest(in)
		return d
	}

	if len(in.Simulation.Indeterminate) > 0 {
		d.Code = adminapi.DiagnosisRouteIndeterminate
		d.Summary = fmt.Sprintf("The serving selection depends on request headers or query parameters, which a diagnosis does not take (%s). The observed outcome is shown separately. No routing conclusion is drawn.",
			strings.Join(in.Simulation.Indeterminate, ", "))
		d.NextCheck = next("Compare the client headers and query string with the named routing conditions in the serving configuration.", statusCheck(), logsCheck())
		d.NextCheck.Docs = DocsPredicates
		return d
	}

	if in.Simulation.Selected == nil {
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = "No route was simulated: " + in.Simulation.Problem + " No routing conclusion is drawn."
		d.NextCheck = next("Compare the host, path and listener with the serving configuration's server blocks.", statusCheck())
		d.NextCheck.Docs = DocsLocations
		return d
	}
	sel := in.Simulation.Selected
	description := describeSelection(sel)
	if sel.Action == adminapi.DiagnosisActionPacingMethodRefusal && in.Simulation.PacingAllow != "" {
		description += fmt.Sprintf("; if those checks pass, %s receives 405 with Allow: %s", in.Scope.Method, in.Simulation.PacingAllow)
	}
	if in.Scope.Question == adminapi.DiagnosisQuestionGRPC {
		grpcFinding(&d, in, sel, rec)
		return d
	}
	if rec != nil && rec.Generation != 0 && rec.Generation == in.Target.Generation && rec.RouteID != "" &&
		rec.RouteID == sel.RouteID && rec.Plugin.Outcome != "" {
		d.Evidence = append(d.Evidence, pluginEvidence(in.Scope.RequestID, *rec))
	}

	if len(obs.Matches) == 1 && obs.Matches[0].Status == 0 {
		d.Code = adminapi.DiagnosisMalformed
		d.Summary = fmt.Sprintf("The record for request %s has no status, so no conclusion is drawn.", in.Scope.RequestID)
		d.NextCheck = next("Read the record directly.", logsCheck())
		return d
	}

	if len(obs.Matches) == 0 {
		d.Code = adminapi.DiagnosisObservationUnavailable
		switch obs.State {
		case ObservationDisabled:
			d.Evidence = append(d.Evidence, unavailable("access records are disabled by "+AccessLogEnabledField))
			d.Summary = fmt.Sprintf("The serving configuration selects %s, but access records are disabled (%s = false), so no request can be observed.", description, AccessLogEnabledField)
			d.NextCheck = next("Enable "+AccessLogEnabledField+" in the serving configuration, then send the request again.", statusCheck())
			d.NextCheck.Docs = DocsAccessLog
			return d
		case ObservationNotRequested:
			d.Summary = fmt.Sprintf("The serving configuration selects %s. No request reference was supplied, so nothing was observed.", description)
			d.NextCheck = next("Send a request with a unique X-Request-ID (Jul sends nothing itself), then diagnose that ID.", logsCheck(), statusCheck())
		default:
			d.Evidence = append(d.Evidence, unavailable("no record carries request ID "+in.Scope.RequestID))
			d.Summary = fmt.Sprintf("The serving configuration selects %s, but no access record carries request ID %s.", description, in.Scope.RequestID)
			if obs.Full {
				d.Limitations = append(d.Limitations, fmt.Sprintf("The tail holds only the newest %d records; an older record may have been evicted.", MaxRecords))
			}
			d.NextCheck = next("Repeat the request with a fresh X-Request-ID and diagnose it promptly.", logsCheck(), statusCheck())
		}
		d.NextCheck.Request = copyableRequest(in)
		return d
	}

	r := obs.Matches[0]
	d.Freshness.State = "current"
	if r.attributed() {
		attributedFinding(&d, in, r, contradiction)
		return d
	}
	d.Code = adminapi.DiagnosisTargetUnattributed
	var b strings.Builder
	fmt.Fprintf(&b, "Request %s returned %d", in.Scope.RequestID, r.Status)
	if r.UpstreamReason != "" {
		fmt.Fprintf(&b, " with upstream error %s", r.UpstreamReason)
	}
	fmt.Fprintf(&b, ". The serving configuration selects %s", description)
	switch d.Simulation.Intent {
	case "differs":
		fmt.Fprintf(&b, ", not the intended target %s", in.Scope.IntendedTarget)
	case "matches":
		b.WriteString(", the intended target")
	}
	b.WriteString(". No available source shows which upstream was attempted or responded.")
	d.Summary = b.String()
	if check, ok := terminalActionCheck(sel.Action); ok {
		d.NextCheck = check
		return d
	}
	confirm := fmt.Sprintf("Check %s's own log for X-Request-ID %s.", targetName(sel), in.Scope.RequestID)
	if r.UpstreamReason != "" {
		confirm = fmt.Sprintf("Check whether %s accepts connections, and its own log for X-Request-ID %s.", targetName(sel), in.Scope.RequestID)
	}
	d.NextCheck = next(confirm, statusCheck())
	d.NextCheck.Docs = DocsLocations
	return d
}

func terminalActionCheck(action string) (adminapi.DiagnosisNextCheck, bool) {
	var confirm string
	switch action {
	case adminapi.DiagnosisActionRewriteRedirect:
		confirm = "Check the matched location's rewrite rules and the redirect response's Location header."
	case adminapi.DiagnosisActionRedirectHTTPS:
		confirm = "Check the selected server block's redirect_https setting and send the request to its HTTPS endpoint."
	case adminapi.DiagnosisActionWithdrawn:
		confirm = "Check whether this location is intentionally withdrawn in the serving configuration."
	case adminapi.DiagnosisActionPacingMethodRefusal:
		check := next("Check the named pacing method policy and any earlier route policy refusal.", statusCheck(), logsCheck())
		check.Docs = DocsLocations
		return check, true
	default:
		return adminapi.DiagnosisNextCheck{}, false
	}
	check := next(confirm, statusCheck())
	check.Docs = DocsLocations
	return check, true
}

func intent(in Input) string {
	sel := in.Simulation.Selected
	want := strings.TrimSpace(in.Scope.IntendedTarget)
	if sel == nil || want == "" || (sel.Target == "" && sel.Upstream == "") {
		return "unknown"
	}
	if sel.Upstream != "" && want == sel.Upstream {
		return "matches"
	}
	if in.Simulation.TargetRedacted || config.ContainsSecretRef(sel.Target) {
		return "unknown"
	}
	if strings.TrimRight(want, "/") == strings.TrimRight(sel.Target, "/") {
		return "matches"
	}
	return "differs"
}

func ambiguity(in Input, matches []Record) string {
	if len(matches) > 1 {
		return fmt.Sprintf("%d records carry it", len(matches))
	}
	r := matches[0]
	switch {
	case r.Method != in.Key.Method:
		return "the record's method is " + r.Method + ", not " + in.Key.Method
	case !strings.EqualFold(r.Host, in.Key.Host):
		return "the record's host is " + r.Host + ", not " + in.Key.Host
	case r.sentTo() != in.Key.Path && r.ClientPath != "":
		return "the record's request was sent to " + r.ClientPath + " (rewritten to " + r.Path + "), not " + in.Key.Path
	case r.sentTo() != in.Key.Path:
		return "the record's path is " + r.Path + ", not " + in.Key.Path
	case in.Key.Inexact != "":
		return in.Key.Inexact
	case len(in.HostListeners) > 1:
		return fmt.Sprintf("%d listeners accept host %s and the record names none", len(in.HostListeners), in.Key.Host)
	}
	return ""
}

func staleness(in Input) string {
	if in.SentUnder != nil {
		if in.SentUnder.BootID != "" && in.SentUnder.BootID != in.Target.BootID {
			return "Jul restarted after it was sent (boot_id changed)"
		}
		if in.SentUnder.ServingVersion != "" && in.SentUnder.ServingVersion != in.Target.ServingVersion {
			return "the serving configuration changed after it was sent (serving_version changed)"
		}
	}
	if in.TargetChanged {
		return "the serving target changed while evidence was read"
	}
	if m := in.Observation.Matches; len(m) == 1 && (m[0].attributed() || m[0].Plugin.Outcome != "") {
		// The record names the generation that dispatched it, which binds
		// more tightly than a time bound: a request in flight across a reload
		// finishes after the activation but was not handled by it.
		currentGeneration := in.Target.Generation
		if currentGeneration == 0 {
			currentGeneration = in.Simulation.Generation
		}
		if currentGeneration != 0 && m[0].Generation != currentGeneration {
			return fmt.Sprintf("serving generation %d handled it, and the simulation describes generation %d", m[0].Generation, currentGeneration)
		}
		return ""
	}
	if m := in.Observation.Matches; len(m) == 1 && !in.ActivatedAt.IsZero() && m[0].Time.Before(in.ActivatedAt) {
		return "the record is older than the serving generation's activation"
	}
	return ""
}

// TargetMismatch reports whether a supplied target names a serving_version or
// boot_id other than the live one. A nil or empty target matches.
func TargetMismatch(want *adminapi.DiagnosisTarget, have adminapi.DiagnosisTarget) bool {
	if want == nil {
		return false
	}
	return (want.ServingVersion != "" && want.ServingVersion != have.ServingVersion) ||
		(want.BootID != "" && want.BootID != have.BootID) ||
		(want.Generation != 0 && want.Generation != have.Generation)
}

// Currency compares a finding's recorded target with a fresh status read:
// "current" only when serving_version and boot_id both match. It never
// attributes an earlier request: a reload and revert restores the same version.
func Currency(recorded, live adminapi.DiagnosisTarget) string {
	if recorded.ServingVersion == "" || recorded.BootID == "" || live.ServingVersion == "" || live.BootID == "" {
		return "unknown"
	}
	if recorded.ServingVersion == live.ServingVersion && recorded.BootID == live.BootID {
		return "current"
	}
	return "superseded"
}

func simulatedEvidence(sim Simulation) adminapi.DiagnosisEvidence {
	ev := adminapi.DiagnosisEvidence{Type: "simulated", Source: "router.explain", Against: "serving", Selected: sim.Selected, Candidates: sim.Candidates}
	if sim.Selected == nil {
		ev.Detail = sim.Problem
	}
	return ev
}

func observedEvidence(id string, r Record) adminapi.DiagnosisEvidence {
	ev := adminapi.DiagnosisEvidence{
		Type: "observed", Source: "access_log.tail", RequestID: id,
		Method: r.Method, Host: r.Host, Path: r.Path,
		Status: r.Status, UpstreamReason: r.UpstreamReason,
	}
	if !r.Time.IsZero() {
		ev.Time = r.Time.UTC().Format(time.RFC3339Nano)
	}
	if r.ClientPath != "" {
		ev.Detail = "The client sent " + r.ClientPath + "; a location rewrite changed it to " + r.Path + ", the path the access log records."
	}
	if r.attributed() {
		ev.Fact, ev.Generation = "outcome", r.Generation
		ev.RouteID = r.RouteID
		ev.AttemptsTotal, ev.AttemptsTruncated = r.AttemptsTotal, r.AttemptsTruncated
		ev.UpstreamNotAttempted = r.UpstreamNotAttempted
	}
	return ev
}

func unavailable(detail string) adminapi.DiagnosisEvidence {
	return adminapi.DiagnosisEvidence{Type: "unavailable", Source: "access_log.tail", Detail: detail}
}

// next drops empty checks: a cache inspection the host cannot be selected for.
func next(confirm string, checks ...adminapi.DiagnosisNativeCheck) adminapi.DiagnosisNextCheck {
	checks = slices.DeleteFunc(checks, func(c adminapi.DiagnosisNativeCheck) bool { return c.CLI == "" && c.API == "" })
	return adminapi.DiagnosisNextCheck{Confirm: confirm, Jul: checks, Docs: DocsDiagnose}
}

func statusCheck() adminapi.DiagnosisNativeCheck {
	return adminapi.DiagnosisNativeCheck{
		CLI: "jul status --json", API: "GET /api/v1/status", Permission: PermStatusRead,
		Purpose: "compare serving_version and boot_id with the finding's target: both equal is current, either different is superseded",
	}
}

func logsCheck() adminapi.DiagnosisNativeCheck {
	return adminapi.DiagnosisNativeCheck{
		API: "GET /api/observability/logs", Permission: PermObservabilityRead,
		Purpose: "read the recent access records, including request_id, status, upstream_reason, the upstream attempts and the responder",
	}
}

func describeSelection(sel *adminapi.DiagnosisSelection) string {
	if sel.Action == adminapi.DiagnosisActionRedirectHTTPS {
		return fmt.Sprintf("the listener on %s, which redirects HTTP to HTTPS before selecting a location", sel.Listen)
	}
	s := fmt.Sprintf("the %s location %s on %s", sel.MatchType, sel.Match, sel.Listen)
	dest := sel.Target
	if sel.Upstream != "" {
		dest = "upstream " + sel.Upstream
	}
	switch {
	case sel.Action == adminapi.DiagnosisActionRewriteRedirect:
		return s + ", which redirects through a matching rewrite before running its configured action"
	case sel.Action == adminapi.DiagnosisActionWithdrawn:
		return s + ", which is withdrawn and returns 403 before running its configured action"
	case sel.Action == adminapi.DiagnosisActionPacingMethodRefusal:
		return s + " for policy checks only, without application dispatch"
	case dest == "":
		return s + " (" + sel.Action + ")"
	case sel.Action == "redirect":
		return s + ", which redirects to " + dest
	case sel.Action == "static":
		return s + ", which serves files from " + dest
	case sel.Action == "return" || sel.Action == "plugin":
		return s + " (" + sel.Action + " " + dest + ")"
	}
	return s + ", which proxies to " + dest
}

func targetName(sel *adminapi.DiagnosisSelection) string {
	if sel.Upstream != "" {
		return "upstream " + sel.Upstream
	}
	if sel.Target != "" {
		return sel.Target
	}
	return "the selected location"
}

func describeTarget(t adminapi.DiagnosisTarget) string {
	var parts []string
	if t.ServingVersion != "" {
		parts = append(parts, "serving_version "+t.ServingVersion)
	}
	if t.BootID != "" {
		parts = append(parts, "boot_id "+t.BootID)
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// copyableRequest returns a curl command the operator may run. It is offered
// only for GET and HEAD, which are safe to repeat, and only when every part is
// a well-formed request component; Jul never sends it. Each argument is
// shell-quoted, so no request field can change what the shell runs.
func copyableRequest(in Input) string {
	method := in.Scope.Method
	if method != "GET" && method != "HEAD" {
		return ""
	}
	listen := in.Scope.Listen
	if listen == "" && in.Simulation.Selected != nil {
		listen = in.Simulation.Selected.Listen
	}
	scheme := in.Simulation.Scheme
	if scheme == "" {
		scheme = "http"
	}
	dial, ok := dialAddress(listen)
	if !ok || (scheme != "http" && scheme != "https") || !validHostHeader(in.Scope.Host) || !strings.HasPrefix(in.Scope.Path, "/") {
		return ""
	}
	id := in.FreshRequestID
	if id == "" {
		id = "diag-<unique>"
	}
	u := url.URL{Scheme: scheme, Host: dial, Path: in.Scope.Path}
	args := []string{"curl", "-sS"}
	if method == "HEAD" {
		args = append(args, "-I")
	}
	if scheme == "https" {
		u.Host = in.Scope.Host
		if ip := net.ParseIP(u.Host); ip != nil && strings.Contains(u.Host, ":") {
			u.Host = "[" + u.Host + "]"
		}
		args = append(args, "--noproxy", "*", "--connect-to", "::"+dial)
	}
	args = append(args, "-o", "/dev/null", "-w", `%{http_code}\n`,
		"-H", "Host: "+in.Scope.Host, "-H", "X-Request-ID: "+id, "--", u.String())
	for i, a := range args {
		args[i] = shellQuote(a)
	}
	return strings.Join(args, " ")
}

// shellQuote renders s as one POSIX shell word. Plain words stay bare; any
// other value is single-quoted with embedded quotes closed and escaped.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// validHostHeader accepts a DNS name or IP literal with an optional port.
func validHostHeader(h string) bool {
	host, port := h, ""
	if strings.HasPrefix(h, "[") || strings.Count(h, ":") == 1 {
		var err error
		if host, port, err = net.SplitHostPort(h); err != nil {
			if !strings.HasPrefix(h, "[") || !strings.HasSuffix(h, "]") {
				return false
			}
			host, port = h[1:len(h)-1], ""
		}
		if strings.HasPrefix(h, "[") && net.ParseIP(host) == nil {
			return false
		}
	}
	return validPort(port, true) && validHostName(host)
}

func validHostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	return strings.Trim(h, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-.") == "" &&
		!strings.HasPrefix(h, "-") && !strings.HasPrefix(h, ".")
}

func validPort(p string, optional bool) bool {
	if p == "" {
		return optional
	}
	n, err := strconv.Atoi(p)
	return err == nil && n > 0 && n < 65536 && strconv.Itoa(n) == p
}

// dialAddress turns a host:port listen address into one a local client can
// dial. It reports false for anything else, such as a unix socket or an
// unresolved reference, so no command is offered for it.
func dialAddress(listen string) (string, bool) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || !validPort(port, false) {
		return "", false
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	if !validHostName(host) {
		return "", false
	}
	return net.JoinHostPort(host, port), true
}
