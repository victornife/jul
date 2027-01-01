// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package lifecycle

import "sort"

// This file is the machine authority for configuration lifecycle behavior.
//
// Every leaf of the public TOML schema (config.SchemaLeaves) appears here
// exactly once. Adding a schema field without a matching entry fails
// TestRegistryCoversEverySchemaLeaf; adding an entry for a path the schema does
// not expose fails TestRegistryPathsExistInSchema. Regenerate the human and
// machine mirrors with `make lifecycle-generate` after any change here.
//
// Classification records behavior that the current source already exhibits. A
// field is never promoted to hot_reload in anticipation of work that has not
// landed: the response cache, static certificate material, access-log sinks and
// tracing stay restart-bound until their prepared-resource issues merge.

//go:generate go run ./lifecyclegen -out ../../docs

// Subsystem identifiers. The set is closed: TestSubsystemsAreDocumented fails
// for an entry whose subsystem has no description.
const (
	SubAccessControl   Subsystem = "access_control"
	SubAccessLog       Subsystem = "access_log"
	SubAdmission       Subsystem = "admission"
	SubAgentTraffic    Subsystem = "agent_traffic"
	SubACME            Subsystem = "acme"
	SubAdmin           Subsystem = "admin"
	SubAuth            Subsystem = "auth"
	SubBackendTLS      Subsystem = "backend_tls"
	SubCache           Subsystem = "cache"
	SubClientAddress   Subsystem = "client_address"
	SubCompression     Subsystem = "compression"
	SubConfigAuthority Subsystem = "config_authority"
	SubCORS            Subsystem = "cors"
	SubDiscovery       Subsystem = "discovery"
	SubDownloadPacing  Subsystem = "download_pacing"
	SubUploadPacing    Subsystem = "upload_pacing"
	SubEgress          Subsystem = "egress"
	SubErrorLog        Subsystem = "error_log"
	SubErrorPages      Subsystem = "error_pages"
	SubFastCGI         Subsystem = "fastcgi"
	SubGRPC            Subsystem = "grpc"
	SubGRPCTranscode   Subsystem = "grpc_transcode"
	SubH2C             Subsystem = "h2c"
	SubHeaders         Subsystem = "headers"
	SubHealthCheck     Subsystem = "health_check"
	SubHTTP3           Subsystem = "http3"
	SubInspection      Subsystem = "inspection"
	SubListener        Subsystem = "listener"
	SubListenerLimits  Subsystem = "listener_limits"
	SubListenerTimes   Subsystem = "listener_timeouts"
	SubLogFormat       Subsystem = "log_format"
	SubLogLevel        Subsystem = "log_level"
	SubMetrics         Subsystem = "metrics"
	SubMTLS            Subsystem = "mtls"
	SubPlugins         Subsystem = "plugins"
	SubProxyPass       Subsystem = "proxy_pass"
	SubProxyRetries    Subsystem = "proxy_retries"
	SubProxyTimeouts   Subsystem = "proxy_timeouts"
	SubQuota           Subsystem = "quota"
	SubRateLimit       Subsystem = "rate_limit"
	SubRBAC            Subsystem = "rbac"
	SubRedact          Subsystem = "redact"
	SubRedirect        Subsystem = "redirect"
	SubReloadTimeout   Subsystem = "reload_timeout"
	SubResilience      Subsystem = "resilience"
	SubReturn          Subsystem = "return"
	SubRewrites        Subsystem = "rewrites"
	SubRoot            Subsystem = "root"
	SubRouting         Subsystem = "routing"
	SubServerIdentity  Subsystem = "server_identity"
	SubServerLimits    Subsystem = "server_limits"
	SubServerNames     Subsystem = "server_names"
	SubServerRedirect  Subsystem = "server_redirect"
	SubShutdown        Subsystem = "shutdown_timeout"
	SubStaticFiles     Subsystem = "static_files"
	SubStream          Subsystem = "stream"
	SubTLS             Subsystem = "tls"
	SubTracing         Subsystem = "tracing"
	SubTryFiles        Subsystem = "try_files"
	SubUpstream        Subsystem = "upstream"
	SubUWSGI           Subsystem = "uwsgi"
	SubWAF             Subsystem = "waf"
	SubWorkerThreads   Subsystem = "worker_threads"
)

// subsystemDescriptions is the closed set of subsystems with the operator-facing
// sentence rendered into the generated reference.
var subsystemDescriptions = map[Subsystem]string{
	SubAccessControl:   "Per-location allow/deny gates evaluated by the handler tree.",
	SubAccessLog:       "Access-record emission and its sinks.",
	SubAgentTraffic:    "Browser-agent verification, classification and policy",
	SubAdmission:       "Pre-authentication request-attempt budgets and class-isolated in-flight capacity.",
	SubACME:            "Automatic certificate management (ACME) for a TLS listener.",
	SubAdmin:           "The admin/observability listener and its startup-owned resources.",
	SubAuth:            "Per-location credential checks (CIDR, Basic, JWT, forward-auth).",
	SubBackendTLS:      "Outbound TLS trust for backend connections: roots, client certificate, verified name and peer identities.",
	SubCache:           "The two-tier response cache backend.",
	SubClientAddress:   "The per-listener trusted-proxy policy that derives the canonical client address.",
	SubCompression:     "Negotiated response compression.",
	SubConfigAuthority: "Which subsystem owns configuration persistence, history and drift: managed or file_owned.",
	SubCORS:            "Per-location Cross-Origin Resource Sharing policy and the preflight terminator it turns on.",
	SubDiscovery:       "Dynamic backend discovery for an upstream pool.",
	SubDownloadPacing:  "Process-wide HTTP response-body pacing configuration.",
	SubUploadPacing:    "Process-wide HTTP request-body pacing configuration.",
	SubEgress:          "The outbound-destination allow-list applied to auxiliary fetches.",
	SubErrorLog:        "Legacy error-log destinations kept for v1 compatibility.",
	SubErrorPages:      "Per-server custom error documents.",
	SubFastCGI:         "FastCGI upstream dispatch.",
	SubGRPC:            "Native gRPC / HTTP-2 passthrough proxying.",
	SubGRPCTranscode:   "gRPC-JSON transcoding for a location.",
	SubH2C:             "Cleartext HTTP/2 on a plaintext listener.",
	SubHeaders:         "Headers added to the upstream request, and response-header add/set/remove operations.",
	SubHealthCheck:     "Active health probing for an upstream pool.",
	SubHTTP3:           "The HTTP/3 (QUIC) listener and its Alt-Svc advertisement.",
	SubInspection:      "Process-wide inspection-governor limits and accounting, including Jul-owned Coraza temporary-file storage.",
	SubListener:        "The listen address a socket binds to.",
	SubListenerLimits:  "Byte limits fixed when a listener binds.",
	SubListenerTimes:   "Timeouts fixed when a listener binds.",
	SubLogFormat:       "The process log encoding chosen when the logger is built.",
	SubLogLevel:        "The process log level.",
	SubMetrics:         "The Prometheus registry and its label configuration.",
	SubMTLS:            "Mutual-TLS client-certificate verification.",
	SubPlugins:         "WASM plugin definitions and the chains that reference them.",
	SubProxyPass:       "The reverse-proxy target of a location.",
	SubProxyRetries:    "Retry budget for idempotent proxied requests.",
	SubProxyTimeouts:   "Per-location proxy dial and I/O timeouts.",
	SubQuota:           "Process-local application request budgets, class allocation, and caller accounting.",
	SubRateLimit:       "Request rate limiting and the per-listener connection cap.",
	SubRBAC:            "Admin role-based access control policy.",
	SubRedact:          "Secret redaction applied to logs.",
	SubRedirect:        "Location redirect targets.",
	SubReloadTimeout:   "The threshold that reports a slow reload.",
	SubResilience:      "Admission and overload control for an upstream pool: concurrency limits, the pending queue and its timeout.",
	SubReturn:          "Bare status returns for a location.",
	SubRewrites:        "Regex rewrite rules applied before dispatch.",
	SubRoot:            "Static-file document roots.",
	SubRouting:         "Location match selection.",
	SubServerIdentity:  "Labels that identify a server block in projections.",
	SubServerLimits:    "Per-request body limits read by the handler tree.",
	SubServerNames:     "Virtual-host names used for routing and TLS certificate selection.",
	SubServerRedirect:  "Server-level HTTPS redirection.",
	SubShutdown:        "The graceful-shutdown drain budget.",
	SubStaticFiles:     "Static-file serving behavior.",
	SubStream:          "L4 (TCP/UDP) stream-proxy listeners and routes.",
	SubTLS:             "TLS termination material and parameters for a listener.",
	SubTracing:         "OpenTelemetry tracing export.",
	SubTryFiles:        "Static-file fallback chains.",
	SubUpstream:        "Backend pools and their balancing policy.",
	SubUWSGI:           "uWSGI upstream dispatch.",
	SubWAF:             "Web application firewall policy.",
	SubWorkerThreads:   "The GOMAXPROCS cap applied to the process.",
}

