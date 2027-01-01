<!--
GENERATED FILE — DO NOT EDIT.
Source of truth: internal/lifecycle/registry.go (the Go lifecycle registry).
Regenerate with: make lifecycle-generate
CI runs `make generated-check`, which fails when this file is stale.
-->

# Configuration lifecycle reference

Every public TOML configuration leaf and the disposition that governs it.
The Go registry in `internal/lifecycle/registry.go` is the machine authority;
this page, `docs/config-lifecycle.yaml` and `docs/generated/config-lifecycle.json`
are deterministic renderings of it. Conceptual reload behavior is described in
[reload-semantics.md](../reload-semantics.md).

## Coverage

| Measure | Count |
| --- | --- |
| Schema paths (containers included) | 606 |
| Schema leaves (configurable values) | 506 |
| Registry entries | 506 |
| Startup-consumed entries | 49 |
| Class `hot_reload` | 444 |
| Class `restart_required` | 49 |
| Class `new_listener_only` | 7 |
| Class `ignored_deprecated` | 4 |
| Class `validation_rejected_reserved` | 2 |

## Classes

| Class | Meaning |
| --- | --- |
| `hot_reload` | Takes effect on the next successful configuration reload; no process restart is needed. |
| `restart_required` | Consumed while the process starts. A change is persisted and reported, but the running process keeps the startup value until it restarts. |
| `new_listener_only` | Frozen when a socket binds. A newly added listen address adopts the value immediately; an address kept across the reload keeps the value it bound with until the process restarts. |
| `ignored_deprecated` | Parsed for compatibility but read by no runtime consumer. Changing it has no runtime effect and never creates a pending restart. |
| `validation_rejected_reserved` | A reserved seam that configuration validation rejects today, so no running process can have consumed it. |

## Conditional results

A conditional entry is resolved by `lifecycle.Classify` against the live listener
set, so preview and apply reach the same verdict.

| Condition | Meaning |
| --- | --- |
| `retained_listener` | at least one listen address kept across this reload changed the value it bound with, so the running listener keeps the old value until the process restarts |
| `new_listener_only` | only listen addresses that are added or removed by this reload are affected, so the new socket binds with the new value and no running listener is stranded |
| `listener_added_or_removed` | the change adds or removes a listener rather than editing one that is kept, so it takes effect on this reload |

## Subsystems

| Subsystem | Scope |
| --- | --- |
| `access_control` | Per-location allow/deny gates evaluated by the handler tree. |
| `access_log` | Access-record emission and its sinks. |
| `acme` | Automatic certificate management (ACME) for a TLS listener. |
| `admin` | The admin/observability listener and its startup-owned resources. |
| `admission` | Pre-authentication request-attempt budgets and class-isolated in-flight capacity. |
| `agent_traffic` | Browser-agent verification, classification and policy |
| `auth` | Per-location credential checks (CIDR, Basic, JWT, forward-auth). |
| `backend_tls` | Outbound TLS trust for backend connections: roots, client certificate, verified name and peer identities. |
| `cache` | The two-tier response cache backend. |
| `client_address` | The per-listener trusted-proxy policy that derives the canonical client address. |
| `compression` | Negotiated response compression. |
| `config_authority` | Which subsystem owns configuration persistence, history and drift: managed or file_owned. |
| `cors` | Per-location Cross-Origin Resource Sharing policy and the preflight terminator it turns on. |
| `discovery` | Dynamic backend discovery for an upstream pool. |
| `download_pacing` | Process-wide HTTP response-body pacing configuration. |
| `egress` | The outbound-destination allow-list applied to auxiliary fetches. |
| `error_log` | Legacy error-log destinations kept for v1 compatibility. |
| `error_pages` | Per-server custom error documents. |
| `fastcgi` | FastCGI upstream dispatch. |
| `grpc` | Native gRPC / HTTP-2 passthrough proxying. |
| `grpc_transcode` | gRPC-JSON transcoding for a location. |
| `h2c` | Cleartext HTTP/2 on a plaintext listener. |
| `headers` | Headers added to the upstream request, and response-header add/set/remove operations. |
| `health_check` | Active health probing for an upstream pool. |
| `http3` | The HTTP/3 (QUIC) listener and its Alt-Svc advertisement. |
| `inspection` | Process-wide inspection-governor limits and accounting, including Jul-owned Coraza temporary-file storage. |
| `listener` | The listen address a socket binds to. |
| `listener_limits` | Byte limits fixed when a listener binds. |
| `listener_timeouts` | Timeouts fixed when a listener binds. |
| `log_format` | The process log encoding chosen when the logger is built. |
| `log_level` | The process log level. |
| `metrics` | The Prometheus registry and its label configuration. |
| `mtls` | Mutual-TLS client-certificate verification. |
| `plugins` | WASM plugin definitions and the chains that reference them. |
| `proxy_pass` | The reverse-proxy target of a location. |
| `proxy_retries` | Retry budget for idempotent proxied requests. |
| `proxy_timeouts` | Per-location proxy dial and I/O timeouts. |
| `quota` | Process-local application request budgets, class allocation, and caller accounting. |
| `rate_limit` | Request rate limiting and the per-listener connection cap. |
| `rbac` | Admin role-based access control policy. |
| `redact` | Secret redaction applied to logs. |
| `redirect` | Location redirect targets. |
| `reload_timeout` | The threshold that reports a slow reload. |
| `resilience` | Admission and overload control for an upstream pool: concurrency limits, the pending queue and its timeout. |
| `return` | Bare status returns for a location. |
| `rewrites` | Regex rewrite rules applied before dispatch. |
| `root` | Static-file document roots. |
| `routing` | Location match selection. |
| `server_identity` | Labels that identify a server block in projections. |
| `server_limits` | Per-request body limits read by the handler tree. |
| `server_names` | Virtual-host names used for routing and TLS certificate selection. |
| `server_redirect` | Server-level HTTPS redirection. |
| `shutdown_timeout` | The graceful-shutdown drain budget. |
| `static_files` | Static-file serving behavior. |
| `stream` | L4 (TCP/UDP) stream-proxy listeners and routes. |
| `tls` | TLS termination material and parameters for a listener. |
| `tracing` | OpenTelemetry tracing export. |
| `try_files` | Static-file fallback chains. |
| `upload_pacing` | Process-wide HTTP request-body pacing configuration. |
| `upstream` | Backend pools and their balancing policy. |
| `uwsgi` | uWSGI upstream dispatch. |
| `waf` | Web application firewall policy. |
| `worker_threads` | The GOMAXPROCS cap applied to the process. |

