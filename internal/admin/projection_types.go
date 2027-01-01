// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
)

// This file holds all the Go struct types that form the Console v2 JSON API
// contract (projection types, DTO view structs, and RuntimeOverview). They were
// originally in projections.go; keeping them here makes projections.go a pure
// "builder functions" file that is easier to navigate.
//
// Do not add projection logic here. Add types only.

// ── Projection types (v2 API contract) ──────────────────────────────────────

// RouteProjection is a structured route for the Console v2 Routes panel.
type RouteProjection struct {
	// BaseVersion binds every selector in this block to this exact raw snapshot.
	BaseVersion string               `json:"base_version"`
	Name        string               `json:"name,omitempty"`
	Listen      string               `json:"listen"`
	ServerNames []string             `json:"server_names,omitempty"`
	TLS         *TLSProjection       `json:"tls,omitempty"`
	HTTP3       bool                 `json:"http3"`
	H2C         bool                 `json:"h2c"`
	Locations   []LocationProjection `json:"locations"`
}

// LocationProjection is a structured location within a route.
type LocationProjection struct {
	Index  int    `json:"index"`
	Match  string `json:"match"`
	Type   string `json:"type"`   // exact, prefix, regex
	Action string `json:"action"` // static, proxy, grpc, grpc_transcode, fastcgi, redirect, deny, return
	Target string `json:"target,omitempty"`
	// MatchOrdinal is the route's 0-based index among the locations across all
	// matching server blocks sharing its match type and path, which predicates made
	// non-unique (ADR 0018 §14). A typed patch sends it, together with the
	// base_version it was read at, to address one of several same-path routes.
	//
	// It is a revision-relative selector and not an identity: it must not be
	// stored, shown as a resource name, or correlated across revisions. A
	// durable route_id is projected separately below (ADR 0019 §4).
	MatchOrdinal    int    `json:"match_ordinal"`
	SelectorVersion string `json:"selector_version"`
	// RouteID is the location's durable identity (ADR 0019 §4), present only
	// when the route has one. Unlike MatchOrdinal, it is stable across
	// revisions and is what diff/audit correlation and the external
	// /api/v1/routes/{route_id} surface use to refer to this specific route.
	RouteID string `json:"route_id,omitempty"`
	// Predicates summarises the route's method, header and query predicates so
	// two routes sharing a path are distinguishable in a list. Values are
	// omitted deliberately; names and operations are enough to tell them apart.
	Predicates string `json:"predicates,omitempty"`
	// Methods is the route's method predicate, projected in full because a
	// method name is never operator-sensitive (unlike a header/query
	// predicate's name or value) — it seeds the guided predicates editor's
	// method field faithfully instead of leaving it blank on every edit.
	Methods            []string `json:"methods,omitempty"`
	Auth               bool     `json:"auth"`
	Cache              bool     `json:"cache"`
	Compression        bool     `json:"compression"`
	RateLimit          bool     `json:"rate_limit"`
	QuotaPolicy        string   `json:"quota_policy,omitempty"`
	QuotaOperation     string   `json:"quota_operation,omitempty"`
	AdmissionPolicy    string   `json:"admission_policy,omitempty"`
	DownloadPacingPost bool     `json:"download_pacing_post"`
	// UploadPacingMethods is the route's request-body pacing opt-in.
	UploadPacingMethods []string `json:"upload_pacing_methods,omitempty"`
	// UploadAdmissionTimeout, UploadReadStallTimeout and UploadMaxDuration are
	// the route's upload timer overrides; empty inherits [upload_pacing].
	UploadAdmissionTimeout string                 `json:"upload_admission_timeout,omitempty"`
	UploadReadStallTimeout string                 `json:"upload_read_stall_timeout,omitempty"`
	UploadMaxDuration      string                 `json:"upload_max_duration,omitempty"`
	DownloadPacingSubpool  string                 `json:"download_pacing_subpool,omitempty"`
	UploadPacingSubpool    string                 `json:"upload_pacing_subpool,omitempty"`
	DownloadPacingServing  *RoutePacingProjection `json:"download_pacing_serving,omitempty"`
	UploadPacingServing    *RoutePacingProjection `json:"upload_pacing_serving,omitempty"`
	// RateLimitDetail carries the per-location rate-limit configuration (rate,
	// burst, key) when the location has a rate_limit block, so the guided editor
	// can seed the detailed rate-limit form and round-trip values faithfully.
	RateLimitDetail *RateLimitProjection `json:"rate_limit_detail,omitempty"`
	Secure          bool                 `json:"secure"` // TLS required
	// RequireClientCert reports the location's require_client_cert flag, so the
	// route editor can offer the per-route mutual-TLS toggle (Phase 4j). It takes
	// effect on hot reload (enforced per request), unlike the server-level
	// client_auth that binds with the listener.
	RequireClientCert bool `json:"require_client_cert"`
	// Withdrawn reports the location's outermost withdrawal gate (withdrawn = true,
	// ADR 0026 #642 amendment, spec §9.3).
	Withdrawn bool `json:"withdrawn"`
	// Upstream is the referenced upstream pool name when Action proxies to a
	// named upstream (proxy_pass http://<name>); empty for direct host:port.
	Upstream string `json:"upstream,omitempty"`
	// WAF is the location's own [waf] override state, present only when the
	// location defines one (otherwise it inherits the global policy). It lets the
	// route editor truthfully offer to add, edit, or remove a per-location WAF
	// override and show its current mode/CRS.
	WAF *LocationWAFState `json:"waf,omitempty"`
	// ResponseHeaders reports whether the location has any
	// [[servers.locations.response_headers]] operations (ADR 0018 §8). The
	// operations themselves are not projected here: a value may be operator-
	// sensitive, and the route-test surface (routetest.go) already explains a
	// predicate/policy outcome in full for a specific request.
	ResponseHeaders bool `json:"response_headers"`
	// CORS is the location's own [cors] policy, present only when configured
	// (ADR 0018 §9).
	CORS *LocationCORSState `json:"cors,omitempty"`
	// AuthDetail is the location's access-control rule, present only when the
	// location defines one. It lets the guided auth editor seed truthfully; it
	// carries no secrets (htpasswd path, JWKS URL, issuer/audience, and CIDR
	// lists are not credentials).
	AuthDetail *LocationAuthState `json:"auth_detail,omitempty"`
	// Warnings flags likely-misconfigurations the operator should see before
	// editing (e.g. cache toggled on but the global cache is disabled).
	Warnings []string `json:"warnings,omitempty"`
	// Transcode is the full transcoding configuration when Action is
	// "grpc_transcode". It seeds the quick-edit form and the "Edit in
	// designer" deep-edit flow.
	Transcode *TranscodeProjection `json:"transcode,omitempty"`
	// Sharing is the location's optional declared sharing intent
	// ([servers.locations.sharing], ADR 0026 Decision 2, spec §4.5).
	Sharing *LocationSharingState `json:"sharing,omitempty"`
	// CachePolicy is the location's optional [servers.locations.cache_policy]
	// override (#623 / CACHE-OPS-03), present only when configured.
	CachePolicy *LocationCachePolicyState `json:"cache_policy,omitempty"`
	// CacheEffective is the server-computed effective cache policy and
	// inheritance summary for cacheable routes (#623 / CACHE-OPS-03).
	CacheEffective *LocationCacheEffectiveState `json:"cache_effective,omitempty"`
}

