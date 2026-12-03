# Jul.IA

<p align="center">
  <img src="docs/assets/logo.png" alt="Jul.IA — Build Anything. Share It on Your Terms." width="320" />
</p>

[![Status](https://img.shields.io/badge/status-active-brightgreen.svg)](https://github.com/victornife/jul)
[![Tests & CI](https://github.com/victornife/jul/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/victornife/jul/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/go-1.27-blue.svg)](https://github.com/victornife/jul/blob/main/go.mod)
[![License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![CodeQL](https://github.com/victornife/jul/actions/workflows/github-code-scanning/codeql/badge.svg?branch=main)](https://github.com/victornife/jul/actions/workflows/github-code-scanning/codeql)
[![Codecov](https://codecov.io/gh/victornife/jul/graph/badge.svg?branch=main)](https://codecov.io/gh/victornife/jul)

- **Binary / module / service name:** `jul`
- **Product name:** `Jul.IA`
- **Language:** Go 1.27
- **License:** AGPL-3.0

Jul.IA brings routing, protection, traffic controls and an embedded operations
Console together in a portable Go binary. It serves websites and manages
requests to applications you already run, on infrastructure you choose.

**[Our vision](docs/vision/README.md)** ·
**[Examples](docs/examples/README.md)** ·
**[Practical guide](docs/practical-guide.md)**

New to HTTP, proxies, TLS, caching, or observability? The
[concepts appendix](docs/vision/appendix.md) explains how a request travels
through modern edge infrastructure.

> Maintainer governance is in [GOVERNANCE.md](GOVERNANCE.md). Current delivery
> and maturity are tracked separately in the [human-readable status matrix](docs/status.md)
> and [machine-readable feature status](docs/feature-status.yaml).

## See Jul.IA running

[![Jul.IA walkthrough: NGINX import, verified HTTPS, live Console activity, and a WAF block](docs/assets/jul-demo-preview.png)](docs/assets/jul-demo.webm)

**[Watch the demo](docs/assets/jul-demo.webm)** ·
**[Run the demo](examples/first-run-demo/README.md)** ·
**[Quick start](#quick-start)** ·
**[Read the walkthrough](examples/first-run-demo/README.md#observe-the-live-result)**

The recording follows an NGINX import into a validated configuration, verifies
HTTPS with the demo certificate, shows live Console activity, then blocks a
request with the WAF. The linked text walkthrough explains setup, safety checks,
and how to repeat the demo.

## Quick start

Create a static page, start Jul on an explicit loopback address, and open it in
your browser. The commands below work in Bash and PowerShell.

> **Published v2.3.1 binary:** initialize its protected key once before its
> first serving command with `./jul version-key init` (PowerShell:
> `.\jul.exe version-key init`). Current source can run these explicit numeric
> loopback examples without initialization only when the platform-default key
> is verified absent; this process-only identity applies to synthesized
> `jul run --serve` and `jul run --proxy`, not configured serving. The default
> `:8080`, hostnames, wildcard and non-loopback listeners still require a
> protected key. For established deployments, restore or select the original
> protected key rather than initializing a replacement. See
> [key provisioning and recovery](docs/effective-versions.md).

**Create `public/index.html`:**

```bash
mkdir -p public
printf '<h1>Hello from Jul.IA</h1>\n' > public/index.html
```

```powershell
New-Item -ItemType Directory -Force public | Out-Null
Set-Content public/index.html '<h1>Hello from Jul.IA</h1>'
```

**Build and run from a source checkout:**

```bash
go build -o jul ./cmd/jul
./jul run --serve ./public --listen 127.0.0.1:8080
```

```powershell
go build -o jul.exe ./cmd/jul
.\jul.exe run --serve .\public --listen 127.0.0.1:8080
```

**Run a downloaded binary:** extract the release archive, create `public` as
above in the extracted directory, then run:

```bash
./jul run --serve ./public --listen 127.0.0.1:8080
```

```powershell
.\jul.exe run --serve .\public --listen 127.0.0.1:8080
```

Open <http://127.0.0.1:8080/>. See [Getting started](docs/getting-started.md)
for a tested proxy walkthrough and your [first TOML configuration](docs/getting-started.md#your-first-config-file).

## Who is Jul.IA for?

Jul.IA is for individuals, homelab operators, communities and teams that want
gateway capabilities on infrastructure they choose. It can suit a single
machine that hosts websites and applications and needs routing, access policy,
traffic controls, protocol gateways and operational visibility together.

Jul.IA runs as a **single-node** gateway; it does not provide fleet management
or tenant isolation. It is not a Kubernetes Ingress/Gateway API controller, a
full service mesh or an xDS-compatible Envoy replacement. For trade-offs and
ways it can complement other tools, see the
[practical guide](docs/practical-guide.md#how-we-compare-and-combine-with-other-tools).

## Capabilities

- **Routing and protocols:** static hosting, reverse proxy, FastCGI/uWSGI and
  HTTP/1.1 WebSocket passthrough are core ([Core HTTP](docs/core-http.md));
  HTTP/3, gRPC, WebSocket over HTTP/2 or HTTP/3, and L4 TCP/UDP depend on the
  [build profile](docs/status.md).
- **Security:** authentication, client identity, backend TLS and egress
  controls; the [WAF](docs/waf.md) requires the `waf` build tag.
- **Caching and performance:** [shared response caching](docs/cache.md),
  compression and bounded [download](docs/download-pacing.md) and
  [upload pacing](docs/upload-pacing.md). These opt-in pacing controls are
  Beta and process-local; they do not guarantee a physical wire-rate ceiling
  or provide hierarchical sub-pools.
- **Traffic controls:** [rate limits](docs/ratelimit.md), backend health and
  resilience; current source also includes Beta opt-in quotas and admission
  controls.
- **Operations:** an embedded [Console](docs/console.md), transactional
  configuration lifecycle, [diagnostics](docs/diagnostics.md), structured logs
  and metrics. Optional Console features depend on the build profile.
- **NGINX migration:** the `importer` build tag provides translation and a
  [fidelity assessment](docs/nginx-assessment.md); generated TOML requires
  operator review.

See the [status matrix](docs/status.md) for the complete inventory, build
requirements, delivery status and maturity, and the linked
[feature guides](docs/index.md) for operational detail.

## Installation

Download a `full` (all optional features) or `lean` archive for Linux, Windows
or macOS on `amd64` or `arm64` from [GitHub Releases](https://github.com/victornife/jul/releases).
Verify checksums, build provenance and the SBOM before use; see
[release verification](docs/release.md#verifying-a-download).

## Building from source — cross-compiling

Current source requires Go 1.27.4 or later. A default build produces the lean
profile:

```bash
go build -o jul ./cmd/jul
```

Build the full feature profile with:

```bash
go build -tags "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf" -o jul ./cmd/jul
```

For platform support, build profiles and cross-compilation notes, see
[compatibility](docs/compatibility.md#supported-build-toolchain-and-platforms)
and [release variants](docs/release.md#variants).

## Performance and benchmarks

The in-tree benchmarks cover routing, TLS, authentication, proxying, cache,
gRPC and HTTP/3. See [benchmark methodology and tuning](docs/benchmarks.md).

## Migrating from NGINX

Build with the `importer` tag, assess and translate the supported configuration,
then validate it:

```bash
go build -tags importer -o jul ./cmd/jul
./jul import nginx --assess nginx.conf
./jul import nginx -o server.toml nginx.conf
./jul check -config server.toml
```

Include traversal is opt-in and should be confined to an explicit root.
**Review the assessment and validate the generated TOML before cutover.** See
the [importer guide](docs/nginx-importer.md), [assessment guide](docs/nginx-assessment.md),
and [runnable migration example](examples/migrate/README.md).

## Configuration reference

Here is a minimal loopback-only static-file server. Place `index.html` in
`./public`; relative paths resolve from the process's working directory:

```toml
[[servers]]
listen = "127.0.0.1:8080"

  [[servers.locations]]
  root = "./public"
  index = ["index.html"]

    [servers.locations.match]
    type = "prefix"
    path = "/"
```

For a runnable walkthrough, see the
[minimal TOML example](docs/getting-started.md#your-first-config-file).
Compare it with the bundled [`server.toml`](server.toml), then use the
[canonical configuration guide](docs/configuration.md) and its
[generated field reference](docs/generated/config-reference.md).

## Command-line usage

These are local CLI commands; live administration is covered by the
[remote CLI reference](docs/remote-cli.md). For a binary built from current
source, run `./jul help` (PowerShell: `.\jul.exe help`) for its overview and
`./jul <command> --help` for focused help. See the
[local CLI reference](docs/cli.md) for flags, defaults, exit codes and
troubleshooting.

- `jul` / `jul serve` — start configured serving.
- `jul run --serve DIR` / `jul run --proxy TARGET` — run without a TOML file.
- `jul version-key init` — provision a protected effective-version key.
- `jul check` / `jul lint` — validate configuration and report findings.
- `jul fmt` — format TOML.
- `jul doctor` / `jul support-bundle` — diagnose locally or create a bounded bundle.
- `jul healthcheck` — probe a running server.
- `jul posture` — evaluate local security posture.
- `jul import nginx` — assess or translate NGINX configuration (`importer` tag).
- `jul waf evaluate|manifest|verify-assets` — local WAF tools (`waf` tag).
- `jul version` / `jul capabilities` — inspect build and version information.
- `jul completion SHELL` — generate shell completion.
- `jul status` / `jul plan` / `jul diff` — inspect or preview remote state.
- `jul apply` / `jul stage` / `jul rollback` — change remote configuration.
- `jul cache inspect` / `jul cache purge` — inspect or purge remote cache.

## Security and known limitations

Report vulnerabilities using [SECURITY.md](SECURITY.md). Review
[known limitations](docs/known-limitations.md) before deployment; build
profiles and feature maturity are documented in the
[status matrix](docs/status.md).

## License

Jul.IA is licensed under the [GNU Affero General Public License v3.0](LICENSE).