## Fields

`startup` marks a path captured in the startup fingerprint. `cond.` marks a path
whose disposition depends on the live listener set. `digest` marks a path whose
value is compared as a digest so no secret material leaves the process.

| Path | Class | Subsystem | Flags | Why |
| --- | --- | --- | --- | --- |
| `admin.audit_log_file` | `hot_reload` | `admin` | — | the durable audit writer is fully prepared before Publish and atomically selected for new audit events while the process-lifetime ring and event IDs remain unchanged |
| `admin.audit_log_rotate_keep` | `hot_reload` | `admin` | — | path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated |
| `admin.audit_log_rotate_max_mb` | `hot_reload` | `admin` | — | path and rotation policy publish as one prepared durable-sink generation; existing audit events and files are not migrated |
| `admin.console` | `hot_reload` | `admin` | — | the live admin server dispatches Console mode from one immutable per-request runtime snapshot published atomically |
| `admin.enabled` | `restart_required` | `admin` | startup | the admin listener and its resources are created once at startup |
| `admin.history_dir` | `restart_required` | `admin` | startup | the admin listener and its resources are created once at startup |
| `admin.history_keep` | `hot_reload` | `admin` | — | the existing history backend keeps an atomic retention policy published with the admin runtime; tightening prunes only after Publish and prune failure is advisory (#106/#159) |
| `admin.listen` | `restart_required` | `admin` | startup | the admin listener and its resources are created once at startup |
| `admin.max_event_conns` | `hot_reload` | `admin` | — | new SSE admissions use the captured per-client connection cap while existing leases and connection counts survive policy reload |
| `admin.oidc.callback_url` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.client_id` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.client_secret` | `hot_reload` | `admin` | digest | the resolved client secret belongs to the immutable prepared OIDC authentication generation |
| `admin.oidc.clock_skew` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.enabled` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.group_claim` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.groups.*.group` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.groups.*.role` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.issuer` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.max_sessions` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.max_transactions` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.provider_name` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.scopes` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.session_absolute` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.session_idle` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.subjects.*.principal` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.subjects.*.role` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.oidc.subjects.*.subject` | `hot_reload` | `admin` | — | the bounded OIDC runtime is prepared with RBAC and installed in the same immutable authentication snapshot at Publish; authentication policy changes invalidate prior browser sessions |
| `admin.plugin_upload_dir` | `hot_reload` | `admin` | — | candidate storage is preflighted before Publish and each upload is confined to the directory captured at request start |
| `admin.plugin_upload_enabled` | `hot_reload` | `admin` | — | new upload requests read admission state from the immutable admin runtime snapshot captured at request start |
| `admin.plugin_upload_max_size` | `hot_reload` | `admin` | — | each upload captures its size limit from the immutable admin runtime snapshot before body processing |
| `admin.pprof` | `hot_reload` | `admin` | — | the pprof handler reads its enablement from the same immutable admin authentication snapshot admin.console/admin.token already publish atomically at Publish |
| `admin.rate_limit_apply_per_min` | `hot_reload` | `admin` | — | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| `admin.rate_limit_read_per_min` | `hot_reload` | `admin` | — | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| `admin.rate_limit_write_per_min` | `hot_reload` | `admin` | — | new admin requests use the rate policy from the immutable admin runtime generation captured at request start while stable per-client bucket state survives reload |
| `admin.rbac.default_role` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.enabled` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.principals.*.disabled` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.principals.*.expires_at` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.principals.*.name` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.principals.*.role` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.principals.*.token` | `hot_reload` | `rbac` | digest | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.roles.*.name` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.rbac.roles.*.permissions` | `hot_reload` | `rbac` | — | the admin RBAC policy is rebuilt and atomically swapped after each successful reload |
| `admin.tls.cert` | `hot_reload` | `tls` | digest | a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336) |
| `admin.tls.client_auth.ca_file` | `restart_required` | `mtls` | startup, digest | the client CA pool is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected |
| `admin.tls.client_auth.crl_file` | `restart_required` | `mtls` | startup, digest | the revocation list is read and installed when the admin listener is created; the fingerprint digests the file contents so an in-place rotation is detected |
| `admin.tls.client_auth.forward_certificate` | `validation_rejected_reserved` | `mtls` | reserved | the admin API has no backend to forward a client certificate to; Validate rejects a non-none value, so no running process can have consumed it |
| `admin.tls.client_auth.mode` | `restart_required` | `mtls` | startup | the client-certificate policy is written into the admin listener's tls.Config when it is created |
| `admin.tls.client_auth.verify_san` | `restart_required` | `mtls` | startup | the SAN allow-list is captured by the admin listener's verify callback when it is created |
| `admin.tls.enabled` | `restart_required` | `tls` | startup | turning TLS on or off for the admin listener changes the socket's protocol, a structural transition |
| `admin.tls.key` | `hot_reload` | `tls` | digest | a candidate certificate provider is built and validated during preflight, then swapped atomically into the admin listener's existing dynamic provider on the next successful reload, reusing #100's seam (#336) |
| `admin.tls.min_version` | `restart_required` | `tls` | startup | the minimum protocol version is written into the admin listener's tls.Config when it is created |
| `admin.token` | `hot_reload` | `admin` | digest | the shared bearer token is resolved into the same immutable authentication snapshot the RBAC fields below install atomically at Publish; the prior token is rejected for every request after the swap |
| `admission_policies.*.certificates.*.class` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.certificates.*.sha256` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.attempts.burst` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.attempts.rate` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.max_active` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.max_active_per_caller` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.per_caller_attempts.burst` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.classes.*.per_caller_attempts.rate` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `admission_policies.*.max_callers` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `agent_traffic.*.actions.*.alternate` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.actions.*.burst` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.actions.*.class` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.actions.*.rate` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.decoy` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.feeds.*.asns` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.feeds.*.format` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.feeds.*.url` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.forward_class` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.mode` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.networks.*.asn` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.networks.*.cidr` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.probe` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.signers.*.directory` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.signers.*.public_keys` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `agent_traffic.*.signers.*.refresh` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `cache.decision_samples` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.default_ttl` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.disk_max_size` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.disk_path` | `restart_required` | `cache` | startup | the response cache backend is created once at startup and retains its counters and LRU state across reloads |
| `cache.enabled` | `restart_required` | `cache` | startup | the response cache backend is created once at startup and retains its counters and LRU state across reloads |
| `cache.lock` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.lock_timeout` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.max_entry_size` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.max_ranges` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.memory_max_size` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.range_enabled` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.reload_policy` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.stale_if_error` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.stale_while_revalidate` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.strip_tag_headers` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `cache.tag_headers` | `hot_reload` | `cache` | — | the scalar policy/capacity snapshot is rebuilt and installed atomically on each successful reload, resizing the memory/disk stores in place without rebuilding the cache or resetting its counters/LRU state (#92) |
| `compression.enabled` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `compression.encoders` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `compression.level` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `compression.min_size` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `compression.precompressed` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `compression.types` | `hot_reload` | `compression` | — | the compression middleware is rebuilt with the handler tree on each successful reload |
| `download_pacing.burst_bytes` | `hot_reload` | `download_pacing` | — | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored |
| `download_pacing.enabled` | `hot_reload` | `download_pacing` | — | the process-owned budget is published with the handler generation; enable waits for existing unpaced requests to finish |
| `download_pacing.lend_unused_capacity` | `hot_reload` | `download_pacing` | — | publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy |
| `download_pacing.rate_bytes_per_second` | `hot_reload` | `download_pacing` | — | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence selections and disabled values are stored |
| `download_pacing.subpools.*.burst_bytes` | `hot_reload` | `download_pacing` | — | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| `download_pacing.subpools.*.rate_bytes_per_second` | `hot_reload` | `download_pacing` | — | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| `download_pacing.subpools.*.reserved_rate_bytes_per_second` | `hot_reload` | `download_pacing` | — | reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity |
| `egress.allow` | `hot_reload` | `egress` | — | the candidate egress policy is compiled during Prepare and published as an immutable generation; auth, plugin, Consul/Kubernetes discovery and process-lifetime PKI clients select that generation without reusing earlier H1/H2 pools, while retired transports/workers drain with their bounded owner generation (#94) |
| `egress.enabled` | `hot_reload` | `egress` | — | the candidate egress policy is compiled during Prepare and published as an immutable generation; auth, plugin, Consul/Kubernetes discovery and process-lifetime PKI clients select that generation without reusing earlier H1/H2 pools, while retired transports/workers drain with their bounded owner generation (#94) |
| `global.access_log` | `ignored_deprecated` | `access_log` | deprecated, ignored | superseded by observability.access_log; no runtime consumer reads it |
| `global.config_authority` | `restart_required` | `config_authority` | startup | authority is resolved once at startup and wires the file watcher, SIGHUP, and the managed baseline before any writer exists; changing it moves ownership of the configuration file and cannot be hot-applied (ADR 0019 §9.2) |
| `global.error_log` | `ignored_deprecated` | `error_log` | deprecated, ignored | structured process logs are written to stderr; no runtime consumer reads it |
| `global.inspection.body_timeout` | `hot_reload` | `inspection` | — | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| `global.inspection.evaluation_queue_timeout` | `hot_reload` | `inspection` | — | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| `global.inspection.max_buffered_bytes` | `hot_reload` | `inspection` | — | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| `global.inspection.max_concurrent_evaluations` | `hot_reload` | `inspection` | — | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| `global.inspection.max_guest_capacity_bytes` | `hot_reload` | `inspection` | — | The process-owned governor publishes the logical managed-instance capacity ceiling during the no-fail reload transaction; live reservations persist across reloads and candidates warm against the currently published ceiling. |
| `global.inspection.max_response_header_bytes` | `hot_reload` | `inspection` | — | The response-header accounting ceiling publishes atomically with the other process-owned inspection limits. |
| `global.inspection.mode` | `hot_reload` | `inspection` | — | The process-owned governor publishes the complete candidate limit set during the no-fail reload transaction; usage and counters persist across reloads. |
| `global.log_format` | `hot_reload` | `log_format` | — | the slog handler encoding is a swappable delegate behind DynamicHandler; OnReloaded installs the new one atomically on each successful reload without rebuilding the logger (#91) |
| `global.log_level` | `hot_reload` | `log_level` | — | the level var is updated by OnReloaded on each successful reload |
| `global.redact_min_secret_length` | `hot_reload` | `redact` | — | the redaction state is rebuilt and installed atomically on each successful reload |
| `global.reload_timeout` | `hot_reload` | `reload_timeout` | — | the threshold is read from the effective config at the start of each reload |
| `global.shutdown_timeout` | `hot_reload` | `shutdown_timeout` | — | the drain budget is read from the effective config on each graceful stop |
| `global.worker_threads` | `hot_reload` | `worker_threads` | — | OnReloaded applies the cap with runtime.GOMAXPROCS, restoring the container-aware default for "auto" |
| `mcp.allow_diagnose` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.allowed_origins` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.cert` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.enabled` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.issuer` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.jwks_url` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.key` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.listen` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.resource` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mcp.subject_roles.*` | `restart_required` | `admin` | startup | the MCP listener and its identity mapping are installed at startup |
| `mime.default_type` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `mime.types.*` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `observability.access_log.enabled` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.access_log.file` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.access_log.format` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.access_log.rotate_keep` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.access_log.rotate_max_mb` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.access_log.sinks` | `hot_reload` | `access_log` | — | a candidate sink generation is built and validated before Publish, then swapped in with the new handler generation; the previous generation's file/syslog resources close only after its requests drain (#98) |
| `observability.metrics.host_label` | `hot_reload` | `metrics` | — | an atomic flag read by the metrics middleware on each request; OnReloaded flips it on every successful reload without rebuilding the registry or resetting any collector (#91) |
| `observability.metrics.route_label` | `restart_required` | `metrics` | startup | route labels change collector dimensions; the process-owned registry is constructed once and remains unchanged across reloads |
| `observability.tracing.enabled` | `restart_required` | `tracing` | startup | the tracer provider and exporter are created once at startup |
| `observability.tracing.endpoint` | `restart_required` | `tracing` | startup | the tracer provider and exporter are created once at startup |
| `observability.tracing.exporter` | `restart_required` | `tracing` | startup | the tracer provider and exporter are created once at startup |
| `observability.tracing.insecure` | `restart_required` | `tracing` | startup | the tracer provider and exporter are created once at startup |
| `observability.tracing.sample_ratio` | `hot_reload` | `tracing` | — | the stable ParentBased sampler delegates root decisions to an atomic ratio sampler updated at successful Publish; existing traces and parent decisions remain unchanged (#99) |
| `observability.tracing.service_name` | `restart_required` | `tracing` | startup | the tracer provider and exporter are created once at startup |
| `plugins.*.abi` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.allowed_hosts` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.config.*` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.fetch` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.fetch_timeout` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.inline` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.kv` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.kv_max_bytes` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.kv_max_entries` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.max_fetch_response` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.max_instances` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.max_invocations` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.max_request_body` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.max_response_body` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.memory_limit` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.path` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.sha256` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.timeout` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `plugins.*.type` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `quota_policies.*.burst` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.per_caller.burst` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.per_caller.rate` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.principals.*.domain` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.principals.*.issuer` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.principals.*.method` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.principals.*.subject` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.shared.burst` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.classes.*.shared.rate` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.max_callers` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.mode` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.max_in_flight` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.max_in_flight_per_caller` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.per_caller.burst` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.per_caller.rate` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.shared.burst` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.operations.*.shared.rate` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.pools.*.cidrs` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.pools.*.class` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `quota_policies.*.rate` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `rate_limit.burst` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `rate_limit.enabled` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `rate_limit.key` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `rate_limit.max_conns` | `hot_reload` | `rate_limit` | — | the stable listener-owned connection admission limiter publishes the effective cap at reload Publish; admitted connections are never terminated (#106) |
| `rate_limit.rate` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `servers.*.access_log` | `ignored_deprecated` | `access_log` | deprecated, ignored | superseded by observability.access_log; no runtime consumer reads it |
| `servers.*.client_address.forwarded_headers` | `hot_reload` | `client_address` | — | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| `servers.*.client_address.max_hops` | `hot_reload` | `client_address` | — | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| `servers.*.client_address.trusted_proxies` | `hot_reload` | `client_address` | — | the trusted-proxy policy is recompiled per listen address while the handler tree is prepared, so a malformed prefix aborts the reload before publish |
| `servers.*.client_max_body_size` | `hot_reload` | `server_limits` | — | the handler reads the effective limit per request |
| `servers.*.error_log` | `ignored_deprecated` | `error_log` | deprecated, ignored | structured process logs are written to stderr; no runtime consumer reads it |
| `servers.*.error_pages.*` | `hot_reload` | `error_pages` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.h2c` | `restart_required` | `h2c` | startup, per-address, cond. | h2c is negotiated by the plaintext listener created at bind time |
| `servers.*.http3.alt_svc_max_age` | `hot_reload` | `http3` | — | the Alt-Svc advertisement is a per-listener atomic state (DynamicAltSvc) updated in place on each successful reload, without rebinding the TCP or UDP listener (#161) |
| `servers.*.http3.enabled` | `restart_required` | `http3` | startup, per-address, cond. | the QUIC listener is created when the address binds |
| `servers.*.idle_timeout` | `new_listener_only` | `listener_timeouts` | cond. | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| `servers.*.listen` | `new_listener_only` | `listener` | cond. | moving to a different address binds a new socket; the old address is drained |
| `servers.*.locations.*.admission_policy` | `hot_reload` | `admission` | — | the process-owned admission registry publishes policy and route bindings with each successful handler generation while preserving attempt buckets and active-slot state |
| `servers.*.locations.*.agent_traffic` | `hot_reload` | `agent_traffic` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.allow_hidden` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.auth.allow` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.basic.file` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.basic.realm` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.deny` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.forward_auth.auth_response_headers` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.forward_auth.timeout` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.forward_auth.url` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.jwt.algorithms` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.jwt.audience` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.jwt.issuer` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.jwt.jwks_url` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.jwt.timeout` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.quota_principal.domain` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.auth.quota_principal.response_header` | `hot_reload` | `auth` | — | auth modifiers are rebuilt around each location action on every successful reload |
| `servers.*.locations.*.backend_tls.ca_file` | `hot_reload` | `backend_tls` | digest | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.ca_mode` | `hot_reload` | `backend_tls` | — | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.client_cert` | `hot_reload` | `backend_tls` | digest | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.client_key` | `hot_reload` | `backend_tls` | digest | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.insecure_skip_verify` | `hot_reload` | `backend_tls` | — | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.min_version` | `hot_reload` | `backend_tls` | — | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.peer_identities` | `hot_reload` | `backend_tls` | — | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.backend_tls.server_name` | `hot_reload` | `backend_tls` | — | the route's outbound clients (HTTP transport, native gRPC transport, transcoder connections) are built with the handler generation that owns them, so a changed policy takes effect on the next successful reload |
| `servers.*.locations.*.cache` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_control` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cache_policy.bypass_any_cookie` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.bypass_cookies` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.default_ttl` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.max_ttl` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.reload_policy` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.stale_if_error` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.cache_policy.stale_while_revalidate` | `hot_reload` | `cache` | — | whether a location may serve from the cache and its route-scoped cache policy are decided by the rebuilt handler tree; the backend itself is startup-owned |
| `servers.*.locations.*.client_max_body_size` | `hot_reload` | `server_limits` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.allow_credentials` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.allowed_headers` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.allowed_methods` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.allowed_origins` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.enabled` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.exposed_headers` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.cors.max_age` | `hot_reload` | `cors` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.deny` | `hot_reload` | `access_control` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.directory_listing` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.download_pacing_post` | `hot_reload` | `download_pacing` | — | POST eligibility is published with the handler generation under the download pacing selection fence |
| `servers.*.locations.*.download_pacing_subpool` | `hot_reload` | `download_pacing` | — | the route's child selection is published with the serving generation; affected route requests are fenced while bindings change |
| `servers.*.locations.*.expires` | `hot_reload` | `headers` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.fastcgi_params.*` | `hot_reload` | `fastcgi` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.fastcgi_pass` | `hot_reload` | `fastcgi` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc` | `hot_reload` | `grpc` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.descriptor_set` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.max_message_size` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.preserve_proto_field_names` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.stream_mode` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.streaming` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.target` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.tls` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.unary_mapping.descriptor_sha256` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.unary_mapping.from_rpc` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.unary_mapping.method` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.unary_mapping.path` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.unary_mapping.to_rpc` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.grpc_transcode.use_reflection` | `hot_reload` | `grpc_transcode` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.headers.*` | `hot_reload` | `headers` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.index` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.headers.*.name` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.headers.*.op` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.headers.*.value` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.methods` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.path` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.query.*.name` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.query.*.op` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.query.*.value` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.match.type` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.mime.default_type` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.mime.types.*` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.plugin` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `servers.*.locations.*.plugins` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `servers.*.locations.*.proxy_buffering` | `hot_reload` | `proxy_pass` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.proxy_connect_timeout` | `hot_reload` | `proxy_timeouts` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.proxy_pass` | `hot_reload` | `proxy_pass` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.proxy_read_timeout` | `hot_reload` | `proxy_timeouts` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.proxy_retries` | `hot_reload` | `proxy_retries` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.proxy_send_timeout` | `hot_reload` | `proxy_timeouts` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.quota_operation` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `servers.*.locations.*.quota_policy` | `hot_reload` | `quota` | — | the process-owned quota registry reconfigures retained budgets and operation slots at successful handler publication, preserving accumulated tokens, caller state and active work |
| `servers.*.locations.*.rate_limit.burst` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `servers.*.locations.*.rate_limit.enabled` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `servers.*.locations.*.rate_limit.key` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `servers.*.locations.*.rate_limit.max_conns` | `validation_rejected_reserved` | `rate_limit` | reserved | connection caps are listener-global; Validate rejects max_conns on a location override, so no running process can have consumed it |
| `servers.*.locations.*.rate_limit.rate` | `hot_reload` | `rate_limit` | — | the rate-limiter store accepts a new policy on each successful reload |
| `servers.*.locations.*.redirect` | `hot_reload` | `redirect` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.require_client_cert` | `hot_reload` | `mtls` | — | the per-request certificate requirement is enforced by the rebuilt handler tree; the handshake policy itself is listener-bound |
| `servers.*.locations.*.resilience.max_connections_per_backend` | `hot_reload` | `resilience` | — | the bound is a property of the outbound transport, which is already rebuilt with the handler generation that owns it, so a changed value takes effect on the next successful reload; connections established under the previous bound follow that generation's drain boundary |
| `servers.*.locations.*.resilience.retry_attempts` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `servers.*.locations.*.resilience.retry_backoff_initial` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `servers.*.locations.*.resilience.retry_backoff_max` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `servers.*.locations.*.resilience.retry_deadline` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `servers.*.locations.*.resilience.retry_on` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `servers.*.locations.*.response_headers.*.name` | `hot_reload` | `headers` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.response_headers.*.op` | `hot_reload` | `headers` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.response_headers.*.value` | `hot_reload` | `headers` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.return` | `hot_reload` | `return` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.rewrites.*.flag` | `hot_reload` | `rewrites` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.rewrites.*.pattern` | `hot_reload` | `rewrites` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.rewrites.*.replacement` | `hot_reload` | `rewrites` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.root` | `hot_reload` | `root` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.route_id` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.send_timeout` | `hot_reload` | `listener_timeouts` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.sharing.audience_label` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.sharing.external_enforcer` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.sharing.mode` | `hot_reload` | `routing` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.try_files` | `hot_reload` | `try_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.upload_admission_timeout` | `hot_reload` | `upload_pacing` | — | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| `servers.*.locations.*.upload_max_duration` | `hot_reload` | `upload_pacing` | — | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| `servers.*.locations.*.upload_pacing_methods` | `hot_reload` | `upload_pacing` | — | method eligibility is published with the handler generation under the upload pacing selection fence |
| `servers.*.locations.*.upload_pacing_subpool` | `hot_reload` | `upload_pacing` | — | the route's child selection is published with the serving generation; affected route requests are fenced while bindings change |
| `servers.*.locations.*.upload_read_stall_timeout` | `hot_reload` | `upload_pacing` | — | route upload timer overrides apply to uploads admitted by the new handler generation; admitted uploads keep their timers |
| `servers.*.locations.*.uwsgi_pass` | `hot_reload` | `uwsgi` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.locations.*.waf.block_status` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.blocking_paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.crs_enabled` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.detection_paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.directives_files` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.enabled` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.created_at` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.fixtures` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.id` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.methods` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.owner` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.rationale` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.reference` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.review_at` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.rule_id` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.scope` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.exceptions.*.target` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.inline_rules` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.mode` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.request_body_limit` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.waf.response_body_check` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `servers.*.locations.*.withdrawn` | `hot_reload` | `access_control` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.max_header_bytes` | `new_listener_only` | `listener_limits` | cond. | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| `servers.*.mime.default_type` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.mime.types.*` | `hot_reload` | `static_files` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.name` | `hot_reload` | `server_identity` | — | the block label appears only in configuration projections, which are rebuilt from the effective config on each reload |
| `servers.*.plugins` | `hot_reload` | `plugins` | — | the plugin set is rebuilt and re-instantiated on each successful reload |
| `servers.*.proxy_protocol` | `restart_required` | `client_address` | startup, per-address, cond. | the PROXY-protocol wrapper is installed when the address binds, ahead of the TLS wrap, so it is fixed for the listener's lifetime |
| `servers.*.read_header_timeout` | `new_listener_only` | `listener_timeouts` | cond. | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| `servers.*.read_timeout` | `new_listener_only` | `listener_timeouts` | cond. | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| `servers.*.redirect_https` | `hot_reload` | `server_redirect` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.send_timeout` | `hot_reload` | `listener_timeouts` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `servers.*.server_names` | `hot_reload` | `server_names` | — | virtual-host routing uses the rebuilt handler tree; when the block terminates TLS the name set is also part of the listener's certificate identity and is compared by the bind-time gate |
| `servers.*.tls.acme.ca` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.cache_dir` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.challenge` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.dns_provider` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.domains` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.email` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.enabled` | `restart_required` | `acme` | startup, per-address, cond. | the ACME manager, its account and its certificate cache are created for the listener at bind time |
| `servers.*.tls.acme.ocsp_stapling` | `hot_reload` | `acme` | — | the process-lifetime ACME manager keeps a stable stapling wrapper whose atomic policy changes at Publish; no manager, account, cache, HostPolicy or listener is replaced (#106) |
| `servers.*.tls.acme.rfc2136.cname_delegations.*.observers` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.cname_delegations.*.target` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.observers` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.poll_interval` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.propagation_timeout` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.server` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.tsig_key_name` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.acme.rfc2136.tsig_secret` | `restart_required` | `acme` | startup, digest | the process-owned DNS-01 manager uses the credential resolved at startup |
| `servers.*.tls.acme.rfc2136.zone` | `restart_required` | `acme` | startup | the process-owned DNS-01 manager, certificate identities and provider settings are fixed at startup |
| `servers.*.tls.cert` | `hot_reload` | `tls` | digest | a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100) |
| `servers.*.tls.client_auth.ca_file` | `hot_reload` | `mtls` | digest | the client CA pool is loaded and validated during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486) |
| `servers.*.tls.client_auth.crl_file` | `hot_reload` | `mtls` | digest | the revocation list is loaded and signature-checked during Prepare and swapped into the listener's client-auth holder at Publish; the fingerprint digests the file contents so an in-place rotation reloads (#486) |
| `servers.*.tls.client_auth.forward_certificate` | `hot_reload` | `mtls` | — | the client-certificate forwarding mode is read when the handler tree is rebuilt |
| `servers.*.tls.client_auth.mode` | `hot_reload` | `mtls` | — | the client-certificate policy is a per-listener holder read by every handshake; a candidate is built during Prepare and swapped at Publish without rebinding (#486) |
| `servers.*.tls.client_auth.verify_san` | `hot_reload` | `mtls` | — | the SAN allow-list is part of the client-auth holder swapped at Publish (#486) |
| `servers.*.tls.enabled` | `restart_required` | `tls` | startup, per-address, cond. | whether the listener terminates TLS is decided when the address binds |
| `servers.*.tls.key` | `hot_reload` | `tls` | digest | a candidate certificate provider is built and validated during Prepare and swapped atomically into the listener's existing dynamic provider at Publish, without rebinding (#100) |
| `servers.*.tls.min_version` | `restart_required` | `tls` | startup, per-address, cond. | the minimum protocol version is written into the listener's tls.Config at bind time |
| `servers.*.write_timeout` | `new_listener_only` | `listener_timeouts` | cond. | the value is read once when the socket binds; an address kept across the reload keeps the value it bound with |
| `stream.*.alpn_routes.*.protocols` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.alpn_routes.*.proxy_pass` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.alpn_routes.*.server_name` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.connect_timeout` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.idle_timeout` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.listen` | `new_listener_only` | `stream` | cond. | an L4 listener is keyed by protocol and address; moving to a different address binds a new socket and retires the old one |
| `stream.*.max_udp_sessions` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.protocol` | `hot_reload` | `stream` | — | the stream reload binds the candidate protocol's listener before retiring the previous one; established connections and UDP sessions follow the retired listener's drain boundary while new traffic uses the candidate protocol |
| `stream.*.proxy_pass` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.proxy_protocol` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.sni_routes.*` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.tls_passthrough` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `stream.*.trusted_proxies` | `hot_reload` | `stream` | — | the stream listener swaps its route pointer atomically on each successful reload |
| `upload_pacing.admission_timeout` | `hot_reload` | `upload_pacing` | — | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| `upload_pacing.burst_bytes` | `hot_reload` | `upload_pacing` | — | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence upload selections and disabled values are stored |
| `upload_pacing.enabled` | `hot_reload` | `upload_pacing` | — | the process-owned upload budget is published with the handler generation; enable waits for in-flight unpaced body-bearing requests to finish |
| `upload_pacing.lend_unused_capacity` | `hot_reload` | `upload_pacing` | — | publishes the direction's scheduler mode; existing grants settle normally while new eligible work follows the selected lending policy |
| `upload_pacing.max_upload_duration` | `hot_reload` | `upload_pacing` | — | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| `upload_pacing.rate_bytes_per_second` | `hot_reload` | `upload_pacing` | — | enabled rate/burst-only tuning keeps admission open and preserves budget credit; mixed changes may fence upload selections and disabled values are stored |
| `upload_pacing.read_stall_timeout` | `hot_reload` | `upload_pacing` | — | timeouts are rebuilt with the handler generation and apply to uploads admitted afterwards; admitted uploads keep their original bounds |
| `upload_pacing.subpools.*.burst_bytes` | `hot_reload` | `upload_pacing` | — | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| `upload_pacing.subpools.*.rate_bytes_per_second` | `hot_reload` | `upload_pacing` | — | retained child tuning preserves pool identity; route fences apply only when eligible route bindings change |
| `upload_pacing.subpools.*.reserved_rate_bytes_per_second` | `hot_reload` | `upload_pacing` | — | reservations publish with the parent scheduler and are active only when lending is enabled; retained tuning preserves pool identity |
| `upstreams.*.backend_tls.ca_file` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.ca_mode` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.client_cert` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.client_key` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.insecure_skip_verify` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.min_version` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.peer_identities` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.backend_tls.server_name` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.address` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.consul.datacenter` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.consul.passing_only` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.consul.service` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.consul.tag` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.consul.tls.ca_file` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.ca_mode` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.client_cert` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.client_key` | `hot_reload` | `backend_tls` | digest | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.insecure_skip_verify` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.min_version` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.peer_identities` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.tls.server_name` | `hot_reload` | `backend_tls` | — | the resolved policy is part of the pool's identity, so a changed policy — including a certificate rotated in place — rebuilds the pool and its probe client on the next successful reload |
| `upstreams.*.discovery.consul.token` | `hot_reload` | `discovery` | digest | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.api_server` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.authoritative_empty` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.ca_file` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.insecure_skip_tls_verify` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.namespace` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.port` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.service` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.kubernetes.token` | `hot_reload` | `discovery` | digest | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.refresh` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.target` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.discovery.type` | `hot_reload` | `discovery` | — | the per-pool discovery refresher is restarted with the pool on each successful reload |
| `upstreams.*.fail_timeout` | `hot_reload` | `resilience` | — | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| `upstreams.*.fallback_upstream` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.hash.algorithm` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.hash.fallback` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.hash.key` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.hash.name` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.health_check.enabled` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.expect_body` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.expect_status` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.headers.*` | `hot_reload` | `health_check` | digest | probe headers are snapshotted with the replacement pool; values are secret-bearing |
| `upstreams.*.health_check.healthy_threshold` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.host` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.interval` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.path` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.service` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.timeout` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.type` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.health_check.unhealthy_threshold` | `hot_reload` | `health_check` | — | active probes are restarted with the pool on each successful reload |
| `upstreams.*.max_fails` | `hot_reload` | `resilience` | — | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| `upstreams.*.name` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.resilience.circuit_half_open_probes` | `hot_reload` | `resilience` | — | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| `upstreams.*.resilience.circuit_on` | `hot_reload` | `resilience` | — | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| `upstreams.*.resilience.fail_timeout` | `hot_reload` | `resilience` | — | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| `upstreams.*.resilience.max_active_per_backend` | `hot_reload` | `resilience` | — | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| `upstreams.*.resilience.max_active_requests` | `hot_reload` | `resilience` | — | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| `upstreams.*.resilience.max_connections_per_backend` | `hot_reload` | `resilience` | — | the bound is a property of the outbound transport, which is already rebuilt with the handler generation that owns it, so a changed value takes effect on the next successful reload; connections established under the previous bound follow that generation's drain boundary |
| `upstreams.*.resilience.max_fails` | `hot_reload` | `resilience` | — | the bound is retuned on each backend in place while circuit state, the failure count and any half-open probe already in flight are preserved: rebuilding the breaker would forget which backends are currently out of rotation, and a reload during an incident would put every one of them back under full load at once |
| `upstreams.*.resilience.max_pending_requests` | `hot_reload` | `resilience` | — | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| `upstreams.*.resilience.pending_timeout` | `hot_reload` | `resilience` | — | the resolved resilience policy is swapped into the live pool as an atomic pointer at commit, deliberately without rebuilding it: admission counters, parked requests and per-backend state all survive, a raised limit wakes waiters immediately, and a lowered one lets the excess drain instead of failing requests that are already in flight |
| `upstreams.*.resilience.retry_attempts` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `upstreams.*.resilience.retry_backoff_initial` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `upstreams.*.resilience.retry_backoff_max` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `upstreams.*.resilience.retry_budget_percent` | `hot_reload` | `resilience` | — | the percentage is swapped into the live budget while its accumulated window is deliberately preserved: resetting the window on reload would hand out a fresh burst of retries, and a reload during an incident is the least appropriate moment to forgive the retry load that helped cause it |
| `upstreams.*.resilience.retry_deadline` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `upstreams.*.resilience.retry_on` | `hot_reload` | `resilience` | — | the retry settings are read from the live policy at the start of each request, so a changed value governs the next request; a sequence already in flight keeps the values it started under, because changing an attempt budget underneath a running retry would make the deadline arithmetic incoherent |
| `upstreams.*.servers.*.address` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.servers.*.backup` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.servers.*.maintenance` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.servers.*.weight` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.strategy` | `hot_reload` | `upstream` | — | the upstream registry stages and swaps pools on each successful reload |
| `upstreams.*.websocket_upstream_protocol` | `hot_reload` | `proxy_pass` | — | the handler tree is rebuilt from the effective config on each successful reload |
| `waf.block_status` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.blocking_paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.crs_enabled` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.detection_paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.directives_files` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.enabled` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.created_at` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.fixtures` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.id` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.methods` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.owner` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.rationale` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.reference` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.review_at` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.rule_id` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.scope` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.exceptions.*.target` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.inline_rules` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.mode` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.paranoia` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.request_body_limit` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
| `waf.response_body_check` | `hot_reload` | `waf` | — | the WAF policy is rebuilt on each successful reload |
