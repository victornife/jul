# Diagnostics and support bundles

Jul provides two local, operator-triggered diagnostic commands:

- `jul doctor` evaluates configuration and local deployment prerequisites.
- `jul support-bundle` writes a bounded, redacted `tar.gz` archive for offline troubleshooting.

Neither command mutates Jul configuration or live runtime state. `jul doctor` is read-only; `jul support-bundle` writes only the explicitly requested local archive. They do not upload data, create an installation identifier, start a server, rewrite configuration, change deployment permissions, repair files, or execute arbitrary commands.

## Diagnose resource pressure

Use a remote profile or endpoint to read the running Jul process:

```bash
jul diagnose --profile prod --question pressure --json
jul diagnose --profile prod --question admission --listen 127.0.0.1:8080 --json
```

Both questions require `status:read` and `observability:read`. They need no
request ID, access log, tracing, or model provider. In **Operations → Diagnose**
choose the process headroom or listener admission question. **Open Overview**
goes to the native read-only capacity screen.

To try both questions locally, set an ephemeral `JUL_DIAGNOSE_PRESSURE_TOKEN`
and start `jul serve -config testdata/diagnose-pressure.toml` from a Jul
checkout. Use endpoint `http://127.0.0.1:9291` and the same token as `JUL_TOKEN`
for the CLI. The example binds the serving listener on `127.0.0.1:8080`.

Pressure reports process RSS in bytes where measured, with no RSS limit or
host/container headroom claim. On Linux and macOS the process collector can
provide open file descriptors and the process soft limit; at 80% or higher the
sample reads `near_limit`. Windows may provide open handles but not a usable
process limit. Missing counts and limits are independent; omitted is not zero.
An installed inspection governor reports current logical bytes, evaluation
slots and waits against its effective limits, and separate lifetime enforcement
and observe-mode would-refuse counts. Current high occupancy does not prove
that Jul refused a request or that a route caused the pressure.