type RoutePacingProjection struct {
	Mode    string   `json:"mode"`
	Pool    string   `json:"pool,omitempty"`
	Methods []string `json:"methods,omitempty"`
}

// LocationCachePolicyState summarises a location's configured [cache_policy]
// block. Pointer fields distinguish omitted (inherit / no cap) from explicit
// "0s" (disabled / zero cap).
type LocationCachePolicyState struct {
	DefaultTTL           *string  `json:"default_ttl,omitempty"`
	MaxTTL               *string  `json:"max_ttl,omitempty"`
	StaleWhileRevalidate *string  `json:"stale_while_revalidate,omitempty"`
	StaleIfError         *string  `json:"stale_if_error,omitempty"`
	BypassCookies        []string `json:"bypass_cookies,omitempty"`
	BypassAnyCookie      bool     `json:"bypass_any_cookie,omitempty"`
	ReloadPolicy         string   `json:"reload_policy,omitempty"`
}

// LocationCacheEffectiveState reports the server-owned effective cache policy
// and global node-wide boundaries for a route (#623 / CACHE-OPS-03).
type LocationCacheEffectiveState struct {
	GlobalEnabled        bool     `json:"global_enabled"`
	DefaultTTL           string   `json:"default_ttl"`
	DefaultTTLSource     string   `json:"default_ttl_source"`
	MaxTTL               string   `json:"max_ttl,omitempty"`
	MaxTTLSource         string   `json:"max_ttl_source"`
	StaleWhileRevalidate string   `json:"stale_while_revalidate"`
	SWRSource            string   `json:"swr_source"`
	StaleIfError         string   `json:"stale_if_error"`
	SIESource            string   `json:"sie_source"`
	BypassMode           string   `json:"bypass_mode"`
	BypassCookies        []string `json:"bypass_cookies,omitempty"`
	ReloadPolicy         string   `json:"reload_policy,omitempty"`
	ReloadPolicySource   string   `json:"reload_policy_source,omitempty"`
	LockEnabled          bool     `json:"lock_enabled"`
	RangeEnabled         bool     `json:"range_enabled"`
	MemoryMaxSize        string   `json:"memory_max_size,omitempty"`
	DiskEnabled          bool     `json:"disk_enabled"`
	MaxEntrySize         string   `json:"max_entry_size,omitempty"`
}

// LocationSharingState summarises a location's declared [sharing] block.
type LocationSharingState struct {
	Mode             string `json:"mode"`
	AudienceLabel    string `json:"audience_label,omitempty"`
	ExternalEnforcer string `json:"external_enforcer,omitempty"`
}

