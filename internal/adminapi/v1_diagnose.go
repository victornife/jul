// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisSchemaV1 versions the shared finding consumed by the CLI and Console.
const DiagnosisSchemaV1 = "jul.diagnosis.v1"

// DiagnosisAskJulHandoffHeader attests the caller's current handoff permissions.
const DiagnosisAskJulHandoffHeader = "X-Jul-Ask-Handoff"

const (
	DiagnosisHandoffGenerationHeader = "X-Jul-Ask-Handoff-Generation"
	DiagnosisHandoffActivatedHeader  = "X-Jul-Ask-Handoff-Activated-At"
)

// RouteCorrectionProposalSchemaV1 versions the bounded S1 proposal contract.
const RouteCorrectionProposalSchemaV1 = "jul.route-correction-proposal.v1"

const (
	RouteCorrectionProposalReview = "review"
	RouteCorrectionProposalExport = "export"
)

// Diagnosis codes. The set is closed; see docs/specs/ask-jul-diagnose.md.
const (
	DiagnosisRouteUnexpectedSelection = "route.unexpected_selection"
	DiagnosisRouteIndeterminate       = "route.indeterminate"
	DiagnosisRouteSelectionObserved   = "route.selection_observed"
	DiagnosisUpstreamErrorObserved    = "upstream.error_observed"
	DiagnosisTargetUnattributed       = "evidence.target_unattributed"
	DiagnosisObservationUnavailable   = "evidence.observation_unavailable"
	DiagnosisStaleGeneration          = "evidence.stale_generation"
	DiagnosisAmbiguous                = "evidence.ambiguous"
	DiagnosisInconsistent             = "evidence.inconsistent"
	DiagnosisMalformed                = "evidence.malformed"
	DiagnosisPermissionDenied         = "evidence.permission_denied"
	DiagnosisLimitReached             = "evidence.limit_reached"
	DiagnosisTargetMismatch           = "target.mismatch"
	// Cache question codes (#804). Cache decisions are path-level samples:
	// none of these names the cache outcome of one specific request.
	DiagnosisCacheDisabled       = "cache.disabled"
	DiagnosisCacheBypassObserved = "cache.bypass_observed"
	DiagnosisCacheNotStored      = "cache.not_stored_observed"
	DiagnosisCacheStoredObserved = "cache.stored_observed"
	DiagnosisCacheReuseObserved  = "cache.reuse_observed"
	DiagnosisCacheReuseRefused   = "cache.reuse_refused_observed"
	DiagnosisCacheNoEvidence     = "cache.no_evidence"
)

// Diagnosis questions. The empty question is the route question.
const (
	DiagnosisQuestionRoute = "route"
	DiagnosisQuestionCache = "cache"
)

// Attribution states.
const (
	// AttributionObserved means the record names the attempted upstreams, and
	// the responder when one answered, consistently.
	AttributionObserved = "observed"
	// AttributionUnattributed means the record predates upstream attribution.
	AttributionUnattributed = "unattributed"
	// AttributionUnknown means the record cannot establish the attempts, or
	// its attempt evidence is truncated or contradictory.
	AttributionUnknown = "unknown"
)

// Attempt outcome for an attempt that received an upstream HTTP response.
// Every other outcome is an upstream_reason.
const AttemptOutcomeResponse = "response"

// Diagnosis conclusions.
const (
	ConclusionObserved = "observed"
	ConclusionLikely   = "likely"
	ConclusionUnknown  = "unknown"
)

// DiagnoseRequest names one request to explain against the serving snapshot.
// Diagnosis reads evidence only: it sends no traffic and changes nothing.
type DiagnoseRequest struct {
	// Method defaults to GET.
	Method string `json:"method,omitempty"`
	// Scheme defaults to http; use https to simulate a TLS request.
	Scheme string `json:"scheme,omitempty"`
	Host   string `json:"host"`
	Path   string `json:"path"`
	// Listen selects the listener when more than one accepts Host.
	Listen string `json:"listen,omitempty"`
	// RequestID is the single request reference (the X-Request-ID it carried).
	RequestID string `json:"request_id,omitempty"`
	// IntendedTarget is the location target or upstream name the operator
	// expected the request to reach.
	IntendedTarget string `json:"intended_target,omitempty"`
	// SentUnder is the serving_version and boot_id read from status before the
	// request was sent. A difference from the live target makes the reference stale.
	SentUnder *DiagnosisTarget `json:"sent_under,omitempty"`
	// Target is the serving_version and boot_id the operator expects to diagnose.
	// A difference from the live target is target.mismatch and reads no evidence.
	Target *DiagnosisTarget `json:"target,omitempty"`
	// Question selects what to explain: "route" (the default) or "cache",
	// which also reads the serving cache policy and, with cache:inspect, the
	// opt-in cache decision samples for the path.
	Question string `json:"question,omitempty"`
}

