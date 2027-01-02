# NGINX config importer

> Base importer: **Y1-09, GA/soaked** · Assessment/provenance/includes: **MIG-ASSESS, Beta/released in v2.0.0** · Build tag: `importer`. Later bounded stream, protocol, cache, mTLS and affinity translations are in the proposed v2.1.0 tree, not in the v2.0.0 tag. They are not universal NGINX equivalence. The base importer's cited five-minute validation is smoke; a [separate one-hour run](soak-evidence.md#2026-09-28--feature-specific-exact-head-one-hour-soaks-pr-482-head-9ab87c1--criterion-5-met-for-scoped-features) covers only the base single-file conversion path at that head.

A best-effort migration aid that converts NGINX configuration into Jul.IA TOML.
Common HTTP, server, location, upstream, TLS, compression, static-file, proxy,
redirect, rewrite, response-header, CORS, and trusted-client-address constructs
are translated. Every parsed directive also receives a deterministic migration
assessment result so unsupported or approximate behavior is never silently
lost.

Generated TOML is a draft, not a cutover certificate. Review every blocking and
approximate result and validate the candidate before deployment.

[Dynamic HTTP fallback](upstreams.md#dynamic-http-fallback) is a native Jul
policy and is **not applicable** as an automatic import of any NGINX directive.
In particular, an NGINX `backup` member is not an independent fallback pool
with its own trust and recovery window. Preserve the importer's existing
assessment and explicitly review any manual introduction of `fallback_upstream`.

## Usage

```bash
go build -tags importer ./cmd/jul

# Generate Jul TOML from one root file. Includes are not followed implicitly.
jul import nginx -o jul.toml /etc/nginx/nginx.conf

# Human or JSON assessment only.
jul import nginx --assess /etc/nginx/nginx.conf
jul import nginx --json /etc/nginx/nginx.conf

# Follow a real multi-file estate under an explicit root.
jul import nginx \
  --assess \
  --follow-includes \
  --root /etc/nginx \
  /etc/nginx/nginx.conf

# Generate TOML and a machine report when the complete tree is safe to read.
jul import nginx \
  --follow-includes \
  --include-root /etc/nginx \
  --input /etc/nginx/nginx.conf \
  --output jul.toml \
  --report migration-assessment.json
```

`--root` and `--include-root` are aliases. `--input` is an alternative to the
positional source path and `--output` is an alias for `-o`. Relative source
paths are the default; `--path-style absolute` is an explicit local-only choice.
`--source-order` changes only human assessment navigation.

The conversion command writes generated TOML to stdout or `-o` and prints the
legacy skipped-directive summary to stderr. The generated file's TODO header is
retained for compatibility. The versioned assessment is the authoritative
migration-evidence surface. See [NGINX migration
assessment](nginx-assessment.md), its [JSON
Schema](nginx-assessment.schema.json), and the [multi-file example
report](nginx-assessment.example.json).

## Include security

The default remains single-file and non-surprising: without
`--follow-includes`, Jul reads only the supplied root file and reports each
`include` as blocking. No hidden filesystem traversal occurs.

When traversal is enabled, Jul owns source discovery. `gonginx` parses one
already-bounded file at a time; its own include parser is not used.

### Root policy

- The assessment root defaults to the input file's directory.
- Relative includes resolve from the including file's directory.
- Absolute includes are accepted only when they remain inside the configured
  root.
- Jul checks both the cleaned lexical path and the evaluated symlink target.
- `..` escape, drive/UNC escape, and symlink escape fail closed.
- Network URLs, shell expansion, arbitrary directory crawling, and unrestricted
  host-root traversal are not supported.
- Reports use relative `/`-separated display paths by default and never expose
  an escaped host root in error text.

### Matching and order

Explicit files, standard filesystem globs, nested includes, and repeated
non-cyclic includes are supported. Glob matches are sorted deterministically.
Hidden files are excluded from wildcard matches. An invalid or unmatched glob
is blocking because the assessed source tree would otherwise be incomplete.
Repeated includes remain separate source instances with separate ancestry and
result IDs; they are not silently deduplicated.

Included directives are inserted at the include point before the existing
translator/classifier runs. A fragment included inside `http`, `server`,
`location`, or `upstream` keeps that context.

### Resource limits

| Flag | Default |
| --- | ---: |
| `--max-include-depth` | `16` |
| `--max-include-files` | `256` |
| `--max-include-file-bytes` | `4194304` |
| `--max-include-total-bytes` | `33554432` |
| `--max-include-glob-matches` | `1024` |

All values must be positive. A missing/unreadable source, malformed glob,
cycle, parse error, root/symlink escape, or limit breach produces a stable
blocking `NGX_INCLUDE_*` result at the responsible include. The report lists
sources already read and sets `source_policy.complete = false`. A followed but
incomplete tree never writes generated TOML.

## Directive support matrix

The translator walks the assembled directive tree top-down. ✅ is direct
translation, ⚠️ is approximate or conditionally supported, ❌ requires manual
porting, and **ignored** means the source controls the NGINX process rather than
the Jul request path.

### Top-level (`main` context)

| Directive | Status | Notes |
| --- | --- | --- |
| `http` | ✅ | Recursively translated. |
| `include` | ⚠️ | Blocking by default; informational after complete bounded expansion. |
| `stream` | ⚠️ | Bounded subset translated (#426); see [`stream` block](#stream-block). |
| `mail` | ❌ | No mail translation today. |
| `events`, `worker_processes`, `worker_rlimit_nofile`, `pid`, `user`, `daemon`, `master_process`, `load_module`, `pcre_jit`, `error_log` | ignored | Explicit assessment results, no generated effect. |

### `http` block

| Directive | Status | Notes |
| --- | --- | --- |
| `server` | ✅ | Translated to `[[servers]]`. |
| `upstream` | ✅ | Translated to `[[upstreams]]`. |
| `gzip` | ✅ | `gzip on` enables compression. |
| `gzip_types` | ✅ (bounded) | Static media types map to `compression.types`, retaining NGINX's implicit `text/html`; `*` is supported. Invalid/variable types block. |
| `expires`, `types`, `default_type` | ✅ (bounded) | Inherited by servers and locations; see [common idioms](#common-idioms-expiration-and-mime-523). |
| `set_real_ip_from`, `real_ip_header`, `real_ip_recursive` | ⚠️ | Maps to listener-scoped client-address policy; see [realip](#realip-set_real_ip_from--real_ip_header). |
| `include` | ⚠️ | Expanded only through the bounded resolver above. |
| `map`, `geo`, `split_clients` | ❌ | Variable-driven behavior requires manual design. |

### `server` block

| Directive | Status | Notes |
| --- | --- | --- |
| `listen` | ✅ | Normalizes bare ports, wildcards, and IPv6-any; TLS flag inferred. Only the first listen is retained. |
| `server_name` | ✅ | `_` is dropped; other names are retained. |
| `root`, `index` | ✅ | Inherited independently of directive order or applied to a synthesized `/` location. |
| `client_max_body_size` | ✅ (positive) / ❌ (zero) | Positive sizes map directly; NGINX zero means unlimited, while Jul zero selects its default. |
| `expires`, `types`, `default_type` | ✅ (bounded) | Server scope overrides HTTP scope; see [common idioms](#common-idioms-expiration-and-mime-523). |
| `location` | ✅ | See the location table. |
| `ssl_certificate`, `ssl_certificate_key` | ✅ | Map to server TLS fields. |
| `ssl_protocols` | ⚠️ | Maps to a minimum version; legacy versions raise the floor to TLS 1.2. |
| `ssl_verify_client` + `ssl_client_certificate` | ✅ (bounded) / ❌ | See [mTLS](#mtls-ssl_verify_client-and-ssl_client_certificate-366) below. |
| `ssl_crl` | ✅ | Maps to `client_auth.crl_file`, only when the bounded mTLS pairing above resolves. |
| `ssl_verify_depth`, `ssl_trusted_certificate` | ignored | No corresponding Jul knob (chain-verification depth is not independently configurable; OCSP stapling is ACME-managed). |
| `listen ... http2` (no `ssl`) | ✅ | Cleartext HTTP/2 (h2c) has no ALPN to negotiate it, so it maps directly to `h2c = true` - required for `grpc_pass`'s `grpc://` scheme to serve real gRPC traffic. Combined with `ssl`, `http2` stays approximated: a TLS listener already negotiates HTTP/2 via ALPN automatically, so there is no distinct Jul knob to set. |
| `return` | ⚠️ | Synthesizes `/`; NGINX server-level precedence differs. |
| `set_real_ip_from`, `real_ip_header`, `real_ip_recursive` | ⚠️ | See [realip](#realip-set_real_ip_from--real_ip_header). |
| `if`, server-level `rewrite` | ❌ | Reported with provenance and guidance. |
| `include` | ⚠️ | Expanded in server context only through the bounded resolver. |

### `location` block

| Directive | Status | Notes |
| --- | --- | --- |
| `proxy_pass` | ✅ (⚠️ with a URI) | Bare hosts gain `http://`; a trailing URI slash is dropped with an approximation finding. Any retained path is not a location-prefix replacement: Jul's proxy (`net/http/httputil.ProxyRequest.SetURL`) always *prepends* it to the client's full incoming request path rather than stripping the matched location prefix first, so the backend-visible path differs from nginx's whenever the location path does not exactly match the request. See `proxy-pass-uri-runtime` in the [migration corpus](nginx-migration-corpus.md) for a real end-to-end proof. |
| `fastcgi_pass` | ✅ | Maps directly. |
| `fastcgi_param` | ✅ (literal) / ❌ (variable) | A literal name/value pair accumulates into `fastcgi_params`, a static map. A variable-derived value (`$document_root` etc.) is blocking - Jul's `fastcgi_params` has no per-request substitution engine. |
| `uwsgi_pass` | ✅ | Maps directly to `uwsgi_pass`, the same bare-address pattern as `fastcgi_pass`. |
| `uwsgi_param` | ❌ | Jul has no per-parameter uWSGI configuration equivalent; always blocking. See [gRPC, FastCGI, and uWSGI gateways](#grpc-fastcgi-and-uwsgi-gateways-367) below. |
| `grpc_pass` | ✅ (bounded) / ❌ | See [gRPC, FastCGI, and uWSGI gateways](#grpc-fastcgi-and-uwsgi-gateways-367) below. |
| `root`, `index`, `try_files` | ✅ | Preserve location overrides. |
| `expires`, `types`, `default_type` | ✅ (bounded) | See [common idioms](#common-idioms-expiration-and-mime-523); unsupported expiration forms block. |
| Exact WebSocket upgrade trio | informational | `proxy_http_version 1.1`, `proxy_set_header Upgrade $http_upgrade`, and `proxy_set_header Connection upgrade` together with a usable `proxy_pass` use native HTTP/1.1 upgrades. Missing/changed/duplicated elements and arbitrary headers remain blocking. |
| `proxy_buffering off` | ✅ | Sets `proxy_buffering = false`, forcing immediate flush per proxy write. `on` is blocking. |
| `proxy_next_upstream` | ⚠️ (`error timeout` + supported statuses on `proxy_pass`) / ❌ (`off`, `non_idempotent`, `http_403`/`http_404`, missing `error`/`timeout`, non-`proxy_pass`, `http`/`server` scope) | Location-scoped `proxy_next_upstream` alongside `proxy_pass` containing `error`, `timeout`, optional `invalid_header` and zero or more of `http_500`, `http_502`, `http_503`, `http_504`, `http_429` translates as `approximated` (`NGX_LOCATION_PROXY_NEXT_UPSTREAM`) to `servers[].locations[].resilience.retry_on` (`[]` when only transport tokens are present). Approximated because Go's HTTP transport always classifies malformed response headers as retryable transport errors regardless of `invalid_header`, Jul keeps passive circuit accounting (`upstreams[].resilience.circuit_on`) separate from `retry_on`, and upstream `Retry-After` is honoured as a bounded backoff floor. Variants that disable transport failover (`off`, omitting `error` or `timeout`), request unsafe retries (`non_idempotent`), name unsupported statuses (`http_403`, `http_404`), appear in non-`proxy_pass` locations, or rely on `http`/`server` inheritance stay blocking with a specific reason. |
| `proxy_cache_lock`, `proxy_cache_lock_timeout` | ⚠️ (`on` / positive duration) / ignored (`off`) / ❌ (conflict or `proxy_cache_lock_age`) | Valid in `http`, `server`, and `location`. Effective values are resolved via `http → server → location` inheritance (including NGINX defaults `off` and `5s`) across all cache-enabled locations: when compatible, `on` and `<time>` map to process-wide `[cache].lock` and `[cache].lock_timeout` (`NGX_{HTTP,SERVER,LOCATION}_CACHE_LOCK`, `NGX_{HTTP,SERVER,LOCATION}_CACHE_LOCK_TIMEOUT`); `off` is ignored (`NGX_*_CACHE_LOCK_OFF`); mixed effective values across cache-enabled locations emit a blocking `NGX_CACHE_LOCK_CONFLICT`; `proxy_cache_lock_age` is blocking (`NGX_*_CACHE_LOCK_AGE`). |
| `slice`, `proxy_cache_max_range_offset` | ❌ | Blocking across `http`, `server`, and `location` (`NGX_{HTTP,SERVER,LOCATION}_SLICE`, `NGX_{HTTP,SERVER,LOCATION}_CACHE_MAX_RANGE_OFFSET`). Jul implements opt-in Option A complete-object range caching (`[cache].range_enabled`), not NGINX fixed-size `slice` fragment caching or offset-threshold range fill gating. |
| `alias` | ⚠️ | Maps to `root`; NGINX prefix-stripping semantics differ. |
| `return` | ✅ | Status and redirect preserved; response body text is not. |
| `rewrite` | ✅ | Pattern, replacement, and recognized flags are preserved. |
| `limit_except` | ⚠️ | Only the narrow denial form maps to `match.methods`; excluded requests may become a 404 rather than NGINX's 403. |
| `proxy_connect_timeout`, `proxy_read_timeout`, `proxy_send_timeout` | ✅ | Direct duration mappings, verified end to end (`timeout-runtime`): a stalling backend is actually cut off at the configured bound and Jul returns 504. |
| Explicit server/location `send_timeout` | ⚠️ | HTTP/1.1 maps to connection byte-progress inactivity; HTTP/2 TLS/h2c and HTTP/3 retain per-stream operation bounds and may cut one large progressing write. This protocol approximation is explicit in assessment/corpus. Location zero disables inheritance; omitted NGINX defaults and HTTP-level inheritance are not synthesized. |
| `proxy_next_upstream_tries` | ✅ (bound \u2265 2) / \u274c (0 or 1) | An explicit bound of 2 or more maps to `resilience.retry_attempts = tries - 1`. nginx's `0` (unlimited) and `1` (no retry) cannot be distinguished from Jul's `retry_attempts = 0`, which means "inherit the pool default", so both stay blocking rather than silently becoming an inherited value the source never asked for. |
| `add_header` | ⚠️ | Static `NAME VALUE always;` maps to response-header/CORS policy. Missing `always` or variable values are blocking. |
| `if` | ❌ | Never guessed or silently converted. |
| `include` | ⚠️ | Expanded at the location include point through the bounded resolver. |

`limit_except METHODS { deny all; }` and the equivalent `{ return 403; }`
map to `match.methods` only when the block contains no other behavior. Jul makes
an excluded method fail route matching instead of returning NGINX's explicit
403, so the result remains approximate.

Static `add_header ... always` forms map to ordinary ordered response-header
operations. Static `Access-Control-*` forms can build Jul's CORS block. Jul does
not translate a non-`always` header because that would widen its appearance on
error responses. Variable-derived header values, conditional CORS, invalid
max-age, and wildcard-origin-plus-credentials remain blocking.

### `upstream` block

| Directive | Status | Notes |
| --- | --- | --- |
| `server` | ✅ | Address and weight preserved; `down` omits the member with a finding. |
| `server ... backup` | ❌ | Assessment reports `NGX_UPSTREAM_SERVER_OPTION`. Plain import warns on stderr and adds a source-line TODO to the generated TOML. An emitted member is a regular backend and can receive requests while primaries are healthy. During review, add Jul's [`backup` member option](upstreams.md#primary-and-standby-members) by hand after checking its selection rules, or remove that member from the candidate. `--strict` exits 3. |
| `server ... max_fails=N fail_timeout=T` | ✅ (consistent) / ⚠️ (disagreeing) | See [passive health (`max_fails`/`fail_timeout`)](#passive-health-max_failsfail_timeout) below. |
| `least_conn` | ✅ | Maps to `least_conn`. |
| `ip_hash` | ⚠️ | Maps to `consistent_hash` on `client_ip`; placement differs from NGINX (see [upstream affinity](nginx-assessment.md#upstream-affinity)). |
| `hash $remote_addr` / `$http_<name>` / `$cookie_<name>` | ⚠️ | Maps to `consistent_hash` on `client_ip`, a header or a cookie; placement differs, keyless requests are round-robined by both. |
| `hash <other expression>` | ❌ | `NGX_UPSTREAM_HASH_KEY` blocking: not a Jul key source; affinity is not preserved. |
| `random` | ⚠️ | Falls back to round robin with review guidance. |
| `keepalive`, `keepalive_timeout`, `keepalive_requests`, `zone` | ignored | Connection-pool/process tuning. |
| `include` | ⚠️ | Expanded in upstream context through the bounded resolver. |

An `upstream` block nested inside `stream {}` reuses this exact same translation.

### Passive health (`max_fails`/`fail_timeout`)

nginx's `max_fails`/`fail_timeout` are declared **per backend**; Jul's circuit
breaker ([`[upstreams.resilience]`](configuration.md#resilience)) is
**upstream-wide** — one threshold and one open duration for the whole pool.
Translation is only lossless when every backend that declares these params in
the same `upstream` block agrees on the same value:

| NGINX | Jul |
| --- | --- |
| Every `server` line agreeing on the same `max_fails=N` | `upstreams[].resilience.max_fails = N` |
| Every `server` line agreeing on the same `fail_timeout=T` | `upstreams[].resilience.fail_timeout = T` |
| Backends disagreeing on `max_fails` (respectively `fail_timeout`) | ⚠️ that one knob is left at Jul's own default; a note identifies the conflict |
| A malformed value (negative `max_fails`, unparseable `fail_timeout`) | ❌ |

The two knobs are resolved independently — one can translate while the other
falls back to Jul's default. By default only a genuine *connect* or transport
failure (refused connection, reset, read/write failure, or timeout) counts
against the circuit, matching nginx's default `proxy_next_upstream` scope;
translating location `proxy_next_upstream` sets `retry_on` without implicitly
enabling pool-wide `circuit_on`.

### `stream` block

Bounded first-tranche translation (#426) for the intersection nginx's stream
module and Jul's `[[stream]]` L4 proxy can both represent honestly. This is not
stream-module parity — see [known limitations](#known-limitations) for the
residual boundary.

| Directive | Status | Notes |
| --- | --- | --- |
| `server` | ✅ | One `[[stream]]` entry, or merged into one when `server_name`-distinguished siblings share a listen address (see SNI below). |
| `upstream` | ✅ | Reuses the `http` upstream translation verbatim. |
| `listen` (address, `udp`) | ✅ | TCP is the default; `udp` selects Jul's datagram/session model. |
| `listen ... ssl` | ❌ | Stream TLS termination is not representable; Jul's stream listener only ever passes TLS through via SNI preread (`ssl_preread`), never terminates it. |
| `listen ... proxy_protocol` (inbound) | ❌ | Jul requires an explicit `trusted_proxies` allow-list whenever it ingests a PROXY header; nginx's stream module has no equivalent trusted-source directive to supply one, so this must be added to `[[stream]]` by hand. |
| `proxy_protocol on\|off` (outbound, `ngx_stream_proxy_module`) | ✅ (tcp) / ❌ (udp) | Maps to `proxy_protocol = "out"`. No trust-boundary concern — Jul is asserting its own peer address to its own backend. Jul only supports it for tcp streams. |
| `proxy_pass` | ✅ | A named upstream or literal `host:port`. Variable-derived (`$...`) targets are blocking. |
| `proxy_timeout`, `proxy_connect_timeout` | ✅ | Map to `idle_timeout`/`connect_timeout`. Bare digits mean seconds; `ms`/`s`/`m`/`h` suffixes are supported. nginx's `d`/`w`/`M`/`y` units are not. |
| `server_name` + `ssl_preread on` | ✅ | See SNI below. |
| `map` (including SNI/ALPN variable routing) | ❌ | Arbitrary variable maps are not representable in the bounded Jul stream model; this is a deliberate non-goal, not an oversight. |
| Lua (`ngx_stream_lua_module`), njs (`ngx_stream_js_module`), any other third-party stream module, unrecognized `listen`/directive options | ❌ | Falls through to an explicit blocking finding by default; never silently accepted. See `stream-extensibility-boundaries` in the [migration corpus](nginx-migration-corpus.md). |

**Bounded SNI routing.** nginx can route a stream listener by inspecting the
TLS ClientHello (`ssl_preread on;`) and dispatching to one of several `server`
blocks sharing a `listen` address, each distinguished by `server_name`. Jul
represents that as a single `[[stream]]` entry's `sni_routes` map (a
separate `[[stream]]` per `server_name` would collide as a duplicate listener).
The importer merges such a group only when every member sets `ssl_preread on`
and at most one lacks a `server_name` (used as the fallback `proxy_pass`); a
mixed group, a missing `ssl_preread`, a duplicate `server_name`, or more than
one fallback candidate blocks the whole group rather than guessing.

**UDP.** A `udp` listener documents Jul's actual session model: one bounded,
client-address-keyed session per source, a configurable idle timeout, and a
session-count cap (`max_udp_sessions`). This is not QUIC Connection-ID-aware
load balancing, and the importer never implies otherwise.

### Location modifiers

| Modifier | Jul `match.type` | Notes |
| --- | --- | --- |
| none | `prefix` | Direct. |
| `=` | `exact` | Direct. |
| `^~` | `prefix` | NGINX priority nuance is approximate. |
| `~` | `regex` | Direct regex form. |
| `~*` | `regex` | Case-insensitivity is not preserved. |

### realip (`set_real_ip_from` / `real_ip_header`)

NGINX realip and Jul's
[`[servers.client_address]`](configuration.md#client-address-and-trusted-proxies)
express a trusted-proxy boundary.

| NGINX | Jul |
| --- | --- |
| `set_real_ip_from <cidr\|address>` | appended to `client_address.trusted_proxies` |
| `real_ip_header X-Forwarded-For` | `forwarded_headers = ["x-forwarded-for"]` |
| `real_ip_header Forwarded` | `forwarded_headers = ["forwarded"]` |
| `real_ip_header X-Real-IP` | blocking; a single unchained value is unsupported |
| `real_ip_header proxy_protocol` | ✅ (bounded) / ❌ | See [HTTP PROXY-protocol identity](#http-proxy-protocol-identity-426) below. |
| `real_ip_recursive on` | Jul already evaluates right to left |
| `real_ip_recursive off` | blocking |

An unsupported form emits no trust policy. `set_real_ip_from` without an
explicit supported header is blocking because NGINX defaults to `X-Real-IP`.
Jul scopes the policy to the listen address, so virtual hosts sharing a listener
must agree. A source with no realip directives never gains trust.

Jul rebuilds outbound `X-Forwarded-For` as canonical client plus direct peer.
For one proxy this matches NGINX; for longer chains intermediate trusted hops are
intentionally dropped. See [forwarded headers to the
backend](core-http.md#forwarded-headers-to-the-backend).

### HTTP PROXY-protocol identity (#426)

`real_ip_header proxy_protocol;` asserts client identity from the HAProxy PROXY
protocol rather than a forwarded header. Jul's HTTP listener supports ingesting
it (`servers[].proxy_protocol = "in"`), but only ever promotes it straight to
the canonical client address — there is no way to parse it without trusting it.
Translating it therefore requires all three source elements together, in the
same server block:

```nginx
listen 443 proxy_protocol;
set_real_ip_from 10.0.0.0/8;
real_ip_header proxy_protocol;
```

| NGINX | Jul |
| --- | --- |
| `listen ... proxy_protocol` + `real_ip_header proxy_protocol` + `set_real_ip_from` (all three) | `proxy_protocol = "in"` + `client_address.trusted_proxies` |
| Any one of the three missing | blocking |

An untrusted direct peer can never acquire trusted client identity this way:
Jul's HTTP listener never emits a broad/default trust range, and validation
rejects `proxy_protocol = "in"` without a non-empty `trusted_proxies`.

### mTLS: ssl_verify_client and ssl_client_certificate (#366)

nginx enables mutual TLS through two directives that only take effect
together: `ssl_verify_client on|optional;` alone changes nothing without a
trusted-CA bundle, and `ssl_client_certificate` alone is inert without
`ssl_verify_client`. Jul's `client_auth` mirrors that pairing — its `mode`
field always requires a non-empty `ca_file` whenever it is not `"none"` — so
translation resolves both directives together, in the same server block:

```nginx
ssl_verify_client on;
ssl_client_certificate /etc/ssl/ca.pem;
ssl_crl /etc/ssl/ca.crl;
```

| NGINX | Jul |
| --- | --- |
| `ssl_verify_client on;` + non-empty `ssl_client_certificate` | `client_auth.mode = "require"` + `ca_file` |
| `ssl_verify_client optional;` + non-empty `ssl_client_certificate` | `client_auth.mode = "request"` + `ca_file` |
| `ssl_crl` (with either mode above) | `client_auth.crl_file` |
| Either directive present without the other | blocking |
| `ssl_verify_client optional_no_ca;` | blocking |
| `ssl_verify_client off;` | ignored — matches Jul's default of no client-certificate verification |

`optional_no_ca` accepts a client certificate without validating it against
any CA at all. Jul's `client_auth` has no equivalent: once enabled, it always
validates against `ca_file`, so this form is not representable and is left
blocking rather than silently upgraded to `"request"` (which *would*
validate) or silently dropped (which would validate nothing nginx asked for
either — both are behavior changes, not migrations). See `mtls-runtime` in
the [migration corpus](nginx-migration-corpus.md) for a real end-to-end proof
of the accept/reject boundary this produces.

### gRPC, FastCGI, and uWSGI gateways (#367)

**gRPC.** nginx's `grpc_pass` proxies native gRPC over HTTP/2, selected by an
explicit scheme: `grpc://` for cleartext (h2c) or `grpcs://` for HTTP/2 with
TLS. Jul's native gRPC/HTTP-2 passthrough (`internal/handler/grpcproxy.go`,
requires a `grpc`-tagged build) reuses the ordinary `proxy_pass` field for its
target and a separate `grpc = true` flag to turn the location into a
passthrough that preserves HTTP/2 framing and trailers (`grpc-status` among
them) end to end, rather than an ordinary buffered HTTP reverse proxy.

```nginx
listen 8080 http2;
location / {
  grpc_pass grpc://grpc_backend;
}
```

| NGINX | Jul |
| --- | --- |
| `grpc_pass grpc://target;` | `proxy_pass = "http://target"` + `grpc = true` (h2c) |
| `grpc_pass grpcs://target;` | `proxy_pass = "https://target"` + `grpc = true` (HTTP/2+TLS) |
| `grpc_pass name;` (bare, no scheme) | Kept as-is, matching nginx's own `grpc://` default; resolves as a named `[[upstreams]]` pool exactly like a schemeless `proxy_pass`. |
| `grpc_pass grpc://unix:...;` (direct Unix target) | blocking — create a named `[[upstreams]]` entry with a `unix:` server instead, exactly as a direct-Unix `proxy_pass` requires. |
| `grpc_pass grpc://$backend;` (variable-derived) | blocking |
| Any other `grpc_pass` scheme | blocking |
| `listen ... http2;` (no `ssl`) | `servers[].h2c = true` — required for a `grpc://` target to actually be reachable; a TLS listener needs no equivalent flag (ALPN negotiates HTTP/2 automatically). |

A client-supplied gRPC call and its trailers survive Jul's passthrough
unmodified; see `grpc-gateway-runtime` in the
[migration corpus](nginx-migration-corpus.md) for a real end-to-end proof
against an actual `google.golang.org/grpc` client and server.

**FastCGI.** `fastcgi_pass` already mapped directly; `fastcgi_param` now
accumulates literal name/value pairs into `fastcgi_params`, a static map Jul's
real FastCGI client (`github.com/yookoala/gofast`) merges into the actual
FastCGI PARAMS record it sends the backend, overriding anything auto-derived
(`SCRIPT_NAME`, `DOCUMENT_ROOT`/`SCRIPT_FILENAME` when `root` is set). A
variable-derived value (`$document_root$fastcgi_script_name`, the common
real-world form) is not representable — Jul's map has no per-request
substitution — and stays blocking rather than emitting a static value the
source config never actually specified. See `fastcgi-gateway-runtime` in the
[migration corpus](nginx-migration-corpus.md) for a real end-to-end proof
against Go's own `net/http/fcgi` standard-library responder.

**uWSGI.** `uwsgi_pass` maps directly to Jul's `uwsgi_pass` location field,
the same bare-address pattern as `fastcgi_pass`. `uwsgi_param` has no Jul
equivalent at all — there is no per-parameter uWSGI configuration surface to
target — so it always stays an explicit blocking finding rather than being
silently dropped. Param-style propagation for a migrated uWSGI backend still
works through the same client-header path every uWSGI request already
carries (an inbound `X-Custom-Header` becomes the uwsgi var
`HTTP_X_CUSTOM_HEADER`, the CGI-standard convention FastCGI also uses); see
`uwsgi-gateway-runtime` in the [migration corpus](nginx-migration-corpus.md)
for a real end-to-end proof against a real uWSGI-protocol responder.

### `proxy_cache` and `proxy_cache_path` (#365)

nginx supports any number of independently named, independently sized cache
zones (`proxy_cache_path ... keys_zone=name:size`), selected per location
(`proxy_cache name;`). Jul's response cache
([`[cache]`](cache.md#configuration)) is a single process-wide store — there
is no per-location zone concept. Translation is therefore bounded to the case
where exactly one zone is declared and every `proxy_cache` reference in the
whole file names that same zone:

| NGINX | Jul |
| --- | --- |
| One `proxy_cache_path <path> ... keys_zone=name:size [max_size=size] ...;`, referenced consistently by every `proxy_cache name;` | `[cache].enabled = true`, `disk_path`, `disk_max_size` |
| `proxy_cache name;` (the resolved zone) | `servers[].locations[].cache = true` |
| `proxy_cache off;` | ignored — already Jul's default |
| `proxy_cache_valid [<codes>] <time>;` where `<codes>` is empty or a subset of nginx's own default cacheable set (`200`, `301`, `302`) | `[cache].default_ttl` when uniform across the configuration (approximated: Jul only applies it when the upstream sends no explicit `Cache-Control`/`Expires`; per-route fallback TTLs and caps can also be configured in `[servers.locations.cache_policy]`) |
| More than one distinct zone declared, or a `proxy_cache` referencing an undeclared zone | ❌ — a genuine architectural mismatch, not a scope gap; every offending reference is reported |
| `proxy_cache_bypass`, `proxy_no_cache`, `proxy_cache_key`, `proxy_ignore_headers` | ❌ — arbitrary NGINX variable expressions are not auto-translated; for cookie-gated bypass (`$http_cookie` / `$cookie_<name>`), configure `[servers.locations.cache_policy]` `bypass_any_cookie = true` or `bypass_cookies = ["<name>"]` (#623) |
| `proxy_cache_lock on;`, `proxy_cache_lock_timeout <time>;` (`http`, `server`, `location`) | ⚠️ / ❌ on conflict — effective values are resolved through `http → server → location` (with NGINX defaults `off` and `5s`) across all cache-enabled locations; when all cache-enabled locations share compatible effective values, maps to `[cache].lock = true` and `[cache].lock_timeout` (`NGX_{HTTP,SERVER,LOCATION}_CACHE_LOCK`, `NGX_{HTTP,SERVER,LOCATION}_CACHE_LOCK_TIMEOUT`); `proxy_cache_lock off;` is ignored (`NGX_*_CACHE_LOCK_OFF`); mixed effective values across cache-enabled locations leave the global settings unset and emit a blocking `NGX_CACHE_LOCK_CONFLICT` finding |
| `proxy_cache_lock_age <time>;` (`http`, `server`, `location`) | ❌ — blocking (`NGX_{HTTP,SERVER,LOCATION}_CACHE_LOCK_AGE`); Jul keeps the leader's fill lock until the leader completes or cancels rather than starting a second competing cache fill after a lock-age timer |
| `slice <size>;`, `proxy_cache_max_range_offset <offset>;` (`http`, `server`, `location`) | ❌ — blocking (`NGX_{HTTP,SERVER,LOCATION}_SLICE`, `NGX_{HTTP,SERVER,LOCATION}_CACHE_MAX_RANGE_OFFSET`); Jul implements opt-in Option A complete-object range caching (`[cache].range_enabled` and `[cache].max_ranges`, [ADR 0024](adr/0024-range-aware-cache-option-a.md)), not NGINX `slice` 206 fragment caching or byte-offset fill gating |
| `proxy_cache_purge ...;` (NGINX Plus / `ngx_cache_purge`) | ❌ — not translated on the data plane; Jul deliberately keeps destructive cache invalidation on the authenticated `/api/v1/cache/purge*` control plane (`jul cache purge` and the Console, [ADR 0027](adr/0027-scoped-cache-invalidation.md)) rather than exposing an in-band HTTP `PURGE` method on public traffic listeners |
| `proxy_cache_min_uses`, `proxy_cache_background_update` | ignored — no Jul equivalent knob |
| `proxy_cache_revalidate`, `proxy_cache_use_stale` | ⚠️ — Jul's background revalidation/stale-serving is unconditional and cannot be selectively disabled |

The `keys_zone=name:size` size bounds nginx's in-memory *key/metadata* index,
a different quantity than Jul's `memory_max_size` (the actual response-data
cache), so it is deliberately not translated into that field; only `max_size=`
(the disk-tier data cap) maps to `disk_max_size`.

### Origin cache policy differences

Cache-policy migration is **approximated**, not general NGINX cache equivalence.
The single-zone cache-enablement mapping remains supported; the existing
`NGX_LOCATION_CACHE_VALID` approximation explains policy differences, and
`NGX_LOCATION_CACHE_IGNORE_HEADERS` remains blocking.

Standard NGINX proxy caching processes origin `Cache-Control`/`Expires` and
gives `X-Accel-Expires` priority; `X-Accel-Expires: 0` disables storage. It does
not consume arbitrary origin `CDN-Cache-Control` as policy. Jul selects valid
non-empty RFC 9213 `CDN-Cache-Control` over **both** generic fields, and does
not consume `X-Accel-Expires`. Generic `no-store` plus targeted `max-age=600`
is not stored by NGINX but can be stored by Jul; generic `max-age=600` plus
targeted `no-store` has the inverse result. Unknown valid targeted extensions
still select policy; malformed or empty fields fall back to generic policy.

Before cutover, inspect representative origin headers and explicitly choose
policy for each cache class. Put `no-store`/`private` in the targeted field too
when both must be restricted; do not assume a previously passive CDN field is
still passive. Port `X-Accel-Expires` to intentional standard origin policy,
not to an importer-invented alias. `Surrogate-Control` remains forwarding-only.
NGINX's `expires` directive generates downstream `Expires`/`Cache-Control`;
it is not an origin targeted-policy selector. Plain signed-duration migration
uses the separate response-time policy described below (#523). Opt-in Option A
complete-object range caching (`[cache].range_enabled`, #442) is configured
explicitly in Jul; NGINX `slice` and `proxy_cache_max_range_offset` remain
blocking.

`TestNGINXCorpusTargetedCacheDifference` uses the existing `cache-runtime`
candidate, real Jul, and pinned NGINX 1.28.3 with a synthetic local origin.
`make nginx-migration-e2e` executes six paired stateful comparisons, including
generic `Expires` agreement and `X-Accel-Expires` divergence.

## Known limitations

1. **Traversal is explicit, not automatic.** A default import remains
   single-file. Complete multi-file migration requires `--follow-includes` and a
   root that contains every required source. NGINX deployments that intentionally
   include files outside one root must first be staged into a bounded assessment
   tree; there is no unsafe host-root bypass.
2. **No network includes or arbitrary filesystem crawl.** Only explicit files
   and globs are followed.
3. **`stream` is bounded (#426), `mail` is not translated.** See the [`stream`
   block](#stream-block) table for exactly which stream forms are supported,
   approximate, or blocking.
4. **`map`, `geo`, and `split_clients` require manual design**, including a
   `stream`-level `map` used for `ssl_preread`-driven routing — use bounded
   `server_name` + `ssl_preread on` instead (see above).
5. **Complex `if` and unsupported rewrite control flow require manual design.**
6. **Per-virtual-host realip policies cannot be represented on one listener.**
7. **Named locations such as `@fallback` are not translated.**
8. **One listen address per Jul server.** Extra NGINX listens are approximate.
9. **`proxy_pass` with a URI does not replace the matched location prefix.**
   nginx strips the matched location prefix and substitutes the `proxy_pass`
   path; Jul always prepends the `proxy_pass` path to the client's full
   incoming request path instead. A trailing URI slash on `proxy_pass` and a
   server-level `return` also have documented semantic differences.
10. **Source formatting/comments are not preserved.** Provenance belongs to the
    report, not generated TOML.

## Migration evidence corpus

The importer is continuously exercised against the versioned, sanitized
[NGINX migration compatibility corpus](nginx-migration-corpus.md). The closed
#154 baseline contains 11 repository-owned fixtures across the six minimum
categories, exact schema-v2 assessment projections, canonical candidate
validation, real-Jul loopback scenarios, and a separate digest-pinned NGINX
reference lane.

Two machine-readable files keep the evidence honest:

- `testdata/nginx-corpus/coverage.json` maps every minimum category to concrete
  fixtures and records residual dimensions plus objective revisit triggers;
- `testdata/nginx-corpus/inventory.json` is a deterministic aggregate of fixture
  tiers, categories, result classes/risks/codes, verdicts, and coverage
  dispositions. It is checked in CI and deliberately contains no compatibility
  percentage.

The baseline represents core routing, upstreams, trusted-client identity
(including bounded HTTP/stream PROXY-protocol identity, #426), TLS and other
security controls, cache/compression boundaries, FastCGI, a bounded stream
subset (direct/named-upstream TCP and UDP, outbound PROXY protocol,
server_name+ssl_preread SNI routing) plus blocked stream/mail residuals, and
operational/include behavior. Protocol-heavy or stateful dimensions such as
migration-specific H2/H3, WebSocket, gRPC/uWSGI, L4 real-runtime replay, mTLS,
cache-state, and resolver replay remain explicitly deferred in the coverage
matrix (#365/#366/#367 own that evidence). Existing product-level protocol
tests remain authoritative for Jul runtime capability; they do not turn an
unimported NGINX source into an
equivalence claim.

Fixtures can be supported, approximated, ignored, blocking, or equivalent only
for their asserted dimensions. Corpus admission rejects proprietary/user source,
private-key material, unsafe request headers, non-loopback replay, symlinks, and
unbounded files. See the corpus guide and the
[closure record](audit/old/2026-08-31-nginx-migration-corpus-closure.md) for the
category matrix, image isolation, protocol decisions, commands, and rollback
boundary.

### Corpus-discovered selected differences

The corpus currently records two reviewed differences rather than hiding them
behind a global compatibility claim:

- NGINX expands a local `return 30x /path` target to an absolute `Location` by
  default, while Jul preserves the relative target. The importer reports
  `NGX_LOCATION_RETURN_ABSOLUTE_REDIRECT` as `approximated`.
- A narrow `limit_except` denial returns `403` in NGINX. Jul translates the
  allowed-method set into route matching, so an excluded method can resolve to
  `404`; the corpus records `NGX_LOCATION_LIMIT_EXCEPT` as the expected
  difference.

See the [migration corpus guide](nginx-migration-corpus.md) for the exact
asserted dimensions and the machine-checked inventory.

## Benchmarks

Run:

```bash
go test -tags importer -bench=. ./internal/migrate/nginx/
```

The established single-file parse/translate benchmarks remain the baseline.
Include traversal adds bounded filesystem reads and one parse per source; it
performs no network work. Resource limits prevent a representative tree from
turning into unbounded memory, file-descriptor, or parser work.

## Threat note

The importer is a migration-time tool, but it processes untrusted files.

1. Parser panics are recovered and converted into errors.
2. Include reads are root-confined lexically and after symlink evaluation.
3. Cycles and file/depth/byte/glob expansion are bounded.
4. Included files must be regular files; no arbitrary device/directory read is
   accepted.
5. Assessment summaries redact include arguments, Authorization/cookie/token
   headers, URL credentials, key/credential paths, variables, maps, Lua, and
   snippets.
6. Generated TOML is separate from the redacted report and must be reviewed for
   source values intentionally preserved by translation.
7. Paths copied into generated configuration are not proof that deployment-time
   filesystem access is safe.
8. A followed incomplete tree or invalid Jul candidate is never written.
9. The `importer` build tag keeps `gonginx` out of the lean default binary; use
   the tagged binary on a trusted migration host.

## Runnable example

`examples/migrate/nginx.conf` is the existing representative root fixture.
Import it with:

```bash
go run -tags importer ./cmd/jul import nginx -o jul.toml examples/migrate/nginx.conf
```

For a multi-file estate, place the root and included files below one directory
and add `--follow-includes --root <directory>`. Use `--json` or `--assess` to
inspect evidence before writing a candidate.

## Maturity and delivery

This guide documents the current `main` surface, which is broader than
the released base importer. The two contracts are deliberately separate:

### Base importer — Y1-09 (`GA` / `soaked`)

The released GA record covers the single-file conversion contract and the
evidence that existed in the released line. The current support matrix above
also contains later additive mappings; those do **not** retroactively widen
the released GA contract.

| Criterion | Released base evidence |
| --- | --- |
| Translation behavior | Deterministic single-file parse/translate path and its released golden output. |
| Performance | Published parse and translate benchmark baselines. |
| Limitations | Explicit unsupported-directive and semantic-difference list; no full NGINX emulation claim. |
| Compatibility | The documented conversion CLI and generated Jul configuration behavior are governed by [compatibility.md](compatibility.md). |
| Soak / validation | The [2026-09-28 exact-head one-hour run](soak-evidence.md#2026-09-28--feature-specific-exact-head-one-hour-soaks-pr-482-head-9ab87c1--criterion-5-met-for-scoped-features) meets ADR 0005's per-feature floor for 3,600 repeated clean/blocking single-file conversion and lint cycles. Fresh processes and two small fixtures limit the inference; the released five-minute validation remains smoke. Assessment, provenance and includes have separate Beta evidence. |
| Runnable example | `examples/migrate/nginx.conf` through ordinary conversion mode. |
| Security | Parser failure containment, secret-safe diagnostics, and use on a trusted migration host. |
| Fuzzing | `FuzzTranslate` covers parse, translate, and marshal round trip. |
| Operable surface | `jul import nginx -o <file> <nginx.conf>`. |

### Assessment, provenance, and includes — MIG-ASSESS (`Beta` / `released`)

Schema-v2 human/JSON assessment, stable findings and guidance, source spans,
target mappings, and bounded root-confined include traversal shipped in
v2.0.0 with separate Beta maturity. They do not inherit the older base
importer's GA evidence; feature-specific GA/soak evidence remains open.
Their machine contract and operating boundary are documented in
[nginx-assessment.md](nginx-assessment.md) and tracked explicitly in
[status.md](status.md).

## Unix HTTP upstream migration (#407)

A named NGINX upstream containing `server unix:/path.sock;` is preserved as a
Jul named upstream and can be referenced by `proxy_pass http://name;`. NGINX's
separate direct-Unix `proxy_pass` grammar is not copied into Jul: the importer
emits a source-located manual finding and omits that location rather than
producing malformed Jul configuration. Map it to a deterministic operator-chosen
`[[upstreams]]` name with `servers = ["unix:/path.sock"]`, then reference
`proxy_pass = "http://name"`.

## Common idioms: expiration and MIME (#523)

Plain `expires <duration>` maps to optional location `expires`, through the
shared response policy. HTTP/server values inherit into locations regardless of
declaration order; `expires off` clears inheritance. NGINX's signed seconds,
minutes, hours, days, weeks, 30-day months (`M`) and 365-day years translate when
they fit a whole-second Go duration. `modified`, `@time`, variables,
`epoch`, `max`, fractional/millisecond and unrepresentable forms remain blocking.

| Source | Response behavior |
| --- | --- |
| `expires 1h` | `Expires` = response time + 1h; `Cache-Control: max-age=3600` |
| `expires 0` | Current response time; `Cache-Control: max-age=0` |
| `expires -1` | Response time − 1s; `Cache-Control: no-cache` |
| `expires off` | No expiration policy; existing origin headers remain |

Expiration replaces existing Expires and Cache-Control values on statuses
200, 201, 204, 206, 301, 302, 303, 304, 307 and 308. Other statuses retain their
origin headers. Ordered `add_header ... always` operations apply afterward.
The wrapper is outside storage-cache capture: cache hits get fresh downstream
expiration; origin storage policy still determines whether Jul caches a response.
The static-only fixed `cache_control` field cannot be combined with `expires`.

`types { media/type ext ...; }` and `default_type` translate at HTTP, server
and location scopes into `mime.types` (dotted lowercase extensions) and
`mime.default_type`. A local table replaces inherited mappings; `types {}`
clears them. Repeated local blocks accumulate entries; the last declaration
of an extension wins, including duplicates within a block, as in NGINX.
Unmapped files use the inherited default type. When no
source table exists, a translated default_type uses NGINX's core table:
html → text/html, gif → image/gif, jpg → image/jpeg, with default text/plain.
This deliberately avoids host MIME databases or content sniffing in a migrated
explicit policy.

Includes, including raw mappings included inside a types block, need `--follow-includes` and the existing bounded root/security
contract. Actual file contents determine support; a file called `mime.types`
does not receive special trust or imply a standard mapping.

Importer output omits ordinary fields equal to defaults. A canonical
marshal/reparse comparison guards effective behavior, and explicit zero
expiration, false buffering and empty MIME tables retain their presence.
Optional policy blocks remain explicit when their presence is significant.
See [configuration](configuration.md#mime-policy-and-response-expiration) and
the runnable [example](../testdata/expiration-mime.toml).

### Health probes and signed links

Jul supports manually configured HTTP health headers/Host and gRPC authority
([health guide](health.md#probe-headers-and-routing-identity)). NGINX Plus active
health directives and third-party health modules remain blocking: they are not
translated or claimed equivalent to Jul's probe/threshold model.

NGINX `secure_link` / `secure_link_md5` remain blocking. The
[signed-URL WASM recipe](../examples/plugins/signed-url/README.md) offers HMAC-SHA256
with its own versioned framing, canonical path rules, expiry and key rotation;
it is not wire-compatible with nginx's secure-link formats. Manually attach the
plugin and migrate the trusted issuer together; existing links require reissue.
No assessment/corpus classification is promoted by adding this example.

ALPN maps over `$ssl_preread_alpn_protocols` retain the specific blocking code
`NGX_STREAM_ALPN_MAP_AMBIGUOUS`, even with native ALPN routing available.
See [ALPN migration boundaries](nginx-assessment.md#alpn-passthrough-routing)
and the `stream-alpn-boundary` corpus fixture; no automatic ALPN map translation
or general `map` equivalence is claimed.