See [listener admission](ratelimit.md#diagnose-listener-admission) for the
transport boundary. Run `jul doctor` locally to check deployment prerequisites;
it is not an alternative source for the running process's capacity.

## `jul doctor`

Run the default local and network-free checks:

```bash
jul doctor --config /etc/jul/server.toml
```

Emit the versioned JSON contract:

```bash
jul doctor --config /etc/jul/server.toml --json
```

Make warnings fail in CI:

```bash
jul doctor --config /etc/jul/server.toml --json --strict
```

Enable bounded network-capable checks explicitly:

```bash
jul doctor --config /etc/jul/server.toml --check-network
```

`--check-network` permits Jul to resolve configured secret references, run the
stateless runtime preflight, and perform immediate-close local TCP/UDP bind
probes. Separate default doctor checks inspect configured paths and TLS files;
neither mode builds all serving handlers or probes live backends. Start Jul and
exercise routes to establish deployment readiness. Doctor does not send
application traffic or probe arbitrary URLs. Default operation performs no
external network checks.

### Check phases

The local registry is closed and deterministic. Current checks cover:

1. configuration-file type, readability, symlink state, size, and permissions;
2. strict TOML decoding, including unknown-field rejection;
3. authoritative semantic validation;
4. configuration lint and authority/filesystem findings;
5. configured input/output path existence, type, readability, static-root availability, and sensitive-file permissions without reporting path values;
6. operator-supplied certificate/key parsing, matching, validity windows, concrete configured-name coverage, and near-expiration;
7. admin-listener exposure and authentication posture;
8. bounded topology metadata: counts and enabled states only;
9. safe build and process metadata;
10. optional runtime preflight and listener bind probes.

Later checks are marked `skipped` when an earlier prerequisite is unavailable. One failure does not hide independent evidence.

### Stable check codes

| Code | Phase | Meaning |
| --- | --- | --- |
| `CONFIG_FILE` | configuration | File type, readability, symlink state, size, and platform-appropriate permission guidance. |
| `CONFIG_PARSE` | configuration | Strict TOML decoding and unknown-field rejection. |
| `CONFIG_VALIDATE` | configuration | Authoritative semantic validation. |
| `CONFIG_LINT` | configuration | Lint plus authority/filesystem findings. |
| `CONFIGURED_PATHS` | deployment | Bounded checks of configured files, directories, and static roots without exposing their values. |
| `TLS_CERTIFICATES` | security | Certificate/key match, validity window, concrete configured-name coverage, and expiry horizon. |
| `ADMIN_SECURITY` | security | Listener exposure and presence of a currently usable configured credential. |
| `CONFIG_TOPOLOGY` | runtime | Counts and enabled-state metadata only. |
| `SYSTEM_RUNTIME` | runtime | Product, version, commit, build profile, Go, platform, CPU, and capability metadata; in builds with WASM plugins, the engine this doctor process would use (`wasm_engine`, `wasm_engine_reason`). |
| `RUNTIME_PREFLIGHT` | network | Opt-in stateless runtime preflight; not a full startup rehearsal. |
| `LISTENER_BIND` | network | Opt-in immediate-close local TCP/UDP bind probes. |

Later additive checks require new stable codes; existing codes are not repurposed.

### Result contract

JSON reports use `schema_version: 1` and contain:

- a bounded summary;
- checks in registry order;
- stable check codes;
- `pass`, `warning`, `error`, or `skipped` status;
- severity;
- a human message;
- bounded, secret-safe evidence;
- remediation guidance;
- a documentation link.

Messages and remediation text may improve. Check codes, statuses, severities, and the versioned envelope are the machine contract.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | No error result. Warnings are allowed unless `--strict` is used. |
| `1` | One or more error results, or command output could not be written. |
| `2` | Invalid command usage, or warnings are present with `--strict`. |

## `jul support-bundle`

Create a bundle in the current directory:

```bash
jul support-bundle --config /etc/jul/server.toml
```

Choose a destination and emit generation metadata as JSON:

```bash
jul support-bundle \
  --config /etc/jul/server.toml \
  --output ./jul-support.tar.gz \
  --json
```

Include a bounded tail of the configured Jul access-log file:

```bash
jul support-bundle \
  --config /etc/jul/server.toml \
  --include-logs \
  --log-tail-bytes 65536
```

Logs are excluded by default. The log collector can read only the file configured as the Jul access-log file and only when the `file` sink is enabled. It rejects symbolic links and non-regular files. There is no arbitrary path, glob, directory, or environment-variable collector.

### Archive layout

The local registry currently creates the following fixed entries when their prerequisites are available:

```text
manifest.json
NOTICE.txt
build/runtime.json
configuration/metadata.json
diagnostics/doctor.json
diagnostics/doctor.txt
logs/access.log.tail       # only with --include-logs and a configured file sink
```

The local/offline bundle does not claim live runtime, reload, Prometheus, or remote-admin evidence. Those surfaces require a separately supported, authenticated external API. Private Console endpoints are not used as an implicit compatibility contract.

### Manifest

`manifest.json` records:

- bundle format version;
- Jul version, commit, and build profile when available;
- creation time and collection duration;
- requested collectors;
- collector success, error, skipped, or truncated status;
- fixed artifact paths and content types;
- artifact byte sizes and SHA-256 checksums;
- sensitivity notes;
- redaction profile;
- the active timeout, item, artifact, uncompressed, and compressed-size bounds.

Collector failures are explicit. A noncritical collector failure still produces a usable archive and a nonzero CLI exit code.

### Safety and resource bounds

Default limits are:

| Limit | Default |
| --- | ---: |
| Total collection time | 30 seconds |
| Per collector | 8 seconds |
| Artifact count | 32 |
| One artifact | 2 MiB |
| Total uncompressed content | 12 MiB |
| Compressed archive | 8 MiB |
| Concurrent generations | 1 |
| Optional access-log tail | 64 KiB, hard-capped at 512 KiB |

CLI flags may reduce or increase the byte/time limits within the operator's local invocation. Collection remains bounded and cancellable.

The archive is streamed to a same-directory owner-only temporary file, synchronized, and then published without overwriting an existing path. Jul rejects symbolic-link components and removes temporary files after cancellation or failure. Archive entries use fixed, traversal-safe names.

### Secret and privacy policy

Collectors exclude these values structurally:

- raw configuration values;
- bearer or basic credentials;
- tokens, passwords, API keys, cookies, and client secrets;
- private keys;
- request and response bodies;
- raw traffic;
- full environment-variable dumps;
- arbitrary files or directories.

Text and JSON artifacts receive a defensive second redaction pass. Known resolved values supplied internally to the generator are replaced exactly before serialization. Errors are sanitized because operating-system and library errors can contain URLs or credentials.

Redaction is risk reduction, not a mathematical proof that every business-sensitive identifier has been removed. Hostnames, configured names, log messages, and operational identifiers may still be sensitive even when they are not authentication secrets.

**Review every bundle before sharing it. Do not publish support bundles as public issue attachments by default.**

## Console diagnostics guidance (#445)

This guidance is Beta/merged on post-v2.0.0 `main`, requires the `console`
build tag and is absent from the stable v2.0.0 Console. Local `jul doctor` and
`jul support-bundle` themselves shipped as Beta in v2.0.0.

The Console Overview's **Diagnostics guidance** section connects the Runtime
Resources, Capacity and Storage readings to these existing primitives. It is
guidance, not diagnosis: each card states what the reading shows and which
bounded diagnostic to collect next, never a root cause, and nothing is
collected automatically.

| Reading | Guidance |
| --- | --- |
| CPU near the Go scheduler limit (`cpuCores` ≥ 80% of `goMaxProcs`) | compare with request/upstream load; a 30 s CPU profile |
| Memory: Go heap is most of RSS | a heap profile, two minutes apart before concluding growth |
| Memory: most of RSS is outside the Go heap | explicitly *not* a Go heap leak; WASM linear memory, goroutine stacks, mmap and native/runtime state; a goroutine profile and a support bundle |
| Goroutines rising over the ~2 min window, or ≥ 10 000 | a goroutine profile; long-lived connections under Capacity |
| Open FDs ≥ 80% of the limit | listener/upstream connections under Capacity, `LimitNOFILE` ([deployment.md](deployment.md#resource-limits)), `jul doctor` |
| Storage low/critical or writes failing (#437) | the affected category and its configuration key; rotation/cap settings; a support bundle before cleanup |
| Any problem | `jul doctor`, `jul support-bundle`, Operations |

Thresholds are local UX hints, not SLOs. `goMaxProcs` (in `/api/stats`) is Go's
`GOMAXPROCS`, which follows a cgroup CPU limit; it bounds Go code only, so it is
context for this hint rather than a CPU percentage.

**Profiling actions.** A card shows a copyable `curl` command for the existing
`/debug/pprof/` endpoint only when the server reports `admin_runtime.pprof_enabled`
(`[admin] pprof`) and the current identity holds `admin:manage`; otherwise it
says profiling is turned off, that the role lacks the permission, or that
availability is not yet known. The command uses a `$JUL_ADMIN_TOKEN`
placeholder — the Console never inserts its own credential — and a fixed
30-second CPU window. The operator runs it; the Console starts no capture. The
server's gates are unchanged and authoritative: `admin.pprof`, `admin:manage`,
and the TLS-or-loopback transport gate apply to every profile request. Profiles
can contain sensitive process and request data; review them before sharing.

There is no profiling-job API, profile storage, download or TTL service, and no
background or threshold-triggered capture.

## No automatic repair or upload

`jul doctor` does not implement `--fix`. `jul support-bundle` does not upload to a vendor, support service, object store, or telemetry endpoint. Generating a bundle never changes configuration authority and works in both `managed` and `file_owned` operation because it is read-only.

## Remote diagnostics

`jul doctor` and `jul support-bundle` run locally. The existing remote
`jul diagnostics` command uses only the supported status and capabilities API;
it does not run the doctor or create a support bundle. A future remote
support-bundle or doctor operation would require a deliberate versioned API
contract with dedicated RBAC, transport security, rate/concurrency limits,
audit metadata, cache-prevention headers and deterministic cleanup. The remote
CLI must use that contract, not private Console routes or a second engine.

## Quality gate

CI enforces at least 85% statement coverage independently for:

- `internal/diagnostics`;
- `internal/doctor`;
- `internal/supportbundle`.

The same gate runs the three packages and `cmd/jul` under the race detector and the complete optional build-tag set.


## Cache decision evidence

The [cache inspector](cache.md#bounded-cache-inspection) reads bounded metadata and optional recent owner-recorded decisions. It is network-free with respect to application traffic, does not invoke handlers, and does not populate or refresh cache entries. No live probe is added. Missing/expired evidence is unavailable history, never proof of a clean result or a future cache HIT. Existing sharing/doctor live-network authority remains separate.