// LocationAuthState summarises a location's access-control rule for the guided
// auth editor. Method is the dominant credential method ("basic"/"jwt"/
// "forward") or "cidr" when only IP rules are set; the remaining fields seed the
// form. No secret values are included.
type LocationAuthState struct {
	Method      string   `json:"method"`
	Allow       []string `json:"allow,omitempty"`
	Deny        []string `json:"deny,omitempty"`
	BasicFile   string   `json:"basic_file,omitempty"`
	BasicRealm  string   `json:"basic_realm,omitempty"`
	JWTJWKSURL  string   `json:"jwt_jwks_url,omitempty"`
	JWTIssuer   string   `json:"jwt_issuer,omitempty"`
	JWTAudience string   `json:"jwt_audience,omitempty"`
	ForwardURL  string   `json:"forward_url,omitempty"`
}

// LocationWAFState summarises a location's own [waf] override for the route
// editor. It carries the full override the guided per-location editor controls
// (Phase 4e) — the basic knobs plus the advanced SecLang fields — so the editor
// can seed every field and round-trip it without clobbering unshown rules. It
// mirrors the policy fields of LocationWAFProjection without repeating the
// location coordinates (the route already provides them).
type LocationWAFState struct {
	Enabled           bool                  `json:"enabled"`
	Mode              string                `json:"mode,omitempty"`
	CRSEnabled        bool                  `json:"crs_enabled"`
	BlockStatus       int                   `json:"block_status,omitempty"`
	Paranoia          int                   `json:"paranoia,omitempty"`
	BlockingParanoia  int                   `json:"blocking_paranoia,omitempty"`
	DetectionParanoia int                   `json:"detection_paranoia,omitempty"`
	Exceptions        []config.WAFException `json:"exceptions,omitempty"`
	RequestBodyLimit  string                `json:"request_body_limit,omitempty"`
	ResponseBodyCheck bool                  `json:"response_body_check"`
	DirectivesFiles   []string              `json:"directives_files,omitempty"`
	InlineRules       string                `json:"inline_rules,omitempty"`
}

// LocationCORSState summarises a location's own [cors] policy for the route
// editor (ADR 0018 §9). Values are the operator's configured ones, not the
// runtime-normalized form: this is a read view, not the compiled policy.
type LocationCORSState struct {
	Enabled          bool     `json:"enabled"`
	AllowedOrigins   []string `json:"allowed_origins,omitempty"`
	AllowedMethods   []string `json:"allowed_methods,omitempty"`
	AllowedHeaders   []string `json:"allowed_headers,omitempty"`
	ExposedHeaders   []string `json:"exposed_headers,omitempty"`
	AllowCredentials bool     `json:"allow_credentials"`
	MaxAge           string   `json:"max_age,omitempty"`
}

// AppProjection is a structured upstream/app for the Console v2 Apps panel.
type AppProjection struct {
	WebSocketUpstreamProtocol string `json:"websocket_upstream_protocol,omitempty"`
	Name                      string `json:"name"`
	Strategy                  string `json:"strategy"`
	// Hash is the consistent_hash key policy, so the Console can state the key
	// source, where it applies and what happens without a key.
	Hash        *adminapi.UpstreamHash `json:"hash,omitempty"`
	Backends    []BackendProjection    `json:"backends"`
	HealthCheck bool                   `json:"health_check"`
	// Verdict is the pool-level rollup, computed here rather than in the browser
	// (ADR 0014). One of "healthy", "degraded", "down" or "unknown". If the
	// Console derived it, the two could disagree during an incident, which is
	// exactly when an operator is comparing them.
	Verdict   string `json:"verdict,omitempty"`
	Discovery string `json:"discovery,omitempty"`
	// Detail fields (Milestone 2.4). Zero values render as "not configured".
	MaxFails               int                        `json:"max_fails,omitempty"`
	FailTimeout            string                     `json:"fail_timeout,omitempty"`
	HealthCheckHost        string                     `json:"health_check_host,omitempty"`
	HealthCheckHeaderCount int                        `json:"health_check_header_count,omitempty"`
	HealthCheckType        string                     `json:"health_check_type,omitempty"`
	HealthCheckPath        string                     `json:"health_check_path,omitempty"`
	HealthCheckIntvl       string                     `json:"health_check_interval,omitempty"`
	DiscoveryTarget        string                     `json:"discovery_target,omitempty"`
	ServingDiscovery       *DiscoveryObservation      `json:"serving_discovery,omitempty"`
	ServingGroup           string                     `json:"serving_group,omitempty"`
	FallbackUpstream       string                     `json:"fallback_upstream,omitempty"`
	Fallback               *adminapi.UpstreamFallback `json:"fallback,omitempty"`
	FallbackFor            string                     `json:"fallback_for,omitempty"`
	RoutesUsing            []string                   `json:"routes_using,omitempty"`
	Warnings               []string                   `json:"warnings,omitempty"`

	// Guided-editor seed fields (Phase 4b). These expose the full, non-secret
	// health-check and discovery detail so the structured Apps editor round-trips
	// the current values without clobbering knobs it does not display. Secret
	// tokens are never projected — DiscoveryConsul/Kubernetes carry only a
	// has_token flag so the editor can show "token set" and preserve it.
	HealthCheckTimeout      string `json:"health_check_timeout,omitempty"`
	HealthCheckHealthyThr   int    `json:"health_check_healthy_threshold,omitempty"`
	HealthCheckUnhealthyThr int    `json:"health_check_unhealthy_threshold,omitempty"`
	HealthCheckExpectStatus []int  `json:"health_check_expect_status,omitempty"`
	HealthCheckExpectBody   string `json:"health_check_expect_body,omitempty"`
	// HealthCheckService is the grpc.health.v1 service name for type = "grpc"
	// (empty means whole-server health). Not a secret; safe to project.
	HealthCheckService  string               `json:"health_check_service,omitempty"`
	DiscoveryRefresh    string               `json:"discovery_refresh,omitempty"`
	DiscoveryConsul     *ConsulDiscoveryView `json:"discovery_consul,omitempty"`
	DiscoveryKubernetes *K8sDiscoveryView    `json:"discovery_kubernetes,omitempty"`
}

