# Jul.IA — Security posture

Companion to [SECURITY.md](../SECURITY.md), which covers the threat model,
vulnerability reporting, and per-feature threat notes. This page covers the
**operational security posture** — what the current admin model looks like,
where the known gaps are, what the roadmap addresses, and how to harden a
production deployment today.


> **Audit sink path safety.** HR-07C prepares the candidate destination before Publish, rejects unsafe final symlinks/special files, identity-checks the opened regular file, and exposes only bounded failure categories outside the authenticated `config:read` settings surface. See [audit sink hot reload](audit-sink-hot-reload.md).

## Current findings for external monitoring

Authenticated `/metrics` scrapes refresh `jul_security_posture_findings` through
the same read-only evaluator as `GET /api/v1/security/posture`. Certificate time
checks, local certificate-file changes and persisted/serving drift therefore do
not depend on opening the Console. No network scanning or background polling is
added. Scrapes use the retained raw/effective serving snapshot without resolving
secret providers again.

If the persisted configuration cannot be read, findings still describe the
serving snapshot but `jul_security_evidence_state{producer="posture_evaluator",
state="stale"}` is active because drift is unknown. With no usable snapshot the
producer is `unavailable`; neither state means healthy. The existing WAF asset,
investigation and audit health owners refresh their own evidence independently.

## Admin authentication model

### Current state

Jul.IA supports two local admin authentication modes:

| Mode | Authentication and authorization | Attribution |
| --- | --- | --- |
| Legacy shared token (default) | One bearer token with full control-plane access | Legacy operator identity; no per-person attribution |
| Opt-in `[admin.rbac]` | Named principals, predefined/custom roles, scoped revocable token hashes and deny-by-default route permissions | Principal, role and public token ID in audit/status projections |

