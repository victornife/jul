# Jul.IA Console

> **Maturity and API boundary:** the released embedded Console foundation is GA. Newer authority, route-policy and resilience panels on current `main` retain their own maturity rows. Existing unversioned `/api/*` routes are Console-internal unless #150 explicitly publishes them in the supported external `/api/v1` contract.

The Console is a separate admin web control plane, loopback-bound by default, for operating a running
Jul.IA server: a live metrics dashboard, a runtime-status overview of which
capabilities are active, upstream health, certificate inventory, safe
configuration editing with version history and one-click rollback, and a setup
wizard. It ships **inside the single binary** (no external assets or Node
runtime). Maintainers build the committed SPA assets with Node/pnpm; ordinary
Go/release builds embed those assets. The SPA is gated by the `console` build tag.


> **Durable audit sink hot reload (HR-07C).** The Admin Runtime Settings drawer edits the audit JSONL path and rotation policy through the typed `admin_audit_sink_set` operation. Path switches never migrate or delete old files; disabling durability keeps the in-memory audit ring and monotonic IDs. Active health is bounded and secret-safe. See [audit sink hot reload](audit-sink-hot-reload.md).

## Enabling the console

The console is served by the [admin listener](../docs/observability.md).
Enable admin, keep it on loopback, and set a strong token through a secret
reference. Add these fields to your existing `server.toml` (put
`config_authority` in its existing `[global]` block if one is present):

```toml
[global]
config_authority = "managed"  # required for Console apply/history rollback

[admin]
enabled = true
listen  = "127.0.0.1:9090"
token   = "${env:JUL_ADMIN_TOKEN}"
# console      = true                          # default when admin is enabled
# history_dir  = "./jul-data/config-history"   # rollback snapshots
# history_keep = 50                            # snapshot retention
```

Generate a unique token (for example, `openssl rand -hex 32`) and set
`JUL_ADMIN_TOKEN` in the server process environment. Keep the managed config
file and its parent directory writable by the service identity, and use a
regular file rather than a symlink. If an external tool owns `server.toml`,
leave the default `file_owned` authority: the Console can inspect and preview
configuration, but its apply and rollback controls are disabled.

Build with the tag and browse to the admin root:

```bash
go build -tags console -o jul ./cmd/jul
./jul -config server.toml
# open http://127.0.0.1:9090/ — the console prompts for the admin token on the
# first request and stores it in this tab's session storage
```

When `[admin].token` is set, the console shows a token prompt the first time an
API call is rejected with 401; paste the token there. It is kept in
sessionStorage (cleared when the tab closes) and sent as `Authorization: Bearer
…` — never in the URL.

Binaries built **without** `-tags console` serve the basic configuration page at
the root instead; the JSON APIs below that do not require the tag (for example
`/api/stats`, `/api/upstreams`) remain available for scripting.

