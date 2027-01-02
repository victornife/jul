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
	DiagnosisReloadOutcomeObserved    = "reload.outcome_observed"
	DiagnosisReloadInProgress         = "reload.in_progress"
	DiagnosisReloadHistorical         = "reload.historical"
	DiagnosisReloadRestartStaged      = "reload.restart_staged"
	DiagnosisFileActiveDivergence     = "config.file_active_divergence"
	// Cache question codes (#804). Cache decisions are path-level samples:
	// none of these names the cache outcome of one specific request.
	DiagnosisCacheDisabled         = "cache.disabled"
	DiagnosisCacheBypassObserved   = "cache.bypass_observed"
	DiagnosisCacheNotStored        = "cache.not_stored_observed"
	DiagnosisCacheStoredObserved   = "cache.stored_observed"
	DiagnosisCacheReuseObserved    = "cache.reuse_observed"
	DiagnosisCacheReuseRefused     = "cache.reuse_refused_observed"
	DiagnosisCacheNoEvidence       = "cache.no_evidence"
	DiagnosisUpstreamEligible      = "upstream.eligible"
	DiagnosisUpstreamNoEligible    = "upstream.no_eligible_members"
	DiagnosisUpstreamHealthUnknown = "upstream.health_unknown"
	DiagnosisUpstreamRetryObserved = "upstream.retry_observed"
	DiagnosisTrafficObserved       = "traffic.decision_observed"
	DiagnosisPacingPoolObserved    = "pacing.pool_observed"
	DiagnosisTrafficUnknown        = "traffic.no_decision_evidence"
	DiagnosisWAFUnavailable        = "waf.capability_unavailable"
	DiagnosisWAFDisabled           = "waf.evidence_disabled"
	DiagnosisWAFNoEvent            = "waf.no_event"
	DiagnosisWAFUnboundHint        = "waf.unbound_hint"
	DiagnosisWAFEventObserved      = "waf.event_observed"
	DiagnosisTLSMaterialObserved   = "tls.material_observed"
	DiagnosisTLSClientAuthObserved = "tls.client_auth_observed"
	DiagnosisTLSNameMismatch       = "tls.name_mismatch"
	DiagnosisTLSExpired            = "tls.expired"
	DiagnosisTLSNotYetValid        = "tls.not_yet_valid"
	DiagnosisTLSHandshakeObserved  = "tls.handshake_observed"
	DiagnosisBackendTLSPolicy      = "backend_tls.policy_installed"
	DiagnosisBackendTLSObserved    = "backend_tls.observed"
	DiagnosisTriageObserved        = "triage.population_observed"
	DiagnosisLifecycleObserved     = "lifecycle.exchange_observed"
	DiagnosisAuthObserved          = "auth.decisions_observed"
	DiagnosisAuthQuiet             = "auth.quiet_window"
	DiagnosisAuthExpired           = "auth.window_expired"
	DiagnosisAuthNotInstalled      = "auth.not_installed"
)

// Diagnosis questions. The empty question is the route question.
const (
	DiagnosisQuestionRoute      = "route"
	DiagnosisQuestionCache      = "cache"
	DiagnosisQuestionUpstream   = "upstream"
	DiagnosisQuestionTraffic    = "traffic"
	DiagnosisQuestionPacingPool = "pacing_pool"
	DiagnosisQuestionWAF        = "waf"
	DiagnosisQuestionWAFVerify  = "waf_verify"
	DiagnosisQuestionReload     = "reload"
	DiagnosisQuestionDisk       = "disk"
	DiagnosisQuestionTLS        = "tls"
	DiagnosisQuestionBackendTLS = "backend_tls"
	DiagnosisQuestionGRPC       = "grpc"
	DiagnosisQuestionGRPCStream = "grpc_stream"
	DiagnosisQuestionStream     = "stream"
	DiagnosisQuestionTriage     = "triage"
	DiagnosisQuestionLifecycle  = "lifecycle"
	DiagnosisQuestionChange     = "change"
	DiagnosisQuestionAuth       = "auth"
)

