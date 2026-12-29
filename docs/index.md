# Jul.IA documentation

Welcome to the Jul.IA documentation. Jul.IA is a standalone edge and protocol
gateway written in Go, configured through TOML, and shipped as a static binary.

## Start with product truth

Download the [latest published stable packages](https://github.com/victornife/jul/releases/latest).
This index describes the source branch you are reading. For a downloaded
binary, run `jul version --json` and `jul capabilities --json`, then use the
documentation at the package's tag. Stable
[v2.5.0](https://github.com/victornife/jul/releases/tag/v2.5.0) includes opt-in
named pacing pools and browser-agent traffic policies. Its [release verification
evidence](release.md#v250-release-verification) records the source commit and
checks for all twelve packages.

The capability table distinguishes published delivery from merged, unreleased
work; Beta and Alpha capabilities stay at their recorded maturity until their
own GA evidence exists. Package verification does not satisfy feature-specific
soak or production qualification criteria.

Source-bound runtime and downloaded-package verification are in
[soak evidence](soak-evidence.md) and [release verification](release.md).
The published archives are immutable. Release evidence is specific to
the recorded source and leaves the partial-audit ledger open.

- **[Feature status and evidence](status.md)** — maintained human view of maturity
  and delivery, checked against
  [`feature-status.yaml`](feature-status.yaml).
- **[Programme tracker #62](https://github.com/victornife/jul/issues/62)** —
  current issue-level execution state.
- **[Roadmap](roadmap/README.md)** — durable portfolio order, deliberately not a
  second issue tracker.
- **[Audit register](audit-register.md)** — current disposition of dated audits
  and historical evidence.
- **[Known limitations](known-limitations.md)** — active defects, deliberate
  limits, merged/unreleased constraints and restart-bound/deferred behavior.

## New to Jul.IA?

- **[Our vision and mission](vision/README.md)** — the problem we address,
  our principles, the gateway available today and the sharing experience we
  are building toward.
- **[Brief vision](vision/brief.md)** — the compact introduction.
- **[Examples](examples/README.md)** — illustrated ideas for families, homelabs,
  small teams and communities, with clear application and gateway responsibilities.
- **[Practical guide](practical-guide.md)** — what you can use, what you
  need to bring, alternatives, connectivity choices and first steps.
- **[README](../README.md)** — product scope, installation and capability
  overview.
- **[Getting started](getting-started.md)** — zero-config, static, proxy and TLS
  examples.
- **[Local CLI reference](cli.md)** — local commands, flags, defaults, exit codes
  and troubleshooting.
- **[Ask Jul first-time guide](ask-jul.md)** — optional, opt-in documentation
  help in `jul ask` and the Console: build, first conversation, follow-ups,
  provider setup, reading results and troubleshooting.
- **[Ask Jul feature coverage](ask-jul-coverage.md)** — which feature families
  Ask Jul explains, diagnoses, proposes or verifies, on which builds and
  surfaces, and the native alternative where it stops.
- **[Configuration concepts](configuration.md)** — human-authored structure,
  examples, trade-offs and workflows.
- **[Generated configuration reference](generated/config-reference.md)** —
  exhaustive field-level types, defaults, lifecycle, capabilities and values.
- **[JSON Schema](generated/config.schema.json)** and
  **[machine metadata](generated/config-metadata.json)** — generated machine
  contracts; runtime validation remains authoritative.
- **[Troubleshooting](troubleshooting.md)** — common first-run and operational
  problems.
- **[Concepts appendix](vision/appendix.md)** — HTTP, proxy, TLS, caching and
  observability foundations.

## Operating and evaluating

- **[First-proxy baseline and Ask Jul design (#787)](reviews/2026-12-10-787-first-proxy-baseline.md)** —
  replayable loopback route-mismatch fixture, predeclared operator protocol and
  optional Release 1 design and candidate CLI/Console implementation tracked by
  #790/#791; it is not release- or operator-qualified.
  The [qualification runbook](specs/ask-jul-qualification.md) and
  [operator trial kit](specs/ask-jul-trial-kit.md) cover the opt-in build.
  The [Release 1 ledger (#797)](reviews/2026-12-13-797-release1-ledger.md)
  separates release gates from merged source evidence. The
  [read-only diagnosis pilot (#792)](specs/ask-jul-diagnose.md) shipped;
  see the [coverage matrix](ask-jul-coverage.md) for later bounded scenarios.
- **[Deployment](deployment.md)** — systemd, Windows service, Docker and log
  rotation.
- **[Standalone restricted & public sharing runbook (Fixture F1, #581)](sharing/f1-standalone-runbook.md)**
  and **[F1 qualifying evidence report](sharing/f1-standalone-evidence.md)** —
  reproducible single-instance public portal and restricted dashboard setup,
  `managed` and `file_owned` authority workflows, `#642` complete withdrawal,
  `mTLS` variants, and `W0`–`W4` resource measurements.
- **[Reload, staging, authority and rollback](reload-semantics.md)** —
  transactional reload, planned restart, managed/file-owned authority and
  generation lifetimes.
- **[Runtime resource ownership](resource-ownership.md)** — who owns every
  runtime resource and how it is prepared, published, aborted, retired,
  drained and closed across generations.
- **[Hot-reload strategy and selection criteria](hot-reload-strategy.md)** —
  rationale and closure record for selected live-transition investment; it
  never overrides the generated field-level lifecycle truth of the current
  binary.
- **[Generated lifecycle reference](generated/config-lifecycle.md)** and
  **[machine lifecycle metadata](generated/config-lifecycle.json)** — exhaustive
  field-level lifecycle truth from the Go registry.
- **[Observability](observability.md)** — logs, metrics, tracing, probes and
  runtime surfaces.
- **[Diagnostics and support bundles](diagnostics.md)** — deterministic local checks, bounded archives, privacy limits, and review-before-sharing guidance.
- **[NGINX migration corpus](nginx-migration-corpus.md)** — bounded importer evidence, exact fixture inventory, selected-dimension E2E, and explicit residuals.
- **[Prometheus contract](metrics-contract.json)** — metric names, types, labels
  and release state.
- **[Security model](../SECURITY.md)** and **[security posture](security-posture.md)**
  — threat boundaries and production hardening.
- **[Supported external admin API](admin-api.md)** and
  **[generated OpenAPI contract](generated/openapi.json)** — which admin routes
  are supported, the error envelope, and the loopback-or-TLS requirement.
- **[Compatibility policy](compatibility.md)** — SemVer, deprecation and stable
  contract boundaries.
- **[Release process](release.md)** and **[soak evidence](soak-evidence.md)**.

## Feature guides

| Capability | Canonical guide | Status |
| --- | --- | --- |
| TLS + automatic HTTPS (ACME) | [tls-acme.md](tls-acme.md) | `GA` / `soaked` |
| ACME DNS-01 with RFC 2136 | [tls-acme.md](tls-acme.md#dns-01-with-rfc-2136-and-tsig) | `Beta` / `released` |
| Compression (gzip / Brotli / Zstd) | [compression.md](compression.md) | `GA` / `soaked` |
| Rate + connection limiting | [ratelimit.md](ratelimit.md) | `GA` / `soaked` |
| Authentication (CIDR / Basic / JWT / forward-auth) | [auth.md](auth.md) | `GA` / `soaked` |
| Active health checks (HTTP / TCP probes) | [health.md](health.md) | `GA` / `soaked` |
| External admin Console OIDC | [admin-oidc.md](admin-oidc.md) | `Beta` / `released` |
| Console (operations cockpit) | [console.md](console.md) | `GA` / `soaked` |
| Zero-config + jul lint | [zeroconf.md](zeroconf.md) | `GA` / `soaked` |
| NGINX config importer | [nginx-importer.md](nginx-importer.md) | `GA` / `soaked` |
| OTel tracing + access-log sinks | [otel.md](otel.md) | `GA` / `soaked` |
| HTTP/3 over QUIC | [http3.md](http3.md) | `GA` / `soaked` |
| gRPC ↔ JSON transcoding | [grpc-transcoding.md](grpc-transcoding.md) | `GA` / `soaked` |
| WASM plugin system | [plugins.md](plugins.md) | `GA` / `soaked` |
| WASM plugin response phase (jul-abi/v2) | [abi.md](abi.md) | `Beta` / `released` |
| Deterministic consistent-hash affinity | [upstreams.md](upstreams.md#consistent-hash-affinity) | `Beta` / `released` |
| L4 stream proxy | [stream.md](stream.md) | `GA` / `soaked` |
| Offered-ALPN TCP passthrough routing | [stream-alpn.md](stream-alpn.md) | `Alpha` / `released` |
| Native gRPC passthrough + h2c | [grpc-proxy.md](grpc-proxy.md) | `GA` / `soaked` |
| Service discovery / dynamic upstreams | [service-discovery.md](service-discovery.md) | `GA` / `soaked` |
| Web application firewall (WAF) | [waf.md](waf.md) | `GA` / `soaked` |
| WAF policy evaluation, tuning, and outcome investigation | [waf.md](waf.md) | `Beta` / `released` |
| Security posture review, isolation evidence, and security alerting | [security-posture.md](security-posture.md) | `Beta` / `released` |
| Optional operational notifications (Prometheus + Alertmanager) | [alerting recipe](../examples/alerting/security/README.md) | `optional` / `released` |
| mTLS client auth | [mtls.md](mtls.md) | `GA` / `soaked` |
| Client-certificate policy and CRL hot reload | [mtls.md](mtls.md) | `Beta` / `released` |
| Secrets references + log redaction | [secrets.md](secrets.md) | `GA` / `soaked` |
| Response cache (memory + disk) | [cache.md](cache.md) | `GA` / `soaked` |
| Large-object fill lock, disk streaming, and Option A range caching | [cache.md](cache.md) | `Beta` / `released` |
| Scoped URL, prefix, pattern, tag, and hostname cache invalidation | [cache.md](cache.md#scoped-cache-invalidation-and-origin-grouping-tags) | `Beta` / `released` |
| Bounded cache inspection and observed decisions | [cache.md](cache.md#bounded-cache-inspection) | `Beta` / `released` |
| Route-scoped cache policy and conservative reuse guards | [cache.md](cache.md) | `Beta` / `released` |
| Cache purge recovery and route/backend cutover | [cache.md](cache.md) | `Beta` / `released` |
| Core HTTP (static / proxy / FastCGI / vhosts / routing) | [core-http.md](core-http.md) | `GA` / `soaked` |
| Downstream write-inactivity timeout | [core-http.md](core-http.md#downstream-write-inactivity) | `Beta` / `released` |
| Per-route HTTP metrics and bounded hosts | [observability.md](observability.md#per-route-http-metrics) | `Beta` / `released` |
| Configuration reload transaction | [reload-semantics.md](reload-semantics.md) | `GA` / `soaked` |
| Trusted client address (client_address) | [configuration.md](configuration.md) | `GA` / `soaked` |
| Backend TLS trust (backend_tls) | [upstreams.md](upstreams.md) | `GA` / `soaked` |
| Auxiliary egress allow-list | [egress.md](egress.md) | `GA` / `soaked` |
| Request predicates, response headers, and CORS | [core-http.md](core-http.md) | `GA` / `soaked` |
| Upstream resilience (admission, retry, circuit) | [upstreams.md](upstreams.md) | `GA` / `soaked` |
| Explicit-loopback keyless zero-config startup | [effective-versions.md](effective-versions.md) | `Beta` / `released` |
| Application-outcome classification for retries and circuits | [upstreams.md](upstreams.md) | `Beta` / `released` |
| Composable application quotas and protected classes | [ratelimit.md](ratelimit.md) | `Beta` / `released` |
| Early traffic admission and operation capacity limits | [ratelimit.md](ratelimit.md) | `Beta` / `released` |
| WebSocket Extended CONNECT on HTTP/2 and HTTP/3 frontends | [core-http.md](core-http.md) | `Beta` / `released` |
| Native HTTP/3 WebSocket upstreams | [upstreams.md](upstreams.md) | `Beta` / `released` |
| Native browser-agent traffic policies | [agent-traffic.md](agent-traffic.md) | `Beta` / `released` |
| Named HTTP pacing pools | [download-pacing.md](download-pacing.md) | `Beta` / `released` |
| HTTP GET download pacing | [download-pacing.md](download-pacing.md) | `Beta` / `released` |
| HTTP POST response pacing | [download-pacing.md](download-pacing.md) | `Beta` / `released` |
| Flat HTTP upload pacing | [upload-pacing.md](upload-pacing.md) | `Beta` / `released` |
| Configuration authority and managed drift | [reload-semantics.md](reload-semantics.md) | `Beta` / `released` |
| Generated configuration contracts and route identity | [generated/config-reference.md](generated/config-reference.md) | `Beta` / `released` |
| NGINX migration assessment, provenance, and includes | [nginx-assessment.md](nginx-assessment.md) | `Beta` / `released` |
| Local diagnostics and support bundles | [diagnostics.md](diagnostics.md) | `Beta` / `released` |
| Admin listener TLS and client authentication | [deployment.md](deployment.md) | `Beta` / `released` |
| Versioned external admin API | [admin-api.md](admin-api.md) | `Beta` / `released` |
| Remote automation CLI | [remote-cli.md](remote-cli.md) | `Beta` / `released` |
| Selected runtime policy hot reload | [hot-reload-strategy.md](hot-reload-strategy.md) | `Beta` / `released` |
| HTTP proxy over Unix-domain upstreams | [unix-http-upstreams.md](unix-http-upstreams.md) | `Beta` / `released` |
| Standard gRPC Health Checking Protocol active probes | [health.md](health.md) | `Beta` / `released` |
| Runtime resources, capacity headroom, and HTTP bandwidth | [observability.md](observability.md) | `Beta` / `released` |
| Serving WAF policy and provenance visibility | [waf.md](waf.md) | `Beta` / `released` |
| Resource-pressure diagnostics guidance in Console | [diagnostics.md](diagnostics.md) | `Beta` / `released` |
| Deployment packaging (systemd, Windows service, Docker, healthcheck) | [deployment.md](deployment.md) | `Beta` / `released` |

Some capabilities share a canonical guide because they compose one subsystem.
The status manifest still gives each additive capability its own maturity and
delivery row where inheriting an older GA label would be misleading.

## Migration and automation

- **[NGINX importer](nginx-importer.md)** — translation boundary and supported
  constructs.
- **[NGINX migration assessment](nginx-assessment.md)** — schema-v2 findings,
  provenance, guidance and bounded include traversal.
- **[Configuration authority](reload-semantics.md#configuration-authority-managed-vs-file_owned)**
  — one writer at a time.
- **[Generated external API contract](generated/openapi.json)** — the committed
  machine authority for the supported versioned `/api/v1` surface. Unversioned
  Console `/api/*` routes remain internal unless an operation is explicitly
  published in that external contract.
- **[Remote automation CLI](remote-cli.md)** — thin client over that supported
  external surface; shipped command/help and capability output own its command
  and exit-code contract.

## Architecture and contribution

- **[Project layout and architecture](architecture.md)**.
- **[ADRs](adr/README.md)** — durable design decisions.
- **[Core Gateway Completeness](specs/core-gateway-completeness.md)** — approved
  standalone-product boundary.
- **[Operating model](operating-model.md)** — portfolio, evidence, WIP and
  experiment rules.
- **[Engineering specs](specs/)** and
  **[engineering context](vision/engineering-context.md)** — retained
  architectural commitments and the earlier engineering vision.
- **[Contributing](../CONTRIBUTING.md)** and **[changelog](../CHANGELOG.md)**.

## Build tags

| Tag | Capability |
| --- | --- |
| `acme` | Automatic HTTPS |
| `brotli` / `zstd` | Optional compression encoders |
| `console` | Embedded operations Console |
| `consul` / `kubernetes` | Optional discovery providers |
| `grpc` | Native gRPC and transcoding |
| `http3` | HTTP/3 over QUIC |
| `importer` | NGINX migration tooling |
| `otel` | OpenTelemetry tracing |
| `stream` | L4 TCP/UDP proxy |
| `waf` | Coraza WAF |
| `wasmplugins` | WASM runtime |

The default binary is lean. The full release profile uses the tag list
in the [release matrix](release.md#variants). Use a source build to add
[Ask Jul](ask-jul.md) (`askjul`) or [Jul MCP](mcp.md) (`mcp`). For Ask Jul in
the Console, select `console` as well.

## Documentation contract

Runtime behavior and generated contracts outrank prose. `feature-status.yaml`
owns maturity/delivery, #62 owns volatile execution, the roadmap owns durable
sequence, feature guides own operation and limitations, and the audit register
owns current audit disposition. Historical audits retain their original claims
and dates.

Open an issue or pull request when those sources disagree; do not create another
parallel status registry.
