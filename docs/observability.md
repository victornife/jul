# Observability

For a read-only sample of process and inspection pressure without enabling
traces or access logs, see [Diagnose resource pressure](diagnostics.md#diagnose-resource-pressure).

Jul.IA exposes three layers of observability: **metrics** (Prometheus at
`/metrics`), **tracing** (OpenTelemetry), and **logging** (structured text/JSON
with pluggable access-log sinks). All three are served from the admin listener
(`[admin]`), which should be bound to loopback in production.


> **Durable audit sink (HR-07C).** Runtime status reports whether the durable sink is configured/active, current active health, generation, cumulative write/rotation/retention-cleanup/retirement failure counters, and the bounded category/time of the last observed failure. `jul_storage_write_health{sink,state}` separately reports current durable write state for alerting; maintenance-only degradation remains visible in runtime status but does not claim that a record failed to persist. Public readiness exposes only the bounded `audit_sink` reason. See [audit sink hot reload](audit-sink-hot-reload.md).

## Prometheus metrics

The `/metrics` endpoint on the admin listener exports a private Prometheus
registry. No build tag is required:

```text
GET http://127.0.0.1:9090/metrics
```

### Scraping /metrics

`/metrics` requires the `metrics:read` permission, so it is an **authenticated**
route, and it is therefore inside the admin transport gate:

> **Scraping `/metrics` requires either a loopback connection or TLS.** A
> plaintext scrape of a non-loopback address is refused with
> `403 insecure_transport`, before authentication.

This is a change in behavior. A Prometheus server scraping Jul.IA over plaintext
on a LAN or container-network address stops working; a scrape over loopback, or
through a TLS terminator, is unaffected. The reason it covers a read-only
endpoint is that the legacy single-token identity authenticates as a wildcard
principal holding read *and* write, so in exactly the deployments least likely
to have issued a dedicated scrape token, the token used for `/metrics` **is**
the admin token — and a token disclosed by a permitted plaintext read can be
replayed against a mutation.

Two supported topologies:

- **Terminate the admin listener with [`[admin.tls]`](configuration.md#admintls)**
  (#336) and scrape `https://`. This is the first-class answer: no external
  component is required and it works on any bind address.
- **Scrape over loopback.** Run the scraper on the same host, or bind the admin
  listener to loopback and expose it through an SSH tunnel or a
  loopback-bound sidecar.

There is no override and no configuration key. See
[compatibility.md](compatibility.md#admin-transport-security-adr-0019-281) for
the migration and [admin-api.md](admin-api.md#transport-tls-or-loopback-on-every-authenticated-route)
for the full contract.

`/healthz` and `/readyz` are exempt: they are unauthenticated, so there is no
credential to protect, and liveness checking keeps working unchanged.

### Compatibility contract

The compatibility baseline was reconstructed from tag `v1.32.0` at commit
`6bb76a08846150663d7eeb9661edb718ef357a7c`. Its released families are
frozen except for the explicitly recorded retirements and amendments in
[compatibility.md](compatibility.md). Of the current 71 contract families, 25
are retained from v1.32.0, 38 additional families are present in published
`v2.0.0`, and eight were added after that tag and are in the proposed v2.1.0
tree. The table below marks the published and post-v2.0.0 groups separately.
New families are additive MINOR metrics, not renames.

The complete machine-readable contract is
[`docs/metrics-contract.json`](metrics-contract.json). CI compares it with the
actual private registry, separately freezes the `v1.32.0` snapshot in
`internal/observability/testdata/v1.32.0-metrics.json`, and verifies that this
reference and the cardinality table in [core-http.md](core-http.md#label-cardinality-policy)
contain no stale or missing metric names. A released family cannot be removed,
renamed, relabeled, or have its type/help changed accidentally; an intentional
breaking change requires the compatibility/deprecation process rather than a
silent collector edit.

The request `host` label is present but empty by default. When enabled, it uses
the matched server's primary configured name or `_other`, never raw Host input.
Wildcard matches share a configured name rather than exporting arbitrary
subdomains. The flag hot-reloads and each request pins its mode at entry.

### Handler-generation retirement

The existing `jul_transport_retired_total` counter is wired to actual
superseded handler-generation resource retirement. Its only label is the
bounded `mode`: `graceful` when requests/leases drained before cleanup,
`forced` when cleanup followed the grace deadline. It counts once per
generation, not per upstream socket or terminated client. Aborted reloads do
not retire the serving generation and therefore do not increment it.

**Forced resource retirement does not prove every active stream was cut.**
The [connection matrix](reload-semantics.md#long-lived-connection-matrix)
shows active proxy/WebSocket streams surviving where only idle connections
are closed, unlike a transcoder's owned backend client connection.

An example forced-retirement alert condition is:

```promql
sum(increase(jul_transport_retired_total{mode="forced"}[5m])) > 0
```

The Console **Status** view includes a read-only **Generation retirement**
card with graceful and forced totals **since process start**, projected from
this existing counter through the optional `generationRetirements` field in
the stats API. An available process with no retirement shows zero; a missing
metrics source, failed collection or older server without the field shows
**Unavailable**, not manufactured zero counts.

These are current process counters, not interval deltas or persisted history.
They reset when the process restarts; the next poll replaces the displayed
totals, including lower/zero values, without negative deltas or carry-over.
The card links to the lifecycle documentation and explains that forced
resource cleanup after grace does not prove requests were dropped.

**Aggregate totals cannot identify which reload caused a retirement.** They
provide no per-reload identity, active-draining-session count or
last-retirement timestamp. Use the existing warning for generation/grace
detail; no historical chart, termination control or new collector is added.

### Per-route HTTP metrics

Monitor HTTP latency without distributed tracing using
`jul_http_request_duration_seconds` on `/metrics`; no OpenTelemetry build tag
is needed. Authenticate the scrape over TLS or loopback.

This additive capability is **Beta / implemented**, with a
[runnable example](../testdata/route-metrics.toml), Console Status visibility and
a RED/response-byte chart in the selected route's detail drawer. Charts derive
request rate, 5xx error fraction, mean latency and byte rate from successive
cumulative snapshots. Initial sampling, missing IDs, no traffic and disabled
mode are distinct states; counter resets establish a new baseline. Latency
intervals without duration samples remain gaps on the same time axis as the
other charts, not zero values or compressed time.

Enable `[observability.metrics] route_label = true` to add `route` to
`jul_http_requests_total` and `jul_http_request_duration_seconds`, and
`method`, `host`, `route` to `jul_http_response_bytes_total`. Default collector
shapes remain unchanged. The option requires restart because dimensions belong
to the process-owned registry. The machine contract records enabled shapes in
`route_label_variants`; the default/released schemas remain frozen.

Route labels use the selected durable `route_id`, never URL paths or queries.
Routes without IDs share `_unidentified`; unmatched requests and server-level
redirects share `_unmatched`. Enabled host labels are bounded independently.
Successful publication prunes retired configured host/route series; late old
generation completions map to fixed fallback labels rather than recreating
retired series. Candidate inventories are prepared without mutating live
metrics and committed before candidate handlers become reachable. Failed
candidates do not publish inventory changes. Configured host inventory uses
the same canonicalization as routing, including bracketed IPv6 literals.

Per-route counters represent retained active inventory and may reset when an
ID is removed/reintroduced. Use stable IDs and Prometheus `rate`/`increase`.
Lifetime Console request/byte/latency aggregates remain independent of pruning.
Example per-route error rate:

```promql
sum by (route) (rate(jul_http_requests_total{code=~"5.."}[5m]))
/
sum by (route) (rate(jul_http_requests_total[5m]))
```

Do not add arbitrary client, path, user or backend-address labels. Scrape
relabel/drop rules may reduce dimensions but are not needed to bound raw Host.
NGINX migration classification: **not applicable**, a Jul-specific operational
metric dimension rather than request-handling behavior.

### Exported Jul.IA metric families

The guest-capacity families below are currently present only on the unmerged,
I2b branch; their contract state describes intended post-merge status.
`teardown_unconfirmed` is process-lifetime accounting debt, not a live-instance
or actual-memory measurement. See the
[I2b ledger](reviews/700-inspection-implementation-ledger.md#i2b-implementation-progress).

| Metric | Type | Labels | Contract | Description |
| --- | --- | --- | --- | --- |
| `jul_acme_renewals_total` | Counter | — | Released `v1.32.0` | ACME certificate renewals observed (expiry advanced for a domain). |
| `jul_auth_decisions_total` | Counter | `method`, `result` | Released `v1.32.0` | Access-control decisions, labeled by method (cidr/basic/jwt/forward) and result (allow/deny). |
| `jul_cache_bytes` | Gauge | `tier` | Released `v2.0.0` | Current bytes occupied by a cache tier, labeled by tier (`memory`/`disk`). Read at scrape time, not pushed from the request path. |
| `jul_cache_capture_skipped_total` | Counter | `reason` | Merged / release pending | Cacheable responses streamed to the client without being captured for storage, labeled by reason: `oversize` (the body is, or declares a `Content-Length`, larger than `memory_max_size`) or `budget` (in-flight captures already hold `memory_max_size` bytes). Such a response is served normally and not cached (#505). |
| `jul_cache_entries` | Gauge | `tier` | Released `v2.0.0` | Current entry count in a cache tier, labeled by tier (`memory`/`disk`). |
| `jul_cache_events_total` | Counter | `state` | Released `v1.32.0` | Response cache outcomes, labeled by state (HIT/MISS/STALE/BYPASS). |
| `jul_cache_evictions_total` | Counter | `tier` | Released `v2.0.0` | Cumulative LRU-capacity evictions from a cache tier since startup, labeled by tier (`memory`/`disk`). Explicit invalidation is not an eviction and is not counted here. |
| `jul_cache_fill_locks_total` | Counter | `outcome` | Merged / release pending | Cold-miss cache fill-lock events (#525 Part 1), labeled by bounded outcome (`wait`, `reused`, `not_reusable`, `uncacheable`, `timeout`, `canceled`). |
| `jul_cache_invalidation_entries_total` | Counter | `tier` | Merged / release pending | Cache tier entries removed or retired by explicit invalidation operations (#621), labeled by tier (`memory`/`disk`). |
| `jul_cache_invalidations_total` | Counter | `outcome`, `selector` | Merged / release pending | Explicit cache invalidation operations (#621), labeled by selector kind (`exact_url`, `prefix`, `glob`, `tag`, `host`, `key`, `all`) and bounded outcome (`succeeded`, `succeeded_no_matches`, `partial_failure`, `failed`, `canceled`, `cache_disabled`). |
| `jul_cache_max_bytes` | Gauge | `tier` | Released `v2.0.0` | Configured byte cap for a cache tier, labeled by tier (`memory`/`disk`). |
| `jul_cache_range_requests_total` | Counter | `outcome` | Merged / release pending | Range-aware cache decisions (#442 Option A), labeled by bounded outcome (`hit`, `fill`, `fallback`, `if_range_full`, `unsatisfiable`, `invalid`). |
| `jul_cache_revalidations_total` | Counter | `outcome` | Released `v2.0.0` | Cache validation and revalidation decisions, labeled by bounded outcome (`stored`, `not_modified`, `uncacheable`, `origin_error`, `canceled`, `panic`, `no_lease`, `deduplicated`). |
| `jul_cache_tag_ingest_skipped_total` | Counter | `reason` | Merged / release pending | Cacheable origin responses not stored because configured grouping-tag metadata failed validation or bounds (#621), labeled by reason (`invalid`, `oversize`, `index_limit`). |
| `jul_config_authority_denied_total` | Counter | `reason` | Released `v2.0.0` | Mutating configuration requests refused because the process is `file_owned` (ADR 0019 §15), labeled by the bounded operation name — never a path or actor. |
| `jul_config_authority_drift` | Gauge | — | Released `v2.0.0` | 1 when managed configuration authority has detected an unresolved external edit to the configuration file; 0 otherwise. Carries no path, digest, or version. |
| `jul_config_pending_restart` | Gauge | — | Released `v2.0.0` | 1 when a managed staged-restart candidate is pending (waiting for process restart); 0 otherwise. |
| `jul_config_stage_restart_total` | Counter | `result` | Released `v2.0.0` | Staged-restart apply operations, labeled by result (created/updated/discarded/failed). |
| `jul_discovery_errors_total` | Counter | `pool` | Released `v1.32.0` | Failed or non-authoritative empty service-discovery resolves (installed membership is kept). |
| `jul_discovery_installed_empty` | Gauge | `pool` | Merged / release pending | `1` if every serving scheme of the dynamic pool has installed authoritative empty membership; `0` otherwise. |
| `jul_discovery_last_success_timestamp_seconds` | Gauge | `pool` | Merged / release pending | Unix timestamp of the last result accepted by the current discovery worker, including authoritative empty; zero means unknown or never refreshed. Only current dynamic pools are emitted. |
| `jul_egress_decisions_total` | Counter | `reason`, `result`, `subsystem` | Released `v2.0.0` | Outbound egress allow-list decisions, labeled by subsystem, result (allow/block), and reason (empty on allow). |
| `jul_egress_dns_answers_total` | Counter | `result`, `subsystem` | Released `v2.0.0` | Egress CIDR-only hostname resolutions evaluated, labeled by subsystem and result (allow/block). |
| `jul_grpc_proxy_streams_total` | Counter | — | Released `v1.32.0` | Native gRPC calls forwarded by the HTTP/2 passthrough proxy (one per call, including each streaming call). |
| `jul_grpc_transcode_requests_total` | Counter | `code`, `method` | Released `v1.32.0` | gRPC-JSON transcoding requests, labeled by gRPC method full name and HTTP status code. |
| `jul_grpc_transcode_stream_msgs_total` | Counter | `direction`, `method` | Released `v1.32.0` | gRPC-JSON transcoding streamed messages, labeled by gRPC method full name and direction (sent to backend / received from backend). |
| `jul_http3_connections` | Gauge | — | Released `v1.32.0` | Current open HTTP/3 (QUIC) connections across all listeners. |
| `jul_http3_altsvc_transitions_total` | Counter | `to` | Released `v2.0.0` | HTTP/3 Alt-Svc advertisement changes, labeled by destination state (`advertise`/`clear`). Includes both a genuine transition (activation, degradation, cold-restart-disabled) and an ordinary hot-reload max-age refresh that keeps advertising (#161). |
| `jul_http_backend_dial_failures_total` | Counter | `reason` | Released `v2.0.0` | HTTP reverse-proxy backend dial/connect failures, labeled by a bounded reason (timeout/refused/no_backend/other). Excludes client-cancelled requests and backend-TLS-identity failures, which are accounted separately. The accompanying log line is throttled once a backend is already known to be down; this counter is not. |
| `jul_http_ratelimited_total` | Counter | `key` | Released `v1.32.0` | Requests rejected by rate limiting, labeled by key kind (ip/header/jwt). |
| `jul_quota_decisions_total` | Counter | `mode`, `reason` | Merged / release pending | Application quota decisions by mode and bounded reason (including `admitted`); caller, route, policy name and request data are not labels. |
| `jul_download_pacing_charged_bytes_total` | Counter | — | Candidate | Bytes charged at grant settlement; normally content-encoded bytes accepted by the response writer. If a writer panics during a grant, the entire grant is conservatively charged. This is not a network-emission count. |
| `jul_download_pacing_enabled` | Gauge | — | Candidate | Whether new eligible responses use the process budget. Its accounting boundary is content-encoded body bytes accepted by the response writer, not network emission. |
| `jul_download_pacing_failures_total` | Counter | `phase`, `reason` | Candidate | Paced response failures by bounded reason (`canceled`, `wait_timeout`, `write_timeout`, `stream_failure`, `unknown`) and commitment phase (`pre_commit`, `committed`, `unknown`). A committed response retains its original status. |
| `jul_download_pacing_grants` | Gauge | — | Candidate | Outstanding download budget grants. |
| `jul_download_pacing_post_admission_refusals_total` | Counter | `reason` | Candidate | POST pre-dispatch refusals with fixed reasons `timeout`, `queue_full`, `unavailable`, or `unknown`. The first two return 429; unavailable returns 503. |
| `jul_download_pacing_queue_rejections_total` | Counter | — | Candidate | Grant requests rejected because the bounded queue was full. |
| `jul_download_pacing_reserved_bytes` | Gauge | — | Candidate | Body bytes reserved in grants and waiting requests. |
| `jul_download_pacing_selections_total` | Counter | `outcome` | Candidate | Fixed outcomes `selected`, `bypassed_scope`, `bypassed_head`, `bypassed_other`, `rejected_request`, `rejected_route`, `rejected_deadline`, `rejected_budget`, `rejected_transition`, `unknown`. No route or client labels; this counts selections and transition refusals, not bytes. |
| `jul_download_pacing_waiters` | Gauge | — | Candidate | Requests waiting at the parent arbiter or parent byte budget. |
| `jul_download_pacing_waits_total` | Counter | — | Candidate | Acquisitions that waited at either parent stage, counted once. |
| `jul_upload_pacing_charged_bytes_total` | Counter | — | Candidate | Request-body bytes charged to the independent upload budget at grant settlement. Each byte read from the client is charged once, whether WAF inspection or forwarding reads it first. |
| `jul_upload_pacing_enabled` | Gauge | — | Candidate | Whether new opted-in request bodies use the process upload budget. |
| `jul_upload_pacing_failures_total` | Counter | `reason` | Candidate | Paced uploads terminated with `408` by fixed reason `read_stall_timeout`, `max_duration`, `read_timeout` (HTTP/3 listener read timeout), or `unknown`. |
| `jul_upload_pacing_grants` | Gauge | — | Candidate | Outstanding upload budget grants. |
| `jul_upload_pacing_queue_rejections_total` | Counter | — | Candidate | Upload grant requests rejected because the bounded queue was full. |
| `jul_upload_pacing_refusals_total` | Counter | `reason` | Candidate | Upload refusals before any body byte is read or forwarded: `admission_timeout` and `admission_queue_full` (429), `admission_unavailable`, `transition`, `unavailable`, `unsupported_deadline` (503), `unsupported_request` (400 or 503), `unsupported_method` (405), or `unknown`. |
| `jul_upload_pacing_reserved_bytes` | Gauge | — | Candidate | Request-body bytes reserved in upload grants and waiting requests. |
| `jul_upload_pacing_selections_total` | Counter | `outcome` | Candidate | Fixed outcomes `selected`, `disabled`, `rejected_request`, `rejected_deadline`, `rejected_unavailable`, `rejected_transition`, `unknown` for opted-in body-bearing requests. No route or client labels. |
| `jul_upload_pacing_waiters` | Gauge | — | Candidate | Requests waiting at the upload parent arbiter or parent byte budget. |
| `jul_upload_pacing_waits_total` | Counter | — | Candidate | Upload acquisitions that waited at either parent stage, counted once. |
| `jul_client_addr_derivations_total` | Counter | `result`, `source` | Released `v2.0.0` | Canonical client-address derivations. `source` is `peer`/`forwarded`/`xff`, `result` is `accepted`/`untrusted_peer`/`malformed`/`too_many_hops`. A sustained rate of `malformed` or `too_many_hops` from a trusted peer is a forwarding header being padded past its bounds — the condition access logs record per request but cannot be alerted on. At most twelve series. |
| `jul_http_request_duration_seconds` | Histogram | `host`, `method` | Released `v1.32.0` | HTTP request latency in seconds. |
| `jul_http_requests_in_flight` | Gauge | — | Released `v1.32.0` | Number of HTTP requests currently being served. |
| `jul_http_response_bytes_total` | Counter | — | Merged / release pending | HTTP response-body bytes written to clients, after content-encoding/compression and before HTTP/TLS/transport framing. Excludes bytes written after a connection hijack (e.g. WebSocket framing). Node-level bandwidth visibility (#431), not per-route accounting — no dynamic labels. |
| `jul_http_requests_total` | Counter | `code`, `host`, `method` | Released `v1.32.0` | Total HTTP requests handled, labeled by method, host, and status code. |
| `jul_http_response_compressed_total` | Counter | `encoding` | Released `v1.32.0` | Responses compressed by the edge, labeled by content coding. |
| `jul_inspection_abandoned_evaluations` | Gauge | — | Merged / release pending | Evaluations still running after their request context ended. |
| `jul_inspection_audit_abandoned` | Gauge | `measure` | Merged / release pending | WAF audit writer calls abandoned at their deadline that have not returned (`calls`) and their detached record bytes (`bytes`), which stay charged under the `audit` class until each call returns. |
| `jul_inspection_audit_drops_total` | Counter | `reason` | Merged / release pending | WAF audit records not handed to their writer: the bounded audit-output set was full (`abandoned_full`), or the record's R5 construction or formatting charge was refused in enforce mode (`budget`). Phase-5 rules still ran. |
| `jul_inspection_body_timeouts_total` | Counter | `protocol`, `result` | Merged / release pending | Inspected request-body receive outcomes (`timeout`, `would_timeout`, `unsupported`) from the shared deadline owner used by body-reading plugins and WAF. |
| `jul_inspection_bytes` | Gauge | `class` | Merged / release pending | Process-wide charged bytes (`base`, `buffer`, `waf_state`, `audit`); plugin and WAF paths contribute, and WAF state is an estimate, not a measured heap bound. |
| `jul_inspection_bytes_limit` | Gauge | — | Merged / release pending | Configured process-wide inspection byte ceiling. |
| `jul_inspection_committed_overruns_total` | Counter | — | Merged / release pending | Non-refusable charges that exceeded the byte ceiling: already-admitted work (an audit record whose phase-5 inputs grew past its reserved estimate) is charged anyway so the debt stays visible. Nonzero means the ceiling was briefly exceeded by committed work. |
| `jul_inspection_evaluations` | Gauge | `state` | Merged / release pending | Active and waiting process-wide inspection evaluations. |
| `jul_inspection_evaluations_limit` | Gauge | — | Merged / release pending | Effective process-wide inspection evaluation slot limit. |
| `jul_inspection_guest_capacity_bytes` | Gauge | — | Merged / release pending | Sum of Jul-managed page-rounded guest-instance reservations; not actual engine memory, heap or RSS, and excludes references retained asynchronously by the engine. |
| `jul_inspection_guest_capacity_bytes_limit` | Gauge | — | Merged / release pending | Configured process-wide logical guest-capacity ceiling; zero is unlimited only for direct programmatic configurations, while parsed config defaults to 1 GiB. |
| `jul_inspection_guest_instances` | Gauge | `state` | Merged / release pending | Jul-managed reservations by lifecycle state (`starting`, `idle`, `busy`, `closing`, `failed_retained`). |
| `jul_inspection_leases` | Gauge | — | Merged / release pending | Current outer request leases held by the governor across WAF and plugin inspection chains. |
| `jul_inspection_rejections_total` | Counter | `mode`, `reason` | Merged / release pending | Enforced rejections and observe-only would-reject decisions for bytes, WAF state, evaluation slots, audit saturation and guest capacity. These are decisions, not necessarily unique requests. At 64 unresolved guest teardown tickets, new reservations are refused in all modes and counted as `enforce`. |
| `jul_inspection_unslotted_logging_total` | Counter | — | Merged / release pending | Phase-5 logging evaluations that proceeded without a slot. |
| `jul_listener_conns` | Gauge | — | Released `v1.32.0` | Current concurrent connections across all listeners. |
| `jul_managed_apply_finalization_errors_total` | Counter | `component` | Released `v2.0.0` | Managed-apply finalization/restoration failures, labeled by the bounded component that failed (restoration/pending/registry/callback_panic). An increment means the failure was made explicit and surfaced through logs/health/ledger rather than silently discarded. |
| `jul_managed_apply_finalized_total` | Counter | `mode`, `operation`, `outcome`, `restored` | Released `v2.0.0` | Terminal async managed-apply outcomes, labeled by operation, mode, outcome and whether restoration succeeded (true/false/n/a). |
| `jul_managed_apply_history_total` | Counter | `operation`, `result` | Released `v2.0.0` | Configuration-history snapshot attempts made by the terminal managed-apply finalizer (WS02 §3.7), labeled by operation and result (recorded/skipped/failed). |
| `jul_managed_apply_terminal_lookup_total` | Counter | `result` | Released `v2.0.0` | Exact-ID managed-apply lookups, labeled by bounded result (pending/finalizing/terminal/missing/invalid). |
| `jul_managed_apply_terminal_registry_entries` | Gauge | — | Released `v2.0.0` | Number of terminal managed-apply records currently retained in the bounded ledger. |
| `jul_mtls_crl_next_update_timestamp_seconds` | Gauge | `listen` | Merged, release pending | Earliest NextUpdate of the client-certificate revocation lists enforced on a TLS listener, as a Unix timestamp, labeled by listen address. Absent when the listener has no CRL; 0 when the CRL sets no NextUpdate. Jul keeps enforcing a CRL past this time, so alert on time() > this value. |
| `jul_mtls_handshakes_total` | Counter | `result` | Released `v1.32.0` | Mutual-TLS handshakes presenting a CA-verified client certificate, labeled by result (verified/rejected). Certificates failing CA-chain verification are rejected by the TLS stack before this counter; a missing certificate denied per location is counted as a 403 in jul_http_requests_total. |
| `jul_plugin_duration_seconds` | Histogram | `plugin` | Released `v1.32.0` | WASM plugin invocation latency in seconds, labeled by plugin name. |
| `jul_plugin_instance_waits_total` | Counter | `plugin`, `result` | Merged / release pending | WASM plugin calls that found every instance `max_instances` allows in use, labeled by plugin name and result (`acquired` after waiting, or `rejected` with 503 after one call timeout). A rising `rejected` rate means the cap is too low for the traffic (#506). |
| `jul_plugin_instances` | Gauge | `plugin` | Merged / release pending | Live WASM module instances (idle and in use), labeled by plugin name. Never exceeds `max_instances` per generation; read at scrape time. |
| `jul_plugin_invocations_total` | Counter | `plugin`, `result` | Released `v1.32.0` | WASM plugin invocations, labeled by plugin name and result (continue/stop/error). |
| `jul_plugin_panics_total` | Counter | `plugin` | Released `v1.32.0` | WASM plugin traps/panics contained by the host, labeled by plugin name. |
| `jul_plugin_request_body_failures_total` | Counter | `plugin`, `reason` | Merged / release pending | Request bodies a body-reading WASM plugin could not prepare before invoking the guest, labeled by plugin name and reason (`too_large` over `max_request_body`, `read_error`, `canceled` by the client or server, `retired` by a reload). The request answers 500 without a guest call, so these failures are not in `jul_plugin_invocations_total` (#699). |
| `jul_plugin_response_body_unavailable_total` | Counter | `plugin`, `reason` | Merged / release pending | jul-abi/v2 body subscriptions presented without a body, labeled by plugin name and closed reason (none/too_large/streaming/encoded/partial/upgraded). |
| `jul_plugin_response_duration_seconds` | Histogram | `plugin` | Merged / release pending | jul-abi/v2 handle_response invocation latency in seconds, labeled by plugin name. |
| `jul_plugin_response_invocations_total` | Counter | `plugin`, `result` | Merged / release pending | jul-abi/v2 handle_response invocations, labeled by plugin name and result (continue/reject/error). |
| `jul_reload_duration_seconds` | Histogram | `outcome`, `source` | Released `v2.0.0` | Configuration reload latency in seconds, labeled by source and outcome. |
| `jul_reload_in_progress` | Gauge | — | Released `v2.0.0` | 1 while a configuration reload transaction is in flight; 0 otherwise. |
| `jul_reload_phase_duration_seconds` | Histogram | `outcome`, `phase` | Released `v2.0.0` | Latency of individual reload phases (resolve/validate/lifecycle/change_assessment/prepare/stage_listeners/publish/activate), labeled by phase and outcome. A proven `no_change` reports only the phases that ran. |
| `jul_reload_timeout_total` | Counter | `phase` | Released `v2.0.0` | Configuration reloads that exceeded their deadline, labeled by the phase that timed out. |
| `jul_reload_total` | Counter | `outcome`, `source` | Released `v2.0.0` | Configuration reloads, labeled by source (admin/sighup/watch) and outcome (applied_live/applied_degraded/no_change/not_applied/saved_not_live). |
| `jul_storage_bytes` | Gauge | `category`, `kind` | Merged / release pending | Capacity of the filesystem holding a Jul-owned storage category, labeled by category (`cache`/`access_log`/`audit_log`/`config`/`config_history`/`plugin_upload`/`acme`) and kind (`available`/`total`). Absent when the platform cannot report it. Never labeled by path, mount or device (#437). |
| `jul_storage_write_health` | Gauge | `sink`, `state` | Merged / release pending | Current owner-observed persistence state for configured disk cache, file access log and durable audit log sinks. Exactly one state (`unknown`/`ok`/`failing`) is exported per configured sink. `unknown` means the current owner has not observed a result; unconfigured sinks are absent. Cache health includes store, cleanup and recovery failures. An active cache failure clears on a successful store once outstanding persistence failures no longer block recovery. Access-log recovery requires a successful line write, and audit recovery an ordered durable record write. Audit failures that prevent durability are `failing`; retention-cleanup failure after a durable record is not. |
| `jul_stream_active_conns` | Gauge | `proto` | Released `v1.32.0` | Current active L4 stream connections/sessions, labeled by protocol (tcp/udp). |
| `jul_stream_backend_dial_failures_total` | Counter | `proto`, `reason` | Released `v2.0.0` | L4 stream backend dial/connect failures, labeled by protocol (tcp/udp) and a bounded reason (timeout/refused/no_backend/other). The accompanying log line is throttled once a backend is already known to be down; this counter is not. |
| `jul_stream_bytes_total` | Counter | `direction`, `proto` | Released `v1.32.0` | Bytes relayed by the L4 stream proxy, labeled by protocol (tcp/udp) and direction (up to backend / down to client). |
| `jul_stream_udp_sessions_evicted_total` | Counter | `reason` | Released `v1.32.0` | UDP sessions removed by the L4 stream proxy to enforce limits, labeled by reason: 'idle' (reaped after idle_timeout) or 'lru' (reclaimed to admit a new client at the session cap). |
| `jul_stream_udp_sessions_rejected_total` | Counter | — | Released `v1.32.0` | New UDP clients dropped because a listener's max_udp_sessions cap was reached and no session was reclaimable. |
| `jul_tls_cert_expiry_seconds` | Gauge | `domain` | Released `v1.32.0` | Leaf certificate expiry as a Unix timestamp, labeled by domain. |
| `jul_upstream_backends` | Gauge | `pool` | Released `v1.32.0` | Current number of backends in a pool, labeled by pool (tracks dynamic service discovery). |
| `jul_upstream_backends_healthy` | Gauge | `pool` | Released `v2.0.0` | Backends a pool's active health checks currently consider healthy, labeled by pool. |
| `jul_upstream_active_requests` | Gauge | `pool` | Released `v2.0.0` | Admitted logical requests, streams and connections currently in flight for a pool, labeled by pool. |
| `jul_upstream_pending_requests` | Gauge | `pool` | Released `v2.0.0` | Requests currently waiting for an admission slot, labeled by pool. |
| `jul_upstream_connections` | Gauge | `pool` | Released `v2.0.0` | Physical connections currently open to a pool's backends, labeled by pool. |
| `jul_upstream_backends_eligible` | Gauge | `pool` | Released `v2.0.0` | Backends currently able to take a request, labeled by pool. |
| `jul_upstream_circuit_state` | Gauge | `pool`, `state` | Released `v2.0.0` | Backends per circuit state, labeled by pool and state (available/circuit_open/circuit_half_open/health_unhealthy/at_capacity/maintenance). |
| `jul_upstream_admission_rejected_total` | Counter | `pool`, `reason` | Released `v2.0.0` | Requests refused before reaching a backend, labeled by pool and bounded reason. |
| `jul_upstream_retry_attempts_total` | Counter | `outcome`, `pool` | Released `v2.0.0` | Retry attempts, labeled by pool and the bounded outcome that ended the sequence. |
| `jul_upstream_retry_budget_denied_total` | Counter | `pool` | Released `v2.0.0` | Retries suppressed because the pool's retry budget was spent, labeled by pool. |
| `jul_upstream_circuit_transitions_total` | Counter | `pool`, `to` | Released `v2.0.0` | Backend circuit transitions, labeled by pool and destination state. |
| `jul_upstream_affinity_keys_total` | Counter | `pool`, `status` | Merged / release pending | Affinity-key outcomes on `consistent_hash` pools, labeled by pool and bounded status (`hashed`/`missing`/`invalid`). `missing` and `invalid` requests are placed by the pool's `hash.fallback` strategy. The key itself is never a label. |
| `jul_transport_retired_total` | Counter | `mode` | Released `v2.0.0` | Handler-generation transports retired, labeled by mode (graceful/forced). |
| `jul_upstream_probe_duration_seconds` | Histogram | `pool` | Released `v2.0.0` | Active health-check probe latency in seconds, labeled by pool. |
| `jul_upstream_probes_total` | Counter | `pool`, `result` | Released `v2.0.0` | Active health-check probes, labeled by pool and result (success/failure). |
| `jul_waf_events_total` | Counter | `action`, `rule` | Released `v1.32.0` | Web-application-firewall rule matches, labeled by action (block/detect) and matched rule ID. |
| `jul_waf_investigation_events_total` | Counter | `result` | Merged / release pending | Web-application-firewall investigation buffer collection events, labeled by bounded result (`recorded`/`truncated`/`dropped`/`sampled_out`). |
| `jul_waf_protection_changes_total` | Counter | `transition` | Merged / release pending | Published serving WAF protection transitions across reloads, labeled by transition (`initial`/`unchanged`/`tightened`/`weakened`/`reloaded`). |
| `jul_waf_serving_routes` | Gauge | `state` | Merged / release pending | Configured HTTP routes in the active serving generation by effective WAF enforcement state (`block`/`detect`/`disabled_override`/`unprotected`). |
| `jul_waf_transactions_total` | Counter | `mode`, `outcome` | Merged / release pending | Web-application-firewall inspected HTTP transactions, labeled by policy mode (`block`/`detect`) and final outcome (`clean`/`matched_observed`/`interrupted_request`/`interrupted_response`/`rejected_body_limit`/`inspection_error`/`inspection_refused`). |
| `jul_security_posture_findings` | Gauge | `area`, `severity` | Merged / release pending | Current gateway security posture findings, refreshed on authenticated scrapes through the existing evaluator (no background polling), by bounded area (`admin`/`trust`/`waf`/`cache`/`certificates`/`intent`/`maintenance`) and severity (`warning`/`error`). |
| `jul_security_evidence_state` | Gauge | `producer`, `state` | Merged / release pending | Availability state of security evidence producers (`1` for active state, `0` otherwise) by `producer` (`waf_effective`/`waf_investigation`/`audit_sink`/`posture_evaluator`) and `state` (`ok`/`stale`/`degraded`/`disabled`/`unavailable`). |

Metric labels must remain bounded and must never contain request paths, queries,
client identity, destination URLs, raw errors, or secrets. See the
[cardinality policy and operator playbook](core-http.md#label-cardinality-policy).

### Named pacing pool metrics

Each family has one `pool` label and at most 32 current configured pool names
per direction. Removed names disappear from Jul's next scrape; the monitoring
backend can retain historical series. These metrics do not attribute an event
to an individual request.

| Download | Upload | Type | Meaning |
| --- | --- | --- | --- |
| `jul_download_pacing_subpool_waiters` | `jul_upload_pacing_subpool_waiters` | Gauge | Current child-budget waiters. |
| `jul_download_pacing_subpool_grants` | `jul_upload_pacing_subpool_grants` | Gauge | Outstanding child grants, including those waiting on the parent. |
| `jul_download_pacing_subpool_charged_bytes_total` | `jul_upload_pacing_subpool_charged_bytes_total` | Counter | Body bytes settled at the child; not wire throughput. |
| `jul_download_pacing_subpool_waits_total` | `jul_upload_pacing_subpool_waits_total` | Counter | Acquisitions that entered the child queue. |
| `jul_download_pacing_subpool_queue_rejections_total` | `jul_upload_pacing_subpool_queue_rejections_total` | Counter | Acquisitions refused by the full child queue. |
| `jul_download_pacing_subpool_reserved_demand_ready_events_total` | `jul_upload_pacing_subpool_reserved_demand_ready_events_total` | Counter | Reserved demand became schedulable while another source held a parent permit. |
| `jul_download_pacing_subpool_last_reserved_demand_ready_timestamp_seconds` | `jul_upload_pacing_subpool_last_reserved_demand_ready_timestamp_seconds` | Gauge | Latest reserved-demand readiness as a Unix timestamp, or zero when none was observed. |

### Inspection governor (#700)

I1 publishes configured limits and the process-owned governor snapshot. Since
I2, the WASM plugin request path is governed: a plugin chain acquires one
lease, charges its request-side host allocations (`base`, `buffer`) before
making them, records `bytes` rejections (enforce `503`, or observe
would-reject), and reports body-arrival outcomes in
`jul_inspection_body_timeouts_total`. I3a and I4 also account WAF request and
response work, phase-5 audit ownership, and plugin response-subscription
buffers. Jul publishes logical guest reservations, but cannot measure or bound
engine-retained references. Zero usage alone does not demonstrate that
inspection was applicable or that all requests are admissible. Exact aggregate
temporary-file quotas remain unsupported. See
[plugins.md](plugins.md#inspection-governor) and [waf.md](waf.md) for the
governed allocations and their boundaries.

Throttled warnings accompany rejections (`inspection budget saturated;
request rejected`, or `…; observe mode would reject`, at most one per 10 s with
`class`, `mode` and `max_buffered_bytes` only) and contained guest failures
(`plugin guest failure contained; request answered 500`, at most one per 10 s
per plugin with a bounded `reason`). Neither carries bodies, URLs, headers or
raw errors.

`waf_state` is a calibrated estimate rather than measured retained heap. The
lease base reservation is based on a checksummed
[measurement of lease/context scaffolding](reviews/evidence/2026-11-10-700-i1-base-charge/README.md)
only; it excludes protocol, request-body, plugin and Coraza allocations.
Guest-capacity reservation gauges report configured per-instance ceilings, not
committed guest memory; a zero guest limit means no finite limit is configured.
Actual guest memory and uncalibrated evaluation-headroom estimates are not
reported as measured zero. The response-header accounting ceiling and the
route-aware minimum budget are defined; see
[ADR 0032](adr/0032-aggregate-inspection-resource-governor.md#minimum-budget-rule).

For the optional external-alerting work in #628, the existing pressure inputs
include `jul_inspection_rejections_total` (split enforce from observe),
`jul_inspection_audit_drops_total`, `jul_inspection_audit_abandoned`, and
`jul_inspection_abandoned_evaluations`. Audit drops count governor refusals,
not formatter or writer failures; abandoned audit bytes are already included
in the audit charge. Counters reset on process restart and observe decisions
are not unique rejected requests. Apply rules only where inspection and the
relevant WAF/audit output are active; missing scrapes are unknown, not healthy.
Process-wide guest reservation and lifecycle signals are exposed by
`jul_inspection_guest_capacity_bytes`,
`jul_inspection_guest_capacity_bytes_limit` and
`jul_inspection_guest_instances`; they do not measure engine-retained memory.
There is no exact spool-quota signal because Jul does not own those files or
enforce aggregate spool limits. Thresholds, delivery and rule validation
remain owned by #628.

### Phase-5 audit overruns

A custom logging-phase rule can make an audit record relevant or grow it after
Jul's precheck. Coraza constructs the record before Jul's writer can account
for the extra bytes. The committed charge is still recorded if it exceeds the
logical inspection budget. In enforce mode, Jul drops the record if the
formatting reservation does not fit; it does not change the HTTP response.

Where governed WAF audit output is enabled, watch these per-instance
expressions in Prometheus:

```promql
increase(jul_inspection_committed_overruns_total[15m]) > 0
```

```promql
increase(jul_inspection_audit_drops_total{reason="budget"}[15m]) > 0
```

The first signals a logical budget overrun, not its size or process RSS. The
second signals audit loss from a refused reservation; it can also increase
when Jul prevents construction. Neither counter identifies a route or proves
that both events came from the same request. Use a successful scrape to
interpret these signals. Investigate repeated increases by reviewing recent WAF
policy changes, audit parts and inspection headroom. Revisit the resource
contract if overruns persist or a deployment requires a strict construction
bound.

### Runtime resources and capacity (#431)

Jul already registers the standard Prometheus Go/process collectors
(`process_cpu_seconds_total`, `process_resident_memory_bytes`,
`process_open_fds`, `process_max_fds`, `go_goroutines`,
`go_memstats_heap_alloc_bytes`, and friends) — this section documents how they
are *projected*, not a second telemetry stack.

- **CPU** is reported to the Console/API as cores used
  (`delta(process_cpu_seconds_total)/delta(wall_time)`, computed server-side
  between successive `GET /api/stats` polls), never as a percentage: a
  cross-platform, cross-container-runtime truthful denominator for "percentage
  of available CPU" does not exist, so Jul does not fabricate one. Read
  `process_cpu_seconds_total` directly in Prometheus/Grafana if you need a
  `rate()`-based percentage against a denominator your own environment can
  justify (e.g. a known, static container CPU quota).
- **Memory**: `process_resident_memory_bytes` (RSS) is the whole OS-resident
  process — WASM linear memory, mmap regions, stacks and non-Go allocations are
  all included. `go_memstats_heap_alloc_bytes` (Go heap) is Go-runtime-managed
  heap memory only and is not total process memory; do not read one as a proxy
  for the other.
- **File descriptors**: `process_open_fds`/`process_max_fds` are reported as-is
  from the platform. On Windows, `process_max_fds` reflects a Windows-wide
  handle ceiling rather than a per-process `ulimit`-style value, so the
  resulting percentage is far less operationally meaningful there than on
  Linux/macOS — this is a platform truth Jul passes through, not a Jul
  limitation.
- **`jul_http_response_bytes_total`** (counter, no labels) counts HTTP
  response-body bytes actually written to the client, observed at the same
  point in the middleware chain as `jul_http_requests_total` — which is
  **inside** compression (compression is the innermost wrapper of the global
  middleware chain; see `HandlerFactory.globalChain` in `internal/app/factory.go`)
  — so it reports post-compression, on-the-wire body bytes, not the
  handler's original uncompressed output. It excludes headers, HTTP/TLS/QUIC
  framing, retransmission, and any bytes written after a connection is
  hijacked (a WebSocket upgrade's post-handshake framing is not counted; the
  handshake response itself is). This is intentionally a *bandwidth* metric,
  not a per-route accounting metric — it carries no labels by design.
- **Capacity denominators** are never mixed: Jul's connection admission limiter
  is per-listener, but `jul_listener_conns` is a single process-wide aggregate,
  so the Console/API never divide that aggregate by one listener's configured
  limit. Cache occupancy is shown as a percentage only when a byte cap is
  actually configured (`jul_cache_max_bytes` > 0). Upstream pool pressure
  (active/pending) is computed only for pools with a real configured
  `max_active_requests`/`max_pending_requests`; an unbounded pool never
  produces a fabricated percentage.
- All of the above (except the Prometheus counters/gauges themselves) also
  reach `GET /api/stats` for the Console's **Runtime Resources** and
  **Capacity** cards (see [console.md](console.md#runtime-resources-and-capacity-431)).
  A missing field there means unavailable — distinct from a true zero — never a
  sentinel like `-1`. The Console's sparkline trends are a bounded, ephemeral,
  browser-local window (~2 minutes); Prometheus remains the long-term,
  cross-restart, cross-instance source of truth.
- Cost is measured, not assumed: `BenchmarkSnapshot`
  (`internal/observability/stats_bench_test.go`) puts one full
  `Metrics.Snapshot()` call — including `Gather()` over every registered
  collector plus the resource/capacity projection — at roughly 350µs and
  ~140KB/1,200 allocations on typical hardware. Against the Console's 2s poll
  interval this is a negligible duty cycle; resource/capacity reads never
  parse Jul's own `/metrics` HTTP output internally.
- Neither resource nor capacity fields ever expose a filesystem path, a raw
  backend address, client identity, or a secret — the Overview capacity
  summary names only configured, operator-chosen pool identifiers, exactly
  like the existing resilience/health projections.

### Jul-owned storage headroom (#437)

This signal is Beta/merged on post-v2.0.0 `main`, absent from stable v2.0.0.
The Console Storage panel additionally requires the `console` build tag.

`GET /api/stats` (`status:read`) carries a `storage` array and
`storageHints`, and `/metrics` exports `jul_storage_bytes{category,kind}`, for
the filesystems holding storage Jul itself is configured to write. This is
deliberately not host disk monitoring: Jul never enumerates mounts, never
crawls directory sizes, and inspects only these bounded categories:

| Category | Measured location | Present when | Reload behavior |
| --- | --- | --- | --- |
| `cache` | `cache.disk_path` | cache enabled with a disk tier | restart-bound (startup value) |
| `access_log` | `observability.access_log.file` | access log enabled with the `file` sink | follows the serving generation |
| `audit_log` | `admin.audit_log_file` | durable audit sink configured | follows the admin runtime generation |
| `config` | the `--config` file (and its managed-baseline marker beside it) | `config_authority = "managed"` | restart-bound |
| `config_history` | `admin.history_dir` | admin enabled and managed authority | restart-bound |
| `plugin_upload` | `admin.plugin_upload_dir` | uploads enabled | follows the admin runtime generation |
| `acme` | every distinct `servers.*.tls.acme.cache_dir` | ACME enabled; the worst one is reported | restart-bound |

**Path resolution.** A relative path is resolved against the process working
directory, exactly as the owning subsystem opens it. The path is followed with
`stat`, so symlinks are followed the way a write follows them. An existing file
or directory is measured directly. A path that does not exist yet (for example
a log directory created on first write) is measured at its nearest existing
ancestor — the filesystem `MkdirAll`/create would land on — and flagged
`pendingCreation`. Jul never creates a file or directory to discover capacity.
A dangling symlink on that walk is reported `unavailable` / `path_unresolved`
rather than guessing its target's filesystem; a permission error is `error` /
`permission_denied` and any other stat failure `error` / `stat_failed` — a
location Jul cannot stat is one it cannot write, so a parent's capacity is
never substituted. A fuzz target holds these rules against arbitrary paths
(never panics, never creates anything, never reports capacity without a real
total): `go test -run='^$' -fuzz='^FuzzProbeNeverCreatesOrLeaks$' -fuzztime=30s ./internal/storagefs`.

**Semantics.** `availableBytes` is the space an unprivileged writer can still
allocate (on Unix `f_bavail × f_frsize`, which excludes root-reserved blocks,
so it can reach zero while `df` still shows a little free space; on Windows
`GetDiskFreeSpaceEx`'s quota-aware free-to-caller bytes). `totalBytes` is the
filesystem size. `availableRatio` is present only when both are real and the
total is non-zero. Linux, macOS and FreeBSD use `statfs`; Windows uses
`GetDiskFreeSpaceEx`, measuring the containing directory when the location is a
file; any other platform reports `unavailable` / `unsupported_platform`, never
zero. Categories on the same filesystem are measured with one capacity call
(internally deduplicated by device number, or volume mount path on Windows) and
list each other in `sharedWith`; the device/volume identity itself is never
exposed.

**States.** `ok`, `low` (below `storageHints.lowRatio`, 10% available),
`critical` (below `storageHints.criticalRatio`, 5% available), `unavailable`
and `error`. The thresholds are generic local guidance — 10% of a 4 TB volume
is a lot of room, 10% of a 64 MB tmpfs is seconds of access logging — not
SLOs. Low headroom never makes `/readyz` fail; a subsystem's actual write
failures keep their existing failure semantics. For the cache disk tier, the
access-log file sink and the durable audit sink, `writeFailures` (cumulative
since start) and `writesFailing` (the most recent write failed) carry the
subsystem's own signal so "low headroom" and "writes already failing" are never
conflated.

**Metric.** `jul_storage_bytes{category,kind}` has `kind` `available` or
`total`; both labels are closed sets, and a value the platform cannot report is
absent rather than `0`. It is never labeled by path, mount, device, hostname or
filesystem UUID. Alert on `available / total` per category with a threshold
suited to the volume, not on the Console's generic hints. On a small or
fast-filling volume a fill-rate rule gives more lead time than any fixed
percentage (the #437 evidence run exhausted 48 MiB in ~11 s, with only ~2 s
between the 10% hint and exhaustion):

```promql
# Storage for a Jul category will run out within 30 minutes at the last
# 10 minutes' fill rate.
predict_linear(jul_storage_bytes{kind="available"}[10m], 1800) < 0
```

**Cost.** Nothing polls in the background: capacity is read when `/api/stats`
or `/metrics` is served. Per location that is one `stat` for an existing path
(plus a `stat` and `lstat` per missing ancestor level), and one `statfs` per
distinct filesystem. `BenchmarkProbe` (`internal/storagefs`) measures all seven
categories on one filesystem at roughly 30µs per read on typical hardware —
against a ~370µs `Snapshot()` and a 2s Console poll, so no caching layer was
added (a cache would only serve stale headroom).

## OpenTelemetry tracing

Tracing is gated behind the `otel` build tag. Enable it with:

```bash
go build -tags otel -o jul ./cmd/jul
```

Configure the OTLP exporter:

```toml
[observability.tracing]
enabled      = true
exporter     = "otlp-grpc"   # or "otlp-http"
endpoint     = "localhost:4317"   # "host:port" for gRPC; URL for HTTP
sample_ratio = 0.1                # head-sampling; 1.0 = trace everything
service_name = "jul-edge"
insecure     = false              # set true for a local collector without TLS
```

### What is traced

- **Server span** — one per HTTP request, named after the route.
- **`proxy.roundtrip`** child span — covers the entire upstream interaction.
- **`upstream.request`** child span — one per backend attempt, so failover is
  visible (a retry shows two `upstream.request` spans).
- **`cache.lookup`** child span — cache hit/miss/stale decision and background
  revalidation.

W3C `traceparent` propagation is supported in both directions:

- **Incoming** — an upstream request carrying a `traceparent` header continues
  the trace; Jul.IA becomes a child span.
- **Outgoing** — the active `traceparent` is forwarded to upstreams so they can
  continue the trace.

The active trace id is added to the access log as `trace_id`.

Two spans cover the resilience path. `upstream.admission` wraps the wait for an
admission slot — without it a request parked in the pending queue is a gap in
the trace with nothing accounting for it. Each `upstream.request` attempt span
carries `retry.attempt` and, from the second attempt on, `retry.backoff_ms`
(numeric) plus `retry.trigger` (`transport` or `application`), so a trace shows
both which wait preceded which try and whether failover came from a transport
fault or an opt-in `retry_on` application status.

**`jul_http_requests_in_flight` and `jul_upstream_active_requests{pool}`
legitimately differ**, and the first operator to compare them will otherwise
file a bug. The first counts inbound requests; the second counts admitted
*upstream* work. A static file, a cache hit, a redirect and a WAF-blocked
request all appear in the first and never in the second.

### Tracing limitations

- Tracing provider/exporter identity settings (`enabled`, `exporter`,
  `endpoint`, `service_name`, `insecure`) require a restart. A hot reload that
  changes them emits a warning and keeps the running tracer.
- `observability.tracing.sample_ratio` hot-applies at successful Publish for
  new root spans; in-flight traces and parent sampling decisions stay intact.
  See the [generated lifecycle reference](generated/config-lifecycle.md).
- The `insecure` flag disables TLS to the collector; use only in local/dev
  environments.

## Logging and access logs

Jul.IA uses Go's structured `log/slog` for all logging. The format is controlled
by `[global].log_format`:

- `text` — human-readable key=value lines (default).
- `json` — newline-delimited JSON objects, suitable for log aggregation.

The `[global].log_level` controls the verbosity: `debug`, `info` (default),
`warn`, `error`.

### Access-log sinks

The access log can be written to multiple destinations simultaneously via
`[observability.access_log].sinks`:

| Sink | Platform | Notes |
|------|----------|-------|
| `stdout` | All | Follows `[global].log_format` |
| `file` | All | Dedicated, size-rotating file. Parent directory created if missing. |
| `syslog` | Unix only | Local system log (`LOG_LOCAL0`, tag `jul`). Not supported on Windows. |

```toml
[observability.access_log]
enabled       = true
sinks         = ["stdout", "file"]
file          = "/var/log/jul/access.log"
format        = "json"          # applies to file and syslog only
rotate_max_mb = 100
rotate_keep   = 7
```

Omitting `enabled` preserves the default-on v1 behavior. Set `enabled = false`
to stop request access records in stdout, file, syslog, and the Console access
record tail. Jul then opens no access-log file or syslog resource. Application,
reload, security/WAF, audit, health, metric, and trace output remain active.
Dormant sink settings are retained and validated for deterministic re-enable.

When enabled, an omitted sink list selects `stdout`; an explicit `sinks = []`
is invalid and the error directs the operator to disable the block instead. The
`file` and `syslog` sinks always record at **info level** regardless of
`[global].log_level`, so a quieter global level never suppresses the access log.
The legacy global/per-server destination fields are deprecated compatibility
no-ops and produce lint warnings.

Handler generations logging to the same absolute file path share one rotating
writer through reference-counted leases, whatever their rotation settings.
Retiring or aborting one generation does not close a writer still owned by
another, and only one handle ever appends to the file, so records stay complete
and in the active file while old requests drain during reload, including across
a size-triggered rotation. A changed `rotate_max_mb`/`rotate_keep` is adopted
when the new generation writes its first record: a candidate that is prepared
and aborted never writes, so it cannot change the serving policy or prune
backups, and a draining older generation does not switch the policy back.
Lowering `rotate_keep` prunes surplus backups at the next rotation (#502).

Each request reserves its generation's `file` and `syslog` sinks at the same
moment it pins the serving generation, before any middleware runs. A request
that is still in its handler or in the HTTP/1.1 final socket flush
when its generation retires therefore writes exactly one record to the sink
that was active when it began. A retired sink never reopens its file or
reconnects to syslog: requests arriving after retirement are recorded by the
new generation. The reservation is bounded: a retired generation's sink is
released once its last request records, or 5 seconds after its resources
retire (on drain, or when `[global].shutdown_timeout` forces retirement),
whichever comes first. A record from a request that outlives that bound, such
as a long-lived WebSocket, is dropped and reported by the throttled
`access log write failed` error with `error="access log sink retired"`. That
drop does not change the shared file's write health. Each syslog record write
has a 1-second deadline, and releasing a retired syslog sink closes its
connection even while a write is blocked, so a syslog daemon that stops reading
cannot hold retirement open. A file write stalled by the disk delays only the
release of that file, never sinks for other paths.

A path keeps exactly one writer across reloads. When the last generation using
a file retires, the path stays registered until its writer has finished
closing, so a reload that returns to that path (A → B → A) waits for the old
writer instead of opening a second one with separate rotation state. The wait
is bounded by the reload deadline (at most 5 seconds); if it expires, the
candidate is rejected and the serving configuration stays in place. Other paths
are unaffected.

### Access-log fields

Each access record carries:

- `method`, `host`, `path`, `query`
- `status`, `bytes`, `duration_ms`
- `client_ip` — the **canonical client address** derived by the listener's
  [`client_address`](configuration.md#client-address-and-trusted-proxies)
  policy: the transport peer unless that peer is a declared trusted proxy
- `peer_ip` — the **direct transport peer**, emitted only when it differs from
  `client_ip` (that is, only when a trusted proxy asserted a client address),
  following the same "omit what adds nothing" rule as `trace_id`
- `client_addr_source` — `forwarded` or `xff`, emitted when a forwarding header
  supplied the answer (omitted for the `peer` case, which says nothing)
- `client_addr_result` — `untrusted_peer`, `malformed` or `too_many_hops`,
  emitted whenever derivation did **not** simply accept the chain (omitted for
  `accepted`)
- `request_id`, `user_agent`
- `upstream_reason` — the bounded reason an upstream call failed, from the
  [failure taxonomy](core-http.md#upstream-failure-taxonomy). Emitted only when
  an upstream call actually failed, following the same "omit what adds nothing"
  rule. **This is a format-contract addition**: a consumer that rejects unknown
  fields needs updating, and the value set is closed, so a backend address or
  raw error text will never appear here
- `pacing_reason` — a bounded download admission, transition, unsupported-mode,
  cancellation or stream-termination reason, emitted only when applicable.
  A stream failure after commitment keeps the already-sent status.
- `trace_id` — when tracing is active

**Why the two derivation fields matter.** When a trusted proxy asserts a chain
Jul cannot use — malformed, oversized, or longer than `max_hops` — `client_ip`
falls back to that proxy's address, and because `peer_ip` is omitted when it
equals `client_ip`, the record would otherwise be byte-identical to a request
that genuinely originated at the proxy. `client_addr_result` is what tells the
two apart, so a run of `malformed` from one peer is visible as the padding
attempt it is rather than as ordinary proxy traffic. Both fields are bounded
enums, safe to index or alert on.

There is no `remote` field: it was ambiguous about which of the two addresses it
meant, and the two are now named explicitly. A direct deployment emits
`client_ip` alone, with the same value the old field carried.

The Console Operations Log tail projects the same record with paths redacted,
query strings dropped and User-Agents reduced to a coarse family; it carries
`client_ip` and the conditional `peer_ip` under those names too. It displays
and filters the bounded `upstream_reason` and `pacing_reason` when present. A value outside the
known taxonomy is shown as `unrecognized`, not as raw text.

The tail entry (`GET /api/observability/logs`, `observability:read`) also
carries upstream attribution, used by [Diagnose](ask-jul.md#diagnose-a-request).
These fields exist only in the tail: stdout, file and syslog records are
unchanged.

- `generation` — the serving handler generation that dispatched the request
- `attempts` — the first 4 upstream attempts in order, each with `n`,
  `backend` (`host:port`, or `unix:<hash>` for a socket), `outcome`
  (`response` or a [failure taxonomy](core-http.md#upstream-failure-taxonomy)
  reason) and, for a response, `status`
- `attempts_total` and `attempts_truncated` — every attempt counted, and
  whether `attempts` lists fewer
- `responder` — the backend whose response Jul relayed. Omitted when Jul
  generated the response or no upstream answered

A `backend` or `responder` that contains, or is part of, a resolved secret
value of a live generation is shown as `***`. A request that is not proxied
carries none of the attempt fields.

### WAF matched-rule logs

A WAF match emits `waf rule matched` at warning level with bounded fields:
`rule_id`, `mode`, `phase`, `severity`, a sanitized `path`, and
`query_omitted`. The path uses the same privacy-preserving sanitizer as Console
request diagnostics: it removes query/fragment text without decoding, normalizes
identifier/email/token-like segments, applies a 256-byte cap, and passes through
the active secret-redaction state.

Jul omits the raw URI, macro-expanded message, and matched request values
from this warning. WAF metric labels remain bounded to action and rule
metadata. See [matched-rule log privacy](waf.md#matched-rule-log-privacy)
for the scope of this policy.

### Egress block logs

When the optional `[egress]` allow-list refuses an outbound auxiliary fetch
(JWKS, forward-auth, discovery, ACME/OCSP, or plugin `fetch`), the server emits a
structured, rate-limited log line alongside the `jul_egress_decisions_total`
counter. Each entry carries the `subsystem`, the normalized `host`, an optional
`resolved_ip`, and a bounded `reason` (`host_not_allowed`, `ip_not_allowed`,
`mixed_dns_answers`, `no_dns_answers`, `invalid_address`) — never a URL, query
string, or credential. Identity, discovery, and PKI blocks log at **warning**;
plugin-fetch denials log at **info**. Identical events are collapsed within a
short window so a retry loop cannot flood the log. See
[egress.md](egress.md#metrics-logs-and-diagnostics).

## Health and readiness

The admin listener exposes health endpoints:

| Endpoint | Purpose |
|----------|---------|
| `GET /healthz` | Liveness — returns `200 OK` when the server process is running |
| `GET /readyz` | Readiness — returns `200 OK` when all listeners are bound and serving |
| `POST /api/config/apply` | Apply a new configuration (with optimistic concurrency token) |
| `POST /api/config/rollback` | Roll back to the previous configuration snapshot |
| `GET /api/config/history` | List configuration snapshots |

The Console uses these endpoints for its live dashboard. Kubernetes or other
orchestrators can use `/healthz` and `/readyz` for probes.

## Admin rate limiting

To protect the admin listener from abuse, Jul.IA applies per-client rate limits
when `[admin]` is enabled:

| Resource | Default | Description |
|----------|---------|-------------|
| Read requests | 240/min | GET and other safe methods |
| Write requests | 60/min | POST, PUT, DELETE |
| Config apply | 30/min | High-impact validate/diff/apply endpoints |
| SSE streams | 4 concurrent | `/api/events` WebSocket-like streams |

These defaults apply only when admin is enabled; set to `0` or a negative value
to disable a specific limit.

## Operational checklist

- [ ] Bind admin to loopback (`127.0.0.1:9090`) and require a strong bearer
      token in production.
- [ ] Enable Prometheus scraping from a trusted source; consider a
      `keep` relabel rule if `host_label` is enabled.
- [ ] Use the `file` access-log sink for dedicated, rotatable logs.
- [ ] Enable tracing (`otel` tag) in staging first to validate overhead.
- [ ] Monitor `jul_tls_cert_expiry_seconds` for upcoming certificate renewals.
- [ ] Use `/readyz` for orchestrator readiness probes.
- [ ] For an optional local notification journey, start and validate the
      [operational alerting recipe](../examples/alerting/security/README.md);
      reuse existing monitoring where available. Its optional Blackbox Exporter
      profile checks one explicitly configured HTTPS application URL outside-in.

## Benchmarks & tuning

For a catalogue of in-tree benchmarks, how to run the harness, and production
tuning recommendations (connection pooling, cache sizing, compression levels,
worker limits), see [benchmarks.md](benchmarks.md).

## Admin admission status (HR-07A)

Authenticated admin runtime status reports the configured read/write/apply budgets and
per-client SSE cap from one captured admin generation, then samples bounded mutable
manager statistics: tracked clients, active SSE totals/clients, clients above the
captured cap, maximum streams held by one client, and rejection counters by closed
class. The process-wide active SSE total is not compared directly with a per-client
cap. No client identity is emitted as a metric label.


## Bounded cache decision evidence

The cache inspector can show opt-in recent owner-recorded decisions independently from aggregate metrics. It adds no per-URL logs or high-cardinality metric labels. Missing, disabled or expired samples are not negative historical evidence. See [privacy and reason codes](cache.md#recent-observed-decisions-and-privacy).
