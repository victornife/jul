# Jul.IA — Known limitations

This page separates active defects from deliberate product boundaries,
release boundaries, restart-bound/deferred behavior and historical
corrections. A limitation is not a place to hide a correctness defect, and a
closed issue must not remain phrased as future work.


> **Audit sink retention boundary.** Hot path switches do not migrate, merge, or delete files at the previous destination. Rotation retention is applied only by later active rotations; Preview/Prepare never prune historical backups. Disabling durability preserves existing files and the process-lifetime in-memory audit ring. See [audit sink hot reload](audit-sink-hot-reload.md).

## Active correctness or security defects

This page is not an audit authority and does not waive a current finding. The
2026-09-15 pre-soak corrections are accepted only when their deterministic,
race, fuzz, cross-platform, security and documentation gates pass; newly
discovered correctness/security findings still pre-empt the roadmap.

The plugin defect [#699](https://github.com/victornife/jul/issues/699) found by
the [#695 resource assessment](reviews/2026-11-09-695-waf-wasm-resource-assessment.md)
(a body-reading plugin read the client body inside its guest-call timeout, so
slow legitimate uploads failed with `500`) is fixed by
[PR #703](https://github.com/victornife/jul/pull/703). The v2.2.0 and older
packages do not contain the fix; this source does. Bodies are prepared before the guest call
([plugins.md](plugins.md#request-bodies);
[revalidation](reviews/2026-11-10-699-plugin-body-preparation-revalidation.md)).
On v2.2.0 or an older package, set `timeout` above the slowest legitimate upload for
body-reading plugins and set a finite server `read_timeout`. In this source,
the I1 foundation publishes process-wide limits, and I2 makes the WASM plugin
request path consume the governor (prepared bodies and request-side host
copies are charged before allocation, overload answers `503`, and
`body_timeout` bounds inspected uploads). I3a and I4 also account WAF
request/response work and plugin response-subscription buffers. The recovery
adds a 1 GiB default logical reservation ceiling for Jul-managed plugin
instances and a fail-closed guard for public request-body processing errors
exposed by stock Coraza before dispatch. Neither control is a hard bound on all
engine memory or all temporary-file I/O. Exact aggregate spool byte/file
quotas and proof of Wazero's last-alias release are deferred; the original
A19/A20 guarantees are not claimed. Historical #700 memory and performance
objectives remain unmet or unqualified, including the 50 ms overload target.
These controls reduce exposure, not whole-process resource use: size for the
workload and provide external process-memory and temporary-file containment
when hard bounds are required. The R3 response-header accounting ceiling
has an explicit 64 KiB default. The route-aware minimum budget is validated
statically from compiled limits, which
also cap per-transaction `ctl:requestBodyLimit`/`ctl:responseBodyLimit` raises:
a raised body beyond the compiled limit is refused, not buffered (see
[ADR 0032](adr/0032-aggregate-inspection-resource-governor.md#minimum-budget-rule)).

The assessment's argument-limit bypass
([#697](https://github.com/victornife/jul/issues/697), security) and CRS
response-inspection mismatch
([#698](https://github.com/victornife/jul/issues/698)) are fixed in this source;
v2.2.0 and older packages do not contain the fixes. See the
[revalidation record](reviews/2026-11-10-697-698-waf-fix-revalidation.md) and
the WAF section below. On v2.2.0 or an older package, apply the interim measures in
[waf.md](waf.md#request-and-response-bodies).

## Publication and maturity boundaries

- **Published in stable `v2.0.0`, still Beta:** admin TLS/mTLS, external API and
  remote CLI, selected runtime-policy hot reload, HTTP over Unix-domain
  upstreams, configuration
  authority/generated contracts, NGINX assessment/provenance/includes, local
  diagnostics/support bundles. Publication
  does not supply their missing feature-specific GA or soak evidence. The older
  admin, core HTTP and base NGINX importer GA rows cover their own contracts.
- **GA/soaked on the full v2.2.0 source:** the bounded routing/CORS,
  resilience and auxiliary-egress contracts were independently certified under
  [#527's decision](reviews/2026-10-12-ga-220.md) and completed criterion 5 under
  [#590's eight-hour review](reviews/2026-10-14-ga-soak-590-results.md).
  The original collector count failure and authorised same-process supplement
  remain in that source-bound evidence. Other features and deployment paths do
  not inherit it; no universal retry policy or global egress firewall is claimed.
- **GA in stable `v2.0.0`:** trusted client address and backend TLS trust were
  separately certified under #409; their manifest delivery is `soaked`.
- **Published in stable `v2.1.0`, still Beta / `released`:**
  gRPC Health/Check probes, runtime resource and storage headroom, serving WAF
  policy/provenance visibility, Console diagnostics guidance, WASM ABI v2
  response handling, consistent-hash affinity, and client-certificate policy
  hot reload. Published v2.0.0 does not contain them. Publication in v2.1.0 does
  not promote them to GA. Bounded NGINX translation and migration E2E
  improvements shipped in v2.1.0 and remain approximated or blocking
  where the importer guide says so.
- **Published in stable `v2.3.1`, still Beta:** cache operations and
  WAF/security-operations additions have separate Beta records in
  [feature status](status.md); they do not inherit the original cache/WAF
  GA-soak evidence. Sharing intent and withdrawal also shipped in v2.3.1, but
  have no independent maturity decision. The #581 standalone fixture is
  bounded development-source evidence, not a released package or qualifying
  long-running GA soak.
- **Published in stable `v2.4.0`, still Beta:** RFC 2136 DNS-01 has BIND/Pebble
  issuance, renewal and TXT-cleanup evidence, but public Let’s Encrypt staging
  issuance/renewal remains unverified and production qualification is open.
  GET pacing's 130/130 constrained-link matrix was run on an earlier feature
  head; pacing counts encoded bytes accepted by Jul's writer, not network
  emission or a physical link rate. POST response pacing is opt-in per route
  and shares the process-wide download budget. Flat upload pacing has 15/15
  loopback scenarios, including 2 GiB HTTP/1.1, HTTP/2 and HTTP/3 transfers;
  this evidence is limited to the lab. Named pools are scoped separately.
  Quotas and early admission remain limited to recorded local workload evidence; production/staging and live managed-edge
  qualification are open. WebSocket Extended CONNECT and native HTTP/3
  upstream support do not inherit HTTP protocol GA/soak evidence; native
  HTTP/2 upstream support remains deferred under #741. Explicit-loopback
  keyless startup applies only to synthesized serving/proxy commands with an
  explicit numeric loopback listener and verified-absent default key;
  configured serving, non-loopback serving and established-state recovery
  still require the protected key.
- **Published in stable `v2.5.0`, still Beta:** the
  [named pacing pools](download-pacing.md#named-hard-capped-pools-and-lending)
  enforce process-local budgets. The
  [browser-agent policies](agent-traffic.md) remain opt-in, with live
  deployment validation and signed vendor interoperability open. The
  [native package results](release.md#v250-release-verification) cover startup,
  upgrade and rollback on the twelve released packages.
- **Remaining operational boundaries:** Unix-domain upstreams support named
  plaintext HTTP/1.1 pools, not TLS, HTTP/2 or direct Unix `proxy_pass`.
  Resilience keeps client/Jul-owned cancellation neutral while backend
  transport/protocol faults and any status tokens opted into `circuit_on`
  affect the consecutive-failure circuit; application-status retries (`retry_on`)
  are default-off, closed over `http_500`/`http_502`/`http_503`/`http_504`/`http_429`,
  and never replay unsafe methods (`POST`/`PATCH`), WebSocket upgrades, or
  exchanges that already exposed downstream `1xx`/response bytes (#406). Scoped cache invalidation (#621)
  is local to one Jul instance, uses bounded selectors (no arbitrary regex or
  unauthenticated data-plane `PURGE`), and leaves already-admitted downstream
  readers to finish streaming while new requests miss and refetch. Selected hot
  reload does not remove structural restart requirements. See the feature guides
  below.

## Deliberate product boundaries

- **DNS-01 is Beta and supports RFC 2136/TSIG only.** Propagation is checked
  at the configured authoritative observers, not from the CA's resolver; CNAME
  traversal and provider APIs are not automatic. Public Let's Encrypt staging
  issuance and renewal remain unverified; both require an authorized disposable
  zone before DNS-01 can be considered production-qualified. DNS-01 manages
  ECDSA P-256 and RSA-2048 variants separately, doubling certificate orders and
  renewals for each identity. Jul-owned TXT records for submitted or uncertain
  challenges are retained while the CA might still validate them; an observed
  existing value remains under its external owner's control. See
  [TLS/ACME](tls-acme.md#dns-01-with-rfc-2136-and-tsig).

- **Download, POST-response and upload pacing are Beta and process-local.**
  Download pacing counts content-encoded bytes accepted by Jul's downstream
  writer, not bytes emitted on the network; neither response nor upload pacing
  shapes a shared physical link or guarantees a wire-rate ceiling. The 130/130
  constrained-link matrix for download pacing was run on an earlier #764
  feature head. The merged #772 upload qualification records 15/15 loopback
  scenarios, including 2 GiB HTTP/1.1, HTTP/2 and HTTP/3 transfers; these are
  lab results with deployment-specific qualification still open. The optional
  named hard-capped pools, reserved demand and lending shipped in v2.5.0.
  The scheduler remains process-local. See
  [download pacing](download-pacing.md) and [upload pacing](upload-pacing.md).

- **Browser-agent policies are opt-in Beta.** Web Bot Auth verifies configured
  signers. Unsigned traffic remains unknown absent separate heuristic
  evidence. The tested Muse and Instinct journeys were unsigned. Live
  rollout still requires validation against the intended deployment.
  See [browser-agent traffic](agent-traffic.md).

- **Application quotas and early admission remain Beta and process-local.**
  The recorded local workload evidence for #745/#746 is limited to its tested
  WSL setup. Production/staging, remote-network and production-upstream
  qualification remain open; no live managed-edge qualification is claimed.
  HTTP handler slots do not prove that downstream database or background work
  has stopped. See [rate limiting](ratelimit.md) and
  [traffic protection](traffic-protection.md).

- **Per-route HTTP metrics are opt-in and Beta.** Enabling
  `observability.metrics.route_label` requires restart because collector
  dimensions are process-owned. Only durable route IDs are shown as individual
  route charts; unidentified routes share `_unidentified`, and unmatched
  requests share `_unmatched`. Host labels use primary configured names, not
  arbitrary client Host values. Successful publication prunes retired
  host/route series; late completions fall back to bounded sentinels, and
  removed/reintroduced IDs may reset their counters. Lifetime node totals are
  independent of pruning. Console latency is an interval mean, not a per-route
  percentile; intervals without duration samples remain gaps, and counter
  resets establish a fresh sampling baseline. See
  [per-route HTTP metrics](observability.md#per-route-http-metrics).

- Single-node operation; no production fleet control plane.
- No Kubernetes Gateway API controller or service-mesh/xDS control plane.
- No distributed cache, rate limit, circuit state or global quota.
- No full NGINX/Envoy/Kong/Caddy/Traefik parity.
- No automatic migration cutover, one-dimensional compatibility percentage,
  unsafe traffic replay, phone-home or automatic support upload.
- No arbitrary expression language or embedded general-purpose scripting in
  core routing policy.

## Restart-bound or deferred behavior

Field-level lifecycle authority is the Go registry rendered in
[`generated/config-lifecycle.md`](generated/config-lifecycle.md). Structural or
unselected transitions may remain restart-required; the complete
`stage_restart` workflow is an acceptable final product design. Static
certificate/key rotation on a retained TLS listener hot-applies (#100);
access-log sinks and log format/host label hot-apply (#98, #91); the admin
token and selected cache scalars (policy, capacity) hot-apply (#95, #92); the
HTTP/3 Alt-Svc advertisement (mode and max-age) hot-applies per listener
without rebinding the QUIC socket (#161) — `http3.enabled` itself still
requires a restart, since it changes whether a UDP listener exists at all.

The two selected final runtime-dynamics gaps are now removed: #99 makes
`observability.tracing.sample_ratio` hot while the provider/exporter pipeline identity
fields remain restart-bound, and #94 makes `egress.enabled`/`egress.allow` hot through
generation-correct auth, Consul/Kubernetes, WASM and ACME/OCSP ownership. Old
handler work may drain on its captured generation, but newly admitted work cannot
reuse an older egress transport or discovery worker. The remaining restart-required
rows are deliberate structural/startup boundaries, not unfinished #94 work. See
[hot-reload strategy](hot-reload-strategy.md).

- **A same-path access-log rotation-policy change applies at the new
  generation's first record, and pruning waits for the next rotation.** All
  generations logging to one file share a single writer (#501, #502), so a
  reload that changes `rotate_max_mb`/`rotate_keep` never opens a competing
  writer. The new policy takes effect when the new generation writes its first
  access record; until then the old generation's records follow the old
  policy, and afterwards a draining old generation uses the new one. Lowering
  `rotate_keep` removes surplus backups at the next size-triggered rotation,
  not at reload. Different destinations are independent, and a path switch
  never prunes the old path.
- **A request that outlives its retired generation by more than 5 seconds
  loses its file/syslog access record.** Retirement waits for drain or
  `[global].shutdown_timeout`; sinks then stay reserved for at most 5 more
  seconds so teardown stays bounded. Later records, typically from long-lived
  WebSockets, are dropped and reported as `access log sink retired`; stdout and
  the Console access tail are unaffected.
- **A reload back to an access-log path can fail if that path's old writer
  cannot close in time.** Jul keeps one writer per path, so the candidate
  waits for the retiring writer's close (for example, a disk-stalled write) up
  to the reload deadline or 5 seconds. On expiry the reload is rejected and the
  current configuration keeps serving.

- **HTTP/3 Alt-Svc is a client-cached hint, not a live capability probe.**
  Once a client has seen `Alt-Svc: h3="..."; ma=<seconds>`, browsers may keep
  trying HTTP/3 for up to `ma` seconds on their own schedule; Jul cannot force
  an immediate re-check. A `alt_svc_max_age` reload takes effect on the next
  response but does not retroactively shorten a max-age a client already
  cached from a prior response. If the live QUIC accept loop fails at
  runtime, Jul clears the advertisement (`Alt-Svc: clear`) on the very next
  TCP/h2 response for that address and disables HTTP/3 for the rest of the
  process's life (no automatic reconnection/retry of the QUIC listener) — a
  client that already cached the old advertisement still tries HTTP/3 first
  and falls back to TCP on failure, per its own Alt-Svc retry policy. On a
  cold restart where `http3.enabled` is now `false` for a TLS address (a
  restart-required change, #102), a binary built with HTTP/3 support has no
  persisted memory of what the previous process generation advertised, so it
  always emits an explicit `clear` rather than silently omitting the header;
  a binary built without HTTP/3 support never emits an Alt-Svc header at all
  for that address, since no client of it could have a cached advertisement
  to invalidate. `alt_svc_max_age = 0` is indistinguishable from an omitted
  value at parse time (the field is a plain `int`, not `*int`) and is coerced
  to the `86400` default; `AltSvcClear` is the only supported mechanism for
  signaling HTTP/3 unavailability (#161).

## Historical corrections

The response-cache defects found by the combined audit were corrected by
#131/#132/#133 and recertified by #134; the cache retains GA. Closed-world
lifecycle authority (#89), structured configuration (#77–#82), trust, routing,
authority/generated-contract and NGINX assessment foundations are also complete
on `main`. Their dated audit records remain evidence, not current defect lists.

---

## Route matching ([configuration.md](configuration.md#request-predicates))

- **The Boolean model is deliberately small.** A list inside one field is an
  OR-set and everything else is ANDed. There is no negation, no grouping, no OR
  across fields, no expression language, no body or cookie matching, and no
  weighted, canary or mirrored routing. These are D12 exclusions, not oversights.
- **There is no automatic 405 and no `Allow` header.** A method mismatch makes a
  route non-matching, and a final no-match is the router's ordinary 404. `Allow`
  is a property of the resource, and a gateway route enumerating `["GET"]` says
  nothing about whether the upstream implements POST. Use the route-test surface
  for "the path matched but the method did not" diagnostics.
- **A predicate mismatch is never logged per request**, and no predicate value
  ever becomes a metric label. The route-test surface is the diagnostic.
- **Query predicates have no `regex` operator** in this tranche, and only the
  first 1024 query pairs of a request are parsed.
- **`cors.enabled` widening is reachable.** ADR 0018 §2 widens a `methods` predicate to
  accept that location's own CORS preflight when `[servers.locations.cors]` sets `enabled = true`
  (#146). The matcher implemented the rule and the policy-scope fingerprint reserved the bit before
  the block existed (#145); #146 is the one-line flip that reads the real field.
- **`prefix "/"` is consulted after the regex tier, not folded into the prefix
  tier.** ADR 0018 §6 specifies the fold on the stated grounds that a
  length-1 prefix "behaves exactly as the current `sr.fallback` does". It does
  not: the fallback was consulted *after* regex, so folding it in would let a
  `location /` shadow every regex route. The implementation keeps the catch-all
  in its own tier, and the record was amended to match; see the differential gate in
  [`internal/router/precedence_diff_test.go`](../internal/router/precedence_diff_test.go).

---

## HTTP/2 conformance

Jul is not advertised as fully h2spec-conformant. #539 remains the tracking
owner for the exact residual cases. Rechecked with Go 1.27.2, invalid h2c prefaces end
without a GOAWAY; duplicate SETTINGS are rejected before mutation; prohibited
connection headers and invalid `TE` get Go-generated `400` responses rather
than protocol stream errors, before Jul's handler/backend runs. The latter
two are tracked upstream in [golang/go#26321](https://github.com/golang/go/issues/26321).
The oversized-HEADERS h2spec case assumes a smaller frame limit than Go
advertises; frames actually exceeding the advertised limit are rejected.
Configured header bounds remain enforced, including compressed oversized
header-list rejection. No protocol fork or simulated handler-level frame error
is used. Recheck Go upgrades and remove exact stale allow-list entries; see
[conformance evidence](security-testing.md#protocol-conformance-lane).

## Response headers and CORS ([configuration.md](configuration.md#response-headers-and-cors))

- **The Boolean/ordering model is deliberately small.** `[[servers.locations.response_headers]]`
  is an ordered add/set/remove list; there is no conditional logic, no expression language and no
  response-body rewriting.
- **`Vary` cannot be operated on a cached location at all**, and `add` is the only permitted
  operation elsewhere, as a directive to *downstream* caches only — Jul's own cache is never
  affected by it. See [cache.md](cache.md) for the invariant this rests on.
- **CORS is not authorization.** A disallowed origin is still routed, authenticated, rate-limited
  and served exactly as it would be without a `[cors]` block; it simply receives no
  `Access-Control-*` grant. Do not build access control on it.
- **No private-network-access CORS, no origin patterns or wildcard subdomains, and
  `Access-Control-Request-Headers` is never reflected back** — these are deliberate D12 exclusions,
  not a future promotion.
- **The count/length bounds on `allowed_methods`, `allowed_headers` and `exposed_headers` are a
  conservative, documented judgment call** (`internal/config/validate_cors.go`), not a number ADR
  0018 itself fixes: the record only requires that an unbounded-length entry not count as a bound.
  Raising any of them later is additive.
- **The NGINX importer translates `add_header NAME VALUE always;` and static `Access-Control-*`
  CORS blocks, nothing more.** Without the `always` flag, or with a value referencing an nginx
  variable, `add_header` is still reported for manual porting — translating either would silently
  widen where the header applies or misrepresent a reflected value as a literal. `limit_except` is
  translated only for its one idiomatic shape (`METHODS { deny all; }` / `{ return 403; }`); any
  other body is reported. A CORS block gated by `if` or referencing a variable (the common,
  insecure `Access-Control-Allow-Origin: $http_origin` idiom) is never inferred. See
  [nginx-importer.md](nginx-importer.md#location-block) for the exact boundary.
- **Typed-patch/Console editing of `response_headers` and `cors` has landed (#147).** The admin API
  now offers `location_set_predicates`, `location_response_headers_set`/`_clear`, and
  `location_cors_set`/`_clear`, with matching guided Console drawers. Existing header/query
  predicate values and response-header operation values are not read back from the admin API (they
  may be operator-sensitive, the same reasoning that already kept the response-header boolean
  value-free) — editing an existing set opens the form blank and replaces it wholesale; the drawer
  says so explicitly. Real-server E2E covers method/header/query selection, response-header
  ordering, CORS actual/preflight requests, an invalid-candidate rejection, and a live-traffic edit
  followed by rollback — but not the CORS-plus-cache-variant or CORS-plus-error/auth/WAF
  combinations, which stay proven at the Go integration-test level (enabling the E2E fixture's
  global cache would risk destabilizing every other test sharing that server process). Full
  H1/H2/H3-explicit E2E (the acceptance criterion asks for protocol-independent behavior to be
  "consistent where applicable") has not been separately exercised per protocol.

---

## Configuration reload ([reload-semantics.md](reload-semantics.md))

- **Some fields cannot be hot-reloaded.** The authoritative classification is
  [`internal/lifecycle/registry.go`](../internal/lifecycle/registry.go) and
  the machine-readable copy in [config-lifecycle.yaml](config-lifecycle.yaml).
  Restart-required fields are rejected by the admin apply path and by
  SIGHUP/file-watch reloads; the new value is saved but takes effect only after
  a process restart. New-listener-only fields (e.g. a different listen address)
  apply to brand-new listeners on reload, but changing them on an already-bound
  listener requires restart.
- **Reload is Publish-then-Activate.** New listeners are bound during staging
  but do not accept traffic until after the new handler generation is
  published, so clients never see requests routed by a listener before the
  handlers that should serve them are live. The transaction is implemented in
  the `ReloadPlan` value in [`internal/server/reload_plan.go`](../internal/server/reload_plan.go).
- **In-flight requests stay on their generation's pool snapshot.** When an
  upstream pool changes, active requests that started on the previous
  generation continue to use the old backend set until they drain; new
  requests use the updated pool. This prevents a request from observing
  backends that were added or removed after it began.
- **Restart-required changes on saved-but-not-yet-active config are surfaced
  by the Console.** `PendingRestartCheck` compares the startup-bound
  effective values (including digests of file-backed secrets) against the
  current on-disk config, so operators see a banner when a saved change needs
  a restart.

---

## Client address derivation ([configuration.md](configuration.md#client-address-and-trusted-proxies))

- **The admin listener keeps peer-only identity, by design.** Admin rate
  limiting, SSE connection caps and audit `SourceIP` always describe the direct
  transport peer. Making the highest-privilege surface's attribution depend on
  an operator-editable CIDR list would be a downgrade, so `client_address` does
  not apply there.
- **`[[stream]]` L4 proxying derives identity separately from HTTP.** A stream
  listener's Boundary A is always the socket peer; an inbound PROXY-protocol
  header is an assertion (Boundary B) and is believed only from a declared
  `trusted_proxies` entry, with a connection from outside that set refused
  rather than degraded. The result never feeds the HTTP canonical identity, and
  a chain there is a single hop, so `max_hops` and header precedence do not
  apply. See [ADR 0016 §6b](adr/0016-inbound-identity-and-backend-peer-trust.md).
- **The policy is per listen address, not per virtual host.** Every
  `[[servers]]` block sharing a `listen` must declare the same effective policy.
  This is deliberate: identity is derived before the `Host` header is read, so a
  per-vhost policy could be selected by the attacker.
- **No `X-Real-IP` and no CIDR shorthands.**
  A single-address header cannot be evaluated against a trust boundary, and
  shorthands such as `private` or `rfc1918` encourage over-broad trust. (Inbound
  PROXY protocol on HTTP listeners *is* supported: `proxy_protocol = "in"`; see
  [configuration.md](configuration.md#proxy-protocol-on-an-http-listener).)
- **No chain projection.** The identity carries the canonical client, the direct
  peer, and bounded source/result enums — not the full asserted chain.
- **Outbound forwarding is deliberately lossy.** Jul emits
  `X-Forwarded-For: <canonical client>, <direct peer>`, so intermediate trusted
  proxies are dropped: `client, P1` received from `P2` is forwarded as
  `client, P2`. Jul is the last hop before the backend, and replaying a
  third-party chain into a channel the backend authenticates would be worse than
  losing it. Restoring full fidelity later is additive.
- **The access log has no `remote` field.** It is replaced by `client_ip` and a
  conditional `peer_ip`. Log consumers that parsed `remote` must be updated;
  there is no compatibility alias, because keeping one would have shipped a
  permanently ambiguous field.

---

## Backend TLS trust ([upstreams.md](upstreams.md#backend_tls))

- **Health probes use the *pool's* policy, not a route's.** A route-level
  `backend_tls` override governs that route's traffic only; a pool may serve
  several routes with different overrides, so no single one could govern its
  probe. Put the trust roots a probe needs on the upstream.
- **A policy change rebuilds the pool.** Making the resolved policy part of the
  pool's identity is what lets the probe client adopt it, but it also means the
  pool's balancer and health state restart — the same behaviour a health-check
  settings change has always had. Adding or removing a backend applies on the
  reload; editing the policy of one that survives it rebuilds the pool.
- **No named, reusable TLS profiles.** Two pools that share a trust bundle
  repeat the block. Every consumer takes the resolved policy type, so named
  profiles remain an additive change to resolution rather than a transport
  rewrite; the promotion triggers are recorded in ADR 0016.
- **`insecure_skip_verify` disables verification, not encryption.** It exists as
  an emergency path: `jul lint` fails on it, the server warns once per backend
  at startup, and it cannot be combined with `peer_identities` or a non-system
  `ca_mode`.

---

## Authentication ([auth.md](auth.md))

- **One credential method per location.** Basic, JWT, forward-auth, or CIDR —
  not combined. Use multiple layers (mTLS + JWT) at different paths if you need
  defence-in-depth.
- **No application-route OAuth2 / OIDC flows.** No opaque-token introspection, no application cookie sessions,
  no refresh tokens. JWT bearer with JWKS validation is the supported pattern.
- **Application authorization remains upstream-owned.** Route authentication forwards validated identity/claims but does not implement arbitrary application scopes. The admin control plane separately ships opt-in local named-principal RBAC; separate [admin Console OIDC](admin-oidc.md) is a Beta addition. It does not implement application audiences. SAML/SCIM are unavailable.
- **One issuer/audience per location.** Multi-issuer validation is not supported.
- **Forward-auth is a GET probe.** It mirrors the Traefik / NGINX `auth_request`
  pattern — not a full OAuth2 exchange.

---

## Response cache ([cache.md](cache.md))

- **Scoped purge is local and bounded.** On current `main`, #621 supports
  exact URL, segment-bounded prefix, anchored glob, trusted origin tag and host
  selectors through preview/confirmation in the API, CLI and Console.
  Published v2.2.0 does not contain these additions. There is no arbitrary
  regex or unauthenticated data-plane `PURGE`, and admitted readers may finish.
  See [scoped cache invalidation](cache.md#scoped-cache-invalidation-and-origin-grouping-tags).
- **Range-aware caching is opt-in, complete-object only, and single-range.**
  By default (`[cache].range_enabled = false`), every request carrying `Range`
  or `If-Range` bypasses the cache and reaches the origin (`X-Cache: BYPASS`,
  decision D05), and no `206` is ever stored. When `[cache].range_enabled = true`
  (#442 Option A, [ADR 0024](adr/0024-range-aware-cache-option-a.md)), single
  byte-range `GET` requests (`206`/`416`) are served from complete cached
  representations (with strong `If-Range` comparison and `[cache].max_ranges`
  bounds) and cold range misses coordinate a complete-object fill; `206`
  fragments are never stored, and multi-range requests (`multipart/byteranges`)
  bypass to the origin.
- **`Surrogate-Control` is not cache policy.** Jul neither aliases it to
  `CDN-Cache-Control` nor translates it to generic `Cache-Control`; normal
  forwarding and sanitation still apply. RFC 9213 support is limited to
  `CDN-Cache-Control`, with no custom Jul targeted field. See the
  [targeted policy contract](cache.md#targeted-cdn-cache-control).
- **Origin cache policy can differ after NGINX migration.** Jul consumes valid
  `CDN-Cache-Control`; standard NGINX proxy caching does not. Conversely Jul
  does not consume `X-Accel-Expires`. Review origin headers before cutover; see
  [migration guidance](nginx-importer.md#origin-cache-policy-differences).
- **`Set-Cookie` responses are never stored**, whatever their `Cache-Control`
  says. An origin cannot currently opt a cookie-bearing response into shared
  caching.
- **A response generated for a request carrying `Authorization` is stored only
  with `public` or `s-maxage`.** RFC 9111 §3.5 also lists `must-revalidate` as a
  *reuse* permission, which Jul honors — but not as permission to publish an
  authenticated response into a cache anonymous clients read.
- **Cookie-based sessions are not protected by the authenticated-reuse rule
  unless route cookie bypass is configured.** RFC 9111 §3.5 is defined in terms
  of `Authorization`; a `Cookie` header is not an automatic shared-cache
  authentication signal. Although Jul rejects `Vary: Cookie`,
  `Vary: Authorization`, and proxy/CGI transformed-header `Vary` responses from
  shared caching (#672) and supports opt-in per-route cookie bypass
  (`[servers.locations.cache_policy]` `bypass_cookies` and
  `bypass_any_cookie = true`, #623), cookies alone do not establish application
  safety: an origin serving user-specific content must still set `private` or
  `no-store`.
- **A `304` that changes `Vary` discards the representation** and the request
  re-fetches, rather than rekeying it in place. Discarding is the outcome that
  cannot leave a wrongly-keyed entry reachable.
- **A `Vary` pointer entry written before the variant-membership record fails
  closed.** After upgrading, the first request for each previously cached `Vary`
  URL is a miss. Nothing is lost and nothing stale is served.
- **Variant membership is capped at 64 per base resource.** Past the cap the
  oldest variant is deleted, so a resource with more than 64 live variants will
  churn.
- **Mandatory validation buffers or streams the origin's answer to temporary
  storage** before deciding whether to serve the stored body (`304`) or the
  replacement representation (`200`). An answer larger than `max_entry_size`, or
  one that turns out to be an event stream, costs one extra origin request and
  is then streamed normally.
- **Objects larger than `max_entry_size` are never cached, in either tier.**
  `[cache].max_entry_size` defaults to `memory_max_size` when unset, and may be
  configured up to `disk_max_size` when `disk_path` is enabled so objects
  between `memory_max_size` and `max_entry_size` stream directly to and from the
  disk tier without body-sized heap allocation (#525 Part 2, [ADR 0023](adr/0023-large-object-disk-streamed-cache.md)).
  Responses exceeding `max_entry_size` are streamed uncaptured and counted in
  `jul_cache_capture_skipped_total{reason="oversize"}`. In-flight memory
  captures share a budget equal to `memory_max_size` and in-flight temporary
  disk captures share a budget equal to `disk_max_size`; a miss that would
  exceed its tier's capture budget is streamed uncaptured and counted as
  `reason="budget"` (#505, #525 Part 2). Cold-miss fill coalescing
  (`[cache].lock = true`, #525 Part 1) is process-local and opt-in; a waiter
  whose `lock_timeout` expires falls through to an uncached origin fetch so it
  never competes with the active fill leader.
- **Disk tier is best-effort.** A disk-write failure does not error the request;
  the entry serves from memory or the upstream.
- **No distributed / shared cache.** Cache state is local to the single Jul.IA
  process. Multi-node setups each maintain independent cache pools.
- **Backend-cutover invalidation is opt-in.** By default (`reload_policy = "retain"`),
  path-only routes retain compatible cached entries across reload/restart;
  route-policy tightening is enforced on reuse and publication, and removal/cache
  disable advances route ownership.
  Unchanged predicate routes also remain warm: a separate keyed matcher proof
  under the existing durable version context establishes compatibility. Changed
  matching, incomparable key contexts or unverifiable old state cause affected
  scopes to become cold. Anonymous same-path slot edits can lose reuse; explicit
  route IDs preserve identity through reordering. Epoch-history compaction can
  make other scoped routes cold. Select `reload_policy = "invalidate"` globally
  or per route, or a `cache_cutover` override of `invalidate` for one live managed
  change, to retire the affected route/backend scope at configuration Publish and fence
  late old-generation fills while keeping unrelated routes warm (#624).
  Already-admitted readers may finish; cutover does not revoke streams. Use an
  explicit scoped purge for application content changes without a configuration
  identity change. Route-epoch write failure disables and retires disk caching
  until a later successful route
  commit. If all durable invalidation/cleanup operations fail, restore disk
  health and clear affected files before restart. See [cache.md](cache.md).
- **A background refresh or a synchronous validation delays retirement of its
  generation.** While either runs, the handler generation that started it keeps
  its gRPC connections, plugin runtimes and static roots open. The delay is
  bounded: the work is cancelled and the resources closed after `[global]
  shutdown_timeout`.
- **Background refresh requires the server's generation-lease seam.** The
  production wiring always installs it. A cache embedded without that seam serves
  stale responses normally but starts no background refresh — unowned work would
  have no resource holder and no shutdown owner. The decision is counted as
  `no_lease` on `jul_cache_revalidations_total`. Mandatory validation without the
  seam degrades to a complete origin fetch; it never degrades to serving an
  unvalidated entry.
- **Server-Sent Events are never cached.** A `text/event-stream` response is
  streamed to the client but never stored, because an event stream has no end
  and capturing it would only grow a buffer that is discarded. Ordinary chunked
  responses, which the reverse proxy also flushes on every write, are still
  cached normally.
- **A cached route cannot hijack on HTTP/2 or HTTP/3.** That is a protocol fact,
  not a cache limitation: there is no connection to take over. The response
  writer reports it honestly by not implementing `http.Hijacker`, and
  `http.ResponseController.Hijack` returns `http.ErrNotSupported`. WebSocket
  upgrades therefore use HTTP/1.1, as they do without the cache.

---

## Compression ([compression.md](compression.md))

- **Response body only.** Request body decompression is not implemented.
- **BREACH / CRIME advisory.** Do not compress responses that contain
  authenticated secrets (e.g. CSRF tokens) alongside attacker-controlled
  reflected input. See the threat note in [compression.md](compression.md).

---

## Long-lived connections

The [reload/shutdown matrix](reload-semantics.md#long-lived-connection-matrix)
records the observable HTTP/1, HTTP/2, WebSocket, SSE, native/transcoded gRPC
and L4 behavior, with named tests for every applicable boundary. In particular,
an unrelated reload does not cancel in-flight HTTP request contexts or close
owned H1 upgraded WebSockets. When an entry's effective access inputs narrow
(or change with `uncertain` direction without an eligible `keep_open_entries`
exception) at `Publish` (#642, #563, #562), Jul retires that entry's open
HTTP/1.1, HTTP/2 and HTTP/3 streams and owned H1 upgraded sessions within a
fixed **`2s` hard upper bound** (`1s` maximum graceful close window + `1s`
forced cutoff) without closing shared HTTP/2 or HTTP/3 connections carrying
other entries' streams. On server shutdown or listener removal (#562), Jul
initiates RFC 6455 Close `1001 Going Away` (`1008 Policy Violation` on
narrowing) on owned H1 WebSockets and closes non-WebSocket opaque `101`
upgrades within the bounded drain window.

Client-auth/CA/CRL/SAN/mode changes apply both to new full and resumed TLS/QUIC
handshakes (#486) and, per request, to already-open HTTP/1.1, HTTP/2 and HTTP/3
connections (#642, #563): every request on a TLS listener re-evaluates `r.TLS`
against the listener's current published `clientAuthBundle` (mode, CA pool,
CRLs and SAN allow-list) and the location's current `require_client_cert`
before location checks and action run, denying invalidated certificates with
`403 Forbidden` on that stream without closing shared connections. There is no
periodic maximum connection age and no general or targeted session-termination
API.
The Console **Status** view shows graceful/forced totals since process start;
see [retirement observability](observability.md#handler-generation-retirement).
HTTP `send_timeout` bounds stalled output, not quiet
time between events or total stream lifetime, and does not apply after hijack.
HTTP/2 retains the documented per-operation rather than intra-write progress
bound. L4 sessions have their separate shutdown owner and timeout policy.

---

## gRPC ↔ JSON transcoding ([grpc-transcoding.md](grpc-transcoding.md))

- **No `response_body` field selection.** The full reply proto message is
  rendered; mapping a single field to the HTTP body is not implemented.
- **Maps not settable from path/query parameters.** Map fields can only be
  populated from the JSON request body.
- **No field masks.** `google.protobuf.FieldMask` is not applied on
  transcoded responses.
- **Server reflection requires a live upstream.** When `use_reflection = true`,
  the descriptor is fetched from the upstream at startup; a down upstream
  prevents the location from initialising.
- **RPCs may be cut at the retired-connection grace boundary.**
  Dynamic upstream churn retires removed backend connections for 30 seconds so
  in-flight RPCs can drain. RPCs that outlast that grace period may be
  interrupted when the retired connection is closed; this primarily affects
  long-lived streams and unusually long unary calls. Clients should be prepared
  to reconnect.

---

## Native gRPC passthrough ([grpc-proxy.md](grpc-proxy.md))

- **gRPC settings require a restart.** Like TLS, the h2c flag is set at bind
  time; changing `h2c = true` or `grpc = true` on a running server requires a
  restart.
- **No gRPC-Web support.** Clients using the `grpc-web` framing protocol need a
  separate transcoder; Jul.IA passes native gRPC (HTTP/2 + proto framing) only.

---

## HTTP/3 over QUIC ([http3.md](http3.md))

- **HTTP/3 has temporary conformance exceptions.** The current case list
  and tested dependency versions are in the
  [protocol conformance evidence](security-testing.md#protocol-conformance-lane).
  [#569](https://github.com/victornife/jul/issues/569) tracks the upstream
  dispositions and removal criteria. A dependency or tool change, or a
  recovered case, triggers exception review. The suite measures conformance
  against its recorded test cases.
- **Native HTTP/2 WebSocket upstreams are not supported yet.** HTTP/2 and
  HTTP/3 clients can use Extended CONNECT through Jul to an HTTP/1.1 backend;
  an opt-in native HTTP/3 backend is also available through the per-upstream
  `websocket_upstream_protocol` selector. HTTP/1.1 remains the default. Go's
  HTTP/2 Extended CONNECT advertisement is off by default; set
  `GODEBUG=http2xconnect=1` before startup to enable it. The process-wide
  switch affects data-plane HTTP/2 listeners and requires a restart to change.
  The Status → Protocols panel reports the active state and prerequisite.
  HTTP/3 advertisement is independent and requires an `-tags http3` build.
  Native HTTP/2 backend support remains tracked in
  [#741](https://github.com/victornife/jul/issues/741). Client fallback to
  HTTP/1.1 is not guaranteed.
- **HTTP/3 enablement requires a restart.** The QUIC listener is built at bind
  time, so `servers.*.http3.enabled` remains restart-bound. The Alt-Svc
  advertisement max-age is hot-reloadable and does not rebind the listener.
- **QUIC path MTU discovery.** Some networks drop oversized UDP packets; QUIC
  PMTUD mitigates this, but a few firewall configurations may block or
  rate-limit QUIC traffic, causing clients to fall back to TCP.
- **`read_header_timeout` does not apply to HTTP/3.** quic-go exposes no
  per-stream header deadline. `max_header_bytes`, `idle_timeout` and
  `[rate_limit].max_conns` do apply (see
  [http3.md](http3.md#listener-limits-on-http3)).
- **Downstream `send_timeout` has protocol-dependent progress semantics.**
  HTTP/1.1 tracks partial connection-write progress, including headers and
  server-owned final chunks/trailers. TLS HTTP/2, h2c and HTTP/3 retain
  per-stream operation bounds: one large write may time out despite partial
  progress inside it. This is not a cross-protocol byte-rate or response-lifetime
  guarantee, and defaults off. Quiet application gaps do not
  trigger it; handler computation, upstream stalls and hijacked WebSocket
  frames require their own existing controls. An enabled absolute
  `write_timeout` still limits long responses. See
  [downstream write inactivity](core-http.md#downstream-write-inactivity).

---

## Rate limiting ([ratelimit.md](ratelimit.md))

- **Local only.** Rate-limit state is per-process. A fleet of Jul.IA nodes
  each enforce their own bucket independently — there is no distributed token
  bucket.
- **Trusted-proxy scope is security-sensitive.** IP-keyed limiting uses the
  canonical client address derived by `[servers.client_address]`; without that
  policy it is the direct transport peer. An over-broad `trusted_proxies` range
  lets every covered peer assert the rate-limit identity, so keep it narrow.
- **In-memory only.** Rate-limit state is lost on restart; token buckets reset.

---

## L4 stream proxy ([stream.md](stream.md))

- **No application-layer inspection.** TCP/UDP relay is byte-for-byte; Jul.IA
  cannot read HTTP headers, terminate TLS (only SNI passthrough), or parse
  wire protocols.
- **SNI inspection is deliberately bounded.** Jul peeks at most a 16 KiB
  ClientHello across at most 64 handshake records. A hello without SNI, above
  either cap or structurally malformed falls back to the default route; the
  original TLS bytes remain untouched for passthrough.
- **UDP sessions are memory-backed.** Spoofed source addresses can fill the
  session table up to the configured cap; monitor `jul_stream_active_conns{proto="udp"}`.
- **UDP backend selection is session-scoped, not per-datagram.** Each new
  client address dials the route's `upstream.Pool` through the same balancer
  used by TCP/HTTP (round-robin, weighted, etc.), so different clients are
  distributed across every configured backend. A single session's datagrams
  stay pinned to the backend chosen at session creation for the life of that
  session — there is no per-datagram re-balancing, and Jul.IA is not a
  QUIC-Connection-ID-aware load balancer: generic UDP relay does not imply
  connection-migration-aware routing for QUIC or any other UDP-based
  protocol (e.g. MQTT-over-UDP bridges, custom telemetry). MQTT over TCP is
  ordinary TCP stream relay, MQTT over TLS can use SNI-based passthrough
  routing, and MQTT over an HTTP/1.1 WebSocket upgrade uses Jul's existing
  H1 WebSocket support; none of these paths parse MQTT topics, QoS or
  ClientID, and Jul.IA does not provide MQTT-aware health checks or routing.

---

## Service discovery ([service-discovery.md](service-discovery.md))

- **Keep-last-good preserves stale backends indefinitely.** A permanently down
  provider leaves the pool with the last-known backend set. Pair with active
  health checks to eject unreachable backends; monitor
  `jul_discovery_errors_total`.
- **DNS TTL is not respected.** Jul.IA polls on a fixed `refresh` interval
  regardless of TTL; fast DNS changes propagate only when the poll fires.
- **Kubernetes discovery depends on API read access.** In-cluster service
  accounts normally need the `list` verb on EndpointSlices in the target
  namespace. A 403 fails that refresh, increments
  `jul_discovery_errors_total`, and retains the last-good backend set; on a
  first failed resolution there is no previously discovered backend to keep.
  Check the discovery error log and RBAC when the pool remains empty.
- **Kubernetes scale-to-zero is opt-in.** Enable
  [authoritative empty membership](service-discovery.md#authoritative-empty-membership)
  for IPv4/IPv6 EndpointSlice lists to withdraw all members on a successful
  zero-ready snapshot. Failed or ambiguous results do not authorize a
  withdrawal. Other providers still keep the installed set on empty answers.
- **Named dynamic HTTP fallback is not general failover.** Only DNS A/AAAA
  and Kubernetes HTTP primaries can use it, with one exclusive static pool.
  Ordinary primary saturation and retries do not cross the boundary. See
  [dynamic HTTP fallback](upstreams.md#dynamic-http-fallback) for trust and
  protocol limits.

---

## WAF ([waf.md](waf.md))

- **Body inspection adds latency and memory.** Coraza buffers the full request
  (and optionally response) body to inspect it. Large uploads or responses
  consume proportional memory. Tune `request_body_limit` and
  `response_body_check` for your workload.
- **Detect mode does not enforce rule findings.** Security-rule findings are
  logged/metrics-only. This does not bypass Jul's inspection safety checks:
  surfaced request-body processing errors can still fail closed before
  upstream dispatch, including when the diagnostic rule was removed.
- **CRS rule updates require a rebuild.** The OWASP Core Rule Set is embedded
  in the binary; updating it requires rebuilding with the `waf` tag.
- **SecLang parser errors fail closed at startup.** A malformed directive file
  prevents the WAF engine from building, and the server refuses to start so the
  misconfigured location cannot be exposed without protection.
- **Argument-limit guard is CRS-only.** With `crs_enabled = true`, a request
  whose arguments reach `SecArgumentsLimit` (default 1000 per collection) is
  rejected with `413` by generated rule `900001`; legitimate requests with more
  arguments need a raised `SecArgumentsLimit`. Without CRS, Jul adds no guard,
  and removing `900001` restores partial inspection (#697).
- **Response inspection covers text types only.** `response_body_check = true`
  inspects `text/plain`, `text/html` and `text/xml` responses up to the engine's
  512 KiB response limit (then partial); other types, including JSON, need an
  explicit `SecResponseBodyMimeType`. The effective policy reports compiled
  settings, not per-transaction `ctl:` changes (#698).
- **Inspection protection is not a whole-process bound.** The governor accounts
  supported WAF and plugin request/response work; WAF state is estimated, not
  measured heap. The guest capacity limit covers Jul-managed page-rounded
  instance reservations only. Stock Wazero may retain engine references
  asynchronously beyond Jul teardown, with no proven reclamation-time bound.
  The WAF body guard rejects public request-body processing failures it detects
  before dispatch, but cannot distinguish disk I/O, storage exhaustion and
  malformed input or detect hidden/late failures. Jul does not enforce exact
  aggregate temporary-file quotas or own crash-safe Coraza file cleanup.
  An error surfaced only after origin dispatch cannot undo that dispatch;
  rejecting a surfaced error is not proof that other storage failures are
  surfaced. External storage containment needs both byte and inode/file bounds;
  a memory-backed temporary filesystem also consumes the deployment's memory.
  WAF work can continue after client disconnect and remains charged while it
  runs; phase-5 logging may run without a slot. See
  [ADR 0032](adr/0032-aggregate-inspection-resource-governor.md) and
  [waf.md](waf.md#sizing-and-concurrency).

---

## WASM plugins ([plugins.md](plugins.md))

- **Bounded response phase only (`jul-abi/v2`).** v1 is request-phase only. v2
  adds a response hook that sees status and headers, and a bounded buffered
  body (up to `max_response_body`) when the response is eligible; there are no
  streaming, SSE, WebSocket-frame or gRPC-message hooks (tracked in #444). A
  body subscription delays delivery until the response completes. See
  [abi.md](abi.md).
- **No shared state across plugin names.** Each plugin name has its own wazero
  runtime and KV namespace; two plugins cannot share memory or KV keys even if
  they load the same `.wasm` file.
- **No streaming bodies.** The host buffers the full request body before passing
  it to the guest; very large bodies increase per-request memory pressure.
- **Plugin concurrency is capped per plugin.** At most `max_instances` module
  instances (default 64) exist per plugin; a call that finds them all busy
  waits one `timeout`, then its request fails with `503` and `Retry-After: 1`
  (#506). Live instances are limited to `max_instances × memory_limit` per
  plugin name and generation; closed instances can still have retained memory.
  In this source, request-side host buffers (prepared bodies, `fetch`
  copies, request state, generated and replacement bodies) are charged to the
  process-wide inspection budget and refused with `503` when it is exhausted;
  response-subscription buffers are also charged (#700 I4). A finite 1 GiB
  process-wide logical instance reservation is enforced by default; it does
  not bound asynchronous engine-retained memory, and observe is not a limit.
- **Guest recycling is workload-dependent.** Go guests can fail allocation
  within their linear-memory ceiling before the default 1000-call recycle
  interval. The assessment guest reproduces this on both main and #721;
  earlier recycling is a tested mitigation for that fixture, with additional
  instantiation cost. See [guest allocation failures](plugins.md#guest-allocation-failures-and-recycling).
  Successful managed cleanup restores logical admission; a failed runtime
  close retains capacity until restart and can exhaust the byte ceiling even
  below the 64-ticket safety threshold. See the [recovery table](plugins.md#guest-admission-recovery-and-restart).
- **WASM binary must be pre-compiled.** Modules are compiled when a
  configuration is activated, not on first use, and a malformed WASM binary
  prevents that configuration from starting. Depending on platform and sandbox,
  wazero either compiles modules ahead of time to native code or interprets
  them; under systemd `MemoryDenyWriteExecute=yes` (the shipped units) plugins
  run in the slower interpreter. The active engine is reported (see
  [plugins.md](plugins.md#wasm-engine)).
- **Fetch capability requires allow-list.** Plugins with `fetch = true` can only
  call hosts in `allowed_hosts`; unconstrained outbound fetch is not available.

---

## Egress allow-list ([egress.md](egress.md))

- **Hot policy applies by consumer generation.** Changes to `egress.enabled`
  and `egress.allow` are prepared and published on hot reload. Newly selected
  auth, plugin, discovery, ACME and OCSP clients use the published policy;
  in-flight work in a retired generation may finish under its prior policy.
  See [egress reload](egress.md#reload-behaviour).
- **Auxiliary fetches only.** It guards the server's own config-driven fetches
  (JWKS, forward-auth, discovery, ACME/OCSP, plugin `fetch`). The **data-plane
  reverse proxy** — upstream proxying and active health checks — is out of scope.
- **DNS/DNS-SRV discovery is not guarded.** Those use the system resolver rather
  than an HTTP client.
- **Trust-by-name.** A host listed by name is resolved normally; DNS rebinding of
  an explicitly name-trusted host is out of scope — use CIDR entries for IP-level
  enforcement.
- **Port is not part of a host rule.** A name-allowed host is reachable on any
  port.

---

## NGINX importer ([nginx-importer.md](nginx-importer.md))

- **Include traversal is explicit and root-confined.** The default import reads
  one file. `--follow-includes --root <dir>` resolves explicit files and globs
  under bounded depth/file/byte limits, rejects cycles and lexical/symlink
  escape, and never offers an unrestricted host-root mode. Estates that include
  files outside one safe root must first be staged into a bounded tree.
- **`mail`, Lua, and dynamic variable-driven behavior are not translated.**
  They produce blocking assessment evidence and require manual design; Jul does
  not manufacture a candidate that pretends the behavior was preserved.
- **`stream` translates only a bounded subset (#426).** Direct/named-upstream
  TCP and UDP targets, `proxy_timeout`/`proxy_connect_timeout`, outbound
  PROXY protocol, and `server_name`+`ssl_preread` bounded SNI routing are
  translated. Stream TLS termination, inbound stream PROXY protocol (nginx's
  stream module has no trusted-source directive Jul's required
  `trusted_proxies` could come from), `udp` combined with `proxy_protocol`,
  arbitrary `map`/variable routing, and unrecognized listen options remain
  explicit blocking findings — this is not stream-module parity. See the
  [`stream` block table](nginx-importer.md#stream-block).
- **Many directives are mapped only in bounded forms.** For example, static
  `add_header ... always`, narrow `limit_except`, canonical real-IP policies,
  and static proxy targets are supported or explicitly approximate; unsupported
  auth, ACL, body/rate/cache, logging, resolver, and module forms remain
  blocking.
- **Corpus evidence is selected-dimension evidence, not universal parity.** The
  machine-checked [migration corpus](nginx-migration-corpus.md) records covered
  categories, exact fixture results, and deferred protocol/stateful dimensions.
  Translation remains a best-effort aid, not a 1:1 converter or cutover
  certificate.

---

## Admin console — single shared token by default

- **Single shared token by default; RBAC is opt-in.** The **default** admin
  model is a single shared bearer token that grants full access with no per-user
  attribution. Named-principal RBAC — roles, scoped revocable tokens,
  least-privilege enforcement, and per-principal audit attribution — is now
  available as an **opt-in `[admin.rbac]` layer** (HP-02 / ADR 0010); enable it
  for multi-user workflows. [External Console OIDC](admin-oidc.md) is separately Beta: one provider, in-memory sessions lost on restart, local-only logout and bounded role mappings. Provider account revocation does not immediately revoke Jul sessions, and already established streams are not drained. Local recovery credentials remain required. See [docs/specs/console-rbac.md](specs/console-rbac.md) and the migration
  steps in [docs/console.md](console.md).
- **Admin listener TLS has no ACME.** `[admin.tls]` (#336) terminates the
  listener with an operator-supplied certificate, with hot content rotation
  reusing #100's seam, and optional client-certificate authentication
  (`[admin.tls.client_auth]`) composing with the bearer/RBAC layer. Automatic
  certificate management is a later, separate tranche of this issue.

---

## Single-node only

- **No fleet management.** Jul.IA operates as a single-node server. Multi-node
  config sync, staged rollout, and a fleet control plane are demand-gated
  roadmap items (Year 3). See [docs/roadmap/README.md](roadmap/README.md).
- **No distributed rate limiting or cache.** Rate-limit buckets and response
  cache are per-process. A multi-node setup requires an external shared store
  (demand-gated Year 3).

---

## Deployment packaging ([deployment.md](deployment.md))

Beta (`DEPLOY-PKG` in [status.md](status.md)): the unit, service and image
layouts are not yet a semver contract, and no packaging-specific soak has run.

- **No published container image** (#446). Build it from the repository
  `Dockerfile`; the documented image names are local tags.
- **The image is distroless: no shell and no curl.** Its `HEALTHCHECK` runs
  `jul healthcheck` against the loopback admin listener, so a mounted config
  must keep `[admin]` enabled or override the healthcheck; with admin TLS the
  baked probe must be overridden.
- **`jul-readonly.service` refuses Console apply** by design (`/etc/jul` is
  read-only to the service). Configuration changes go through the provisioning
  process and a reload or restart.
- **The Windows installer only adds grants.** It does not remove inherited or
  pre-existing access on an existing directory; review ACLs before storing
  secrets there, or create the root with `new-secure-data-dir.ps1`.

---

## See also

- [docs/status.md](status.md) — full GA criteria matrix with per-feature
  evidence
- [docs/compatibility.md](compatibility.md) — versioning and stability policy
- [docs/roadmap/README.md](roadmap/README.md) — what is planned, what is
  deferred, and what is demand-gated

## Admin operational hot-reload boundaries

HR-06B hot-reloads Console mode and plugin-upload admission/max-size/directory only when the admin server already exists. It does **not** make the management listener structural lifecycle dynamic: `admin.enabled` and `admin.listen` still require the established restart/stage-restart path, pending the separately gated #97 decision.

Plugin directory changes intentionally do not migrate or clean up files. Host-filesystem semantics still apply outside the opened upload root, and a storage device can fail after a candidate was successfully prepared; such post-Publish I/O failures are reported as runtime degradation/rejection rather than pretending the committed configuration was rolled back. A lean binary cannot serve embedded Console assets even if `admin.console = true`; effective status reports that distinction explicitly.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.

## Admin admission policy (HR-07A)

Admin request-rate buckets and SSE lease accounting are in-memory and process-local;
there is no distributed/fleet-wide quota coordination. The admission identity remains
the transport peer IP. Configuration reload preserves that in-memory state, but an
actual process restart resets it. Reducing `admin.max_event_conns` affects only new
SSE admissions: existing event/log streams are intentionally not forcibly drained.


## Intentional runtime-dynamics boundaries after #106

The hot-reload programme deliberately stops short of universal dynamic
configuration. The following are intentional boundaries, not accidentally
unimplemented live swaps: cache backend identity/path (#93 deferred), admin
listener identity (#97 retained), TLS minimum-version and mTLS policy tightening
(#101 deferred pending connection/session epochs), HTTP/3 listener existence
(#102 retained; Alt-Svc max-age is already hot), broader ACME manager policy
(#103 deferred), ACME account/issuer/cache identity (#104 retained),
TLS/plaintext+h2c socket interpretation (#105 retained), and history directory
relocation (#159 retained). `admin.history_keep` is hot; `admin.history_dir` is
not. See [hot-reload-strategy.md](hot-reload-strategy.md) for objective revisit
triggers.

## Unix HTTP residual boundaries (#407)

HTTP-over-Unix is supported through named upstreams, but the deliberately small
first contract has three boundaries: no direct Unix spelling in `proxy_pass`, no
TLS-over-Unix/`backend_tls`, and no HTTP active-health probe over Unix (use the
connect/liveness `tcp` health type). HTTP/2-over-Unix/h2c is not advertised.
These are explicit product boundaries rather than hidden runtime failures.

## Expiration and MIME migration boundaries (#523)

Only signed plain whole-second expires durations and off translate.
Modified-time, daily @time, variable, epoch/max and millisecond/fractional
forms remain blocking. Native expires is a downstream response policy;
it does not override origin storage-cache eligibility or implement targeted
CDN/Surrogate/X-Accel cache controls. Generated CORS preflights keep their
dedicated policy. Application-outcome classification (#406) shipped in stable
v2.4.0 as a separate default-off Beta capability; it does not inherit the CGC-RES
GA/soak evidence.
For #525, Part 1 cold-miss fill locking (`[cache].lock` and
`[cache].lock_timeout`) and Part 2 disk-streamed large-object capture
(`[cache].max_entry_size`, `JULDCH02` trailer-framed disk store) are
implemented and opt-in in this source; NGINX `proxy_cache_lock`
and `proxy_cache_lock_timeout` translate as approximated across `http`,
`server`, and `location` scopes only when all cache-enabled locations share
compatible effective values (including NGINX's `off` and `5s` defaults), while
mixed per-location effective values (`NGX_CACHE_LOCK_CONFLICT`) and
`proxy_cache_lock_age` remain blocking.

MIME tables are bounded static maps with global/server/location inheritance,
replacement and empty-table clearing. Explicit migrated tables bypass host
databases/sniffing; source files named mime.types get no implicit mapping.
Later extension declarations win, including duplicates. Variables and
unrepresentable extension names require manual review. Arbitrary proxy headers and buffering on
remain blocking. Read [migration guidance](nginx-importer.md#common-idioms-expiration-and-mime-523)
before cutover.

## Health headers and signed-link recipe boundaries

HTTP active probes support bounded custom headers and Host; gRPC supports a
routing authority override with independent backend TLS trust. HTTP methods
remain GET-only, with no bodies; headers are HTTP-only and cannot set transport
framing. See [health configuration](health.md#probe-headers-and-routing-identity).

Signed URLs are a [WASM reference recipe](../examples/plugins/signed-url/README.md),
not built-in auth or nginx secure-link format compatibility. GET/HEAD only,
canonical public paths, exactly three query fields, bearer replay until expiry,
local clocks/key configuration and external-cache/logging controls apply.
No sessions, per-client binding, single-use tokens, manifest rewriting, DRM or
mid-stream revocation are provided. Missing/invalid guest policy fails closed.


## Cache inspection evidence

Inspection captures bounded metadata rather than a global cache/configuration transaction. Older disk entries may lack insertion/validation/policy provenance. Sampling is opt-in, lossy and expiring; no entry or sample is not proof a resource was never cached. Unnamed/wildcard-only host enumeration and live origin probes are unsupported. See [full boundaries and inherited follow-ups](cache.md#bounded-cache-inspection).
