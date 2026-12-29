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

**Product:** Jul.IA · **Binary / module / service:** `jul` · **Language:** Go 1.27 ·
[AGPL-3.0 open source](LICENSE) · portable binary

Jul.IA is a self-hosted application gateway. Put sites and apps you already
run behind one gateway, control how people reach them, and see how requests
are handled. Run it on infrastructure you choose.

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

**[Quick start](#quick-start)** · **[Watch the demo (download video)](docs/assets/jul-demo.webm)**

[Run the demo](examples/first-run-demo/README.md#requirements) ·
[Read the walkthrough](examples/first-run-demo/README.md#observe-the-live-result)

The recording shows a supported NGINX import, configuration validation,
verified HTTPS, live Console traffic, and a WAF block.

## Quick start

Download the latest stable archive for your OS and architecture from
[GitHub Releases](https://github.com/victornife/jul/releases/latest). Choose
`full` for the [demo and its prerequisites](examples/first-run-demo/README.md#requirements):
it includes the Console, importer and WAF. This static example also works with
`lean`. Select `linux`, `darwin` (macOS), or `windows`, and `amd64` (x86-64)
or `arm64` for your computer; Windows archives are ZIP, others are TAR.GZ.
Before extracting, authenticate the archive using the
[release verification guide](docs/release.md#verifying-a-download).

Extract the downloaded archive, open a terminal in the extracted package
directory, and run one of these complete examples.

**Linux / macOS (Bash):**

```bash
mkdir -p public
printf '<h1>Hello from Jul.IA</h1>\n' > public/index.html
./jul run --serve ./public --listen 127.0.0.1:8080
```

**Windows (PowerShell):**

```powershell
New-Item -ItemType Directory -Force public | Out-Null
Set-Content public/index.html '<h1>Hello from Jul.IA</h1>'
.\jul.exe run --serve .\public --listen 127.0.0.1:8080
```

Open <http://127.0.0.1:8080/>. Stop Jul with Ctrl+C.

In v2.4.0+, `jul run --serve` and `jul run --proxy` can start without a key
when the listener is explicit numeric loopback, the platform-default key is
verified absent, and no key path is explicitly selected. Existing valid keys
can be used. The default listener remains `:8080`; configured serving, omitted
or non-loopback binds, explicitly selected keys and unsafe key stores do not
use this exception. See [key selection and recovery](docs/effective-versions.md).

[Build from source](#building-from-source--cross-compiling) ·
[Try the tested proxy walkthrough](docs/getting-started.md#proxy-to-a-backend)

## Who is Jul.IA for?

Jul.IA is for individuals, homelab operators, communities and teams that want
gateway capabilities on infrastructure they choose. It can suit a single
machine that hosts websites and applications and needs routing, access policy,
traffic controls, protocol gateways and operational visibility together.

For example, put a dashboard and API behind one Jul instance with different
routes, access policies and traffic limits in the same TOML configuration, then
inspect both in the same Console. In a managed deployment, operators can
preview, apply and roll back changes through that configuration workflow.
When Jul covers your requirements, that can mean fewer gateway, authentication,
WAF and operations pieces to coordinate. See the
[practical guide](docs/practical-guide.md#configure-a-deployment-and-the-console).

Today the gateway and supported access controls are available; a reachable
deployment still needs a host, connectivity and appropriate identity and access
configuration. We’re building on the gateway to make publishing applications,
inviting people and managing access easier; the integrated invitation and
audience-management experience is future work. Read [our vision](docs/vision/README.md).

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
  [upload pacing](docs/upload-pacing.md), including optional named pools.
  Pacing is Beta and process-local. A physical wire-rate ceiling remains
  outside the pacing contract.
- **Traffic controls:** [rate limits](docs/ratelimit.md), backend health and
  resilience, opt-in quotas, early admission, and
  [browser-agent traffic policies](docs/agent-traffic.md).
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

Download a `full` or `lean` archive for Linux, Windows or macOS on `amd64`
or `arm64` from [the latest stable release](https://github.com/victornife/jul/releases/latest).
Full includes Console, WAF and the other
[bundled features](docs/release.md#variants). Ask Jul and Jul MCP require
separate source-build tags. Verify checksums, build provenance and the SBOM
before use with the [release verification guide](docs/release.md#verifying-a-download).

## Building from source — cross-compiling

Current source requires Go 1.27.5 or later. A default build produces the lean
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