// RouteCorrectionProposalRequest asks Jul to revalidate one selected finding
// and preview or export the fixed S1 route-removal operation. It never applies
// or stages configuration.
type RouteCorrectionProposalRequest struct {
	Action      string             `json:"action"`
	Finding     Diagnosis          `json:"finding"`
	BaseVersion string             `json:"base_version,omitempty"`
	Authority   *ProposalAuthority `json:"authority,omitempty"`
}

// ProposalAuthority is the non-sensitive authority fence echoed from review
// when exporting a proposal.
type ProposalAuthority struct {
	Mode   string `json:"config_authority"`
	Source string `json:"config_authority_source"`
	State  string `json:"config_state,omitempty"`
	Drift  bool   `json:"drift"`
}

// RouteCorrectionOperation is the only operation supported by the S1 pilot.
// ServerNames is intentionally always present so the catch-all vhost selector
// remains distinct from an omitted selector.
type RouteCorrectionOperation struct {
	Op          string   `json:"op"`
	Listen      string   `json:"listen"`
	ServerNames []string `json:"server_names"`
	MatchType   string   `json:"match_type"`
	Path        string   `json:"path"`
}

// Diagnosis is one jul.diagnosis.v1 finding. Simulated route selection,
// observed outcome, upstream attribution and confidence are separate fields.
type Diagnosis struct {
	Schema     string              `json:"schema"`
	Code       string              `json:"code"`
	Conclusion string              `json:"conclusion"`
	Summary    string              `json:"summary"`
	Scope      DiagnosisScope      `json:"scope"`
	Simulation DiagnosisSimulation `json:"simulation"`
	// Attribution states whether the correlated record names the upstreams
	// the request attempted: "observed", "unattributed" or "unknown".
	Attribution string              `json:"attribution"`
	Target      DiagnosisTarget     `json:"target"`
	Evidence    []DiagnosisEvidence `json:"evidence"`
	Limitations []string            `json:"limitations,omitempty"`
	Freshness   DiagnosisFreshness  `json:"freshness"`
	Provenance  DiagnosisProvenance `json:"provenance"`
	NextCheck   DiagnosisNextCheck  `json:"next_check"`
}

// DiagnosisScope is the normalized request the finding describes.
type DiagnosisScope struct {
	Listen         string `json:"listen,omitempty"`
	Method         string `json:"method"`
	Scheme         string `json:"scheme,omitempty"`
	Host           string `json:"host"`
	Path           string `json:"path"`
	RequestID      string `json:"request_id,omitempty"`
	IntendedTarget string `json:"intended_target,omitempty"`
	// Question is "cache" for a cache diagnosis; omitted for the route question.
	Question string `json:"question,omitempty"`
}

// DiagnosisSimulation compares the serving simulation with the intended
// target: "matches", "differs", or "unknown" when either side is absent.
type DiagnosisSimulation struct {
	Intent string `json:"intent"`
}

// DiagnosisTarget identifies the serving process and configuration.
type DiagnosisTarget struct {
	Kind           string `json:"kind,omitempty"`
	ServingVersion string `json:"serving_version,omitempty"`
	BootID         string `json:"boot_id,omitempty"`
	// Generation is the serving handler generation the simulation used. A
	// record dispatched by another generation is stale.
	Generation uint64 `json:"generation,omitempty"`
}

// DiagnosisEvidence is one simulated or observed fact, or the reason a source
// produced none. Observed facts never name a target the source did not record.
type DiagnosisEvidence struct {
	// Type is "simulated", "observed" or "unavailable".
	Type string `json:"type"`
	// Source is "router.explain", "access_log.tail", "cache.policy" or
	// "cache.decisions".
	Source string `json:"source"`
	// Fact separates observed facts from one record: "outcome" (status and
	// upstream_reason), "attempt" (one upstream attempt, in order),
	// "responder" (the upstream whose response Jul relayed) or "decision"
	// (one sampled cache decision for the path).
	Fact           string              `json:"fact,omitempty"`
	Against        string              `json:"against,omitempty"`
	Selected       *DiagnosisSelection `json:"selected,omitempty"`
	Candidates     int                 `json:"candidates,omitempty"`
	RequestID      string              `json:"request_id,omitempty"`
	Method         string              `json:"method,omitempty"`
	Host           string              `json:"host,omitempty"`
	Path           string              `json:"path,omitempty"`
	Status         int                 `json:"status,omitempty"`
	UpstreamReason string              `json:"upstream_reason,omitempty"`
	Time           string              `json:"time,omitempty"`
	// Generation is the serving generation that dispatched the request.
	Generation uint64 `json:"generation,omitempty"`
	// AttemptsTotal counts every upstream attempt; AttemptsTruncated marks an
	// outcome whose attempts are not all recorded.
	AttemptsTotal     int               `json:"attempts_total,omitempty"`
	AttemptsTruncated bool              `json:"attempts_truncated,omitempty"`
	Attempt           *DiagnosisAttempt `json:"attempt,omitempty"`
	Responder         string            `json:"responder,omitempty"`
	// CachePolicy is the serving cache policy for the selected location.
	CachePolicy *DiagnosisCachePolicy `json:"cache_policy,omitempty"`
	// Decision is one sampled cache decision for the path.
	Decision *DiagnosisCacheDecision `json:"decision,omitempty"`
	Detail   string                  `json:"detail,omitempty"`
}