// AllowsDiagnosisHandoff is the explicit allowlist for Ask Jul projections.
func AllowsDiagnosisHandoff(question string) bool {
	return question == "" || question == DiagnosisQuestionRoute ||
		question == DiagnosisQuestionCache || question == DiagnosisQuestionTraffic
}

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
// By default diagnosis reads evidence only. TLSCheck separately opts into a
// bounded, authorized listener handshake without sending HTTP.
type DiagnoseRequest struct {
	// Method defaults to GET.
	Method string `json:"method,omitempty"`
	// Scheme defaults to http; use https to simulate a TLS request.
	Scheme string `json:"scheme,omitempty"`
	// Host and Path are required for each request-scoped question.
	Host string `json:"host,omitempty"`
	Path string `json:"path,omitempty"`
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
	// Question selects what to explain. grpc_stream and stream discover native
	// scopes or read bounded gRPC or L4 evidence without sending traffic.
	Question string `json:"question,omitempty"`
	// Pool selects a named pacing pool or upstream. PoolScheme only applies to upstreams.
	Pool            string                     `json:"pool,omitempty"`
	PoolScheme      string                     `json:"pool_scheme,omitempty"`
	PacingDirection string                     `json:"pacing_direction,omitempty"`
	RouteID         string                     `json:"route_id,omitempty"`
	EventID         string                     `json:"event_id,omitempty"`
	TraceID         string                     `json:"trace_id,omitempty"`
	ApplyID         string                     `json:"apply_id,omitempty"`
	SNI             string                     `json:"sni,omitempty"`
	TLSCheck        bool                       `json:"tls_check,omitempty"`
	WindowSec       int                        `json:"window_seconds,omitempty"`
	Change          *DiagnosisChangeReferences `json:"change,omitempty"`
	Transport       string                     `json:"transport,omitempty"`
	StreamRef       string                     `json:"stream_ref,omitempty"`
	WAFVerification *WAFVerificationRequest    `json:"waf_verification,omitempty"`
}

// RouteCorrectionProposalRequest asks Jul to revalidate one selected finding
// and preview or export the fixed S1 route-removal operation. It never applies
// or stages configuration.
type RouteCorrectionProposalRequest struct {
	Action      string             `json:"action"`
	Finding     Diagnosis          `json:"finding"`
	BaseVersion string             `json:"base_version,omitempty"`
	Authority   *ProposalAuthority `json:"authority,omitempty"`
	Selective   *SelectiveProposal `json:"selective,omitempty"`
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
	Attribution     string                     `json:"attribution"`
	Target          DiagnosisTarget            `json:"target"`
	Evidence        []DiagnosisEvidence        `json:"evidence"`
	Limitations     []string                   `json:"limitations,omitempty"`
	Freshness       DiagnosisFreshness         `json:"freshness"`
	Provenance      DiagnosisProvenance        `json:"provenance"`
	NextCheck       DiagnosisNextCheck         `json:"next_check"`
	Reload          *DiagnosisReload           `json:"reload,omitempty"`
	Disk            *DiagnosisDisk             `json:"disk,omitempty"`
	TLS             *DiagnosisTLS              `json:"tls,omitempty"`
	BackendTLS      *DiagnosisBackendTLS       `json:"backend_tls,omitempty"`
	CachePurge      *DiagnosisCachePurgeReview `json:"cache_purge_review,omitempty"`
	CacheTool       *DiagnosisCacheToolContext `json:"cache_tool_context,omitempty"`
	Triage          *DiagnosisTriage           `json:"triage,omitempty"`
	Change          *DiagnosisChange           `json:"change,omitempty"`
	Lifecycle       *DiagnosisLifecycle        `json:"lifecycle,omitempty"`
	Auth            *DiagnosisAuth             `json:"auth,omitempty"`
	Pressure        *DiagnosisPressure         `json:"pressure,omitempty"`
	Admission       *DiagnosisAdmission        `json:"admission,omitempty"`
	Discovery       *DiagnosisDiscovery        `json:"discovery,omitempty"`
	HTTP3           *DiagnosisHTTP3            `json:"http3,omitempty"`
	LongLived       *DiagnosisLongLived        `json:"long_lived,omitempty"`
	WAFVerification *DiagnosisWAFVerification  `json:"waf_verification,omitempty"`
}

