// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// DiagnosisSchemaV1 versions the shared finding consumed by the CLI and Console.
const DiagnosisSchemaV1 = "jul.diagnosis.v1"

// Diagnosis codes. The set is closed; see docs/specs/ask-jul-diagnose.md.
const (
	DiagnosisRouteUnexpectedSelection = "route.unexpected_selection"
	DiagnosisRouteIndeterminate       = "route.indeterminate"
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
)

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
	// Attribution states whether any source names the upstream that handled
	// the request. Without such a source it is "unattributed".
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
	Host           string `json:"host"`
	Path           string `json:"path"`
	RequestID      string `json:"request_id,omitempty"`
	IntendedTarget string `json:"intended_target,omitempty"`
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
}

// DiagnosisEvidence is one simulated or observed fact, or the reason a source
// produced none. Observed facts never name a target the source did not record.
type DiagnosisEvidence struct {
	// Type is "simulated", "observed" or "unavailable".
	Type string `json:"type"`
	// Source is "router.explain" or "access_log.tail".
	Source         string              `json:"source"`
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
	Detail         string              `json:"detail,omitempty"`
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
// only status and access-log reads; the rest is outside Jul or documentation.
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