// SubsystemDescription returns the operator-facing description of a subsystem.
func SubsystemDescription(s Subsystem) (string, bool) {
	d, ok := subsystemDescriptions[s]
	return d, ok
}

// Reload-behavior sentences shared by whole groups of paths. Keeping them in
// named constants makes it obvious when two paths are classified for the same
// proven reason rather than by coincidence.
const (
	reasonHandlerRebuild        = "the handler tree is rebuilt from the effective config on each successful reload"
	reasonPluginRebuild         = "the plugin set is rebuilt and re-instantiated on each successful reload"
	reasonUpstreamStaged        = "the upstream registry stages and swaps pools on each successful reload"
	reasonWAFRebuild            = "the WAF policy is rebuilt on each successful reload"
	reasonRateLimitPolicy       = "the rate-limiter store accepts a new policy on each successful reload"
	reasonQuotaPolicy           = "the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work"
	reasonAdmissionPolicy       = "the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state"
	reasonStreamRoute           = "the stream listener swaps its route pointer atomically on each successful reload"
	reasonRBACSwap              = "the admin RBAC policy is rebuilt and atomically swapped after each successful reload"
	reasonAdminStartup          = "the admin listener and its resources are created once at startup"
	reasonCacheStartup          = "the response cache backend is created once at startup and retains its counters and LRU state across reloads"
	reasonCacheScalarPolicyHot  = "the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92)"
	reasonAccessLogHot          = "a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98)"
	reasonTracingStartup        = "the tracer provider and exporter are created once at startup"
	reasonTracingSampleRatioHot = "the stable ParentBased sampler delegates root decisions to an atomic ratio sampler updated at successful Publish; existing traces and parent decisions remain unchanged (#99)"
	reasonBindFrozen            = "the value is read once when the socket binds; an address kept across the reload keeps the value it bound with"
	reasonClientAddressRebuild  = "the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish"
	reasonBackendTLSPool        = "the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload"
	reasonBackendTLSRoute       = "the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload"
	reasonResiliencePolicy      = "the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight"
	reasonResilienceTransport   = "the bound is a property of the outbound transport, which is already rebuilt with the handler generation that owns it, so a changed value takes effect on the next successful reload; connections established under the previous bound follow that generation's drain boundary"
	reasonResilienceRetry       = "the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent"
	reasonResilienceRetryBudget = "the percentage is swapped into the live budget while its accumulated window is deliberately preserved: resetting the window on reload would hand out a fresh burst of retries, and a reload during an incident is the least appropriate moment to forgive the retry load that helped cause it"
	reasonResilienceCircuit     = "the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once"
)

// Registry is the authoritative disposition of every public configuration path,
// sorted by path so generated artifacts and review diffs stay stable.
var Registry = assemble(
	hotGroup(SubStaticFiles, reasonHandlerRebuild,
		"mime.default_type", "mime.types.*",
		"servers.*.mime.default_type", "servers.*.mime.types.*",
		"servers.*.locations.*.mime.default_type", "servers.*.locations.*.mime.types.*"),
	adminEntries(),
	restartGroup(SubAdmin, "the MCP listener and its identity mapping are installed at startup",
		"mcp.enabled", "mcp.listen", "mcp.resource", "mcp.issuer", "mcp.jwks_url",
		"mcp.cert", "mcp.key", "mcp.allowed_origins", "mcp.allow_diagnose", "mcp.subject_roles.*"),
	cacheEntries(),
	compressionEntries(),
	downloadPacingEntries(),
	uploadPacingEntries(),
	egressEntries(),
	globalEntries(),
	observabilityEntries(),
	pluginEntries(),
	agentTrafficEntries(),
	admissionEntries(),
	quotaEntries(),
	rateLimitEntries(),
	serverEntries(),
	tlsEntries(),
	locationEntries(),
	streamEntries(),
	upstreamEntries(),
	wafEntries(),
)

func agentTrafficEntries() []Entry {
	return hotGroup(SubAgentTraffic, reasonHandlerRebuild,
		"agent_traffic.*.actions.*.alternate",
		"agent_traffic.*.actions.*.burst",
		"agent_traffic.*.actions.*.class",
		"agent_traffic.*.actions.*.rate",
		"agent_traffic.*.decoy",
		"agent_traffic.*.feeds.*.asns",
		"agent_traffic.*.feeds.*.format",
		"agent_traffic.*.feeds.*.url",
		"agent_traffic.*.forward_class",
		"agent_traffic.*.mode",
		"agent_traffic.*.networks.*.asn",
		"agent_traffic.*.networks.*.cidr",
		"agent_traffic.*.probe",
		"agent_traffic.*.signers.*.directory",
		"agent_traffic.*.signers.*.public_keys",
		"agent_traffic.*.signers.*.refresh",
		"servers.*.locations.*.agent_traffic",
	)
}