// DiagnosisLifecycle describes the retained exchange, not the simulated route.
// Status is the response status Jul recorded, not proof of delivery.
type DiagnosisLifecycle struct {
	RouteID       string             `json:"route_id,omitempty"`
	LastStage     string             `json:"last_observed_stage"`
	Status        int                `json:"status,omitempty"`
	TerminalState string             `json:"terminal_state"`
	DispatchState string             `json:"dispatch_state"`
	CacheState    string             `json:"cache_state"`
	Attempts      []DiagnosisAttempt `json:"attempts,omitempty"`
	AttemptsTotal int                `json:"attempts_total"`
	Responder     string             `json:"responder,omitempty"`
	WAFState      string             `json:"waf_state"`
}

// DiagnosisCacheToolContext carries display context and the live tag capability,
// never a selector or configured header names.
type DiagnosisCacheToolContext struct {
	Host                string `json:"host"`
	RouteID             string `json:"route_id"`
	TagIngestionEnabled bool   `json:"tag_ingestion_enabled"`
}

// DiagnosisCachePurgeReview is a proposed native preview input, not a preview
// token, purge approval, or claim that a stored object exists.
type DiagnosisCachePurgeReview struct {
	Selector CacheSelector `json:"selector"`
	Token    string        `json:"token,omitempty"`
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
	// Question is omitted for the route question.
	Question        string `json:"question,omitempty"`
	Pool            string `json:"pool,omitempty"`
	PoolScheme      string `json:"pool_scheme,omitempty"`
	PacingDirection string `json:"pacing_direction,omitempty"`
	RouteID         string `json:"route_id,omitempty"`
	EventID         string `json:"event_id,omitempty"`
	TraceID         string `json:"trace_id,omitempty"`
	ApplyID         string `json:"apply_id,omitempty"`
	SNI             string `json:"sni,omitempty"`
	TLSCheck        bool   `json:"tls_check,omitempty"`
	WindowSec       int    `json:"window_seconds,omitempty"`
	Transport       string `json:"transport,omitempty"`
	StreamRef       string `json:"stream_ref,omitempty"`
}

// DiagnosisTLS separates configured intent from locally installed certificate
// material. Handshake evidence is never inferred from the inventory.
type DiagnosisTLS struct {
	Intent      string               `json:"intent"`
	Fingerprint string               `json:"leaf_sha256,omitempty"`
	NotBefore   string               `json:"not_before,omitempty"`
	NotAfter    string               `json:"not_after,omitempty"`
	NameMatches *bool                `json:"name_matches,omitempty"`
	Handshake   string               `json:"handshake"`
	ClientAuth  *DiagnosisClientAuth `json:"client_auth,omitempty"`
}

type DiagnosisClientAuth struct {
	Mode                    string                           `json:"mode"`
	CAEntries               int                              `json:"ca_entries"`
	CRLs                    int                              `json:"crls"`
	SANEntries              int                              `json:"san_entries"`
	SharedListener          bool                             `json:"shared_listener"`
	HasProtectedLocations   bool                             `json:"has_protected_locations"`
	RouteRequiresClientCert *bool                            `json:"route_requires_client_cert,omitempty"`
	HTTP3                   string                           `json:"http3"`
	State                   string                           `json:"state"`
	Truncated               bool                             `json:"truncated,omitempty"`
	Observations            []DiagnosisClientAuthObservation `json:"observations,omitempty"`
}

type DiagnosisClientAuthObservation struct {
	Time      string `json:"time"`
	Stage     string `json:"stage"`
	Transport string `json:"transport"`
	Protocol  string `json:"protocol,omitempty"`
	Outcome   string `json:"outcome"`
}