The shared token remains a bootstrap/compatibility mode, not the only shipped
model. [External Console OIDC](admin-oidc.md) adds one-provider Code + PKCE login as a Beta capability released in v2.3.1; RBAC remains the authorization authority. SAML/SCIM are not shipped.
Admin token rotation hot-reloads through the prepared atomic authentication
snapshot (#95): a rotated token is live for the very next request after a
successful reload, and the prior token is rejected immediately, with no
overlap window. Consult the lifecycle result returned by the running server
rather than assuming every admin setting is live-applicable — the admin
listener address and TLS handshake policy remain restart-required.

### Console RBAC (HP-02 / ADR 0010) — delivered (opt-in)

Named-principal RBAC — predefined (`viewer`/`operator`/`admin`/`auditor`) and
custom roles, scoped revocable tokens (hashed at rest), deny-by-default
enforcement at the API boundary, per-principal audit attribution, proactive
Console permission gating, and a backward-compatible migration path — **ships as
an opt-in `[admin.rbac]` layer** (Phase 3). When it is disabled the single
shared-token model above applies; enabling it replaces all-or-nothing access
with least-privilege roles and attributable audit. The separately tracked [admin OIDC](admin-oidc.md) Beta addition maps identities into this same policy; broader identity governance remains deferred. See:

One permission is deliberately outside every predefined role except `admin`:
**`config:trust`**, required to change a listener's
[`client_address`](configuration.md#client-address-and-trusted-proxies)
trusted-proxy policy or inbound `proxy_protocol` mode. Widening
`trusted_proxies`, or enabling PROXY protocol with an existing trusted range,
lets those peers assert a client address to CIDR authentication, rate limiting,
the WAF and the audit trail. The grant applies to the effective configuration
difference on Apply and rollback, independent of the endpoint used; the
dedicated client-address edit has its own audit category (`config.client_address`).

- Design spec: [docs/specs/console-rbac.md](specs/console-rbac.md)
- ADR: [docs/adr/0010-console-rbac.md](adr/0010-console-rbac.md)
- Migration: the numbered enable → migrate → revoke procedure in [docs/console.md](console.md)

When running with the legacy shared token (RBAC disabled):
- Treat the admin token as a root credential. Operations can be audited under
  the shared legacy identity, but the record cannot distinguish individual
  people using that token. Enable `[admin.rbac]` for named attribution.
- Admin authentication accepts exactly one `Authorization: Bearer` field;
  ambiguous duplicate fields or a different scheme are rejected in both
  shared-token and RBAC modes.
- Do not expose the admin listener to untrusted networks under any circumstances.
- If remote access is required, configure [`[admin.tls]`](configuration.md#admintls) with an
  operator-supplied certificate (#336) and a token or enabled RBAC — never bind
  off-loopback in cleartext. Configuration validation rejects an off-loopback
  admin listener without either authentication mode; TLS alone authenticates
  the server, not the API caller.
  This is enforced, not merely advised: a request that consumes an admin
  credential over a non-loopback, non-TLS connection is refused with
  `403 insecure_transport` before authentication (ADR 0019 §28.1); only
  `/healthz` and `/readyz` are exempt.
  Optionally add [`[admin.tls.client_auth]`](configuration.md#admintlsclient_auth) to require a
  client certificate as well; it composes with the token/RBAC check rather than
  replacing it. An SSH tunnel or a mutual-TLS proxy in front remains a valid
  alternative.
- For CI/automation tokens, prefer a scoped RBAC principal; otherwise use a
  dedicated instance or restrict network access so only the automation host can
  reach the admin port.

---

## Admin listener hardening checklist

```toml
[admin]
enabled = true
listen  = "127.0.0.1:9090"   # loopback only — never 0.0.0.0
token   = "${env:JUL_ADMIN_TOKEN}"  # secret reference, never literal
console = true
```

| Control | Recommendation |
| --- | --- |
| Bind address | `127.0.0.1` (loopback) by default. Remote access is supported by terminating TLS with `[admin.tls]` (#336) — certificate content and same-path rotation hot-apply, with no rebind — optionally with `[admin.tls.client_auth]` requiring a client certificate as well, composing with the token/RBAC check. An SSH tunnel or a mutual-TLS proxy in front remains a valid alternative to a raw off-loopback bind. |
| Token strength | Minimum 32 random bytes (256-bit); use a password manager or `openssl rand -base64 32`. |
| Token storage | Use `${env:}`, `${file:}`, or `${secret:}` references. See [docs/secrets.md](secrets.md). |
| Token rotation | Rotate through the validated configuration lifecycle; legacy shared-token cutover hot-reloads with no restart and no overlap window (#95). RBAC token IDs can be revoked independently. |
| pprof endpoints | `/debug/pprof/` is mounted behind bearer-token auth and the `admin:manage` permission. Do not disable auth when pprof is needed — authenticate with the admin token. For a production deployment that never needs live profiling, set `[admin] pprof = false` to remove the surface entirely regardless of credential compromise. |
| Browser origin | Cross-site unsafe-method requests are refused on every route, and open mode (no token) refuses a cleartext non-loopback `Host`, so neither CSRF nor DNS rebinding can drive the API from an operator's browser. Details: [admin-api.md](admin-api.md#browser-origin-no-cross-site-requests-no-rebinding). |
| Rate limiting | The admin API has a built-in rate limiter (reads, writes, applies separately). Default limits are conservative. |

---

## Token storage in the Console

The Console SPA stores the admin token in `sessionStorage` (cleared on tab
close). This is intentional:

- `sessionStorage` is tab-scoped; closing the browser tab clears the credential.
- It is accessible to JavaScript in the same origin, but the Console SPA has a
  strict `Content-Security-Policy: default-src 'self'` header that blocks
  external scripts and inline script injection.
- `localStorage` was deliberately avoided because it persists across browser
  restarts, extending credential exposure time.

The practical risk is low for a loopback-bound admin listener with no external
access.

---

## Current trust-boundary limitations

- **Forwarded client identity:** `[servers.client_address]` derives one canonical client address per listen address, before virtual-host routing, and publishes it with the direct peer in the request context ([ADR 0016](adr/0016-inbound-identity-and-backend-peer-trust.md)). Forwarding headers are read only when the immediate peer is inside `trusted_proxies`, which is empty by default; anything malformed, oversized, ambiguous or beyond `max_hops` fails closed to the peer. Every consumer reads that one value: CIDR authentication, IP rate-limit keys, the WAF's `REMOTE_ADDR`, access-log `client_ip`/`peer_ip`, outbound `X-Forwarded-For` and the FastCGI `REMOTE_ADDR`/`JUL_PEER_ADDR`. No consumer parses a forwarding header itself, `RemoteAddr` is never mutated, and an inbound chain is never appended to an outbound one. The remaining risk is an over-broad `trusted_proxies`: anything it covers can assert any client address to all of those consumers at once, which is why there are no shorthands and why `jul lint` warns on a range covering everything.
- **Backend peer identity:** the `backend_tls` policy is defined, validated and resolved ([ADR 0016](adr/0016-inbound-identity-and-backend-peer-trust.md), [upstreams.md](upstreams.md#backend_tls)): trust roots with an explicit `ca_mode` enum, a client certificate, an SNI override that a discovery-returned address can never displace, a minimum version and explicit `peer_identities` checked after standard verification. `internal/backendtls` produces one immutable policy per backend and every consumer receives that type rather than the public fields. **The HTTP reverse proxy now enforces it** — for named pools, literal `https://` targets, and WebSocket/streaming upgrades — with one transport per handler generation so a policy change cannot be served by a connection established under the previous trust, and with an explicit refusal to downgrade an `https` route to a plaintext backend. **Every outbound consumer now enforces it**: the HTTP reverse proxy including WebSocket and streaming upgrades, native gRPC passthrough, gRPC-JSON transcoding with its reflection fetch, and active health probes — which verify a backend exactly as live traffic does, so a backend is never reported healthy under weaker verification than the requests Jul sends it. Neither an HTTPS route nor a TLS gRPC route may be downgraded to plaintext. An egress allow-list match is destination authorization, never proof of backend identity.
- **Probe trust follows the pool, not the route:** a route-level `backend_tls` override applies to that route's traffic only, since a pool may serve several routes with different overrides. `jul lint` still warns when an `https` pool with an active HTTP probe has no policy at all.
- **Auxiliary egress is separate:** `[egress]` constrains configuration-driven auxiliary destinations; it is not backend certificate authentication and does not govern the data-plane reverse proxy.
- **WAF request targets:** matched-rule warnings are path-only, bounded and secret-redacted. Raw queries and Coraza macro-expanded messages are omitted; metric labels contain no request target or matched value. Avoid secrets in URLs regardless of downstream or intermediary logging.

---

## SSRF posture

The ordinary proxy, auth dependency and discovery endpoints come from operator
configuration, not from a client-supplied URL. This protects against a client
choosing an arbitrary destination through those fields. It does not make a
mistyped or compromised configuration safe to fetch, and plugin code with the
`fetch` capability chooses its URL at runtime. Protect configuration and apply
the destination controls below to each path.

| Outbound path | Destination source and boundary |
| --- | --- |
| `proxy_pass` | Configured route/upstream target; the auxiliary `[egress]` allow-list does not govern data-plane backends. |
| `grpc_transcode` / gRPC passthrough | Configured route/upstream target; backend peer identity is checked separately by `backend_tls`. |
| JWKS fetch | Configured `jwt.jwks_url` must use HTTPS; a request cannot choose it, but an unsafe config value can still reach an unapproved HTTPS host unless `[egress]` restricts it. |
| Forward-auth probe | Configured `forward_auth.url`; the optional `[egress]` guard constrains connections and redirects. |
| ACME issuance / renewal | Configured CA endpoints; the optional `[egress]` guard requires their hosts to be allowed. OCSP stapling has a separate responder destination and failure boundary. |
| Consul / Kubernetes discovery | Configured provider address; the optional `[egress]` guard constrains its auxiliary fetches. |
| WASM plugin `fetch` | Guest-chosen URL, potentially influenced by a request; requires plugin `allowed_hosts` and rejects private/loopback/CGNAT dial targets. Optional global `[egress]` rules intersect with the plugin guard. |

**Defense-in-depth:** the optional `[egress]` allow-list
([docs/egress.md](egress.md)) constrains all config-driven auxiliary fetches
(JWKS, forward-auth, Consul/Kubernetes discovery, ACME/OCSP, and the WASM plugin
`fetch` intersection) to an operator-approved set of hosts/CIDRs, reducing the
blast radius of a misconfigured or compromised config. Enforcement is at dial
time (so redirects are re-checked), guarded clients ignore `HTTP(S)_PROXY`, and
blocks are surfaced with typed, secret-safe reasons, bounded
`jul_egress_decisions_total` metrics, and rate-limited structured block logs
(subsystem/host/reason only). It is disabled by default (opt-in hardening).

---

## Secret handling

Jul.IA supports secret references in config values — any string field accepts
`${env:NAME}`, `${file:/path}`, or `${secret:/path}`:

```toml
[admin]
token = "${env:JUL_ADMIN_TOKEN}"   # env var resolved at startup
```

```toml
[admin]
token = "${file:/run/secrets/admin_token}"   # file contents resolved at startup
```

- Resolved reference values at or above the configured redaction floor are
  masked by Jul's log writer. Shorter values and literal secrets are not
  registered for that masking; redaction is defense in depth.
- The on-disk config file and history snapshots retain reference expressions
  rather than their expanded values. They can still contain other literal
  credentials, so protect config backups and snapshots as secrets.
- `jul lint` (with `--strict`) flags literal admin, Consul, and Kubernetes
  tokens that should be secret references.

See [docs/secrets.md](secrets.md) for full reference.

---

## Diagnostic output and support bundles

`jul doctor` and `jul support-bundle` are explicit local operator actions that do not mutate Jul configuration or live runtime state. Doctor is read-only; support-bundle writes only the requested local archive. Neither command uploads data, creates a persistent installation identifier, executes arbitrary commands, or accepts arbitrary filesystem include paths. Default doctor operation is network-free; network-capable preflight and listener probes require `-check-network`.

Support bundles structurally exclude raw configuration values, private keys, credentials, environment dumps, request/response bodies, and traffic captures. JSON and text artifacts receive a defensive redaction pass, errors are sanitized, archive entries are fixed and traversal-safe, and the output is published owner-only without overwriting an existing path. Optional logs are limited to a bounded tail of the configured Jul access-log file and symbolic links are rejected.

These controls reduce disclosure risk but cannot prove that every business-sensitive hostname, configured name, or log identifier is harmless. Operators must review bundles before sharing them and should not attach them to public issues by default. The full contract is in [diagnostics.md](diagnostics.md).

---

## File permissions and atomic writes

On POSIX systems, new config files, history snapshots and plugin uploads that
may contain credentials use:

- Mode `0o600` — owner-readable only on new files.
- Atomic write — a same-directory temp file is written, fsync'd, and renamed.
  A crash mid-write leaves the previous complete file, never a truncated one.
- History snapshots are stored in `history_dir` with the same `0o600` mode.

On Windows, POSIX modes do not establish effective access. The installer grants
the virtual service account but retains inherited ACLs; verify access to the
config, history and data directories for ordinary users. See
[deployment.md](deployment.md#windows-service).

**Recommendation:** run Jul.IA as a dedicated service user with a restricted
`umask` on POSIX, and grant write access only where the chosen deployment
needs it: an editable config directory, history, cache, ACME cache and file
logs. See [deployment.md](deployment.md) for the systemd unit with
`NoNewPrivileges`, `PrivateTmp`, and related hardening.

---

## Configuration authority (ADR 0019)

`[global].config_authority` is an ownership mechanism, not a defence against
someone who can already write the configuration file and restart the
process — that is what filesystem permissions are for, and it is true of
every file-configured daemon.

- **What it defends:** in `managed` mode, no external edit becomes Jul.IA's
  desired state without an explicit, authenticated, audited act
  (`config:adopt`, a distinct permission held by no predefined role except
  `admin`). Neither the file watcher, SIGHUP, a status read, a reload, a
  rollback, nor a restart advances the managed baseline on its own.
- **What it does not defend:** after a restart, a drifted file is *served* —
  refusing to start would turn a configuration problem into an outage, and
  the file is the only configuration in existence at that point. The managed
  baseline does not advance merely from surviving the restart, so ownership
  is not silently acquired, but the bytes do run. This is a deliberate
  availability-over-runtime-integrity trade-off, stated here rather than
  implied.
- **In `file_owned` mode**, every mutating admin endpoint — including a
  wildcard `admin` principal — is refused with the same `409
  config_authority_read_only` error before any side effect (before the
  request body is parsed, before any temp file, history write, audit
  mutation record, or lock). The denial is a property of the server's
  configuration, not of the caller's authorization, which is why it is `409`
  rather than `403`.
- **Drift status discloses no configuration content:** digests, canonical
  versions, timestamps, and a parse-error summary only — never the external
  bytes, a value, or a resolved secret. A diff of unadopted external content
  requires `config:adopt` and is only available through the adoption
  preview.
- **The managed baseline marker and snapshot** are adjacent sidecar files
  (`<config>.managed-baseline.json`, `<config>.managed-baseline.snapshot`)
  written `0o600` with the same atomic-write discipline as the configuration
  file itself. The snapshot holds the exact last-managed bytes and may
  therefore contain literal secret material; it is excluded from every
  export, diagnostic bundle, and history snapshot. A transition to
  `file_owned` deletes it (and any orphaned planned-restart backup) at the
  next startup, replacing it with a secret-free tombstone.
- **Managed mode requires a writable, non-symlinked config path.** A
  Kubernetes ConfigMap/Secret mount is a symlink farm; `jul lint` reports an
  error-severity finding if `config_authority` resolves to `managed` over a
  symlinked path.

See [reload-semantics.md](reload-semantics.md#configuration-authority-managed-vs-file_owned)
for the full state model and [deployment.md](deployment.md#configuration-authority)
for the migration.

---

## Plugin security

WASM plugins run in a wazero sandbox:

| Control | Detail |
| --- | --- |
| Memory isolation | Each plugin instance has its own linear memory; no shared memory between plugins or with the host |
| Time limit | Per-plugin `timeout` (default 1s); a hung guest is killed and the request fails safe |
| Memory cap | Per-plugin `memory_limit` (default 16 MiB) |
| Panic isolation | A guest trap or panic is contained; the host logs a `jul_plugin_panics_total` metric and continues serving |
| Capability gating | `kv` and `fetch` capabilities are opt-in per plugin declaration; a plugin without `fetch = true` cannot make outbound HTTP calls |
| Fetch allow-list | `allowed_hosts` (required when `fetch = true`) constrains plugin outbound calls to named hosts |
| Upload gate | Plugin upload via the Console requires `plugin_upload_enabled = true` (default false); uploads are magic-number validated and written atomically |

---

## CORS and response-header policy

`[servers.locations.cors]` and `[[servers.locations.response_headers]]`
(ADR 0018 §8–§10) are bounded, non-scriptable primitives, with the security
properties an operator should rely on stated explicitly rather than assumed:

- **CORS is not authorization.** A disallowed origin is still routed,
  authenticated, rate-limited and served exactly as without a `[cors]` block;
  it simply receives no `Access-Control-*` grant. Do not gate access on it.
- **`allowed_origins = ["*"]` and `allow_credentials = true` are mutually
  exclusive by validation**, not by a silent downgrade — the combination lets a
  credentialed cross-origin request read any origin's response.
- **`Access-Control-Request-Headers` is never reflected back** into the
  response. Reflecting the client's own request would turn a bounded allow-list
  into an unbounded one under attacker control.
- **Every `Access-Control-*` field an upstream response carries is stripped**
  before Jul emits its own set, so a compromised or misconfigured upstream
  cannot append a second, contradictory CORS grant.
- **CORS response headers never enter the response cache** — they are applied
  by a wrapper outside the cache, after the entry's commit-time header snapshot
  is already taken, so a cache hit cannot replay one origin's grant to a
  different origin. See [cache.md](cache.md#which-response-headers-are-stored).
- **An approved CORS preflight still passes the location's own rate limit and
  WAF checks** (in its own rate-limit scope, keyed by the canonical client
  address); only authentication is skipped, because the Fetch standard sends
  preflights without credentials.
- **Response-header values are validated against the full RFC 9110 §5.5
  field-value grammar**, not only CR/LF/NUL, so a configuration cannot smuggle
  another C0 control or DEL byte into a header value.

---

## TLS and mTLS recommendations

- Set `min_version = "1.3"` on internet-facing listeners that do not need
  legacy clients. The default floor is TLS 1.2.
- ACME defaults to the **staging CA** to avoid rate-limit leaks. Set
  `ca = "letsencrypt"` deliberately for production.
- Protect the ACME `cache_dir` — it holds the account private key and issued
  leaf keys. Use `0o700` directory permissions.
- For backend mTLS, use `require` mode (not just `request`) so connections
  without a valid certificate are always rejected. See [docs/mtls.md](mtls.md).

---

## Release supply-chain security

Each release includes:

- **SHA-256 checksums** (`SHA256SUMS` file) for every archive.
- **SBOM** (SPDX JSON) bundled inside each archive and as a Sigstore attestation.
- **Build provenance attestation** (keyless-signed via Sigstore) verifiable with
  `gh attestation verify`.
- **Dependabot** watching Go module and Docker digest pins.
- **`govulncheck`** in CI on every push and PR.

See [docs/release.md](release.md) for verification steps.

---

## See also

- [SECURITY.md](../SECURITY.md) — threat model, hardening defaults, vulnerability reporting
- [docs/secrets.md](secrets.md) — secret references and log redaction
- [docs/egress.md](egress.md) — outbound allow-list hardening
- [docs/deployment.md](deployment.md) — systemd / Docker hardening
- [docs/adr/0010-console-rbac.md](adr/0010-console-rbac.md) — RBAC design
- [docs/specs/console-rbac.md](specs/console-rbac.md) — RBAC implementation spec

## Admin runtime generation and upload boundary (HR-06B)

Console mode and plugin-upload policy now share the same immutable per-request admin generation as authentication/RBAC. This closes a split-generation class where a request could otherwise authenticate under one policy and later consult another mutable Console/upload policy. Upload-disable rejects before body parsing; candidate directories are preflighted before Publish; final writes are root-confined, owner-only on Unix and reject unsafe destination types.

Runtime observability exposes only bounded categories and effective state. Upload paths, filenames, bearer tokens, resolved secrets and raw filesystem errors are not metric labels or runtime-status fields. The configured upload directory appears only on the authenticated `config:read` settings projection where it is required for operator editing.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.

## Admin admission-state continuity (HR-07A)

Admin request limiting is keyed by the transport peer IP from `RemoteAddr`; untrusted
`Forwarded` and `X-Forwarded-For` values never select a bucket. The limiter manager is
stable for the admin runtime lifetime, while the read/write/apply policy is taken from
the same immutable admin generation captured once per request. This deliberately
preserves accumulated abuse state across reloads: a configuration change cannot grant
a fresh burst, reset active SSE counts, or erase another request class's history.

Secure-transport approval remains ahead of admission/authentication, and rate-limit
refusal does not inspect bearer-token contents or authorization results. External
`/api/v1` refusals retain the closed `rate_limited` response contract, including a
server request ID and a `Retry-After` value matching `details.retry_after_seconds`.
Operational metrics/status use bounded classes and aggregates only; client IPs,
principals, tokens, request IDs and policy generations are not metric labels.
