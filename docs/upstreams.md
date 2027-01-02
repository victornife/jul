# Upstreams and backend trust

For a traffic-protection walkthrough combining admission, quotas and application
limits, see [Single-node traffic protection](traffic-protection.md).

> **Maturity and delivery:** the pool/balancing/health foundation and `backend_tls` are GA/soaked in published v2.0.0. The existing admission/retry/circuit contract is independently GA/soaked for v2.2.0 under [the #527 decision](reviews/2026-10-12-ga-220.md) and [source-bound eight-hour #590 review](reviews/2026-10-14-ga-soak-590-results.md), including the retained collector failure and authorised supplement. Consistent-hash affinity remains Beta and shipped in v2.1.0. See [status.md](status.md) and [Reload behaviour](#reload-behaviour).

An `[[upstreams]]` block is a named pool of backends with a balancing strategy,
passive and optional active health checking, optional dynamic discovery, and —
new — an explicit outbound TLS policy.

```toml
[[upstreams]]
name     = "inventory"
strategy = "round_robin"
servers  = ["10.0.10.41:8443", "10.0.10.42:8443"]

  [upstreams.backend_tls]
  ca_file     = "/etc/jul/backend-ca.pem"
  ca_mode     = "system_and_file"
  server_name = "inventory.internal"
```

Routes reference the pool by name:

```toml
[[servers.locations]]
match      = { type = "prefix", path = "/inventory/" }
proxy_pass = "https://inventory"
```

### WebSocket upstream protocol

WebSocket routes use HTTP/1.1 Upgrade to the backend by default. To use
HTTP/3 Extended CONNECT for WebSocket handshakes, build Jul with the `http3`
tag and set `websocket_upstream_protocol = "http3"` on the named upstream pool:

```toml
[[upstreams]]
name = "inventory"
servers = ["inventory.internal:443"]
websocket_upstream_protocol = "http3"

[[servers.locations]]
match = { type = "prefix", path = "/ws" }
proxy_pass = "https://inventory"
```

A complete runnable configuration is in
[`examples/websocket-http3-upstream/jul.toml`](../examples/websocket-http3-upstream/jul.toml).

Every HTTP proxy route referencing that pool must use an `https://` `proxy_pass`;
plaintext consumers are rejected before publication. Define a named pool to opt
in; concrete URL targets retain the HTTP/1.1 WebSocket default. The setting changes only the
WebSocket handshake and duplex tunnel; ordinary HTTP requests on the same
route continue using the normal proxy transport. If omitted (or set to
`"http1"`), WebSocket upstreams retain the HTTP/1.1 Upgrade default. Backend
certificate verification and optional client certificates use the same
`backend_tls` policy described below. An HTTP/3 capability or TLS failure is
reported as an upstream error; Jul does not silently fall back or replay the
handshake over HTTP/1.1.
Native HTTP/3 WebSocket handshakes are not retried on another backend either;
the default HTTP/1.1 path retains its existing failover policy.

This setting enables HTTP/3 only on the backend hop. It does not enable the
front-end HTTP/3 listener, which remains a separate per-server setting in
[http3.md](http3.md). Outbound QUIC requires UDP connectivity from Jul to the
backend. The backend must negotiate HTTP/3 and advertise its WebSocket
Extended CONNECT setting; otherwise the handshake fails without falling back
to HTTP/1.1. Jul uses TLS 1.3 and the configured backend trust policy, including
private CA roots and client certificates. The backend stream is never opened
using QUIC 0-RTT.

The HTTP/3 transport reuses a backend QUIC connection for concurrent WebSocket
streams. Cancellation closes only its request stream; route retirement stops
new work while existing sibling streams drain. Idle connections and handshake
setup are bounded. A binary built without the `http3` tag rejects this setting
at startup.
A backend GOAWAY removes its connection from new admission without interrupting
existing tunnels. A refused handshake is not replayed; a subsequent new handshake
can establish a replacement connection.
The transport honors the effective `max_connections_per_backend` bound, including
dials in progress and draining connections until they close. At the bound, a new
handshake waits for capacity or request cancellation; transport retirement wakes
waiters without interrupting existing tunnels. A positive route override wins
over the pool setting, and zero at route scope inherits the pool's value.
The Console Status overview reports whether the transport is compiled and how
many configured upstream pools select it. The Console Apps creation editor and
App Detail expose the pool-wide selector through preview and live apply; route
actions do not own it. The change is hot-reloadable and rollback restores the
previous protocol for new handshakes; existing tunnels retain their generation.

#### WebSocket protocol coverage

The backend choice applies only to WebSocket handshakes; ordinary HTTP requests
continue using the standard upstream transport. Current coverage is:

| Frontend | HTTP/1.1 backend (default) | HTTP/3 backend (`http3`) | HTTP/2 backend |
| --- | --- | --- | --- |
| HTTP/1.1 | Supported | Supported | Tracked by [#741](https://github.com/victornife/jul/issues/741) |
| HTTP/2 | Supported | Supported | Tracked by [#741](https://github.com/victornife/jul/issues/741) |
| HTTP/3 | Supported | Supported | Tracked by [#741](https://github.com/victornife/jul/issues/741) |

HTTP/2 Extended CONNECT on the frontend still requires the startup
`GODEBUG=http2xconnect=1` setting. The table describes backend protocol support,
not whether a client has negotiated Extended CONNECT on its frontend hop.

No comparative HTTP/1.1, HTTP/2 and HTTP/3 upstream throughput figures are
published yet: the native HTTP/2 upstream needed for a three-protocol
comparison is tracked separately in #741. Avoid treating the existing inbound
HTTP/3 benchmark as a backend-hop measurement; it uses a different transport
path. Record measurements on the target deployment after #741 provides a
comparable backend, and report the Go version, build tags, RTT, payload size,
concurrency and full command with the results.

## Contents

- [Pool basics](#pool-basics)
- [Consistent-hash affinity](#consistent-hash-affinity)
- [Admission and overload control](#admission-and-overload-control)
- [Sizing the limits](#sizing-the-limits)
- [The accounting model in one place](#the-accounting-model-in-one-place)
- [Retry](#retry)
- [`backend_tls`](#backend_tls)
- [Trust roots](#trust-roots)
- [Client certificates (mutual TLS)](#client-certificates-mutual-tls)
- [The verified name](#the-verified-name)
- [Peer identities](#peer-identities)
- [Disabling verification](#disabling-verification)
- [Where the policy may be declared](#where-the-policy-may-be-declared)
- [Reload behaviour](#reload-behaviour)
- [Member maintenance](#member-maintenance)
- [Primary and standby members](#primary-and-standby-members)
- [Dynamic HTTP fallback](#dynamic-http-fallback)
- [Health checks and backend trust](#health-checks-and-backend-trust)

## Pool basics

| Key | Type | Description |
| --- | ---- | ----------- |
| `name` | string | The pool's name, referenced as `proxy_pass = "https://name"` |
| `servers` | []string \| []table | Backends, as `"host:port"`, `"unix:/path.sock"`, or `{ address, weight }` |
| `strategy` | string | `round_robin` (default), `weighted_round_robin`, `least_conn`, `consistent_hash` |
| `hash` | table | Affinity key for `consistent_hash` — see [consistent-hash affinity](#consistent-hash-affinity) |
| `max_fails` / `fail_timeout` | int / duration | Passive health: park a backend after N consecutive failures |
| `health_check` | table | Active probes — see [health.md](health.md) |
| `discovery` | table | Dynamic backends — see [service-discovery.md](service-discovery.md) |
| `backend_tls` | table | Outbound TLS policy — below |
| `resilience` | table | Admission and overload control — below |

> **Resilience.** `max_fails` and `fail_timeout` are Jul's circuit breaker: N consecutive failures
> open the backend for the cooldown, after which the next request probes it and the next failure
> re-trips it. [ADR 0017](adr/0017-upstream-resilience-and-overload-control.md) makes that model
> explicit and decides the concurrency, pending, connection, retry-budget and half-open controls that
> extend it. Admission, retry budget and half-open controls shipped in v2.0.0
> as Beta; #527 certifies the bounded contract as GA for v2.2.0 while retaining
> its then-pending post-GA soak gate, completed by the source-bound
> [#590 review](reviews/2026-10-14-ga-soak-590-results.md).

> **Who can use a pool.** `proxy_pass`, `grpc_transcode.target`, `fastcgi_pass` and `uwsgi_pass` all
> accept a named upstream, so FastCGI and uWSGI routes are pool members with the same load balancing,
> health checking, failure accounting and admission as an HTTP route. A backend address may be a unix
> socket (`unix:/run/php/php-fpm.sock`); such a backend has no URL, so `health_check.type = "http"`
> cannot probe it and that combination is a validation error — use `type = "tcp"`.

## Consistent-hash affinity

This affinity strategy is Beta/merged on post-v2.0.0 `main`; stable v2.0.0
does not accept it. L4 use additionally requires the `stream` build tag.

`strategy = "consistent_hash"` keeps requests that share a key on one backend
while the eligible backend set is stable — for session state held on one
instance, WebSocket reconnect locality, caches or shards. It is a generic
placement primitive: Jul does not parse any application protocol to find a key.

```toml
[[upstreams]]
name = "sessions"
strategy = "consistent_hash"
servers = ["10.0.0.1:8080", "10.0.0.2:8080", { address = "10.0.0.3:8080", weight = 2 }]

[upstreams.hash]
key = "cookie"          # client_ip | header | cookie
name = "session_id"     # the header or cookie name; not set for client_ip
fallback = "round_robin" # for requests without a usable key (default)
# algorithm = "rendezvous_v1" # the only mapping, and the default
```

| Key | Reads | Applies to |
| --- | --- | --- |
| `client_ip` | The canonical client address — the same identity access control and rate limiting use, so trusted-proxy policy applies unchanged. IPv4-mapped IPv6 is unmapped; the port never participates. | HTTP and stream (TCP/UDP) |
| `header` | Exactly one field line of the named header, surrounding whitespace trimmed, case preserved. Read from the request as forwarded, after the location's proxy header rules. | HTTP only |
| `cookie` | The first cookie with that name across all `Cookie` lines; surrounding double quotes removed. | HTTP only |

**Requests without a usable key** are placed by `hash.fallback`, never by
hashing an empty string. A key is unusable when it is absent or empty, longer
than 256 bytes (never truncated), sent on more than one header line, or — for
`client_ip` — when the forwarding chain from a trusted proxy was unusable and
the identity fell back to the proxy hop. `jul_upstream_affinity_keys_total{pool,status}`
counts `hashed`, `missing` and `invalid` requests; the key value itself is never
a label, log field or trace attribute.

**Placement.** Jul ranks the eligible backends for the key by weighted
rendezvous hashing (`rendezvous_v1`, [ADR 0021](adr/0021-consistent-hash-affinity.md))
and sends the request to the first. Nothing is stored per client. The mapping
depends only on the key, each backend's canonical identity and its weight —
not on list order, process, restart or platform — and is frozen by golden
vectors. A backend's identity is its canonical address (lowercased hostname,
canonical IP text, decimal port, or `unix:` path); a provider logical ID such as
a pod UID is not part of it.

- **Health, circuit and capacity decide eligibility first.** An ejected, open
  or saturated (`max_active_per_backend`) backend is skipped and the key goes to
  its next-ranked backend; when the preferred backend recovers its keys return
  to it.
- **Retries** walk the same order: each attempt takes the best untried eligible
  backend, under the ordinary retry rules.
- **Membership changes** move only the keys that must move: adding a backend
  moves about 1/(N+1) of keys onto it, removing one moves only its own keys, a
  weight change moves keys only to or from that backend, and a reordered or
  unchanged discovery result moves none. A backend whose address changes is a
  new identity, so its share of keys is re-placed. A failed or empty discovery
  resolve keeps the last-good set and therefore the mapping.
- **Weights** are proportional: a backend receives keys in proportion to its
  weight.
- **Stream routes** accept only `client_ip`. TCP places a connection once when
  it is established; UDP places a session when it is created, and its datagrams
  keep that backend for the session's life. A dial failure falls through to the
  next-ranked backend without re-dialling the failed one.
- **Changing** `hash.key`, `hash.name`, `hash.fallback` or `hash.algorithm`
  rebuilds the pool on the next successful reload, like a strategy change.

Two backends with the same canonical identity are a validation error in a
`consistent_hash` pool, because they would tie for every key.

## Admission and overload control

Console **Apps** provides backend circuit reasons. Opening an App now shows
effective resilience limits, active/pending work, ordinary and recovery-probe eligible backends, circuit
states and retry-budget allowance through the existing readback API. Zero
admission limits mean unlimited; an exhausted budget is distinct from a disabled
budget. Missing/failed live readback is unavailable, not healthy zero. Use the
linked Config editor for advanced authoritative policy editing, and the sizing
guide below for safe limits. No runtime retry or admission policy is changed.

`[upstreams.resilience]` bounds how much work the pool will accept. It answers a different question
from health checking: health decides *which* backend a request may go to, admission decides *whether*
the request is taken on at all.

```toml
[[upstreams]]
name = "api"
servers = [{ address = "10.0.0.11:8080" }, { address = "10.0.0.12:8080" }]

  [upstreams.resilience]
  max_active_requests    = 1000
  max_active_per_backend = 600
  max_pending_requests   = 100
  pending_timeout        = "2s"

  # Stateless: a location may override it.
  max_connections_per_backend = 256
```

| Key | Type | Default | Description |
| --- | ---- | ------- | ----------- |
| `max_active_requests` | int | `0` (unlimited) | Admitted logical requests, streams and connections for the whole pool |
| `max_active_per_backend` | int | `0` (unlimited) | Admitted logical requests per backend, applied as a **selection filter** |
| `max_pending_requests` | int | `0` (**no queue**) | How many requests may wait for a slot |
| `pending_timeout` | duration | `0` (context-bounded) | How long a request may wait before it is rejected |
| `max_connections_per_backend` | int | `0` (unlimited) | Physical sockets to one backend host, per transport |

Every default reproduces Jul's behaviour before these keys existed, so adding an empty block changes
nothing.

**`max_pending_requests = 0` means no queue, not an unlimited one.** An unbounded pending queue is
the out-of-memory failure this control exists to prevent, so it is deliberately not expressible. If
you want requests to wait, say how many.

**`max_active_per_backend` filters, it does not queue.** A backend already at its limit is simply not
a candidate for selection, so traffic moves to a backend with room. Queueing *inside* backend
selection would let one slow backend block requests that another backend could serve, and a request
holding a pool slot while waiting for a backend slot is a deadlock. When every eligible backend is at
capacity the request is rejected with `503`, and the reason is distinct from "no healthy backend"
because the two call for opposite responses.

Size the two limits together. If `max_active_per_backend` multiplied by the number of backends is
less than `max_active_requests`, the pool limit can never be reached: requests are rejected while the
pending queue sits empty. `jul lint` warns about exactly that, for static server lists.

### Requests versus sockets

`max_active_requests` counts **requests and streams**. `max_connections_per_backend` counts
**sockets**. Under HTTP/2, HTTP/3 and gRPC one socket carries many streams, so the request limit
normally binds first; under HTTP/1.1 and WebSocket the two move together.

| Client protocol | Counts against the request limit | Backend sockets | Which limit binds |
| --- | --- | --- | --- |
| HTTP/1.1, no keep-alive | +1 per request | +1 per request | both, in lockstep |
| HTTP/1.1 keep-alive | +1 per request | connections reused; idle ones count until they time out | either — sockets can bind while active requests are few |
| HTTP/2 | +1 per **stream** | typically 1 | request limit |
| HTTP/3 | +1 per **stream** | unaffected: the backend leg is still HTTP/1.1 or HTTP/2 | request limit |
| WebSocket (101) | +1 until the upgraded connection closes | +1 dedicated, hijacked, never pooled | both |
| Server-sent events | +1 for the response's lifetime | as HTTP/1.1 | request limit |
| gRPC unary | +1 per call | shared HTTP/2 connection | request limit |
| gRPC server, client or bidirectional streaming | +1 for the **whole stream lifetime** | shared | request limit |
| gRPC transcoding, unary and streaming | +1 per call or stream | shared | request limit |

A long-lived stream — a WebSocket, an SSE response, a gRPC stream open for hours — holds its slot for
its entire life. That is the point: a gateway with a thousand idle WebSockets is a thousand requests
busy, and a limit that released them at handshake time would report it as idle.

One detail that looks like a leak and is not: an upgraded connection ends when **both** directions
end. A backend that closes its half while the client's half is still open has not ended the tunnel,
so the slot is still held. It is released when the connection actually closes, or on error.

### `max_connections_per_backend`

The bound maps to Go's `MaxConnsPerHost`, the only lever that limits sockets without defeating
connection pooling and that honours the request context while a request waits for a dial. Idle
connections count toward it until they time out, so under keep-alive it can bind while the pool's
active request count is low.

It is **stateless** — a transport is built per route — so it may be set on the pool or on a location,
and the location wins. A location value of `0` inherits the pool's rather than meaning "unlimited":
every other zero in this configuration means "not set", and one field reading its zero the other way
would be a trap.

Two exceptions are worth knowing:

- **It does not apply to native gRPC or gRPC transcoding.** One HTTP/2 connection carries every
  stream there, so a socket bound would not bound concurrency. `jul lint` warns when it is set on
  such a route; use `max_active_requests` instead.
- **Health checks are exempt.** Probes are built on their own client, so a pool whose sockets are all
  busy serving traffic can still dial a probe and notice a backend recovering. Without the exemption
  a pool at its limit could never observe its way out of it.

### What a rejected request looks like

Overload is **`503 Service Unavailable` with a `Retry-After` header**, never `429`. A `429` says the
*client* sent too many requests; a saturated pool is not the client's fault, and `Retry-After` is
defined for `503`.

### Where admission sits

Admission is the innermost step, immediately around the upstream call. The consequences are
deliberate:

- a **cache hit never consumes a slot**, because it never reaches an upstream;
- a request blocked by the WAF or by authentication never consumes one either;
- background cache revalidation *does* consume one, because it really does call the upstream;
- under sustained overload Jul still pays full WAF and authentication cost for requests it then
  rejects. Counting exactly the work that reaches a backend is worth more than saving CPU on the
  rejection path.

This is also why `jul_http_requests_in_flight` and the pool's active count legitimately differ.

### Reload

All four keys are hot. The resolved policy is swapped into the live pool as an atomic pointer, and
the pool is **not** rebuilt — rebuilding would discard the very counters the limits govern. So:

- requests already in flight are never evicted by a lower limit; admission is an *entry* control, and
  the excess drains as those requests finish;
- while the pool is over the new limit, new arrivals are rejected or queued, and recovery is
  monotonic — the overshoot only ever shrinks;
- raising a limit takes effect immediately and wakes requests that are already queued.

`pending_timeout` may not exceed `global.shutdown_timeout`, which bounds handler-generation
retirement: a request allowed to wait longer than the retirement grace would outlive the transport it
is queued for. If a generation is forcibly retired, its queued requests are woken and rejected rather
than admitted onto a closed transport.

### Scope

The four admission keys are **pool-scoped only**. They are stateful — the counters and the queue have
exactly one owner — and a control is location-overridable only if it owns no shared state. A
`[servers.locations.resilience]` block accepts only the stateless controls, so a stateful key written
there is rejected at parse time rather than silently ignored.

`max_connections_per_backend` is the stateless one, and may appear in either place:

```toml
[[servers.locations]]
match = { type = "prefix", path = "/bulk/" }
proxy_pass = "http://api"

  [servers.locations.resilience]
  max_connections_per_backend = 32
```

A literal `proxy_pass = "http://10.0.0.5:8080"` target builds an unregistered pool of one that is
rebuilt on every published handler generation, so **its admission counters reset on a real reload**
but remain stable across a proven semantic no-op. Name the upstream if you need
that state to survive.

For a named upstream, reuse is deliberately exact. The registry key is
`(upstream name, scheme)` and the compatible pool shape also includes balancer
strategy, health-check configuration, discovery configuration and the resolved
pool-level `backend_tls` fingerprint. A change to any of those builds a new
pool generation. Within a compatible pool, a backend object is reused only for
the same `(provider logical ID, network, address)`; weight and resilience-limit
changes retune that object in place. A removed backend is not retained in a
side map, so re-adding it later starts with fresh state. This lets old requests
finish against their captured attempts without mutating a logically different
replacement, while intentional compatible reloads preserve circuit and
in-flight accounting.

### Sizing the limits

Every limit is **per replica**. Ten replicas with `max_active_requests = 100` admit up to a thousand
requests between them, so size from what one process should carry, not from the fleet total.

Start from what the backend can actually absorb. For PHP-FPM that is `pm.max_children`; for a
connection-pooled database it is the pool size. Admitting past that number does not add throughput —
it moves the queue somewhere Jul cannot see, bound or report.

`max_active_per_backend` multiplied by the backend count must reach `max_active_requests`, or the pool
limit is unreachable and requests are rejected with a backend-capacity error while the pending queue
sits empty. `jul lint` warns about this for static server lists. Under discovery it cannot: the
backend count is a runtime property, so the check is necessarily soft and the metric, not the
configuration, is the authority.

**`max_pending_requests` costs request-sized memory, not waiter-sized.** This is the number most
likely to be sized wrongly. Because admission is innermost, a parked request already holds a parsed
`*http.Request`, its header maps, any authentication claims and WAF context — the waiter structure
itself is a rounding error beside it. Measured on Jul's own test harness with a realistic request
(four headers including a bearer token):

| Parked requests | Heap | Per request |
| --- | --- | --- |
| 200 | ~1.5 MB | **~7.5 KB** |

So a queue of 200 is single-digit megabytes, and a queue of 10 000 is tens of megabytes of live heap
that cannot be reclaimed while the queue is full. Size it as a burst absorber, not a buffer.

### The accounting model in one place

Five quantities, never conflated:

| Symbol | Meaning | Bounded by |
| --- | --- | --- |
| `A_p` | Admitted logical requests, streams and connections per pool | `max_active_requests` |
| `A_b` | Admitted logical requests per backend | `max_active_per_backend`, as a selection filter |
| `Q_p` | Parked requests per pool | `max_pending_requests` |
| `C_b` | Physical sockets per backend host, per transport | `max_connections_per_backend` |
| UDP sessions | Per-listener UDP session table | `max_udp_sessions` |

Every protocol contributes to `A_p` the same way, for the whole life of its unit of work:

| Surface | One unit of work is | Held for |
| --- | --- | --- |
| HTTP/1.1, HTTP/2, HTTP/3 | one request or stream | the request |
| WebSocket (101) | the upgraded connection | until both directions close |
| Server-sent events | the streaming response | the whole response |
| gRPC unary and streaming | the call or stream | the stream's lifetime |
| gRPC transcoding | the call or stream | the call |
| FastCGI, uWSGI | the request | the request |
| L4 TCP stream | the **connection** | the connection |
| L4 UDP stream | *not admitted here* — see `max_udp_sessions` | — |

The last two rows are the asymmetry worth remembering: the **TCP cap is per pool** because TCP
connections map onto pool backends like any other request, while the **UDP cap is per listener**
because UDP sessions are listener-owned state reclaimed by idle eviction. Details in
[stream.md](stream.md#bounding-concurrency).

### Why two in-flight numbers disagree
`jul_http_requests_in_flight` and the pool's active count measure different things and will not match:

- the first counts **inbound requests** being served, including static files, redirects, cache hits
  and requests rejected by the WAF or by authentication;
- the second counts **admitted upstream work**, which is only the subset that reaches a backend.

A cache hit raises the first and never the second. Sustained overload raises the first while the
second sits pinned at its limit. Neither is wrong, and forcing them to agree would mean either
counting work that never happened or losing the ability to see it.

## Retry

Retry exists to route around one unlucky backend. Without a bound it does the opposite: with
`retry_attempts` unset Jul tries every distinct backend once, so a **total** outage multiplies
upstream load by the backend count at exactly the moment the upstream can least afford it. These
controls put a ceiling on that.

```toml
[upstreams.resilience]
retry_attempts        = 2
retry_deadline        = "3s"
retry_backoff_initial = "20ms"
retry_backoff_max     = "500ms"
retry_budget_percent  = 10
retry_on              = ["http_502", "http_503", "http_429"]
circuit_on            = ["http_500", "http_502", "http_503", "http_504"]
```

Every default reproduces transport-only behaviour: no cap beyond the backend count, no deadline
beyond the request context, immediate failover, no budget, and `retry_on` / `circuit_on` empty
(application HTTP statuses are neither retried nor counted against passive health unless opted in).
A complete runnable example is in
[`examples/application-outcomes/jul.toml`](../examples/application-outcomes/jul.toml).

### What is retried, and what is not

A retry needs **all** of these to hold. The first one that does not is the reason the sequence
stopped:

| Condition | Why |
| --- | --- |
| The failure is a transport error, or an HTTP status in effective `retry_on` | By default a status code is an answer (`retry_on` is empty); status retries are explicit opt-in over the closed set `http_500`, `http_502`, `http_503`, `http_504`, `http_429` |
| No response byte or informational header has reached the client | Forwarded `1xx` (`100`/`102`/`103`), `101` upgrades and committed bodies are never replayed |
| The method is retry-safe | `GET`, `HEAD`, `OPTIONS`, `TRACE`, `PUT`, `DELETE` (WebSocket upgrades never retry on application status) |
| The body is replayable | Absent, or rewindable via `GetBody` |
| The failure is not deterministic | A TLS identity mismatch is the same mismatch everywhere |
| The client has not cancelled | Nobody is waiting for the answer |
| Attempts remain | `retry_attempts` |
| Deadline and `Retry-After` envelope permit it | Enough `retry_deadline`/request deadline remains, and any valid `Retry-After` fits within `retry_backoff_max` (or the `5s` default cap) and remaining deadline |
| An untried eligible backend exists | Retrying the backend that just failed is not failover |
| The budget allows it | `retry_budget_percent` |

**`POST` and `PATCH` are never retried**, even with a replayable body. `GetBody != nil` proves the
request *can* be sent again; it does not prove that doing so is safe. A connection-level error does
not prove the backend did not accept the request, commit it and die before answering.

**`Retry-After` is a bounded lower bound, never an unbounded sleep.** When any HTTP status selected
by `retry_on` (`500`, `502`, `503`, `504`, or `429`) carries a valid RFC 9110 `Retry-After` header
(non-negative integer seconds or an HTTP-date within 24h), Jul combines it with local jittered
backoff as `max(local_backoff, retry_after)`.
Past dates and `0` act as a `0s` floor. Malformed, duplicate or out-of-range (`> 24h`) headers fall
back to local configured backoff. If a valid `Retry-After` exceeds explicit `retry_backoff_max` (or
`5s` when `retry_backoff_max` is unset) or leaves no room before the remaining `retry_deadline` /
request deadline, Jul suppresses the retry (`retry_after_exceeded`) *before* spending retry budget or
discarding the response, returning the backend's status and headers intact.

**Keep-versus-abandon ownership.** When retry cannot proceed while an application response is in hand
(for example `POST`, forwarded `103 Early Hints`, attempt cap, no untried peer, `Retry-After`
exceeded, rewind failure or spent budget), Jul retains and streams that response intact. After the
scheduling checks pass and Jul reserves budget, it records the attempt's health verdict, closes the
discarded body synchronously and releases the backend slot. Just before dispatch, Jul checks the
current budget window and percentage again. If an expired window or a tighter policy removes the
allowance after the response was discarded, Jul returns a gateway error with
`retry_budget_exhausted` and releases any acquired peer and probe slots.

**Failover never downgrades.** A backend whose scheme does not match an `https` route is refused
rather than dialled, and the refusal is terminal — retrying into the next plaintext backend would be
the same downgrade one hop later.

### Passive-health attribution

#### Passive-health quick reference

Backend connect/reset/read/write failures, transport timeouts and malformed
protocol exchanges count against passive health. Client cancellation, caller
deadlines, Jul-owned retry deadlines, admission/policy failures and route-level
TLS identity rejection stay neutral. Local file-descriptor exhaustion
(`EMFILE`/`ENFILE`/`WSAEMFILE`) is neutral `proxy_overloaded`, not an unhealthy
backend.

An HTTP status is success by default, neutral when selected only in `retry_on`,
and failure when selected in `circuit_on`, independently of retries. A neutral
half-open attempt returns its probe slot without closing or reopening the
circuit. Verify the bounded reason and attempts with `jul diagnose` for the
request; do not infer circuit health from the client-facing status alone.

#### Protocol attribution reference

Every pooled adapter classifies an attempt before mutating shared passive
health. The classifier owns one bounded reason and one explicit circuit
consequence; adapters do not infer ownership after calling `MarkFailure`.

| Attempt result | Passive-health consequence |
| --- | --- |
| Inbound client cancellation, caller deadline or downstream stream termination | Neutral; release in-flight state and return any half-open probe allowance |
| Jul-owned retry deadline, admission or local replay/policy failure | Neutral; never evidence against a backend |
| Dial refused locally because Jul or the host is out of file descriptors (`EMFILE`/`ENFILE`, Windows `WSAEMFILE`) | Neutral, reason `proxy_overloaded`; the request still fails, but healthy backends are not ejected for Jul's own exhaustion |
| Backend connect failure, reset, read/write failure or transport timeout | Failure; increment the passive circuit and open it at `max_fails` |
| Malformed FastCGI/uWSGI or backend protocol exchange | Failure |
| Route-level TLS chain/name/SNI/explicit-peer-identity rejection | Neutral for the shared pool, because another route may use a different trust policy; the request still fails closed |
| HTTP response status (`500`/`502`/`503`/`504`/`429`) | Success by default when unselected; Neutral when listed only in `retry_on` (so retryable error statuses never falsely close a `HALF_OPEN` probe); Failure (`upstream_application_failure`) when listed in pool `circuit_on`, independent of `retry_on`. Include `http_429` in `circuit_on` only with workload evidence, because `429` often reflects caller or shared service quotas |
| Forward-auth `2xx` and `401`/`403` | Valid authorization decisions: `401`/`403` are never retryable and never count as circuit failures; `500`/`502`/`503`/`504`/`429` follow the pool's `retry_on`/`circuit_on` policy and always fail closed |
| JWKS `200`, non-`200` and invalid payload | `200` with valid keys records Success; `500`/`502`/`503`/`504`/`429` follow `retry_on`/`circuit_on`; unselected non-`200` and invalid/oversized `200` payloads fail refresh and record Neutral (never crediting a half-open recovery on a failed key refresh) |
| Native gRPC application status | Success after the response stream completes; application status is not transport failure |
| Transcoded gRPC `Unavailable`, backend `DeadlineExceeded`, `Internal`, `Unknown` or `DataLoss` | Backend protocol failure; other application statuses are successful exchanges |
| Active pool health probe failure | Separate pool-level unhealthy verdict; route-level trust overrides do not weaken the probe's configured pool policy |

The same contract is used by HTTP (including Unix sockets), native gRPC,
transcoding, FastCGI, uWSGI, forward-auth dependencies and L4 TCP dialing.
Neutral half-open attempts return their probe slot without closing or reopening
the circuit; the next real result decides recovery.

Transcoded streaming calls retain the Jul-owned context passed to
`grpc.NewStream` and classify terminal errors against that context. They never
use `grpc.ClientStream.Context()` for ownership: grpc-go cancels that derived
context when a stream terminates, including after a genuine backend status such
as `Unavailable`. The preserved inbound context takes precedence for proven
client cancellation/deadline; otherwise a concrete backend terminal status
observed while the Jul-owned context is live keeps its backend classification.
The stream's `retry_deadline` bounds its one non-retried attempt.

The cross-protocol audit below is the normative adapter matrix. **N** means
neutral, **F** means passive-health failure, **S** means passive-health success,
and **—** means the adapter does not interpret that event. “Jul timeout” means
the overall retry/admission/policy lifetime, not a backend transport inactivity
timeout.

| Event | HTTP / Unix | Native gRPC | Transcoded gRPC | FastCGI / uWSGI | Auth dependency | L4 stream |
| --- | --- | --- | --- | --- | --- | --- |
| Client cancellation / downstream write termination | N | N | N | N | N | — (relay close is not a passive result) |
| Client deadline | N | N | N | N | N | — |
| Jul retry/admission/policy timeout | N | — | N | N | N | — |
| Backend connect failure | F | F | F | F | F | F |
| Backend transport inactivity timeout | F | F | F | F | F | F during dial |
| Route-level TLS identity/trust failure | N | N | N | — | N | — (TLS passthrough) |
| Backend reset/read/write failure | F | F | F | F | F | — after a successful dial |
| Backend protocol error | F | F | F for the bounded backend-failure code set | F | F | — |
| HTTP application status, including 5xx | S after complete body (F if status in `circuit_on`) | — | — | S after complete exchange | S for valid decisions; F if status in `circuit_on`; N for unselected non-200 / invalid JWKS | — |
| gRPC application status | — | S after complete stream | S except `Unavailable`, backend `DeadlineExceeded`, `Internal`, `Unknown`, `DataLoss` | — | — | — |
| Successful exchange | S | S | S | S | S | S on successful backend dial |

Active health checks intentionally retain their separate pool-level hysteresis
and trust policy; they do not call the passive attempt seam. Discovery updates
membership and preserves compatible backend objects but does not manufacture
success or failure results. Admin/control-plane code has no additional direct
consumer of `upstream.Pool` beyond the auth dependencies listed here.

The transcoder connection cache uses `(scheme, network, address, logical
workload ID)` as its key. One cache lock serializes active-to-retired moves,
same-identity promotion, expiry and closure; dialing occurs outside that lock
and a losing same-identity speculative dial is closed. Retired generations have
separate composite keys, so address reuse (`A → B → A`) cannot return a
connection across workloads or let stale retirement delete the replacement.
They remain reachable only for the fixed retirement grace and are removed by
the level-triggered eviction worker or `Close`. A transcoder owns at most 256
retired connections: if hostile logical-identity churn reaches that ceiling,
the oldest retired generation is closed before its grace expires. This bounds
memory and socket retention while preserving the full grace window during
ordinary churn; the active generation is never selected for early closure.

### The deadline dominates

`retry_deadline` bounds the **whole sequence**, not each attempt: the effective deadline is
`min(request deadline, start + retry_deadline)`, and every attempt and every backoff sleep runs under
it. A retained HTTP/FastCGI/uWSGI response keeps that context until its body or protocol exchange
finishes; returning response headers does not silently cancel the attempt deadline. Three attempts
against a three-second deadline take at most three seconds, not nine.

Backoff doubles from `retry_backoff_initial`, clamps at `retry_backoff_max`, and applies **full
jitter** — the delay is drawn uniformly from `[0, interval)`. Half-jitter would halve the spread for
no benefit, and spread is the entire point: every client of a backend that just died otherwise
computes the same interval and returns together, turning failover into a synchronised second wave.

If the remaining deadline leaves no room to sleep *and* attempt, the sequence stops instead of
sleeping. Waking up at the deadline only converts a failure into a slower failure.

### The budget is what actually bounds amplification

`retry_attempts` caps one request. It does nothing about a thousand requests all retrying at once,
which is the case that takes an upstream down. `retry_budget_percent` bounds the aggregate: over a
trailing window, retries are permitted while

```text
retries < floor(primaries * retry_budget_percent / 100) + 3
```

so upstream load is bounded at `(1 + p/100) ×` client load plus a small floor — **1.1× at `p = 10`**,
against up to `3×` for an unbudgeted `retry_attempts = 3`. Primary attempts accrue automatically, so
nothing needs to report success.

The floor of three free retries exists so a pool with almost no traffic can still fail over. Without
it the first request after an idle period would be unretryable, which is precisely when a stale
pooled connection is most likely.

Two properties worth knowing before tuning it:

- **The window is not reset by a reload.** The counters live on the pool and a policy change swaps
  only the percentage. Resetting would hand out a fresh burst of retries, and a reload during an
  incident is the least appropriate moment to forgive the retry load that helped cause it.
- **Two locations sharing a pool share one budget window.** `retry_attempts` is location-overridable
  while the budget is not, so a location configured to retry aggressively can consume the allowance
  of a conservative one. This is correct — the budget protects the shared backend, not the route —
  and it is stated here because it is surprising.

### Scope and the deprecated spelling

`retry_attempts`, `retry_deadline`, `retry_backoff_initial`, `retry_backoff_max` and `retry_on` own no
shared state, so a location may override them. For numeric and duration fields, `0` **inherits**
rather than meaning "unlimited" — the same rule `max_connections_per_backend` follows. For `retry_on`,
omitting the key in `[servers.locations.resilience]` inherits the pool's `retry_on` list, writing an
explicit `retry_on = []` **disables** application-status retries on that location while keeping
transport failover and pool `circuit_on` intact, and writing a non-empty list replaces the pool's list
for that location. `retry_budget_percent` and `circuit_on` own pool-wide state, so they are
pool-scoped and rejected at location scope.

`proxy_retries` is the deprecated spelling of `retry_attempts` under `[[servers.locations]]`. It
remains valid, because Jul rejects unknown TOML fields strictly and deleting a live spelling would
turn working configurations into startup and reload failures. Setting both on one location is a
validation error rather than a precedence rule: two names for one control that quietly disagree is
how a configuration comes to mean something its author did not intend. Removal is scheduled for the
next major release.

### Rollout and rollback for `retry_on` and `circuit_on`

#### Verify retries for one request

Enable access logging and send a request with a known `X-Request-ID`. A reader
needs `status:read` and `observability:read`. Inspect that request's upstream
attempts with the native Diagnose walkthrough:

```sh
jul diagnose --endpoint http://127.0.0.1:9090 --token-file ./reader.token \
  --host example.test --path /api/ --request-id retry-1
```

Compare `Attempt` entries and `Responded` with the serving target and request
ID. Several attempts prove a retry was observed for that request, not merely
configured. Missing access evidence is not proof of no retry. See
[First use](ask-jul.md#first-use) for sending and correlating the request.

#### Canary rollout

Both keys are default-off. Enable them on a single canary replica first, always paired with a finite
`retry_budget_percent` (for example `10`) and `retry_deadline` (for example `2s`):

1. **Canary enablement:** add `retry_on = ["http_503"]` (and, where sustained replica-local `5xx`
   warrants ejection, `circuit_on = ["http_500", "http_502", "http_503", "http_504"]`) and hot-reload.
   In-flight requests keep their frozen request-local `retry_on` snapshot, while shared circuit-breaker
   updates check the live `resilience.Policy` when results arrive without rebuilding the pool or
   resetting the retry-budget window.
2. **Abort thresholds:** roll back immediately if `jul_upstream_retry_attempts_total` exceeds the
   configured `(retry_budget_percent / 100)×` primary rate plus floor, `jul_upstream_backends_eligible`
   drops below required serving capacity, route p99 (`jul_http_request_duration_seconds`) regresses
   past the route's latency budget, or route `5xx` (`jul_http_requests_total`) rises relative to peers.
3. **Hot rollback:** set `retry_on = []` and `circuit_on = []` on the upstream pool and remove or set
   `retry_on = []` on any `[servers.locations.resilience]` blocks that overrode `retry_on`, then reload.
   New requests revert immediately to transport-only classification, and late responses from requests
   that started before rollback no longer trip `circuit_on`. Any backend whose circuit already opened
   under the previous policy completes its bounded `fail_timeout` cooldown and `HALF_OPEN` probe
   recovery (`circuit_half_open_probes`) without stranding slots or resetting ordinary transport circuit
   and retry-budget counters.

## backend_tls

`backend_tls` is the **outbound** TLS policy. It is a different key from the
inbound `[servers.tls]` block on purpose: `tls` already means *inbound*
termination under `[[servers]]`, and one key with opposite directions in two
places is a mistake waiting to happen.

| Key | Type | Default | Description |
| --- | ---- | ------- | ----------- |
| `ca_file` | string | — | PEM bundle of trust roots. Consulted only when `ca_mode` selects it. |
| `ca_mode` | string | `system` | `system`, `system_and_file`, or `file_only`. |
| `client_cert` / `client_key` | string | — | Client certificate presented to the backend. Both or neither. |
| `server_name` | string | derived | The name the backend certificate is verified against, and the SNI value sent. |
| `min_version` | string | `1.2` | `1.2` or `1.3`. |
| `peer_identities` | []string | — | Prefixed identities (`dns:`, `uri:`) required of the backend certificate, in addition to standard verification. |
| `insecure_skip_verify` | bool | `false` | Disables verification. `jul lint` reports this as an **error**. |

Without a `backend_tls` block an `https://` backend is verified the way any Go
client verifies: the platform trust store, and the hostname from the target.
The block exists for everything that needs more — a private CA, a client
certificate, an SNI that differs from the dial address, or an explicit identity.

## Trust roots

`ca_mode` is an **explicit enum and is never inferred from the presence of
`ca_file`**:

| Mode | Meaning |
| --- | --- |
| `system` *(default)* | The platform trust store only. A `ca_file` set under this mode is a configuration error, not a silent no-op. |
| `system_and_file` | The platform trust store **plus** `ca_file`. |
| `file_only` | `ca_file` **replaces** the platform store. |

Inference is unrevertable: if the presence of `ca_file` implied augmentation,
changing that later to replacement would silently alter which backends verify,
with no error anywhere. An explicit enum makes the choice reviewable.

`file_only` is the stricter setting: a backend signed by a public CA will fail,
which is usually what you want for a purely internal service.

## Client certificates (mutual TLS)

```toml
[upstreams.backend_tls]
client_cert = "/etc/jul/client.pem"
client_key  = "/etc/jul/client.key"
```

Both are required together; either alone is a validation error. The pair is
parsed when the configuration is prepared, so a mismatched certificate and key
fail the reload rather than the first request. The key is read, parsed, and its
bytes dropped: it is never logged, never projected into the Console, and never
represented in status output — not even as a digest.

Protect the key file with `0600` permissions and a service-owned directory, as
with any private key ([deployment.md](deployment.md)).

## The verified name

`server_name` sets both the SNI value and the name the certificate is checked
against. When it is omitted, the name is derived from the configured logical
target — the upstream name or the literal host — with any port removed.

This matters most for a **discovery-backed** pool. Discovery returns addresses;
addresses are dial destinations only. The configured logical name stays the
verified identity, so a compromised registry that returns an attacker's address
cannot also choose the name that address is verified against — the handshake
fails instead.

An IP-literal target with no `server_name` is verified against the certificate's
IP SANs under Go's standard rules. If your backend certificate carries a DNS
name rather than an IP SAN, set `server_name` explicitly.

## Peer identities

Standard verification proves the certificate chains to a trusted root and
carries the expected name. `peer_identities` additionally requires the
certificate to carry one of a set of identities:

```toml
peer_identities = ["dns:inventory.internal", "uri:spiffe://example.org/inventory"]
```

- Entries are **prefixed** (`dns:`, `uri:`) from the first release, so future
  identity types are additive rather than ambiguous.
- Identities are **ORed** — matching any one is enough.
- The check runs **after** standard verification, never instead of it. A
  configuration cannot use an identity check to skip chain validation.
- Matching is exact, using the certificate's own SAN semantics. There is no
  regex, no substring matching, and no invented wildcard grammar; a wildcard in
  a certificate is matched by the certificate's own rules.

## Disabling verification

```toml
insecure_skip_verify = true   # jul lint: ERROR
```

This disables **peer verification only** — the connection is still encrypted,
but Jul no longer knows who is on the other end, which is the property that
matters. It exists as an emergency path, and it is treated accordingly:

- `jul lint` reports it as an **error**, so the command exits 1 even without
  `-strict`.
- The server logs one warning per affected backend at startup.
- The Console security projection counts the affected policies.
- `Validate()` still accepts it, because a field whose only purpose is opting
  into an insecure mode cannot be a validation rejection — it would be unusable.

Two combinations *are* hard errors, because they are self-contradictory:
`insecure_skip_verify` with `peer_identities` (nothing can be proven about a
peer that was never verified), and with a non-`system` `ca_mode` (trust roots
that would never be consulted).

No metric label ever carries an upstream name, so the count is bounded even
when the names are not.

## Where the policy may be declared

The same block, with the same meaning, appears in two places:

| Place | Applies to |
| --- | --- |
| `[upstreams.backend_tls]` | Every route that reaches this pool over TLS |
| `[servers.locations.backend_tls]` | That one route, whether it targets a pool, a literal `https://` address, native gRPC over TLS, or a TLS transcoding target |

When both exist, **the location's policy applies to that route** and `jul lint`
reports the override so it is never silent.

A `backend_tls` block on a route whose backend is *not* reached over TLS is a
validation error rather than a no-op: an operator who writes one believes the
backend is verified, and a silently inert security policy is worse than a
rejected configuration.

## What enforces the policy today

| Consumer | Status |
| --- | --- |
| HTTP reverse proxy (named pools and literal `https://` targets, including WebSocket and streaming upgrades) | **enforced** |
| Native gRPC passthrough | **enforced** |
| gRPC-JSON transcoding, including the reflection fetch | **enforced** |
| Active health probes | **enforced** — see [Health checks and backend trust](#health-checks-and-backend-trust) |

The HTTP proxy builds one `http.Transport` per handler generation from the
resolved policy, so a policy change produces a new connection pool: a request
admitted after the change cannot reuse a keep-alive or HTTP/2 connection
established under the previous trust, and the retiring generation closes its
idle connections when it retires. Requests already in flight finish on their own
connection, which is the generation drain contract rather than an abrupt cut.

A route configured for `https` never dials a plaintext backend, and a TLS gRPC
route never falls back to cleartext h2c. No retry, failover or discovery result
may downgrade the connection; the request fails instead.

For gRPC the policy's TLS config advertises `h2` explicitly, because those
transports speak HTTP/2 only — a backend that negotiated `http/1.1` would break
gRPC framing. The transcoder's connection cache lives on the transcoder, which
is rebuilt with its handler generation, so a policy change produces fresh
connections rather than reusing ones established under the previous trust.

### Failure categories

A backend-trust failure is logged with a bounded `tls_failure` category
alongside the usual proxy error, so it can be grepped and later counted without
the raw error, host, certificate subject or file path becoming a label:

`unknown_authority` · `hostname_mismatch` · `peer_identity_mismatch` ·
`client_certificate` · `certificate_expired` · `certificate_invalid` ·
`tls_version` · `tls_handshake` · `tls_other`

## Reload behaviour

`backend_tls` is **hot reload**, and that classification was earned rather than
assumed: every consumer demonstrably rebuilds from the candidate policy.

- The HTTP proxy, native gRPC and the transcoder build their clients with the
  handler generation that owns them.
- The **resolved policy's fingerprint is part of the pool's identity**, so a
  changed policy rebuilds the pool and with it the probe client. Because the
  fingerprint digests file *contents*, rotating a certificate in place — with no
  configuration edit at all — is detected and applied on the next reload.

A malformed policy fails while the candidate is prepared, so the reload aborts
before anything is published rather than leaving a backend unverifiable.

The classification is conditional on the **backend set**, not on the listener
set:

| Change | Verdict |
| --- | --- |
| Adding a pool or route that carries a policy | applies on this reload — there is no running client to strand |
| Removing one | applies on this reload |
| Editing the policy of a pool or route that survives the reload | restart required |

Trust material is registered as secret-bearing from the first release, so the
lifecycle fingerprint digests the **contents** of `ca_file`, `client_cert` and
`client_key`. Rotating a certificate in place, without editing the
configuration, is therefore detected correctly — even while the action remains a
restart. Detection and action are separable, and getting detection right early
costs nothing. See [reload-semantics.md](reload-semantics.md).

## Member maintenance

Add `maintenance` to one static member to take it out of rotation before you
patch or restart it:

```toml
[[upstreams]]
name = "app"
servers = [
  "10.0.0.11:8080 maintenance",
  "10.0.0.12:8080",
]
```

The table form is `{ address = "10.0.0.11:8080", maintenance = true }`.

**Who writes it.** The intent lives in configuration, so it follows the
configuration authority you already use. A file-owned node: edit the file and
reload. A managed node: use **Apps → Drain / Resume** in the Console, or the
`upstream_set_member_maintenance` patch operation, then review and apply:

```json
{ "op": "upstream_set_member_maintenance", "upstream": "app",
  "address": "10.0.0.11:8080", "maintenance": true }
```

Because it is configuration, it survives restarts and unrelated reloads, and
rolling back to an earlier revision restores that revision's intent.

**Walkthrough.**

1. Apply the drain. From that moment no new request, retry, queued request or
   affinity key is sent to the member; hashed keys move to the remaining members
   and return after you resume.
2. Watch the member in **Apps** or `GET /api/v1/upstreams`:
   `state` is `maintenance` and the in-flight count counts the
   exchanges admitted before the drain that are still running. If the member
   serves through multiple transport schemes, the count is summed across those
   schemes; a blank state means their live states disagree. Do not stop a
   member with unknown state. Diagnose (`POST /api/v1/diagnose`) can
   explain selection eligibility, but is not a drain-completion counter.
3. Confirm `safe_to_stop = true` from the process-local member drain endpoint described below, then stop or patch the instance. An absent observation is not zero.
4. Remove `maintenance` (or choose **Resume**). The member keeps its identity,
   in-flight accounting and circuit history. Resume does not override health
   checks or an open circuit.

**Limits.**

- Graceful maintenance itself never cuts an admitted exchange. Long-lived
  requests can keep the count above zero indefinitely. Bounded observation also
  never closes traffic. Forced termination is a separate, authenticated operation.
- If every member is in maintenance, requests fail with the same gateway error as
  a pool with no eligible backend. Jul never falls back to a drained member.
- A pool rebuild or member replacement invalidates the process-local operation.
  Earlier admitted traffic from qualified static HTTP pools remains visible in
  the member-drain count; a new generation cannot force close those retired
  owners. Wait for them to finish. Discovery history is excluded as described
  below.
- Active health checks keep probing a drained member.
- Static members only: it is rejected with `[upstreams.discovery]`, and the
  drained address must be listed once in the pool.
- Qualified for HTTP reverse-proxy pools. Configuration rejects maintenance
  on pools also used by L4 `[[stream]]`, FastCGI, uWSGI or gRPC transcoding;
  those consumers are outside this tranche.
- The state is per Jul process. Drain each instance of a fleet separately.

### Bounded observation and explicit forced termination

`maintenance = true` is the only durable drain setting. Jul never reads a
termination deadline from TOML, never carries one across restart, and never
infers permission to close traffic from a timeout. The runtime operation exists
only for a currently published static HTTP member of a named pool on one Jul
process. In-flight evidence aggregates its serving HTTP and HTTPS pools.

1. Apply maintenance as above, and retrieve `GET /api/v1/upstreams/app/member-drain?address=10.0.0.11%3A8080` using the local admin API. The response has an opaque `generation`, `state`, `in_flight`, `safe_to_stop`, `force_supported` and completion counters. Missing/stale evidence is not permission to stop.
2. With `config:apply`, POST the following to `/api/v1/upstreams/app/member-drain`. Substitute the current generation. `drain_timeout` is a positive Go duration of at most 24 hours.

   ```json
   {"address":"10.0.0.11:8080","generation":"<generation>","mode":"observe","drain_timeout":"30s"}
   ```

3. Poll GET until `state` is `complete` or `incomplete`. `remaining_ms` is present while an operation is waiting or closing. An incomplete result records failure to meet the deadline, even if a later GET proves zero traffic. Do not equate time elapsed with safe-to-stop.
4. A separately authorized force operation uses `"mode":"force"` and `"confirm_force":true`. It additionally requires `upstream:force-drain` (not granted to predefined operator/viewer roles) and authenticated access. After the wait Jul aborts owned HTTP request/response streams individually and uses the existing WebSocket close owner (1001 Going Away when applicable), with a shared one-second protocol grace and two-second absolute closing budget. The count of targeted completions is not a claim of clean WebSocket handshakes. No H2/H3 physical connection should be closed to drain one stream.
5. To escalate a terminal incomplete or cancelled observation without resuming the member, explicitly authorize force as in step 4 and include the previous observation's `operation` token. This compare-and-swap creates one new operation; retrying the same request cannot extend or re-arm it. A stale token or an active observation is rejected.
6. Cancel a waiting operation with `{"address":"...","generation":"...","mode":"cancel","operation":"..."}`. Once closing starts, cancellation cannot undo closure already initiated. Unrelated reloads do not extend the deadline, and identical operation requests return the same operation. Resume through the configuration authority to change the maintenance generation; a new operation uses newly read evidence.

Terminal outcomes appear in the runtime log as `upstream member drain outcome`,
correlated by operation ID with the administrative authorization audit; the runtime
outcome omits raw addresses and session identifiers.

The Console Apps member detail presents observation, explicitly confirmed force,
and cancellation where authorized. Automation can use the same versioned API
rather than relying on GUI state. File-owned operators publish maintenance by
editing/reloading the file and initiate the runtime operation only after
publication; the operation does not edit the file. Boot and rollback do not
restore a previous destructive deadline. Native dedicated gRPC, L4, FastCGI,
uWSGI and transcoding forced closure are not qualified. Jul rejects bounded
status and operations (no safe-to-stop claim) for a logical pool name if any
published generation in this process used discovery, native dedicated gRPC,
named forward-auth or named JWKS. Discovery refresh can remove an admitted
member from the installed list before conversion to static configuration;
auth and native gRPC lack qualified terminal attempt ownership. This exclusion
covers mixed consumers and both HTTP/HTTPS schemes, survives reload,
replacement and removal/re-addition, and clears only with process restart.
Aborted builds do not introduce an exclusion. Ordinary maintenance and health
probes retain their existing behavior; unknown drain evidence is not permission
to stop an instance. The NGINX
importer does not translate runtime force operations. See the [local file-owned
example](../examples/bounded-member-drain/README.md) for a two-member pool with
separate observation and force principals.

## Primary and standby members

Add `backup` to a static member to keep it idle while any primary can serve:

```toml
[[upstreams]]
name = "app"
servers = [
  "10.0.0.11:8080",
  "10.0.0.12:8080",
  "10.0.0.20:8080 backup",
]

[upstreams.health_check]
enabled = true
path = "/healthz"
```

The table form is `{ address = "10.0.0.20:8080", backup = true }`. Every member
without the option is a primary, and a pool needs at least one.

**Selection.**

- Primaries receive all new selections while at least one is *eligible*: not in
  maintenance, passing its active health check and admitted by its circuit.
- With no eligible primary, standby members receive them. With no eligible
  member at all, requests fail with the usual gateway error.
- The pool's `strategy`, including `consistent_hash`, applies inside whichever
  group is serving. Affinity keys move to standby on failover and return to
  their primary on failback.
- **Saturation is not failure.** Primaries that are all at
  `max_active_per_backend` answer as a full pool does; requests do not spill to
  standby.
- A retry that the policy already permits may use a standby once every eligible
  primary has been tried.
- A recovering primary takes its half-open probes; while those slots are in use,
  other requests continue on standby.

**Failover and failback** are automatic and affect new selections only.
Admitted requests, streams and upgraded connections finish where they started.
Without a health check, a dead primary is detected by live-traffic failures, so
some requests can fail before the circuit opens. A member that keeps passing and
failing moves traffic each time; tune `healthy_threshold`,
`unhealthy_threshold` and `fail_timeout` if that happens.

**Observing it.** Members report `backup`, and a pool that has standby members
reports `serving_group` as `primary`, `standby` or `none` in
`GET /api/v1/upstreams` and **Apps**. For a name shared by multiple serving
schemes, the name-scoped view reports the most degraded group; inspect each
scheme in the resilience API for its own state. Diagnose and eligibility
counts exclude standby members while a primary group is serving, even when
the primaries are at capacity. A partial Diagnose membership view cannot
establish standby eligibility. Individual health and circuit state remain
independent of group selection.

**Changing roles.** Adding or removing `backup` applies on reload and keeps the
member's identity, in-flight accounting and circuit history. It combines with
`maintenance`.

**Limits.** Static members only: `backup` is rejected with
`[upstreams.discovery]`, and the address must be listed once. Groups are two
levels only, without priorities or weighted splitting between them. The pool's
`backend_tls` policy applies to both. Qualified for HTTP reverse-proxy pools;
configuration rejects these roles on pools also used by L4 `[[stream]]`,
FastCGI, uWSGI or gRPC transcoding. Dedicated gRPC qualification is separate.

## Dynamic HTTP fallback

Set `fallback_upstream` on a DNS or Kubernetes HTTP primary to use one
exclusive static pool when no primary is eligible. No spill on capacity,
no cross-pool retries, and no caching. Failback requires five seconds of
continuous primary readiness. Trust both origins with route credentials and
bodies.

### Selection and recovery

Set `fallback_upstream = "reserve"` on a named DNS A/AAAA or Kubernetes HTTP
pool to use a separate static pool when the discovered primary cannot take
new work. The string is an exact upstream name; omitting it disables the
relationship. Kubernetes needs a build with the `kubernetes` capability and
explicit [authoritative empty
membership](service-discovery.md#authoritative-empty-membership) if a complete
zero-ready EndpointSlice list should withdraw installed members. A DNS error,
missing record or failed EndpointSlice page keeps the installed set. Retained
members that are still eligible continue serving.

The two pools have independent health checks, circuits, affinity and capacity.
The selection is for **new requests**, not a handoff of active exchanges.

| What Jul observes | What happens to a new request |
| --- | --- |
| Primary eligible; no guard active | Use the primary. |
| No primary eligible; fallback eligible | Admit to the fallback; start the guard on a successful claim. |
| Primary recovered less than five continuous seconds ago | Stay on the eligible fallback; circuit-authorized primary probes can test recovery. |
| Fallback unavailable while the primary stabilizes | Use an eligible primary without clearing the guard. |
| Primary eligible with a closed circuit for five continuous seconds | Return new traffic to primary. |
| Neither eligible | Jul returns `503 Service Unavailable` without attempting an origin. |

Capacity exhaustion does not release an otherwise eligible pool. An application
error, denied retry or non-replayable request does not switch pools. Any
permitted retry stays in the pool that admitted the request. On paired routes,
an HTTP/2 or HTTP/3 WebSocket Extended CONNECT client receives the selected
origin's non-success final response, including an origin `Retry-After` and
body. A refusal never opens a tunnel: an invalid success or `101` handshake
still yields a Jul `502`.

The fixed guard uses monotonic time, resets its recovery window when ordinary primary
eligibility is lost and does not send extra probes. It survives reloads that
reuse the same pair; removing or replacing the pair or restarting the process
discards it. Existing connections to the fallback do not move when primary
recovers. On a reload that reuses the static fallback pool, removing a member
blocks new attempts to it after cutover, even from a queued request or an
in-flight request eligible to retry. An attempt already claimed is not
interrupted. Requests from an older configuration cannot use newly added
or re-added static members. Removing or replacing the pair leaves already
claimed attempts intact but stops further retry attempts from that pair.
This dispatch rule does not bypass [application-sharing
retirement](specs/application-sharing.md) (§8.4): changing
the written fallback relationship, member configuration or backend TLS policy
is an uncertain route destination change.

### Configure and verify

The [Compose lab](../examples/dynamic-http-fallback/compose.yaml) runs
Jul with real Docker DNS and two independent origins. Run from the repository
root on Linux with Docker Compose and the supported Go toolchain:

```bash
lab=$(mktemp -d)
export JUL_DEMO_BIN="$lab/jul"
CGO_ENABLED=0 go build -o "$JUL_DEMO_BIN" ./cmd/jul
"$JUL_DEMO_BIN" check --config examples/dynamic-http-fallback/jul.toml
docker compose -p jul-http-fallback-lab -f examples/dynamic-http-fallback/compose.yaml up --wait
cd examples/dynamic-http-fallback
host=$(docker compose -p jul-http-fallback-lab port jul 8080)
curl -sS "http://$host/"  # primary
docker compose -p jul-http-fallback-lab stop primary
# Repeat after the primary has failed its health check: 503, Retry-After: 30, fallback
curl -si "http://$host/"
docker compose -p jul-http-fallback-lab start primary
# First fallback, then primary after discovery, health and stabilization:
curl -sS "http://$host/"
docker compose -p jul-http-fallback-lab stop primary reserve
# After the final probe confirms loss, Jul returns HTTP 503:
curl -si "http://$host/"
docker compose -p jul-http-fallback-lab down
rm -- "$JUL_DEMO_BIN"
rmdir -- "$lab"
```

The lab uses an isolated Docker network, a loopback host port, and a disposable
local version key. The maintenance origin returns `503`, `Retry-After: 30`,
and a `fallback` body. Its separate `/ready` endpoint returns `200` to keep
the origin eligible for new work while it serves maintenance responses. Jul
passes the public response through; it is neither an availability guarantee
nor a successful business transaction.

### Trust and rollback

Both named pools must use the same `http` or `https` route scheme. For a
remote origin use `https` and configure that pool's own
[`backend_tls`](#backend_tls), for example `ca_mode = "file_only"`,
`ca_file = "/etc/jul/reserve-ca.pem"` and
`server_name = "reserve.example.net"` for a private-CA origin. Add
`client_cert` and `client_key` only if that origin requires its own mTLS
identity. Exercise an invalid CA or hostname in a test environment: the request
must fail rather than accepting an unverified origin or retrying in the
other pool. Cleartext is only for networks you explicitly trust and isolate.

Treat the fallback as a recipient of the same route data. Jul may send the
normal method, cookies, Authorization header, client metadata and request
body after applying route authorization, WAF and header rules. Approve these
data flows for both origins. Auxiliary egress controls are not a network ACL
for data-plane proxy traffic. Cache-enabled fallback routes, per-route
`backend_tls` overrides, insecure fallback TLS, Unix sockets, outbound WebSocket
over HTTP/3, shared or chained fallback pools, direct consumers of the reserve,
DNS SRV/Consul primaries, native gRPC and stream pools are unsupported.

For file-owned configuration, edit the file, run `jul check` and use the normal
reload path. For managed authority, preview and apply the raw configuration
under the existing version check. A raw plan needs `config:write` and
`config:raw`; publish needs `config:apply`. To disable fallback,
remove the reference and publish that change (or roll back to the last
known-good revision). Do not delete the reserve while leaving a dangling
reference. Console Apps blocks deletion while the primary references the
reserve. A rejected preview or reload leaves the live relation unchanged.

### Diagnose new dispatch

With `status:read`, use **Apps → primary pool** or `GET
/api/v1/upstreams/primary`. The [discovery diagnosis](service-discovery.md#diagnose-discovery)
also requires `observability:read`.
The API separates configured `fallback_upstream` from the optional `fallback`
observation. An absent observation means unavailable evidence, not zero
members. `state` is `primary`, `fallback`, `stabilizing`, `primary_probe`,
`emergency_primary` or `none`. `observed_at` is the sample time; optional
`activated_at` and `primary_ready_since` report the guard activation and
ordinary primary readiness, not a scheduled cutover or completed request.
`discovery_state` distinguishes `authoritative_empty`, `unobserved`,
`retained`, `configured_seed`, `preflight` and `worker`; `discovery_outcome`
reports the latest completed refresh when known. A failed refresh can coexist
with `authoritative_empty` if an earlier successful refresh installed zero.

This is a capacity-independent policy sample. If it shows an eligible pool
but requests fail, check that pool's admission, health and circuit evidence,
then check the actual request's upstream attempt and outcome. For HTTPS pairs,
inspect both pool policies and attributed attempts rather than interpreting a
route-level single-transport TLS diagnosis. No new Prometheus label is needed;
the existing per-pool counts and discovery errors retain their meaning. A
single instance does not provide host failover.

## Health checks and backend trust

An active HTTP probe inherits the pool's scheme, and now also its trust: the
probe client uses the **same resolved policy as live traffic**. A backend is
never reported healthy under weaker verification than the requests Jul will send
it — and, equally, a private-CA backend that live traffic verifies is no longer
reported unhealthy because the probe could not.

The policy that governs probes is the **pool's**. A route-level `backend_tls`
block applies to that route's traffic only; a pool may serve several routes with
different overrides, so there is no single route policy a probe could adopt. Put
the trust roots a probe needs on the pool.

A TCP probe remains a reachability check and never represents identity
verification.

`jul lint` still warns when an `https` pool with an enabled HTTP probe has no
policy at all, because such a pool is verified against the platform store alone.

See [health.md](health.md).

## HTTP over Unix-domain sockets (#407)

HTTP reverse proxying may use Unix-domain-socket backends through a **named**
upstream. The socket spelling is the same canonical backend grammar used by the
rest of the upstream layer:

```toml
[[upstreams]]
name = "local-app"
servers = ["unix:/run/local-app.sock"]

[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://local-app"
```

The route stays on the normal HTTP proxy, balancing, admission, retry, circuit,
connection-accounting and generation-retirement path. A selected Unix backend
uses `network=unix` only for dialing; the filesystem path is never the HTTP
Host or a metric label. Each Unix backend has a distinct opaque connection-pool
identity, so keep-alive and `max_connections_per_backend` cannot cross sockets.
Plain HTTP pools may mix TCP and Unix members and retries may cross between them.

For Unix HTTP, the incoming Host is preserved unless `[headers].Host` explicitly
overrides it. Direct Jul spellings such as `proxy_pass = "http://unix:/run/app.sock"`
are rejected: put the socket in `[[upstreams]].servers` and reference the pool.
TLS-over-Unix is not part of this contract, so an HTTPS route or `backend_tls`
policy with a Unix member is rejected before traffic. Active `health_check.type =
"http"` is also rejected for Unix; use the existing `"tcp"` health type, which
means a connect/liveness probe and dials the backend's configured `unix` network.
Socket existence is not checked at configuration-load time.
