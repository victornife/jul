# Authentication & access control

> **Maturity:** GA (soak completed; see [ADR 0003](adr/0003-maturity-and-ga.md)).
> Mutual TLS (client certificates) is a separate feature — see [mtls.md](mtls.md).

Auth is a per-location **modifier**, not an action: it composes with any
location (static, proxy, FastCGI, …). Each location applies a fixed pipeline —
a **CIDR** network gate first, then **at most one** credential method (HTTP
**Basic**, **JWT** bearer tokens, or **forward-auth** to an external service).
A CIDR-only gate is valid. An empty `auth` block is rejected by configuration
validation so it cannot silently leave a route open; omit `auth` entirely on a
public route.

## Quick start

```toml
[[servers.locations]]
match      = { type = "prefix", path = "/admin" }
proxy_pass = "http://127.0.0.1:3000"

  [servers.locations.auth]
  allow = ["10.0.0.0/8"]      # CIDR gate (evaluated first)
  deny  = ["10.9.0.0/16"]     # deny wins over allow

    [servers.locations.auth.basic]
    file  = "/etc/jul/htpasswd"   # bcrypt entries only
    realm = "Admin Area"

[[servers.locations]]
match      = { type = "prefix", path = "/api" }
proxy_pass = "http://127.0.0.1:3000"

  [servers.locations.auth.jwt]
  jwks_url   = "https://issuer.example/.well-known/jwks.json"
  issuer     = "https://issuer.example/"
  audience   = "https://api.example/"
  algorithms = ["RS256", "ES256"]   # default: asymmetric set; "none" always rejected
```

## Pipeline & precedence

