# L4 stream proxy

Jul.IA can reverse-proxy raw **TCP** and **UDP** connections in addition to its
HTTP listeners. A `[[stream]]` block forwards bytes at layer 4 — no HTTP parsing
— which is what you want for databases (PostgreSQL, MySQL, Redis), message
brokers (Kafka, AMQP), DNS, game servers, or any TLS service you want to route by
SNI without terminating.

Stream support is opt-in behind the `stream` build tag:

```bash
go build -tags stream -o jul ./cmd/jul
```

A binary built without the tag still parses a `[[stream]]` table but rejects it
at startup if it is populated, so misconfiguration fails loudly rather than
silently dropping listeners.

## Contents

- [Concepts](#concepts)
- [Configuration](#configuration)
- [TCP proxying](#tcp-proxying)
- [SNI routing (TLS passthrough)](#sni-routing-tls-passthrough)
- [PROXY protocol](#proxy-protocol)
- [UDP proxying](#udp-proxying)
- [Load balancing and health](#load-balancing-and-health)
- [Hot reload](#hot-reload)
- [Metrics](#metrics)
- [Limits in v1](#limits-in-v1)

## Concepts

- **Layer 4, not 7.** Bytes are relayed unchanged in both directions. Jul.IA
  never looks inside the payload except, optionally, to read the TLS SNI host
  from the ClientHello for routing — and even then it does not consume or modify
  the handshake.
- **Backends are upstreams.** A stream's backend is a named `[[upstreams]]` pool
  (so load balancing and passive health apply) or a literal `host:port` (which
  becomes a single-backend pool). The upstream `scheme` is irrelevant at L4 —
  only the backend address is dialed.
- **Runs alongside HTTP.** Stream listeners live next to the HTTP server in the
  same process and share its lifecycle: they start at boot, reload on SIGHUP /
  file-watch under `file_owned` authority or through an authorized managed
  apply, and drain on shutdown. Under `managed` authority, SIGHUP and file-watch
  assess external drift; they do not publish the changed file.

## Configuration

Each `[[stream]]` block is one listener.

| Key | Type | Default | Description |
| --- | ---- | ------- | ----------- |
| `listen` | string | — | Bind address `host:port` (**required**) |
| `protocol` | string | `tcp` | `tcp` or `udp` |
| `proxy_pass` | string | — | Default backend: a named upstream or a literal `host:port` |
| `sni_routes` | table | — | TLS server-name → backend map (TCP only); enables SNI inspection |
| `tls_passthrough` | bool | `false` | Informational; implied when `sni_routes` is set |
| `proxy_protocol` | string | `""` | PROXY-protocol mode (TCP only): `""`, `in`, `out`, `both` |
| `trusted_proxies` | []string | empty | CIDR prefixes, or bare addresses, permitted to assert a client address with an inbound PROXY header. Required when `proxy_protocol` is `in` or `both`; rejected otherwise |
| `connect_timeout` | duration | `10s` | Backend dial timeout |
| `idle_timeout` | duration | `5m` | Close a relayed connection / UDP session after this idle period |
| `max_udp_sessions` | int | `10000` | Cap on concurrent UDP sessions per listener (UDP only); see [UDP proxying](#udp-proxying) |

Provide at least one of `proxy_pass` or `sni_routes`. A `"*"` key in `sni_routes`
is a catch-all that takes precedence over `proxy_pass`. UDP listeners are plain
relays: `sni_routes`, `tls_passthrough`, and `proxy_protocol` are TCP-only and
are rejected on a UDP block during validation.

## TCP proxying

The simplest stream load-balances TCP to an upstream pool:

```toml
[[upstreams]]
name = "postgres_pool"
strategy = "least_conn"
  [[upstreams.servers]]
  address = "10.0.0.11:5432"
  [[upstreams.servers]]
  address = "10.0.0.12:5432"

[[stream]]
listen = "0.0.0.0:5432"
proxy_pass = "postgres_pool"
connect_timeout = "5s"
idle_timeout = "1h"          # long-lived DB connections
```

A literal target skips the upstream table for one-off backends:

```toml
[[stream]]
listen = "0.0.0.0:6379"
proxy_pass = "10.0.0.20:6379"
```

Jul.IA accepts the client, dials a backend (retrying the next healthy one on a
dial error), and relays both directions until either side closes or the
`idle_timeout` elapses with no traffic.

## SNI routing (TLS passthrough)

On a TCP listener with `sni_routes`, Jul.IA peeks the TLS ClientHello **without
consuming it**, reads the SNI host, and forwards the still-intact handshake to
the matching backend. TLS is **never terminated**, so certificates and private
keys stay on the backends — Jul.IA only steers the connection.

```toml
[[stream]]
listen = "0.0.0.0:443"
  [stream.sni_routes]
  "api.example.com" = "api_pool"        # named upstream
  "db.example.com"  = "10.0.0.7:8443"   # literal host:port
  "*"               = "default_pool"    # catch-all for unmatched names
```

Routing rules:

1. If the SNI host matches a key exactly, that backend is used.
2. Otherwise the `"*"` catch-all is used, if present.
3. Otherwise `proxy_pass` is used, if set.
4. If none apply, the connection is closed.

Because this is passthrough, the backend sees the original ClientHello and
performs the TLS handshake itself. This is the right tool for routing many TLS
services through one `:443` without sharing keys with the proxy.

## PROXY protocol

Layer-4 proxying hides the client's address from the backend (the backend sees
the proxy's address). The HAProxy **PROXY protocol** carries the real client and
destination addresses across the hop. Jul.IA implements both v1 (text) and v2
(binary) in-house — no extra dependency.

### PROXY protocol setup

```toml
# Receive a PROXY header from an upstream L4 balancer, and forward one onward.
[[stream]]
listen = "0.0.0.0:5432"
proxy_pass = "postgres_pool"
proxy_protocol = "both"
trusted_proxies = ["10.0.0.0/8"]
```

| Mode | Behaviour |
| ---- | --------- |
| `""` | Off (default) |
| `in` | Parse a PROXY v1/v2 header from the client and use the advertised client address |
| `out` | Prepend a PROXY v2 header (with the real client address) to the backend connection |
| `both` | Parse inbound **and** emit outbound |

Only trusted peers may send an inbound header; an untrusted peer is refused.
Outbound mode requires a backend that understands PROXY v2.

### PROXY trust boundary

**`trusted_proxies` is required whenever a header is ingested** (`in` or
`both`), and rejected when none is. A PROXY header is an *assertion*, not a
kernel fact: whoever may send one chooses the address this listener reports and
re-emits to the backend, and L4 backends commonly authorise by source address
(`pg_hba.conf`, Redis, MySQL host grants). Believing it from any peer would hand
that decision to the client.

A connection from an address outside the set is **refused**, not degraded to its
own socket address. This differs from the HTTP boundary on purpose: an HTTP
listener legitimately serves proxied and direct traffic side by side, so it
falls back to the peer, whereas a stream listener in `in` mode declares that
*all* traffic arrives via the proxy — degrading would let a direct client bypass
the requirement simply by sending no header. The set uses the same parser and
canonical-prefix rule as [`client_address`](configuration.md#client-address-and-trusted-proxies).

Enable `out` only when the backend understands the PROXY protocol (e.g. NGINX
`proxy_protocol`, PostgreSQL behind a PROXY-aware pooler, etc.).

## UDP proxying

### UDP session setup

Set `protocol = "udp"` for a connectionless relay. Jul.IA keeps a per-client
**session** keyed by the source address: the first datagram from a client dials a
backend and starts forwarding replies back; the session is reaped after
`idle_timeout` with no traffic in either direction.

```toml
[[stream]]
listen = "0.0.0.0:53"
protocol = "udp"
proxy_pass = "dns_pool"
idle_timeout = "30s"
max_udp_sessions = 20000
```

UDP is a plain relay: SNI routing, TLS passthrough, and the PROXY protocol do not
apply and are rejected on a UDP block.

The per-listener cap defaults to `10000`. At the cap, a new client's datagram
is dropped unless an already-idle session can be reclaimed. Active sessions
are never evicted to admit a new client.

### Session model, limits, and the public internet

UDP has no connections, so a session is just state Jul.IA holds per source
address: a backend socket, the chosen pool backend, and a last-seen timestamp.
Because source addresses are trivially **spoofed**, an unbounded session table is
a denial-of-service vector — a flood of distinct source addresses would exhaust
memory and backend sockets. Two bounds keep it safe to expose UDP to the public
internet:

- **`idle_timeout`** reaps a session once both directions go quiet, returning its
  backend socket to the pool. Keep it as short as the protocol tolerates (a few
  seconds for DNS, longer for long-lived flows).
- **`max_udp_sessions`** is a hard per-listener cap (default `10000`). When the
  cap is reached and a **new** client arrives, Jul.IA reclaims the
  least-recently-seen session **only if it is already idle past `idle_timeout`**;
  otherwise the new datagram is **dropped**. Established, active flows are never
  evicted to admit a newcomer, so a source-address flood is rejected rather than
  displacing legitimate sessions. Size the cap to your expected concurrency plus
  headroom; lower it on exposed listeners to bound resource use.

Session creation never blocks the listener's other sessions: the backend dial
runs without holding the session lock, and concurrent datagrams for the same new
client dial exactly one backend (the rest share the result), so a slow backend
stalls only that client, not the whole listener.

### Soak testing

The cap is a *hard* bound, but a bound is only safe if every reaped or evicted
session also tears down cleanly — otherwise backend sockets and per-session
goroutines would leak even while the session table stays capped. The `udp-churn`
soak scenario proves this under sustained source-address churn: a flood of
short-lived clients, each from a fresh ephemeral source port (a new session
keyed by source address), runs for a configurable duration against a listener
with a small `max_udp_sessions` cap and a short `idle_timeout`. It asserts:

- live sessions **never exceed** the cap (the high-water mark is sampled
  throughout the run);
- the create / idle-reap / cap-evict paths are actually exercised (sessions are
  reaped and rejections occur);
- after churn stops, sessions **drain back to zero** and the goroutine count and
  heap return to their pre-churn baseline (no leak).

Run it with the soak harness ([ADR 0005](adr/0005-soak-post-ga-gate.md)):

```bash
SOAK_SCENARIO=udp-churn scripts/soak.sh                 # 30s smoke
SOAK_SCENARIO=udp-churn SOAK_DURATION=5m SOAK_WORKERS=32 scripts/soak.sh
```

The smoke run is part of the CI `soak` job and the multi-minute release gate.
Note that admission is O(n) in the cap at full capacity (it scans for the
least-recently-seen session), so prefer a cap sized to real concurrency rather
than an arbitrarily huge one on listeners exposed to floods.

## Load balancing and health

When the backend is a named upstream, the pool's load-balancing strategy and
passive health checking apply exactly as they do for HTTP:

```toml
[[upstreams]]
name = "redis_pool"
strategy = "round_robin"
max_fails = 3
fail_timeout = "10s"
  [[upstreams.servers]]
  address = "10.0.0.31:6379"
  weight = 2
  [[upstreams.servers]]
  address = "10.0.0.32:6379"
```

On a dial failure Jul.IA marks the backend failed and retries the next healthy
one; a successful dial clears the failure counter. (Active `[upstreams.health_check]`
probes are HTTP/TCP oriented; for L4 streams, passive health from dial outcomes
is what gates backends.)

Every dial failure increments `jul_stream_backend_dial_failures_total`,
labeled by protocol and a bounded reason (`timeout`/`refused`/`no_backend`/
`other`), regardless of whether the accompanying log line fires. The log itself
is bounded so a backend outage plus ordinary connection volume cannot flood it
without an attacker: the moment a backend's cooldown trips or clears is logged
unconditionally (`stream: backend marked down` / `stream: backend recovered`),
and failures in between are a 10-second throttled heartbeat
(`stream: dial backend failed`) per pool.

## Hot reload

`[[stream]]` participates in zero-downtime reload. On every successful config
reload Jul.IA:

1. Builds the new route set (validating every backend) **before** touching live
   listeners — a bad target fails the reload and the old config keeps serving.
2. Binds any newly added listen addresses, rolling back if any bind fails.
3. Swaps routes atomically on surviving listeners, starts newly bound ones, and
   stops removed ones: a removed listener stops accepting immediately and its
   established connections drain in the background (until they close or hit
   `idle_timeout`), so the reload never waits on a long-lived session. Process
   shutdown bounds every stream drain at 30 seconds.

The HTTP listeners are untouched throughout. Existing connections on a listener
whose route changed continue on their original backend; new connections use the
new route.

Every per-listener setting — `proxy_pass`, `sni_routes`, `proxy_protocol`,
`connect_timeout`, and `idle_timeout` — lives in that swapped route, so editing
one takes effect on the next connection **without a restart**. Unlike the HTTP
listeners, no `[[stream]]` setting is frozen at bind time. The only bind-time
properties are `protocol` (TCP vs UDP) and `listen`; changing either identifies a
*different* listener, so the reload binds the new socket and drains the old one
rather than mutating the running one. See
[Configuration reload semantics](reload-semantics.md#l4-stream-listeners-are-not-affected).

### Apply-time truthfulness

When a reload is triggered by the **admin console / `/api/config/apply`**, the
write path additionally **bind-probes every newly introduced stream listen
address before the configuration is written to disk** — symmetric with the HTTP
listener probe. The stream config is also dry-run-built earlier in the same
preflight. Together this means an apply that adds an unbindable `[[stream]]` port
(already in use, privileged, or invalid) is **rejected up front** with an error,
rather than being recorded as applied while the asynchronous reload's bind fails
and surfaces only in the Overview stream-status panel. See
[Configuration reload semantics](reload-semantics.md).

## Metrics

| Metric | Type | Labels | Meaning |
| ------ | ---- | ------ | ------- |
| `jul_stream_active_conns` | gauge | `proto` | Currently open TCP connections / UDP sessions |
| `jul_stream_bytes_total` | counter | `proto`, `direction` | Bytes relayed (`direction` is `up` to the backend or `down` to the client) |
| `jul_stream_backend_dial_failures_total` | counter | `proto`, `reason` | Backend dial/connect failures, labeled by protocol and a bounded reason (`timeout`/`refused`/`no_backend`/`other`); incremented on every failure even when the accompanying log line is throttled |
| `jul_stream_udp_sessions_evicted_total` | counter | `reason` | UDP sessions removed to enforce limits: `idle` (reaped after `idle_timeout`) or `lru` (reclaimed at the `max_udp_sessions` cap) |
| `jul_stream_udp_sessions_rejected_total` | counter | — | New UDP clients dropped because a listener's `max_udp_sessions` cap was reached and no session was reclaimable |

A rising `jul_stream_udp_sessions_rejected_total` means a UDP listener is at its
session cap with all sessions active — raise `max_udp_sessions`, shorten
`idle_timeout`, or investigate a possible source-address flood.

## Limits in v1

- **No TLS termination on streams.** Stream listeners forward TLS unmodified;
  there is no per-stream `cert`/`key`. Terminate TLS with an HTTP `[[servers]]`
  block, or pass it through with `sni_routes`.
- **Passive health only.** L4 backends are gated by dial outcomes; there is no
  active L4 probe in v1.
- **Pool reuse is shape-dependent.** The stream server keeps its own upstream
  registry across reloads. An equal pool shape reuses the live pool, preserving
  passive health and resilience accounting; a changed pool shape replaces it
  and starts fresh state. An unrelated stream-route edit does not reset the
  pool merely because a reload occurred.

### TCP socket reuse behaviour

Stream TCP listeners use platform-specific socket options to balance rapid
restart against operational safety:

- **Unix / Linux / macOS:** `SO_REUSEADDR` is set. This allows the new process
  to rebind the port immediately even when the old socket is still in
  `TIME_WAIT`, which is the common case during a hot reload or quick restart.

- **Windows:** no special socket option is applied. The Windows semantics of
  `SO_REUSEADDR` are different from Unix — it would allow a second process to
  forcibly hijack the port, producing indeterminate behaviour. Instead, Jul
  relies on the default “Enhanced Socket Security” provided by the OS. On
  Windows, a rapid restart may encounter a brief `TIME_WAIT` window; use a
  service manager (SCM) that waits for the old process to release the port, or
  accept a short bind delay. See
  [Microsoft docs](https://learn.microsoft.com/en-us/windows/win32/winsock/using-so-reuseaddr-and-so-exclusiveaddruse).