> **Protect remote admin access.** Keep the listener on loopback or configure
> `[admin.tls]` with a trusted certificate and an authenticated token/RBAC
> principal before exposing it on another interface; restrict reachability at
> the network boundary. Configuration validation rejects off-loopback admin
> without a token or RBAC; `jul lint` still warns about cleartext transport.
> See [configuration.md](configuration.md#admintls) for the
> supported TLS setup.

## Panels

### Ask Jul Help (optional `askjul` build)

Ask Jul provides release-matched documentation help in the Console. For a
step-by-step walkthrough, including the `ask:use` role and provider settings,
see the [Ask Jul first-time guide](ask-jul.md#use-ask-jul-in-the-console). It is
compiled only when the binary has both `console` and `askjul` build tags; it is
not part of the default Console package. When present, open **Help → Ask Jul**
for a first-proxy walkthrough or a command/configuration lookup. The **Routes**
page also links to the same Help panel with the approved `route-selection`
documentation topic preselected. That link carries no route path, host,
upstream, configuration value, URL fragment or instance identifier.

The panel displays the running binary's version, source commit, platform,
compiled capabilities, documentation-manifest digest, provider state and
destination. Local guidance works when provider use is disabled or not
configured. When enabled, each request stops at a review screen: inspect the
destination, model, credential owner, exact question, carried context, build
facts and complete excerpts before choosing **Send to provider**. Cancel sends
no provider request and retires the review on the server. Follow-up turns are
editable, bounded and kept only in the tab; they are not saved by Jul. Editing,
removing or clearing carried context withdraws an open review, and a
preparation that finishes after the context changed is discarded, so a review
always matches what would be sent. **Cancel request** stops waiting for an
in-flight send, keeps the conversation and reports provider egress as
unknown. **New conversation** is always available. Answers are plain text and
are never executed. The result reports provider egress as not sent, sent or
unknown.
Citations link to the source file and anchor at the reported source commit
only when the build is pinned to a clean commit. A modified build shows a
local source reference without a link, and build-capability facts are labelled
as generated from the running binary. Source pinning is shown separately from
package verification.

Ask Jul does not inspect deployment TOML, routes, logs, support bundles or
browser state. When an operator explicitly continues from a current Diagnose
finding, only its bounded categorical projection can enter the exact
per-request provider review; free-form finding text and request details stay
local. Do not paste private material. The Console user must have the
explicit `ask:use` permission, which no built-in role (including `admin`)
grants; the server checks it during preparation and
again before provider dispatch. A denied user is not sent to Ask Jul endpoints.
These checks do not replace the ordinary server authorization boundary.

To opt in, build the binary with both tags and configure a private settings
file outside the deployment configuration:

```bash
go build -tags 'console askjul' -o jul ./cmd/jul
chmod 600 /etc/jul/ask-jul.toml
JUL_ASK_JUL_SETTINGS=/etc/jul/ask-jul.toml ./jul -config /etc/jul/server.toml
```

The settings file is deployment-admin-owned and accepts only `enabled`,
`endpoint`, `allowed_host`, `model` and `credential_ref`. Replace the reserved
example values below with an approved HTTPS provider endpoint and model; do not
put a credential directly in this file:

```toml
enabled = true
endpoint = "https://api.example.invalid/v1/chat/completions"
allowed_host = "api.example.invalid"
model = "YOUR_APPROVED_MODEL"
credential_ref = "${env:JUL_ASK_JUL_CREDENTIAL}"
```

Provide the referenced credential through the server's secret-management
environment. Jul resolves it only after an affirmative send confirmation. The
destination must use the configured allowed host. The server never sends its
settings path, credential reference or secret to the browser or provider
request. With a binary that lacks the feature, a missing/disabled provider, or
a failed request, use **Help**, `jul help`, `jul check`, and the links to the
CLI and product documentation; route editing, validation and testing remain
available independently.

### Loading and failure states

Every panel that loads data renders one of three states: a brief *loading* line
while the first request is in flight, the panel content on success, or a **typed
failure state** when the request fails. Rather than a single generic "Failed to
load X" for every cause, the console classifies the failure and tells the
operator what to do:

| Cause | What you see | Why / what to do |
| --- | --- | --- |
| **401** — token missing or no longer valid | "Session expired" (the console-wide token prompt also opens) | Re-enter the admin token |
| **403** — authenticated but not permitted | "Access denied" | Use a token with admin access |
| **404** — endpoint/feature absent | "Not available" | The capability may be disabled in this build or configuration; enable it or rebuild with its tag |
| **409** — stale read | "Out of date" (with the server's reason) | Retry — the panel refetches the latest state |
| **429** — rate-limited | "Too many requests" | Wait the suggested time, then retry. When the response carries a `Retry-After` header the message names the exact wait ("Wait N seconds, then retry") |
| **5xx** — server error | "Server error" (with the server's detail) | Retry; check the server logs |
| **network** — offline, DNS, reset | "Can't reach the server" | Check the server is running and your connection is stable |

Retryable failures (409, 429, 5xx, network) show a **Retry** button that
refetches in place; re-authentication, permission, and availability errors do
not, because retrying the identical request cannot succeed. A 401 from any panel
also raises the console-wide token prompt described above.

### Identity and permission gating

The app chrome shows the **current principal and role** the console is acting as,
read from `GET /api/admin/me` (which returns only server-derived, secret-free
identity — principal, role, public token ID, resolved permissions, and whether
the credential is the legacy shared token). When RBAC is enabled, the console
**gates controls proactively**: actions the current role cannot perform —
configuration apply, history rollback, plugin upload, cache purge, and audit
export — are disabled with a short note explaining which permission is required,
instead of letting the operator click through to a guaranteed 403.

Already-open configuration apply, restart-staging and history rollback dialogs
recheck the current known permission before confirmation. Revoking the required
grant disables confirmation and shows its permission name; cancellation remains
available unless a submitted operation is still pending. Restoring the grant
does not submit anything automatically: the operator must confirm again. A
submitted operation keeps its pending/result state when permissions change.

Gating is a UX hint only; the **server remains authoritative** and authorizes
every request. It fails open until the identity is known, so the console is never
blanked during load or when running without RBAC, and a 403 is handled inline
without re-triggering the token prompt. When the credential is rejected (401) the
cached identity is dropped so a stale permission set never lingers.

Identity refresh is periodic and runs on focus/403; it is not a push channel for
instantaneous remote revocation. The separately selected #595 repair in #597
also rechecks known grants in already-open confirmation dialogs. Unknown
identity retains the loading-time UI policy above; the server still decides
whether a submitted request is authorized. Pending requests keep their terminal
outcome visible rather than replaying after credential/grant recovery.


### Overview

The landing page of the console and the primary monitoring surface. Answers
"is anything wrong?" at a glance and provides a direct path to the relevant
configuration panel when something needs attention. Backed by
`GET /api/runtime/overview`, polled every two seconds. Its response includes
the statistics and traffic-source data used by this page; Overview makes no
separate `/api/stats` request.

#### At a glance

Health chips and active warnings appear above the detail sections. Each chip
shows a label, current value, and a tone (green / yellow / red / neutral):

| Chip | OK | Warn | Down |
| --- | --- | --- | --- |
| **Traffic** | > 0 req/s | — | 0 req/s is neutral (idle), not down |
| **Errors (5xx)** | 0% | > 0% | ≥ 5% |
| **Latency p95** | < 250 ms | 250–999 ms | ≥ 1 000 ms |
| **Backends** | all healthy | any unhealthy | — |
| **Certificates** | all valid | any expiring ≤ 7 d | any expired |
| **Storage** (#437) | headroom ok | any category low | any critical, or any subsystem's writes failing |

The **Backends** and **Certificates** chips are clickable and navigate to the
Apps and TLS panels respectively; **Storage** (shown only when Jul owns at
least one storage location) scrolls to the Storage section.

#### Traffic and connections

Numeric metric cards show the current snapshot: uptime, req/s, in-flight
requests, connections, latency (avg/p50/p95/p99), error rate, status-class
counts (2xx / 3xx / 4xx / 5xx), cache hit ratio, cache events, and HTTP method
breakdown. All values are point-in-time from the most recent poll.

**Connection lifecycle across reloads** includes the graceful and forced
generation-retirement totals. These are cumulative since process start and
reset on restart. Forced retirement describes resource cleanup after grace;
it does not prove requests were dropped. Aggregate totals cannot identify
which reload caused a retirement. The card links to the
[long-lived connection matrix](reload-semantics.md#long-lived-connection-matrix).

**2-Minute Trends** is collapsed by default and shows six sparkline cards — one
per tracked metric — covering the last 60 samples (~2 minutes at 2 s
polling). Each card is keyboard-reachable and can be expanded. **Traffic
Sources**, also collapsed by default and shown only when data is available,
shows a CORS summary (preflight, same-origin, cross-origin counts) and top-eight
tables for client hosts, origins, and referer hosts.

#### Resources and storage (#431, #437)

This area groups **Runtime Resources**, **Capacity**, and Jul-owned **Storage**.
Details are collapsed by default when nothing is elevated; they open when a
resource or storage warning appears. Named active warnings remain at the top
even if the operator closes the details. Unavailable or unjudged readings are
not treated as healthy. Use **Show resource and storage details** to expand or
collapse the entire detail area.

**Inspection resources** is a separate expandable section in this area. The WAF
and Plugins panels link to it; following either link opens the shared section
and focuses it when no other control has focus. It reports logical charges and
limits, not process memory. It also reports unresolved guest teardowns and the
mode-independent admission safety gate; at 64 failures new guest reservations
are blocked and a restart may be needed. Missing inspection data is shown as unavailable.
When boot identity and all charge classes are available, the section plots up
to 60 browser-local accounted-byte samples, labels their request-start window,
and reports the first, latest, minimum and maximum values in text. These are not
a process high-water mark. The window resets on a boot
change, missing data, a poll failure or stale data; older servers without boot
identity or audit charges do not produce a trend. A snapshot is marked stale
when the last successful Overview request started over six seconds ago. This
conservatively includes time spent waiting for the response.

The inspection section links to **Global & Traffic Controls → Global
settings**, where inspection mode, byte, guest-capacity and header budgets, evaluation slots,
and queue and body timeouts use the existing sparse preview and Config
workflow. Editing requires managed configuration and `config:write` plus
`config:raw`; file-owned or unknown authority is read-only. Older servers
without a compatible inspection projection show the settings as unavailable.
Inspection edits are pinned to the projected configuration version, so a
concurrent change requires a fresh review. The backend validates values and
remains authoritative if ownership changes; enter `0s` explicitly to disable a
timeout rather than clearing the field.

##### Runtime Resources and Capacity (#431)

These sections answer "is this instance healthy,
and which resource will saturate first?" from data Jul already collects (the
standard Go/process Prometheus collectors, the cache, and the upstream
resilience projection) — this is not a second telemetry stack, a host-monitoring
agent, or an alerting system.

**Runtime Resources**: CPU (cores used — deliberately not a percentage, since a
truthful scheduler-capacity denominator is not available portably), memory RSS
(the whole OS-resident process, not just Go's heap — WASM linear memory, mmap
and non-Go allocations can make RSS exceed the Go heap figure), Go heap,
goroutines, open file descriptors (with the platform's ceiling when available),
and uptime. A field the platform or collector cannot report renders literally as
**"unavailable"**, never a bare `0` or a fabricated percentage.

**Capacity**: aggregate listener connections (no percentage — Jul's admission
limiter is per-listener, and dividing the aggregate by one listener's limit
would be a lie, so only the truthful aggregate is shown); HTTP outbound
throughput, derived client-side from consecutive `httpResponseBytesTotal`
snapshots (bytes/sec, post-compression response-body bytes); cache occupancy
per configured tier (a percentage only when a byte cap is actually configured);
and a bounded worst-pool upstream pressure summary (active and pending, each
only among pools with a real configured limit), a list of pools with no
eligible backend right now, and a list of pools whose retry budget is currently
exhausted. Every threshold-driven "Watch" badge is local UI guidance — not an
alert, an SLO, or a paging condition — and is documented as such.

Both sections reuse the same 60-sample browser-local trend model as **Live
Traffic** above: history is ephemeral and scoped to this browser tab. Prometheus
(`/metrics`) remains the long-term, cross-restart, cross-instance source of
truth; the Console's local window is for at-a-glance operator context only.

##### Storage (#437)

This section is Beta/merged on post-v2.0.0 `main` and requires the `console`
build tag; it is not present in the stable v2.0.0 Console.

A **Storage** section follows Capacity when Jul is configured to write at least
one location of its own. It is not a host disk view: only the bounded Jul-owned
categories appear — disk cache, access log file, durable audit log,
configuration file (managed authority only), configuration history (managed
authority only), plugin uploads (when enabled), and ACME certificate caches —
and no path, mount point, volume or device name is ever sent to the browser.
Each card shows free space, filesystem size and the available percentage (only
when the platform reports a real, non-zero size), which other categories share
the same filesystem, and the configuration key plus Console panel that places
it. A location that does not exist yet is labelled as measured on the
filesystem it will be created in.

Two different conditions are kept apart, each with a text badge:

- **Low headroom / Critical headroom** — advisory hints against generic
  thresholds the server reports (below 10% / 5% available). They are not SLOs
  and never affect readiness.
- **Writes failing** — the owning subsystem's own signal (cache disk tier,
  access-log file sink, durable audit sink): its most recent write failed, so
  data is already being lost. Earlier failures that have since recovered are
  shown as a count, not as failing.

A location whose capacity cannot be read renders **unavailable** (platform
cannot report it, or a dangling link) or **error** (permission denied, stat
failed) with the bounded reason — never `0 B` or a fabricated percentage. See
[observability.md](observability.md#jul-owned-storage-headroom-437) for the
path-resolution rules.

#### Diagnostics and next steps (#445)

The last resource section, **Diagnostics guidance**, turns the readings above
into "what to collect next" using Jul's existing primitives only — gated
`/debug/pprof/`, `jul doctor`, `jul support-bundle` and Operations. Each card
(CPU, memory, goroutines, file descriptors, storage) carries a text badge
(**Elevated now** / **Within hints** / **Not judged**), the observation in
numbers, and bounded next steps; elevated cards appear first and remain visible.
Other guidance is collapsed by default with a summary of the counts within
hints and not judged. When none is elevated, a compact summary says so without
claiming unjudged signals are healthy. Memory guidance
keeps RSS and Go heap apart and says explicitly when most memory is outside
the heap (not a Go heap leak). The section states that it is guidance, not a
diagnosis, and collects nothing.

A profile card shows a copyable `curl` command (with a `$JUL_ADMIN_TOKEN`
placeholder, never the Console's own credential) only when the server reports
`pprof_enabled` and the identity holds `admin:manage`; otherwise it says why
not. The server's `admin.pprof`, permission and transport gates remain the
authority. See [diagnostics.md](diagnostics.md#console-diagnostics-guidance-445).

#### Expanded chart view

Click or press Enter on any sparkline card to open the expanded chart:

- **Metric description** — one sentence explaining what the metric measures and
  why it matters operationally.
- **Axis labels** — X: Time; Y: metric name and unit (e.g. "P95 latency (ms)").
- **Time range** — exact start and end wall-clock timestamps and sample count.
- **Interactive chart** — hover or use ← / → arrow keys to see the precise
  timestamp and formatted value at each point. A hairline and circle marker
  track the active point. Warn/critical threshold lines are drawn as dashed
  horizontal rules where applicable. Escape closes the chart and returns focus
  to the trigger.
- **Summary** — current value, change versus the start of the window, trend
  direction (▲ Rising / ▼ Falling / → Stable), volatility (low / medium /
  high), distribution (min / avg / median / p95 / max), spike and drop counts
  (values beyond ±2 σ), and a health status (● Healthy / ● Degraded /
  ● Critical / ○ Unknown). When fewer than ten samples are available, trend and
  volatility claims are suppressed and the panel states "Insufficient data for
  trend analysis" to avoid misleading conclusions from noise.
- **Export CSV** — copies `timestamp_ms,timestamp_local,value` rows to the
  clipboard.
- **Configure →** — where the metric has a direct configuration destination
  (for example, Cache Hit Ratio links to /traffic), a footer action navigates
  there.

#### Capabilities & Configuration

Collapsed by default, this section shows feature status in the running configuration, grouped into
Traffic, Security, Protocols, Upstreams, Observability, and Extensibility. Each
row shows a dual-encoded status indicator (coloured dot **and** a text label),
the feature name, any available detail (counts or kinds
— never tokens or credentials), and for features with a known configuration
destination, a visible action button that navigates directly to the relevant
panel:

For WASM plugins, L4 streams, WAF, and tracing, the labels are **configured** /
**not configured**, not a claim that the build contains the corresponding tag.
When the overview reports `admin_runtime.plugins_compiled`, the WASM row also
shows whether that runtime is available in the build. Other build-tag support
is not established by the status rows. Follow the relevant panel and apply
preflight for known limitations; tracing config is
accepted without `otel` but does not export spans. Server-side validation
remains authoritative. See [Build-tag degradation](#build-tag-degradation).

| Feature (name or group) | Navigates to |
| --- | --- |
| Response cache, Rate limiting, Compression | `/traffic` |
| Access control (auth), Web application firewall | `/security` |
| TLS, Automatic HTTPS (ACME), Mutual TLS | `/tls` |
| Upstream pools, Member maintenance, Standby members, Active health checks, Service discovery, Consistent-hash affinity | `/apps` |
| WASM plugins | `/plugins` |
| L4 stream proxy | `/streams` |
| gRPC transcoding | `/transcode` |
| Observability group | `/operations` |

Features not in this list render as informational rows with no action button.

### Status

The capability status grid (Traffic, Security, Protocols, Upstreams,
Observability, Extensibility) is now embedded in the **Overview** panel's
*Capabilities & Configuration* section, where each row also carries a direct
navigation action to the relevant configuration panel. See
[Overview → Capabilities & Configuration](#capabilities--configuration) above.
The underlying data is derived from the parsed running configuration and backed
by `GET /api/runtime/overview`.

### Upstreams

Lists each named `[[upstreams]]` pool with its load-balancing strategy and a row
per backend showing live state, weight, and in-flight requests.

Backend state is a closed enum, not a boolean. A backend can be out of rotation
for reasons that have nothing to do with health checking — the circuit breaker
may have tripped it, or it may simply be full — and collapsing those into
"unhealthy" hid the distinction operators need during an incident:

| `state` | Dot | Meaning |
| --- | --- | --- |
| `available` | green | Serving. Eligible for selection. |
| `circuit_open` | red | Tripped by consecutive live-traffic failures. Not selected until `fail_timeout` elapses. |
| `circuit_half_open` | amber | Recovering. A limited number of probe requests are allowed through to test it. |
| `health_unhealthy` | red | Ejected by an active health check. |
| `at_capacity` | amber | Healthy, but already at `max_active_per_backend`. |
| `maintenance` | amber | Withdrawn by configuration ([member maintenance](upstreams.md#member-maintenance)). Outranks every other state. |
| *(absent)* | grey | **Unknown** — no live status yet, e.g. the pool is configured but not routed. |

Unknown is deliberately distinct from failing: a backend nobody has observed is
not the same as one observed to be down.

A [standby member](upstreams.md#primary-and-standby-members) is labelled
`standby`, and the App detail of a pool that has one shows its serving group.

Each pool also carries a `verdict` — `healthy`, `degraded`, `down`, or
`unknown` — rolled up from its backends. It is computed by the server rather
than in the browser so the Console and any API client cannot disagree during an
incident ([ADR 0014](adr/0014-operability-surfaces.md)). A pool is `degraded`
when at least one backend is available and at least one is not, so a single
healthy backend never masks a tripped one.

The Apps list header shows a plain count of the same states, e.g. `2/3
available`, for a glance at a page that lists many pools at once. That count is
arithmetic over states the server already classified — not a second, competing
verdict computation — and it is expected to always agree with the pool's
`verdict`; the authoritative degraded/healthy/down decision stays server-side.

Backed by `GET /api/apps`.

For a single pool, `GET /api/upstreams/{name}/resilience` answers the questions
the Console summary cannot: the limits actually in force, which configuration
key supplied each of them, the live admission and connection counts, the retry
budget, and per backend the consecutive-failure count, the cooldown deadline
(`open_until`) and how many half-open probes are left. It returns one entry per
scheme, since a name can serve both an http and an https pool.

This is the surface the per-backend metric label was withdrawn in favour of. An
address costs one JSON field in a response queried on demand; the same address
as a Prometheus label cost a time series per pod, kept for the life of the
process.

The `sources` map answers "which spelling won": `max_fails` and `fail_timeout`
can each be written at the upstream level or in `[upstreams.resilience]`, and
knowing the effective value is 3 does not tell an operator whether the change
they just made is the one taking effect. Values are `resilience`, `upstream` or
`default`.

An unknown pool is a `404`. A pool whose backends are all down is a `200` with
`verdict: "down"` — the two are deliberately different answers, because a pool
that has vanished and a pool that is failing call for opposite responses.

### Certificates

Shows every TLS certificate currently live on a bound server block — the
certificate actually installed in the running listener, not whatever bytes
currently sit at the configured path, so a rejected candidate or an
out-of-band file rewrite can never appear live (#100):

- **File certificates** are parsed for subject, issuer, SANs, and an expiry
  countdown (red within 14 days, amber within 30).
- **ACME-managed** certificates are marked as auto-renewing; their live expiry
  is exported through the `jul_tls_cert_expiry_seconds` metric. DNS-01 also
  shows listener-scoped pending, available or failed state and safe renewal
  guidance; a valid certificate can remain available while renewal reports an
  error. A per-variant cleanup warning is separate from issuance state: follow
  the [DNS-01 manual recovery procedure](tls-acme.md#dns-01-manual-recovery)
  and do not remove a record while the CA may still be validating.
No private-key material is ever returned. Backed by `GET /api/certs`.

### Diagnose client-facing TLS

Under **Operations → Diagnose**, choose a TLS listener or backend route/pool.
DNS SNI narrows listener evidence and is required for an explicit
`diagnose:tls-check`. Add an optional stable route ID (`jul diagnose
--question tls --listen ADDRESS --route-id ID`) to read that location's
client-certificate requirement on the selected listener. This does not turn
listener observations into route or request evidence. See the
[TLS walkthrough](../examples/ask-jul-baseline/diagnose/README.md#client-facing-tls-walkthrough)
and [mutual TLS walkthrough](../examples/ask-jul-baseline/diagnose/README.md#mutual-tls-walkthrough).

### History & rollback

After a managed operation finishes, its previous or recovery snapshot and
metadata are saved to `history_dir`. Saving may finish after the configuration
goes live; failure is advisory. See [ADR 0015](adr/0015-managed-apply-terminal-ledger.md).

History lists snapshots newest first, up to `history_keep` (default 50).
Preview diffs require `config:raw`; viewing saved TOML requires `history:raw`.
Rollback runs the usual managed-write checks and saves the prior configuration
for reversal if history storage and retention permit. Stage restart-bound changes.

With `admin:manage`, **Delete** and **Delete selected** permanently remove
confirmed snapshots and metadata, not the active configuration or audit
records. Confirmation flags recovery snapshots.

Endpoints:

| Method & path | Purpose |
| --- | --- |
| `GET /api/history` | List snapshots (`id`, `time`, `size`), newest first |
| `GET /api/history/get?id=<id>` | Raw TOML of one snapshot |
| `POST /api/history/rollback` | Body `{"id":"<id>"}` — re-apply + reload |
| `POST /api/config/history` | Delete `{"ids":["<id>"]}`; returns and audits each result |

### Setup wizard

Generates a starter configuration without hand-writing TOML:

- **Serve a directory** — static file server for a folder.
- **Reverse-proxy a target** — proxy all requests to `http://host:port`,
  `host:port`, or `:port`.
- **Put an app behind Jul** — create a load-balanced upstream pool from one or
  more `host:port` backends plus a reverse-proxy route that mounts it. A
  framework **preset** (Express/Node, Apollo, FastAPI, Django/Flask, Go, gRPC,
  or generic) seeds friendly defaults for the load-balancing strategy and the
  active health-check path; the operator can edit everything before applying.
  Presets only influence copy and defaults — they create no framework-specific
  magic.

`POST /api/wizard` (and the v2 alias `POST /api/wizard/generate`) returns the
generated TOML for review (it is validated first, so the wizard never proposes a
config the editor would reject). Click **Apply & reload** to write it through
`POST /api/config/raw`, which validates/preflights and persists/applies through
the managed coordinator. The terminal outcome distinguishes live, restart
staging, restored failure and degraded commit; history finalization is described
above. File-owned authority does not permit this managed write.

### Search & discovery

`GET /api/search?q=<query>&type=<routes|apps|all>` ranks routes and apps by
match quality and reflects the relationships between them — which upstream a
route targets, which routes use an app, and which apps are unused — so large
configurations stay navigable. Results carry only abstract labels (paths,
action kinds, pool names, counts); never tokens, certificate material, or
credentials. The Search panel debounces the query and persists it across
sessions.

### Structured diff

`POST /api/config/diff` returns a human-auditable, structured before/after
report used by the apply flow. Beyond server add/remove and listen/TLS changes,
it explains the operational consequences of changes to:

- **Routes/locations** — action and target changes, plus auth, cache,
  rate-limit, body-size, and per-route proxy-timeout toggles, with warnings
  (e.g. caching an authenticated route, disabling auth, retargeting traffic).
- **TLS** — enable/disable, certificate/key changes, minimum-version changes
  (warning when weakened), ACME enable/disable and CA/challenge changes, and
  mutual-TLS mode/CA/CRL changes.
- **Upstreams** — strategy, backend add/remove and weight changes, `max_fails`
  and `fail_timeout` (retry/passive-health) changes, active-health-check and
  discovery toggles.
- **Server timeouts and body limits**, and the global **cache**,
  **compression**, and **rate-limit** blocks.

The server may include an additive `diff.explanations` array in its raw-TOML
and typed-patch assessments. Each entry has a stable code and kind, safe scope,
evidence source and state, a plain-language message, and optional next action
and documentation reference. Domain diff owners produce these entries from the
exact candidate; they do not replace validation, lifecycle classification,
cache selection, or observed security outcomes. `candidate_only` means the
statement is based on configuration or validation evidence only.
`not_observed` means the preview did not obtain request-level evidence, not
that runtime behavior is safe or healthy. Entries are deterministically
ordered and bounded, with an explicit summary if affected scope is truncated.

### Atomic structured patch assessment

The structured editor assesses exactly the ordered operations it will later
apply. `POST /api/config/patch/preview`, `POST /api/config/patch/candidate`, and
`POST /api/config/patch/apply` all call the same side-effect-free batch executor:
it binds one authoritative editable baseline, verifies `base_version`, clones the
configuration, dispatches each operation in request order, canonicalizes and
re-parses the complete candidate, resolves references once, validates the full
candidate, computes the human diff, and asks the closed-world lifecycle registry
for the whole-candidate verdict. Preview never persists, reloads, publishes
handlers, or mutates a loader-owned configuration pointer.

To rename a pacing pool, send `download_pacing_subpool_rename` or
`upload_pacing_subpool_rename` with `subpool_name`, `new_subpool_name` and
the batch's current `base_version`. The candidate moves the policy and all
its route bindings in that direction without sending route selectors.

Full comparison previews require `config:raw` in addition to the authoring
permission (`config:write`). Hidden-value equality is sensitive even when no
plaintext is shown. The response contains the legacy
combined `summary` string, an ordered `operation_summaries` array with zero-based
`op_index`, the canonical `base_version`, validation issues, the full diff, and a
value-free `lifecycle` object. Lifecycle entries contain only canonical schema
paths, closed class/subsystem names, and fixed explanations—never configured
values or resolved secrets. `can_apply_hot` is false whenever any effective
change in the complete candidate cannot take effect live. `can_stage_restart` is
false for an invalid/reserved candidate or an inconsistent planned-restart store.

Raw candidate TOML is available only from `POST /api/config/patch/candidate`,
which requires `config:raw`; `/patch` and `/patch/preview` never include a
`candidate` field. This separation matters because canonical TOML may contain
legacy admin tokens, RBAC principal tokens, discovery credentials, or literal
secret values. The candidate route returns the same assessment plus the
unresolved canonical TOML so privileged source review cannot drift from the
previewed operations.

The same `diff.explanations` contract is present in the server's raw plan and
typed-patch assessment. The Console presents the highest-priority consequence
before the grouped diff and keeps supporting entries in a keyboard-accessible
disclosure. If the optional field is omitted, the Console reports that no
explanations were returned; this does not establish that the candidate has no
consequences. The field can be omitted because no entries were generated or
because an older server does not support it.
The access-control editor can also preview server consequences for the selected
change or removal before handing the draft to Configuration. The assessment is
bound to its base and selection; changing the selection hides its preview.
Critical entries and a truncation summary remain visible in the final review.
The raw editor previews the candidate and any one-change cache override with
`POST /api/config/preview`, pinned to the editor's `base_version`. It hides
advice while the candidate changes or the preview is stale. If the persisted
baseline changes, reload the latest configuration and recreate the draft;
reloading discards the old draft.
[`testdata/config-explanations.toml`](../testdata/config-explanations.toml) is
a runnable candidate showing several of these settings; validate it with
`go run -tags waf ./cmd/jul check -config testdata/config-explanations.toml`.

If operation *N* rejects the batch, the server returns HTTP 400 with the exact
zero-based `op_index`, the operation discriminator in `op`, and structured
validation details. No partial diff or persistent mutation is produced. A stale
non-empty `base_version` returns HTTP 409 with `current_version` before any
operation runs; an empty version remains the explicit force mode used by legacy
callers. `POST /api/config/patch` remains the one-operation force-preview
compatibility wrapper over the same executor.

### Validation errors

When a draft fails validation — through `POST /api/config/validate`, an apply
preflight, or a patch preview — the console renders each problem as a structured
issue instead of one opaque blob. The config validator joins every problem it
finds with newlines; the console splits them back into individual issues, each
carrying:

- a **code** that themes the message (e.g. `unknown_upstream`, `tls_misconfig`,
  or `unknown` for an unmapped message);
- a **path**, which is `config` for secret-safe validation findings rather than
  an inferred field location that could contain a resolved value;
- a human **summary** (and optional **detail**) with actionable guidance.

The Configuration panel shows the path as a chip in front of each message. The
mapping is presentation-only — the canonical configuration validator remains
the source of truth for what is valid. Unknown keys and invalid known values use
the same errors across validate, preview, hot apply, planned-restart staging,
rollback, startup, and CLI checks. An invalid value is never reclassified as
`restart_required`, never staged, and never written. The editor keeps the draft
visible so the operator can correct it; the currently serving and persisted
configuration remain unchanged.

### Concurrent edits (optimistic concurrency)

Both write paths carry a `base_version` — a short fingerprint of the
configuration the edit was prepared against — so a second operator (or a second
browser tab) cannot silently overwrite a change applied in between:

- The **raw TOML editor** (`POST /api/config/apply?base_version=<v>`) and the
  **structured quick edits** (`POST /api/config/patch/apply`) both reject a
  stale write with **HTTP 409 Conflict** when the live config changed since the
  edit was prepared. `GET /api/config`, the one-op compatibility preview
  (`POST /api/config/patch`), and the ordered batch preview
  (`POST /api/config/patch/preview`) return the current `base_version`. The
  fingerprint is computed over the canonical, comment-insensitive form, so a
  `base_version` is interchangeable between the raw and structured paths.
- On a stale raw preview or a 409 the console shows a conflict banner with **Reload latest config**,
  which discards the stale draft and re-seeds the editor (both the text and the
  `base_version`) from the current configuration.
- A successful apply returns the new `version`, so a follow-up edit in the same
  session does not trip a spurious conflict.
- Sending an empty/absent `base_version` skips the check (an explicit
  force-apply); the console always sends it.
- **One exception, and it is not optional.** A patch that selects a route with
  `match_ordinal` (see [Route tester](#route-tester)) is rejected with 409 when
  `base_version` is absent *or* stale. An ordinal is meaningful only relative to
  one revision — inserting a same-path route above the target shifts every later
  ordinal — so a force-applied ordinal patch would edit a route the operator
  never previewed.

### Route tester

To test location selection before reloading, open **Routes → Route tester**.
Enter a request method, host and path. The result shows which location would
match, including when two prefixes overlap. The underlying `POST /api/routes/test`
evaluates the **configuration source** using the router's own selection logic.
It never dials an upstream, runs a handler or mutates anything.

**It does not read the serving configuration.** The tester compiles the
configuration Jul would load next, not the generation live traffic is using, so
it answers "what will this configuration do once it is serving?" — not "what is
serving now?". The two differ whenever the source has changed but no reload or
apply has published it:

- under **managed** authority, a saved but not-yet-applied change, or an
  external file edit awaiting adoption (the watcher only reports drift);
- under **file-owned** authority, the short watcher debounce after an edit, a
  reload that was rejected or failed, and an edit to a restart-required field.

Every result therefore carries a `provenance` object naming what was evaluated,
and the Console shows it beside the result:

| Field | Meaning |
| --- | --- |
| `source` | `saved_configuration` under managed authority (shown as **Saved configuration**); `configuration_source` under file-owned authority (shown as **Configuration source**) |
| `config_authority` | `managed` or `file_owned` |
| `source_version` | the canonical version of the configuration that was simulated — the same `base_version` a typed patch binds to |
| `serving_base_version` | the raw configuration revision of the serving snapshot when the test ran, computed the same way as `source_version`; omitted when no serving generation is available |

Both versions are raw configuration revisions: they hash the unresolved
configuration, before secret and environment references are resolved. When
they differ the Console warns that live traffic still follows the serving
configuration. Equal versions mean the source and the serving snapshot had the
same raw configuration revision when the test ran. They do not compare resolved
values, and the label still names the source, because the tester never reads
the serving generation. Jul tracks the effective serving identity separately as
the `serving_version` reported by `GET /api/v1/status`; that is a different
namespace and must not be compared with either field here.

**Next check when you need to know what is serving:** read the last reload
result in `GET /api/v1/status` (`jul status`), publish the source with a reload
(file-owned) or an apply or adoption (managed), and run the test again; the two
raw revisions match once the source is published. Simulating against the serving
snapshot itself is tracked separately in #792.

The request carries `method`, `path`, `host` and, optionally:

| Field | Purpose |
| --- | --- |
| `headers` | a `{name: value}` map — the convenient single-value form |
| `header_values` | an ordered `[{name, value}]` list appended to `headers`, so two field lines of the same name are expressible |
| `raw_query` | the query string exactly as it appears after `?`, so repeated keys, percent-encoding, `+` and malformed escapes survive. It is *not* derived by splitting `path`, where a `?` stays a literal |
| `client_address` | an optional hypothetical canonical client address for quota CIDR-pool matching |
| `quota_principal` | optional hypothetical `{method, domain, issuer?, subject}` input for exact verified-principal mapping |

The result names every candidate the path produced, in the order the router
visited them: its `match_type`, `match`, `tier`, `match_ordinal`, whether it was
`selected`, and — for each rejected one — the exact configuration path of the
predicate that rejected it (`match.methods`, `match.headers[1]`, `match.query[0]`).

This is the only place an operator can see a predicate mismatch. One is an
ordinary routing outcome that happens on every request to a predicate-bearing
path, so it is never logged per request, and no predicate value ever becomes a
metric label.

`match_ordinal` is a revision-relative selector, not an identity. It is safe to
feed back into a typed patch together with its `selector_version` and the
`base_version` from that exact projection (the tester's
`provenance.source_version` names the same source revision); it must not be stored or used to correlate a route across
revisions.

For a selected, non-withdrawn route with `quota_policy`, the response also includes
`quota_classification` with the effective policy, optional operation, class,
winning rule and precedence. Classification precedence is an exact verified
principal mapping, then the longest matching attributed CIDR, then the public
fallback. These inputs are simulation-only: Route Test does not authenticate
the supplied principal, infer identity from client headers, or execute the
route's authentication middleware. A principal mapping is considered only
when the selected route configures its authentication method, domain, and JWT
issuer and the subject can be supplied by that method; otherwise classification
falls back to CIDR or public. The supplied address is treated as
attributed only for this hypothetical calculation, and the principal subject
is never echoed in the result.
For an approved CORS preflight, Route Test ignores the hypothetical principal,
uses the unauthenticated address classification, and omits the route operation
because serving charges only the application and class/caller budgets.
Denied or malformed preflights retain ordinary route classification.
Withdrawn routes are rejected before quota admission and have no quota
classification.

After upgrading a server containing duplicate blocks, refresh any already-open
Console before editing. The server refuses old cross-block selectors even if
the raw configuration revision is unchanged. Fresh selectors count declaration
order across all blocks sharing the listener, raw server-name multiset, match
type and path. Name order is insignificant; duplicate counts, case and spaces
are preserved. The Console pins edits and ID-less navigation to the projection
revision; a stale editor must be refreshed. A prior declaration-changing edit in
a batch requires a new projection before another ordinal edit. These refusals
occur before persistence and do not change serving traffic. The route tester
also returns `base_version` alongside emitted candidate selectors.

### Diagnose a request

**Operations → Diagnose** (`/operations/diagnose`) offers local symptom search
and six topics. Choose **No request ID? Find the affected scope** to start with
recent scope evidence, or select **Exact request timeline** to trace a known
request ID. Selecting a tool opens its form; **Diagnose** runs it separately.
Use **Change diagnostic** to return to the picker without losing the current
form or finding. Selecting another tool cancels the previous work.

**Route and upstream** asks why one request went to the wrong upstream or
failed on the intended route. It posts the method, host,
path, optional `X-Request-ID` and intended target to `POST /api/v1/diagnose`.
The Console loads the Diagnose panel only when you open this tab.
It renders the same `jul.diagnosis.v1` finding as `jul diagnose`, with
separate **Simulated route**, **Observed request**, **Upstream attempts**,
**Limitations** and **Next check** sections, and the raw finding under
**Diagnosis finding**. **Upstream attempts** lists each attempt the access
record holds, in order, then the backend that responded, if any.

Unlike the route tester above, the simulation uses the **serving** generation,
not the configuration source, and needs no `config:write`. The tab needs
`status:read`; without it the Console shows the denial and sends nothing.
Without `observability:read` the finding is `evidence.permission_denied` and
still shows the simulation. **Cancel** aborts an in-flight diagnosis, and the
Console reports that no finding was produced. Targets are shown in their
published form, never with a resolved secret, and a secret-sourced backend
address reads `***`. Upstream attribution is `observed` only when the record
lists every attempt; see [Diagnose a request](ask-jul.md#diagnose-a-request).

To investigate a route without a request ID, choose **Route authentication**
and enter its stable route ID. With `status:read`
and `observability:read`, you can see the installed checks, recent results and
the guarding egress generation, then open **Security** for its read-only
posture view. See [Route authentication](auth.md#diagnose-route-authentication).

With the same grants, choose **Process headroom**
for process and inspection measurements, or **Listener admission**
for separate TCP and QUIC gate evidence. Neither
question takes a request ID. **Open Overview** links to the read-only capacity
screen. See [resource pressure](diagnostics.md#diagnose-resource-pressure).

Choose **Discovery refresh** and enter its configured
pool name and scheme to see accepted membership, current eligibility and
worker outcomes separately. Both read grants are required. There is no
request ID or write action. **Open Overview** opens the separately authorized
runtime status screen. See [Diagnose discovery](service-discovery.md#diagnose-discovery).

For the bounded S1 finding `route.unexpected_selection`, the panel also offers
**Review route correction**. It posts the selected finding to
`POST /api/v1/diagnose/proposal`; review shows Jul's full native diff,
validation, lifecycle and sharing/postcondition details. The current fixture
diff is one route removal plus 65 value-free wildcard lifecycle projections.
**Revalidate and export patch** reruns the evidence and source checks before
showing the typed operation; **Copy patch JSON** copies only that handoff, and
**Reject proposal** clears it. Editing diagnosis inputs or changing the
credential/permission identity invalidates both finding and proposal.

The proposal needs `status:read`, `observability:read`, `config:write` and
`config:raw`. It never applies, stages, writes or reloads configuration. Export
is not approval to apply; managed apply or file-owned source-control changes
remain separate, operator-owned workflows. See the [bounded S1 walkthrough](ask-jul.md#review-a-route-correction).

### Match predicates, response headers and CORS

A route projection (`GET /api/routes`) reports a location's method predicate
in full (`methods`, never operator-sensitive) and a compact, value-free
summary of its header/query predicates (`predicates`), whether it has a
response-header policy (`response_headers: true`), and its CORS policy, when
configured (`cors: {enabled, allowed_origins, allowed_methods, allowed_headers,
exposed_headers, allow_credentials, max_age}`) — the operator's configured
values, not the compiled runtime form. Individual header/query predicate values
and `response_headers` operation values are not projected: they may be
operator-sensitive, and the route tester above already explains a rejection in
full for a specific request. A change to any of them surfaces in the structured
diff — predicates through the route's re-keyed add/remove pair (editing a
predicate set changes the route's identity, ADR 0018 §14), response headers and
CORS through their own named, value-free modification entries.

Three guided drawers in the route detail view cover the typed patch API
(`location_set_predicates`/`_clear_predicates`,
`location_response_headers_set`/`_clear`, `location_cors_set`/`_clear`), each
replacing what it edits wholesale — the same convention the WAF and auth
editors use. Because header/query predicate values and response-header
operation values are not projected, opening either editor on a route that
already has them starts from a blank form and says so explicitly: saving
replaces the whole set, so re-add anything the route should keep. The CORS
editor has no such gap — every field is projected, so it seeds and round-trips
completely.

### Restart-required changes

A few settings are fixed when the process starts and cannot take effect on a hot
apply. The clearest case is **automatic HTTPS (ACME)**: the issued-domain set and
issuer are frozen when the autocert manager is built at startup, so enabling
ACME, adding or removing domains, or changing the issuer cannot be hot-applied.
The same applies to other startup-bound settings:

- **Listener bind-time settings** on an address the server already holds — the
  listener read/read-header/write/idle timeouts, the max header bytes, and
  toggling HTTP/3 or h2c. These come from
  the first server block on each `listen` address and are fixed when the socket
  is bound; adding a *new* listen address is still hot-applied. The global
  `rate_limit.max_conns` admission cap is hot on retained listeners (#106).
- **TLS minimum version** on an existing listener; admin listener client-auth
  policy also stays restart-bound. Data-plane client-auth policy (mode, CA,
  CRL, SANs) hot-applies to new handshakes on post-tag `main` (#486, Beta),
  including in-place CA/CRL changes followed by a reload.
- **Tracing provider/exporter identity** — enabling/disabling tracing or changing
  the endpoint requires a restart. `sample_ratio` hot-applies to new root spans.

The Console previews the complete candidate and offers **Save for next restart**
when the lifecycle permits `stage_restart`; this persists a validated candidate
without changing the live runtime. A forced hot apply of a restart-bound
candidate is refused without persistence, with a distinct restart-required
outcome. File-owned deployments edit their external source and restart through
their provisioning workflow. Removing ACME is not restart-required (the
listener swaps to static certificates on the next reload). See
[tls-acme.md](tls-acme.md#restart-required-acme-changes) and
[reload-semantics.md](reload-semantics.md).

### Apply outcomes

An apply is never just "success" or "error": the reload model has an
*applied vs. serving* gap (see [reload semantics](reload-semantics.md)), and the
L4 stream reload is asynchronous, so the console folds the raw apply signals —
whether the write was accepted, whether a reload is still pending, the polled
stream-reload status, and any restart-required rejection — into **one explicit,
severity-tagged outcome banner**. The primary operator outcomes are:

- **Applied and live** *(success)* — the write was accepted and the running
  server has been observed serving the new configuration. Nothing further is
  required.
- **Configuration already effective** *(success)* — the write was validated
  and accepted, but the server proved that its serving semantics were already
  current. No runtime generation or subsystem resource was replaced.
- **Applied — runtime reloading** *(info)* — the write was accepted and saved,
  but the hot reload has not yet been confirmed live. The banner clears itself
  to *Applied and live* once a runtime snapshot confirms the change; this is the
  normal transient state immediately after an apply.
- **Applied with a degraded subsystem** *(warning)* — the HTTP configuration was
  accepted, but an **asynchronous subsystem reload failed** — most commonly the
  L4 stream (`[[stream]]`) proxy, whose reload runs after the response is sent.
  The banner names the failed subsystem and its error so the operator can act,
  rather than the failure being buried in the overview.
- **Saved for next restart** *(info)* — the validated candidate was staged;
  the live runtime is unchanged until the process restarts. A later stage
  update preserves the original rollback base.
- **Restart required — change not applied** *(blocked)* — a hot apply attempted
  a startup-bound change; **nothing was saved**. Preview and stage the complete
  candidate when the managed write path permits it.

The banner reports success and info outcomes with a capabilities tally (how many
feature groups are active) and, for the two non-live outcomes, surfaces the
actionable detail inline. See [reload-semantics.md](reload-semantics.md) for the
underlying *applied vs. serving* model that motivates the distinction.

### Configuration authority banner

`GET /api/runtime/overview` carries an `authority` object
(`config_authority`, `config_authority_source`, `config_state`, and — in
managed mode — `drift`/`drift_detected_at`) reflecting ADR 0019's
`[global].config_authority` field. The Console renders it as a persistent,
global banner, separate from the per-apply outcome banner above:

- **`file_owned`** (the default) — the banner explains that an external file
  or GitOps pipeline owns the configuration, names `config_authority_source`
  so an operator can tell "declared" from "defaulted," and every write
  control (raw/settings/patch editors, the trust-policy patch, stage/discard,
  history rollback) is disabled with the server's own reason rather than
  hidden — the Console still shows *why*, and preview/validate/diff/lint/
  history-list/export stay fully available.
- **`managed`, no drift** — editors behave exactly as documented elsewhere in
  this file.
- **`managed`, drift detected** — the banner turns into a blocking notice
  naming the drifted-since timestamp and offers the **adopt external file**
  flow (`GET`/`POST /api/config/adopt-external`), which previews a diff
  against the last managed configuration and requires explicit confirmation
  of the reviewed file digest. **Review and adopt** opens that review.
  Ordinary write controls stay disabled until the operator adopts or restores
  the file to match the managed baseline.
- **`managed_unadopted`** — a fresh managed boot with no established
  baseline; the banner asks for the same one-time adoption before any
  ordinary write is allowed. **Adopt now** opens that review.
- **`managed_inconsistent`** — a bounded reason (e.g. a corrupted or missing
  baseline marker) is shown verbatim; this generally means investigating
  storage rather than editing the configuration.

**Server denial is authoritative; the banner and disabled controls are a
convenience.** Every mutating endpoint independently refuses the operation
with `409 config_authority_read_only` in `file_owned` mode, so a client that
bypasses the Console gains nothing.

### Listener changes

Adding or removing a `listen` address **is** hot-applied: the reload binds new
listeners and drains removed ones without a restart. To keep that honest, the
apply first **probes every newly introduced address** — a quick bind-and-close —
so an apply that adds an unbindable port (already in use by another process,
invalid, or privileged without permission) is rejected before it is persisted,
rather than being recorded as applied while the new listener silently never
serves. Addresses the running server already holds are not probed (that would
always fail), and removals introduce nothing to probe. Newly added `[[stream]]`
(L4 TCP/UDP) listeners are probed the same way, so the apply is equally truthful
for stream deployments. See [reload semantics](reload-semantics.md) for the full
*applied vs serving* model.

### Admin self-lockout guard

The raw editor can edit the `[admin]` block itself, which means a single apply
could change how you reach the console — and unlike any other change, you cannot
roll it back from a console you can no longer reach. To prevent that, an apply
that would **disable the admin interface, move its listen address, change its
TLS or client-certificate policy, rotate its token, or disable the web console**
is held with **HTTP 409** and
`admin_change: true` the first time, listing exactly what would change. Nothing
is written. The console shows a confirmation dialog enumerating the changes; on
confirm it re-applies with `?confirm_admin=true` and the write proceeds. An apply
that leaves the `[admin]` block unchanged is never gated, and changes that only
*widen* access (enabling admin or the console) are not gated either.

### Guided editors — scope (v2)

The Routes panel creates HTTP locations through one **ordered structured
patch batch** rather than by appending browser-generated TOML. The editor has
explicit modes:

- **Add to an existing server** selects the complete server identity — exact
  `listen` plus an order-independent, case-sensitive `server_names` set — and
  emits `location_add` first. It never emits `server_add` in this mode.
- **Create a new server** rejects an exact identity collision and emits
  `server_add`, then `location_add`, then optional modifiers in deterministic
  order: auth, cache, rate limit, and middleware-plugin attachments. Plugin
  attachment order is the operator's middleware order.

Server-name order is canonicalized only for keys and display; comparison remains
case-sensitive. Browser-session route restoration stores that full server
identity plus the location's match type and path. A legacy listen-only selection
is restored only when the listener is unambiguous, so sibling virtual hosts on
one listener cannot be selected accidentally.

The creator supports only actions it can represent faithfully: static files,
HTTP reverse proxy, redirect, deny, and fixed-status return. Native gRPC,
gRPC-JSON transcoding, FastCGI, uWSGI, and handler-plugin actions use their
protocol-specific editor or the raw configuration escape hatch. The Console
never silently substitutes an HTTP proxy for an unsupported protocol.

Every route-side one-operation edit and every creation batch uses the same
`POST /api/config/patch/preview` handoff. The resulting pending draft preserves
the exact ordered operations, canonical base version, combined and per-operation
summaries, validation issues, structured diff, and backend lifecycle verdict.
All comparison handoffs are memory-only and bound to the originating credential;
no comparison or operations are restored from session storage. ConfigPanel may
request source separately from the `config:raw`-gated candidate endpoint.

`config:write` gates creation, cloning and quick edits. Full comparison previews
also require `config:raw`, which controls source visibility and the raw escape
hatch. `config:apply` independently gates the final write. A writer without raw
access must request administrator review or an explicit raw grant; masked values
are insufficient because comparison results expose equality (#645).

For structured patches, ConfigPanel treats the backend lifecycle assessment as
the sole authority. A hot-capable preview goes to hot apply. A valid
restart-bound preview goes directly to planned-restart staging instead of first
submitting a doomed hot request. When a managed staged configuration already
exists, an eligible patch updates that staged configuration. Missing, invalid,
or lifecycle-rejected metadata fails closed and requires a fresh preview.

> **Draft generation vs. typed structured edits.** Guided editors that have not
> yet migrated may still open a TOML draft in the raw editor. Route and App
> creation/deletion no longer do: they build typed operations and use the shared
> batch-preview handoff. A route is identified by match type + path inside its
> exact parent server; a virtual host is identified by listener + the complete
> order-independent, case-sensitive server-name set. Identity changes are
> therefore reflected truthfully in the diff as removal plus addition.

The Apps **New app** editor creates an upstream through one deterministic ordered
batch. It emits `upstream_add` first, then any additional backends, the complete
active-health-check block when enabled, non-secret discovery settings when
selected, optional server creation/protocol preparation, and the final route
mount. Mounting is explicit: **No route mount**, **Existing exact server**, or
**New exact server**. The Console never infers a virtual host from a listener or
from a blank host-name set.

HTTP mounts use `proxy`; native gRPC mounts use only `grpc_proxy` and never fall
back to HTTP. Existing TLS servers already provide HTTP/2 and are not mutated.
Existing plaintext servers are eligible only when h2c is already enabled. A new
plaintext gRPC server may enable h2c only on an unused dedicated listener, because
that setting is listener-address scoped and must not alter sibling virtual hosts.
Token-required Consul/Kubernetes creation stops before preview: typed App patches
never collect, reveal, or silently omit a new secret, and the raw-editor escape
hatch is shown only to an operator with `config:raw`.

The TLS panel provides **guided creation** of a new TLS-enabled server via
**New TLS server** — a static certificate or automatic HTTPS (ACME) in staging
or production, with optional mutual TLS — generated as a `[[servers]]` block and
routed through the same Validate → Diff → Apply pipeline. Route creation
includes guided **auth** (CIDR allow/deny, HTTP Basic, JWT, or forward-auth).
DNS-01 creation selects RFC 2136, requires the update server/zone, CA-facing
authoritative observers, TSIG key name and a secret **reference**, and explains
wildcard scope and staging. All observers must see the exact TXT before
submission. A propagation error calls for checking their replication and egress;
increasing the timeout does not make an unobserved public secondary visible.
Explicit one-hop CNAME mappings are configured in raw TOML, with separate
per-owner alias observers and target observers; both are checked before every
submission or retry. See
[delegation and propagation](tls-acme.md#delegation-and-propagation).
The Console explains automatic ECDSA/RSA selection and separate certificate
orders. The preview describes only the generated block and warns that a shared
listener can have stronger TLS/client-auth policy or HTTP/3 enabled. The
certificate status shows each variant's availability and renewal errors.
Provider, certificate-name and account changes are restart-bound: stage them
and restart rather than expecting partial hot publication. File-owned
configuration remains preview-only; writes require the usual permissions.
An ACME-disabled build rejects the candidate during validation. Existing
advanced ACME settings remain editable in raw TOML.

Beyond creation, several settings are edited **in place** through structured
patch operations that are previewed as a diff before they apply: a route's proxy
target, its **match** (path + type) and its **action** (proxy / static /
redirect / return / deny — richer actions such as gRPC, transcoding, FastCGI and
handler plugins stay raw-only), per-location cache and rate-limit toggles, a
per-location access-control (auth) rule, a per-location WAF override, a server
block's **host names** (`server_names`), upstream backend add/remove,
the upstream load-balancing strategy, active health checks, and dynamic
service discovery (DNS, DNS SRV, Consul, or Kubernetes — provider ACL tokens
are preserved server-side and never leave the box),
per-server limits/timeouts, the per-server HTTP/3 and h2c protocol toggles
(HTTP/3 requires TLS on the listener; h2c applies to plaintext listeners only),
the global distributed-tracing exporter (a guided `[observability.tracing]`
editor covering exporter, collector endpoint, sample ratio, service name, and
transport security), and **WASM plugins** (the **Plugins** panel: declare a
global `[plugins.NAME]` — module path, type, host capabilities and limits,
config — and attach or detach middleware plugins per route; handler and
server-level plugins stay raw-only) |

Whole **servers, routes, and upstream pools** can be **created and deleted**
through structured patch operations — `server_add` / `server_remove`,
`location_add` / `location_remove`, and `upstream_add` / `upstream_remove` —
each previewed and applied through the same validated pipeline. Route and App
**Danger zones** implement a deliberate two-step destructive flow: first preview
the exact typed removal against the pinned base version, then show an accessible
confirmation containing the target identity, operation JSON, ordered summaries,
validation output, lifecycle outcome, and explicit no-cascade scope. Confirming
only hands the preview to ConfigPanel; it does not apply from the drawer. Cancel
performs no handoff or write.

Route deletion is exact and non-cascading. `location_remove` targets one match
type + path inside one exact server identity. `server_remove` targets one exact
server and removes its contained locations only; it does not delete referenced
upstreams, applications, credentials, plugins, sibling virtual hosts, or other
resources. App deletion is one `upstream_remove` operation and is blocked while
projected routes reference the pool; the drawer shows a bounded dependency list
and links to Routes, while the backend re-checks references during preview so a
race is rejected visibly. The server still enforces missing-target, final-server,
and referenced-upstream protections. The backend/API also accepts sparse
`global_set`, `compression_set`, and `rate_limit_global_set` operations. Omitted
fields are preserved; explicit false, zero, empty string, and empty-list values
retain their documented parser semantics; summaries list field names only. `rate_limit.max_conns` is hot (#106) through the stable listener admission
limiter; lowering the cap affects new admissions without terminating existing
connections. Every `global_set` field (`log_level`, `log_format`,
`worker_threads`, `shutdown_timeout`, `reload_timeout`,
`redact_min_secret_length`) is also hot. The Global and Traffic Controls forms
use these sparse typed operations after #81, preserving omitted/dormant values;
the cache form retains its validated-TOML path and lifecycle-assessed staging
when the candidate requires it, including hot-reloadable trusted origin tag
headers (`[cache].tag_headers` and `[cache].strip_tag_headers`, #621), and embeds
the **Scoped Cache Invalidation** operator workflow (**Select Scope → Preview →
Confirm → Execute → Observe Result / Recover**) backed by
`/api/v1/cache/purge*`. Any edit to the selector inputs or change in RBAC
permissions while confirmation is open automatically invalidates the active
preview; broad-scope selections (`host`, `all`, `>= 100` resources, or
truncated previews) require an explicit confirmation checkbox before execution.
The raw editor remains available.

The **Streams** panel adds guided **creation and in-place editing** of L4
(TCP/UDP) reverse-proxy listeners (`[[stream]]`): the listen address, protocol,
default backend (`proxy_pass`), SNI routing table (TCP — enables SNI inspection
without terminating TLS), TLS passthrough, the PROXY protocol direction, and the
connect/idle timeouts. UDP listeners reject the TCP-only fields (SNI routes, TLS
passthrough, PROXY protocol), matching the validator. In a build without the
`stream` tag the editor still works, but a lean binary refuses to start with
`[[stream]]` declared, so the panel warns up front.

The **Streams** and **Plugins** panels carry a **GA** badge: per the
[maturity model](adr/0003-maturity-and-ga.md) they meet the GA bar and are
stable for production use, while newly shipped surfaces will be labelled per
ADR 0003 until they complete the same evidence gates. The [status matrix](status.md) is the source of truth for each
feature's level.

The TLS panel's **Mutual TLS** section adds guided **in-place editing** of
client-certificate authentication on a TLS listener. The server-level editor
sets the verification mode (`none` / `request` / `require`), the CA bundle and
optional CRL presented certificates are checked against, and an optional SAN
allow-list (`[tls.client_auth]`); a per-route **require client certificate**
toggle (also offered from the Routes detail) sets a location's
`require_client_cert`. Both edits route through Validate → Diff → Apply. On
post-tag `main`, server-level data-plane policy swaps for **new handshakes** on
reload; established connections retain their accepted identity. Per-location
`require_client_cert` is enforced on the next request. The original stable
v2.0.0 client-auth policy was restart-bound, and admin listener client auth
still is; see [mtls.md](mtls.md).

With mutual TLS now guided, the [capability matrix](#capability-matrix) below is
the authoritative, per-feature breakdown of what is guided-editable versus
raw-only today.

The Routes panel filters the location list client-side by **action** — including
the protocol-adapter kinds (proxy, gRPC, gRPC transcode, FastCGI, static,
redirect, deny, return) — and by **feature** (auth, cache, compression, rate
limit, warnings), so large configs stay navigable. Filters persist across
sessions and never call the server.

### Web application firewall (WAF)

The Security panel reports the WAF posture truthfully rather than implying a
single uniform policy:

- The **coverage summary** shows how many locations the firewall protects and,
  when they differ, the block/detect/CRS split — so a partial or mixed rollout is
  never flattened into one badge.
- The guided **WAF editor** seeds from, and writes, only the global
  `[waf]` policy. When one or more locations define their own
  `[[servers.locations.waf]]` override (which **replaces** the global policy for
  that location wholesale), the panel lists each override (route, mode, CRS) and
  the edit button is labelled **Edit global** to make clear it does not touch
  those per-location policies.
- Each listed per-location override has its own **Edit** action that opens a
  guided per-location editor. It controls the **full override** — the basic
  knobs (enabled, mode block/detect, the embedded CRS) plus the advanced SecLang
  fields (block status, paranoia level, request-body limit, response-body
  inspection, rule files and inline rules) — and applies the change through
  structured patch operations (`location_waf_set` / `location_waf_clear`)
  reviewed as a diff, so it never hand-edits nested TOML. Because the editor
  seeds **every** field from the running config, a save **replaces** the override
  faithfully (round-trips) rather than clobbering rules it never showed; it also
  refuses a save the server would reject (an enabled override with no rules, an
  out-of-range block status or paranoia level). **Clear override** removes the
  block so the location inherits the global policy again.
- A route that still inherits the global policy can gain an override from the
  **route detail** drawer: its quick edits offer **Add WAF override** (seeded
  detect-first), while a route that already overrides offers **Edit WAF
  override**. Both use the same structured patch ops and diff review, so an
  override can be added, tuned, or removed without leaving the route surface.
- The read-only **Serving WAF policy** card (#440) shows what the serving
  generation actually enforces, from the compiled engines: generation and
  compile time, the linked Coraza version and the embedded CRS version read
  from the rule set itself, route coverage (inheriting / own policy / turned
  off / not inspected), and per policy the mode ("detect only — not blocking"
  is spelled out), CRS paranoia (marked when it is the CRS default), request
  body limit, response inspection, compiled-rule counts by source class and a
  content digest of the rule files read from disk. It never shows a rule file
  path or rule text, and it warns when the saved global configuration differs
  from what is serving (a reload pending or not applied). See
  [waf.md](waf.md#effective-policy-and-provenance).

In a build without the `waf` tag the editors still work, but the apply preflight
rejects a config that enables the WAF (globally or per location), so the Security
panel warns up front and an apply diff flags the enable — matching the Plugins
and Streams panels.

### Trusted client address

The Security panel lists every listen address with its trusted-proxy posture:
how many ranges it trusts, which forwarding-header preference applies, and the
hop limit. A range covering the whole address space is badged **trusts every
client**, mirroring the `jul lint` finding, because such a range lets any client
assert any address.

The editor is **listener scoped**, and says so: the change is applied to every
`[[servers]]` block on that address in one operation, because Jul derives the
client address before the `Host` header selects a block. Editing "a virtual
host's" policy in isolation is not a thing that exists.

Three properties of the editor are deliberate:

- **It validates nothing locally.** CIDR canonicalisation, the header enum and
  the hop range are checked by the server, and its error is what the operator
  sees — so the Console can never disagree with the configuration it edits.
- **"None — always use the transport peer" is a real setting**, distinct from
  leaving the preference at its default. It sends an explicitly empty header
  list, which means no HTTP forwarding header is read even from a trusted
  peer. If inbound PROXY protocol is enabled, its validated source becomes
  the transport peer before this setting is applied.
- **It requires its own permission,** `config:trust`, not `config:write`.
  Widening `trusted_proxies` lets the named range assert any client address to
  authentication, rate limiting, the WAF and the audit trail, so it is held to a
  separate grant and recorded under its own audit category
  (`config.client_address`). A history rollback that changes this policy also
  requires `config:trust`, even when the caller has `history:rollback`. Enabling
  inbound `proxy_protocol` with an unchanged trusted range also requires that
  grant, because it accepts a new source of asserted client addresses. No
  predefined role except `admin` holds the trust grant.

**Trust no proxy** clears the policy from every block on the listener, returning
it to peer-only identity.

### Audit log

Security- and config-relevant actions (apply, rollback, reload, auth failures)
are recorded as attributable, metadata-only events — never tokens, credentials,
or bodies. Each event carries the server-authenticated **actor** and the
non-secret **token ID** of the credential used (both shown as columns in the
Audit panel), so a change can be traced to the principal that made it without
exposing any secret. By default they live in a bounded in-memory ring buffer
(10,000 events) queryable at `GET /api/audit` and exportable as JSON/CSV.

CSV preserves the existing nine columns and appends captured authentication metadata:
`id,time,actor,operation,resource,result,detail,source_ip,token_id,provider_name,role,permissions`.
The Audit panel also shows provider, role and effective permissions. JSON exports
and durable JSONL carry the same optional fields. OIDC provider names come from
configuration, never raw claims; effective role and concrete catalogue permissions
come from the admitted identity, so later policy changes do not rewrite history.
CSV separates permissions with spaces. An event without an authenticated credential
has an empty ID and no role/permissions; local token events have no OIDC provider.
Open-mode compatibility identities are projected as anonymous audit/history
metadata, consistently with the current-identity endpoint.
Credential rejections produce an `auth.fail` event with anonymous actor, socket-peer source
and a fixed failure category; failed tokens, request data and client-supplied
identity are not copied. Authentication success followed by authorization 403
is not an authentication failure. Admission and transport gates still run
before authentication, and this does not add token-management APIs.

For compliance or incident review, set a durable sink so the trail survives
restarts and ring-buffer overwrite:

```toml
[admin]
audit_log_file = "./jul-data/audit.jsonl"   # append-only JSONL; one event per line
audit_log_rotate_max_mb = 100               # rotate to a backup at this size (default 100)
audit_log_rotate_keep = 14                  # retained rotated backups (default 14)
```

Each event is appended as one JSON object per line, after the same redaction
applied to the in-memory copy. The parent directory is created if missing. The
sink rotates at `audit_log_rotate_max_mb` and retains `audit_log_rotate_keep`
timestamped backups; rotation is by size and count only — backups are never
deleted by age, so a quiet system keeps its full trail.

The durable sink is **fail-loud**: if the file cannot be opened at startup, or a
write fails later, the server keeps recording in memory (so the admin API is
never taken down) **and** surfaces a degraded `audit_sink` on the runtime
overview (`GET /api/runtime/overview`), which the Console renders as a banner —
rather than silently dropping the trail. Durability favors immediate writes over
per-event `fsync`: events are written as they happen but not flushed to stable
storage on every record, an explicit trade-off. Durable writes are synchronous
and can contribute filesystem latency; a sink failure does not roll back the
audited operation. Named RBAC credentials carry their authenticated principal
and public token ID; valid legacy credentials use `shared`, and unauthenticated
events use `anonymous`. The separately selected #602 correction adds anonymous
credential-rejection events and appends credential IDs to CSV while preserving
the existing column positions. See [the RBAC spec](specs/console-rbac.md).

## Capability matrix

What each server capability supports from the console today. **Surface** is one
of: *Guided-create* (a form generates a new block), *Structured-edit* (an
in-place edit applied as a reviewed patch), *Read-only* (shown but changed via
raw TOML), *Raw-only* (no dedicated surface; edit the TOML), or *No surface*.

| Capability | Surface | Panel |
| --- | --- | --- |
| Server blocks / virtual hosts | Guided-create · Structured-edit (limits/timeouts, host-name rename) | Routes, TLS |
| HTTP routes / locations | Guided-create · Structured-edit (match path/type, action, proxy target, cache, rate-limit, WAF) | Routes |
| Match predicates (method / header / query) | Structured-edit (per-location, replaces the whole predicate set) | Routes |
| Response headers / CORS | Structured-edit (per-location, replaces the whole operation list / policy) | Routes |
| gRPC proxy / transcoding, FastCGI, redirect, deny, return | Structured-edit (switch action: redirect/return/deny) · Read-only for gRPC/transcode/FastCGI/plugin | Routes |
| Response cache | Structured-edit (global + per-location toggle) | Traffic Controls, Routes |
| Compression | Structured-edit (global) | Traffic Controls |
| Rate limiting | Structured-edit (global + per-location toggle) | Traffic Controls, Routes |
| Access control (auth) | Guided-create · Structured-edit (per-location: CIDR / Basic / JWT / forward-auth) | Routes, Security |
| TLS / HTTPS | Guided-create (New TLS server) · Raw-only to edit existing | TLS |
| Mutual TLS | Guided-create (within the TLS editor) · Structured-edit (data-plane mode / CA bundle / CRL / SAN allow-list — new handshakes on post-tag `main`; per-location require-client-cert — next request) | TLS, Security, Routes |
| Automatic HTTPS (ACME) | Guided-create (within the TLS editor) · Raw-only to edit existing | TLS |
| HTTP/3, h2c | Structured-edit (per-server toggle; HTTP/3 requires TLS, h2c plaintext only) | Routes |
| Upstream pools | Guided-create · Structured-edit (backends, strategy, health checks, discovery) | Apps |
| Load-balancing strategy, health checks, service discovery | Structured-edit | Apps |
| Web application firewall (WAF) | Structured-edit (global + per-location, incl. advanced fields: block status / paranoia / body limits / rule files / inline rules / response-body inspection) | Security |
| Secret references | Read-only (externalize helper) | Security |
| Server limits / timeouts | Structured-edit | Routes |
| Plugins (WASM) | Structured-edit + .wasm upload (global defs: path/type/capabilities/limits/config; attach/detach middleware plugins per route; upload module via file picker; handler & server-level plugins stay raw-only) | Plugins |
| L4 stream proxy | Guided-create · Structured-edit (listen, protocol, default backend, SNI routes, TLS passthrough, PROXY protocol, timeouts) | Streams |
| gRPC-JSON transcoding | Guided-create (upload descriptor, inspect HTTP bindings, generate route) · Read-only for existing transcode routes; gRPC passthrough remains raw-only | Transcode, Routes |
| Tracing / OpenTelemetry | Structured-edit (global guided editor: exporter / endpoint / sample ratio / service name / transport) | Traffic Controls, Status |
| Access logs | Structured-edit (`enabled`, sinks, file, format, rotation) + bounded live tail; changes hot-apply (#98) | Traffic Controls, Operations |
| Admin listener | No surface | — |
| Config history / rollback | Full (view + rollback) | History |
| Audit log | Full (filter + export) | Audit |

The guided surface grows continuously per [ADR 0004](adr/0004-console-ui-invariants.md);
rows move from *Read-only* / *Raw-only* to *Structured-edit* as editors ship.

### Build-tag degradation

Several capabilities are compiled in only with their build tag (the `Full`
edition includes them all; the lean `Core/OSS` build omits them). When a tag is
absent the console **degrades transparently** rather than failing opaquely: the
editor stays usable, but the limitation is disclosed up front and the apply
preflight rejects a config that would enable the missing feature, so a draft is
never silently dropped.

| Feature (tag) | Panel | When the tag is absent |
| --- | --- | --- |
| WASM plugins (`wasmplugins`) | Plugins | Banner in the panel; apply diff warns; preflight rejects a config that declares plugins |
| L4 stream proxy (`stream`) | Streams | Banner in the panel; apply diff warns; a lean binary refuses to start with `[[stream]]` |
| Web application firewall (`waf`) | Security | Banner in the panel; apply diff warns; preflight rejects an enabled WAF |
| Distributed tracing (`otel`) | Traffic Controls | Apply diff warns that spans only export from an `otel` build (config is accepted; tracing is a no-op otherwise) |

## Testing the console

The console has three complementary test layers:

| Layer | Command | What it covers |
| --- | --- | --- |
| Vitest unit (361 tests) | `pnpm test` | Pure component logic, Zod schema parsing, lib helpers, React-Query mutations |
| Go over-the-wire e2e | `go test ./internal/admin/` | Real HTTP against the admin router; request/response contract |
| Playwright browser smoke | `pnpm e2e` | Built SPA rendered in Chromium; overview → edit route → diff → apply → rollback |

### Playwright browser smoke (`e2e/smoke.spec.ts`)

The smoke test mounts the **built SPA** via `vite preview` and intercepts every
`/api/*` call with `page.route()` — no Go server is needed. This catches a
class of bugs that pass the other two layers: schema drift between the Zod
schemas in `client.ts` and the mock fixtures causes a `ZodError` inside the SPA
which surfaces as a panel-error boundary, failing the assertion. Run it after
`pnpm build`:

```bash
pnpm build          # produces internal/admin/assets/dist/
pnpm e2e            # starts vite preview + drives Chromium headlessly
```

In CI the `console-e2e` job runs the same suite with `pnpm e2e:ci`.

## API endpoint to panel map

The console SPA is driven entirely by same-origin `/api` endpoints. Each panel
consumes the endpoints below.

| Panel / surface | Endpoints |
| --- | --- |
| Overview | `GET /api/runtime/overview` |
| Routes | `GET /api/routes`, `POST /api/routes/test` |
| Apps & Upstreams | `GET /api/apps`, `GET /api/upstreams`, `GET /api/upstreams/{name}/resilience` |
| TLS & Certificates | `GET /api/tls`, `GET /api/certs`, `GET /api/mtls` |
| Security | `GET /api/security`, `GET /api/listeners`, `GET`/`PATCH /api/listeners/{addr}/client_address` |
| Traffic Controls | `GET /api/traffic-controls` |
| Plugins | `GET /api/plugins`, `POST /api/plugins/upload` |
| Streams | `GET /api/streams` |
| Transcode | `POST /api/transcode/descriptor-upload` |
| Search & Discovery | `GET /api/search` |
| Operations | `GET /api/observability/{requests,failing-routes,timeline,upstream-history,cert-history,logs}`, `POST /api/v1/diagnose` (Diagnose tab), `POST /api/v1/diagnose/proposal` (S1 review/export), `GET /api/observability/logs/stream` (SSE), `GET /api/admin/health`, `POST /api/admin/client-errors`, `GET /api/events` (SSE) |
| Audit | `GET /api/audit`, `GET /api/audit/export` |
| Config editor / History | `GET /api/config`, `GET /api/config/history[/{id}]`, `POST /api/config/{history,raw,validate,preview,diff,apply,patch,patch/preview,patch/candidate,patch/apply,rollback}` |
| Setup Wizard | `GET /api/wizard`, `POST /api/wizard/generate` |
| Operational actions | `POST /api/v1/cache/purge/preview`, `POST /api/v1/cache/purge`, `GET /api/v1/cache/purges/{operation_id}`, `POST /reload` |

## Consistency, feedback & discoverability

Every panel reports the same three transient states the same way, so the Console
feels like one product rather than a set of independently built screens (part of
the *Friendliest* pillar, [ADR 0004](adr/0004-console-ui-invariants.md)):

- **Loading.** While a panel's data is still being fetched it shows the shared
  `Loading` indicator — a spinner next to a short label (e.g. *"Loading
  routes…"*) — announced to assistive technology with `role="status"`. No panel
  invents its own bare "Loading…" text.
- **Empty.** When a collection has no items yet (no apps, no routes, **no config
  snapshots**), the panel shows a shared `EmptyState` card explaining what the
  collection is and how to populate it, rather than a blank area or a stray line
  of muted text.
- **In flight.** Long-running actions report progress on the control that
  triggered them. Applying a configuration change swaps the **Apply** button to
  a spinner and *"Applying…"* while the request is outstanding, and the
  **Apply** / **Reset** buttons stay disabled so the change cannot be
  double-submitted.

**Discoverability.** The command palette (jump-to-any-page search) is reachable
from anywhere with `Ctrl/Cmd+K`, and a labelled **Jump to…** button in the
header makes that shortcut visible instead of hidden. The **Timeline** annotates
each event dot with a tooltip and an accessible label describing its severity
and category (e.g. *"Warning severity — tls event"*), so the colour coding is
self-explanatory.

## Accessibility & keyboard operation

The Console is operable by keyboard and screen reader, not just by mouse — part
of the *Friendliest* pillar ([ADR 0004](adr/0004-console-ui-invariants.md)).
Every control is a real focusable element reachable with `Tab` / `Shift+Tab`,
and modal surfaces (the route/app **Drawer**, the **Confirm** dialog, the shared
**Modal**, the **command palette**, and the re-authentication **token prompt**)
behave as proper modal dialogs: focus moves into the dialog on open, `Tab` /
`Shift+Tab` wrap **within** it so focus cannot leak to the page behind, and focus
returns to the triggering control on close (WCAG 2.4.3). The full accessibility
commitments, keyboard-shortcut map, and verification live in
[accessibility.md](accessibility.md).

## Security model

- **Authentication:** all data and mutating APIs require the bearer token when
  `[admin].token` is set, compared in constant time. The token is held in the
  browser's `sessionStorage` only.
- **Same-origin + CSP:** the SPA uses strict `script-src 'self'` and per-response
  editor style nonces, with `X-Frame-Options: DENY` and `nosniff`. The supported
  minimal configuration GUI uses a separate legacy inline-script/style policy.
  The SPA talks only to same-origin `/api` endpoints. #514's bounded review
  records this distinction; it is not universal security certification.
- **Snapshot protection:** History recognizes Jul's timestamped snapshot names,
  including legacy collision suffixes. It excludes the active config and
  does not follow snapshot symlinks.
- **Validate-before-apply:** no edit (form, raw, wizard, or rollback) is written
  unless it parses and validates. An invalid edit is rejected with a message and
  the running configuration keeps serving unchanged.

## Known limitations

- **RBAC is opt-in.** When `[admin].rbac.enabled` is `false` (the default for
  backward compatibility) all Console users share the same `[admin].token`;
  there is no per-user authentication, authorization scopes, session isolation,
  or per-operator audit attribution. Enable RBAC per
  [docs/specs/console-rbac.md](specs/console-rbac.md) to get named principals,
  predefined and custom roles, and per-principal audit attribution. Disabling
  RBAC after it was enabled clears the active policy on the next successful hot
  reload and the server falls back to the configured legacy token (or anonymous
  loopback access when no token is configured). The admin listener address
  remains startup-bound; changing it requires a process restart.
- Token rotation via a hot apply is reflected immediately by the admin server;
  the Console does not need to be restarted to pick up a new `[admin].token`.
- The in-console **Operations → Logs** tail is a bounded, privacy-preserving view
  of recent access-log lines (paths redacted, query strings dropped, User-Agents
  reduced to a coarse family). It shows and filters bounded upstream failure
  reasons when present; the configured sinks (server log, file, or syslog) remain
  the durable, complete record.
- ACME certificate expiry appears in the cert panel once the certificate has
  been issued and its live metadata is available; the
  `jul_tls_cert_expiry_seconds` metric is the always-on source.
- The Status overview reflects the parsed configuration (what is enabled), not
  per-request live counters.

## Global and Traffic Controls typed-patch workflow (#81)

For a quota and admission walkthrough, see
[Single-node traffic protection](traffic-protection.md).

The Global and Traffic Controls screen reads only non-secret projections. The
editable global projection exposes `worker_threads`, `log_level`, `log_format`,
`shutdown_timeout`, `reload_timeout`, and `redact_min_secret_length`; lifecycle
badges are generated from the Go lifecycle registry rather than a React table.
Compression and global rate-limit projections retain dormant values while their
feature is disabled, including compression level/types/precompressed and the
listener-global `max_conns` value.

Global, compression, global rate-limit, and the four server limit fields use
sparse typed operations. Omitted properties preserve the persisted/staged
value; explicit false, zero, empty strings where valid, and empty arrays remain
present. A no-op cannot be reviewed. Final action selection stays
server-authoritative: **Apply live**, **Save for next restart**, or **Update
staged configuration**. `log_format` is hot-reloadable (#91). `max_conns` is hot-reloadable (#106):
new admissions observe the published listener cap while admitted connections
continue undisturbed. Mixed candidates still stage whole when another changed
field is restart-bound.

The Download pacing card edits the node-wide byte-rate and burst settings and
can opt a selected static or non-gRPC proxy route's POST responses into that
same budget. It submits a typed route operation against the projected revision;
the route's method predicate and handler restrictions still apply.
Its preview distinguishes response-writer accepted body bytes from network
emission, and warns about uplink headroom and upstream slots held by paced
downloads. See the [download pacing reference](download-pacing.md) for the
supported routes, protocols and limits. Enabling waits for unpaced requests to
finish; an enable, disable, or pacing edit mixed with another serving change
may reject any new serving-listener request. An enabled rate or burst-only
edit keeps admission open without replenishing budget credit. A simultaneous
change to externally loaded inputs can make a reload mixed. Eligible
routes with plugins are unsupported.
The Overview's Download pacing status reports current grant waiters and
outstanding grants, available credit, plus process-lifetime wait,
queue-rejection and POST admission-refusal counts.
Waiters indicate budget pressure; a grant held by a slow downstream writer
does not by itself prove a slow client. Compare these with upstream admission
and downstream timeout signals. Disabling pacing stops new selections, but
activity can remain while previously selected responses finish.

The Upload pacing card edits the independent `[upload_pacing]` budget and its
three timeouts, and sets a selected non-gRPC proxy route's
`upload_pacing_methods` against the projected revision. An optional measured
downlink suggests an 80% ceiling, and the preview shows how long a 1 GiB body
takes at the configured rate. Enabling waits only for in-flight bodies on
opted-in routes; see the [upload pacing reference](upload-pacing.md).

Each pacing card supports named hard-capped pools. In managed mode, add or
tune a pool in **Traffic Controls**, then select the route in **Route
bindings**. Route bindings require `status:read`. If the route and pool views
are on different revisions, refresh both and reselect the route before
previewing the binding. From a static or proxy route, **Open pacing pools in Traffic
Controls** takes you to the same editor. Eligible unbound routes still use
the parent directly. Route Details shows the serving pool and eligible body
methods separately for each direction, or **No pacing**. If the displayed
configuration revision is not serving, the serving policy is shown as
unavailable rather than inferred from a saved binding.
**Use idle reserved capacity** is independent for each direction. Preview the
affected request methods and scheduling policy before applying. Turning the
switch off keeps the caps and saves the reservations for later use. In
file-owned mode, the card and pool definitions are read-only and show the
TOML handoff. The route's generated TOML shows its current binding.

**Observed for named pools** shows aggregate scheduler evidence, including
settled throughput and reserved-demand readiness. These observations cannot identify
the cause of a single request or establish wire throughput. Use the
**Diagnose** link and supply the host, path, method and request ID to
look for a recorded parent or child admission refusal. A confirmed named-pool
refusal can also include a separately timestamped, current pool sample.
Reserved-demand readiness is not a measurement of reclaimed capacity.

Cache intentionally has no `cache_set`. The editor regenerates the complete
seven-field `[cache]` table from the exact raw fetch and keeps the candidate and
its `base_version` together in memory. It always stages and never offers Apply
live. Raw candidate source requires `config:raw`; typed previews require both
`config:write` and `config:raw`, and the final action independently requires `config:apply`.
Candidate TOML is not serialized to `sessionStorage` or `localStorage`.

## Hot Console mode (HR-06B)

In Full builds, `[admin].console` is hot-reloadable on an already-running admin server. The route mux and admin listener stay in place: each request is pinned to one immutable admin generation and `/`/`/ui` dispatches either the embedded Console or the fallback admin UI from that generation. Turning the Console off therefore does **not** disable authenticated admin APIs. Lean builds report the Console as not compiled/effective and continue to use the fallback UI even when the configured flag is true.

The Runtime settings drawer submits a typed change through the normal lifecycle preview/apply ledger. Disabling the web Console requires an explicit acknowledgement and shows the recovery path before apply: set `[admin] console = true` in the source configuration and reload, or use an authenticated configuration apply/patch API request. The UI waits for the correlated terminal apply result before relying on the Console remaining reachable. `admin.enabled` and `admin.listen` are intentionally not part of this capability and remain restart-required under #97.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.

## Admin admission controls (HR-07A)

The Admin runtime settings drawer can change the live read, write and high-impact
apply request budgets plus the per-transport-client SSE connection cap without
restarting an existing admin listener. Request-rate values preserve the canonical
configuration semantics: zero selects the configured default, a negative value
disables that request class, and a positive value is an explicit requests-per-minute
limit. For `max_event_conns`, zero selects the canonical default (4), positive values
set the cap, and negative/unlimited values are not supported.

Reload does not reset accumulated client quotas. A tighter policy governs the first
new admission after Publish. Lowering the SSE cap never terminates an existing event
or live-log stream; clients already at or above the new per-client cap must fall below
it before opening another stream. Lifecycle badges and preview remain server-derived,
and mixed changes that include `admin.enabled` or `admin.listen` remain whole-candidate
restart/staging operations.


## External Console sign-in

[OIDC authentication](admin-oidc.md) adds one-provider Code + PKCE login as a separate Beta capability released in v2.3.1. The Console shows mapped principal/role and expiry, provides local logout and offers explicit reauthentication after expiry. Local scoped tokens remain available for automation and recovery. Browser sessions use HttpOnly cookies, exact-origin/header CSRF protection and the same server-enforced RBAC catalogue. See the guide for provider evidence, setup, reload revocation and outage limits.

## Comparison privacy and permission changes (#645)

A writer without `config:raw` cannot obtain full configuration comparisons, even
for a public-only edit. The Console explains that an administrator must review
the change or explicitly grant raw access. Rollback review also needs
`history:rollback` plus `config:raw`; adoption review needs `config:adopt` plus
`config:raw`. Public structured read projections retain their existing access.
No opaque comparison is labelled unchanged: insufficient permission is a denial.

Preview assessments, operation payloads and source candidates are held only in
memory for navigation within the same credential. They are never saved in
browser storage, and historical stored drafts are discarded. Reloading the page
requires preparing the change again. Before mounting panels, the Console verifies
identity; credential or permission changes remove cached projections and unmount
old panel state. Privileged operators keep the existing diff and source editing
workflow. API authorization remains authoritative.

## Effective version confidentiality (#644)

Since v2.3.1, effective desired and serving versions are opaque keyed
identifiers scoped to a private durable context. Raw persisted, base, and
history revisions retain their
existing meaning. Provision the key before starting or upgrading, including
read-only and container deployments. See [effective versions, migration and
recovery](effective-versions.md) for comparison rules, legacy pending-state
handling, key backup/loss and the binary-downgrade boundary.


## Cache resource inspector

Traffic Controls → Cache provides a lazy-loaded inspector with configured-host and exact/prefix/glob/tag filters, paginated metadata, policy provenance and recent observed stages. Permission, empty, disabled, partial, truncated, legacy, stale-evidence and failure states remain explicit. Existing purge controls keep their separate grants and confirmations. See [inspection](cache.md#bounded-cache-inspection).

An identity holding only `cache:inspect` can open **Traffic** and use the cache
inspector. The Console entry projection returns only `inspection_only: true`;
it reads no editable configuration, exposes no configured-host catalogue and
shows no editing or purge controls. Enter a known configured hostname. Existing
status/configuration/purge grants retain their previous traffic-control view.
The limited view avoids unauthorized overview/health polling. Unknown publication
dates display `unknown` / `no recorded validation`, including older zero-date
responses. Inspection access still does not grant configuration or purge access.


## Cache cutover on configuration changes

Managed live previews/applies and history rollback accept optional
`cache_cutover=retain|invalidate`; omit it to use configured `reload_policy`.
Raw TOML requests use the query parameter, and structured patch/rollback requests
can use the JSON field. Preview and execution use the same choice. Invalid,
conflicting or repeated options fail before mutation. The choice affects one
live change and does not rewrite persistent policy. `stage_restart` rejects a
one-change override; configure persistent `reload_policy` instead.

`jul apply --cache-cutover=invalidate` and the Console Config/History choice
controls use this server-owned contract. Mandatory matcher/policy/security
invalidation is preserved under retain. An unchanged configuration remains a
no-op; content invalidation uses the versioned cache purge workflow.

A cleanup failure after publication reports the configuration as committed:
`applied_degraded`, `published: true`, and a structured `reload.cache_cutover`
on the Console/reload result. Versioned mutation and exact-ID polling responses
expose `cache_cutover_state` and `cache_cutover_result` with effectiveness,
counts and recovery guidance. Staging reports `staged_for_restart` without live
cleanup. Repair storage and use the versioned purge flow for the previewed
scopes; do not reapply or roll back solely to retry cache cleanup.

See [cache reload behavior](cache.md#cache-data-across-reloads) and
[ADR 0030](adr/0030-cache-purge-recovery-latency-and-cutover.md).