type DiagnosisBackendTLS struct {
	Source               string                           `json:"source"`
	Transport            string                           `json:"transport"`
	PolicySource         string                           `json:"policy_source"`
	CAMode               string                           `json:"ca_mode"`
	ServerName           string                           `json:"server_name,omitempty"`
	PeerIdentityCount    int                              `json:"peer_identity_count"`
	MinVersion           string                           `json:"min_version"`
	VerificationDisabled bool                             `json:"verification_disabled"`
	ClientInstalled      bool                             `json:"client_installed"`
	ClientNotBefore      string                           `json:"client_not_before,omitempty"`
	ClientNotAfter       string                           `json:"client_not_after,omitempty"`
	State                string                           `json:"state"`
	Truncated            bool                             `json:"truncated,omitempty"`
	Observations         []DiagnosisBackendTLSObservation `json:"observations,omitempty"`
}

type DiagnosisBackendTLSObservation struct {
	Time    string `json:"time"`
	Member  string `json:"member"`
	Outcome string `json:"outcome"`
	Source  string `json:"source"`
}

// DiagnosisReload is a safe projection of one native apply-ledger receipt and
// the independently-read current serving status. It deliberately omits raw
// errors and configuration bytes.
type DiagnosisReload struct {
	ApplyID               string                  `json:"apply_id"`
	ReceiptAvailable      bool                    `json:"receipt_available"`
	State                 string                  `json:"state"`
	Operation             string                  `json:"operation,omitempty"`
	Mode                  string                  `json:"mode,omitempty"`
	Outcome               ReloadOutcome           `json:"outcome,omitempty"`
	Terminal              bool                    `json:"terminal"`
	StartedAt             string                  `json:"started_at,omitempty"`
	CompletedAt           string                  `json:"completed_at,omitempty"`
	Deadline              string                  `json:"deadline,omitempty"`
	Persisted             bool                    `json:"persisted"`
	Published             bool                    `json:"published"`
	PublicationActivation uint64                  `json:"publication_activation,omitempty"`
	PersistedVersion      string                  `json:"persisted_version,omitempty"`
	DesiredVersion        string                  `json:"desired_version,omitempty"`
	ServingVersion        string                  `json:"serving_version,omitempty"`
	TimedOut              bool                    `json:"timed_out,omitempty"`
	TimedOutPhase         string                  `json:"timed_out_phase,omitempty"`
	FailedPhase           string                  `json:"failed_phase,omitempty"`
	CurrentAuthority      string                  `json:"current_authority,omitempty"`
	AuthoritySource       string                  `json:"authority_source,omitempty"`
	AuthorityState        string                  `json:"authority_state,omitempty"`
	HTTP                  *DiagnosisReloadPhase   `json:"http,omitempty"`
	Stream                *DiagnosisReloadPhase   `json:"stream,omitempty"`
	Admin                 *DiagnosisReloadPhase   `json:"admin,omitempty"`
	ServingRelation       string                  `json:"serving_relation"`
	PendingRestart        *DiagnosisPendingStage  `json:"pending_restart,omitempty"`
	PluginFailure         *DiagnosisPluginFailure `json:"plugin_failure,omitempty"`
}

