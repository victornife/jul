Warning: truncated output (original token count: 33962)
Total output lines: 1801

# ADR 0018 — Bounded route matching and response policy

- **Status:** Accepted
- **Date:** 2026-08-21 (revised 2026-08-24 after external review; §6 corrected 2026-08-27 during
  implementation)
- **Deciders:** Jul.IA maintainer
- **Applies to:** location matching, route selection, the HTTP request pipeline, response-header
  policy, CORS, the response cache, compression, WebSocket upgrade, native gRPC passthrough, gRPC
  transcoding, configuration validation and lint, configuration lifecycle and reload, the typed
  admin patch API, route projections and the route-test surface, the Console, and the NGINX importer
- **Source:** #117 (`[ADR][CGC-04]`), re-audit of `main` at `28e5bd38`
- **Related:** [ADR 0016](0016-inbound-identity-and-backend-peer-trust.md) (forwarded identity is
  constructed, then overridden — an order this record must not disturb),
  [ADR 0011](0011-reload-plan.md) (one reload transaction, one closed-world lifecycle registry),
  [ADR 0017](0017-upstream-resilience-and-overload-control.md) (generation ownership, bounded
  controls), [ADR 0014](0014-operability-surfaces.md) (one backend implementation behind every
  surface), [ADR 0009](0009-two-tier-editing.md) (Quick vs Designer editing),
  [ADR 0013](0013-project-operating-model-and-completeness.md) (portfolio entry, D12)

## Revision log

