# ADR 0038 — Dynamic HTTP upstream fallback

- **Status:** Proposed; not a delivered capability
- **Date:** 2027-01-01
- **Applies to:** #894, named HTTP reverse-proxy upstreams on a single Jul instance
- **Builds on:** [ADR 0017](0017-upstream-resilience-and-overload-control.md),
  [ADR 0011](0011-reload-plan.md), [ADR 0016](0016-inbound-identity-and-backend-peer-trust.md),
  [ADR 0019](0019-configuration-authority-generated-contracts-and-resource-identity.md),
  and [ADR 0021](0021-consistent-hash-affinity.md)

## Context

A container application can disappear while its gateway remains reachable.
Kubernetes can authoritatively withdraw the last ready backend, and other
discovery providers may leave only unreachable last-good members. Neither
condition is equivalent to overload or to an origin returning a legitimate
application response. Static `backup` members solve a different problem:
members of one configured pool share a policy and a peer-trust boundary.

## Decision

Propose `fallback_upstream` as an explicit name on a discovery-owned HTTP
pool. It refers to exactly one static pool. Initially qualify DNS and
Kubernetes; reject other providers on this relationship until their behavior
has corresponding evidence. The fallback is exclusive to one primary and is
not also a route, authentication dependency, or agent-traffic alternate.
Both pools use the route's HTTP or HTTPS scheme. Use one serving scheme for
the pair; neither an inherited location-level trust override nor a cross-pool
scheme downgrade is allowed. Absence of the reference leaves existing
selection, admission and reload behavior unchanged.

### Dispatch and recovery

Choose a pool before the first backend attempt. Use the existing maintenance,
active health and circuit admission gates; pool limits, per-member capacity,
retry budgets and request-specific affinity do not establish pool eligibility.
A selected pool that is saturated returns its normal admission outcome,
without spilling to the other pool. Reserve logical capacity before pacing;
claim the member and recheck publication and eligibility after a queued
grant and before dispatch. If the choice changed before this claim, transfer
ownership only when the new pool has immediate capacity. Do not wait in a
second queue while holding pacing resources.
Retries stay within the initially admitted pool and obey the existing
deadline, replay and budget rules. No application response or rejected retry
can reroute that exchange across origins. Existing body and upgraded-session
owners release their slots as before.
Static fallback claims, including retries, require membership in both the
handler generation and the currently installed pool. A compatible reload
revokes new claims on removed members without interrupting an attempt already
claimed. A removed and re-added address is a new member for this purpose.

| Observation at first dispatch | Group for new work |
| --- | --- |
| Eligible primary before fallback activation | Primary |
| No eligible primary; eligible fallback | Fallback; mark activation only on a successful claim |
| Neither eligible | Normal unavailable response; no network attempt |
| Fallback activated; recovered primary has not stabilized | Fallback |
| Fallback activated; only half-open primary probes are eligible | Admit only existing circuit-authorized probes to primary |
| Fallback becomes ineligible during stabilization | Use an eligible primary without clearing the guard |
| At least one closed-circuit primary continuously eligible for 5 seconds since activation or last loss | Primary; clear activation |

The 5-second interval is monotonic and fixed in this tranche. Active health
thresholds still define health; the interval does not introduce another probe
or verdict. Membership and health/circuit publication must invalidate the
continuous-eligibility interval even if no request observed an intervening
loss. A paired claim must be ordered with that publication. Exhaustion of
half-open probe slots affects eligibility; ordinary saturation does not.
Paired dispatch advances an expired half-open period to cooldown using the
existing circuit transition, even when every probe slot is still held.
Readiness belongs to the primary pool as a whole; a publication with eligible
members before and after does not reset it. No timer wakes requests or creates
synthetic probes.
Diagnostic reads do not activate or clear the guard.