type DiagnosisPluginFailure struct {
	Plugin  string `json:"plugin"`
	ABI     string `json:"abi,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Outcome string `json:"outcome"`
}

// DiagnosisReloadPhase contains only the bounded native subsystem outcome;
// free-form error details are intentionally not exposed.
type DiagnosisReloadPhase struct {
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

// DiagnosisPendingStage is the current pending-restart state from the
// status:read source, not an inference from the apply receipt.
type DiagnosisPendingStage struct {
	State             string   `json:"state"`
	StagedAt          string   `json:"staged_at,omitempty"`
	StagedVersion     string   `json:"staged_version,omitempty"`
	VersionComparison string   `json:"version_comparison,omitempty"`
	Subsystems        []string `json:"subsystems,omitempty"`
}

// DiagnosisDisk contains only redacted routing selections and version
// provenance. It never includes a source path or configuration bytes.
type DiagnosisDisk struct {
	Relation           string              `json:"relation"`
	Source             string              `json:"source"`
	ConfigAuthority    string              `json:"config_authority"`
	SourceVersion      string              `json:"source_version,omitempty"`
	ServingBaseVersion string              `json:"serving_base_version,omitempty"`
	SourceSelection    *DiagnosisSelection `json:"source_selection,omitempty"`
	ServingSelection   *DiagnosisSelection `json:"serving_selection,omitempty"`
	SourceState        string              `json:"source_state"`
	ServingState       string              `json:"serving_state"`
}

// HistoryDiagnosisReview binds a rollback submission to the managed serving
// target that produced its disk-diagnosis finding.
type HistoryDiagnosisReview struct {
	ServingVersion string `json:"serving_version"`
	BootID         string `json:"boot_id"`
	Generation     uint64 `json:"generation"`
	Authority      string `json:"authority"`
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
	RouteID        string              `json:"route_id,omitempty"`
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
	AttemptsTotal        int               `json:"attempts_total,omitempty"`
	AttemptsTruncated    bool              `json:"attempts_truncated,omitempty"`
	UpstreamNotAttempted string            `json:"upstream_not_attempted,omitempty"`
	Attempt              *DiagnosisAttempt `json:"attempt,omitempty"`
	Responder            string            `json:"responder,omitempty"`
	// CachePolicy is the serving cache policy for the selected location.
	CachePolicy *DiagnosisCachePolicy `json:"cache_policy,omitempty"`
	// Decision is one sampled cache decision for the path.
	Decision     *DiagnosisCacheDecision   `json:"decision,omitempty"`
	PoolHealth   *DiagnosisPoolHealth      `json:"pool_health,omitempty"`
	MemberHealth *DiagnosisMemberHealth    `json:"member_health,omitempty"`
	Traffic      *DiagnosisTrafficDecision `json:"traffic_decision,omitempty"`
	PacingPool   *DiagnosisPacingPool      `json:"pacing_pool,omitempty"`
	WAF          *DiagnosisWAFEvent        `json:"waf_event,omitempty"`
	GRPC         *DiagnosisGRPCOutcome     `json:"grpc_outcome,omitempty"`
	Plugin       *DiagnosisPluginOutcome   `json:"plugin_outcome,omitempty"`
	Detail       string                    `json:"detail,omitempty"`
}

// DiagnosisPacingPool describes a current pool sample, not request history.
type DiagnosisPacingPool struct {
	Direction                         string `json:"direction"`
	Pool                              string `json:"pool"`
	LendUnusedCapacity                bool   `json:"lend_unused_capacity"`
	ReservedRateBytesPerSecond        int64  `json:"reserved_rate_bytes_per_second"`
	ReservedDemandReadyEvents         uint64 `json:"reserved_demand_ready_events"`
	LastReservedDemandReadyAt         string `json:"last_reserved_demand_ready_at,omitempty"`
	ShareReductionFreshness           string `json:"share_reduction_freshness,omitempty"`
	ShareReductionWindowSec           int    `json:"share_reduction_window_seconds,omitempty"`
	LastShareReductionAt              string `json:"last_share_reduction_at,omitempty"`
	SharedRateReductionBytesPerSecond int64  `json:"shared_rate_reduction_bytes_per_second,omitempty"`
}

type DiagnosisPluginOutcome struct {
	Plugin  string `json:"plugin"`
	Digest  string `json:"digest"`
	ABI     string `json:"abi"`
	Phase   string `json:"phase"`
	Outcome string `json:"outcome"`
}

type DiagnosisGRPCOutcome struct {
	Mode       string `json:"mode"`
	Outcome    string `json:"outcome"`
	RPC        string `json:"rpc,omitempty"`
	Descriptor string `json:"descriptor_sha256,omitempty"`
	Status     string `json:"grpc_status,omitempty"`
	Backend    string `json:"backend,omitempty"`
}

type DiagnosisTrafficDecision struct {
	Control          string `json:"control"`
	Phase            string `json:"phase"`
	Decision         string `json:"decision"`
	Category         string `json:"category"`
	RoutePolicyBound bool   `json:"route_policy_bound,omitempty"`
	Direction        string `json:"direction,omitempty"`
	Tier             string `json:"tier,omitempty"`
	Reason           string `json:"reason,omitempty"`
	Pool             string `json:"pool,omitempty"`
	Freshness        string `json:"freshness,omitempty"`
}

type DiagnosisWAFEvent struct {
	RuleBinding     string   `json:"-"`
	Enforcement     string   `json:"enforcement,omitempty"`
	Decision        string   `json:"decision,omitempty"`
	EventID         string   `json:"event_id"`
	EvaluationScope string   `json:"evaluation_scope,omitempty"`
	Outcome         string   `json:"outcome"`
	Mode            string   `json:"mode"`
	PolicyDigest    string   `json:"policy_digest"`
	ExternalDigest  string   `json:"external_digest,omitempty"`
	RouteID         string   `json:"route_id,omitempty"`
	Listen          string   `json:"listen,omitempty"`
	Phases          []string `json:"phases_evaluated"`
	WouldInterrupt  bool     `json:"would_interrupt"`
	OriginReached   bool     `json:"origin_reached"`
	OriginStatus    int      `json:"origin_status,omitempty"`
	ClientStatus    int      `json:"client_status,omitempty"`
	PartialResponse bool     `json:"partial_response_delivered"`
	Historical      bool     `json:"historical,omitempty"`
}

type DiagnosisPoolHealth struct {
	Members         int               `json:"members"`
	Dynamic         bool              `json:"dynamic"`
	ProbeIntervalMs int64             `json:"probe_interval_ms"`
	Fallback        *UpstreamFallback `json:"fallback,omitempty"`
}

type DiagnosisMemberHealth struct {
	Backend              string `json:"backend"`
	Active               string `json:"active"`
	ProbePassed          *bool  `json:"probe_passed,omitempty"`
	ProbeHTTPStatus      int    `json:"probe_http_status,omitempty"`
	ProbePolicyBound     bool   `json:"probe_policy_bound,omitempty"`
	ProbeDirectPasses    uint64 `json:"probe_direct_passes,omitempty"`
	ProbeDirectFailures  uint64 `json:"probe_direct_failures,omitempty"`
	ProbeDirectPassSince string `json:"probe_direct_pass_since,omitempty"`
	ProbeDirectFailSince string `json:"probe_direct_fail_since,omitempty"`
	Circuit              string `json:"circuit"`
	AtCapacity           bool   `json:"at_capacity"`
	Maintenance          bool   `json:"maintenance,omitempty"`
	Backup               bool   `json:"backup,omitempty"`
	Eligible             bool   `json:"eligible"`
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
// with Status, or an upstream_reason. TLSFailure is a bounded category for a
// failed TLS attempt, not the underlying transport error.
type DiagnosisAttempt struct {
	N          int    `json:"n"`
	Backend    string `json:"backend"`
	Outcome    string `json:"outcome"`
	Status     int    `json:"status,omitempty"`
	TLSFailure string `json:"tls_failure,omitempty"`
}

// DiagnosisActionWithdrawn is the effective action for a withdrawn location.
const DiagnosisActionWithdrawn = "withdrawn"

// DiagnosisActionRedirectHTTPS is a listener's HTTP-to-HTTPS redirect.
const DiagnosisActionRedirectHTTPS = "redirect_https"

// DiagnosisActionRewriteRedirect is a redirect from location rewrite rules.
const DiagnosisActionRewriteRedirect = "rewrite_redirect"

// DiagnosisActionPacingMethodRefusal selects route policy checks without
// running the configured application action.
const DiagnosisActionPacingMethodRefusal = "pacing_method_refusal"

// DiagnosisSelection is the listener action or location the simulation selected.
// A listener redirect has MatchType "listener", an empty Match and no target.
// A withdrawn location has no Target or Upstream because the gate returns 403.
// Redirecting rewrites and pacing method refusals also omit the configured target.
type DiagnosisSelection struct {
	Listen        string   `json:"listen"`
	ServerNames   []string `json:"server_names,omitempty"`
	ServerIndex   int      `json:"server_index"`
	LocationIndex int      `json:"location_index"`
	RouteID       string   `json:"route_id,omitempty"`
	MatchType     string   `json:"match_type"`
	Match         string   `json:"match"`
	Action        string   `json:"action"`
	Target        string   `json:"target,omitempty"`
	Upstream      string   `json:"upstream,omitempty"`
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