| Date | Change |
| --- | --- |
| 2026-08-21 | Initial record. |
| 2026-08-21 | §2/§9: `cors.enabled` widens a `methods` predicate for preflights; header predicates get a lint warning instead of a hidden exemption. Found by adversarial review — a CORS route with a method predicate could not be selected for its own preflight. |
| 2026-08-24 | External review. Seven substantive changes: §8 rejects `Vary` operations on cached locations (an outer-layer `Vary` cannot protect Jul's own cache); §8a fixes CORS/`response_headers` ownership and order; §10 adds a coarse pre-authentication guard for approved preflights and drops two weak justifications; §9 makes the credential-free wildcard unconditional so suppressing `Vary: Origin` is actually sound; §14 demotes `match_ordinal` to a CAS-bound selector and moves internal scopes to a predicate fingerprint; §9/§16 complete the CORS and field-validation bounds; §10 specifies `1xx` handling. Corrected three factual errors: `CONNECT` *is* routed to Go handlers, RFC 9110's HEAD requirement is in §9.1, and the performance argument against 405 was wrong. |
| 2026-08-24 | Second review round. §11's invariant was **falsified** and is narrowed to the commit boundary, with the stronger form required from #332: `RequestID` pre-sets `X-Request-ID` before `next`, so a cache hit replays a stale id beside the current one. §12 renamed to *HTTP semantic parity* with a transport/action matrix, because the previous blanket claim was untrue for WebSocket, native gRPC and the L4 stream proxy. §10's WAF justification was **factually wrong** — Coraza inspects URI, query, headers, method and client address without a body — so the preflight terminator now runs the WAF as well as the rate guard, restructured as decide-then-guard so nothing is evaluated twice. §9 states CORS defaults, empty-list semantics and `enabled = false` validation. §15's unreachable-route rule is reduced to the provable cases. §10's diagram had `BodyLimit` outermost, contradicting this record's own *Existing architecture* table. |
| 2026-08-24 | Third review round. §12's WebSocket row said HTTP/1.1 **and HTTP/2**, taken from a stale line in `docs/http3.md` rather than verified; Jul implements no RFC 8441 extended `CONNECT`, as `docs/cache.md` already said, so it is HTTP/1.1 only and §17 records the cost and re-entry trigger for changing that. §14 adds `preflight_widening` to the canonical fingerprint and §15's subsumption model, because §2 made `cors.enabled` a *matcher* input and two routes differing only in it were collapsing to one scope. §14 freezes the route-test request extension (`raw_query`, `header_values`), which the existing `map[string]string` could not express. §11 stops prescribing a multiset difference as a proof: it delivers the no-leak property this record needs but not header fidelity, and the mechanism is #332's to choose. Coherence: `architecture.md`, the `Access-Control-Allow-Headers` emission condition, and `enabled = false` validating present *values* rather than requiredness. |
| 2026-08-24 | Final read-through before merge. Three handoff gaps closed, no decisions changed: §9 makes the wildcard/`Vary` coupling structural (one derived predicate plus a named coupling test) rather than relying on a paragraph a future editor may not read; §10 states that both preflight guards compose as ordinary middleware around the 204 emitter, so nobody invents a parallel `Check()` API with its own metrics and failure modes; §8a names the capability the `Vary` restriction costs — an operator whose uncontrollable upstream varies silently must set `cache = false` on that route — instead of leaving it to be discovered. |
| 2026-08-24 | §17's RFC 8441 re-entry trigger said "golang/go#71128 resolves". Wrong twice: that issue closed in January 2025, and it closed **by disabling** extended `CONNECT` — it produced the current state rather than tracking its removal. The trigger is now state-based. The same passage misattributed Go's rationale: *"package doesn't support extended CONNECT"* refers to **the server's WebSocket package**, not `net/http`, and the real hazard is sharper — advertising `SETTINGS_ENABLE_CONNECT_PROTOCOL` makes browsers *stop* sending HTTP/1.1 `Upgrade`, so a partial implementation breaks WebSocket for clients that work today. `docs/http3.md` and `docs/known-limitations.md` carried the same misquote. |
| 2026-08-24 | Review of the record's own stated doubts. One design change: §10 adds a **location-scoped recover**, so a panic after route selection produces a 500 carrying the location's response headers and CORS — the earlier draft documented that hole as a boundary, which was wrong, since §9 already argues a cross-origin 401/403/429/502 must be readable and 500 is not different. Three accuracy corrections: §16's bounds are labelled conservative and **unmeasured**, with worst-case benchmarks at the maxima required of #145/#146; §14's reversibility is downgraded to an *internal* two-way door with transient impact, because `authByScope`/`wafByScope` are rebuilt per generation and only rate-limit buckets are keyed across reloads (evicted by the store's idle TTL); and #331/#332 become **hard merge gates** for #146 rather than sequencing preferences. §9's `allowed_methods` default is **kept**, with the rule that makes it safe now stated exactly: every `Access-Control-Request-Headers` token must be listed, with **no safelist exemption**, because a browser lists a name there precisely when it is *not* safelisted. |
| 2026-08-24 | #331 landed: `Recorder`, `compressWriter` and `cacheWriter` now pass `1xx` straight through and apply their own logic exactly once, on the first status `>= 200`, matching the rule §10 specifies for the response-policy wrapper. One of the two hard merge gates on #146 is satisfied; #332 remains open. |
| 2026-08-24 | #332 landed, choosing the mechanism this record left open: `cacheWriter` stores the multiset difference between the header map at commit and the same map as it stood when the cache handler was entered, so `X-Request-ID` and the cache's own `X-Cache` — both pre-set before the handler runs — cancel out of a stored entry unless the handler overwrote them with a different value. §11's invariant is upgraded from the commit-boundary form to the unconditional one, as anticipated, with the residual this record predicted: the difference delivers no-leak, not fidelity, so a handler `Set`ting a field to the outer layer's exact value under-stores it, and a handler deleting an outer-set field sees it resurface on a later hit. Both are tested (`TestHandlerSettingTheOuterLayersExactValueIsNotStored`, `TestHandlerDeletingAnOuterHeaderIsResurrectedOnAHit`) rather than left to be rediscovered. Both hard merge gates on #146 are now satisfied. |
| 2026-08-27 | **§6 corrected during #145's implementation, by the differential gate this record mandates.** The `/`-fold was unsound: it justified making `prefix "/"` an ordinary tier-2 candidate on the grounds that it "behaves exactly as the current `sr.fallback` does", but `sr.fallback` is consulted *after* the regex tier, so the fold would have let a `prefix "/"` location shadow every regex location in its block — the ordinary `location /` plus `location ~ \.php$` shape, already pinned by `TestLocationPrecedence`. The catch-all keeps its position as tier 4; everything the fold was for (enumerated candidate, fallthrough, predicates, first-declared wins) is unaffected. §6 also now states what the fold left implicit: a non-rooted path matches no tier, including tier 4, which is the property §2's `CONNECT` rule already assumed and which the old unconditional fallback did not provide. |

> **Current reading (2026-10-13):** Context, pre-implementation tables and
> implementation sequencing below record the dated design baseline. For current
> delivered behavior and operator limits, use [the active guide](../core-http.md)
> and [feature status](../feature-status.yaml). Routing, resilience and auxiliary
> egress retain their separate #590 post-GA soak obligation; this review runs no
> new long-duration campaign.

## Context

Jul selects a location by path alone. `MatchConfig` has exactly two fields, `type` and `path`, and
`serverRoute.matchLocation` resolves a request to one location using exact, then longest non-root
prefix, then regex in declaration order, then the `/` fallback. There is no way to constrain a route
by method, by a request header or by a query parameter; there is no way to add, replace or remove a
response header; and there is no CORS implementation at all. `LocationConfig.Headers` — the field
whose name suggests otherwise — sets headers on the *upstream request*, not on the response to the
client.

D12 (§7 of `docs/specs/core-gateway-completeness.md`) placed a bounded version of all three
capabilities inside the core-completeness boundary and excluded the expression languages, scripting,
body matching and progressive-delivery features that usually arrive with them. #117 recorded that
decision and left the public contract open. This record closes it.

Four facts discovered during the re-audit shaped this record more than the issue text did.

**A response header set by any layer outside the cache handler is stored in the cache entry.**
`Cache.fetchAndStore` runs the downstream handler and then calls
`buildEntry(r, cw.status, w.Header(), cw.buf.Bytes(), now)`. `w.Header()` is not a snapshot: it is
the one header map shared by every wrapper down to the real connection, read *after* the whole stack
has unwound. Compression sits outside the router and therefore outside the cache, and
`compressWriter.startCompress` sets `Content-Encoding` and deletes `Content-Length` on that same map
before the read happens. A characterization test written for this record reproduces the consequence
on current `main`: a cacheable, compressible response is stored with `Content-Encoding: gzip` and an
*uncompressed* body, and the next matching request is served that entry — 2400 bytes of plain text
under a `gzip` label, which no browser can decode. This is a pre-existing defect, tracked and fixed
as #326 (independently of this record, by #327, since a shared-cache correctness bug does not wait
on an unrelated routing decision), but it is decisive here: a response policy placed anywhere inside
the cache, or placed outside it without fixing the capture, would store
`Access-Control-Allow-Origin: https://one-tenant.example`
in an entry keyed without `Origin` and serve it to every other origin. The cache is a shared,
disk-backed, process-lifetime object that outlives handler generations and process restarts, so the
leak would also outlive the configuration that caused it.

**`matchLocation` returns a winner, not a candidate set.** Every tier commits: the exact tier returns
the first exact location whose path is equal, the prefix tier computes one longest match, the regex
tier returns the first pattern that matches. Predicates require the opposite shape — a route that
fails a predicate must not consume the request — so route selection becomes an enumeration with
fallthrough. That is a change to the *shape* of the algorithm, and the record below fixes the exact
ordering rather than leaving it to be discovered during implementation.

**A location's operational identity is `(listen, server_names, match_type, path)`, and predicates
break its uniqueness.** `findLocation` resolves every typed patch through those four coordinates and
*rejects* a target that resolves to more than one location. `locationKey` in the diff, the lint
duplicate-match rule, and `AuthScope`/`WAFScope`/the rate-limit scope in `internal/app` all key on
the same tuple or less. The whole point of method and header predicates is that two locations can
now legitimately share a path, so the addressing scheme needs an explicit, additive extension before
#145 lands, not after.

**The admin route-test endpoint reimplements routing.** `internal/admin/routetest.go` has its own
`bestServer`/`bestLocation` rather than calling the router, and its request type already accepts
`Method` and `Headers` that `testRoute` ignores. A second matching implementation that is merely
stale today becomes a second matching *semantics* the moment predicates exist.

## Existing architecture

| Concern | Where | Behavior before this record |
| --- | --- | --- |
| Match schema | `internal/config/schema.go` `MatchConfig` | `type` (`exact`/`prefix`/`regex`) and `path`, nothing else |
| Match validation | `internal/config/validate_location.go` `validateMatch` | type is one of three, path non-empty, `regex` compiles |
| Host selection | `internal/router/host.go` `hostScore`, `addrRouter.match` | 3 exact, 2 leading wildcard, 0 none; `sc > bestScore` so ties go to the first declared; falls back to the first server block on the address |
| Location selection | `internal/router/matcher.go` `matchLocation` | exact (first declared) → longest non-root prefix (`len > bestLen`, so ties go to the first declared) → regex in declaration order → `sr.fallback` |
| `/` fallback | `internal/router/router.go` `buildServerRoute` | `sr.fallback` is reassigned on every `prefix "/"` location, so the **last** declared wins |
| No match | `internal/router/router.go` `Router.For` | `http.NotFound` — 404, no `Allow`, no 405 anywhere on the user path |
| Method handling | — | none; `internal/handler/static.go` alone returns 405 for methods it cannot serve |
| Query parsing | — | never parsed on the user request path; `RawQuery` is forwarded verbatim |
| Response headers | — | no configuration surface; only a WASM plugin can call `set_response_header` |
| CORS | `internal/observability/trafficsources.go` | `Origin` values and OPTIONS counts are observed; no CORS logic exists |
| Upstream request headers | `internal/handler/proxy.go` `applyProxyHeaders` | `loc.Headers` with `$var` expansion, applied **after** `setCanonicalXForwarded` so an explicit operator value wins (ADR 0016, #136) |
| Global chain | `internal/app/factory.go` `globalChain` | RequestID → ClientAddress → Tracing → Metrics → AccessLog → Recover → Compression, wrapping the per-address router |
| Per-location chain | `internal/app/factory.go` `locModifier`, `internal/router/router.go` | plugins → ClientCert → Auth → RateLimit → WAF, wrapping BodyLimit, wrapping the action |
| Cache placement | `internal/app/factory.go` `withCache` | applied by the action builders, i.e. **inside** the WAF and inside everything else; gRPC passthrough and transcoding are never cached |
| Cache capture | `internal/cache/cache.go` `fetchAndStore`, `internal/cache/http.go` `cacheWriter` | body buffered by the writer; headers re-read from the shared `w.Header()` after the stack unwinds; hop-by-hop and `X-Cache` stripped at build time |
| Cache key | `internal/cache/cache.go` `key`, `variantKey` | `method \n lower(host) \n RequestURI`, plus a `Vary` stub and per-variant suffixes, max 64 variants |
| Cache lifetime | `internal/cache/diskstore.go`, `internal/app/factory.go` | process-lifetime singleton, gob-encoded on disk, rehydrated at startup, **no generation or policy stamp**, never purged by reload |
| Writer wrappers | `internal/respwriter/respwriter.go` | `Wrap` reflects the underlying writer's optional interfaces into one of sixteen variants and implements `Unwrap` for `http.ResponseController` |
| Patch addressing | `internal/admin/patch_helpers.go` `findLocation` | `(listen, server_names, match_type, path)`; more than one match is an error |
| Policy scopes | `internal/app/wiring.go` `AuthScope`, `WAFScope`; `factory.go` rate-limit scope | `listen \| names \| match.path` — match *type* is already omitted, so an exact and a prefix location on the same path already share one scope |
| Lint duplicates | `internal/config/lint.go` | warns that a repeated `(type, path)` is "unreachable", naming the **first** as the winner |
| Route test | `internal/admin/routetest.go` | independent `bestServer`/`bestLocation`; `Method` and `Headers` accepted and discarded |
| Importer | `internal/migrate/nginx/translate.go` | `if`, `limit_except` and `add_header` are recorded as skipped findings with a source line and a reason |

## Constraints from accepted decisions

1. **ADR 0016 §12 and #136.** `setCanonicalXForwarded` clears every client-supplied `X-Forwarded-*`
   and rebuilds the chain from Jul's own trusted context; `applyProxyHeaders` runs *after* it so an
   explicit operator value wins. `$remote_addr`, `$realip_remote_addr` and
   `$proxy_add_x_forwarded_for` keep their accepted meanings. This record adds no stage to that
   sequence and moves none of it. Response policy operates on the *response*; it has no access to
   the outbound request, and CORS never writes a request header.
2. **ADR 0011.** One reload transaction, one closed-world lifecycle registry. Every field introduced
   here gets exactly one registry entry, compiles during `Prepare`, and can only become live through
   `Publish`.
3. **ADR 0017.** Generation ownership already guarantees that a request keeps the handler tree it
   started with. This record adds no second generation concept.
4. **ADR 0014 and #108.** One server-side implementation behind raw TOML, the typed API, the Console
   and the importer. The Console does not re-derive matching or CORS semantics.
5. **D12 exclusions.** No expression language, no scripting, no body matching, no arbitrary origin
   regex, no weighted/canary/mirroring routing, no response-body rewriting, no automatic 405 unless
   this record designs one, and no universal NGINX `if` emulation.

## Decision

### 1. The match block grows three predicate fields, and nothing else

```toml
[[servers.locations]]
proxy_pass = "http://api"

[servers.locations.match]
type = "prefix"
path = "/api/"
methods = ["GET", "POST"]

[[servers.locations.match.headers]]
name = "X-Tenant"
op = "exact"
value = "public"

[[servers.locations.match.query]]
name = "version"
op = "exact"
value = "v2"
```

`methods` is a list of strings. `headers` and `query` are **arrays of tables**, not maps.

Arrays of tables are chosen for three reasons that a map cannot satisfy. Declaration order is
preserved, which the typed API must round-trip and the diff must render. A name may carry more than
one predicate — `X-Tenant` present *and* matching a pattern — which a map keyed by name forbids.
And a Go map has no iteration order, so any map-shaped predicate set would either need a sort
imposed on it at every use or would leak iteration order into validation messages, diffs and
Console forms. `§7` of the completeness spec requires determinism; the representation should make
non-determinism unrepresentable rather than repair it later.

Absent and empty are distinct and both are meaningful. `match.methods` omitted means *this route
does not constrain the method*; `methods = []` is a validation error, because a route that can never
match is a configuration mistake, not a way to disable a route. The same rule applies to `headers`
and `query`: omitted means unconstrained, an empty array of tables is not expressible in TOML anyway,
and a table entry missing its required field is an error rather than a silently ignored no-op.

### 2. Method semantics

- `methods` entries must be valid RFC 9110 tokens.
- Comparison against `r.Method` is **byte-exact**. HTTP methods are case-sensitive (RFC 9110 §9.1);
  Jul does not case-fold them.
- Validation **rejects** a configured method whose ASCII-uppercase form is an IANA-registered method
  but which is not itself uppercase. `methods = ["get"]` is an error naming `"GET"`. This catches the
  only realistic mistake without mangling a genuinely lowercase extension method, which mechanical
  uppercasing would silently break.
- Duplicates are a validation error, not a silently collapsed set.
- Extension methods are accepted if they are valid tokens.
- **A route listing `GET` also matches `HEAD`.** RFC 9110 §9.1 requires every general-purpose server
  to support GET and HEAD ("All general-purpose servers MUST support the methods GET and HEAD"),
  §9.3.2 defines HEAD as GET without the body, and Go's own `ServeMux` adopted the same rule for
  pattern matching. Jul's static handler, cache and access log already treat HEAD as a GET-shaped
  request. A route that answers GET and 404s HEAD is a defect an operator would have to discover in
  production. Listing `HEAD` explicitly is permitted and redundant. Listing `HEAD` *without* `GET`
  matches HEAD only. A future `strict_head = true` opt-out is additive if evidence ever demands one.
- `CONNECT` is rejected by validation. It is *not* rejected because Go withholds it from the handler
  — Go routes an authority-form `CONNECT` to the handler with `r.Method = "CONNECT"`,
  `r.URL.Host = "example.test:443"` and an **empty** `r.URL.Path`, which is how one writes a tunnel
  in Go. It is rejected because Jul implements no tunnelling and because an empty path matches no
  tier of §6 — no `exact` path is empty, no configured prefix is a prefix of `""`, not even `/` —
  so the request 404s before any predicate is consulted. A `CONNECT` predicate could therefore never
  fire, and validation says so rather than accepting a rule that silently never matches.
- **On a location with `cors.enabled = true`, a `methods` predicate additionally accepts a CORS
  preflight** — `OPTIONS` carrying exactly one `Origin` and an `Access-Control-Request-Method`.
  Without this rule a CORS-enabled route with `methods = ["GET", "POST"]` could never be selected
  for its own preflight, so the preflight would fall through to another route or to 404 and the
  feature would silently not work on precisely the routes most likely to use it. A plain `OPTIONS`
  that is not a preflight still obeys `methods`. Listing `OPTIONS` explicitly is permitted and
  redundant. This is the same kind of rule as GET⊇HEAD and is stated for the same reason: the
  alternative is a footgun discovered in a browser console.

### 3. Header predicate semantics

| Field | Meaning |
| --- | --- |
| `name` | field name, required, canonicalized with `textproto.CanonicalMIMEHeaderKey` at compile time |
| `op` | `present`, `exact` or `regex`, required |
| `value` | required for `exact` and `regex`, forbidden for `present` |

- Lookup is `r.Header.Values(name)` after canonicalization, so header **names** are matched
  case-insensitively, as HTTP requires, on every protocol version.
- `present` is true when the field is present at all, including a field with an empty value. Absent
  and present-empty are therefore distinguishable: `present` alone distinguishes them from absent,
  and `op = "exact", value = ""` matches only the present-empty case.
- `exact` matches when **any one** field value is byte-equal to `value`. Go has already stripped
  optional whitespace around field values on every protocol version, so no trimming is applied and
  none is needed. Jul does **not** split comma-combined values: `Accept: a, b` is one value, and an
  `exact` predicate for `a` does not match it. This is stated because the alternative — splitting on
  commas — is wrong for `Date`, `Set-Cookie` and any field whose grammar admits a comma.
- `regex` is Go RE2, **unanchored**, applied to each field value independently, matching when any
  value matches. Unanchored is chosen for consistency with the existing `match.type = "regex"` path
  matcher, which is also `re.MatchString`. Operators who mean the whole value write `^…$`, and the
  reference documentation says so at the point of use.
- Patterns are compiled once, during `router.New` inside `Prepare`. A pattern that does not compile
  fails the reload. Nothing is compiled per request, ever.
- **`Host` is rejected** with an error pointing at `server_names`. Go removes the Host header from
  `r.Header` and puts it in `r.Host`, so a `Host` predicate would silently never match — the worst
  possible failure mode for a routing rule.
- Names beginning with `:` are rejected. HTTP/2 and HTTP/3 pseudo-headers are not fields, and Go
  never exposes them in `r.Header`.
- Hop-by-hop names (`Connection`, `Keep-Alive`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade`,
  `Proxy-Connection`, `Proxy-Authenticate`, `Proxy-Authorization`) are accepted but produce a lint
  warning: they are connection-scoped, so a predicate on them behaves differently on HTTP/1.1 and on
  HTTP/2 for reasons the operator did not choose.
- **`Forwarded`, `X-Forwarded-*` and the RFC 9440 certificate-assertion names require a provable
  trusted-proxy precondition.** Route selection happens before `setCanonicalXForwarded`, so at
  matching time these fields still hold whatever the client sent. A predicate such as
  `X-Forwarded-Proto == https` reads as a security control and is trivially forged. A lint finding
  alone is not enough, because a finding still admits the configuration:

  > **Validation rejects a predicate on these names unless the listen address this location is
  > served on has a non-empty `[servers.client_address].trusted_proxies` policy.** When that
  > precondition holds the predicate is accepted, and still produces a `SeverityError` lint finding.

  `trusted_proxies` is exactly the precondition ADR 0016 already requires before Jul will believe a
  forwarded field at all, so this reuses an existing, operator-declared trust boundary rather than
  inventing a second one. It stays a `SeverityError` even when accepted, because the trust extends to
  the declared proxy, not to the client behind it.

### 4. Query predicate semantics

| Field | Meaning |
| --- | --- |
| `name` | parameter name, required, non-empty, compared after decoding |
| `op` | `present` or `exact`, required |
| `value` | required for `exact`, forbidden for `present` |

- The query string is parsed with `url.ParseQuery(r.URL.RawQuery)` semantics: `&` separates pairs,
  `;` is not a separator, `+` decodes to a space, and `%XX` is percent-decoded.
- **Parsing happens at most once per request, lazily, and only when a candidate route actually
  carries a query predicate.** A configuration with no query predicates never parses a query string,
  so the existing path-only fast path is untouched.
- A malformed escape makes only that pair unusable; the successfully parsed pairs are still used, and
  the request is **not** rejected. A gateway must not turn a request it would otherwise forward into
  a 400 because a route it did not select had a query predicate. Behaviour is deterministic:
  malformed pairs are absent.
- Parsing is bounded to the first **1024** pairs. `max_header_bytes` bounds the request line at a
  size that still permits hundreds of thousands of empty pairs, which is an allocation amplifier
  a routing decision must not expose. Predicates evaluate against the bounded set.
- `present` is true when the key appears, including `?x` and `?x=`. `exact` matches when any
  occurrence of the key has a decoded value equal to `value`; `op = "exact", value = ""` matches
  `?x=` and `?x`.
- There is no `regex` operator for query parameters in this tranche.

### 5. Boolean composition: one rule, stated once

> **A list inside one field is an OR-set. Separate fields and separate table entries are ANDed.**

`methods = ["GET", "POST"]` matches GET or POST. Every `[[match.headers]]` entry, every
`[[match.query]]` entry, `methods`, and the path must all match for the route to match. Two entries
naming the same header are two predicates and are ANDed. There is no negation, no grouping, no OR
across fields and no expression syntax. This is the whole Boolean model, and it is deliberately small
enough to state in one sentence to an operator.

### 6. Route precedence: a fixed, tiered enumeration with fallthrough

Selection is unchanged in structure and unchanged in outcome for every configuration that has no
predicates. It becomes an enumeration so that a predicate failure can fall through.

**Server selection** is untouched: `hostScore` (3 exact, 2 leading wildcard, 0 none), highest score
wins, ties go to the first declared server block, no match falls back to the first server block
declared on the address.

**Location selection** within the chosen server:

```
candidates := []
  tier 1  every location with match.type = "exact" and path == r.URL.Path,
          in declaration order
  tier 2  every location with match.type = "prefix", path != "/", whose path is a
          prefix of r.URL.Path, ordered by descending len(path),
          ties in declaration order
  tier 3  every loca…18962 tokens truncated… responses (§9) | **One-way door** | observable, and browsers depend on it | breaking |
| `max_age` grammar and 24h ceiling (§9) | Two-way door upward | raising the ceiling is additive | low |
| Response policy outermost per-location (§10) | Expensive two-way door | which responses carry policy is observable | breaking for error-path headers |
| `1xx` passes through without applying policy (§10) | Two-way door | no sane alternative; the other behaviour is #331 | local |
| Preflight terminated outside `Auth`, guarded by its own rate and WAF passes (§10) | **One-way door** | durable security contract | tightening breaks credentialed CORS on authenticated routes |
| CORS defaults: no `allowed_origins` default, safelisted `allowed_methods`, `[]` rejected (§9) | **One-way door** | changes what a deployed minimal configuration does | breaking |
| HTTP semantic parity scoped to supported transport/action pairs (§12) | Two-way door | a description of existing capability, not a new constraint | none |
| Cache stores the origin representation; snapshot at commit (§11) | Two-way door in mechanism, **one-way in guarantee** | the *guarantee* is a security contract; the snapshot is private | mechanism: local refactor. Guarantee: not reversible |
| `match_ordinal` as a CAS-bound **selector**, never an identity (§14) | **One-way door** on the field, two-way on the policy | public API field; the CAS requirement can only be relaxed, not added, later | additive now |
| Internal scopes keyed by predicate fingerprint, including `preflight_widening` (§14) | **Internal two-way door, transient operational impact** | `authByScope`/`wafByScope` are rebuilt every generation, so nothing migrates; only rate-limit buckets are keyed across reloads, and orphaned ones are evicted by the store's idle TTL | changelog note; buckets refill within the TTL |
| Route-test `raw_query` + `header_values` (§14) | **One-way door** | public admin API fields | additive now; removing them later is breaking |
| WebSocket is HTTP/1.1 only; RFC 8441/9220 deferred (§12, §17) | Two-way door | adding extended `CONNECT` later is additive capability | new protocol adapter, plus re-deriving the wrapper assumptions |
| Location-scoped recover so a routed panic 500 carries policy (§10) | Expensive two-way door | observable: a cross-origin client can read a routed 500 | breaking for clients that came to rely on it |
| Every `Access-Control-Request-Headers` token must be listed; no safelist exemption (§9) | One-way door to *loosen* only | relaxing is additive; it is what makes the `allowed_methods` default safe | one-directional |
| Numeric and byte bounds (§16) | Two-way door upward, one-way downward | raising a limit is additive | low upward |
| Compiled matcher representation, package layout, predicate structs | **Two-way door** | entirely private | local refactor |
| Where the parsed query is memoized; the fingerprint's digest algorithm | **Two-way door** | private and derived | local refactor |

The three decisions that would cost the most to discover wrong in twelve months are **route
precedence (§6)**, **the cache guarantee (§11 together with §8a)** and **the CORS emission contract
(§9: the unconditional wildcard, the `Vary` split, and headers on errors)**. §6 is frozen as an
algorithm rather than prose for that reason; §11 is stated as a testable invariant rather than a
placement instruction, and §8a gives the rule that decides which layers may announce `Vary` at all;
§9 is a table rather than a paragraph because its earlier prose form was internally inconsistent and
nobody noticed until review.

## Security considerations

1. **Attacker-controlled forwarded headers cannot reappear.** This record adds no stage between
   `setCanonicalXForwarded` and `applyProxyHeaders` and touches neither. Response policy has no
   access to the outbound request; CORS writes no request header. The one new adjacency is that route
   *matching* reads `X-Forwarded-*` before sanitization, which §3 gates behind a declared
   `trusted_proxies` policy and still reports as a `SeverityError`.
2. **Header injection is impossible through configuration.** Any name that is not an RFC 9110 §5.1
   token, and any value carrying a byte outside RFC 9110 §5.5's `VCHAR / SP / HTAB / obs-text`, are
   rejected before `Publish` (§8) — not dropped at write time, where the operator would never learn.
3. **Framing cannot be mutated.** The `Content-Length`/`Transfer-Encoding`/`Connection`/`Upgrade`
   family is rejected, which also means request smuggling cannot be configured into existence and a
   WebSocket handshake cannot be broken by a header operation.
4. **Credentialed CORS cannot emit `*`.** Rejected at validation, not repaired at runtime (§9).
5. **A cached response cannot carry another origin's CORS grant.** §11 makes it unrepresentable
   rather than merely unlikely, including for entries rehydrated from disk under a configuration that
   no longer exists. The guarantee now holds unconditionally, before or after the handler commits,
   with #332 landed; §11 states the residual fidelity gap that mechanism accepted rather than the
   flattering, fidelity-claiming version.
6. **An operator cannot announce a variance Jul's own cache does not honour.** §8a rejects `Vary`
   operations on a cached location, which closes a cross-tenant leak in which Jul serves one tenant's
   stored body while truthfully telling downstream caches the response varies.
7. **Two CORS policies cannot compose into a broken one.** §8b strips upstream `Access-Control-*`
   fields before Jul emits its own, so a CORS-implementing upstream behind a CORS-configured route
   cannot produce the duplicate `Access-Control-Allow-Origin` that Fetch treats as a failure.
8. **The `Vary: Origin` contract has no gap.** Under any non-wildcard policy it is emitted even when
   no `Origin` is present, so a shared downstream cache cannot store the no-origin variant and replay
   it cross-origin. Under the wildcard it is omitted, which is sound *only* because §9 makes that
   policy unconditional — the two rules are load-bearing for each other and must not be changed
   independently.
9. **An approved preflight is still rate-limited and still passes the WAF.** §10's terminator decides
   approval first, then applies the location's own rate policy keyed by canonical client address and
   the location's already-compiled firewall, before emitting the 204. Authentication is the only
   layer skipped, and only because the Fetch standard makes authenticating a preflight impossible.
   A denied preflight is guarded by the ordinary chain instead, so neither shape reaches a
   Jul-generated response unguarded and nothing is evaluated twice.
10. **Route topology is not disclosed.** No 405, no `Allow`, no CORS-specific rejection status for a
    denied preflight (§7, §9).
11. **No request value becomes a metric label.** Predicate values, header values, query values and
    origins never appear in telemetry labels; this is the existing rule and it is not relaxed.

**Residual exposure, stated plainly:** an approved preflight skips per-location authentication, for
the reason in item 9. It skips nothing else.

## Performance

The path-only fast path must not regress, because it is every existing deployment. A location with no
predicates holds a nil predicate pointer and costs one nil check. A location with no
`response_headers` and no `cors` installs no `ResponseWriter` wrapper and allocates nothing. Query
parsing is lazy and per-request, not per-candidate, and does not happen at all in a configuration
without query predicates. Regexes and origin sets are compiled and normalized during `Prepare`.

No route index is built. The tiers are linear scans over a slice, which is what they are today, and
realistic per-server location counts are in the tens. Building an index would be a private
optimization (a two-way door) that can be added later against a benchmark; adding it now would be
speculation. The benchmark set below is what would justify it.

Required benchmarks, all in `internal/router` and `internal/middleware`: path-only exact and prefix
(the regression gate); method-only; one exact header; one regex header; one query predicate; many
candidates with predicate mismatches forcing fallthrough; the no-policy response path; static
add/set/remove; an exact-origin actual response; an approved and a denied preflight. The path-only
regression threshold is set from the measured baseline in the implementing pull request; no claim of
zero overhead is made without a measurement.

## Observability

- Predicate mismatch is normal control flow and is not logged per request.
- The access log and metrics are unchanged. No new label, and specifically no label carrying a
  method, header, query or origin value.
- The route-test surface (§14) becomes the diagnostic: it explains which server matched, which
  candidates the path produced, which predicate failed on each rejected candidate, and which location
  was selected. That is where "why did my route not match" is answered, under admin authentication,
  rather than in a per-request log line.
- Validation and lint messages carry the exact predicate index (`servers[0].locations[2].match.headers[1]`)
  so the Console can attach an error to the right form field.

## API, Console and generated contracts

The broader generated-contract architecture belongs to ADR 0019. This record fixes only what those
systems need in order to represent routing without inventing semantics:

- declaration order of `match.headers`, `match.query` and `response_headers` is part of the contract
  and must survive every round trip;
- omitted and explicit-empty are distinct everywhere (§1, §8) and must not collapse through JSON;
- `op` is a closed enum in each position;
- `match_ordinal` (§14) is a revision-relative selector that requires `base_version`, and is never
  presented as a resource identity. A durable `route_id` is ADR 0019's to decide;
- server-side validation is authoritative; the Console renders errors by path, and implements no
  matching, precedence or CORS logic of its own;
- raw TOML remains the complete escape hatch;
- every new field carries a lifecycle registry entry, so `make generated-check` regenerates
  `docs/config-lifecycle.yaml`, `docs/generated/config-lifecycle.md` and
  `docs/generated/config-lifecycle.json` without drift.

## Required tests

Grouped by the decision each pins, because a test that does not pin a decision in this record is not
required by it.

- **§2 methods:** exact-case comparison; lowercase registered method rejected; extension method
  accepted; duplicate rejected; empty list rejected; `CONNECT` rejected; `GET` matches HEAD; `HEAD`
  alone does not match GET; a `cors.enabled` route with `methods = ["GET"]` is selected for its own
  preflight, and a non-preflight `OPTIONS` to the same route is not.
- **§3 headers:** name case-insensitivity across HTTP/1.1, HTTP/2 and HTTP/3; absent vs present-empty;
  repeated field lines; comma-combined value not split; unanchored regex; regex compile failure fails
  the reload; `Host` rejected; pseudo-header rejected; an `X-Forwarded-For` predicate is **rejected**
  without a `trusted_proxies` policy on the listener and produces a `SeverityError` finding with one;
  all §16 bounds.
- **§4 query:** absent, `?x`, `?x=`, repeated, percent-encoded, `+`, malformed escape (deterministic,
  no 400), `;` not a separator, the 1024-pair bound, and parsed exactly once per request.
- **§5/§6 selection:** AND across kinds; fallthrough within every tier; descending prefix length
  then declaration order; path specificity beating predicates; a regex candidate outranking the `/`
  catch-all; `/` as tier 4 with first-declared winning; a non-rooted path reaching no tier; no map
  iteration anywhere in selection; order stable across reload; unreachable/duplicate lint.
- **§7:** method mismatch yields 404 and no `Allow` header.
- **§8 response headers:** add/set/remove and their ordering; multi-value; empty value vs omitted;
  every rejected name; a value carrying a C0 control or DEL rejected, not only CR/LF/NUL; the 8 KiB
  per-response byte bound.
- **§8a `Vary`:** any `Vary` operation on a location declaring `cache = true` is rejected — including
  when the global `[cache]` block is disabled, so the rejection does not depend on distant state;
  `add` is accepted without the cache; `set`/`remove` rejected either way; enabling `cache` on a
  location that already has a `Vary` operation fails the reload rather than silently changing
  behaviour; an upstream-supplied `Vary` still produces cache variants, which is the supported way to
  express real variance.
- **§8b ownership:** an `Access-Control-*` operation is rejected when `cors.enabled = true` and
  lint-warned when it is false; an upstream `Access-Control-Allow-Origin` is stripped and replaced,
  leaving exactly one field line; **an upstream `Vary: Origin` survives and still creates variants**;
  a generated preflight carries the CORS set and `Vary` and nothing a `response_headers` operation
  added; generic operations run before CORS.
- **§9 CORS:** exact, `null`, malformed, duplicate `Origin`, disallowed; `*`+credentials rejected;
  `*` combined with another origin rejected; `*` in the header/method lists rejected; non-normalized
  origin rejected; `max_age` sub-second, negative and over-24h rejected, `"0s"` emits `0`, omitted
  emits nothing; `Access-Control-Request-Method` repeated or comma-combined is not approved;
  requested-header casing and the 64-token bound; the generated-header byte bound; declaration order
  of the emitted lists is stable across reloads. **The wildcard table specifically:** under
  `["*"]`+no-credentials, `*` is emitted for an allowed origin, for `Origin: null`, and for a request
  with no `Origin` at all, and `Vary: Origin` is absent in all three; under every other policy
  `Vary: Origin` is present in all three. **Plus the §9 coupling test**, named as such: `Vary: Origin`
  is absent only when the emitted `Access-Control-Allow-Origin` is byte-identical across every
  request shape — so a future exception carved out of the wildcard fails at the point it is
  introduced. CORS headers present on 401, 403, 429 and 502.
- **§9 defaults:** `allowed_origins` omitted with `enabled = true` is rejected; an explicit `[]` is
  rejected on all four lists; empty `allowed_headers`/`exposed_headers` **omit** their response header
  rather than emitting it empty; `Access-Control-Request-Headers` is never reflected; a populated
  block with `enabled = false` validates fully, is inert, and lint-warns. **The `allowed_methods`
  default is safe only in combination with the header rule, so test the pair:** with an origins-only
  policy, a *simple* cross-origin `POST` succeeds and receives allow-origin; a **JSON `POST`
  preflight is denied** unless `Content-Type` is listed; an **`Authorization`-bearing `POST`
  preflight is denied** unless `Authorization` is listed. Also: a listed `Content-Type` in
  `Access-Control-Request-Headers` is **not** treated as safelisted.
- **§10 ordering:** policy applied to auth, rate-limit, WAF, **BodyLimit 413**, upstream-error and
  cache-hit responses; **and to the 500 from a panic after route selection** — a cross-origin request
  to a route whose action panics must receive a 500 carrying `Access-Control-Allow-Origin`, while a
  panic in the router or before selection still yields the global `Recover` 500 with no location
  policy, and a panic *after* the response commits changes neither status nor headers; not applied to
  the router 404, the HTTPS redirect or the ACME challenge handler; approved preflight reaches
  neither auth nor the action; denied preflight does; **an approved preflight is rate-limited and
  WAF-inspected by the terminator**, keys on the client address even when the policy says
  `jwt:<claim>`, and shares no bucket with the identity-aware limiter; a denied preflight is guarded
  by the ordinary chain and **not** by the terminator, so neither is evaluated twice; a location
  without a rate policy installs no rate guard.
- **§10 informational responses:** `1xx` passes through without applying policy and without latching;
  the final status reaches the client after one or more `103`s; an implicit `200` via `Write` with no
  explicit `WriteHeader` still gets policy applied exactly once; `ReaderFrom` and `Flusher` paths
  behave after an interim response; `101` is unchanged.
- **§11 cache — the invariant test:** a response stored under a location with a CORS policy and
  header operations contains none of them; a second request from a different origin receives its own
  correct headers; an entry rehydrated from disk carries no policy headers. **Plus the boundary the
  invariant actually has, closed by #332:** a hit carries exactly one `X-Request-ID`, and it is the
  current request's (`TestCacheHitDoesNotReplayAStaleRequestID`); same-value `Set` and deletion of an
  outer-set field are tested as the accepted residual, not left to be rediscovered
  (`TestHandlerSettingTheOuterLayersExactValueIsNotStored`,
  `TestHandlerDeletingAnOuterHeaderIsResurrectedOnAHit`). (The regression test for the compression
  defect the same snapshot fixes landed with the snapshot itself in #327.)
- **§12 parity:** the cross-protocol matrix runs only *supported* transport/action pairs — predicates
  and policy on HTTP/1.1, h2c, HTTP/2 and HTTP/3; **WebSocket upgrade on HTTP/1.1 only**, with the
  wrapper inert after hijack and **no CORS headers on the 101**; native gRPC over HTTP/2 with
  trailers untouched; transcoding as an ordinary response. No test asserts CORS on a 101, WebSocket
  over HTTP/2 or HTTP/3, or predicates on an L4 `[[stream]]` route, because this record claims none
  of them.
- **§14 identity:** the fingerprint changes when `preflight_widening` flips, so two routes differing
  only in `cors.enabled` do **not** share an auth, WAF or rate-limit scope; it does not change when a
  same-path route is inserted above the target; it does change when the predicate set changes.
- **§14 route-test contract:** `raw_query` reproduces §4's semantics end to end — repeated keys,
  percent-encoding, `+`, malformed escapes — and a `?` inside `path` stays a literal; `header_values`
  expresses two field lines of the same name and composes with the legacy `headers` map; a payload
  using neither behaves exactly as today; the result names the rejected candidates and the failing
  predicate on each.
- **§15 lint:** each provable shadowing case is reported; **two different regexes on the same header,
  a regex against an exact, and disjoint predicate names are NOT reported** — a false unreachable
  warning costs an operator real traffic; **a route with `preflight_widening = true` is not reported
  as shadowed by an otherwise identical route with it false**, because the later route is the only
  one answering the preflight.
- **§13/§14 lifecycle and API:** invalid predicate or policy aborts the reload before `Publish`;
  order preserved across reload; typed patch round-trip including clear; `match_ordinal` resolution
  including the ambiguity rejection and the `409` when `base_version` is absent or stale; the
  predicate fingerprint is stable when a same-path route is inserted above the target and changes
  when the predicate set changes; route-test uses the router's selection.
- Fuzz the header and query predicate parsers and the origin normalizer. Race and E2E as usual.

## Consequences

1. Route selection becomes a candidate enumeration. This is the largest internal change and the one
   with the most observable blast radius; §6 exists so it is implemented rather than designed.
2. `cacheWriter` must snapshot headers at commit. That snapshot already shipped independently, in
   #327, which also fixed the reproduced, client-visible compression corruption bug tracked as #326;
   #146's response-policy wrapper builds on the same mechanism rather than introducing it.
3. `sr.fallback` disappears as a special case; duplicate `prefix "/"` locations change from
   last-declared to first-declared, aligning the router with the lint.
4. `AuthScope`, `WAFScope` and the rate-limit scope move to a canonical predicate fingerprint (§14).
   Rate-limit buckets reset once on upgrade.
5. The typed patch API gains `match_ordinal` and, with it, a required `base_version` for any patch
   that uses it.
6. `internal/admin/routetest.go` loses its private matcher and gains real method/header inputs.
7. The per-location chain gains three positions (§10): the response-policy wrapper, a **location
   recover** so a routed panic's 500 carries the policy, and the CORS preflight terminator carrying
   its own rate and WAF passes. The guards reuse the location's existing policy and compiled
   firewall; none of the three adds a configuration surface.
8. The lifecycle registry, `docs/config-lifecycle.yaml` and both generated mirrors grow entries; a
   new `cors` subsystem is added.
9. **Both of #146's hard merge gates are now satisfied.** #331 gave §10's informational-response rule
   one existing implementation to follow rather than a fourth divergent one. #332 upgraded §11's
   invariant from the commit-boundary form to the unconditional one §8's and §9's reasoning is written
   against, with the residual fidelity gap it accepted stated and tested rather than hidden. Had either
   still been open, #146 would not have been mergeable without fixing it atomically in the same change:
   merging CORS onto a cache whose stated guarantee was not yet true was never acceptable.
10. `docs/configuration.md`, `docs/core-http.md`, `docs/cache.md`, `docs/compression.md`,
    `docs/security-posture.md`, `docs/nginx-importer.md`, `docs/known-limitations.md`,
    `docs/console.md`, `docs/reload-semantics.md`, the generated configuration reference and
    `CHANGELOG.md` all require updates when #145 and #146 land.
8. #145 and #146 become implementable without any further public decision. #147 remains gated on
   ADR 0019.

## Alternatives considered

**A general expression language for predicates.** Rejected, per D12 and again here on evidence: it
would require a parser, an evaluator, a sandbox, a security model, a debugger story and a Console
representation, in exchange for expressiveness that two locations already provide. Its permanent
maintenance cost is not repaid by any current requirement.

**Map-shaped predicates and a map-shaped response-header policy.** Rejected: loses declaration order,
cannot express two predicates on one name or two `add`s of one header, and makes Go map iteration a
latent source of non-determinism in validation output, diffs and Console forms.

**Automatic 405 with `Allow`.** Rejected in §7: the header would assert a resource property the
gateway does not know, and computing it discloses route topology. The performance objection an
earlier draft also raised is withdrawn as incorrect.

**A scoring system that lets predicate count promote a route.** Rejected: it is exactly the "hidden
scoring" the completeness spec forbids, and it makes the effect of adding a predicate to one route
non-local.

**Storing post-policy responses in the cache, keyed by a policy generation stamp.** Rejected in §11:
it requires the cache to model policy identity, does not survive disk persistence or an edit made
while the process is stopped, multiplies variants by origin against a 64-variant ceiling, and would
still leave the compression defect in place. Storing the origin representation is both simpler and
strictly more correct.

**Purging the cache whenever routing policy changes.** Rejected: it discards unrelated cached work on
every reload, and it cannot help entries rehydrated from disk at startup.

**Reordering the per-location chain so preflight can run inside rate limiting and the WAF.**
Rejected in §10: it would move `Auth` inside `RateLimit` and the WAF, breaking `jwt:<claim>`
rate-limit keys and identity-aware WAF rules, which are documented and load-bearing.

**A request-context flag set outermost that instructs `Auth` to skip approved preflights.** Rejected:
it closes the §10 exposure but creates a permanent cross-layer contract in which an outer layer
disables an inner security layer. With §10's coarse guard restoring rate limiting without moving
anything, the residual risk it would remove no longer justifies that shape at all.

**Permitting `add` on `Vary`.** Rejected in §8a after review, having been permitted in the first
draft. Response policy runs outside the cache, so an operator-added `Vary` is invisible to Jul's own
store: the operator writes the correct-looking thing, Jul keeps serving one tenant's stored body, and
the header truthfully tells every downstream cache the response varies. The rule that replaced it —
an outer layer may announce only the variance it introduced — is what keeps compression's
`Accept-Encoding` and CORS's `Origin` legitimate while rejecting the operator case.

**Letting `response_headers` and `cors` both write `Access-Control-*`, resolved by ordering.**
Rejected in §8b: any ordering rule still permits a configuration in which the generic operations and
the CORS block disagree, and "whichever runs last wins" is not a security contract anyone should have
to reason about. Single ownership plus a validation error is smaller and has no undefined case.

**A wildcard origin that excludes `null`.** Rejected in §9: it is both internally inconsistent with
suppressing `Vary: Origin` and unenforceable, because Fetch's CORS check succeeds on a `*` grant
without comparing the origin at all. An exclusion Jul cannot enforce is worse than no exclusion,
because it misdescribes the policy in the operator's own configuration file.

**`match_ordinal` as durable identity, and ordinal-keyed internal scopes.** Rejected in §14 after
review. An ordinal is only meaningful within one configuration revision: inserting a same-path route
shifts every later ordinal, so an ordinal-keyed rate-limit bucket transfers its accumulated state to
a different predicate set, and a force-applied ordinal patch edits a route the operator never
previewed. Splitting the two roles — a CAS-bound selector for patches, a predicate fingerprint for
state — costs one derived value and removes both failure modes.

**Wildcard-subdomain or regex origins.** Rejected for this tranche: over-matching an origin is a
cross-origin data-disclosure bug, and the bounded exact list covers every use case currently
evidenced. Additive later, with a grammar, if a real deployment needs it.

**Skipping the WAF for approved preflights.** Rejected in §10 on the second review round, having been
proposed in the first. The justification offered — that a preflight has nothing a rule could inspect
— was simply false: a preflight carries a full request target, query string, every non-CORS request
header, the method and the client address, all of which Coraza's request-phase rules read without
ever needing a body. The rejected shape would have handed an attacker a request shape that reaches a
Jul-generated response having passed no rule at all.

**A denylist in `buildEntry` for Jul-owned response headers.** Rejected in §11 in favour of the
constructive boundary #332 chose: the multiset difference between the header map at commit and the
same map as it stood when the cache handler was entered. `stored.Del("X-Cache")` existed before #332
and nobody called it a denylist, which is exactly how `X-Request-ID` joined the class unnoticed; #332
removed it as redundant once the difference made it unnecessary. The difference delivers the no-leak
property this record needs but not header fidelity — same-value `Set` and deletion of an outer-set
field are a known, tested residual, not a silent gap.

**Claiming protocol parity across all transports and actions.** Withdrawn in §12. WebSocket upgrade
is unavailable over HTTP/3, native gRPC is end-to-end HTTP/2 by design, and the L4 stream proxy has
no HTTP message to match on at all. The honest claim — identical semantics wherever the action is
supported — is both true and testable; the blanket one would have generated a matrix of impossible
cases.

**Reporting unreachable routes on predicate-set subset.** Rejected in §15: `methods` is an OR-set, so
a subset shadows nothing, and regex implication is undecidable. A false unreachable warning costs an
operator traffic when they act on it, so the rule is restricted to provable cases and is deliberately
incomplete.

**Deriving `limit_except` and bare `add_header` translations in the importer.** Rejected in §18: both
change semantics silently, which is worse than an explicit unsupported finding.

## Related

- #117 — this record's decision issue
- #145 — `[ROUTE-01]` request matching; implements §1–§7, §13–§16
- #146 — `[ROUTE-02]` response policy and CORS; implements §8–§12, §15, §16
- #147 — `[ROUTE-03]` typed API, Console, importer, E2E; also gated on ADR 0019
- #326 — the pre-existing cache × compression corruption §11 also fixes; already resolved by #327
- #331 — `1xx` makes every response-writer wrapper drop the final status; §10's informational-response
  rule exists so this record does not add a fourth
- #332 — a cache hit replays a stale `X-Request-ID`; §11's invariant was written against the
  boundary this defect exposed, and is upgraded now that it has landed
- #108 — Core Gateway Completeness epic; `docs/specs/core-gateway-completeness.md` §7 (D12)
- [ADR 0016](0016-inbound-identity-and-backend-peer-trust.md) §12 — identity asserted to the backend
- [ADR 0011](0011-reload-plan.md) — reload transaction and the closed-world lifecycle registry
- [ADR 0014](0014-operability-surfaces.md) — one backend implementation behind every surface
