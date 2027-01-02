# Changelog

All notable changes to Jul.IA are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Dates are in ISO 8601 format (`YYYY-MM-DD`).

## [Unreleased]

### Added

- Add process-local bounded observation and explicitly authorized forced member
  drain for published static HTTP maintenance intent; status records incomplete
  outcomes and never treats time elapsed as proof of zero traffic (#895).

- Configure an independent static fallback for a DNS or Kubernetes HTTP pool
  with `fallback_upstream`. See the [selection, trust and recovery
  guide](docs/upstreams.md#dynamic-http-fallback) (#894).

- Add a runnable Docker Compose example that publishes two existing apps through
  one Jul gateway with TLS, loopback-only Console access and recreation checks
  (#879).
- [`jul route-assert`](docs/cli.md#jul-route-assert) runs checked-in routing
  expectations against explicit candidate TOML in CI without starting Jul
  or resolving secrets (#878).
- Keep static upstream members idle as standbys with the `backup` member option:
  they are selected only when no primary is eligible, and the pool reports which
  group is serving. See
  [primary and standby members](docs/upstreams.md#primary-and-standby-members)
  (#886).
- Put a static upstream member into maintenance with the `maintenance` member
  option or **Apps → Drain** in the Console: it receives no new requests or
  retries while admitted exchanges finish, and reports state `maintenance` with
  its in-flight count. See
  [member maintenance](docs/upstreams.md#member-maintenance) (#877).

### Fixed

- Flag unsupported NGINX upstream `backup` options in plain import diagnostics
  and generated TOML comments (#884).
- Kubernetes discovery can opt into withdrawing all members of a named HTTP
  pool when a complete EndpointSlice list has no ready targets. The default
  still retains the previous set; failed refreshes never withdraw it. See
  [service discovery](docs/service-discovery.md#authoritative-empty-membership) (#885).

## [2.5.0] - 2026-12-29

The lean and full packages include the core traffic controls. The Console and
Wasm middleware are included in full. Ask Jul and Jul MCP are available from
source with the separate `askjul` and `mcp` build tags.

### Added

- Add named hard-capped download and upload pacing pools with independently
  opt-in reservation lending; see the [download](docs/download-pacing.md) and
  [upload](docs/upload-pacing.md) guides for configuration and examples.
- Preview and confirm reviewed managed-configuration adoption in the
  [Console](docs/console.md), with the base version, activation mode and
  outcome visible. The full demo includes named pacing and browser-agent
  policies (#871).
- Add an opt-in [Jul MCP HTTPS listener](docs/mcp.md#team-setup-over-https)
  for shared IDE deployments, with per-request OAuth access tokens and
  native read-only RBAC. The stdio modes remain independent.

- Configure [native browser-agent traffic policies](docs/agent-traffic.md)
  with Web Bot Auth verification, guarded network feeds, optional browser
  probes and decoys, trusted proxy/Wasm context, class limits and isolated
  alternate upstream routing. Traffic Controls shows verification coverage,
  policy actions and source refresh outcomes.

- Diagnose [HTTP/3 listener state](docs/http3.md#diagnose-a-listener) from
  CLI, API and Console. Distinguishes installed advertisement, local UDP
  bind and accept-loop failures, QUIC waits, and recent local TCP/HTTP/3
  observations without access logs. Cold-start UDP bind failures now keep
  TCP serving and clear `Alt-Svc`; reload staging remains fail-closed.

- Discover installed [native gRPC](docs/grpc-proxy.md#diagnose-a-native-grpc-call)
  and [L4 TCP/UDP](docs/stream.md#diagnose-tcp-and-udp-serving) scopes in
  Diagnose and read bounded admission, progress and terminal observations
  from the CLI, API and Console without access logs or active probes.

- Verify reviewed [WAF policy changes and exact recovery](docs/waf.md#verify-a-policy-change-and-exact-recovery)
  from Diagnose using terminal publication, native asset verification and
  independent live traffic evidence. Diagnose neither replays nor publishes.

- Diagnose process and inspection resource pressure and pre-HTTP listener
  connection waits [without a request ID](docs/diagnostics.md#diagnose-resource-pressure).

- Diagnose [discovery refreshes and serving membership](docs/service-discovery.md#diagnose-discovery)
  from the CLI, API and Console without making provider calls.

- Diagnose recent route authentication decisions, JWKS refreshes and guarded
  auth egress denials without access logs or a request ID through
  [CLI, API and Console](docs/auth.md#diagnose-route-authentication).

- Add [Jul MCP](docs/mcp.md) as a build-tagged stdio interface with an offline
  curated documentation search, bounded topic resources, a feature explanation
  prompt, and local build context. Connected mode adds live target resources,
  build compatibility, and opt-in route/cache diagnosis prompts and tools.

- Add [Ask Jul feature coverage](docs/ask-jul-coverage.md) (#804). For every
  shipped feature family it shows the builds that include it and the surfaces
  that expose it. It also gives the Explain, Diagnose, Propose and
  Apply/Verify level, with the native alternative where Ask Jul stops. Held-out
  Lean and Full questions now cover caching, WAF, WASM plugins, gRPC
  transcoding, routes, the importer and HTTP/3. CI fails when a new feature row
  or build capability has no family. It also fails when a gated family cites an
  embedded section that would be answered on a build without the feature.
  CI also fails when a family stops requiring a capability that every one of
  its features needs, or cites a case that never selects the family's
  sections. Lean builds now answer WAF and WASM plugin questions as
  `unsupported` and name the missing capability, including when the question
  spells the feature out ("Web Application Firewall"). Previously they
  answered from unrelated sections. A question that names a feature only to
  rule it out ("a reverse proxy without using either WAF or WebAssembly",
  "without enabling the optional WebAssembly plugins", "with no WAF or
  WebAssembly", "with WAF disabled", "with WAF not enabled", "with WAF and
  WebAssembly both disabled", "while leaving WAF disabled") still gets the
  supported answer. A feature wanted only if available ("HTTP/3, optionally
  with WAF") no longer blocks the answer and is named as missing, while one
  that is the subject ("How do I configure WAF if possible?", "How do I tune
  WAF rules if available?", "How do I install, configure and enable WAF if
  available?", "How do I start using WAF if available?") is still
  unsupported, an optional feature joined by "protected by", "in front of",
  "on top of" or "as well as" is optional too, including a leading optional
  phrase before the subject and a subject named as Jul; cue-led optional lists
  retain their previous lookup behavior, and a
  feature's words occurring apart ("a web server through a firewall") no
  longer name it. A curated question that also names a feature its sources
  do not cover ("start a reverse proxy with WAF") is gated like any other,
  a feature with no page of its own ("Kubernetes discovery") is reported as
  missing with the build's capability list, "no-WAF", "WAF-free" and "HTTP 3"
  are recognised, filler ("without having to enable WAF"), `&`/`/` lists and
  contracted negations ("when WAF isn't enabled") exclude a feature, an
  exclusion no longer changes the curated answer, Kubernetes discovery
  phrasings ("discover upstreams from Kubernetes", "EndpointSlices") are gated
  while "deploy Jul on Kubernetes" is not, a comma can start a new clause about a feature, and an
  excluded feature stays excluded in follow-ups until a later turn asks for it.
  "I don't have WAF enabled, how do I turn it on?" and "How do I keep the WAF
  off for /health?" ask about WAF rather than excluding it, while "get it to
  compress" or "add them to a pool" keeps the exclusion. DNS or Consul
  discovery on Kubernetes is not gated on `kubernetes`, "avoid ACME rate
  limits" and "Why is my browser not using HTTP/3?" ask about the feature, and "Optionally with zstd?" as a
  follow-up stays on the earlier topic. An excluded feature's pages are left
  out of the answer ("monitor latency without OpenTelemetry traces"), and
  "without Consul yet", "without Brotli first" or "without WAF protection"
  still exclude it, as does "without WAF using rate limits", while "avoid
  WAF false positives", "avoid WAF latency", "avoid WAF blocking uploads",
  "avoid ACME challenge failures", "without ACME downtime" or "without ACME
  failing" ask about the feature (a sentence, colon, semicolon or parenthesis
  ends that reading: "without ACME? Failing that, …" excludes ACME, though a list continues into a parenthesis that only extends it, "without WAF (or WebAssembly)", "without (WAF)", "(no WAF)", "(WAF disabled)", "(no WebAssembly plugins)", "(no WAF or WASM plugins)" or "(both WAF and WebAssembly disabled)" excludes what it names, "with WAF (if available)" keeps WAF optional, "(without WAF) and WebAssembly plugins" asks about WebAssembly, and a list continues past a sentence break for "nor" or "or" and a feature ending the sentence, while "without ACME? And HTTP/3 too?" asks about HTTP/3), "How do I serve HTTPS without ACME? Rate limits are a problem." answers on Lean instead of refusing over an HTTP/3 page, and "avoid a Consul dependency", "avoid WASM lock-in" or
  "avoiding Brotli during development" or "avoiding ACME bringing my own
  certificates" excludes it. Held-out conversations now cover a
  follow-up and a topic switch for each qualified family. CI replays them
  through `jul ask` and the Console API, which must match each other. A
  follow-up such as "Where do I see that?" after a cache bypass question now
  cites the observed cache decisions.

- Add a cache question to request diagnosis (#804, lab pilot):
  `jul diagnose --question cache`, `"question": "cache"` on
  `POST /api/v1/diagnose`, and a question selector in **Operations →
  Diagnose**. The finding shows the serving cache policy for the selected
  location and up to 8 recent sampled cache decisions for the exact path. It
  then reports `cache.disabled`, `cache.bypass_observed`,
  `cache.not_stored_observed`, `cache.stored_observed`, `cache.reuse_observed`,
  `cache.reuse_refused_observed` or `cache.no_evidence`. Decisions need
  `cache.decision_samples` and `cache:inspect`. Without `cache:inspect` the
  finding is `evidence.permission_denied` and still shows the policy. Each
  read is audited as `cache.inspect`, and `cache:inspect` is rechecked after
  the read, as native inspection does, so a revoked or changed authorization
  returns no decisions. With a request ID, only the decisions the cache made
  for that request decide the finding; samples for other requests to the path
  stay as context, and a request with none reports `cache.no_evidence`.
  A background refresh's decisions are marked as context and never replace
  the client's stale reuse, two requests sharing one ID report
  `evidence.ambiguous`, and the deciding decision always survives the
  8-decision cap. A decision decides only for a request with the same ID,
  method and listener; a `GET` diagnosed as `HEAD`, or the same ID on another
  listener, reports `evidence.ambiguous` with the samples kept as context.
  The listener binds by its resolved address, so an `${env:NAME}` `listen`
  correlates like the literal address without disclosing the value.
  Without a request ID, only a decision for the diagnosed method, listener and
  path decides. Decisions are bound to the path the client sent, so a
  location rewrite (`/legacy/` to `/api/`) correlates by the original path and
  the access log keeps that path privately for diagnosis. A path with escaped
  or non-ASCII characters (`/api/café`), or any escaped spelling of a plain
  path (`/app/%70age`), correlates by its decoded form, a `Host` with the
  listener port matches the bare host, a replacement stored or refused while
  a `no-cache` request validates is bound to that request, and
  the suggested `jul cache inspect` names it escaped. A decision made by
  the serving generation before a reload reports `evidence.stale_generation`.
  `stale_if_error` and other validation steps are context, not reuse, and
  `response_no_store` or `response_private` is named instead of the generic
  `capture_not_stored`; a range request's post-fill `range_bypass` reports the
  fill's outcome, including a non-200 fill, and `fill_lock_timeout` reports a
  request served from the origin uncached rather than a refused reuse. An
  event stream (`sse_bypass`) or a 101 answering a plain request (now
  `interim_response_not_captured`, previously recorded as `upgrade_bypass`)
  is reported as not stored after the lookup (or after the validation that
  preceded it), not as a skipped lookup. `jul diagnose` omits `question` unless `--question` is
  given, so it still works against a server without the cache question.
  The suggested `jul cache inspect` names the rewritten path when a location
  rewrites the request, where the cache keys and records it, and the Host
  and escaped path spelling the cache recorded the decision under, so the
  inspection shows the decision the finding cites. A decision on `/` (or a
  path with `*` or `//`) for a request with a query string is shown by
  inspecting the whole Host, because an exact URI cannot name the query, and
  so is a path no selector accepts (a backslash, an encoded control byte or a
  dot segment). A decision recorded under a Host with a trailing dot
  (`example.com.`) or a zero-padded port (`example.com:080`), which the router
  serves as `example.com`, is now read instead of reported as no evidence,
  and the check names the configured host rather than a spelling the
  selector refuses. A Host with an invalid port (`example.com:abc`), which the
  router sends to the default server, is no longer read as `example.com`, and
  a question asked for `example.com.` names `example.com` in its check even
  when no decision was read, while one asked for `example.com:18081` keeps the
  port the cache stored its entry under, also when diagnosis stops at a
  budget; a refused spelling's check says inspection may not list its
  entries, and a host only a wildcard server name covers gets no inspection
  check, also when diagnosis stops at a budget or the cache is unavailable,
  and no confirmation step tells the operator to inspect it. A path asked
  with dot segments or repeated slashes (`/app//page`) is read under the
  canonical path the router serves and the cache and access log record
  (`/app/page`), instead of reporting no decision, or an ambiguous record
  when a request ID is given. A server that redirects to HTTPS answers before
  canonicalizing, so its records keep the path as sent and a request ID still
  binds to them even when the published configuration is out of step with the
  serving one; the selection remains withheld.
  Each cache decision sample is now kept for its own 60 seconds: previously
  one timer cleared the whole buffer 60 seconds after its first record, so a
  decision recorded late in that window vanished early, and a wrapped buffer
  that partly expired could overwrite a newer record before an older one.
  When the shared 256-record buffer overwrites live records, inspection
  reports `decision_samples_overwritten` and a cache finding says a decision
  may have been dropped instead of claiming none was recorded.
  Request IDs may be client-supplied, so cache findings are `likely` at most.
  The Console sends the *Sent under* boot and serving version for cache
  questions too. In the Console, a cache finding hands off to
  Ask Jul with the cache decisions documentation topic. The finding stays in
  the browser. Route diagnosis is unchanged.

- Add a read-only request diagnosis (#792, lab pilot): `jul diagnose`,
  `POST /api/v1/diagnose` and **Operations → Diagnose** in the Console return
  one `jul.diagnosis.v1` finding. The finding separates the route that the
  serving generation selects, what the access-log tail recorded for one
  `X-Request-ID`, upstream attribution and
  the conclusion, and it names a native next check. It needs `status:read`,
  plus `observability:read` for request evidence, never `config:write`. It
  contacts no provider and sends no traffic. Targets appear in their published
  form, never with a resolved secret, and URL credentials are redacted. A
  route that header or query predicates or CORS preflight headers could change
  is reported as `route.indeterminate`. A withdrawn match is shown as
  `withdrawn`, without an upstream target. A lossy access-log path or host
  match is reported as `evidence.ambiguous`, and the copyable request is
  shell-quoted. If target
  redaction prevents comparing the intended URL, `simulation.intent` is
  `unknown` and Diagnose draws no conclusion; a matching configured pool name
  remains comparable.
- Add observed upstream attribution to request diagnosis (#792 G3, lab
  pilot). The Operations access-log tail entry gains `generation`, up to 4
  ordered `attempts` (backend, outcome, status), `attempts_total`,
  `attempts_truncated` and `responder`. Stdout, file and syslog records are
  unchanged. `jul diagnose` and the Console list each attempt and the upstream
  that responded, compare them with the simulated route, and add the finding
  `route.selection_observed`. A Jul-generated error names no responder. A
  record from another generation is `evidence.stale_generation`, and a
  truncated, contradictory, secret-masked (`***`) or older record leaves
  attribution `unknown` or `unattributed`. **Format-contract addition** for
  consumers of `GET /api/observability/logs` and `jul.diagnosis.v1`.

### Security

- Require Go 1.27.5 for source builds and update `golang.org/x/net` to v0.64.0
  to pick up upstream security fixes.
- Update the Console development dependency `cross-spawn` to 7.1.1 for
  GHSA-w3gc-668g-rf8f (Windows command injection through eslint's process
  launcher). Build-time tooling only; no runtime or shipped asset change.

### Changed

- Update Coraza to v3.9.0, quic-go to v0.67.0, and Prometheus common to
  v0.75.0 (#862). Review the [Coraza upgrade notes](docs/waf.md) for URI and
  regex matching, multipart limits and audit behavior. Custom
  `SecResponseBodyMimeType` directives append to the inspection list. Use
  `SecResponseBodyMimeTypesClear` first to replace it.

- Keep Git hooks local and incremental: pre-push checks changed Go packages,
  safely skips incompatible optional lint or Python tooling, and the legacy
  pre-commit install script delegates to the canonical staged-gofmt hook.
  The full documentation scan is explicitly opt-in; repository-wide, platform,
  coverage, and integration checks remain in CI.

### Fixed

- Support [download pacing](docs/download-pacing.md) with Wasm middleware on
  static and HTTP proxy routes, including successful plugin responses.
  Preserve HTTP/2 framing and `Content-Length` across pacing grants (#871).
- Serve Console Overview from live runtime snapshots so polling can continue
  when the source configuration is unavailable. Reflect high response latency
  in Console health and improve certificate alerts, keyboard interaction, and
  Diagnose layouts (#872).
- Route Tester (`POST /api/routes/test`, `POST /api/v1/routes/test`) and
  `GET /api/v1/config/export` no longer claim to evaluate the running
  configuration. They read the configuration source, as before, and now return
  an additive `provenance` object (`saved_configuration` under managed
  authority, `configuration_source` under file-owned authority, with
  `source_version` and the comparable `serving_base_version`, both raw
  configuration revisions of unresolved configuration). The Console
  shows it beside every route-test result and warns when the source is not the
  serving configuration (#807).

## [2.4.0] - 2026-12-03

### Added

- Add process-only effective-version identity for synthesized
  `jul run --serve` and `jul run --proxy` configurations when the protected
  platform-default key is verified absent and the listener is an explicitly
  numeric loopback address. This does not write key or identity state;
  configured serving, non-loopback listeners, and established-state recovery
  still require the protected key. The preceding v2.3.1 binary predates this
  behavior.
- Add opt-in process-wide response pacing for eligible static and non-gRPC
  proxy GETs, with route-level opt-in for proxy POST responses on the same
  budget. It charges content-encoded bytes accepted by Jul's downstream
  writer, not network emission; it does not guarantee a physical link rate.
  The 130/130 constrained-link matrix is recorded against an earlier #764
  feature head, not as production or release-candidate qualification.
- Add an independent, flat process-wide upload budget for opted-in POST, PUT
  and PATCH bodies on non-gRPC proxy routes. The merged #772 qualification
  records 15/15 loopback scenarios, including 2 GiB transfers over HTTP/1.1,
  HTTP/2 and HTTP/3 with matching hashes, exact accounting and zero refusals.
  This is lab evidence, not production ISP/NIC qualification; hierarchical
  sub-pools and borrowing remain outside this release (#769).
- Add Beta process-local application quotas with fixed traffic-class
  allocations, verified-principal and attributed-CIDR classification,
  operation limits, observe/enforce modes, Console controls and a
  provider-free example (#745). Local workload evidence is limited to its
  recorded WSL setup; production/staging, remote-network and
  production-upstream qualification remain open.
- Add Beta early attempt admission and reserved-slot policies, plus hard
  per-operation HTTP concurrency ceilings and Console utilization (#746).
  Local workload evidence is limited to its recorded setup; the application
  still owns database-work bounds, and production/staging and managed-edge
  qualification remain open.
- Add opt-in application-outcome classification (`retry_on` and pool-scoped
  `circuit_on`) for selected HTTP statuses across reverse proxy, forward-auth
  and JWKS. Defaults preserve transport-only behavior; passive outlier ejection
  (#522) remains separate.
- Add WebSocket Extended CONNECT on HTTP/2 and HTTP/3 frontends with
  HTTP/1.1 backend adaptation (#435), and opt-in native HTTP/3 WebSocket
  upstreams (#742). HTTP/2 advertisement remains a process-wide startup
  opt-in; native HTTP/2 upstream support remains deferred under #741.
- Add opt-in Beta ACME DNS-01 issuance and renewal using RFC 2136/TSIG (#433).
  BIND/Pebble evidence covers issuance, renewal and TXT cleanup. Public
  Let's Encrypt staging issuance and renewal have not been run because no
  authorized disposable zone was available; DNS-01 is not production-qualified
  or GA.
- Add `jul help` as an intent-grouped, two-level CLI guide that does not load
  configuration, credentials or endpoints (#760). Add a safe, runnable
  NGINX-to-WAF README demo (#773) and a minimal loopback `server.toml` example
  to the README (#775).

### Fixed

- Prevent `config:apply` and preflight errors from disclosing resolved DNS-01
  and other referenced secrets (#738). Make `jul check`, `jul --check`, and
  offline WAF policy compilation read-only on disk and redact resolved
  `${env:...}` / `${file:...}` values in text and JSON diagnostics (#758).
- Update Console dependencies for published security advisories, including
  React Router, `cross-spawn` and `minimatch`; fix a WebSocket relay test race
  (#771).
- Bundle `LICENSE` in release archives, pin packaged README documentation links
  to the source SHA or release tag, and validate staged archive links before
  attestation (#774).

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
    exchange tracking, and constituent-reason `keep_open_entries` eligibility
    (overridden by any mandatory tightening, withdrawal, or removal).
  - **Per-request client-certificate policy re-check (#563, #642):** re-evaluates
    `r.TLS` on every HTTP/1.1, HTTP/2, and HTTP/3 request against the listener's
    current published `clientAuthBundle` (`mode`, CA pool, CRLs, and `verify_san`)
    and the location's current `require_client_cert`, denying invalidated
    certificates with `403 Forbidden` per stream without closing shared
    connections.
  - **Owned H1 upgraded sessions (#562):** owns both transport legs of `101
    Switching Protocols` upgrades with `#284` exactly-once admission release,
    serialized frame-boundary writes, unmasked `Jul -> client` RFC 6455 Close
    (`1008 Policy Violation` on narrowing; `1001 Going Away` on shutdown or
    listener removal), masked `Jul -> upstream` Close, RFC 6455 §7.1.4
    `graceful_count` (completed Close handshake only) vs `forced_count` (EOF
    without reciprocal Close, mid-frame timeout, or `2s` cutoff), and forced
    socket closure for non-WebSocket opaque `101` upgrades.

- Application sharing intent and guarded audience changes (#641 / `SHARE-01A`,
  ADR 0026 Decision 2, `docs/specs/application-sharing.md` §4.3, §4.5, §9.4,
  §9.5): adds optional per-location `[servers.locations.sharing]` (`mode`:
  `preview | private_network | restricted | public`, `audience_label`, and
  `external_enforcer` rendered only as `"declared by the operator, not verified by Jul"`,
  requiring `route_id` on the same location and classified `hot_reload`); sparse
  typed operations `location_set_sharing` and `location_clear_sharing` refusing
  routes without a literal `route_id` before any side effect; lint and plan
  intent findings (`intent_restricted_unenforced`, `intent_private_bind_too_wide`,
  `intent_preview_not_loopback`, `intent_public_has_checks`,
  `intent_checks_bypassed`, `intent_restricted_cached`, and
  `cache_shared_across_entries`); bounded, paged `serving`- and `saved`-layer
  sharing projections (`GET /api/sharing` and `GET /api/sharing/value`);
  `§9.5` audience-delta classification (`unchanged`, `metadata_only`,
  `narrowed`, `widened`, `uncertain`) with `RR11` secret-reference disclosure
  precedence, `SD-14` WAF rules, and normative host-dispatch expansion;
  Console read-only intent display and explicit widening acknowledgement before
  apply; and `§9.4` process-keyed HMAC-SHA-256 postcondition production and
  evaluation (`POST /api/sharing/postcondition/evaluate` and `jul postcondition`).

- Accepted application-sharing contract for #580 (SHARE-01):
  [specification](docs/specs/application-sharing.md),
  [ADR 0026](docs/adr/0026-application-sharing-contract.md) and a
  [design review packet](docs/reviews/2026-10-18-580-application-sharing-design.md).
  It defines a derived sharing view, four access modes, trust and evidence
  contracts, the withdrawal promise, three reference fixtures, a protocol
  matrix, and measurement and usability contracts. It also selects two bounded
  follow-up tranches: declared intent with guarded changes (#641), and complete
  withdrawal with #563/#562 (#642). Design only: no runtime, configuration, API,
  Console or maturity change. Known limitations and mTLS notes now state that a revoked client
  certificate still passes `require_client_cert` on an already-open connection.

- Alpha offered-ALPN TCP passthrough routing (#434): ordered exact-SNI/wildcard
  rules reuse bounded ClientHello inspection and existing stream pools/reloads;
  backend TLS negotiation remains end-to-end. Config, lifecycle, API and Console
  preservation are aligned. HTTP/3/QUIC are excluded. NGINX ALPN maps remain
  explicitly blocking because comma-joined offers are not exact opaque tokens.

- Opt-in Option A range-aware response caching (`[cache].range_enabled` and
  `[cache].max_ranges`, #442, ADR 0024): when enabled (`range_enabled = false`
  by default to preserve D05 bypass), satisfies single byte-range `GET`
  requests (`206 Partial Content` and `416 Range Not Satisfiable` with
  `Content-Range: bytes */length`) from complete cached representations in
  memory or on disk using 32 KiB pooled `io.SectionReader` streaming without
  body-sized heap allocation, enforces RFC 9110 §13.1.5 strong `If-Range`
  entity-tag and HTTP-date (`IMF-fixdate`, `RFC 850`, and `asctime`) comparison,
  coordinates (and when `lock = true`, coalesces) complete-object origin fills on
  eligible cold range misses while preserving original `Range`/`If-Range`
  headers on fallback, bounds range parsing via `max_ranges` (default `1`, max
  `16`), exports bounded `jul_cache_range_requests_total{outcome}` metrics, and
  classifies NGINX `slice` and `proxy_cache_max_range_offset` as blocking across
  `http`, `server`, and `location` scopes.

- Disk-streamed large-object cache capture and serving (`[cache].max_entry_size`,
  #525 Part 2, ADR 0023): decouples the maximum cacheable response body size
  from `memory_max_size` when `disk_path` is enabled (up to `disk_max_size`,
  defaulting to `memory_max_size` when unset or `0`, hot-reloadable). Responses
  larger than `memory_max_size` and within `max_entry_size` stream directly to
  same-directory temporary files during origin transfer (both declared
  `Content-Length` and unknown-length chunked spills) without body-sized heap
  allocation, publish atomically in the `JULDCH02` trailer-framed disk format
  with metadata-only lookup and startup rehydration, enforce a concurrent
  temporary-disk capture budget bounded by `disk_max_size`
  (`jul_cache_capture_skipped_total{reason="budget"}`), and stream disk-backed
  cache hits in 32 KiB chunks under reference-counted active-reader file leases
  that survive concurrent eviction, invalidation, purge and replacement.

- Opt-in cold-miss cache fill locking (`[cache].lock` and `[cache].lock_timeout`,
  #525 Part 1): coalesces concurrent cold misses per cache key so one leader
  fetches and captures from the origin while compatible waiters block up to
  `lock_timeout` (default `5s`), then re-evaluate lookup, `Vary`, freshness and
  shared-cache `Authorization` rules before reuse. Timed-out waiters fall
  through to an uncached origin fetch without competing cache publication;
  non-cacheable responses, origin errors, capture skips, early EOF and
  cancellations release waiters promptly. Exports bounded
  `jul_cache_fill_locks_total{outcome}` metrics and maps NGINX
  `proxy_cache_lock` / `proxy_cache_lock_timeout` as approximated while keeping
  `proxy_cache_lock_age` blocking. Range-aware caching (#442) remains separate.

- Optional external Console OIDC authentication (#441): one discovered provider,
  Authorization Code + PKCE S256, bounded HttpOnly sessions, exact subject/group
  mapping into existing Jul RBAC, CSRF protection, local logout, audit and local
  token recovery. Audit persists captured provider, principal, effective role
  and concrete permissions across JSON/CSV exports and the durable sink.
  Authentication-policy Publish invalidates prior sessions.
  Beta; provider evidence is explicit, Meta's current discovery is
  unsupported, and application sharing, SAML/SCIM and generic provider API-token
  authentication remain outside scope. NGINX migration is unaffected.


### Fixed

- WASM plugins: slow but valid uploads no longer fail with `500` on a
  body-reading plugin (#699). For a module that imports `read_request_body`
  (either ABI), Jul now reads the body, bounded by `max_request_body`, before
  acquiring an instance, so upload time no longer counts against `timeout` and
  no instance is held while the body arrives. Host function signatures are
  unchanged. Preparation failures answer `500 plugin error` without a guest
  call and are counted in the new
  `jul_plugin_request_body_failures_total{plugin,reason}`. Retiring a plugin
  aborts body reads in progress per request or stream (the WAF response
  interceptor now forwards read deadlines), and a request no longer
  acquires from a closed plugin (previously counted as a panic).
  **Behaviour change:** a module that reads the body only on some branch is
  prepared on every request. Its early rejections wait for the body, and a body
  over its `max_request_body` answers `500` even on a branch that would not have
  read it. Concurrent body-reading requests × `max_request_body` is no longer
  limited by `max_instances`; an aggregate bound remains #700.

- Reloads no longer keep retired handler generations in memory (#709). The
  exchange registry's retirement history kept each closed exchange's request
  context, and for 101 upgrades its upstream leg. That pinned the old
  generation, including plugin instances and guest memory, for up to 32
  further reloads. Under frequent reloads with WASM plugins, this could
  exhaust memory with no inspection bytes held. Responses and streams aborted
  by retirement still end with a client-visible error, as designed.

- Route selectors now count declaration order across matching server blocks
  (#643). Console edits use the projection revision. Old cross-block selectors
  and batches that could shift later ordinal targets are refused before writes;
  refresh cached Console/API projections after upgrading.

- Upgrade quic-go from v0.63.0 to v0.64.0 for HTTP/3 header-buffer allocation
  hardening and QUIC congestion/recovery, MTU and path-validation fixes. Go
  1.27.2, qpack v0.6.0, TLS policy and disabled 0-RTT remain unchanged. Pinned
  h3spec still reports 42/49 with the same seven exact temporary exceptions
  under #569; the upgrade does not establish full HTTP/3 RFC conformance.
  See the [compatibility and validation review](docs/reviews/2026-10-18-quic-go-v0.64.0.md).

- Drain the complete retained-metrics summary in the short soak reproduction
  smoke gate, preventing a successful early grep match from causing SIGPIPE
  (exit 141) under pipefail; producer failures still fail the gate.

- Reconcile completed documentation/Console hardening and the three bounded
  post-GA contracts in roadmap and limitation notices. Link the planned verified
  application recipes (#613), mixed public/private isolation and concrete
  resource/value evidence into the sharing sequence. This is documentation and
  backlog preparation; no sharing feature, runtime or maturity change.

- Propagate fuzz package/target discovery failures instead of reporting a false
  smoke pass, and include WAF in the local benchmark default. Check both
  harness defaults against the existing full profile and retain retry policy;
  add actual-command failure/profile regressions (#605).

- Preserve public credential IDs in audit CSV with an appended column, and
  record anonymous authentication rejections through the existing audit owner
  without credential/request data (#602). Retain response, authorization,
  admission and durable-sink contracts; add real-route and JSON/CSV regressions.
  Project credential-free open-mode audit/history as anonymous with no token ID,
  preserving internal control/idempotency keys and valid legacy attribution.

- Reject failed, empty or interrupted HTTP load-generator profiler captures;
  retain complete existing files and remove partial downloads. Report capture
  outcomes separately from traffic, preserve TLS verification and exit with
  failure when any required snapshot is missing (#598). Add explicit-file
  race regressions and include the tool in complete changed-Go coverage and
  the normal Codecov upload. No release package or soak result is changed.

- Recheck known Console grants in already-open rollback, live config apply and
  restart-staging confirmations. Disable denied confirmation with a permission
  explanation, preserve submitted outcomes, and require explicit confirmation
  after grant recovery (#595).
- Read complete TCP load-generator echoes across fragmented replies and verify
  their contents. Report successful rounds separately from failed connections
  and compute the connection success rate with consistent units (#594).

### Verification

- Complete criterion 5 for exactly routing/CORS, generic resilience and
  auxiliary egress under #590: eight continuous hours on the unchanged full
  v2.2.0 package, zero unexpected workload failures and all declared resource/
  phase/leak limits met. Retain the original collector's sample-count failure
  and review 37 authorised read-only same-process supplemental scrapes against
  unchanged thresholds. Publish bounded sanitised evidence/digests, correct
  sampler deadline drift and add rejection/scheduling/fixture regressions.
  These three rows become GA/soaked; all other rows, packages/tags and historical
  evidence are unchanged.

- Enforce Console coverage floors for configuration, history and the API client,
  plus individual core apply-panel/reducer floors. Local console-check now runs
  the same coverage gates as CI, preserving the existing global 58% statement
  floor. Add meaningful network-boundary/UI regressions and independent gate
  violation evidence; retain per-file/area reports and reject missing targets.
  No gateway or Console runtime behavior, dependency, maturity or Go coverage
  gate changes.

- Reconcile nine original D11 Console/API/CLI rows and the related active
  Console guide. Correct token/permission/current-vs-future, embedded build/CSP,
  patch method and terminal-history claims. Reuse #517 coverage proof with its
  actual source; link selected confirmation/audit corrections separately.
  Preserve local AF_UNIX failures, historical plans and human-review boundary.

- Reconcile 24 original D11 protocol/security/plugin/observability rows against
  current owners and bounded tests. Correct audit retention, access-log schema,
  backend trust/retry and affinity consumers; distinguish historical ADR design
  baselines from current delivery. Add a real-consumer semantic drift regression.
  No Go runtime, public vision, maturity or long-soak change.

- Reconcile the D11 deployment consumers with #516's original controlled-CI
  evidence. Correct existing-mode preservation, terminal history degradation,
  file-owned restart behavior and log rotation/retention claims. Preserve
  original package/native executions and private-PKI/shared-kernel/ACL limits;
  no fresh seven-journey campaign or runtime change.

- Begin D11's source-backed documentation certification with a frozen 230-row
  inventory and one-to-one dispositions for 31 of the 112 unreviewed rows.
  Correct configuration workload, authority-transition and connection-continuity
  claims without changing TOML values or runtime behavior; retain environment
  failures and separately filed fixture/UI defects. Other areas and the required
  maintainer reviewer spot-check remain separate.

- Add seven sequential GitHub CI deployment journeys for unchanged v2.2.0
  packages/frozen Docker source: hardened systemd WASM with private-chain trust,
  routed client and firewall rejection/recovery; pre-existing Windows ACLs;
  routed Docker TLS/admin/healthcheck and recreation persistence; actual Windows
  service AF_UNIX proxy/failure/recovery; registry/explicit MIME and gzip
  responses; then reconciliation of existing native macOS and twelve-profile
  archive evidence. Retain source-bound raw reports, failed attempts and lab
  limits. Fix Windows backend and registry-cleanup fixtures and explicit TLS
  minima in trust tests. No runtime, maturity, soak or coverage-floor change.

## [2.2.0] - 2026-10-12

Published at 2026-10-11T23:49:52Z from immutable source
`b12e051139f652b400cff37d9f063f5637a7d550`; all twelve actual packages passed
six-host native verification. See [published verification](docs/release.md#published-v220-verification).
Darwin packages now require macOS 13+ (Go 1.27.2). Seven exact inherited
HTTP/3 exceptions remain tracked by #569; this is not full RFC conformance.
See [release preparation](docs/release-candidates/v2.2.0.md) for upgrade,
rollback and coordinated advisory-disclosure requirements.

### Changed

- Reduce route-cache hit overhead with bounded immutable policy-digest reuse
  and allocation-free Vary guard scans. Normalize server identity once per
  route batch and remove formatted framing during matcher compilation, keeping
  persistent scopes/proofs and all eligibility checks unchanged (#673).

- Independently promote the existing bounded routing/CORS, resilience and
  auxiliary-egress contracts under #527 to GA with post-GA soak explicitly
  pending. No new long-running soak or overall-coverage target. Apps now exposes
  effective resilience limits, live admission pressure, circuit states and retry
  allowance through the existing API; expert editing remains the Config path.

### Release Verification

- Verify actual twelve-platform/profile downloads, checksums, embedded source
  identity and signed provenance/SBOM, then native startup and v2.1.0
  upgrade/rollback. The normal release smoke gate is retained; historical
  measurements are not relabeled as new soak evidence.

Post-publication documentation and delivery-status reconciliation, plus the
post-v2.1.0 audit remediation below. None of this is part of the immutable
v2.1.0 tag or its packaged READMEs.

### Added

- Bounded HTTP health-check `headers` with secret references and `host` for
  HTTP Host/gRPC authority, independent from backend TLS identity; reload-owned
  snapshots and write-only Console header editing (#524).
- Runnable HMAC-SHA256 signed-URL WASM reference and Go signer, with GET/HEAD,
  expiry/skew/lifetime bounds, canonical paths, rotated keys, denial tests and
  host wall-clock support for WASI guests (#520).

- **Faithful common NGINX idioms (#523).** Shared response-time expiration for
  plain positive, zero and negative durations, with NGINX status gating,
  dynamic Expires and cache-storage isolation. Configurable global/server/location
  MIME tables and fallback types complete the override capability absent from
  #510's built-in-media tranche. The importer translates scoped MIME/expiration,
  static gzip types, positive server body limits and immediate proxy flushing,
  recognizes the complete WebSocket upgrade trio, and omits ordinary default
  fields with a canonical round-trip guard. Modified/@time/variable expiration,
  application-outcome retry and cache-lock forms remain blocking. Includes retain
  bounded content-based assessment. Console Status, runnable configuration,
  generated contracts, corpus goldens and pinned NGINX comparisons accompany the
  change; no released tag or maturity status is changed.

- **Console generation retirement visibility.** The Status view shows
  graceful and forced resource-retirement totals since process start from the
  existing collector. The stats projection distinguishes zero from unavailable;
  displayed totals reset with the process instead of accumulating across
  restarts. The card explains forced-cleanup semantics and links to lifecycle
  documentation. Aggregate counts cannot identify a reload; no new collector,
  configuration, timestamp, historical chart or session-lifecycle feature.

- **Long-lived connection lifecycle evidence (#519).** Document the named-test
  reload, forced-retirement, shutdown, mTLS/CRL and `send_timeout` matrix for
  HTTP/1, HTTP/2, WebSocket, SSE, native/transcoded gRPC and L4. Real-client
  tests distinguish retained proxy streams from owned transcoder cancellation,
  and prove that a revoked client's established TLS stream can continue while
  new handshakes are rejected. Wire the existing bounded graceful/forced
  retirement counter exactly once at resource cleanup, excluding aborted
  reloads. Forced means resource retirement after grace expiry, not universal
  stream termination. Connection age and proper upgraded-session draining remain
  deferred; the separate Console follow-up exposes process totals. Connection
  policy and maturity are unchanged.

- **Opt-in route HTTP metrics and chart (#521).** Startup `route_label` adds
  durable route IDs to request, latency and response-byte families, preserving
  default schemas. Enabled host labels are configuration-bounded. Publication
  prunes retired series while lifetime Console totals stay independent. Status
  and selected-route RED/bytes charts are included. Beta, merged on main;
  release publication remains pending.

- **Downstream write-inactivity timeout (#518).** Optional server and location
  `send_timeout` bounds stalled output without imposing a response lifetime.
  HTTP/1.1 tracks partial connection progress, including informational headers
  and final chunks/trailers; HTTP/2/3 retain documented per-stream operation
  bounds that may expire during a single large progressing write.
  Location omission inherits; explicit zero disables. It is handler-rebuilt
  on reload and covers HTTP/1.1, HTTP/2 TLS/h2c and HTTP/3. Absolute
  `write_timeout` remains a separate cap; hijacked WebSockets are excluded.
  Explicit server/location NGINX settings translate with corpus coverage.

- **RFC 9213 `CDN-Cache-Control` (#540).** Valid, non-empty Structured Fields
  policy controls Jul's shared cache instead of generic `Cache-Control` and
  `Expires`; malformed or empty fields fall back. No custom Jul header or
  `Surrogate-Control` alias is introduced. Forwarding, auth, Set-Cookie, Vary,
  range BYPASS and cache lifecycle boundaries are retained. NGINX migration
  documents and tests the resulting origin-policy difference.

- **Scheduled protocol conformance lane (#513).** A weekly, non-blocking
  workflow runs h2spec, h3spec, Autobahn|Testsuite, `http-tests/cache-tests`
  and an ambiguous-framing corpus against the full-profile binary, with an
  allow-list that requires a rationale and an issue for every known
  deviation. See `docs/security-testing.md`.

### Security

- **Configuration comparison confidentiality (#645):** raw, typed, history and
  adoption previews now require `config:raw` alongside their existing action
  permission, preventing hidden-value equality disclosure through diffs,
  lifecycle fallback, no-op flags and raw-version metadata. Successful DTOs and
  actual apply/CAS semantics are unchanged. Writer-only roles need administrator
  review or an explicit raw grant; remote CLI rollback/adoption also preview.
  Console comparison drafts are memory-only and cached privileged state is
  cleared on credential or permission changes. Existing stored drafts are
  discarded. See `docs/admin-api.md` and `docs/compatibility.md`.

- Include the scoped admin diagnostic/readback confidentiality corrections
  from #514. Both verified advisory records identify v2.2.0 as the first
  patched release; disclosure follows actual fixed-package verification.

- **Go HTTP security updates.** Pin Go 1.26.9 and x/net v0.60.0 for the
  published HTTP/1 CONNECT desynchronization and HTTP/2 HPACK, flow-control,
  framing and window-update fixes. The Docker builder uses the matching
  verified image digest; current-toolchain WASM fixtures are regenerated.
  No protocol-policy, vulnerability-gate or compatibility baseline is lowered.

- **Admin-plane hardening and review continuation (#514).** Scoped readback,
  content-free diagnostic projections and no-clobber metadata editing are
  strengthened; shared JSON responses prohibit storage. Accepted upload and
  cache-purge operations have principal-attributed, content-free audit events.
  The Console gains checked action/transport inventories. Private disclosure
  records remain separate; this installment does not certify the full audit.

- **Admin route-policy drift guard (#514).** Dedicated lean/full security
  lanes now require explicit permission and transport declarations for every
  registered admin route, check negative requests through the real middleware,
  and reject out-of-catalog registrations. A dated partial review records the
  evidence and remaining line-level scope; no runtime behavior or maturity
  changes, and #514 is not closed by this installment.

- **Console build-tool dependency patched.** Pin transitive `source-map-js`
  to 1.2.2 for GHSA-68fv-2mgg-jv7q (CVE-2026-93749), preventing indexed
  source-map offsets from causing event-loop denial of service. The console
  dependency audit and coverage gates remain unchanged.

### Fixed

- Secret resolution now traverses struct-valued maps, including plugin declarations,
  so plugin config env/file references resolve and enter redaction state (#520).

- **Configuration watcher shutdown.** `Serve` now cancels and joins its
  file-backed configuration watcher before returning. Notification channels
  close after the backend event stream ends, so watcher teardown cannot
  outlive the owning runtime and overlap subsequent filesystem work.

- **Admin profiler request-generation policy (#514).** The profiler enabled
  gate uses the same captured admin generation as authentication and admission.
  New requests see policy updates; already admitted requests keep their
  original policy. The `admin:manage` requirement is unchanged.

- **RFC 9111 freshness metadata (#540).** Invalid or repeated `Expires`
  cannot become fresh through permissive date parsing. `Age` uses the first
  list member/field line, accepts only unsigned decimal digits, ignores
  malformed values, and saturates overflow. `s-maxage` enforces validation
  after expiry rather than letting configured stale windows override it.
- **Conformance evidence (#539/#540).** Wildcard allow-list entries become
  stale when all covered targets pass. Reports distinguish upstream required
  cache cases from Jul's custom checks. HTTP/2 residual explanations now
  distinguish Go's fail-closed `400`/SETTINGS behavior from an h2spec frame-size
  assumption; no HTTP/2 runtime architecture change is made.

- **Ambiguously framed HTTP/1.x requests close their connection (RFC 9112
  §6.3).** A request carrying both `Transfer-Encoding: chunked` and
  `Content-Length` kept the connection open, so bytes after the chunked
  terminator were served as a second request; behind a front proxy that
  frames by `Content-Length` that is request smuggling. The same held for an
  HTTP/1.0 keep-alive request whose `Transfer-Encoding` net/http discards.
  Jul now closes the connection after any chunked HTTP/1.x request and after
  an HTTP/1.0 request with a body method and no `Content-Length`; ordinary
  keep-alive and pipelining are unchanged. Found by the ambiguous-framing
  corpus of the conformance lane (#513).

- **`HEAD` through the reverse proxy works again and no longer marks backends
  down (#534).** Since v2.0.0 the proxy treated a HEAD response's empty body as
  a truncation of its `Content-Length`, so every proxied HEAD failed (empty
  reply on HTTP/1.1, `RST_STREAM` on HTTP/2) and counted as a backend failure;
  `max_fails` HEADs took a healthy backend out of rotation. Responses that
  carry no content (HEAD, 1xx, 204, 304) no longer owe a body length, in the
  HTTP proxy, the native gRPC proxy and forward-auth. Found by the h2spec
  baseline for the conformance lane (#513).

- **A bad client request body no longer counts against the backend.** When
  the body streamed to a backend could not be read (malformed chunked framing,
  over `client_max_body_size`, or cut off by the client), the proxy recorded a
  backend transport failure and answered `502`, so `max_fails` such requests
  took a healthy backend out of rotation. The attempt is now attributed to the
  client (new reason `client_request_body`): `400`, or `413` over the size
  limit as documented, backend health untouched, no retry. Found by the
  ambiguous-framing corpus of the conformance lane (#513).

- **On-the-fly compression weakens strong `ETag`s (#504).** A compressed body
  carried the origin's strong tag unchanged, so one strong validator named two
  byte sequences (RFC 9110 §8.8.1, §8.8.3.3). A resumed download (`Range` plus
  `If-Range`) could receive identity bytes and append them to a gzip partial
  file. Compressed responses now carry `W/"<tag>"`, as NGINX has since 1.7.3:
  `If-None-Match` still revalidates, and `If-Range` falls back to a full `200`.
  Weak, absent and uncompressed tags are unchanged.

- **HTTP/3 honours the listener limits (#507).** The QUIC listener ignored
  `max_header_bytes`, `idle_timeout` and `max_conns`, so HTTP/3 clients could
  send larger header blocks, hold idle connections indefinitely and exceed the
  connection cap that TCP enforced. All three now apply to HTTP/3 (including
  hot-reloaded `max_conns`), and 0-RTT is disabled explicitly rather than by
  library default. `read_header_timeout` has no HTTP/3 equivalent; this is now
  a documented limitation.
- **The WASM engine is reported truthfully (#508).** The docs and threat model
  said plugins ran on a pure interpreter, but wazero selects its compiler on
  amd64/arm64. Jul now picks the engine explicitly: the compiler where the CPU
  and the kernel allow executable memory, else the interpreter (for example
  under systemd `MemoryDenyWriteExecute=yes`). The chosen engine and reason
  appear in the startup log, `GET /api/plugins` (`engine`), the status detail
  and `jul doctor` (`SYSTEM_RUNTIME`).
- **Container build matches the supported toolchain (#509).** The Dockerfile
  built with Go 1.27 while `go.mod` pins 1.26.6, and the docs pointed at a
  published image that does not exist (#446). The builder is now pinned by
  digest to the `go.mod` toolchain, CI fails if they drift, and the docs build
  the image locally and describe its build profile.

- **Response-cache capture memory is bounded (#505).** A cacheable miss was
  buffered for storage up to `memory_max_size` (default 64 MiB) per response,
  and an oversized body kept that buffer until the download ended, so
  concurrent large misses multiplied memory use. Now a declared
  `Content-Length` above the limit is never captured, an overflowing buffer is
  released at once, and all in-flight captures (misses and validations) share a
  budget equal to `memory_max_size`; a response that would exceed it is
  streamed uncaptured. New counter
  `jul_cache_capture_skipped_total{reason="oversize"|"budget"}` plus a
  throttled debug log. The docs no longer imply `disk_max_size` admits objects
  larger than `memory_max_size`.

- **Streaming media gets correct Content-Types everywhere (#510).** Static
  serving relied on the host MIME database for types Go does not build in, and
  the distroless image has none, so HLS playlists were served as `text/plain`,
  DASH manifests as `text/xml` and segments as `application/octet-stream`.
  Jul now sets `.m3u8`, `.mpd`, `.ts`, `.m4s`, `.mkv` and `.aac` itself
  (IANA/RFC types), ahead of the host database, which on Debian/Ubuntu maps
  `.ts` to a Qt Linguist type. The Docker e2e asserts the shipped image.

- **WASM plugin instances are capped per plugin (#506).** The instance pool
  bounded only idle instances; under concurrency every call instantiated a new
  module, so memory grew with request concurrency (each up to `memory_limit`).
  New `plugins.<name>.max_instances` (default 64, hot-reloadable) caps live
  instances; a call that finds them all busy waits one `timeout`, then fails
  with `503` and `Retry-After: 1` rather than a panic-counted `500`. New
  `jul_plugin_instances{plugin}` gauge and
  `jul_plugin_instance_waits_total{plugin,result}` counter. The admin API and
  Console keep the field on edit (omitted-means-keep). `docs/abi.md` no longer
  calls the pool bounded without saying how.
- **Access-log rotation-policy changes on the same path are safe (#502).**
  Generations with different `rotate_max_mb`/`rotate_keep` for one file opened
  independent writers, which could lose records or send them to a renamed
  backup while an old generation drained across a rotation (a deterministic
  test lost 834 of 3,201 records). Every generation now shares one writer per
  path; the new policy is adopted at the new generation's first record, so an
  aborted candidate never changes it and a draining generation never reverts
  it. The new-path/restart workaround is no longer needed.
- **Validation tightening: UDP stream backends must be unicast (#511).** A
  `[[stream]]` UDP relay accepts replies only from the address it dialed, so a
  multicast (`224.0.0.0/4`, `ff00::/8`) or broadcast (`255.255.255.255`)
  backend could never deliver a reply. `jul check` and reload now reject such
  literal backends, and a hostname or discovered backend that resolves to one
  is refused at dial time and logged. A configuration that declared one was
  already non-functional.
- **Operator-safety hygiene (#511).** `jul run` prints a notice when it binds
  beyond loopback (the default changes to `127.0.0.1:8080` only in the next
  major). New `jul lint` warnings: a non-loopback listener with no read, write
  or proxy inactivity timeout, and `[compression] enabled = true` with an
  explicit `encoders = []` (defaulted to gzip). The NGINX importer pairs
  `client_max_body_size` with a WAF body-limit note. The unused
  `middleware.Timeout` (a buffering `http.TimeoutHandler`) is removed. Docs no
  longer claim there is no PROXY protocol on HTTP listeners, that an
  unauthenticated off-loopback admin listener is only a warning, or that
  `client_max_body_size` is unlimited by default (it is 1 MiB); they gain
  recommended limits for internet-facing listeners, a UDP multicast/SSDP FAQ,
  and guidance to keep v2 body subscriptions off media routes.

## [2.1.0] - 2026-09-30

Published stable minor after `v2.0.0`:
[`v2.1.0`](https://github.com/victornife/jul/releases/tag/v2.1.0), source
`0951090a6fb7703769a15b4749be9664a9842c98`. The SemVer choice is recorded
in [compatibility.md](docs/compatibility.md#version-decision-on-2026-09-29-v210).
It is a MINOR because the delta adds optional capabilities and corrects
behavior that contradicted documented contracts. It is not v3.0.0: no
documented GA key, CLI flag, or metric family was removed or renamed. #434
stays CANDIDATE/LATER (no-go). Shipping a Beta capability in this tag does not
make it GA. `jul-abi/v1` remains the default; `jul-abi/v2` is opt-in and
additive. Dependency updates in this range: `github.com/quic-go/quic-go`
v0.62.0 to v0.63.0 and `google.golang.org/grpc` v1.83.2 to v1.84.0.

### Security

- **Console build-tool dependency hardening.** The existing brace-expansion
  override now requires 5.0.12, covering GHSA-qhr7-859c-m2p7,
  GHSA-6j4f-fj2g-mc7p and GHSA-q2hr-2g5m-vwhr reported by the live CI audit.
  This is an ESLint/minimatch transitive build dependency, not a new server
  capability or a change to the audit threshold.

- **Pre-release audit stack (#482, #495, #496, #497).** Integrated on `main`
  with the same tree as `5a592d40`. Operators upgrading from v2.0.0 should
  expect these corrections, not new feature flags: an off-loopback admin
  listener without a token or enabled RBAC is rejected; request paths are
  canonicalized before location selection; repeated request and response
  fields no longer collapse cache variants, Authorization, Set-Cookie, Range,
  or Connection policy to the first line; FastCGI/uWSGI identity and
  certificate assertions are rebuilt from the trusted listener; forward-auth
  drops client-supplied certificate and forwarding claims and refuses
  ambiguous Authorization; plaintext remote CLI dials resolve and connect only
  to loopback; discovery, credential, WAF, and plugin reads are bounded. The
  documentation coverage ledger still has unreviewed rows. This release is
  not a claim that the repository is fully audited. See
  [audit-register.md](docs/audit-register.md).

### Added

- **Client-certificate revocation and trust refresh without a restart (#486).** `servers.*.tls.client_auth` (mode, CA bundle, CRL, SAN allow-list) is now rebuilt during reload and swapped for new TCP TLS and HTTP/3 handshakes; rewriting `ca_file` or `crl_file` in place and reloading takes effect immediately, and a broken file rejects the reload. Revocation is enforced on resumed TLS sessions too, and is scoped to the CRL's issuer, so another CA's certificate with the same serial is no longer rejected. New gauge `jul_mtls_crl_next_update_timestamp_seconds{listen}` plus a load-time warning expose a CRL past its `NextUpdate`. `admin.tls.client_auth` remains restart-bound.

- **`jul lint` flags location paths that can never match (#487).** An `exact` or `prefix` `match.path` containing `//`, `/./` or `/../` is unreachable now that request paths are canonicalized before selection; lint reports it with the offending path.

- **Diagnostics guidance in the Console (#445).** The Overview's new **Diagnostics guidance** section connects CPU, memory (RSS vs Go heap kept distinct — non-heap memory is explicitly not called a heap leak), goroutine, file-descriptor and Jul-owned storage readings to the existing bounded diagnostics: gated `/debug/pprof/` (a copyable command with a `$JUL_ADMIN_TOKEN` placeholder, shown only when the server reports `admin_runtime.pprof_enabled` and the identity holds `admin:manage`), `jul doctor`, `jul support-bundle` and Operations. Guidance, not diagnosis; nothing is captured automatically and no profiling-job, artifact or upload machinery was added. `/api/stats` gains `goMaxProcs` (Go scheduler limit, context for the CPU hint) and the admin runtime status `pprof_enabled`. See [diagnostics.md](docs/diagnostics.md#console-diagnostics-guidance-445).

- **Jul-owned storage headroom (#437).** The Console Overview (new **Storage** section and summary chip), `GET /api/stats` (`storage`, `storageHints`) and a new closed-label gauge `jul_storage_bytes{category,kind}` report free and total space for the filesystems holding storage Jul itself writes — disk cache, access-log file, durable audit log, managed configuration file and history, plugin uploads and ACME certificate caches. It is not host monitoring: no mount enumeration, no directory crawl, no path/mount/device in any API or label, and no file or directory is created to discover capacity (a not-yet-created location is measured on its nearest existing parent and flagged). Unavailable is never zero; low (<10% available) and critical (<5%) are advisory hints that never affect readiness, and are kept separate from the cache/access-log/audit subsystems' own "writes failing" signal. Linux/macOS/FreeBSD use `statfs`, Windows `GetDiskFreeSpaceEx`; other platforms report `unsupported_platform`. Categories sharing a filesystem are measured once and named in `sharedWith`. See [observability.md](docs/observability.md#jul-owned-storage-headroom-437).

- **Serving WAF policy and provenance (#440).** `GET /api/security` gains `waf_effective` and the Security panel a read-only **Serving WAF policy** card: the serving handler generation and compile time, the linked Coraza version, the embedded OWASP CRS version read from the rule set's own signature, route coverage (inheriting / own override / turned off / not inspected), and per compiled policy the mode, block status, paranoia (flagged when CRS-default), authoritative request-body limit, response inspection, compiled-rule counts by source class (embedded / external / inline / Jul-generated) and a `sha256:` content digest of the exact rule-file and data-file bytes compiled — read once through a recording filesystem, so the same path with changed bytes is observable and nothing is re-read. Recorded at Prepare and published with the generation: a failed or aborted candidate never appears active. No path, rule text or message is exposed; no new metric; no rule feed, updater or editor. See [waf.md](docs/waf.md#effective-policy-and-provenance).

- **Retained soak metrics and focused host-fault evidence (#422).** `scripts/soak-scrape.go` retains a Jul `/metrics` endpoint at ≤ 15 s (timestamped samples, explicit error and gap records, size cap, checksummed manifest, `-summarize` for minima/maxima/trends/quiescence) and `scripts/soak-manifest-init.sh` now starts it for every soak. `scripts/fault-evidence.sh dns|fd|cpu|mem|disk` runs isolated, reproducible host-fault profiles (private network/mount namespaces for DNS and storage, `prlimit`, transient cgroup v2 scopes) against a fresh Jul process; results are in [soak-evidence.md](docs/soak-evidence.md) and deployment guidance in [deployment.md](docs/deployment.md#resource-limits).

- **Deterministic consistent-hash affinity (#432).** New upstream `strategy = "consistent_hash"` with an `[upstreams.hash]` block keeps requests that share a bounded key on one backend without any per-client state: `key = "client_ip"` (the ADR 0016 canonical client, so trusted-proxy policy applies unchanged), `"header"` (exactly one field line) or `"cookie"`, each capped at 256 bytes and never truncated. Placement is weighted rendezvous hashing (`rendezvous_v1`, integer-only and golden-frozen, so the same key, backend identities and weights map identically across restarts, reloads, reordered configuration and platforms; a future mapping would be a new `algorithm` value). Backend identity is the canonical address (normalized IPv6, lowercased hostnames, decimal ports, `unix:` paths), not list position or a provider ID. Health, circuit and `max_active_per_backend` decide eligibility first; the key goes to its next-ranked backend and returns on recovery; retries walk the same order through the existing retry driver. Requests without a usable key (absent, empty, oversized, repeated header, unattributed client) are placed by `hash.fallback` (default `round_robin`), never by hashing an empty string. Stream routes accept `client_ip` only: TCP selects per connection, UDP per session, and a failed dial falls through without re-dialling the same backend. New bounded metric `jul_upstream_affinity_keys_total{pool,status}` (`hashed`/`missing`/`invalid`; keys are never labels or logged). The admin API v1 upstream resources, the Console Apps detail/editor and admin patches (`upstream_add`, `upstream_set_strategy` with a `hash` payload) and the config diff show the key source, applicability and fallback. The NGINX importer now translates `ip_hash` and `hash $remote_addr` / `$http_<name>` / `$cookie_<name>` [`consistent`] to `consistent_hash` as **approximated** (placement differs from NGINX, keys are re-placed once at cutover), and any other `hash` key is the new blocking code `NGX_UPSTREAM_HASH_KEY`; corpus fixtures and a real NGINX-vs-Jul E2E fixture cover it. Measured: adding one backend to 8 remaps ~11.1 % of keys, a reordered discovery result 0 %; a pick over 32 backends costs about the same as `least_conn`. Design: [ADR 0021](docs/adr/0021-consistent-hash-affinity.md); reference: [upstreams.md](docs/upstreams.md#consistent-hash-affinity).

- **`jul-abi/v2`: a bounded post-upstream response phase for WASM plugins (#430).** A new ABI major, selected per plugin with `plugins.<name>.abi = "jul-abi/v2"` and verified statically against the module (a `jul-abi/v2` marker export and imports only from the `jul-abi/v2` host module) before Publish; every mismatch or malformed declaration fails startup, preflight and reload. `jul-abi/v1` is unchanged and remains the default — its host module, golden and every prebuilt v1 guest are untouched. v2 keeps the v1 request surface and adds a per-request `subscribe_response` (headers only, or headers plus a body buffered up to the existing `max_response_body`), a `handle_response` export that can read and change status and headers, read and replace an eligible body, or reject the response, and ≤ 4 KiB of host-owned per-request state (the two phases may run on different pooled instances; none is held across upstream I/O). The response point sits inside the location's WAF and outside its cache: it runs for cache hits and misses (the cache stores the origin representation), WAF response inspection, `response_headers`/CORS and compression apply after it, and Jul's policy denials are never presented. Ineligible bodies (`HEAD`/`204`/`304`, `206`, encoded, SSE/gRPC/declared streams, oversized, protocol switches) are presented headers-only with a closed body-state value; a body subscription forwards the identity representation (no `Range`/`Accept-Encoding`) so a client cannot hide a body from a redaction plugin. The host owns framing; a trap, timeout, out-of-bounds pointer or contract violation discards the whole response with `500`. New bounded metrics `jul_plugin_response_invocations_total{plugin,result}`, `jul_plugin_response_duration_seconds{plugin}`, `jul_plugin_response_body_unavailable_total{plugin,reason}` (released plugin families unchanged). New v2 guest SDK (`examples/plugins/sdk/v2`), examples `v2-status-header` and `v2-redact`, `abi-v2.golden`, v2 fixtures, a CI job that builds and runs every example, and a canonical v1/v2 guide in [abi.md](docs/abi.md). `GET /api/plugins` and the Console show each plugin's ABI, response-phase capability and body bound; the guided editor changes the ABI only explicitly. Design: [ADR 0020](docs/adr/0020-wasm-abi-v2-response-phase.md).

- **Exact WASM module content identity (#429).** Every plugin module now has an effective digest — `sha256:` plus the SHA-256 of the exact bytes Jul compiles — for `path` and `inline` sources. A build reads the module once (bounded at 128 MiB), checks the WebAssembly header, digests and verifies those bytes and compiles the same slice, so a file rewritten mid-build cannot be compiled under the wrong identity. The semantic no-op proof now compares each module's fresh digest with the serving one: byte-identical path modules are a true `no_change` (they previously always forced a rebuild), and same-path changed bytes are always a real replacement. New optional `plugins.<name>.sha256` pin fails startup, admin preflight and reload before Publish on mismatch, leaving the serving generation untouched. `GET /api/plugins` reports `digest`, `digest_short` and `pinned`; reload results list `plugin_modules` changes (`name`/`before`/`after`); managed applies record them in history metadata and as `plugin.module_identity_changed` audit events; the Console shows the server-computed short digest. No module bytes appear on any surface. See [plugins.md](docs/plugins.md#module-content-identity-and-pinning).

- **Runtime resources, capacity headroom, and HTTP bandwidth visibility (#431).** The Console Overview and `GET /api/stats` now expose Jul's own process/Go resource state — CPU (cores used, computed server-side from `process_cpu_seconds_total`, deliberately not a percentage), resident memory (RSS) reported distinctly from Go-heap memory, goroutines, and open/max file descriptors — projected from the standard Prometheus Go/process collectors Jul already registers, not a new telemetry stack. A field the platform cannot report is `unavailable`, never a fabricated `0` or percentage. A new bounded, unlabeled counter, `jul_http_response_bytes_total`, tracks HTTP response-body bytes actually written to clients (post-compression, pre-framing, excluding bytes written after a connection hijack), giving node-level HTTP bandwidth visibility; the Console derives a bytes/sec trend from consecutive snapshots. A new bounded Overview "Capacity" section surfaces aggregate listener connections (no fabricated per-listener percentage), cache tier occupancy (a percentage only when a byte cap is configured), and a worst-pool upstream pressure summary (active/pending, each only for pools with a real configured limit) plus lists of pools with no eligible backend or an exhausted retry budget. See [observability.md](docs/observability.md#runtime-resources-and-capacity-431) and [console.md](docs/console.md#runtime-resources-and-capacity-431).

- **Standard gRPC Health Checking Protocol active probes (#427).** Upstream active health checks gained a third probe type, `health_check.type = "grpc"`, which issues a standard `grpc.health.v1.Health/Check` RPC (optionally against a named `service`) instead of a TCP/HTTP reachability check. Only `SERVING` is treated as healthy; `NOT_SERVING`, `SERVICE_UNKNOWN`, an RPC error, a timeout, or a malformed response are all unhealthy, with no fallback to TCP/HTTP. The probe reuses the pool's resolved `backend_tls` policy exactly as live gRPC traffic does (public/private CA, SNI, mTLS, minimum TLS version, h2c) and feeds the same pool eligibility/threshold state machine already used by HTTP/TCP probes — native gRPC passthrough and gRPC-JSON transcoding on the same pool observe the identical health verdict. Each probe opens a short-lived `grpc.ClientConn`, uses it for one RPC, and closes it deterministically; requires the `grpc` build tag, and is rejected clearly (not silently downgraded) in a lean build. See [health.md](docs/health.md#grpc-probes).

- **Bounded NGINX `stream` migration support (#426).** The importer now translates a deliberately bounded subset of NGINX's `stream` module into Jul's `[[stream]]` L4 listeners: direct and named-upstream TCP/UDP proxy targets (reusing the existing upstream translation), `proxy_timeout`/`proxy_connect_timeout`, outbound PROXY-protocol propagation to the backend, and `server_name` + `ssl_preread` bounded SNI routing merged into one listener's `sni_routes`. This is not stream-module parity: stream TLS termination, inbound stream PROXY protocol (nginx's stream module has no trusted-source directive to supply Jul's required `trusted_proxies`), `udp` combined with `proxy_protocol`, arbitrary `map`/variable-driven routing, `mail`, and Lua/third-party stream modules remain explicit blocking findings.
- **HTTP `real_ip_header proxy_protocol` migration support (#426).** The importer now translates the complete, self-consistent trio `listen ... proxy_protocol;` + `real_ip_header proxy_protocol;` + `set_real_ip_from <cidr>;` in one server block into `servers[].proxy_protocol = "in"` plus a trusted-proxy `client_address` policy. Any one of the three missing stays blocking rather than emitting an inert or unbounded trust policy.
- Six new NGINX migration corpus fixtures for the above (`stream-tcp-basic`, `stream-named-upstream`, `stream-udp`, `stream-sni-bounded`, `stream-security-boundaries`, `realip-proxy-protocol-supported`).
- **Bounded NGINX `proxy_cache`/`proxy_cache_path` migration support (#365).** The importer now translates a single declared cache zone (`proxy_cache_path ... keys_zone=name:size [max_size=size]`), referenced consistently by every `proxy_cache name;` in the file, into Jul's process-wide `[cache]` block plus a per-location `cache = true` toggle; `proxy_cache_valid` maps to `[cache].default_ttl` for the forms Jul's single fallback TTL can represent. Jul's cache has one process-wide store, unlike NGINX's multiple independently named zones, so more than one distinct zone in use — or a `proxy_cache` referencing an undeclared zone — is reported as a cache-zone conflict and left untranslated rather than guessed. Expression-driven cache-control directives (`proxy_cache_bypass`, `proxy_no_cache`, `proxy_cache_key`, `proxy_ignore_headers`) remain blocking.
- **Per-backend `max_fails`/`fail_timeout` migration support (#365).** The importer now translates NGINX's per-backend passive-health parameters into Jul's upstream-wide `[upstreams.resilience]` circuit breaker when every backend in the same `upstream` block agrees on the same value; a disagreement leaves that one knob (max_fails or fail_timeout, judged independently) at Jul's own default with a reported note, since Jul has one breaker per pool rather than one per backend.
- **`proxy_pass` URI-rewriting semantics precisely characterized (#365).** The importer's existing `approximated` finding for a `proxy_pass` URI is now backed by an exact, documented mechanism and a real end-to-end proof: nginx strips the matched location prefix and substitutes the `proxy_pass` path, while Jul's proxy (`net/http/httputil.ProxyRequest.SetURL`) always prepends that path to the client's full incoming request path instead. A translation note now fires for any retained path, not only a dropped trailing slash.
- **HTTP `proxy_connect_timeout`/`proxy_read_timeout`/`proxy_send_timeout` and bounded `proxy_next_upstream_tries` migration support (#365).** The importer now translates the three HTTP proxy timeout directives directly onto their `[[servers.locations]]` equivalents, verified end to end against a real Jul instance and a deliberately stalling backend. `proxy_next_upstream_tries` translates to `resilience.retry_attempts` (tries - 1) only for an explicit bound of 2 or more; nginx's `0` (unlimited) and `1` (no retry) forms stay blocking because they would otherwise collide with Jul's `retry_attempts = 0`, which means "inherit the pool default", not an explicit zero.
- **Expanded NGINX migration real-Jul E2E for routing, weighted upstreams, compression, WebSocket, cache, passive failover, proxy_pass URI semantics, and timeouts (#365).** Eight new corpus fixtures execute a real Jul instance against real local backends: `routing-precedence-runtime` proves the exact/prefix/regex/root location-precedence order end to end and now also runs against the pinned real-NGINX reference container, confirming a documented `limit_except` difference (NGINX returns 403 for an excluded method, Jul's route falls through to the next candidate instead); `upstream-weighted-runtime` asserts the exact deterministic weighted-round-robin backend distribution; `compression-runtime` proves gzip actually engages through a real backend and decodes back to the original content; `websocket-runtime` proves an H1 WebSocket upgrade, bidirectional exchange, and clean close through a real proxied backend; `cache-runtime` proves a real `X-Cache: MISS` → `X-Cache: HIT` transition and a `Cache-Control: no-store` client bypass (`X-Cache: BYPASS`) that does not disturb the stored entry; `upstream-failover-runtime` proves a backend that refuses every connection is transparently excluded after tripping the new circuit-breaker translation, with no client-visible failure; `proxy-pass-uri-runtime` proves the exact backend-visible path produced by Jul's proxy_pass path-prepending behavior; and `timeout-runtime` proves a stalling backend is actually cut off at the configured `proxy_read_timeout` bound, returning a real 504. The migration corpus harness (`cmd/jul/import_corpus_test.go`) gained a generic real TCP backend starter for named-upstream members, mirroring the existing Unix-socket backend support.
- **Bounded mTLS migration support (#366).** The importer now translates `ssl_verify_client on|optional;` paired with a non-empty `ssl_client_certificate` into `servers[].tls.client_auth` (`mode = "require"`/`"request"`, `ca_file`), plus `ssl_crl` into `crl_file`. Mirrors the #426 bounded-pairing pattern: either directive alone is not representable (nginx never actually enables verification without both either), so it stays blocking with a specific reason. `ssl_verify_client optional_no_ca` (accept a client certificate without validating it against any CA) has no Jul equivalent — Jul's `client_auth` always validates against `ca_file` once enabled — and stays blocking too, not silently upgraded or dropped. `ssl_verify_depth`/`ssl_trusted_certificate` are ignored (no corresponding Jul knob).
- **TLS, mTLS, and imported PROXY-protocol identity real-Jul E2E (#366).** Two new corpus fixtures: `mtls-runtime` proves the mTLS translation end to end with a freshly generated ephemeral CA/leaf certificate chain — a client certificate signed by the configured CA is accepted, no certificate at all and a certificate signed by a different CA are both rejected at the TLS handshake; `proxy-protocol-runtime` proves the already-merged #426 HTTP PROXY-protocol identity translation's trust boundary end to end (per #366's own 2026-09-21 amendment) — a real local relay whose peer address matches `trusted_proxies` has its PROXY-asserted client address honored (observable in the forwarded `X-Forwarded-For`), while an untrusted peer, a malformed PROXY header from an otherwise-trusted peer, and a client-supplied `X-Forwarded-For` attempting to override the PROXY-derived identity are all rejected or discarded. Confirmed no first-party or third-party nginx WAF directive exists in this corpus to translate from, so the WAF boundary is documented rather than a translation gap.
- **Real-Jul E2E for the bounded NGINX `stream` translation (#367).** The bounded stream translation from #426 had zero runtime evidence; four existing fixtures (`stream-tcp-basic`, `stream-named-upstream`, `stream-udp`, `stream-sni-bounded`) and one new one (`stream-upstream-failover-runtime`) now execute against a real Jul instance: direct/named-upstream TCP `proxy_pass` byte-for-byte relay with a real `idle_timeout` connection-close proof, the exact 50:10 smooth-weighted-round-robin dispatch over 60 connections plus outbound PROXY-protocol address propagation, a UDP datagram relay round trip, the merged SNI-routing group dispatching a real TLS ClientHello to each of three backends, and a stream named upstream's `max_fails`/`fail_timeout` reusing the exact same shared `[upstreams.resilience]` circuit breaker HTTP already proves (#365) — now proven over a raw TCP connection with a permanently dead backend.
- **Bounded gRPC, FastCGI, and uWSGI migration support (#367).** `grpc_pass grpc://...;`/`grpcs://...;` now translates onto Jul's native gRPC/HTTP-2 passthrough (`proxy_pass` + `grpc = true`); direct Unix targets, variable-derived targets, and unrecognized schemes stay blocking. A related gap found while making this usable end to end: a cleartext `listen ... http2;` (no `ssl`) previously translated to a no-op "approximated" finding and now maps to `servers[].h2c = true`, since a gRPC client cannot reach an h2c-disabled listener at all — `http2` combined with `ssl` keeps its prior approximated disposition (TLS ALPN already negotiates HTTP/2). `fastcgi_param` now accumulates literal name/value pairs into `fastcgi_params`; a variable-derived value stays blocking. `uwsgi_pass` translates directly, the same bare-address pattern as `fastcgi_pass`; `uwsgi_param` has no Jul equivalent and always stays blocking. Three new corpus fixtures (`grpc-gateway-runtime`, `fastcgi-gateway-runtime`, `uwsgi-gateway-runtime`) prove each end to end against a real backend: a real `google.golang.org/grpc` client/server exchange with trailers and `grpc-status` surviving native passthrough, a real FastCGI round trip through Go's own `net/http/fcgi` responder, and a real minimal uWSGI-protocol responder.
- **Required blocking evidence for stream extensibility boundaries (#367).** A new `stream-extensibility-boundaries` fixture proves an arbitrary `ssl_preread`-driven variable `map`, an `ngx_stream_lua_module` directive, and an `ngx_stream_js_module` (njs) directive all stay explicit blocking findings rather than being silently accepted, per #367's own 2026-09-21 amendment.

### Changed

- **Go 1.27.2 toolchain.** Source, CI/release builds, Docker and current WASM
  examples move together to Go 1.27.2. macOS builds now require macOS 13 Ventura
  or later. Both plugin ABIs and the historical v1 guest fixtures remain
  supported; only current-toolchain fixtures are rebuilt. See
  [compatibility.md](docs/compatibility.md#supported-build-toolchain-and-platforms)
  and [the upgrade review](docs/reviews/2026-10-10-go-1.27.2.md). This is future-release
  preparation, with no new soak or maturity claim.
- **Temporary HTTP/3 dependency exceptions (#569).** Seven exact inherited
  quic-go conformance deviations remain visible as 42/49 actual passes. The
  conformance lane requires review if an excepted case passes, disappears or
  the tested quic-go/qpack/h3spec identities change; unexpected failures remain
  blocking for the lane. See [known limitations](docs/known-limitations.md#http3-over-quic-http3md).

- **Runtime resource ownership model (#428).** New authoritative [resource-ownership.md](docs/resource-ownership.md) records, for every major runtime resource family, its owner, scope, logical identity, replacement fingerprint, liveness override and Prepare/Publish/Abort/Retire/drain/close semantics, the deliberate process and restart boundaries, and the #414/#415/#420/#427 regressions that pin them. It links to — never duplicates — the generated lifecycle table. `internal/lifecycletest` adds a small shared test vocabulary (explicit-close `Resource` fake, bounded goroutine/FD quiescence check) used by new churn/quiescence and shutdown-during-reload tests. `internal/app/config_apply.go` is split by responsibility into baseline/CAS/drift, planned-restart staging, managed-apply ledger, and restoration/terminal-result files around the unchanged single coordinator (pure moves, no behavior change).

### Fixed

- **Access-log records survive overlapping handler generations with unchanged
  file policy.** Independent rotating writers could overwrite part of a JSON
  record when an old request logged after its replacement generation. File
  sinks now share one immutable path/rotation-policy writer with idempotent
  generation leases; the last owner closes it. A three-write regression
  reproduces the corruption before the fix. Same-path rotation-policy changes
  retain the explicitly documented overlap limitation.

- **WAF documentation matched the engine; `jul lint` flags routes the WAF breaks.** `docs/waf.md` said a request body over `request_body_limit` passes uninspected. In fact Coraza rejects it with `413` (verified end to end), so with the 128 KiB default every larger upload on a WAF route fails. The docs now say so, and lint warns when the limit is below the route's `client_max_body_size`. Lint also warns on native gRPC routes covered by the WAF. The WAF reads the whole request body before forwarding, so client and bidirectional streams never reach the backend, and the Core Rule Set rejects `application/grpc` (rule 920420).

- **Security hardening: FastCGI and uWSGI no longer pass a client `Proxy` header as `HTTP_PROXY` (httpoxy).** Request headers become `HTTP_*` CGI parameters, so a client could set the `HTTP_PROXY` an application or library might use for its own outbound requests (the CVE-2016-5385 class). The parameter is now dropped; an explicit `fastcgi_params.HTTP_PROXY` still applies. Affects v2.0.0 and earlier.

- **Security: the admin listener refuses cross-site and DNS-rebinding browser requests.** In open mode (no token, RBAC disabled, loopback), a web page could previously drive the admin API from the operator's browser: a cross-origin `text/plain` `POST` to `/api/config/apply` (or `/reload`, `/cache/purge`, plugin upload) was accepted, and a page whose domain was rebound to `127.0.0.1` could read `/api/config` and adopt/apply a configuration. Unsafe-method cross-origin requests are now refused on every admin route (`Sec-Fetch-Site`, else `Origin` vs `Host`), and open mode refuses a cleartext request whose `Host` is not loopback. Token/RBAC deployments were not exploitable this way. A local proxy fronting an open-mode listener must forward a loopback `Host` or configure a token ([admin-api.md](docs/admin-api.md#browser-origin-no-cross-site-requests-no-rebinding)). Affects v2.0.0 and earlier.

- **NGINX importer: an over-long `hash $cookie_…`/`$http_…` name is blocking, not a candidate that fails validation.** A name longer than Jul's 128-byte `upstreams.hash.name` limit was translated into a `consistent_hash` block that `jul check` then rejected; it is now reported as `NGX_UPSTREAM_HASH_KEY` blocking. Found by `FuzzParseNginxHashKey`; the input is kept as a regression seed.

- **Security: rewrite redirects stay on this origin.** A `redirect`/`permanent` rewrite whose relative target begins with request path bytes (e.g. `^/go/(.*)$` -> `/$1`) could emit `Location: //evil.example` or `/\evil.example`, which browsers follow to another host. Leading `/` and `\` of a path-relative rewrite target now collapse to one `/`; absolute targets written in the rule are unchanged. Affects v2.0.0 and earlier.

- **Security: dot segments and repeated slashes can no longer bypass a location's access control.** Location selection matched the raw decoded path, while static roots (and many upstreams) resolved it: `/pub/../private/x`, `/pub/%2e%2e/private/x` or `//private/x` selected `/` or `/pub/` and bypassed an `auth`/`deny` on `/private/`. The router now removes dot segments and merges slashes before selection and hands the selected handler the same canonical path; the route-test surface explains the same path. On Windows, static serving also refuses `\` in a request path. Affects v2.0.0 and earlier.

- **In-place edits to files referenced by inline WAF rules are no longer skipped as a no-op reload (#440).** A policy whose `inline_rules` `Include` a file or load one (`@pmFromFile`/`@pmf`, `@ipMatchFromFile`/`@ipMatchF`, `@validateSchema`) was treated as provably unchanged when the configuration was, so an edited data or rule file was not recompiled on reload. Such policies are now opaque reload inputs, like `directives_files`.
- **Routes inheriting the global WAF policy share one compiled engine (#440).** The global policy was compiled once per inheriting location on every reload; it is now compiled once per generation, so every inheriting route enforces the identical rule set (and reloads with the CRS are proportionally cheaper).
- **Profiling documentation matched the gated endpoint (#445).** `docs/benchmarks.md` showed an unauthenticated `curl` to `/debug/pprof/` that the `admin:manage` and transport gates refuse, and `docs/troubleshooting.md` equated a steady heap climb with a leak; both now describe the authenticated command and a two-profile comparison.
- **Descriptor exhaustion no longer ejects healthy backends (#422).** An upstream dial that failed because Jul (or the host) ran out of file descriptors (`EMFILE`/`ENFILE`, Windows `WSAEMFILE`) was counted as a backend transport failure, so FD pressure opened the circuit of every healthy backend and turned a partial degradation into a pool-wide `503` storm (191 020 in a 40 s run under `RLIMIT_NOFILE=256`). It is now a Jul-owned, health-neutral failure (`proxy_overloaded`), matching the documented passive-health contract, on HTTP, gRPC, transcoding, FastCGI/uWSGI and L4 alike.
- **Access-log file write failures are reported (#422).** slog drops a handler's write error, so a full disk silently discarded every access line. The file sink now logs `access log write failed; access lines are being dropped` at Error, at most once per 10 s, with the running failure count.
- **Accept errors under descriptor exhaustion are bounded (#422).** net/http logs an Accept error every few milliseconds while a listener cannot accept (about 160 lines/s under `RLIMIT_NOFILE=256`). The traffic and admin servers now install an error log that keeps net/http's format and destination but reports Accept errors at most once per 10 s with a count; other server errors pass through unchanged.
- **Disk-cache write failures no longer flood the log (#422).** A full filesystem logged one warning per failed store (38 247 lines in ~16 s in the disk-pressure run); it is now one line per 10 s carrying `failed_writes` and `suppressed`.
- **L4 listener removal no longer blocks reload or shutdown (#428).** Removing a `[[stream]]` listener (including a TCP↔UDP protocol switch) waited, under the stream server lock and on the HTTP reload goroutine, for every established TCP session to end, so one long-lived session stalled later reloads, apply preflight, and process shutdown. A removed listener now stops accepting immediately and drains its established sessions in the background (they still end on close or `idle_timeout`); process shutdown bounds every stream drain at 30 seconds.
- **Active health probes stop with their pool (#428).** A probe in flight when its pool retired ran to its full timeout and then reported through metrics hooks keyed by pool name, which a same-name replacement pool shares. The probe is now cancelled by retirement and its verdict dropped.
- **WASM KV quota survives reload (#428).** The plugin KV store is process-owned but its `kv_max_entries`/`kv_max_bytes` accounting lived on the per-generation plugin, so every reload granted a fresh quota over data the store still held. The accounting is now process-owned with the store.
- **Generation teardown is structurally exactly-once (#428).** A repeated `Generation.Abort` no longer re-aborts the pool registry's staging span, and a repeated retire callback no longer closes the previous generation's resources twice.
- **The guided plugin editor keeps plugin resource limits (#462).** Editing a plugin through the Console rebuilt its declaration from only the fields the editor shows, so `max_invocations`, `kv_max_entries`, `kv_max_bytes`, `max_request_body`, `max_response_body`, `fetch_timeout` and `max_fetch_response` silently fell back to their defaults. `plugin_set` now treats each of them like the `sha256` pin: an omitted field keeps its current value, an explicit value replaces it, and an explicit `""` (or `0` for the counts) restores the default. `GET /api/plugins` reports the configured limits as `limits`, and the Plugins panel shows them. Configuration review diffs now also report a changed `max_invocations`.

## [2.0.0] – 2026-09-21

> First stable release of the v2.0.0 line, cut from a post-#420 commit.
> `v2.0.0-rc.1` remains an immutable prerelease that predates the WASM
> plugin-pool fix below; it was never retagged, moved, or described as
> promoted to stable — this is a separate, later tag with a separate release
> run.

### Fixed

- **WASM plugin-pool unbounded memory growth (#420).** The final pre-stable soak found that `sync.Pool` could silently drop a `wazero`-backed WASM instance without ever `Close`-ing it (the `wazero.Runtime` keeps its own reference to every instantiated module), and WASM linear memory only grows, so an evicted-but-unclosed instance leaked for the life of the process. Fixed with a bounded channel pool (`poolCapacity = 64`) plus a per-instance invocation cap (`plugins.<name>.max_invocations`, default 1000). Verified via an isolated 96,000-request targeted burst (retained memory plateaued at ~8–13MB, versus climbing unbounded to 600MB+ before the fix) and the ~25h final soak below.

### Added

- **Final post-fix soak recorded (#421).** ~25h `burn-in-current.toml` run against the #420 fix commit: 94.18M HTTP 200s, 9.54M 204s, 148M+ stream echo rounds, 5.02M WASM plugin invocations, memory bounded throughout. Two deviations recorded rather than hidden (a sandbox clock/suspend anomaly that starved long-interval tickers, topped up separately; a 0.0003% plugin call-timeout rate under real CPU contention) — neither indicates a defect in the fix under review; both accepted as non-blocking by the maintainer. Three deferred manual host-level faults and a continuous-metrics-scraping gap are tracked as non-blocking follow-up in #422. See [soak-evidence.md](docs/soak-evidence.md#2026-09-19--final-soak-adr-0005-procedure-c-burn-in-currenttoml-25h-linux).

### Changed

- **Trusted client identity and backend TLS trust promoted Beta → GA (#409).** Certification evidence — the client-identity spoof/trust-chain matrix, the backend TLS/mTLS/discovery-identity-stability/health-parity matrix across HTTP, native gRPC, transcoding and active health, `-race`-clean runs, clean fuzz smoke, a secret/metric-cardinality review, and the #421 soak above (which already exercised both capabilities) — all passed. No new long-running soak was required. `docs/feature-status.yaml` delivery moves `merged` → `soaked` for both, matching every other GA row in the manifest.
- **Post-soak product-truth reconciliation (#353).** `docs/status.md` now records the #420 WASM plugin-pool fix and #421 final ~25h post-fix soak (both previously merged but not reflected on the status page), and reiterates that `v2.0.0-rc.1` is immutable/pre-#420 while stable `v2.0.0` must be cut from a post-#420 commit. Corrected two stale claims found to contradict current code and the generated lifecycle authority: `docs/known-limitations.md` no longer claims UDP streams have a single backend per listener — each new UDP client session dials the route's `upstream.Pool` through the same balancer as TCP/HTTP, so distinct sessions distribute across every configured backend (a single session's own datagrams stay pinned to its chosen backend; see `TestUDPProxyLoadBalancesAcrossBackends`); `docs/http3.md` no longer claims static certificate-file replacement is restart-bound for HTTP/3 — it shares the same hot `dynamicCertProvider` as its sibling TCP listener (#100), proven by the existing `TestReloadRotatesHTTP3CertificateWithoutRebind`. Added an explicit MQTT/generic-UDP transport boundary: MQTT/TCP is ordinary TCP relay, MQTT/TLS can use SNI passthrough, MQTT-over-WebSocket uses existing HTTP/1.1 WebSocket support, and Jul.IA is not a QUIC-Connection-ID-aware load balancer and has no MQTT-aware topic/QoS/ClientID routing or health checks.

### Deferred

- **#422** (manual host-level fault injection: DNS failure, FD-limit, cgroup constraint; continuous Prometheus scraping during a soak) remains open, non-blocking follow-up evidence work. It does not gate this release.

## [2.0.0-rc.1] – 2026-09-17

> First release candidate of the v2.0.0 line (not v1.33.0 — a maintainer
> decision recorded in
> [compatibility.md](docs/compatibility.md#why-v200-not-v1330-2026-09-17)).
> An RC tag is a build/release-path validation point, not a claim that every
> item below has completed a long-running GA soak; see
> [release.md](docs/release.md#release-candidates) and
> [status.md](docs/status.md) for current maturity/delivery state.

### Added

- **Scheduled backend kill/restore, mid-body TCP reset, and malformed-response fault injection (JUL-AUD-019).** `scripts/burn-in-backend.go` gains `POST /control/kill?duration=Ns` (refuses every path for the window via an abortive `SO_LINGER 0` close, then auto-restores — no process restart needed), `/…/reset` (a genuine mid-body TCP RST) and `/…/malformed[?kind=bad-chunk]` (a declared-but-unfulfilled `Content-Length`, or an invalid chunk-size line under `Transfer-Encoding: chunked`). `burn-in-load.go`'s `-fault` mode now drives a weighted mix of all of these plus its existing 5xx-storm/slow-response modes against `/bounded/`, and a separate goroutine schedules the kill/restore cycle directly against each backend in turn. Verified live end-to-end, including confirming the resilience layer correctly fast-fails with 503 rather than continuing to hammer both backends when both are simultaneously unhealthy. The remaining host-level fault classes (DNS failure, FD-limit reduction, disk-full, cgroup constraint) are not code-automatable and are documented as manual soak steps in `docs/soak-procedures.md`.
- **`[admin] pprof = false` production hardening switch (JUL-AUD backlog).** `/debug/pprof/` was previously always reachable whenever the admin listener was enabled, gated only by the `admin:manage` RBAC permission and the secure-transport gate. `admin.pprof` (default `true`, preserving existing behavior) can now be set `false` to remove the surface entirely, for a deployment that does not want live profiling present regardless of credential compromise. It reads from the same immutable admin authentication snapshot `admin.console`/`admin.token` already publish atomically at Publish, so it is `hot_reload`, not restart-required. See [configuration.md](docs/configuration.md#admin-consoleupload-reloadability) and [security-posture.md](docs/security-posture.md#admin-listener-hardening-checklist).
- **Cache-tier occupancy metrics (JUL-AUD-005).** `jul_cache_bytes`, `jul_cache_max_bytes`, `jul_cache_entries` and `jul_cache_evictions_total`, labeled by tier (`memory`/`disk`), are read at scrape time like the upstream resilience gauges — "the cache stays within its configured bounds" is now a falsifiable, observable claim against a running process rather than something only an in-tree test can see. See [cache.md](docs/cache.md#observability).
- **Pre-soak readiness audit and harness modernization.** A repository-wide pre-soak audit (`docs/audit/old/2026-09-16-pre-soak-readiness-audit.md`) found the soak harness had drifted from the shipped feature set. Closed: a `make config-check` CI gate validates every root/`examples/` config still loads (`jul check`) — the exact failure class that let `burn-in-full.toml` stop parsing unnoticed; `make soak-repro-smoke` runs the #287 resilience-soak reproduction at trivial duration in CI so a stale command/script/flag name fails the build instead of the next real 24-hour attempt; a new consolidated `burn-in-current.toml` profile plus six new `burn-in-load.go` modes (`-current`, `-rbac`, `-apply-churn`, `-slow-client`, `-slow-upstream`, `-fault`) exercise the merged-Beta surface that had never been soaked together (RBAC, `[egress]`, `client_address`, `backend_tls`, HTTP-over-Unix upstreams, DNS discovery, routing predicates/response-header policy/CORS, admin TLS); a dated evidence-retention convention (`soak-artifacts/README.md`, `MANIFEST.template.md`, `scripts/soak-manifest-init.sh`) makes a soak run reproducible later; and `docs/soak-procedures.md` is rewritten Linux-first against the harness that actually produces the evidence in `docs/soak-evidence.md`, rather than the prior Windows/PowerShell procedure for the in-tree `go test -tags soak` scenarios alone.
- **Admin Console and plugin-upload policy hot-reload safely (#157 / HR-06B).** `admin.console`, `admin.plugin_upload_enabled`, `admin.plugin_upload_max_size` and `admin.plugin_upload_dir` now publish with the existing immutable admin authentication/RBAC snapshot and are pinned once per request by the stable mux. Console `on → off → on` no longer rebuilds routes or the listener; lean builds remain truthfully fallback-only. Upload disable rejects before multipart body reads, size/directory policy is captured for the whole request, candidate storage is reversibly preflighted before Publish, and final writes use `os.Root` confinement with owner-only atomic replacement and symlink/special-file rejection. Directory changes never migrate/delete files and in-flight A requests stay on A. The Console gains a `config:read` safe projection plus narrow typed Console/upload settings edits, lifecycle preview, explicit self-disable recovery acknowledgement and no-migration/no-delete guidance. Runtime status exposes bounded compiled/configured/effective/upload-health/rejection/preparation categories without paths, filenames or secrets. The exact four fields move to `hot_reload`; `admin.enabled`/`admin.listen` remain restart-bound under #97. See `docs/admin-runtime-hot-reload.md`.
- **Cross-artifact semantic drift guards (#128).** Documentation CI now compares objective configuration defaults/value claims, lifecycle references, metric consumers, feature maturity/build-capability claims, supported external API method/path claims, remote CLI commands/exit codes, and current authority links against their existing machine authorities. The guard is deterministic, offline and read-only; it replaces the legacy Python `schema.go` parser with generated configuration metadata and intentionally excludes historical material from current-claim enforcement.
- **HTTP/3 Alt-Svc advertisement hot-reloads, and live/cold-restart failure semantics are explicit (#161).** `servers.*.http3.alt_svc_max_age` moves from `restart_required` to `hot_reload`: `internal/server/http3_altsvc.go` adds `DynamicAltSvc`, a per-listener atomic (`AltSvcNone`/`AltSvcAdvertise`/`AltSvcClear`) that `ReloadPlan.Publish()` refreshes for every retained HTTP/3 listener on each successful reload, so a new `ma` value is advertised on the next response without rebinding the TCP or UDP socket — `http3.enabled` itself is unaffected and still requires a restart, since whether a UDP listener exists at all is a bind-time decision. The advertisement starts at `none` (not `advertise`) for a newly bound listener and only flips to `advertise` once `startServing`'s `h3.Activate()` actually succeeds, so Jul never advertises a QUIC listener that has not started; the `h3Listener` interface gains `SetOnExit`, and the real quic-go-backed accept loop (`internal/server/http3.go`) invokes it at most once if it ends for any reason other than an intentional `Close`, which flips the listener to degraded and the advertisement to `Alt-Svc: clear` for the rest of the process's life (no automatic reconnection is attempted). A cold restart that leaves `http3.enabled = false` on a TLS address, in a binary built with HTTP/3 support, also always emits an explicit `clear` rather than silently omitting the header — Jul keeps no persisted record of what a prior process generation advertised, so it cannot tell whether a client might still be holding a cached `advertise`; a binary built without HTTP/3 support never emits the header for that address, since no client of it could have a cached advertisement to invalidate. `BoundListenerInfo` (the `LiveSnapshot` per-listener projection) gains `H3Degraded` and `AltSvcMode` fields so a future status/Console consumer can show truthful HTTP/3 health without reaching into server internals. `alt_svc_max_age = 0` remains indistinguishable from an omitted value at parse time (`AltSvcMaxAge` is a plain `int`, not `*int`) and is coerced to the `86400` default — a documented, out-of-scope schema limitation; `AltSvcClear` is the only supported mechanism for signaling HTTP/3 unavailability. The separate bind-time `listenerBindFingerprint` (used by `ListenerRebindRequired` to detect drift on retained addresses) no longer compares `alt_svc_max_age`, since it can no longer force a rebind through that path either — a class of bug the same field's hot-reload for #91/#92 also had to guard against on its own restart-required example fields.
- **Cache scalar policy and capacity hot-reload (#92).** `[cache].memory_max_size`, `disk_max_size`, `default_ttl`, `stale_while_revalidate`, and `stale_if_error` now hot-reload in place; `enabled` and `disk_path` remain restart-required (`HR-04`, #93). `internal/cache/scalar_policy.go` adds `CachePolicy`, an immutable snapshot (`atomic.Pointer`) every request-path read loads exactly once, so a single freshness/revalidation decision never mixes values from two configurations; `Cache.PrepareCacheUpdate(cfg)`/`(*PreparedCacheUpdate).Commit()` mirror the existing `PrepareAuth`/`CommitPreparedAuth` shape — building a candidate never touches the live cache, and `Commit` installs the policy plus resizes the memory/disk tiers in one step. `memStore.Resize`/`diskStore.Resize` raise a cap without evicting, or lower it by evicting/deleting least-recently-used entries in strict order (memory evictions still forward to the disk overflow tier outside the lock, exactly like `set`); a disk-deletion failure during a capacity reduction is never silently swallowed — it stops that resize pass and is counted through a new `Cache.DiskEvictionFailures()`, since claiming a cap is enforced when it is not would be worse than reporting the gap. Existing entries' `ExpiresAt`/`StaleUntil` are never retroactively changed — only entries created or revalidated after a policy swap observe it. `maxEntry` (the per-response capture limit) is characterized as intentionally coupled to `memory_max_size` (the schema has no separate field for it) and continues to update with it. The Console's cache editor no longer rejects a hot-applicable cache candidate — it previously threw an error requiring every cache change to stage for restart, which is no longer true for scalar-only edits.
- **`global.log_format` and `observability.metrics.host_label` hot-reload (#91).** `internal/observability/logging.go` adds `DynamicHandler`, a stable `slog.Handler` facade whose active text/JSON delegate swaps atomically behind an `atomic.Pointer`; the root `*slog.Logger` (and every logger derived from it via `With`/`WithGroup`) never changes identity, so no package holding a logger reference goes stale, and a `WithGroup`/`WithAttrs` chain replays in its exact original call order over whichever delegate is currently active — never split or duplicated across an in-progress swap. `internal/observability/metrics.go`'s `hostLabelEnabled` becomes an atomic bool read by the request middleware, flipped by a new `Metrics.SetHostLabel`; no collector is replaced and no counter/histogram/gauge resets. Both fields already validate as canonical values before this ever runs and cannot fail to construct, so — like the existing `global.log_level` hot-reload — the swap applies unconditionally in `OnReloaded` on every successful reload (managed apply, SIGHUP, and file watch alike); a pre-Publish failure never reaches `OnReloaded` at all, leaving the active format/mode untouched. Both move from `restart_required` to `hot_reload` in the lifecycle registry, and the stale hardcoded "restart required" diff details (`internal/admin/diff_global.go`) and documentation (`docs/reload-semantics.md`, `docs/observability.md`, `docs/configuration.md`, `docs/console.md`, `docs/specs/hardening-platform.md`) are corrected.
- **`admin.token` hot-reloads (#95).** The legacy bearer token feeds the same immutable authentication snapshot (`admin.PreparedAuth`/`CommitPreparedAuth`) that RBAC principal tokens and policy already installed atomically at the reload Publish boundary — it was already fully wired, but `internal/lifecycle/registry.go` still classified it `restart_required`, so the lifecycle gate blocked a live reload before that working mechanism ever ran. `admin.token` moves to `hot_reload`; a rotated token is live for the very next request after a successful reload and the prior token is rejected immediately, with no grace/overlap window, over raw apply, typed settings/patch, SIGHUP and file watch alike (they all resolve through the same `ReloadPlan`/`PrepareAdmin` seam). A request already authenticated under the old token before Publish still completes under its established identity. Stale documentation claiming the token always requires a restart (`docs/reload-semantics.md`, `docs/security-posture.md`, an illustrative example in ADR 0019 §31) is corrected; `docs/console.md`'s existing "reflected immediately" claim, previously aspirational, is now accurate.
- **The `/api/v1` read surface closes: `GET /api/v1/config/export` and `GET /api/v1/config/history/{id}/diff` (ADR 0019 §24/§36, #150).** The export is the whole configuration as a redacted structured projection captured at **one** revision — reading the four collections separately can straddle a reload and produce a document that never existed. Its safety is **structural rather than editorial**: it is an *allow-list*, composing the DTOs already published under their own operations plus a `global` block that names its scalars one by one, so nothing is reflected from the configuration wholesale and a field added to the schema tomorrow is absent until someone publishes it deliberately. The inverse design — marshal everything and strip what looks sensitive — fails **open** and fails silently, and a test asserts `ExportGlobal` embeds no configuration type because an embedded struct would quietly convert one design into the other. `secret_ref_count` is published; no reference expression and no resolved value ever is, so a change in the count is visible without the values being readable. `redacted` is always true and **exact bytes remain local-only in v1**: raw export stays on the internal route under `config:raw`, because reconciling a raw readback with #150's "no secret readback" non-goal is a decision about secret handling on its own terms. The history diff is gated on **`history:rollback`, not `history:read`**, because it is a rollback preview shaped so a rollback-only principal can use it — it reads the snapshot server-side and accepts no request body, so that principal previews exactly what its rollback would do without holding `config:write` or submitting candidate TOML; the same reasoning is why the snapshot body never crosses the API, since it would be a second raw-readback path. Its `base_version` is derived identically to the rollback's own concurrency check, so a client passing it back binds the rollback to the configuration the operator reviewed. A credential change is reported as a rotation with **no `before` or `after`** — withholding the value must not withhold the fact, or an operator reviewing a rollback would not see it coming. A new behavioural test complements the existing structural one: it exercises every `/api/v1` GET and asserts no response body carries configuration text or a planted secret, which the catalogue check alone cannot catch. `docs/generated/openapi.json` reaches 18 operations. See [docs/admin-api.md](docs/admin-api.md).
- **The `/api/v1` listener and stream collections (ADR 0019 §24a/§26.4, #150):** `GET /api/v1/listeners`, `GET /api/v1/listeners/{addr}/client_address` and `GET /api/v1/streams`. This slice also **fixes an ordering defect rather than inheriting it**: the internal listener route sorts by listen address, and publishing that sort would have shipped a §24a violation on day one, so the v1 collection is in declaration order while the Console keeps its sorted table. A listener **is the address, not the server block** — several blocks may bind one address, so `server_blocks` counts them and `server_names` is their union. The trusted-proxy policy is a **sub-resource, not an inlined field**: it is the one part of a listener with its own permission (`config:read` to read, `config:trust` to change, because a trusted-proxy range decides which address a request is attributed to and therefore what every allow-list, rate limit and audit record downstream sees), and inlining it would publish one thing in two shapes, free to drift apart. An address no server block binds is `not_found` rather than a default policy, since reporting defaults for a listener that does not exist would tell an operator their listener was configured permissively when it was not configured at all. Streams publish **integer milliseconds in `_ms` fields, never Go duration strings**, and those are the *effective* values after defaulting, so a client reads what the stream will actually do without knowing this server's defaults; `sni_routes` becomes a **sorted list rather than an object**, because operator-chosen keys cannot be schema-described and because a map has no declaration order to preserve — sorting is the opposite call from the collections, for the opposite reason, and leaving it unsorted would publish Go's randomized map iteration as an ordering and make a client diffing two reads see phantom changes. A stream has deliberately no addressable path; the collection is its whole external surface. The contract generator now also checks the **reverse direction**: a resource claiming an `ExternalPath` the contract does not serve fails the build, because a catalogue entry naming an unserved address reads as a promise clients cannot use. `docs/generated/openapi.json` grows to 16 operations. See [docs/admin-api.md](docs/admin-api.md).
- **The `/api/v1` resource collections: routes and upstreams (ADR 0018/0019 §24a, #150):** `GET /api/v1/routes`, `GET /api/v1/routes/{route_id}`, `GET /api/v1/upstreams` and `GET /api/v1/upstreams/{name}`. Both collections return in **declaration order** — server blocks and locations in configuration order, pools in configuration order — because declaration order *is* routing precedence, so a collection that sorted by identifier or iterated a map would misrepresent which route wins a request. Each route carries two different kinds of name: a **durable `route_id`** that survives edits and reordering and is the only thing that addresses a route at `/api/v1/routes/{route_id}`, and a **revision-scoped `selector`** (`listen`, `server_names`, `match_type`, `path`, `match_ordinal`) that is meaningless on its own — which is why every response also publishes the `base_version` those selectors are scoped to. A route with no `route_id` is **collection-only**: it is listed, but it is not addressable under any encoding — not an index, not an ordinal, not a hash of its coordinates — because inventing one would manufacture a second identity scheme with none of the durability guarantees of the first, and an operator would have no way to tell which kind they were holding. The route projection is the existing internal one re-encoded, never a second implementation, so an action's classification, its route id and its match ordinal are computed once; the policy fields report **whether a policy is attached, not its content**, so an auth block naming an htpasswd file does not turn `status:read` into a path disclosure. The upstream collection is built from the configuration and enriched with runtime state joined by name rather than read out of the runtime's snapshot: the order is therefore the configured one, and a pool the runtime has not yet reported on is still listed with its configured backends and an empty `state` instead of vanishing from a collection that claims to describe the configuration — a pool disappearing because a health subsystem had not spoken yet would read as a deletion. Neither collection paginates; history remains the only unbounded one. `docs/generated/openapi.json` grows to 13 operations. See [docs/admin-api.md](docs/admin-api.md).
- **The `/api/v1` configuration read group (ADR 0019 §24/§24a, #150):** `GET /api/v1/config` (versions, authority, drift, staged restart — metadata, no bytes), `GET /api/v1/config/pending-restart`, `GET /api/v1/config/applies/{apply_id}` and `GET /api/v1/config/history`. The apply-result operation is what an apply, stage or rollback polls, and it reports **`terminal` as an explicit boolean**: it answers `202` while pending or finalizing and `200` once terminal, but a non-empty `outcome` is not the terminal test either — `saved_not_live` means the configuration was persisted and the live reload result is not yet known, and a client that stopped polling on it would wait forever for a result that had not happened yet. It carries `boot_id`, so a reconnecting client can tell an evicted record from a discarded ledger, and a `404` says so rather than leaving eviction to be inferred. The history listing publishes **safe metadata only** — no snapshot bodies, because a snapshot *is* a configuration file and may hold literal secret values, and no actor, because attribution is the audit API's surface behind its own permission. It is the only `v1` collection that paginates, since it is the only unbounded one: `limit` defaults to 50 and caps at 200, and an out-of-range value is **rejected rather than silently clamped**, because a client asking for 1000 and receiving 200 without being told has a paging bug it cannot see. `cursor` is opaque and expires as snapshots are pruned. The rollback-only ownership rule the internal apply-lookup route enforces is preserved exactly: an external alias with a weaker check is the authorization drift ADR 0019 §24 warns about. `docs/generated/openapi.json` grows to 9 operations. See [docs/admin-api.md](docs/admin-api.md).
- **Access-log sinks (enablement, selection, file, format, rotation) hot-apply (#98):** every `[observability.access_log]` field is now generation-scoped instead of fixed at startup. `HandlerFactory.buildHandlers` builds and validates a candidate sink set for each reload before Publish and stages its file/syslog closers into the existing `GenerationResources`/`Generation` mechanism — the same seam already used for gRPC connections, plugin runtimes and static-root handles — so a malformed sink (unknown name, unwritable directory, a failed syslog connection) aborts the reload before anything is created, and the previous generation's file handle or syslog connection closes only after its own in-flight requests drain; a long-running request that completes after Publish still logs once through the old generation. The permanent Console Operations-Log tail (`LogTail`) is unaffected by an access-log change: it is a process-lifetime sink appended to each generation's candidate set (when access logging is effectively enabled), never recreated or reset. A pre-existing writability probe (`ensureWritable`) that touched the real configured file path even during a candidate build that could still abort is replaced by `probeWritableDir`, which proves the directory is writable via a temporary sentinel and never touches the real path — closing a real "aborted candidate leaves an artifact" gap now that candidates are built on every reload, not just at startup. `observability.access_log.*` moves from `restart_required` to `hot_reload` in the lifecycle registry. One residual is documented rather than silently risked: a same-path `rotate_max_mb`/`rotate_keep` change builds a new, independent file writer (mutating a live writer's fields while the previous generation might still be writing through it would be a data race); if the previous generation's writer happens to rotate during the brief drain overlap, the new generation's writer can append to the just-rotated backup file until its own next restart or path change — see [docs/known-limitations.md](docs/known-limitations.md). The Console's Access Logging editor and its "requires a restart" copy are updated to match. See [docs/configuration.md](docs/configuration.md#observabilityaccess_log).
- **The `/api/v1` read surface opens: `GET /api/v1/status` and `GET /api/v1/capabilities` (ADR 0019 §24/§30, #150):** the first two operations of the supported external contract. `status` reports the control-plane state of one server — serving and persisted versions, configuration authority and its origin, `config_state`, drift with bounded version/digest evidence, any staged restart, and the last managed transaction — and reports data-plane readiness alongside them **deliberately so the two are not conflated**: drift and a pending restart are control-plane conditions and never make a serving data plane unready, because a data plane that removed itself from a load balancer over an edited file would turn a configuration problem into an outage. `capabilities` reports what the build serves: API version, configuration schema version, the 13 compiled feature flags, and the external operations available, so a client never has to infer capability from an error. Both publish `boot_id` — the process's apply-instance identity, the same value embedded in every `rl_<instance>_<seq>` apply id, so a changed value tells a polling client its replay window and every idempotency binding were discarded — and `ledger_retention` as `{min_terminal_records, min_age_seconds, policy: "evict_after_both"}`, which are **minimum guarantees, not caps**: a terminal record is evicted only once it is both past the age bound and over the count bound, and the bounds are read from the ledger rather than restated so the published contract cannot drift from the behaviour. Every `/api/v1` failure carries the §26 error envelope with a server-minted `request_id` echoed as `X-Request-ID`, **including failures raised before authentication**; a client-supplied `X-Request-ID` is never reflected. The authentication and authorization middleware is unchanged and still shared with the Console routes — one implementation of the check, two renderings of its refusal, selected by the route's classification — because a permission check present on one path and absent on the other is exactly the drift this contract exists to prevent. `docs/generated/openapi.json` grows from 3 to 5 operations. See [docs/admin-api.md](docs/admin-api.md).
- **Shared build-capability reporting (`internal/buildcaps`):** the 13 optional-feature flags moved out of `cmd/jul` into a package that `jul capabilities`, the diagnostics commands and `GET /api/v1/capabilities` all read. ADR 0019 §30 requires the CLI and the API to agree, and one source is the only way to guarantee it; the extraction also removed a **third** hand-maintained copy of the same table that had accumulated in `cmd/jul/diagnostics_cli.go`.
- **TLS termination and hot certificate rotation for the admin listener (#336, closed):** `[admin.tls]` terminates the admin/observability listener with an operator-supplied certificate instead of plaintext, reusing #100's exact `CertProvider`/`DynamicCertProvider` seam rather than a second one — no new listener, provider or rotation path. A candidate certificate is built and validated in the same `PrepareAdmin`/`PreparedCommit` step that already prepares the RBAC policy, so a malformed or missing cert/key pair aborts the whole apply before persistence and both commit together at the same reload boundary; content and same-path rotation hot-apply with no rebind and no dropped connection. `admin.tls.enabled` and `.min_version` are `restart_required`, matching `servers.*.tls`'s own split. Binding the admin listener off-loopback without `[admin.tls]` now produces a new `jul lint` finding (L7); a TLS-terminated off-loopback listener is a supported configuration and the existing off-loopback warning is scoped to the plaintext case. `[admin.tls.client_auth]` optionally requires or requests a client certificate, reusing `servers.*.tls.client_auth`'s exact vocabulary, validation, CA/CRL-loading and verification-callback logic (`server.NewSingleClientAuthBundle`, the single-listener analogue of the data plane's `clientAuthForAddr`) rather than a second implementation; `forward_certificate` is validation-rejected to `"none"` since the admin API has no backend to forward a certificate to. Client-certificate authentication composes with — never replaces — the bearer/RBAC layer: the handshake gates the connection and every request that reaches the handler still goes through the normal auth chokepoint. The whole `client_auth` block is `restart_required`, like the data plane's mutual TLS. Together with #150's ADR 0019 §28.1 `insecure_transport` gate — which recognizes a `[admin.tls]`-terminated listener as satisfying the transport check on any address — this closes #336: a remote mutating `/api/v1` request now succeeds over a TLS-terminated admin listener where the same request in cleartext on a non-loopback bind is refused with `403 insecure_transport`. ACME for the admin listener remains an explicit non-goal; an operator-supplied certificate is the bounded scope of this issue. See [docs/configuration.md](docs/configuration.md#admintls).
- **The closed prepared-runtime component aggregate (#90):** `internal/server/prepared_runtime.go` adds `PreparedRuntime`, the D08 constrained-hybrid mechanism for typed runtime resources that need candidate construction ahead of Publish and bounded, context-scoped retirement of whatever they replace — a closed `RuntimeComponent` enum and `preparedComponent` interface, exactly-once `Commit`/`Abort` mirroring the existing `PreparedCommit` contract, with `Retire` scheduled asynchronously so Publish never waits on it. No production component ships with this issue; #100 is the first consumer.
- **Static TLS certificate/key rotation hot-applies on a retained listener (#100):** a cert/key content or path change on an already-bound TLS address no longer requires a restart. During Prepare, a candidate certificate provider is built and validated (a malformed pair aborts the whole reload before any live mutation, exactly like every other Prepare-phase failure); at Publish, `PreparedRuntime`'s first production component (`ComponentStaticCertificates`) swaps it atomically into the listener's existing `dynamicCertProvider`, before the new handler generation becomes reachable, so a new vhost route can never be selected against a stale certificate mapping. HTTP/3 requires no separate handling: the QUIC listener was already constructed with the exact same `dynamicCertProvider.GetCertificate` callback as the TCP listener, so one swap updates both. Existing TLS connections are never dropped for ordinary rotation — only new handshakes after the swap observe the candidate certificate. `servers.*.tls.cert`/`.key` move from `restart_required` to `hot_reload` in the lifecycle registry; same-path file-content rotation is still detected (via a digest-based identity fingerprint now compared separately from the bind-time listener fingerprint, rather than as part of it). ACME-served addresses are unaffected — they already obtain certificates at handshake time. The dead `ReloadPlan.RefreshCerts`/`reloadCertificates` no-ops from the prior restart-only contract are removed. The admin certificate-status projection now reads each bound listener's actually-installed certificate provider (`Server.LiveCertSummaries`, backed by a `fileCertProvider.Summaries` built once from the certificates loaded at Prepare) instead of re-reading the configured paths from disk on every call — closing not just the rejected-candidate case but the narrower one too: an out-of-band rewrite of a certificate file between reloads, with no configuration change to publish it, can no longer make an unpublished or invalid on-disk certificate appear live. See [docs/tls-acme.md](docs/tls-acme.md#limits).
- **Versioned external admin API contract: route classification, error envelope and generated OpenAPI (ADR 0019 §24-§29, #150):** the admin listener's 63 routes are now explicitly classified for external-contract purposes. `RouteSpec` carries a `Stability` field whose **zero value is internal**, so a route added without anyone deciding is never external by accident; every internal route additionally records *why* it is not external in `internal/admin/route_classification.go`, and a guard test holds that inventory and the route catalog to exact-set equality in both directions — an unclassified route fails asking for the reason, and a route promoted to external without deleting its reason fails too. `/healthz` and `/readyz` are the only `public` routes, which this contract defines as requiring no authentication; **`/metrics` is external *authenticated*, not public** — it requires `metrics:read`, so classifying it public would have published a contract the server does not implement. A new `internal/adminapi` package defines the external error envelope `{error: {code, message, details, request_id}}` with its bounded 22-code catalogue, **one HTTP status per code**, a closed `Details` struct that makes leaking a configuration value a compile error rather than a review finding, and a server-minted correlation id echoed as `X-Request-ID` (a client-supplied value is never reflected). A new `internal/apicontract` package renders [`docs/generated/openapi.json`](docs/generated/openapi.json) from the route catalog and the Go DTOs — never hand-maintained — with `make api-contract-generate` to regenerate and `make generated-check` (already run by `make ci-pr`) failing loudly on drift; generation is deterministic, network-free and byte-identical across clean checkouts, and the document deliberately carries no `servers` block, no example resembling a credential, and no local path or real host. Contract tests assert that every external route appears in the document and every published path is an external route, that permissions and methods agree on both sides, that an internal route is never published, that every error response uses the shared envelope, and that **no `/api/v1` route returns raw configuration or history-snapshot bytes** — both `config/raw` and raw history bodies are withdrawn together, because a history snapshot *is* a configuration file, and both remain available on the internal routes under `config:raw` and `history:raw`. The `/api/v1` configuration operations themselves are not published yet; publishing a `v1` path is a one-way door, so the contract machinery ships ahead of the operations rather than a half-specified path shipping ahead of its contract. See [docs/admin-api.md](docs/admin-api.md).
- **Deterministic local diagnostics and secret-safe support bundles (#155, #156):** added `jul doctor` with stable human/JSON results, read-only network-free defaults, strict/semantic/lint/path/certificate/admin/topology checks, optional bounded runtime and listener probes, and documented exit codes. Added `jul support-bundle`, which invokes doctor in-process and writes a versioned, owner-only, bounded `tar.gz` with fixed collectors, per-artifact SHA-256 checksums, partial-failure reporting, cancellation, path/symlink/no-overwrite protections, and no phone-home or automatic upload. Raw configuration, private keys, environment dumps, traffic and request/response bodies are excluded; optional logs are limited to the configured access-log tail and receive defensive redaction. New CI gates independently require at least 85% coverage for `internal/diagnostics`, `internal/doctor`, and `internal/supportbundle`, plus full-tag race tests. See [docs/diagnostics.md](docs/diagnostics.md).
- **NGINX migration corpus and selected-dimension real E2E (#154):** adds a licensed, sanitized fixture contract; exact assessment and candidate goldens; real Jul replay; and a digest-pinned, network-isolated NGINX reference lane. The first differential finding classifies local `return` redirects as approximated because NGINX expands them to absolute URLs by default while Jul preserves the relative target.
- **NGINX migration evidence closure (#154):** expands the repository-owned corpus to 11 fixtures covering core routing, upstreams, trusted-client identity, TLS/security boundaries, cache/compression classification, FastCGI plus blocked stream/mail sources, and operational/include behavior. A strict `coverage.json` records each minimum category and its residual dimensions; generated `inventory.json` aggregates fixture tiers, categories, result classes/risks/codes, and verdicts without a compatibility percentage. CI checks both artifacts, and the closure record documents protocol-lane decisions, revisit triggers, security/licensing evidence, and rollback.
- **Documentation product-truth reconciliation (#353):** separated feature maturity from delivery state; made `docs/feature-status.yaml` authoritative for both; reconciled README, status, roadmap, documentation index, audit disposition, limitations, compatibility and feature-guide framing with current `main`; explicitly split post-RC client identity, backend trust, routing/response policy, resilience, configuration authority/generated contracts and NGINX assessment/provenance/include work from older GA rows; added drift checks for manifest/status/README/index/version coherence.
- **Generated configuration contract: JSON Schema, machine metadata, and a factual reference (ADR 0019 §21-23, #149):** three new committed artifacts under `docs/generated/` — `config.schema.json` (a JSON Schema 2020-12 document describing the JSON projection of Jul's TOML configuration), `config-metadata.json` (compact per-field machine metadata, keyed by canonical path, including the accepted resource-identity catalog), and `config-reference.md` (an exhaustive, generated field-by-field reference) — all rendered from one normalized model in the new `internal/configcontract` package, joining `config.SchemaPaths()`/`SchemaLeaves()` (structure, the only schema walker), `lifecycle.BuildMetadata()` (disposition), `docs/config-value-contract.json` (audited value constraints), a small new capability registry (build-tag requirements, independent of whether a tag is compiled into the generator binary), a small new resource catalog (identity classification for routes, upstream pools/backends, vhosts, listeners, L4 streams, plugins, and RBAC roles/principals), and per-field descriptions (mostly derived from existing Go doc comments in `internal/config/schema.go`, with a small hand-reviewed override table for the fields that share a comment block). Generation is deterministic, network-free, and byte-identical under lean and full build tags; `make config-contract-generate` regenerates, `make generated-check` (already run by `make ci-pr`) fails loudly on drift. Typed objects reject unknown properties; dynamic maps (`plugins.<name>`, header maps) stay open with a typed value schema; `Duration`/`Size` are pattern-constrained strings, never numbers; `null` is not a valid value anywhere. **Schema validity is necessary and not sufficient**: a document can satisfy the generated schema and still fail `jul check`, whose cross-field rules (shared-listener `client_address` consistency, ACME consistency, `backend_tls` constraints, and more) are not — and are not meant to be — expressible in the schema; likewise a configuration may pass `jul check` while `jul lint` reports an error-severity finding, which the schema never converts into structural invalidity. A durable `route_id` (ADR 0019 §4) is part of the schema: it is classified as `identity_class: durable_id` in the resource catalog, has its own mechanical grammar pattern (`^[a-z0-9][a-z0-9_-]{0,63}$`), and the external `/api/v1/routes/{route_id}` path is only offered for a route that has one.
- **Explicit `managed`/`file_owned` configuration authority (ADR 0019, #148):** `[global].config_authority` declares who owns configuration persistence. In `managed` mode Jul.IA owns the file: Console/API writes are validated and persisted through the existing coordinator, and an external edit to the file is never silently adopted — it becomes *drift*, resolved only through the new authenticated `POST /api/config/adopt-external` (preview at `GET /api/config/adopt-external/preview`, requiring the new `config:adopt` permission). The file watcher and SIGHUP become drift detectors in this mode: they no longer trigger a reload. A restart into unresolved drift still serves the file — refusing to start would turn a configuration problem into an outage — but the managed baseline (persisted adjacent to the config file, alongside a snapshot of the exact last-managed bytes) never advances merely from surviving a restart, so ownership cannot be acquired by an external writer waiting for one. In `file_owned` mode (the default), every mutating admin endpoint — raw/settings/patch apply, the listener trust-policy patch, `stage_restart`/discard, and history rollback — is refused with one stable `409 config_authority_read_only` error before any side effect, and the file watcher/SIGHUP behave exactly as they always have. `controller_owned` is reserved and rejected. The field is `restart_required` and can only change through `stage_restart`.
  - **Required migration:** `config_authority` **defaults to `file_owned`** when omitted — a fixed default, never derived from `[admin].enabled`. A deployment that operates through the Console or the admin API and has never declared this field **becomes read-only at its next restart**; set `config_authority = "managed"` to restore today's write behavior. A file-operated deployment (edits `server.toml` directly, relies on SIGHUP/the watcher) is unaffected. See [compatibility.md](docs/compatibility.md#configuration-authority-default-adr-0019) and [deployment.md](docs/deployment.md#configuration-authority).
- **A location can be matched by method, request header and query parameter (#145, [ADR 0018](docs/adr/0018-bounded-route-matching-and-response-policy.md) §1–§7, §13–§16):** `[servers.locations.match]` gains `methods`, `[[headers]]` and `[[query]]`. A list inside one field is an OR-set; separate fields and separate table entries are ANDed — that is the whole Boolean model, and there is no negation, grouping, expression language, body matching or cookie engine. `headers` and `query` are arrays of tables rather than maps so declaration order survives a round trip, one name can carry more than one predicate, and no Go map iteration can leak into a match, a diff or a validation message. Header names are canonicalized at compile time and matched case-insensitively; values are compared byte-exactly and never split on commas (`Accept: a, b` is one value, which splitting would get wrong for `Date` and `Set-Cookie`). `present` includes present-empty, and `op = "exact"` with an empty value matches only the present-empty case — which is why the schema's `value` is a pointer: an omitted value and an explicitly empty one are different configurations and must not collapse through `Marshal`/`Parse`, which the typed patch API runs on every edit. Header `regex` is unanchored RE2 applied per field line, matching the existing `match.type = "regex"` path matcher. A route listing `GET` also matches `HEAD` (RFC 9110 §9.3.2, and Go's own `ServeMux`), because a route that answers GET and 404s HEAD is a defect an operator discovers in production. `methods = []` is a validation error rather than a way to disable a route, `"get"` is rejected naming `"GET"` while a genuinely lowercase extension method is accepted, duplicates are rejected, and `CONNECT` is rejected because Jul implements no tunnelling and Go gives an authority-form CONNECT an empty path that matches no location.
- **Route selection became a tiered enumeration with fallthrough (#145, ADR 0018 §6):** `matchLocation` returned a winner per tier, so a route that failed a predicate would have *consumed* the request. Selection now walks exact → longest non-root prefix → regex → `prefix "/"`, taking the first candidate whose predicates all match. Path specificity always outranks predicates — a `prefix "/api/v2/"` route with no predicates beats a `prefix "/api/"` route with three — and declaration order is the only tie-breaker at every tier, with the tier tables built once per handler generation so no ordering decision is made per request. **The one behaviour change for a predicate-free configuration:** duplicate `prefix "/"` locations now resolve to the *first* declared rather than the last, which is what `lint.go` has always told the operator, and which only affects configurations lint already flags. A request path that is not rooted — the empty path Go gives an authority-form `CONNECT`, or the `*` of a server-wide `OPTIONS` — now reaches no location and gets the ordinary 404, where the old fallback was returned without any prefix check.
- **A differential precedence gate landed before the router change (#145):** the old selector is frozen behind a test-only copy and both selectors run over every checked-in TOML — 77 server blocks across 57 files — plus every ordered triple of overlapping exact/prefix/regex locations, duplicate coordinates and multiple `prefix "/"` entries, asserting identical selection for every predicate-free configuration with only the enumerated duplicate-`/` divergence allowlisted. On failure it prints the configuration, the request path, both selections and the tier each was found at. It earned its place immediately: it caught that ADR 0018 §6's `/`-fold is wrong. The record folds `prefix "/"` into tier 2 on the stated grounds that a length-1 prefix "behaves exactly as the current `sr.fallback` does", but the fallback is consulted *after* the regex tier — so the fold would let an ordinary `location /` shadow every regex route, which is a silent traffic move on a very common configuration and precisely the outcome §6 exists to prevent. The catch-all keeps its position in its own tier; the record needs an amendment.
- **No automatic 405, and no `Allow` header (#145, ADR 0018 §7):** a method mismatch makes a route non-matching and the search continues; a final no-match is the router's existing 404. `Allow` is a property of the resource, and a gateway route enumerating `["GET"]` says nothing about whether the upstream implements POST — answering 405 on behalf of an upstream it never consulted is an assertion Jul cannot make, and computing the header would publish a host's route topology to an unauthenticated client.
- **Auth, WAF and per-location rate-limit scopes key on a canonical predicate fingerprint (#145, ADR 0018 §14):** the old `listen | names | match.path` key already collided between an exact and a prefix location on the same path, and predicates turn that from unlikely into ordinary. The scope is now a digest over the listen address, the sorted `server_names` set, the match type, the path, the normalized predicate set and a `preflight_widening` bit. It is deliberately *not* the ordinal: a rate-limit bucket carries live state, and an ordinal-keyed bucket would transfer to a different predicate set the moment an operator inserted or reordered a same-path route, silently handing one route's accumulated limiter state to another. **Upgrade note:** `authByScope` and `wafByScope` are rebuilt every handler generation so nothing migrates, but per-location rate-limit buckets are keyed across reloads — changing the derivation resets them once, on upgrade, and orphans are evicted by the store's idle TTL.
- **The typed patch API gained `match_ordinal`, bound to a `base_version` (#145, ADR 0018 §14):** an optional 0-based index among the locations sharing the other four coordinates, in declaration order. Omitted means "there must be exactly one", so every existing client and every existing payload is unaffected, and an ambiguous target is still rejected rather than guessed. A patch that carries it **requires** `base_version` and is rejected with `409` when that is absent or stale: an empty `base_version` is an explicit force-apply, which is safe for a tuple that names a route and unsafe for an ordinal, because inserting a same-path route above the target shifts every later ordinal and would silently edit a route the operator never previewed. It is a revision-relative selector and never an identity — never persisted, never exported as a resource name, never correlated across revisions. A durable external `route_id` remains ADR 0019's.
- **The admin route-test surface calls the router instead of reimplementing it (#145, ADR 0014, ADR 0018 §14):** `bestServer`/`bestLocation` are deleted. They were merely stale before predicates existed and would have become a second matching *semantics* the moment they did. `routeTestRequest.Method` and `Headers` — accepted and discarded since the endpoint shipped — are real inputs now, and two additive optional fields are added: `raw_query`, parsed with the same §4 rules so repeated keys, percent-encoding, `+` and malformed escapes all survive (and *not* derived by splitting `path`, where a `?` stays a literal), and `header_values`, an ordered `{name, value}` list that can express two field lines of the same name, which a `map[string]string` cannot. The result now names every candidate the path produced, the tier it was found at, its `match_ordinal`, and the exact configuration path of the predicate that rejected it — a predicate mismatch is never logged per request, so this is the only surface on which an operator can see one. No predicate value ever becomes a metric label.
- **Unreachable-route lint reports only provable shadowing (#145, ADR 0018 §15):** the coordinate-only duplicate rule is replaced by a subsumption model that fires only when an earlier location has no predicates at all, when the normalized predicate sets are identical, when the earlier method set *contains* the later's, when the earlier has `present` on a name the later constrains, or when both are `exact`/`regex` on the same name with byte-equal values. Everything else — two different regexes, a regex against an exact, disjoint names — is silent. `methods` is an OR-set, so a *subset* of methods shadows nothing (`["GET"]` does not shadow `["GET", "POST"]`), and regex implication is undecidable in general. The rule is deliberately incomplete: a false "this route is unreachable" is worse than silence, because an operator who acts on it deletes a reachable route and loses traffic. The negative cases are tested explicitly.
- **Forwarded-header predicates require a declared trust boundary (#145, ADR 0018 §3):** a predicate on `Forwarded`, `X-Forwarded-*` or an RFC 9440 certificate-assertion name is **rejected by validation** unless the listen address declares a non-empty `[servers.client_address].trusted_proxies` — the precondition ADR 0016 already requires before Jul believes a forwarded field at all. Route selection runs before `setCanonicalXForwarded`, so at matching time those fields hold whatever the client sent, and `X-Forwarded-Proto == https` reads as a security control while being trivially forged. A lint finding alone still admits the configuration, which is not good enough for that; when the precondition holds the predicate is accepted and still produces a `SeverityError` finding, because the trust reaches the declared proxy and not the client behind it. `Host` and `:`-prefixed pseudo-headers are rejected outright, since Go never exposes them in `r.Header` and the predicate could never fire; hop-by-hop names are accepted with a warning.
- **The §16 bounds are measured rather than assumed (#145):** the record labels them conservative and explicitly unmeasured and requires the worst case at each maximum to be recorded. On an M1 Pro: the path-only fast path is **7.5 ns/op with zero allocations** — a location with no predicates parses nothing and evaluates nothing, so existing configurations pay for none of this; a method predicate is 11.6 ns, an exact header 31 ns, a 512-byte unanchored regex 253 ns, all zero-allocation. A location holding the full 16 header predicates of which 8 are 512-byte regexes, every one evaluated, is **889 ns/op, zero allocations**. The 1024-pair query cap is **39.9 µs/op and one 32 KiB allocation**. That last figure is why the parsed query is a pre-sized pair slice rather than a `url.Values` map: the map form measured 116 µs and 207 KiB across 1046 allocations, a 20× allocation amplification of a 10 KiB request line, which is the shape the bound exists to prevent. ADR 0018 leaves the data structure an explicit two-way door and fixes only §4's semantics. The bounds are otherwise left where the record set them; raising one is additive and needs evidence, and this evidence does not point that way.
- **A location can add, set/replace or remove response headers, and enforce CORS (#146, ADR 0018 §8–§12, §15, §16):** `[[servers.locations.response_headers]]` is an ordered `add`/`set`/`remove` list — order is semantically meaningful, so `set` followed by two `add`s is the canonical deterministic multi-value form — and `[servers.locations.cors]` adds a bounded, standards-aligned CORS policy. Both apply outside the cache and outside compression's own headers, to every response the location produces: normal, error (401/403/429/502/413), a cache hit, and a panic recovered after route selection. Validation rejects framing/hop-by-hop names, `Content-Encoding`, any `Vary` operation on a `cache = true` location (§8a — response policy runs outside the cache, so an operator-added `Vary` would be invisible to it and can leak a representation across a variance it truthfully claims to declare), and any `Access-Control-*` operation when `cors.enabled = true` (§8b — CORS is authoritative over that field set). Response values are validated against the full RFC 9110 §5.5 field-value grammar, not only CR/LF/NUL. CORS origins are exact and byte-compared, with no wildcard subdomains and no regex; `allowed_origins = ["*"]` is unconditional (forbids `allow_credentials` and any other entry, grants `Access-Control-Allow-Origin: *` on every response including no `Origin` and `Origin: null`, and correctly omits `Vary: Origin` since the output is constant) while every other policy always appends `Vary: Origin`, including on a disallowed or missing origin. `allowed_methods`/`allowed_headers`/`exposed_headers` govern preflight approval only, never ordinary requests (`match.methods`); `allowed_methods` defaults to the CORS-safelisted `["GET", "HEAD", "POST"]`; none of the three accepts `"*"`; every `Access-Control-Request-Headers` token must be explicitly listed, with no implicit safelist exemption and never reflected back. A preflight is `OPTIONS` with exactly one `Origin` and exactly one well-formed `Access-Control-Request-Method` field line; an approved one gets **204 No Content** with no upstream contact and no cache interaction, and a denied one is **not** short-circuited — it falls through to the ordinary chain and gets whatever that route returns for `OPTIONS`, with no `Access-Control-*` added on its behalf, so Jul invents no status that discloses a policy exists.
- **Three new positions in the per-location middleware chain, nothing existing moves (#146, ADR 0018 §10):** the response-header/CORS wrapper is outermost, applying its operations inside `WriteHeader` immediately before delegating outward — never by pre-setting headers before calling `next`, which is exactly the defect class #332 fixed; a location-scoped recover sits just inside it, so a panic after route selection produces a 500 carrying the location's policy headers instead of an opaque one from the process-wide recover outside the router; and a CORS preflight terminator sits between `ClientCert` and `Auth`, deciding approval first and then guarding exactly once — an approved preflight is rate-limited (its own scope, keyed by the canonical client address, unconditionally) and passed through the location's own compiled WAF, and skips only authentication, because Fetch sends preflights without credentials. `1xx` passes straight through untouched at every layer; a location with neither `response_headers` nor `cors` installs no wrapper and allocates nothing.
- **CORS response headers never enter the response cache (#146, ADR 0018 §11):** the wrapper sits outside the cache, so a stored entry is committed before CORS ever runs — proven end to end by `TestCORSResponseHeadersNeverEnterTheCacheAcrossOrigins`, where two requests from different allowed origins produce one `MISS` and one `HIT` with byte-identical bodies and each response carries its own origin's grant, never the other's. An upstream-authored `Vary: Origin` is never stripped and still creates one cache variant per origin, unlike Jul's own CORS layer, which creates none (`TestUpstreamVaryOriginStillCreatesCacheVariants`) — stripping it would be the §8a leak with the sign flipped.
- **`config.LocationPreflightWidening` reads the real `cors.enabled` field (#146, ADR 0018 §2, §14):** #145 built the matcher-side widening, the `preflight_widening` fingerprint bit, and the subsumption rule against a hardcoded `false`, precisely so this issue would be a one-line flip rather than a second matching path. It now is one.
- **The response-header/CORS bounds are measured, not assumed (#146, ADR 0018 §16):** on the same hardware as #145's predicate benchmarks — a location with neither `response_headers` nor `cors` pays nothing extra (no wrapper is installed); the full 32-operation bound is **7.2 µs/op**; a CORS grant against a 64-origin/32-method/64-header/32-exposed-header policy is **724 ns/op, 5 allocations**; an approved preflight at the same bound, including a 64-token `Access-Control-Request-Headers` line, is **5.6 µs/op**; a denied preflight is **51 ns/op, zero allocations**, since denial never reaches the rate/WAF guards. The count/length bounds on `allowed_methods`/`allowed_headers`/`exposed_headers` are a conservative, documented judgment call (`internal/config/validate_cors.go`) rather than a number the record itself fixes beyond requiring that an unbounded-length entry not count as a bound; raising any of them later is additive.
- **The NGINX importer still does not translate `add_header` (#146):** a plain `add_header` (without `always`) does not apply to NGINX's own 4xx/5xx responses, while Jul's `response_headers` operations always apply — translating the common case would silently widen where the header appears on error paths. It is reported for manual porting, the same as `limit_except`; the reasoning is now in the importer docs. Full typed-patch/Console editing of `response_headers` and `cors` remains ROUTE-03's (#147) — this issue's admin surface projects whether a location has a policy and its CORS fields, and reports any change in a config diff through the existing registry-driven completeness pass, without a new patch operation.
- **Typed patch API for match predicates, response-header operations and CORS (#147, ADR 0018 §1–§9, §13–§16):** `location_set_predicates`/`location_clear_predicates` edit or clear a route's `methods`/`headers`/`query` facets independently — each facet is a pointer so naming one in a request leaves the other two untouched, the same sparse-presence convention `client_address`'s `forwarded_headers` already uses. `location_response_headers_set`/`location_response_headers_clear` replace a route's ordered response-header operations wholesale, and `location_cors_set`/`location_cors_clear` replace its whole CORS policy wholesale — both the same "replace in full" convention `location_waf_set` established, so declaration order (§8's `set` followed by two `add`s) can never be edited into an inconsistent partial state. Every op validates its own grammar (a value required/forbidden per predicate or header operation) before the diff is generated; count/length bounds, the wildcard/credentials conflict and the RFC 9110 field-value grammar remain the validated re-parse's job, exactly as they were for the raw-TOML path. The config diff gained dedicated `response_headers`/`cors` comparators (`diffResponseHeaders`/`diffCORS` in `internal/admin/diff_helpers.go`) that name which operation or field changed — never a header or predicate value, the same omission `locationPredicateSummary` already applies — in place of the generic registry-only visibility #146 shipped. Console UI, NGINX importer mapping and real-server E2E for these ops remain open for this issue.
- **Rollback and audit hold the same no-leak line for the new ops (#147):** `history.snapshot` already stores the exact bytes captured at apply time, so a rollback restores a route's `response_headers` order and `cors` policy byte-for-byte with no dedicated ordering logic to write — `TestRollbackPreservesResponsePolicyOrderAndCORS` pins that through a real apply → apply-again → rollback round trip. `TestPatchAuditDoesNotLeakPredicateOrHeaderValues` proves the audit trail for all three new ops never contains a configured header/predicate/origin value: unlike `recordAudit`'s pattern-based redaction of recognizable credential shapes, an ordinary predicate value is not a secret pattern, so the guarantee has to come from the operation summary never carrying it in the first place, which is what slice 1 already did.
- **Console route editor: guided predicates, response-header and CORS forms (#147):** three new drawers — `PredicatesEditor`, `ResponseHeadersEditor`, `CORSEditor` — call the six typed patch ops, following the same "replace what it displays wholesale" convention `AuthEditor`/`LocationWAFEditor` already use. Response-header rows are reordered with explicit move-up/down buttons rather than drag-and-drop, since order is semantically meaningful and a keyboard alternative is otherwise required anyway. Header/query predicate values and response-header operation values are **not** projected to the Console (`internal/admin/projections.go` already omitted them for #146's response-header boolean, on the grounds that the route-test surface discloses them per-request instead) — editing an existing set therefore opens blank and replaces wholesale, and both drawers say so explicitly rather than silently risking data loss. `LocationProjection.Methods` is a new exception: a method predicate is never operator-sensitive, so it is now projected in full and seeds the predicates editor faithfully, unlike the header/query facets. CORS is unaffected by this: `LocationCORSState` already projected every field, so `CORSEditor` seeds and round-trips it completely. Bundle size grew ~21 KB (557 KB → 578 KB uncompressed, gzip 128 KB → 131 KB) for three full editors and their draft/validation logic; a >500 KB rolldown warning on the main chunk pre-dates this change. Typed-patch/Console coverage for NGINX importer mapping and real-server E2E remain open for this issue.
- **Route detail gains a route-order/precedence note and the three new editors get a focus-management/live-region pass (#147):** `RouteDetail` now shows "N of M routes sharing this match" whenever ADR 0018 §14 predicates make a location's coordinates non-unique, computed client-side from the already-fetched route projection (`match_ordinal`, no new backend field) and silent otherwise. `PredicatesEditor`/`ResponseHeadersEditor` move focus to a new row's name field on add and back to its "+ Add" button on remove, rather than letting either silently drop to the document body; every warning/error region across the three new editors is `role="alert"` so a screen reader announces it without the operator having to find it visually — closing a first gap toward the issue's full accessibility/UX pass, which real keyboard/focus-trap and screen-reader testing still needs to certify (§9).
- **The NGINX importer translates `add_header ... always;`, safe static `Access-Control-*` CORS blocks, and the common `limit_except` shape (#147, §7):** `add_header NAME VALUE always;` maps to a `response_headers` `add` operation — the `always` flag makes the two servers' semantics identical, unlike the plain form (still reported: nginx skips it on 3xx/4xx/5xx, Jul's `response_headers` never does). A location whose only CORS-relevant directives are always-flagged, static `Access-Control-*` headers is translated into `[cors]` (`Allow-Origin` → `allowed_origins`, `Allow-Methods`/`Allow-Headers`/`Expose-Headers` split on commas, `Allow-Credentials`/`Max-Age` mapped directly); a value referencing an nginx variable (the common, insecure `Access-Control-Allow-Origin: $http_origin` reflection idiom) is never translated, and a source combining `Access-Control-Allow-Origin "*"` with `Access-Control-Allow-Credentials "true"` — legal in nginx, forbidden by ADR 0018 §9 — is detected and reported rather than emitted as a `[cors]` block that would fail Jul.IA's own validation. `limit_except METHODS { deny all; }` (or `{ return 403; }`), with no other directive in the block, maps to `match.methods`, with a note that nginx's 403 for the excluded methods becomes Jul.IA's "route does not match" (typically 404) — any other body inside `limit_except` has no single-location equivalent and is still reported. New tests prove every translated shape round-trips through `config.Marshal`/`Parse`/`Validate` cleanly, the same gate `jul import nginx` runs before writing output.
- **Real-server E2E coverage for predicates, response headers, and CORS (#147, §8), plus measured typed-patch-API bounds (§10):** `testdata/console-e2e.toml` gained six fixture locations exercising method-specific same-path selection, header exact predicate + fallback, query predicate + fallback, ordered `response_headers` add/set/remove, and a CORS policy — plus a dedicated `/e2e-mutate/` location isolated for patch-API mutation tests so a failure there can never affect the read-only fixtures. `internal/admin/ui/e2e/real-server.spec.ts` gained ten new tests against the real compiled binary (not mocked): method/header/query selection, response-header ordering including a real multi-value field and a real header removal, allowed/denied CORS actual requests, allowed/denied preflight, an invalid CORS candidate (`allowed_origins: ["*"]` + `allow_credentials: true`) rejected at preview with the live `base_version` provably unchanged, and a response-header edit applied under live traffic followed by a rollback that restores the exact prior operation order — proven against real HTTP responses, not just the stored config. Two §8 scenarios are deliberately not re-derived here: CORS-plus-cache-variant behavior (already proven by `TestCORSResponseHeadersNeverEnterTheCacheAcrossOrigins`/`TestUpstreamVaryOriginStillCreatesCacheVariants`, and enabling the fixture's global cache would risk destabilizing every other test sharing this server process) and NGINX importer assessment (orthogonal to the admin API; covered by `internal/migrate/nginx`'s own round-trip tests from this issue's importer slice). New benchmarks measure the typed patch API at its documented per-field maximums, matching the "measured, not assumed" standard ADR 0018 §16 already holds the router/response-policy middleware to: `location_set_predicates` at 16 methods + 16 header + 16 query predicates is **3.1 µs/op, 20 allocations**; `location_response_headers_set` at the 32-operation bound is **1.7 µs/op, 9 allocations**; `location_cors_set` at every CORS list field's maximum (64 origins, 32 methods, 64 headers, 32 exposed headers) is **11.1 µs/op, 28 allocations** — all far below the latency an HTTP round-trip to the preview endpoint would add on top. The Console editors were already verified to route every edit through the structured patch/preview endpoints rather than a full raw-config fetch (§10's "no unnecessary full raw-config fetches"), consistent with every other guided editor in this codebase.
- **#147 (ROUTE-03) documentation and closure:** `docs/console.md`'s "Response headers and CORS (read-only)" section is now "Match predicates, response headers and CORS", describing the three landed guided editors and the capability matrix gained two new rows (match predicates, response headers/CORS). `docs/known-limitations.md` and `docs/specs/core-gateway-completeness.md` (the programme's own completeness spec, §7 and the Domain 18 programme map) now state plainly what shipped across all six prior slices — typed patch API, diff/audit/history verification, Console editors, NGINX importer mapping, real-server E2E and measured bounds — and what remains explicit, scoped residue rather than a silent gap: full H1/H2/H3-protocol-explicit E2E, and the CORS-plus-cache/error/auth/WAF real-server combinations (proven at the Go integration-test level instead). No config schema, generated JSON Schema/OpenAPI, or lifecycle-registry field changed in this issue beyond #145/#146's already-generated contracts — #147 exposed and edited what those two issues already defined, so `docs/config-value-contract.json`, `docs/config-lifecycle.yaml` and the generated mirrors needed no regeneration.
- **The eleven resilience scenarios are validated, with deterministic test-only fault injection (#144):** connect refusal, slow response, mid-body failure and backend disappearance are injectable from the test binary and **only** from the test binary — a production knob that makes a backend stall or truncate mid-body is a way to degrade a proxy from the configuration file, which is a worse problem than the one it would help diagnose, so keeping it in `_test.go` makes that structural rather than a promise. Scenario 1 pins the correction that reads like a bug: with every backend down the request **is** admitted and released, because admission is capacity and is evaluated before eligibility, so the pending queue never fills during a total outage and the reason is `upstream_connect_failed`, never `proxy_overloaded`. Scenario 3 is the only one where `proxy_overloaded` is correct. The half-open scenario distinguishes a circuit that answered (`upstream_unavailable`, no dial) from a probe that was actually sent (`upstream_connect_failed`), which is the difference between a backend that can recover and one that cannot. The mid-body test asserts that six clients produce exactly six upstream requests; it was verified against a failure that happens *before* any byte is written, which produces nine, so the retry machinery is demonstrably live and the suppression is demonstrably real.
- **Retry amplification is measured, not asserted (#144):** `TestAmplificationUnderTotalOutage` drives 100,000 requests at a pool where every backend refuses and counts every upstream attempt in the retry adapter — the only place that sees all of them, including the ones the budget denied. Measured: **1.10003×** at `retry_budget_percent = 10`, against **3.00×** for the same outage with no budget, so the budget's effect is a measured difference rather than a number in isolation. This also settles the acceptance criterion, which asks for ≤ 1.1×: that bound **is not achievable by this design at any volume**, because `Allow` grants while `retries < floor(primaries * percent / 100) + minFreeRetries` and the free-retry floor is added unconditionally. The 100,000-request run is over by exactly three requests — the floor — not by a proportion. The floor is deliberate (without it a pool with almost no traffic could not fail over at all, which is when a stale connection is most likely) and is an absolute constant rather than a multiplier: at most 3 extra requests per 10-second window whatever the inbound rate, so it cannot produce amplification collapse. The test asserts that the overshoot stays an absolute handful and does **not** grow with load, which is the property that matters. Recorded in `docs/soak-evidence.md`.
- **ADR 0017 Amendment 4, 2026-08-20 — the ≤ 1.1× amplification criterion is amended (#144):** the bare `≤ 1.1×` reading is withdrawn because it is unachievable by the design at any volume, for the reason above. The criterion now reads **≤ (1 + p/100)× inbound + `min_free_retries` per accounting window**, matching the bound the retry budget actually enforces and the property `TestAmplificationUnderTotalOutage`/`TestAnUnbudgetedPoolAmplifiesByTheAttemptCap` assert: the overshoot beyond the ratio stays an absolute handful and does not scale with load. No runtime behaviour changes; only the acceptance criterion's wording does.
- **Clarified the "browser computes no resilience logic" claim (#144, ADR 0017/0014):** the claim is about *decisions* — no backend state, circuit trip or pool `verdict` is ever computed client-side, all are rendered as the server produced them. It does not mean the Console performs zero arithmetic: the Apps list header tallies already-classified backend states for a glance count (e.g. `2/3 available`), which is arithmetic over a closed enum the server already produced, not a health or circuit judgment, and it must never diverge from the server-computed `verdict`. `docs/adr/0017-upstream-resilience-and-overload-control.md` and `docs/console.md` now say so explicitly.
- **`upstream_set_resilience` typed patch operation (#144):** the whole `[upstreams.resilience]` block, editable through the same reviewed preview/diff/apply path as every other structured change, gated by the `config:write` that already covers patch operations — no new RBAC scope, because resilience is not a security boundary. It replaces the block rather than merging into it, matching `upstream_set_health_check`: a partial merge would make the result depend on state the caller cannot see in the request they are sending. Bounds are checked by calling the runtime's own `resilience.Resolve` rather than restating the ceilings where the two could drift, so a value the configuration file would reject cannot be smuggled in through a patch. Because `max_fails` and `fail_timeout` still have a deprecated upstream-level spelling and a configuration carrying both is rejected, setting either through this operation *moves* them out of the old position — reported in the operation summary rather than done silently, since the alternative is an operation that produces a configuration which cannot be loaded.
- **Resilience changes are diffed field by field (#144):** left to the registry completeness pass, changing four limits produced a row for *every* resilience path whether or not it changed, each with empty before/after values and the schema path (`upstreams.*.resilience.max_fails`) as the name — thirteen rows that told an operator nothing about what they were about to apply. `diffResilienceFields` now reports only what changed, named by pool, with real before and after values. An explicit `circuit_half_open_probes = 0` renders as `0 (unbounded)` against `(default)` and carries a warning, because it asks for exactly the behaviour the circuit breaker was introduced to remove.
- **`GET /api/upstreams/{name}/resilience` (#144):** the per-pool runtime view — limits actually in force and which configuration key supplied each, live active/pending/connection counts, the retry budget with its remaining allowance, and per backend the consecutive-failure count, the cooldown deadline and the half-open probes left. This is the surface the per-backend metric label was withdrawn in favour of: an address costs one field in a response queried on demand, where the same address as a Prometheus label cost a time series per pod for the life of the process. One entry per scheme, since a name can serve both an http and an https pool. An unknown pool is a 404 and a pool with every backend down is a 200 with `verdict: "down"` — deliberately different answers, because a pool that has vanished and a pool that is failing call for opposite responses. `status:read` gates it; no new scope. The verdict is produced by the same classifier `/api/apps` uses, and a table test drives every pair of backend states through both to pin that the two endpoints can never disagree. `Budget.Status` reports the allowance without consuming it — a diagnostic that spent what it reported would deny a real retry every time an operator refreshed the page — and a test asserts the reported remaining equals what `Allow` actually grants.
- **Ten bounded resilience metrics (#144):** admission (`jul_upstream_active_requests`, `jul_upstream_pending_requests`, `jul_upstream_connections`), selection (`jul_upstream_backends_eligible`, `jul_upstream_circuit_state`), retry (`jul_upstream_retry_attempts_total`, `jul_upstream_retry_budget_denied_total`), refusal (`jul_upstream_admission_rejected_total`), transitions (`jul_upstream_circuit_transitions_total`) and generation retirement (`jul_transport_retired_total`). Every label is a configured pool name or a closed enum, and **no metric carries a `backend` label** — per-backend circuit detail is a count per state, not a series per address, which is the defect this programme removed. The rejection and transition label sets are asserted *equal* to the reason enum and the backend-state set, not merely contained in them: a value outside the enum would be unbounded cardinality, and an enum member never exported would be a condition an operator cannot alert on.
- **The five live gauges are read at scrape time, not pushed (#144):** admission is the hottest code in the proxy, and a gauge write per admit and per release would cost every request to maintain a number nobody reads between scrapes. A scrape-time collector is also self-correcting — a pushed gauge that misses one decrement stays wrong until restart — and a retired pool simply stops being reported, with no series to delete. `jul_upstream_connections` is sourced from Jul's own dialer because `net/http` enforces `MaxConnsPerHost` internally and exposes no live count; the wrapper's release is idempotent, since a transport may close a connection more than once and a negative connection count would be worse than none.
- **`upstream.admission` span, retry attributes, and an `upstream_reason` access-log field (#144):** a request parked in the pending queue was previously a gap in the trace with nothing accounting for it, and a backoff was unattributed latency. Each attempt span now carries `retry.attempt` and, from the second attempt on, `retry.backoff_ms`, so a trace shows which wait preceded which try rather than one total that explains nothing. Both are numeric attributes — a number recorded as a string cannot be filtered or aggregated by a tracing backend, which is the only reason to record it, so the seam gained `SetInt`. The backoff is computed by the retry driver but belongs on the caller's span, so the driver reports it through a hook rather than the handler guessing.
- The access log's `upstream_reason` is a **format-contract addition**, recorded in `docs/compatibility.md`: a consumer that rejects unknown fields needs updating. The value comes from the closed taxonomy, and because `internal/middleware` takes it as a plain string to keep the dependency pointing one way, a test in `internal/handler` — the lowest package that can see both — asserts the logged set equals the enum exactly.
- Documented that `jul_http_requests_in_flight` and `jul_upstream_active_requests{pool}` legitimately differ: the first counts inbound requests, the second admitted upstream work, so static files, cache hits, redirects and blocked requests appear in one and not the other. The first operator to compare them would otherwise file a bug.
- **A closed upstream failure taxonomy (#144):** eleven reasons in `internal/upstream` — the lowest package every consumer already depends on, so `internal/handler`, `internal/transcode`, `internal/stream`, `internal/auth`, `internal/admin` and `internal/observability` all import downward rather than `internal/stream` having to import `internal/handler`. The client-facing status and the operator-facing reason are deliberately different resolutions of the same event: `upstream_unavailable`, `circuit_open`, `proxy_overloaded` and `backend_at_capacity` are all 503 to a client and are never merged for an operator, because "the backends are gone" and "Jul is deliberately not calling them" call for opposite responses. Overload is 503 rather than 429 — 429 blames the client for a condition that is not theirs, and is already the rate limiter's status — and therefore `UNAVAILABLE` rather than `RESOURCE_EXHAUSTED` on gRPC, since `RESOURCE_EXHAUSTED` maps back to 429 and would contradict the HTTP path. Retry suppression keeps the last attempt's own status, so a spent budget cannot hide a 500 the client needs to see. gRPC codes are stored as numbers to keep the package stdlib-only, with a `grpc`-tagged test asserting each against the `codes` package.
- **Backend state follows the workload, not the address (#295):** a backend's in-flight count, failure history and health verdict were keyed by address alone, and an address is not an identity. Kubernetes recycles pod IPs within seconds, so a replacement pod inherited the failure history of the one it replaced and arrived partway to being taken out of rotation — for failures it never caused. Discovery now carries the provider's own identity: the pod UID from `targetRef.uid` on the `EndpointSlice` endpoint, which `k8sEndpoint` did not parse at all, and Consul's `Service.ID`. DNS, DNS SRV and static servers have none to offer and are unchanged, keeping the address as the reuse key because there is nothing else to go on.
  The identity **narrows** the address rather than replacing it, which is a deliberate limit: a workload that moves address still gets a fresh backend, because `Backend.Address` is read without a lock by the dial path and rewriting it in place would be a data race for the sake of a case — a pod keeping its UID across an IP change — that costs only the state it had accumulated at the address it left. The **dial** identity stays address-based and untouched, because it answers a different question: two workloads at one address are still one place to connect, and retry exclusion within a request must not re-try an address it already tried just because the pod behind it changed mid-request.
  Discovery no longer launders its results through the public server config on the way to the pool. `Pool.UpdateTargets` takes the resolved targets directly, so an identity does not have to become a TOML field to reach the code that needs it — a pod UID is not something an operator writes in a configuration file.
  **Behaviour change:** a Consul service that re-registers with a different `ServiceID` now resets its state, which is the intended semantic for a logically replaced workload.
  The gRPC transcoding connection cache is re-keyed from a bare address to the dial identity and carries the workload identity alongside it, so a replacement pod at a recycled address gets a fresh connection instead of one established to its predecessor. The old connection is **retired rather than closed**, because a stream started against the previous workload may still be draining; the reconciler stays level-triggered, so the worst-case lag between a backend leaving and its connection closing is 60 seconds, now documented.
- **Forward-auth and JWKS gain transport resilience, and fail closed (#293):** both dependencies sit on the request path of every authenticated request, so an unbounded number of subrequests to a struggling auth service is the same amplification this programme bounds everywhere else. `forward_auth.url` and `jwt.jwks_url` now resolve through the shared upstream primitives — a host naming a configured `[[upstreams]]` is load-balanced across replicas, anything else becomes a pool of one — which brings both under the same admission, passive health and retry accounting. `timeout` replaces what was a hardcoded ten seconds in two places; leaving it unset keeps exactly that value.
  **Every failure denies.** An admission rejection, a spent retry budget, a pool with no available backend and — when the breaker lands — an open circuit all deny with `503`; a request is never allowed through unauthenticated because a resilience control fired. That is asserted by test rather than assumed, because "fail open on dependency failure" is a defensible-sounding default in other systems and a critical vulnerability here. The shape carries it: every one of those conditions reaches the caller as an error and the caller denies on error, so the property follows from the structure instead of from a rule each call site must remember. Deliberately verified by breaking it — forcing the error branch open makes both fail-closed tests fail, and the request is *still* denied, because a zero-valued decision is not an allow.
  **The scope is transport only, and that is a decision rather than an omission.** An HTTP response is an answer whatever its status, so an auth service returning `500` forever neither fails over nor removes a healthy replica from rotation, and a `401`/`403` reaches the client unchanged — all pinned by tests that count calls and check backend availability, not just status codes. The two dependencies do not even agree on what failure means: JWKS treats any non-`200` as a refresh failure while forward-auth treats a non-2xx as a legitimate application result, since `401` and `403` *are* the answer. Making `5xx` or `429` trip a breaker needs a generic outcome-classification seam — the same seam `retry_on` needs — so it is one deferred extension with two consumers, not an auth-specific second breaker.
- **Transcoded unary gRPC calls are retried; streaming still is not (#292):** the asymmetry is the point rather than an omission. A unary call's request is an in-memory `dynamicpb.Message`, so replaying it costs nothing and cannot fail, and its response is fully decoded before a byte is written — the whole call sits inside the retry boundary. A streaming call has already written framing by the time it can fail, and replaying it would deliver a second stream into a client consuming the first; native gRPC passthrough is opaque HTTP/2, where Jul cannot frame messages or even tell unary from streaming. Both stay unretried, and a test pins that a dead backend at the head of the pool ends a streaming request where the unary path would have failed over.
  The idempotency gate reads **both** available signals: the HTTP binding (`GET`/`HEAD`/`OPTIONS`/`TRACE`/`PUT`/`DELETE`) **or** the method's own `idempotency_level` of `NO_SIDE_EFFECTS` or `IDEMPOTENT`. The annotation is consulted because the binding alone is too coarse — a method mapped to `POST` purely because it takes a request body may still be declared side-effect-free, and ignoring that would discard an explicit statement by the API's author. **`IDEMPOTENCY_UNKNOWN` is never retried**, because silence is not a promise and the method most likely to be silent about it is the one that charges a card. Only `UNAVAILABLE` and a failure to establish the connection are retried; every other code is the application's answer, and asking a second backend the same question returns the same answer more expensively while doubling load on a service already saying no. The failed backend is excluded from re-selection, and a connection-establishment failure keeps its own `502` rather than decoding an absent response into some status code.
  The override-merge rule and the retry-safe method list move to `internal/upstream` as `Pool.RetryRequestFor` and `RetrySafeMethod`, so the HTTP proxy, the CGI adapters and the transcoder share one definition. A method list that drifted between adapters would mean a request retried on one route and not on another for no reason anybody could state — and the transcoder cannot import the handler package, so without a shared home the list would have been duplicated by construction.
- **FastCGI and uWSGI become retry adapters (#291):** both now answer to the shared decision function from #290 rather than to protocol-local rules, so an FPM or uWSGI instance that is down costs one failed dial instead of the request — which is what making them pool members in #285 was for.
  Reaching the retry boundary meant replacing `gofast.NewHandler`. That handler hardcodes `502` for a dial failure and `500` for a session failure and reports both with `log.Printf` to the **global** logger, ignoring its own `SetLogger` on exactly those paths, so a FastCGI backend problem bypassed Jul's status mapping, its bounded reason taxonomy, its structured logger and its per-pool log throttle all at once. Jul now drives gofast's three exported steps itself — `newClient`, `sessionHandler`, `WriteTo` — with the retry loop around the first two, which is also the only way the boundary becomes expressible: `WriteTo` is the moment a byte can reach the client. **No vendored changes.** uWSGI's send side is factored into one step for the same reason, so its boundary is everything before `writeCGIResponse`.
  One correctness trap is worth recording, because it would have shipped as silence rather than as a failure. The HTTP path tests replayability with `Body == nil || GetBody != nil`, which is right for the outbound request `httputil.ReverseProxy` builds — it nils the body when there is none — and **silently wrong for a server request**, where `Body` is always non-nil and merely returns EOF immediately. Copied verbatim into the CGI adapters it reports "not replayable" for every request and disables retry entirely, while looking correct in review and passing every test that does not count attempts. `replayableBody` now recognises a body-less request explicitly.
  The other half of that is a deliberate limit rather than a gap: `net/http` never sets `GetBody` on a server request, so a CGI request that really carries a body is attempted once even with a retry-safe method. Buffering it to make it replayable is precisely the unbounded-memory failure this programme exists to prevent. Both halves are pinned by test — the rewind path with an explicit `GetBody`, and the production behaviour without one.
  Passive health and the dial-failure log throttle now apply per attempt on both adapters, so a backend outage cannot be noisier or quieter through the CGI path than through the HTTP one, and the FastCGI application's stderr stream is reported through the structured logger with the request id instead of `log.Printf`.
  The retry boundary turned out to fall slightly earlier than it first appears. A FastCGI backend that accepts the connection and closes it without answering does **not** fail the session step — the write is buffered, so the failure is only observable while reading the response, and `WriteTo` reads from the backend and writes to the client in the same step. Retrying there would require buffering the whole response first, which is the memory failure this programme exists to prevent, so it is not retried and a test pins that rather than leaving the next reader to rediscover it.
- **Retry gains a deadline, bounded backoff and a budget (#290):** `balancingTransport.RoundTrip` retried with **no backoff, no overall deadline and no budget**, and with `proxy_retries` unset it tries every distinct backend once — so a *total* outage multiplied upstream load by the backend count, at the moment the upstream could least afford it. Five keys bound it: `retry_attempts`, `retry_deadline`, `retry_backoff_initial`, `retry_backoff_max` and `retry_budget_percent`. Every default reproduces today's behaviour exactly.
  The eligibility rule is now **one pure function** rather than a condition scattered through a transport, so the CGI adapters and the transcoder can answer to it without re-deriving it, and it is table-tested exhaustively — including the **precedence** between conditions, because a rule that returns the right yes/no with the wrong reason sends an operator to tune a control that was never involved. A response whose first byte has been delivered can never be retried whatever the budget says, and reporting "budget exhausted" for it would be a lie with a plausible fix attached.
  **The deadline dominates the sequence, not the attempt**: the effective bound is `min(request deadline, start + retry_deadline)` and every attempt and every backoff sleep runs under it, so three attempts against a three-second deadline take three seconds rather than nine. Backoff doubles with **full jitter**, drawn uniformly from `[0, interval)` — half-jitter would halve the spread for no benefit, and spread is the whole point, since every client of a backend that just died otherwise computes the same interval and returns together. When the clamp leaves no room to sleep *and* attempt, the loop stops rather than sleeping: waking at the deadline only converts a failure into a slower one.
  **`retry_budget_percent` is what actually bounds amplification.** `retry_attempts` caps one request and does nothing about a thousand requests retrying at once, which is the case that takes an upstream down. Over a trailing window retries are permitted while `retries < floor(primaries * p / 100) + 3`, claimed by CAS so the bound is exact under concurrency — pinned by a test that would catch a read-then-increment race the race detector cannot see, because it is a lost update rather than a data race. That bounds upstream load at `(1 + p/100)×`, so 1.1× at `p = 10` against up to 3× for an unbudgeted `retry_attempts = 3`. The free floor of three exists so a nearly idle pool can still fail over, which is exactly when a stale pooled connection is most likely. The window counters live on the pool and a policy swap changes only the percentage: **a reload does not refill the budget**, because a reload during an incident is the least appropriate moment to forgive the retry load that helped cause it. Two locations sharing a pool share one window, which is correct — the budget protects the backend, not the route — and documented because it is surprising.
  Two regressions are pinned because violating them is a correctness failure rather than a performance one: **no retry after a response byte has been delivered**, and **no TLS downgrade on failover** — a backend whose scheme does not match an `https` route is refused before being dialled, and the refusal is terminal, since retrying into the next plaintext backend would be the same downgrade one hop later. A fuzz target over window rotation with arbitrary forward *and backward* clock jumps asserts the real contract, that every granted retry satisfied the bound at the moment it was granted; 3.5 million executions found no violation. Along the way it established a property worth stating rather than hiding: a retry is recorded in the bucket it was granted in while the primaries justifying it may span both, so when the older bucket ages out the stored ratio can briefly read above the limit. Nothing is over-spent and the effect is self-correcting; ageing retries out with the traffic that earned them would need a timestamp per retry and would make the hot path allocate. `BenchmarkRetryBudgetAllow` is **0 allocs/op** at 44 ns, and the decision function 0 allocs at 7.5 ns.
  **`proxy_retries` is deprecated, not removed.** It is a live, consumed public field and Jul rejects unknown TOML fields strictly, so deleting the spelling would turn working configurations into startup *and reload* failures. `retry_attempts` becomes the canonical name at both scopes so the override rule reads as one word overriding the same word; setting both on one location is a validation error rather than a silent precedence nobody can read off the file. The four stateless retry keys are location-overridable with a zero inheriting rather than meaning "unlimited" — the rule `max_connections_per_backend` already follows — while `retry_budget_percent` owns a window and stays pool-scoped, enforced by the type rather than by a validation rule that could drift from it. Implements the first slice of [#142](https://github.com/victornife/jul/issues/142).
- **Upstream resilience, as one capability (#141, closing work in #287):** the four slices that follow compose into a single property — **the amount of concurrent work Jul will hand a backend is bounded, and the bound is the same object no matter which protocol asked for it.** HTTP/1.1, HTTP/2, HTTP/3, WebSocket upgrades, server-sent events, native gRPC, gRPC transcoding, FastCGI, uWSGI and L4 TCP all acquire from one per-pool admission counter and hold it for their whole unit of work; UDP is bounded per listener by `max_udp_sessions` instead, because it has no client to park and no way to signal a rejection. [docs/upstreams.md](docs/upstreams.md#the-accounting-model-in-one-place) now states the five quantities — pool-active, per-backend-active, pending, physical connections, UDP sessions — in one table, together with why `jul_http_requests_in_flight` and `jul_upstream_active_requests` legitimately disagree: the first counts inbound requests including cache hits and rejections, the second only the subset admitted to a backend, so a deployment that forced them to match would be lying about one of them.
  The sizing guidance is measured rather than asserted. `max_pending_requests` is the number most likely to be set wrongly, because admission is innermost: a parked request already holds a parsed `*http.Request`, its header maps and any auth or WAF context, so the waiter structure is a rounding error beside it. Measured at **~7.5 KB of live heap per parked request** (200 parked → ~1.5 MB), which is two orders of magnitude above what the waiter struct alone would suggest. `max_active_per_backend × backend_count` must reach `max_active_requests` or the pool limit is unreachable; `jul lint` warns for static server lists and necessarily cannot under discovery, where the metric is the authority.
  Evidence at this SHA: a cross-protocol churn test that drives all four handler families against concurrent policy swaps and is clean under `-race`, with counters at zero and goroutine count flat at quiesce; a fuzz target over acquire/release/cancel/reload/backend-update interleavings (**70 007 executions, zero invariant violations**) asserting `0 ≤ Q_p ≤ max_pending`, `A_p ≥ 0` and `Σ A_b ≤ A_p`; a 256-deep saturated queue that adds no goroutines; and `BenchmarkProxyRoundTrip`, which did not previously exist, showing **no significant change** against the pre-programme baseline (58.1µs vs 63.3µs serial, p=0.315, n=10; 32.09µs vs 31.78µs parallel, p=0.383, n=20) at a cost of exactly two allocations per request for the release closure. `BenchmarkAdmit_*` answers the open question of whether the counter needs sharding with data rather than intuition: 23–28 ns uncontended and 155 ns at `GOMAXPROCS=16` fully contended, which is ~0.27% of a ~57µs request path — **sharding is not justified**, and the benchmark is committed so the answer can be rechecked when the ratio changes.
  **The 24-hour soak is recorded.** The consolidated `burn-in-current.toml` profile shares `burn-in-resilience.toml`'s bounded/unlimited pools, and the ADR-0005 final soak (~25h, 100M+ requests, continuous `-fault` backend-outage injection) exercised them: `jul_upstream_active_requests`/`jul_upstream_pending_requests` returned to exactly 0 after every fault window, with zero unexplained errors. See [docs/soak-evidence.md](docs/soak-evidence.md#2026-09-19--final-soak-adr-0005-procedure-c-burn-in-currenttoml-25h-linux) for the full record, including two recorded (non-blocking) deviations.
- **L4 TCP admission and a stream-owned upstream registry (#286):** TCP stream routes were unbounded — `handleTCP` counted connections for metrics and nothing more, and no TCP concurrency limit existed anywhere in the repository. `[upstreams.resilience] max_active_requests` now bounds them, meaning **concurrent connections**, because at layer 4 the connection is the unit of work; a connection over the limit is closed without a response, since a raw socket has no status code to send, and the rejection is counted under a bounded `overloaded` reason. **UDP is deliberately untouched.** `max_udp_sessions` already bounds it per listener with LRU eviction of an idle victim, which is the protocol-appropriate answer where there is no client to park and no way to signal a rejection, so setting `max_active_requests` on an upstream reached by a UDP route is now a **validation error** rather than a second, disagreeing admission mechanism. The resulting asymmetry — UDP capped per listener, TCP per pool — is documented rather than left to be discovered. `stream.Server` now owns its own `upstream.Registry` instance: the HTTP one is a single global staging transaction driven by the handler factory under one mutex, while stream reload is a separate fan-in, so sharing it would have meant restructuring the apply transaction for no gain in fidelity — an upstream referenced by both an HTTP location and a stream route already had two independent pools. That closes a real gap: stream pools were rebuilt on **every** stream reload, so an L4 backend lost its in-flight accounting each time the configuration was touched for any reason. Preflight validation stages into a transaction it always aborts, so checking a candidate configuration cannot disturb a live pool.
- **FastCGI and uWSGI become upstream pool members (#285):** they were the least protected path in Jul's entire data plane. `newFastCGIHandler` built `gofast.NewClientPool(factory, 0, ...)` and `uwsgiHandler` dialled per request, so concurrent backend connections were unbounded, with no load balancing, no health checking and no failure accounting — while PHP-FPM's fixed `pm.max_children` makes bounding concurrency *more* valuable there than for a typical HTTP backend, since admitting past it only builds a queue inside the application server where Jul cannot see it. `fastcgi_pass` and `uwsgi_pass` now accept a named upstream or a literal socket and resolve through the registry exactly as `proxy_pass` does, so both gain admission, balancing, active health and passive failure accounting. `Backend` and `BackendIdentity` carry a `Network` (`tcp` or `unix`) derived from the address form by one shared parser, `[[upstreams]] servers` accept `unix:` addresses, and TCP probes dial the backend's own network — so an FPM pool of unix sockets is a first-class upstream. An `http` health check against a unix-socket backend is a validation error rather than a probe that can never succeed, because there is no host to put in a URL. `uwsgi_pass` honours the location's `proxy_connect_timeout` instead of a hardcoded ten seconds.
- **Backend connection bounds, and admission for native gRPC and transcoding (#284):** `max_connections_per_backend` bounds physical sockets to one backend host, mapping to Go's `MaxConnsPerHost` — the only lever that limits sockets without defeating connection pooling and that honours the request context while a request waits for a dial. It is stateless, because a transport is already built per route, so it may be set on `[upstreams.resilience]` or on `[servers.locations.resilience]`, with the location winning; a location value of `0` inherits rather than meaning "unlimited", because every other zero in this configuration means "not set" and one field reading its zero the other way would be a trap. Two exemptions are deliberate. It does **not** apply to native gRPC or gRPC transcoding, where one HTTP/2 connection carries every stream and a socket bound would therefore bound nothing — `jul lint` warns when it is set on such a route, because silence would leave an operator believing a limit is in force. And **health-check clients are exempt**: probes are built on their own client, so a pool whose sockets are all busy serving traffic can still dial a probe and notice a backend recovering, where a shared bound would leave a saturated pool unable to observe its way out. Native gRPC passthrough and gRPC-JSON transcoding now acquire pool admission, which they could not before: `NewGRPCProxy` returned a bare `*httputil.ReverseProxy`, so both are wrapped in one shared handler that admits before the call and releases when it returns. That duration is the honest one — for a server, client or bidirectional stream it is the stream's whole lifetime, so a gRPC stream open for hours counts as one busy request for all of it, and an overloaded gRPC route answers `UNAVAILABLE` (via HTTP 503) rather than `RESOURCE_EXHAUSTED`, which maps back to 429 and would contradict the HTTP path. Closing a retired generation now also drops the gRPC transport's idle HTTP/2 connections, which nothing previously did. The accounting matrix is documented and asserted per protocol: HTTP/1.1 with and without keep-alive, concurrent HTTP/2 streams, real QUIC streams over one HTTP/3 connection, WebSocket for the full upgraded-connection lifetime, server-sent events, gRPC unary and streaming, and transcoding. One property that looks like a leak and is not is pinned by test: an upgraded connection ends when **both** directions end, so a backend closing its half while the client's half is still open does not release the slot — the tunnel is still open. `max_connections_per_backend` is `hot_reload`, because transports are already rebuilt with the generation that owns them.
- **Upstream admission and overload control, `[upstreams.resilience]` (#283):** Jul accepted every request that reached a proxy route and pushed it at a backend, so an overloaded upstream absorbed unbounded concurrency and the operator's only lever was an inbound rate limit that cannot know what a backend can take. Four pool-scoped keys now bound it: `max_active_requests` (admitted logical requests, streams and connections), `max_active_per_backend`, `max_pending_requests` and `pending_timeout`. **Every default is zero and every zero reproduces the previous behaviour**, so an upstream without the block is unchanged — with one deliberate asymmetry: `max_pending_requests = 0` means *no queue*, not an unlimited one, because an unbounded pending queue is the out-of-memory failure the control exists to prevent and it must not be expressible. The primitive is counters plus limits rather than a rebuilt one: a CAS fast path that takes no lock below the limit, and above it a bounded FIFO in which the parked goroutine is the inbound `net/http` goroutine that already exists, so a full queue costs no goroutines of its own — a counting channel cannot be resized on reload, `x/sync/semaphore` cannot bound its waiter list, and `sync.Cond` cannot honour request cancellation, so none of the three could implement it. Releasing a slot hands it directly to the head of the queue instead of decrementing, which is what makes the queue strictly first-in-first-out, stops a late arrival barging past a request that is already waiting, and makes recovery after a limit decrease monotonic. `max_active_per_backend` is applied as a **selection filter** and never as a second queue: a saturated backend is simply not a candidate, because queueing inside backend selection would block one backend's traffic behind another's, and a request holding a pool slot while it waits for a backend slot is a deadlock. Rejection is `503` with `Retry-After` and never `429` — `429` says the *client* sent too many requests, and a saturated pool is not the client's fault. Admission sits innermost, immediately around the upstream call, so a cache hit or a WAF-blocked request never consumes a slot while background cache revalidation correctly does; the cost is that under sustained overload Jul still pays full WAF and authentication work for requests it then rejects, which is accepted because counting exactly the work that reaches a backend is worth more than saving CPU on the rejection path. All four keys are `hot_reload`: the resolved policy is swapped into the live pool as an atomic pointer and the pool is deliberately **not** rebuilt, since rebuilding would discard the very counters the limits govern — so a lowered limit never evicts requests already in flight, the overshoot only ever shrinks, and a raised limit wakes queued requests at once. `pending_timeout` may not exceed `global.shutdown_timeout`, and a forcibly retired handler generation wakes its own queued requests with a `503` rather than letting them be admitted onto a transport that is about to close. The controls are stateful, so they are pool-scoped only and a `[servers.locations.resilience]` block is rejected rather than silently ignored; a literal `proxy_pass` target still builds an unregistered pool of one, so its counters reset on reload, which is now documented as a reason to name an upstream. `jul lint` warns when `max_active_per_backend` multiplied by the backend count cannot reach `max_active_requests` (the pool limit is then unreachable while the pending queue sits empty) and when a queue is configured with no timeout. Implements the first slice of [ADR 0017](docs/adr/0017-upstream-resilience-and-overload-control.md).
- **Bounded observability for backend dial failures, stream and HTTP alike (#275):** a dial failure was logged once per connection/request with no throttle and no counter — a log-amplification vector during an ordinary backend outage, no attacker required, called out but deliberately left unfixed alongside the route-miss/PROXY-protocol throttling in #136 because throttling it without a counter would have traded the flood for a blind spot. `jul_stream_backend_dial_failures_total{proto,reason}` (TCP/UDP) and `jul_http_backend_dial_failures_total{reason}` (reverse proxy) now count every failure — `reason` is the bounded set `timeout`/`refused`/`no_backend`/`other` — regardless of whether the accompanying line is emitted. The log itself is bounded without losing the signal: `Pool.MarkFailure`/`MarkSuccess` now report whether a call actually tripped or cleared a backend's passive-health cooldown, so that rare transition is logged unconditionally (`stream: backend marked down` / `recovered`, `proxy backend marked down` / `recovered`) while failures against an already-known-down backend are a 10-second throttled heartbeat per pool, reusing the same throttle for the stream dial site and the HTTP `RoundTrip`/`ErrorHandler` sites so a backend outage cannot be quieter on one transport than the other. The transition hook is shared with the active health checker's `HealthHook` (wired once by the registry, independent of whether `health_check` is configured), so a passive, dial-triggered trip now reaches the same gauge and Console Upstream Health History entry an active probe failure already did — closing the passive-health logging gap noted in ADR 0017. Client-cancelled requests and backend-TLS-identity failures (already handled via `tls_failure`) are excluded from the new counter and throttle. The Console Status overview gains a "Backend dial-failure accounting" row under Observability; it stays config-driven (no live counter value), consistent with that panel's existing contract.
 conveying a verified client certificate to a backend was possible only through operator-named headers carrying `$ssl_client_*` variables, and Jul overwrote *the headers the operator happened to list*. Anything not listed — an `X-Client-DN` the backend trusted but the `headers` block did not mention — flowed through from the client untouched. Address identity has never had that gap, because `X-Forwarded-*` is cleared and rebuilt on every proxied request regardless of configuration; certificate identity now works the same way. `Client-Cert`, `Client-Cert-Chain` and the pre-standard `X-Forwarded-Client-Cert` are stripped from **every** proxied request, including ones where no client certificate was negotiated, as RFC 9440 §2.4 requires. `[servers.tls.client_auth] forward_certificate = "leaf"` (or `"chain"`) then emits Jul's own assertion in the standard encoding. The standard is preferred over the NGINX variables because it declined exactly the design they represent — it carries the whole certificate rather than cherry-picking fields, having observed that per-deployment field names make independent implementations "cumbersome or even impossible" to interoperate; `$ssl_client_*` remains as the migration path. The DER is retained on the request only when a listener asks for forwarding. One limit is stated rather than implied: Jul cannot sanitize an arbitrary operator-chosen header name, because it cannot know a backend trusts it.
- **PROXY protocol on HTTP listeners (#136):** a TCP load balancer that preserves the client with the PROXY protocol rather than a forwarding header — AWS NLB, GCP TCP LB, HAProxy in TCP mode — had no expression in the configuration, so those deployments simply lost the client address. `proxy_protocol = "in"` on a `[[servers]]` block strips the header ahead of the TLS wrap and makes the advertised address the listener's transport peer, so every consumer above it behaves as for a direct connection, and a CDN in front of the balancer still composes on top through `X-Forwarded-For`. `client_address.trusted_proxies` is required and names the balancers permitted to assert an address; a connection from outside the set is refused rather than served on its own address. Enabling it together with HTTP/3 on one listener is a validation error: QUIC negotiates TLS inside the transport and carries no plaintext framing, and a listener must not derive the client address two different ways depending on the protocol a client negotiated. The parser moved to `internal/proxyproto` so the L4 and HTTP boundaries share one implementation.
- **`jul lint` warns when server blocks sharing a `listen` disagree about a listener-scoped field (#258):** `read_header_timeout`, `read_timeout`, `write_timeout`, `idle_timeout`, `max_header_bytes`, `h2c`, `http3.enabled` and `http3.alt_svc_max_age` are resolved once per listen address, so a divergent value in a sibling block was silently discarded while the configuration parsed, validated and linted clean. The diagnostic names both the winning block and the ignored one. It is a **warning**, not an error: the behaviour is long-standing and some configurations depend on it, so promotion can follow evidence. Agreeing or omitted values stay silent, and distinct listen addresses are unaffected. The rule itself — first-wins for the timeouts and byte cap, any-wins for `h2c` and `http3.enabled` — was previously undocumented and is now stated in `docs/configuration.md` and `docs/core-http.md`. A pair of cross-check tests keeps the lint's field list and the lifecycle registry's listener-bound classification from drifting apart: a new bind-time field must be either linted or explicitly exempted, with its reason recorded.
- **Active health probes verify a backend exactly as live traffic does (#140):** the probe client now uses the pool's resolved `backend_tls` policy, closing the ADR 0016 §9 contract — a backend is never reported healthy under weaker verification than the requests Jul will send it, and, just as importantly, a private-CA backend that live traffic verifies is no longer reported *unhealthy* because the probe could not. Probes follow the **pool's** policy: a route-level override governs that route's traffic only, since a pool may serve several routes with different overrides. Raw TCP probes are unchanged — they are reachability checks and have never represented identity verification.
- **Backend TLS trust status row (#140):** `runtimeStatus` emits an Upstreams row with bounded counts — how many pools and routes declare a policy, how many pin explicit peer identities, and how many disable verification — asserted in `TestStatusAPI`. No upstream name, host, certificate subject or file path is projected. `backend_tls` now carries a `docs/feature-status.yaml` entry and the matching `docs/status.md` row at **Beta**, since it is merged but not tagged, released or soaked.
- **Native gRPC and transcoding enforce `backend_tls` (#139):** `newGRPCTransport` builds its TLS config from the resolved policy, and `internal/transcode` dials with `credentials.NewTLS(policy.ClientConfig())` in place of the hard-coded `MinVersion: tls.VersionTLS12` — which the policy reproduces exactly when no block is configured, so a backend without one behaves as before. The gRPC-JSON **reflection** fetch uses the same policy as the transcoded calls, so descriptor discovery cannot reach a backend that live traffic would refuse. Transcoding resolves its policy from `grpc_transcode.target`, not from `proxy_pass`, so the right pool's block applies. ALPN advertises `h2` explicitly on these transports, because they speak HTTP/2 only and a backend that negotiated `http/1.1` would break gRPC framing.
- **No downgrade to cleartext h2c (#139):** a TLS gRPC route refuses to dial a backend whose scheme is not `https`, mirroring the HTTP proxy's refusal to downgrade, so no failover or discovery result can move a call off TLS.
- **The HTTP reverse proxy now enforces `backend_tls` (#138):** `newProxyTransport` receives the resolved policy and builds its `TLSClientConfig` from it, so a private-CA backend, a backend client certificate, an SNI override and explicit peer identities all take effect for named upstreams and literal `https://` targets alike — including WebSocket and streaming upgrades, which are verified by the same policy rather than bypassing it. Policies are resolved while the handler generation is prepared, so unreadable or mismatched material aborts the reload instead of failing the first request. `ForceAttemptHTTP2` is retained, so HTTP/2 is still negotiated with a custom TLS config. A location's block overrides its pool's for that route; they are never merged.
- **Transport ownership follows the handler generation (#138):** each proxy handler owns its `http.Transport` and is staged into the generation, so a `backend_tls` change produces a new connection pool and a request admitted after the change cannot reuse a keep-alive or HTTP/2 connection established under the previous trust. The retiring generation closes its idle connections when it retires; requests already in flight finish on their own connection under the generation's existing drain contract. Proven by a test that warms a connection under one policy and shows the next generation refusing to reuse it.
- **Bounded backend-TLS failure categories (#138):** a handshake failure is logged alongside the proxy error as one of `unknown_authority`, `hostname_mismatch`, `peer_identity_mismatch`, `client_certificate`, `certificate_expired`, `certificate_invalid`, `tls_version`, `tls_handshake` or `tls_other`. The category is the whole payload — no host, address, certificate subject, SAN, file path or raw error text is derived from it — so it is safe to grep today and to count later. Documented in `docs/troubleshooting.md` with the fix for each.
- **No TLS downgrade on the data plane (#138):** a route configured for `https` refuses to dial a backend whose scheme is not `https`, so no retry, failover or discovery result can move a request from TLS to plaintext. The request fails instead, with an explicit reason.
- **`backend_tls`: one outbound trust policy for every backend client (#137, ADR 0016):** a new block under `[[upstreams]]` and `[[servers.locations]]` declares trust roots (`ca_file` with an explicit `ca_mode` of `system`, `system_and_file` or `file_only` — never inferred from the presence of a file), a client certificate for mutual TLS, the verified `server_name`, a `min_version` floor defaulting to 1.2, and explicit prefixed `peer_identities` (`dns:`, `uri:`). The new dependency-light `internal/backendtls` package resolves it into one immutable `Policy` that every consumer will share; `ClientConfig()` returns a fresh `*tls.Config` per caller, so a transport that sets `NextProtos` cannot affect another. Peer identities are ORed and checked through `VerifyConnection` — **after** Go's standard chain and hostname verification, never instead of it — so no configuration can use an identity check to skip validation. A discovery-returned address is a dial destination only: the configured logical name stays the verified identity, closing the registry-poisoning path where an attacker would otherwise choose both the address and the name it is checked against. The policy carries a content-based fingerprint (digesting the CA and client-certificate bytes, never the key) so a transport generation can be keyed by it, and a status-safe `Metadata()` projection that contains no path, no CA contents and nothing derived from the private key. Real TLS handshakes prove the behaviour: a private CA succeeds against the right name and fails against the wrong one, system roots reject a private CA, a matching identity passes, a non-matching one fails, and an identity alone does not rescue an untrusted chain.
- **`docs/upstreams.md` (#137):** a new document for pools and backend trust — trust-root modes, mutual TLS, the verified name and its discovery interaction, peer identities, the insecure bypass, where the policy may be declared, and the reload contract. Also `testdata/backend-tls.toml`, a runnable example covering a private CA, mutual TLS, a route-level override and an IP dial with an SNI override, accepted by `jul -check`.
- **Listener-granularity trusted-proxy API and Console surface (#259):** `PATCH /api/listeners/{addr}/client_address` writes one policy to every `[[servers]]` block sharing the address, atomically and through the same validated apply path as every other structured change; `GET` on the same path, and `GET /api/listeners`, return the effective policy per listener. The URL is deliberately listener-shaped rather than block-shaped, because identity is derived per listen address before the `Host` header selects a block — a per-block endpoint would fail validation whenever siblings exist. The Console's Security panel lists every listener's posture (ranges trusted, header preference, hop limit, and a badge when a range covers the whole address space) and edits it in a drawer that states the change covers every block on the address, performs no validation of its own, and treats "always use the transport peer" as the explicitly-empty header list rather than a default. `client_address` now appears as a **Trusted client address** row in the Console status overview, asserted in `TestStatusAPI`, and as a **Beta** entry in `docs/feature-status.yaml` and `docs/status.md` — Beta and not GA because the capability is merged but not tagged, released or soaked.
- **NGINX realip import (#259):** `set_real_ip_from`, `real_ip_header` and `real_ip_recursive` translate into `[servers.client_address]`, inherited from the `http` block exactly as nginx inherits them. Unsupported forms — `real_ip_header proxy_protocol`, `real_ip_recursive off`, a unix-socket peer, a hostname or a prefix with host bits set, and nginx's `X-Real-IP` default — are **reported and emit no policy at all**, so a migrated server keeps peer-only identity rather than silently gaining a different trust rule. Because Jul scopes the policy to the listen address, a policy on one block is hoisted to its siblings with a note, and server blocks on one address that declare *different* realip policies produce no policy and a reported conflict: picking one would apply it to the others, and merging them would widen trust.
- **One client address for every consumer (#136, ADR 0016):** CIDR authentication, IP rate-limit keys, the WAF's `REMOTE_ADDR`, access logs, outbound forwarding headers and the FastCGI environment now all read the canonical client derived by `internal/clientaddr` instead of re-deriving one. Four independent `clientIP`-style helpers — in `internal/auth`, `internal/middleware/ratelimit.go`, `internal/middleware/logging.go` and `internal/handler/proxy.go`, one of which mis-split bare IPv6 addresses — are deleted, so there is exactly one derivation in the process. Behaviour is unchanged for a direct deployment and for any deployment without a `client_address` policy, because the canonical client is then the transport peer. `r.RemoteAddr` is still never mutated, and the direct peer remains available to every consumer.
- **FastCGI carries both addresses (#136):** `REMOTE_ADDR` is the canonical client, the new `JUL_PEER_ADDR` carries the direct transport peer, and `REMOTE_PORT` remains the transport port because an address asserted by a proxy has none. `HTTP_X_FORWARDED_FOR` is now **overwritten** with Jul's own trusted chain instead of forwarding the inbound header verbatim: an application cannot distinguish a trusted chain from an attacker-supplied one, so Jul no longer launders client input into the CGI environment.
- **Canonical inbound client address (#135, ADR 0016):** a new `[servers.client_address]` block declares which proxies may assert a client address — `trusted_proxies` (canonical CIDR prefixes or bare addresses), `forwarded_headers` (ordered preference over RFC 7239 `Forwarded` and `X-Forwarded-For`, defaulting to that order) and `max_hops` (default 16, maximum 255). The new dependency-light `internal/clientaddr` package is the single derivation: it parses the direct socket peer, ignores every asserted header unless that peer is explicitly trusted, selects at most one chain, walks it right to left discarding trusted hops, and takes the first untrusted valid address — or the leftmost address when the whole chain is trusted. Malformed, oversized, ambiguous, over-hop-limit, obfuscated (`for=_hidden`), `unknown`, hostname and invalid inputs fail **closed** to the transport peer with a bounded, rate-limited diagnostic that never contains the header value; no DNS lookup happens at any point. The resulting `clientaddr.Identity` — canonical client, direct peer, and bounded `Source`/`Result` enums — is installed at index 1 of each per-listen-address middleware chain, immediately after `RequestID` and outside the router, so derivation precedes every read of the `Host` header and every observer and per-location middleware sees the same value. `r.RemoteAddr` is never mutated, and HTTP/1.1, HTTP/2 and HTTP/3 are proven equivalent by a real three-protocol test. Consumers (CIDR authentication, rate limiting, WAF, access logs, upstream forwarding, FastCGI) still key on the transport peer and migrate in #136, so this tranche changes derivation without changing any decision.
- **Listener-scoped trust policy, enforced structurally (#135):** because server blocks are selected by the `Host` header while identity is derived before routing, every `[[servers]]` block sharing a `listen` value must declare the same effective `client_address` policy; `Validate()` rejects the configuration otherwise, mirroring the existing `validateACMEConsistency` precedent. Listing order, duplicate prefixes and spelled-out defaults are not differences; anything that changes the trust actually applied is. Prefixes must be canonical — `10.1.2.3/8` is rejected with the masked form in the message, so a typo cannot silently widen trust to a whole /8 — and `jul lint` warns when an entry covers the entire address space. The policy is classified `hot_reload` truthfully: it is compiled while the handler generation is prepared, so a malformed prefix aborts the reload before publish.
- **Typed Global and Traffic Controls Console workflow (#81):** the existing console area now round-trips complete non-secret global, compression, global rate-limit, cache, and server-limit projections. Global/compression/rate-limit/limits edits emit sparse ordered typed operations; cache remains a complete-table config:raw-gated stage-only path. Handoffs pin their base and pending-restart snapshot, never store candidate TOML in browser storage, and use the exact labels Apply live, Save for next restart, and Update staged configuration from the server-authoritative lifecycle result.
- **Sparse typed global-table operations (#80):** added `global_set`, `compression_set`, and `rate_limit_global_set` to the shared ordered patch executor. Pointer/list presence preserves omission versus explicit false/zero/empty values; each operation validates a copy before one assignment and defensively copies request arrays; final marshal/reparse/default/validate and runtime build-tag preflight remain authoritative. Route and global rate-limit operations share one unambiguous `rate_limit` JSON key selected by `op`, preserving route replacement semantics while rejecting route-level `max_conns`. Summaries list deterministic field names only. Canonical lifecycle preview keeps compression and global rate/key/burst changes hot, keeps `global.log_format` restart-required, classifies `max_conns` from retained versus all-new listeners, and stages every mixed candidate whole. Structured stage create/update/discard preserves the original rollback base and correlated apply IDs; a new `reload_timeout` governs later transactions only. TypeScript represents the operations without migrating the Global/Traffic Controls forms, which remain #81.
- **Lifecycle-aware typed App/upstream creation and deletion (#79):** the Apps creator now builds one pure, deterministic ordered patch batch: `upstream_add`, additional `upstream_add_backend` operations, optional complete active-health-check and non-secret discovery operations, optional exact `server_add`, protocol preparation only when safe, and the final `location_add`. Mounting is explicit — no route, one exact existing server identity, or one new exact server identity — and virtual hosts are matched by listener plus a complete order-independent, case-sensitive server-name set. Native gRPC emits only `grpc_proxy`: existing TLS servers are accepted without h2c mutation, existing plaintext servers must already have h2c, and a new plaintext gRPC server may enable h2c only on an unused dedicated listener so sibling virtual hosts are never changed. Token-required Consul/Kubernetes creation fails closed and points to the separately authorized raw editor instead of dropping or carrying a secret. All App-side one-operation edits use the shared patch hook, while reference-aware `upstream_remove` is one no-cascade operation behind a backend preview and second confirmation; projected references block deletion with a bounded dependency list, and authoritative reference races remain visible. Apps entry points now gate `config:write`, final apply remains independently gated by `config:apply`, raw escape hatches require `config:raw`, and focused helper/component coverage proves ordered handoff, lifecycle preservation, permission combinations, destructive cancellation/confirmation, and structured operation failures.
- **Lifecycle-aware typed route creation and deletion (#78):** the Console route creator now has explicit exact-existing-server and new-server modes, compares virtual hosts by listener plus a case-sensitive server-name set, emits deterministic ordered batches (`location_add` first for existing servers; `server_add`, `location_add`, then auth/cache/rate-limit/plugin modifiers for new servers), rejects identity collisions, and never downgrades unsupported protocols to an HTTP proxy. Every route-side editor uses the shared batch-preview handoff and preserves the authoritative base version, ordered operation summaries, validation, diff, and lifecycle verdict without carrying candidate TOML. ConfigPanel routes known restart-bound patches directly to staged apply, fails closed on missing lifecycle metadata, and keeps `config:write`, `config:apply`, and `config:raw` responsibilities separate. Route and server removal now use exact typed previews plus a second accessible confirmation showing identity, contained routes, lifecycle, and no-cascade scope before handoff. Exact selection/session restoration, permission gates, compatibility handling, and focused component/unit coverage accompany the workflow.
- **Atomic lifecycle-aware structured patch assessment (#77):** the one-op preview, ordered batch preview, privileged candidate source view, and managed apply now share one deterministic side-effect-free executor. Responses retain the legacy preview `summary` string and add ordered `operation_summaries`, exact zero-based `op_index`/`op` failures, canonical optimistic-concurrency tokens, full validation/diff output, and a value-free lifecycle verdict from `lifecycle.Classify` using the live bound-listener snapshot. Normal previews never expose candidate TOML or secret-bearing values; canonical source remains confined to the existing `config:raw` candidate route. Apply still delegates persistence, history, audit, hot reload, and planned-restart staging to the Phase 2 coordinator.
- **Phase 4 — Egress allow-list completion and integration hardening** (P4-01, P4-02, P4-03, HP-07, #74, #75, #76):
  - `internal/egress` refactored into `policy`/`normalize`/`error`/`http` modules with a
    typed decision contract: `BlockError{Subsystem,Host,IP,Reason}` wrapping the
    `ErrBlocked` sentinel, and bounded `Reason` constants (`host_not_allowed`,
    `ip_not_allowed`, `mixed_dns_answers`, `no_dns_answers`, `invalid_address`).
  - Allow-entry normalization: lowercasing, a single trailing dot, IDNA→ASCII for
    internationalized names, IPv6 bracket/zone handling, CIDR canonicalization,
    de-duplication, and rejection of ambiguous/malformed entries instead of silently
    treating them as hostnames.
  - Immutable subsystem-scoped guards via `Policy.For(subsystem)` (bounded name
    constants), a `Decision` observer seam, and guarded HTTP clients that pin
    `Proxy=nil` (ignoring `HTTP(S)_PROXY`/`NO_PROXY`) plus a `RoundTripper` that
    re-validates the request URL so redirects are re-checked.
  - Consistent coverage across every config-driven auxiliary client: ACME
    directory/order/challenge (`acme.Client.HTTPClient`) and OCSP responder fetches are
    now guarded when `[egress]` is enabled (nil clients preserve the default,
    proxy-aware behavior when it is off); WASM plugin `fetch` is the **intersection** of
    the plugin's `allowed_hosts` + SSRF guard and the global allow-list, with a distinct
    guest return code `-5` for a global-policy denial (additive `jul-abi/v1` change).
  - End-to-end injection wired at the composition root (P4-02, #75): `serve.go` builds
    the policy before every process-lifetime outbound client and passes subsystem-scoped
    guards/clients into the runtime (ACME/OCSP), handler factory (JWKS/forward-auth),
    upstream registry (Consul/Kubernetes), and plugin manager, keeping the policy
    startup-bound and fingerprinted. Auth and discovery constructors accept a generic
    `DialContext`/client so `internal/auth` and `internal/upstream` never import
    `internal/egress`.
  - Observability: `jul_egress_decisions_total{subsystem,result,reason}` and
    `jul_egress_dns_answers_total{subsystem,result}` metrics (never labelled by
    destination), and a Console **Security** panel row showing the enabled state,
    allow-rule count, and a recent-blocked breakdown by subsystem/reason.
  - Egress **block logs** (P4-03, #76): on a block the server emits a rate-limited,
    secret-safe structured log line carrying `subsystem`, normalized `host`, optional
    `resolved_ip`, and bounded `reason` — never a URL, query string, or credential.
    Identity/discovery/PKI blocks (`auth`, `discovery`, `acme`, `ocsp`) log at warning;
    guest-triggered `plugin` fetch denials log at info; identical events are collapsed
    within a short window so a retry loop cannot flood the log. The Console Security
    panel gained an **egress documentation link**.
  - Phase 4 test matrix (P4-03, #76): added negative/integration coverage —
    redirect-to-allowed-host, TLS SNI/Host preserved when dialing a resolved IP,
    connection-reuse re-checks a new host, timeout/cancellation propagation,
    resolver-seam race and no-connection/goroutine-leak on repeated blocks, Consul and
    Kubernetes allow+block, ACME directory allow+block, secret-referenced
    `[egress].allow` resolution, and egress restart-required/pending-restart lifecycle
    classification.
  - Docs: rewritten [egress.md](docs/egress.md) inventory (with block-log behavior and
    an explicit data-plane-reverse-proxy out-of-scope note), egress block logs in
    [observability.md](docs/observability.md), ACME/OCSP prerequisites in
    [tls-acme.md](docs/tls-acme.md), the plugin-intersection and `-5` code in
    [plugins.md](docs/plugins.md), and an egress troubleshooting section. HP-07 marked
    Delivered.
- **Phase 3 — Current-identity endpoint, Console permission gating, and secret-safe RBAC diff/projections** (P3-03, #72):
  - `GET /api/admin/me` (new, `internal/admin/api_identity.go`): returns the caller's
    own server-derived identity — principal, role, public token ID, resolved concrete
    permission set (wildcards expanded), and `legacy` flag. It is authenticated-only
    (any valid credential, no specific permission) via a new `RouteSpec.Authenticated`
    mode wired through `authWithRBAC`. The identity comes solely from the request
    context; no client-supplied identity is trusted, and no secret is ever returned.
  - Console permission layer: `PermissionProvider` (fetches `/api/admin/me` once),
    `usePermission()` hook, and a `ForbiddenAction` note. The app chrome shows the
    current principal/role, and the apply, history-rollback, plugin-upload,
    cache-purge, and audit-export controls are disabled up front for principals that
    lack the permission, each explaining which permission is required. Gating fails
    open until the identity is known and a 403 no longer triggers the token prompt;
    the cached identity is dropped on 401. The server remains authoritative.
  - Structured RBAC diff (`internal/admin/diff_global.go` `diffGlobalRBAC`): the config
    diff now reports `[admin.rbac]` changes at the role/principal/token-ID level —
    enabled/disabled, roles added/removed/permission-count changed, principals
    added/removed/role-changed/disabled/expiry-changed, and credential rotation as a
    fact — and warns on enabling RBAC, leaving no admin-capable principal, or retaining
    a legacy shared token after RBAC is enabled. It never emits a token value or hash.
  - Safe RBAC status projection (`RBACStatusProjection`): `GET /api/security` now
    carries a secret-free `rbac` summary (enabled, principal count, custom-role count,
    legacy-token-active), surfaced on the Security panel.
  - Audit UI: the Audit panel now shows the non-secret **Token ID** column alongside
    the actor, completing the §32 attribution projection (`AuditEvent.token_id`).
  - Tests: `TestIdentityEndpoint*` (admin), `TestDiffRBAC*` / `TestProjectRBAC*`
    (admin, including a secret-leak guard over the serialized diff), and console
    `permission.test.tsx` / Security-panel RBAC-status tests.
- **Inbound identity and backend peer-trust decision (#115, ADR 0016):** accepted one trust model covering five explicitly separate boundaries — the immediate transport peer, the proxy-asserted original client, auxiliary egress authorization, data-plane backend selection, and backend peer identity — and recorded why no generic "trusted" flag may span them, since each collapse maps to a known vulnerability class (header spoofing, destination authorization mistaken for peer authentication, discovery poisoning, transitive trust). Inbound identity is configured per listener as `[servers.client_address]` with `trusted_proxies`, `forwarded_headers` and `max_hops`; forwarding headers are honoured only when the immediate peer is explicitly trusted, chains are evaluated right to left, and malformed, oversized or ambiguous input fails closed to the socket peer. One canonical client address is derived **before** virtual-host routing — server blocks are selected by the `Host` header, so a policy resolved afterwards would let a client choose the trust policy applied to its own request — and is shared through `internal/clientaddr` by CIDR authentication, rate limiting, the WAF, access logs, upstream forwarding and the FastCGI environment; `r.RemoteAddr` is never mutated. Backend trust is configured as a single `backend_tls` block used identically by named upstreams, literal targets and native gRPC, with an explicit `ca_mode` enum rather than semantics inferred from the presence of a CA file, prefixed peer identities, and an SNI override that survives discovery address changes; one normalized resolved policy is consumed by every transport, none of which parse public configuration. Active health checks lose their documented verification bypass and use the same policy as live traffic. Reusable named TLS profiles and a top-level `[[listeners]]` block are deferred with objective promotion triggers; the chosen per-server policy plus an identical-policy rule across servers sharing a listener is a lossless prefix of the listener block, so the deferral is not a one-way door. See [ADR 0016](docs/adr/0016-inbound-identity-and-backend-peer-trust.md) and the new trust-boundary section in [docs/architecture.md](docs/architecture.md).
- **Phase 3 — Route catalog and permission-bound authorization** (P3-02, #71):
  - `internal/admin/route_catalog.go` (new): `RouteSpec{Pattern, Methods, Permission, Public, Handler}`
    type; authoritative `Catalog` slice listing every admin route with its permission.
    Public routes (`/healthz`, `/readyz`, `/`); all other routes carry an explicit `rbac.Permission`.
    Permission groups: `status:read` (projections, events), `metrics:read` (/metrics),
    `config:read` (raw/settings/pending-restart/history list-get),
    `config:write` (validate/diff/patch/wizard/transcode),
    `config:apply` (apply/patch-apply/discard), `history:rollback` (rollback),
    `plugins:upload`, `observability:read`, `audit:read`, `audit:export`, `cache:purge`,
    `reload:trigger`, `admin:manage` (pprof).
  - `internal/admin/routes.go`: mux generated from `Catalog` via `requirePermission` or
    public; legacy ad-hoc `s.auth(...)` calls removed; `handleConsoleOrRoot` helper.
  - `internal/admin/rbac.go`: `requirePermission(perm, next)` — full 4-step authn+authz stack
    (parse Bearer → authenticate → store Identity → authorize permission); 401 for
    unauthenticated/expired; 403 structured JSON for forbidden; identity stored in context
    for both RBAC and legacy paths. `writeForbidden` helper with `error/required/principal/role`
    body (does not reveal existence of other principals).
  - `internal/admin/api.go`: object-level `admin:manage` guard in `handleConfigApply`;
    `candidateRequiresAdminManage` detects token/RBAC/audit/plugin-upload changes;
    `rbacIdentityFromRequest` helper; `rbac` added to imports.
  - Guard tests (`route_catalog_test.go`): 12 tests — no non-public route without permission,
    all permissions in catalog, no duplicate patterns, all specs have handlers and methods,
    planned-restart routes carry correct permissions, only approved routes are public,
    requirePermission 401/403 behavior, RBAC allow/deny, pprof requires admin:manage.
- **Phase 3 — RBAC schema, permission catalog, roles, tokens, and policy core** (P3-01, #59):
  - New package `internal/rbac`: `Permission` catalog + `Known`/`Matches` helpers;
    predefined roles `viewer`/`operator`/`admin`/`auditor` with stable permission sets;
    `Identity` struct with context helpers `WithIdentity`/`IdentityFromContext`;
    `Policy` value (immutable after `Build`) with `Authenticate`/`Authorize` + O(1) tokenID
    lookup and constant-time hash comparison; SHA-256 token hashing + 12-hex-char public
    `TokenID` that never exposes secret bytes; `disabled` and `expires_at` honored.
  - `internal/config/schema.go`: `AdminRBACConfig`, `AdminRole`, `AdminPrincipal` types
    added to `AdminConfig.RBAC`; `time.Time` imported for `ExpiresAt`.
  - `internal/config/parser.go`: `default_role = "admin"` defaulted when RBAC is enabled.
  - `internal/config/validate_rbac.go` (new): validates unique principal/role names,
    predefined-role-name protection, permission catalog membership, no duplicate token IDs,
    at least one enabled admin-capable principal, expiry sanity check; `isSecretRef` helper.
  - `internal/config/lint.go`: per-principal literal-token lint warning (SEC-1 parity
    with legacy `admin.token`).
  - `internal/lifecycle/lifecycle.go`: `admin.rbac.enabled` = restart-required;
    `admin.rbac.principals.*`, `admin.rbac.roles.*`, `admin.rbac.default_role` = hot-reloadable.
  - `internal/lifecycle/fingerprint.go`: `admin.rbac.enabled` extractor.
  - `internal/admin/server.go`: `policy atomic.Pointer[rbacPolicy]` field; `auth()` now
    delegates to `authWithRBAC` rather than a hard-coded constant-time comparison.
  - `internal/admin/rbac.go` (new): `rbacPolicy` wrapper; `UpdatePolicy` atomic install;
    `authWithRBAC` middleware — RBAC path stores `Identity` in request context; legacy path
    stores a synthetic `shared/admin` identity; unauthenticated → 401; disabled/expired → 403.
  - `internal/app/serve.go`: `buildRBACPolicy` helper converts `config.AdminConfig` to
    `rbac.Policy`; builds initial policy after `admin.New` when RBAC is enabled; hot-swaps
    policy via `adminSrv.UpdatePolicy` in `srv.OnReloaded` after each successful hot reload;
    `adminSrv` hoisted from inner scope so the reload hook can reach it.
  - `docs/config-lifecycle.yaml`: `[admin].rbac.enabled` in restart_required admin block;
    new hot_reload `rbac` subsystem entry.
  - `docs/reload-semantics.md`: restart-required fields list updated to include
    `admin.rbac.enabled`; hot-swappable RBAC policy note added.
  - Tests: `internal/rbac/*_test.go` — 35 tests covering catalog, predefined-role contract,
    custom-role resolve, policy build/authenticate/authorize, token ID derivation, disabled/
    expired principal, duplicate token rejection, no-admin lockout guard, context round-trip;
    `internal/config/validate_rbac_test.go` — 13 tests covering all validation branches.
- **Phase 2 close: reload metrics, stage_restart tests, docs, and compat cleanup** (P2-05, #70):
  added `jul_reload_total{source,outcome}`, `jul_reload_duration_seconds{source,outcome}`,
  `jul_reload_in_progress`, `jul_config_stage_restart_total{result}`, and
  `jul_config_pending_restart` Prometheus metrics to `internal/observability/metrics.go`;
  added `OnReloadStart` and `OnReloadComplete` hooks to `server.Server` and wired them
  from `serve.go` (no observability import in server package); `ReloadSource.String()`
  added for metric labels. Distinct audit events `config.apply.accepted` and
  `config.stage_restart.created` emitted from `handleConfigApply`. Five new API
  integration tests for `stage_restart`: returns 200 with `pending_restart`, blocks hot
  apply with 409, discard restores bytes, `GET /api/config/pending-restart` reflects
  state, restart-required rejection carries `can_stage`. Seven new vitest tests for
  `staged-for-restart`, `staged-update`, `pending-restart-blocks-hot`, `discard-success`
  outcome kinds. Added `previous_reload` deprecation notice in `api/client.ts`.
  Docs: `docs/configuration.md` apply-modes section; `docs/troubleshooting.md` staged
  restart and inconsistent-marker recovery; `docs/specs/hardening-platform.md` HP-01
  marked delivered; `docs/roadmap/README.md` Phase 2 marked delivered. Phase 2
  Definition of Done fully demonstrated.
- **Correlated apply/pending-restart APIs and Console outcome model** (P2-04, #69):
  added `DiscardPendingRestart` and `PendingRestart` to `admin.Deps`; new
  endpoints `GET /api/config/pending-restart` and `POST /api/config/pending-restart/discard`
  (handlers in `internal/admin/api_pending_restart.go`); extended `RuntimeOverview`
  with `PendingRestartStatus *PendingRestartStatus` (structured) and
  `LastReload *server.ReloadResult`; updated `handleRuntimeOverview` to populate both;
  wired `DiscardPendingRestart`/`PendingRestart` deps via `coordinator.DiscardPlannedRestart()`
  and `coordinator.PlannedRestartStatus()` in `internal/app/serve.go`; added public
  `PlannedRestartStatus()` method on `ConfigApplyCoordinator`.
  TypeScript: extended `OverviewSchema` with `pending_restart_status` and `last_reload`
  fields; extended `ApplyResultSchema` with `mode`, `reload`, and `pending_restart`
  fields; added `ApplyMode` type; updated `applyConfig` to accept `mode` parameter;
  added `PendingRestartStatusSchema`, `fetchPendingRestart()`, and
  `discardPendingRestart()` to `api/client.ts`; extended `ApplyOutcomeKind` in
  `lib/applyOutcome.ts` with `staged-for-restart`, `staged-update`,
  `pending-restart-blocks-hot`, and `discard-success`; updated `deriveApplyOutcome`
  to map all new server states.
- **Planned-restart staging, discard, reconciliation, and startup preflights** (P2-03, #68):
  introduced `PlannedRestartMarker` and file-backed `PlannedRestartStore`
  (`internal/app/planned_restart.go`) using `<config>.pending-restart.json`
  and `<config>.pending-restart.bak` sidecar files (both `0600`, atomic writes).
  Crash-consistent staging order: backup → prepared marker → write config →
  staged marker. Discard (`DiscardSafe`) verifies marker consistency, disk
  digest, and live serving version before atomically restoring the backup.
  Startup `Reconcile` handles all four cases: prepared/staged × disk-equals-base
  vs disk-equals-staged.
  Added `PreflightMode` (`PreflightHot` / `PreflightStageRestart`) and
  `PreflightResult` (Candidate + `lifecycle.ChangeSet`) to `Preflight.Apply`
  (`internal/app/preflight.go`); stage-restart mode classifies lifecycle
  differences instead of rejecting them and runs side-effect-minimized startup
  resource preflights.
  Added startup preflight helpers:
  `cache.Preflight`, `observability.PreflightAccessSinks`,
  `observability.ValidateTracerConfig`, `admin.PreflightConfig`,
  `server.PreflightACMEStartup` (each probes writability with a temp file;
  no long-lived handles).
  Added `lifecycle.ChangeSet` type alias to `internal/lifecycle/diff.go`.
  Wired file-backed store into `ConfigApplyCoordinator` (`serve.go`); added
  startup reconciliation after readiness. Updated docs/reload-semantics.md.
- **Managed hot-apply coordinator with exact restoration** (P2-02, #67):
  introduced `ConfigApplyCoordinator` (`internal/app/config_apply.go`) that
  serializes every managed config write, keeps exact previous raw bytes, runs
  preflight, persists atomically, suppresses file-watcher echoes, submits
  correlated reloads, waits for results, and restores the exact previous bytes
  (including comments/formatting) when the reload fails before `Publish`.
  Hot applies are refused while a planned restart is pending; restart-required
  changes return `restart_required: true` with `can_stage: true`. Added
  `PlannedRestartStore` and `ApplyResult` types; moved orchestration out of
  anonymous `serve.go` closures. Added focused tests in
  `internal/app/config_apply_test.go`. Updated `docs/reload-semantics.md`.
- **Correlated reload results, deadlines, phase timing, and bounded cancellation** (P2-01, #66):
  introduced structured `ReloadResult` (`internal/server/reload_result.go`) with
  transaction ID, source, desired/serving version fingerprints, per-phase
  timing, and per-subsystem (`http`, `stream`) status. `ReloadRequest` now
  carries `ID`, `Deadline`, and a result channel; `Server.doReload` derives a
  per-request bounded context, records `started_at`/`completed_at`/`duration_ms`,
  and cancels before Publish when the deadline expires. Added `ApplyMode`,
  `ConfigApplyResult`, and `PendingRestartStatus` types
  (`internal/app/config_apply.go`, `internal/admin/config_apply.go`); admin
  apply handlers now return the correlated reload outcome in the `reload`
  block and map validation failures to 400 and restart-required rejections to
  409. Composition root in `internal/app/serve.go` wires `ApplyConfigRaw`,
  `ApplyConfig`, `WriteConfigRaw`, and `SaveConfig` closures that persist,
  submit correlated reloads, and wait for results. Updated
  `docs/reload-semantics.md` with deadline/result semantics and added focused
  tests in `internal/server/reload_timeout_test.go`.
- **Schema-correct lean budgets and OSS/open-core boundary** (P1-02, #64):
  reconciled stale TOML examples in [docs/benchmarks.md](docs/benchmarks.md)
  against the current `GlobalConfig`, `[compression]`, and `[rate_limit]`
  schemas; added `## Lean product budgets` with recorded baselines for binary
  size, per-build-tag delta, idle RSS, startup latency, config check latency,
  hot-path allocations, and Console initial-route compressed size; added
  `internal/config/benchmarks_doc_test.go` to parse and validate every
  `docs/benchmarks.md` TOML block against the live schema. Created
  [ADR 0012](docs/adr/0012-oss-open-core-boundary.md) recording the permanent
  OSS floor (single-node data plane, core config format, security fixes,
  no Cloud dependency, data portability) and the legitimate commercial ceiling
  (fleet, identity, compliance, hosted ops, support). Updated cross-references
  in [docs/vision/README.md](docs/vision/README.md),
  [docs/roadmap/README.md](docs/roadmap/README.md), [README.md](README.md),
  and [docs/compatibility.md](docs/compatibility.md).
- **Horizon spec simplification and objective docs checks** (P1-03, #65):
  replaced "Vision horizon — demand-gated" with the standard
  "Concept horizon — not committed" banner in
  [docs/specs/year-3.md](docs/specs/year-3.md),
  [docs/specs/year-4.md](docs/specs/year-4.md), and
  [docs/specs/year-5.md](docs/specs/year-5.md); removed squad assignments and
  quarter schedules (Git history preserves them); added a revalidation note
  and kept the bounded AI Gateway MVP separate from the full Year 4 concept.
  Updated [docs/specs/README.md](docs/specs/README.md) navigation to label
  Year 3–5 as concept horizons. Extended [scripts/docs-check.py](scripts/docs-check.py)
  with `check_horizon_specs()`, `check_active_roadmap_links()`, and
  `check_roadmap_active_ids()`; added matching fixtures in
  [scripts/test_docs_check.py](scripts/test_docs_check.py) for missing banners,
  broken active links, duplicate active IDs, and delivered/active overlap.
- **`jul capabilities [-json]`** (`cmd/jul/capabilities.go`): new subcommand that reports which optional features are compiled into this binary (`waf`, `stream_proxy`, `wasm_plugins`) and the canonical exit-code contract. Outputs human-readable text or JSON. Compiles in both lean and full builds (false/true via existing stubs).
- **`make ci-pr` local gate** (`Makefile`): adds `go vet` and `docs-check.py` on top of `ci-full`, giving the closest local approximation to the merge gate. CONTRIBUTING.md updated to accurately describe what `ci-full` and `ci-pr` do and do not cover.
- **Startup-bound restart-required gates** (`internal/server/startup_restart.go`, `internal/app/preflight.go`): `Preflight.Apply` now rejects changes to `[cache]`, `[egress]`, `[admin]`, and `[observability.metrics]` on admin write paths with `restart_required` (HTTP 409). Previously these fields could be saved without taking effect in the running process.
- **`SaveConfig` loads previous on-disk config** (`internal/app/serve.go`): the structured-patch write path now passes the current file as `prev` to `Preflight.Apply`, enabling all existing restart-required checks (ACME, listener, tracing, access-log) on the structured API path. Previously these checks were skipped.
- **Pending-restart Console banner** (`internal/admin/ui/src/app/Layout.tsx`): persistent amber `RestartRequiredBanner` appears on every page when `overview.pending_restart` lists subsystems that have changed on disk since the server started. Backed by `PendingRestartCheck` in `internal/app/serve.go`.
- **gRPC Transcode designer in nav** (`internal/admin/ui/src/app/Layout.tsx`): `/transcode` added to the Configure nav group; automatically included in the command palette.
- **`docs/config-lifecycle.yaml`**: machine-readable lifecycle classification of all config fields (restart-required, new-listener-only, hot-reload).
- **`docs/feature-status.yaml`**: machine-readable manifest of all 20 shipped features with GA criteria status.
- **Semantic docs-check gates** (`scripts/docs-check.py`): `check_lifecycle_manifest()` and `check_feature_status_manifest()` validate YAML and cross-check reload-semantics.md; `check_finding_uniqueness()` catches conflicting resolved/open status markers in audit docs.

### Changed

- **Backend health is reported as a five-state enum instead of a boolean, and pools carry a server-computed verdict (#144):** `BackendProjection.healthy` and `BackendStatus.Healthy` were booleans, so every reason a backend could be out of rotation collapsed into "unhealthy" — or, worse, into "healthy", because the boolean was only ever fed by the *health checker*. A backend whose circuit had tripped, or one already at `max_active_per_backend`, was still reported healthy while receiving no traffic, which is precisely the state an operator is trying to diagnose. The field is now `state`, one of `available`, `circuit_open`, `circuit_half_open`, `health_unhealthy` or `at_capacity`, absent when nothing live has been observed; the Console renders each distinctly rather than as a green or red dot. `AppProjection` also gained `verdict` (`healthy`/`degraded`/`down`/`unknown`), rolled up on the server rather than in the browser so the Console and any API client cannot disagree during an incident (ADR 0014) — a pool with one available backend and one tripped one now reads `degraded` instead of letting the healthy backend mask the tripped one. `unknown` stays distinct from `down` throughout: not yet observed is not the same as observed to be failing. This is a breaking change to `GET /api/apps` and `GET /api/upstreams`, recorded in `docs/compatibility.md`. Because `internal/admin` deliberately does not import the runtime and receives these values as plain strings, the enum could drift silently; `TestAdminBackendStateLiteralMatchesTheUpstreamEnum` and `TestAdaptUpstreamsPassesEveryBackendStateThroughVerbatim` in `internal/app`, the only package that imports both, pin the wire strings to `upstream.BackendState`, and the first was verified to fail when the literal is changed. The `/api/apps` E2E previously ran against a config with no upstreams at all, so it parsed an empty array and asserted nothing about backends; the E2E config now carries a routed pool and the test asserts the projected state and verdict.
- **Client cancellation is recorded as 499 instead of 504 (#144):** `proxyErrorStatus` mapped `context.Canceled` and `context.DeadlineExceeded` to the same 504, so every client that hung up was counted as a gateway timeout. Nothing is transmitted either way — by then the client is gone — but the recorded status is what dashboards are built on, and inflating "gateway timeout" with requests where nothing timed out corrupts exactly the signal an operator reaches for during an incident. Telling the two apart is not a matter of taste: `context.Canceled` arrives from a client going away *and* from Jul's own retry deadline, which derives its context from the inbound one, so without checking the inbound request context specifically, Jul's own deadline enforcement would now be reported as clients disconnecting. A genuine upstream timeout and an exhausted retry deadline both remain 504.
- **`jul_upstream_healthy{pool,backend}` is retired in favour of `jul_upstream_backends_healthy{pool}` (#144):** the `backend` label was a raw dial address, so a pool's series count grew with every Kubernetes pod that had ever backed it and never shrank — contradicting the project's own bounded-label rule, and in a metric that exists to tell an operator whether a pool is healthy. The replacement is a count; per-backend verdicts move to the Admin API, which answers on demand instead of retaining a series per address forever. This is a deliberate compatibility break on a released metric, recorded in `docs/compatibility.md` and in an explicit `retiredReleasedMetrics` list rather than by loosening the frozen v1.32.0 baseline, which still holds every other released family exact.
- **Pool metric series are now retired when a pool leaves (#144):** `pool` labels are bounded at one configuration snapshot but not over the life of a process, and `upstream_add`/`upstream_remove` are supported admin patch operations, so pool-name churn was an operator-reachable leak rather than a hypothetical one — already affecting `jul_upstream_backends`, `jul_discovery_errors_total`, `jul_upstream_probes_total` and `jul_upstream_probe_duration_seconds`. `Registry.Commit` now reports each departing pool identity and every `pool`-labelled vector deletes it. Retirement is keyed on the pool *name*, not the `(name, scheme)` key that owns the pool object: one name can serve both an http and an https pool, and retiring on the key would have deleted series the surviving sibling was still writing. `TestPoolSeriesAreRetired` churns 2000 pool names and asserts the gathered series count returns to the surviving pool's own; without the fix it reports 12006.
- **`max_fails` and `fail_timeout` moved into `[upstreams.resilience]` (#143):** they are the circuit breaker's failure threshold and open duration, so leaving them at the upstream level made the resilience block most of the resilience surface rather than all of it. Same names, same defaults, same meanings — only the position changed, and the migration is moving one line. The old top-level spelling stays valid and is scheduled for removal in the next major. Setting a threshold in both places is a validation error rather than a precedence rule, matching how `proxy_retries` and `retry_attempts` are already handled: a configuration that means one of two values depending on a rule nobody remembers is worse than one that refuses to start.
- **`Pool.MarkSuccess` no longer writes on the healthy path (#143):** it performed two unconditional stores on *every* successful request. With the breaker's generation gate it is two atomic loads and no store when the generation still matches and nothing is on record — `BenchmarkMarkSuccess` measures **1.69 ns/op, 0 allocs**.
- **A recovering backend no longer takes the full production load the instant its cooldown ends (#294):** `max_fails` and `fail_timeout` were already a circuit breaker in everything but name, but the state between OPEN and CLOSED was implicit — `available()` simply compared `downUntil` against the clock. Every request in flight when the cooldown elapsed evaluated that comparison independently and every one of them answered yes at the same instant, so a backend that had just come back was handed the entire waiting load, which is a good way to knock it over again. Under `least_conn` it was worse: the recovered backend has nothing in flight, so it looked like the *best* candidate for every request. There is now an explicit `CLOSED`/`OPEN`/`HALF_OPEN` state machine per backend, and the new `circuit_half_open_probes` (default `1`, explicit `0` for the old unbounded behaviour) bounds how many requests may test it. The bound is exact under contention, not approximate: eligibility is a non-consuming filter so the balancer still chooses, and only the chosen backend is asked to claim a probe slot, with re-selection if that claim loses the race. `max_fails` and `fail_timeout` keep their names, their defaults and their meanings.
- **Retuning `max_fails` or `fail_timeout` no longer forgets which backends are out of rotation (#294):** both were part of `upstreamMeta`, the set of fields that define a pool's identity, so changing either rebuilt the pool, restarted its health checker and discarded every backend's failure state. That put all of the ejected backends back under full load at once — during a reload, which is precisely when an operator is reaching for those knobs *because* backends are failing. They are now applied to each backend in place, preserving circuit state, failure counts and any probe already in flight, and their lifecycle disposition records this.
- **A late result can no longer clear failures it knows nothing about (#294):** every admission now carries the circuit generation that authorised it, ordinary requests included, and results are checked against it under the lock. Without that, a request admitted before a backend failed could complete after it had opened, been probed and recovered, and its stale success would reset a failure run belonging to a later generation — or its stale failure would count toward one. The same token is what stops a hung probe, which may legitimately be a multi-hour gRPC stream, from closing a circuit that has since re-opened.
- **A backend weight change no longer resets that backend's runtime state (#285):** `UpdateBackends` reused a `*Backend` only when address **and** weight matched, so a Consul or DNS-SRV weight flap silently discarded its in-flight accounting and passive failure history — precisely when an operator is watching them. `Backend.Weight` becomes an unexported `atomic.Int64` behind a `Weight()` accessor, which costs nothing because the only hot-path readers are two lines in `weightedRR.pick` that already hold that balancer's own mutex; the reuse key drops to the address alone, and a changed weight is applied in place. `weightedRR.updateBackends` now clears its current-weight map rather than pruning departed entries, so smooth weighted round-robin re-converges immediately instead of carrying an accumulator earned under the old weight.
- **`backend_tls` is reclassified from `restart_required` to `hot_reload` (#140):** the promotion is earned, not asserted. The HTTP proxy, native gRPC and the transcoder build their clients with the handler generation that owns them, and the resolved policy's **fingerprint is now part of the upstream pool's identity**, so a changed policy rebuilds the pool and with it the probe client — the last consumer that would otherwise have kept its startup trust. Because the fingerprint digests file *contents*, rotating a certificate in place with no configuration edit changes the pool identity and is applied on the next reload; detection and action are now the same thing for this field, where they were deliberately separated while the consumers were still being wired. A malformed policy still fails during candidate preparation, so the reload aborts before anything is published. One consequence worth knowing: a policy change rebuilds the pool, so its balancer and health state restart — the same behaviour a health-check settings change has always had.
- **`jul lint` now fails on an error-severity finding without `-strict` (#137):** `Lint()` gained its first `SeverityError` diagnostic — `insecure_skip_verify`, which turns a verified backend connection into an unverified one — and the command exits 1 for it, counts it as an error in the summary, and reports it even under `-quiet` (which suppresses warnings, as its help always said). `Validate()` still accepts the field, and `jul check` still passes: a field whose entire purpose is opting into an insecure mode cannot be a validation rejection, or the emergency path it exists to provide disappears. Self-contradictory combinations remain hard errors — the bypass with `peer_identities`, or with a non-system `ca_mode`. The server also logs one warning per affected backend at startup, and the Console security projection carries bounded counts; no metric label carries an upstream name.
- **New lint warning for an unverifiable health target (#137):** an `https` pool with an enabled HTTP probe and no `backend_tls` block is reported, because probes verify against the platform trust store alone. This ships several releases before health probes adopt the resolved policy, at no cost, so the gap is visible early.
- **`docs/health.md` corrected (#137):** it stated that active probes use `InsecureSkipVerify: true` "by design". That was never true of the shipped code, which sets no `TLSClientConfig` at all and therefore verifies against the system roots. The document now describes what the code does, and the correction is called out rather than quietly applied.
- **New `config:trust` permission (#259):** changing a listener's trusted-proxy policy now requires its own grant, held by no predefined role except `admin`, and is recorded under its own audit category `config.client_address` so a trust-boundary change is greppable. The check is on the effective configuration difference rather than on the endpoint used, so the general structured patch surface cannot be used to route around it — an operator with `config:write` and `config:apply` can change everything else and not this.
- **Access-log fields `remote` → `client_ip` + `peer_ip` (#136):** the single `remote` field was ambiguous about whether it meant the end client or the socket peer, so it is removed rather than repurposed. Every record now carries `client_ip` (the canonical client) and, only when a trusted proxy made them differ, `peer_ip` (the direct transport peer) — the same "omit what adds nothing" rule already used for `trace_id`. `AccessRecord.Remote` is renamed to `Client` with a new `Peer`, and the Console Operations Log tail projects `client_ip`/`peer_ip` under those names, rendering them as `client via peer` when they differ. No compatibility alias ships: there is no adopted deployment to protect, and keeping one would have made the ambiguity permanent.
- **Outbound `X-Forwarded-For` is rebuilt, never appended (#136):** both the HTTP reverse proxy and the native gRPC proxy now emit `X-Forwarded-For: <canonical client>, <direct peer>` constructed from Jul's own trusted context, with the peer omitted when it equals the client. An inbound chain is never preserved, so an untrusted sender's assertion cannot reach a backend: `client, P1` received from peer `P2` is emitted as `client, P2`, deliberately dropping intermediate trusted hops rather than re-injecting third-party data into a channel the backend authenticates. Custom `headers` still apply after construction, so an explicit operator value wins — and only an operator can set one. `$proxy_add_x_forwarded_for` is redefined in place to the same chain; `$remote_addr` is the canonical client (matching NGINX with its realip module, which is exactly what `client_address` expresses) and the new `$realip_remote_addr` carries the direct peer under NGINX's own name for it.
- **The WAF sees the canonical client (#136):** Coraza derives `REMOTE_ADDR` inside an unexported request processor with no injection point, so Jul wraps the engine behind `experimental.WAFWithOptions`, reads the identity from the transaction's context, and returns a transaction overriding only `ProcessConnection`. Rules behind a declared trusted proxy therefore match the end client rather than the proxy — with no `RemoteAddr` mutation, no fork of the 297-line response interceptor and no upstream dependency. It also bypasses Coraza's `strings.LastIndexByte(':')` address split, so an IPv6 client reaches rules in the same normalized form as an IPv4 one.
- **`middleware.ClientIdentity` is renamed to `middleware.PeerCertIdentity` (#135):** the mutual-TLS certificate identity and the new client *address* identity are different concepts, and the old name made documentation ambiguous. `WithClientIdentity`/`ClientIdentityFrom` become `WithPeerCertIdentity`/`PeerCertIdentityFrom`. This is an internal package rename with no configuration or wire-format change; `$ssl_client_*` variables are unaffected.
- **Phase 5 structured-configuration closure (#82 / PR #255):** completed exact `listen + server_names` targeting for server-level typed operations, with ambiguous legacy listen-only operations failing closed on shared listeners; aligned server limits, HTTP/3, and h2c toggles with the same exact targeting; captured the value-free pending-restart snapshot before structured preview and rejected stale handoffs when staged state or base version changed; kept optional-projection compatibility fail-closed by disabling unavailable controls rather than inventing defaults; proved real-server typed create, change, stage, update, discard, delete, and rollback flows through the browser and data plane; removed the obsolete Issue-81 one-shot workflow/bundle and dead compression/global-rate-limit TOML helpers; refreshed embedded Console assets; and serialized only the shared mutable real-server Playwright project. This closes Phase 5 without claiming universal hot reload, dynamic cache-backend replacement, or newly authored operator guidance.
- **Complete runtime preflight chain:** lean builds no longer return immediately after a successful WAF capability check. Structured and raw validation now continue through auth construction and compression build-tag dry-runs, so missing htpasswd files and unavailable `br`/`zstd` encoders fail closed before persistence or staging.
- **Closed-world configuration lifecycle authority (#89):** the Go registry in `internal/lifecycle/registry.go` is now the sole machine authority for how every configuration field behaves across a reload, and the schema is closed-world. A new reusable inventory, `config.SchemaPaths` / `config.SchemaLeaves`, is the single reflection over the TOML schema: it represents every dynamic collection key — array-table index, plugin name, RBAC principal, map key — as the canonical wildcard `*`, handles pointer blocks, nested array tables, scalar maps, `Duration`/`Size`/`time.Time`, and is deterministic and build-tag independent. All 224 public leaves of that inventory now carry exactly one disposition, with no exemptions. `lifecycle.FieldClass`, which returned `hot_reload` for an unregistered path, is removed: `lifecycle.Lookup` returns `(Entry, bool)` and `lifecycle.ClassOf` returns an error naming the regeneration command, so a newly added startup-consumed field can no longer be persisted and reported as applied while the running process keeps the startup value.
- **Exact lifecycle leaves instead of coarse groups (#89):** the grouped `servers.*.tls` and `servers.*.http3` entries are split into exact leaves — `tls.enabled`, `.cert`, `.key`, `.min_version`, the `client_auth` mode/CA/SAN/CRL bundle, every ACME leaf, `http3.enabled` and `.alt_svc_max_age` — so a restart reason names the field that actually changed rather than a whole subtree. Splitting preserved same-path file-content detection: certificate, key, client-CA and CRL material is still digested by file content, so rotating a file in place without editing the configuration is detected. Admin, cache, observability and global fields are likewise classified per leaf. Classification records proven behavior only: cache settings remain restart-required until #92/#93, static certificate material until #100, access-log sinks until #98, and tracing stays restart-bound.
- **Truthful ignored and reserved dispositions (#89):** `global.access_log`, `global.error_log`, `servers.*.access_log` and `servers.*.error_log` are `ignored_deprecated` — parsed for v1 compatibility, read by no runtime consumer, never a pending restart, and never reported as applied. A new `validation_rejected_reserved` class covers `servers.*.tls.acme.dns_provider` (DNS-01 is unimplemented and rejected by validation, while the supported `http-01` and `tls-alpn-01` selector remains an ordinary setting) and `servers.*.locations.*.rate_limit.max_conns` (connection caps are listener-global and rejected at location scope).
- **`stream.*.protocol` is hot-reloadable (#89):** switching an L4 listener between TCP and UDP on the same numeric address no longer requires a restart. An L4 listener is keyed by protocol and address, and the reload binds the candidate protocol's socket before mutating any live state, so the switch is a transactional remove/add. Established TCP connections and tracked UDP sessions follow the retired listener's drain boundary while new traffic uses the candidate protocol; a candidate that cannot build its routes or bind its socket leaves the previous protocol serving. Proven by a real-socket characterization matrix in `internal/stream/protocol_switch_test.go`, including both transition directions, route-build and bind failures, established-connection drain, UDP session retirement, repeated switches, goroutine-leak and race lanes.
- **One conditional classification service (#89):** `lifecycle.Classify(before, candidate, live)` is a pure, side-effect-free classifier that resolves the entries whose disposition depends on the live listener set — a bind-time value edited on a retained address is restart-required, the same edit confined to an address the reload adds or removes is adopted at bind. Reload gating, managed apply preflight, planned restart, diff projections and the Phase 5 preview API consume it, so preview and apply cannot disagree. Its results are bounded: canonical paths, closed class names, bounded subsystem identifiers and fixed reason text only. `lifecycle.DiffEntry` no longer carries before/after values, and secret-bearing paths (`admin.token`, RBAC principal tokens, discovery tokens, TLS material) are compared as digests.
- **Generated, drift-gated lifecycle mirrors (#89):** `docs/config-lifecycle.yaml` is no longer hand-maintained; it, `docs/generated/config-lifecycle.md` and `docs/generated/config-lifecycle.json` are deterministic renderings of the Go registry produced by `go generate ./internal/lifecycle` (`make lifecycle-generate`). Generation is sorted, network-free and free of timestamps, absolute paths and map-iteration order. New `make generated-check` compares the rendered bytes, writes nothing, and fails with the exact regeneration command; it runs as part of `make ci-pr`. `scripts/docs-check.py` no longer reimplements lifecycle semantics — it consumes the generator's check mode and the generated metadata, keeping only structural assertions.
- **Duplicate lifecycle field lists removed (#89):** `CacheRestartRequired`, `EgressRestartRequired`, `AdminRestartRequired`, `MetricsRestartRequired`, `LogFormatRestartRequired`, `TracingRestartRequired` and `AccessLogRestartRequired` are deleted — each enumerated fields the registry fingerprint already compares, and none had a production caller. `scripts/dump-schema-leaves.go` and `scripts/dump-lifecycle-registry.go` are removed in favour of the reusable inventory API and the generator. `internal/server.listenerBindFingerprint` remains the socket-level comparator but is now a checked mirror: a test asserts every property it freezes maps to a registry path classified as listener-bound, and that a new listener-bound entry is added to that mapping.
- **Spurious stream-protocol diff fixed (#89):** an omitted `[[stream]] protocol` means `tcp`, but the schema-derived extractor compared the raw value, so a document that spelled the default out was reported as a change. The extractor now normalizes the default.
- **Shared-cache HTTP conformance and unsafe-method invalidation (#132):** the response cache now implements the RFC 9111 / RFC 5861 shared-cache contract instead of approximating it from a lossy header subset. Request `Cache-Control: no-store` bypasses lookup and storage without purging what another client stored; request `no-cache`, `max-age=0` and the HTTP/1.0 `Pragma: no-cache` fallback force **successful synchronous validation** before any reuse, however fresh the entry is. Response `no-cache` is now **stored** — that is what lets a `304` save the body — but marked so that every reuse validates first; a field-qualified `no-cache="Header"` is conservatively treated as whole-representation validation. `private`, `no-store` and `Set-Cookie` responses are not stored; `public`, `s-maxage`, `max-age`, `Expires`, `must-revalidate`, `proxy-revalidate`, `stale-while-revalidate` and `stale-if-error` are parsed once at publication and recorded on the immutable entry. `must-revalidate`/`proxy-revalidate` now genuinely forbid stale reuse, outranking both `[cache] stale_while_revalidate` and `[cache] stale_if_error`; an explicit response `stale-if-error` replaces the global setting in both directions, including an explicit `0`. Freshness is measured from the origin's own `Date`/`Age` (RFC 9111 §4.2.3 corrected initial age) rather than from arrival, so a response that already aged in an upstream cache is no longer served for a full fresh lifetime. The directive parser is total: multiple field lines merge, tokens are case-insensitive, quoted values may contain commas, duplicates resolve to the smallest lifetime, malformed and negative arguments resolve to zero, and out-of-range arguments clamp upward per RFC 9111 §1.2.2.
- **Mandatory validation reuses the #131 revalidation seam (#132):** synchronous validation joins the existing generation-keyed call state rather than adding a second singleflight, so concurrent validators for one (effective key, generation) produce exactly one origin request. The leader runs on the generation's background lease, so it is bounded by `[global] shutdown_timeout` and is not cancelled by its own client; a waiter that gives up cancels only its own wait. Every leader and waiter terminates on every outcome — `304`, a new representation, an uncacheable response, an origin error, a timeout, a cancellation and a panic — with no call state stranded and no panic value reaching a waiter, a log or a metric. Conditional requests follow RFC 9110 §13.1.2 validator precedence (`If-None-Match` when an entity tag exists, `If-Modified-Since` otherwise, never both) and replace any conditional header the client sent. With no validator, or with no generation-lease seam installed, validation degrades to a complete origin fetch — never to serving an unvalidated entry.
- **Correct `304 Not Modified` metadata merging (#132):** a `304` now produces a new immutable entry that atomically replaces the stored one, preserving the stored body and status while replacing end-to-end fields the origin supplied, removing obsolete `Warning` fields (RFC 9111 §5.5), and never merging hop-by-hop fields, anything named in the `304`'s `Connection`, or `Content-Length`. Freshness, validators and the entire policy set are recomputed from the merged headers, so an origin can tighten its policy through a `304` and have it apply immediately. A `304` that makes the representation unstorable, or that **changes `Vary`**, discards it and re-fetches, because publishing it at the old key would leave an entry reachable through a keying rule that no longer describes it.
- **Unsafe-method invalidation (#132):** after a successful unsafe request — any method except `GET`, `HEAD`, `OPTIONS`, `TRACE` and `CONNECT`, answered with a non-error 2xx/3xx status — Jul invalidates the effective request URI plus same-origin `Location` and `Content-Location` targets, removing both the `GET` and the `HEAD` key together with every `Vary` variant they own. Failed, timed-out, canceled and hijacked exchanges invalidate nothing. Cross-origin, opaque, non-HTTP and unparseable targets are skipped, so one origin can never evict another's entries.
- **Complete `Vary` variant membership (#132):** the pointer entry under a base key now records every variant key the resource owns, and membership is authoritative on lookup. This closes the case where deleting the base entry left hashed variant entries in the store that a rebuilt pointer could make reachable again. Membership is updated atomically with variant publication, persists across a disk-backed restart, and is capped at 64 variants per resource. A pointer entry written by an older Jul records no membership and therefore fails closed — one extra miss per `Vary` URL after upgrading, never a stale or unaccounted hit.
- **Conservative shared-cache rule for `Authorization` (#132):** a stored response may satisfy a request carrying `Authorization` only when it says `public`, `s-maxage` or `must-revalidate` (RFC 9111 §3.5). Publishing a response *generated for* an authenticated request is stricter still and requires `public` or `s-maxage`: `must-revalidate` says "do not serve me stale", not "this body is not user-specific". An unauthenticated stored response is never automatically reusable by an authenticated request, two requests carrying the same credential string do not thereby share a response, and `Vary: Authorization` is not a substitute for the permission. Credentials remain absent from cache keys, stored headers, logs, metric labels, tracing attributes and disk metadata.
- **`Range` and `If-Range` bypass the cache (decision D05, #132):** a request carrying either header now bypasses lookup and storage before any cache state is consulted. The origin's `206`, `200` or `416`, its `Content-Range`, its validators and its exact bytes reach the client untouched, the result is `X-Cache: BYPASS`, nothing partial is stored, and an existing complete representation is neither replaced nor evicted. Only the cache is bypassed: authentication, rate limiting, plugins, the WAF, tracing, metrics and the access log still run. Serving byte ranges from complete cached representations remains a documented future enhancement.
- **New `X-Cache: REVALIDATED` result value (#132):** reported when the origin confirmed the stored entry with a `304` during the request and the confirmed copy was served. It joins `HIT`, `MISS`, `STALE` and `BYPASS` as a `state` label value of `jul_cache_events_total` and is included in the Console hit-ratio denominator. The metric's **help string** still reads `(HIT/MISS/STALE/BYPASS)` because it is frozen by the v1.32.0 released metric contract; label values are not frozen by that contract, and re-wording is owned by #126/#134. No new metric family was added, and `jul_cache_revalidations_total` keeps its existing bounded outcome set for both background and synchronous validation.
- **Background revalidation now applies the foreground never-store rules (#132):** the in-memory revalidation recorder refuses `1xx` and `text/event-stream` responses instead of buffering them to `memory_max_size` before discarding them, so a background refresh cannot store or buffer a response the foreground path would have rejected.
- **Protocol-transparent response writers and upgrade handling (#133):** enabling `cache = true` on a route no longer changes what that route can do. A protocol-upgrade request (`Connection: Upgrade` plus a non-empty `Upgrade`, per RFC 9110 §7.8) now bypasses the cache before lookup and reaches the handler with the untouched response writer, so `httputil.ReverseProxy` can hijack the connection and complete the `101 Switching Protocols` handshake; previously the cache writer hid `Hijack` and a WebSocket upgrade over a cached route failed with 502. Both halves of the upgrade signal are required, so a stray client-supplied `Upgrade` header cannot disable caching for ordinary traffic. New `internal/respwriter` builds writer wrappers that expose **exactly** the optional interfaces the underlying writer implements — `http.Flusher`, `http.Hijacker`, `http.Pusher`, `io.ReaderFrom` — plus `Unwrap` for `http.ResponseController`; the cache, compression, metrics, access-log and tracing wrappers all use it, so an HTTP/2 or HTTP/3 stream is no longer falsely told it can be hijacked. `101`/`1xx` responses, anything written after a successful hijack, and `text/event-stream` bodies are never stored, and capture stops immediately so an open SSE connection accumulates nothing; a hijacked writer refuses further writes with `http.ErrHijacked`. Ordinary flushed (chunked) responses remain cacheable — the standard reverse proxy flushes every write of an unknown-length response, so treating a flush as "streaming" would have silently stopped caching most dynamic backends.
- **Generation-owned, cancellable cache revalidation and immutable cache entries (#131):** a `stale_while_revalidate` background refresh now acquires a generation lease before the originating request returns, so the handler generation it uses cannot retire — and close its gRPC connections, WASM plugin runtimes or static-file roots — while the refresh is still running. The refresh context is rooted in the process lifetime instead of `context.Background()`: it survives client disconnect, is cancelled by process shutdown and by forced generation retirement, and carries an absolute deadline of `[global] shutdown_timeout`. Only an explicit allow-list of request-context values is propagated (generation upstream snapshot, mutual-TLS client identity, request/trace ids); authentication claims, plugin invocation state, the client tracing span and client cancellation are deliberately not. Revalidation deduplication is keyed by cache key *and* handler generation, so a refresh on a retiring generation can neither be duplicated nor block a new generation, and every waiter is released and the call state removed on success, `304`, uncacheable, origin error, cancellation and panic alike. Published `Entry` values are now immutable: the `304` freshness refresh and the `stale_if_error` window extension clone and atomically replace the stored entry instead of mutating the shared object, removing a data race between concurrent readers and the revalidating writer. A cancelled refresh no longer extends the stale-if-error window. New bounded metric `jul_cache_revalidations_total{outcome}`. The new `internal/background` package is the small context seam between the server generation and the cache.
- **Atomic managed-apply terminal admission (#226):** terminal per-ID ledger visibility now occurs only after the coordinator has released the prior apply's config-mutation gate and the server reload-finalization gate. Managed history/audit/metrics/ledger side effects remain exactly-once and serialized through a dedicated finalization lock, eliminating scheduler-dependent false “previous apply is still in flight” rejections without permitting overlapping restoration or concurrent managed history writes.
- **Dedicated security-package gates (#129):** added independently enforced full-tag statement floors for RBAC, WAF, and WASM plugins; lean/full fail-closed negative matrices for missing build tags and invalid security policy; a deterministic checker that fails on malformed or missing package coverage; exact baseline/floor documentation; and a reproducible `make security-gates` local command. These focused gates supplement rather than replace the repository-wide coverage, race, fuzz, vulnerability, CodeQL, E2E, and soak evidence.
- **Explicit access-log enablement (#124):** `[observability.access_log].enabled` now distinguishes the default-on state from an explicit disabled state. `enabled = false` opens no access-log file/syslog resources and emits no request records to stdout or the Console access tail while process, security, audit, health, metrics, and tracing remain independent. Enabled blocks reject an explicit empty sink list; dormant sink settings remain validated. Legacy global/per-server log-destination fields are now linted and classified as `ignored_deprecated`, never as pending restart. The Traffic Controls Console includes a guided restart-aware editor.
- **Operating model and roadmap v2.0 (2026-08-04):** added ADR 0013/0014, a bounded Core Gateway Completeness contract, portfolio lanes, appropriate Console/API/CLI surfaces, value-ranked runtime dynamics, and bounded experiment governance. AI/fleet/cloud remain optional experiments or horizons; this documentation change adds no runtime capability.
- **Current product-truth reconciliation (2026-08-04):** aligned README, security, status, configuration, observability, deployment, cache, reload, WAF and known-limitations documentation with the merged runtime and the remaining audited correction work.
- **Post-audit remediation (2026-07-31):** activated the canonical Git hooks
  (`make hooks`) so the `gofmt` pre-commit gate runs locally — a stale
  hand-installed `.git/hooks/pre-commit` with `core.hooksPath` unset had been
  masking it; reformatted `cmd/jul/capabilities.go`. `jul capabilities` now reports
  every optional build tag (not just `waf`/`stream_proxy`/`wasm_plugins`). The
  Console Security panel now labels interactive RBAC token management as
  **Preview** (planned; not yet available) so the surface is honest about what
  ships today.
- **`bench-compare.sh` is advisory-only** (`scripts/bench-compare.sh`): the script no longer claims to gate CI, no longer auto-creates a baseline, and always exits 0. It remains useful for manual comparison on dedicated hardware. See script comments for establishing a real regression gate.
- **`jul serve` subcommand** (`cmd/jul/`): explicit, discoverable form of the default bare `jul` invocation — `jul serve [-config f]` and `jul` are equivalent. Tab-completion, `--help`, and the usage block all surface it. Documented in [getting-started.md](docs/getting-started.md) and [README.md](README.md).
- **`jul fmt --diff`** (`cmd/jul/`): new flag on `jul fmt` that emits a unified diff of the formatting changes without rewriting the file, then exits 0 (no changes needed) or 1 (changes would be made). Useful as a CI formatting gate without in-place rewrites. Documented in [getting-started.md](docs/getting-started.md), [zeroconf.md](docs/zeroconf.md), and [README.md](README.md).
- **`jul serve` and `jul fmt --diff` documented** in [docs/getting-started.md](docs/getting-started.md): new "Starting the server with a config file" section and expanded `jul fmt` section with `-diff` CI usage.
- **`docs/known-limitations.md`** (new): aggregates every feature's documented limitation list from 12 feature docs (auth, cache, compression, gRPC, HTTP/3, rate limiting, L4 stream, service discovery, WAF, WASM plugins, NGINX importer) plus the admin single-token limitation and single-node-only constraint. Linked from [docs/index.md](docs/index.md).
- **`docs/security-posture.md`** (new): operational security companion to SECURITY.md covering the current admin auth model and known gaps, RBAC roadmap, admin listener hardening checklist, sessionStorage token rationale, SSRF posture table, secret handling, file permissions, plugin sandbox controls, TLS/mTLS recommendations, and release supply-chain. Linked from [docs/index.md](docs/index.md).
- **Real-server Playwright E2E** (`internal/admin/ui/e2e/real-server.spec.ts`): 6 API-level tests that run against a real `jul -tags console` binary and validate Go admin API response shapes against the Zod schemas in `client.ts`, catching schema drift that mocked tests cannot detect. Wired into CI as the `console-e2e-real-server` job. Companion test config: `testdata/console-e2e.toml`.
- **Kubernetes EndpointSlice discovery CI lane** (`.github/workflows/discovery-k8s-kind.yml`, `scripts/test-discovery-k8s-live.sh`): Linux/kind analogue of the existing Consul convergence lane. Spins up a `kind` cluster, applies a namespace/RBAC/EndpointSlice, starts jul with K8s discovery, patches the EndpointSlice port 18081 → 18082, and asserts both the K8s API and jul's admin upstream pool (`/api/apps`) converge. Runs nightly and on PRs touching `internal/upstream/**`. Closes the last discovery regression gap (K8s was previously local-runbook-only).
- **`scripts/burn-in-wasm.go`** (new): sustained WASM plugin load generator. Drives concurrent HTTP workers against a wasmplugins-tagged server, asserts the plugin-header (`X-Plugin`) is present on every successful response, tracks an error budget for transport warmup noise, and prints a progress summary every 30 s. Used for the RG-1 WASM soak evidence.
- **Legacy CLI flag deprecation notices**: `jul --check` now prints "Deprecation notice: use `jul check` instead"; `jul --version` prints the equivalent. Both flags continue to work unchanged (backward-compatible). Only `-check` and `-version` are deprecated; `-config` is not.
- **`?token=` URL parameter removed from Console bootstrap** (`internal/admin/ui/src/main.tsx`): the frontend no longer reads `?token=` from the URL, stores it in sessionStorage, or warns about it. The Go backend's `auth()` function has never accepted this parameter; the frontend-only bootstrap leaked credentials to access logs, browser history, and `Referer`. The in-app token prompt (`AuthGate`) is the sole supported authentication path.
- **`TestHealthCheckTCP` polling fix** (`internal/upstream/health_test.go`): replaced a zero-latency TCP dial assertion after `ln.Close()` with a 50 × 2 ms polling loop. Root cause: on Linux the kernel can complete a SYN/SYN-ACK handshake that was already in-flight before `close()` returned, so a dial at zero delay still succeeds. With 1 ms+ of delay the port is refused; the polling approach is robust across Linux kernel versions and runner load levels.
- **WASM plugin 8h soak evidence — authoritative re-run at production-representative load** (`docs/soak-evidence.md`, `docs/status.md`, `docs/ga-push.md`): the 2026-07-12 soak (33,428 requests at ~1 req/s) is superseded by a 2026-07-16 Linux run at ~10K–20K req/s with `scripts/burn-in-wasm.go` (50 workers, `X-Plugin` header assertion). The 8-hour run completed; the 33-minute verified snapshot shows 21,714,527 requests, 0 missing plugin headers (plugin executed correctly on 100% of successful responses). Transport errors (2,544, 0.012%) were caused by `/tmp` disk saturation from server access-log output at 20K req/s — not WASM failures. A concurrent 10-minute smoke with server output suppressed produced 12,284,991 requests at ~20,475 req/s with 2 warmup errors and 0 missing headers, confirming full throughput when disk I/O is not a factor. Both runs satisfy the ADR-0005 single-feature soak minimum (8h / 10m). Future WASM soak runs should start the server with `> /dev/null 2>&1` or `access_log = "off"` to avoid log volume at high RPS.

### Fixed

- **Semantic no-op reloads now prove admin runtime resource health.** A degraded durable audit sink or plugin-upload directory (e.g. a configured path that failed to open, then became usable again without any config edit) no longer lets an otherwise byte-identical reload take the `no_change` fast path — that path previously skipped `PrepareAdmin`/`PrepareAdminRuntime` entirely, so a repaired resource stayed disabled until an unrelated config change forced a real reload. The serving-change assessment now consults the admin runtime's own live health only when a durable audit sink or plugin upload is configured; a genuinely healthy, unchanged admin runtime still takes the no-op path. `grpc-proxy.md`/`grpc-transcoding.md` are also corrected to state that a `backend_tls` client certificate applies to gRPC passthrough and transcoding backends, matching `upstreams.md` and the implementation.
- **Streaming upload deadlock and same-identity retirement-race closure.** Client-streaming and bidirectional gRPC transcoding no longer block the handler forever on a stalled downstream request-body read once the backend has already produced a terminal result (or answered successfully): the request-upload sender now runs concurrently with the receive path and a terminal event unblocks it by aborting the request body, not by repurposing the gRPC attempt context's cancellation as an attribution signal — so a lifecycle-coordination cancel can never be misread as a genuine Jul timeout or poison an already-established backend classification. The transcoder connection cache's post-dial revalidation now also checks the retired map for an unexpired same-identity connection (previously only the active map), and stale-connection eviction no longer force-closes an unexpired retired connection just because an active twin exists for the same identity, closing the remaining same-identity retirement-race window where an in-flight connection could be closed before its grace period.
- **#408 — semantic no-op reload suppression and stable generations.** After resolution, validation, lifecycle and managed-CAS gates, reloads now prove whether serving inputs changed before allocating a handler generation. Effective-equal and lifecycle-ignored-only candidates finish as the additive terminal success `no_change`: accepted raw/effective metadata, redaction metadata, managed history/audit and metrics advance while `published=false`, handlers/listeners/generation-owned resources and degraded subsystem state remain untouched. Same-path static/admin TLS rotations are detected by installed content fingerprints; opaque external inputs fail closed into the normal reload path. The v1 OpenAPI enum, remote CLI (exit 0), Console/history presentation, observability contract and ADRs carry the same semantics.
- **Final pre-soak adversarial corrections.** Streaming gRPC transcoding now classifies terminal statuses against the preserved Jul-owned attempt context rather than grpc-go's canceled derived stream context, with deterministic deadline precedence and neutral downstream-write handling. The transcoder connection cache now binds dial and logical workload identity under atomic active/retired transitions, limits retired transports under hostile identity churn, and FastCGI/uWSGI response parsing accepts bounded header lines beyond bufio's 4 KiB buffer while enforcing the aggregate 64 KiB limit during ingestion. Stream fuzz documentation now names the real target/package pairs and docs CI validates documented fuzz commands.
- **Pre-soak correctness and documentation closure.** Centralized upstream attempt attribution across HTTP/Unix, native and transcoded gRPC, FastCGI, uWSGI, forward-auth and L4 dialing so client cancellation/deadlines and Jul-owned policy timeouts remain circuit-neutral while genuine backend transport/protocol faults still trip passive health; neutral half-open attempts now explicitly return their probe allowance. PROXY-v1 ingestion enforces its 108-byte line limit before delimiter-driven allocation, and L4 SNI routing now handles a ClientHello fragmented across bounded TLS records without consuming passthrough bytes. Reconciled post-manifest additive features as merged Beta surfaces and removed stale backend-trust/security claims without claiming release or soak.
- **#407 — HTTP reverse proxy over Unix-domain-socket upstreams.** Named HTTP upstreams may now contain `unix:/path.sock` backends while retaining the existing balancing, admission, retry, circuit, connection-accounting and handler-generation retirement path. Unix dial identity is carried per attempt and isolated from HTTP authority with an opaque per-backend connection-pool key; incoming Host is preserved unless explicitly overridden, raw socket paths do not become metric/trace authority labels or client error bodies, and mixed plaintext TCP/Unix pools are supported. Direct Jul Unix `proxy_pass`, TLS/`backend_tls` over Unix and HTTP active-health probes over Unix are rejected explicitly; connect/liveness health uses the backend network. The NGINX importer preserves named Unix upstreams and reports direct-Unix proxy targets for manual named-upstream mapping.
- **HR-17 / #106 — bounded runtime-dynamics closure.** `rate_limit.max_conns` now hot-applies through a stable listener-owned connection-admission limiter (new admissions observe the published cap; admitted connections are never terminated), `admin.history_keep` publishes atomically on the existing history backend with tightening prune only after Publish and advisory failure semantics, and ACME `ocsp_stapling` hot-applies through a stable provider wrapper without replacing manager/account/cache/listener identity. The generated 302-leaf lifecycle inventory is now 256 hot / 32 restart / 7 new-listener / 4 ignored / 3 reserved. The programme explicitly defers #93/#101/#103 and retains restart boundaries for #97/#102/#104/#105 plus `admin.history_dir` from #159 rather than introducing backend generations, connection epochs or listener supervisors solely to increase hot-reload coverage. Static TLS `cert`/`key` documentation is also corrected to the already-delivered #100 hot-reload behavior.
- **HR-05 / #94 — generation-correct egress policy hot-reloads across every auxiliary outbound consumer.** `egress.enabled` and `egress.allow` now compile as an immutable candidate generation during Prepare and publish atomically for JWT/forward-auth, Consul/Kubernetes discovery, WASM fetch, and process-lifetime ACME/OCSP clients. New work after Publish cannot reuse H1/H2 pools or discovery workers created under the old policy; Consul/Kubernetes preserve backend/admission/circuit state while replacing and fencing only the Boundary-C worker, late old-generation results are discarded, and disabled mode preserves default proxy/client semantics. Real H1/H2 isolation, redirect, abort, race, leak/churn, SSRF-intersection, full-consumer and added-production-statement coverage gates certify the transition.
- **HR-10 / #99 — OpenTelemetry root sample ratio hot-reloads without rebuilding tracing.** `observability.tracing.sample_ratio` now publishes as one atomic immutable root-sampler swap inside `ReloadPlan.Publish`; the stable `ParentBased` sampler preserves local/remote parent decisions and already-started traces while new roots use the new ratio. Provider, exporter, resource, propagator, tracer and global OTel registration remain process-lifetime, so a ratio-only change causes no exporter shutdown/flush/reconnect or provider churn. Disabled and lean builds remain inert, mixed candidates with the five tracing pipeline identity fields remain whole-candidate restart operations, lifecycle/config artifacts are generated from the authoritative registry, and deterministic SDK-delegation, concurrency and local OTLP tests cover the transition. The five pipeline identity fields remain `restart_required`.
- **HR-07C / #160 — hot-reloadable durable audit sink.** The audit ring and global event IDs are process-stable while path/rotation changes publish a prepared durable sink generation, with same-path single-owner rotation, bounded post-Publish retirement, secret-safe health, typed Console editing, and deterministic failure/concurrency coverage.
> **Release state:** the selected correction tranche through
> `9a936d0cc1bc3f7086f38ca87741d9d09f950e25` is published as prerelease
> `v1.32.1-rc.1`. Release run `30999192141` completed the tag-ref preflight,
> full-tag gate, release soak-smoke, twelve platform/profile builds, checksums,
> embedded SBOMs, and provenance/SBOM attestations. Verification run
> `31000789454` independently matched all 25 asset digests and verified all 24
> attestations. Current `main` is ahead of the tag; later changes, including the
> deterministic reload-deadline work in #185/#219/#220/#222, remain unreleased. This
> section stays `[Unreleased]` until a separate stable-release decision. See the
> [candidate evidence](docs/release-candidates/v1.32.1-rc.1.md).
- **A cache hit replayed a stale `X-Request-ID` alongside the current one (#332):** `RequestID` sets its response header before calling `next`, and `Cache.fetchAndStore` only ever excluded what an outer layer wrote *after* the handler committed — the fix #327 shipped for the compression-header defect. A field set *before* `next` runs is already on the shared header map when the cache's snapshot is taken, so it was captured and stored with the entry; `Cache.serve` then merged the stored headers in with `Add`, so a hit carried two `X-Request-ID` values, the current request's and whichever request populated the entry (the cache did the same thing to itself with `X-Cache`, which is why `stored.Del("X-Cache")` was load-bearing rather than vestigial — one denylist entry for a class nobody had named as one). `cacheWriter` now also snapshots the header map when the cache handler is *entered*, before the handler runs, and stores the multiset difference between that snapshot and the one taken at commit: a field an outer layer pre-set and the handler never touched cancels out completely, a field the handler overwrote with a different value survives with the handler's value, and `stored.Del("X-Cache")` is removed as redundant now that the difference makes it unnecessary. `Cache.serve` and `writeRecorded` also change from unconditional `Add` to `Set`-then-`Add` per field, so a stored value cannot stack beside one an outer layer already put on the response even in some future case the difference rule does not cover. `TestCacheHitDoesNotReplayAStaleRequestID` was verified to fail against the defect, reproducing the issue's exact example (`[req-BBBB-hit req-AAAA-miss]`); the fix's own accepted residual — a handler `Set`ting a field to the outer layer's exact value under-stores it, and a handler deleting an outer-set field sees it resurface on a later hit — is a documented no-leak-not-fidelity trade-off (ADR 0018 §11), not a bug, and is pinned by `TestHandlerSettingTheOuterLayersExactValueIsNotStored` and `TestHandlerDeletingAnOuterHeaderIsResurrectedOnAHit`.
- **An informational `1xx` response made every response-writer wrapper drop the final status (#331):** `Recorder`, `compressWriter` and `cacheWriter` each latched on the *first* `WriteHeader` call regardless of code, which is correct for a duplicate final call and wrong for `103 Early Hints` and any other interim response — RFC 9110 permits any number of `1xx` calls ahead of exactly one final status, and Go's own `net/http` implements exactly that. Because the wrapper's own latch fired on the `1xx`, the handler's real `WriteHeader` call was silently dropped, and the client was served the `200` Go's writer synthesises on the first `Write` instead of whatever status the handler actually sent. `Recorder` backs the metrics and access-log middleware on the global chain, so this affected every listener, not only routes with compression or the cache enabled; `httputil.ReverseProxy` forwards a backend's `103` unchanged, so the corruption reached real deployments through an ordinary upstream. All three wrappers now pass a `1xx` straight through — without latching, taking a header snapshot, running the compression decision, or dropping the cache capture — and apply their own logic exactly once, on the first status `>= 200`; `101 Switching Protocols` keeps its existing treatment as a protocol switch rather than an interim response. `TestInformationalResponseSurvivesTheFullMiddlewareChain` (`internal/handler`) was verified to fail against the defect end to end, over real connections through the metrics, access-log, compression and cache wrappers composed together; each wrapper also has a direct regression test (`TestRecorderInterimResponsesDoNotLatchTheStatus`, `TestCompressInterimResponseDoesNotLatchTheFinalStatus`, `TestCacheWriterInterimResponseDoesNotLatchTheFinalStatus`). Found while reviewing ADR 0018 (#117) for its own response-policy wrapper design, which specifies the same rule and now has one existing implementation to follow.
- **A cached compressible response was stored as gzip with an uncompressed body (#326):** `Cache.fetchAndStore` built the stored entry from the shared response header map read after the whole downstream stack unwound, but compression sits outside the router and therefore outside the cache — so `Content-Encoding`, `Content-Length`, `Accept-Ranges` and the compressor's `Vary: Accept-Encoding` were captured from a header map compression had already mutated, while `cacheWriter` buffered the *uncompressed* bytes the handler actually wrote. A later cache hit with the encoding that populated the entry was served `Content-Encoding: gzip` (or brotli/zstd) over plain bytes, undecodable by any client. `cacheWriter` now snapshots the response header map inside its own `WriteHeader`, before delegating outward to any outer wrapper, and `buildEntry` consumes that snapshot instead of re-reading the shared map afterward — so a stored entry can never carry a header an outer layer added after the cache committed. `TestCacheCompressionRoundTrip` was verified to fail against the defect (a cache hit decoded to garbage); it and `TestCacheEntryExcludesCompressionHeaders`/`TestCacheCompressionPassThrough` now stay green.
- **`[upstreams.resilience]` was unusable for the two keys it was introduced to carry (#144):** `applyDefaults` wrote `max_fails = 3` and `fail_timeout = "10s"` into the *deprecated* upstream-level fields whenever they were unset, and validation then saw a value in both places and rejected the configuration for "setting both spellings" — of keys the operator had written exactly once, in the position the migration told them to use. Every configuration following the documented migration failed to start. The defaults are no longer materialised; they are applied at the point of use by `CircuitMaxFails`/`CircuitFailTimeout`, which is also the only way the new `sources` field in the resilience API can honestly say where a value came from: a default written into the struct is indistinguishable from one an operator set. Introduced in #143, by the same hand that is removing it. `TestResilienceSpellingIsUsableOnItsOwn` was verified to fail against the defect, and `TestDeprecatedCircuitSpellingStillWorksAndConflictsAreStillRejected` pins that the old spelling still works and that genuinely setting both is still an error.
- **The documented default for `max_fails` was wrong again, in the other direction (#144):** #143 changed the value contract, `docs/getting-started.md` and `docs/core-http.md` to say the default is 1, on the strength of `DefaultMaxFails = 1`. That constant was unreachable for any configuration parsed from a file, because the parser materialised 3 before it could ever be consulted — so every real deployment has always used 3, and the "correction" made the documentation less accurate than it had been. The constant is now 3, matching the behaviour every deployment already has, and the docs say 3. No runtime behaviour changes.
- **`GET /api/apps` ignored `[upstreams.resilience].max_fails` entirely (#144):** the projection read the deprecated field directly, so an operator who migrated to the new spelling saw the old value — or, once defaults stopped being materialised, a zero. It now resolves through the same accessor the runtime uses, so the Console reports the value actually in force.
- **An open circuit on an auth dependency was never proven to fail closed (#143):** the forward-auth and JWKS pools had fail-closed tests for admission rejection and for an unreachable service, but the circuit breaker added in #294 is a *new* way for those dependencies to be unavailable, and a new refusal path is exactly where a fail-open gets introduced without anyone noticing. `TestForwardAuthFailsClosedWhenTheCircuitIsOpen` and `TestJWTFailsClosedWhenTheCircuitIsOpen` now drive `Authenticator.Wrap` against a healthy auth service whose pool circuit is open, so nothing but the circuit stands between the client and the protected handler, and count invocations of that handler rather than trusting a status code. Both were verified to fail when the dependency is made to fail open.
- **The value contract recorded the wrong default for `max_fails` (#143):** it documented "omitted/zero defaults to 3" where the code has always used 1, and `docs/getting-started.md` repeated the same wrong number. Both now say 1. `docs/core-http.md` also still listed "no circuit breaker" as a limitation after #294 shipped one; the limitation is now stated accurately as the absence of *outlier ejection*.
- **The admission fuzz asserted an invariant it could not observe (#292):** `FuzzAdmissionInterleavings` checked `sum(A_b) <= A_p` from a concurrent reader that samples `Active()` and then walks the per-backend counters. Those are independent lock-free counters, so a request admitting and picking between the two reads makes the sum exceed an already-stale active count while no instant ever violated the invariant — the assertion was testing its own sampling. It fired once under heavy parallel load and would have become an intermittent CI failure. The cross-counter invariant is now asserted at quiescence, where it is exact and where a leaked slot still shows up; the single-counter invariants stay checked throughout. Introduced in #287 by the same hand that is removing it.
- **Active health could take a whole stream route down (#286):** the checker defaults to `http` and an HTTP probe issues a `GET` to a path, so a stream route fronting Postgres, Redis, MQTT or SMTP that shared an `[[upstreams]]` block with `health_check.enabled = true` failed every probe, flipped every backend to unhealthy — which backend eligibility honours — and took the entire route out of service. Stream routes now force the probe type to `tcp`, a pure reachability check and the only honest probe for a protocol-agnostic proxy, and UDP-only routes get no checker at all because a UDP backend does not answer a TCP dial. The upstream's own `type` still governs its HTTP pool, which is a different object, so no configuration change is forced on anyone; the visible consequence is that an upstream used by both surfaces is probed once per pool.
- **Every FastCGI handler generation leaked a goroutine and an open backend connection (#285):** `gofast.NewClientPool` spawns a `for { c := clientFactory(); pool <- c }` producer over an **unbuffered** channel, and `SimpleClientFactory` dials eagerly — so that goroutine sat blocked on the handoff holding a live connection to the application server. `ClientPool` has no `Close` and no stop path, the handler retained no reference to it and, unlike `proxyHandler`, had no `Close` of its own, so it was never generation-staged. With N such locations and M reloads that is N×M idle connections and goroutines held for the life of the process. The pool is gone: connections are dialled per request from the selected backend and closed when the request ends. Nothing was lost by removing it — created with `scale = 0` its channel was unbuffered, so it never actually reused a connection; it only ever pre-dialled one and leaked it. `TestFastCGIHandlerGenerationsDoNotLeak` builds and retires fifty generations against a real listener and asserts that **zero** connections were opened and the goroutine count is flat.
- **`fastcgi_pass = "<name>"` silently dialled the TCP host "name" (#285):** the address parser's default branch treats anything without a recognised prefix as a TCP address, and validation only checked the field was non-empty, so naming an upstream that did not exist produced no configuration error and failed at runtime instead. A target must now be a configured upstream name or an unambiguous address, checked at validation for both `fastcgi_pass` and `uwsgi_pass`.
- **A stream protocol switch no longer retires the running listener to free its port (#269):** the fix proposed for the Windows `internal/stream` flake made `Reload` shut down the existing same-address listener before binding the new protocol, on the premise that TCP and UDP share a port namespace under Windows Enhanced Socket Security. That premise is wrong on every supported platform. Linux hashes the two protocols in entirely separate bind tables (`udp_table` versus `inet_hashinfo->bhash`), and the Windows CI log disproves it directly: `TestStreamProtocolSwitchBindFailureIsAtomic` binds UDP over a port a TCP listener already holds and that bind *succeeds*, which is why the test reaches its assertion at all instead of skipping. Retiring first cost three things and bought nothing — it forfeited the atomic rollback guarantee, so a failed reload left the address serving nothing; it destroyed a listener the candidate configuration explicitly *kept*, silently and without an error, whenever a configuration ran TCP and UDP on one address; and it orphaned that listener's freshly built route, leaking its upstream pools and their health-check goroutines on every such reload. `Reload` binds before it retires again, on all platforms, and `TestStreamSameAddressBothProtocolsCoexist` now pins the coexistence property that the change violated.
- **Protocol-switch tests draw ports from outside the ephemeral range (#269):** the real cause of the flake was never a shared namespace but the `freeTCPAddr`/`freeUDPAddr` idiom, which binds `:0`, reads the port and closes — a reservation that only holds in *one* protocol's table. Because the two tables are independent, a UDP listener holding port P does not stop this same process's own outbound TCP connection from being assigned P as its source port, and the later TCP bind then fails with `EADDRINUSE`. `SO_REUSEADDR` cannot rescue it: `inet_bind_conflict` waives the conflict only when *both* sockets set it, and Go sets it on listeners but not on dialled sockets. Nor does waiting, since the squatter may be a live connection or sit in a 60-second `TIME_WAIT`. The new `reserveSwitchAddr` helper takes a port from a band below every platform's ephemeral range, so the kernel can never hand it out as a source port, and proves it bindable under *both* protocols before returning — which also sidesteps Windows' per-protocol excluded port ranges, where a bind inside a reserved block fails with `WSAEACCES` rather than `EADDRINUSE`.
- **The console-e2e `/api/config/rollback` `409` flake is a legitimate, retriable conflict, not test-suite bit rot (#270):** the coordinator rejects an apply/rollback whenever the live handler-generation advances past the value the admin handler observed at authorization time — by design, so an async reload cannot be silently outrun. That generation also advances for a reload the file watcher fires for its own echo of an immediately preceding admin write, best-effort suppressed by a digest match rather than guaranteed (`R10-01`), so a rollback issued right after an apply can race that echo and see "the live runtime changed" even though nothing about its content actually conflicts. `TestCoordinatorLiveGenerationConflictIsNotContentAware` reproduces the mechanism deterministically, and `real-server.spec.ts`'s rollback test now retries a `409` instead of failing on the first one, matching how a real client is expected to handle it.
- **`golangci-lint`'s SA5011 no longer flags the `if x == nil { t.Fatal(...) }` idiom in tests (#270):** `t.Fatal`/`t.Fatalf` terminate the calling goroutine via `runtime.Goexit()`, but `staticcheck` doesn't always recognize that, so it intermittently reported a "possible nil pointer dereference" on the very next line for whichever handful of the idiom's 100+ existing call sites it happened to analyze in a given run — a moving target that made the pre-push gate flaky rather than actually actionable. `.golangci.yml` now scopes `SA5011` out for `_test.go` files only; production code keeps the full check.
- **Duplicate ADR number resolved and guarded (#257):** `docs/adr/` contained two records numbered 0013 — the managed-apply terminal ledger (2026-07-24) and the project operating model (2026-08-03). The managed-apply record is renumbered to **ADR 0015** and carries a provenance note; the operating-model record keeps 0013 because roughly twenty-five live cross-references and the "ADR 0013 decides how work enters the portfolio; ADR 0014 decides the required operator/developer surfaces" pairing assert that number in four documents. An ADR number is a stable identifier, not a timestamp; chronology stays in the `Date:` header, and records are not renumbered to restore date ordering. Historical audit records under `docs/audit/old/` deliberately keep the old number rather than being rewritten. A new `docs/adr/README.md` indexes every record, and `scripts/docs-check.py` now enforces unique, contiguous, correctly named ADR numbers whose headings match their filenames and which all appear in the index — the previous checks covered links, fences, versions and dates but nothing about ADR numbering, so the collision was invisible to CI.
- **Route regex preview grammar and programme status:** the Console no longer compiles route regexes with JavaScript before sending them to the authoritative Go/RE2 preview, so valid RE2-only forms such as named captures are not rejected in the browser and JavaScript-only syntax is not falsely accepted as Jul syntax. The durable roadmap now records #89, #77, and #78 as complete and #79 as the next serial Phase 5 item without claiming the phase complete.
- **Response-cache GA recertification (#134):** completed a fresh integrated audit after #131/#132/#133, replaced the historical prose matrix with executable evidence, added mandatory-304 and populated-variant-invalidation benchmarks, added a maintained cache-specific correctness soak to the standard soak harness, corrected the release-pending revalidation metric description to cover synchronous validation as well as background refresh, and synchronized cache/status/limitations/reload/benchmark/soak documentation. The final maturity decision retains GA; no unresolved cache P0/P1 correctness defect was found.
- **Deterministic reused-pool activation test (#236):** `TestRegistryActivateSkipsReusedPools` now observes health-check worker activation through a private per-registry seam and asserts the exact one-start lifecycle before and after pool reuse. It no longer estimates worker creation from two 20 ms probe windows; production activation behavior is unchanged.
- **Deterministic managed-apply deadline and callback tests (#233, #237):** the preflight phase-attribution test now synchronizes on actual handler-build entry and advances the coordinator fake clock, while the terminal callback test drives `saved_not_live` through the existing deterministic helper. Both preserve their semantic assertions without depending on 40–50 ms of host wall-clock scheduling; test-only changes.
- **Deterministic managed-apply saved-not-live tests (#228):** the managed-apply coordinator tests that must reach the provisional `saved_not_live` path no longer bind a 30 ms *real* wall-clock transaction deadline that real preflight, persistence and reload submission had to fit inside. They now inject the existing coordinator clock seam, synchronize on reload-wait timer registration and advance fake time explicitly, so a CPU-constrained or cold runner can no longer turn correct `reload_timeout` behaviour into a spurious test failure. Test-only change; no runtime behaviour is affected.
- **Deterministic reload/apply deadline tests (#185):** added an internal clock/timer seam for managed apply and finalization tests, replaced narrow scheduler-dependent elapsed-time assertions with explicit deadline/state assertions, retained production real-clock integration, race-scaled the remaining saved-not-live test deadlines, and synchronized fake-time advancement with reload-wait timer registration (#219, #220, #222).
- **Fail-closed known configuration values (#123):** explicit invalid log level/format, worker grammar, negative durations/sizes/counts, invalid HTTP statuses, and overflowing size literals now fail consistently across startup, `jul check`, `jul lint`, `jul fmt`, hot apply, planned-restart staging, rollback, and importer validation instead of falling back or wrapping. Documented omission and zero/disabled semantics remain valid. A machine-readable value contract and AST drift test cover every public numeric and enum/grammar leaf.
- **Prometheus compatibility and documentation contract (#126):** reconstructed the exact 28-family `v1.32.0` baseline at commit `6bb76a08846150663d7eeb9661edb718ef357a7c`, confirmed that current collectors preserve every released name/type/help/label tuple, documented the 14 additive release-pending families, corrected stale aliases and label descriptions, and added machine-readable current/released inventories with collector and documentation drift tests.
- **ACME challenge selection:** HTTP-01 and TLS-ALPN-01 now expose only the configured challenge surface while preserving normal HTTP/TLS routing.
- **Compression transformation contract:** request or response `Cache-Control: no-transform` now bypasses dynamic gzip/Brotli/Zstandard compression.
- **HTTP/3 UDP preflight test:** the success path uses OS-assigned TCP/UDP ephemeral ports instead of reusing a released TCP port on Windows.
- **Post-audit remediation (reload result contract, RBAC lifecycle, context propagation):**
  - `server.ReloadResult` now carries `admin` subsystem status so RBAC policy update
    failures are reported independently of stream-proxy status.
  - `server.ReloadResult.Persisted` is set for every reload that operates on the
    persisted configuration.
  - `server.ReloadResult.PhaseDurations` values are now in milliseconds to match the
    `phase_durations_ms` JSON field name.
  - A reload that times out after `Publish` is reported as `applied_degraded` rather
    than `not_applied`, because Publish is the point of no return.
  - Admin apply uses the currently serving config's `reload_timeout` for the
    transaction; a candidate that changes `reload_timeout` affects the next apply.
  - `ConfigApplyCoordinator` serializes applies with `applyMu` and releases the
    coordinator mutex before waiting for the reload result, eliminating the
    deadlock between the synchronous HTTP path and the async restoration finalizer.
  - Disabling `[admin].rbac.enabled` clears the active policy on the next successful
    hot reload; the server falls back to the configured legacy token.
  - The admin server stores a live copy of `AdminConfig` so `[admin].token` changes
    take effect without restart (the listener address remains startup-bound).
  - Full context propagation through `plugins.Manager.Build`, `auth.New`, `waf.New`,
    `handler.NewGRPCTranscode`, and `transcode.New`; cancelled reloads stop promptly
    during plugin compilation and gRPC reflection.
  - TypeScript `ReloadResultSchema` added and shared between `ApplyResultSchema.reload`
    and `OverviewSchema.last_reload`; includes `phase_durations_ms` and `admin` subsystem.
    `pending_restart_status` schema includes the `external` flag.
  - Tests: `TestReloadResultIncludesAdminSubsystem`,
    `TestReloadPostPublishTimeoutReportsDegraded`, `TestReloadPhaseTimingRecordsDurations`
    (server); `TestCoordinatorApplyRawUsesServingReloadTimeout` (app);
    `TestRBACDisableClearsPolicy`, `TestLiveAdminConfigTokenUpdate` (admin).
- **P2-Remediation Wave 2b: H-02 full context propagation** — context threading through factory and builders:
  - `HandlerFactory` type in `internal/server/server.go` changed to accept `context.Context`
    as first parameter; `server.Run` and `reload_plan.Prepare` pass the reload context.
  - `HandlerFactory.Build` and `HandlerFactory.Prepare` in `internal/app/factory.go` accept
    `context.Context`; `buildHandlers` checks `ctx.Err()` before and after plugin compilation
    (the most expensive pre-Publish step) so a cancelled context is detected promptly.
  - `Preflight.BuildHandlers` field type updated; `Preflight.Apply` now propagates `ctx` to
    `dryRun`; `dryRun` passes it to both `BuildHandlers` and `Stream.PreflightBuild`.
  - `StreamPreflighter` interface methods `PreflightBuild` and `PreflightListeners` both
    receive `context.Context`; implemented in `internal/stream/server.go` and `stub.go`.
  - All test mocks and callers updated.
- **P2-Remediation Wave 2: H-06, H-04, M-02, M-03** — restore bounded apply correctness and API contract:
  - **H-06 (restart-required strips can_stage):** `handleConfigApply` and `handleConfigPatchApply`
    now return the full `ConfigApplyResult` at HTTP 409 on restart-required rejections,
    including `can_stage`, subsystem list, and version context. TypeScript `ConflictBodySchema`
    updated to parse these fields.
  - **H-04 (orphaned pre-Publish restoration):** `applyCandidate` now starts a background
    goroutine that drains the result channel and restores the previous file if the server
    aborts pre-Publish after the coordinator has already returned `saved_not_live`. A
    `sync.Once` ensures exactly one consumer handles restoration.
  - **M-02 (lifecycle diff wrong baseline):** the previous config is now resolved through
    `config.NewCandidate` before passing to `lifecycle.DiffConfig`, ensuring effective
    values are compared on both sides and secret references do not produce false differences.
  - **M-03 (external pending state missing):** the `PendingRestart` dep now returns a
    structured `admin.PendingRestartStatus{Managed:false}` for external (unmanaged)
    disk/runtime divergence, not just the flat subsystem list.
- **P2-Remediation Wave 1: C-01, C-02, H-01, M-05 (L-01)** — critical correctness fixes for the planned-restart and managed-apply layer:
  - **C-01 (staging backup ordering):** `applyStageRestart` now writes the backup
    and prepared marker BEFORE writing the candidate to disk. `StageManaged` signature
    changed to `StageManaged(prevRaw, candidateRaw []byte, marker)` so it receives the
    original pre-stage bytes from the coordinator rather than reading them from disk (where
    the candidate was already written). `BaseCanonicalVersion` now set from the live serving
    config, not the candidate.
  - **C-02 (single store + deferred reconciliation):** a single `PlannedRestartStore` is
    now constructed once and shared by the `ConfigApplyCoordinator` and startup reconciliation.
    Reconciliation moved from `serve.go` (before `srv.Run`) to `server.OnInitialGenerationReady`
    hook (after all startup listeners bind successfully). On any startup failure the hook is
    never called and recovery files are preserved.
  - **H-01 (rollback false-success regression):** `WriteConfigRaw` and `SaveConfig` compatibility
    adapters now inspect `ConfigApplyResult.OK` and convert `RestartRequired`,
    `ValidationErrors`, and `PendingRestart` rejections to typed errors.
    `rollbackToSnapshot` maps `ErrRestartRequired` to HTTP 409 instead of 400.
  - **M-05 (mode validation):** `POST /api/config/apply` and `POST /api/config/patch/apply`
    now return HTTP 400 for any mode value other than `hot` or `stage_restart`.
  - **L-01:** Phase 2 and HP-01 roadmap/hardening-platform status reverted to
    in-progress during remediation.
  - Added `PlannedRestartStore.inconsistent` field exposed via `Status().Inconsistent`
    when `Reconcile` detects an irrecoverable marker/disk mismatch.
  - New regression tests: `TestStageFirstBackupEqualsOriginal`,
    `TestStageDiscardRoundtripRestoresExactBytes`, `TestStageUpdatePreservesOriginalBackup`,
    `TestInconsistentMarkerSetsFlag`.
- **Single immutable candidate per transaction** (`internal/config/candidate.go`, `internal/app/serve.go`, `internal/app/preflight.go`, `internal/server/reload_plan.go`, `internal/app/factory.go`): startup, admin preflight, and live reload now resolve secret references exactly once into a `config.Candidate{Raw,Effective,Redaction,Digests}` and pass that immutable object through validation, TLS checks, handler dry-runs, stream dry-runs, bind probes, and restart checks. The handler factory no longer re-resolves secrets, eliminating the window where preflight approval and served bytes could use different secret generations (R7-05).
- **TLS certificate rotation is restart-only** (`internal/server/server.go`, `internal/server/reload_plan.go`, `internal/lifecycle/lifecycle.go`, `docs/tls-acme.md`, `docs/configuration.md`): `reloadCertificates`/`ReloadPlan.RefreshCerts` are now no-ops. Static `cert`/`key` rotation requires a process restart, matching the existing lifecycle registry classification (R7-07).
- **Compression `*bool` tri-state semantics** (`internal/config/schema.go`, `internal/config/parser.go`): `CompressionConfig.Enabled` is now `*bool` with three distinct states — explicit true, explicit false, and omitted/nil (auto-detect). Auto-detect enables compression when any non-zero setting is present, including `precompressed = true` (RA-04). The previously unreachable auto-enable branch is replaced with correct logic.
- **`LastReload` wired before `admin.New`** (`internal/app/serve.go`): `server.New` and `deps.LastReload` are now constructed before `admin.New`. The admin server's apply handlers now see the previous reload snapshot in `previous_reload`.
- **`RateLimitConfig.Enabled` TOML tag typo** (`internal/config/schema.go`): corrected `tomm:"enabled"` → `toml:"enabled"`.
- **Plugin upload default comment** (`internal/config/schema.go`): comment corrected to state default is disabled (secure by default), matching parser behavior.
- **GitHub Actions pinned to immutable SHAs** (`.github/workflows/`): all external actions now use full commit SHAs with version comments.
- **Architecture doc** (`docs/architecture.md`): updated to accurately describe `internal/app.Serve` as the composition root; stale `buildHandlers` reference removed.

### Security

- **The admin listener refuses cleartext on a non-loopback address (ADR 0019 §28.1, #150):** a request received on an admin listener that is neither TLS-terminated nor bound to loopback is now rejected with `403 insecure_transport`, **before authentication and before any side effect**, on every route that consumes an admin credential. `AdminConfig` has no TLS field, loopback is the documented assumption, and the listener nevertheless accepted a bearer token in the clear from anywhere — a token that grants full read and write access. An earlier design gated only mutating requests and exempted reads and the existing routes; that was not merely incomplete, it was ineffective, because the legacy single-token identity authenticates as a wildcard principal holding both read and write, so a token disclosed by a permitted plaintext *read* could simply be replayed against an exempt mutation. The gate therefore covers reads as well as writes and every `/api/…` route, and the refusal carries only `"required": "tls_or_loopback"` — it is returned before authentication, so the listen address, being a configuration value, is deliberately absent. There is **no override and no configuration key**: a server-side bypass would be the same hole as an `--insecure` client flag. `/healthz` and `/readyz` are the only exempt routes, because they are genuinely credential-free, and the exemption matches the exact path so `/healthz/../api/config` does not inherit it.
  - **Required migration — this is a breaking change.** A deployment that binds the admin listener to a non-loopback address (`0.0.0.0`, a LAN address, a container-network address) and speaks plaintext HTTP to it **stops working at upgrade**. A loopback-bound listener — the default, `127.0.0.1:9090` — is unaffected. **The largest single consequence is `/metrics`**, which requires `metrics:read` and is therefore inside the gate: **every Prometheus deployment scraping Jul.IA over plaintext on a non-loopback address stops working.** Do one of: (1) terminate the listener with [`[admin.tls]`](docs/configuration.md#admintls) (#336) — the admin listener presents a certificate itself, no external component is required, and the gate is satisfied on any address; (2) terminate TLS in front of the admin listener — a reverse proxy, a systemd-activated socket or a loopback-bound sidecar; or (3) bind the admin listener to loopback and reach it through an SSH tunnel, scraping `/metrics` over loopback or through the same terminator. This ships **inside the v1 line as a security correctness fix** rather than as a MAJOR bump, under the same rule as the response-cache changes and the configuration-authority default, and is named here rather than hidden. See [compatibility.md](docs/compatibility.md#admin-transport-security-adr-0019-281), [observability.md](docs/observability.md#scraping-metrics) and [admin-api.md](docs/admin-api.md#transport-tls-or-loopback-on-every-authenticated-route).
  - **What the server promises, and what it cannot.** It refuses to authenticate or act on an unsafe channel. It does *not* promise that a credential already present in the request never crossed the network: by the time any handler runs, the `Authorization` header has already traversed it, and server-side ordering cannot unsend it. That half of the control belongs on the client, where a Jul CLI refuses a non-loopback `http://` endpoint before it loads or transmits a token at all.
- **Service discovery authenticates the registry it trusts (#136):** discovery providers pass Boundary C, which authorises the *destination*, and nothing authenticated the *peer* — yet the safety of backend selection rests on them, because a poisoned answer is only harmless if the address it supplies came from the intended authority. Consul was reachable over plaintext HTTP only, so its ACL token crossed the network in the clear and was replayable by anything on the path; a new `[upstreams.discovery.consul.tls]` block resolves the same `backend_tls` policy type, so a control-plane peer is authenticated by the same proof as a data-plane one and `jul lint` warns when a token still rides plaintext. The Kubernetes `insecure_skip_tls_verify` escape hatch had none of the treatment its `backend_tls` equivalent gets; both now produce a `SeverityError` lint finding (so `jul lint` exits 1 without `-strict`), one startup warning per affected upstream, and a bounded `discovery_insecure` count in the Console security projection that carries no provider or upstream name.
- **An inbound L4 PROXY header now requires a declared trusted proxy (#136):** `[[stream]]` parsed a PROXY v1/v2 header from *any* peer whenever `proxy_protocol` was `in` or `both`, took the advertised address as the client, and re-emitted it to the backend with `out`. A PROXY header is an assertion, not a kernel fact, so anyone able to reach the listener could choose the source address the backend saw — and L4 backends are exactly the ones that authorise by source address (`pg_hba.conf`, Redis, MySQL host grants). The new `trusted_proxies` field is **required** whenever a header is ingested and rejected when none is, using the same parser and canonical-prefix rule as `[servers.client_address]`. A connection from outside the set is **refused** rather than degraded to its own socket address: an `in` listener declares that all traffic arrives via the proxy, so degrading would let a direct client bypass the requirement by sending no header at all. This is the one place the L4 boundary deliberately differs from the HTTP one, which falls back to the peer because an HTTP listener legitimately serves proxied and direct traffic side by side. Existing configurations are unaffected unless they ingest a header — `out`-only emission needs no trust set.
- **A degraded client identity no longer satisfies a CIDR rule (#136):** when a *trusted* proxy asserts a chain Jul cannot use — malformed, oversized past 8 KiB, or longer than `max_hops` — derivation falls back to the direct peer. That fallback is right for serving and logging, but the peer is the proxy, and CIDR authentication was judging it as if it were a client. Because the trusted-proxy range and an internal allow list are usually the same network, an attacker behind the proxy could pad `X-Forwarded-For` past a bound and be admitted to a range their real address is not in; the mirror case let them evade a deny rule aimed at their own address. Both are decided purely by attacker-supplied header bytes. `Identity.Attributed()` now distinguishes an address that names a client from one that names an unresolved hop, and the CIDR gate fails closed on the latter instead of evaluating either list against a proxy address. An untrusted peer stays attributed — it asserted a header Jul ignored, and it really is the client — so direct traffic is unaffected. Proven by `TestCIDRAuthUsesCanonicalClient`, whose new cases return `200` before the fix and `403` after.
- **Remote peers can no longer set the log volume of an L4 listener (#136):** three `[[stream]]` diagnostics fired once per connection on conditions the connecting peer chooses — a refused PROXY-protocol connection, a rejected PROXY header, and a connection whose SNI matches no route on a listener with no `*` fallback. None requires authentication to provoke, so opening connections in a loop turned a listener into a log amplifier against the operator's own disk and ingestion pipeline. Each is now a 10-second heartbeat via the new `internal/logthrottle`, which the HTTP boundary already used for malformed forwarding headers; the two conditions hold **separate** limiters so a peer provoking one cannot mask the other, and the limiters live on the listener rather than the route so a reload cannot reset them. Proven by `TestRouteMissLogIsThrottled`, where 50 unmatched connections emit 50 lines before the fix and 1 after. Backend dial failures are deliberately **not** throttled here: they report backend state rather than peer input, and suppressing them without a counter to replace them would trade this amplification for a blind spot during an outage. That needs a metric first and is tracked separately.
 `forwarded_headers` defaulted to `["forwarded", "x-forwarded-for"]` and derivation selects the first header *present* on the request, so RFC 7239 `Forwarded` outranked `X-Forwarded-For`. Trusting a proxy means trusting what it *writes*, but nearly every deployed proxy — nginx, HAProxy, Cloudflare, CloudFront, ALB, ingress-nginx — writes `X-Forwarded-For` and passes `Forwarded` through untouched. A client behind such a proxy could therefore send its own `Forwarded: for=…` and choose the canonical client address, defeating the boundary for CIDR authentication, IP rate limiting, WAF source matching, access logs, the FastCGI environment and the chain emitted upstream. Three changes close it: the default is now `["x-forwarded-for"]` alone; `forwarded_headers` is a **required** field once `trusted_proxies` is non-empty, so the headers a proxy authors are stated rather than inherited (`[]` remains available to keep peer-only identity); and `jul lint` warns when `forwarded` is enabled behind a trusted proxy. Derivation itself is unchanged — the boundary was never in the algorithm, it was in the default.
- **Go toolchain 1.26.5 → 1.26.6 (stdlib advisories):** bumped in the main module,
  example plugin module, and container build image to clear seven standard-library
  advisories `govulncheck` reports as *called* from Jul's own code — GO-2026-6218
  (`net/url` quadratic `resolvePath`), GO-2026-6091 (`html/template` JavaScript
  regexp context tracking), GO-2026-6090 (`crypto/tls` post-handshake message
  limit), GO-2026-6089 (`net/http` `ReadHeaderTimeout` on the unencrypted HTTP/2
  check), GO-2026-6088 (`encoding/xml` decode recursion guard), GO-2026-5972
  (`encoding/asn1` maximum recursion depth) and GO-2026-5026 (`x/net/idna`
  ASCII-only Punycode labels, reached through `net/http`). All seven are
  `Fixed in: go1.26.6`, so no source change is required. `govulncheck` under the
  full tag set now reports **0 called** vulnerabilities.
- **WAF matched-request log privacy (#127):** Coraza v3.7.0 exposes the full unparsed request URI and macro-expanded match message to callbacks. Jul.IA now logs only bounded rule metadata and a shared sanitized/redacted path, records whether query data was omitted, and never copies raw query values or macro-expanded matched data into ordinary WAF warnings or metric labels.
- **HTTP/3 mTLS parity:** QUIC listeners now clone the complete prepared sibling TCP TLS policy, preserving client-auth mode, CA verification, SAN/CRL checks, result hooks and verified client identity.
- **Strict configuration decoding:** genuinely unknown TOML fields now fail immediately across the canonical parser; the documented singular `server_name` compatibility alias is canonicalized and conflicts with `server_names` are rejected.
- **CodeQL reflected-output hardening:** FastCGI authorizer error strings are HTML-escaped and the deliberate upstream-response forwarding boundary is documented.
- **Dependency advisory remediation (2026-07-31):** bumped `klauspost/compress`
  1.18.6 → 1.18.7 (GO-2026-5841) and forced patched transitive frontend deps via
  pnpm overrides — `brace-expansion` → 5.0.9 (ReDoS) and `postcss` → ≥8.5.18
  (GHSA-r28c-9q8g-f849, build-time only). Two advisories are **accepted with
  rationale**, not fixable today: `golang.org/x/crypto` GO-2026-5932 (no patched
  release published; `govulncheck` confirms it is **not called**) and
  `react-router` GHSA-qwww-vcr4-c8h2 (CSRF in **RSC/server mode**, which this
  client-only SPA does not use; no compatible `react-router-dom` 8.x release
  exists). `govulncheck` reports **0 called** vulnerabilities.
- Bumped the Go toolchain from 1.26.4 to 1.26.5 in the main module, example plugin module, and container build image to clear the newly disclosed stdlib CVEs in `crypto/tls` and `os`.
- **Console Overview panel — interactive charts, metric context, and actionable capabilities** (`internal/admin/ui/`): the Overview screen is now a genuine monitoring surface and entry point to configuration rather than a static snapshot.
  **Charts**: clicking any 2-minute trend sparkline opens a `ChartDetailPanel` (replacing the bare min/avg/max modal) with a one-sentence metric description, labelled X/Y axes with units, the exact start–end wall-clock timestamp of the window, an interactive chart with hover and keyboard (← →) readout showing the precise timestamp and formatted value at each data point, warn/critical threshold lines, and a Summary section reporting current value and change versus the start of the window, trend direction (rising/falling/stable), volatility (low/medium/high), spike/drop counts, statistical distribution (min/avg/median/p95/max), and a health status derived from the same thresholds used by the health band. When fewer than ten samples are available, trend and volatility claims are suppressed rather than computed from noise. An **Export CSV** action copies `timestamp_ms,timestamp_local,value` rows to the clipboard. All six charts share one reusable `ChartDetailPanel` component and a single metric metadata record (`src/lib/metricMeta.ts`) — name, description, unit, axis labels, value formatter, thresholds, and optional configure destination — so per-metric strings are defined once and never scattered across component files.
  **Capabilities & Configuration**: every row in the capabilities grid that has a known configuration destination now renders a visible action button ("Configure Cache →", "Configure WAF →", "Manage Apps →", etc.) that navigates directly to the relevant panel. Rows with no known destination remain informational and render no interactive affordance. The route map (`src/lib/featureRoutes.ts`) uses the exact group and feature-name strings returned by the Go backend (`api_status.go`), with name-level lookup taking priority over group-level so that TLS-related features in the Security group correctly navigate to `/tls` rather than `/security`.
  **Accessibility**: all interactive elements — HealthChips, sparkline cards, and Capabilities row actions — are keyboard-reachable (`tabIndex`, `onKeyDown` Enter/Space); the chart SVG carries `role="img"` and `aria-label`; an `aria-live` region announces hovered data-point values to screen readers; `StatusBadge` uses a coloured dot plus the word "active"/"inactive" so status is not conveyed by colour alone; the Modal inner content scrolls independently of its header and footer. Covered by 29 new unit tests in `src/test/computeMetricSummary.test.ts` (stable, rising, falling, spike/drop detection, health status for standard and inverted-scale metrics, all-identical values, NaN filtering, and the insufficient-data guard).

## [1.32.0] – 2026-07-09

### Fixed
- **Restored two CI gates to green** (repo hygiene): documented the top-level **`[egress]`** allow-list block in [configuration.md](docs/configuration.md#egress) — its `enabled`/`allow` keys and entry formats (CIDR, bare IP, exact hostname, leading-dot suffix) — which the `docs-check` schema-drift gate requires for every `toml`-tagged field on the root `Config` struct (the block was added in #33 but never mirrored into the config reference). Also cleared the pre-existing **console-frontend `lint`** failures (25 errors across `app/Layout.tsx`, `features/overview/OverviewPanel.tsx`, and `features/tls/TLSPanel.tsx`): wrapped numeric template-literal interpolations in `String(...)` (`restrict-template-expressions`), routed promise-returning `navigate(...)` handlers through `void` (`no-misused-promises`), and braced void-returning arrow shorthands (`no-confusing-void-expression`). Behaviour-preserving; embedded console dist rebuilt.

### Documentation
- **Operator troubleshooting hardening + top-level messaging alignment** (AUX-04, #45): expanded [troubleshooting.md](docs/troubleshooting.md) with concrete resolution flows for the operational gaps beyond first-run — **reloads** (startup-bound settings that keep the running value and need a restart), an apply rejected with **`restart_required`** (nothing is saved), the Console **"Applied with a degraded subsystem"** async-reload outcome (#47), **service discovery** (empty pool / `502`, stale backends, Consul/Kubernetes auth + RBAC and `[egress]` interplay, the `jul_upstream_backends` / `jul_discovery_errors_total` / `jul_upstream_healthy` signals, the #24 runbook + #46 CI lane), and **soak interpretation** (reading `errors=` / goroutine / heap-growth signals, the zstd pre-allocation "not a leak" caveat, and the Windows proxy-soak port-exhaustion limit). Aligned the README **feature-maturity** table with the canonical [status.md](docs/status.md) / [ga-push.md](docs/ga-push.md): all shipped features — including service discovery, secrets references, WASM plugins, and the L4 stream proxy — are now **GA** (soak gate closed per [ADR 0005](docs/adr/0005-soak-post-ga-gate.md)), with the "GA — soak pending" tier empty. Added cross-links to the troubleshooting paths from the README CLI section, [reload-semantics.md](docs/reload-semantics.md), [service-discovery.md](docs/service-discovery.md), and [soak-procedures.md](docs/soak-procedures.md). Validated by `docs-check` (883 passed, 0 failed) (SEQ-15 / AUX-04, #45).

### Added
- **`jul version` subcommand + shell completion** (AUX-07, #51): first-class CLI ergonomics for operators and automation. `jul version` prints the version and build metadata — human-readable by default and `--json` for scripts/CI with a stable key set (`product`, `version`, `commit`, `build_date`, `dirty`, `go_version`, `os`, `arch`). The version string is the ldflags-stamped release version; the commit, build date, and dirty flag are read from the Go build info the toolchain embeds automatically (`vcs.*` settings), so they populate for any `go build` from the repository — no extra ldflags — and degrade to `unknown` when VCS metadata is absent. `jul completion <bash|zsh|fish|powershell>` (with a `pwsh` alias) emits a shell completion script covering the subcommand verbs and the `completion`/`version` arguments; source it per session or install it into the shell's completion directory. Both verbs are wired into the subcommand dispatcher and `jul --help`; the legacy `jul --version` output is unchanged. Covered by `cmd/jul/version_test.go` (human + JSON contract, all four shells, usage-error paths, dispatch routing) which runs in the default CI test lane. Documented in the README command-line usage and [getting-started.md](docs/getting-started.md#cli-help-version-and-shell-completion) (SEQ-17 / AUX-07, #51).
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
