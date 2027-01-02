// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"

	"jul/internal/rbac"
)

// Existing grants that allow the complete traffic configuration projection.
// cache:inspect alone receives only an inspection-view marker, never these
// broader configuration fields.
var trafficControlsProjectionPermissions = []rbac.Permission{
	rbac.StatusRead, rbac.ConfigRead, rbac.ConfigWrite, rbac.ConfigApply, rbac.CachePurge,
}

// RouteSpec declares the authorization metadata for a single admin route.
// Every non-public route MUST declare permissions for every method it accepts
// so the guard test can assert completeness — there is no implicit default.
type RouteSpec struct {
	// Pattern is the mux path pattern registered with http.ServeMux.
	Pattern string
	// Methods is the set of HTTP methods this route accepts. Used by the guard
	// test to assert that the handler only accepts declared methods.
	Methods []string
	// Permissions maps each accepted method to the rbac.Permission required to
	// invoke it. A nil map is treated as a single Permission applied to every
	// method, preserving compatibility while the catalog is migrated.
	//
	// Exactly one of Permission, Permissions, AnyPermissions, or Public must be
	// set, and every method in Methods must have a corresponding entry in
	// Permissions.
	Permissions map[string]rbac.Permission
	// Permission is the legacy single permission applied to all Methods when
	// Permissions is nil. New entries should use Permissions.
	Permission rbac.Permission
	// AnyPermissions grants access to the route when the authenticated
	// principal holds ANY one of the listed permissions (logical OR). It is
	// used where a more-privileged capability implies a less-privileged read:
	// e.g. a principal that can apply configuration may retrieve the
	// secret-free result of its own class of operation without also being
	// granted status:read (AC-02). Authentication still happens exactly once;
	// only authorization loops over the allowed permissions.
	AnyPermissions []rbac.Permission
	// RequiresConfigRaw additionally requires config:raw after the ordinary
	// action permission has authenticated the request. Full comparison results
	// contain hidden-value equality and raw canonical versions; value masking
	// alone cannot make those results safe for a write-only caller (#645).
	RequiresConfigRaw bool
	// Public, when true, skips authentication entirely. Only use this for
	// truly public endpoints (health, readiness, and console static shell).
	Public bool
	// Authenticated, when true, requires any valid credential but no specific
	// permission. It is used by endpoints that only expose the caller's own
	// server-derived identity (e.g. /api/admin/me), where authentication is the
	// authorization: every authenticated principal may read who it is. It is
	// mutually exclusive with Permission/Permissions/AnyPermissions/Public.
	Authenticated bool
	// Stability classifies the route for external-contract purposes
	// (ADR 0019 §24). The zero value is StabilityInternal, so a route added
	// without thinking about it is never external by accident. An internal
	// route must additionally record *why* it is internal, in the inventory in
	// route_classification.go, which the guard test holds to exact-set
	// equality with the internal routes in this catalog.
	Stability RouteStability
	// Operations carries the per-method external metadata the OpenAPI
	// generator cannot infer. It is required for every method of an external
	// route and must be absent on an internal one.
	Operations   map[string]ExternalOperation
	LimitClasses map[string]limitKind
	// Sunset is the RFC 3339 date after which a StabilityDeprecated route may
	// be removed. It is required on a deprecated route and empty otherwise.
	Sunset string
	// Handler returns the http.Handler for this route bound to the server.
	Handler func(*Server) http.Handler
}

