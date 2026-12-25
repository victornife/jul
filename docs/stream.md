# L4 stream proxy

Jul.IA can forward raw TCP/UDP connections and datagrams to backends without
parsing the application protocol. It supports TLS SNI-based routing (without
terminating TLS), the HAProxy PROXY protocol, and upstream pool load balancing.

The separate [offered-ALPN TCP routing extension](stream-alpn.md) (#434) is
Alpha, merged via [PR #635](https://github.com/victornife/jul/pull/635) and
unreleased. It has separate [delivery evidence](audit/434-alpn/README.md).

The feature is compiled only into builds with the `"stream"` build tag. A lean
build (without the tag) rejects any configuration that declares `[[stream]]`
blocks, so misconfiguration fails loudly.

```bash
go build -tags stream -o jul ./cmd/jul
```

## Configuration

Declare stream listeners with `[[stream]]` blocks:

```toml
[[stream]]
listen = "0.0.0.0:5432"
proxy_pass = "postgres_pool"
connect_timeout = "5s"
idle_timeout = "1h"

[[stream]]
listen = "0.0.0.0:8443"
  [stream.sni_routes]
  "api.example.com" = "api_pool"
  "db.example.com"  = "127.0.0.1:9443"
  "*"               = "default_pool"

[[stream]]
listen = "127.0.0.1:5353"
protocol = "udp"
proxy_pass = "dns_pool"
idle_timeout = "30s"
max_udp_sessions = 1024
```

| Field | Default | Meaning |
|-------|---------|---------|
| `listen` | required | Bind address (`host:port`) |
| `protocol` | `tcp` | `tcp` or `udp` |
| `proxy_pass` | — | Default backend: upstream name or literal `host:port`; optional when `sni_routes` has at least one target |
| `connect_timeout` | `10s` | TCP backend dial deadline |
| `idle_timeout` | `5m` | TCP connection idle timeout; UDP session idle reap |
| `proxy_protocol` | `""` | `"in"`, `"out"`, `"both"` — HAProxy PROXY protocol |
| `trusted_proxies` | `[]` | Peers allowed to assert a client address with an inbound PROXY header. Required when `proxy_protocol` ingests one; a connection from outside the set is refused |
| `sni_routes` | `{}` | TLS SNI → backend map (`"*"` = catch-all) |
| `max_udp_sessions` | `10000` | Per-listener UDP session cap |

### Bounding concurrency

TCP and UDP are bounded by two different controls, and the asymmetry is
deliberate rather than an oversight.

| | Control | Scope | Over the limit |
| --- | --- | --- | --- |
| TCP | `[upstreams.resilience] max_active_requests` | **per pool** | The connection is closed |
| UDP | `max_udp_sessions` on the `[[stream]]` block | **per listener** | Reclaim the least recently used **idle** session if one exists; otherwise drop the new datagram |

At layer 4 a TCP connection is the unit of work, so `max_active_requests` counts
**concurrent connections** and behaves exactly as it does for a request on any
other protocol: it is pool-scoped, so several routes pointing at one upstream
share the budget. A connection over the limit is closed without a response,
because a raw socket has no status code to send.

UDP sessions are listener-owned state, created on the first datagram from a
client address and reaped on idle. Dropping a *new* client in favour of an idle
one is the protocol-appropriate answer there — UDP has no client to park and no
way to signal a rejection — so the cap stays where the state is. Setting
`max_active_requests` on an upstream reached by a UDP route is a **validation
error**: two overlapping admission mechanisms would disagree about what a
session is.

### Active health checks on stream routes

A stream route may use an upstream that declares `health_check`, and the probe
type is then **forced to `tcp`** regardless of what the block says. A UDP-only
route gets no checker at all.

This is a correctness requirement. The checker defaults to `http` and an HTTP
probe issues a `GET` to a path — so a stream route fronting Postgres, Redis,
MQTT or SMTP that shares an upstream with `health_check.enabled = true` would
fail every probe, mark every backend unhealthy, and take the whole route down. A
raw connect is the only honest probe for a protocol-agnostic proxy, and a
UDP-only backend does not answer a TCP dial at all.

The upstream's own `type` still governs its HTTP pool, so nothing changes for
the HTTP side and no configuration edit is forced. The visible consequence is
that an upstream used by both surfaces is probed twice, once per pool.

## Conformance matrix

| Scenario | Protocol | Input | Expected | Covered by |
|----------|----------|-------|----------|------------|
| TCP echo relay | TCP | Client writes "ping" | Backend echoes "ping", byte counters ≥ 4 each | TestTCPProxyEcho |
| TCP via upstream pool | TCP | `proxy_pass = "pool"` | Balancer selects backend, echo works | TestTCPProxyToUpstream |
| SNI route match | TCP | `ClientHello` with SNI host | Routed to matching backend | TestTCPSNIRouting |
| SNI catch-all fallback | TCP | Unknown SNI with `"*"` route | Falls back to wildcard backend | TestTCPSNICatchAll |
| Inbound + outbound PROXY | TCP | `proxy_protocol = "both"` | Source address recovered and forwarded | TestProxyProtocolInAndOut |
| UDP echo relay | UDP | Client datagram "ping" | Backend echoes back | TestUDPProxyRelay |
| UDP balances across backends | UDP | 8 distinct client sockets, 2-backend `round_robin` pool | Both backends selected across sessions | TestUDPProxyLoadBalancesAcrossBackends |
| Reload swaps target | TCP | Reload with new backend | New connections use new target | TestReloadSwapsTargetAndStops |
| Reload bind failure rollback | TCP | Reload to busy address | Old listeners stay active | TestReloadBindFailureRollsBack |
| PROXY protocol v2 round-trip | TCP | v2 TCP4/TCP6 header | Address recovered correctly | TestProxyProtocolV2RoundTrip, TestProxyProtocolV2IPv6RoundTrip |
| PROXY protocol v1 parse | TCP | v1 text header | Address recovered correctly | TestProxyProtocolV1Parse |
| SNI peek non-TLS | TCP | Non-TLS bytes | Empty SNI, bytes not consumed | TestSNIPeekNonTLS |
| SNI peek does not consume | TCP | TLS ClientHello peek | Bytes remain for relay | TestSNIPeekDoesNotConsume |
| UDP session singleflight | UDP | Concurrent first datagrams from same client | Exactly one backend dial | TestUDPSessionForSingleflight |
| UDP rejects at cap | UDP | New client when session table full | Connection rejected, existing sessions stable | TestUDPRejectsNewClientAtCap |
| UDP admit LRU eviction | UDP | Cap hit with idle sessions | Oldest idle session reclaimed | TestAdmitUDPLocked |
| UDP idle eviction metric | UDP | Idle session timeout | `OnUDPSessionEvicted("idle")` fired | TestUDPIdleEvictionMetric |
| Preflight does not bind | TCP | `PreflightBuild` call | No socket held, address free | TestPreflightBuildDoesNotBind |
| Preflight rejects duplicate | TCP | Two `[[stream]]` with same listen | Error returned | TestPreflightBuildRejectsDuplicate |
| Preflight detects busy port | TCP | New listener address in use | Error returned | TestPreflightListenersDetectsBusyPort |
| Preflight skips existing | TCP | Existing listener unchanged | No bind collision | TestPreflightListenersSkipsExisting |
| Preflight releases probe | TCP | Free address probed | Address free after call | TestPreflightListenersReleasesSocket |
| Preflight UDP coverage | UDP | UDP address in use | Error returned | TestPreflightListenersUDP |
| Close stops all listeners | TCP+UDP | `Server.Close()` | All sockets released | TestCloseStopsAllListeners |
| Check empty config | — | No `[[stream]]` blocks | Returns nil | TestCheckEmpty |

## Benchmarks

Run: `go test -tags stream -bench='BenchmarkTCP|BenchmarkUDP' -run='^$' -benchmem ./internal/stream/`

| Benchmark | Payload | Concurrency | Ops | Time/op | B/op | Allocs/op |
|-----------|---------|-------------|-----|---------|------|-----------|
| TCPPassthrough | 64 B | 1 | 439 | 3,219 μs | 121,768 | 83 |
| TCPParallel | 64 B | GOMAXPROCS | 463 | 3,358 μs | 121,953 | 86 |
| UDPRelay | 64 B | GOMAXPROCS | 35,738 | 33 μs | 164 | 7 |

**Interpretation.** Per-connection TCP passthrough adds ~3.2 ms of wall-clock
latency on this test setup (connection setup + relay + teardown overhead
combined). UDP session creation and relay is much lighter at ~33 μs per
datagram once the session is established, because UDP is connectionless and the
backend socket is reused. The TCP parallel benchmark shows near-linear scaling
with worker count, suggesting the listener accept loop is not the bottleneck.

UDP session-cap admission:

Run: `go test -tags stream -bench='BenchmarkUDPAdmitAtCap' -run='^$' ./internal/stream/`

| Table size | Time/op |
|------------|---------|
| 256 sessions | 7.4 μs |
| 4,096 sessions | 107.9 μs |
| 10,000 sessions | 254.5 μs |

The O(n) LRU sweep at the cap is acceptable because it only runs when
admitting a new client to a full table; the normal relay path is O(1) map
lookup.

## Known limitations

1. **No application-layer inspection.** TCP relay is byte-for-byte; Jul.IA
cannot read HTTP headers, terminate TLS, or parse wire protocols inside the
stream. Use the HTTP server (`[[servers]]`) for L7 routing.
2. **SNI inspection is bounded, not a TLS endpoint.** A ClientHello may span
multiple records, but inspection stops at 16 KiB or 64 handshake records. A
hello without SNI, above either cap or malformed falls back to the
default/catch-all route; the original bytes remain untouched.
3. **UDP sessions are memory-backed.** Each UDP client gets a session entry
(keyed by source address); spoofed source addresses can fill the session table.
`max_udp_sessions` bounds the table, but there is no application-layer
authentication.
4. **PROXY protocol is TCP-only.** HAProxy PROXY v1 text and v2 binary headers
are supported inbound; outbound uses v2. LOCAL/UNKNOWN inbound headers fall
back to the on-the-wire address. Inbound v1 is rejected unless its newline is
present inside the protocol's 108-byte maximum.
5. **No HTTP-specific features in stream.** Rate limiting, WAF, compression,
auth, and caching apply only to `[[servers]]` HTTP traffic, not `[[stream]]`
L4 traffic.
6. **UDP backends must be unicast.** The relay keeps one connected socket per
client and accepts only replies from the address it dialed. Multicast
(`224.0.0.0/4`, `ff00::/8`) and broadcast (`255.255.255.255`) backends are
rejected by `jul check` and reload; a hostname or discovered backend that
resolves to one at runtime is skipped and logged as a dial failure (#511).

### FAQ: SSDP, DLNA and UPnP discovery across networks

Discovery protocols such as SSDP (UPnP, DLNA, Chromecast/DIAL) send a multicast
query and collect unicast replies from each device. Jul cannot carry that
across subnets, VPNs or Docker bridges, and relaying it is out of scope: an
SSDP relay was considered and rejected, and UPnP eventing refuses subscribers
from another segment anyway (UPnP Device Architecture 2.0 §4.1.1). Instead:

- enable an SSDP relay or IGMP proxy on the router between the segments;
- run the controller container with host or macvlan networking so it is on the
  devices' network;
- or place the controller on the same network as the devices.

Once a device is discovered, its unicast control and media traffic (HTTP, RTSP)
can be proxied by Jul like any other backend.

## Threat model

| Threat | Vector | Mitigation | Residual risk |
|--------|--------|------------|---------------|
| Source-address spoofing (UDP) | Attacker sends UDP with forged src, filling session table | `max_udp_sessions` caps table; LRU reclaims idle sessions; short `idle_timeout` accelerates cleanup | Spoofed address from a live client blocks that legitimate client's session until idle timeout |
| PROXY protocol injection | Attacker sends crafted PROXY header to assert another client address | The listener checks the direct peer against `trusted_proxies` before parsing; the shared parser bounds v1 at 108 bytes during ingestion and validates the advertised family, addresses and ports | A compromised or over-broadly trusted proxy can still assert a false address |
| SNI routing leak | Attacker probes SNI routes to map internal backends | SNI routes are config-only; no introspection API exposes them; backends should not be directly reachable | Insider with config read access |
| Listener bind hijack | Attacker binds the stream listen port before Jul.IA starts | Preflight bind probe rejects in-use addresses; OS-level port binding is first-come-first-served | Race on startup between Jul.IA and a malicious process with same privileges |
| Backend pool exhaustion | Many concurrent TCP connections exhaust backend capacity | `connect_timeout` prevents indefinite hangs; upstream `max_fails` / `fail_timeout` eject unhealthy backends; idle timeout reclaims stale TCP connections | Flash crowd larger than pool capacity |
| Backend dial-failure log flood | A backend outage plus ordinary connection/client volume, no attacker required | Every dial failure is counted (`jul_stream_backend_dial_failures_total`); the log is a 10-second throttled heartbeat once a backend is already known down, plus one unthrottled line on the cooldown transition itself | One line per pool per 10-second window for the duration of the outage |
| UDP amplification | Attacker sends small UDP request triggering large backend response | Jul.IA relays backend replies only to the original source address (no open reflection); session-bound replies limit amplification | Attacker spoofs a victim's source address — victim receives backend replies (standard UDP reflection risk) |

## Fuzz coverage

| Target | File | What it fuzzes | Oracle |
|--------|------|----------------|--------|
| `FuzzReadHeader` | `internal/proxyproto/proxyproto_test.go` | Random and oversized PROXY protocol v1/v2 headers | No panic; accepted addresses are validated TCP addresses; LOCAL/UNKNOWN may yield nil |
| `FuzzPeekSNI` | `internal/stream/fuzz_test.go` | Random byte streams as TLS ClientHello | No panic; result is valid string or empty |

Run each package's target independently:

```bash
go test -tags stream -fuzz=FuzzReadHeader -fuzztime=15s ./internal/proxyproto
go test -tags stream -fuzz=FuzzPeekSNI -fuzztime=15s ./internal/stream
```

## GA status

| Criterion | Status | Evidence |
|-----------|--------|----------|
| ① Behaviour conformance matrix | **Met** | 23-row matrix above + `internal/stream/stream_test.go`, `internal/stream/udp_session_test.go`, `internal/stream/reuseaddr_test.go` |
| ② Benchmarks | **Met** | 4 benchmarks in `internal/stream/bench_test.go` + `internal/stream/udp_bench_test.go` |
| ③ Known limitations | **Met** | 5-item list above |
| ④ Compatibility policy | **Met** | Stream config additive within TOML schema; documented in [configuration.md](configuration.md) |
| ⑤ Soak test | **Met** | 8h Linux isolated soak 2026-07-11 (`TestSoakUDPChurn`, 54,892,354 sends, 0% err, bounded goroutines/heap) plus 1h isolated Windows evidence 2026-07-06 — [evidence](soak-evidence.md#2026-07-11--l4-stream-proxy-8h-isolated-soak-linux-completed) |
| ⑥ Feature documentation | **Met** | This document + [configuration.md](configuration.md) + [testdata/stream.toml](../testdata/stream.toml) |
| ⑦ Threat model | **Met** | 6-row threat table above |
| ⑧ Parser/input fuzzing | **Met** | `FuzzReadHeader` in `internal/proxyproto/proxyproto_test.go`; `FuzzPeekSNI` in `internal/stream/fuzz_test.go` |
| ⑨ Console surface | **Met** | Stream status surfaced in admin `/api/stats` and Console v2 dashboard |
## Diagnose TCP and UDP serving

Use a `stream` build (`stream_proxy` in `jul capabilities --json`).
`jul diagnose --question stream --json` lists the installed L4
listener, TCP selector, and named-pool scopes. Repeat with `--transport tcp|udp`
and `--listen ADDR`, or with `--pool NAME` independently. `--route-id` selects
a listener aggregate or one compiled SNI, ALPN, or fallback rule. These
selector IDs come from configuration, not the observed ClientHello; rules
sharing a listener or pool can be queried separately. The same discovery
and selection are in **Operations → Diagnose → TCP or UDP traffic**, or
`POST /api/v1/diagnose` with `{"question":"stream","transport":"udp","listen":"..."}`.
The grant is `status:read` plus `observability:read`. There are no exact
L4 references and no diagnostic probes. If installation is degraded,
check the authorized status and use native configuration preflight or the
file owner's workflow before attempting recovery.
When active samples fill the store, completed untracked connections still
contribute terminal outcomes to the bounded recent ring.

- **TCP:** use listener occupancy, selected/default route and native
  `upstream_admission` versus `backend_dial` to distinguish a refusal that
  did not dispatch from a socket attempt with a native dial failure. The
  relay records bytes and its first terminal observation, including local
  idle timeout or directional peer EOF. EOF cannot tell whether the peer
  used a half-close or closed completely. SNI/ALPN selectors only classify
  the ClientHello; neither selection nor forwarding proves successful
  backend TLS or application behavior. Shutdown cancels pending backend dials
  without attributing failure to the backend. When the drain deadline is
  reached, Jul closes both relay sockets; that is not a peer failure.
- **UDP:** check listener-owned installed and pending session counts, cap,
  datagram relay and reuse. Full-active-cap drops, idle reclamation and
  idle expiry are different events. Backend read or write failure is a
  local socket observation, not proof of external packet loss. UDP has no
  TCP close semantics. Discovering a reused session after a reload does
  not establish that any new session was installed on the new activation.

L4 publications have an independent activation number. While L4 installation
is pending or failed for the serving HTTP target, older listeners are not
presented as installed for it. Live occupancy can still include older
relays/sessions; stored outcomes retain their original route activation.
Pool decision provenance is unknown if admission or selection crossed a
policy publication. Dial attempts and their last failure are separate from
the terminal connection outcome. After clearing a condition, use a new TCP
connection or new UDP client/session on the intended listener, and a
separate healthy control. Verify traffic with the peer, not just a Jul
relay count. See the [native evidence contract](specs/ask-jul-diagnose.md#native-long-lived-evidence)
for caps and qualification.
