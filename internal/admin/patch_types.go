// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"jul/internal/adminapi"
	"jul/internal/config"
)

// This file holds the wire/DTO types for the structured configuration-patch API
// (the `/api/config/patch` surface). They are the JSON envelope and per-operation
// payloads decoded from the console; the mutation logic that consumes them lives
// in patch.go (applyPatch and friends). Keeping the transport shapes here — apart
// from the apply logic — keeps patch.go focused on behaviour, not schema.

// patchRequest is a structured, comment-free edit to the running configuration
// (Wave B). Rather than rewriting raw TOML (which risks mangling comments and
// formatting), each operation mutates the PARSED config model; the result is
// re-serialized and routed through the same validated SaveConfig path as the
// settings form, and the operator reviews the full generated diff before it is
// applied. This trades raw-comment preservation for safe, structured edits of
// the most common fields, exactly the P1-4 recommendation.
//
// Targets address an existing object:
//   - a route location by its server Listen + ServerNames set and the location's
//     Match type + Path (all four, so a patch is never silently applied to the
//     wrong vhost when listens repeat or the wrong location when paths repeat)
//   - an upstream pool by Name
//
// Exactly one operation is performed per request.
type patchRequest struct {
	Op string `json:"op"`

	// Route-location target (route_* ops). A location is addressed by its
	// server's Listen + ServerNames set and the location's Match type + Path.
	// ServerNames disambiguates name-based virtual hosts that share a listen;
	// MatchType disambiguates locations that share a path under different match
	// types (prefix/exact/regex). The console sends all of them from the route
	// projection so the target resolves to exactly one location.
	Listen      string   `json:"listen,omitempty"`
	ServerNames []string `json:"server_names,omitempty"`
	MatchType   string   `json:"match_type,omitempty"`
	Path        string   `json:"path,omitempty"`
	// MatchOrdinal disambiguates locations that share all four coordinates,
	// which predicates made possible (ADR 0018 §14): it is the 0-based index
	// among them, in declaration order. Omitted means "there must be exactly
	// one", so every payload written before predicates existed keeps working.
	//
	// A patch that carries it requires base_version and is rejected with 409
	// when that is absent or stale. An ordinal is only meaningful relative to a
	// specific revision — inserting a same-path route above the target shifts
	// every later ordinal — so a force-applied ordinal patch would silently edit
	// a different route than the operator previewed.
	MatchOrdinal *int `json:"match_ordinal,omitempty"`
	// SelectorVersion must be echoed from fresh projections for cross-block
	// ambiguous targets; pre-#643 ordinals are unsafe even with a current CAS.
	SelectorVersion string `json:"selector_version,omitempty"`

	// ServerIndex, LocationIndex, and RouteSelector support the ADR 0026 §7
	// coordinate and nested selector wire shapes for location_set_withdrawn.
	ServerIndex   *int                  `json:"server_index,omitempty"`
	LocationIndex *int                  `json:"location_index,omitempty"`
	RouteSelector *routeSelectorPayload `json:"route_selector,omitempty"`

	// Upstream target (upstream_* ops).
	Upstream string `json:"upstream,omitempty"`
	// WebSocketUpstreamProtocol is pool-scoped; nil preserves the default on
	// upstream_add, while upstream_set_websocket_protocol requires a value.
	WebSocketUpstreamProtocol *string `json:"websocket_upstream_protocol,omitempty"`

	// Operation payloads (only the field relevant to Op is read).
	Target              string                         `json:"target,omitempty"`                // route_set_target: new proxy_pass
	ServerName          string                         `json:"server_name,omitempty"`           // route_set_backend_tls_server_name
	UnaryMapping        *adminapi.ProposalUnaryMapping `json:"unary_mapping,omitempty"`         // route_set_grpc_unary_mapping
	Enabled             *bool                          `json:"enabled,omitempty"`               // route_toggle_cache / route_toggle_rate_limit / server_toggle_http3 / server_toggle_h2c / location_toggle_require_client_cert
	Withdrawn           *bool                          `json:"withdrawn,omitempty"`             // location_set_withdrawn: stage-0 withdrawal gate
	RateLimit           *rateLimitPatch                `json:"rate_limit,omitempty"`            // route_set_rate_limit
	QuotaPolicyName     string                         `json:"quota_policy_name,omitempty"`     // quota_policy_remove
	QuotaPolicy         *quotaPolicyPatch              `json:"quota_policy,omitempty"`          // quota_policy_set
	RouteQuota          *routeQuotaPatch               `json:"route_quota,omitempty"`           // route_set_quota_policy
	AdmissionPolicyName string                         `json:"admission_policy_name,omitempty"` // admission_policy_remove
	AdmissionPolicy     *admissionPolicyPatch          `json:"admission_policy,omitempty"`      // admission_policy_set
	RouteAdmission      *routeAdmissionPatch           `json:"route_admission,omitempty"`       // route_set_admission_policy
	Address             string                         `json:"address,omitempty"`               // upstream_add_backend / upstream_remove_backend / upstream_set_member_maintenance
	Maintenance         *bool                          `json:"maintenance,omitempty"`           // upstream_set_member_maintenance
	Weight              int                            `json:"weight,omitempty"`                // upstream_add_backend (defaults to 1)
	Strategy            string                         `json:"strategy,omitempty"`              // upstream_set_strategy
	// Hash is the [upstreams.hash] block for upstream_set_strategy and
	// upstream_add with strategy consistent_hash. It is required by that
	// strategy and rejected with any other.
	Hash *upstreamHash `json:"hash,omitempty"`

	// server_set_limits payload. Each field is an optional string-typed size or
	// duration (e.g. "10m", "30s"); only non-empty fields are applied, so the
	// edit is sparse. An empty string leaves the existing value untouched.
	Limits *serverLimits `json:"limits,omitempty"`

	// location_waf_set payload: the per-location [waf] override knobs the guided
	// editor controls. location_waf_clear ignores it.
	WAF *locationWAF `json:"waf,omitempty"`

	// location_set_auth payload: the per-location access-control rule the guided
	// auth editor controls. location_clear_auth ignores it.
	Auth *locationAuth `json:"auth,omitempty"`

	// upstream_set_health_check payload: the pool's active health-check block.
	// nil/disabled removes the block (passive health only).
	HealthCheck *upstreamHealthCheck `json:"health_check,omitempty"`

	// upstream_set_resilience payload: the pool's whole [upstreams.resilience]
	// block. Omitting it removes the block, returning every limit to its
	// default, which mirrors how upstream_set_health_check treats a disabled
	// payload.
	Resilience *upstreamResilience `json:"resilience,omitempty"`

	// upstream_set_discovery payload: the pool's dynamic discovery block. Type
	// "static"/"" removes it (the static Servers list is used instead).
	Discovery *upstreamDiscovery `json:"discovery,omitempty"`

	// route_rename payload: the server block's new host names (server_names).
	// An empty list renames the block to the catch-all (any host).
	NewServerNames []string `json:"new_server_names,omitempty"`

	// location_set_match payload: the route's new match (type + path). Changing
	// the match changes the route's identity, so the diff lists the old route
	// removed and the renamed route added.
	Match *locationMatch `json:"match_set,omitempty"`

	// location_add payload: an optional caller-supplied route_id. A nil
	// pointer (the key omitted) mints a fresh durable ID (ADR 0019 §4); a
	// non-nil pointer is used exactly as sent — including a present-empty
	// string, which config.Validate then rejects like any other malformed
	// route_id — and must not collide with an existing one. This must stay a
	// pointer, not a plain string: omitted and present-empty are different
	// requests and a bare string cannot tell them apart. No other op accepts
	// this field — an existing route's route_id is durable and never
	// re-minted or replaced by a patch.
	RouteID *string `json:"route_id,omitempty"`

	// denyMint is executor-internal, never a wire field (unexported, so
	// json.Unmarshal ignores it): the batch executor sets it on its own copy
	// of a location_add op when the process is file_owned (ADR 0019 §4/§15,
	// "never mint a route_id on any path"), so an omitted route_id stays nil
	// in the candidate instead of being minted, even during a preview, which
	// otherwise runs without an authority gate because it is a read.
	denyMint bool

	// location_set_action payload: the route's new action (proxy/static/
	// redirect/return/deny). The op clears every other action field first.
	Action *locationActionPayload `json:"action,omitempty"`

	// location_set_transcode payload: the route's grpc_transcode settings.
	// Only relevant when Op == "location_set_transcode".
	Transcode *transcodePatch `json:"transcode,omitempty"`

	// Plugin target. PluginName is the [plugins.NAME] key for plugin_set /
	// plugin_remove, and the plugin to attach/detach for
	// location_attach_plugin / location_detach_plugin (the location is
	// addressed by the route coordinates above).
	PluginName     string                        `json:"plugin_name,omitempty"`
	PluginRevision *adminapi.PluginRevisionPatch `json:"plugin_revision,omitempty"`

	// plugin_set payload: the plugin declaration to add or replace.
	PluginDef *pluginDef `json:"plugin,omitempty"`

	// Stream target (stream_set / stream_remove). A [[stream]] block is
	// addressed by its listen (reusing Listen above) and protocol; the protocol
	// defaults to tcp. stream_add has no target.
	StreamProtocol string `json:"stream_protocol,omitempty"`

	// stream_add / stream_set payload: the L4 listener to add or replace.
	Stream *streamDef `json:"stream,omitempty"`

	// server_set_client_auth payload: the server block's mutual-TLS (client
	// certificate) settings. A "none"/empty mode disables it. The server is
	// addressed by Listen + ServerNames above.
	ClientAuth *clientAuthDef `json:"client_auth,omitempty"`

	// global_set payload: the supported non-secret [global] fields. Every field
	// tracks presence so omission preserves the current value.
	Global *globalPatch `json:"global,omitempty"`

	AdminPluginUpload *adminPluginUploadPatch `json:"plugin_upload,omitempty"`
	AdminLimits       *adminLimitsPatch       `json:"admin_limits,omitempty"`
	AdminAuditSink    *adminAuditSinkPatch    `json:"audit_sink,omitempty"`

	// compression_set payload: the supported global [compression] fields. Every
	// field tracks presence so explicit false/zero/empty values remain distinct
	// from omission.
	Compression *compressionPatch `json:"compression,omitempty"`

	DownloadPacing *downloadPacingPatch `json:"download_pacing,omitempty"`
	SubpoolName    string               `json:"subpool_name,omitempty"`
	NewSubpoolName string               `json:"new_subpool_name,omitempty"`
	PacingSubpool  *pacingSubpoolPatch  `json:"subpool,omitempty"`

	// upload_pacing_set payload: the global [upload_pacing] fields. Durations
	// are Go duration strings; "" or "0s" restores the documented default.
	UploadPacing *uploadPacingPatch `json:"upload_pacing,omitempty"`

	// location_set_upload_pacing_methods payload: the route's complete opt-in
	// method set. An empty list disables upload pacing for the route.
	UploadPacingMethods *[]string `json:"upload_pacing_methods,omitempty"`

	// location_set_upload_pacing_timers payload: the route's upload timer
	// overrides as Go duration strings. An omitted field is unchanged; ""
	// inherits the [upload_pacing] value.
	UploadPacingTimers *uploadPacingTimersPatch `json:"upload_pacing_timers,omitempty"`

	// listener_set_client_address payload: the trusted-proxy policy applied to
	// every server block sharing Listen. nil clears the policy from all of
	// them, returning the listener to peer-only identity.
	ClientAddress *clientAddressPatch `json:"client_address,omitempty"`

	// location_set_predicates payload: the route's method/header/query predicate
	// facets (ADR 0018 §1-§6). location_clear_predicates ignores it.
	Predicates *locationPredicates `json:"predicates,omitempty"`

	// location_response_headers_set payload: the route's ordered response-header
	// operations, replaced wholesale. location_response_headers_clear ignores it.
	ResponseHeaders *[]responseHeaderOpPatch `json:"response_headers,omitempty"`

	// location_cors_set payload: the route's whole CORS policy, replaced
	// wholesale. location_cors_clear ignores it.
	CORS *corsPatch `json:"cors_set,omitempty"`

	// location_set_sharing payload: the route's declared [sharing] block
	// (ADR 0026 Decision 2, spec §4.5). Requires a literal route_id on the
	// target route (editing never mints a route_id).
	Sharing *locationSharingPatch `json:"sharing,omitempty"`

	// location_cache_policy_set payload: the route's [cache_policy] block and
	// optional cache enablement toggle (#623 / CACHE-OPS-03).
	CachePolicy *locationCachePolicyPatch `json:"cache_policy,omitempty"`
}