// ConsulDiscoveryView is the non-secret Consul discovery state the Apps editor
// seeds from. HasToken reports whether an ACL token is configured (the token
// itself is never projected).
type ConsulDiscoveryView struct {
	Address     string `json:"address,omitempty"`
	Service     string `json:"service,omitempty"`
	Tag         string `json:"tag,omitempty"`
	Datacenter  string `json:"datacenter,omitempty"`
	PassingOnly *bool  `json:"passing_only,omitempty"`
	HasToken    bool   `json:"has_token,omitempty"`
}

// K8sDiscoveryView is the non-secret Kubernetes discovery state the Apps editor
// seeds from. HasToken reports whether a bearer token is configured (the token
// itself is never projected).
type K8sDiscoveryView struct {
	Namespace             string `json:"namespace,omitempty"`
	Service               string `json:"service,omitempty"`
	Port                  string `json:"port,omitempty"`
	AuthoritativeEmpty    bool   `json:"authoritative_empty,omitempty"`
	APIServer             string `json:"api_server,omitempty"`
	CAFile                string `json:"ca_file,omitempty"`
	InsecureSkipTLSVerify bool   `json:"insecure_skip_tls_verify,omitempty"`
	HasToken              bool   `json:"has_token,omitempty"`
}

// BackendProjection is one backend server in an upstream pool. Healthy is a
// pointer so the console can distinguish three states: nil means health is
// unknown (no live status — e.g. health checks disabled or the pool not yet
// observed), while a non-nil value reports a known healthy/unhealthy result.
// Omitting the field for false would conflate "unhealthy" with "unknown".
type BackendProjection struct {
	Address string `json:"address"`
	Network string `json:"network,omitempty"`
	Weight  int    `json:"weight"`
	// State is the bounded backend state, empty when the backend is configured
	// but not live, so the Console can say "unknown" rather than guess. It
	// replaces a *bool, which had three values for five states and had to
	// conflate "the health checker ejected it" with "its circuit is open" — two
	// conditions calling for opposite operator responses.
	State string `json:"state,omitempty"`
	// Inflight is nil when unobserved, distinct from an observed zero.
	Inflight *int64 `json:"inflight,omitempty"`
	Backup   bool   `json:"backup,omitempty"`
}

// TLSProjection is certificate/TLS state for the TLS & Certificates panel.
type TLSProjection struct {
	Enabled    bool   `json:"enabled"`
	ACME       bool   `json:"acme"`
	ClientAuth string `json:"client_auth,omitempty"`
	MinVersion string `json:"min_version,omitempty"`
}

// CertProjection is one certificate entry for the TLS panel.
type CertProjection struct {
	Listen      string                  `json:"listen,omitempty"`
	ServerNames []string                `json:"server_names"`
	Source      string                  `json:"source"`
	State       string                  `json:"state,omitempty"`
	Issuer      string                  `json:"issuer,omitempty"`
	NotAfter    string                  `json:"not_after,omitempty"`
	DaysLeft    *int                    `json:"days_left,omitempty"`
	Error       string                  `json:"error,omitempty"`
	Variants    []CertVariantProjection `json:"variants,omitempty"`
}

// CertVariantProjection is one DNS-01 certificate variant's live state.
type CertVariantProjection struct {
	Algorithm      string `json:"algorithm"`
	State          string `json:"state"`
	NotAfter       string `json:"not_after,omitempty"`
	Error          string `json:"error,omitempty"`
	CleanupWarning string `json:"cleanup_warning,omitempty"`
}