func admissionEntries() []Entry {
	return hotGroup(SubAdmission, reasonAdmissionPolicy,
		"admission_policies.*.certificates.*.class",
		"admission_policies.*.certificates.*.sha256",
		"admission_policies.*.classes.*.attempts.burst",
		"admission_policies.*.classes.*.attempts.rate",
		"admission_policies.*.classes.*.max_active",
		"admission_policies.*.classes.*.max_active_per_caller",
		"admission_policies.*.classes.*.per_caller_attempts.burst",
		"admission_policies.*.classes.*.per_caller_attempts.rate",
		"admission_policies.*.max_callers",
	)
}

func quotaEntries() []Entry {
	return hotGroup(SubQuota, reasonQuotaPolicy,
		"quota_policies.*.burst",
		"quota_policies.*.classes.*.per_caller.burst",
		"quota_policies.*.classes.*.per_caller.rate",
		"quota_policies.*.classes.*.principals.*.domain",
		"quota_policies.*.classes.*.principals.*.issuer",
		"quota_policies.*.classes.*.principals.*.method",
		"quota_policies.*.classes.*.principals.*.subject",
		"quota_policies.*.classes.*.shared.burst",
		"quota_policies.*.classes.*.shared.rate",
		"quota_policies.*.max_callers",
		"quota_policies.*.mode",
		"quota_policies.*.operations.*.per_caller.burst",
		"quota_policies.*.operations.*.per_caller.rate",
		"quota_policies.*.operations.*.max_in_flight",
		"quota_policies.*.operations.*.max_in_flight_per_caller",
		"quota_policies.*.operations.*.shared.burst",
		"quota_policies.*.operations.*.shared.rate",
		"quota_policies.*.pools.*.cidrs",
		"quota_policies.*.pools.*.class",
		"quota_policies.*.rate",
	)
}