The relationship and stabilization state belong to the serving, process-local
pool pair. Preserve the guard across unrelated reloads that retain the same
pair. Replacement, changing or removing the relation, rollback to a
different pair, and process restart create a new boundary. A replacement
discovery worker publishes only through the existing generation fence; its
failure is not a transition in installed membership. Abort must not install
candidate membership or reset live recovery. The old relation remains
available until the handler publication handoff, then stops admitting new
work. Changes to reused pools take effect together at that handoff, including
static reserve maintenance and primary discovery reseeding. A worker
revoked by an auxiliary egress change is fenced before the new policy is
published; its last installed members remain available until cutover.
Already-claimed attempts can finish even if the pair is removed or replaced.
A new retry claim requires the original pair and handler generation to
remain live, even if a pool is reused under a different configuration
relationship. Ordinary request-context and backend eligibility restrictions
still apply. Entry-scoped publish retirement does not add a separate retry
fence: while a sibling route keeps the pair live, an exchange in its
retirement grace window retries exactly as an unpaired route would, and grace
expiry cancels the exchange context and therefore any further claim. Retirement or static member removal already observed at a retry
decision cannot discard an otherwise relayable origin response if no
eligible peer remains. An API snapshot omits fallback state for a replacement
pair until the handler handoff makes it live.

Paired admission refusals are attributed to the selected pool without counting
as dial failures or consuming its dial-log heartbeat. This includes exhaustion
of member capacity and expiry before the first origin attempt; the latter keeps
client deadline and Jul retry deadline reasons distinct.

### Discovery, trust and configuration authority

Use installed membership, not uncommitted provider responses, to determine
eligibility. The existing Kubernetes authoritative-empty opt-in controls
withdrawal and continues to require a complete eligible result. A DNS error
or empty answer does not become an authoritative empty result. Retained
eligible members continue to serve; retained unhealthy members can lose
eligibility via the existing health or circuit gates. Installed empty and
unobserved membership must remain distinguishable in operator evidence.

The fallback is a separate application origin, not a static
gateway-generated response. Configuring it authorizes forwarding the
route's normal method, headers (including any forwarded authorization or
cookies), body and client metadata. The fallback's responses are relayed
truthfully; a maintenance origin should return its own `503` rather than
report successful work. Paired WebSocket Extended CONNECT relays final HTTP
refusals as responses, without accepting invalid successful handshakes or
forwarding hop-by-hop and tunnel negotiation headers. Operators must approve
credentials, data exposure and residency for both origins. Use verified TLS for remote fallback;
plaintext provides neither confidentiality nor peer authentication and is
only for explicitly trusted isolated networks. Keep both pools' trust
material and transports separate; reject disabled TLS verification on the
fallback. The existing route security, resolver and auxiliary egress
policies stay in force; this does not turn auxiliary egress into a data-plane
ACL.

Reject cache-enabled routes in the initial contract: an application result
and a maintenance representation must not share a cache key by accident.
Use versioned managed publication or edit the file-owned configuration;
status is observation, not an independent runtime override.
Application-sharing preview, written postconditions and publish-time retirement
include the fallback relation and the reserve's destination inputs. Configuring
or changing those inputs is an uncertain target change, not a live discovery or
health transition.

## Consequences and alternatives

- A named pool avoids mixing static and discovered members whose replacement,
  trust, accounting and balancing have different owners. Low weight is not a
  substitute for eligibility. An application-error retry rule is not a safe
  substitute for a dispatch decision.
- Bound work by the two configured pools and existing admission limits. Keep
  disabled-path selection free of new allocations, with a median target of
  no more than 5% regression in paired selection benchmarks. Compare
  enabled-path dispatch and resource cleanup against pinned loopback traffic
  baselines before accepting the decision.
- No weighting across pools, recursive fallback, native gRPC, L4,
  transcoding, distributed coordination or host availability guarantee.
- Qualify provider-backed zero and non-authoritative retention, repeated
  flaps between dispatches, exhausted probe slots, queued or saturated
  traffic, origin TLS rejection, rollback, cancellation and unaffected
  admitted work. Publish actual execution evidence for a local container
  fallback and a controlled remote TLS origin, along with runtime status and
  generated configuration and API contracts. This record alone does not
  establish qualification.
