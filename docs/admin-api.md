# Jul.IA — supported external admin API

> Updated 2026-08-31 · Contract: [ADR 0019](adr/0019-configuration-authority-generated-contracts-and-resource-identity.md) §24–§30

Jul.IA's admin listener serves many HTTP routes. **Being served is not the same
as being supported.** This document defines which of them are part of the
compatibility contract, what a client may rely on, and what deliberately is not
published.

The machine-readable form is [`generated/openapi.json`](generated/openapi.json).
It is generated from the Go route catalog and the Go request and response types
and is checked in CI — it cannot drift from the server. Do not edit it; change
the source and run `make api-contract-generate`.

## The rule

> **A route is part of the external contract only when it is explicitly
> classified as such.**

The route catalog carries a `Stability` field whose zero value is *internal*, so
a route added without anyone deciding is not published. Every internal route
additionally records *why* it is not external, in
`internal/admin/route_classification.go`, and a guard test holds that inventory
and the catalog to exact-set equality in both directions. A route cannot become
external by being useful, by being called by the Console, or by being forgotten.

| Classification | Meaning |
| --- | --- |
| `public` | Supported, and requires no authentication. Only `/healthz` and `/readyz`. |
| `external` | Supported, and requires a credential and a permission. |
| `deprecated` | Still supported and still served, under `Deprecation` and `Sunset` headers, and still described in OpenAPI so a client can find it. |
| `internal` | Served for the Console. Not supported, not published, and free to change shape in any release. |

## Transport: TLS or loopback, on every authenticated route

**A request that arrives in cleartext on a listener that is neither
TLS-terminated nor bound to loopback is refused**, with `403
insecure_transport`, before route lookup and before authentication.

This applies to **every route that consumes an admin credential** — reads as
well as writes, `/api/v1` and the existing `/api/…` routes alike, and
`/metrics`. Only `/healthz` and `/readyz` are exempt, because they are genuinely
credential-free.

There is no override and no configuration key. A server-side bypass would be the
same hole as an `--insecure` client flag.

**What the server promises, and what it cannot.** It refuses to authenticate or
act on an unsafe channel. It does *not* promise that a credential already
present in the request never crossed the network — by the time any handler runs,
the `Authorization` header has already traversed it, and server-side ordering
cannot unsend it. That half of the control belongs to the client, which is why a
Jul CLI refuses a non-loopback `http://` endpoint before it loads or transmits a
token at all.

The refusal carries only `"required": "tls_or_loopback"`. It is returned before
authentication, so anything it disclosed would be disclosed to an anonymous
caller; the listen address is a configuration value and is deliberately absent.

The dedicated lean/full security lanes check every registered route against an
explicit transport-policy inventory and the catalog's permission declarations.
New routes without declarations fail the guard; direct registrations outside
the catalog fail a source-level check. See the
[route-policy review installment](audit/2026-10-06-admin-security-review.md)
for evidence and the remaining #514 line-level review boundary.

Shared admin JSON responses use `Cache-Control: no-store`, including internal
Console responses and error projections. Secret-safe configuration validation
findings use the generic `config` path and content-free guidance rather than
returning parsed field locations that could contain resolved values. They are
not a raw configuration readback. The
[2026-10-08 continuation](audit/2026-10-08-admin-security-continuation.md)
records the new regression evidence and remaining review work.

**Three supported remedies:**

