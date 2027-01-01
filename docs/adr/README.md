# Architecture Decision Records

Durable architectural and product decisions for Jul.IA. Each record states the context that forced a
decision, the decision itself with its rejected alternatives, and the consequences accepted alongside
it. ADRs are amended rather than rewritten; superseded reasoning stays visible.

## Conventions

- Filename: `NNNN-kebab-case-title.md`, four digits, numbers unique and contiguous.
- The `# ADR NNNN — Title` heading must match the filename number.
- Every ADR appears in the index below. `scripts/docs-check.py` enforces all four rules.
- A number is a stable identifier, not a timestamp: chronology lives in the `Date:` header. A record is
  never renumbered to restore date ordering.
- Standard sections: metadata block (`Status`, `Date`, `Deciders`, `Applies to`, `Source`), then
  `## Context`, `## Decision`, `## Consequences`, `## Related`.

## Index

| ADR | Title | Status | Date |
| --- | --- | --- | --- |
| [0001](0001-language-strategy.md) | Implementation language strategy (Go-first, native code at the edges) | Accepted | 2026-06-21 |
| [0002](0002-protocol-adaptation.md) | Protocol adaptation strategy (explicit adapters, not universal conversion) | Accepted | 2026-06-21 |
| [0003](0003-maturity-and-ga.md) | Maturity model, GA bar, and evidence gates | Accepted — amended by 0005 and 0013 | 2026-06-21 |
| [0004](0004-console-ui-invariants.md) | Console-first / UI invariants (operable by design) | Accepted — amended by 0014 | 2026-06-21 |
| [0005](0005-soak-post-ga-gate.md) | Soak test reclassified to a post-GA stability gate | Accepted | 2026-06-21 |
| [0006](0006-console-v2-stack.md) | Console v2: build-time SPA substrate, single binary preserved | Accepted | 2026-06-23 |
| [0007](0007-composition-root-monolith.md) | Composition-root monolith (`cmd/jul/main.go`) | Accepted — delivered | 2026-06-30 |
| [0008](0008-gofast-x-tools-technical-debt.md) | `gofast` / `x/tools` dependency pin (technical debt) | Resolved (vendored gofast) | 2026-06-30 |
| [0009](0009-two-tier-editing.md) | Two-tier editing for complex route types (Quick vs. Designer) | Accepted | 2026-06-30 |
| [0010](0010-console-rbac.md) | Console RBAC: local principals, roles, and scoped tokens | Accepted — delivered | 2026-07-08 |
| [0011](0011-reload-plan.md) | ReloadPlan: a single, side-effect-free reload transaction | Accepted — delivered | 2026-07-16 |
| [0012](0012-oss-open-core-boundary.md) | OSS / open-core boundary | Accepted | 2026-07-20 |
| [0013](0013-project-operating-model-and-completeness.md) | Project operating model, core completeness, and technical experiments | Accepted | 2026-08-03 |
| [0014](0014-operability-surfaces.md) | Appropriate operability surfaces for Console, API, CLI, and raw configuration | Accepted | 2026-08-03 |
| [0015](0015-managed-apply-terminal-ledger.md) | Managed-apply terminal ledger, exactly-once finalization, and audit-closure defaults | Accepted — amended by #226 | 2026-07-24 |
| [0016](0016-inbound-identity-and-backend-peer-trust.md) | Identity and trust boundaries | Accepted | 2026-08-12 |
| [0017](0017-upstream-resilience-and-overload-control.md) | Upstream resilience and overload control | Accepted | 2026-08-13 |
| [0018](0018-bounded-route-matching-and-response-policy.md) | Bounded route matching and response policy | Accepted | 2026-08-21 |
| [0019](0019-configuration-authority-generated-contracts-and-resource-identity.md) | Configuration authority, generated contracts, resource identity and remote automation | Accepted | 2026-08-24 |
| [0020](0020-wasm-abi-v2-response-phase.md) | `jul-abi/v2`: a bounded post-upstream response phase | Accepted | 2026-09-26 |
| [0021](0021-consistent-hash-affinity.md) | Deterministic consistent-hash affinity (`rendezvous_v1`) | Accepted | 2026-09-26 |
| [0022](0022-admin-console-oidc.md) | External Console OIDC through existing Jul RBAC | Accepted — Beta/unreleased | 2026-10-15 |
| [0023](0023-large-object-disk-streamed-cache.md) | Large-object disk-streamed cache and random-access body contract | Accepted — Beta/unreleased | 2026-10-15 |
| [0024](0024-range-aware-cache-option-a.md) | Range-aware response caching (Option A: complete-object fill and bounded slice serving) | Accepted — Beta/unreleased | 2026-10-15 |
| [0025](0025-effective-version-confidentiality.md) | Confidential effective configuration versions | Accepted — #644 / #647 | 2026-10-19 |
| [0026](0026-application-sharing-contract.md) | Application-sharing contract: derived view, declared intent and complete withdrawal | Accepted | 2026-10-18 |
| [0027](0027-scoped-cache-invalidation.md) | Scoped cache invalidation, trusted origin tags, and selector fences | Accepted — Beta/unreleased | 2026-10-25 |
| [0028](0028-bounded-cache-inspection.md) | Bounded cache inspection and observed decision evidence | Accepted — #622 merged/verified, Beta/unreleased | 2026-10-27 |
| [0029](0029-route-scoped-cache-policy-and-vary-guards.md) | Route-scoped cache policy, request-cookie bypass, and Vary transformation guards | Accepted — #623 / #672 | 2026-10-29 |
| [0030](0030-cache-purge-recovery-latency-and-cutover.md) | Durable incomplete-purge recovery, large-purge latency bounds, purge outcomes, and route/backend cutover | Accepted — Beta/unreleased (#667, #666, #668, #624) | 2026-10-30 |
| [0031](0031-waf-operations-posture-isolation-and-alerting.md) | WAF operations, trustworthy transaction outcomes, narrow tuning, posture review, isolation matrix, and external security alerting | Accepted — #629 and #628-B merged/verified, Beta/unreleased; #628-A open | 2026-11-02 |
| [0032](0032-aggregate-inspection-resource-governor.md) | Aggregate inspection resource governor | Accepted — [2026-11-19 reduced-scope closeout](0032-aggregate-inspection-resource-governor.md#2026-11-19-closeout-amendment--reduced-contract). Original A19/A20 deferred and full qualification incomplete | 2026-11-10 |
| [0033](0033-browser-agent-traffic-trust-and-routing.md) | Browser-agent traffic trust and routing | Accepted retrospectively — opt-in Beta, released in v2.5.0 | 2026-12-30 |
| [0034](0034-named-bandwidth-pools-and-reservation-lending.md) | Named bandwidth pools and reservation lending | Accepted retrospectively — Beta, released in v2.5.0 | 2026-12-30 |
| [0035](0035-ask-jul-release-bound-help-and-provider-consent.md) | Ask Jul release-bound help and provider consent | Accepted retrospectively — opt-in source build, qualification open | 2026-12-30 |
| [0036](0036-native-diagnosis-evidence-and-selective-proposals.md) | Native diagnosis evidence and selective proposals | Accepted retrospectively — scoped to supported questions and recipes | 2026-12-30 |
| [0037](0037-mcp-read-only-operator-boundary.md) | Jul MCP read-only operator boundary | Accepted retrospectively — opt-in source build | 2026-12-30 |
| [0038](0038-dynamic-http-upstream-fallback.md) | Dynamic HTTP upstream fallback | Proposed | 2027-01-01 |

## Reading order

- **What the product is and how work enters it:** [0013](0013-project-operating-model-and-completeness.md),
  [0003](0003-maturity-and-ga.md), [0012](0012-oss-open-core-boundary.md).
- **What operators get:** [0014](0014-operability-surfaces.md), [0004](0004-console-ui-invariants.md),
  [0009](0009-two-tier-editing.md), [0010](0010-console-rbac.md), [0006](0006-console-v2-stack.md),
  [0019](0019-configuration-authority-generated-contracts-and-resource-identity.md).
- **How the runtime behaves:** [0011](0011-reload-plan.md),
  [0015](0015-managed-apply-terminal-ledger.md), [0007](0007-composition-root-monolith.md),
  [0017](0017-upstream-resilience-and-overload-control.md),
  [0018](0018-bounded-route-matching-and-response-policy.md),
  [0020](0020-wasm-abi-v2-response-phase.md), [0021](0021-consistent-hash-affinity.md).
- **Security boundaries:** [0016](0016-inbound-identity-and-backend-peer-trust.md),
  [0017](0017-upstream-resilience-and-overload-control.md),
  [0018](0018-bounded-route-matching-and-response-policy.md),
  [0019](0019-configuration-authority-generated-contracts-and-resource-identity.md).
- **Traffic policy and resource sharing:** [0033](0033-browser-agent-traffic-trust-and-routing.md),
  [0034](0034-named-bandwidth-pools-and-reservation-lending.md).
- **Operator assistance and evidence:** [0035](0035-ask-jul-release-bound-help-and-provider-consent.md),
  [0036](0036-native-diagnosis-evidence-and-selective-proposals.md), [0037](0037-mcp-read-only-operator-boundary.md).
- **Sharing:** [0026](0026-application-sharing-contract.md).
- **Technology boundaries:** [0001](0001-language-strategy.md), [0002](0002-protocol-adaptation.md),
  [0008](0008-gofast-x-tools-technical-debt.md), [0005](0005-soak-post-ga-gate.md).

## Numbering history

ADR 0015 was originally numbered 0013 and shared that number with
[ADR 0013](0013-project-operating-model-and-completeness.md). It was renumbered on 2026-08-12 (#257).
Historical audit records under `docs/audit/old/` still cite the old number and are deliberately left
unmodified.
