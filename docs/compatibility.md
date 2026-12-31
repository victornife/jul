# Jul.IA — compatibility & versioning policy

> Version 1.13 · Updated 2026-12-14

This document defines what "stable" means for Jul.IA and what a **GA** label
guarantees about a feature's contract. It is the fleet-wide answer to GA
criterion 4 — *stable config/API contract, semver-guarded* — in
[ADR 0003](adr/0003-maturity-and-ga.md).

## Versioning

Jul.IA follows [Semantic Versioning 2.0.0](https://semver.org): **MAJOR.MINOR.PATCH**.

- **MAJOR** — incremented for a breaking change to a stable (GA) contract.
- **MINOR** — new features and non-breaking changes; new optional config keys.
- **PATCH** — bug and security fixes with no contract change.

The first stable line is **v1.0.0**. The version is reported by `jul -version`.
The core configuration format and documented standalone admin API covered by
this policy remain open-source per [ADR 0012](adr/0012-oss-open-core-boundary.md).

## Supported build toolchain and platforms

Current source requires **Go 1.27.5 or later**. The root and example WASM guest
modules use the same minimum; CI and release workflows select the exact patch
from the root `go.mod`. The Docker builder tag and digest are pinned separately,
and deployment CI checks that its Go version equals the root directive. The
vendored FastCGI module retains its own Go 1.21 minimum and is compiled and
tested with Jul's selected toolchain.
Go 1.27.4 includes the upstream `net/http` fix for
[GO-2026-6859](https://pkg.go.dev/vuln/GO-2026-6859).

Release profiles remain `lean` and `full` for Linux, Windows and macOS, on
`amd64` and `arm64`. **Binaries built with Go 1.27 require macOS 13 Ventura or
later**; operators on older macOS versions must upgrade the OS before using
these builds. Published release packages, container images and their recorded
build environments remain unchanged by a source toolchain upgrade.

Go 1.27 changes implementation details in HTTP, JSON and compression. Existing
Jul configuration and v1/v2 plugin ABI contracts remain in force; exact Go JSON
error wording and compressed bytes are not Jul compatibility guarantees.
Runtime conformance and migration evidence must be checked again when upgrading
Go. The [Go 1.27 release notes](https://go.dev/doc/go1.27) describe the upstream
changes; [the upgrade review](reviews/2026-10-10-go-1.27.2.md) records Jul's
validation scope. This upgrade is preparation for a future release and does not
claim new soak evidence or change feature maturity.

HTTP/1 and the bundled HTTP/2 server also inherit Go 1.27's default **500
header-value count limit**, in addition to Jul's configured `max_header_bytes`.
Repeated header lines count individually; the upstream Go rule also counts
comma-separated `Trailer` declarations individually. Increasing
`max_header_bytes` does not increase this count limit. This is a stdlib server
boundary, not a new Jul configuration key or an HTTP/3-wide guarantee.

## What the GA contract covers

For a feature at **GA**, the following are **stable** and change only on a MAJOR
bump (with a deprecation period, below):

1. **Configuration surface** — the TOML keys, types, defaults, and accepted value
   sets documented in that feature's `docs/<feature>.md`. A valid GA config keeps
   loading across MINOR/PATCH upgrades.
2. **CLI** — documented subcommands and flags (`jul`, `-config`, `-check`,
   `-version`, `import`, `lint`, …).
3. **Supported external Admin API** — only endpoints explicitly classified in the
   versioned external contract are stable. The classification lives in the route
   catalog, its machine form is
   [`generated/openapi.json`](generated/openapi.json), and the guide is
   [admin-api.md](admin-api.md). Existing unversioned Console `/api/*` routes are
   **internal**: they are served, they are not supported, and they may change
   shape in any release.
4. **Prometheus metric names and labels** — the `jul_*` series documented for the
   feature. Renames/removals are MAJOR; **new** series/labels are MINOR.
5. **Observable wire behaviour** — documented headers, status codes, and proxy
   variables (e.g. `$ssl_client_*`).

Within a MAJOR line these are additive-only: new optional keys, new metrics, and
new endpoints may appear in MINOR releases, but existing ones keep their meaning.

### Invalid values are not a compatibility contract

The stable configuration contract covers the documented keys, types, defaults,
accepted value sets, and explicit zero/disabled meanings. It does **not** make an
implementation bug that silently accepted an undocumented invalid value part of
the v1 contract. A PATCH release may therefore reject a value that previously
failed open to a default, provided that:

- the value was never documented as valid;
- omission and every documented explicit-zero meaning remain valid;
- the rejection is consistent across startup, CLI, managed apply/stage, rollback,
  importer output, and Console validation; and
- the stricter behavior and any required correction are recorded in the
  changelog.

Jul.IA never clamps or auto-corrects an explicit invalid value. Operators should
run `jul check` against the target binary before deployment.

### Access-log enablement compatibility

`[observability.access_log].enabled` is an additive optional Boolean. Omission
preserves the v1 default-on behavior; explicit `false` is the only supported
disable contract. The legacy global/per-server log-destination strings remain
parseable but deprecated and ignored for the rest of the v1 line.

### Response-cache behavior changes (#132)

In #132, no configuration key changed. The following **observable HTTP behavior**
changed because the previous behavior contradicted the shared-cache contract
Jul.IA claims. In `v2.0.0`–`v2.2.0` each was a non-configurable correctness
fix; post-`v2.2.0` #442 ([ADR 0024](adr/0024-range-aware-cache-option-a.md))
adds opt-in `[cache].range_enabled = true` (`max_ranges`) for Option A
complete-object range caching while keeping `range_enabled = false` as the
default bypass:

- `Cache-Control: no-cache` on a request or a response now forces successful
  validation before reuse. It previously did nothing.
- `must-revalidate` and `proxy-revalidate` now prevent stale reuse. They were
  previously ignored, so `[cache] stale_while_revalidate` silently overrode them.
- A request carrying `Authorization` can no longer be answered from a stored
  response unless that response explicitly permits shared reuse.
- A successful `POST`/`PUT`/`PATCH`/`DELETE` now invalidates the cached
  representations of its target. Nothing was invalidated before.
- A request carrying `Range` or `If-Range` bypasses the cache by default
  (`range_enabled = false`), whereas prior to #132 it could be answered with a
  cached complete representation. When `[cache].range_enabled = true` (#442
  Option A), Jul satisfies single byte-range `GET` requests (`206`/`416`) from
  complete cached representations without ever storing `206` fragments.
- Freshness is measured from the origin's `Date`/`Age`, so a response that
  already aged upstream is served for less time than before.
- A new `X-Cache: REVALIDATED` value can appear where `HIT` previously did.
  Clients or dashboards that enumerate `X-Cache` values, or that compute a hit
  ratio, must account for it.

The on-disk entry format gained fields. It remains readable in both directions:
gob decodes an absent field as its zero value, every added field's zero value is
the conservative answer, and an older binary ignores fields it does not know. No
migration is required, and no cache needs to be cleared on upgrade or rollback.

### Configuration authority default (ADR 0019)

`[global].config_authority` is a new, additive, optional field, so no existing
configuration file becomes invalid. **One deployment shape requires a required
migration step to keep its control plane writable**, and it is called out here
in the same terms as the response-cache changes above: the previous behavior
(every deployment implicitly able to write its configuration file through the
Console/API) contradicted the ownership contract this record establishes, so
the new fixed default is a correctness fix, not a feature toggle, and is not
configurable to anything else.

- **A file-operated deployment** — edits `server.toml` directly and relies on
  SIGHUP or the file watcher, with or without the admin API enabled — resolves
  to `file_owned` and is **unaffected**. This is the majority shape and the
  reason the default is what it is.
- **A Console- or API-operated deployment that has never declared
  `config_authority` becomes read-only at its next restart.** Every mutating
  admin endpoint returns `409 config_authority_read_only`, naming the exact
  field to set. Setting `config_authority = "managed"` restores exactly
  today's write behavior, with one deliberate difference: a direct file edit
  is no longer adopted by SIGHUP or the watcher in `managed` mode — it becomes
  drift, resolved through `POST /api/config/adopt-external`. See
  [reload-semantics.md](reload-semantics.md#configuration-authority-managed-vs-file_owned)
  and [deployment.md](deployment.md#configuration-authority).

No file gains a `config_authority` value on upgrade; it must be declared
explicitly to opt into `managed`.

### Admin transport security (ADR 0019 §28.1)

No configuration key changed. The following **observable behavior** changed
because the previous behavior contradicted a contract Jul.IA claims: loopback is
the documented assumption for the admin listener, and the listener nevertheless
accepted bearer credentials in cleartext from anywhere. This is a security
correctness fix, not a feature toggle, and it is **deliberately not
configurable**.

> **A request received on an admin listener that is neither TLS-terminated nor
> bound to loopback is refused with `403 insecure_transport`, before
> authentication and before any side effect, on every route that consumes an
> admin credential.**

- **Applies to** every authenticated route — reads as well as writes, the
  existing `/api/…` routes as well as any future `/api/v1` route, and
  **`/metrics`**, which requires `metrics:read`.
- **Exempt:** `/healthz` and `/readyz` only. They are genuinely credential-free.
- **No override.** There is no server-side bypass and no flag, for the same
  reason there is no `--insecure` on the client: the thing being protected is a
  bearer token that grants full read and write access.

**Who is affected.** A deployment that binds the admin listener to a
non-loopback address — `0.0.0.0`, a LAN address, a container-network address —
and speaks plaintext HTTP to it. That deployment stops working at upgrade. A
loopback-bound listener, the default and the documented shape, is unaffected.

**The largest single consequence is `/metrics`**, and it is called out
separately because it is the one most likely to be discovered in production
rather than in review: **every Prometheus deployment scraping Jul.IA over
plaintext on a non-loopback address stops working.**

**Required migration — do one of these before upgrading:**

1. **Terminate the listener with [`[admin.tls]`](configuration.md#admintls)**
   (#336). The admin listener presents a certificate itself; no external
   component is required and the gate is satisfied on any address. Certificate
   content and same-path rotation hot-apply without a rebind.
2. **Terminate TLS in front of a loopback-bound admin listener** — a local
   reverse proxy or sidecar can then reach Jul over loopback. If the terminator
   is remote, use TLS for its connection to Jul too. Forwarding plaintext to a
   non-loopback Jul listener remains `403 insecure_transport`, regardless of
   forwarded-protocol headers.
3. **Bind the admin listener to loopback** (`[admin] listen = "127.0.0.1:9090"`,
   which is the default) and reach it through an SSH tunnel. Scrape
   `/metrics` over loopback, or through the same terminator.

**Why the narrow version was rejected.** An earlier design gated only mutating
requests on the new namespace and exempted reads and every existing route. That
was not merely incomplete, it was ineffective: the legacy single-token identity
authenticates as a wildcard principal holding both read and write, so a token
disclosed by a permitted plaintext *read* could simply be replayed against an
exempt mutation. Keeping the exemption would have preserved the disclosure path
that makes the rest of the control theatre.

**Semver.** Item 3 above places the supported admin API and observable status
codes inside the GA contract, so this ships **inside the v1 line as a security
correctness fix**, under the same rule as the response-cache changes and the
authority default above, rather than as a MAJOR bump. It is named here and in
the changelog rather than hidden.

**A future exemption is possible and is not promised.** Scoping the gate by the
route's *required* permission is implementable — a route's required permission
is static metadata, known before any credential is examined — so `/metrics`
could be exempted on the ground that `metrics:read` alone grants no
configuration access. It is not exempted today because in precisely the
deployments least likely to have issued a dedicated scrape token, the token used
for `/metrics` **is** the admin token. Reversing the decision is additive and
would be a MINOR change.

### Generated configuration contract artifacts (ADR 0019 §21-23)

`docs/generated/config.schema.json`, `config-metadata.json` and
`config-reference.md` are deterministic renderings of the same configuration
surface item 1 above already covers — they describe existing keys, types,
defaults and value constraints, and do not themselves widen or narrow the
configuration contract. Their own **rendered shape** (JSON Schema dialect,
`config-metadata.json`'s field layout, generated-reference structure) is
tracked separately by `configcontract.ContractVersion`, which changes only
when that shape changes, independent of ordinary additive configuration
growth. **JSON Schema validity is necessary and not sufficient**: a document
satisfying the generated schema can still fail `jul check`, whose cross-field
and cross-object rules remain authoritative and are not themselves part of
the schema. Likewise, a configuration may satisfy both the schema and
`jul check` while `jul lint` reports an error-severity finding — lint policy
is never encoded as schema-level invalidity.

### No config schema version field (deliberate)

The TOML configuration itself carries no `schema_version` (or similar) key,
and none is planned. This is a stated decision, not an omission:

- **The lifecycle registry is closed-world.** Every leaf reachable from
  `config.Config` must have exactly one disposition
  (`hot_reload`/`restart_required`/`new_listener_only`/`ignored_deprecated`/
  `validation_rejected_reserved`) in `internal/lifecycle/registry.go`, enforced
  by a test that fails the build the moment a field is added or removed
  without a matching entry. A schema-version field would need the same
  closed-world discipline to mean anything, and the registry already gives
  every leaf that discipline individually — a single top-level version number
  could not describe *which* leaves changed meaning without the per-leaf
  ledger the registry already is.
- **Strict decoding already rejects the unknown-field case a version field
  would otherwise flag.** `config.Parse` decodes with unknown keys treated as
  errors, so a config written for a materially different schema (a renamed or
  removed key) fails fast at `jul check`/startup with the offending key named,
  rather than silently loading under stale assumptions.
- **Additive change needs no migration.** New optional fields default to
  today's behavior (see the parser-default pattern used throughout
  `internal/config/parser.go`), so the common case — a new release adding
  configuration surface — never requires a version bump or a reader capable of
  understanding multiple schema generations at once.
- **Re-opening this is possible.** If a future change needs genuine
  multi-generation config migration (rather than addition), a version field
  can be introduced then, additive and optional, without disturbing existing
  files that omit it.

## Delivery state and compatibility

### v2.2.0 GA contract certification

Under #527 the maintainer promotes the existing bounded routing/CORS,
upstream admission/retry/circuit and auxiliary-egress surfaces to GA with
their post-GA soak gate explicitly pending at publication. That gate completed
on 2026-10-14 under [the source-bound #590 review](reviews/2026-10-14-ga-soak-590-results.md),
which preserves the original collector failure and authorised supplemental
measurements. Their documented configuration
keys, types, defaults, lifecycle meanings, metrics and observable behavior
are stable within v2 under this policy. The immutable v2.2.0 source/tag is
the publication baseline. New optional features do not inherit GA by proximity.

The [per-feature decision](reviews/2026-10-12-ga-220.md) records evidence,
operability, non-goals and the original pending stability gates. Schema/value/lifecycle
drift tests and the focused v2.2.0 configuration guard protect accepted
configurations. Internal Console endpoints are not promoted into the external
API contract. No full NGINX parity, new retry outcome taxonomy, global firewall
or complete SSRF guarantee is included. The later eight-hour review applies
only to these three bounded contracts on unchanged full v2.2.0 source.

Compatibility promises attach to a released contract, not merely to code merged
on `main`. `implemented`, `merged`, and `candidate` capabilities may be usable
and documented while remaining Beta and outside the stable GA surface. The
canonical classification is [`feature-status.yaml`](feature-status.yaml).

<a id="why-v200-not-v1330-2026-09-17"></a>

### Version decision on 2026-09-17: v2.0.0 rather than v1.33.0

At this decision point, the planned next stable tag was **v2.0.0**, not the
next MINOR in the v1 line. It was published on 2026-09-21. This was a
maintainer decision about what the version number *signals*, not a claim that
every individual change since `v1.32.1-rc.1` was independently a breaking
change — most of them were deliberately, explicitly shipped **inside** the v1
line as correctness fixes (see the response-cache, configuration-authority,
and admin-transport-security entries above, each of which says so directly).
Two things are true at once:

1. **Individually, the accumulated changes were kept non-breaking on purpose.**
   Each one that touched an existing contract did so as a documented
   correctness fix with a stated migration path, not a silent break — that
   discipline does not change with this release.
2. **Collectively, they add up to a different product than the v1 line
   describes.** `v1.32.1-rc.1` (`2026-07-09`) was cut before RBAC, trusted
   client identity, backend trust, routing/response policy, generic
   resilience (admission/retry/circuit), the configuration-authority model,
   the generated configuration contract, NGINX assessment/provenance/corpus
   tooling, the versioned external Admin API (`/api/v1`), the remote CLI,
   local diagnostics/support bundles, HTTP-over-Unix upstreams, and this
   audit's own hardening pass (cache occupancy observability, pprof
   hardening switch, soak-harness fault injection) existed. At this decision
   point `main` was 629 commits ahead of that tag. Continuing to call this v1.33.0 would describe
   a routine MINOR bump; what actually changed is the shape of the product —
   from "a correctness-hardened core HTTP proxy" to "an operable platform
   with its own external contract, control plane, and migration tooling" —
   and **this is the first release the project asserts is ready for external
   consumption** rather than an internal hardening milestone. A version
   number is also a signal to operators deciding whether to adopt, and a
   MINOR bump would understate what changed.

This is a versioning-line decision, not a retroactive claim that prior v1 GA
contracts are broken: every v1 GA contract this policy already covers keeps
its stated guarantees, under the same deprecation rules, on entry to the
v2.0.0 line. v2.0.0 is the vehicle for adopting the accumulated post-RC
capability as the new baseline and starting a fresh, externally-facing
contract line from it — not evidence that the v1 line failed to hold its own
promises.

The published `v1.32.1-rc.1` and `v2.0.0-rc.1` are prereleases; the separate
stable `v2.0.0` tag now exists. Later changes on `main` are not released
compatibility promises until a subsequent stable publication. Delivery and
maturity remain independent; see [status.md](status.md).

### Version decision on 2026-09-29: v2.1.0 {#version-decision-on-2026-09-29-v210}

The selected next stable tag is **v2.1.0**, not v2.0.1 and not v3.0.0.

- **Not a patch.** The frozen delta since `v2.0.0` (`d56f5cea`, 331 commits at
  the pre-docs integration SHA `23c68d6f`) adds optional capabilities: bounded
  NGINX stream/protocol translation, gRPC health probes, WASM content identity,
  `jul-abi/v2` while keeping v1, runtime/storage visibility, consistent-hash
  affinity, WAF serving provenance, diagnostics guidance, and client-certificate
  policy hot reload. Those are MINOR additions.
- **Not a major.** No documented GA configuration key, CLI flag, or released
  metric family is removed or renamed. `quic-go` v0.63.0 and `grpc` v1.84.0 are
  dependency updates inside the existing HTTP/3 and gRPC features, not a new
  wire contract. `jul-abi/v2` is opt-in; v1 guests keep working.
- **Corrections that change observable behavior** are the same class already
  accepted inside a minor/patch line: they reject previously accepted unsafe or
  undocumented behavior, and they are called out rather than silently relabeled.
  Operators upgrading from v2.0.0 must run `jul check` and read the v2.1.0
  changelog. The material corrections are:
  - off-loopback admin without a token or enabled RBAC fails validation;
  - request paths are canonicalized before location selection, so a route that
    depended on a dot-segment or repeated-slash bypass no longer matches the
    old location;
  - cache variant keys include every repeated field line, so upgraded disk
    entries from the old first-value encoding miss;
  - CGI/uWSGI responses with ambiguous length, conflicting status, or hop-by-hop
    framing fail instead of being forwarded;
  - plaintext remote administration still requires a loopback name, and the
    client now dials only the resolved loopback addresses.
- **#434 is no-go.** No ALPN-routing workload and no Phase-0 evidence exist.
  The release does not activate that candidate or any other deferred feature.
- **Beta stays Beta.** Publication, once #480's gates pass, changes delivery
  from `merged` to `released`. It does not satisfy missing GA criteria.

Existing Console routes are implementation surfaces for the embedded UI. This
policy does not accidentally freeze all of them as an external automation API.
The classification is machine-enforced: the route catalog carries a stability
field whose zero value is *internal*, every internal route records why it is
not external, and a guard test holds that inventory and the catalog to exact-set
equality. See [admin-api.md](admin-api.md).

The `/api/v1` surface opens incrementally. `GET /api/v1/status` and
`GET /api/v1/capabilities` are published and stable; the remaining operations
ADR 0019 §24 fixes land as they are implemented, tracked on
[#150](https://github.com/victornife/jul/issues/150). Publishing a `v1` path is
a one-way door, so nothing is declared stable ahead of being implemented.

## What it does not cover

- **Beta / Prototype / Alpha features** — still evolving; their config and APIs
  may change in a MINOR release. Each such key is marked in its doc.
- **The Go API** (`internal/…` packages) — Jul.IA ships as a binary; the Go
  packages are not a supported import surface and may change at any time.
- **Exact log lines, benchmark numbers, and internal file layouts** (e.g. the
  on-disk cache or history snapshot format), unless a doc explicitly commits to
  them.
- **Default values that are security or correctness fixes** — a default may change
  in a MINOR release when leaving it would be unsafe; such changes are called out
  in the changelog.

## Deprecation policy

A stable contract is removed only after a deprecation period:

1. The element is marked **Deprecated** (maturity ladder, [ADR 0003](adr/0003-maturity-and-ga.md))
   in its doc and, where practical, emits a startup or `-check` warning.
2. It keeps working for **at least one MINOR release** after the deprecation is
   announced.
3. It is removed no earlier than the next **MAJOR** release.

### Announced default changes for the next MAJOR

- **`jul run` default listener (#511).** `jul run --serve`/`--proxy` binds
  `:8080` (all interfaces) when `--listen` is omitted, and since #511 prints a
  one-line stderr notice whenever the listener is not loopback. The next MAJOR
  release is intended to change the default to `127.0.0.1:8080`. Scripts that
  rely on remote reachability should pass `--listen :8080` explicitly now. The
  default does not change in a MINOR release.

## Maturity and stability

| Maturity | Config/API stability |
| --- | --- |
| Planned / Prototype / Alpha | none — may change or disappear |
| **Beta** | usable; keys may still change in a MINOR with a changelog note |
| **GA** | covered by this policy (MAJOR-only breaking changes + deprecation) |
| Deprecated | scheduled for removal per the deprecation policy |

A feature reaching **GA** in the [GA push](ga-push.md) freezes its documented
config/API surface under this policy as of the v1.0.0 line; the v1.0.0 git tag is
cut at the first GA release.

## Changelog

| Date | Ver | What changed | What stayed | Source |
| --- | --- | --- | --- | --- |
| 2026-12-14 | 1.13 | Added the additive `POST /api/v1/diagnose/proposal` review/export endpoint and the `409 stale_evidence` response for its evidence fence. | Existing error meanings/statuses, Diagnose behavior, and all apply/stage/reload paths are unchanged; proposal review/export never mutates configuration. | #793; [ADR 0019](adr/0019-configuration-authority-generated-contracts-and-resource-identity.md) |
| 2026-09-29 | 1.11 | Selected **v2.1.0** as the next stable tag and recorded the upgrade corrections. | v2.0.0 remains the published baseline until that tag is published. GA contracts are not removed. #434 is not activated. | [#480](https://github.com/victornife/jul/issues/480); [status.md](status.md) |
| 2026-09-27 | 1.10 | Distinguished the dated v2.0.0 version decision from the subsequently published stable tag. | The decision rationale and every v1 GA contract remain unchanged. | [v2.0.0](https://github.com/victornife/jul/releases/tag/v2.0.0); [status.md](status.md) |
| 2026-09-17 | 1.9 | Recorded the decision to cut **v2.0.0** rather than v1.33.0 as the next tag, and why: [see above](#version-decision-on-2026-09-17-v200-rather-than-v1330). | Every v1 GA contract already covered by this policy keeps its stated guarantees under the same deprecation rules on entry to the v2.0.0 line. | v2.0.0-rc.1; pre-soak readiness audit backlog BL-09 |
| 2026-09-15 | 1.8 | Added the `no_change` value to the v1 reload-outcome enum for a validated, accepted candidate that provably leaves serving state unchanged. | Existing outcome values, HTTP status rules, polling terminality, and exit codes keep their meanings; `no_change` is an additive terminal success using exit 0. | #408; [reload semantics](reload-semantics.md#identity-planes-and-the-no-change-proof) |
| 2026-08-30 | 1.7 | Separated released compatibility from merged/candidate delivery and clarified that unversioned Console routes are internal until #150 publishes a supported external API subset. | Existing released GA configuration, CLI, metric and wire contracts remain governed by SemVer. | Issue #353; [status.md](status.md) |
| 2026-08-19 | 1.6 | Replaced the boolean `healthy` field on backends with a five-state `state` enum (`available`, `circuit_open`, `circuit_half_open`, `health_unhealthy`, `at_capacity`) on `GET /api/apps` and `GET /api/upstreams`, and added a server-computed pool `verdict` (`healthy`/`degraded`/`down`/`unknown`) to `GET /api/apps`. The boolean was fed only by the health checker, so a backend taken out of rotation by the circuit breaker or by a per-backend concurrency cap still reported `healthy` while receiving no traffic — the field said the opposite of what an operator needed during an incident. | The field is still absent when no live status has been observed, and absent still means *unknown*, not *down*. Every other field on both projections keeps its name and type. | #144; [console.md](console.md#upstreams) |
| 2026-08-19 | 1.5 | The access log gained an `upstream_reason` field, carrying the bounded reason an upstream call failed. It is emitted only when one did, following the same omit-what-adds-nothing rule as `trace_id` and `peer_ip`. | Every existing field keeps its name, type and meaning. The value set is closed, so a backend address, route path or raw error text will never appear in it. | #144; [failure taxonomy](core-http.md#upstream-failure-taxonomy) |
| 2026-08-19 | 1.4 | `jul_upstream_probes_total` and `jul_upstream_probe_duration_seconds` gained a bounded `source` label (`http`/`stream`). The stream proxy owns its own upstream registry, so an upstream used by both surfaces is probed twice and the two series were previously indistinguishable — an operator saw an unexplained 2×. | Existing queries keep working; only a recording rule that aggregates without `by (source)` will start splitting. Metric names, types and existing labels are unchanged. | #144; `amendedReleasedMetrics` in `internal/observability/metric_contract_test.go` |
| 2026-12-31 | Unreleased | Added the `maintenance` value to the backend `state` enum, the pool member option of the same name and the `upstream_set_member_maintenance` patch operation. Clients that reject unknown `state` values must accept it. | Existing state values and their meanings, and every configuration without the option, are unchanged. | #877; [member maintenance](upstreams.md#member-maintenance) |
| 2026-12-31 | Unreleased | Added the `backup` pool member option, the member `backup` field and the upstream `serving_group` field. | Additive; every configuration without the option selects members as before and reports neither field. | #886; [primary and standby members](upstreams.md#primary-and-standby-members) |
| 2026-12-31 | Unreleased | `jul_discovery_errors_total` excludes successful authoritative empty Kubernetes results when explicitly opted in. Name, type and labels are unchanged. | Existing configurations and error queries keep their meaning. With opt-in, use `jul_discovery_installed_empty` to observe withdrawal rather than treating it as a resolve error. | #885; [service discovery](service-discovery.md#metrics) |
| 2026-08-19 | 1.3 | Client cancellation is recorded as **499** (nginx's non-IANA "client closed request") instead of 504. The client has already disconnected, so nothing is transmitted either way and this is purely the recorded status — but recording 504 inflated "gateway timeout" with requests where nothing timed out. | The 502, 503 and 504 mappings for every other failure are unchanged, including a genuine upstream timeout and Jul's own retry deadline, which both remain 504. | #144; [failure taxonomy](core-http.md#upstream-failure-taxonomy) |
| 2026-08-19 | 1.2 | Retired the `jul_upstream_healthy{pool,backend}` gauge, replaced by `jul_upstream_backends_healthy{pool}`. The `backend` label was a raw address and grew without bound under Kubernetes pod churn, contradicting the project's own bounded-label rule; per-backend health moves to the Admin API, which is queried on demand rather than retained as a time series. Removed and renamed pool identities are now also deleted from every `pool`-labelled vector on reload. | Every other v1.32.0 metric family keeps its name, type, help and label set, enforced by the frozen released baseline. | #144; `retiredReleasedMetrics` in `internal/observability/metric_contract_test.go` |
| 2026-08-04 | 1.1 | Clarified that undocumented invalid values accepted through silent fallback are defects, not a stable v1 contract; PATCH releases may reject them while preserving omission and documented zero semantics. | Documented valid keys, value sets, defaults, lifecycle and deprecation guarantees remain unchanged. | #123; [configuration value contract](config-value-contract.json) |
| 2026-06-21 | 1.0 | Created the compatibility & versioning policy (semver, the GA stable-contract surface, what is excluded, the deprecation policy, and the maturity/stability mapping) to satisfy GA criterion 4 fleet-wide for the GA push. | The maturity ladder and GA bar (ADR 0003) and all feature behaviour are unchanged; this only documents the contract. | [ADR 0003](adr/0003-maturity-and-ga.md), [ga-push.md](ga-push.md) |


## External administrator identity

[Admin Console OIDC](admin-oidc.md) is additive, disabled by default and Beta since its release in v2.3.1. Local token/API behavior remains available; arbitrary provider access tokens are not accepted as Jul API credentials. One provider, exact issuer/subject mapping and bounded groups are supported. See the guide for honest Google/Entra/Keycloak/Auth0/Meta evidence labels. SAML/SCIM are unsupported. Older binaries require removal of the unknown `[admin.oidc]` block before downgrade. NGINX migration is unaffected.

The existing `jul_auth_decisions_total` counter adds the fixed `method="oidc"` value for Console login outcomes. Name, counter type, `method`/`result` label keys and existing method series remain unchanged; help text now lists the additive method. No identity is a metric label.

## Configuration preview access correction (#645)

Full comparison endpoints now require `config:raw` in addition to their existing
action grant. This security correction intentionally makes former writer-only,
rollback-only and adoption-only previews return `403`; response DTOs and direct
mutation permissions do not change. Remote CLI rollback/adoption obtain previews,
so these CLI workflows also need raw access. Custom roles must request an explicit
grant or administrator review; the predefined operator role is not widened.
Console handoffs are now memory-only and are cleared on credential/permission
changes; drafts stored by older versions are discarded and must be prepared again.