type downloadPacingPatch struct {
	Enabled            *bool  `json:"enabled,omitempty"`
	RateBytesPerSecond *int64 `json:"rate_bytes_per_second,omitempty"`
	BurstBytes         *int64 `json:"burst_bytes,omitempty"`
	LendUnusedCapacity *bool  `json:"lend_unused_capacity,omitempty"`
}

type uploadPacingPatch struct {
	Enabled            *bool   `json:"enabled,omitempty"`
	RateBytesPerSecond *int64  `json:"rate_bytes_per_second,omitempty"`
	BurstBytes         *int64  `json:"burst_bytes,omitempty"`
	LendUnusedCapacity *bool   `json:"lend_unused_capacity,omitempty"`
	AdmissionTimeout   *string `json:"admission_timeout,omitempty"`
	ReadStallTimeout   *string `json:"read_stall_timeout,omitempty"`
	MaxUploadDuration  *string `json:"max_upload_duration,omitempty"`
}

type pacingSubpoolPatch struct {
	RateBytesPerSecond         *int64 `json:"rate_bytes_per_second,omitempty"`
	BurstBytes                 *int64 `json:"burst_bytes,omitempty"`
	ReservedRateBytesPerSecond *int64 `json:"reserved_rate_bytes_per_second,omitempty"`
}

