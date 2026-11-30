Warning: truncated output (original token count: 97139)
Total output lines: 1971

# Changelog

All notable changes to Jul.IA are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Dates are in ISO 8601 format (`YYYY-MM-DD`).

## [Unreleased]

### Added

- Add a standalone two-level `jul help` CLI command (`jul help` / `jul --help`
  for an intent-grouped overview separating local workflows, read-only admin
  inspection, and live deployment mutations; `jul help <command>` / `jul
  <command> --help` for focused pages including nested commands such as `jul
  help cache purge` and `jul help waf evaluate` with build-profile status),
  exiting `0` without loading configuration, credentials, or endpoints (#760).
- Add opt-in generic application-outcome classification (`retry_on` and
  pool-scoped `circuit_on` over `http_500`, `http_502`, `http_503`, `http_504`,
  `http_429`) across HTTP reverse proxy, forward-auth, and JWKS, with bounded
  `Retry-After` floor clamping, `1xx`/upgrade commitment guards, location
  `retry_on` inheritance vs explicit `[]` disable, `retry.trigger` trace
  attributes, Console Status/App Detail visibility, and approximated NGINX
  `proxy_next_upstream` translation (#406). Defaults preserve transport-only
  behaviour; passive outlier ejection (#522) is evaluated separately.
- Add opt-in early attempt and reserved-slot policies, plus hard per-operation
  HTTP concurrency ceilings and Console utilization (#746 candidate). The
  application remains responsible for bounding database work after HTTP
  cancellation; mixed-workload and deployment qualification remain pending.
- Add opt-in process-local application quotas with fixed traffic-class
  allocations, verified-principal and attributed-CIDR classification, route
  operations, observe/enforce modes, reload-safe accounting, typed Console
  editing and a provider-free example (#745 candidate). Production serving,
  protocol and mixed-workload qualification remain pending; this is not a GA
  claim.
- Add WebSocket Extended CONNECT over HTTP/2 and HTTP/3 frontends, adapting to
  HTTP/1.1 WebSocket backends. HTTP/2 advertisement remains a process-wide
  startup opt-in. Native HTTP/3 WebSocket upstreams are a separate opt-in Beta
  capability (#742, merged via #744); native HTTP/2 upstream support remains
  deferred under #741.
- Add Beta ACME DNS-01 issuance and renewal using RFC 2136/TSIG, including
  wildcard plus apex certificates, automatic ECDSA/RSA selection, guarded DNS
  egress, listener-scoped SNI, Full Console creation/status and an mTLS example
  (#433). A real-provider staging run and independent release/soak evidence
  remain outstanding.

### Fixed

- Make `jul check`, `jul --check`, and offline WAF policy compilation strictly
  read-only on disk (`SecAuditLog`, `SecDebugLog`, and `SecUploadDir` no longer
  create or touch files during preflight while still enforcing governed
  audit-writer and formatter rules), close transient preflight WAF/auth
  instances, and redact resolved `${env:...}` / `${file:...}` secret values in
  both text and `-json` preflight diagnostics (#758).

## [2.3.1] - 2026-11-24

### Security

- Future release archives are attested as finished files, enabling keyless
  provenance and exact asset-identity verification before extraction (#696).
  Existing immutable archives remain unchanged and lack this evidence.
- The Console CI audit temporarily accepts only development-dependency advisory
  GHSA-fc5q-39xc-vjpf for `picomatch`: no patched release is published.
  Malicious glob patterns can still cause build or development processes to
  hang. A CI check rejects `picomatch` in production dependencies; remove the
  exception and check when an upstream fix is available.
- **Inspection recovery:** Jul uses stock wazero and Coraza. Managed
  guest instances reserve logical page-rounded capacity; this is not an RSS
  bound or proof that engine references have been released. At 64 unresolved
  guest teardown tickets, new reservations are refused in all modes. Jul also
  rejects detected request-body processing failures before origin dispatch,
  including in detect/observe mode. Coraza's hidden or late I/O failures and
  aggregate temporary-file usage remain outside these controls. Original
  A19/A20 and integrated A1–A22 qualification remain pending.
- Plugin `memory_limit` values below one 64 KiB WebAssembly page are now
  rejected instead of silently selecting the 16 MiB default. Limits whose
  page-rounded value exceeds 4 GiB are also rejected before wazero can panic.
- Cancel on-demand plugin instance startup when its requesting context ends;
  release its slot only after a successfully started instance is closed.
- Report and apply changes to serving order or duplicate route/backend entries
  on reload instead of continuing with stale routing or weights (#700).
  Duplicate route declarations retain their own authentication and WAF
  policies; duplicate backends retain their individual health and in-flight
  state across reloads.

- Require Go 1.27.4 for current source builds, including the upstream
  `net/http` fix for [GO-2026-6859](https://pkg.go.dev/vuln/GO-2026-6859).
  The root and example modules, CI/release toolchain and Docker builder are
  aligned. Previously published binaries and images are unchanged; deploy a
  rebuilt artifact to receive the fix.

- WAF: fail closed when argument collection stops at `SecArgumentsLimit`
  (#697). With `crs_enabled = true`, generated rule `900001` (after the CRS,
  before operator rules) rejects a request whose arguments reached the limit
  (1,001+ per collection by default) with `413` before the upstream or cache in
  block mode, and records it in detect mode. It follows an operator
  `SecArgumentsLimit`, is removable with `SecRuleRemoveById 900001`, and is
  attributed as a generated `interrupted_request`, not a body-limit rejection.
  The interim `1695190` guard still compiles and can be retired.
  **Behaviour change:** CRS requests with more than 1,000 query or body
  arguments that were previously forwarded are now rejected; raise
  `SecArgumentsLimit` where they are legitimate.

- WAF: `response_body_check` now governs response-body inspection with and
  without CRS (#698). `false` turns it off, including the CRS recommended
  default that previously inspected text responses; `true` inspects
  `text/plain`, `text/html` and `text/xml` even without CRS. Operator
  `SecResponseBodyAccess` / `SecResponseBodyMimeType(sClear)` directives in rule
  files or `inline_rules` now win deliberately (previously the field silently
  overrode `SecResponseBodyAccess Off`). **Behaviour change:** CRS routes with
  the default `false` no longer buffer or inspect text response bodies.

- WAF effective policy, API and Console report the compiled response-body
  access and MIME selection, operator override, compiled argument limit and
  argument-limit guard state (#697, #698). The compiled policy identity
  includes the generated-directive version, so earlier WAF evaluations report
  `stale_policy_changed` after upgrading.

- Document the #695 WAF/WASM resource assessment: WAF sizing observations,
  an interim `SecArgumentsLimit` fail-closed guard (#697), the CRS
  response-body inspection defect (#698), the plugin `read_body` timeout
  caveat (#699) and the missing aggregate inspection bound (#700).

- Refresh bounded security posture findings on authenticated metrics scrapes,
  including certificate changes and persisted drift, and expose verified versus
  untested WAF policy scopes separately in the Console (#629, #630, #633, #628-B).

- Keep Security route selectors and their concurrency version in one editable
  snapshot, and correlate WAF investigation against confidential raw predicate
  declarations so env/file-backed matches remain tunable without disclosing or
  re-reading secrets (#629, #632).

- Complete the `#629` WAF & security-operations programme with the version-pinned
  Prometheus `v3.11.2` + Alertmanager `v0.32.0` external security-alerting recipe
  (`examples/alerting/security/`, #628 Milestone B + #632 actual-rejection
  symptom alert extension), the expanded `#634` cross-route/protocol security
  isolation matrix (`docs/security-isolation-matrix.json`), the end-to-end
  integrated operator journey (`TestWAFProgrammeIntegratedOperatorJourneyEpic629`),
  and adversarial security/correctness hardening (`SR-01`..`SR-05`,
  `CR-01`..`CR-04`).

- Deliver bounded WAF outcome investigation (`GET /api/v1/waf/events`,
  `jul waf events`, Console `WAFInvestigationDrawer` with narrow-exception
  handoff; #632 Milestone B) and actionable 7-area gateway security posture
  review (`GET /api/v1/security/posture`, `jul posture`, Console
  `SecurityPostureDrawer`, `jul_security_posture_findings`, and
  `jul_security_evidence_state`; #633, [ADR 0031](docs/adr/0031-waf-operations-posture-isolation-and-alerting.md)):
  distinguish deliberate `public` sharing intent (`info`/`configured`) from
  unverified `external_enforcer` declarations (`external_unknown`), unanalysed
  manual SecLang (`unanalysed_custom`), and unprotected `restricted` routes
  (`error`).

- Add narrow WAF rule exceptions (`[[waf.exceptions]]` and
  `[[servers.locations.waf.exceptions]]`) and separate `blocking_paranoia` /
  `detection_paranoia` settings (#631, [ADR 0031](docs/adr/0031-waf-operations-posture-isolation-and-alerting.md)):
  compile narrow target exclusions (`ctl:ruleRemoveTargetById`) and explicit
  whole-rule removals (`ctl:ruleRemoveById`) into deterministic pre-CRS
  `phase:1` rules (`890001..890064`) that cover phase-1 rules, phase-2 rules,
  and chain children while preserving protection on neighboring fields, methods,
  rules, and routes; verify referenced `rule_id` existence at compile time;
  surface past-due `review_at` dates via `waf_exception_review_due` lint
  warnings without surprise runtime expiry; enforce a `config:read` disclosure
  boundary on exception `rationale`/`owner`/`reference` metadata; and expose
  guided tuning controls in the Console WAF editors.

- Add reproducible WAF policy evaluation, compiled policy manifests, and exact
  external-asset recovery (#630, [ADR 0031](docs/adr/0031-waf-operations-posture-isolation-and-alerting.md)):
  compute context-keyed `policy_digest` (`waf-compiled-policy-v1`) on compiled
  serving policies while keeping raw SHA-256 asset digests inside local CLI
  manifests (`jul-waf-manifest-v1`, preserving #649); ship a versioned synthetic
  regression fixture pack (`examples/waf-policy/fixtures.json`) covering benign
  forms, JSON, multipart uploads, size boundaries, and SQLi/XSS/RCE/LFI controls;
  add `jul waf evaluate`, `jul waf manifest`, and `jul waf verify-assets` CLI
  subcommands plus `POST /api/security/waf/evaluate` (`config:write`) and Console
  serving-policy verification with live on-disk staleness detection; and publish
  `jul_waf_serving_routes` and `jul_waf_protection_changes_total` metrics for
  serving-protection change alerting.

- Record trustworthy WAF transaction outcomes (`clean`, `matched_observed`,
  `interrupted_request`, `interrupted_response`, `rejected_body_limit`, and
  `inspection_error`) via a transaction-local Coraza connector (#632 Milestone A,
  [ADR 0031](docs/adr/0031-waf-operations-posture-isolation-and-alerting.md)):
  separate logged rule matches (`jul_waf_events_total`) from final transaction
  decisions (`jul_waf_transactions_total`), capture `nolog` interruptions and
  response-phase partial-delivery state, fail closed with `400`/`413` on
  request-body read errors instead of upstream `coraza/v3/http`'s silent `200`,
  emit opaque server-owned `X-Jul-WAF-Event` (`wev_...`) support references on
  WAF rejections without caching or replaying them, and retain bounded
  secret-safe metadata in an in-memory investigation ring
  (`jul_waf_investigation_events_total`).

- Report degraded cache cutover after committed reload/apply through correlated
  API/CLI/Console and audit outcomes; persist previous retain/invalidate posture
  across restart. Add one-change cutover controls with matching previews and
  preserve final #674 recovery/capacity/selector corrections in #675 (#624/#620).

- Update the Console's build-time `minimatch` dependency to 11.0.1 to address
  globparts amplification (GHSA-g3hv-75wg-m249).

- Preserve incomplete scoped-purge and sensitive-`Vary` retirement protection
  across process restarts (#666, #667, #668,
  [ADR 0030](docs/adr/0030-cache-purge-recovery-latency-and-cutover.md)):
  persist bounded `.jul-cache-purge-intents` (using normalized post-`route_id`
  selectors, original tag resource snapshots, and pre-commit disk hashes +
  keyed `versionid` HMAC target verifiers so raw query strings are never
  written to disk) and pre-unlink `.jul-cache-tombstones` batches on `304`/Vary
  retirement, reconciling unfinished purges at startup before serving cache
  traffic while keeping in-memory selector fences active if any disk removal
  fails. Reduce 200,000-entry host-purge heap allocations by >90% and isolate
  unrelated-host warm memory hits from single-host incomplete-fence lock
  acquisitions (#667). Expose durability failures through structured versioned outcomes without
  reflexively disabling a healthy empty disk tier on marker-only `.jul-cache-gen`
  errors; retire the unsupported internal HTTP purge endpoint (#668).

- Close purge recovery commit gaps in #674: persist complete private identity
  with the cutoff and retain it across retries; preserve key-method/Vary
  semantics on restart. Reject recovery journal byte/count capacity before
  committing a cutoff, without evicting unrelated entries. Move all Console
  purges to the versioned preview/confirmation flow, remove the internal
  `POST /cache/purge` route / keyed form / unused HTTP adapter, and migrate
  OIDC/security/audit/durability tests and docs. Recover valid historical tag
  snapshots at their exact original scope, including explicit empty snapshots;
  reserve broader recovery for missing/invalid/unverifiable identity. Keep unsafe-method `Delete()`
  callers; retired mutations return 404 rather than a successful SPA shell. Add real disk/admin
  ledger latency and journal-limit startup acceptance profiles (#666–#668).

- Keep predicate values and their hashes out of persistent route-cache
  partitions. Separate private, route-specific matcher proofs preserve unchanged
  route reuse across reload/restart and advance ownership only on incompatible
  or unverifiable matching. IDs stay optional; explicit IDs survive reordering. Bound epoch history with a durable global floor so
  retired routes cannot resurrect old memory or disk responses after churn.
  Recover corrupt populated route-epoch metadata without startup deadlock and
  retire/disable disk caching on epoch-persistence failure (#623, #672, #673).
  Prune route-Vary ownership with bounded variant membership and replace
  per-hit policy formatting with a versioned binary digest. Preserve a recovery
  floor and block fresh proof while corrupt-epoch cleanup is unrecoverable, so
  surviving retired files cannot become reusable after restart.

- Reject shared-cache storage and reuse for `Vary: Cookie`, `Vary: Authorization`,
  and responses varying on request headers rewritten, synthesized, or stripped
  by the HTTP reverse proxy or FastCGI/uWSGI handlers, and isolate cached
  representations across overlapping predicate-scoped routes (#672, #623,
  [ADR 0029](docs/adr/0029-route-scoped-cache-policy-and-vary-guards.md)).

- Protect exported WAF `external_digest` in `GET /api/security` (`waf_effective`)
  from offline dictionary guessing (#649 / EX01): compiled external rule,
  include, and operator-data file digests now use domain-separated
  HMAC-SHA-256 (`waf-external-source`) under the server's private `ev1`
  effective-version context (`ev1:<context-id>:<tag>`) with no unkeyed
  compatibility alias, while keeping private in-memory content-change detection
  (`Firewall.SourceChanged`) separate.

- Protect effective desired/serving versions with a durable random HMAC key
  (#644). Raw configuration CAS remains unchanged. Public authentication
  generations and credential identifiers no longer expose unkeyed verifiers.
  **Upgrade prerequisite:** explicitly provision and back up the private key
  before serving; see [migration and recovery](docs/effective-versions.md).


### Added

- Add a server-owned, bounded explanation catalog to configuration previews
  (#625), with candidate-bound operational consequences, explicit evidence
  limits and next steps. The Console and remote CLI present the optional
  explanations without changing validation or apply/stage decisions.

- Add a pinned Authelia browser-login composition for a restricted dashboard
  beside an unrelated public site on one Jul instance (#627). The runnable
  headless-browser recipe documents redirect-based login, provider-owned fixed
  sessions, clears the provider session cookie before the demo origin, records
  loopback trust boundaries and unverified operational limits, and does not add
  native application OIDC.

- Add an optional Prometheus/Alertmanager operational alert recipe for expected
  Jul target outages and missing targets, observed leaf-certificate expiry,
  active pools with no eligible backends, Jul-owned storage headroom, and
  owner-observed disk-cache/access-log/durable-audit write health. The recipe
  reuses the existing metrics:read boundary, defaults to a loopback-only local
  notification receiver, and remains separate from the Jul runtime.

- Partial #700 I1 inspection-governor foundations: process-wide configuration,
  including the 64 KiB response-header accounting ceiling and a route-aware
  minimum budget checked by `jul check`, startup, reload and admin apply;
  reload publication, bounded Prometheus families, and `/api/v1/status` plus
  `jul status` projections. In `enforce` mode a WAF route whose
  `request_body_limit` exceeds about 329 KiB (with otherwise default limits)
  needs a larger `max_buffered_bytes` than the 256 MiB default. This does
  **not** by itself gate live WAF/plugin paths, apply body deadlines or reserve
  actual-size R3 usage; later slices provide those controls. See
  [ADR 0032](docs/adr/0032-aggregate-inspection-resource-governor.md)
  for the R3 contract and remaining implementation slices.

- Maintained inspection assessment tooling for #700 (ADR 0032 slice I5):
  `scripts/inspection-assessment/` and the `examples/plugins/inspect-load`
  guest replace the archived #695/#699/#700 instruments, with verified goodput,
  envelope checks, checksummed evidence and deterministic summaries. Baselines
  for `858590dc` and post-I1 main are in
  [the I5 review](docs/reviews/2026-11-12-700-i5-assessment-tooling-baselines.md).
  Assessment tooling only: no runtime behaviour change and no A1–A18 acceptance.

- Partial #700 I2 (ADR 0032): the WASM plugin request path now uses the
  process inspection governor. A plugin chain holds one request lease through
  the downstream handler; prepared request bodies, `fetch` copies and
  responses, request state, and generated or replacement bodies are charged
  before allocation. An exhausted budget answers `503` with `Retry-After: 1`
  (gRPC `UNAVAILABLE`; on HTTP/1 the connection is closed rather than draining
  an unread upload) without running the guest or the origin; observe mode
  records would-reject decisions instead. `global.inspection.body_timeout`
  (default `60s`, `0s` disables) now bounds body-reading plugin uploads with
  `408` (gRPC `DEADLINE_EXCEEDED`); a writer that cannot apply or refuses the
  deadline fails closed with `500`, as does an HTTP/1 request on an embedder's
  server that does not register connections with `reqdeadline.ConnContext`
  (before the body is read, closing the connection); plugin retirement aborts
  a read in progress. Headers a plugin set before a failed call (for example
  `Content-Encoding`) are removed from the error response. `/api/v1/status` reports `request_path_integration = "partial"`.
  New throttled overload and contained-guest-failure warnings carry bounded
  fields only. WAF charging and evaluation slots (I3) and response
  subscriptions (I4) are not governed yet. See
  [plugins.md](docs/plugins.md#inspection-governor).

- Partial #700 I3a (ADR 0032): the WAF request path now uses the process
  inspection governor. The WAF reuses an outer plugin lease or creates one,
  reserves the fixed audit term before the Coraza transaction exists, and runs
  phases 1 and 2 under evaluation slots with calibrated worst-case
  `waf_state` reservations. Jul's own body read loop keeps the
  `SecRequestBodyLimitAction` semantics, honours `body_timeout` (`408`) and
  charges its 32 KiB buffer, which raises the minimum fitting
  `max_inspection_bytes` (default fit 258,654,208 bytes). An overload before
  the transaction answers `503` without a WAF outcome; one after it records
  the new `inspection_refused` outcome. Under a governor only Jul's `serial`
  audit writer with the Native or JSON formatter is accepted; a record over
  budget is dropped (`budget`) while phase-5 rules still run, and a write that
  hangs for 5 s is abandoned but stays charged until it returns. A hijacked
  upgrade or CONNECT ends WAF transaction ownership when it commits. Response
  paths (I4) are not governed yet. See
  [ADR 0032](docs/adr/0032-aggregate-inspection-resource-governor.md#i3a-progress).

- Explicit route and backend cutover cache behavior (`reload_policy = "retain" |
  "invalidate"` in `[cache]` and `[servers.locations.cache_policy]`, #624 /
  `CACHE-OPS-04`, #620,
  [ADR 0030](docs/adr/0030-cache-purge-recovery-latency-and-cutover.md)):
  preserves warm cache continuity by default (`"retain"`) while allowing global
  or per-route opt-in (`"invalidate"`) to atomically advance `RouteEpoch`,
  fence pre-cutover cold fills, `304` revalidations, background SWR refreshes,
  and delayed old-generation handlers at `Publish`, and execute scoped cache
  invalidation for changed or removed routes/upstreams without evicting
  unrelated applications. Surfaces structured `cache_cutover` plans and scope
  broadening warnings in configuration diffs/previews and the Console route
  cache policy editor.

- Route-scoped cache policy overrides, freshness caps (`max_ttl`), and
  conservative request-cookie bypass (`bypass_cookies`, `bypass_any_cookie`) in
  `[servers.locations.cache_policy]` with hot-reload enforcement, `/api/routes`
  and `/api/v1/routes` effective policy projections, `/api/v1/cache/inspect`
  and `jul cache inspect` route policy reporting, and the Console route cache
  policy editor with curated starters (#623 / `CACHE-OPS-03`,
  [ADR 0029](docs/adr/0029-route-scoped-cache-policy-and-vary-guards.md)).

- Bounded read-only cache metadata inspection and opt-in recent cache-decision
  evidence across the admin API, remote CLI and Full Console (#622). Separate
  - Review corrections: preserve SIE versus SWR decision basis, instrument range/background capture paths, allow a scoped inspection-only Console view, and omit unknown evidence timestamps.
  `cache:inspect` permission, query/Vary-value redaction, context-bound expiring
  pagination and explicit evidence/policy limitations; no origin probe.

- Scoped URL, prefix, bounded anchored glob, origin grouping-tag, and hostname
  cache invalidation with non-destructive preview (#621 / `CACHE-OPS-01`,
  [ADR 0027](docs/adr/0027-scoped-cache-invalidation.md)):
  - **Engine selectors, linearization fences, and crash-consistent disk deletion**
    (`internal/cache/`): supports `exact_url`, segment-bounded `prefix`,
    linear-time anchored `glob` (`*` and standalone `**`), per-host origin
    grouping `tag` (`any` union or `all` intersection), and `host` selectors
    while preserving legacy `key` and `all` compatibility. Installs monotonic
    selector fences in `genSeq` so pre-invalidation cold misses, coalesced
    singleflight fills, synchronous `304` validations, background
    `stale-while-revalidate` refreshes, and retired-generation work cannot
    publish stale representations after a purge (including cold misses absent at
    preview or carrying tags first learned when origin headers arrive), while
    already-admitted downstream readers finish streaming uninterrupted. Persists
    keys and tags in `JULDCH02` metadata, writes `.jul-cache-tombstones` before
    unlinking disk files, and prunes orphan `Vary` variants on startup
    rehydration.
  - **Opt-in trusted origin grouping tags** (`[cache].tag_headers` and
    `[cache].strip_tag_headers`, `hot_reload`): ingests up to 32 validated
    visible-ASCII tags (`<= 128` B each, `<= 1024` B total) from 1–8 configured
    non-reserved origin response headers, strips configured tag headers from
    downstream responses by default, rejects credential-like tag values, and
    skips caching (preserving the client response) when tag headers are
    malformed, oversize, or exceed the 65,536-link index cap
    (`jul_cache_tag_ingest_skipped_total`).
  - **Versioned `/api/v1` endpoints, remote CLI (`jul cache purge`), Full
    Console workflow, and deployment script:** adds
    `POST /api/v1/cache/purge/preview`, `POST /api/v1/cache/purge`, and
    `GET /api/v1/cache/purges/{operation_id}` (operational in both `managed` and
    `file_owned` authority modes), `jul cache purge`, the Console **Select Scope
    → Preview → Confirm → Execute → Observe Result / Recover** workflow in
    **Global & Traffic Controls → Cache**, bounded metrics
    `jul_cache_invalidations_total` and `jul_cache_invalidation_entries_total`,
    and [`examples/cache-invalidation/purge-on-deploy.sh`](examples/cache-invalidation/purge-on-deploy.sh).

- Standalone restricted and public application sharing verification, runbook,
  and Fixture F1 examples (#581 / `SHARE-02A`,
  `docs/specs/application-sharing.md` §10–§14, §18, ADR 0026):
  - **Runnable Fixture F1 configurations and zero-dependency helpers**
    (`examples/sharing/f1-standalone/`): 14 TOML configurations (`CFG-F1-01`
    through `CFG-F1-14`) covering the safe loopback-preview to controlled-LAN
    progression (`127.0.0.1:443` → `192.0.2.10:443`), `managed` and
    `file_owned` authority modes across all three authentication variants
    (`basic`, `mtls_shared_listener`, and `mtls_dedicated_listener`),
    opaque-input-free `no_change` verification, `#642` complete withdrawal
    (`withdrawn = true` and `location_set_withdrawn`), legacy `auth.deny`
    in-place withdrawal, and deliberate `dashboard` → `public` widening and
    recovery, validated with real generated TLS/CRL/htpasswd/static-root assets
    and lean-build WAF rejection diagnostic in `scripts/config-check.sh`.
  - **Operator runbook, configuration/evidence manifest, and handoff contracts**
    (`docs/sharing/f1-standalone-runbook.md`,
    `docs/sharing/f1-configuration-manifest.json`,
    `docs/sharing/f1-standalone-evidence.md`, and
    `docs/sharing/f1-handoff-interfaces.json`): complete 50-case acceptance
    matrix (`CASE-F1-001`..`CASE-F1-050`), full `W0`–`W4` resource and
    continuity qualification under the hardened `systemd` profile with two
    routed client namespaces (`lab-client-1`, `lab-client-2`) and an
    independent continuity-probe namespace (`lab-probe-1`), single-socket
    shared HTTP/2 connection coalescing (with server-side flow-control
    backpressure) and owned HTTP/1.1 `101` WebSocket retirement verification
    (`collateral_count = 0`), separate automated and observed author `T1`–`T6`
    rehearsal records, and reusable `#634`/`#582`/`#583`/`#613` interfaces.
  - **Verified-TLS F1 route-mix and shared-H2 / H1-keepalive retirement harness modes**
    (`scripts/burn-in-load.go`, `scripts/sharing_f1_lab.py`): adds `-f1`,
    `-f1SharedH2`, and `-f1H1KeepAlive` modes with verified Root CA TLS,
    phase-aware `-phaseFile` dashboard oracle, complete-body + TTFB latency
    tracking, 70/10/20 route mix, excluded-identity probes, held SSE/WebSocket
    streams, 1 req/s continuity probes, and compact JSONL event logging.

- Complete withdrawal, outermost withdrawal gate, and exact-entry retirement on
  narrowing (#642 / `SHARE-01B`, bundling #563 and #562; ADR 0026 amendment,
  `docs/specs/application-sharing.md` §8.4, §9.3):
  - **Outermost stage-0 withdrawal gate:** adds `withdrawn = true` on
    `[[servers.locations]]` (`hot_reload` under `servers.locations.withdrawn`,
    no build tag) and repeatable typed patch operation `location_set_withdrawn`.
    Evaluated in the router after path canonicalisation and location selection
    and before location rewrites (`redirect`/`permanent`), request plugins,
    CORS preflight, client-certificate handling, authentication, WAF, rate
    limiting, caching, and the location's action; answers `403 Forbidden` with
    `Cache-Control: no-store` and `Expires` removed (overriding conflicting
    `response_headers` and `expires` decoration) while preserving the route's
    configuration in place for single-edit recovery.
  - **Exact-entry stream retirement on narrowing (#563, `SD-08`, `SD-09`):**
    retires open HTTP/1.1, HTTP/2, and HTTP/3 requests, SSE, and native/transcoded
    gRPC streams of narrowed or `uncertain` entries within a fixed **`2s`
    absolute closure deadline** (`1s` graceful close window + `1s` forced
    cutoff) from `Publish` without closing shared HTTP/2 or HTTP/3 connections
    carrying other entries' streams (`collateral_count = 0`). Includes
    publish-time content classification of `htpasswd`, `client_auth` CRL and CA
    files, WAF directive files, WASM plugin modules, and `${file:…}` references,
    atomic admission-or-retire synchronisation with `Publish`, cross-generation
    exchange tracking, and constituent-reason `keep_open_entries` eligi…82139 tokens truncated…`version`, `commit`, `build_date`, `dirty`, `go_version`, `os`, `arch`). The version string is the ldflags-stamped release version; the commit, build date, and dirty flag are read from the Go build info the toolchain embeds automatically (`vcs.*` settings), so they populate for any `go build` from the repository — no extra ldflags — and degrade to `unknown` when VCS metadata is absent. `jul completion <bash|zsh|fish|powershell>` (with a `pwsh` alias) emits a shell completion script covering the subcommand verbs and the `completion`/`version` arguments; source it per session or install it into the shell's completion directory. Both verbs are wired into the subcommand dispatcher and `jul --help`; the legacy `jul --version` output is unchanged. Covered by `cmd/jul/version_test.go` (human + JSON contract, all four shells, usage-error paths, dispatch routing) which runs in the default CI test lane. Documented in the README command-line usage and [getting-started.md](docs/getting-started.md#version-and-shell-completion) (SEQ-17 / AUX-07, #51).
- **WAF reload-churn leak/stability validation** (AUX-06, #50): a new runtime lane (`internal/waf/reload_churn_test.go`, `TestWAFReloadChurnNoLeak`, `waf` tag) proves that rebuilding the Coraza + embedded OWASP-CRS engine on every configuration reload leaks neither goroutines nor heap — the WAF analogue of the #31 auth reload-churn proof. On each reload the server compiles a fresh engine and drops the previous generation without an explicit `Close` (a documented no-op, since `Firewall` owns no worker/timer/socket); this lane asserts that build-drop invariant under sustained churn across four permutations — inline-rule block, full-CRS block, CRS detect-mode, and a mixed cycle — each rebuilt and exercised with benign + attack (path-traversal / XSS) traffic every cycle. Flat slack/budget thresholds (goroutine growth ≤ 20, post-GC heap growth ≤ 64 MiB, both independent of the cycle count) trip on a per-reload leak, which scales with iterations. The default `waf`-tagged lane runs 30 cycles (~4s); it is env-tunable via `WAF_CHURN_ITERS` and rerunnable with `make waf-churn`. Validated at 30 and 200 cycles: goroutines flat 3 → 3 across every permutation, heap growth sub-MiB (30 iters) / ≤ ~6 MiB (200 iters), and all enforcement assertions held each cycle. Evidence recorded in [soak-evidence.md](docs/soak-evidence.md) and cross-linked from [waf.md](docs/waf.md#operational-notes) (SEQ-16 / AUX-06, #50).
- **CI automation for live service-discovery convergence** (AUX-03, #46): a dedicated [`discovery-live`](.github/workflows/discovery-live.yml) GitHub Actions workflow now runs the #24 Consul live lane in CI, so the discovery hot-refresh convergence path is continuously enforced instead of only proven on a developer machine. The workflow **reuses the existing #24 script** (`scripts/test-discovery-consul-live.ps1`) unchanged in spirit — no new test framework — invoking it in a non-interactive CI mode (new `-CI` switch that skips the developer-only Kubernetes-context probe; the backends, Consul registration/deregistration, and the **core convergence assertions are identical** to a local run, so there is no local/CI drift). The Consul lane is the CI lane because it needs only Docker + the Go toolchain (both on `ubuntu-latest`); the Kubernetes lane stays a documented **local runbook** because its script depends on Windows-only host-networking cmdlets (an explicit #46 non-goal to rewrite). The lane runs on demand (`workflow_dispatch`), nightly (schedule), and on pull requests/pushes touching `internal/upstream/**` or the lane script, so a discovery change cannot merge without it. Every run — green or red — uploads the full `tmp/issue24/` evidence bundle (mirroring the #24 local evidence style); the script now also captures each container's `docker logs` **before** teardown, and on failure the workflow prints the summary, pre/post response windows, jul logs, and container logs straight into the job log so a flake is actionable without downloading the artifact. Documented in [service-discovery.md](docs/service-discovery.md#ci-automation-for-live-service-discovery-issue-46) (SEQ-14 / AUX-03, #46).
- **Explicit console apply-outcome signaling** (AUX-02, #47): the console no longer collapses a configuration apply into a bare success/error. A new pure derivation (`internal/admin/ui/src/lib/applyOutcome.ts`) folds the raw apply signals — whether the write was accepted, whether a hot reload is still pending, the polled L4 stream-reload status, and any restart-required rejection — into **one explicit, severity-tagged outcome** rendered by `ApplyOutcomeBanner`. Every apply now resolves to exactly one of four operator-legible states: **Applied and live** (success — the running server was observed serving the change), **Applied — runtime reloading** (info — accepted and saved but not yet confirmed live; self-clears once a runtime overview snapshot confirms it), **Applied with a degraded subsystem** (warning — the HTTP config was accepted but an asynchronous subsystem reload failed, most commonly the `[[stream]]` L4 proxy, whose failed subsystem and error are named inline), and **Restart required — not applied** (blocked — a startup-bound change where nothing was saved). `ConfigPanel` polls the runtime overview after an accepted apply to observe the async stream outcome and routes a restart-required rejection to the blocking banner instead of the generic error panel. Covered by `internal/admin/ui/src/test/apply-outcome.test.tsx` (derivation precedence + banner rendering for all four outcomes) with the existing write-flow tests updated to assert the new banner. Documented in [console.md](docs/console.md#apply-outcomes) (SEQ-13 / AUX-02, #47).
- **Container image digest pinning + Docker `HEALTHCHECK`** ([Dockerfile](Dockerfile), [deploy/docker/server.toml](deploy/docker/server.toml)): both build stages now pin their base image by tag **and** `@sha256` digest (`golang:1.26.4-alpine` and `gcr.io/distroless/static-debian12:nonroot`) for reproducible, tamper-evident builds — Dependabot's docker ecosystem maintains the digests. The image declares a shell-less `HEALTHCHECK` (exec form) that runs `jul healthcheck` against the admin `/healthz` endpoint (the distroless image ships no shell or curl). To make the probe reliable out of the box, the image now bakes a container-tailored config that enables the admin listener on loopback and serves a placeholder site from `/var/www`, so the server starts cleanly with no host mounts — this also fixes a latent bug where the previously-baked config pointed its static root at a non-existent `/srv/www/example`, preventing an unmounted container from starting. The exact container health command was validated end-to-end against a running server (liveness + readiness both exit 0) (SEQ-12 / HP-05, #38).
- **Metric-cardinality policy and enforcement** (`internal/observability/metrics.go`, `docs/core-http.md`): the HTTP request `method` label on `jul_http_requests_total` and `jul_http_request_duration_seconds` — previously the raw, client-controlled `r.Method` (HTTP permits arbitrary method tokens) — is now folded to the fixed set of standard methods, with every other value collapsing to a single `other` series. Together with the already-opt-in `host` label, **every client-derived metric label is now bounded by construction**, with no operator action required. Published an authoritative label-cardinality **policy table** (classifying each label as fixed / config-topology-bounded / client-derived) plus an **operator relabel cookbook** (dropping noisy topology labels, on-demand-TLS `domain` trimming, a series budget, and a `sample_limit` backstop). Enforced by a regression guard: `TestMetricLabelPolicy` exercises every metric hook and asserts each `jul_*` family carries exactly the documented labels (so a new metric or request-derived label fails the build), and `TestHTTPMethodLabelBounded` proves novel method tokens fold to `other` (SEQ-11 / HP-03, #37).
- **Structured create/delete patch-ops for servers, routes, and upstream pools** (`internal/admin/patch.go`): six new configuration patch operations — `server_add` / `server_remove`, `location_add` / `location_remove`, and `upstream_add` / `upstream_remove` — close the entity create/delete gap in the structured-patch API, which previously covered only edit-existing operations and forced whole-block creation through a raw TOML-fragment hand-off. Each op mutates the parsed config model and is previewed as a diff, then applied through the same validated preflight, optimistic-concurrency (`base_version`), atomic-batch, history, and audit pipeline as every other patch-op — no new machinery. The ops guard their targets: a create errors on a duplicate server/route/pool, a delete errors on a missing target, `upstream_remove` refuses a pool a route's `proxy_pass` still references, and `server_remove` refuses the final server block. Reuses existing finders/builders and adds no new wire/DTO fields. Global-table structured ops (`global_set`/`cache_set`/`compression_set`/`rate_limit_global_set`/`admin_set`/`access_log_set`) remain a documented follow-on — their guided validated-TOML-upsert editors already provide a diff-reviewed structured path. Covered by round-trip and guard tests in `internal/admin/patch_crud_test.go` (SEQ-10 / HP-06, #36).
- **Console RBAC design spec** ([docs/specs/console-rbac.md](docs/specs/console-rbac.md), [ADR 0010](docs/adr/0010-console-rbac.md)): an implementable, phased design that replaces the single shared admin token with named principals, predefined roles (viewer/operator/admin + optional auditor) **and** custom roles, scoped/revocable/rotatable hashed tokens, deny-by-default authorization at the API boundary, and per-principal audit attribution. Includes an exhaustive permission matrix over every admin endpoint, a `[admin.rbac]` config schema, a backward-compatible migration path, a threat model, and a four-phase implementation plan. Design only — no runtime behavior change (SEQ-09 / HP-02, #35).
- **Optional Git hooks for local CI gate parity** (`.githooks/`, `scripts/install-hooks.{sh,ps1}`, `make hooks`): repo-managed `pre-commit` (gofmt on staged Go files) and `pre-push` (gofmt + `go vet`/`go build`/`go test` on the lean profile, plus `golangci-lint` and the console frontend checks when those toolchains are present) hooks that mirror the CI fast gates (`make ci-fast`). Installed in one command via `core.hooksPath`; non-destructive (check-only) and bypassable with `--no-verify` or `JUL_SKIP_HOOKS=1`. Documented in CONTRIBUTING.md with the parity/limitations versus full CI (SEQ-08 / HP-04, #34).
- **Optional egress allow-list** (`[egress]`, `internal/egress`): a hardening policy that constrains the server's config-driven auxiliary fetches — JWKS retrieval, forward-auth subrequests, and Consul/Kubernetes discovery — to an operator-approved set of hostnames and CIDRs, refused at connect time. It bounds the SSRF blast radius of a misconfigured or compromised config (`jwks_url`, forward-auth `url`, discovery `address`/`api_server`). Disabled by default and fully backward-compatible; enforcement is at the transport `DialContext` so it also covers redirects, and TLS SNI/Host are preserved. Upstream proxying, active health checks, and ACME are intentionally out of scope (see [docs/egress.md](docs/egress.md)). (SEQ-07 / HP-07, #33)
- **`jul healthcheck` subcommand** (`cmd/jul/cli.go`): a shell-free liveness/readiness probe for containers, systemd, and Kubernetes. It discovers the `[admin] listen` address from the config (or takes `-addr`/`-url`) and GETs the admin `/healthz` (liveness) or, with `-ready`, `/readyz` (readiness). Deterministic exit codes — `0` healthy, `1` unhealthy (non-2xx, unreachable, or timeout), `2` usage/config error — with `-json` and `-quiet` output modes. The health verdict is strictly `0`/`1`, so it is safe in a Docker `HEALTHCHECK` from the distroless image (which ships no `curl`/`wget`). Documented in the README and [deployment.md](docs/deployment.md#health-checks) with Docker/systemd/Kubernetes examples (SEQ-06 / HP-05, #32).
- **Auth reload-churn leak validation** (`internal/auth/reload_churn_test.go`): `TestReloadChurnNoLeak` proves that rebuilding authenticators on every configuration reload — Basic, JWT, forward-auth, and a mixed all-methods permutation — leaks neither goroutines nor heap. It runs in the default CI lane (300 reload cycles per permutation) and is env-tunable via `AUTH_CHURN_ITERS` for a dedicated soak lane; a 3,000-cycle run holds goroutine counts exactly flat with only KB-scale post-GC heap movement (SEQ-05, #31).

### Changed
- **Admin big-file decomposition** (AUX-05, #49): behaviour-preserving, same-package extraction of the largest first-party files, continuing the #20/#30 tranches. `internal/admin/patch.go` shrank 1589 → 1156 lines — its JSON wire/DTO types moved to `patch_types.go` and its pure DTO→config builders + audit formatters to `patch_builders.go` (now directly unit-tested in `patch_builders_test.go`). `internal/admin/server.go` shrank 755 → 656 lines — the admin mux registration table moved to `routes.go`. No public/package API or import changes; both the lean and full build-tag test profiles pass. The reproducible decomposition method and admin file map are documented in [architecture.md](docs/architecture.md#large-file-decomposition-internaladmin).

## [1.31.0] – 2026-07-06

### Fixed
- **L4 stream burn-in harness**: \burn-in-stream.toml passive-health cooldown fix (max_fails=10, \fail_timeout=3s) + persistent-connection load generator.

### Added
- **scripts/burn-in-stream-load.go**: TCP echo load generator for L4 stream soak testing.

### Changed
- docs/soak-evidence.md: Added L4 stream 1h soak + Phase 2A 8h soak (5.05M req, 0% err).
- docs/status.md + docs/ga-push.md: All 20 features promoted to full GA.

## [1.30.0] – 2026-07-05

### Fixed

- **Compression auto-enable bug** (`internal/config/parser.go`): a `[compression]` block with explicit settings (`encoders`, `min_size`, `types`) but without `enabled = true` was silently skipped, leaving responses uncompressed and the console showing "compression disabled". The parser now auto-enables compression when any setting is present — the block implies intent. Users can still explicitly disable with `enabled = false`.
- **OTel schema-URL conflict** (`internal/observability/tracing.go`): imported `semconv/v1.39.0` while the build pulls `otel v1.44.0` (which uses `semconv/v1.41.0`). `resource.Merge()` failed with mismatched schema URLs, preventing tracer initialization. Fixed by updating the import to `semconv/v1.41.0`.

### Added

- **Phase 2A consolidated burn-in harness**: `burn-in-full.toml` exercises **all 10 shipped features simultaneously** (proxy, cache, rate-limit, WAF, auth, compression, TLS, mTLS, upstream health-checks, OTel tracing) in a single config.
- **Load-generator `-full` mode** (`scripts/burn-in-load.go`): `-full` flag exercises all 10 features in one run with TLS + mTLS client cert support, per-status counters (2xx/401/403/429/5xx), and authenticated traffic mix.
- **TLS certificate generator** (`scripts/gen-certs.go`): generates fresh CA + server (localhost) + client certificates for burn-in mTLS testing (1-year validity).
- **mTLS test certificates**: `testdata/tls/client.crt`, `client.key`, `localhost.ext` — enables end-to-end mTLS soak verification.

### Changed

- `docs/soak-evidence.md`: added Phase 2A 5-minute pilot (29,587 req, 0% err) and **8-hour completed soak** (2,120,299 req, 0% err, 100% success) — the most demanding soak test in the project history.
- `docs/status.md`: updated version stamp to v1.30 / 2026-07-05; added Phase 2A soak-tracking row; added v1.30.0 changelog entry.

## [1.29.0] – 2026-07-03

### Added

**GA evidence bundles — post-GA soak gate**
- All remaining Beta features promoted to **GA — soak pending** (criteria ①②③④⑥⑦⑧⑨ met; criterion ⑤ soak is a post-GA gate per ADR 0005). This clears the Beta backlog entirely — all 20 shipped features are now GA — soak pending.

**Per-feature new evidence**
- **HTTP/3 over QUIC (Y1-11)** — `docs/http3.md` with QUIC/Alt-Svc behaviour matrix, `BenchmarkHTTP3Throughput` (~259 μs/op), 4-item limitation list, 5-row threat note, and `docs/status.md` soak-tracking row. | [http3.md](docs/http3.md)
- **WASM plugin system (Y2-02)** — `docs/plugins.md` expanded with a 19-row behaviour matrix (ABI boundary, guest containment, reload, fetch/KV guards, KV quotas), 5 benchmarks in `internal/plugins/bench_test.go` (`BenchmarkPluginMiddleware` ~16.5 μs, `BenchmarkPluginHandler` ~20 μs, `BenchmarkPluginKVCounterWithCapability` ~23 μs, `BenchmarkPluginParallel` ~3.4 μs amortised), 5-item limitation list, 7-row threat note, fuzz targets `FuzzPluginInvoke` and `FuzzHostAllowed` in `internal/plugins/fuzz_test.go`. | [plugins.md](docs/plugins.md)
- **L4 stream proxy (Y2-03)** — `docs/stream.md` with 23-row behaviour matrix (TCP/UDP relay, SNI routing, PROXY protocol, reload, preflight, UDP sessions), 4 benchmarks in `internal/stream/bench_test.go` (`BenchmarkTCPPassthrough` ~3.2 ms, `BenchmarkTCPParallel` ~3.3 ms, `BenchmarkUDPRelay` ~33 μs, `BenchmarkUDPAdmitAtCap` up to 254 μs for 10k sessions), 5-item limitation list, 6-row threat note, fuzz targets `FuzzReadHeader` in `internal/proxyproto/proxyproto_test.go` and `FuzzPeekSNI` in `internal/stream/fuzz_test.go`. UDP-churn soak test `TestSoakUDPChurn` added behind the `soak` tag. | [stream.md](docs/stream.md)

**Tracking docs**
- `docs/roadmap/README.md` — v1.30, year-completion checklists corrected: Year 1 is 11/11 GA, Year 2 is 9/9 GA; changelog row added.
- `docs/status.md` — v1.30, GA table now lists all 20 shipped features (including HTTP/3, WASM plugins, L4 stream); Beta section replaced with an "all GA" notice; soak tracking table updated with the 3 newest features.
- `docs/ga-push.md` — v1.30, obsolete Wave 2 and Wave 3 tables removed (consolidated into Wave 1); soak tracking table updated.

### Changed
- `docs/soak-evidence.md` — updated run-log with the 2026-07-01 smoke soak (proxy + udp-churn) verifiable artifact.

## [1.28.0] – 2026-07-03

### Added
- Goroutine-leak detection for the `internal/server` package (`goleak.VerifyTestMain`), plus a Windows CI test lane (lean + full) to catch platform-specific lifecycle bugs.
- Concurrency and negative regression tests: transcode rejects reflection against a non-reflective backend, WASM plugin reload-under-load, and concurrent admin apply/rollback.
- Plugin upload filename hardening: uploads must be a simple `<name>.wasm` (safe charset, no path separators/`..`), with a defense-in-depth check that the stored path stays inside the upload directory. Threat model documented in [docs/plugins.md](docs/plugins.md).
- Soak evidence log ([docs/soak-evidence.md](docs/soak-evidence.md)) with dated runs; CI and release soak jobs now upload a `soak-results` artifact so the ADR-0005 gate is verifiable.
- GA-evidence burndown table in [docs/status.md](docs/status.md) tracking the per-Beta-feature evidence bundle (matrix/bench/threat-note/fuzz/soak).
- Troubleshooting guide ([docs/troubleshooting.md](docs/troubleshooting.md)) and a first-run hint that points to zero-config mode when no `server.toml` is found.
- `internal/app` package with unit-tested composition-root wiring — scope/index/reload helpers and the runtime preflight (`wiring.go`), the admin-deps builder and view adapters (`admin_deps.go`), and the admin write-preflight gate sequence (`preflight.go`) — reducing `cmd/jul/main.go` toward a thin entry point (ADR-0007 testability follow-through).
- CLI JSON output schema documented in [docs/configuration.md](docs/configuration.md).
- `stale_if_error` configuration option in `[cache]` to extend the stale-serving window when a background revalidation encounters an upstream error (5xx or timeout). This protects clients from backend outages by keeping the cached response servable for the configured duration after a failed revalidation.
- Admin config diff support for `stale_if_error` changes in the Console.

### Changed
- `jul lint -json` now emits a stable schema: lowercase field names and a string `severity` (`"warning"`/`"error"`) instead of a numeric enum.
- `jul fmt` no longer emits reserved (`mail`) or empty top-level (`upstreams`, `stream`, `plugins`) tables in canonical output.
- Both configuration rollback endpoints (`POST /api/history/rollback` and the Console-facing `POST /api/config/rollback`) now route through a single `applyMu`-guarded write path, closing a read-modify-write race with a concurrent apply. A v1.1 fix had serialized only the first endpoint; the Console calls the second, so the race remained until this change.
- Split the two largest admin/config source files by concern to keep each under ~600 LOC: `internal/admin/api.go` (1214→502; extracted `api_status.go`, `api_history.go`, `api_wizard.go`) and `internal/config/validate.go` (1005→561; extracted `validate_location.go`, `validate_backends.go`). Behavior unchanged.
- Example configs (`examples/migrate/jul.toml`, `server.full.apps.toml`) no longer carry the empty `stream = []` / `mail = []` tables that `jul fmt` now omits.
- `docs/status.md` and `docs/roadmap/README.md` corrected: Console continuous panels status footnote now explicitly lists live log tail (shipped), WASM plugin manager (shipped with upload pending), and gRPC route designer (planned).

### Fixed
- Intermittent hang/timeout in the `internal/server` test suite under parallel load, caused by leaked keep-alive `persistConn` goroutines in the test HTTP clients.

## [1.27.0] – 2026-07-01

### Added
- Admin Console **WASM plugin upload** (`POST /api/plugins/upload`): validates WASM magic and version, enforces configurable size cap, writes atomically via `atomicfile`, broadcasts `plugin_uploaded` SSE event. Configurable via `[admin]` keys `plugin_upload_enabled`, `plugin_upload_dir`, and `plugin_upload_max_size` (defaults enabled, `./jul-data/plugins`, `32` MB). Set `plugin_upload_enabled = false` to disable the endpoint.

> **Note:** Default changed to `false` (secure-by-default) in v1.29.0 ([`internal/config/parser.go`](internal/config/parser.go)).

- Admin Console **gRPC route designer** (new Transcode panel): upload a compiled protobuf FileDescriptorSet (`.pb`) for inspection-only preview of the `google.api.http` annotations it declares, configure backend target / TLS / streaming / stream framing, then open the generated `grpc_transcode` route in the config editor for the standard Validate → Diff → Apply flow. The generated route exposes all methods from the descriptor set (per-method filtering is not supported). Cross-linked from existing `grpc_transcode` route detail drawers.
- Admin API endpoint `POST /api/transcode/descriptor-upload` parses uploaded descriptors and returns methods with HTTP bindings (no `grpc` build tag required on the admin side).

### Changed
- `docs/status.md`: Console continuous panels footnote updated — live log tail ✅ shipped; WASM plugin manager ✅ shipped; gRPC route designer ✅ shipped.
- `docs/roadmap/README.md`: Y2-09 row updated to reflect closed panel backlog (`.wasm` upload + gRPC designer both shipped); backlog is now empty.
- `docs/console.md` capability matrix: added gRPC-JSON transcoding row (Guided-create); Plugins row updated to include `.wasm` upload; API endpoint map updated with `POST /api/transcode/descriptor-upload`.

## [1.26.0] – 2026-06-30

### Changed
- Consolidated release notes. No new features beyond v1.0.0 (all foundation features were first introduced in v1.0.0 or earlier Betas).

## [1.0.0] – 2026-06-21

### Added
- First stable release of Jul.IA HTTP edge server.
- All foundation features declared GA — soak pending (see `docs/status.md`):
  - Core HTTP (static, proxy, FastCGI/uWSGI, vhosts, routing)
  - TLS + automatic HTTPS
  - Authentication (CIDR/Basic/JWT/forward-auth)
  - gRPC transcoding and passthrough
  - mTLS client auth
  - Console (operations cockpit)
- Full feature set with expanded descriptions:
  - Core HTTP server engine: static file serving, reverse proxy, FastCGI/uWSGI, virtual hosts, and routing (`exact`, `prefix`, `regex`).
  - TLS 1.2/1.3 termination with SNI certificate selection, HTTP→HTTPS redirect, and dynamic certificate selection at listener startup.
  - ACME automatic HTTPS (HTTP-01 and TLS-ALPN-01 challenges) with on-disk certificate cache and OCSP stapling — gated behind `acme` build tag.
  - mTLS / client certificate authentication with CA bundles, SAN verification, and CRL checking.
  - HTTP/3 over QUIC sharing TLS certificates, advertised via `Alt-Svc` — gated behind `http3` build tag.
  - h2c (cleartext HTTP/2) support for native gRPC clients without TLS.
  - gRPC-JSON transcoding (`grpc_transcode`) from compiled descriptor sets or server reflection — unary and streaming (server/client/bidi) with NDJSON and SSE framing modes — gated behind `grpc` build tag.
  - Native gRPC passthrough with trailers preserved and streaming frame flush — gated behind `grpc` build tag.
  - Two-tier response cache (memory L1 + optional disk L2) with TTL, `stale-while-revalidate`, Vary variant support, and admin purge endpoint.
  - Compression (gzip default; optional Brotli via `brotli` tag and Zstd via `zstd` tag) with Accept-Encoding negotiation, MIME allow-list, minimum size gate, and precompressed `.br`/`.gz` sidecar serving.
  - Token-bucket rate limiting keyed by client IP, request header, or JWT claim, with concurrent connection limiting per listener.
  - Authentication: CIDR allow/deny gates, HTTP Basic (bcrypt `htpasswd`), JWT bearer validation against JWKS endpoints (asymmetric only, `none` rejected), and forward-auth delegation.
  - WebAssembly plugin runtime via wazero with capability-gated KV store and outbound fetch, per-plugin memory/time limits, and panic isolation — gated behind `wasmplugins` tag.
  - L4 stream proxy (TCP/UDP) with TLS SNI passthrough routing and HAProxy PROXY protocol v1/v2 — gated behind `stream` tag.
  - Service discovery for upstream backends: DNS A/AAAA, DNS SRV (all builds), plus Consul and Kubernetes EndpointSlices behind build tags.
  - Web Application Firewall (WAF) with embedded OWASP Core Rule Set via Coraza — gated behind `waf` tag.
  - Secrets resolution (`${env:NAME}`, `${file:/path}`, `${secret:/path}`) with log redaction and `jul lint` detection of literal credentials.
  - Zero-downtime hot reload via SIGHUP, file watch, or admin API with generational handler swap, config preflight checks, and automatic listener rebinding.
  - Graceful shutdown with configurable timeout (default 30s).
  - Admin web console (`console` build tag) with live metrics dashboard, upstream health, certificate inventory, config history with one-click rollback, and setup wizard.
  - Prometheus metrics (`/metrics`) covering HTTP requests, cache events, compression, rate limiting, auth decisions, WAF events, upstream health, discovery errors, gRPC transcoding/proxy, plugin invocations, listener connections, stream connections, and certificate expiry.
  - OpenTelemetry tracing (OTLP gRPC/HTTP) with W3C tracecontext propagation, child spans for proxy, upstream, and cache operations — gated behind `otel` tag.
  - Structured logging (text/JSON) and pluggable access-log sinks (stdout, rotating file, syslog on Unix).
  - CLI: `jul lint` (validation + best-practice warnings, CI-friendly exit codes), `jul fmt` (canonical TOML rewrite), `jul run --serve/--proxy` (zero-config server), and `jul import nginx` (NGINX → TOML migration, gated behind `importer` tag).
  - NGINX config compatibility guide and migration example.
- Multi-architecture release binaries (Windows, Linux, macOS on amd64/arm64) in `lean` and `full` profiles.
- Docker image with distroless runtime.
- systemd and Windows service deployment assets.

### Security
- Comprehensive threat model in `SECURITY.md` with per-feature security notes.
- Request parsing hardening, header size caps, slowloris mitigation, HTTP/2 reset flood protection.
- Static file path traversal protection via `os.Root`.
- Admin listener loopback binding by default with bearer token authentication.
- Config snapshotting and audit logging for compliance.

### Changed
- Console v1 hand-written dashboard retired and replaced with v2 React/TS/Vite embedded SPA (~250 KB gz initial-route budget).

### Fixed
- gRPC transcoding streaming limits and strict framing for server/client/bidirectional RPCs.
- Cache disk-tier safety: atomic `0o600` writes, foreign-file isolation, lock-free eviction.
- gRPC transcoding passive health marking on backend-failure gRPC status codes.
- Console config patches are now atomic with audit fail-loud behavior.

## [0.9.0] – 2026-05-15

### Added
- Beta release of L4 stream proxy (TCP/UDP), WASM plugins, service discovery (Consul/K8s), WAF, and HTTP/3.
- Soak test harness and fuzz CI jobs.
- Benchmark harness for performance regression detection.

### Changed
- Stream proxy, WASM plugins, WAF, HTTP/3, and Consul/Kubernetes discovery promoted from experimental to Beta.
- TOML schema extended with upstream health checks, service discovery blocks, and plugin configurations.

- **Hot-reload admin admission policy (#158):** `admin.rate_limit_read_per_min`,
  `admin.rate_limit_write_per_min`, `admin.rate_limit_apply_per_min`, and
  `admin.max_event_conns` now publish live on an existing admin server. Per-client
  token buckets and shared event/log SSE leases survive reload, tighter policies apply
  to the first new admission without a quota reset, existing SSE streams are not
  force-closed when the cap is reduced, and versioned API 429 responses retain the
  `rate_limited`/`Retry-After` contract.
