Warning: truncated output (original token count: 27699)
Total output lines: 2168

# Configuration reference

Jul.IA is configured by a single TOML document. The top-level tables are
`[global]`, `[[servers]]`, `[[upstreams]]`, `[cache]`, `[admin]`,
`[compression]`, `[mime]`, `[rate_limit]`, `[egress]`, `[observability]`, `[waf]`,
`[plugins.<name>]`, and `[[stream]]`. Several tables are only honoured when the matching build tag is
present (for example `[waf]` requires the `waf` tag, `[[stream]]` the `stream`
tag, and `[plugins.<name>]` the `wasmplugins` tag); absent tags are rejected at
preflight rather than silently ignored.

> **Relative paths resolve against the process's current working directory,
> not the configuration file's location.** Fields such as `root`,
> `descriptor_set`, `history_dir`, `disk_path`, `plugin_upload_dir`, and any
> other filesystem path taken as-is unless absolute. Running `jul` from a
> directory other than the one the config file lives in (for example a
> systemd unit with a different `WorkingDirectory`, or invoking `jul` from a
> script) changes what a relative path in that config actually resolves to.
> Use an absolute path, or set the process's working directory to match the
> config file's directory, when the two might differ.

> **Looking for an exhaustive, field-by-field reference?** This page stays a
> conceptual guide — what each area means, how to configure it, and worked
> examples. The generated, factual reference over every configurable leaf
> (type, default, lifecycle, required capability, allowed values, and more)
> lives in [`docs/generated/config-reference.md`](generated/config-reference.md),
> rendered from the same normalized contract as
> [`docs/generated/config.schema.json`](generated/config.schema.json) (a JSON
> Schema 2020-12 document) and
> [`docs/generated/config-metadata.json`](generated/config-metadata.json) (compact
> machine metadata keyed by canonical path). All three are generated —
> regenerate with `make config-contract-generate` after changing the schema —
> and are authoritative over the field-level facts. **Schema validity is
> necessary and not sufficient: Jul's runtime configuration validation
> (`jul check`) remains authoritative**, and a document may satisfy the schema
> while `jul lint` still reports an error-severity finding. `jul check` validates
> the configuration and stateless runtime prerequisites; it does not confirm
> that external files and backends will exist when the server starts. Start the
> server and exercise its routes before treating a deployment as verified.

An illustrative combined configuration follows. To run it, provide
`JUL_ADMIN_TOKEN` in the Jul process environment, create
`/srv/www/example/index.html`, start HTTP backends on `127.0.0.1:3000` and
`127.0.0.1:3001`, and use a binary with the `console` build tag if you want
the web Console. Paths in this example are host paths, not bundled assets;
see [Getting started](getting-started.md) for a minimal runnable first run.
With the token set, `jul check -config <path>` validates this configuration;
without it, runtime preflight fails rather than starting with an empty token.

```toml
[global]
log_level = "info"
log_format = "text"
shutdown_timeout = "30s"
reload_timeout = "10s"
redact_min_secret_length = 4

[[servers]]
listen = "0.0.0.0:8080"
server_names = ["localhost", "example.com"]
client_max_body_size = "1m"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root  = "/srv/www/example"
  index = ["index.html", "index.htm"]
  try_files = ["$uri", "$uri/", "/index.html"]

  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://backend"
  cache = true

    [servers.locations.headers]
    Host = "$host"
    X-Real-IP = "$remote_addr"
    X-Forwarded-For = "$proxy_add_x_forwarded_for"

[[upstreams]]
name = "backend"
strategy = "round_robin"
servers = ["127.0.0.1:3000", "127.0.0.1:3001"]

[cache]
enabled = true
memory_max_size = "64m"
default_ttl = "60s"
stale_while_revalidate = "30s"
stale_if_error = "5s"

[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "${env:JUL_ADMIN_TOKEN}"
console = true
history_dir = "./jul-data/config-history"
history_keep = 50
plugin_upload_dir = "./jul-data/plugins"
# plugin_upload_enabled defaults to false. Set to true only if you need WASM upload.
plugin_upload_enabled = false
plugin_upload_max_size = 32

```

---

## Strict TOML decoding and compatibility aliases

Jul.IA rejects unknown TOML fields in every path that uses the canonical parser. A misspelled security, routing, TLS or policy key is a fatal configuration error rather than a silent no-op. Errors include contextual field information where the TOML decoder exposes it.

The historical singular `server_name` key remains the one documented compatibility alias: it is accepted, canonicalized immediately to `server_names`, and never emitted by `jul fmt`/marshal. Setting both forms is rejected.

Known fields are also fail-closed. Jul.IA distinguishes three cases:

- **omitted** — apply the documented default;
- **explicit zero/disabled value** — apply that field's documented zero semantics;
- **explicit invalid value** — reject the whole candidate without writing or staging it.

Enums are case-sensitive and use the exact lowercase spellings shown in this
reference. `worker_threads` accepts only `auto` or a canonical positive base-10
integer. Negative durations/sizes, invalid HTTP statuses, out-of-range values,
and sizes that overflow `int64` are rejected before runtime construction. The
same validator governs startup, `jul check`, `jul lint`, `jul fmt`, raw and
structured apply/preview, planned-restart staging, rollback, and importer output.

The machine-readable [configuration value contract](config-value-contract.json)
records every public numeric leaf plus every enum/grammar leaf, including its
bounds, allowed values, zero semantics, and activation condition. A schema drift
test fails when a new public scalar is added without an audited disposition.

---

## `[global]`

The `[global]` block controls process-wide settings. Lifecycle is field-specific: some values are hot, some are startup-bound, and authority changes are deliberately restart-required. The generated [lifecycle reference](generated/config-lifecycle.md) is authoritative; this section explains meaning and workflow rather than duplicating every disposition.

