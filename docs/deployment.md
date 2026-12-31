# Deployment

> How to run Jul.IA (`jul`) as a long-lived service with the right writable
> state in the right places. Two deployment shapes are supported — **editable**
> (the admin console can apply config changes and roll back) and **read-only**
> (the config is immutable, delivered by your provisioning pipeline). Both keep
> the rest of the host locked down.

## Contents

- [The two shapes](#the-two-shapes)
- [Configuration authority](#configuration-authority)
- [Directory layout](#directory-layout)
- [systemd (Linux)](#systemd-linux)
- [Docker](#docker)
- [Windows service](#windows-service)
- [Health checks](#health-checks)
- [Behind a reverse proxy or load balancer](#behind-a-reverse-proxy-or-load-balancer)
- [What writes where](#what-writes-where)
- [Resource limits](#resource-limits)

## The two shapes

| Shape | Config source | Admin "Apply" | Use when |
| --- | --- | --- | --- |
| **Editable** | The running server owns and rewrites `server.toml`. | Validates/persists config, then records the live result and history during terminal finalization; history failure is advisory. | You operate the server through the console and want one-click apply + rollback. |
| **Read-only** | A provisioning pipeline (image build, GitOps, config-management) ships `server.toml`; the server only reads it. | Rejected — the config path is mounted read-only. | Golden-image / immutable-infrastructure deployments where config changes go through your pipeline, not the console. |

In both shapes the binary runs **unprivileged** and the host filesystem is
read-only except for a small set of explicitly writable directories.

## Configuration authority

The filesystem shape above (writable vs read-only mount) is a *permission*.
`[global].config_authority` is the *logical* declaration of who owns the
file, and it is what the admin API and the file watcher/SIGHUP actually
consult (ADR 0019). The two line up directly:

| Filesystem shape | `config_authority` | Result |
| --- | --- | --- |
| Editable | `managed` | Console/API writes are validated, persisted, and reloaded; an external edit to the mounted file becomes drift, resolved only through explicit adoption (supported external `POST /api/v1/config/adopt-external`, or the Console workflow). |
| Read-only | `file_owned` (the default) | Every mutating admin endpoint is refused with `409 config_authority_read_only` before any side effect. SIGHUP and the file watcher behave exactly as before: an external edit from your provisioning pipeline is validated and hot-applied where supported. Restart-bound edits remain on disk for an operator restart; they do not create a managed staged candidate. |

**`config_authority` defaults to `file_owned` when omitted.** This is a fixed
default, not derived from `admin.enabled` or any other field. The practical
consequence: **an Editable deployment that has never declared
`config_authority` becomes read-only at its next restart** after upgrading to
a Jul.IA version that implements ADR 0019. The fix is one line:

```toml
[global]
config_authority = "managed"
```

The runtime overview, the Console banner, and every `409
config_authority_read_only` response name this exact field, so the fix is
never a mystery. `jul lint` also recommends declaring it explicitly whenever
`[admin].enabled` is true. See
[CHANGELOG.md](../CHANGELOG.md) for this as a required migration step and
[reload-semantics.md](reload-semantics.md#configuration-authority-managed-vs-file_owned)
for the full managed-mode behavior (drift detection, adoption, refusal
rules).

A **Read-only** deployment needs no change at all: the default already
matches its shape, and its existing GitOps/pipeline workflow — re-render the
mount, `SIGHUP` or let the watcher pick it up — is completely unaffected.

Managed mode additionally requires the config path to be a real, writable,
non-symlinked file (§11.3): a Kubernetes ConfigMap/Secret mount, which is a
symlink farm, cannot be `managed` — declare `file_owned` for those and let
your controller re-render the mount instead.

## Directory layout


The canonical paths (used by the bundled systemd units and Docker image):

| Path | Holds | Editable | Read-only |
| --- | --- | --- | --- |
| `/etc/jul` | `server.toml` | read-write (admin rewrites it) | read-only |
| `/var/lib/jul` | config **history** snapshots | read-write | no new mutation snapshots; existing configured history can remain readable |
| `/var/cache/jul` | HTTP **disk cache** + **ACME** certificate cache | read-write | read-write |
| `/var/log/jul` | access-log **file** sink output | read-write | read-write |

Point the matching config fields at these paths:

```toml
[cache]
disk_path = "/var/cache/jul/cache"

[observability.access_log]
sinks = ["file"]
file  = "/var/log/jul/access.log"

[admin]
history_dir = "/var/lib/jul/history"

# ACME is configured per server, under its TLS block:
[[servers]]
  [servers.tls.acme]
  cache_dir = "/var/cache/jul/acme"
```

Config and history can carry inline credentials. Jul.IA creates new files with
mode `0o600` and replaces contents atomically (temp file + rename). An existing
file's POSIX mode is preserved, including deliberately widened permissions; an
Apply does not repair an insecure existing config mode. Provision and inspect
those permissions before storing secrets. File data is synced before rename;
directory syncing is best-effort where the platform supports it, and concurrent
readers see complete old or new contents. Windows confidentiality depends on the
actual inherited/effective ACLs, not POSIX mode bits. See [SECURITY.md](../SECURITY.md#hardening-defaults--recommendations).
Prefer [secret references](secrets.md) over inline literals regardless.

## systemd (Linux)

Two units ship in [deploy/systemd](../deploy/systemd/):

### Editable — `jul.service`

Uses a dedicated unprivileged `jul` service user. systemd creates and owns the
state, cache and log directories for that user; seed `/etc/jul` with ownership
of `jul:jul` because `ConfigurationDirectory=` does **not** change ownership
to the service user. A root-owned `0700` directory or root-owned `0600`
`server.toml` prevents this editable service from reading or rewriting it.
`ProtectSystem=strict` keeps everything outside these paths read-only:

```ini
ConfigurationDirectory=jul       # /etc/jul        (0700)
StateDirectory=jul               # /var/lib/jul    (0700)
CacheDirectory=jul               # /var/cache/jul
LogsDirectory=jul                # /var/log/jul
```

Before seeding the config, choose an actual static root or running backends.
The repository's `server.toml` is a multi-service example that expects
`/srv/www/example` and two local backends; copying it alone does not create
those dependencies. For a minimal static route, use the
[getting-started example](getting-started.md) and point its root at a readable
directory outside the unit's protected home paths. Set
`[global].config_authority = "managed"` to make this the editable shape, and
enable `[admin]` with a properly provisioned token before relying on Console
Apply. `jul check` opens configured static roots at check time; run it under
the service account or an equivalent filesystem identity. It cannot prove
that content and backends remain available when the service starts.
The published v2.0.0 `jul check` does not open static roots; verify those
paths separately when deploying that binary.

After preparing that config and its content or backends, seed and start:

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin jul
sudo install -d -o jul -g jul -m0700 /etc/jul
sudo install -o jul -g jul -m0600 server.toml /etc/jul/server.toml
sudo systemctl enable --now jul.service
```

If the `jul` service user already exists, skip `useradd`. Check the effective
owner and mode of `/etc/jul` and `server.toml` after provisioning; an upgrade
from a root-owned tree also needs its existing files transferred deliberately.
On a fresh managed deployment, preview and explicitly confirm the one-time
**adopt external file** action in the Console before the first Apply. Until a
baseline is established, ordinary writes return 409 (`managed_unadopted`).

Console Apply and history rollback are available only when admin access is
enabled, the config declares `managed` authority, and the unit can write the
config and history directories. Verify those operations in the running service
before treating the deployment as editable.

### Read-only — `jul-readonly.service`

Pins the config: `/etc/jul` is mounted `ReadOnlyPaths`, so an admin "Apply" is
rejected. It uses the same dedicated service user with a root-owned,
group-readable config. The service cannot change that file; a privileged
provisioning process can replace it and reload or restart the unit. Set
`[global].config_authority = "file_owned"` explicitly in your deployment
config (the omitted default has the same effect), provision its static content
and backends as above, then create the user and seed the immutable config:

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin jul
sudo install -d -m0755 /etc/jul
sudo install -m0640 -o root -g jul server.toml /etc/jul/server.toml
sudo systemctl enable --now jul-readonly.service
```

`CacheDirectory` and `LogsDirectory` remain writable for the disk cache, the
ACME certificate cache, and access logs.

#### CI evidence

The [systemd deployment CI journey](../scripts/systemd-deployment-e2e.py)
starts both shipped units on a disposable Ubuntu runner. It checks the editable
unit's ownership, initial adoption, Apply, rollback and restart, then checks
that the read-only unit serves traffic and refuses Apply without changing the
file. It also stages a restart-bound admin history path, verifies activation
after process restart, and checks that an external edit blocks managed Apply
until explicit adoption. A final staged restart binds the admin listener to
the runner's non-loopback address with a trusted temporary TLS certificate and
checks that tokenless requests are denied. This is a disposable single-host
TLS exercise; production certificates and network policy require separate verification.

The journey also exercises a pinned WASM middleware guest under both units,
checking the running service's interpreter mode and guest-generated response
header while keeping `MemoryDenyWriteExecute=yes`. Its optional published-package
mode verifies archive/source/profile identity and signed attestations before
installation; source-build and package results remain separate. See the
[#516 execution runbook](deployment-journeys.md) and
[dated verdict ledger](audit/2026-10-12-deployment-journeys.md) for the separate
controlled CI network journey. It uses a private root/intermediate/leaf chain,
an explicitly trusted root, a routed client namespace and scoped firewall
denial/recovery, including wrong-CA/name/missing-intermediate rejection.
The client shares the runner kernel; site-specific certificate trust and
Internet/cloud firewall policy still require operator verification.

### Plugins and MemoryDenyWriteExecute

Both units set `MemoryDenyWriteExecute=yes`, a W^X policy that forbids making
writable memory executable. The WASM plugin runtime therefore cannot use
wazero's native-code compiler under these units and runs plugins in its
interpreter, which is noticeably slower for compute-heavy guests. The service
logs `wasm plugin engine mode=interpreter` at startup, and the Console Status
row *WASM plugins* shows the engine (see
[plugins.md](plugins.md#wasm-engine)).

Keep the setting unless plugin CPU cost matters more than the hardening. If it
does, a drop-in with `MemoryDenyWriteExecute=no` re-enables the compiler; that
also re-enables executable memory for the whole process, so treat it as a
deliberate security trade-off.

### Verify the units

```sh
systemd-analyze verify deploy/systemd/jul.service
systemd-analyze verify deploy/systemd/jul-readonly.service
```

## Docker

The [Dockerfile](../Dockerfile) builds a static binary into a distroless
`nonroot` image and declares the four writable paths as volumes, owned by the
nonroot user. No official container image is published yet (publication is
tracked in [#446](https://github.com/victornife/jul/issues/446)), so build the
image from a checkout of the release tag you want:

```sh
docker build -t jul:local .
docker run --rm \
  -p 8080:8080 -p 8443:8443 \
  -v jul-config:/etc/jul \
  -v jul-state:/var/lib/jul \
  -v jul-cache:/var/cache/jul \
  -v jul-log:/var/log/jul \
  jul:local
```

### Build profiles and capability checks

- **Build profile.** The image default is `BUILD_TAGS="console"`: the lean
  core plus the admin Console. It is neither of the two released archive
  profiles. Build those explicitly when you need parity with a release archive:

  ```sh
  # lean (no optional features)
  docker build -t jul:lean --build-arg BUILD_TAGS="" .
  # full (every optional feature, as in the *_full release archives)
  docker build -t jul:full --build-arg BUILD_TAGS="brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf" .
  ```

  `jul capabilities` inside the container reports which features were compiled.

### Build reproducibility

- **Same toolchain as the releases.** The build stage uses the Go version in
  `go.mod`, which is also what the release workflow builds with. The Docker
  deployment CI job fails if the two diverge.

- **Reproducible base images.** Both build stages pin their base image by tag
  **and** `@sha256` digest, so a rebuild always resolves the same bytes;
  Dependabot (the `docker` ecosystem in
  [.github/dependabot.yml](../.github/dependabot.yml)) bumps the digests on a
  schedule so the pins stay current without manual toil.

### Runtime config and health

- **Runs out of the box.** The image bakes a container-tailored config
  ([deploy/docker/server.toml](../deploy/docker/server.toml)): it enables the
  admin listener on loopback (so the built-in `HEALTHCHECK` works — see
  [Health checks](#health-checks)) and serves a placeholder page from `/var/www`
  so the server starts cleanly with no host mounts.
- **Named volumes** are seeded from the image on first use, so the baked
  `/etc/jul/server.toml` survives. It declares `config_authority = "managed"`
  for the editable shape. On a fresh volume, preview and explicitly confirm
  the one-time **adopt external file** action in the Console to establish the
  managed baseline before the first Apply; until then writes return 409
  (`managed_unadopted`). The default admin listener stays on container
  loopback for its health probe: publishing `-p 9090:9090` alone does **not**
  make the Console reachable from the host. Provision a strong token and
  [`[admin.tls]`](configuration.md#admintls) certificate/key, bind the admin
  listener to a reachable interface, and only then publish that port (or use
  another authenticated, TLS-protected administrative path). The config file
  and key must be readable by the nonroot container user.

### CI evidence

- The [Docker deployment CI journey](../scripts/docker-deployment-e2e.py) builds
  the image and probes its baked site and healthcheck with named volumes. It
  then starts a separate disposable managed profile with a token-protected
  admin listener on host loopback and verifies initial adoption, Apply, history,
  rollback and persistence across a container restart. This loopback exercise does
  not validate externally exposed admin TLS or a production certificate.
  CI fetches the Dockerfile frontend and the same digest-pinned Go build image
  through a mirror to avoid Docker Hub authentication and rate-limit failures;
  the shipped Dockerfile and its image pins are unchanged.

### Deployment variants and operations

- To publish apps that already run under Docker Compose behind one Jul
  container, follow the
  [Compose gateway example](../examples/compose-gateway/README.md).
- For a **read-only** config, bind-mount your config file read-only:
  `-v /host/server.toml:/etc/jul/server.toml:ro` and skip the `jul-config`
  volume. Your file must enable `[admin]` for the `HEALTHCHECK` to pass, or
  override the healthcheck.
- Serve your own site by mounting content over the placeholder root:
  `-v /host/site:/var/www:ro`, or edit the route to `proxy_pass` to a backend.
- The ACME cache lives under `/var/cache/jul`; keep that volume to avoid
  re-issuing certificates (and hitting CA rate limits) on every restart.
- To expose the admin API beyond the container, set an `[admin] token`, enable
  `[admin.tls]`, and bind the listener on a reachable interface before mapping
  `-p 9090:9090`. By default it binds to `127.0.0.1` inside the container and
  is reachable only from inside the container (including its health probe).

### Access logs at high throughput

- **Access logs at high throughput.** The default config writes access logs to
  `stdout` (Docker's log driver). At ≥10,000 req/s this generates several MB/s
  of log output; if Docker's log driver buffers to disk it can fill container
  storage quickly. For production deployments at volume, redirect access logs to
  the named volume instead of stdout:
  ```toml
  [observability.access_log]
  enabled = true
  sinks = ["file"]
  file  = "/var/log/jul/access.log"
  ```
  To suppress request access records entirely, set `enabled = false`. This does
  not suppress process, security, audit, health, metric, or trace output. Do not
  use `sinks = []` as an off setting: an enabled block with an explicit empty
  sink list is rejected. Access-log changes hot-apply (#98) — no restart needed.

### Release-package evidence

The [ordered deployment workflow](../.github/workflows/deployment-journeys-516.yml)
also builds the full image from the frozen v2.2.0 Git archive. Its routed client
exercises HTTPS static/proxy/WASM, authenticated admin/Console and the baked
exec healthcheck with `SSL_CERT_FILE` pointing to the lab root. Container
recreation preserves config/history, a cache-volume marker and the existing
access-log bytes. The ledger records source-archive and image identities;
this derived image is separate from any published GHCR image. Client and
container namespaces share the runner kernel.

## Windows service

[deploy/windows/install-service.ps1](../deploy/windows/install-service.ps1)
registers the service under the per-service virtual account `NT SERVICE\jul`
(the Windows analogue of the unprivileged systemd user). For a fresh dedicated
data/config root, create a protected empty directory **before** writing a
secret-bearing config, then run the installer:

```powershell
# Elevated PowerShell from the repository root, after preparing your config
.\deploy\windows\new-secure-data-dir.ps1 -Path 'C:\ProgramData\jul'
Copy-Item 'C:\path\to\prepared\server.toml' 'C:\ProgramData\jul\server.toml'
.\deploy\windows\install-service.ps1 `
  -BinaryPath 'C:\Program Files\jul\jul.exe' `
  -ConfigPath 'C:\ProgramData\jul\server.toml' `
  -DataDir    'C:\ProgramData\jul' `
  -InitializeVersionKey
Start-Service jul
```

It creates `C:\ProgramData\jul\{history,cache,logs}` and grants the service
account **modify** there and **read** on the config. The fresh-directory helper
refuses an existing path, removes inherited access from the empty directory and
grants SYSTEM/Administrators; descendants inherit that protected ACL. The
installer only adds service grants to existing config/data paths and does not
remove their inherited or pre-existing access for other users. Its separate
version-key directory/file require restrictive grants and receive a protected
ACL for SYSTEM/Administrators and the service identity. Reuse the same
`-VersionKeyFile` on reruns; omit first-install initialization after provisioning. For existing directories or a config stored elsewhere,
review the effective ACLs before storing secrets or relying on confidentiality.
The supplied `server.toml` also needs
real static content/backends, and editable Console use requires
`[global].config_authority = "managed"`, an enabled admin listener and a
provisioned token.
Point `servers.tls.acme.cache_dir`, the disk cache, the access-log file sink, and
`history_dir` at the matching subdirectories.

### CI evidence

The [Windows service CI journey](../scripts/test-windows-service.ps1) builds and
expands the full Windows ZIP, installs its default `jul` service and bundled
scripts on an elevated disposable runner, checks the virtual
account, then exercises initial managed adoption, Apply, history rollback and
restart with a loopback admin token. It provisions the fresh protected directory
and runs a separate ordinary local user to deny config reads and history writes.
Existing production directories still require their own ACL review.

### Release-package evidence

The [ordered deployment workflow](../.github/workflows/deployment-journeys-516.yml)
uses unchanged published v2.2.0 full packages for three additional native
Windows journeys: ACL fixtures created before installation, HTTP/1.1 AF_UNIX
under the actual virtual service identity, and native registry/explicit MIME
lookup with direct/gzip responses. Secure ACL fixtures deny ordinary-user
config/history access; permissive fixtures remain readable after installation,
confirming the preservation boundary above. Registry fixtures restore the
original value and kind before recording success. See the
[source-bound ledger](audit/2026-10-12-deployment-journeys.md) for verdicts and
limits; synthetic CI fixtures do not inventory an enterprise deployment.

## Behind a reverse proxy or load balancer

When another proxy, a CDN or a cloud load balancer sits in front of Jul, every
request arrives from *that* device. Jul does not believe forwarding headers by
default, so without configuration the client address is the proxy's address —
correct, but not what you want for logging or per-client policy.

Declare the proxies you operate:

```toml
[[servers]]
listen = ":443"

[servers.client_address]
trusted_proxies = ["10.0.0.0/8"]      # your load balancer subnet, nothing wider
```

Once declared, the same address is used everywhere: CIDR authentication, IP
rate-limit buckets, WAF rules, the access log's `client_ip`, the
`X-Forwarded-For` sent to your backends, and the FastCGI `REMOTE_ADDR`. Until
you declare it, all of those describe the proxy.

Rules of thumb:

- **List addresses you control.** `trusted_proxies` is a security boundary:
  anything it covers may claim to be any client. Prefer the load balancer's
  actual subnet over a whole RFC 1918 range, and never `0.0.0.0/0`.
- **Every server block on the same `listen` must declare the same policy.**
  Identity is derived before the `Host` header selects a block, so validation
  rejects siblings that disagree.
- **Terminate the chain at your edge.** Jul reads the first configured header
  present (`Forwarded`, then `X-Forwarded-For`) and never merges the two. Make
  sure your edge overwrites rather than appends attacker-supplied values.
- **Check it.** `jul lint` warns about an over-broad entry; `jul check` rejects a
  malformed prefix or a policy that disagrees with a sibling block.
- **Direct deployments need nothing.** With no block the canonical client is the
  transport peer, which is what a directly exposed server should use.

The policy covers HTTP/1.1, HTTP/2 and HTTP/3 on that listener. It does not
cover the admin listener or `[[stream]]` L4 proxying; see
[known limitations](known-limitations.md). Full reference:
[configuration.md](configuration.md#client-address-and-trusted-proxies).

## Health checks

The admin listener serves two unauthenticated probe endpoints — `GET /healthz`
(process **liveness**) and `GET /readyz` (**readiness**; returns `503` until the
server can serve traffic, for example while a certificate is expired). Enable the
admin listener to expose them:

```toml
[admin]
enabled = true
listen  = "127.0.0.1:9090"
```

The admin listener defaults to loopback, and a request that consumes an admin
credential over a non-loopback, non-TLS connection is refused with
`403 insecure_transport` (ADR 0019 §28.1) — `/healthz` and `/readyz` are exempt,
so health probes keep working regardless. To reach the admin listener remotely,
terminate TLS with [`[admin.tls]`](configuration.md#admintls) rather than
binding off-loopback in cleartext; see [docs/security-posture.md](security-posture.md)
for the full hardening checklist.

The `jul healthcheck` subcommand polls these endpoints and maps the result to a
deterministic exit code, so an orchestrator can probe the server **without a
shell or `curl`** (the distroless image ships neither):

| Exit | Meaning |
| --- | --- |
| `0` | healthy — the endpoint returned `2xx` |
| `1` | unhealthy — non-`2xx`, unreachable, or the timeout elapsed |
| `2` | usage/config error — bad flags, unreadable config, or admin disabled |

By default it discovers the address and HTTP/HTTPS scheme from `[admin]` in the
config; `-addr` overrides the host/port for plaintext HTTP, while `-url` selects
the full endpoint including scheme and path. For discovered or `-addr` targets,
`-ready` probes `/readyz` instead of `/healthz`; an explicit `-url` supplies its
own path and must be a full HTTP(S) URL without embedded userinfo. `-timeout`
must be positive so the probe always has a deadline. HTTPS verifies the
certificate and hostname. For a private CA, pass
`-ca-file`; when admin TLS requires a client certificate, pass `-client-cert`
and `-client-key` together. A redirect is unhealthy, not proof that the admin
endpoint is responding. With a wildcard listener or a certificate lacking a
loopback IP SAN, use `-url https://<certificate-name>:<port>/readyz` with a name
that resolves to the listener from the probe environment. Do not bypass TLS
verification to make a probe pass.

### Docker probe

The image already declares this `HEALTHCHECK` (exec form, no shell),
and its baked config enables the admin listener on loopback so the probe passes
out of the box:

```dockerfile
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD ["/usr/local/bin/jul", "healthcheck", "--config", "/etc/jul/server.toml", "--quiet"]
```

`docker inspect --format '{{.State.Health.Status}}' <container>` then reports
`healthy` once the server is up. If you bind-mount your own config, keep `[admin]`
enabled (or override the healthcheck) so the probe can reach a health endpoint.
When your mounted config enables admin TLS, override the image healthcheck with
an HTTPS `-url` and the required CA/client-certificate options; the baked probe
is intended for its loopback plaintext default.

### systemd probe

Confirm the admin endpoint is live after start:

```ini
ExecStartPost=/usr/local/bin/jul healthcheck --config /etc/jul/server.toml --ready --quiet
```

For admin TLS, include `-ca-file` and, if required, the client certificate/key;
use a full `-url` when the certificate name differs from the listener address.

### Kubernetes exec probes

Use the healthcheck as an exec probe (no `curl` needed in the image):

```yaml
livenessProbe:
  exec:
    command: ["jul", "healthcheck", "--config", "/etc/jul/server.toml", "--quiet"]
  periodSeconds: 30
readinessProbe:
  exec:
    command: ["jul", "healthcheck", "--config", "/etc/jul/server.toml", "--ready", "--quiet"]
  periodSeconds: 10
```

### Optional external operational alerts

The optional [Prometheus and Alertmanager recipe](../examples/alerting/security/README.md)
can notify an operator about Jul target availability, leaf-certificate expiry,
active pools without eligible backends, Jul-owned storage headroom/write
failures, and the existing security rules. An optional Blackbox Exporter profile
can also probe one configured public HTTPS application route from the monitoring
host's network/DNS path; see the recipe for its separate-host placement and
limitations. It does not change Jul's deployment shape or create a Jul-side
daemon. Keep `/metrics` on loopback or verified TLS,
use a dedicated `metrics:read` token, and keep Prometheus, Alertmanager and the
default local receiver bound to loopback. A same-host monitor cannot report
power or host loss; use independent monitoring for that failure domain.

## What writes where

| Subsystem | Writes to | Notes |
| --- | --- | --- |
| Admin "Apply" | `/etc/jul/server.toml` | atomic (temp + rename), new-file mode `0o600`, existing mode preserved, editable shape only |
| Config history | `/var/lib/jul` | terminal-finalization snapshots, pruned according to `history_keep`; raw snapshot mode `0o600`; failure is reported as advisory degradation |
| HTTP disk cache | `/var/cache/jul` | cached response bodies |
| ACME | `/var/cache/jul` | account key + issued certificates — back this up / persist it |
| Access log (`file` sink) | `/var/log/jul` | rotated by size and retained backup count per `[observability.access_log]` |

See [reload-semantics.md](reload-semantics.md) for what an "Apply" guarantees
and which changes need a restart, and the [status matrix](status.md) for feature
maturity.

## Resource limits

Measured in the #422 host-fault runs ([soak-evidence.md](soak-evidence.md)):

### Memory and file descriptors

- **Memory (cgroup `MemoryMax`, container `--memory`).** The Go runtime does
  not derive a heap limit from the cgroup. Set `GOMEMLIMIT` to roughly 75% of
  the memory limit (for example `Environment=GOMEMLIMIT=750MiB` with
  `MemoryMax=1G`).
  Size `[cache] memory_max_size` well inside that budget.
- **File descriptors (`LimitNOFILE`, `ulimit -n`).** At the limit Jul keeps
  serving what it can: accepts back off, upstream dials fail with
  `proxy_overloaded` and are **not** counted against backend health, and
  service returns as soon as descriptors free. Allow for two descriptors per
  proxied connection plus idle upstream keep-alives.

### Memory-limit evidence

Without `GOMEMLIMIT`, a memory cache near its cap plus concurrent large
responses was OOM-killed by the kernel within seconds under a 192 MiB limit.

### Storage budgets

Bound the access log (`rotate_max_mb` × (`rotate_keep` + 1))
  and the disk cache (`disk_max_size`) so together they fit the filesystem
  with headroom. When storage is exhausted, access-log and disk-cache write
  failures are logged (throttled), and a managed apply whose configuration persistence fails returns
  `storage_unavailable` without changing the configuration. A separate history
  finalization failure can follow a committed apply and is reported as advisory
  degradation; it does not roll back that successful live change.


## Shared administration with OIDC

The optional [OIDC Console flow](admin-oidc.md) retains RBAC and local recovery credentials. Register an exact HTTPS callback, use trusted admin TLS or a TLS proxy connecting over loopback, preserve the configured Host/origin and retain firewall/private-network restrictions. Remote plaintext requests remain refused. Sessions are process-local, lost on restart and independent of provider global logout. Use scoped local tokens for unattended API clients.

## Effective version confidentiality (#644)

Since v2.3.1, effective desired and serving versions are opaque keyed
identifiers scoped to a private durable context. Raw persisted, base, and
history revisions retain their
existing meaning. Provision the key before starting or upgrading, including
read-only and container deployments. See [effective versions, migration and
recovery](effective-versions.md) for comparison rules, legacy pending-state
handling, key backup/loss and the binary-downgrade boundary.