- **Terminate the listener with [`[admin.tls]`](configuration.md#admintls)** (#336).
  This is the first-class answer: the admin listener presents a certificate
  itself, no external component is required, and the gate is satisfied on any
  address. Certificate content and same-path rotation hot-apply without a
  rebind.
- **Terminate TLS in front of a loopback-bound Jul listener** — for example, a
  local reverse proxy or sidecar. The proxy-to-Jul connection must arrive on
  Jul's loopback listener (or use TLS to Jul as well). A remote terminator
  forwarding plaintext to a non-loopback Jul listener still receives
  `403 insecure_transport`; forwarding headers do not satisfy the gate.
- **Bind the listener to loopback** and reach it through an SSH tunnel.

See [compatibility.md](compatibility.md#admin-transport-security-adr-0019-281)
for the migration, and [observability.md](observability.md#scraping-metrics)
for what it means for Prometheus.

## Browser origin: no cross-site requests, no rebinding

After the transport gate and before authentication, every route except
`/healthz` and `/readyz` refuses two browser-borne attacks with
`403 forbidden`:

- **Cross-site request forgery.** A `POST`/`PUT`/`PATCH`/`DELETE` that a browser
  marks as coming from another origin (`Sec-Fetch-Site: cross-site` or
  `same-site`, or, without that header, an `Origin` whose host differs from
  `Host`) is refused. The Console is same-origin and the Jul CLI and scripts
  send neither header, so they are unaffected.
- **DNS rebinding, in open mode only.** With no `token` and RBAC disabled, a
  cleartext request whose `Host` is not `localhost` or a loopback IP literal is
  refused, so a web page whose domain was rebound to `127.0.0.1` cannot read or
  change the configuration. If a local reverse proxy fronts an open-mode
  listener, forward `Host` as the loopback address (NGINX's default
  `proxy_set_header Host $proxy_host` does) or configure a token. Over TLS, and
  whenever a credential is configured, `Host` is not policed.

## The error envelope

Every `/api/v1` response that is not a success has one shape:

```json
{
  "error": {
    "code": "stale_base_version",
    "message": "The configuration changed since this edit was prepared.",
    "details": {
      "base_version": "1c0d5e9a77b34f21",
      "current_version": "9f2c1ab7d4e05863"
    },
    "request_id": "01M1BKZFQ4JH1831PT56ACVT2D"
  }
}
```

- **`code` is the machine contract.** Switch on it. It is drawn from a bounded
  catalogue, and each code maps to exactly one HTTP status.
- **`message` is not.** It is for a human reading a terminal and may change in
  any release. Never parse it.
- **`details` is a bounded, per-code object.** It carries field *paths*, bounded
  contract constants and identifiers the caller itself supplied. It never
  carries candidate bytes, a resolved secret, a token, or a value read from a
  configuration field.
- **`request_id` is server-minted** and echoed in the `X-Request-ID` response
  header. A client-supplied `X-Request-ID` is never reflected. Quote it in a bug
  report: it correlates the response with the server log, which holds the detail
  the response deliberately does not.

The complete catalogue, with each code's status and its `details` shape, is the
`ErrorCode` component in
[`generated/openapi.json`](generated/openapi.json) — generated from the same Go
declarations the server uses, so it cannot be out of date.

Adding a code is an additive change. Changing a code's meaning, or its status,
is breaking and requires `/api/v2`.

## Versioning

`/api/v1` is the namespace. The version is in the URI — not a media type and not
a header — because it has to be visible in a log line, a `curl` command and a
Console link.

**Additive within `v1`:** new optional request fields, new response fields, new
enum members in response-only positions, new endpoints, new optional query
parameters. **A client must ignore response fields it does not recognise.**

**Breaking, requiring `/api/v2`:** removing or renaming a field or an endpoint,
changing a type, narrowing an accepted enum, changing a status-code mapping,
changing the meaning of an error code, or making an optional request field
required.

There is **no implicit version selection** — never from a user agent, never from
a header default. A request to an unversioned path gets the internal, unstable
route it asked for.

## What is published today

| Path | Method | Classification | Permission |
| --- | --- | --- | --- |
| `/healthz` | GET | public | — |
| `/readyz` | GET | public | — |
| `/metrics` | GET | external | `metrics:read` |
| `/api/v1/status` | GET | external | `status:read` |
| `/api/v1/capabilities` | GET | external | `status:read` |
| `/api/v1/config` | GET | external | `config:read` |
| `/api/v1/config/pending-restart` | GET | external | any of `config:read`, `config:write`, `config:apply` |
| `/api/v1/config/applies/{apply_id}` | GET | external | any of `status:read`, `config:apply`, `history:rollback` |
| `/api/v1/config/history` | GET | external | `history:read` |
| `/api/v1/routes` | GET | external | `status:read` |
| `/api/v1/routes/{route_id}` | GET | external | `status:read` |
| `/api/v1/upstreams` | GET | external | `status:read` |
| `/api/v1/upstreams/{name}` | GET | external | `status:read` |
| `/api/v1/listeners` | GET | external | `config:read` |
| `/api/v1/listeners/{addr}/client_address` | GET | external | `config:read` |
| `/api/v1/streams` | GET | external | `status:read` |
| `/api/v1/config/export` | GET | external | `config:read` |
| `/api/v1/config/history/{id}/diff` | GET | external | `history:rollback` **and** `config:raw` |
| `/api/v1/cache/purge/preview` | POST | external | `cache:purge` |
| `/api/v1/cache/purge` | POST | external | `cache:purge` |
| `/api/v1/cache/purges/{operation_id}` | GET | external | any of `cache:purge`, `audit:read`, `admin:manage` |
| `/api/v1/diagnose` | POST | external | `status:read`; request evidence also needs `observability:read`; disk requires `diagnose:disk`; a local handshake requires `diagnose:tls-check` |
| `/api/v1/diagnose/proposal` | POST | external | `config:write`, `config:raw`, `status:read`, `observability:read` |

The probes and the scrape target keep their **current unversioned paths**.
Moving a liveness probe or a Prometheus target under `/api/v1` would break every
deployment for no benefit, and their contracts are already released.

`/metrics` is **external authenticated, not public**: it requires `metrics:read`,
so publishing it as public would describe a contract the server does not
implement and imply an unauthenticated scrape endpoint that does not exist.

### `GET /api/v1/status`

The control-plane state of one server: what is serving, what is persisted, who
owns the configuration and why, whether the file has drifted, whether a restart
is staged, and where the last managed transaction got to.

It also reports **data-plane readiness**, deliberately alongside the
control-plane fields so the two are not conflated. Drift and a pending restart
are control-plane conditions and **never** make a serving data plane unready — a
data plane that removed itself from a load balancer because somebody edited a
file would turn a configuration problem into an outage.

Two fields exist for clients that poll or retry:

- **`boot_id`** is this process's apply-instance identity, the same value
  embedded in every `rl_<instance>_<seq>` apply id. The terminal ledger is
  in-memory and process-local, so **a changed `boot_id` means your replay window
  is gone** — every recorded outcome and idempotency binding was discarded.
  Record it alongside any `apply_id` you are polling.
- **`ledger_retention`** publishes the ledger's bounds:
  `{"min_terminal_records": 512, "min_age_seconds": 3600, "policy": "evict_after_both"}`.
  **These are minimum guarantees, not caps.** A terminal record is evicted only
  once it is *both* past the age bound *and* over the count bound, so a client
  must not conclude a record is gone because one bound has passed.
- **`inspection`** reports configured and effective process-wide governor
  limits, current charged classes, leases, active/waiting evaluations and the
  draining state. A configured slot value of `0` remains visible as `0` while
  the effective object reports its resolved count. Its
  `request_path_integration` is `partial`: request and response accounting
  covers implemented plugin and WAF paths. Guest reservation fields report
  Jul-managed page-rounded capacity and instance lifecycle counts, not actual
  engine memory; they exclude references the engine may retain asynchronously.
  `plugin_guest_actual_bytes_state` is `unavailable_engine_measurement`.
  `enforce` mode and zero usage do not imply protection beyond those stated
  logical controls. `base_charge_bytes` and `base_charge_scope` describe the
  measured governor/context scaffolding only. `configured.max_response_header_bytes`
  and `effective.max_response_header_bytes` report the complete accounted
  response-header ceiling used for the R3 worst-case term; runtime reserves
  an R3 estimate based on measured header shape before Coraza ingestion. This ceiling
  does not raise `max_buffered_bytes`. `plugin_guest_max_bytes` and
  `plugin_guest_max_instances` report configured aggregate capacity, including
  candidates being prepared and compiled, unclosed plugin generations;
  `plugin_guest_live_instances` reports live instance counts across compiled,
  unclosed plugin generations. `plugin_guest_actual_bytes` is omitted because
  actual guest-memory allocation is not measured.
  `plugin_guest_failed_teardowns` counts unresolved teardown failures, including
  failures being retried. `plugin_guest_admission_blocked_reason` is
  `unresolved_teardowns` when 64 or more failures block new guest reservations
  in every mode, and is empty otherwise. Already admitted work can raise the
  count further; a restart may be needed. Capacity limits can separately refuse
  individual reservations. `evaluation_headroom_estimate_bytes` is omitted
  with state `not_calibrated`. Unknown numeric values are omitted rather than
  emitted as `null` or a measured zero. The configured budget is validated
  against the route-aware minimum described in
  [ADR 0032](adr/0032-aggregate-inspection-resource-governor.md#minimum-budget-rule).

The Console Overview includes an expandable inspection-resources section backed
by the same status projection. Charged bytes are not process memory or RSS.
Audit-output calls past their deadline retain their audit charge until the writer
returns; abandoned bytes are included in, not added to, the audit charge. The
output threshold counts detached record bytes held by both in-flight and
abandoned writers; it is not the same measure as the audit charge. In either
mode, audit records can be dropped when output is full.
The output byte threshold can be exceeded by one oversized record when the output
set is empty. The drop counter covers governor budget and output-set refusals,
not formatter or writer failures; it resets on process restart. The text form of
`jul status` reports these signals and marks fields absent from older servers
as unavailable rather than zero.
The compiled single-request minimum is omitted until available; a reported
zero means no inspected routes. During a generation transition it is omitted
until the governor and serving snapshot agree. A route index, without the
resolved address or path, is disclosed only with `config:read`. This minimum
is not a concurrency or process-memory sizing recommendation.
The view reports Jul-managed logical guest reservations, not engine-retained
memory or physical storage quotas. If inspection status cannot be reported,
the Console shows an unavailable warning without discarding the rest of the
Overview.

### `GET /api/v1/capabilities`

What this build serves: the API version, the configuration schema version, the
compiled feature flags, the external operations available, and the same
`boot_id` and `ledger_retention` a polling client needs.

An external client must not have to infer capability from an error, which is why
this exists and why **an operation absent from a build answers `501
not_implemented` naming the capability rather than `404`**.

Two boundaries are worth stating:

- **The configuration schema is build-independent.** A lean binary reports the
  same `config_schema_version` as a fully tagged one, because a field belonging
  to an uncompiled feature is present and *annotated* with its required
  capability rather than missing.
- **Schema surface and API surface are different questions.** `build` answers
  the first; `endpoints` answers the second.

The `build` flags are the same ones `jul capabilities` prints, read from one
shared source so the two cannot drift apart.

**The `/api/v1` read and mutating surfaces are published.** The committed generated OpenAPI is the machine authority for the supported method/path set; a path is externally supported only while it appears there.

### `GET /api/v1/config`

The configuration-centric view of the same state `/api/v1/status` reports from
the server's side: serving and persisted versions, authority, drift and any
staged restart.

It returns **no configuration bytes**. Raw export is not part of the external
contract in v1.

### `GET /api/v1/config/applies/{apply_id}`

The exact outcome of one managed transaction, retrievable regardless of later
transactions. This is what an apply, stage or rollback polls.

> **Branch on `terminal`, never on the status code alone.**

The operation answers `202` while the record is pending or finalizing and `200`
once it is terminal — but a non-empty `outcome` is *not* the terminal test
either. `saved_not_live` means the configuration was persisted and the live
reload result is not yet known; a client that stopped polling on it would wait
forever for a result that had not happened yet. Reaching your poll deadline is
`operation_timeout`.

`no_change` is a terminal success. It means the accepted configuration and its
provenance are current, but the server proved before Prepare that no serving
input changed. It therefore reports `persisted=true`, `published=false`, keeps
the handler generation stable, and does not run any runtime subsystem hook.
Clients must not reinterpret it as `saved_not_live` or continue polling.

The response carries `boot_id`, so a client that reconnects can tell an evicted
record from a discarded ledger.

A `404` means the record is unknown **or evicted** — the ledger is process-local
and its bounds are published in `/api/v1/capabilities`.

### `GET /api/v1/config/history`

Configuration history as **safe metadata**, newest first.

It returns **no snapshot bodies**: a history snapshot *is* a configuration file
and may contain literal secret values, which is why raw bodies stay on the
internal route under `history:raw`. It also carries **no actor** — attribution
is the audit API's surface, behind its own permission.

This is the only `v1` collection that paginates, because it is the only one whose
size is unbounded; every other collection is bounded by the configuration itself
and returns in full, since paginating a route list would make an operator page
through their own configuration.

| Parameter | Behaviour |
| --- | --- |
| `limit` | defaults to 50, caps at 200. An out-of-range value is rejected with `invalid_request` rather than silently clamped — a client asking for 1000 and receiving 200 without being told has a paging bug it cannot see |
| `cursor` | **opaque**. Pass back `next_cursor` verbatim; never construct one. Its format is not part of the contract, and it expires as snapshots are pruned |

### `GET /api/v1/routes`

Every route, in **declaration order**: server blocks in configuration order,
locations within each in configuration order. That ordering is not a
presentation choice. Declaration order *is* routing precedence, so a collection
that sorted by identifier or iterated a map would misrepresent which route wins
a request.

Each entry carries two different kinds of name, and the difference is the whole
design:

- `route_id` is a **durable identity**. It survives edits, reordering and
  rewrites of the route's own semantics, and it is the only thing that addresses
  a route at `/api/v1/routes/{route_id}`. It is present only when the route has
  one.
- `selector` is a **revision-scoped coordinate**: `listen`, `server_names`,
  `match_type`, `path` and a `match_ordinal` that disambiguates two locations
  across every block with the same listener, raw server-name multiset, match
  type and path. Name order is insignificant; duplicates, case and whitespace
  remain significant. Every one of those coordinates is mutable
  route semantics, so a selector means nothing on its own — it is only valid
  against the `base_version` it was read with, which is why the collection
  publishes that version alongside it.

Selectors also carry `selector_version: "global-v1"`. Echo this field and the
collection's `base_version` in typed mutations. Before #643 the projection
incorrectly counted within each block; an old and corrected ordinal can have
identical coordinates and raw revisions. Therefore an ordinal mutation spanning
multiple matching blocks without the new format field is refused. Refresh an
already-open Console or re-fetch API projections; changing `base_version` alone
cannot repair a cached selector. Unique-target legacy operations and ordinals
contained within one block retain their existing behavior. Unknown formats are
refused. A declaration-changing batch operation (add/remove, match or host
change) must be applied before fetching fresh ordinals for subsequent operations;
a later ordinal operation in that same batch is refused atomically.

A route with no `route_id` is **collection-only**. It appears here, but it is not
addressable at `/api/v1/routes/{...}` under any encoding — not an index, not an
ordinal, not a hash of its coordinates. Inventing one would manufacture a second
identity scheme with none of the durability guarantees of the first, and an
operator would have no way to tell which kind they were holding. Such a route is
mutated through its selector plus `base_version`.

The policy fields (`tls`, `auth`, `cache`, `rate_limit`, `waf`,
`require_client_cert`) report **whether a policy is attached, not its content**.
A route's auth block can name an htpasswd file; that path is not a
`status:read` disclosure, so it does not appear here. A client that needs the
policy itself reads the configuration under its own permission.

### `GET /api/v1/routes/{route_id}`

One route, resolved from the id alone. An unknown id is `not_found` with
`details.kind = "route"` — including for an id that is well-formed but
unassigned, and for anything that looks like an invented encoding.

### `GET /api/v1/upstreams`

Every pool in configuration order, with each backend's configured `weight` and
its live `state` (`available`, `circuit_open`, `circuit_half_open`,
`health_unhealthy`, `at_capacity`, `maintenance`) and `in_flight` count.

For bounded member maintenance, use `GET /api/v1/upstreams/{name}/member-drain?address=...`
and `POST /api/v1/upstreams/{name}/member-drain`. The GET result is a current
process-local observation for an already withdrawn static HTTP member; it
requires `status:read`. The POST requires `config:apply` and force additionally
requires `upstream:force-drain`, authentication and `confirm_force = true`.
No file or managed revision is written. See the [operator workflow](upstreams.md#bounded-observation-and-explicit-forced-termination)
for generation-scoped requests, duration bounds, cancellation and safe-to-stop
semantics. Stale generations return `stale_evidence`; unsupported or missing
member evidence returns `not_found`, not a zero count. This includes logical pool
names published with discovery, native dedicated gRPC, named forward-auth or
named JWKS at any time since process start, including mixed-scheme use and
conversion to static HTTP. The generated OpenAPI describes both routes.

[Standby members](upstreams.md#primary-and-standby-members) add `backup`, and
their pool adds `serving_group` (`primary`, `standby` or `none`).

The collection is built from the **configuration** and then enriched with
runtime state joined by name, rather than being read out of the runtime's own
snapshot. Two consequences follow, and both are deliberate:

- the order is the configured order, because the runtime's internal ordering is
  not part of any published contract; and
- a pool the runtime has not yet reported on is still listed, with its configured
  backends and an empty `state`, instead of vanishing from a collection that
  claims to describe the configuration. A pool disappearing because a health
  subsystem had not spoken yet would read as a deletion.

### `GET /api/v1/upstreams/{name}`

One pool, addressed by its natural key. `name` is required and unique by
validation, so it *is* the identity — there is no separate id. Renaming a pool
is therefore a delete plus a create, not an update.

### `GET /api/v1/listeners`

Every bound address in **declaration order**. The internal listener route sorts
by address for the Console's table; that sort is deliberately not carried over,
because §24a makes declaration order the published ordering and the two surfaces
are allowed to differ in encoding precisely so the Console can keep its table
without the contract inheriting a sort.

A listener **is the address**, not the server block: several blocks may bind one
address, so `server_blocks` counts them and `server_names` is their union in
declaration order.

The trusted-proxy policy is **not inlined here**. It has its own address and its
own permission, and publishing it in two shapes would be one thing represented
twice, free to drift apart. The collection reports only
`client_address_configured`, so a client knows whether there is anything to
fetch.

### `GET /api/v1/listeners/{addr}/client_address`

One listener's effective trusted-proxy policy: which upstream proxies are
trusted, which forwarded headers are honoured, and how many hops are accepted.

It is a sub-resource rather than a listener field because it is the one part of
a listener with its own permission — reading it is `config:read` and changing it
is `config:trust`, including when a history rollback changes the effective
policy; `history:rollback` alone is insufficient. Enabling inbound
`proxy_protocol` with the same trusted range also requires `config:trust` on
Apply and rollback. That range decides which address a request is attributed
to, and therefore what every allow-list, rate limit and audit record sees.

`configured` distinguishes a written policy from the defaults, which are
otherwise identical on the wire. An address no server block binds is
`not_found` rather than a default policy: reporting defaults for a listener that
does not exist would tell an operator their listener was configured permissively
when in fact it was not configured at all.

`trusts_every_client` flags a range covering the whole address space, which lets
any client assert any address. It mirrors the `jul lint` finding rather than
restating the rule.

### `GET /api/v1/streams`

Every declared L4 stream in declaration order, with `compiled` reporting whether
this build includes the stream proxy. A declared stream still validates in a
build without it, but the process refuses to start — so a client that saw only
the declarations would believe a service was configured that this binary cannot
serve.

A stream's identity is the composite natural key `(protocol, listen)`, and it
has **deliberately no addressable path**: the collection is its whole external
surface, and the resource catalogue records the empty path rather than an
invented one.

Two encoding decisions are worth stating, because they point in opposite
directions:

- **Durations are integer milliseconds** in `_ms`-suffixed fields, never a Go
  duration string (ADR 0019 §26.4) — a client should not have to implement Go's
  duration grammar to read a number. They are the **effective** values after
  defaulting, so a client reads what the stream will actually do without knowing
  this server's defaults. `protocol` is resolved the same way.
- **`sni_routes` is a sorted list, not an object.** The keys are
  operator-chosen, so an object with unbounded keys could not be described by a
  schema — part of the contract would sit outside the generated document. And
  unlike the collections, a map has no declaration order to preserve, so sorting
  by server name is the only stable choice here; leaving it unsorted would
  publish Go's randomized map iteration as if it were an ordering, and a client
  diffing two reads would see phantom changes.

### `GET /api/v1/config/export`

The whole configuration as a redacted structured projection, captured at one
revision. It exists because reading the four collections separately can straddle
a reload and produce a document that never existed; everything here comes from a
single read, so one `base_version` describes all of it.

The export reads the **configuration source** — the saved configuration under
managed authority, the configuration file under file-owned authority — not the
generation serving traffic. Its `provenance` object says so: `source` is
`saved_configuration` or `configuration_source`, `config_authority` names the
authority mode, `source_version` equals `base_version`, and
`serving_base_version` (when a serving generation exists) is the raw
configuration revision of the serving snapshot when the export was read,
computed the same way. Both hash unresolved configuration. A difference means
the export describes a configuration that is not yet live. Equal values mean the
source and the serving snapshot had the same raw configuration revision; resolved
secret and environment values are not compared. The effective serving identity
is `serving_version` in `GET /api/v1/status`, a separate namespace. `provenance` is an additive response field under the v1
compatibility rule above: every existing field keeps its name, type and value,
and clients must ignore fields they do not recognize. `jul export` prints the
response body verbatim, so its output is the same JSON document with one extra
top-level `provenance` key; nothing else in it changes. `POST /api/v1/routes/test` and the legacy
`POST /api/routes/test` carry the same `provenance` object (see the Console
guide's [Route tester](console.md#route-tester)).

**This is an allow-list, and that is the point.** A field appears because it was
reviewed and published, not because it exists in the configuration. The export
composes the DTOs already published under their own operations — listeners,
routes, upstreams, streams — plus a `global` block that names its scalars one by
one. Nothing is reflected from the configuration wholesale.

The inverse design, marshalling the configuration and stripping what looks
sensitive, fails **open**: every field added to the schema afterwards is exported
until someone remembers to strip it, and nothing tells you it happened. The
allow-list fails closed — a new field is simply absent until it is published on
purpose. A test asserts `ExportGlobal` embeds no configuration type, because an
embedded struct would silently convert the one design into the other.

`secret_ref_count` is published; no reference expression and no resolved value
ever is. A change in the count is therefore visible without the values being
readable.

`redacted` is always `true`. It is stated rather than implied so a client cannot
mistake this document for the file — and **exact bytes are not available
remotely in v1**. Raw export stays on the internal `/api/config` route under
`config:raw`, because a configuration file may hold literal secret values, and
reconciling that with #150's "no secret readback" non-goal is a decision about
secret handling on its own terms rather than a table row (ADR 0019 §24, §36).
The practical cost is that `jul export --raw` is local-only, which is acceptable
because the deployment that needs exact bytes — the managed-to-file-owned
handoff — is one where the operator has filesystem access to the file anyway.

### `GET /api/v1/config/history/{id}/diff`

What rolling back to a stored revision would change.

The permissions are `history:rollback` **and** `config:raw`. The stored snapshot
is read server-side, without a candidate request body or a `config:write` grant.
The additional raw-read grant protects hidden-value equality revealed by the
comparison; `history:raw` alone does not authorize reading the current baseline.

The same reasoning is why the snapshot body never crosses the API. The diff is
the answer the operator actually needs, and the body would be a second raw
readback path — which is exactly why `GET /api/v1/config/history/{id}` is absent
from v1.

`base_version` is derived identically to the rollback's own concurrency check,
so the value the preview reports is what a subsequent rollback is validated
against. A client passes it back to bind the rollback to the configuration the
operator reviewed; if the persisted configuration moved underneath them, the
rollback is refused rather than applied to something unexamined.

The baseline is the **persisted** configuration, not the live runtime. The two
are identical except while a staged restart or external divergence is pending,
and a hot rollback is already refused in that state.

A credential change is reported as a change — "rotate", with no `before` or
`after` — because `before`/`after` are free-form values and a comparator that
put a credential in either would put it on the wire. Withholding the value must
not withhold the fact: an operator reviewing a rollback needs to see a rotation
coming. A test asserts both halves.

### `POST /api/v1/cache/purge/preview`, `POST /api/v1/cache/purge`, and `GET /api/v1/cache/purges/{operation_id}`

Scoped cache invalidation (#621, [ADR 0027](adr/0027-scoped-cache-invalidation.md))
is an **operational cache action**, not a configuration mutation: it is
available in both `managed` and `file_owned` configuration-authority modes while
keeping `file_owned` configuration files strictly read-only remotely.

- **`POST /api/v1/cache/purge/preview`** (`cache:purge`):
  evaluates a `selector` (`exact_url`, `prefix`, `glob`, `tag`, `host`, `key`, or
  `all`) non-destructively against the live cache catalog. Returns deduplicated
  `matched_resources` and `matched_representations`, per-tier entry/byte counts,
  `inflight_fills_matched` (plus `inflight_tag_unknown` for tag selectors),
  `count_accuracy` (`exact` or `lower_bound_truncated`), a principal-and-scope-bound
  HMAC `preview_token`, structured `warnings`, and up to 20 secret-safe resource
  `samples` (with query values redacted).
- **`POST /api/v1/cache/purge`** (`cache:purge`, re-verified at the execution
  boundary): reserves and durably records a monotonic selector fence
  (`fence_sequence`) in `.jul-cache-purge-ledger` before execution, detaches
  matching in-flight cold fills and revalidations, and removes matching entries
  across memory and disk with crash-consistent `.jul-cache-tombstones`. Broad
  scopes (`host`, `all`, `>= 100` matched resources, or a truncated preview
  scan) require explicit `confirm_broad = true` even when a valid
  `preview_token` is supplied. Supports `Idempotency-Key` (replaying `succeeded`
  results with `idempotent_replay = true` and re-running
  `partial`/`failed`/`canceled` attempts at the original `fence_sequence`) and
  `retry_operation_id`; returns `503 storage_unavailable` if the durable purge
  ledger cannot be read or persisted before execution. Tag retries retain
  their original resource groups across tag changes, fence eviction, and
  restart using secret-safe opaque IDs. A legacy tag retry without durable or
  retained ownership returns `400 invalid_request` rather than re-evaluating
  current tags. Conflicting existing `Idempotency-Key` and
  `retry_operation_id` identities return `409 idempotency_key_reused`.
  An operation-ID retry must omit `Idempotency-Key` or reuse the operation's
  original bound key; a new unbound key returns `400 invalid_request` rather
  than being accepted without a binding.
- **`GET /api/v1/cache/purges/{operation_id}`** (any of `cache:purge`,
  `audit:read`, `admin:manage`; principal-isolated unless the caller holds
  `audit:read` or `admin:manage`): inspects an operation record from the bounded
  256-entry ledger (persisted to `.jul-cache-purge-ledger` when
  `[cache].disk_path` is configured; returns `503 storage_unavailable` if the
  on-disk ledger is unreadable).

### `POST /api/v1/diagnose`

Explains one request (#792): which location and target the **serving**
generation selects for its method, host and path, and what the access-log tail
recorded for its `X-Request-ID`. The response is one `jul.diagnosis.v1`
finding, the same object `jul diagnose --json` prints under `.diagnosis` and
the Console's **Operations → Diagnose** renders. The call is read-only and
sends no traffic. Request diagnoses do not read the configuration file on
disk; the opt-in `question: "disk"` reads the configured source under the
separate `diagnose:disk` permission and does not need `config:write`.

- **Body:** For route and cache, `host` and `path` are required. `method` (default `GET`), `scheme`
  (default `http`; set `https` for a TLS request, which matters for
  `redirect_https` listeners), `listen`,
  `request_id`, `intended_target`, `sent_under` and `target` (each
  `{serving_version, boot_id}`) are optional. For `question: "upstream"`,
  `pool` names one serving upstream and `pool_scheme` selects `http` (default)
  or `https`. Route fields are accepted only with `request_id`, in which case
  `host` and `path` are required. Upstream findings do not support handoff to
  Ask Jul or route correction proposals.
  For `question: "traffic"`, supply `host`, `path` and `request_id`, with the
  original method, scheme and listener where needed. For `question: "waf"`,
  supply exactly one of `event_id`, `request_id` or `trace_id` and no route or
  pool fields. Only the server-issued `event_id` binds an event. Neither
  question supports handoff or proposals. See the
  [traffic](specs/ask-jul-diagnose.md#traffic-protection) and
  [WAF](specs/ask-jul-diagnose.md#waf-transaction) evidence contracts.
  For `question: "reload"`, supply exactly one `apply_id` and optionally a
  `target` (`serving_version`, `boot_id`, and `generation`). Reload diagnosis
  joins only that ID from the process-local managed-apply ledger to a fresh
  serving snapshot. It never substitutes `last_apply`. File-owned changes
  without a compatible managed receipt are reported as unavailable; they are
  not inferred from disk fingerprints or the global latest result.
  For `question: "disk"`, supply `host`, `path`, and optionally `method`,
  `scheme`, `listen`, and `target`; `request_id`, `intended_target`, and
  `apply_id` are not accepted. The server reads its configured source twice,
  compares its selected route with a pinned serving snapshot, then verifies
  the source, authority, authorization and serving identity are unchanged.
  For `question: "tls"`, supply the configured `listen` address, DNS `sni`
  and optionally `target`. The finding can report the installed static leaf,
  not a prior handshake. `tls_check: true` explicitly requests one local TCP
  TLS handshake, which requires `diagnose:tls-check` and does not send HTTP.
  `observability:read` is additionally required to include an eligible
  process-local ACME domain renewal observation.
  For `question: "triage"`, select at most one of `route_id` (stable ID),
  `pool` (with optional `pool_scheme`), or `listen` (bound HTTP listener).
  With no selector the scope is this node. `window_seconds` defaults to 10
  and accepts 5–60 in five-second increments. Only an optional expected
  `target` is accepted in addition to these fields. Triage requires neither
  access records nor a request ID and has no handoff or proposal.
  For `question: "auth"`, supply a stable `route_id` and optionally an expected
  `target`. This request accepts no HTTP simulation fields, request ID, pool
  or user-selected window. The optional `auth` object is a bounded window of
  installed CIDR, Basic, JWT/JWKS and forward-auth outcomes, including guarded
  auth egress and retained forward-auth throttling when observed. See
  [route auth Diagnose](auth.md#diagnose-route-authentication).
  `question: "pressure"` accepts only an optional `target`; `question:
  "admission"` also requires the configured `listen` address. These questions
  require both `status:read` and `observability:read` before reading owners.
  Their additive `pressure` and `admission` objects keep unavailable evidence
  distinct from a measured zero. See [pressure](diagnostics.md#diagnose-resource-pressure)
  and [listener admission](ratelimit.md#diagnose-listener-admission).
  `question: "discovery"` takes `pool`, optional `pool_scheme` and optional
  `target`. The additive `discovery` result separates accepted membership
  and current eligibility from the latest outcome of the installed worker.
  No request, provider payload or address is returned by this question.
  See [Diagnose discovery](service-discovery.md#diagnose-discovery).
  `question: "http3"` takes optional `listen`, `host` and `target`.
  It requires both `status:read` and `observability:read`. The `http3`
  object identifies bound listeners or reports the selected listener's
  installed QUIC and Alt-Svc state and bounded local protocol samples.
  Any included `tls` and `admission` evidence comes from their existing
  listener owners, not an HTTP or TLS probe. See
  [Diagnose a listener](http3.md#diagnose-a-listener).
- **Permissions:** `status:read` runs the simulation. Without
  `observability:read` the finding is `evidence.permission_denied` and still
  shows the simulation for a route finding. For traffic and WAF, a denied
  observation has no evidence and does not invoke the evidence reader.
  Reload diagnosis requires `status:read` for both the exact receipt and
  current serving projection; the native ledger's ownership restrictions
  continue to apply. Disk diagnosis requires `status:read` and `diagnose:disk`,
  but neither `observability:read` nor `config:write`. `ask:use` grants nothing
  here. Triage requires `status:read` for scope and current pool pressure
  and `observability:read` to include traffic deltas or any ranking.
  Route auth requires both grants before resolving the route. It reads no
  access records and does not expose a handoff or proposal.
  Discovery also requires both grants before pool lookup. It makes no provider
  or member calls and does not expose a request handoff or proposal.
- **Binding:** `target` must equal the live `serving_version`/`boot_id` (and
  `generation`, when given), or
  the finding is `target.mismatch` and no evidence is read. If `sent_under`
  differs from the live target, or the record's own `generation` is not the
  serving one, the request belongs to another generation and the finding is
  `evidence.stale_generation`.
  A published reload receipt is current only when its recorded process-local
  activation and effective `serving_version` both match the independently-read
  current snapshot. Without activation evidence, fingerprint equality is
  reported as `fingerprint_matches`, not proof of the current operation. Persisted/source
  `base_version` values are a different identity domain and are never compared
  with `serving_version`. Pending, finalizing and `saved_not_live` receipts are
  provisional; staged state requires a matching recorded candidate and current
  native pending-restart fingerprint. Matching candidates do not prove which
  stage operation is current.
- **Budgets:** one request ID, at most 512 tail records and 1 MiB of record
  data, 2 seconds, and one diagnosis at a time per principal. Hitting a budget
  yields `evidence.limit_reached` with no conclusion. The duration budget
  covers routing and the evidence read: the response does not wait for a read
  that is still running, and the principal's slot stays held until that read
  returns. Routing reuses one compiled table per serving generation.
  Triage reads at most 480 configured counter scopes and 32 current members
  of one pool. It ranks at most five affected scopes and reports a partial
  ranking when the inventory or output limit prevents a complete ranking.
- **Data:** selected targets are projected from the published (unresolved)
  configuration, as `GET /api/v1/status` shows it. Secret references stay
  unresolved. URL userinfo and the query and fragment of any target, including
a relative or protocol-relative redirect, read `REDACTED`. `upstream` is
derived from the redacted target and set only when it names a configured
 pool. When redaction changes a target or the target contains an unresolved
 reference, `simulation.intent` is `unknown` for a supplied URL; a matching
 configured `upstream` pool name remains comparable. A supplied target that
 cannot be compared does not establish an intended-target conclusion. The
  request takes no headers or query string. Disk route-equivalence compares
  listener, selected virtual-host names, server/location indices, stable
  `route_id`, match, action and target; same displayed values on a different
  virtual host or route are divergent. The finding is `route.indeterminate`
  when `match.headers`, `match.query`, or the CORS preflight headers on an
  `OPTIONS` request could change the winner. A matched withdrawn location
  has `selected.action: "withdrawn"` and omits `target` and `upstream`; the
  serving withdrawal gate returns 403 instead of running the configured action.
  The simulation uses an HTTP request. With `redirect_https` enabled, it
  reports `selected.match_type: "listener"`, an empty `match`, and action
  `redirect_https`, with no target or upstream: the listener redirects before
  evaluating any location.
  A redirecting location rewrite reports `selected.action: "rewrite_redirect"`
  and the matched location, without the configured target or upstream.
  A path or host that the tail stores only in a redacted, shortened or
  truncated form makes it `evidence.ambiguous`. `next_check.request` is
  offered only for `GET`/`HEAD` with a valid host and listener, and each
  argument is POSIX single-quoted. For HTTPS it preserves the hostname in the
  URL and uses `--connect-to` to dial the listener directly without disabling
  certificate verification.
- **Fields:** the finding keeps `simulation`, observed `evidence`,
  `attribution` (`observed`, `unattributed` or `unknown`) and `conclusion`
  separate. Observed evidence from the tail is split by `fact`: `outcome`
  (status, `upstream_reason`, the handling `generation`, `attempts_total`,
  `attempts_truncated`), one `attempt` per recorded upstream attempt in order
  (`n`, `backend`, `outcome`, `status`, and optional `tls_failure` for a failed
  backend TLS attempt), and `responder` only when an upstream response was
  relayed. `tls_failure` is a bounded category, not an error string or
  certificate identity; absence does not prove a successful TLS handshake.
  When a native trust store provides only a generic rejection, Jul reports
  `tls_other` rather than guessing which certificate check failed.
  When the HTTP proxy explicitly rejects admission or finds no eligible
  backend before any attempt, `upstream_not_attempted` records
  `admission_rejected` or `no_eligible_backend`, respectively. An absent
  marker is not evidence that no connection was attempted.
  A record without these fields keeps the earlier
  output. An absent `attempts_total` is unavailable, not zero; CLI and Console
  preserve that distinction. `target.generation` is the serving generation
  simulated; a supplied `target.generation` that differs is `target.mismatch`.
  A backend masked as
  `***` (secret-sourced) is not compared. A recorded attempt status does not
  make that backend the responder: `responder` is present only when Jul relays
  that response. An empty attempt list does not prove that no attempt occurred;
  attribution remains `unknown`. It also carries `limitations`, a
  `next_check` that needs only `status:read` or `observability:read`, and
  `provenance` (`records_read`, `bytes_read`, `duration_ms`, `provider:
  not_used`).
- **Errors:** `400 invalid_request` for a missing host or path or a malformed
  body, `401`/`403` per the route permission, and `operation_failed` if the
  caller disconnects first, with no finding produced.

The finding codes and rules are in the
[diagnosis specification](specs/ask-jul-diagnose.md). The operator
walkthrough is [Diagnose a request](ask-jul.md#diagnose-a-request).

### `POST /api/v1/diagnose/proposal`

With no `selective` field, reviews or exports the bounded S1 correction for a current
`route.unexpected_selection` finding on `GET /api/`: remove the exact
`/api/` location on `127.0.0.1:18081`, leaving the existing prefix route to
`127.0.0.1:18083`. The request carries the selected `jul.diagnosis.v1` finding;
clients cannot choose another operation or target.

- **Permissions:** `config:write`, `config:raw`, `status:read` and
  `observability:read`. The server also checks the route's current authorization
  generation while building the response.
- **Review:** sends `action: "review"` and receives the source `base_version`,
  authority fence, and the native typed-patch assessment: diff, validation and
  lifecycle. No operation, candidate bytes or configuration values are returned
  during review. Jul rechecks the authoritative source version after preview
  before returning a reviewed proposal or export. File-owned authority
  validation uses that same source snapshot. After all source/authority work,
  Jul rechecks the serving target and authorization generation immediately
  before responding.
- **Export:** send `action: "export"` with the reviewed `base_version` and
  complete authority fence. Jul reruns Diagnose and the native plan, then
  returns the exact typed operation only if the serving target, authorization,
  authority, source route and candidate postcondition still match. A changed
  diagnosis/serving/authority/authentication returns `409 stale_evidence`; a
  changed editable source returns `409 stale_base_version`; drift remains
  `409 drift_detected`.
- **No mutation:** both actions are read-only. They never apply, stage, write,
  reload, or persist a candidate. Export is a handoff for a separate approved
  workflow, not authorization to apply it.

The CLI saves the review with `jul propose --diagnosis-file finding.json --json`
and exports with `--export --review-file review.json`; the Console exposes
review, revalidated export/copy and reject from
**Operations → Diagnose**. See the [bounded S1 walkthrough](ask-jul.md#review-a-route-correction).

#### Selective recipes

Send the same `finding` with `selective: {"recipe": "...", "intent": {...}}`.
The recipe accepts only these intent fields in addition to `owner_reference`:

| Recipe | Intent | Export |
| --- | --- | --- |
| `route_target` | `pool` from the finding's intended target | `native_intent`: `jul.native-sharing-review-intent.v1`, not a patch |
| `http_health_path` | `member`, `readiness_path` | `patch_operation`: `upstream_set_health_check` |
| `route_rate_limit` | `rate` (positive integer requests/second) | `patch_operation`: `route_set_rate_limit` |
| `backend_tls_server_name` | exact failed `member` and owner-confirmed `server_name` | `patch_operation`: `route_set_backend_tls_server_name` |
| `grpc_unary_mapping` | owner-confirmed replacement `rpc` from the pinned descriptor | `patch_operation`: `route_set_grpc_unary_mapping` |

`jul.selective-proposal.v1` review includes `selective.review_id`, the exact
`selective.edit`, decisive evidence, expiry, verification and recovery criteria,
and the native assessment. It does not include an executable operation or
candidate TOML. Send `selective.review_id`, `base_version`, and the complete
`authority` for export. The original finding and exact intent are required.
Jul keeps at most 128 review bindings, for up to one minute and never beyond
the supporting evidence window. `native_review` revalidates an exported
route-target intent but does not acknowledge the warning or authorize apply.
Review rejects undisclosable or additional edits with `validation_failed`,
and an out-of-scope intent with `invalid_request`. Stale or lost evidence,
changed assessment, mismatched principal and expired binding return
`stale_evidence`; source changes (even comments) return `stale_base_version`.
Drift takes precedence over a source mismatch on a still-current target.

Native structured patch preview/apply accepts optional `proposal_review`:
the complete selective revalidation request (`native_review` for route
target, `export` for health, rate or backend TLS name). The outer request must separately
supply the exact native operation and base. Jul reruns the same handoff
checks before returning the native preview or, with separate apply
permission, handing it to the native hot-apply coordinator. A route intent
by itself is not an apply payload. A bound route-target or TLS-name preview returns an
opaque `proposal_sharing_acknowledgement` for the exact native assessment.
After the operator acknowledges that audience warning, send the value as
`proposal_sharing_acknowledgement` on the outer apply request. Missing or
mismatched values return `400 invalid_request` before publication. The value
does not carry apply authority, apply to another review, or override
retirement. The optional binding cannot be combined
with staging, a cache cutover choice or keeping old exchanges open. The
health, rate and TLS-name patch envelopes copied from the Console or printed by
`jul propose --export` include this binding. Keep it intact at native review;
an operator using a different principal must obtain their own fresh review.

Health-path reviews list each `route_consumers` entry by listener, literal
`server_names` (empty for an unnamed virtual host), match type and path, and
route ID when present. Jul withholds review if any consumer is ambiguous,
undisclosable, or outside the bound of 32 consumers and 64 KiB for the list.

A TLS-name review requires an observed hostname mismatch on an exact request
to a uniquely identified HTTPS proxy route with a single static backend and
an existing route-local verified policy. The operation changes only
`backend_tls.server_name`. Jul checks that the current trust material matches
the installed route policy, and does not change verification, trust roots,
or other consumers. Before a managed publication, Jul also compares the
prepared handlers' loaded TLS inputs with the serving generation; a change
outside the reviewed name or a replaced upstream pool (including its health
probe client) rejects the reload and restores the previous source.
File-owned publication remains the owner's responsibility. Review does not contact the backend and cannot prove that
the replacement identity is correct. The native warning and retirement
assessment remain in force; the typed operation rejects an unbound request.

## What is deliberately not published

Each internal route records its own reason in
`internal/admin/route_classification.go`. The recurring ones:

- **Console dashboard shapes** (`/api/stats`, `/api/apps`, `/api/search`,
  `/api/traffic-controls`, `/api/runtime/overview`) change with the UI that
  renders them.
- **Observability ring-buffer projections** (`/api/observability/*`) are sized
  and shaped for the Console; their capacity is not a contract.
- **Server-sent events** (`/api/events`, `/api/observability/logs/stream`) have
  no `Last-Event-ID` resume. Publishing them would freeze a Console transport
  and hand external clients a stream they cannot resume. Automation polls a
  terminal result instead of holding a connection open.
- **Uploads** (`/api/plugins/upload`,
  `/api/transcode/descriptor-upload`) need their own size, filename,
  path-traversal and streaming-error review before they are exposed.
- **Audit export** (`/api/audit`, `/api/audit/export`) is a strong candidate,
  deferred so the export format is designed on its own terms rather than frozen
  by accident.
- **Raw configuration and raw history snapshot bodies** (`/api/config`,
  `/api/config/history/{id}`, `/api/history/get`, `/api/config/preview`,
  `/api/config/patch/candidate`) are the same data class: a history snapshot
  *is* a configuration file, so it may contain literal secret values. **No
  `/api/v1` route returns raw configuration bytes.** They remain available on
  the internal routes under `config:raw` and `history:raw` for the Console and
  for local operators, and a test fails if either is promoted.
- **Legacy reload endpoint** (`/reload`, available only with `file_owned` authority) and
  `/debug/pprof/` are not part of the configuration surface `v1` publishes.

### Retired internal cache purge endpoint

`POST /cache/purge` and `POST /cache/purge?key=...` are removed in #674. They
were explicitly internal and unsupported, not part of the external contract.
Use `/api/v1/cache/purge/preview`, `/api/v1/cache/purge` and
`/api/v1/cache/purges/{operation_id}`, or `jul cache purge`. The versioned
selector supports `all` and `key` alongside scoped selectors. Inspect terminal
`state` and `invalidation_effective`; HTTP 200 alone does not establish effective
invalidation. No legacy HTTP alias remains.

## Configuration comparison permissions (#645)

Full diffs, plans and previews require permission to read hidden configuration,
including equality, lifecycle consequences and raw canonical fingerprints:

| Operation | Required grants (all) |
| --- | --- |
| v1 `POST /config/plan`, `POST /config/patch`; legacy `/config/diff`, `/config/patch`, `/config/patch/preview` | `config:write` and `config:raw` |
| v1/legacy `GET /config/history/{id}/diff` | `history:rollback` and `config:raw` |
| v1/legacy `/config/adopt-external/preview` | `config:adopt` and `config:raw` |
| Legacy `/config/preview`, `/config/patch/candidate` | `config:raw` (existing contract) |

Paths in this table are relative to `/api/v1` or `/api` as labelled. The check
uses the request's authenticated identity, honours wildcards and runs before
candidate parsing, baseline/version checks or comparison. A caller without the
additional permission receives `403`, with no partial comparison. Other allowed
operations, including validation, route testing and wizard generation, retain
their permissions; direct mutation permissions are unchanged.

Generated OpenAPI marks this conjunction with `x-jul-requires-config-raw: true`;
capability entries use `requires_config_raw: true`. These are additional to the
existing action permission metadata, whose any-of semantics do not change.
This permission correction did not otherwise change successful response DTOs.
Older clients receive an explicit forbidden result rather than mistaking an
opaque result for a confirmed no-op.
Automation must treat `403` as a failed preview and request administrator review
or an explicit raw grant. The remote CLI's plan/diff, rollback and adoption
workflows all obtain a preview, so those workflows now need this grant too.

This security correction narrows access even for public-only edits: existing
preview envelopes carry full lifecycle assessments and raw-config CAS versions.
Masking secret values would retain equality signals. It does not change CAS,
resolution, persistence, hot reload or restart staging. Status/export/version
reads and independently authorized real mutations have separate contracts;
this change does not establish global secrecy of all configuration fingerprints.
See the [decision and evidence](reviews/2026-10-19-645-preview-disclosure.md).

## Candidate explanation catalog (#625)

The existing v1 `POST /config/plan` and `POST /config/patch` preview responses
may include an additive `diff.explanations` array. The same candidate-derived
explanations are returned by the corresponding raw and typed preview flows;
there is no new endpoint or permission. The existing `config:write` plus
`config:raw` requirement applies to every field in these full comparisons.

Each entry contains a stable `code`, `kind`, safe `scope`,
`evidence_source`, `evidence_state`, and plain-language `message`, with
optional `next_action` and documentation reference. Entries are generated by
the owning server-side diff/policy code from the reviewed candidate, ordered
deterministically, and bounded; truncation is represented explicitly.
`candidate_only` identifies configuration-derived evidence.
`not_observed` identifies outcomes the preview cannot infer from configuration
alone. Neither is a runtime guarantee. The catalog does not perform backend
handshakes, external reachability checks, request attribution, or resource
measurement, and it does not change validation, apply/stage selection, CAS,
or runtime behavior. Clients that do not recognize or receive this additive
field can continue to use the existing diff and lifecycle fields.

## Authentication and authorization

Authentication is a bearer token in the `Authorization` header. **There is no
token-issuance API**: tokens are configured out of band, in the configuration
file. The published OpenAPI security scheme carries no example, and none should
be copied from documentation into a deployment.

Authorization is per operation, using the existing RBAC permissions. Three rules
matter to a client:

| Caller | Response for a protected resource |
| --- | --- |
| Unauthenticated | `401 unauthenticated` — no signal about whether the resource exists |
| Authenticated, lacks the permission | `403 forbidden` — also no existence signal |
| Authorized, resource absent | `404 not_found` |

**The permission check runs before the resource is looked up.** That ordering is
what makes the 403/404 boundary meaningful: the reverse order turns every
404-versus-403 difference into an existence oracle for an unauthorized caller.
Resource identifiers are guessable by design — a `route_id` appears in the
Console URL bar — and are never an authorization mechanism.

The one exception is the transport gate above, which returns `403
insecure_transport` where the table would give a `401`. It is deliberate and
discloses nothing: the verdict is a property of the listener, identical for
every request and every principal, and reached without consulting the credential
or the target.

## A deployment that satisfies the contract

[`testdata/admin-api.toml`](../testdata/admin-api.toml) is a complete,
`jul check`-valid configuration showing the shape that works: a loopback admin
listener, managed authority, and named principals with least privilege — in
particular a `prometheus` principal holding `metrics:read` and nothing else, so
the scrape credential is not the admin credential.

```console
$ jul check -config testdata/admin-api.toml
```

To administer it from elsewhere, tunnel to loopback rather than exposing the
listener:

```console
$ ssh -N -L 9090:127.0.0.1:9090 operator@host
$ curl -H "Authorization: Bearer $JUL_ADMIN_TOKEN" http://127.0.0.1:9090/healthz
```

## Generated clients

`generated/openapi.json` is suitable input for a client generator. Two caveats:

- **A generated client is not itself a supported artifact.** Jul.IA publishes
  the document, not a library.
- **The server remains authoritative.** A generated client must not reimplement
  validation, lifecycle classification or authority rules; it should send the
  request and read the answer.

## Related

- [Compatibility policy](compatibility.md) — what is stable and what a
  deprecation window means.
- [Authentication and RBAC](auth.md) — permissions, roles and principals.
- [Reload, staging, authority and rollback](reload-semantics.md) — the
  server-side semantics the API surfaces.
- [Observability](observability.md) — metrics, probes and scrape requirements.
- [ADR 0019](adr/0019-configuration-authority-generated-contracts-and-resource-identity.md)
  — the accepted record this document implements.

## Effective version confidentiality (#644)

Since v2.3.1, effective desired and serving versions are opaque keyed
identifiers scoped to a private durable context. Raw persisted, base, and
history revisions retain their
existing meaning. Provision the key before starting or upgrading, including
read-only and container deployments. See [effective versions, migration and
recovery](effective-versions.md) for comparison rules, legacy pending-state
handling, key backup/loss and the binary-downgrade boundary.


## Cache inspection

`POST /api/v1/cache/inspect` is a read-only, authenticated bounded metadata operation under `cache:inspect`. See [bounds, cursor authorization, errors and examples](cache.md#bounded-cache-inspection). Its request/response authority is the generated OpenAPI; it performs no origin request.

## WAF outcome investigation and gateway posture review (#632, #633)

- `GET /api/v1/waf/events` (`observability:read`) returns bounded, secret-safe
  WAF transaction outcome records from the in-memory ring buffer (`256` events,
  `4096 B` per-event cap, `15m` TTL), filtered by `event_id` (`wev_...`),
  `outcome`, `rule_id`, `route_id`, `path`, `request_id`, or `trace_id`. Each
  record reports whether its `generation`/`policy_digest` is stale relative to
  the currently serving generation (`stale_policy`). Callers without
  `config:read` receive durable `route_id` and `scope` attribution with raw
  `path_pattern` and `server_names` omitted.
- `GET /api/v1/security/posture` (`status:read`) evaluates the finite 7-area
  gateway security posture (`admin`, `trust`, `waf`, `cache`, `certificates`,
  `intent`, `maintenance`), reporting each finding's severity (`error`,
  `warning`, `info`), epistemic state (`observed`, `configured`, `inferred`,
  `external_unknown`, `unanalysed_custom`, `unavailable`), and remediation.
  Callers without `config:read` receive area-scoped findings without
  configuration path details.

Inspection `page_size` is an upper bound: encoded responses are also limited to
2 MiB. Wide representation metadata can shorten a page. Follow `next_cursor`
until absent, even when fewer than the requested resources were returned.

Inspection evidence timestamps with no known value are omitted (`inserted_at`,
`validated_at`), rather than serialized as Go's zero date. Other known timestamps
retain their existing format. The internal Console `GET /api/traffic-controls`
also accepts `cache:inspect`: when none of its pre-existing projection grants is
held, it returns only `{ "inspection_only": true }`, without loading editable
configuration. This does not grant the broader configuration/status projection.


## Cache cutover on configuration changes

Managed live previews/applies and history rollback accept optional
`cache_cutover=retain|invalidate`; omit it to use configured `reload_policy`.
Raw TOML requests use the query parameter, and structured patch/rollback requests
can use the JSON field. Preview and execution use the same choice. Invalid,
conflicting or repeated options fail before mutation. The choice affects one
live change and does not rewrite persistent policy. `stage_restart` rejects a
one-change override; configure persistent `reload_policy` instead.

`jul apply --cache-cutover=invalidate`, `jul patch --cache-cutover=invalidate`
(preview and hot apply), and the Console Config/History choice controls use
this server-owned contract. Mandatory matcher/policy/security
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
