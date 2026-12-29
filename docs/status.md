# Jul.IA — Feature status & GA matrix

> Version 2.31 · Updated 2026-12-29
>
> Stable [v2.5.0](release.md#v250-release-verification) includes the two
> new opt-in Beta traffic controls below. Feature maturity and GA criteria
> are tracked independently of package verification.

The [#787 first-proxy baseline and Ask Jul design](reviews/2026-12-10-787-first-proxy-baseline.md)
add evaluation evidence and a candidate handoff only. They do not add a shipped
capability or change this matrix's maturity, delivery or GA criteria.

Stable v2.5.0 was published from source commit `67b7b46164f73e4500e9f0762ba0e0116a4041d2`,
with [exact-source release and native package verification](release.md#v250-release-verification).
Stable v2.4.0 was published from source commit `5cae0fddf9fafdb3797ffd7987d01faf7e490352`,
with [exact-source release and native package verification](release.md#published-v240-verification).
The prior v2.3.1 published source is `ef409c0c7ea0ebabb9b6307352db8ba13e3edf95`,
with [historical release and native package verification](release.md#published-v231-verification).
The prior v2.2.0 published source is `b12e051139f652b400cff37d9f063f5637a7d550`,
with [historical package/native verification](release.md#published-v220-verification).
The v2.1.0 source and #480 runtime review remain historical evidence.
The four-hour measurements on `3258f1a3` and the corrected one-hour
logging/reload validation on `f036b063` are separate source-bound evidence,
not one relabeled soak. No GA criterion is completed by publication alone.

> **Source of truth:** [`docs/feature-status.yaml`](feature-status.yaml) is the
> single editable manifest. This page is the human-readable rendering of that
> data. When maturity or any GA criterion changes, update `feature-status.yaml`
> first, then keep this table in sync.

The at-a-glance view of **every recorded feature**, its **maturity**, and how
it stands against the nine-criteria GA bar ([ADR 0003](adr/0003-maturity-and-ga.md)).

> Current maturity and delivery live in this page and
> [`feature-status.yaml`](feature-status.yaml). Volatile issue sequencing lives
> in [#62](https://github.com/victornife/jul/issues/62), and dated audit
> disposition lives in the [audit register](audit-register.md). The
> [2026-08-03 combined audit](audit/old/combined-audit-2026-08-03.md) remains a
> preserved programme-opening baseline, not a second current-status source.

**Keep this current.** When a feature's maturity or any GA criterion changes,
update [`docs/feature-status.yaml`](feature-status.yaml) first — that is the
single editable source. Then update the table below to match. The `docs-check`
CI gate validates that every feature name in the manifest appears here.

Maturity ladder: **Alpha · Beta · GA — soak pending · GA · Deprecated**. Per
[ADR 0005](adr/0005-soak-post-ga-gate.md) the long-running soak test (criterion 5)
is a **post-GA gate**, so a feature that meets the other eight criteria is
labelled **GA — soak pending** until its soak run completes.

### Delivery state vs. maturity

Maturity answers *how stable and evidence-complete is this capability?* Delivery
answers *where is this implementation in the publication pipeline?* The axes are
kept separately in [`feature-status.yaml`](feature-status.yaml):

| Delivery | Meaning |
| --- | --- |
| `implemented` | Code exists on a working branch; not part of `main`. |
| `merged` | On `main`, awaiting publication. This includes changes in a tagged release whose packages are still being prepared or verified. |
| `candidate` | Frozen in a published or draft prerelease tag. |
| `released` | Published in a stable immutable tag. |
| `soaked` | Released and through the feature's long-running post-GA soak gate. |

A GA entry must be compatible with `soaked`. A newer additive capability does
not inherit an older GA row merely because it lives in the same package or guide.

### Current product snapshot

- **Published release:** stable [v2.5.0](https://github.com/victornife/jul/releases/tag/v2.5.0).
  [Release verification](release.md#v250-release-verification) records its exact
  source and the evidence from all twelve native package/profile checks. Historical
  [`v2.3.1`](https://github.com/victornife/jul/releases/tag/v2.3.1) remains at
  `ef409c0c7ea0ebabb9b6307352db8ba13e3edf95`; historical
  [`v2.2.0`](https://github.com/victornife/jul/releases/tag/v2.2.0) remains at
  `b12e051139f652b400cff37d9f063f5637a7d550`; its
  [verification record](release.md#published-v220-verification) is historical.
  The bounded GA decisions under
  [#527](https://github.com/victornife/jul/issues/527) and #480's v2.1.0 runtime
  review also remain historical.
  Historical `v2.0.0` at `d56f5ceaf7ddb8a3875cbe6e27c9540db4130f75`
  remains certified by [#425](https://github.com/victornife/jul/issues/425).
  `v2.0.0-rc.1` is an independently verified prerelease at
  `c9ab3a05af6a6088b2721de0a87995ce37d468cf` that predates the #420 WASM
  plugin-pool fix; it is immutable and was never retagged or promoted — stable
  `v2.0.0` is a separate, later tag.
- **Current `main`:** may already be ahead of the stable tag; check this
  page and `feature-status.yaml` for delivery/maturity of anything not yet
  released.
- **Volatile execution state:** lives in
  [#62](https://github.com/victornife/jul/issues/62). The
  [roadmap](roadmap/README.md) intentionally keeps only durable portfolio state.
- **Dated audit disposition:** lives in the
  [audit register](audit-register.md). Historical audits remain evidence rather
  than a second current-status source.
- **Zero-config/lint and base importer:** both are published in v2.0.0. Their
  five-minute release validations remain smoke tests. Separate feature-specific
  one-hour runs on PR #482 head `9ab87c1` now meet criterion 5 for zero-config
  serve/proxy plus lint and the base single-file importer, respectively. See
  [the dated evidence and workload boundaries](soak-evidence.md#2026-09-28--feature-specific-exact-head-one-hour-soaks-pr-482-head-9ab87c1--criterion-5-met-for-scoped-features).

### Current notices

- **Offered-ALPN TCP passthrough routing (#434):** Alpha, released in v2.3.1
  after [PR #635](https://github.com/victornife/jul/pull/635). The
  [separate evidence](audit/434-alpn/README.md) records the feasibility GO,
  passing changed-code coverage and final reviewed-head CI, including the
  pinned NGINX comparison; the released L4 GA row is unchanged.

- **Response cache:** #134 completed integrated recertification; the released
  cache record retains GA. Additive post-v2.2.0 cold-miss fill locking (#525
  Part 1), disk-streamed large-object capture (#525 Part 2), Option A
  range-aware caching (#442), and cache operations #621–#624 and #666–#668
  shipped as Beta in v2.3.1. Their separate rows do not inherit the historical
  GA/soaked certification.
- **WAF and security operations:** #630–#634 and #628 Milestone B shipped as
  Beta in v2.3.1 under #629. The original WAF GA/soak record does not
  certify them; #628 Milestones A and B are delivered. See the
  [source-bound programme ledger](reviews/2026-11-02-629-waf-programme-ledger.md).
- **Sharing foundation:** #641 intent and #642 withdrawal shipped in v2.3.1;
  no independent maturity decision is recorded for them. The six native
  package checks verify the tagged artifacts and their startup/upgrade paths,
  not the full sharing workflow or a qualifying long-running GA soak. The
  existing Core HTTP and Console GA records do not certify the additions.
- **Published in stable v2.4.0, still Beta:** #433 DNS-01, #773 explicit-loopback keyless
  startup, #626/#754/#764 GET pacing, #768/#770/#772 response and upload
  pacing, #406 application-outcome classification, #745 quotas, #746 early
  admission, and #435/#742 WebSocket support shipped without maturity
  promotion. Public DNS staging, production/staging traffic-control
  qualification, and production network-rate qualification remain open.
  Named pacing pools are scoped separately. Native HTTP/2 WebSocket
  upstream support remains deferred under #741.
- **Published in stable v2.5.0, still Beta:** optional named pacing pools
  and [browser-agent traffic policies](agent-traffic.md). The hosted peak
  rehearsal covers the tested configuration. Live deployment validation
  and signed vendor interoperability have their own acceptance scope.
  Ask Jul and Jul MCP still require separate source-build tags.
- **Routing, resilience and auxiliary egress:** the bounded CGC-ROUTE,
  CGC-RES and SEC-EGRESS contracts are independently GA/soaked under
  #527/#590, with eight-hour evidence on unchanged full v2.2.0 source.
  The [reviewed collection deviation](reviews/2026-10-14-ga-soak-590-results.md)
  retains the original count failure and 37 authorised supplemental scrapes;
  all unchanged gates pass over 2,888 samples. Application-outcome
  classification #406 shipped in v2.4.0 as a separate default-off Beta
  capability; it does not inherit CGC-RES soak evidence. Ejection #522 remains
  deferred, and auxiliary egress is not a global firewall.
- **Configuration authority, generated contracts and NGINX assessment:**
  published in v2.0.0 as separately tracked Beta capabilities; none inherits
  the older core/importer GA maturity.
- **Admin TLS/mTLS, external API, remote CLI, selected runtime-policy hot
  reload, HTTP-over-Unix upstreams, local diagnostics and support bundles:**
  published in v2.0.0 with separate Beta maturity. The reduced remote
  diagnostics projection is tracked with the API/CLI rows.
- **Post-release migration work:** #426/#365/#366/#367 completed bounded
  translation and focused NGINX-vs-Jul evidence after v2.0.0, now shipped in v2.1.0;
  #368 established the permanent migration-impact rule. The optional public/full
  corpus is #456 CANDIDATE/LATER. None of this is included in v2.0.0.
- **Published v2.1.0 additions, still Beta / `released`:** standard gRPC health
  (#427), runtime resources and HTTP bandwidth (#431), storage headroom
  (#437) within OPS-RESOURCES, serving WAF policy visibility (#440), Console
  diagnostics guidance (#445), WASM response ABI v2 (#430), consistent-hash
  affinity (#432), and client-certificate policy hot reload (#486) have
  separate rows below. They shipped in v2.1.0 and were not in the v2.0.0
  tag. Their maturity and delivery do not alter existing GA rows.
- **WASM plugin-pool memory fix (#420) and final soak (#421):** the final
  pre-stable soak found a real unbounded memory-growth defect in the pooled
  WASM instance runtime; [#420](https://github.com/victornife/jul/pull/420)
  fixed it with a bounded pool and per-instance invocation cap, and #421
  recorded a subsequent ~25h post-fix soak
  ([evidence](soak-evidence.md#2026-09-19--final-soak-adr-0005-procedure-c-burn-in-currenttoml-25h-linux))
  with memory bounded across 5.02M plugin invocations. `v2.0.0-rc.1` is
  immutable and predates this fix; stable `v2.0.0` was cut separately from a
  post-#420 commit. #422 subsequently completed focused real-host fault
  evidence and retained metrics scraping on post-release `main`; it does not
  retroactively change the v2.0.0 certification.

## GA criteria legend

| # | Criterion |
| --- | --- |
| 1 | Conformance / behaviour matrix |
| 2 | Published benchmark numbers |
| 3 | Known-limitations list |
| 4 | Semver-guarded config/API contract |
| 5 | Long-running soak test (**post-GA gate**) |
| 6 | Runnable example + docs |
| 7 | Security / threat note |
| 8 | Fuzzing where parsing is involved |
| 9 | Self-explanatory Console surface |

Cell key: ✅ met · ☐ open · n/a not applicable. For criterion 8, n/a means no
custom parser; any other n/a is explained in the row's `notes` in
[`feature-status.yaml`](feature-status.yaml). There is no Y1-06 row: the gRPC
transcoding MVP was superseded by and promoted into Y2-01.

> **Configuration reload transaction.** The reload path is now implemented as
> a single `ReloadPlan` value (ADR 0011): validation, listener staging, handler
> publication, activation, and retirement are sequenced so no client request is
> served by a listener before its handler generation is live. The authoritative
> lifecycle classification is in [`internal/lifecycle/registry.go`](../internal/lifecycle/registry.go)
> and [`docs/config-lifecycle.yaml`](config-lifecycle.yaml). See the dedicated
> row in the GA table below and [reload-semantics.md](reload-semantics.md) for
> the full contract.

## GA

Released and soaked capabilities that satisfy all applicable GA criteria.

| Feature | ID | Tag | Delivery | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | Doc |
| --- | --- | --- | --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | --- |
| TLS + automatic HTTPS (ACME) | Y1-01 | core · `acme` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [tls-acme.md](tls-acme.md) |
| Compression (gzip / Brotli / Zstd) | Y1-02 | `brotli` · `zstd` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [compression.md](compression.md) |
| Rate + connection limiting | Y1-03 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [ratelimit.md](ratelimit.md) |
| Authentication (CIDR / Basic / JWT / forward-auth) | Y1-04 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [auth.md](auth.md) |
| Active health checks (HTTP / TCP probes) | Y1-05 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [health.md](health.md) |
| Console (operations cockpit) | Y1-07 | `console` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [console.md](console.md) |
| Zero-config + jul lint | Y1-08 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [zeroconf.md](zeroconf.md) |
| NGINX config importer | Y1-09 | `importer` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [nginx-importer.md](nginx-importer.md) |
| OTel tracing + access-log sinks | Y1-10 | `otel` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [otel.md](otel.md) |
| HTTP/3 over QUIC | Y1-11 | `http3` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [http3.md](http3.md) |
| gRPC ↔ JSON transcoding | Y2-01 | `grpc` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [grpc-transcoding.md](grpc-transcoding.md) |
| WASM plugin system | Y2-02 | `wasmplugins` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [plugins.md](plugins.md) |
| L4 stream proxy | Y2-03 | `stream` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [stream.md](stream.md) |
| Native gRPC passthrough + h2c | Y2-04 | `grpc` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [grpc-proxy.md](grpc-proxy.md) |
| Service discovery / dynamic upstreams | Y2-05 | `consul` · `kubernetes` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [service-discovery.md](service-discovery.md) |
| Web application firewall (WAF) | Y2-06 | `waf` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [waf.md](waf.md) |
| mTLS client auth | Y2-07 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [mtls.md](mtls.md) |
| Secrets references + log redaction | SEC-1 | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [secrets.md](secrets.md) |
| Response cache (memory + disk) | core-cache | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [cache.md](cache.md) |
| Core HTTP (static / proxy / FastCGI / vhosts / routing) | core-http | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [core-http.md](core-http.md) |
| Configuration reload transaction | reload-tx | core | `soaked` | ✅ | n/a | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [reload-semantics.md](reload-semantics.md) |
| Trusted client address (client_address) | CGC-IN | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [configuration.md](configuration.md) |
| Backend TLS trust (backend_tls) | UT-BE | core · `grpc` | `soaked` | ✅ | n/a | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [upstreams.md](upstreams.md) |
| Auxiliary egress allow-list | SEC-EGRESS | core | `soaked` | ✅ | n/a | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [egress.md](egress.md) |
| Request predicates, response headers, and CORS | CGC-ROUTE | core | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | n/a | ✅ | [core-http.md](core-http.md) |
| Upstream resilience (admission, retry, circuit) | CGC-RES | core · `grpc` · `stream` | `soaked` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | [upstreams.md](upstreams.md) |

## GA — soak pending

Released capabilities that satisfy the other GA criteria but still require the
long-running post-GA soak gate.

| Feature | ID | Tag | Delivery | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | Doc |
| --- | --- | --- | --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | --- |
| *(none)* | — | — | — | — | — | — | — | — | — | — | — | — | — |

The three bounded #527 contracts completed criterion 5 under the
[source-bound #590 decision](reviews/2026-10-14-ga-soak-590-results.md).
No maturity change for other rows is claimed. Apps exposes effective resilience
limits and live pressure/budget state through the existing readback API.

## Beta

Usable capabilities whose contract, release, soak, or integrated evidence is
not yet at the GA bar. Rows marked `released` shipped as Beta in a published
stable release. Publication does not complete the unchecked GA criteria.

| Feature | ID | Tag | Delivery | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | Doc |
| --- | --- | --- | --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | --- |
| ACME DNS-01 with RFC 2136 | ACME-DNS01 | `acme` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ✅ | n/a | ✅ | [tls-acme.md](tls-acme.md) |
| Explicit-loopback keyless zero-config startup | KEYLESS-LOOPBACK | core | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [effective-versions.md](effective-versions.md) |
| Native browser-agent traffic policies | TRAFFIC-AGENTS | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | ☐ | ✅ | [agent-traffic.md](agent-traffic.md) |
| Named HTTP pacing pools | HTTP-NAMED-PACING | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [download-pacing.md](download-pacing.md) |
| Downstream write-inactivity timeout | SEND-TIMEOUT | core | `released` | ✅ | ☐ | ☐ | ☐ | ☐ | ✅ | ✅ | n/a | ✅ | [core-http.md](core-http.md) |
| Per-route HTTP metrics and bounded hosts | ROUTE-METRICS | core | `released` | ✅ | ☐ | ☐ | ☐ | ☐ | ✅ | ✅ | n/a | ✅ | [observability.md](observability.md) |
| Configuration authority and managed drift | AUTO-AUTH | core · `console` | `released` | ✅ | n/a | ✅ | ☐ | ☐ | ✅ | ✅ | n/a | ✅ | [reload-semantics.md](reload-semantics.md) |
| Generated configuration contracts and route identity | AUTO-CONTRACT | core | `released` | ✅ | n/a | ✅ | ☐ | ☐ | ✅ | ✅ | n/a | n/a | [generated/config-reference.md](generated/config-reference.md) |
| NGINX migration assessment, provenance, and includes | MIG-ASSESS | `importer` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ✅ | ✅ | ✅ | [nginx-assessment.md](nginx-assessment.md) |
| Local diagnostics and support bundles | OPS-DIAG | core | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | n/a | [diagnostics.md](diagnostics.md) |
| External admin Console OIDC | ADMIN-OIDC | core · `console` | `released` | ✅ | ☐ | ✅ | ✅ | ☐ | ✅ | ✅ | ✅ | ✅ | [admin-oidc.md](admin-oidc.md) |
| Large-object fill lock, disk streaming, and Option A range caching | CACHE-LARGE-RANGE | core | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | ✅ | ✅ | [cache.md](cache.md) |
| Scoped URL, prefix, pattern, tag, and hostname cache invalidation | CACHE-OPS-01 | core · `console` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | ✅ | ✅ | [cache.md](cache.md) |
| Bounded cache inspection and observed decisions | CACHE-OPS-02 | core · `console` | `released` | ✅ | ✅ | ✅ | ☐ | ☐ | ✅ | ✅ | ☐ | ✅ | [cache.md](cache.md) |
| Route-scoped cache policy and conservative reuse guards | CACHE-OPS-03 | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ✅ | ☐ | ✅ | [cache.md](cache.md) |
| Cache purge recovery and route/backend cutover | CACHE-OPS-04 | core · `console` | `released` | ✅ | ✅ | ✅ | ☐ | ☐ | ✅ | ✅ | ☐ | ✅ | [cache.md](cache.md) |
| Application-outcome classification for retries and circuits | APP-OUTCOME | core · `console` · `importer` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [upstreams.md](upstreams.md) |
| Composable application quotas and protected classes | APP-QUOTA | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [ratelimit.md](ratelimit.md) |
| Early traffic admission and operation capacity limits | EARLY-ADMISSION | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [ratelimit.md](ratelimit.md) |
| WebSocket Extended CONNECT on HTTP/2 and HTTP/3 frontends | WS-EXT-CONNECT | core · `http3` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [core-http.md](core-http.md) |
| Native HTTP/3 WebSocket upstreams | WS-H3-UPSTREAM | `http3` · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [upstreams.md](upstreams.md) |
| HTTP GET download pacing | HTTP-GET-PACING | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [download-pacing.md](download-pacing.md) |
| HTTP POST response pacing | HTTP-POST-PACING | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [download-pacing.md](download-pacing.md) |
| Flat HTTP upload pacing | HTTP-UPLOAD-PACING | core · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ☐ | n/a | ✅ | [upload-pacing.md](upload-pacing.md) |
| WAF policy evaluation, tuning, and outcome investigation | WAF-OPS | `waf` · `console` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ✅ | ☐ | ✅ | [waf.md](waf.md) |
| Security posture review, isolation evidence, and security alerting | SEC-OPS | core · `console` · `waf` | `released` | ✅ | ☐ | ✅ | ☐ | ☐ | ✅ | ✅ | ☐ | ✅ | [security-posture.md](security-posture.md) |
| Admin listener TLS and client authentication | ADMIN-TLS | core | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [deployment.md](deployment.md) |
| Versioned external admin API | AUTO-API | core | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [admin-api.md](admin-api.md) |
| Remote automation CLI | AUTO-CLI | core | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | n/a | [remote-cli.md](remote-cli.md) |
| Selected runtime policy hot reload | HR-SELECTED | core | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [hot-reload-strategy.md](hot-reload-strategy.md) |
| HTTP proxy over Unix-domain upstreams | HTTP-UNIX | core | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [unix-http-upstreams.md](unix-http-upstreams.md) |
| Standard gRPC Health Checking Protocol active probes | GRPC-HC | core · `grpc` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [health.md](health.md) |
| Runtime resources, capacity headroom, and HTTP bandwidth | OPS-RESOURCES | core · `console` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [observability.md](observability.md) |
| Serving WAF policy and provenance visibility | WAF-PROVENANCE | `waf` · `console` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [waf.md](waf.md) |
| Resource-pressure diagnostics guidance in Console | OPS-DIAG-UX | core · `console` | `released` | ✅ | n/a | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [diagnostics.md](diagnostics.md) |
| WASM plugin response phase (jul-abi/v2) | WASM-ABI2 | `wasmplugins` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | ✅ | ✅ | [abi.md](abi.md) |
| Deterministic consistent-hash affinity | LB-AFFINITY | core · `stream` | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | ✅ | ✅ | [upstreams.md](upstreams.md) |
| Client-certificate policy and CRL hot reload | MTLS-HOT | core | `released` | ✅ | ✅ | ✅ | ✅ | ☐ | ✅ | ✅ | n/a | ✅ | [mtls.md](mtls.md) |
| Deployment packaging (systemd, Windows service, Docker, healthcheck) | DEPLOY-PKG | core | `released` | ✅ | n/a | ✅ | ☐ | ☐ | ✅ | ✅ | n/a | n/a | [deployment.md](deployment.md) |

## Alpha

| Feature | ID | Tag | Delivery | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | Doc |
| --- | --- | --- | --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | --- |
| Offered-ALPN TCP passthrough routing | L4-ALPN | `stream` | `released` | ✅ | ✅ | ✅ | ☐ | ☐ | ✅ | ✅ | ✅ | ☐ | [stream-alpn.md](stream-alpn.md) |

## Deprecated

| Feature | ID | Tag | Delivery | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | Doc |
| --- | --- | --- | --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | --- |
| *(none)* | — | — | — | — | — | — | — | — | — | — | — | — | — |

## Soak tracking (post-GA gate)

Criterion 5 is complete for CGC-ROUTE, CGC-RES and SEC-EGRESS under
[#590](https://github.com/victornife/jul/issues/590), with the original collector
failure preserved and an authorised same-process collection supplement reviewed.
A product soak regression remains release-blocking. The older completed rows retain their historical
evidence from the [GA push soak table](ga-push.md#soak-tracking-post-ga-gate-per-adr-0005).
Dated soak runs and where the CI/release artifacts are published are recorded in
the [soak evidence log](soak-evidence.md).

| Feature | GA on | Soak status |
| --- | --- | --- |
| Request predicates, response headers and CORS (CGC-ROUTE) | 2026-10-12 | ✅ Eight hours on full v2.2.0 source b12e0511; criterion 5 completed 2026-10-14 — [review and deviation](reviews/2026-10-14-ga-soak-590-results.md). |
| Upstream resilience (CGC-RES) | 2026-10-12 | ✅ Same continuous eight-hour workload; bounded HTTP/native-gRPC/TCP scope — [review and deviation](reviews/2026-10-14-ga-soak-590-results.md). |
| Auxiliary egress allow-list (SEC-EGRESS) | 2026-10-12 | ✅ Same continuous eight-hour workload; auxiliary auth/discovery scope, not backend egress — [review and deviation](reviews/2026-10-14-ga-soak-590-results.md). |
| Core HTTP | 2026-06-21 | ✅ soaked 8h windows 2026-07-04 (90.4M req, 0% err) — [evidence](soak-evidence.md#2026-07-04--track-2-extended-burn-in-local-windows-8-hours-50-workers) |
| TLS + automatic HTTPS (Y1-01) | 2026-06-21 | ✅ soaked via Phase 2A 8h windows 2026-07-05 (2.12M req, 0% err, 25% TLS traffic mix) — [evidence](soak-evidence.md#2026-07-05--phase-2a-consolidated-burn-in-completed-local-8-hours-50-workers-all-features) |
| Authentication (Y1-04) | 2026-06-21 | ✅ soaked 1h windows 2026-07-04 (929K req, 0% err, pprof-verified) — [evidence](soak-evidence.md#2026-07-04--auth-soak-local-windows-1-hour-50-workers) |
| **gRPC ↔ JSON transcoding (Y2-01)** | **2026-06-21** | **✅ soaked 8h Linux 2026-07-15 (59.1M req, 0% err, REST/JSON → gRPC) — [evidence](soak-evidence.md#2026-07-15--grpc-transcoding--passthrough-isolated-soak-linux-8-hours-20-workers)** |
| **Native gRPC passthrough (Y2-04)** | **2026-06-21** | **✅ soaked 8h Linux 2026-07-15 (51.4M req, 0% err, native gRPC/h2c → upstream gRPC) — [evidence](soak-evidence.md#2026-07-15--grpc-transcoding--passthrough-isolated-soak-linux-8-hours-20-workers)** |
| mTLS client auth (Y2-07) | 2026-06-21 | ✅ soaked via Phase 2A 8h windows 2026-07-05 (2.12M req, 0% err, TLS + client-cert auth path exercised) — [evidence](soak-evidence.md#2026-07-05--phase-2a-consolidated-burn-in-completed-local-8-hours-50-workers-all-features) |
| Console (Y1-07 · Y2-09) | 2026-06-23 | ✅ soaked 8h windows 2026-07-04 (console tag built, dashboard reachable) — [evidence](soak-evidence.md#2026-07-04--track-2-extended-burn-in-local-windows-8-hours-50-workers) |
| Active health checks (Y1-05) | 2026-07-03 | ✅ soaked 8h windows 2026-07-04 (/healthz polled 960×, all 200) — [evidence](soak-evidence.md#2026-07-04--track-2-extended-burn-in-local-windows-8-hours-50-workers) |
| Web application firewall (WAF) (Y2-06) | 2026-07-03 | ✅ soaked 1h windows 2026-07-04 (1.67M req, 0% err, CRS block mode verified) — [evidence](soak-evidence.md#2026-07-04--waf-soak-local-windows-1-hour-50-workers) |
| Service discovery / dynamic upstreams (Y2-05) | 2026-07-03 | ✅ soaked via Phase 2A 8h windows 2026-07-06 (`/discovery/` traffic via `dns-backend`, resolved successfully) — [evidence](soak-evidence.md#2026-07-06--phase-2a-consolidated-burn-in-completed-local-windows-8-h-50-workers) |
| Secrets references + log redaction (SEC-1) | 2026-07-03 | ✅ soaked via Phase 2A 8h windows 2026-07-06 (admin token `${env:JUL_ADMIN_TOKEN}` expanded; API reachable) — [evidence](soak-evidence.md#2026-07-06--phase-2a-consolidated-burn-in-completed-local-windows-8-h-50-workers) |
| Rate + connection limiting (Y1-03) | 2026-07-03 | ✅ soaked 1h windows 2026-07-04 (12.5M req, 0% err, token-bucket allow/reject verified) — [evidence](soak-evidence.md#2026-07-04--rate-limit-soak-local-windows-1-hour-50-workers) |
| Zero-config + `jul lint` (Y1-08) | 2026-07-03 | ✅ [2026-09-28 exact-head one-hour feature run](soak-evidence.md#2026-09-28--feature-specific-exact-head-one-hour-soaks-pr-482-head-9ab87c1--criterion-5-met-for-scoped-features): zero-config serve/proxy and 717 lint cycles; earlier five-minute validation remains smoke. |
| Compression (Y1-02) | 2026-07-03 | ✅ soaked 1h windows 2026-07-04 (11.6M req, 0% err, zstd/br/gzip verified) — [evidence](soak-evidence.md#2026-07-04--compression-soak-local-windows-1-hour-50-workers) |
| **Phase 2A consolidated** (proxy+cache+rate-limit+WAF+auth+compression+TLS+mTLS+health+OTel+discovery+secrets+WASM) | 2026-07-05 | ✅ **soaked ~8h** windows 2026-07-06 (5.05M req, 0% err, 100% success, 13 features simultaneously) — [evidence](soak-evidence.md#2026-07-06--phase-2a-consolidated-burn-in-completed-local-windows-8-h-50-workers) |
| NGINX config importer (Y1-09) | 2026-07-03 | ✅ [2026-09-28 exact-head one-hour feature run](soak-evidence.md#2026-09-28--feature-specific-exact-head-one-hour-soaks-pr-482-head-9ab87c1--criterion-5-met-for-scoped-features): 3,600 clean/blocking single-file cycles; assessment/includes remain separate Beta. |
| OTel tracing + access-log sinks (Y1-10) | 2026-07-03 | ✅ soaked via Phase 2A 8h windows 2026-07-05 (2.12M req, 0% err, W3C traceparent observed in telemetry) — [evidence](soak-evidence.md#2026-07-05--phase-2a-consolidated-burn-in-completed-local-8-hours-50-workers-all-features) |
| Response cache (memory + disk) | 2026-07-03; recertified 2026-08-07 | ✅ historical 1h soak (1.5M req, 0% err) plus post-correction focused correctness soak (422,042 req, 0 errors; HIT/MISS/STALE/REVALIDATED/BYPASS; stable resources) — [evidence](soak-evidence.md#2026-08-07--cache-recertification-correctness-soak-linux-30-seconds-16-workers) |
| HTTP/3 over QUIC (Y1-11) | 2026-07-03 | ✅ **soaked 8h Linux** 2026-07-13 (55,302,486 requests, 0 errors, 100% success, isolated QUIC+TLS on `:8443`) — [evidence](soak-evidence.md#2026-07-13--http3-over-quic-8h-isolated-soak-linux-completed) |
| WASM plugin system (Y2-02) | 2026-07-03 | ✅ **8h Linux soak completed 2026-07-16** (21.7M+ requests verified at 33-min snapshot, ~10K–20K req/s, 0 missing plugin headers throughout full 8h run; transport errors caused by disk I/O contention, not WASM failures — plugin executed correctly on 100% of successful responses) — [evidence](soak-evidence.md#2026-07-16--wasm-plugin-8h-isolated-soak-linux--authoritative-run) |
| L4 stream proxy (Y2-03) | 2026-07-03 | ✅ completed 8h isolated Linux soak 2026-07-11 (`TestSoakUDPChurn`, 54,892,354 sends, 0% err, bounded goroutines/heap) — [evidence](soak-evidence.md#2026-07-11--l4-stream-proxy-8h-isolated-soak-linux-completed) |

## Changelog

| Date | Ver | What changed | Source |
| --- | --- | --- | --- |
| 2026-12-29 | 2.31 | Recorded stable v2.5.0 publication and its native package evidence. Named pacing and browser-agent policies are released at Beta. | [feature-status.yaml](feature-status.yaml), [release verification](release.md#v250-release-verification) |
| 2026-12-29 | 2.30 | Record the merged named pacing and browser-agent capabilities at Beta for v2.5.0 preparation. | [feature-status.yaml](feature-status.yaml), [release verification](release.md#v250-release-verification) |
| 2026-12-03 | 2.28 | Reconciled the published v2.4.0 source and twelve native package/profile verifications. Shipped Beta additions move from `merged` to `released`; maturity and GA criteria remain unchanged, and public DNS/production qualification limits remain open. | [feature-status.yaml](feature-status.yaml); [release verification](release.md#published-v240-verification) |
| 2026-11-24 | 2.25 | Reconciled the v2.3.1 publication: the shipped Beta/Alpha rows move from `merged` to `released`, with maturity and GA criteria unchanged. Records exact-source release and six-platform native package verification; no new feature soak or maturity promotion is claimed. | [feature-status.yaml](feature-status.yaml); [release verification](release.md#published-v231-verification); [#620](https://github.com/victornife/jul/issues/620); [#629](https://github.com/victornife/jul/issues/629) |
| 2026-11-09 | 2.24 | Reconciled merged cache and security-operations delivery as separate Beta entries and recorded the sharing foundation's undecided maturity. No historical GA/soak or package claim is extended. | [feature-status.yaml](feature-status.yaml); [#620](https://github.com/victornife/jul/issues/620); [#629](https://github.com/victornife/jul/issues/629) |
| 2026-10-14 | 2.22 | Completed criterion 5 for exactly routing, resilience and auxiliary egress after eight continuous hours on full v2.2.0; retain the primary count failure and reviewed, authorised supplemental collection. Other rows and immutable packages are unchanged. | [feature-status.yaml](feature-status.yaml); [#590 decision](reviews/2026-10-14-ga-soak-590-results.md) |
| 2026-10-13 | 2.21 | Reconciled current release references and routing/resilience/egress notices with the existing manifest; linked the pending post-GA stability work. No maturity, delivery or criterion changed. | [feature-status.yaml](feature-status.yaml); [#527](https://github.com/victornife/jul/issues/527); [#590](https://github.com/victornife/jul/issues/590) |
| 2026-09-30 | 2.19 | Manifest reconciliation (#512): every n/a criterion on a GA row is explained (criterion 8 = no custom parser; others in row notes); Y1-09 criterion 8 and Y1-10 criterion 9 corrected from n/a to met with their fuzz and Console evidence; shipped surfaces without a row get explicit relationships (PROXY-protocol ingest on CGC-IN; error pages, Request ID and `worker_threads` on core-http; audit log, history and rollback on Y1-07) or the new Beta DEPLOY-PKG row (systemd, Windows service, Docker image, `jul healthcheck`); the Y1-06 gap is explained. No maturity changes. | [feature-status.yaml](feature-status.yaml); [#512](https://github.com/victornife/jul/issues/512) |
| 2026-09-30 | 2.18 | Reconciled published stable v2.1.0 at `0951090a`: seven shipped Beta entries move `merged` to `released`, with maturity and GA criteria unchanged. Actual package verification and execution limits are recorded; this documentation update is post-tag. | [feature-status.yaml](feature-status.yaml); [release.md](release.md#published-v210-verification); [#480](https://github.com/victornife/jul/issues/480) |
| 2026-09-29 | 2.16 | Recorded the proposed v2.1.0 freeze. Post-v2.0.0 rows stay `merged` and Beta until the tag is published. #434 is no-go. | [feature-status.yaml](feature-status.yaml); [compatibility.md](compatibility.md) |
| 2026-09-28 | 2.15 | Promoted Y1-08 and base Y1-09 to `GA` / `soaked` after two independent exact-head feature runs exceeded the ADR 0005 one-hour floor and their retained pre-run provenance and results were inspected. The decision applies to the exercised workloads, after v2.0.0; MIG-ASSESS stays Beta. | [feature-status.yaml](feature-status.yaml); [soak-evidence.md](soak-evidence.md) |
| 2026-09-27 | 2.14 | Corrected two unsupported `soaked` classifications: Y1-08 and Y1-09 are stable-released GA — soak pending while their five-minute smoke evidence is distinguished from ADR 0005's long-running criterion. Stable v2.0.0 availability is unchanged. | [feature-status.yaml](feature-status.yaml); [soak-evidence.md](soak-evidence.md); [ADR 0005](adr/0005-soak-post-ga-gate.md) |
| 2026-09-27 | 2.13 | Reconciled completed migration and host-fault work on post-release `main`; corrected the OPS-RESOURCES merged-PR note and preserved separate Beta / `merged` statuses for new capabilities. | [feature-status.yaml](feature-status.yaml); [roadmap/README.md](roadmap/README.md); [#62](https://github.com/victornife/jul/issues/62) |
| 2026-09-23 | 2.12 | Reconciled stable v2.0.0 delivery for twelve separately tracked Beta capabilities without changing maturity or unmet GA criteria; recorded #426/#365 as post-release completed migration work and #366/#367 as open. | [feature-status.yaml](feature-status.yaml); [roadmap/README.md](roadmap/README.md); [#62](https://github.com/victornife/jul/issues/62) |
| 2026-09-21 | 2.11 | **Stable v2.0.0 cut; trusted client identity and backend TLS trust promoted Beta → GA (#409).** Certification evidence (protocol/spoof matrix, backend TLS/mTLS/discovery-identity-stability/health-parity matrix, race, fuzz, security/cardinality review, and the existing #421 ~25h soak) all passed; no new soak was required. Delivery moves `merged` → `soaked` for both, consistent with every other GA row in this manifest. | Issue #409; [feature-status.yaml](feature-status.yaml); [known-limitations.md](known-limitations.md); [README.md](../README.md) |
| 2026-09-21 | 2.10 | Wave 0 post-soak product-truth reconciliation (#353): recorded the #420 WASM plugin-pool fix and #421 final ~25h soak (previously missing from this page); corrected the stale "UDP has no load balancing" claim (UDP sessions do select across the route's backend pool, one dial per new client, pinned for the session's life); corrected the stale "HTTP/3 static certificate replacement is restart-bound" claim (it hot-applies via the shared `dynamicCertProvider`, same as TCP); added an explicit MQTT/generic-UDP transport non-goal boundary. | Issue #353; [known-limitations.md](known-limitations.md); [http3.md](http3.md); [soak-evidence.md](soak-evidence.md) |
| 2026-09-15 | 2.8 | Reconciled post-2026-08-30 additive surfaces as separate merged Beta entries: admin TLS/mTLS, external API, remote CLI, selected runtime-policy hot reload and HTTP-over-Unix upstreams. Updated resilience attribution and removed stale future-work wording without claiming release or soak. | [feature-status.yaml](feature-status.yaml); [upstreams.md](upstreams.md); [known-limitations.md](known-limitations.md) |
| 2026-08-30 | 2.7 | Reconciled maturity and delivery as separate axes; added explicit post-RC rows for egress, routing/response policy, resilience, configuration authority/generated contracts, and NGINX assessment/provenance/includes; removed stale programme language. | Issue #353; [feature-status.yaml](feature-status.yaml) |
| 2026-08-17 | 2.6 | Bumped version to keep the status page in sync with the roadmap after reconciling stale #115/#116 status: both ADRs (0016, 0017) are accepted and closed, their unblocked implementation lanes (inbound identity #135→#136→#259, backend trust #137→#138→#139→#140) are complete, and generic resilience (#141-#144) is now READY/unblocked rather than gated. No feature maturity or GA criterion changed. | [roadmap/README.md](roadmap/README.md), Issues #115, #116 |
| 2026-07-31 | 1.37 | Bumped version to keep the status page in sync with the roadmap after **Phase 4 egress was delivered** (P4-03, #76): rate-limited secret-safe egress block logs, a Console Security documentation link, and the full negative/integration/lifecycle/race test matrix land on top of the P4-01/P4-02 wiring, moving the roadmap Phase 4 row from *in progress* to *delivered*. No feature maturity or GA criteria changed. | [roadmap/README.md](roadmap/README.md), Issue #76 |
| 2026-07-31 | 1.36 | Bumped version to keep the status page in sync with the roadmap after the Phase 4 egress-coverage reconciliation: the shared `[egress]` allow-list is now injected through every config-driven auxiliary client (ACME/OCSP #74; JWKS/forward-auth, Consul/Kubernetes discovery, WASM `fetch` wiring #75), so the roadmap Phase 4 row moved from *queued* to *in progress* (P4-03 observability/tests remain). No feature maturity or GA criteria changed. | [roadmap/README.md](roadmap/README.md), Issues #74, #75 |
| 2026-07-31 | 1.35 | **Console RBAC delivered (HP-02).** Named-principal RBAC — viewer/operator/admin/auditor + custom roles, scoped revocable tokens, deny-by-default authorization, `GET /api/admin/me` identity, proactive Console permission gating, and per-principal audit attribution — shipped as an opt-in `[admin.rbac]` layer (Phase 3 / #73); the Console feature note reflects it. No feature maturity or GA criteria changed. | [roadmap/README.md](roadmap/README.md), [feature-status.yaml](feature-status.yaml), Issue #73 |
| 2026-07-20 | 1.34 | Bumped version to keep the status page in sync with the roadmap after the Phase 1 normalization (active sequence, evidence gates, target users). No feature maturity or GA criteria changed. | [roadmap/README.md](roadmap/README.md), Issue #63 |
| 2026-07-04 | 1.30 | **Auth soak completed:** HTTP Basic auth path soaked 1h Windows local (929K req, 0% err). pprof endpoints added to admin server behind auth; load generator updated with `-authUser`/`-authPassword`/`-compress` flags. Evidence logged in `docs/soak-evidence.md`. | [soak-evidence.md](soak-evidence.md), [status.md](status.md) |
| 2026-07-04 | 1.30 | **Compression soak completed:** gzip/brotli/zstd paths soaked 1h Windows local (11.6M req, ~3,235 rps, 0% err). zstd encoder pool allocations (~48 MiB) verified as legitimate library pre-allocation, not a leak. Evidence logged. | [soak-evidence.md](soak-evidence.md), [status.md](status.md) |
| 2026-07-04 | 1.30 | **Cache soak completed:** response cache (memory + disk) soaked 1h Windows local (1.5M req, 0% err). Hit/miss/evict/revalidate paths exercised with 8 MB memory cap + 10 s TTL. pprof-verified: 16 goroutines, ~1.6 MiB heap. Evidence logged. | [soak-evidence.md](soak-evidence.md), [status.md](status.md) |
| 2026-07-04 | 1.30 | **Phase 2A consolidated burn-in started:** 8-hour soak test running with ALL 10 features simultaneously (proxy, cache, rate-limit, WAF, auth, compression, TLS, mTLS, upstream health-checks, OTel tracing). 5-min pilot: 29,587 req, 0% err. Bugfixes landed: compression auto-enable when block present; OTel semconv `v1.39.0` → `v1.41.0` schema-URL fix. Evidence tracked in `docs/soak-evidence.md`. | [soak-evidence.md](soak-evidence.md), [status.md](status.md), `internal/config/parser.go`, `internal/observability/tracing.go` |
| 2026-07-04 | 1.30 | **pprof support added to admin server:** `net/http/pprof` mounted at `/debug/pprof/` behind existing bearer-token auth, enabling authenticated goroutine/heap snapshots during soak tests. | `internal/admin/server.go` |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** SEC-1 Secrets references (`env`/`file`/`secret` refs + log redaction + lint) reaches GA — soak pending. Evidence: 12-row behaviour matrix, 5 redaction benchmarks (0-allocation miss path), 8-row threat note (VCS leak, log exposure, short-secret floor, env/file permissions). | [secrets.md](secrets.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y1-03 Rate + connection limiting reaches GA — soak pending. Evidence: 12-row behaviour matrix (key strategies, scope rules, eviction), 4 rate-limiter benchmarks (~300 ns Allow), threat note (IP spoofing, key collision, slowloris, bypass). | [ratelimit.md](ratelimit.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y1-08 Zero-config + `jul lint` reaches GA — soak pending. Evidence: 10-row lint checks matrix, 5 benchmarks (lint ~380ns, synthesiser ~2μs), `FuzzParse` fuzz target for TOML config round-trip, threat note (literal secrets, admin exposure, weak TLS, lint bypass). | [zeroconf.md](zeroconf.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y1-02 Response compression (gzip/brotli/zstd) reaches GA — soak pending. Evidence: 3-encoder matrix, 4 benchmarks (pass-through ~7μs, small gzip ~49μs, large gzip ~306μs), 6-row threat note (BREACH, CRIME, compression bomb, cache poisoning, sidecar leak, CPU exhaustion). | [compression.md](compression.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y1-09 NGINX config importer reaches GA — soak pending. Evidence: directive-support matrix (top-level, http, server, location, upstream, modifiers), 2 benchmarks (`BenchmarkParse` ~45 μs, `BenchmarkTranslate` ~6.5 μs), 9-item limitation list, 6-row threat note (craft-conf crash, path traversal, credential leak, info disclosure, translation misconfig, dependency trust), `FuzzTranslate` covering parse+translate+marshal round-trip. | [nginx-importer.md](nginx-importer.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Response cache (memory + disk) reaches GA — soak pending. Evidence: 14-row behaviour matrix (key, Vary, TTL, status codes, conditional requests, eviction), 4 benchmarks (`BenchmarkCacheHit` ~2.4 μs, `Miss` ~10.6 μs, `VaryHit` ~2.9 μs, `MemOverflow` ~4.4 ms), 4-item limitation list, and 6-row threat note (Host poisoning, Vary leakage, Web Cache Deception, SIF DoS, disk PII, header smuggling). Evidence bundle closes remaining gaps ①②③⑥⑦. Added to soak-tracking table. | [cache.md](cache.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **OTel tracing + access-log sinks (Y1-10) → GA — soak pending.** Published [otel.md](otel.md) with exporter/sink matrix (OTLP-gRPC/HTTP, span types, W3C propagation, access-log sinks/fields), 5 benchmarks (middleware ~10.4 μs, seam child span ~2.5 μs, no-op seam ~20 ns), 4-item limitation list, and 5-row PII threat note (URL tokens, trace id linking, file leakage, insecure collector, error disclosure). Evidence bundle closes remaining gaps ①②③⑥⑦. Added to soak-tracking table. | [otel.md](otel.md), [observability.md](observability.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y1-11 HTTP/3 over QUIC reaches GA — soak pending. Evidence: QUIC/Alt-Svc behaviour matrix (protocol negotiation, build-time, defaults), `BenchmarkHTTP3Throughput` (~259 μs/op, 13.9 KB/op), 4-item limitation list (no WebSocket, restart required for Alt-Svc, UDP port sharing, bind-time handler generation), 5-row threat note (0-RTT replay, UDP amplification, UDP exhaustion, cert sharing, Alt-Svc tracking). Evidence bundle closes remaining gaps ①②③⑥⑦⑧. Added to soak-tracking table. Later completed in the 2026-07-13 Linux 8h soak evidence pass. | [http3.md](http3.md), [status.md](status.md) |
| 2026-07-03 | 1.29 | **Beta → GA — soak pending:** Y2-02 WASM plugins reaches GA — soak pending. Evidence: 19-row behaviour matrix (ABI boundary, guest containment, reload, fetch/KV guards, KV quotas), 5 benchmarks (middleware ~16.5 μs, handler ~20 μs, KV ~23 μs, parallel ~3.4 μs amortised), 5-item limitation list (request-phase only, no shared state, no streaming, one ABI, build-tag required), 7-row threat note (memory escape, CPU exhaustion, SSRF, KV DoS, upload, info leak, ABI breakage), `FuzzPluginInvoke` and `FuzzHostAllowed` in `internal/plugins/fuzz_test.go`. Evidence bundle closes remaining gaps ①②③⑥⑦⑧. Added to soak-tracking table. Later completed in the 2026-07-12 Linux smoke/soak evidence pass. | [plugins.md](plugins.md), [status.md](status.md) |
| 2026-07-03 | 1.28 | **Beta → GA — soak pending:** Y2-05 Service discovery and Y2-06 WAF reach GA — soak pending. Evidence: provider matrices, balancer benchmarks, threat notes. | [service-discovery.md](service-discovery.md), [waf.md](waf.md), [status.md](status.md) |
| 2026-07-03 | 1.28 | **Beta → GA — soak pending:** Y1-05 Active health checks reaches GA — soak pending. Evidence: probe conformance matrix, threshold/limitation docs, balancer benchmarks. | [health.md](health.md), [status.md](status.md) |
| 2026-06-30 | 1.27 | **Console continuous panels status correction:** the Console v2 Y2-09 remaining-work note is updated to show that live log tail, the WASM plugin manager, the gRPC route designer, and the `.wasm` upload incremental feature are all shipped. The roadmap `Not yet shipped` wording is corrected from "none" to an explicit panel table so the source of truth does not drift. | [status.md](status.md), [roadmap/README.md](roadmap/README.md) |
| 2026-06-29 | 1.26 | **gRPC transcoding upstream pools + plugin fetch truncation + re-audit residuals:** upstream pool support for `grpc_transcode` targets; plugin fetch response truncation guard; documentation and validation fixes from external audit round. | [status.md](status.md) |
| 2026-07-17 | 1.33 | **Round 5 reload-transaction remediation completed.** `ReloadPlan` transaction is GA; `lifecycle.Registry` is the single source of truth for restart-required/new-listener-only classification; diff is registry-driven; listener activation is gated after handler publication; generation-scoped pool snapshots isolate in-flight requests from newer/removed backends; `docs/config-lifecycle.yaml` is validated against the Go registry by `docs-check.py`; reload semantics rewritten to match the implemented transaction. | [reload-semantics.md](reload-semantics.md), [internal/lifecycle/lifecycle.go](../internal/lifecycle/lifecycle.go), [internal/server/reload_plan.go](../internal/server/reload_plan.go) |
| 2026-07-05 | 1.30 | **Phase 2A soak completed + mass promotion to GA.** Consolidated 10-feature 8h burn-in finished (2.12M req, 0% err, 100% success) → mass-closes soak for TLS, mTLS, and OTel tracing in status + ga-push. All promoted rows now ✅. | [soak-evidence.md](soak-evidence.md), [status.md](status.md), [ga-push.md](ga-push.md) |
| 2026-07-07 | 1.31 | **gRPC soak completed + promotion to GA.** Isolated 1h soak for transcoding (14.2M req, 0.000007% err) and passthrough (6.8M req, 0.0002% err) on Windows/amd64. Fixed `scripts/grpc-load.go` connection-pooling + body-drain to eliminate Windows ephemeral-port exhaustion on the test client (not a server bug). Both features promoted from GA — soak pending → GA. | [soak-evidence.md](soak-evidence.md), [status.md](status.md) |
| 2026-07-11 | 1.32 | **L4 stream proxy soak completed + promotion to GA.** Isolated 8h Linux soak (`TestSoakUDPChurn`) completed with 54,892,354 sends and 0 errors; goroutine/heap growth stayed bounded. Evidence logged in the soak log and status table. | [soak-evidence.md](soak-evidence.md), [status.md](status.md), [stream.md](stream.md) |
| 2026-07-12 | 1.32 | **WASM plugin soak completed + promotion to GA.** Isolated Linux smoke and 8h soak completed with 286/33,428 successful requests and 0 errors; plugin execution remained healthy throughout. | [soak-evidence.md](soak-evidence.md), [status.md](status.md), [plugins.md](plugins.md) |
| 2026-07-13 | 1.32 | **HTTP/3 soak completed + promotion to GA.** Isolated 8h Linux soak completed with 55,302,486 successful requests and 0 failures over QUIC/TLS on `:8443`. | [soak-evidence.md](soak-evidence.md), [status.md](status.md), [http3.md](http3.md), [ga-push.md](ga-push.md) |


## Runtime-dynamics programme closure (2026-09-14)

The bounded hot-reload programme is complete at the lifecycle-design level. The
final generated inventory is 302 leaves: **256 hot reload, 32 restart required,
7 new-listener-only, 4 ignored/deprecated, 3 validation-rejected/reserved**.
This is an intentional architecture inventory, not a score: structural listener,
resource-identity and security-tightening changes retain explicit restart/defer
boundaries. Future hot-reload work requires a new operational value signal or
reusable architectural leverage; it is not an automatic continuation toward
100%.