type uploadPacingTimersPatch struct {
	AdmissionTimeout *string `json:"admission_timeout,omitempty"`
	ReadStallTimeout *string `json:"read_stall_timeout,omitempty"`
	MaxDuration      *string `json:"max_duration,omitempty"`
}

// locationCachePolicyPatch carries a location's [cache_policy] block and
// optional Cache boolean for location_cache_policy_set. Nil duration pointers
// inherit from [cache] (or apply no route cap for max_ttl); an explicit "0s"
// disables that fallback/stale window (or caps fresh lifetime to zero).
type locationCachePolicyPatch struct {
	Cache                *bool    `json:"cache,omitempty"`
	DefaultTTL           *string  `json:"default_ttl,omitempty"`
	MaxTTL               *string  `json:"max_ttl,omitempty"`
	StaleWhileRevalidate *string  `json:"stale_while_revalidate,omitempty"`
	StaleIfError         *string  `json:"stale_if_error,omitempty"`
	BypassCookies        []string `json:"bypass_cookies,omitempty"`
	BypassAnyCookie      bool     `json:"bypass_any_cookie,omitempty"`
	ReloadPolicy         string   `json:"reload_policy,omitempty"`
}

// locationSharingPatch carries the location's [sharing] block for
// location_set_sharing.
type locationSharingPatch struct {
	Mode             string  `json:"mode"`
	AudienceLabel    *string `json:"audience_label,omitempty"`
	ExternalEnforcer *string `json:"external_enforcer,omitempty"`
}

