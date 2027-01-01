# Core HTTP

> **Maturity and delivery:** the released Core HTTP foundation is GA. The existing method/header/query predicates, response-header policy/CORS and generic resilience are independently GA/soaked for v2.2.0 under [the #527 decision](reviews/2026-10-12-ga-220.md) and [source-bound eight-hour #590 review](reviews/2026-10-14-ga-soak-590-results.md); they do not inherit the base row's evidence or certify later additions. See [status.md](status.md). TLS termination is documented in [tls-acme.md](tls-acme.md); client certificates in [mtls.md](mtls.md).

Core HTTP is the foundation every other Jul.IA feature builds on: it accepts a
connection, picks a virtual host by `Host` header, matches a location by path,
and dispatches to a content handler — static files, a reverse proxy, or a
FastCGI/uWSGI application — following a simplified, predictable subset of NGINX
`server`/`location` semantics.

## Quick start

```toml
[[servers]]
listen       = "0.0.0.0:8080"
server_names = ["example.com", "*.example.com"]

  # Serve static assets at the site root.
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root  = "/var/www/example"
  index = ["index.html"]

  # Reverse-proxy the API to an upstream pool.
  [[servers.locations]]
  match      = { type = "prefix", path = "/api/" }
  proxy_pass = "http://app"

  # Hand PHP off to a FastCGI worker.
  [[servers.locations]]
  match        = { type = "regex", path = "\\.php$" }
  root         = "/var/www/example"
  fastcgi_pass = "unix:/run/php/php-fpm.sock"

[[upstreams]]
name     = "app"
strategy = "round_robin"
servers  = [
  { address = "10.0.0.1:3000" },
  { address = "10.0.0.2:3000" },
]
```

## Request lifecycle

1. **Listener** accepts the connection on the configured `listen` address.
2. **Virtual host** selection: the `Host` header (lowercased, port-stripped) is
   scored against each server block's `server_names`; the best score wins, with
   the first-declared block as the default.
3. **Location** selection: the request path is matched against the server's
   locations by precedence (exact → longest non-root prefix → regex →
   `prefix "/"`), and the first candidate whose predicates all match is
   selected. See [Location selection](#location-selection).
4. **Rewrites** (if any) run against the matched location's path.
5. **Middleware** wraps the handler (request ID, recover, body limit, optional
   timeout / rate limit / access log) — see [Execution order](#execution-order)
   for the full per-location diagram, including the response-header/CORS
   wrapper and the CORS preflight terminator (ADR 0018 §10).
6. **Handler** serves the response (static, proxy, FastCGI, uWSGI, or a config
   action such as `return`/`redirect`/`deny`).

## Virtual host matching

`Host` is normalized (lowercased, whitespace-trimmed, port and IPv6 brackets
handled) and scored against each block's `server_names`:

| Server name form | Matches | Score |
| --- | --- | --- |
| Exact (`www.example.com`) | only that host | 3 (highest) |
| Leading wildcard (`*.example.com`) | `a.example.com`, **not** `example.com` | 2 |
| No match | — | 0 |

The highest score wins. When nothing scores above 0, the request falls to the
**default server** — the first server block declared for that listen address.

## Location selection

A request is resolved against the server's locations by walking four tiers in a
fixed priority order and taking the first candidate whose predicates all match:

| Tier | Match type | Candidates, in order |
| --- | --- | --- |
| 1 | `exact` | every location whose `match.path` equals the request path, in declaration order |
| 2 | `prefix` | every non-root location whose `match.path` is a prefix of the request path, longest first, ties in declaration order |
| 3 | `regex` | every location whose pattern matches, in declaration order |
| 4 | `prefix "/"` | the catch-all locations, in declaration order |

Four properties are guaranteed.

- **Path specificity always outranks predicates.** A `prefix "/api/v2/"` route
  with no predicates beats a `prefix "/api/"` route with three. Predicates
  filter candidates *within* a tier; they never promote one across tiers or
  across prefix lengths. There is no scoring.
- **A predicate failure continues the search.** The route does not consume the
  request; the next candidate is tried.
- **Declaration order is the only tie-breaker**, at every tier. No map is
  iterated during selection, so the same configuration always selects the same
  location.
- **Rewrites run after selection**, on the selected location only. A rewritten
  path does not trigger a second location search.
- **Selection uses the canonical path.** Before selection the decoded request
  path has its dot segments removed (RFC 3986 §5.2.4, `..` never climbs above
  `/`) and repeated slashes merged; a trailing slash is kept. The selected
  handler — static root, FastCGI, proxy — receives that same canonical path,
  so `/public/../admin`, `/public/%2e%2e/admin` and `//admin` are all handled
  by the location that matches `/admin`, never by `/` or `/public/`. When
  canonicalization changes the path, the forwarded request target is the
  re-escaped canonical path (an original `%2F` in such a request is forwarded
  as `/`); an already-canonical target is forwarded byte-for-byte.
  An `exact` or `prefix` `match.path` that is not itself canonical (`/a//b`,
  `/a/./b`) can therefore never match; `jul lint` warns about it. Slash merging
  has no opt-out: NGINX's `merge_slashes off` is reported as untranslated, and a
  knob will be added only for a concrete workload whose keys contain `//` (#487).

If no candidate is selected the request is unhandled and the router returns
**404**. There is no 405 and no `Allow` header — see
[Request predicates](configuration.md#request-predicates).

A request path that is not rooted — the empty path Go gives an authority-form
`CONNECT`, or the `*` of a server-wide `OPTIONS` — is a prefix of no configured
path, including `/`, and therefore reaches no location.

### Rewrites

Each location may carry `rewrites` (regex → replacement). Flags follow a
simplified NGINX model:

| Flag | Behaviour |
| --- | --- |
| *(none)* | rewrite the path and continue evaluating further rewrites |
| `last` / `break` | rewrite and stop; the already-matched location handles it (no fresh location search) |
| `redirect` | external 302 to the target |
| `permanent` | external 301 to the target |

## Static file serving

| Capability | Behaviour |
| --- | --- |
| Root confinement | `root` opened via `os.Root` (Go chroot-style); `..` cannot escape |
| Index files | `index` (default `["index.html"]`) tried for directory requests |
| `try_files` | ordered fallbacks before the final URI |
| Directory listing | off by default (`directory_listing`) |
| Hidden files | dotfiles blocked unless `allow_hidden` |
| Range requests | served via `http.ServeContent` (partial content / `If-Range`) |
| Caching validators | `ETag` = `"<mtime-unixnano>-<size>"`; conditional GETs honoured |
| MIME types | Configured tables take precedence. Without an explicit table, Jul's streaming-media table first (`.m3u8`, `.mpd`, `.ts`, `.m4s`, `.mkv`, `.aac`), then Go's built-in table and the host's MIME database (`mime.TypeByExtension`), then content sniffing. See [Content-Type for static files](#content-type-for-static-files) |
| Precompressed assets | `.br` then `.gz` sidecars served when the client accepts them |
| Error pages | per-status file (served) or URL (302 redirect) |

### Content-Type for static files

Go's built-in MIME table covers common web and media types (`.html`, `.css`,
`.js`, `.mp4`, `.m4a`, `.mp3`, `.webm`, `.ogg`, `.wav`, `.vtt`, `.flac`, ...).
For anything else it reads the host's MIME database (`/etc/mime.types` and
similar on Unix, the registry on Windows). The distroless container image has
no such database, so without help HLS playlists would be sniffed as
`text/plain`, DASH manifests as `text/xml`, and segments as
`application/octet-stream`.

Jul therefore sets these types itself (#510):

| Extension | Content-Type | Source |
| --- | --- | --- |
| `.m3u8` | `application/vnd.apple.mpegurl` | RFC 8216 §4 |
| `.mpd` | `application/dash+xml` | ISO/IEC 23009-1, IANA |
| `.ts` | `video/mp2t` | RFC 3555, IANA |
| `.m4s` | `video/iso.segment` | IANA |
| `.mkv` | `video/matroska` | RFC 9559 |
| `.aac` | `audio/aac` | IANA |

**Precedence without an explicit extension table.** For these six extensions Jul's table wins over the host
database, so a container and a host serve the same file with the same type.
This matters in practice: the Debian/Ubuntu `media-types` package maps `.ts` to
`text/vnd.trolltech.linguist` (Qt translation sources), which strict HLS players
reject. Every other extension uses Go's table, then the host database, then
sniffing. Precompressed sidecars (`.br`/`.gz`) carry the type of the original
file. Configurable overrides are available through the scoped MIME policy below.

### Listener-scoped server fields

A `[[servers]]` block is a virtual host, but a few of its fields describe the
listening socket that several virtual hosts share. Those are resolved once per
`listen` address: the timeouts and `max_header_bytes` take the **first** block's
value, while `h2c` and `http3.enabled` are enabled if **any** block on the
address enables them. `jul lint` warns when blocks disagree, naming the winning
and the ignored block; see
[the configuration reference](configuration.md#fields-resolved-once-per-listen-address).

`client_max_body_size` is *not* in that set — the router applies the matched
virtual host's limit per request.

## Reverse proxy

Built on the standard library's `httputil.ReverseProxy` over a balancing
transport that picks a backend from the named (or anonymous) upstream pool.

| Aspect | Behaviour |
| --- | --- |
| Target | `proxy_pass` references a named upstream or a single hardcoded backend (static config only) |
| Forwarded headers | `X-Forwarded-*` regenerated from Jul's own view of the request (see [Forwarded headers to the backend](#forwarded-headers-to-the-backend)); `$proxy_add_x_forwarded_for`, `$remote_addr`, `$realip_remote_addr`, `$host`, `$scheme`, `$ssl_client_*` expandable in custom `headers` |
| Failover | one retry per backend, **idempotent methods only** (GET/HEAD/OPTIONS/TRACE/PUT/DELETE) and only when the body is re-readable |
| Timeouts | `proxy_connect_timeout` (default 10s); `proxy_read_timeout` / `proxy_send_timeout` are per-read / per-write **inactivity** bounds (NGINX semantics) — they cap the gap between successive reads of the response (headers and slow-trickle body) or writes of the request, not the total transfer, so a steady stream is never cut off; both default to unbounded. 90s idle keep-alive |
| Connection reuse | `MaxIdleConns` 100, `MaxIdleConnsPerHost` 32, HTTP/2 attempted. One transport per handler generation, so a `backend_tls` change never lets a new request reuse a connection verified under the old policy |
| Backend TLS | `https://` targets use the resolved [`backend_tls`](upstreams.md#backend_tls) policy — private roots, client certificate, verified name, minimum version, peer identities. A route configured for `https` never downgrades to plaintext |
| WebSocket / SSE | `Connection: Upgrade` (HTTP `101`) spliced bidirectionally; `text/event-stream` and chunked responses streamed (flushed per write, never buffered). Both work with `cache = true`: an upgrade bypasses the cache and an event stream is never stored |
| Error mapping | 503 no eligible backend / circuit open / overloaded / at capacity, 504 timeout, 502 connection or backend-TLS-identity failure, **499** client disconnected. See [the failure taxonomy](#upstream-failure-taxonomy) |

### Upstream failure taxonomy

The status a client sees and the reason an operator sees are different
resolutions of the same event. Four reasons are all `503` to a client and are
never merged for an operator: "the backends are gone" and "Jul is deliberately
not calling them" call for opposite responses.

| Reason | HTTP | gRPC | Meaning |
| --- | --- | --- | --- |
| `upstream_unavailable` | 503 | `UNAVAILABLE` | No eligible backend (admin, discovery or active health) |
| `circuit_open` | 503 | `UNAVAILABLE` | Every candidate's circuit is open |
| `proxy_overloaded` | 503 + `Retry-After` | `UNAVAILABLE` | Admission rejected the request |
| `backend_at_capacity` | 503 | `UNAVAILABLE` | Every candidate is at `max_active_per_backend` |
| `upstream_connect_failed` | 502 | `UNAVAILABLE` | Dial, handshake or transport failure |
| `upstream_timeout` | 504 | `DEADLINE_EXCEEDED` | A backend transport timeout elapsed |
| `upstream_tls_identity` | 502 | `UNAVAILABLE` | The backend failed to prove its identity (deterministic, never retried) |
| `retry_budget_exhausted` | last attempt's status | last attempt's code | Retries suppressed by the pool budget |
| `retry_deadline_exhausted` | 504 | `DEADLINE_EXCEEDED` | The overall retry deadline was consumed |
| `request_not_replayable` | last attempt's status | last attempt's code | Method, body or an already-started response forbade another attempt |
| `client_cancelled` | 499 | `CANCELLED` | The inbound request context was cancelled — the client went away |
| `client_deadline` | 504 | `DEADLINE_EXCEEDED` | The deadline supplied by the inbound caller elapsed; backend health remains neutral |
| `client_request_body` | 400 (413 over `client_max_body_size`) | `INVALID_ARGUMENT` | The inbound request body could not be read while it was streamed to the backend (malformed chunked framing, over the size limit, or cut off by the client); backend health remains neutral and the request is not retried |

Retry suppression never overwrites the status a backend actually produced:
reporting 503 because a budget was spent would hide a 500 the client needs.

**Overload is 503, not 429.** `429` means the *client* sent too many requests and
is already Jul's rate-limiter status; overload is not the client's fault, and
`Retry-After` is defined for 503. The gRPC consequence follows: overload is
`UNAVAILABLE`, not `RESOURCE_EXHAUSTED`, because `RESOURCE_EXHAUSTED` maps back
to 429 and would contradict the HTTP path.

**Client cancellation records 499**, nginx's non-IANA status, and this is a
deliberate change: it was previously recorded as 504. The client has already
disconnected, so nothing is transmitted either way and this is purely the
recorded status — but recording 504 inflated "gateway timeout" with requests
where nothing timed out.

Telling the two cancellations apart matters. `context.Canceled` reaches the
classifier both from a client going away *and* from Jul's own retry deadline,
which derives its context from the inbound one. Only a cancellation of the
**inbound** request context is a client disconnect; one of Jul's own is
`retry_deadline_exhausted`, and 504.

A reason is a closed enum, safe as a metric label and an access-log field. A
backend address, route path, tenant identifier or raw error text is never one.

### Forwarded headers to the backend

Every inbound `X-Forwarded-*` header is discarded and replaced. What Jul sends
is built from its own trusted knowledge — the canonical client derived by the
listener's [`client_address`](configuration.md#client-address-and-trusted-proxies)
policy, and the peer the request actually arrived from — never by appending to
what the client sent.

```
X-Forwarded-For: <canonical client>, <direct peer>
```

The peer is omitted when it equals the client, which is the direct case. Exact
emission per deployment shape:

| Inbound | Emitted `X-Forwarded-For` |
| --- | --- |
| Direct client `C`, no policy | `C` |
| Direct client `C` sending `X-Forwarded-For: 10.9.9.9` | `C` — the spoofed chain is discarded |
| Client `C` → trusted proxy `P` → Jul | `C, P` |
| Client `C` → trusted `P1` → trusted `P2` → Jul | `C, P2` — intermediate trusted hops are dropped |
| Untrusted peer `X` asserting `C` | `X` |
| Trusted peer `P` sending a malformed chain | `P` |

**The multi-proxy case is deliberately lossy.** Jul is the last hop before the
backend, and reconstructing the full inbound chain would re-inject third-party
data into a channel the backend authenticates. Full fidelity is restorable later
without a breaking change.

The NGINX-compatible variables follow the same model:

| Variable | Value |
| --- | --- |
| `$remote_addr` | the **canonical client**, matching NGINX with its realip module configured — which is what `client_address` expresses. With no trusted proxy it is the transport peer, so a direct deployment is unchanged. |
| `$realip_remote_addr` | the **direct transport peer**, NGINX's own name for the address the connection came from |
| `$proxy_add_x_forwarded_for` | the same trusted chain shown above |

Custom `headers` are applied **after** the forwarding headers are constructed,
so an explicit operator value wins — and only an operator can set one. Nothing a
client sends can reintroduce itself into a forwarded header.

### WebSocket & streaming passthrough

The reverse proxy transparently carries long-lived streaming protocols with no
special configuration:

- **WebSocket** — an `Upgrade` request that the backend answers with `101
  Switching Protocols` is hijacked and spliced bidirectionally, so text and
  binary frames flow through untouched. This is the transport behind Apollo
  GraphQL subscriptions (`graphql-ws`) and Socket.IO / engine.io.
- **Server-Sent Events** — `text/event-stream` (and any chunked or
  unknown-length) response is flushed to the client per write rather than
  buffered, so Node/Python SSE endpoints deliver events in real time.

Both are pinned by passthrough conformance tests
(`TestProxyWebSocketPassthrough` drives a real WebSocket echo with text and
binary frames; `TestProxyServerSentEventsStreaming` proves events are streamed,
not buffered). WebSocket upgrades use HTTP/1.1 `Upgrade` on HTTP/1.1 frontends
and RFC 8441/RFC 9220 Extended CONNECT on HTTP/2 and HTTP/3 frontends. For
Extended CONNECT, Jul routes and authorizes the validated WebSocket request
with GET semantics while retaining CONNECT on the wire, and reports success
only after the selected backend accepts the WebSocket handshake. HTTP/1.1 is
the default backend; native HTTP/3 is an opt-in per-upstream protocol, while
native HTTP/2 upstreams remain unsupported. HTTP/2 advertisement is disabled
unless `GODEBUG=http2xconnect=1` is set before startup; the setting is
process-wide and requires a restart to change. See
[HTTP/3 (QUIC)](http3.md#known-limitations). The
[runnable configuration](../testdata/websocket-extended-connect.toml) shows a
TLS frontend and an HTTP/1.1 WebSocket backend route.

Both also work with `cache = true` on the same location. An upgrade request
bypasses the cache before lookup and reaches the handler with the untouched
response writer, and an event stream is streamed but never stored; see
[Upgrades, streaming and ResponseWriter transparency](cache.md#upgrades-streaming-and-responsewriter-transparency).
`TestWebSocketThroughCachedProxy` and `TestWebSocketThroughFullMiddlewareChain`
drive a real handshake through a cached route, the second through the complete
production middleware chain.

### Optional `ResponseWriter` interfaces

Every response-writer wrapper in the chain — metrics, access log, tracing,
compression and the response cache — is built with `internal/respwriter`, which
exposes **exactly** the optional interfaces the underlying writer implements:
`http.Flusher`, `http.Hijacker`, `http.Pusher`, `io.ReaderFrom`, plus
`Unwrap() http.ResponseWriter` for `http.ResponseController`.

Neither half of that is optional. Hiding an interface stalls SSE and breaks
upgrades; advertising one the connection does not have is worse, because a
handler branches on the type assertion rather than on the error it gets back. On
**HTTP/2 and HTTP/3 there is no connection to hijack**, and `w.(http.Hijacker)`
correctly fails; `http.NewResponseController(w).Hijack()` returns
`http.ErrNotSupported`. The behaviour is pinned by the 16-combination interface
matrix in `internal/respwriter`.

## FastCGI / uWSGI

| Aspect | FastCGI | uWSGI |
| --- | --- | --- |
| Transport | `gofast` with a small client pool | custom uWSGI packet protocol (modifier1 = 0) |
| Address | `fastcgi_pass` (`unix:…` or `tcp://…`) | `uwsgi_pass` (`unix:…` or `tcp://…`) |
| Connection reuse | pooled | reconnect per request |
| Script name | `scriptNameFor` appends the index file (default `index.php`) for directory requests | n/a |
| Param overrides | `fastcgi_params` (last write wins) | — |

> **SCGI is not implemented.**

### Client address in the CGI environment

| Param | Value |
| --- | --- |
| `REMOTE_ADDR` | the canonical client derived by the listener's [`client_address`](configuration.md#client-address-and-trusted-proxies) policy — the transport peer unless the peer is a trusted proxy |
| `REMOTE_PORT` | the transport port. An address asserted by a proxy carries no port, so this always describes the real connection. |
| `JUL_PEER_ADDR` | the direct transport peer, always available as a separate fact |
| `HTTP_X_FORWARDED_FOR` | **overwritten** with Jul's own trusted chain, exactly as sent to a proxied backend |

The inbound `X-Forwarded-For` is never passed through: the application cannot
tell a trusted chain from an attacker-supplied one, so Jul replaces it with what
it knows rather than laundering client input into the CGI environment.

## Load balancing

Configured per upstream via `strategy`:

| Strategy | Behaviour |
| --- | --- |
| `round_robin` *(default)* | lock-free rotation, ignores weight |
| `weighted_round_robin` | smooth weighted round-robin (NGINX algorithm), proportional to `weight` |
| `least_conn` | fewest in-flight requests |
| `consistent_hash` | weighted rendezvous hashing of a bounded key (`client_ip`, a header or a cookie) over the eligible backends; keyless requests use `hash.fallback` — see [upstreams.md](upstreams.md#consistent-hash-affinity) |

Each backend has a circuit breaker: after `max_fails` (default 3) consecutive
failures it is taken out of rotation for `fail_timeout` (default 10s), then
tested by at most `circuit_half_open_probes` requests (default 1) before it is
returned to full traffic. There is **no** `ip_hash` / `random` strategy and no
outlier ejection. For client-IP affinity use `strategy = "consistent_hash"`
with the `client_ip` hash key ([upstreams.md](upstreams.md#consistent-hash-affinity)).

## Core middleware

### Execution order

The global chain wraps every request, outermost first: `RequestID` →
`ClientAddress` → tracing → metrics/access-log observers → `Recover` →
compression. Inside the router, each location composes its own chain, also
outermost first (ADR 0018 §10):

```
response-header/CORS wrapper   (§8/§9: applies once, at the first status >= 200;
                                 1xx passes straight through)
location-scoped recover        (a panic here still gets the location's policy headers)
plugins (WASM middleware)
ClientCert
CORS preflight terminator      (§10: decide, then guard, then 204 — see below)
Auth
Rate limit (per-request)
WAF
BodyLimit
cache
action
```

The response-header/CORS wrapper and the location-scoped recover are installed
automatically whenever a location has `response_headers` or `cors`; a location
with neither installs no wrapper and allocates nothing. The preflight
terminator exists only when `cors.enabled = true`:

```
not a preflight     -> pass through untouched
evaluate approval   -> pure, three header fields, no side effects
not approved        -> pass through untouched; Auth/RateLimit/WAF handle it normally
approved            -> rate-limit check (own scope, keyed by client address)
                       -> WAF check (the location's own compiled firewall)
                       -> 204, no upstream contact, no cache interaction
```

An approved preflight is the **only** case that skips `Auth` (Fetch sends
preflights without credentials); it is still rate-limited and WAF-checked. See
[configuration.md](configuration.md#response-headers-and-cors) for the schema.

| Middleware | Trigger | Behaviour |
| --- | --- | --- |
| Request ID | always | `X-Request-ID` (incoming preserved or generated) |
| Recover | always | converts a panic to 500; re-panics `http.ErrAbortHandler` |
| Response-header/CORS wrapper | `response_headers` or `cors` set | applies operations and CORS grants once, at the first final status |
| Location recover | same as above | a panic after route selection still carries the location's policy headers |
| CORS preflight terminator | `cors.enabled = true` | decide-then-guard 204 for an approved preflight |
| Body limit | always | `client_max_body_size`: an oversized declared `Content-Length` is rejected with 413 before the body is read; an unknown length trips via `MaxBytesReader` → 413 |
| Access log | when a sink is set | structured `slog` access records |
| Rate limit | when enabled | 32-shard token bucket |
| Compression | `compression` build tag | response compression |

## Metrics

jul exposes Prometheus metrics on the admin `/metrics` endpoint from a private
registry (only `jul_*` series plus the standard Go/process collectors). Every
label is **bounded by construction** — the label set below is a policy, enforced
by the machine-readable [metric contract](metrics-contract.json) and regression
tests in `internal/observability`. CI freezes the released `v1.32.0` families,
checks every current name/type/help/label tuple, and fails if documentation or
collectors drift. This keeps Prometheus series counts predictable as the feature
set grows.

### Label cardinality policy

Labels fall into three classes by what bounds them:

- **Fixed** — a small, closed enum fixed in the code (e.g. `code`, `state`,
  `result`, `action`, `proto`, `direction`, `reason`, `encoding`, `key`). These
  cannot grow with traffic or config.
- **Config/topology-bounded** — one series per configured or discovered object
  (`pool`, `backend`, `plugin`, `domain`, `rule`, and the gRPC `method` full
  name). These grow only with your configuration, not with client input; on very
  large or highly dynamic pools/domain sets they are the labels to watch (see the
  [operator playbook](#operator-playbook-keeping-cardinality-bounded)).
- **Client-derived** — values a client can influence. There are exactly two, and
  both are capped by design: the HTTP request `method` (folded to a fixed set,
  see below) and `host` (opt-in, empty by default, see below).

| Metric | Labels | Bound |
| --- | --- | --- |
| `jul_http_requests_total` | `method`, `host`, `code` | method folded to a fixed set · host opt-in · code = status |
| `jul_http_request_duration_seconds` | `method`, `host` | as above (buckets fixed) |
| `jul_http_requests_in_flight` | — | single series |
| `jul_http_response_bytes_total` | — | single series (#431: HTTP response-body bytes, post-compression; excludes bytes after a hijack) |
| `jul_download_pacing_charged_bytes_total` | — | single series (settled charges; a panicking writer conservatively charges the grant) |
| `jul_download_pacing_enabled` | — | single series (accounting is content-encoded bytes accepted by the response writer, not network emission) |
| `jul_download_pacing_failures_total` | `phase`, `reason` | fixed commitment phases and failure reasons; at most 15 series |
| `jul_download_pacing_grants` | — | single series |
| `jul_download_pacing_post_admission_refusals_total` | `reason` | fixed (`timeout`/`queue_full`/`unavailable`/`unknown`) |
| `jul_download_pacing_queue_rejections_total` | — | single series |
| `jul_download_pacing_reserved_bytes` | — | single series |
| `jul_download_pacing_selections_total` | `outcome` | fixed selection, bypass and rejection outcomes |
| `jul_download_pacing_waiters` | — | single series |
| `jul_download_pacing_waits_total` | — | single series |
| `jul_upload_pacing_charged_bytes_total` | — | single series (bytes read from the client and charged once across inspection and forwarding) |
| `jul_upload_pacing_enabled` | — | single series |
| `jul_upload_pacing_failures_total` | `reason` | fixed (`read_stall_timeout`/`max_duration`/`read_timeout`/`unknown`) |
| `jul_upload_pacing_grants` | — | single series |
| `jul_upload_pacing_queue_rejections_total` | — | single series |
| `jul_upload_pacing_refusals_total` | `reason` | fixed admission, transition, unavailable and unsupported reasons |
| `jul_upload_pacing_reserved_bytes` | — | single series |
| `jul_upload_pacing_selections_total` | `outcome` | fixed selection, disabled and rejection outcomes |
| `jul_upload_pacing_waiters` | — | single series |
| `jul_upload_pacing_waits_total` | — | single series |
| `jul_download_pacing_subpool_waiters`, `jul_upload_pacing_subpool_waiters` | `pool` | current child-budget waiters |
| `jul_download_pacing_subpool_grants`, `jul_upload_pacing_subpool_grants` | `pool` | outstanding child grants |
| `jul_download_pacing_subpool_charged_bytes_total`, `jul_upload_pacing_subpool_charged_bytes_total` | `pool` | settled child body bytes |
| `jul_download_pacing_subpool_waits_total`, `jul_upload_pacing_subpool_waits_total` | `pool` | acquisitions queued at the child |
| `jul_download_pacing_subpool_queue_rejections_total`, `jul_upload_pacing_subpool_queue_rejections_total` | `pool` | acquisitions refused by the full child queue |
| `jul_download_pacing_subpool_reserved_demand_ready_events_total`, `jul_upload_pacing_subpool_reserved_demand_ready_events_total` | `pool` | reserved demand becoming schedulable while another source held a parent permit |
| `jul_download_pacing_subpool_last_reserved_demand_ready_timestamp_seconds`, `jul_upload_pacing_subpool_last_reserved_demand_ready_timestamp_seconds` | `pool` | latest reserved-demand readiness timestamp, or zero with no observation |

[Named pacing pool metrics](observability.md#named-pacing-pool-metrics) use
at most 32 live, configuration-owned pool names per metric and direction.
| `jul_cache_events_total` | `state` | fixed (`HIT`/`MISS`/`STALE`/`REVALIDATED`/`BYPASS`) |
| `jul_cache_revalidations_total` | `outcome` | fixed (`stored`/`not_modified`/`uncacheable`/`origin_error`/`canceled`/`panic`/`no_lease`/`deduplicated`) |
| `jul_cache_capture_skipped_total` | `reason` | fixed (`oversize`/`budget`) |
| `jul_cache_fill_locks_total` | `outcome` | fixed (`wait`/`reused`/`not_reusable`/`uncacheable`/`timeout`/`canceled`) |
| `jul_cache_invalidation_entries_total` | `tier` | fixed (`memory`/`disk`) |
| `jul_cache_invalidations_total` | `selector`, `outcome` | fixed (`exact_url`/`prefix`/`glob`/`tag`/`host`/`key`/`all`) × fixed (`succeeded`/`succeeded_no_matches`/`partial_failure`/`failed`/`canceled`/`cache_disabled`) |
| `jul_cache_range_requests_total` | `outcome` | fixed (`hit`/`fill`/`fallback`/`if_range_full`/`unsatisfiable`/`invalid`) |
| `jul_cache_tag_ingest_skipped_total` | `reason` | fixed (`invalid`/`oversize`/`index_limit`) |
| `jul_cache_bytes`, `jul_cache_max_bytes`, `jul_cache_entries`, `jul_cache_evictions_total` | `tier` | fixed (`memory`/`disk`) |
| `jul_storage_bytes` | `category`, `kind` | fixed (7 Jul-owned storage categories × `available`/`total`; never a path, mount or device) |
| `jul_storage_write_health` | `sink`, `state` | fixed (`cache`/`access_log`/`audit_log`) × fixed (`unknown`/`ok`/`failing`) |
| `jul_http_response_compressed_total` | `encoding` | fixed content codings |
| `jul_http_ratelimited_total` | `key` | fixed (`ip`/`header`/`jwt`) |
| `jul_quota_decisions_total` | `mode`, `reason` | fixed (`enforce`/`observe`/`unknown`) × fixed quota denial reasons |
| `jul_http_backend_dial_failures_total` | `reason` | fixed (`timeout`/`refused`/`no_backend`/`other`) |
| `jul_client_addr_derivations_total` | `source`, `result` | fixed (3 × 4 enums, never an address) |
| `jul_auth_decisions_total` | `method`, `result` | fixed gate × `allow`/`deny` |
| `jul_waf_events_total` | `action`, `rule` | `block`/`detect` × loaded rule IDs |
| `jul_waf_investigation_events_total` | `result` | fixed (`recorded`/`truncated`/`dropped`/`sampled_out`) |
| `jul_waf_protection_changes_total` | `transition` | fixed (`initial`/`unchanged`/`tightened`/`weakened`/`reloaded`) |
| `jul_security_posture_findings` | `area`, `severity` | fixed (`7 × 2`) |
| `jul_security_evidence_state` | `producer`, `state` | fixed (`4 × 5`) |
| `jul_waf_serving_routes` | `state` | fixed (`block`/`detect`/`disabled_override`/`unprotected`) |
| `jul_waf_transactions_total` | `mode`, `outcome` | fixed (`block`/`detect`) × fixed (`clean`/`matched_observed`/`interrupted_request`/`interrupted_response`/`rejected_body_limit`/`inspection_error`/`inspection_refused`) |
| `jul_egress_decisions_total` | `subsystem`, `result`, `reason` | fixed subsystem/result/reason enums |
| `jul_egress_dns_answers_total` | `subsystem`, `result` | fixed subsystem/result enums |
| `jul_upstream_backends_healthy` | `pool` | configured pools |
| `jul_upstream_active_requests` | `pool` | configured pools |
| `jul_upstream_pending_requests` | `pool` | configured pools |
| `jul_upstream_connections` | `pool` | configured pools |
| `jul_upstream_backends_eligible` | `pool` | configured pools |
| `jul_upstream_circuit_state` | `pool`, `state` | pools × 5 backend states |
| `jul_upstream_admission_rejected_total` | `pool`, `reason` | pools × the failure-reason enum |
| `jul_upstream_retry_attempts_total` | `outcome`, `pool` | pools × the retry stop-reason enum |
| `jul_upstream_retry_budget_denied_total` | `pool` | configured pools |
| `jul_upstream_circuit_transitions_total` | `pool`, `to` | pools × 5 backend states |
| `jul_upstream_affinity_keys_total` | `pool`, `status` | `consistent_hash` pools × 3 statuses (`hashed`/`missing`/`invalid`) |
| `jul_transport_retired_total` | `mode` | `graceful`/`forced` |
| `jul_upstream_backends` | `pool` | configured pools |
| `jul_discovery_errors_total` | `pool` | configured pools |
| `jul_discovery_installed_empty` | `pool` | current dynamic pools |
| `jul_discovery_last_success_timestamp_seconds` | `pool` | current dynamic pools |
| `jul_upstream_probes_total` | `pool`, `result` | pools × `success`/`failure` |
| `jul_upstream_probe_duration_seconds` | `pool` | configured pools |
| `jul_grpc_transcode_requests_total` | `method`, `code` | proto methods × status |
| `jul_grpc_transcode_stream_msgs_total` | `method`, `direction` | proto methods × `sent`/`recv` |
| `jul_grpc_proxy_streams_total` | — | single series |
| `jul_plugin_invocations_total` | `plugin`, `result` | configured plugins × `continue`/`stop`/`error` |
| `jul_plugin_duration_seconds` | `plugin` | configured plugins |
| `jul_plugin_panics_total` | `plugin` | configured plugins |
| `jul_plugin_instances` | `plugin` | configured plugins |
| `jul_plugin_instance_waits_total` | `plugin`, `result` | configured plugins × `acquired`/`rejected` |
| `jul_plugin_request_body_failures_total` | `plugin`, `reason` | configured plugins × `too_large`/`read_error`/`canceled`/`retired` |
| `jul_plugin_response_invocations_total` | `plugin`, `result` | configured plugins × `continue`/`reject`/`error` |
| `jul_plugin_response_duration_seconds` | `plugin` | configured plugins |
| `jul_plugin_response_body_unavailable_total` | `plugin`, `reason` | configured plugins × `none`/`too_large`/`streaming`/`encoded`/`partial`/`upgraded` |
| `jul_inspection_bytes` | `class` | `base`/`buffer`/`waf_state`/`audit` |
| `jul_inspection_evaluations` | `state` | `active`/`waiting` |
| `jul_inspection_rejections_total` | `reason`, `mode` | `bytes`/`waf_state`/`evaluation`/`audit`/`guest_capacity` × `enforce`/`observe` |
| `jul_inspection_audit_drops_total` | `reason` | `abandoned_full`, `budget` |
| `jul_inspection_audit_abandoned` | `measure` | `calls`/`bytes` |
| `jul_inspection_guest_instances` | `state` | `starting`/`idle`/`busy`/`closing`/`failed_retained` |
| `jul_inspection_guest_capacity_bytes`, `jul_inspection_guest_capacity_bytes_limit` | — | single series each |
| `jul_inspection_body_timeouts_total` | `protocol`, `result` | `h1`/`h2`/`h3` × `timeout`/`would_timeout`/`unsupported` |
| `jul_inspection_leases`, `jul_inspection_bytes_limit`, `jul_inspection_evaluations_limit`, `jul_inspection_unslotted_logging_total`, `jul_inspection_abandoned_evaluations`, `jul_inspection_committed_overruns_total` | — | single series each |
| `jul_listener_conns` | — | single series |
| `jul_http3_connections` | — | single series |
| `jul_http3_altsvc_transitions_total` | `to` | `advertise`/`clear` |
| `jul_stream_active_conns` | `proto` | `tcp`/`udp` |
| `jul_stream_backend_dial_failures_total` | `proto`, `reason` | `tcp`/`udp` × fixed (`timeout`/`refused`/`no_backend`/`other`) |
| `jul_stream_bytes_total` | `proto`, `direction` | `tcp`/`udp` × `up`/`down` |
| `jul_stream_udp_sessions_evicted_total` | `reason` | `idle`/`lru` |
| `jul_stream_udp_sessions_rejected_total` | — | single series |
| `jul_tls_cert_expiry_seconds` | `domain` | configured/served domains |
| `jul_acme_renewals_total` | — | single series |
| `jul_mtls_crl_next_update_timestamp_seconds` | `listen` | configured listen addresses with a CRL |
| `jul_mtls_handshakes_total` | `result` | `verified`/`rejected` |
| `jul_reload_total` | `source`, `outcome` | fixed trigger/outcome enums |
| `jul_reload_duration_seconds` | `source`, `outcome` | fixed trigger/outcome enums; buckets fixed |
| `jul_reload_in_progress` | — | single series |
| `jul_reload_phase_duration_seconds` | `phase`, `outcome` | fixed phase/outcome enums; buckets fixed |
| `jul_reload_timeout_total` | `phase` | fixed reload-phase enum |
| `jul_config_stage_restart_total` | `result` | fixed stage/discard result enum |
| `jul_config_pending_restart` | — | single series |
| `jul_config_authority_drift` | — | single series |
| `jul_config_authority_denied_total` | `reason` | fixed managed-operation enum (never a path or actor) |
| `jul_managed_apply_finalized_total` | `operation`, `mode`, `outcome`, `restored` | fixed managed-operation/lifecycle enums |
| `jul_managed_apply_finalization_errors_total` | `component` | fixed finalizer-component enum |
| `jul_managed_apply_history_total` | `operation`, `result` | fixed managed-operation/history-result enums |
| `jul_managed_apply_terminal_registry_entries` | — | single bounded count |
| `jul_managed_apply_terminal_lookup_total` | `result` | fixed lookup-result enum |

Notably absent from every label set — deliberately — are the request **path**,
**query string**, **client IP**, **user-agent**, and raw **Host**: those are
unbounded, client-controlled dimensions. Per-path and per-host detail is instead
exposed through the bounded, in-memory Console projections (Top Failing Routes,
Request Samples, Traffic Sources), never as Prometheus labels.

### The request `method` label is folded to a fixed set

HTTP permits arbitrary request-method tokens, and the method is client-controlled,
so a hostile or buggy client could otherwise mint one `jul_http_requests_total`
series per novel method (times host, times code). jul therefore records only the
standard methods verbatim — `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`,
`CONNECT`, `OPTIONS`, `TRACE` — and folds every other value to a single `other`
series. The `method` label is thus bounded to at most ten values by construction;
no configuration is required.

### The `host` label is opt-in

`host` is recorded on `jul_http_requests_total` and
`jul_http_request_duration_seconds` only when explicitly enabled. The Host header
is client-controlled, so populating it unconditionally lets a flood of distinct
Host values explode metric cardinality (one series per host, per method, per
code) and exhaust scrape memory. By default the label is therefore emitted with
an **empty value**, collapsing every request into one stable series.

Enable it only when the set of hosts is bounded (e.g. a handful of configured
`server_names`):

```toml
[observability.metrics]
host_label = true
```

The setting is read once at startup (like `[observability.tracing]`); a reload
does not change it. If you enable `host_label` on an edge that receives
arbitrary Host headers, pair it with a scrape-time relabel rule that keeps only
known hosts and drops the rest, for example:

```yaml
metric_relabel_configs:
  - source_labels: [host]
    regex: (app\.example\.com|api\.example\.com)
    action: keep
```

### Operator playbook: keeping cardinality bounded

The client-derived labels are safe by default (method is capped; host is
opt-in). The dimension to plan for at scale is the **config/topology-bounded**
group — chiefly `backend` on large or rapidly-churning discovery pools, and
`domain` when serving on-demand ACME certificates for many hostnames. A working
budget: total series ≈ Σ(per-metric label-value products); the request metrics
dominate at roughly `methods (≤10) × hosts (1 unless opted-in) × status codes`.

Guidance:

1. **Leave `host_label` off** on any edge exposed to arbitrary Host headers; rely
   on the Console Traffic Sources panel for per-host visibility instead.
2. **Scrape-drop noisy topology labels** you do not alert on. For example, to
   drop the on-demand TLS expiry gauge for domains you do not track:

   ```yaml
   metric_relabel_configs:
     - source_labels: [__name__, domain]
       regex: jul_tls_cert_expiry_seconds;.+\.example\.net
       action: drop
   ```

3. **Bound on-demand TLS** `domain` growth by dropping the expiry gauge for
   hostnames you do not track, or by keeping only your apex/wildcard domains:

   ```yaml
   metric_relabel_configs:
     - source_labels: [__name__, domain]
       regex: jul_tls_cert_expiry_seconds;(.+\.)?example\.com
       action: keep
   ```

4. **Set a per-target sample limit** as a backstop so a mistaken config cannot
   overwhelm the TSDB:

   ```yaml
   scrape_configs:
     - job_name: jul
       sample_limit: 5000
       static_configs: [{ targets: ["jul.internal:9090"] }]
   ```

The `jul_*` label names are part of the compatibility surface
([compatibility.md](compatibility.md)); a change to the policy table above is a
documented, tested change, so your relabel rules stay stable across upgrades.


## Benchmarks

Representative CPU costs of the hot path (Windows, amd64, Virtual CPU @ 3.41GHz;
numbers are indicative — run `go test -bench` on your own hardware).

| Benchmark | Time/op | Allocs/op |
| --- | --- | --- |
| `BenchmarkHostScore/exact` | ~115 ns | 0 |
| `BenchmarkHostScore/wildcard` | ~103 ns | 0 |
| `BenchmarkMatchLocation/exact` | ~6 ns | 0 |
| `BenchmarkMatchLocation/prefix` | ~39 ns | 0 |
| `BenchmarkMatchLocation/regex` | ~187 ns | 0 |
| `BenchmarkMatchLocation/fallback` | ~96 ns | 0 |
| `BenchmarkBalancerRoundRobin` (8 backends) | ~15 ns | 0 |
| `BenchmarkBalancerWeightedRR` (8 backends) | ~36 ns | 0 |
| `BenchmarkBalancerLeastConn` (8 backends) | ~13 ns | 0 |
| `BenchmarkPoolPick` (full hot path, 4 backends) | ~91 ns | 1 (32 B) |
| `BenchmarkStaticServe` (small file, end to end) | ~450 µs | 53 (7.6 KB) |

Routing and balancer selection are allocation-free. The static-serve number is
dominated by per-request filesystem `open`/`stat` syscalls (filesystem-bound,
not CPU-bound) and varies widely by OS and disk.

Reproduce:

```
go test -run '^$' -bench . -benchmem ./internal/router/ ./internal/upstream/ ./internal/handler/
```

## Security / threat notes

| Threat | Status | Mechanism |
| --- | --- | --- |
| Path traversal | 🟢 safe | static `root` opened with `os.Root`; `..` cannot escape (`TestStaticTraversalBlocked`) |
| FastCGI `SCRIPT_NAME` traversal | 🟢 safe | `scriptNameFor` cleans to an absolute path with no `..` segment (`FuzzScriptName`) |
| SSRF | 🟢 safe by design | `proxy_pass` is static config; no request input selects the upstream target |
| Header injection / CRLF | 🟢 safe | Go `net/http` rejects embedded CR/LF; custom headers use simple variable substitution (no eval) |
| Request smuggling | 🟢 safe | strict `net/http` request parsing; every forwarded request is re-serialized, so Jul never relays the client's framing. An HTTP/1.x request with a chunked body, or an HTTP/1.0 request with a body method and no `Content-Length`, closes its connection after the response (RFC 9112 §6.1, §6.3), so bytes a Content-Length-framing front proxy treated as body are never served as a second request |
| DoS (large bodies) | mitigated | `client_max_body_size` → 413 (default 1 MiB per server; override per location) |
| DoS (slow clients) | partial | `read_header_timeout` (default 10s) bounds headers; `read_timeout` / `write_timeout` and `proxy_read_timeout` / `proxy_send_timeout` are unset by default. See [recommended limits](#recommended-limits-for-internet-facing-listeners) |

### Recommended limits for internet-facing listeners

Several bounds are off by default so that SSE, WebSocket and large transfers
are never severed. On a listener reachable from other hosts, choose them
explicitly:

| Setting | Scope | Default | Suggested starting point |
| --- | --- | --- | --- |
| `proxy_read_timeout` / `proxy_send_timeout` | location | unbounded | `60s`. These are **inactivity** bounds, so a steadily streaming response or upload is never cut |
| `send_timeout` | server / location | off (`0`) | `60s` to bound stalled downstream writes without a whole-response cap; location omission inherits and explicit zero disables |
| `read_timeout` | server | unbounded | `60s` where no route accepts long uploads; it caps reading the **whole** request, body included |
| `write_timeout` | server | unbounded | leave unset if any route streams (SSE, downloads, WebSocket); otherwise `60s`. It caps the **whole** response |
| `client_max_body_size` | server / location | 1 MiB | the largest body each route must accept; pair it with `waf.request_body_limit` on WAF routes |
| `read_header_timeout` | server | 10s | keep |
| `idle_timeout` | server | 60s | keep |

`jul lint` warns when a non-loopback listener sets none of `read_timeout`,
`write_timeout`, `send_timeout`, `proxy_read_timeout` or `proxy_send_timeout`
(#511/#518).

### Downstream write inactivity

The additive capability is Beta / merged; it does not inherit Core HTTP's
existing GA/soak evidence. [Runnable configuration](../testdata/send-timeout.toml)
shows a server default, location override and explicit disable. The Console
Status overview reports whether defaults or overrides are configured.

On HTTP/1.1, `send_timeout` tracks partial byte progress at the underlying
connection, before TLS. A progressing write refreshes the inactivity interval
even when one response-body `Write` has not completed. Internal progress checks
are bounded by one eighth of the configured interval, capped at 25ms; no-progress
expiry uses the configured interval rather than a whole-body write lifetime.
Informational headers, final chunks and trailers use the same connection policy.
A quiet application gap with no pending output does not itself time out.

TLS HTTP/2, h2c and HTTP/3 expose only per-stream **operation deadlines** through
the supported response-controller APIs. On these protocols a single large or
flow-controlled write can time out despite partial progress inside it. There is
no cross-protocol byte-progress guarantee: this limitation was explicitly
accepted for #518 rather than hidden by passing progressing-small-event tests.
Successful writes/flushes receive a fresh interval, and server-owned finalization
remains bounded. No shared connection-progress timer substitutes for HTTP/2/3
stream isolation.

The selected virtual host supplies the server default. A location's omitted
`send_timeout` inherits it; `send_timeout = "0s"` explicitly disables the
inactivity bound. Both settings rebuild handlers on reload: an admitted request
keeps its existing generation's value, and new requests use the replacement.
HTTP/1.1 uses connection-progress tracking; TLS HTTP/2, h2c and HTTP/3 use
the response stream's operation deadline. Compression, cache and plugin response writers
retain controller traversal and flush behavior.

`write_timeout` is unchanged and remains an absolute response cap. When it is
also configured, HTTP/1.1 progress never extends the actual listener deadline;
HTTP/2/3 refreshes are capped by the resolved write timeout from request handling
entry. The absolute deadline is restored between operations. Leave it unset for responses that intentionally
outlive an absolute cap. `send_timeout` is not bandwidth shaping, a byte-rate
guarantee, a handler-computation timeout, or a WebSocket frame timeout. Hijacked
WebSockets retain their existing idle/TCP behavior.

## Limits

Opt-in route metrics retain configuration-bounded IDs and host labels, never raw
request paths/Host values. Default metric shapes are unchanged; route dimensions
are restart-classified and retired inventory is pruned after publication. See
[per-route HTTP metrics](observability.md#per-route-http-metrics).

- **No SCGI** (FastCGI and uWSGI only).
- **No `ip_hash` / `random`** load-balancing strategies. Client-IP affinity is
  `strategy = "consistent_hash"` with the `client_ip` hash key
  ([upstreams.md](upstreams.md#consistent-hash-affinity)).
- **No `try_files` at the FastCGI level** (`try_files` is static-only).
- **No outlier ejection** — the circuit breaker counts consecutive attributed
  failures (transport/protocol faults plus any statuses opted into `circuit_on`),
  so a backend failing intermittently while its peers succeed is not ejected.
- **No per-backend rate limiting** (rate limiting is per-listener).
- `read_timeout` / `write_timeout` are **unset by default** (no slow-client
  protection until configured; `jul lint` warns on exposed listeners, see
  [recommended limits](#recommended-limits-for-internet-facing-listeners)).
- An unmatched request with no `/` fallback returns **501**, by design.

## GA status

Per [ADR 0003](adr/0003-maturity-and-ga.md), Core HTTP is **GA**. The soak test
(criterion 5) was completed on 2026-07-04.

| # | GA criterion | Status |
| --- | --- | --- |
| 1 | Behaviour matrix published | ✅ [host](#virtual-host-matching), [location](#location-selection), [static](#static-file-serving), [proxy](#reverse-proxy) (incl. [WebSocket/SSE passthrough](#websocket--streaming-passthrough)), [FastCGI/uWSGI](#fastcgi--uwsgi), [balancing](#load-balancing) tables |
| 2 | Published benchmark numbers | ✅ [Benchmarks](#benchmarks) (routing, balancing, static serve) |
| 3 | Documented known-limitations | ✅ [Limits](#limits) |
| 4 | Stable config/API contract (semver-guarded) | ✅ [compatibility policy](compatibility.md) (v1 tag at release) |
| 5 | Long-running soak test passed | ✅ soaked 8h windows 2026-07-04 (90.4M req, 0% err) — [evidence](soak-evidence.md#2026-07-04--track-2-extended-burn-in-local-windows-8-hours-50-workers) |
| 6 | Runnable example + docs | ✅ [testdata/static.toml](../testdata/static.toml), [testdata/vhosts.toml](../testdata/vhosts.toml) + this doc |
| 7 | Security / threat note | ✅ [Security / threat notes](#security--threat-notes) |
| 8 | Fuzzing where parsing is involved | ✅ `FuzzHostScore`, `FuzzMatchLocation` (router), `FuzzScriptName`, `FuzzParseSocketAddress` (FastCGI) |
| 9 | Self-explanatory Console surface | ✅ Console **Status** → *Traffic* group reports *Virtual hosts*, *Static file serving*, *Reverse proxy*, *FastCGI / uWSGI* |

All GA criteria are satisfied.

## Build tags

Core HTTP — virtual hosts, location matching, static serving, reverse proxy,
FastCGI/uWSGI, and load balancing — is **core**: it requires no build tags.
Optional middleware (e.g. compression) and protocols (HTTP/3, h2c, gRPC) are
documented separately and gated behind their own tags.

## See also

- [tls-acme.md](tls-acme.md) — TLS termination and automatic HTTPS
- [mtls.md](mtls.md) — mutual TLS / client-certificate authentication
- [compatibility.md](compatibility.md) — config/API stability policy
- [ga-push.md](ga-push.md) — GA hardening tracking log

## Unix-socket HTTP upstreams (#407)

A normal HTTP `proxy_pass = "http://<named-upstream>"` may select static
`unix:/path.sock` members. Unix HTTP uses the same request-body, streaming/SSE,
101 upgrade/WebSocket, timeout, retry, admission and circuit machinery as TCP.
The socket path is dial identity only: HTTP Host follows the Unix contract in
[upstreams.md](upstreams.md#http-over-unix-domain-sockets-407), and connection
reuse is isolated with an internal per-backend opaque key. The first tranche is
HTTP/1.1 over plaintext Unix sockets; it does not claim h2c, HTTP/2-over-Unix or
TLS-over-Unix support.

## Scoped MIME policy and response expiration

Optional `[mime]`, `[servers.mime]` and `[servers.locations.mime]` policies
resolve in that order. An explicit `types` table replaces the inherited
extension table, including an empty table; `default_type` inherits separately.
Configured tables take precedence over Jul's media/host tables. Unmapped
extensions use default_type, or application/octet-stream when an explicit
table has no fallback. Without a policy the existing media/Go/host/sniffing
behavior is retained. Explicit Content-Type headers and ordered
response_headers overrides take precedence. Precompressed files use the
original extension. Policies are copied into each handler generation, never
registered in Go's process-global MIME database.

Optional location `expires` is a signed whole-second response policy:
nonnegative values emit max-age and a relative Expires date; negative values
emit no-cache and a past date. It applies to the NGINX-compatible success/redirect
statuses listed in [migration guidance](nginx-importer.md#common-idioms-expiration-and-mime-523),
including HEAD, conditional 304 and partial 206 responses. Existing expiration
headers are replaced before ordered response_headers operations. It is outside
the cache, so downstream policy does not change origin storage eligibility and
cache hits recalculate Expires. Jul-generated CORS preflights retain their
existing dedicated response policy.

`proxy_buffering = false` on an HTTP proxy forces every write to flush
immediately. Omission retains Go's native automatic streaming policy; true is
rejected. This option does not introduce an aggregate response buffer.

The Console Status overview reports configured MIME, expiration and immediate
flushing by location count. The raw configuration editor exposes the full
policy, with generated schema/validation and hot reload. See
[configuration and bounds](configuration.md#mime-policy-and-response-expiration).