// SecurityProjection is the security posture for the Security panel.
type SecurityProjection struct {
	AuthEnabled      bool   `json:"auth_enabled"`
	ClientAuth       string `json:"client_auth,omitempty"`
	BodyLimit        string `json:"body_limit,omitempty"`
	RequireCertCount int    `json:"require_cert_count"`
	// WAFEnabled reports whether any location is protected by the web
	// application firewall (the global [waf] or a per-location override).
	WAFEnabled bool `json:"waf_enabled"`
	// WAFCompiled reports whether this binary includes the WAF engine (the waf
	// build tag). When false the apply preflight rejects an enabled WAF, so the
	// Security panel warns up front rather than letting the operator configure a
	// policy this build cannot enforce.
	WAFCompiled bool `json:"waf_compiled"`
	// WAFMode is the enforcement mode ("block" or "detect") of the first
	// protected location seen, kept for backward compatibility; the per-mode
	// distribution below is the authoritative summary.
	WAFMode string `json:"waf_mode,omitempty"`
	// WAFLocations is the number of locations the WAF protects.
	WAFLocations int `json:"waf_locations"`
	// WAFBlockLocs/WAFDetectLocs/WAFCRSLocs break the protected locations down by
	// effective enforcement mode and CRS coverage, so the Security panel reports
	// the real mix rather than implying every route shares the global mode. They
	// are computed by the same wafDistribution helper the Overview status row
	// uses, so the two views can never disagree.
	WAFBlockLocs  int `json:"waf_block_locs"`
	WAFDetectLocs int `json:"waf_detect_locs"`
	WAFCRSLocs    int `json:"waf_crs_locs"`
	// The global [waf] policy verbatim, so the guided WAF editor can seed from
	// the real configuration instead of clobbering fields it does not display
	// (CRS, paranoia, response-body inspection, rule files, inline rules) when
	// the operator saves. WAFGlobalEnabled distinguishes "global WAF is on" from
	// the location-level WAFEnabled above (a location may opt in while [waf] is
	// off, and vice versa).
	WAFGlobalEnabled     bool                  `json:"waf_global_enabled"`
	WAFGlobalMode        string                `json:"waf_global_mode,omitempty"`
	WAFBlockStatus       int                   `json:"waf_block_status,omitempty"`
	WAFCRSEnabled        bool                  `json:"waf_crs_enabled"`
	WAFParanoia          int                   `json:"waf_paranoia,omitempty"`
	WAFBlockingParanoia  int                   `json:"waf_blocking_paranoia,omitempty"`
	WAFDetectionParanoia int                   `json:"waf_detection_paranoia,omitempty"`
	WAFExceptions        []config.WAFException `json:"waf_exceptions,omitempty"`
	WAFRequestBodyLimit  string                `json:"waf_request_body_limit,omitempty"`
	WAFResponseBodyCheck bool                  `json:"waf_response_body_check"`
	WAFDirectivesFiles   []string              `json:"waf_directives_files,omitempty"`
	WAFInlineRules       string                `json:"waf_inline_rules,omitempty"`
	// LocationWAFs lists the locations that define their own [waf] override.
	// Such an override REPLACES the global policy for that location wholesale, so
	// surfacing it is the truthful disclosure that the WAF is configured
	// per-location — the Security panel must not present the single global "Edit"
	// as if it governed every route. Empty when only the global policy applies.
	LocationWAFs []LocationWAFProjection `json:"location_wafs,omitempty"`
	// WAFRoutes is the authoritative editable route inventory (including
	// inherited and override routes, match_ordinal, and predicate signatures)
	// for BaseVersion so investigation handoff can verify route identity before
	// synthesizing a route-local override (#631, #632).
	WAFRoutes []WAFEditableRouteProjection `json:"waf_routes,omitempty"`
	// WAFEffective is the serving generation's compiled WAF policy (#440),
	// overlaid by the HTTP handler; the fields above describe configuration.
	WAFEffective *WAFEffectivePolicy `json:"waf_effective,omitempty"`
	// SecretRefs is the number of ${env:}/${file:} secret references in the
	// configuration. The values themselves are never projected.
	SecretRefs int `json:"secret_refs"`
	// BackendTLSPolicies counts the backend_tls blocks in the configuration and
	// BackendTLSInsecure counts those that disable verification. They are
	// bounded counts on purpose: no upstream name, route, host, path or
	// certificate detail is projected, so the panel can report the posture
	// without becoming an inventory of who trusts whom.
	BackendTLSPolicies int `json:"backend_tls_policies"`
	BackendTLSInsecure int `json:"backend_tls_insecure"`
	// DiscoveryInsecure counts service-discovery providers that disable
	// verification of the registry itself (Boundary F). It is bounded on the
	// same terms: no provider or upstream name is projected.
	DiscoveryInsecure int `json:"discovery_insecure"`
	// RBAC summarises the admin RBAC posture as both the SERVING (installed,
	// actively-enforced) and PERSISTED (on-disk) state, with a pending flag when
	// they differ, so the Security panel never presents a staged-but-not-live
	// policy as active (N-03). It exposes no credential material.
	RBAC RBACPostureProjection `json:"rbac"`
	// Egress is the outbound egress allow-list posture (P4-01). It exposes only
	// bounded counts and booleans; no destination host or IP is ever projected.
	Egress      EgressProjection `json:"egress"`
	BaseVersion string           `json:"base_version,omitempty"`
}

// EgressProjection is the outbound egress allow-list posture for the Security
// panel. When enabled, the server constrains its own config-driven auxiliary
// fetches (JWKS, forward-auth, discovery, ACME/OCSP, and plugin fetch) to the
// allow-list. It carries only counts and a bounded block breakdown, never a
// destination host or IP.
type EgressProjection struct {
	// Enabled reports whether the [egress] allow-list is active. When false the
	// server imposes no outbound-destination restriction.
	Enabled bool `json:"enabled"`
	// AllowRuleCount is the number of configured allow entries (hostnames, IPs,
	// and CIDRs).
	AllowRuleCount int `json:"allow_rule_count"`
	// RecentBlocked tallies recent egress blocks by subsystem and reason so the
	// panel can show what the policy is refusing without naming any destination.
	// It is overlaid from the running process and is empty on a pure config
	// projection.
	RecentBlocked []EgressBlockedCount `json:"recent_blocked,omitempty"`
}