1. **CIDR gate** — `deny` is checked first (deny wins); then, if `allow` is
   non-empty, the client must fall inside one range. The client IP is the
   **canonical client address**: the transport peer unless the listener's
   [`client_address`](configuration.md#client-address-and-trusted-proxies)
   policy explicitly trusts that peer as a proxy. A forwarding header from an
   untrusted sender is never consulted, so it cannot be spoofed; with no policy
   configured the gate sees exactly what it always did.
2. **Credential method** — at most one of `basic`, `jwt`, `forward_auth`. They
   are independent (no AND-chaining of two credential methods).

Within the middleware chain, auth runs **before rate limiting**, so a
`key = "jwt:<claim>"` rate limit can key on a validated token claim (e.g.
`jwt:sub` for per-user limits).

## Diagnose route authentication

Use a route's configured stable `route_id`, not its path or position:

```bash
jul diagnose --endpoint http://127.0.0.1:9090 --token-file ./reader.token \
  --question auth --route-id catalog --json
```

Or choose **Why is this route rejecting authentication?** under
**Operations → Diagnose**. The same finding is available from
`POST /api/v1/diagnose` with `{"question":"auth","route_id":"catalog"}`.
Use `status:read` and `observability:read`. This native question works in Lean
and with access logs, route labels, tracing and the model provider off.
Stable route IDs are required in both configuration authorities.

The installed authenticator reports ordered CIDR and credential checks and,
for JWT, an independent JWKS refresh stage. Check `credential_missing` or
`credential_invalid` for a local credential decision, `dependency_refused`
for a retained forward-auth 401/403 or login redirect, `dependency_throttled`
for a retained forward-auth 429, and `dependency_response_error` for other
unexpected dependency responses. The 429 describes throttling reported by
the auth service, not a Jul rate limit. Diagnose does not expose `Retry-After`
or count discarded retry responses.
Transport, timeout, pool admission and guarded egress policy failures have
separate reasons. No-eligible-backend evidence does not identify a circuit
state. A failed JWKS refresh can coexist with `allowed_cached_key`; neither
proves what happened to any specific exchange.

The `auth` object reports the serving activation, actual window bounds, and
up to 60 seconds of aggregate counts (six 10-second buckets). A quiet or
expired window is distinct from an unavailable owner; a later check that
was not reached is `not_observed`. A replacement authenticator starts a new
window, even for the same route ID. Preflight, mTLS, admin OIDC, secret
lifecycle, other outbound clients and routes without a stable ID are not
covered. The finding never reads credentials, sends a dependency request,
replays traffic, or authorizes a policy change. Use the read-only Security
view and the auth service's own authorized tools to confirm next checks.

## Configuration reference

### `[servers.locations.auth]`

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `allow` | `[]string` | — | CIDR ranges permitted through the gate |
| `deny` | `[]string` | — | CIDR ranges rejected (wins over `allow`) |
| `basic` | table | — | HTTP Basic; mutually exclusive with `jwt`/`forward_auth` |
| `jwt` | table | — | JWT bearer validation |
| `forward_auth` | table | — | delegate to an external endpoint |

### `[servers.locations.auth.basic]`

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `file` | string | — | path to an htpasswd file (**bcrypt** entries only) |
| `realm` | string | `Restricted` | challenge realm |

### `[servers.locations.auth.jwt]`

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `jwks_url` | string | — | **HTTPS** JWKS endpoint (validated at config load) |
| `issuer` | string | — | when set, must equal the token `iss` |
| `audience` | string | — | when set, must be present in the token `aud` |
| `algorithms` | `[]string` | RS/ES/PS 256·384·512 | accepted signing algorithms; `none` always rejected |

### `[servers.locations.auth.forward_auth]`

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `url` | string | — | endpoint receiving the auth subrequest |
| `auth_response_headers` | `[]string` | — | response headers copied onto the upstream request on allow |

## Behaviour matrix

| Method | Credential source | Success | Failure | Identity propagated |
| --- | --- | --- | --- | --- |
| CIDR | canonical client address | in `allow`, not in `deny` | **403** | — (gate only) |
| Basic | `Authorization: Basic` | user in htpasswd + bcrypt match | **401** + `WWW-Authenticate: Basic realm="…"` | — |
| JWT | `Authorization: Bearer` | valid signature + claims | **401** + `WWW-Authenticate: Bearer error="invalid_token"` | claims → request context (`ClaimsFrom`) |
| Forward-auth | subrequest to `url` | endpoint returns **2xx** | endpoint's denial relayed; redirects with `Location` retain 301/302/303/307/308, other non-error statuses become **403**; **503** if unreachable | `auth_response_headers` → upstream request |

Basic, JWT and forward-auth reject requests with multiple `Authorization`
field lines, even when the first credential is valid. Forward-auth returns 401
without sending an ambiguous request to its auth service. An intermediary and
a backend could otherwise disagree about which credential the request carries.

## Schemes

### CIDR gate

Parsed once at reload. `deny` evaluated before `allow`; an empty `allow` admits
any non-denied client. Unidentifiable client addresses are rejected whenever an
`allow` list is configured.

The gate matches the canonical client, so behind a declared trusted proxy the
range describes the **end client**, not the proxy. To express "only accept
connections arriving from my proxy network", that is the `trusted_proxies`
policy plus a network-level control — not an end-client CIDR range. Without a
`client_address` policy the canonical client is the transport peer, so nothing
changes for a directly exposed server.

### HTTP Basic

- htpasswd is loaded at reload; **only** bcrypt entries (`$2a$`/`$2b$`/`$2y$`)
  are accepted — any other scheme or malformed bcrypt hash fails fast with a clear error.
- The htpasswd path must be a regular file of at most 1 MiB. Duplicate
  usernames fail reload instead of silently replacing an earlier hash.
- Password comparison uses `bcrypt.CompareHashAndPassword` (constant-time).
- An **unknown username** still runs a bcrypt comparison against a fixed dummy
  hash, so response timing does not reveal whether a username exists.

### JWT / JWKS

- Tokens are parsed with `golang-jwt/v5` under an **algorithm allow-list**
  (`WithValidMethods`); `none` is always rejected.
- `keyFunc` additionally type-checks that the token's algorithm family matches
  the resolved key type (RSA method ⇒ RSA key, ECDSA method ⇒ EC key),
  closing **algorithm-confusion** attacks.
- Claims: `exp` is **required**; `exp`/`nbf`/`iat` honoured with a 60s leeway
  for clock skew; `iss`/`aud` validated when configured.
- **JWKS cache** (`jwks_url`): keys fetched over HTTPS and cached.
  - Fresh window 15 min; on an unknown `kid` a refresh is attempted.
  - Network fetches are throttled to **at most one per 30s**, so a flood of
    tokens bearing unknown key ids cannot amplify into a storm of JWKS requests.
  - On fetch failure, cached keys are served for a **1h stale grace** window.
  - Responses over **1 MiB** are rejected in full, even if the first MiB is
    valid JSON; client timeout `timeout` defaults to **10s**.

### Forward-auth

A `GET` subrequest is sent to `url` carrying the original headers (fixed and
`Connection`-nominated hop-by-hop fields stripped) plus `X-Forwarded-Method`,
`X-Forwarded-Uri`, and `X-Forwarded-Host`.
Client-supplied copies of these three context headers are replaced with the
actual request method, URI and host, so the auth service receives one value for
each. Jul also replaces `X-Forwarded-For`, `X-Real-Ip` and
`X-Forwarded-Proto` with its resolved client address and connection scheme,
and drops unverified `Forwarded`, `Client-Cert`, `Client-Cert-Chain` and
`X-Forwarded-Client-Cert` claims. An unattributable trusted-proxy chain is
denied before the auth service is called. Treat other request headers as
client input in the auth service.
A **2xx** authorizes the request; listed end-to-end `auth_response_headers` are
copied onto the upstream request (client-supplied copies are stripped first).
Fixed and `Connection`-nominated hop-by-hop response fields are never copied,
even if listed. Any other
status is relayed to the client (301/302/303/307/308 with `Location` remain
redirects; other non-error statuses become 403; body capped at 64 KiB and
hop-by-hop response headers stripped). One
subrequest is bounded by `timeout` (default **10s**).

### Dependency resilience

Forward-auth calls its endpoint for each request it evaluates. JWT validation
consults the local JWKS cache on each request; it fetches the remote endpoint
only for an unknown key or an aged cache, subject to the refresh throttle.
Those outbound calls still need bounded admission when a dependency struggles.
Both resolve through the shared upstream primitives:

- if the URL's host **names a configured `[[upstreams]]`**, that pool is used, so
  an auth service can be replicated and load-balanced like any other backend;
- otherwise the host becomes a **pool of one**, which changes no behaviour but
  brings the dependency under the same admission, passive health and retry
  accounting;
- `timeout` replaces what used to be a hardcoded 10 seconds.

> [!IMPORTANT]
> **Every failure denies.** An admission rejection, an exhausted retry budget, a
> pool with no available backend and an open circuit all deny the request (`503`,
> or the auth service's own terminal `5xx`/`429` denial when a response was
> retained without retry). A request is **never** allowed through unauthenticated
> because a resilience control fired or a `2xx` body read failed mid-stream.
>
> "Fail open on dependency failure" is a defensible-sounding default in other
> systems and is a critical vulnerability here, so it is asserted by test rather
> than assumed. The shape helps: every one of those conditions reaches the caller
> as an error or non-`2xx` denial, and the caller denies on all of them, so the
> property is a consequence of the structure rather than a rule each call site
> has to remember.

#### Scope: transport by default, explicit outcome opt-in

By default (`retry_on` and `circuit_on` omitted or `[]`), resilience covers
**transport and TLS failures**, while `[upstreams.resilience]` can opt specific
transient statuses (`http_500`, `http_502`, `http_503`, `http_504`, `http_429`)
into retry and/or circuit accounting:

| Outcome | Default (`retry_on` / `circuit_on` empty) | With opt-in `retry_on` / `circuit_on` | Client sees |
| --- | --- | --- | --- |
| Connection refused, reset, timeout | retried; trips passive health | retried; trips passive health | `503` if no replica answers |
| `2xx` | not retried; healthy (`<= 64 KiB`; neutral if capped) | not retried; healthy (`<= 64 KiB`; neutral if capped) | request allowed (mid-body read error fails closed) |
| `401` / `403` | not retried; healthy (`<= 64 KiB`; neutral if capped) | **never retried; never trips circuit** | the auth service's own denial |
| `500`/`502`/`503`/`504`/`429` | not retried; healthy on forward-auth, neutral on JWKS | retried across peers when in `retry_on` (honouring `Retry-After`/budget/deadline; neutral unless also in `circuit_on`); counts toward `max_fails` when in `circuit_on` | healthy peer's decision, retained `5xx`/`429` denial, or `503` if abandoned before a later transport/pool error |

Both forward-auth and JWKS consume the shared `Pool.Do` and outcome-classification
contract ([upstreams.md](upstreams.md#retry)). Valid `401`/`403` denials are
outside the failure vocabulary and never become retryable or circuit failures.
Dependency failures always **fail closed** — an open circuit, admission refusal,
timeout or exhausted retry never reaches the protected handler. For JWKS,
`HealthSuccess` requires a `200` response whose bounded (`<= 1 MiB`) key set
parses cleanly; `500`/`502`/`503`/`504`/`429` follow the pool's `retry_on` and
`circuit_on` policy, while unselected non-`200` statuses and invalid/oversized
`200` payloads fail the refresh and record `HealthNeutral` (preserving cached
keys within the 1h stale grace without closing a `HALF_OPEN` circuit on a broken
key response).

A named upstream with several backends means the subrequest is sent to a
selected backend's address. For an `https` auth service that is the address TLS
verifies against, exactly as for a proxied backend.

## Reload & resource lifecycle

Authenticators are **rebuilt from scratch on every reload that reaches
`Prepare`**: the server reconstructs one `*Authenticator` per location,
atomically swaps in the new set, and retires the previous handler generation
after it drains. A proven semantic no-op stops before that work and retains the
current authenticators. CIDR and htpasswd state is in memory; JWKS refreshes
**lazily on the request path** (throttled to ≤1 fetch / 30s), without a
background worker. JWT and forward-auth authenticators can own HTTP clients
with idle connection pools. Their `Close` method retires those idle connections
when the superseded handler generation drains; active exchanges are not
cancelled, and caller-supplied clients remain caller-owned.

Rebuild churn is exercised by `TestReloadChurnNoLeak`
(`internal/auth/reload_churn_test.go`), which drives sustained reload churn
across all permutations and asserts the goroutine count and post-GC heap return
to their pre-churn baseline. Its cycle count is env-tunable via
`AUTH_CHURN_ITERS`; this unit test does not replace a live generation-drain test.

## Metrics

| Metric | Labels |
| --- | --- |
| `jul_auth_decisions_total` | `method` (`cidr`/`basic`/`jwt`/`forward`), `result` (`allow`/`deny`) |

## Benchmarks

Windows, amd64, Virtual CPU @ 3.41GHz (indicative — run `go test -bench` on your
own hardware).

| Benchmark | Time/op | Allocs/op |
| --- | --- | --- |
| `BenchmarkBasicVerify` (bcrypt cost 10) | ~105 ms | 13 (5.3 KB) |
| `BenchmarkJWTValidate` (RS256, pre-warmed JWKS) | ~67 µs | 65 (4.0 KB) |

Basic auth is **deliberately** expensive: bcrypt's work factor is the
brute-force defence, so ~100 ms per verification is by design (use a CIDR gate
or JWT for high-RPS paths). JWT verification is asymmetric-signature bound and
allocation-modest with a warm JWKS cache.

Reproduce:

```
go test -run '^$' -bench 'BenchmarkBasicVerify|BenchmarkJWTValidate' -benchmem ./internal/auth/
```

## Security / threat notes

| Threat | Status | Mechanism |
| --- | --- | --- |
| Algorithm confusion (`alg` swap) | 🟢 safe | allow-list + key/method type check; `none` rejected |
| Username enumeration (timing) | 🟢 safe | constant-time bcrypt + dummy-hash on unknown user |
| Client IP spoofing of CIDR gate | 🟢 safe under the configured trust boundary | gate uses the canonical client address: the transport peer by default, or a forwarded chain only when the peer matches the listener's explicit `trusted_proxies` policy; unattributable chains fail closed |
| JWKS SSRF through an unsafe config value | 🟠 residual unless egress is restricted | `jwks_url` is operator config and must be HTTPS, so a request cannot choose the endpoint; HTTPS alone does not prevent a mistyped or compromised config from reaching an unapproved HTTPS host. Protect config and enable the optional `[egress]` allow-list for destination enforcement. |
| JWKS fetch amplification | 🟢 mitigated | unknown-kid floods throttled to ≤1 fetch / 30s; 1 MiB body cap |
| Header spoofing (forward-auth) | 🟢 safe | client copies of `auth_response_headers` stripped before the endpoint's values are applied |
| Token leakage in logs | 🟢 safe | tokens are never logged (only "jwt validation failed") |
| Forward-auth response flooding | 🟢 mitigated | response body capped at 64 KiB |

**Defense-in-depth (egress allow-list).** `jwks_url` and the forward-auth `url`
are URLs the server dereferences on its own. When the optional
[`[egress]`](egress.md) allow-list is enabled, both fetches are additionally
constrained to an operator-approved set of hosts/CIDRs and refused at dial time
otherwise (subsystem `auth`), bounding the blast radius of a mistyped or
compromised config. It is disabled by default.

## Application-route limits

- **At most one credential method per location** (no Basic **AND** JWT).
- **No OAuth2 / OIDC flows**, no opaque-token introspection, no cookie sessions,
  no refresh tokens.
- **No RBAC / scope enforcement** — claims are exposed downstream; enforcement is
  the upstream's job.
- **One issuer/audience per location** (no multi-issuer).
- Only standard claims (`iss`/`aud`/`exp`/`nbf`/`iat`) are validated; no custom
  claim assertions.
- Forward-auth is a **probe** (GET, no body), suited to services like Traefik
  ForwardAuth / NGINX `auth_request` — not a full OAuth2 exchange.
- A provider's browser-login redirect must be carried by a non-2xx probe
  response. Jul relays that denial/redirect response, but successful-probe
  `Set-Cookie` headers are not relayed; this is not a cookie-refresh channel.
  The [Authelia browser-login example](sharing/authelia-browser-auth-runbook.md)
  documents a tested redirect-based composition and its fixed-session limits.

The separate [admin Console OIDC](admin-oidc.md) Beta capability authenticates
administrators into Jul RBAC. It does not change these application-route limits.

## GA status

Per [ADR 0003](adr/0003-maturity-and-ga.md), auth is **GA**: the
soak test (criterion 5) was completed on 2026-07-04.

| # | GA criterion | Status |
| --- | --- | --- |
| 1 | Behaviour matrix published | ✅ [behaviour matrix](#behaviour-matrix) |
| 2 | Published benchmark numbers | ✅ [Benchmarks](#benchmarks) (`BenchmarkBasicVerify`, `BenchmarkJWTValidate`) |
| 3 | Documented known-limitations | ✅ [Application-route limits](#application-route-limits) |
| 4 | Stable config/API contract (semver-guarded) | ✅ [compatibility policy](compatibility.md) (v1 tag at release) |
| 5 | Long-running soak test passed | ✅ soaked 1h windows 2026-07-04 (929K req, 0% err) — [evidence](soak-evidence.md#2026-07-04--auth-soak-local-windows-1-hour-50-workers) |
| 6 | Runnable example + docs | ✅ [testdata/auth.toml](../testdata/auth.toml), [examples/jwt-auth](../examples/jwt-auth) + this doc |
| 7 | Security / threat note | ✅ [Security / threat notes](#security--threat-notes) |
| 8 | Fuzzing where parsing is involved | ✅ `FuzzParseJWKS` (JWKS doc), `FuzzValidateToken` (token path) |
| 9 | Self-explanatory Console surface | ✅ Console **Status** → *Security* group reports *Access control (auth)* with a per-location count |

All GA criteria are satisfied.

## Build tags

Auth is **core** — no build tag. All schemes (CIDR, Basic, JWT/JWKS,
forward-auth) are always compiled in.

## See also

- [mtls.md](mtls.md) — mutual TLS / client-certificate authentication
- [core-http.md](core-http.md) — the request stack auth modifies
- [compatibility.md](compatibility.md) — config/API stability policy
- [ga-push.md](ga-push.md) — GA hardening tracking log