// routeSelectorPayload is the optional nested route selector object accepted
// by location_set_withdrawn (ADR 0026 §7).
type routeSelectorPayload struct {
	RouteID         *string  `json:"route_id,omitempty"`
	Listen          string   `json:"listen,omitempty"`
	ServerNames     []string `json:"server_names,omitempty"`
	MatchType       string   `json:"match_type,omitempty"`
	Path            string   `json:"path,omitempty"`
	MatchOrdinal    *int     `json:"match_ordinal,omitempty"`
	SelectorVersion string   `json:"selector_version,omitempty"`
	ServerIndex     *int     `json:"server_index,omitempty"`
	LocationIndex   *int     `json:"location_index,omitempty"`
}

// locationPredicates carries the new method/header/query predicate facets for
// location_set_predicates. Each facet is a pointer so it can be edited (or
// cleared, with an explicit empty list) independently of the other two: nil
// means "leave this facet as currently configured", matching the sparse-
// presence convention clientAddressPatch.ForwardedHeaders already uses.
type locationPredicates struct {
	Methods *[]string          `json:"methods,omitempty"`
	Headers *[]headerPredicate `json:"headers,omitempty"`
	Query   *[]queryPredicate  `json:"query,omitempty"`
}

// headerPredicate is one request-header predicate on the wire, mirroring
// config.HeaderMatch. Value is a pointer for the same reason: "present" has no
// value, "exact"/"regex" require one, and an omitted value must stay
// distinguishable from an explicitly empty one.
type headerPredicate struct {
	Name  string  `json:"name"`
	Op    string  `json:"op"`
	Value *string `json:"value,omitempty"`
}