// EgressBlockedCount is a secret-free egress block tally by subsystem and
// reason, mirroring observability.EgressBlockedCount for the Security panel JSON.
type EgressBlockedCount struct {
	Subsystem string `json:"subsystem"`
	Reason    string `json:"reason"`
	Count     int    `json:"count"`
}

// RBACPostureProjection reports the serving vs persisted admin RBAC posture.
// Serving is derived from the installed authentication snapshot — what the
// admin API enforces right now — while Persisted reflects the on-disk
// configuration. Pending is true when a staged change (e.g. a stage_restart
// that wrote a new policy) has not yet been installed, so the two differ.
type RBACPostureProjection struct {
	Serving   RBACStatusProjection `json:"serving"`
	Persisted RBACStatusProjection `json:"persisted"`
	Pending   bool                 `json:"pending"`
}

// RBACStatusProjection is the secret-free summary of the admin RBAC posture
// (P3-03 §35). It carries only counts and booleans derived from the effective
// [admin] configuration: it never includes principal tokens, token IDs, hashes,
// or any other credential material.
type RBACStatusProjection struct {
	// Enabled reports whether named-principal RBAC is active. When false the
	// server uses the legacy shared-token (or open) path.
	Enabled bool `json:"enabled"`
	// PrincipalCount is the number of named principals declared under
	// [admin.rbac]. It is a count only; no principal names or tokens are shown.
	PrincipalCount int `json:"principal_count"`
	// RoleCount is the number of custom roles declared under [admin.rbac]
	// (predefined roles are always available and are not counted here).
	RoleCount int `json:"role_count"`
	// LegacyTokenActive reports whether a shared admin.token is still configured.
	// When RBAC is enabled and this is true, the legacy credential remains valid
	// alongside named principals, which the Security panel surfaces as a
	// migration warning.
	LegacyTokenActive bool `json:"legacy_token_active"`
	// Generation is a secret-free digest of the authentication-relevant posture,
	// used to detect when the serving and persisted states differ (N-03). It
	// carries no credential material.
	Generation string `json:"generation,omitempty"`
}

// WAFEditableRouteProjection describes one location in the editable (or
// serving) configuration revision with its authoritative selector coordinates,
// match_ordinal, and predicate identity (#631, #632).
type WAFEditableRouteProjection struct {
	RouteID             string   `json:"route_id,omitempty"`
	Listen              string   `json:"listen"`
	ServerNames         []string `json:"server_names,omitempty"`
	MatchType           string   `json:"match_type,omitempty"`
	Path                string   `json:"path,omitempty"`
	MatchOrdinal        int      `json:"match_ordinal"`
	SelectorVersion     string   `json:"selector_version"`
	Methods             []string `json:"methods,omitempty"`
	Predicates          string   `json:"predicates,omitempty"`
	CanonicalPredicates string   `json:"canonical_predicates,omitempty"`
	Scope               string   `json:"scope"`
	Enabled             bool     `json:"enabled"`
}

// LocationWAFProjection describes one location whose [waf] override differs from
// the global policy. The identity fields mirror the structured-patch location
// selector (listen + server_names + match type/path) so a future guided editor
// can target the exact block; the policy fields summarise the override so the
// panel can show its mode and CRS state without exposing rule contents.
type LocationWAFProjection struct {
	RouteID             string   `json:"route_id,omitempty"`
	Listen              string   `json:"listen"`
	ServerNames         []string `json:"server_names,omitempty"`
	MatchType           string   `json:"match_type,omitempty"`
	Path                string   `json:"path,omitempty"`
	MatchOrdinal        int      `json:"match_ordinal"`
	SelectorVersion     string   `json:"selector_version"`
	Methods             []string `json:"methods,omitempty"`
	Predicates          string   `json:"predicates,omitempty"`
	CanonicalPredicates string   `json:"canonical_predicates,omitempty"`
	Enabled             bool     `json:"enabled"`
	Mode                string   `json:"mode,omitempty"`
	CRSEnabled          bool     `json:"crs_enabled"`
	// Advanced override detail (Phase 4e) so the guided editor seeds and
	// round-trips every field rather than clobbering unshown SecLang rules.
	BlockStatus       int                   `json:"block_status,omitempty"`
	Paranoia          int                   `json:"paranoia,omitempty"`
	BlockingParanoia  int                   `json:"blocking_paranoia,omitempty"`
	DetectionParanoia int                   `json:"detection_paranoia,omitempty"`
	Exceptions        []config.WAFException `json:"exceptions,omitempty"`
	RequestBodyLimit  string                `json:"request_body_limit,omitempty"`
	ResponseBodyCheck bool                  `json:"response_body_check"`
	DirectivesFiles   []string              `json:"directives_files,omitempty"`
	InlineRules       string                `json:"inline_rules,omitempty"`
}

