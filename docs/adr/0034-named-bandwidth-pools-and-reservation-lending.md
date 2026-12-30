# ADR 0034 — Named bandwidth pools and reservation lending

- **Status:** Accepted retrospectively. Named pools and opt-in lending are Beta, released in v2.5.0.
- **Date:** 2026-12-30
- **Deciders:** Jul.IA maintainers
- **Applies to:** HTTP upload and download pacing, transfer admission, byte grants, route bindings, configuration publication and operator evidence
- **Source:** [#769](https://github.com/victornife/jul/issues/769), [#860](https://github.com/victornife/jul/pull/860), [#871](https://github.com/victornife/jul/pull/871)

## Context

A flat Jul budget can bound aggregate body traffic, but eligible bulk traffic
can consume the space needed by another workload. Independent class limiters
can isolate classes and still exceed the process budget in aggregate.
Permanently reserving capacity for a class protects its share and strands that
capacity while the class is idle. Operators also need to change and roll back
pool bindings without resetting charges for admitted transfers.

## Decision

### One parent and bounded named children per direction

- Keep one process-local parent per direction. A route can bind to a named
  hard-capped child, whose work acquires both child and parent credit. The
  parent and child each set a rate and burst. Child maxima can oversubscribe
  the parent in aggregate while all grants remain within its cap. Eligible
  unbound work competes directly in the parent as Global. The upload and download
  hierarchies have separate caps and separate lending switches. POST response
  pacing consumes download capacity and remains separate from request-body
  upload pacing.
- The ledger accounts for bytes at Jul's body boundary. Uploads count actual
  bytes read from the paced request body. Downloads count content-encoded body
  bytes accepted by the downstream writer. Grants cover bounded I/O and
  settle against bytes actually processed. The contract excludes protocol
  framing, retransmission, link emission and other processes. Admission,
  waiter and outstanding grant bounds are distinct from byte caps.
- Keep existing route eligibility and ordering. The pacing policy respects
  normal authentication, traffic controls and inspection. The upload stance
  accounts for bodies read by supported inspection paths. Download admission
  can occur at different points for static or cached delivery and origin
  work. The native finding distinguishes that vantage.

### Lend only when enabled and reclaim as new grants are issued

- `lend_unused_capacity` defaults to false separately for each direction.
  Disabled lending leaves reservations saved and dormant, with parent and
  child caps still active. When enabled, each reservation fits its child cap
  and the sum fits the parent. Idle reserved capacity is available to other
  eligible children and to Global as best effort.
- A ready owner takes priority for new capacity when reservation demand
  returns. Readiness requires queued parent demand and room for a useful
  grant. The scheduler protects returning-owner admission. Settled bytes
  earn up to 20 ms of handoff credit, consumed between queued acquisitions.
  A stalled or refunded grant earns no further handoff credit. Issued
  grants remain chargeable through settlement. An atomic best-effort waiter
  retains bytes already reserved for it during idle capacity, but obtains
  no further batch while reservations consume the parent. Cancellation
  refunds those held bytes within the parent burst limit.
- Global and zero-reservation classes have no minimum share. Full simultaneous
  reservation demand can pause best-effort grants. Leave parent headroom
  or reserve a suitable pool when interactive traffic requires capacity
  under sustained competing demand. These are scheduler entitlements for
  eligible work and bounds on issued credit, independent of physical link rate.

### Carry accounting through publication and retirement

- Rate and reservation edits retain the existing child's accounting identity.
  Eligibility and binding changes use scoped publication so a stale route
  selection cannot borrow a new binding. Removed pools retire while existing
  references drain. A retiring name cannot be recreated as a different pool
  until that lifetime ends. Failed publication preserves the serving policy.
- Turning lending off retains accounting for issued grants. Lower caps,
  removal or rollback must leave in-flight work represented through settlement.
  Per direction, allow up to 32 live pools and at most 64 objects across
  live and retiring pools combined. First-source admission can exceed the
  ordinary transfer limit by at most 65 transfers, one per pool object plus
  Global. This headroom does not add byte credit.
  If safe scoped publication lacks waiter or grant headroom, refuse the
  transition and let the operator retry. The off-switch preserves
  outstanding credit across the policy transition.
- Configuration and the Console expose the independent switches, caps and route
  bindings. Use exact request Diagnose for an attributable admission refusal.
  Pool telemetry shows aggregate accounting and scheduler readiness. A
  readiness event alone supports neither a reclaim latency nor a measured
  wire-rate claim.

### Alternatives considered

| Alternative | Disposition |
| --- | --- |
| Flat parent only or independent route limiters | A flat parent cannot isolate competing workloads, and independent limiters lose the aggregate bound. |
| Fixed private reservations | Protects idle capacity at the cost of utilization. Preserve a hard-cap-only default and make lending explicit. |
| Revoke outstanding borrower grants on owner return | Would make partial I/O and reload settlement unsafe. Reclaim at new grant issuance and keep prior grants charged. |
| Provide a physical link shaper inside Jul | Use external shaping when a wire ceiling is required. The body accounting contract remains valid across supported protocol transports. |

## Consequences

- One arbiter can protect the parent without dropping class accounting. The
  trade-offs are admission headroom, bounded contention, and explicit sizing
  for best-effort traffic. Pools do not establish tenant isolation beyond the
  sharing and traffic policies of the routes using them.
- [#860 qualification](https://github.com/victornife/jul/pull/860) records
  12 sustained-reclaim cases on a Linux VM at the 100 MB/s reference rate,
  across HTTP/1.1, HTTP/2 and HTTP/3 in both directions. The first usable
  owner grant arrived within 5.94 ms and the settled rate recovered within
  508 ms in those cases. The reference-rate Console Apply, off-switch and
  rollback checks passed. The manual screen-reader walkthrough was waived
  for #860. This evidence establishes the measured lab envelope only.
- Production network-rate and workload qualification remain open for
  any broader guarantee. Re-run the transport and publication evidence if
  grant settlement, reclaim, route scope, transport behavior or the bytes
  being accounted for change.

## Related

- [Download pacing](../download-pacing.md#named-hard-capped-pools-and-lending),
  [upload pacing](../upload-pacing.md#named-pools-and-lending),
  [feature maturity](../status.md)
- [ADR 0011](0011-reload-plan.md) for publication and retirement
- [ADR 0017](0017-upstream-resilience-and-overload-control.md) for the adjacent admission model
- [ADR 0032](0032-aggregate-inspection-resource-governor.md) for inspection resource ownership, which excludes general bandwidth policing
