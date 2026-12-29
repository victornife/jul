# Jul.IA — Roadmap

> Version 2.31 · Updated 2026-12-29
>
> This roadmap owns the **durable portfolio sequence**. It deliberately does
> not duplicate volatile READY/NEXT/blocked issue state. The current issue-level
> execution tracker is [#62](https://github.com/victornife/jul/issues/62), while
> feature maturity and delivery live in [status.md](../status.md).

Jul.IA's standalone single-node edge and protocol gateway is the foundation of
our [public vision](../vision/README.md): making software easier to publish,
protect and share on infrastructure users choose. The
[sharing programme #579](https://github.com/victornife/jul/issues/579) maps that
ambition to bounded operational work and separately gated future designs.
Correctness and security may interrupt any later investment. Distributed
control planes and category expansion remain separate decisions rather than
implicit completion requirements.

## Sources of truth

| Question | Authority |
| --- | --- |
| What does the binary do? | Runtime code, tests, and generated configuration/lifecycle contracts |
| What is GA, Beta, merged, candidate, released, or soaked? | [Feature status](../status.md) and [`feature-status.yaml`](../feature-status.yaml) |
| What is being worked on now? | [Programme tracker #62](https://github.com/victornife/jul/issues/62) |
| What is the durable order of investment? | This roadmap |
| How does the sharing vision connect to user outcomes? | [Public vision](../vision/README.md) and [sharing programme #579](https://github.com/victornife/jul/issues/579) |
| Which dated audit is current or superseded? | [Audit register](../audit-register.md) |

## Portfolio lanes

| Lane | Objective | Decision rule |
| --- | --- | --- |
| **Correctness and security** | Correct unsafe, misleading, protocol-invalid, or lifecycle-invalid behavior | May pre-empt every other lane |
| **Core Gateway Completeness** | Close material gaps inside the standalone gateway boundary | Architecture and product integrity, not feature-count parity |
| **Operational enhancement** | Improve long-running operation and recovery | Value and leverage must justify permanent complexity |
| **Migration and diagnostics** | Make adoption, evidence and support safer | No compatibility percentage, silent approximation, phone-home, or unsafe replay |
| **Technical experiment** | Test one bounded category hypothesis | Explicit entry gate, time box, and promote/freeze/extract/remove/defer decision |
| **Vision horizon** | Preserve possible distributed or category-expansion futures | Requires a separate activation decision |

## Current execution sequence

Stable v2.2.0 is published. The selected remediation, release and seven
deployment journeys are complete; their evidence retains its original source
and environment limits. Documentation certification
[#515](https://github.com/victornife/jul/issues/515) and Console confidence
[#517](https://github.com/victornife/jul/issues/517) are complete. The D11 closure
records maintainer-authorised AI review and acceptance, without claiming an
independent human review. The three independently certified routing, resilience
and auxiliary-egress contracts completed their
post-GA stability obligation under the
[source-bound #590 review](../reviews/2026-10-14-ga-soak-590-results.md).

The sharing programme proceeds from an application-facing contract to verified
standalone, private-network and restricted-browser compositions, then recovery,
portability, [two verified application recipes](https://github.com/victornife/jul/issues/613)
and independent first-use evidence before guided operation. The reference
compositions must demonstrate a public portal and restricted dashboard on one
instance, with bounded resource measurements. The recipes connect our
[published examples](../examples/README.md) to reproducible dashboard and media
outcomes; the illustrations themselves do not certify integrations. Value
comparisons include actual operating effort, equivalent capabilities and dated
cost assumptions. Provider-backed audience management and group-to-group
research keep their own design and activation gates. Exact issue selection,
impact, effort, rationale, dependencies and blockers remain in
[#62](https://github.com/victornife/jul/issues/62) and its linked children.

#434 is completed and merged via
[PR #635](https://github.com/victornife/jul/pull/635) for the bounded TCP ALPN
extension. It shipped in v2.3.1 with a [separate Alpha contract](../stream-alpn.md) that does not
include HTTP/3/QUIC or automatic NGINX map
equivalence. #456 and other unactivated gateway candidates remain deferred. The
programme does not make AI Gateway, fleet operation or another category an
automatic next phase. Completed #502's same-path log-rotation correction is
included in v2.2.0. Completed #515/#516/#517/#590 each retain their own bounded
evidence; none certifies every application, host or provider path.

## Ask Jul: baseline before optional documentation help

The [#787 baseline and design](../reviews/2026-12-10-787-first-proxy-baseline.md)
under [#786](https://github.com/victornife/jul/issues/786) pins the published
v2.4.0 first-proxy journey, a disposable route-mismatch fixture and a
predeclared comparison protocol. The technical rehearsal is not independent
operator evidence; that evidence remains pending. The
[Release 1 recommendation](../specs/ask-jul-release1.md) is optional,
release-aware documentation help shared by CLI and Console, with no deployment
context export, diagnosis, Watch or execution in this tranche.

The opt-in CLI and Console implementation and bounded native Diagnose
scenarios have merged. The [coverage matrix](../ask-jul-coverage.md)
records the exact scenarios; the
[qualification ledger](../reviews/2026-12-13-797-release1-ledger.md)
separates source evidence from published packages, real-provider answer
quality, and independent operator benefit. Release 1 is not yet qualified.
Watch and the managed-apply pilot retain their separate #62/#113 gates.
Ordinary help, routing and direct configuration workflows remain
provider-independent; this does not activate the separate AI Gateway #162.

## External administrator identity

The maintainer explicitly activated #441 as a bounded operational enhancement:
one-provider Console OIDC with existing RBAC, local-token coexistence, bounded
sessions and truthful provider evidence. [ADR 0022](../adr/0022-admin-console-oidc.md)
and the [guide](../admin-oidc.md) define this Beta tranche, released in v2.3.1. It is
separate from application audiences/invitations (#579/#588), SAML/SCIM and
identity governance; those horizons are not implicitly activated. It does not
inherit the Console's GA/soak record or change published v2.2.0 packages.

## Large-object and range-aware caching

The large-object caching tranche (#525 Part 1 cold-miss fill locking, #525
Part 2 disk-streamed large-object capture under [ADR 0023](../adr/0023-large-object-disk-streamed-cache.md),
and #442 opt-in Option A range-aware caching under [ADR 0024](../adr/0024-range-aware-cache-option-a.md))
shipped as a bounded Beta capability in v2.3.1 (`CACHE-LARGE-RANGE` in
[feature status](../status.md)). It stores only complete cacheable
representations, never caches `206` fragments, and does not inherit the
historical `core-cache` GA/soak record or alter published v2.2.0 packages.

## Active operating roadmap

| Stage | Durable focus | Current snapshot |
| --- | --- | --- |
| **0 — Programme and product truth** | One tracker, audit disposition, operating model and product boundary | Complete; #62 owns current execution and this roadmap owns durable sequence |
| **1 — Correctness foundation** | Strict config, protocol/security corrections, cache recertification and quality gates | Complete for the selected tranche; new defects still interrupt later stages |
| **2 — Lifecycle and structured configuration** | Closed-world lifecycle authority, transactional apply/stage/rollback, typed workflows | Complete |
| **3 — Trust boundaries** | Canonical client identity and consistent backend TLS/mTLS identity | Complete; GA with stable v2.0.0 (#409) |
| **4 — Routing and response policy** | Method/header/query predicates, response headers, CORS and typed operation surfaces | The bounded CGC-ROUTE contract is independently GA/soaked under #527/#590 on full v2.2.0 source; the original collector failure and authorised supplement remain in its review |
| **5 — Generic resilience** | Admission, queue/connection bounds, retry budget/deadline/backoff, circuit state and bounded operations evidence | The bounded CGC-RES contract is independently GA/soaked under #527/#590 on full v2.2.0 source. Application-outcome classification #406 shipped in v2.4.0 as a separate default-off Beta capability; ejection #522 remains deferred |
| **6 — Configuration authority and automation** | Managed/file-owned authority, generated contracts, supported external API, thin remote CLI | #150/#151 closed; authority, versioned external API and remote CLI published in v2.0.0 as separately tracked Beta capabilities |
| **7 — Selected runtime dynamics** | Value-ranked runtime changes and truthful restart boundaries | Bounded tranche complete (#88); selected changes published as Beta. Further hot reload requires an explicit value trigger |
| **8 — Migration and diagnostics** | NGINX assessment, evidence, support bundle and `jul doctor` | Base assessment/diagnostics published in v2.0.0 as Beta. #426/#365/#366/#367, the #368 migration-impact rule, #422 and Wave 6 shipped in v2.1.0. Optional full corpus remains #456 CANDIDATE/LATER. #434 is no-go for this release. [#480](https://github.com/victornife/jul/issues/480) records exact-SHA certification. |
| **9 — One bounded experiment** | AI Gateway or another explicitly approved category | #162 remains deferred under #113; no experiment activated by the v2.0.0 release |
| **10 — Integrated closure** | Exact-SHA verification, protocol/failure matrix, lean/full gates, E2E, soak and release evidence | Stable v2.2.0 published from frozen b12e0511; release/package verification and bounded GA decisions recorded under #514/#527. Deployment #516, documentation #515, Console confidence #517 and post-GA #590 are completed with separate review/source/environment limits; historical v2.1.0 and v2.0.0 evidence retain their source identities |

For exact issue state, child decomposition, active pull requests and sequencing,
read #62. This table changes only when the durable portfolio boundary or stage
outcome changes.

## Current programme boundary

### Complete foundations

- The selected cache correction and recertification programme is complete; the
  response cache retains GA.
- Closed-world lifecycle classification and generated lifecycle mirrors are
  complete.
- Structured configuration Phase 5 is complete.
- ADRs 0016–0019 define trust, resilience, routing/response policy, authority,
  generated contracts and resource identity.
- Canonical inbound identity, backend trust, routing/response policy,
  configuration authority and generated configuration contracts are implemented
  on `main`.

### Current follow-through

- Published additions with Beta maturity keep their own entries in
  [feature status](../status.md), separate from older GA rows. Stable publication
  changes delivery, not maturity or unmet GA criteria.
- #527 independently certified the bounded routing, resilience and
  auxiliary-egress contracts for v2.2.0 as GA — soak pending at publication.
  Their criterion-5 gate subsequently completed under the
  [eight-hour #590 review](../reviews/2026-10-14-ga-soak-590-results.md);
  no other feature inherits that evidence.
- The versioned external Admin API and remote CLI are published Beta surfaces;
  Console-only routes remain outside the external contract unless explicitly
  classified and generated into OpenAPI.
- #426/#365/#366/#367 completed bounded NGINX translations and focused
  migration E2E on post-v2.0.0 `main`. #368 embedded the permanent migration-impact
  review rule into development guidance; the optional public/full corpus is
  #456 CANDIDATE/LATER. None of this retroactively changes the tagged importer.
- #422 completed focused host-fault runs and retained metrics evidence, finding
  and fixing four defects. This does not retroactively change the v2.0.0 gate.
- Wave 6 completed #437 Jul-owned storage headroom, #440 serving WAF policy
  visibility and #445 guidance toward existing diagnostic tools. Those Beta
  rows shipped in v2.1.0 and do not change the v2.0.0 tag or
  become GA by shipping.
- **#434 decision (2026-09-29): no-go.** No concrete SNI+ALPN routing workload
  and no Phase-0 parser/fuzz/benchmark evidence were produced. The candidate
  stayed CANDIDATE/LATER for that release. The later maintainer-selected #434
  TCP tranche passed Phase-0 and merged via #635 with separate delivery evidence;
  it does not change this historical release decision. Live sequencing
  remains in #62, not in this table.

## Published stable checkpoint

Stable [v2.5.0](https://github.com/victornife/jul/releases/tag/v2.5.0) was published 2026-12-29
from `67b7b46164f73e4500e9f0762ba0e0116a4041d2`. The [release and native verification
record](../release.md#v250-release-verification) covers the twelve lean/full
packages. Named pacing pools and browser-agent traffic policies ship at Beta.

### Historical published checkpoints

Stable [`v2.4.0`](https://github.com/victornife/jul/releases/tag/v2.4.0)
was published 2026-12-03 from `5cae0fddf9fafdb3797ffd7987d01faf7e490352`.
Its [native package verification](../release.md#published-v240-verification)
records twelve archives, six native platform jobs and startup, upgrade and rollback checks.

Stable [`v2.2.0`](https://github.com/victornife/jul/releases/tag/v2.2.0)
was published 2026-10-11 at
`b12e051139f652b400cff37d9f063f5637a7d550`. The
[release and native package verification](../release.md#published-v220-verification)
record twelve archives, signed attestations, six native hosts and bounded
startup/upgrade/rollback evidence. The post-tag
[#516 deployment journeys](https://github.com/victornife/jul/issues/516) are
separate controlled-lab evidence and did not alter those packages.

Stable [`v2.1.0`](https://github.com/victornife/jul/releases/tag/v2.1.0)
was published 2026-09-30 at `0951090a6fb7703769a15b4749be9664a9842c98`.
[Release closure #480](https://github.com/victornife/jul/issues/480) and
[release verification](../release.md#published-v210-verification) record its
final-source gates, runtime impact review, twelve archives and execution limits.
This web-documentation update is post-tag; it is not inside those archives.

Stable [`v2.0.0`](https://github.com/victornife/jul/releases/tag/v2.0.0)
was published 2026-09-21 at
`d56f5ceaf7ddb8a3875cbe6e27c9540db4130f75`, after the #420 WASM fix
and #421 post-fix soak. Exact release evidence is recorded in
[#425](https://github.com/victornife/jul/issues/425).

`v2.0.0-rc.1` remains an immutable historical prerelease at
`c9ab3a05af6a6088b2721de0a87995ce37d468cf`;
its [candidate evidence](../release-candidates/v2.0.0-rc.1.md) and the older
[`v1.32.1-rc.1` record](../release-candidates/v1.32.1-rc.1.md) are historical
checkpoints. Unreleased changes on `main` require a separate future release.

## Core Gateway Completeness boundary

The standalone product includes:

- HTTP/1.1, HTTP/2/h2c, HTTP/3, TLS/mTLS, gRPC and optional L4 proxying;
- deterministic request routing and bounded response policy;
- trusted client identity and backend peer identity;
- balancing, health, discovery and generic resilience;
- security policy, secrets and auxiliary egress controls;
- strict configuration, lifecycle, apply, stage, rollback and history;
- generated configuration contracts and supported automation surfaces;
- observability, diagnostics and operational recovery;
- explicit NGINX migration assessment;
- bounded WASM extensibility and supported release profiles.

The following remain outside the core boundary unless a later ADR changes it:
production fleet control plane, Kubernetes Gateway API controller, distributed
cache/rate limiting, hosted cloud, service mesh, GSLB/CDN, GraphQL composition,
AI Gateway, and full parity with NGINX/Envoy/Kong/Caddy/Traefik.

## Selected runtime dynamics

The bounded value-ranked tranche is complete (#88). Certificate material,
selected admin/logging/cache policy, Alt-Svc advertisement and other selected
transitions use the existing transactional preparation/publication and resource
lifetime models. The corresponding additive status row remains Beta.

Many structural fields deliberately remain restart-required. A complete and
truthful `stage_restart` path is acceptable; further hot-reload work requires
measured operator value or reusable architectural leverage.

## Migration and diagnostics

The migration lane is evidence-oriented:

- deterministic per-directive assessment rather than a compatibility score;
- source provenance and bounded root-confined include traversal;
- a bounded reviewed corpus with selected-dimension comparison; an optional
  public-derived full tier remains #456 CANDIDATE/LATER and requires explicit provenance and admission review;
- no automatic production cutover or unsafe traffic replay;
- support bundles and diagnostics that are explicit, bounded and secret-safe;
- no phone-home or automatic upload.

## Experiment governance

At most one major category-expansion experiment is active. It must declare its
hypothesis, prerequisites, dependency/binary budget, test strategy, time box and
exit decision. Generic trust, resilience, streaming ownership, secrets and
observability must be reused rather than duplicated inside the experiment.

## Completion evidence

The stable v2.0.0 closure recorded an exact SHA, cross-platform lean/full
artifacts, CI and release gates, the post-#420 soak and residual risk in #425.
#422 is now complete with focused real-host fault evidence. The v2.0.0
evidence is specific to that tagged release; all post-release work requires
its own exact-SHA verification and publication decision before a later release.

Future selected work must preserve consistent maturity/delivery records,
protocol and failure-boundary evidence, race/leak and privacy review, and
release notes appropriate to its scope.

## Historical relationship

Earlier phase-by-phase roadmaps, audit findings and delivery notes remain in Git
history, issue comments, the changelog and dated audit records. They are
historical evidence, not a second active roadmap. When current issue-level state
changes, update #62; update this document only when the durable portfolio or a
stage outcome changes.