// TrafficControlsProjection is the traffic/observability settings panel.
type TrafficControlsProjection struct {
	Compression       *CompressionProjection      `json:"compression,omitempty"`
	RateLimit         *RateLimitProjection        `json:"rate_limit,omitempty"`
	QuotaPolicies     []QuotaPolicyProjection     `json:"quota_policies"`
	AdmissionPolicies []AdmissionPolicyProjection `json:"admission_policies"`
	Cache             *CacheProjection            `json:"cache,omitempty"`
	Tracing           *TracingProjection          `json:"tracing,omitempty"`
	AccessLog         *AccessLogProjection        `json:"access_log,omitempty"`
}

// QuotaPolicyProjection exposes quota limits without any principal values.
type QuotaPolicyProjection struct {
	Name       string                     `json:"name"`
	Mode       string                     `json:"mode"`
	Rate       int                        `json:"rate"`
	Burst      int                        `json:"burst"`
	MaxCallers int                        `json:"max_callers"`
	Classes    []QuotaClassProjection     `json:"classes"`
	Pools      []QuotaPoolProjection      `json:"pools,omitempty"`
	Operations []QuotaOperationProjection `json:"operations,omitempty"`
}

// QuotaLimitProjection is one sustained rate and burst pair.
type QuotaLimitProjection struct {
	Rate  int `json:"rate"`
	Burst int `json:"burst"`
}

// QuotaClassProjection exposes one class's allocations and mapping count.
type QuotaClassProjection struct {
	Name           string               `json:"name"`
	Shared         QuotaLimitProjection `json:"shared"`
	PerCaller      QuotaLimitProjection `json:"per_caller"`
	PrincipalCount int                  `json:"principal_count"`
}

// QuotaPoolProjection exposes a configured address pool.
type QuotaPoolProjection struct {
	Name  string   `json:"name"`
	Class string   `json:"class"`
	CIDRs []string `json:"cidrs"`
}

// QuotaOperationProjection exposes one operation's limits.
type QuotaOperationProjection struct {
	Name                 string               `json:"name"`
	Shared               QuotaLimitProjection `json:"shared"`
	PerCaller            QuotaLimitProjection `json:"per_caller"`
	MaxInFlight          int                  `json:"max_in_flight,omitempty"`
	MaxInFlightPerCaller int                  `json:"max_in_flight_per_caller,omitempty"`
}

// AdmissionPolicyProjection exposes early attempts and reserved slots without
// exposing request or caller state.
type AdmissionPolicyProjection struct {
	Name         string                           `json:"name"`
	MaxCallers   int                              `json:"max_callers"`
	Classes      []AdmissionClassProjection       `json:"classes"`
	Certificates []AdmissionCertificateProjection `json:"certificates,omitempty"`
}

// AdmissionClassProjection exposes one class's early-attempt and slot limits.
type AdmissionClassProjection struct {
	Name               string                `json:"name"`
	Attempts           QuotaLimitProjection  `json:"attempts"`
	PerCallerAttempts  *QuotaLimitProjection `json:"per_caller_attempts,omitempty"`
	MaxActive          int                   `json:"max_active"`
	MaxActivePerCaller int                   `json:"max_active_per_caller,omitempty"`
}

// AdmissionCertificateProjection exposes the explicitly authorized mTLS
// fingerprint-to-class mapping.
type AdmissionCertificateProjection struct {
	SHA256 string `json:"sha256"`
	Class  string `json:"class"`
}

// AccessLogProjection exposes the complete non-secret access-log block for the
// guided Console editor. Enabled is always effective (omitted means true), and
// the remaining fields retain dormant values while disabled.
type AccessLogProjection struct {
	Enabled     bool     `json:"enabled"`
	Sinks       []string `json:"sinks,omitempty"`
	File        string   `json:"file,omitempty"`
	Format      string   `json:"format,omitempty"`
	RotateMaxMB int      `json:"rotate_max_mb,omitempty"`
	RotateKeep  int      `json:"rotate_keep,omitempty"`
}

// CompressionProjection is compression configuration.
type CompressionProjection struct {
	Enabled  bool     `json:"enabled"`
	Encoders []string `json:"encoders,omitempty"`
}

// RateLimitProjection is rate limiting configuration.
type RateLimitProjection struct {
	Enabled bool   `json:"enabled"`
	Rate    int    `json:"rate,omitempty"`
	Burst   int    `json:"burst,omitempty"`
	Key     string `json:"key,omitempty"`
}

// CacheProjection is cache configuration.
type CacheProjection struct {
	Enabled    bool   `json:"enabled"`
	DefaultTTL string `json:"default_ttl,omitempty"`
	MemoryMax  string `json:"memory_max,omitempty"`
	DiskPath   string `json:"disk_path,omitempty"`
}

// TracingProjection is the OpenTelemetry distributed-tracing configuration that
// seeds the guided tracing editor. It carries no secrets: the endpoint is a
// collector address, not a credential. Values reflect the effective config
// after defaults (exporter, service name, and full sampling) are applied.
type TracingProjection struct {
	Enabled     bool    `json:"enabled"`
	Exporter    string  `json:"exporter,omitempty"`
	Endpoint    string  `json:"endpoint,omitempty"`
	SampleRatio float64 `json:"sample_ratio,omitempty"`
	ServiceName string  `json:"service_name,omitempty"`
	Insecure    bool    `json:"insecure,omitempty"`
}

