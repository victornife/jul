# ADR 0037 — Jul MCP read-only operator boundary

- **Status:** Accepted retrospectively for the opt-in source-build architecture.
- **Date:** 2026-12-30
- **Deciders:** Jul.IA maintainers
- **Applies to:** `jul mcp` docs-only and connected stdio, hosted Streamable HTTP, authorization, disclosure and diagnostic projections
- **Source:** [#821](https://github.com/victornife/jul/pull/821), [#823](https://github.com/victornife/jul/pull/823), [#824](https://github.com/victornife/jul/pull/824)

## Context

IDE hosts can retrieve Jul documentation offline or read bounded operational
context from one Jul target. Running an external MCP host against a deployed
gateway introduces its own authorization and disclosure boundary. Hosting
the catalog for a team adds remote network ingress and identity mapping.
A read-only interface still exposes data that the host can forward to a model.

## Decision

### Keep three explicitly selected modes

| Mode | Authority and data |
| --- | --- |
| Docs-only stdio | Only the local build and its embedded, capability-gated documentation. It rejects connection options and opens no profile, credential file or Jul connection. |
| Connected stdio | Bind one Jul admin target at startup through the native CLI profile or endpoint. Native Admin authentication and authorization govern live reads. Local documentation and local build identity stay distinct from the target's capabilities. |
| Hosted Streamable HTTP | Enable a dedicated HTTPS listener explicitly. Its catalog reads the hosting Jul's native projections and stays separate from the proxy and Admin listeners. Deployment configuration separately opts in to Diagnose. |

MCP requires the independent `mcp` build tag and is absent from the published
v2.5.0 archives. The catalog can share release-curated documentation and the
native finding projection with Ask Jul. It needs no Ask Jul provider or
runtime. No tool writes, stages, reloads or proposes deployment changes.
Prompts describe a tool invocation and do not execute it.

### Enforce both hosted authorization layers

- Validate the resource-bound OAuth access token for every protocol request.
  Map the authenticated issuer's exact subject to a configured native RBAC
  role. The issuer does not assign a Jul role. `mcp:read` admits protocol
  access, and each live operation needs the intersection of its native
  permissions and token scopes. Discoverability uses native role eligibility.
  A missing token scope yields a scope challenge before returning live data.
- Evaluate the native operation with the caller's own binding and verify the
  relevant policy generation again before returning diagnostic evidence.
  Do not forward the inbound bearer as an Admin credential or execute
  reads through a shared administrator identity.
- Use TLS, check the exact configured resource authority and any supplied
  origin, and keep the HTTP transport stateless with bounded requests,
  replies, concurrency and deadlines. Record a bounded operation category
  and result for the derived principal without the token or request body.

### Control diagnostic disclosure

- Live status and capability tools return defined read projections.
  Diagnosis is separately enabled in connected stdio or hosted mode and
  limited to route and cache questions. Status and evidence access follow
  the native permissions. Route evidence requires `observability:read`.
  Cache evidence requires `cache:inspect` and can use access-log evidence
  only with the additional permission.
- The host receives the allowed finding schema, code, conclusion, freshness
  and bounded categorical evidence. Raw findings, request details,
  credentials and serving identifiers are kept out of the result. A stale,
  unverifiable or unauthorized finding yields a bounded error. The host
  already sees the arguments it supplies, including route selectors
  and request identifiers, and can forward results under its own policy.
  Enabling a live tool is an explicit host trust decision. Ask Jul's
  per-send confirmation applies only to its own provider connection.

### Alternatives considered

| Alternative | Disposition |
| --- | --- |
| Make every MCP client connect to Admin | Preserve offline use and keep docs-only operation free of credentials and deployment context. |
| Put the hosted endpoint on Admin or share an administrator credential | Use dedicated ingress and native per-caller authorization, so an MCP client does not inherit Admin transport or mutation authority. |
| Mirror the entire Admin API or all Diagnose questions | Keep a bounded, read-only catalog with an explicit data review for each additional live capability. |

## Consequences

- A team deployment now owns an additional listener, issuer configuration
  and native role mapping. Stateless requests and explicit peer trust make
  that exposure reviewable. The hosted OAuth surface is an opt-in choice.
- Future tools and question families require a separate decision about native
  permissions, allowed data leaving Jul and current-evidence checks. A new
  native diagnostic does not automatically add an MCP tool. Broader IDE
  interoperability and hosted operating envelopes must be established
  separately from the supported protocol negotiation and fixtures.
- Keep the operator guide as the authority for setup and concrete transport
  bounds. Use the full native Diagnose surfaces when an operator needs
  evidence beyond the external host's permitted projection.

## Related

- [Jul MCP interface](../mcp.md), [release build profiles](../release.md#variants)
- [ADR 0010](0010-console-rbac.md) and [ADR 0022](0022-admin-console-oidc.md) for native roles and the separate Console identity model
- [ADR 0035](0035-ask-jul-release-bound-help-and-provider-consent.md) and [ADR 0036](0036-native-diagnosis-evidence-and-selective-proposals.md)
