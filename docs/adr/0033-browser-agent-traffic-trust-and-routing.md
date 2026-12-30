# ADR 0033 — Browser-agent traffic trust and routing

- **Status:** Accepted retrospectively. Opt-in Beta, released in v2.5.0.
- **Date:** 2026-12-30
- **Deciders:** Jul.IA maintainers
- **Applies to:** browser-agent route policies, signer and network sources, browser signals, class actions, cache isolation, Wasm v2
- **Source:** [#864](https://github.com/victornife/jul/issues/864), [#866](https://github.com/victornife/jul/pull/866), [v2.5.0 verification](../release.md#v250-release-verification)

## Context

Operators need to distinguish cooperating browser agents and test different
handling on selected routes without depending on an external CDN. The same
request may carry an authenticated application session, a recognized agent
signature, and weaker network or browser signals. Those observations answer
different questions. Applying a classification too early could replace the
normal route controls. Forwarding it without a trusted owner could transfer a
client assertion into an upstream policy decision.

## Decision

### Separate verification, collection and action

- A named policy attaches explicitly to a route. The verifier examines the
  original request after early admission and before plugins or rewrites can
  change signed components. The action point stays inside the original
  authentication, quotas, WAF and applicable Wasm controls. A class limit
  tightens the route's existing controls.
- A configured Web Bot Auth signer can establish `verified_agent` within the
  supported signature profile. The claim covers the authenticated components
  and configured signer. Human identity, application authorization, consent,
  replay protection and verification of the request body remain outside that
  claim. Attribution to a specific method, path or query requires those
  components to be covered. Use the existing identity model for canonical
  client attribution.
- Network membership, browser automation signals and decoy traversal are
  heuristic evidence. Corroboration can produce `bot` or `suspected_agent`.
  Unclassified traffic remains `unknown`, which includes ordinary browsers
  and unsigned agents. Evaluate classification and false positives on the
  intended routes before using heuristic classes for enforcement.
- Observation is the default policy mode. It evaluates class actions without
  applying their limits or steering. Passive observation leaves probes and
  decoys disabled. Enabling either is a separate choice that can modify
  eligible, bounded HTTPS HTML marked `no-store`, even in observe mode.
  Instrumentation adds local callbacks and short-lived host-only signal state.
  The probe reports booleans and leaves event contents and hardware identifiers
  out. Preserve this distinction in rollout reviews and operator wording.

### Own trust sources and published class values

- Local keys and prefixes work offline. Remote signer keys and network feeds
  refresh asynchronously through the configured egress boundary. Refresh
  checks DNS and dials an approved address, rejects redirects and stays off
  the request path. Failed refreshes can retain the last validated snapshot
  only until its freshness deadline. An unchanged source carries forward its
  original expiry across reload. A valid empty key set withdraws the keys.
  Review the restored trust list on rollback because an old config may restore
  old local keys.
- Enforce mode can expose the class through Wasm v2 and can explicitly
  forward `X-Jul-Client-Class` at the proxy boundary. Any configured agent
  policy reserves that header across routes, including unattached siblings.
  Jul strips client values and owns the forwarded value on attached routes.
  The receiving service may trust the header over authenticated,
  operator-controlled ingress. Check existing uses of the header before
  adopting the feature.
- When the origin varies output by class, it must send
  `Vary: X-Jul-Client-Class` so Jul refuses shared caching of that response.
  Personalized output needs `private` or `no-store`. Jul does not infer a
  representation split from an origin that omits its cache policy. With
  `reload_policy = "invalidate"`, a change to attached enforcement policy
  advances the cache route epoch. This is a cache cutover rule, independent
  of the origin's responsibility to mark representations.

### Constrain alternate dispatch

Alternate routing targets a named upstream on a dedicated exact HTTP proxy
route without rewrites. Once the attached route admits the request, Jul can
send a single eligible bodyless GET or HEAD to the alternate. It forwards the
original path with client credentials, inbound headers, forwarded client
identity and query stripped. The alternate receives no general fallback or
method expansion. Browser subresources stay on the primary route. The
alternate response is limited to selected representation headers and marked
`no-store`. Top-level browser documents are sandboxed, and clients lacking
Fetch Metadata receive inert text.

### Alternatives considered

| Alternative | Disposition |
| --- | --- |
| Make a CDN or agent vendor the authority for all classification | Keep local operation and explicit, operator-owned trust sources. A CDN can still supply an independently trusted ingress. |
| Treat network origin or browser signals as authenticated identity | Reserve signer verification for authenticated claims. Keep heuristic evidence usable for observation and separately configured traffic policy. |
| Rewrite the primary route or proxy the full request to a second origin | Keep the original route controls and use one isolated dispatch with narrower request and response data. |
| Include class in every shared cache key | Preserve class-independent cache reuse and reject shared reuse for responses declaring class variance. This choice depends on correct origin response policy. |

## Consequences

- Operators can promote particular routes from passive observation to
  instrumentation or enforcement and can return to observation or remove the
  attachment through normal configuration workflows. Observation totals cover
  traffic that reached evaluation. Unattached and early terminal requests
  are outside that denominator.
- The [reference and rollback evidence](https://github.com/victornife/jul/pull/866#production-reference-results)
  applies to the recorded configuration and workload. The Muse built-in
  browser, Muse extension and Instinct journeys succeeded as unsigned and
  `unknown`. Verified interoperability remains open for each vendor and
  browsing path. Claim it only after a genuine signed exchange on that path.
- Live deployment validation, representative heuristic false-positive
  measurement before broader enforcement, and clearer wording for
  instrumented observation remain follow-up questions. Accept this design and
  its Beta envelope without widening the rollout or changing the contract.

## Related

- [Browser-agent traffic operator guide](../agent-traffic.md), [egress](../egress.md), [Wasm ABI](../abi.md)
- [ADR 0016](0016-inbound-identity-and-backend-peer-trust.md) for client and backend trust
- [ADR 0029](0029-route-scoped-cache-policy-and-vary-guards.md) and [ADR 0030](0030-cache-purge-recovery-latency-and-cutover.md) for shared reuse and cutovers