// CertRiskProjection surfaces certificate health for the Overview summary card.
// When there are no TLS server blocks it is omitted so the card stays hidden.
type CertRiskProjection struct {
	Count        int    `json:"count"`
	ExpiringSoon int    `json:"expiring_soon"`
	Expired      int    `json:"expired"`
	Errors       int    `json:"errors"`
	Details      string `json:"details,omitempty"`
}

// RuntimeOverview is the top-level dashboard summary.
type RuntimeOverview struct {
	Product         string                     `json:"product"`
	Version         string                     `json:"version"`
	BootID          string                     `json:"boot_id,omitempty"`
	Status          []FeatureStatus            `json:"status"` // existing 22-row backbone
	Stats           interface{}                `json:"stats,omitempty"`
	Inspection      *adminapi.InspectionStatus `json:"inspection,omitempty"`
	InspectionError string                     `json:"inspection_error,omitempty"`
	// TrafficSources is the bounded top-N projection of request hosts/origins/
	// referers for the Console Overview Traffic Sources panel (Milestone 1.4).
	TrafficSources interface{} `json:"traffic_sources,omitempty"`
	// StreamStatus is the most recent L4 stream-proxy reload outcome: "ok",
	// "failed: <reason>", or empty when no stream is configured. Because stream
	// listeners reload asynchronously after the HTTP swap, the console surfaces
	// the outcome here (polled) rather than in the apply response.
	StreamStatus string `json:"stream_status,omitempty"`
	// AuditSink reports durable audit-trail health (P3-08). It is present only
	// when a durable audit sink is configured, so an operator can see at a glance
	// whether the compliance trail is actually being persisted; a degraded sink
	// (open or write failure) is surfaced here rather than silently dropped.
	AuditSink *AuditSinkStatus `json:"audit_sink,omitempty"`
	// AdminHealth reports admin subsystem degradation (F-05). It is present only
	// when the admin subsystem is unhealthy, so the console can show a top-level
	// degraded banner. A healthy admin subsystem omits the field entirely.
	AdminHealth  *AdminHealthStatus  `json:"admin_health,omitempty"`
	AdminRuntime *AdminRuntimeStatus `json:"admin_runtime,omitempty"`
	// CertRisk surfaces real certificate health (counts, expiry, errors) so the
	// Overview "Certificates" card is truthful rather than just reporting TLS
	// configuration presence. Omitted when no TLS server blocks are configured.
	CertRisk *CertRiskProjection `json:"cert_risk,omitempty"`
	// PendingRestart lists the names of startup-bound subsystems that have
	// changed on disk since the running process was built. Each entry is a
	// short lowercase subsystem name ("cache", "egress", "admin", "metrics").
	// Absent when no restart is needed. The Console surfaces this as a
	// persistent banner so operators know the saved config is not fully live.
	// Deprecated: prefer PendingRestartStatus for the structured object.
	PendingRestart []string `json:"pending_restart,omitempty"`
	// PendingRestartStatus is the structured managed planned-restart state.
	// Present when a managed staged restart is pending; nil when none exists or
	// when only an external (unmanaged) disk/runtime difference is detected.
	// The Console uses this to drive the banner, discard action, and version
	// display. PendingRestart (the subsystem list) remains for one compat release.
	PendingRestartStatus *PendingRestartStatus `json:"pending_restart_status,omitempty"`
	// LastReload is the correlated result of the most recent hot reload attempt.
	// Nil when no reload has run since startup. The Console uses it to show the
	// outcome of the last apply without requiring a separate fetch.
	LastReload *server.ReloadResult `json:"last_reload,omitempty"`
	// LastManagedApply is the terminal outcome of the most recent managed
	// apply, including async restoration state (H-05). It is nil until an
	// apply finalizes. It supplements LastReload for the saved_not_live path
	// where the terminal state is only known after the async finalizer completes.
	LastManagedApply *ManagedApplyOutcome `json:"last_managed_apply,omitempty"`
	// ManagedApplyFinalization is the ADVISORY, non-readiness finalization-health
	// state of the most recent managed apply (WS02 §3.9). It is present once a
	// managed apply has finalized: Healthy=true after a clean terminal
	// finalization, or Healthy=false with the apply ID and a bounded detail after
	// a finalization panic, a terminal-ledger completion failure, or a
	// configuration-history snapshot/metadata failure. It NEVER gates readiness —
	// the Console renders it as an advisory finalization banner distinct from the
	// reload outcome and from AdminHealth. Nil until the first apply finalizes.
	ManagedApplyFinalization *ManagedApplyAdvisory `json:"managed_apply_finalization,omitempty"`
	// Authority reports the process's configuration-authority mode, source,
	// and current managed/file-owned state (ADR 0019 §9/§10/§16). The Console
	// banner and every read-only status surface render from this field; write
	// controls are hidden client-side as a convenience, but the server is what
	// enforces it (§15).
	Authority *ConfigAuthorityStatus `json:"authority,omitempty"`
}