// queryPredicate is one query-parameter predicate on the wire, mirroring
// config.QueryMatch.
type queryPredicate struct {
	Name  string  `json:"name"`
	Op    string  `json:"op"`
	Value *string `json:"value,omitempty"`
}

// responseHeaderOpPatch is one response-header operation on the wire,
// mirroring config.ResponseHeaderOp. location_response_headers_set replaces
// the location's whole ordered list from a slice of these rather than editing
// one row at a time, so the "a later op observes an earlier one's effect"
// ordering contract (ADR 0018 §8) can never be applied out of order.
type responseHeaderOpPatch struct {
	Op    string  `json:"op"`
	Name  string  `json:"name"`
	Value *string `json:"value,omitempty"`
}

// corsPatch carries a location's whole CORS policy for location_cors_set,
// replacing it wholesale (the same convention as locationWAF/locationAuth).
// MaxAge is a duration string (e.g. "10m") so the wire shape matches the TOML
// an operator reads; a nil pointer omits the header, an explicit "0s" is legal.
type corsPatch struct {
	Enabled          bool     `json:"enabled"`
	AllowedOrigins   []string `json:"allowed_origins,omitempty"`
	AllowedMethods   []string `json:"allowed_methods,omitempty"`
	AllowedHeaders   []string `json:"allowed_headers,omitempty"`
	ExposedHeaders   []string `json:"exposed_headers,omitempty"`
	AllowCredentials bool     `json:"allow_credentials,omitempty"`
	MaxAge           *string  `json:"max_age,omitempty"`
}

// clientAddressPatch carries the listener-scoped trusted-proxy policy.
//
// ForwardedHeaders is a pointer to a slice because omitting it and sending an
// empty list mean different things: omitted keeps the default preference
// ["forwarded", "x-forwarded-for"], while an explicit [] disables every
// forwarding header and keeps peer-only identity even for a trusted peer.
// Collapsing the two would silently change a security setting.
type clientAddressPatch struct {
	TrustedProxies   []string  `json:"trusted_proxies"`
	ForwardedHeaders *[]string `json:"forwarded_headers,omitempty"`
	MaxHops          *int      `json:"max_hops,omitempty"`
}

// globalPatch carries the supported non-secret [global] settings. Legacy
// compatibility-only access_log/error_log destinations are deliberately absent.
type globalPatch struct {
	WorkerThreads         *string          `json:"worker_threads,omitempty"`
	LogLevel              *string          `json:"log_level,omitempty"`
	LogFormat             *string          `json:"log_format,omitempty"`
	ShutdownTimeout       *string          `json:"shutdown_timeout,omitempty"`
	ReloadTimeout         *string          `json:"reload_timeout,omitempty"`
	RedactMinSecretLength *int             `json:"redact_min_secret_length,omitempty"`
	Inspection            *inspectionPatch `json:"inspection,omitempty"`
}

type inspectionPatch struct {
	Mode                     *string `json:"mode,omitempty"`
	MaxBufferedBytes         *string `json:"max_buffered_bytes,omitempty"`
	MaxGuestCapacityBytes    *string `json:"max_guest_capacity_bytes,omitempty"`
	MaxResponseHeaderBytes   *string `json:"max_response_header_bytes,omitempty"`
	MaxConcurrentEvaluations *int    `json:"max_concurrent_evaluations,omitempty"`
	EvaluationQueueTimeout   *string `json:"evaluation_queue_timeout,omitempty"`
	BodyTimeout              *string `json:"body_timeout,omitempty"`
}

// compressionPatch carries the sparse global [compression] settings.
type compressionPatch struct {
	Enabled       *bool     `json:"enabled,omitempty"`
	Encoders      *[]string `json:"encoders,omitempty"`
	Level         *int      `json:"level,omitempty"`
	MinSize       *string   `json:"min_size,omitempty"` // size string, e.g. "1k"
	Types         *[]string `json:"types,omitempty"`
	Precompressed *bool     `json:"precompressed,omitempty"`
}

// locationMatch is the new match (type + path) for location_set_match. It
// replaces the location's Match in place — effectively renaming the route's
// matching pattern. Type is one of exact/prefix/regex (empty defaults to
// prefix); the validated re-parse rejects an invalid regex.
type locationMatch struct {
	Type string `json:"type,omitempty"`
	Path string `json:"path"`
}