// DiagnosisCachePolicy is whether the serving configuration lets the cache
// handle the request. It carries switches only: no cookie names, keys or
// cached values.
type DiagnosisCachePolicy struct {
	// Enabled is [cache].enabled.
	Enabled bool `json:"enabled"`
	// Route is the selected location's cache switch.
	Route bool `json:"route"`
	// ActionCacheable is true for the proxy, FastCGI and plugin actions,
	// the only ones the cache wraps.
	ActionCacheable bool `json:"action_cacheable"`
	// MethodCacheable is true for GET and HEAD.
	MethodCacheable bool `json:"method_cacheable"`
	// CookieBypass is true when the location bypasses the cache for
	// configured cookies or for any cookie.
	CookieBypass bool `json:"cookie_bypass"`
	// DecisionSamples is [cache].decision_samples.
	DecisionSamples bool `json:"decision_samples"`
}

// DiagnosisCacheDecision is one sampled cache decision, as cache inspection
// reports it. Samples are recorded per path; ForRequest says the cache made
// this decision for the diagnosed request (its ID, method, listener, client
// path and serving generation).
type DiagnosisCacheDecision struct {
	Reason     string `json:"reason"`
	Stage      string `json:"stage"`
	HasQuery   bool   `json:"has_query,omitempty"`
	ForRequest bool   `json:"for_request,omitempty"`
	// Background marks a decision a background refresh made after the
	// client response was served. It is context and never decides.
	Background bool `json:"background,omitempty"`
}

// DiagnosisAttempt is one upstream attempt as the record names it. Backend is
// host:port, or an opaque unix:<hash> for a unix socket. Outcome is "response"
// with Status, or an upstream_reason.
type DiagnosisAttempt struct {
	N       int    `json:"n"`
	Backend string `json:"backend"`
	Outcome string `json:"outcome"`
	Status  int    `json:"status,omitempty"`
}

// DiagnosisActionWithdrawn is the effective action for a withdrawn location.
const DiagnosisActionWithdrawn = "withdrawn"

// DiagnosisActionRedirectHTTPS is a listener's HTTP-to-HTTPS redirect.
const DiagnosisActionRedirectHTTPS = "redirect_https"

// DiagnosisActionRewriteRedirect is a redirect from location rewrite rules.
const DiagnosisActionRewriteRedirect = "rewrite_redirect"

// DiagnosisSelection is the listener action or location the simulation selected.
// A listener redirect has MatchType "listener", an empty Match and no target.
// A withdrawn location has no Target or Upstream because the gate returns 403.
// A redirecting rewrite likewise omits the configured action's target.
type DiagnosisSelection struct {
	Listen    string `json:"listen"`
	MatchType string `json:"match_type"`
	Match     string `json:"match"`
	Action    string `json:"action"`
	Target    string `json:"target,omitempty"`
	Upstream  string `json:"upstream,omitempty"`
}

// DiagnosisFreshness relates the observation to the serving generation.
// State is "current", "stale" or "unknown".
type DiagnosisFreshness struct {
	ObservedAt            string `json:"observed_at"`
	GenerationActivatedAt string `json:"generation_activated_at,omitempty"`
	State                 string `json:"state"`
}

// DiagnosisProvenance records who produced the finding and what it read.
type DiagnosisProvenance struct {
	Producer      string `json:"producer"`
	Build         string `json:"build,omitempty"`
	EvidenceReads int    `json:"evidence_reads"`
	RecordsRead   int    `json:"records_read"`
	BytesRead     int    `json:"bytes_read"`
	DurationMs    int64  `json:"duration_ms"`
	Provider      string `json:"provider"`
}

// DiagnosisNextCheck is runnable by the diagnosing operator. Jul checks name
// only status, access-log and cache-inspection reads; the rest is outside Jul or documentation.
type DiagnosisNextCheck struct {
	Confirm string `json:"confirm"`
	// Request is a copyable request the operator may send; Jul sends nothing.
	Request string                 `json:"request,omitempty"`
	Jul     []DiagnosisNativeCheck `json:"jul"`
	Docs    string                 `json:"docs,omitempty"`
}

// DiagnosisNativeCheck is one Jul read and the permission it needs.
type DiagnosisNativeCheck struct {
	CLI        string `json:"cli,omitempty"`
	API        string `json:"api"`
	Permission string `json:"permission"`
	Purpose    string `json:"purpose"`
}