```toml
[global]
log_level = "info"
log_format = "json"
shutdown_timeout = "30s"
reload_timeout = "10s"
redact_min_secret_length = 4
config_authority = "managed"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `worker_threads` | string | Exact lowercase `"auto"` (default) or a canonical positive base-10 integer (`1`, `2`, …); whitespace, signs, zero, fractions, overflow, and other spellings are invalid |
| `log_level` | string | Exact lowercase `debug`, `info` (default), `warn`, or `error`; any other explicit value is invalid |
| `log_format` | string | Exact lowercase `text` (human-readable, default) or `json`; invalid values are rejected rather than falling back to text |
| `access_log` / `error_log` | string | Deprecated compatibility fields; accepted but ignored by the current runtime. Configure access records under `[observability.access_log]`; application logs use the process logger. |
| `shutdown_timeout` | duration | Grace period to drain in-flight requests on shutdown (also bounds the HTTP/3 drain) |
| `reload_timeout` | duration | Maximum duration for a configuration reload before it is reported as `timed_out`. Zero or omitted defaults to 10s. The timeout is advisory: the swap still completes, but a warning is logged and the apply response includes `previous_reload.timed_out: true`. The Console surfaces this as a distinct "Applied — reload exceeded the configured timeout" warning so the operator knows to investigate slow reload paths (WAF rule compilation, WASM plugin loading, large config) or raise this value. See [reload-semantics.md](reload-semantics.md) |
| `redact_min_secret_length` | int | Shortest resolved secret value masked from logs; `0` uses the default (4). Lower it (down to 1) for short secrets, accepting possible masking of incidental log text |
| `config_authority` | string | Who owns configuration persistence and drift detection: `managed` (Jul.IA owns the file; the Console/API may write it) or `file_owned` (an external file or GitOps pipeline owns it; every mutating admin endpoint is refused). `controller_owned` is reserved and rejected. **Omitted resolves to `file_owned`** — a fixed default that is never derived from `[admin].enabled` or any other field. Restart-required; can only change through `stage_restart`. See [reload-semantics.md](reload-semantics.md#configuration-authority-managed-vs-file-owned) and [deployment.md](deployment.md#configuration-authority) |

### `[global.inspection]`

These process-wide settings configure the inspection governor:
the [runnable example](../examples/inspection-governor/jul.toml) passes
`jul check -config examples/inspection-governor/jul.toml`.

```toml
[global.inspection]
mode = "enforce"
max_buffered_bytes = "256m"
max_concurrent_evaluations = 0
evaluation_queue_timeout = "1s"
body_timeout = "60s"
max_response_header_bytes = "64k"
```

| Key | Type | Default and validation |
| --- | --- | --- |
| `mode` | string | `enforce` (default) or `observe`; other values are rejected |
| `max_buffered_bytes` | size | `256m` (256 MiB); must be positive. In `enforce` mode it must also fit the largest single-request worst-case charge of any inspected (WAF or plugin) route; `observe` only warns. Uninspected configurations have no minimum |
| `max_guest_capacity_bytes` | size | `1g` (1 GiB); positive process-wide ceiling for page-rounded logical reservations of Jul-managed starting/live plugin instances across names and generations. This is not a hard bound on engine-retained memory, process heap or RSS. At 64 guest tickets with unresolved teardown, new reservations are refused even in observe mode |
| `max_response_header_bytes` | size | `64k` (64 KiB); positive accounting ceiling for decoded response-header names and values plus 64 bytes per field occurrence; may be raised, but not disabled. Enforce refuses an oversized WAF response before inspection; observe records the decision |
| `max_concurrent_evaluations` | int | `0` means auto, resolved from the configured `worker_threads` value or the startup container-aware `GOMAXPROCS`; explicit values are 1–1024 |
| `evaluation_queue_timeout` | duration | `1s`; 0 disables waiting; explicit values are 0–10s |
| `body_timeout` | duration | `60s`; explicit `0s` disables it; negative values are rejected |

The limits have process scope and hot-reload together. A reload publishes the
complete limit set without recreating the governor or resetting its counters;
automatic slots resolve against the candidate `worker_threads` value, or the
startup `GOMAXPROCS` when worker threads are `auto`. Limits-only changes do
not rebuild plugin instances. Other reload candidates warm against the
currently published guest ceiling, not an increase in the candidate.

The status API marks request-path integration as `partial`. The governor
accounts the implemented plugin and WAF request/response work. The guest
capacity limit reserves page-rounded ceilings for Jul-managed starting/live
instances; it is not a hard bound on engine-retained references, heap or RSS.
With stock Coraza, Jul also fails closed when public request-body processing
results expose a body-processing error before dispatch. That generic signal
does not identify the underlying I/O cause and cannot enforce exact aggregate
temporary-file quotas or detect failures the engine does not expose.

In `enforce` mode, governor saturation refuses governed work with `503` plus
`Retry-After: 1`; a stalled body upload can answer `408` once `body_timeout`
has passed since the first read. `observe` records would-refuse decisions
without governor-driven refusal; audit records can still be dropped under
output saturation. See [Plugins](plugins.md#inspection-governor),
[WAF](waf.md) and [ADR 0032](adr/0032-aggregate-inspection-resource-governor.md)
for the exact boundaries.

`jul check`, startup, reload and admin apply compute each inspected route's
worst-case single-request charge from the compiled WAF limits, plugin limits
and imports, and the listener's `max_header_bytes`. A shortfall names the route
and its largest terms. The default CRS route needs about 246.7 MiB; with
otherwise default limits, a WAF `request_body_limit` above 327 KiB needs a
larger `max_buffered_bytes` (1 MiB needs about 288.7 MiB), as does a default
WAF route that also runs a response-generating plugin (about 270.7 MiB). Raise the budget,
lower that route's limits, or use `mode = "observe"` while sizing. R3 reserves
an estimate based on measured header shape before WAF ingestion; the 64 KiB
ceiling is a compatibility policy default, not an experimentally established
optimum. See
[ADR 0032](adr/0032-aggregate-inspection-resource-governor.md#minimum-budget-rule).

The legacy `[global].access_log` / `error_log` values are known no-ops retained for compatibility in the current major version. They emit lint warnings, do not cause a restart, and do not select a sink. Use `[observability.access_log].enabled` and `sinks` for request records; route process stderr through the service supervisor.

Durations use Go syntax: `30s`, `5m`, `1h`. Sizes use `512k`, `1m`,
`512m`, etc. Values must fit the signed 64-bit representation used by the
runtime; parsing rejects overflow before unit multiplication. Zero is accepted
only with the meaning documented for the specific field.

Run `jul check -config server.toml` before deployment for structural validation,
stateless runtime preflight, and an immediate-close check of configured static
roots. WAF policies compile in read-only dry-run mode without creating or
opening `SecAuditLog`, `SecDebugLog`, or `SecUploadDir` files on disk, while
enforcing the governed audit-writer and formatter contract, and resolved
`${env:...}` / `${file:...}` secret values are redacted from both text and
`-json` preflight diagnostics. The `-skip-static-roots` option is for validating templates whose content
directories have not been provisioned; it weakens the deployment check. Neither
form binds listeners or probes live backends. `jul lint` adds advisory
best-practice findings; it never
downgrades a runtime-invalid value to a warning. `jul fmt` validates before
printing or writing canonical TOML, so formatting cannot persist an invalid
candidate.

The static-root check is a post-v2.0.0 development change. The published
v2.0.0 binary does not open static roots during `jul check`; verify their
presence and access separately before starting that package.

### Structured sparse global operations

The structured patch API supports three process-wide operations:

- `global_set` for `worker_threads`, `log_level`, `log_format`,
  `shutdown_timeout`, `reload_timeout`, and `redact_min_secret_length`
  and the supported `[global.inspection]` fields (`mode`, both byte ceilings,
  evaluation slots, queue timeout, and body timeout)
  (`config_authority` is intentionally excluded: it changes persistence
  ownership and may only move through `stage_restart` as a complete
  candidate, never a sparse hot field);
- `compression_set` for every field in `[compression]`;
- `rate_limit_global_set` for `enabled`, `key`, `rate`, `burst`, and
  listener-global `max_conns`.

Each payload is required and must contain at least one field. Omitted fields
preserve the current value; explicit false, zero, empty string, and empty arrays
are supplied values. Lists are copied before they enter candidate state. Every
supplied field is parsed and validated against a copy, and the target block is
assigned only after the whole operation succeeds. The ordered batch executor
then marshals, reparses, applies canonical defaults, validates the complete
candidate, performs build-tag preflight, computes the diff, and classifies the
whole candidate through the lifecycle registry.

`route_set_rate_limit` and `rate_limit_global_set` deliberately share the public
`rate_limit` JSON key. The `op` discriminator selects the contract: route
patches retain their established complete-replacement behavior and reject
`max_conns`; the global operation is sparse and accepts it.

Operation summaries are deterministic field-name lists and never contain
configured values. `global.log_format` is hot-reloadable (#91): the slog handler
encoding swaps atomically on the next successful reload without rebuilding the
logger. `max_conns` is hot (#106): the stable listener admission limiter publishes
the candidate cap in place for retained listeners, newly staged listeners start
with that cap, and existing admitted connections are never terminated. Mixed hot/restart batches stage the whole
candidate. A `reload_timeout` change uses the currently serving timeout for that
transaction and governs later transactions only.

The structured global operations and matching Global/Traffic Controls Console forms are shipped. Guided editors and raw TOML remain supported surfaces over the same server-side validation, lifecycle and apply engine.

## Configuration apply modes

The admin API `POST /api/config/apply` accepts an optional `?mode=` query
parameter that controls how a valid candidate is applied:

| Mode | Description |
| ---- | ----------- |
| `hot` (default) | Validates, persists, and immediately triggers a live reload. Restart-required changes are rejected with `restart_required: true` and `can_stage: true`; nothing is written. |
| `stage_restart` | Validates and persists the candidate without triggering a live reload. The running process continues serving the previous configuration. The candidate takes effect on the next process restart. Use this mode whenever preview reports `restart_required` — for example `global.config_authority`, cache backend identity (`cache.enabled` / `cache.disk_path`), tracing pipeline identity leaves (not hot `sample_ratio`), ACME manager/account/challenge identity policy (not hot `ocsp_stapling`), admin structural resources such as `history_dir`, or retained-listener bind-time settings. Do not infer lifecycle from the subsystem name; the generated lifecycle registry is field-specific. |

When a candidate is staged:

- `GET /api/config/pending-restart` returns the structured staging state
  (staged version, serving version, pending subsystems, discard availability).
- `POST /api/config/pending-restart/discard` atomically restores the previous
  configuration and clears the staged state. The running process is unaffected.
- Hot applies are refused with `HTTP 409` until the staged candidate is
  discarded or the process is restarted.

See [reload-semantics.md](reload-semantics.md#planned-restart-staging) for the
crash-consistent staging order and reconciliation rules.

---

## `[[servers]]`

A `[[servers]]` block defines a virtual host bound to a single listen address.
You can repeat the table to run multiple listeners (e.g. HTTP on `:80` and HTTPS
on `:443`). Each server matches incoming requests by `Host` header
(`server_names`) or falls back to the default server for that address.

```toml
[[servers]]
listen = "0.0.0.0:8080"
server_names = ["api.example.com"]
client_max_body_size = "8m"
read_timeout = "60s"
write_timeout = "60s"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://api_pool"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `listen` | string | Bind address, e.g. `0.0.0.0:8080` or `127.0.0.1:443` |
| `server_names` | []string | Host names matched against the `Host` header |
| `locations` | array | One or more `[[servers.locations]]` blocks |
| `tls` | table | TLS settings (see [TLS](#tls)) |
| `client_max_body_size` | size | Maximum request body (per-server default) |
| `max_header_bytes` | size | Maximum request header size (default 1 MiB) |
| `read_header_timeout` | duration | Time allowed to read request headers |
| `read_timeout` / `write_timeout` | duration | Hard request/response caps (off by default so SSE/WebSocket/large transfers are not severed) |
| `send_timeout` | duration | HTTP/1.1 connection-write inactivity bound; HTTP/2/3 per-stream operation bound. `0` (default) disables it. Hot-reloadable per virtual host, with an optional location override |
| `idle_timeout` | duration | Keep-alive idle timeout |
| `access_log` / `error_log` | string | Deprecated compatibility fields; accepted and linted but ignored. Use the global `[observability.access_log]` block and the process logger instead. |
| `error_pages` | table | Map of status code → file path or redirect URL |
| `redirect_https` | int | On an HTTP server, redirect to HTTPS with this status (`301` or `308`) |
| `h2c` | bool | On a plaintext listener, also accept cleartext HTTP/2 (h2c) for native gRPC clients without TLS; ignored on a TLS listener (HTTP/2 is negotiated via ALPN) |
| `client_address` | table | Trusted-proxy policy for deriving the canonical client address (see [Client address and trusted proxies](#client-address-and-trusted-proxies)) |

With Go 1.27, HTTP/1 and the bundled HTTP/2 server additionally apply the
stdlib's 500 header-value count limit. `max_header_bytes` controls bytes, not
this count; increasing it does not permit more values. See
[toolchain compatibility](compatibility.md#supported-build-toolchain-and-platforms)
for the counting rules and protocol scope.

### Fields resolved once per listen address

`send_timeout` is not a socket setting: the matched virtual host selects its
value, and a location may override it. Omitted location values inherit;
explicit `send_timeout = "0s"` disables the inactivity bound. Negative values
are rejected. See [downstream write inactivity](core-http.md#downstream-write-inactivity)
for protocol behavior and the separate absolute `write_timeout` cap.

Several `[[servers]]` fields describe the **socket**, not the virtual host, so
when two blocks share a `listen` value the listener resolves them once:

| Field | Rule when blocks disagree |
| --- | --- |
| `read_header_timeout`, `read_timeout`, `write_timeout`, `idle_timeout`, `max_header_bytes` | the **first** block on the address wins; later values are discarded |
| `h2c`, `http3.enabled` | **any** block enabling it turns it on for the whole address; a sibling cannot opt out |
| `http3.alt_svc_max_age` | taken from the first HTTP/3-enabled block on the address |

`jul lint` warns when blocks sharing a listener declare **different** explicit
values for any of these, naming both the winning block and the ignored one. It
is a warning rather than an error because the behaviour is long-standing and
some configurations rely on it; a configuration that agrees, or that leaves the
field unset in all but one block, is silent.

One case is deliberately not reported: when the *winning* block's value equals
the documented default. Defaults are filled in while the configuration is
loaded, so at that point a block that spelled the default out is
indistinguishable from one that never mentioned the field — and warning about
fields nobody wrote would be worse than missing this case.

Everything else under `[[servers]]` is per virtual host. In particular
`client_max_body_size` is applied by the router from the **matched** block, so
two vhosts on one listener may legitimately differ. `client_address` is the one
listener-scoped field whose divergence is a hard **error**, because it is a
security boundary — see
[Client address and trusted proxies](#client-address-and-trusted-proxies).

---

## Client address and trusted proxies

Jul answers every IP-based question — CIDR authentication, rate-limit keys, WAF
source address, access logs, forwarding headers — with one canonical client
address. By default that address is the immediate transport peer: no forwarding
header is believed. This block is how an operator says which proxies may assert
something different.

```toml
[[servers]]
listen = ":443"

[servers.client_address]
trusted_proxies   = ["10.0.0.0/8", "2001:db8:100::/48"]
forwarded_headers = ["x-forwarded-for"]
max_hops          = 16
```

| Key | Type | Default | Description |
| --- | ---- | ------- | ----------- |
| `trusted_proxies` | []string | empty | CIDR prefixes, or bare addresses meaning a single host, whose forwarding headers are believed. Prefixes must be canonical (host bits clear): `10.0.0.0/8`, not `10.1.2.3/8`. |
| `forwarded_headers` | []string | `["x-forwarded-for"]` | **Required when `trusted_proxies` is set.** Ordered preference; the first header present on the request is the only one used. An explicitly empty list (`[]`) disables both, keeping peer-only identity even for a trusted peer. |
| `max_hops` | int | `16` | Maximum asserted hops in a chain. A longer chain fails closed to the transport peer. Maximum 255. |

**List only headers your proxy overwrites.** Trusting a proxy means trusting what
it *writes*, not everything it *forwards*. Almost every proxy — nginx, HAProxy,
Cloudflare, CloudFront, ALB, ingress-nginx — writes `X-Forwarded-For` and passes
RFC 7239 `Forwarded` through untouched, so a client behind one of them can send
its own `Forwarded` header. If Jul believed that header it would believe the
client, and the trust boundary would be gone. That is why `x-forwarded-for` is
the default, why `forwarded_headers` must be stated explicitly once a proxy is
trusted, and why `jul lint` warns when `forwarded` is enabled. Enable it only if
you have confirmed your proxy overwrites `Forwarded` on every request.

**`trusted_proxies` is a security boundary.** Every address it covers may claim
any client address, and that claim flows into authentication, rate limiting, the
WAF and the audit trail. List the addresses of proxies you actually operate and
nothing else. There are deliberately no shorthands (`private`, `rfc1918`, cloud
provider lists): they encourage exactly the over-broad trust this policy exists
to bound. `jul lint` warns when an entry covers the whole address space.

### How the client address is derived

1. The direct socket peer is parsed and always retained.
2. If the peer is not in `trusted_proxies`, every asserted header is ignored and
   the peer is the client.
3. Otherwise the first configured header present on the request is selected.
   `Forwarded` (RFC 7239) and `X-Forwarded-For` chains are never merged.
4. The selected chain is walked right to left, discarding hops that are
   themselves trusted proxies.
5. The first untrusted valid address is the canonical client.
6. If every asserted hop is trusted, the leftmost asserted address is used.
7. Malformed, oversized, ambiguous or over-`max_hops` input fails **closed** to
   the direct peer; a bounded, rate-limited warning is logged. Obfuscated
   identifiers (`for=_hidden`), `unknown`, hostnames and invalid addresses are
   never canonical clients, and no DNS lookup happens at any point.

A spoofed left-hand entry therefore cannot win: with
`X-Forwarded-For: 127.0.0.1, 198.51.100.9, 10.8.8.8` from a trusted `10.0.0.0/8`
peer, the client is `198.51.100.9` — the first hop the trusted proxies did not
vouch for. The attacker-supplied `127.0.0.1` is never reached.

### One policy per listen address

Server blocks are selected by the `Host` header, but the client address is
derived **before** routing. A policy chosen after virtual-host selection would
let an attacker pick the trust policy applied to their own request by choosing a
`Host`. Therefore every `[[servers]]` block that shares a `listen` value must
declare the same effective `client_address` policy; validation rejects the
configuration otherwise:

```
servers[1].client_address: {trusted_proxies=[] ...} differs from
servers[0].client_address: {trusted_proxies=[10.0.0.0/8] ...}; client identity is
derived per listen address before the Host header selects a server block, so
every block sharing listen ":443" must declare the same policy
```

Prefix listing order, duplicate entries and spelling out a default value do not
count as a difference; anything that changes the trust actually applied does.

### Scope

The policy applies to HTTP/1.1, HTTP/2 and HTTP/3 on that listener — one
middleware chain serves all three. It does **not** apply to the admin listener,
which keeps peer-only identity by design.

`[[stream]]` L4 proxying derives identity under the same boundaries but with its
own configuration: the socket peer is always the transport peer, and an inbound
PROXY-protocol header is believed only from a declared
[`trusted_proxies`](stream-proxy.md) entry on that stream block. It never feeds
the HTTP canonical identity. See [known limitations](known-limitations.md).

`X-Real-IP` is not supported: it carries a single address with no chain, so it
cannot be evaluated against a trust boundary.

### PROXY protocol on an HTTP listener

A TCP load balancer that preserves the client with the PROXY protocol rather
than a forwarding header — AWS NLB, GCP TCP LB, HAProxy in TCP mode — sets
`proxy_protocol` on the listener:

```toml
[[servers]]
listen = ":443"
proxy_protocol = "in"

[servers.client_address]
trusted_proxies   = ["10.0.0.0/8"]   # the balancers, required
forwarded_headers = ["x-forwarded-for"]
```

The advertised address becomes the listener's transport peer, so everything
above it — CIDR authentication, rate limiting, the WAF, logs, the chain sent
upstream — behaves exactly as for a direct connection. A CDN in front of the
balancer still works: the balancer reports the CDN as the peer, and if that
address is in `trusted_proxies` the CDN's `X-Forwarded-For` is then read on top.
The two mechanisms compose rather than compete.

`trusted_proxies` is **required**: the header is an assertion, and a connection
from an address outside the set is refused rather than served on its own
address. Only ingest is offered; emitting …12699 tokens truncated…ult `Restricted`) |

`[servers.locations.auth.jwt]` — JWT bearer tokens validated against a JWKS endpoint:

| Key | Type | Description |
| --- | ---- | ----------- |
| `jwks_url` | string | **HTTPS** URL of the issuer's JWKS document (required); keys are cached and refreshed. A host naming a configured upstream is load-balanced |
| `timeout` | duration | Bounds one JWKS fetch; `0` (default) means 10s. Max 60s |
| `issuer` | string | When set, the token's `iss` claim must match |
| `audience` | string | When set, the token's `aud` claim must contain this value |
| `algorithms` | []string | Allowed signing algorithms (default `RS256/384/512`, `ES256/384/512`, `PS256/384/512`). Symmetric (`HS*`) and `none` are always rejected |

`[servers.locations.auth.forward_auth]` — delegate the decision to an external service:

| Key | Type | Description |
| --- | ---- | ----------- |
| `url` | string | `http(s)` URL of the auth service. The request is mirrored with `X-Forwarded-Method/Uri/Host` |
| `auth_response_headers` | []string | Response headers copied onto the upstream request on a 2xx decision |
| `timeout` | duration | Bounds one forward-auth subrequest; `0` (default) means 10s. Max 60s. A dependency that cannot be reached **denies**, never allows |

---

## `[admin]`

The admin endpoint provides runtime observability and operational control:
Prometheus metrics (`/metrics`), health (`/health`), config history/rollback,
and the optional web console dashboard. Bind it to loopback in production and
protect it with a bearer token.

The console requires the `console` build tag: `go build -tags console ./cmd/jul`.

```toml
[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "${env:JUL_ADMIN_TOKEN}"
console = true
history_dir = "./jul-data/config-history"
history_keep = 50
plugin_upload_dir = "./jul-data/plugins"
# plugin_upload_enabled defaults to false. Set to true only if you need WASM upload.
plugin_upload_enabled = false
plugin_upload_max_size = 32
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Master switch |
| `listen` | string | Bind address — keep it on loopback (e.g. `127.0.0.1:9090`) |
| `token` | string | When set, requires `Authorization: Bearer <token>` |
| `console` | bool | Serve the web console dashboard at the admin root (default `true`; requires `console` build tag) |
| `history_dir` | string | Directory for configuration snapshots used by the console history/rollback panel |
| `history_keep` | int | Maximum number of configuration snapshots to retain; older ones are pruned (default `50`) |
| `plugin_upload_dir` | string | Directory for uploaded `.wasm` modules from the Console Plugins panel (default `./jul-data/plugins`) |
| `plugin_upload_enabled` | bool | Default `false`; set `true` to enable the `.wasm` upload endpoint. Also requires positive `plugin_upload_max_size`. |
| `plugin_upload_max_size` | int | Maximum `.wasm` upload size in megabytes (default `32`) |
| `pprof` | bool | Default `true`. The runtime profiler (`/debug/pprof/`) is already gated behind the `admin:manage` permission and the secure-transport gate; set `false` to remove the surface entirely for a production deployment that does not want it present regardless of credential compromise. |

### `[admin.tls]`

Terminates the admin listener with an operator-supplied certificate instead of
plaintext (#336), reusing the same certificate-rotation seam as
[`servers.*.tls`](#tls): certificate content and same-path rotation
hot-apply, with no rebind and no dropped connection. There is no ACME option
here — an operator-supplied certificate is the bounded starting point.
Enabling or disabling it is a structural transition and requires a restart,
exactly like `servers.*.tls.enabled`.

```toml
[admin.tls]
enabled = true
cert = "/etc/jul/admin-cert.pem"
key = "/etc/jul/admin-key.pem"
min_version = "1.3"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Terminate the admin listener with TLS instead of plaintext. Restart-required. |
| `cert` | string | Path to the PEM certificate file. Content and same-path rotation hot-apply. |
| `key` | string | Path to the PEM private key matching `cert`. Content and same-path rotation hot-apply. |
| `min_version` | string | `"1.2"` (default) or `"1.3"`. Restart-required. |

A malformed or missing certificate/key pair is rejected before the candidate
configuration is persisted or applied. Binding off-loopback without `[admin.tls]`
enabled produces a `jul lint` warning (L7); binding off-loopback with TLS
configured is a supported configuration.
An off-loopback admin listener also requires a token or enabled RBAC;
`jul check` rejects TLS-only remote administration without API credentials.

#### `[admin.tls.client_auth]`

Optionally requires or requests a client certificate on the admin listener,
reusing [`servers.*.tls.client_auth`](#mutual-tls-client-certificates)'s exact
vocabulary and validation directly rather than a second one. It **composes
with — does not replace —** the bearer-token/RBAC layer: the handshake itself
gates the connection, and every request that reaches the handler still goes
through the normal auth chokepoint, so a valid client certificate never
bypasses the token or RBAC check and a valid token never bypasses the
certificate requirement. The admin listener's client-auth block remains
restart-required. Data-plane `servers.*.tls.client_auth` policy and CA/CRL
content are hot-reloadable on retained TLS listeners on post-v2.0.0 `main`
(#486; Beta); see [mTLS](mtls.md#operational-notes).

```toml
[admin.tls.client_auth]
mode = "require"
ca_file = "/etc/jul/admin-clients-ca.pem"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `mode` | string | `"none"` (default), `"request"`, or `"require"`. Restart-required. |
| `ca_file` | string | PEM bundle of CAs client certificates are verified against. Required unless `mode` is `"none"`. Content and same-path rotation are captured at restart. |
| `verify_san` | list of string | Optional allow-list of subject alternative names. |
| `crl_file` | string | Optional PEM/DER certificate revocation list, verified against `ca_file`. |
| `forward_certificate` | string | Must stay `"none"` (the default): the admin API has no backend to forward a client certificate to. Set to anything else and validation rejects the configuration. |

---

## `[observability.tracing]`

OpenTelemetry distributed tracing exports request spans to an OTLP collector,
making it easy to diagnose latency across proxy hops, cache hits, and upstream
calls. Tracing is disabled by default and requires a binary built with the
`otel` build tag.

The tracing provider/exporter pipeline is created once at boot, but #99 makes
`observability.tracing.sample_ratio` hot-reloadable. A successful Publish atomically
updates only the stable ParentBased sampler's root ratio; new root spans use the new
ratio while parent decisions and already-started traces remain unchanged. `enabled`,
`exporter`, `endpoint`, `service_name`, and `insecure` remain deliberately
restart-required and take effect only after a process restart. See
[hot-reload strategy](hot-reload-strategy.md).

```toml
[observability.tracing]
enabled = true
exporter = "otlp-grpc"
endpoint = "otel-collector:4317"
sample_ratio = 0.1
service_name = "jul-gateway"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Master switch (default `false`) |
| `exporter` | string | OTLP transport: `otlp-grpc` (default) or `otlp-http` |
| `endpoint` | string | Collector address: `host:port` for gRPC, URL/host for HTTP. Required when enabled |
| `sample_ratio` | float | Head-sampling probability for root spans, `0`..`1` (defaults to `1.0`) |
| `service_name` | string | Resource `service.name` (defaults to `jul`) |
| `insecure` | bool | Export over plaintext instead of TLS (default `false`) |

---

## `[observability.metrics]`

Tune the Prometheus metrics exposed at the admin `/metrics` endpoint. These
metrics cover HTTP requests, cache events, upstream health, rate limiting, and
more. No build tag is required.

Optional labels are off by default. Enabled host labels use the matched
server's primary configured name or `_other`, never raw request Host values.

```toml
[observability.metrics]
host_label = false
route_label = false
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `host_label` | bool | Enable configuration-bounded host labels; disabled values are empty (default `false`). Hot-reloadable |
| `route_label` | bool | Add route ID labels to HTTP request, latency and response-byte families (default `false`). Requires restart because collector dimensions change |

Locations without durable IDs use `_unidentified`; unmatched requests use
`_unmatched`. Successful publication updates allowed label inventory and prunes
retired series. See [per-route HTTP metrics](observability.md#per-route-http-metrics)
for counter continuity, schemas and the selected-route Console chart.

Every other metric label is bounded by construction — the request `method` is
folded to a fixed set (unknown tokens become `other`), and no request path,
query, client IP, or user-agent is ever a label. See the full
[label-cardinality policy and relabel cookbook](core-http.md#metrics) for the
authoritative inventory and scale guidance.

---

## `[observability.access_log]`

Control where the HTTP access log is written. You can send logs to `stdout`, a
rotating file, or the local syslog daemon (Unix only). This is useful for
shipping logs to SIEM or audit systems without external agents.

No build tag required.

```toml
[observability.access_log]
enabled = true
sinks = ["stdout", "file"]
file = "/var/log/jul/access.log"
format = "json"
rotate_max_mb = 500
rotate_keep = 14
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Emit request access records. Omitted defaults to `true`; explicit `false` disables stdout/file/syslog and the Console access-record tail only. |
| `sinks` | []string | Destinations: any of `stdout`, `file`, `syslog`. Omitted defaults to `["stdout"]`; an explicit empty list is invalid while enabled. |
| `file` | string | Access-log file path. Required whenever `file` is listed, including dormant disabled configuration. |
| `format` | string | Encoding of the `file` and `syslog` sinks: `text` (logfmt, default) or `json`. The `stdout` sink always follows `[global].log_format`. |
| `rotate_max_mb` | int | File size in MB at which the file rotates (default `100`). |
| `rotate_keep` | int | Maximum number of rotated files to retain (default `7`). |

When `enabled = false`, Jul opens no access-log file or syslog resource and emits no request access records to the Console tail. Process/application, reload, security/WAF, audit, health, metrics, and tracing output remain independent. Sink details remain stored and validated while dormant so re-enabling is deterministic.

The `syslog` sink uses the local system log and is **not supported on Windows**. Every field in this block hot-applies (#98): a candidate sink generation is built and validated before Publish, then committed with the new handler generation, and the previous generation's file/syslog resources close only after its own in-flight requests drain. The permanent Console Operations-Log tail is never recreated by an access-log change.

---

## TLS

TLS is configured per server block. Jul supports TLS 1.2 and 1.3, SNI
certificate selection, and dynamic certificate selection at listener startup.
Static `cert`/`key` rotation on an already-bound listener hot-applies, without a
rebind or dropped connections (#100); an ACME domain-set or issuer change still
requires a process restart. Use `redirect_https` on a plain HTTP server to force clients onto HTTPS.

```toml
[[servers]]
listen = "0.0.0.0:8443"
server_names = ["example.com"]

  [servers.tls]
  enabled = true
  cert = "/etc/jul/tls/example.crt"
  key  = "/etc/jul/tls/example.key"
  min_version = "1.2"   # "1.2" or "1.3"
```

To force HTTPS, add an HTTP server block with `redirect_https = 308`:

```toml
[[servers]]
listen = "0.0.0.0:80"
server_names = ["example.com"]
redirect_https = 308
```

### Mutual TLS (client certificates)

Jul can authenticate the *client* by its certificate. With
`[servers.tls.client_auth]` it verifies the certificate against a CA bundle,
optionally checks a CRL and a SAN allow-list, and exposes the verified identity
to upstreams as `$ssl_client_*` proxy variables.

```toml
[[servers]]
listen = "0.0.0.0:443"
server_names = ["api.example.com"]

  [servers.tls]
  enabled = true
  cert = "/etc/jul/server.crt"
  key  = "/etc/jul/server.key"

    [servers.tls.client_auth]
    mode = "require"
    ca_file = "/etc/jul/clients-ca.pem"

  [[servers.locations]]
  match = { type = "prefix", path = "/api" }
  proxy_pass = "http://127.0.0.1:9000"
  require_client_cert = true
    [servers.locations.headers]
    X-Client-CN = "$ssl_client_cn"
```

The full reference lives in [docs/mtls.md](mtls.md).

---

## Automatic HTTPS (ACME)

Jul can obtain and renew certificates automatically from an ACME certificate
authority (Let's Encrypt by default) using **HTTP-01**, **TLS-ALPN-01**, or
**DNS-01** (RFC 2136 with TSIG). This eliminates manual certificate
provisioning and renewal.
This feature is gated behind the `acme` build tag.

```bash
go build -tags acme -o jul ./cmd/jul
```

Configure it under `[servers.tls.acme]` on a `:443` server block. For the
HTTP-01 example below, keep a plain `:80` block running for the challenge:

```toml
[[servers]]
listen = "0.0.0.0:443"
server_names = ["example.com", "www.example.com"]

  [servers.tls.acme]
  enabled = true
  email = "ops@example.com"
  ca = "letsencrypt-staging"
  challenge = "http-01"
  cache_dir = "./jul-data/certs"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv/www/example"

[[servers]]
listen = "0.0.0.0:80"
server_names = ["example.com", "www.example.com"]
redirect_https = 308
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Turn on ACME for this server block |
| `email` | string | **Required.** ACME account contact address |
| `ca` | string | `letsencrypt-staging` (default), `letsencrypt`, or a custom `https://` directory URL |
| `domains` | []string | Certificate host names; defaults to `server_names` |
| `challenge` | string | `http-01` (default), `tls-alpn-01`, or `dns-01` |
| `dns_provider` | string | Required for DNS-01: `rfc2136`; absent for other challenges |
| `rfc2136` | table | DNS server/zone, TSIG key name and secret reference, and bounded propagation settings; see [TLS/ACME](tls-acme.md#dns-01-with-rfc-2136-and-tsig) |
| `cache_dir` | string | Directory where issued certificates are cached (default `./jul-data/certs`) |
| `ocsp_stapling` | bool | Staple OCSP responses onto served certificates (default `true`) |

- The **default CA is staging** (untrusted certificates, generous rate limits).
  Switch to `ca = "letsencrypt"` only after staging works end to end.
- A single listener address may not mix ACME and static `cert`/`key` server
  blocks; validation rejects that.
- The ACME domain set and provider/credential selection are fixed at startup:
  enabling ACME, adding domains or changing those settings needs a restart.
- DNS-01 requires listener `server_names`, a scoped TSIG secret reference and
  an authoritative server. It does not activate HTTP-01 or TLS-ALPN-01.
  ECDSA P-256 and RSA-2048 variants are issued and renewed separately and
  selected automatically for compatible clients.
- Certificate expiry and renewals are exported as `jul_tls_cert_expiry_seconds`
  and `jul_acme_renewals_total`.

See [examples/auto-https](../examples/auto-https) and the
[DNS-01 + mTLS example](../testdata/acme-dns-mtls.toml).

---

## HTTP/3 (QUIC)

Add a `[servers.http3]` block to a **TLS-enabled** server to also serve HTTP/3
over QUIC on the same address (UDP), sharing the same TLS certificate. Clients
discover it via an `Alt-Svc` response header. This requires the `http3` build
tag.

```bash
go build -tags http3 -o jul ./cmd/jul
```

```toml
[[servers]]
listen = "0.0.0.0:443"
server_names = ["example.com"]

  [servers.tls]
  enabled = true
  cert = "/etc/jul/tls/example.crt"
  key = "/etc/jul/tls/example.key"

  [servers.http3]
  enabled = true
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `enabled` | bool | Turn on the HTTP/3 listener for this server block |
| `alt_svc_max_age` | int | `Alt-Svc` advertisement lifetime in seconds (default `86400`) |

Notes:

- **TLS is required.** QUIC mandates TLS 1.3; validation rejects `http3` on a
  plain listener.
- **Open the UDP port.** HTTP/3 listens on UDP at the same port as TCP.
- **Shared certificates, including renewals.** Static-cert reload or ACME
  renewal applies to HTTP/3 automatically.
- **WebSocket upstream protocol is selected per upstream.** HTTP/1.1 remains
  the default. Native HTTP/3 WebSocket upstreams are opt-in with
  `websocket_upstream_protocol = "http3"`; native HTTP/2 WebSocket upstreams
  are not supported. HTTP/2 Extended CONNECT advertisement requires
  `GODEBUG=http2xconnect=1` before startup; HTTP/3 advertisement requires an
  `-tags http3` build and an enabled HTTP/3 listener. See
  [WebSocket upstream protocol](upstreams.md#websocket-upstream-protocol) and
  [HTTP/3 limitations](http3.md#known-limitations).
- Settings are fixed at startup; changing them needs a restart.

---

## `[plugins.<name>]`

> Requires a binary built with `-tags wasmplugins`.

The WebAssembly plugin runtime lets you extend Jul without recompiling the
server. Each entry under `[plugins]` declares one Wasm module by name.
Plugins can act as middleware (wrapping a location) or as a terminal handler (replacing
a location action). Capabilities — KV store, outbound HTTP fetch — are disabled
by default and granted explicitly per plugin for security.

```toml
[plugins.header-inject]
path = "./plugins/header-inject.wasm"
type = "middleware"
memory_limit = "16m"
timeout = "100ms"
config = { header = "X-Plugin", value = "header-inject" }

[plugins.kv-counter]
path = "./plugins/kv-counter.wasm"
kv = true
```

| Key | Meaning |
| --- | ------- |
| `path` / `inline` | Module source — supply exactly one |
| `type` | `middleware` (wraps a handler) or `handler` (terminal location action) |
| `config` | String map handed to the guest as JSON via `get_config` |
| `memory_limit` | Guest linear-memory ceiling (default 16 MiB); positive values must be at least 64 KiB and are rounded down to whole 64 KiB pages, with an effective maximum of 4 GiB |
| `timeout` | Deadline for a single invocation; guest is torn down on overrun (default 100ms) |
| `kv` | Grant the key/value store host functions (namespaced per plugin) |
| `fetch` / `allowed_hosts` | Grant guarded outbound HTTP to the listed hosts |
| `max_instances` | Cap on live module instances per plugin (default 64); calls beyond it wait one `timeout`, then get `503` |

The full key list, including body, fetch, KV and pool limits, is in
[plugins.md](plugins.md#configuration).

Attach a plugin to traffic by referencing its name. Server- and location-level
`plugins = [...]` lists run as **middleware** (outermost first); a location
`plugin = "name"` is a terminal **handler** action.

See [docs/plugins.md](plugins.md) for the authoring guide.

---

## `[[stream]]`

> Requires a binary built with `-tags stream`.

Each `[[stream]]` block is one L4 (TCP or UDP) reverse-proxy listener that
forwards raw connections — no HTTP parsing. Use this for databases, game
servers, or any non-HTTP TCP workload. UDP listeners are stateful relays with
session expiry. TLS SNI passthrough lets you route encrypted traffic by server
name without terminating TLS.

```bash
go build -tags stream -o jul ./cmd/jul
```

```toml
# Plain TCP load balancing.
[[stream]]
listen = "0.0.0.0:5432"
proxy_pass = "postgres_pool"
connect_timeout = "10s"
idle_timeout = "5m"

# TLS SNI routing (passthrough — TLS is never terminated).
[[stream]]
listen = "0.0.0.0:443"
  [stream.sni_routes]
  "api.example.com" = "api_pool"
  "*"               = "default_pool"

# UDP relay with PROXY protocol.
[[stream]]
listen = "0.0.0.0:53"
protocol = "udp"
proxy_pass = "dns_pool"
```

| Key | Type | Description |
| --- | ---- | ----------- |
| `listen` | string | Bind address `host:port` (**required**) |
| `protocol` | string | `tcp` (default) or `udp` |
| `proxy_pass` | string | Default backend — named upstream or literal `host:port` |
| `sni_routes` | table | TLS server-name → backend map; routes by SNI **without terminating TLS** |
| `tls_passthrough` | bool | Informational; implied whenever `sni_routes` is set |
| `proxy_protocol` | string | HAProxy PROXY-protocol handling: `""`, `"in"`, `"out"`, or `"both"` |
| `trusted_proxies` | []string | Peers permitted to assert a client address with an inbound PROXY header. Required when `proxy_protocol` is `"in"` or `"both"`, rejected otherwise; a connection from outside the set is refused |
| `connect_timeout` | duration | Backend dial timeout (default `10s`) |
| `idle_timeout` | duration | Close relayed connection / UDP session after this idle (default `5m`) |
| `max_udp_sessions` | int | Cap concurrent UDP sessions (default `10000`) |

Provide at least one of `proxy_pass` or `sni_routes`. UDP listeners are plain
relays: `sni_routes`, `tls_passthrough`, and `proxy_protocol` are TCP-only and
rejected on a UDP block.

See [docs/stream-proxy.md](stream-proxy.md) for the full runtime model.

---

## CLI JSON output

`jul lint` and `jul check` accept `-json` for machine-readable output so CI can
parse findings instead of scraping text. Field names are lowercase and stable.

### `jul lint -json`

```json
{
  "source": "server.toml",
  "errors": ["servers[0].locations[0]: match is required"],
  "warnings": [
    {
      "severity": "warning",
      "field": "servers[0] (listen \":8080\")",
      "message": "server has no locations; every request will return 404",
      "hint": "add a [[servers.locations]] block, or set redirect_https for an HTTP->HTTPS redirector"
    }
  ]
}
```

| Field | Type | Description |
| --- | ---- | ----------- |
| `source` | string | Config source name (path or `stdin`) |
| `errors` | string[] | Validation errors; omitted when empty. Any entry ⇒ exit code `1` |
| `warnings` | object[] | Lint findings; omitted when empty |
| `warnings[].severity` | string | `"info"`, `"warning"`, or `"error"` — always a string, never a number. The legacy `warnings` key also carries informational suggestions. |
| `warnings[].field` | string | Config path the finding applies to; omitted when empty |
| `warnings[].message` | string | Human-readable description of the finding |
| `warnings[].hint` | string | Suggested fix; omitted when empty |

Exit codes: `0` = no errors (ordinary warnings without `-strict` and `info`
suggestions do not fail), `1` = validation or error-severity lint finding,
`2` = ordinary warnings under `-strict` or invalid flags. `-quiet` suppresses
advisory rendering without changing the exit status.

### `jul check -json`

```json
{ "source": "server.toml", "ok": true }
```

On failure `ok` is `false` and either `error` (single message) or `errors`
(string array) is present.

### Console handoff and planned-restart race safety (#81)

A structured console preview carries the exact ordered operations, pinned base
version, value-free diff and lifecycle result, validation and operation
summaries, recommended action, candidate availability, and a value-free snapshot
of managed pending-restart state. ConfigPanel loads current pending state before
enabling its primary action. If the snapshot changed it re-previews the exact
ordered operations against the pinned base; if the base moved it blocks and
requires regeneration. It never pairs an old candidate with a newer token.

A managed staged update preserves the original rollback base, and a mixed
hot/restart candidate stages as one complete candidate. Final result correlation
continues through the exact apply ID; overview values and unrelated polls are
not success evidence. A `reload_timeout` edit uses the currently active timeout
for its own transaction and governs later transactions.

Full candidate TOML remains a `config:raw` capability and memory-only UI state.
The versioned browser-storage handoff contains only established non-secret
structured operations and preview metadata. Literal candidate persistence was
intentionally not implemented because it would weaken the raw/secret boundary.

## Admin Console/upload reloadability

On a running admin server, `admin.console`, `admin.pprof`, `admin.plugin_upload_enabled`, `admin.plugin_upload_max_size` and `admin.plugin_upload_dir` are hot-reloadable. They are published as one immutable request-generation policy with admin authentication/RBAC. The upload directory is preflighted before Publish; changing it does not migrate files. `admin.enabled` and `admin.listen` remain restart-required.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.

## HTTP proxying to Unix sockets (#407)

Use a named upstream for HTTP over a Unix-domain socket:
`servers = ["unix:/run/app.sock"]` plus `proxy_pass = "http://<name>"`.
Direct Unix syntax in `proxy_pass` is deliberately not part of the Jul grammar.
Unix HTTP is plaintext-only, cannot use `backend_tls`, and cannot use an HTTP
active-health probe; `health_check.type = "tcp"` provides connect/liveness
probing over the backend's configured Unix network. See [upstreams.md](upstreams.md#http-over-unix-domain-sockets-407).

## MIME policy and response expiration

All these fields are core and hot reloadable. The Console Status overview
shows active location counts; edit their full configuration in the raw editor.
The generated [field reference](generated/config-reference.md) and JSON Schema
describe the same source-owned contracts.

```toml
[mime]
default_type = "application/octet-stream"
types = { ".html" = "text/html", ".ts" = "video/mp2t" }

[[servers]]
listen = ":8080"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv/www"
  expires = "1h"
  mime = { default_type = "text/plain" }
```

MIME scopes resolve global → server → location. A missing extension table
inherits; an explicit table replaces all inherited mappings. `types = {}`
clears the table. default_type inherits independently. Without a policy,
streaming-media defaults precede the Go/host database and content sniffing.
An explicit table uses only its mappings and default_type (application/octet-stream
if omitted), giving deterministic container/host behavior. Setting only
default_type retains native extension lookup and changes the unknown-file
fallback. Content-Type already set by a handler/header policy takes precedence;
compressed sidecars use the original extension.

Extension keys must be lowercase dotted tokens, 2–64 bytes, using letters,
digits, underscore, hyphen or plus after the dot. A table has at most 4096
entries. Media types must parse as valid types, be at most 256 bytes and contain
no CR/LF. Invalid values are rejected before publication. Handler generations
own copied maps, so an edit cannot alter an earlier generation.

Location expires is optional: omission disables policy; `"0s"` emits
max-age=0; a negative duration emits no-cache. Durations must be whole seconds.
On eligible responses Expires is calculated from current response time and
Cache-Control replaces all previous values. Ordered response_headers operations
run afterward. The fixed static cache_control field conflicts with expires;
use an ordered response_headers override when intentional. Storage-cache policy
continues to use origin headers, while hits recalculate downstream expiration.
See [exact statuses and migration forms](nginx-importer.md#common-idioms-expiration-and-mime-523).

Run the repository example from the repository root:
`jul check -config testdata/expiration-mime.toml`.


## Admin OIDC

The optional `[admin.oidc]` block configures one external Console provider; it requires enabled `[admin.rbac]` and a local admin recovery credential. Exact issuer/client/callback, subject/group mapping and bounded session settings are covered by the [OIDC guide](admin-oidc.md) and generated reference. Changes publish with the existing immutable authentication snapshot and invalidate prior browser sessions when authentication policy changes. This does not change application-route authentication or NGINX migration.

## Offered-ALPN TCP stream rules

`[[stream.alpn_routes]]` adds ordered `server_name`, `protocols`, and `proxy_pass`
rules for client-offered identifiers. This Alpha, merged and unreleased extension
requires `stream`; UDP/QUIC are excluded. See [the complete contract and example](stream-alpn.md)
for precedence, identifier representation, bounds, fallback and management semantics.

## Effective version confidentiality (#644, unreleased)

Effective desired/serving versions are opaque keyed identifiers scoped to a
private durable context. Raw persisted/base/history revisions retain their
existing meaning. Provision the key before starting or upgrading, including
read-only and container deployments. See [effective versions, migration and
recovery](effective-versions.md) for comparison rules, legacy pending-state
handling, key backup/loss and the binary-downgrade boundary.


## Opt-in cache decision evidence

`[cache].decision_samples` defaults to `false` and hot-reloads. Enable it only when bounded recent evidence is wanted: 256 memory-only records, maximum 60-second evidence lifetime, no query/header values or response bodies. The Console cache editor preserves and exposes it. See [retention and limits](cache.md#recent-observed-decisions-and-privacy).