// locationActionPayload is the new action for location_set_action. Kind selects
// which action the location performs; the op clears every other action field so
// exactly one remains, then sets the chosen one. It covers the actions the
// console edits structurally (proxy / gRPC / static / redirect / return / deny);
// richer actions (transcode, FastCGI/uWSGI, handler plugin) stay raw and the
// editor leaves them read-only.
type locationActionPayload struct {
	Kind   string `json:"kind"` // proxy | grpc | static | redirect | return | deny
	Target string `json:"target,omitempty"`
	Status int    `json:"status,omitempty"`
}

// transcodePatch carries the grpc_transcode fields the two-tier editor mutates
// in-place (location_set_transcode). It does NOT carry the full descriptor —
// that is uploaded separately — only the configuration knobs that the
// RouteDetail quick-edit form and the designer both surface.
type transcodePatch struct {
	Target         string `json:"target,omitempty"`
	DescriptorPath string `json:"descriptor_path,omitempty"`
	UseReflection  bool   `json:"use_reflection,omitempty"`
	TLS            bool   `json:"tls,omitempty"`
	PreserveNames  bool   `json:"preserve_names,omitempty"`
	Streaming      bool   `json:"streaming,omitempty"`
	StreamMode     string `json:"stream_mode,omitempty"`
	MaxMessageSize string `json:"max_message_size,omitempty"` // size string, e.g. "4m"
}

// locationWAF carries the per-location WAF override fields the guided editor
// exposes. As of Phase 4e the editor surfaces the full override — the three
// basic knobs (enabled, mode, CRS) plus the advanced SecLang fields (block
// status, paranoia, request-body limit, response-body inspection, rule files,
// and inline rules). location_waf_set therefore REPLACES the override from this
// payload wholesale; the editor seeds every field from the security projection
// first, so a round-trip is faithful rather than clobbering unshown rules.
type locationWAF struct {
	Enabled           bool                  `json:"enabled"`
	Mode              string                `json:"mode,omitempty"`        // "block" (default) or "detect"
	CRSEnabled        bool                  `json:"crs_enabled,omitempty"` // load the embedded OWASP CRS
	BlockStatus       int                   `json:"block_status,omitempty"`
	Paranoia          int                   `json:"paranoia,omitempty"`
	BlockingParanoia  int                   `json:"blocking_paranoia,omitempty"`
	DetectionParanoia int                   `json:"detection_paranoia,omitempty"`
	Exceptions        []config.WAFException `json:"exceptions,omitempty"`
	RequestBodyLimit  string                `json:"request_body_limit,omitempty"` // size string, e.g. "128k"
	ResponseBodyCheck bool                  `json:"response_body_check,omitempty"`
	DirectivesFiles   []string              `json:"directives_files,omitempty"`
	InlineRules       string                `json:"inline_rules,omitempty"`
}

// rateLimitPatch is the one wire payload behind the public "rate_limit" JSON
// key. route_set_rate_limit adapts it to the existing complete/replace route
// semantics and rejects MaxConns; rate_limit_global_set consumes it sparsely and
// accepts MaxConns. Keeping one DTO avoids ambiguous duplicate JSON tags.
type rateLimitPatch struct {
	Enabled  *bool   `json:"enabled,omitempty"`
	Key      *string `json:"key,omitempty"`
	Rate     *int    `json:"rate,omitempty"`
	Burst    *int    `json:"burst,omitempty"`
	MaxConns *int    `json:"max_conns,omitempty"`
}

type quotaPolicyPatch struct {
	Name             string                         `json:"name"`
	Mode             *string                        `json:"mode,omitempty"`
	Rate             *int                           `json:"rate,omitempty"`
	Burst            *int                           `json:"burst,omitempty"`
	MaxCallers       *int                           `json:"max_callers,omitempty"`
	Classes          map[string]quotaClassPatch     `json:"classes,omitempty"`
	RemoveClasses    []string                       `json:"remove_classes,omitempty"`
	Pools            map[string]quotaPoolPatch      `json:"pools,omitempty"`
	RemovePools      []string                       `json:"remove_pools,omitempty"`
	Operations       map[string]quotaOperationPatch `json:"operations,omitempty"`
	RemoveOperations []string                       `json:"remove_operations,omitempty"`
}

type quotaClassPatch struct {
	Shared    *quotaLimitPatch `json:"shared,omitempty"`
	PerCaller *quotaLimitPatch `json:"per_caller,omitempty"`
}