// Catalog is the authoritative route table. Every admin endpoint MUST appear
// here exactly once. The guard test derives the mux from this table and fails
// if any entry is incomplete or inconsistent.
//
// Ordering: public → unauthenticated-safe → read-only → write → mutating.
var Catalog = []RouteSpec{
	// OIDC protocol endpoints must be reachable before login. Each handler
	// enforces its own exact method, browser binding and CSRF contract. Logout
	// is also usable to clear an expired session, without granting API access.
	{Pattern: "/auth/oidc/status", Methods: []string{http.MethodGet}, Public: true, Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleOIDCStatus) }},
	{Pattern: "/auth/oidc/login", Methods: []string{http.MethodPost}, Public: true, Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleOIDCLogin) }},
	{Pattern: "/auth/oidc/callback", Methods: []string{http.MethodGet}, Public: true, Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleOIDCCallback) }},
	{Pattern: "/auth/oidc/logout", Methods: []string{http.MethodPost}, Public: true, Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleOIDCLogout) }},
	// ── Public (no authentication required) ──────────────────────────────────
	// /healthz and /readyz keep their current unversioned paths and are
	// declared external there: moving a liveness probe under /api/v1 would
	// break every deployment for no benefit, and their contracts are already
	// released. They are the *only* StabilityPublic routes, which this contract
	// defines as requiring no authentication (ADR 0019 §24a).
	{
		Pattern:   "/healthz",
		Methods:   []string{http.MethodGet},
		Public:    true,
		Stability: StabilityPublic,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getHealthz",
				Summary:  "Liveness probe. Unauthenticated, and never affected by control-plane conditions such as configuration drift.",
				Response: "HealthResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleHealthz) },
	},
	{
		Pattern:   "/readyz",
		Methods:   []string{http.MethodGet},
		Public:    true,
		Stability: StabilityPublic,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getReadyz",
				Summary:  "Readiness probe. Unauthenticated, and never affected by control-plane conditions such as configuration drift.",
				Response: "HealthResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleReadyz) },
	},
	// Console v2 SPA shell + hashed assets. The browser must load the app
	// before it can prompt for a token, so the root and static sub-paths are
	// public. Actual API calls then require auth.
	{
		Pattern: "/",
		Methods: []string{http.MethodGet, http.MethodHead},
		Public:  true,
		Handler: func(s *Server) http.Handler { return s.handleConsoleOrRoot() },
	},

	// ── Supported external API (/api/v1) ─────────────────────────────────────
	// The versioned external contract (ADR 0019 §24). These are the only
	// configuration routes covered by the compatibility policy; every
	// unversioned /api/… route below is internal to the Console.
	{
		Pattern:    "/api/v1/status",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getStatus",
				Summary: "Control-plane state: serving and persisted versions, configuration authority and its origin, " +
					"drift, any staged restart, the last managed transaction, and the boot identity that delimits the terminal ledger.",
				Response: "StatusResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Status) },
	},
	{
		Pattern:    "/api/v1/capabilities",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getCapabilities",
				Summary: "What this build serves: API version, configuration schema version, compiled feature flags, " +
					"the external operations available, and the ledger bounds a polling client must respect.",
				Response: "CapabilitiesResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Capabilities) },
	},
	{
		Pattern:    "/api/v1/config",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getConfig",
				Summary: "Configuration metadata: serving and persisted versions, authority, drift and any staged restart. " +
					"Returns no configuration bytes.",
				Response: "ConfigResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Config) },
	},
	{
		Pattern: "/api/v1/config/pending-restart",
		Methods: []string{http.MethodGet},
		AnyPermissions: []rbac.Permission{
			rbac.ConfigRead,
			rbac.ConfigWrite,
			rbac.ConfigApply,
		},
		Stability: StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getPendingRestart",
				Summary:  "The staged planned restart, if any: which subsystems require it, the staged version, and whether it can be discarded.",
				Response: "PendingRestartResponse",
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1PendingRestart) },
	},
	{
		Pattern: "/api/v1/config/applies/{apply_id}",
		Methods: []string{http.MethodGet},
		AnyPermissions: []rbac.Permission{
			rbac.StatusRead,
			rbac.ConfigApply,
			rbac.HistoryRollback,
		},
		Stability: StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getApplyResult",
				Summary: "The exact outcome of one managed transaction. Answers 202 while pending or finalizing and 200 once terminal; " +
					"branch on `terminal`, never on the status code alone.",
				Response: "ApplyResultResponse",
				Errors:   []string{"not_found"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1ApplyGet) },
	},
	{
		Pattern:    "/api/v1/config/history",
		Methods:    []string{http.MethodGet},
		Permission: rbac.HistoryRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "listConfigHistory",
				Summary: "Configuration history as safe metadata, newest first. Paginated with limit and cursor; returns no snapshot bodies. " +
					"The only v1 collection that paginates, because it is the only unbounded one.",
				Response: "HistoryListResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1HistoryList) },
	},
	{
		Pattern:    "/api/v1/routes",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "listRoutes",
				Summary: "Every route in declaration order, each carrying its durable route_id when it has one and the " +
					"revision-scoped selector always, with the base_version those selectors are scoped to.",
				Response: "RoutesResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Routes) },
	},
	{
		Pattern:    "/api/v1/routes/{route_id}",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getRoute",
				Summary: "One route, resolved from its durable id alone. A route without a route_id is collection-only " +
					"and is not addressable here.",
				Response: "RouteResponse",
				Errors:   []string{"not_found", "storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Route) },
	},
	{
		Pattern:    "/api/v1/upstreams",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "listUpstreams",
				Summary:  "Every upstream pool in configuration order, with each backend's configured weight and live eligibility state.",
				Response: "UpstreamsResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Upstreams) },
	},
	{
		Pattern:    "/api/v1/upstreams/{name}",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getUpstream",
				Summary:  "One upstream pool, addressed by its natural key.",
				Response: "UpstreamResponse",
				Errors:   []string{"not_found", "storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Upstream) },
	},
	{
		Pattern:     "/api/v1/upstreams/{name}/member-drain",
		Methods:     []string{http.MethodGet, http.MethodPost},
		Permissions: map[string]rbac.Permission{http.MethodGet: rbac.StatusRead, http.MethodPost: rbac.ConfigApply},
		Stability:   StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet:  {ID: "getMemberDrain", Summary: "Process-local drain evidence for an already withdrawn static HTTP member.", Parameters: []ExternalParameter{{Name: "address", In: "query", Type: "string", Required: true, Description: "Configured member address."}}, Response: "MemberDrainStatus", Errors: []string{"invalid_request", "not_found", "stale_evidence", "not_implemented"}},
			http.MethodPost: {ID: "operateMemberDrain", Summary: "Start a bounded observation or explicitly confirmed force operation, or cancel an unexpired operation. Force additionally requires upstream:force-drain and authenticated access.", RequestBody: "MemberDrainRequest", MaxBodyBytes: v1BodyLimit, RequestContentTypes: []string{"application/json"}, Response: "MemberDrainStatus", Errors: []string{"invalid_request", "not_found", "stale_evidence", "forbidden", "unauthenticated", "not_implemented"}},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1MemberDrain) },
	},
	{
		Pattern:    "/api/v1/listeners",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "listListeners",
				Summary:  "Every bound address in declaration order, with the server blocks and names it serves and whether a trusted-proxy policy was written for it.",
				Response: "ListenersResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Listeners) },
	},
	{
		Pattern:    "/api/v1/listeners/{addr}/client_address",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getListenerClientAddress",
				Summary:  "One listener's effective trusted-proxy policy: the rules deciding which client address a request is attributed to.",
				Response: "ClientAddressResponse",
				Errors:   []string{"not_found", "storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1ClientAddress) },
	},
	{
		Pattern:    "/api/v1/streams",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "listStreams",
				Summary:  "Every declared L4 stream in declaration order, with whether this build compiled the stream proxy that serves them.",
				Response: "StreamsResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1Streams) },
	},
	{
		Pattern:    "/api/v1/waf/events",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "listWAFEvents",
				Summary: "Bounded, secret-safe WAF transaction outcome records from the in-memory investigation buffer, " +
					"filtered by event_id, outcome, rule_id, route_id, path, or correlation hints.",
				Parameters: v1WAFEventParameters(),
				Response:   "WAFEventsResponse",
				Errors:     []string{"invalid_request"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1WAFEvents) },
	},
	{
		Pattern:    "/api/v1/security/posture",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "getSecurityPosture",
				Summary: "Actionable 7-area gateway security posture review (admin, trust, waf, cache, certificates, intent, maintenance) " +
					"with explicit epistemic state and remediation guidance.",
				Response: "SecurityPostureResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1SecurityPosture) },
	},
	{
		Pattern:    "/api/v1/config/export",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "exportConfig",
				Summary: "The whole configuration source as a redacted structured projection, captured at one revision. " +
					"It is the saved configuration or configuration source named by provenance, not the serving generation. " +
					"Exact bytes are never returned: raw export is local-only in v1.",
				Response: "ConfigExportResponse",
				Errors:   []string{"storage_unavailable"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1ConfigExport) },
	},
	{
		Pattern:           "/api/v1/config/history/{id}/diff",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodGet},
		Permission:        rbac.HistoryRollback,
		Stability:         StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID: "diffHistoryRevision",
				Summary: "What rolling back to a stored revision would change, against the persisted configuration, " +
					"with the base_version to bind the rollback to what was reviewed. A diagnosis-bound review also fences the managed authority and serving target.",
				Parameters: []ExternalParameter{
					v1CacheCutoverParameter(),
					{Name: "diagnosis_serving_version", In: "query", Type: "string", Description: "Serving version from the originating managed disk diagnosis."},
					{Name: "diagnosis_boot_id", In: "query", Type: "string", Description: "Boot ID from the originating managed disk diagnosis."},
					{Name: "diagnosis_generation", In: "query", Type: "integer", Description: "Serving generation from the originating managed disk diagnosis."},
					{Name: "diagnosis_authority", In: "query", Type: "string", Description: "Must be managed for a diagnosis-bound rollback review."},
					{Name: "diagnosis_base_version", In: "query", Type: "string", Description: "Reviewed base version for a revalidation request."},
				},
				Response: "HistoryDiffResponse",
				Errors:   []string{"invalid_request", "not_found", "internal_error", "storage_unavailable", "stale_evidence"},
			},
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleV1HistoryDiff) },
	},

	// ── Identity (authenticated, any credential) ─────────────────────────────
	// Returns the caller's own server-derived identity so the Console can
	// display the current principal/role and gate controls proactively. It
	// requires authentication but no specific permission, so even a
	// least-privileged principal can discover who it is.
	{
		Pattern:       "/api/admin/me",
		Methods:       []string{http.MethodGet},
		Authenticated: true,
		Handler:       func(s *Server) http.Handler { return http.HandlerFunc(s.handleIdentity) },
	},

	// ── Observability (metrics:read) ──────────────────────────────────────────
	// /metrics keeps its unversioned path for the same reason the probes do — a
	// scrape target that moves breaks every deployment — but it is external
	// *authenticated*, not public: it requires metrics:read, so classifying it
	// public would publish a contract the server does not implement and imply an
	// unauthenticated scrape endpoint that does not exist (ADR 0019 §24a).
	//
	// Because it consumes an admin credential it is inside §28.1's transport
	// gate: scraping it over cleartext on a non-loopback address is refused.
	{
		Pattern:    "/metrics",
		Methods:    []string{http.MethodGet},
		Permission: rbac.MetricsRead,
		Stability:  StabilityExternal,
		Operations: map[string]ExternalOperation{
			http.MethodGet: {
				ID:       "getMetrics",
				Summary:  "Prometheus exposition. Requires metrics:read, and therefore requires loopback or TLS.",
				Response: "PrometheusExposition",
			},
		},
		Handler: func(s *Server) http.Handler { return s.handleMetrics() },
	},
	{
		Pattern:    "/api/stats",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleStats) },
	},
	{
		Pattern:    "/api/status",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleStatus) },
	},
	{
		Pattern:    "/api/runtime/overview",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleRuntimeOverview) },
	},
	{
		Pattern:    "/api/routes",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleRoutes) },
	},
	{
		Pattern:    "/api/sharing",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleSharingView) },
	},
	{
		Pattern:    "/api/sharing/value",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleSharingValue) },
	},
	{
		Pattern:    "/api/sharing/postcondition/evaluate",
		Methods:    []string{http.MethodPost},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleSharingPostconditionEvaluate) },
	},
	{
		Pattern:    "/api/apps",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleApps) },
	},
	{
		Pattern:    "/api/upstreams",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleUpstreams) },
	},
	{
		Pattern:    "/api/upstreams/{name}/resilience",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleUpstreamResilience) },
	},
	{
		Pattern:    "/api/certs",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleCerts) },
	},
	{
		Pattern:    "/api/tls",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleTLS) },
	},
	{
		Pattern:    "/api/security",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleSecurity) },
	},
	{
		Pattern:        "/api/security/waf/evaluate",
		Methods:        []string{http.MethodPost},
		AnyPermissions: []rbac.Permission{rbac.ConfigWrite, rbac.ConfigApply},
		Handler:        func(s *Server) http.Handler { return http.HandlerFunc(s.handleWAFEvaluate) },
	},
	{
		Pattern:        "/api/traffic-controls",
		Methods:        []string{http.MethodGet},
		AnyPermissions: append(append([]rbac.Permission{}, trafficControlsProjectionPermissions...), rbac.CacheInspect),
		Handler:        func(s *Server) http.Handler { return http.HandlerFunc(s.handleTrafficControls) },
	},
	{
		Pattern:    "/api/plugins",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handlePlugins) },
	},
	{
		Pattern:    "/api/streams",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleStreams) },
	},
	{
		Pattern:    "/api/mtls",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleMTLS) },
	},
	{
		Pattern:    "/api/search",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleSearch) },
	},
	{
		Pattern:    "/api/events",
		Methods:    []string{http.MethodGet},
		Permission: rbac.StatusRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleEvents) },
	},

	// ── Config read (config:read / config:raw) ───────────────────────────────
	// /api/config returns the raw TOML body plus metadata; the raw body may
	// contain literal secrets, so the entire endpoint requires config:raw.
	// Secret-free structured projections are available through /api/routes,
	// /api/apps, /api/security, etc. under status:read/config:read.
	{
		Pattern:    "/api/config",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRaw,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigGet) },
	},
	{
		Pattern: "/api/config/raw",
		Methods: []string{http.MethodPost, http.MethodPut},
		Permissions: map[string]rbac.Permission{
			http.MethodPost: rbac.ConfigApply,
			http.MethodPut:  rbac.ConfigApply,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigRaw) },
	},
	{
		Pattern: "/api/config/settings",
		Methods: []string{http.MethodGet, http.MethodPost, http.MethodPut},
		Permissions: map[string]rbac.Permission{
			http.MethodGet:  rbac.ConfigRead,
			http.MethodPost: rbac.ConfigApply,
			http.MethodPut:  rbac.ConfigApply,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigSettings) },
	},
	{
		Pattern: "/api/config/pending-restart",
		Methods: []string{http.MethodGet},
		AnyPermissions: []rbac.Permission{
			rbac.ConfigRead,
			rbac.ConfigWrite,
			rbac.ConfigApply,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handlePendingRestart) },
	},
	// Explicit drift/status refresh (ADR 0019 §12's fourth event-driven
	// trigger). Read-only with respect to the configuration file — it never
	// writes it — but POST because it performs an action (a fresh assessment)
	// rather than returning cached state, unlike GET /api/config/pending-restart.
	{
		Pattern: "/api/config/authority/refresh",
		Methods: []string{http.MethodPost},
		AnyPermissions: []rbac.Permission{
			rbac.ConfigRead,
			rbac.ConfigWrite,
			rbac.ConfigApply,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleRefreshAuthorityDrift) },
	},
	// Exact-ID managed apply lookup (AC-02). Retrieves the terminal (or
	// pending) result of a managed apply transaction by its rl_N id. The
	// secret-free public view is authorized for EITHER status:read OR
	// config:apply OR history:rollback: a principal privileged enough to mutate
	// configuration is more privileged than one that can read the secret-free
	// transaction result, so a custom config:apply automation role can poll the
	// outcome of its own apply without also holding status:read. A rollback-only
	// custom role is likewise admitted here so it can retrieve the result of the
	// rollback it just submitted (N-01); the handler restricts such a principal
	// to its own rollback records. Actor and source IP remain available only
	// through the audit API.
	{
		Pattern: "/api/config/applies/{id}",
		Methods: []string{http.MethodGet},
		AnyPermissions: []rbac.Permission{
			rbac.StatusRead,
			rbac.ConfigApply,
			rbac.HistoryRollback,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleManagedApplyGet) },
	},
	{
		Pattern: "/api/config/history",
		Methods: []string{http.MethodGet, http.MethodPost},
		Permissions: map[string]rbac.Permission{
			http.MethodGet:  rbac.HistoryRead,
			http.MethodPost: rbac.AdminManage,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigHistory) },
	},
	{
		Pattern: "/api/config/history/{id}",
		Methods: []string{http.MethodGet},
		Permissions: map[string]rbac.Permission{
			http.MethodGet: rbac.HistoryReadRaw,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigHistoryGet) },
	},
	// Snapshot rollback preview (history:rollback). Reads the snapshot
	// server-side and diffs it against the running config, so a least-privilege
	// rollback-only role can preview what a rollback would change without
	// holding config:write and without POSTing arbitrary candidate TOML to the
	// generic /api/config/diff endpoint (N-02).
	{
		Pattern:           "/api/config/history/{id}/diff",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodGet},
		Permission:        rbac.HistoryRollback,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigHistoryDiff) },
	},

	// ── Config write/preview (config:write) ───────────────────────────────────
	{
		Pattern:      "/api/config/validate",
		Methods:      []string{http.MethodPost},
		Permission:   rbac.ConfigWrite,
		LimitClasses: map[string]limitKind{http.MethodPost: limitApply},
		Handler:      func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigValidate) },
	},
	{
		Pattern:           "/api/config/preview",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodPost},
		Permission:        rbac.ConfigRaw,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigPreview) },
	},
	{
		Pattern:           "/api/config/diff",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodPost},
		Permission:        rbac.ConfigWrite,
		LimitClasses:      map[string]limitKind{http.MethodPost: limitApply},
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigDiff) },
	},
	{
		Pattern:           "/api/config/patch",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodPost},
		Permission:        rbac.ConfigWrite,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigPatch) },
	},
	{
		Pattern:           "/api/config/patch/preview",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodPost},
		Permission:        rbac.ConfigWrite,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigPatchPreview) },
	},
	{
		Pattern:           "/api/config/patch/candidate",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodPost},
		Permission:        rbac.ConfigRaw,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigPatchCandidate) },
	},
	{
		Pattern:    "/api/routes/test",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigWrite,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleRouteTest) },
	},
	{
		Pattern:    "/api/wizard",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigWrite,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleWizard) },
	},
	{
		Pattern:    "/api/wizard/generate",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigWrite,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleWizardGenerate) },
	},
	{
		Pattern:    "/api/transcode/descriptor-upload",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigWrite,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleTranscodeDescriptorUpload) },
	},

	// ── Config apply / stage (config:apply) ──────────────────────────────────
	{
		Pattern:    "/api/config/apply",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigApply,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigApply) },
	},
	{
		Pattern:    "/api/config/patch/apply",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigApply,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigPatchApply) },
	},
	// The trusted-proxy policy is listener scoped and privilege-escalation
	// adjacent, so it is written through its own route with its own permission
	// (config:trust) rather than through the general patch surface. Reading it
	// back needs only config:read.
	{
		Pattern:    "/api/listeners",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ConfigRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleListenersList) },
	},
	{
		Pattern: "/api/listeners/{addr}/client_address",
		Methods: []string{http.MethodGet, http.MethodPatch},
		Permissions: map[string]rbac.Permission{
			http.MethodGet:   rbac.ConfigRead,
			http.MethodPatch: rbac.ConfigTrust,
		},
		Handler: func(s *Server) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					s.handleListenerClientAddressRead(w, r)
					return
				}
				s.handleListenerClientAddress(w, r)
			})
		},
	},
	{
		Pattern:    "/api/config/pending-restart/discard",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigApply,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleDiscardPendingRestart) },
	},

	// ── Adopt-external (config:adopt) ─────────────────────────────────────────
	// A distinct permission from config:apply: accepting bytes Jul did not
	// produce is a different trust decision from applying a reviewed
	// candidate (ADR 0019 §14). Preview is side-effect-free but still
	// requires the same permission — it renders content of a file Jul has
	// not yet validated or taken responsibility for.
	{
		Pattern:           "/api/config/adopt-external/preview",
		RequiresConfigRaw: true,
		Methods:           []string{http.MethodGet, http.MethodPost},
		Permission:        rbac.ConfigAdopt,
		Handler:           func(s *Server) http.Handler { return http.HandlerFunc(s.handleAdoptExternalPreview) },
	},
	{
		Pattern:    "/api/config/adopt-external",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ConfigAdopt,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleAdoptExternal) },
	},

	// ── History rollback (history:rollback) ───────────────────────────────────
	{
		Pattern:    "/api/history",
		Methods:    []string{http.MethodGet},
		Permission: rbac.HistoryRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleHistoryList) },
	},
	{
		Pattern: "/api/history/get",
		Methods: []string{http.MethodGet, http.MethodPost},
		Permissions: map[string]rbac.Permission{
			// Both GET and POST retrieve the raw TOML body of a snapshot.
			http.MethodGet:  rbac.HistoryReadRaw,
			http.MethodPost: rbac.HistoryReadRaw,
		},
		Handler: func(s *Server) http.Handler { return http.HandlerFunc(s.handleHistoryGet) },
	},
	{
		Pattern:    "/api/history/rollback",
		Methods:    []string{http.MethodPost},
		Permission: rbac.HistoryRollback,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleHistoryRollback) },
	},
	{
		Pattern:    "/api/config/rollback",
		Methods:    []string{http.MethodPost},
		Permission: rbac.HistoryRollback,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleConfigRollback) },
	},

	// ── Plugins upload (plugins:upload) ───────────────────────────────────────
	{
		Pattern:    "/api/plugins/upload",
		Methods:    []string{http.MethodPost},
		Permission: rbac.PluginsUpload,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handlePluginUpload) },
	},

	// ── Observability read ────────────────────────────────────────────────────
	{
		Pattern:    "/api/observability/requests",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleRequestSamples) },
	},
	{
		Pattern:    "/api/observability/failing-routes",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleFailingRoutes) },
	},
	{
		Pattern:    "/api/observability/timeline",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleTimeline) },
	},
	{
		Pattern:    "/api/observability/upstream-history",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleUpstreamHistory) },
	},
	{
		Pattern:    "/api/observability/cert-history",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleCertHistory) },
	},
	{
		Pattern:    "/api/observability/logs",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleLogs) },
	},
	{
		Pattern:    "/api/observability/logs/stream",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleLogsStream) },
	},
	{
		Pattern:    "/api/admin/health",
		Methods:    []string{http.MethodGet},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleConsoleHealth) },
	},
	{
		Pattern:    "/api/admin/client-errors",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ObservabilityRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleClientError) },
	},

	// ── Audit (audit:read / audit:export) ────────────────────────────────────
	{
		Pattern:    "/api/audit",
		Methods:    []string{http.MethodGet},
		Permission: rbac.AuditRead,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleAudit) },
	},
	{
		Pattern:    "/api/audit/export",
		Methods:    []string{http.MethodGet, http.MethodPost},
		Permission: rbac.AuditExport,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleAuditExport) },
	},

	// ── Reload trigger (reload:trigger) ──────────────────────────────────────
	{
		Pattern:    "/reload",
		Methods:    []string{http.MethodPost},
		Permission: rbac.ReloadTrigger,
		Handler:    func(s *Server) http.Handler { return http.HandlerFunc(s.handleReload) },
	},

	// ── Admin manage (admin:manage) ───────────────────────────────────────────
	// Runtime profiling is restricted to admin:manage because profiles expose
	// sensitive heap/goroutine state. It can also be removed entirely via
	// `[admin] pprof = false`, for a deployment that wants the surface absent
	// regardless of credential compromise.
	{
		Pattern:    "/debug/pprof/",
		Methods:    []string{http.MethodGet},
		Permission: rbac.AdminManage,
		Handler: func(s *Server) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !pprofEnabled(s.requestAdminSnapshot(r).cfg) {
					http.NotFound(w, r)
					return
				}
				http.DefaultServeMux.ServeHTTP(w, r)
			})
		},
	},
}
