# ADR 0035 — Ask Jul release-bound help and provider consent

- **Status:** Accepted retrospectively for the opt-in source-build architecture. Release 1 qualification and promotion remain open.
- **Date:** 2026-12-30
- **Deciders:** Jul.IA maintainers
- **Applies to:** `jul ask`, Console Ask Jul, embedded help, provider configuration, conversation and Diagnose handoff
- **Source:** [#787 design](../specs/ask-jul-release1.md), [#801](https://github.com/victornife/jul/pull/801), [#803](https://github.com/victornife/jul/pull/803), [#820](https://github.com/victornife/jul/pull/820)

## Context

Operators need help that matches the binary and feature set they are running.
Optional model-generated explanations add a decision about data disclosure
and impose failure, cost and credential ownership on an otherwise standalone
gateway. The original Release 1 design records the baseline, options and
approved outbound contract. This ADR records the implemented architectural
boundary and its later native Diagnose handoff.

## Decision

- Use deterministic retrieval over curated documentation embedded at build
  time. CLI and Console share retrieval, capability gating, result semantics
  and citations. Cited local guidance and ordinary native help work with the
  provider off. Unknown build or unsupported feature cases are explicit.
  Help cannot establish what a deployment is serving. Native tools own that
  evidence under [ADR 0036](0036-native-diagnosis-evidence-and-selective-proposals.md).
- Compile Ask Jul only with `askjul`. The CLI is available in an opted-in
  Lean build and the Ask Jul admin endpoints require both `askjul` and
  `console`. The v2.5.0 archives exclude this tag. Retain the single Jul
  executable and use one bounded, on-demand helper process for optional
  provider transport. The helper limits failure and credential lifetime
  and runs outside traffic serving and reload with the operating-system
  privileges of the Jul process.
- The CLI operator owns private local settings and credentials. The Console
  deployment administrator has exclusive control of the Console provider
  settings, destination and credentials. Console provider
  use requires a current authenticated principal with `ask:use`. Provider
  use is disabled until configured. Each send requires approval of the
  exact preview, including its destination and payload. The review is
  short-lived, bound to its principal and invalidated by changed inputs
  or authorization. Revocation blocks a later send and cancels in-flight
  work on a best-effort basis. The provider retains control of data it has
  already received. The helper receives only the data and credential needed
  for the request, with bounded I/O and guarded HTTPS.
- The [approved outbound contract](../specs/ask-jul-release1.md#approved-release-1-outbound-contract)
  covers the screened current question, bounded editable carry-forward,
  public build facts and selected embedded excerpts. The current handoff
  also allows the operator to attach a current native Diagnose result as
  schema, code, conclusion, freshness and a bounded collection of
  allowlisted categorical entries. Jul checks serving identity, freshness
  and authorization locally. The provider receives only the previewed
  projection on confirmation. Full findings, raw deployment data and
  serving identifiers stay local. The handoff can select local guidance
  while provider use is disabled.
- Use in-memory conversation context owned by the CLI session or browser
  tab. The operator can inspect or remove carried context and finding
  attachments before sending. Treat provider output as explanation.
  It cannot run commands, collect evidence, create a proposal, apply a
  change or prove recovery. Jul can withhold an answer that fails its
  output or citation checks and return to cited local guidance.

### Alternatives considered

| Alternative | Disposition |
| --- | --- |
| Read a shipped documentation directory or index the web for help | Select the curated embedded corpus for exact build and citation provenance and offline operation. |
| Put provider HTTP in the serving process, browser or separate service | Select the same-executable helper. Avoid sharing the main process failure path, exposing credentials to the browser or introducing a service dependency. |
| Send raw diagnostic context or automatically carry full conversation history | Retain a bounded, per-send reviewable allowlist. Preserve deployment facts for native operator workflows. |

## Consequences

- Corpus updates and capability gating remain maintenance obligations.
  A helper adds process-start, IPC and cross-platform cancellation cost.
  Screening free-text questions reduces accidental disclosure but cannot
  recognize every secret. Explicit consent and bounded data remain part of
  the trust boundary.
- Package tests and local guidance evidence establish an opt-in foundation.
  Real-provider output quality and latency, the independent operator trial,
  accessibility and outstanding packaged evidence or their explicit
  dispositions remain governed by [#797](https://github.com/victornife/jul/issues/797).
  The [qualification ledger](../reviews/2026-12-13-797-release1-ledger.md)
  and [#858 package checkpoint](https://github.com/victornife/jul/pull/858)
  hold the evidence. Acceptance of this design does not enable provider use
  in shipped archives or close those gates.
- An expansion of evidence disclosure, credential ownership or model
  authority needs an explicit decision before implementation. This record
  grants no authority to another client or tool to send deployment evidence.

## Related

- [Ask Jul operator guide](../ask-jul.md), [original design and alternatives](../specs/ask-jul-release1.md)
- [ADR 0010](0010-console-rbac.md) and [ADR 0014](0014-operability-surfaces.md)
- [ADR 0036](0036-native-diagnosis-evidence-and-selective-proposals.md) for native findings
- [ADR 0037](0037-mcp-read-only-operator-boundary.md) for the separate MCP host boundary