type quotaLimitPatch struct {
	Rate  *int `json:"rate,omitempty"`
	Burst *int `json:"burst,omitempty"`
}

type quotaPoolPatch struct {
	Class *string   `json:"class,omitempty"`
	CIDRs *[]string `json:"cidrs,omitempty"`
}

type quotaOperationPatch struct {
	Shared               *quotaLimitPatch `json:"shared,omitempty"`
	PerCaller            *quotaLimitPatch `json:"per_caller,omitempty"`
	MaxInFlight          *int             `json:"max_in_flight,omitempty"`
	MaxInFlightPerCaller *int             `json:"max_in_flight_per_caller,omitempty"`
}

type routeQuotaPatch struct {
	Policy    string `json:"policy"`
	Operation string `json:"operation,omitempty"`
}

type admissionPolicyPatch struct {
	Name         string                         `json:"name"`
	MaxCallers   int                            `json:"max_callers"`
	Classes      map[string]admissionClassPatch `json:"classes"`
	Certificates []admissionCertificatePatch    `json:"certificates,omitempty"`
}

type admissionClassPatch struct {
	Attempts           admissionLimitPatch  `json:"attempts"`
	PerCallerAttempts  *admissionLimitPatch `json:"per_caller_attempts,omitempty"`
	MaxActive          int                  `json:"max_active"`
	MaxActivePerCaller int                  `json:"max_active_per_caller,omitempty"`
}

type admissionLimitPatch struct {
	Rate  int `json:"rate"`
	Burst int `json:"burst"`
}

type admissionCertificatePatch struct {
	SHA256 string `json:"sha256"`
	Class  string `json:"class"`
}

type routeAdmissionPatch struct {
	Policy string `json:"policy"`
}

// locationAuth carries the per-location access-control fields the guided auth
// editor controls. Like the route-creation form, exactly one Method is chosen:
// "cidr" (IP allow/deny), "basic" (htpasswd), "jwt" (JWKS), or "forward"
// (forward-auth). location_set_auth builds a fresh *config.AuthConfig from the
// method's fields and replaces the location's auth wholesale; the editor warns
// before discarding a combination it cannot represent (e.g. IP rules plus a
// credential method on the same location).
type locationAuth struct {
	Method      string   `json:"method"` // cidr | basic | jwt | forward
	Allow       []string `json:"allow,omitempty"`
	Deny        []string `json:"deny,omitempty"`
	BasicFile   string   `json:"basic_file,omitempty"`
	BasicRealm  string   `json:"basic_realm,omitempty"`
	JWTJWKSURL  string   `json:"jwt_jwks_url,omitempty"`
	JWTIssuer   string   `json:"jwt_issuer,omitempty"`
	JWTAudience string   `json:"jwt_audience,omitempty"`
	ForwardURL  string   `json:"forward_url,omitempty"`
}

// serverLimits carries the per-server limit/timeout fields the editor can set.
type serverLimits struct {
	ClientMaxBodySize string `json:"client_max_body_size,omitempty"`
	ReadHeaderTimeout string `json:"read_header_timeout,omitempty"`
	ReadTimeout       string `json:"read_timeout,omitempty"`
	WriteTimeout      string `json:"write_timeout,omitempty"`
	IdleTimeout       string `json:"idle_timeout,omitempty"`
	MaxHeaderBytes    string `json:"max_header_bytes,omitempty"`
}

// upstreamHealthCheck carries the active health-check fields the guided Apps
// editor controls. It maps 1:1 to config.HealthCheckConfig; durations are
// strings (e.g. "5s") parsed on apply. Empty/zero fields are left for the
// re-parse defaulting (interval 5s, timeout 2s, thresholds 2/3, expect [200]),
// and the validated SaveConfig path rejects an inconsistent combination (e.g.
// timeout >= interval, or http with no path).
// upstreamHash is the upstream_set_strategy / upstream_add payload for
// strategy consistent_hash: the whole [upstreams.hash] block. Algorithm is
// not settable here; the only mapping is the default.
type upstreamHash struct {
	Key      string `json:"key"`
	Name     string `json:"name,omitempty"`
	Fallback string `json:"fallback,omitempty"`
}

