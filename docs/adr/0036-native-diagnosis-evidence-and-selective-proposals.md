# ADR 0036 — Native diagnosis evidence and selective proposals

- **Status:** Accepted retrospectively for the merged native design. Evidence and qualification remain scoped to supported questions and recipes.
- **Date:** 2026-12-30
- **Deciders:** Jul.IA maintainers
- **Applies to:** `jul diagnose`, native `jul.diagnosis.v1` findings, `jul propose`, Admin API and Console review and native handoff
- **Source:** [#809](https://github.com/victornife/jul/pull/809), [#811](https://github.com/victornife/jul/pull/811), [#833](https://github.com/victornife/jul/pull/833), [#838](https://github.com/victornife/jul/pull/838), [#841](https://github.com/victornife/jul/pull/841), [#842](https://github.com/victornife/jul/pull/842), [#843](https://github.com/victornife/jul/pull/843), [#847](https://github.com/victornife/jul/pull/847)

## Context

Configuration on disk can differ from serving configuration. The route that
the serving matcher selects, the attempt made to one backend, the final
response to a client and the intended change can all disagree. None substitutes
for another. Useful diagnosis has to explain the scope and quality of each
fact and remain available to operators using Jul without a model.

## Decision

### Native evidence and one finding contract

- Jul owns the evidence reads, authorization, simulation, conclusion and
  next check. Use the same versioned finding contract through CLI, Admin API
  and Console. These clients can present the evidence for their surface.
  They do not reconstruct the diagnosis with their own matcher or classifier.
- Keep installed state, simulation, observed outcomes and operator intent
  distinct. A serving-route simulation uses the installed snapshot.
  Evaluation against an editable source identifies that source independently.
  Per-request observations must correlate to the requested scope and
  serving target. Evidence sampled for a route or listener may explain that
  population, but does not prove which attempt or request caused it.
- Pin evidence to the native scope and applicable boot, serving version,
  generation or activation. Keep reads, time windows, evidence output and
  permissions bounded by the subsystem owner. Require the caller's current
  permission for the chosen question and evidence. Treat missing, ambiguous,
  stale, denied or unattributed evidence as such. Avoid promoting a
  successful retry, a matching simulation, a missing sample or a recent
  aggregate into an observation it cannot establish.
- Verify changes and recovery from the applicable native receipt or source
  and serving evidence, plus the independent observations required by the
  question. Persisted configuration, terminal publication and externally
  observable recovery are separate claims. A fresh request or exchange
  belongs to the operator or another authorized observer. Diagnose reads
  existing evidence and sends no application traffic, applies no change and
  calls no provider. Share with Ask Jul and MCP through their approved
  categorical projections when the selected scope supports that handoff.

### Selective, evidence-bound proposal review

- Retain the original S1 exact-route removal as the fixed fixture contract
  in ADR 0019. Its review and export are read-only. Later selective
  recipes extend the same endpoint to an exact route target, HTTP health
  path, route rate limit, backend TLS server name, gRPC unary mapping, and
  a pinned prior WASM plugin revision. Only the registered recipe can derive
  the edit. Each review requires decisive evidence and a bounded,
  owner-confirmed intent. The owner reference records the operator's
  confirmation and does not attest to it independently. The WASM recipe sets
  the path to the selected staged asset and restores the digest pin from
  qualifying History. Jul checks the staged bytes and ABI and requires one
  stable consumer. Routes, consumers and the full native assessment must
  fit the recipe's disclosure and preservation rules. Changes outside the
  authorized scope are refused.
- The CLI's `waf_evaluation` option uses a separate read-only handoff.
  It exports context tied to an exact retained event and compiled policy
  for native evaluation against operator-supplied local fixtures. It carries
  no original request data and derives no policy change. The local evaluator
  and later policy review retain their own authority.
- Review presents the edit, supporting evidence, expiry and native
  assessment without handing back executable operations or candidate TOML.
  A selective review is tied to its principal, evidence, serving target,
  authority and source version. Retained review state is bounded to 128
  entries and each expires within one minute or at evidence expiry, whichever
  comes first. Export revalidates the finding, intent and reviewed native
  assessment and respects the same freshness and permission fence. Refuse
  a stale review with a conflict and require a fresh diagnosis and review.
- Export returns only the recipe's defined handoff. The route target returns
  a non-executable intent for native sharing review. Other supported recipes
  can export their specified typed patch. Follow the
  [API handoff](../admin-api.md#selective-recipes) and the
  [WASM revision contract](../plugins.md#review-a-known-wasm-revision)
  for per-recipe preview and apply bindings.
  Native authority, explicit apply permission, base version and applicable
  sharing acknowledgement and retirement rules still govern publication.
  File-owned authority continues to own its source locally. Verification
  and recovery follow native workflows under their own permissions.

### Alternatives considered

| Alternative | Disposition |
| --- | --- |
| Have the model inspect logs or choose the conclusion | Keep the conclusion in the reproducible native path, available with no provider and under the evidence owner's permissions. |
| Diagnose from route simulation or logs alone | Keep the sources distinct, correlate when supported, and return indeterminate states when the evidence cannot prove the answer. |
| Allow general patch generation or execute a reviewed finding directly | Use bounded, typed recipes and independent native apply. Fresh evidence constrains a proposal and does not confer mutation authority. |
| Make a separate investigation pipeline per surface | Keep native evidence ownership and the same finding across clients to preserve provenance and permission parity. |

## Consequences

- A useful answer can be explicitly incomplete. New questions need an
  evidence owner, provenance, permission and bounded reads. New corrective
  recipes need a qualified narrow edit, revalidation, verification and
  recovery. Feature-family labels never imply universal diagnostic coverage
  or general remediation.
- The [design spec](../specs/ask-jul-diagnose.md), [coverage matrix](../ask-jul-coverage.md)
  and [qualification ledger](../reviews/2026-12-13-797-release1-ledger.md)
  track the scope and limits of each journey. Coverage beyond that evidence,
  broader end-to-end release qualification and additional selective recipes
  remain separate decisions. The original S1 fixture and later native
  journeys retain their own evidence levels.

## Related

- [Admin API](../admin-api.md#post-apiv1diagnoseproposal), [Diagnose operator guide](../ask-jul.md#diagnose-a-request) and [WAF operator guide](../waf.md)
- [ADR 0014](0014-operability-surfaces.md), [ADR 0015](0015-managed-apply-terminal-ledger.md), [ADR 0019](0019-configuration-authority-generated-contracts-and-resource-identity.md)
- [ADR 0025](0025-effective-version-confidentiality.md) and [ADR 0026](0026-application-sharing-contract.md)
- [ADR 0035](0035-ask-jul-release-bound-help-and-provider-consent.md) and [ADR 0037](0037-mcp-read-only-operator-boundary.md)