// assemble flattens the per-subsystem groups and sorts them by path. Sorting at
// construction keeps Registry order independent of the grouping above, so the
// exact-path index and every generated artifact are deterministic.
func assemble(groups ...[]Entry) []Entry {
	var out []Entry
	for _, g := range groups {
		out = append(out, g...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// hot builds a hot-reloadable entry.
func hot(path string, sub Subsystem, reason string) Entry {
	return Entry{Path: path, Class: HotReloadClass, Subsystem: sub, Reason: reason}
}

// hotGroup builds hot-reloadable entries that share a subsystem and reason.
func hotGroup(sub Subsystem, reason string, paths ...string) []Entry {
	out := make([]Entry, 0, len(paths))
	for _, p := range paths {
		out = append(out, hot(p, sub, reason))
	}
	return out
}

// restart builds a restart-required entry. Every such entry is startup-consumed
// so the fingerprint actually compares it.
func restart(path string, sub Subsystem, reason string) Entry {
	return Entry{Path: path, Class: RestartRequiredClass, Subsystem: sub, Reason: reason, StartupConsumed: true}
}

// restartGroup builds restart-required entries sharing a subsystem and reason.
func restartGroup(sub Subsystem, reason string, paths ...string) []Entry {
	out := make([]Entry, 0, len(paths))
	for _, p := range paths {
		out = append(out, restart(p, sub, reason))
	}
	return out
}

// newListener builds an entry for a value frozen at bind time on an address
// that is not otherwise compared. Adding or removing the address is a normal
// hot operation; editing the value on a kept address is restart-required, which
// is why the entry is conditional.
func newListener(path string, sub Subsystem, reason string) Entry {
	return Entry{Path: path, Class: NewListenerOnlyClass, Subsystem: sub, Reason: reason, Conditional: true}
}

// bindBound builds an entry for a listener-bound value that the startup
// fingerprint compares per listen address.
func bindBound(path string, sub Subsystem, reason string) Entry {
	return Entry{
		Path: path, Class: RestartRequiredClass, Subsystem: sub, Reason: reason,
		StartupConsumed: true, AddressKeyed: true, Conditional: true,
	}
}

func bindBoundGroup(sub Subsystem, reason string, paths ...string) []Entry {
	out := make([]Entry, 0, len(paths))
	for _, p := range paths {
		out = append(out, bindBound(p, sub, reason))
	}
	return out
}

// ignored builds an entry for a field that no runtime consumer reads.
func ignored(path string, sub Subsystem, reason string, deprecated bool) Entry {
	return Entry{Path: path, Class: IgnoredDeprecatedClass, Subsystem: sub, Reason: reason, Ignored: true, Deprecated: deprecated}
}

// reserved builds an entry for a field that configuration validation rejects.
func reserved(path string, sub Subsystem, reason string) Entry {
	return Entry{Path: path, Class: ValidationRejectedReservedClass, Subsystem: sub, Reason: reason, Reserved: true}
}

// secretDigest marks an entry whose extractor emits a digest rather than the
// configured value.
func secretDigest(e Entry) Entry {
	e.Secret = true
	return e
}

func globalEntries() []Entry {
	return []Entry{
		ignored("global.access_log", SubAccessLog, "superseded by observability.access_log; no runtime consumer reads it", true),
		restart("global.config_authority", SubConfigAuthority, "authority is resolved once at startup and wires the file watcher, SIGHUP, and the managed baseline before any writer exists; changing it moves ownership of the configuration file and cannot be hot-applied (ADR 0019 \u00a79.2)"),
		ignored("global.error_log", SubErrorLog, "structured process logs are written to stderr; no runtime consumer reads it", true),
		hot("global.log_format", SubLogFormat, "the slog handler encoding is a swappable delegate behind DynamicHandler; OnReloaded installs the new one atomically on each successful reload without rebuilding the logger (#91)"),
		hot("global.log_level", SubLogLevel, "the level var is updated by OnReloaded on each successful reload"),
		hot("global.redact_min_secret_length", SubRedact, "the redaction state is rebuilt and installed atomically on each successful reload"),
		hot("global.reload_timeout", SubReloadTimeout, "the threshold is read from the effective config at the start of each reload"),
		hot("global.shutdown_timeout", SubShutdown, "the drain budget is read from the effective config on each graceful stop"),
		hot("global.worker_threads", SubWorkerThreads, "OnReloaded applies the cap with runtime.GOMAXPROCS, restoring the container-aware default for \"auto\""),
		hot("global.inspection.mode", SubInspection, "The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads."),
		hot("global.inspection.max_buffered_bytes", SubInspection, "The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads."),
		hot("global.inspection.max_guest_capacity_bytes", SubInspection, "The process-owned governor publishes the logical managed-instance capacity ceiling during the no-fail reload transaction; live reservations persist across reloads and candidates warm against the currently published ceiling."),
		hot("global.inspection.max_response_header_bytes", SubInspection, "The response-header accounting ceiling publishes atomically with the other process-owned inspection limits."),
		hot("global.inspection.max_concurrent_evaluations", SubInspection, "The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads."),
		hot("global.inspection.evaluation_queue_timeout", SubInspection, "The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads."),
		hot("global.inspection.body_timeout", SubInspection, "The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads."),
	}
}

func adminEntries() []Entry {
	adminPaths := []string{
		"admin.enabled",
		"admin.history_dir",
		"admin.listen",
	}
	out := restartGroup(SubAdmin, reasonAdminStartup, adminPaths...)
	out = append(out,
		hot("admin.audit_log_file", SubAdmin, "the durable audit writer is fully prepared before Publish and atomically selected for new audit events while the process-lifetime ring and event IDs remain unchanged"),
		hot("admin.audit_log_rotate_keep", SubAdmin, "path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated"),
		hot("admin.audit_log_rotate_max_mb", SubAdmin, "path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated"),
		hot("admin.console", SubAdmin, "the live admin server dispatches Console mode from one immutable per-request runtime snapshot published atomically"),
		hot("admin.pprof", SubAdmin, "the pprof handler reads its enablement from the same immutable admin authentication snapshot admin.console/admin.token already publish atomically at Publish"),
		hot("admin.plugin_upload_enabled", SubAdmin, "new upload requests read admission state from the immutable admin runtime snapshot captured at request start"),
		hot("admin.plugin_upload_max_size", SubAdmin, "each upload captures its size limit from the immutable admin runtime snapshot before body processing"),
		hot("admin.plugin_upload_dir", SubAdmin, "candidate storage is preflighted before Publish and each upload is confined to the directory captured at request start"),
		hot("admin.rate_limit_read_per_min", SubAdmin, "new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload"),
		hot("admin.rate_limit_write_per_min", SubAdmin, "new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload"),
		hot("admin.rate_limit_apply_per_min", SubAdmin, "new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload"),
		hot("admin.max_event_conns", SubAdmin, "new SSE admissions use the captured per-client connection cap while existing leases and connection counts survive policy reload"),
		hot("admin.history_keep", SubAdmin, "the existing history backend keeps an atomic retention policy published with the admin runtime; tightening prunes only after Publish and prune failure is advisory (#106/#159)"),
	)
	out = append(out,
		hot("admin.oidc.enabled", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.provider_name", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.issuer", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.client_id", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.callback_url", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.scopes", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.subjects.*.subject", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.subjects.*.principal", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.subjects.*.role", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.group_claim", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.groups.*.group", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.groups.*.role", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.session_idle", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.session_absolute", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.max_sessions", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.max_transactions", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		hot("admin.oidc.clock_skew", SubAdmin, "the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions"),
		secretDigest(hot("admin.oidc.client_secret", SubAdmin, "the resolved client secret belongs to the immutable prepared OIDC authentication generation")),
		// admin.token feeds the same immutable authSnapshot the RBAC fields
		// below already install atomically at Publish (PrepareAuth/
		// CommitPreparedAuth): every authentication read loads the current
		// snapshot, so a candidate token is live for the very next request and
		// the prior token is rejected — no restart, no overlap window (#95).
		secretDigest(hot("admin.token", SubAdmin, "the shared bearer token is resolved into the same immutable authentication snapshot the RBAC fields below install atomically at Publish; the prior token is rejected for every request after the swap")),
		// The RBAC policy is rebuilt and atomically swapped after a successful
		// apply, and requirePermission reads the current policy per request, so
		// every RBAC leaf including the enable flag is genuinely hot (M-03, P3-01).
		hot("admin.rbac.default_role", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.enabled", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.principals.*.disabled", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.principals.*.expires_at", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.principals.*.name", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.principals.*.role", SubRBAC, reasonRBACSwap),
		secretDigest(hot("admin.rbac.principals.*.token", SubRBAC, reasonRBACSwap)),
		hot("admin.rbac.roles.*.name", SubRBAC, reasonRBACSwap),
		hot("admin.rbac.roles.*.permissions", SubRBAC, reasonRBACSwap),
		// admin.tls: the same hot-content/restart-structural split as
		// servers.*.tls, reusing #100's rotation seam rather than a second one
		// (#336).
		restart("admin.tls.enabled", SubTLS, "turning TLS on or off for the admin listener changes the socket's protocol, a structural transition"),
		secretDigest(hot("admin.tls.cert", SubTLS, "a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336)")),
		secretDigest(hot("admin.tls.key", SubTLS, "a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336)")),
		restart("admin.tls.min_version", SubTLS, "the minimum protocol version is written into the admin listener's tls.Config when it is created"),
		// admin.tls.client_auth: restart-required in the first tranche, like
		// the data plane's servers.*.tls.client_auth — handshake-policy changes
		// have connection-epoch semantics that a hot answer would pre-empt
		// (#336). One admin listener, not one per server block, so a plain
		// restart() entry is enough; no address-keyed bindBound grouping.
		restart("admin.tls.client_auth.mode", SubMTLS, "the client-certificate policy is written into the admin listener's tls.Config when it is created"),
		secretDigest(restart("admin.tls.client_auth.ca_file", SubMTLS, "the client CA pool is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected")),
		secretDigest(restart("admin.tls.client_auth.crl_file", SubMTLS, "the revocation list is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected")),
		restart("admin.tls.client_auth.verify_san", SubMTLS, "the SAN allow-list is captured by the admin listener's verify callback when it is created"),
		reserved("admin.tls.client_auth.forward_certificate", SubMTLS, "the admin API has no backend to forward a client certificate to; Validate rejects a non-none value, so no running process can have consumed it"),
	)
	return out
}

func cacheEntries() []Entry {
	// cache.enabled and cache.disk_path stay restart-bound: enabling/disabling
	// the cache and replacing its disk backend are explicit non-goals of #92,
	// deferred to #93.
	out := restartGroup(SubCache, reasonCacheStartup,
		"cache.disk_path",
		"cache.enabled",
	)
	out = append(out, hotGroup(SubCache, reasonCacheScalarPolicyHot,
		"cache.default_ttl",
		"cache.decision_samples",
		"cache.disk_max_size",
		"cache.lock",
		"cache.lock_timeout",
		"cache.max_entry_size",
		"cache.max_ranges",
		"cache.memory_max_size",
		"cache.range_enabled",
		"cache.reload_policy",
		"cache.stale_if_error",
		"cache.stale_while_revalidate",
		"cache.strip_tag_headers",
		"cache.tag_headers",
	)...)
	return out
}

func compressionEntries() []Entry {
	return hotGroup(SubCompression, "the compression middleware is rebuilt with the handler tree on each successful reload",
		"compression.enabled",
		"compression.encoders",
		"compression.level",
		"compression.min_size",
		"compression.precompressed",
		"compression.types",
	)
}

func egressEntries() []Entry {
	return hotGroup(SubEgress, "the candidate egress policy is compiled during Prepare and published as an immutable generation; auth, plugin, Consul/Kubernetes discovery and process-lifetime PKI clients select that generation without reusing earlier H1/H2 pools, while retired transports/workers drain with their bounded owner generation (#94)",
		"egress.allow",
		"egress.enabled",
	)
}

func observabilityEntries() []Entry {
	out := hotGroup(SubAccessLog, reasonAccessLogHot,
		"observability.access_log.enabled",
		"observability.access_log.file",
		"observability.access_log.format",
		"observability.access_log.rotate_keep",
		"observability.access_log.rotate_max_mb",
		"observability.access_log.sinks",
	)
	out = append(out, hot("observability.metrics.host_label", SubMetrics, "an atomic flag read by the metrics middleware on each request; OnReloaded flips it on every successful reload without rebuilding the registry or resetting any collector (#91)"))
	out = append(out, restartGroup(SubMetrics, "route labels change collector dimensions; the process-owned registry is constructed once and remains unchanged across reloads", "observability.metrics.route_label")...)
	out = append(out, restartGroup(SubTracing, reasonTracingStartup,
		"observability.tracing.enabled",
		"observability.tracing.endpoint",
		"observability.tracing.exporter",
		"observability.tracing.insecure",
		"observability.tracing.service_name",
	)...)
	out = append(out, hot("observability.tracing.sample_ratio", SubTracing, reasonTracingSampleRatioHot))
	return out
}

func pluginEntries() []Entry {
	return hotGroup(SubPlugins, reasonPluginRebuild,
		"plugins.*.abi",
		"plugins.*.allowed_hosts",
		"plugins.*.config.*",
		"plugins.*.fetch",
		"plugins.*.fetch_timeout",
		"plugins.*.inline",
		"plugins.*.kv",
		"plugins.*.kv_max_bytes",
		"plugins.*.kv_max_entries",
		"plugins.*.max_fetch_response",
		"plugins.*.max_instances",
		"plugins.*.max_invocations",
		"plugins.*.max_request_body",
		"plugins.*.max_response_body",
		"plugins.*.memory_limit",
		"plugins.*.path",
		"plugins.*.sha256",
		"plugins.*.timeout",
		"plugins.*.type",
	)
}

func rateLimitEntries() []Entry {
	out := hotGroup(SubRateLimit, reasonRateLimitPolicy,
		"rate_limit.burst",
		"rate_limit.enabled",
		"rate_limit.key",
		"rate_limit.rate",
	)
	out = append(out, hot("rate_limit.max_conns", SubRateLimit,
		"the stable listener-owned connection admission limiter publishes the effective cap at reload Publish; admitted connections are never terminated (#106)"))
	return out
}

func uploadPacingEntries() []Entry {
	const tuning = "enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence upload selections and disabled values are stored"
	const timeouts = "timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds"
	out := []Entry{
		hot("upload_pacing.enabled", SubUploadPacing, "the process-owned upload budget is published with the handler generation; enable waits for in-flight unpaced body-bearing requests to finish"),
		hot("upload_pacing.rate_bytes_per_second", SubUploadPacing, tuning),
		hot("upload_pacing.burst_bytes", SubUploadPacing, tuning),
		hot("upload_pacing.admission_timeout", SubUploadPacing, timeouts),
		hot("upload_pacing.read_stall_timeout", SubUploadPacing, timeouts),
		hot("upload_pacing.max_upload_duration", SubUploadPacing, timeouts),
		hot("upload_pacing.lend_unused_capacity", SubUploadPacing, "publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy"),
		hot("upload_pacing.subpools.*.reserved_rate_bytes_per_second", SubUploadPacing,
			"reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity"),
	}
	return append(out, hotGroup(SubUploadPacing, "retained child tuning preserves pool identity; route fences apply only when eligible route bindings change",
		"upload_pacing.subpools.*.rate_bytes_per_second",
		"upload_pacing.subpools.*.burst_bytes",
	)...)
}

func downloadPacingEntries() []Entry {
	out := []Entry{
		hot("download_pacing.enabled", SubDownloadPacing, "the process-owned budget is published with the handler generation; enable waits for existing unpaced requests to finish"),
		hot("download_pacing.rate_bytes_per_second", SubDownloadPacing, "enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored"),
		hot("download_pacing.burst_bytes", SubDownloadPacing, "enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored"),
		hot("download_pacing.lend_unused_capacity", SubDownloadPacing, "publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy"),
		hot("download_pacing.subpools.*.reserved_rate_bytes_per_second", SubDownloadPacing,
			"reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity"),
	}
	return append(out, hotGroup(SubDownloadPacing, "retained child tuning preserves pool identity; route fences apply only when eligible route bindings change",
		"download_pacing.subpools.*.rate_bytes_per_second",
		"download_pacing.subpools.*.burst_bytes",
	)...)
}

func serverEntries() []Entry {
	out := []Entry{
		ignored("servers.*.access_log", SubAccessLog, "superseded by observability.access_log; no runtime consumer reads it", true),
		ignored("servers.*.error_log", SubErrorLog, "structured process logs are written to stderr; no runtime consumer reads it", true),
		hot("servers.*.client_max_body_size", SubServerLimits, "the handler reads the effective limit per request"),
		hot("servers.*.error_pages.*", SubErrorPages, reasonHandlerRebuild),
		hot("servers.*.name", SubServerIdentity, "the block label appears only in configuration projections, which are rebuilt from the effective config on each reload"),
		hot("servers.*.plugins", SubPlugins, reasonPluginRebuild),
		hot("servers.*.redirect_https", SubServerRedirect, reasonHandlerRebuild),
		hot("servers.*.server_names", SubServerNames, "virtual-host routing uses the rebuilt handler tree; when the block terminates TLS the name set is also part of the listener's certificate identity and is compared by the bind-time gate"),
		newListener("servers.*.listen", SubListener, "moving to a different address binds a new socket; the old address is drained"),
	}
	out = append(out, hotGroup(SubClientAddress, reasonClientAddressRebuild,
		"servers.*.client_address.forwarded_headers",
		"servers.*.client_address.max_hops",
		"servers.*.client_address.trusted_proxies")...)
	out = append(out, bindBoundGroup(SubH2C, "h2c is negotiated by the plaintext listener created at bind time",
		"servers.*.h2c")...)
	out = append(out, bindBoundGroup(SubClientAddress, "the PROXY-protocol wrapper is installed when the address binds, ahead of the TLS wrap, so it is fixed for the listener's lifetime",
		"servers.*.proxy_protocol")...)
	out = append(out, bindBoundGroup(SubHTTP3, "the QUIC listener is created when the address binds",
		"servers.*.http3.enabled")...)
	out = append(out,
		hot("servers.*.http3.alt_svc_max_age", SubHTTP3, "the Alt-Svc advertisement is a per-listener atomic state (DynamicAltSvc) updated in place on each successful reload, without rebinding the TCP or UDP listener (#161)"),
	)
	out = append(out,
		newListener("servers.*.idle_timeout", SubListenerTimes, reasonBindFrozen),
		newListener("servers.*.read_header_timeout", SubListenerTimes, reasonBindFrozen),
		newListener("servers.*.read_timeout", SubListenerTimes, reasonBindFrozen),
		newListener("servers.*.write_timeout", SubListenerTimes, reasonBindFrozen),
		hot("servers.*.send_timeout", SubListenerTimes, reasonHandlerRebuild),
		newListener("servers.*.max_header_bytes", SubListenerLimits, reasonBindFrozen),
	)
	return out
}

func tlsEntries() []Entry {
	out := []Entry{
		bindBound("servers.*.tls.enabled", SubTLS, "whether the listener terminates TLS is decided when the address binds"),
		bindBound("servers.*.tls.min_version", SubTLS, "the minimum protocol version is written into the listener's tls.Config at bind time"),
		secretDigest(hot("servers.*.tls.cert", SubTLS, "a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100)")),
		secretDigest(hot("servers.*.tls.key", SubTLS, "a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100)")),
		hot("servers.*.tls.client_auth.mode", SubMTLS, "the client-certificate policy is a per-listener holder read by every handshake; a candidate is built during Prepare and swapped at Publish without rebinding (#486)"),
		secretDigest(hot("servers.*.tls.client_auth.ca_file", SubMTLS, "the client CA pool is loaded and validated during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486)")),
		secretDigest(hot("servers.*.tls.client_auth.crl_file", SubMTLS, "the revocation list is loaded and signature-checked during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486)")),
		hot("servers.*.tls.client_auth.verify_san", SubMTLS, "the SAN allow-list is part of the client-auth holder swapped at Publish (#486)"),
		// Unlike the rest of the block this is a handler concern: what Jul sends
		// to a backend, not how the handshake is verified.
		hot("servers.*.tls.client_auth.forward_certificate", SubMTLS, "the client-certificate forwarding mode is read when the handler tree is rebuilt"),
	}
	out = append(out, bindBoundGroup(SubACME, "the ACME manager, its account and its certificate cache are created for the listener at bind time",
		"servers.*.tls.acme.ca",
		"servers.*.tls.acme.cache_dir",
		"servers.*.tls.acme.challenge",
		"servers.*.tls.acme.domains",
		"servers.*.tls.acme.email",
		"servers.*.tls.acme.enabled")...)
	out = append(out, restartGroup(SubACME, "the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup",
		"servers.*.tls.acme.dns_provider",
		"servers.*.tls.acme.rfc2136.server",
		"servers.*.tls.acme.rfc2136.observers",
		"servers.*.tls.acme.rfc2136.cname_delegations.*.target",
		"servers.*.tls.acme.rfc2136.cname_delegations.*.observers",
		"servers.*.tls.acme.rfc2136.zone",
		"servers.*.tls.acme.rfc2136.tsig_key_name",
		"servers.*.tls.acme.rfc2136.propagation_timeout",
		"servers.*.tls.acme.rfc2136.poll_interval")...)
	out = append(out, secretDigest(restart("servers.*.tls.acme.rfc2136.tsig_secret", SubACME,
		"the process-owned DNS-01 manager uses the credential resolved at startup")))
	out = append(out, hot("servers.*.tls.acme.ocsp_stapling", SubACME,
		"the process-lifetime ACME manager keeps a stable stapling wrapper whose atomic policy changes at Publish; no manager, account, cache, HostPolicy or listener is replaced (#106)"))
	return out
}

func locationEntries() []Entry {
	loc := "servers.*.locations.*."
	// The match predicates compile inside router.New during Prepare, so an
	// invalid one fails the reload transaction before Publish and can never
	// partially activate (ADR 0018 §13). None is startup-consumed.
	var out []Entry
	out = append(out, hotGroup(SubRouting, reasonHandlerRebuild,
		loc+"match.headers.*.name",
		loc+"match.headers.*.op",
		loc+"match.headers.*.value",
		loc+"match.methods",
		loc+"match.path",
		loc+"match.query.*.name",
		loc+"match.query.*.op",
		loc+"match.query.*.value",
		loc+"match.type",
		loc+"route_id",
		loc+"sharing.audience_label",
		loc+"sharing.external_enforcer",
		loc+"sharing.mode",
	)...)
	out = append(out, backendTLSEntries(loc+"backend_tls.", true)...)
	out = append(out, hotGroup(SubStaticFiles, reasonHandlerRebuild,
		loc+"allow_hidden",
		loc+"cache_control",
		loc+"directory_listing",
	)...)
	out = append(out, hot(loc+"download_pacing_post", SubDownloadPacing,
		"POST eligibility is published with the handler generation under the download pacing selection fence"))
	out = append(out, hot(loc+"download_pacing_subpool", SubDownloadPacing,
		"the route's child selection is published with the serving generation; affected route requests are fenced while bindings change"))
	out = append(out, hot(loc+"upload_pacing_methods", SubUploadPacing,
		"method eligibility is published with the handler generation under the upload pacing selection fence"))
	out = append(out, hot(loc+"upload_pacing_subpool", SubUploadPacing,
		"the route's child selection is published with the serving generation; affected route requests are fenced while bindings change"))
	out = append(out, hotGroup(SubUploadPacing, "route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers",
		loc+"upload_admission_timeout",
		loc+"upload_max_duration",
		loc+"upload_read_stall_timeout",
	)...)
	out = append(out, hotGroup(SubAuth, "auth modifiers are rebuilt around each location action on every successful reload",
		loc+"auth.allow",
		loc+"auth.basic.file",
		loc+"auth.basic.realm",
		loc+"auth.deny",
		loc+"auth.forward_auth.auth_response_headers",
		loc+"auth.forward_auth.timeout",
		loc+"auth.forward_auth.url",
		loc+"auth.jwt.algorithms",
		loc+"auth.jwt.audience",
		loc+"auth.jwt.issuer",
		loc+"auth.jwt.jwks_url",
		loc+"auth.jwt.timeout",
		loc+"auth.quota_principal.domain",
		loc+"auth.quota_principal.response_header",
	)...)
	out = append(out, hotGroup(SubGRPCTranscode, reasonHandlerRebuild,
		loc+"grpc_transcode.descriptor_set",
		loc+"grpc_transcode.max_message_size",
		loc+"grpc_transcode.preserve_proto_field_names",
		loc+"grpc_transcode.stream_mode",
		loc+"grpc_transcode.streaming",
		loc+"grpc_transcode.target",
		loc+"grpc_transcode.tls",
		loc+"grpc_transcode.unary_mapping.descriptor_sha256",
		loc+"grpc_transcode.unary_mapping.from_rpc",
		loc+"grpc_transcode.unary_mapping.method",
		loc+"grpc_transcode.unary_mapping.path",
		loc+"grpc_transcode.unary_mapping.to_rpc",
		loc+"grpc_transcode.use_reflection",
	)...)
	out = append(out, hotGroup(SubWAF, reasonWAFRebuild,
		loc+"waf.block_status",
		loc+"waf.blocking_paranoia",
		loc+"waf.crs_enabled",
		loc+"waf.detection_paranoia",
		loc+"waf.directives_files",
		loc+"waf.enabled",
		loc+"waf.exceptions.*.created_at",
		loc+"waf.exceptions.*.fixtures",
		loc+"waf.exceptions.*.id",
		loc+"waf.exceptions.*.methods",
		loc+"waf.exceptions.*.owner",
		loc+"waf.exceptions.*.rationale",
		loc+"waf.exceptions.*.reference",
		loc+"waf.exceptions.*.review_at",
		loc+"waf.exceptions.*.rule_id",
		loc+"waf.exceptions.*.scope",
		loc+"waf.exceptions.*.target",
		loc+"waf.inline_rules",
		loc+"waf.mode",
		loc+"waf.paranoia",
		loc+"waf.request_body_limit",
		loc+"waf.response_body_check",
	)...)
	// The response-header policy and CORS compile inside the same handler
	// generation as everything else (ADR 0018 §13): response_headers.* joins
	// the existing request-header subsystem, and cors.* gets its own, since the
	// preflight terminator and the response-header/scope fingerprint bit it
	// turns on (preflight_widening) are new mechanisms, not new fields on an
	// old one.
	out = append(out, hotGroup(SubHeaders, reasonHandlerRebuild,
		loc+"expires",
		loc+"response_headers.*.name",
		loc+"response_headers.*.op",
		loc+"response_headers.*.value",
	)...)
	out = append(out, hotGroup(SubCORS, reasonHandlerRebuild,
		loc+"cors.allow_credentials",
		loc+"cors.allowed_headers",
		loc+"cors.allowed_methods",
		loc+"cors.allowed_origins",
		loc+"cors.enabled",
		loc+"cors.exposed_headers",
		loc+"cors.max_age",
	)...)
	out = append(out, hotGroup(SubRateLimit, reasonRateLimitPolicy,
		loc+"rate_limit.burst",
		loc+"rate_limit.enabled",
		loc+"rate_limit.key",
		loc+"rate_limit.rate",
	)...)
	out = append(out, hotGroup(SubQuota, reasonQuotaPolicy,
		loc+"quota_operation",
		loc+"quota_policy",
	)...)
	out = append(out, hotGroup(SubAdmission, reasonAdmissionPolicy,
		loc+"admission_policy",
	)...)
	out = append(out, reserved(loc+"rate_limit.max_conns", SubRateLimit,
		"connection caps are listener-global; Validate rejects max_conns on a location override, so no running process can have consumed it"))
	out = append(out, hotGroup(SubRewrites, reasonHandlerRebuild,
		loc+"rewrites.*.flag",
		loc+"rewrites.*.pattern",
		loc+"rewrites.*.replacement",
	)...)
	out = append(out, hotGroup(SubCache, "whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned",
		loc+"cache",
		loc+"cache_policy.bypass_any_cookie",
		loc+"cache_policy.bypass_cookies",
		loc+"cache_policy.default_ttl",
		loc+"cache_policy.max_ttl",
		loc+"cache_policy.reload_policy",
		loc+"cache_policy.stale_if_error",
		loc+"cache_policy.stale_while_revalidate",
	)...)
	out = append(out,
		hot(loc+"client_max_body_size", SubServerLimits, reasonHandlerRebuild),
		hot(loc+"send_timeout", SubListenerTimes, reasonHandlerRebuild),
		hot(loc+"deny", SubAccessControl, reasonHandlerRebuild),
		hot(loc+"withdrawn", SubAccessControl, reasonHandlerRebuild),
		hot(loc+"fastcgi_params.*", SubFastCGI, reasonHandlerRebuild),
		hot(loc+"fastcgi_pass", SubFastCGI, reasonHandlerRebuild),
		hot(loc+"grpc", SubGRPC, reasonHandlerRebuild),
		hot(loc+"headers.*", SubHeaders, reasonHandlerRebuild),
		hot(loc+"index", SubStaticFiles, reasonHandlerRebuild),
		hot(loc+"plugin", SubPlugins, reasonPluginRebuild),
		hot(loc+"plugins", SubPlugins, reasonPluginRebuild),
		hot(loc+"proxy_connect_timeout", SubProxyTimeouts, reasonHandlerRebuild),
		hot(loc+"proxy_buffering", SubProxyPass, reasonHandlerRebuild),
		hot(loc+"proxy_pass", SubProxyPass, reasonHandlerRebuild),
		hot(loc+"proxy_read_timeout", SubProxyTimeouts, reasonHandlerRebuild),
		hot(loc+"proxy_retries", SubProxyRetries, reasonHandlerRebuild),
		hot(loc+"proxy_send_timeout", SubProxyTimeouts, reasonHandlerRebuild),
		hot(loc+"redirect", SubRedirect, reasonHandlerRebuild),
		hot(loc+"require_client_cert", SubMTLS, "the per-request certificate requirement is enforced by the rebuilt handler tree; the handshake policy itself is listener-bound"),
		hot(loc+"return", SubReturn, reasonHandlerRebuild),
		hot(loc+"root", SubRoot, reasonHandlerRebuild),
		hot(loc+"try_files", SubTryFiles, reasonHandlerRebuild),
		hot(loc+"uwsgi_pass", SubUWSGI, reasonHandlerRebuild),
	)
	out = append(out, hot(loc+"resilience.max_connections_per_backend", SubResilience, reasonResilienceTransport))
	out = append(out, hotGroup(SubResilience, reasonResilienceRetry,
		loc+"resilience.retry_attempts",
		loc+"resilience.retry_backoff_initial",
		loc+"resilience.retry_backoff_max",
		loc+"resilience.retry_deadline",
		loc+"resilience.retry_on",
	)...)
	return out
}

func streamEntries() []Entry {
	out := hotGroup(SubStream, reasonStreamRoute,
		"stream.*.connect_timeout",
		"stream.*.idle_timeout",
		"stream.*.max_udp_sessions",
		"stream.*.proxy_pass",
		"stream.*.proxy_protocol",
		"stream.*.sni_routes.*",
		"stream.*.alpn_routes.*.server_name",
		"stream.*.alpn_routes.*.protocols",
		"stream.*.alpn_routes.*.proxy_pass",
		"stream.*.tls_passthrough",
		"stream.*.trusted_proxies",
	)
	out = append(out,
		newListener("stream.*.listen", SubStream, "an L4 listener is keyed by protocol and address; moving to a different address binds a new socket and retires the old one"),
		// Proven by TestStreamProtocolSwitch* in internal/stream: Reload keys
		// listeners by "proto|addr", binds the candidate protocol's socket before
		// mutating any live state, and only then retires the old listener. TCP and
		// UDP coexist on the same numeric port, so the switch is a transactional
		// remove/add rather than a rebind of one socket.
		hot("stream.*.protocol", SubStream,
			"the stream reload binds the candidate protocol's listener before retiring the previous one; established connections and UDP sessions follow the retired listener's drain boundary while new traffic uses the candidate protocol"),
	)
	return out
}

func upstreamEntries() []Entry {
	out := hotGroup(SubUpstream, reasonUpstreamStaged,
		"upstreams.*.name",
		"upstreams.*.servers.*.address",
		"upstreams.*.servers.*.weight",
		"upstreams.*.servers.*.maintenance",
		"upstreams.*.servers.*.backup",
		"upstreams.*.strategy",
		"upstreams.*.fallback_upstream",
	)
	out = append(out, hot("upstreams.*.websocket_upstream_protocol", SubProxyPass, reasonHandlerRebuild))
	// The hash block is part of the pool's construction-time shape, like
	// strategy: a changed key, fallback or algorithm rebuilds the pool on the
	// next successful reload, and keys are re-placed from that moment.
	out = append(out, hotGroup(SubUpstream, reasonUpstreamStaged,
		"upstreams.*.hash.algorithm",
		"upstreams.*.hash.fallback",
		"upstreams.*.hash.key",
		"upstreams.*.hash.name",
	)...)
	out = append(out, hotGroup(SubResilience, reasonResilienceCircuit,
		"upstreams.*.fail_timeout",
		"upstreams.*.max_fails",
		"upstreams.*.resilience.fail_timeout",
		"upstreams.*.resilience.max_fails",
	)...)
	out = append(out, hotGroup(SubResilience, reasonResiliencePolicy,
		"upstreams.*.resilience.circuit_on",
		"upstreams.*.resilience.max_active_per_backend",
		"upstreams.*.resilience.max_active_requests",
		"upstreams.*.resilience.max_pending_requests",
		"upstreams.*.resilience.pending_timeout",
	)...)
	out = append(out, hot("upstreams.*.resilience.max_connections_per_backend", SubResilience, reasonResilienceTransport))
	out = append(out, hotGroup(SubResilience, reasonResilienceRetry,
		"upstreams.*.resilience.retry_attempts",
		"upstreams.*.resilience.retry_backoff_initial",
		"upstreams.*.resilience.retry_backoff_max",
		"upstreams.*.resilience.retry_deadline",
		"upstreams.*.resilience.retry_on",
	)...)
	out = append(out, hot("upstreams.*.resilience.retry_budget_percent", SubResilience, reasonResilienceRetryBudget))
	out = append(out, hot("upstreams.*.resilience.circuit_half_open_probes", SubResilience, reasonResilienceCircuit))
	out = append(out, hotGroup(SubHealthCheck, "active probes are restarted with the pool on each successful reload",
		"upstreams.*.health_check.enabled",
		"upstreams.*.health_check.expect_body",
		"upstreams.*.health_check.expect_status",
		"upstreams.*.health_check.healthy_threshold",
		"upstreams.*.health_check.interval",
		"upstreams.*.health_check.path",
		"upstreams.*.health_check.host",
		"upstreams.*.health_check.service",
		"upstreams.*.health_check.timeout",
		"upstreams.*.health_check.type",
		"upstreams.*.health_check.unhealthy_threshold",
	)...)
	out = append(out, secretDigest(hot("upstreams.*.health_check.headers.*", SubHealthCheck, "probe headers are snapshotted with the replacement pool; values are secret-bearing")))
	out = append(out, backendTLSEntries("upstreams.*.backend_tls.", false)...)
	// The Consul agent's trust is resolved with the pool, like a backend's.
	out = append(out, backendTLSEntries("upstreams.*.discovery.consul.tls.", false)...)
	out = append(out, hotGroup(SubDiscovery, "the per-pool discovery refresher is restarted with the pool on each successful reload",
		"upstreams.*.discovery.consul.address",
		"upstreams.*.discovery.consul.datacenter",
		"upstreams.*.discovery.consul.passing_only",
		"upstreams.*.discovery.consul.service",
		"upstreams.*.discovery.consul.tag",
		"upstreams.*.discovery.kubernetes.api_server",
		"upstreams.*.discovery.kubernetes.authoritative_empty",
		"upstreams.*.discovery.kubernetes.ca_file",
		"upstreams.*.discovery.kubernetes.insecure_skip_tls_verify",
		"upstreams.*.discovery.kubernetes.namespace",
		"upstreams.*.discovery.kubernetes.port",
		"upstreams.*.discovery.kubernetes.service",
		"upstreams.*.discovery.refresh",
		"upstreams.*.discovery.target",
		"upstreams.*.discovery.type",
	)...)
	out = append(out,
		secretDigest(hot("upstreams.*.discovery.consul.token", SubDiscovery, "the per-pool discovery refresher is restarted with the pool on each successful reload")),
		secretDigest(hot("upstreams.*.discovery.kubernetes.token", SubDiscovery, "the per-pool discovery refresher is restarted with the pool on each successful reload")),
	)
	return out
}

func wafEntries() []Entry {
	return hotGroup(SubWAF, reasonWAFRebuild,
		"waf.block_status",
		"waf.blocking_paranoia",
		"waf.crs_enabled",
		"waf.detection_paranoia",
		"waf.directives_files",
		"waf.enabled",
		"waf.exceptions.*.created_at",
		"waf.exceptions.*.fixtures",
		"waf.exceptions.*.id",
		"waf.exceptions.*.methods",
		"waf.exceptions.*.owner",
		"waf.exceptions.*.rationale",
		"waf.exceptions.*.reference",
		"waf.exceptions.*.review_at",
		"waf.exceptions.*.rule_id",
		"waf.exceptions.*.scope",
		"waf.exceptions.*.target",
		"waf.inline_rules",
		"waf.mode",
		"waf.paranoia",
		"waf.request_body_limit",
		"waf.response_body_check",
	)
}

// backendTLSEntries classifies one backend_tls block under prefix.
//
// The whole block is restart_required, truthfully: no outbound consumer rebuilds
// its TLS material on reload today. #138, #139 and #140 upgrade it per consumer
// as each integration lands — a class may only be promoted once every consumer
// of that field demonstrably adopts the candidate value.
//
// Trust material is registered as secret-bearing from the first release so the
// fingerprint digests file *contents*: rotating a certificate in place without
// editing the configuration is detected correctly even while the action remains
// a restart. Detection and action are separable, and getting detection right
// early costs nothing.
func backendTLSEntries(prefix string, routeScoped bool) []Entry {
	reason := reasonBackendTLSPool
	if routeScoped {
		reason = reasonBackendTLSRoute
	}
	out := hotGroup(SubBackendTLS, reason,
		prefix+"ca_mode",
		prefix+"insecure_skip_verify",
		prefix+"min_version",
		prefix+"peer_identities",
		prefix+"server_name",
	)
	// Trust material stays secret-bearing: the fingerprint digests file
	// contents, so a certificate rotated in place — without any configuration
	// edit — is detected and applied on the next reload.
	for _, path := range []string{prefix + "ca_file", prefix + "client_cert", prefix + "client_key"} {
		out = append(out, secretDigest(hot(path, SubBackendTLS, reason)))
	}
	return out
}