type upstreamHealthCheck struct {
	Enabled            bool   `json:"enabled"`
	Type               string `json:"type,omitempty"` // "http" (default), "tcp", or "grpc"
	Path               string `json:"path,omitempty"`
	Interval           string `json:"interval,omitempty"`
	Timeout            string `json:"timeout,omitempty"`
	HealthyThreshold   int    `json:"healthy_threshold,omitempty"`
	UnhealthyThreshold int    `json:"unhealthy_threshold,omitempty"`
	ExpectStatus       []int  `json:"expect_status,omitempty"`
	ExpectBody         string `json:"expect_body,omitempty"`
	// Service is the grpc.health.v1 service name for type = "grpc" (empty means
	// whole-server health). Ignored for http/tcp.
	Service string `json:"service,omitempty"`
	Host    string `json:"host,omitempty"`
	// Headers is write-only: omitted preserves HTTP headers, {} clears them.
	Headers *map[string]string `json:"headers,omitempty"`
}

// upstreamDiscovery carries the dynamic-discovery fields the guided Apps editor
// controls. Secret tokens are intentionally NOT carried on the wire: when the
// edit keeps the same provider type, upstream_set_discovery preserves the
// existing Consul/Kubernetes token rather than clobbering it.
type upstreamDiscovery struct {
	Type       string                 `json:"type"` // static | dns | dns_srv | consul | kubernetes
	Target     string                 `json:"target,omitempty"`
	Refresh    string                 `json:"refresh,omitempty"`
	Consul     *consulDiscoveryFields `json:"consul,omitempty"`
	Kubernetes *k8sDiscoveryFields    `json:"kubernetes,omitempty"`
}

// consulDiscoveryFields are the non-secret Consul discovery knobs (the ACL
// token is preserved server-side, never sent to or from the console).
type consulDiscoveryFields struct {
	Address     string `json:"address,omitempty"`
	Service     string `json:"service,omitempty"`
	Tag         string `json:"tag,omitempty"`
	Datacenter  string `json:"datacenter,omitempty"`
	PassingOnly *bool  `json:"passing_only,omitempty"`
}

// k8sDiscoveryFields are the non-secret Kubernetes discovery knobs (the bearer
// token is preserved server-side, never sent to or from the console).
type k8sDiscoveryFields struct {
	Namespace             string `json:"namespace,omitempty"`
	Service               string `json:"service,omitempty"`
	Port                  string `json:"port,omitempty"`
	AuthoritativeEmpty    *bool  `json:"authoritative_empty,omitempty"`
	APIServer             string `json:"api_server,omitempty"`
	CAFile                string `json:"ca_file,omitempty"`
	InsecureSkipTLSVerify bool   `json:"insecure_skip_tls_verify,omitempty"`
}

// upstreamResilience carries the whole [upstreams.resilience] block for
// upstream_set_resilience.
//
// Durations are strings so the wire shape matches the TOML an operator reads,
// rather than an integer whose unit they have to guess.
//
// CircuitHalfOpenProbes is a pointer for the same reason the config field is:
// an explicit 0 is the documented way to ask for the old unbounded behaviour,
// which is a different request from omitting the key and taking the default.
// Every other field's zero genuinely means "unset", so they need no pointer.
type upstreamResilience struct {
	MaxFails    int    `json:"max_fails,omitempty"`
	FailTimeout string `json:"fail_timeout,omitempty"`

	MaxActiveRequests        int    `json:"max_active_requests,omitempty"`
	MaxActivePerBackend      int    `json:"max_active_per_backend,omitempty"`
	MaxPendingRequests       int    `json:"max_pending_requests,omitempty"`
	PendingTimeout           string `json:"pending_timeout,omitempty"`
	MaxConnectionsPerBackend int    `json:"max_connections_per_backend,omitempty"`

	RetryAttempts       int      `json:"retry_attempts,omitempty"`
	RetryDeadline       string   `json:"retry_deadline,omitempty"`
	RetryBackoffInitial string   `json:"retry_backoff_initial,omitempty"`
	RetryBackoffMax     string   `json:"retry_backoff_max,omitempty"`
	RetryBudgetPercent  int      `json:"retry_budget_percent,omitempty"`
	RetryOn             []string `json:"retry_on,omitempty"`
	CircuitOn           []string `json:"circuit_on,omitempty"`

	CircuitHalfOpenProbes *int `json:"circuit_half_open_probes,omitempty"`
}
