# Rate limiting

For a composition walkthrough, see [Single-node traffic protection](traffic-protection.md).
Request-rate limits do not bound download bytes per second. For the separate
shared response-body budget and its limitations, see the
[download pacing workload](../examples/download-pacing/README.md).

Jul.IA applies a **token-bucket** rate limit to every request, keyed by client
identity.  The policy can be set globally and overridden per-location; a
separate **per-listener connection cap** protects against slowloris-style
connection exhaustion.

This is **Y1-03**, in **core** — no build tag.

> **Maturity:** **GA** (see [ADR 0003](adr/0003-maturity-and-ga.md)).

## Contents

- [Policy scope](#policy-scope)
- [Key strategies](#key-strategies)
- [Algorithm](#algorithm)
- [Early admission](#early-admission-746-beta)
- [Connection cap](#connection-cap)
- [Config reference](#config-reference)
- [Structured sparse updates](#structured-sparse-updates)
- [Benchmarks](#benchmarks)
- [Security / threat note](#security--threat-note)
- [GA status](#ga-status)

## Policy scope

A global `[rate_limit]` block sets the default for every location.  Each
location can override rate, burst, and key independently:

```toml
[rate_limit]
enabled = true
key = "ip"
rate = 100
burst = 200
max_conns = 1024

[[servers]]
listen = "127.0.0.1:8080"

  [[servers.locations]]
  match = { type = "prefix", path = "/api" }
  proxy_pass = "http://127.0.0.1:3000"

    [servers.locations.rate_limit]
    enabled = true
    key = "header:X-Api-Key"
    rate = 10
    burst = 20
```

Rules:

| Aspect | Global default | Per-location override |
| --- | --- | --- |
| `enabled` | inherited | yes |
| `key` | inherited | yes |
| `rate` | inherited | yes |
| `burst` | inherited | yes |
| `max_conns` | inherited | **no** (listener-global) |

A disabled override (`enabled = false`) turns rate limiting off for that
location even when the global block is on.

## Key strategies

The `key` field selects how requests are bucketed:

| Key spec | Identity source | Fallback | Trust note |
| --- | --- | --- | --- |
| `"ip"` (or `""`) | Canonical client address | — | The transport peer unless the listener's [`client_address`](configuration.md#client-address-and-trusted-proxies) policy trusts that peer as a proxy; a forwarding header from an untrusted sender is never consulted |
| `"header:<Name>"` | Value of header `<Name>` | Client IP | Header is untrusted; use only behind a verified proxy |
| `"jwt:<claim>"` | String claim from JWT context | Client IP | Requires auth middleware upstream; non-string claim falls back to IP |

### Behaviour matrix

| Scenario | Expected behaviour | Test coverage |
| --- | --- | --- |
| Request within burst | Allowed (200) | ✅ `TestRateLimiterAllowsBurstThenThrottles` |
| Request beyond burst | Rejected (429) with `Retry-After` | ✅ `TestRateLimiterAllowsBurstThenThrottles` |
| Distinct keys | Independent buckets | ✅ `TestRateLimiterKeysAreIndependent` |
| Distinct scopes | Same key, separate buckets | ✅ `TestRateLimiterScopesDoNotCollide` |
| Config reload with new rate/burst | Existing bucket updated in place | ✅ `TestRateLimiterReloadUpdatesBucketParams` |
| Idle bucket TTL expiry | Bucket evicted, memory bounded | ✅ `TestRateLimiterEviction` |
| IP key extraction | Canonical client address, one normalization for IPv4 and IPv6 | ✅ `TestRateKeyFuncIP`, `TestRateLimitKeyUsesCanonicalClient` |
| Header key with missing header | Falls back to client IP | ✅ `TestRateKeyFuncHeader` |
| JWT key with no auth context | Falls back to client IP | ✅ `TestRateKeyFuncJWTFallsBackToIP` |
| JWT key with string claim | Uses claim value | ✅ `TestRateKeyFuncJWTReadsClaim` |
| JWT key with non-string claim | Falls back to client IP | ✅ `TestRateKeyFuncJWTReadsClaim` |
| Middleware 429 | Sets `Retry-After` header; calls `onLimited` | ✅ `TestRateLimitMiddleware429WithRetryAfter` |
| Connection cap exceeded | Second connection accepted but not served until slot free | ✅ `TestServerConnectionCap` |

## Algorithm

Request admission uses a **token bucket** (`golang.org/x/time/rate`):

- `rate` tokens are added per second, up to `burst` tokens.
- A request consumes one token; if none are available it is rejected.
- `Retry-After` is computed from the reservation delay and rounded up to whole
  seconds.

The bucket store is **sharded** (32 lock stripes) so concurrent requests for
different keys contend on independent mutexes.  Buckets are created lazily and
evicted by a background janitor after an idle TTL (default 10 min), so memory
stays bounded under churny key spaces such as per-IP limiting.

## Composable application quotas (#745 Beta)

The opt-in `[quota_policies.NAME]` policy is separate from the legacy
`[rate_limit]` setting. A location joins it only when it sets
`quota_policy = "NAME"`; a route can also name an operation with
`quota_operation`. The named policy is process-local and its application
ceiling is shared by all attached routes and hosts on that Jul process. Routes
without an attachment keep their existing rate-limit behavior.

The policy composes the application ceiling, a fixed shared allocation for the
selected class, that class's per-caller limit, and (when attached) an operation
ceiling and operation per-caller limit. All are checked at one timestamp under
the coordinator's locks. If any budget denies, none of those same-stage
budgets is charged. An operation is an additional tightening limit; it does
not reserve another allocation from the application ceiling. Class allocations
are fixed and do not borrow unused capacity.

Classification is deterministic:

1. A verified principal explicitly mapped to a class takes precedence. JWT
   identities include both issuer and subject; Basic and forward-auth
   identities require an explicitly configured authentication domain. A
   principal is not itself authorization: only a configured exact mapping
   selects the class. Basic subjects cannot contain `:`; forward-auth
   subjects cannot contain `,` because combined response values are not
   accepted as one verified identity. Avoid surrounding whitespace in
   forward-auth subjects: HTTP versions can normalize response values
   differently.
2. Otherwise, the longest matching CIDR pool selects a network class, but only
   when Jul has an attributed canonical client address. IPv4-mapped IPv6
   addresses normalize to IPv4. A class with principal mappings is reserved
   for those verified identities and cannot also be selected by a CIDR pool.
3. Missing, malformed, or unattributed client identity falls back to the
   public class; a direct peer with no Jul address context is also public.

An approved CORS preflight skips credential authentication and spends the
application/class budgets using its attributed address. It has no authenticated
caller identity and does not charge the route's named operation. Route Test
uses the same CORS approval decision and unauthenticated classification.
An unapproved preflight continues through the ordinary route
chain. The legacy limiter remains ahead of quota admission, so a request it
rejects does not spend quota.

`mode = "observe"` runs a separate counterfactual rate coordinator. It
accumulates its own rate and burst state without debiting enforcement state.
Stale authorization and configured operation in-flight ceilings remain
enforced. Decision counters expose only configured policy names, mode, and
bounded reason codes, never caller identities.

An operation can set `max_in_flight` and `max_in_flight_per_caller` as hard
concurrency ceilings; zero disables the respective ceiling. A per-caller
ceiling requires a shared ceiling and cannot exceed it. The ceilings apply
even in observe mode and are shared across mode changes. Saturation returns
503, not the 429 used for quota rate exhaustion. A full counterfactual caller
store alone does not mean operation slots are full. When a per-caller ceiling
is enabled while previously uncapped work with untracked callers is still
running, new operation work waits for those handlers to drain by receiving
503; this avoids exceeding the new per-caller ceiling. While both ceilings are
disabled, a fully refilled operation caller entry can be evicted even if its
handler is still running. Its live work remains counted without retaining its
identity, and therefore also triggers this drain-before-admission rule if a
per-caller ceiling is enabled. Slots are held until the
downstream HTTP handler returns, including while it handles cancellation.
They do **not** prove that upstream database or background work has stopped.
The application must separately bound its database work, including work on
other routes and background jobs, and hold database permits until work finishes
or termination is confirmed. Use upstream pool admission and bounded retries
as additional protections; an HTTP operation may contain multiple business
operations that require application-side accounting.

Successful reloads update retained buckets in place. Authorization changes
fence old-generation quota bindings at publication, including changes to
overlapping route/server selection and declaration precedence, and changes to
HTTPS redirects, route withdrawal, preflight approval rules, or the listener's
prepared client-certificate verifier (including CA and CRL contents). Fences
are scoped to configured virtual-host routing, even when
hosts share one quota policy; they do not add a host dimension to application,
class, caller, or operation buckets. Default-host fallback and overlapping
names still depend on competing selections. Publication
pauses only policies whose budgets, authorization, or registry ownership
change; unchanged policies keep admitting. Cancellation after the fallible
publication checks rejects the reload before live commits.
Removing a policy, class,
or operation retains its balances under that stable identity; a rollback
reuses them and allows only the refill that would have occurred while the
scope was absent. Restored limits use the normal token-bucket update behavior,
including clamping to a reduced burst. Retired state is reclaimed only after
all of its shared and per-caller buckets are full and its operation work has
drained. A fully refilled outgoing
policy can also be reclaimed during publication: its admissions are paused,
its balances rechecked, and its old bindings fenced before replacement.
Previously retired policies are rechecked at publication as well.
The registry remembers at
most nine policy identities (eight active plus one retired), and each policy
coordinator bounds active plus retired class/operation state and caller
storage. If a candidate would exceed a bound, Jul rejects it before
publication, keeps the serving generation, and reports the depleted scope and
an estimated safe-eviction time when calculable. This can temporarily delay a
configuration change under sustained traffic; it never resets a depleted
budget to make room.

The Console's application-quota editor manages policy mode, ceilings, class and
operation allocations, and route attachment through the same typed
preview/publish workflow. It shows effective route attachments and per-policy
decision counts. `enforce:admitted` counts admissions; `observe:admitted` counts
requests that would have been admitted under enforcement. Rate-budget
observe-mode reasons count would-limit decisions, not actual rejections;
stale authorization and operation-capacity decisions reject in both modes.
The Console shows operation HTTP-slot utilization separately from application
database metrics. It intentionally does not project principal values; verified
identity and CIDR mappings remain configuration-owned and are preserved by
allocation edits. These application quotas remain Beta and are separate from
the GA legacy rate-limiter contract above. The provider-free example and
Console workflow are merged; local workload evidence is limited to the
recorded WSL setup.
Production/staging, remote-network and production-upstream qualification remain
open under #745.
The [provider-free example](../examples/application-quotas/README.md) includes
public, account, integration and export-operation routes with local Basic
authentication. Remote `jul plan`/`jul apply` sends the full TOML candidate to
the server; the server remains authoritative for validation and publication.

## Early admission (#746 Beta)

An attached `admission_policy` runs after routing and trusted client-address
derivation but before route plugins, client-certificate enforcement, CORS,
authentication, rate quotas, inspection and the action. It charges one
early attempt before checking a class's active slots; even a slot-rejected
attempt spends its attempt budget. Attempt exhaustion returns 429 with
`Retry-After` when an estimate is available. Caller-store or slot exhaustion
returns 503. Approved CORS preflights also pass through this guard.

Each named `[admission_policies.NAME]` reserves independent attempt budgets
and active slots for its classes and requires a `public` fallback. A protected
class can be selected only by an explicitly mapped SHA-256 leaf-certificate
fingerprint after the listener's current client-certificate verifier accepts
that certificate. Such policies must attach to TLS with client authentication
configured. A certificate identifies the authorized ingress peer, **not** an
individual end user behind it; that ingress must authenticate and authorize
its users. Caller-supplied headers and unverified cookies do not select a
protected class. Other traffic uses the attributed client address or transport
peer in the public class; public traffic cannot consume protected slots.

Slots last until the downstream HTTP handler returns. A lower limit allows
already admitted work to drain and refuses new work until there is capacity.
On reload, the admission guard keeps the existing fence for a route when its
policy, listener trust, and routing inputs are unchanged. Editing a disjoint
exact route on the same virtual host does not invalidate pending admissions.
The Console shows early-admission outcomes, policy-wide active slots and class
slot usage separately from application quotas and upstream overload. Slots held
by removed classes are identified as draining until their requests finish; they
continue to count against the current policy-wide limit. Its Status overview reports
whether any route has early admission attached, with policy and route counts.
Configured policies and operations bound the displayed dimensions; caller
identities are not metric labels. These controls are process-local, not a
fleet-wide quota or a replacement for application-side database admission.
The recorded local workload passed on its tested setup, but production/staging,
remote-network and deployment qualification remain open under #746; no live
managed-edge qualification is claimed.
The [local early-admission example](../examples/early-admission/README.md)
demonstrates the public attempt guard and its expected responses.

## Connection cap

`max_conns` caps concurrent TCP connections per listener independently of the
rate limiter.  When the cap is reached, new connections are accepted by the
kernel but not served until a slot frees.  Because the cap is listener-global,
it cannot be overridden per-location (validation rejects that).  A listener
with HTTP/3 enabled applies the same cap to its QUIC connections, counted
separately from TCP (see [http3.md](http3.md#listener-limits-on-http3)).

Use cases:

- Prevent slowloris / connection exhaustion attacks
- Protect upstream capacity from being swamped by long-lived connections
- Complement the rate limiter (which only counts requests, not open sockets)

## Diagnose listener admission

`jul diagnose --question admission --listen ADDRESS` reads the installed
listener's native connection gates. It requires `status:read` and
`observability:read`, not a request ID. TCP (including HTTP/1.1 and HTTP/2)
waits before handing the socket to Jul's HTTP or TLS server. On a tagged and
enabled HTTP/3 listener, an accepted QUIC connection can wait before HTTP/3
serving. The gates report separate cap, active and waiting gauges and a
saturating count of waits that began since the current cap was installed.
Changing the cap starts a new count, not a new connection; an existing waiter
may span a cap change. A listener replacement or process restart discards old
gate evidence.

These are **waits, not refusals**. Kernel backlog drops, accept and handshake
failures, HTTP quotas and backend admission do not come from these gates. The
question reports unavailable or uninstalled transport owners explicitly and
does not name a route. Open Overview to compare the live listener gauges.
TCP and QUIC queueing and recovery are qualified through the CLI, API and
embedded Console. Neither native cap provides a pre-HTTP refusal event; an
HTTP-layer 429 is not evidence that the transport cap refused a connection.

## Config reference

```toml
[rate_limit]
enabled   = true        # master switch
rate      = 100         # sustained requests/second per key
burst     = 200         # maximum burst (must be >= rate)
key       = "ip"        # "ip" | "header:<Name>" | "jwt:<claim>"
max_conns = 1024        # concurrent connections per listener (0 = unlimited)

# Per-location override (rate/burst/key only)
[servers.locations.rate_limit]
enabled = true
key     = "header:X-Api-Key"
rate    = 10
burst   = 20
```

Validation rules:

- `rate` > 0 when `enabled = true`
- `burst` ≥ `rate`
- `max_conns` ≥ 0; not allowed on per-location override
- `key` must match `ip`, `header:<Name>`, or `jwt:<claim>`

## Structured sparse updates

`rate_limit_global_set` sparsely updates the global policy. Omitted fields are
preserved. Explicit `enabled: false` retains dormant key/rate/burst settings;
`burst: 0` resets through the canonical rate/default behavior; and
`max_conns: 0` means unlimited. Enabling requires a positive effective rate,
and all supplied values are validated against a copy before assignment.
Changing rate or burst does not replace the `RateLimiterStore`; existing bucket
state is updated in place on subsequent use. Changing the key naturally selects
a new bucket-key space, while old idle buckets expire through the existing
janitor.

The public structured wire key remains `rate_limit` for both route and global
operations. The `op` discriminator is authoritative: `route_set_rate_limit`
keeps its established complete-replacement/default behavior and rejects
`max_conns`; `rate_limit_global_set` is sparse and accepts the listener-global
field.

`enabled`, `key`, `rate`, `burst`, and `max_conns` are hot (#106). At Publish,
retained listeners update their stable admission limiter; new listeners start
with the candidate cap. Lowering the cap never closes already admitted
connections. A mixed candidate still stages the whole change if it includes a
different restart-required field. Summaries contain field names only. The
Traffic Controls form uses this operation.

## Benchmarks

From `go test ./internal/middleware/ -bench=. -benchmem` on a modest VM:

| Benchmark | ops/sec | ns/op | allocs/op |
| --- | --- | --- | --- |
| `RateLimiterAllow` (hot path, existing bucket) | ~4 M | ~300 ns | 1 (reservation) |
| `RateLimiterAllowParallel` (distinct keys, 12 workers) | ~9 M | ~170 ns | 1 |
| `RateLimiterAllowParallelContention` (same key, 12 workers) | ~2 M | ~600 ns | 1 |
| `RateLimitMiddleware` (full request path) | ~300 K | ~6.8 μs | 14 (mostly `httptest`) |

The critical insight: **a single Allow call is ~300 ns with one allocation**.
At 10 000 req/s per key the overhead is well under 1 % of request lifecycle.

## Security / threat note

| Threat | Risk | Mitigation |
| --- | --- | --- |
| **IP spoofing via `X-Forwarded-For`** | Attacker bypasses per-IP limiting by faking the forwarded header | The IP key uses the **canonical client address**, which is the transport peer unless the immediate peer is listed in the listener's [`trusted_proxies`](configuration.md#client-address-and-trusted-proxies). An unlisted sender's header is ignored entirely, so a client cannot choose its own bucket. Behind a real proxy, declare it in `client_address` — do **not** key on a raw header for this |
| **Key collision across scopes** | A per-location limiter accidentally shares buckets with the global limiter | `Scoped` namespaces keys with a null-terminated prefix; distinct scopes never collide |
| **Memory exhaustion from churny keys** | An attacker rotates keys (e.g. spoofed headers, IPv6 rotation) to create unlimited buckets | Buckets are **evicted after idle TTL** (default 10 min); janitor runs every minute |
| **Slowloris / connection exhaustion** | Attacker opens many idle connections without sending requests | `max_conns` caps concurrent connections per listener; excess connections wait |
| **Header-key bypass** | Attacker omits the header and falls back to IP, sharing the IP bucket | This is correct fallback behaviour; do not rely on header-key limiting for security isolation — pair with auth |
| **JWT-key bypass without auth** | Attacker sends no JWT and falls back to IP bucket | JWT key requires the auth middleware to run first; if auth is not configured the limiter degrades to IP |
| **Rate limiter as DoS amplifier** | Attacker crafts requests that are cheap to send but expensive to rate-limit | Allow is O(1) per request; sharding keeps contention low |
| **Config reload drops limit state** | Reload replaces policy and resets all counters | Existing buckets are **updated in place** (`SetLimit`/`SetBurst`); accumulated tokens are preserved |

## GA status

Per [ADR 0003](adr/0003-maturity-and-ga.md), rate limiting is **GA**:
the soak test (criterion 5) was completed on 2026-07-04.

| # | GA criterion | Status |
| --- | --- | --- |
| 1 | Behaviour matrix published | ✅ [Key strategies + Behaviour matrix](#key-strategies) |
| 2 | Published benchmark numbers | ✅ [Benchmarks](#benchmarks) |
| 3 | Documented known-limitations | ✅ Algorithm (token bucket), eviction TTL, max_conns scope |
| 4 | Stable config/API contract (semver-guarded) | ✅ `RateLimitConfig` frozen under [compatibility policy](compatibility.md) |
| 5 | Long-running soak test passed | ✅ soaked 1h windows 2026-07-04 (12.5M req, 0% err) — [evidence](soak-evidence.md#2026-07-04--rate-limit-soak-local-windows-1-hour-50-workers) |
| 6 | Runnable example + docs | ✅ [testdata/ratelimit.toml](../testdata/ratelimit.toml) + this doc |
| 7 | Security / threat note | ✅ [Security / threat note](#security--threat-note) |
| 8 | Fuzzing where parsing is involved | n/a — uses config parser (Y1-08), no custom parser |
| 9 | Self-explanatory Console surface | ✅ Console **Status** reports rate-limited request count |

## Console global-policy behavior (#81)

Use the global editor for the `[rate_limit]` default applied to every
location; a location can override its own `enabled`, `key`, `rate` and `burst`.
The global editor uses a distinct complete global projection and sparse
`rate_limit_global_set`, while route projections and `route_set_rate_limit`
remain unchanged. `max_conns` is listener-global and cannot be changed in the
route editor. Disabled policies retain dormant key/rate/burst/max-connections
values. The listener-level `max_conns` cap hot-applies on retained and newly
created listeners at Publish (#106).
