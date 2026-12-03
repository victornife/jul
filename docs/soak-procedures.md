# Jul.IA — Soak Procedures (Linux)

> Version 2.1 · Updated 2026-09-27
>
> Rewritten from scratch (JUL-AUD-006): the previous version documented only
> the in-tree `go test -tags soak` scenarios on Windows/PowerShell, but every
> authoritative run recorded in [soak-evidence.md](soak-evidence.md) actually
> used the `burn-in-*.toml` + `scripts/burn-in-*.go` real-binary harness on
> Linux. This version documents the harness that is actually used.
>
> How to read the pass/fail signals is summarised in
> [troubleshooting.md](troubleshooting.md#soak--load-test-interpretation).
> Dated run evidence lives in [soak-evidence.md](soak-evidence.md); this page
> is the procedure, not the log.

## Why Linux, not Windows

The proxy load pattern dials a fresh connection at a meaningful rate; on
Windows this exhausts ephemeral client-side ports within about two minutes at
16 workers, which is a client-OS limitation, not a server leak. Windows is
therefore only viable for a ≤20s smoke run. Run every procedure below on
Linux. The in-tree `go test -tags soak` scenarios (Procedure 0) remain a
useful pre-flight smoke and are cross-platform, but they are not a substitute
for a real-binary burn-in: they exercise one handler directly through
`httptest.NewServer`, not the admin API, RBAC, TLS, discovery, or the config
apply/reload path.

## Prerequisites

- [ ] Linux host that can run unattended for the target duration
- [ ] The Go version pinned in `go.mod` installed (`go version`)
- [ ] Repository cloned, working tree clean, exact commit SHA recorded
  (`git rev-parse HEAD`)
- [ ] `make config-check` passes (every shipped `.toml` still loads)
- [ ] `make soak-repro-smoke` passes (the documented reproduction commands
  below actually run)
- [ ] No other process bound to the ports a chosen profile uses (`8080-8082`,
  `8443-8444`, `9090`, `15432`, `55432-55433` across the various profiles —
  check the profile's own header comment)
- [ ] A `soak-artifacts/<date>-<scope>/` directory created via
  `make soak-manifest-init SCOPE=<scope>` (see
  [soak-artifacts/README.md](../soak-artifacts/README.md)) — **do this before
  starting the run**, not after

## The harness

All maintained burn-in profiles, including `burn-in.toml`, live under
`scripts/burn-in/` and run from the repository root. `make config-check`
rejects tracked root-level `burn-in*` paths; ignored local build outputs such
as `burn-in-load.exe` are allowed. CI additionally checks that its clean
checkout has no root `burn-in*` paths after the gate runs.

| Component | Role |
| --- | --- |
| `scripts/burn-in/*.toml` | Real server configs, one per scenario. `scripts/burn-in/burn-in-current.toml` is the consolidated v2.0.0-era profile that covered the then-selected Beta surface (JUL-AUD-004); it does not automatically cover post-release additions. The others are single-feature or historical-regression profiles. |
| `scripts/burn-in-backend.go` | HTTP backend. `-port N` (TCP), `-unix /path.sock` (HTTP-over-Unix, #407), `-tls` (HTTPS, for `backend_tls`). Also serves `/…/slow?ms=N` (deliberately slow response), `/…/flaky?rate=N` (intermittent 500s), `/…/reset` (mid-body TCP RST via `SO_LINGER 0`), `/…/malformed[?kind=bad-chunk]` (declared-but-unfulfilled `Content-Length`, or an invalid chunk-size line), and `POST /control/kill?duration=Ns` (refuses every path for the window, then auto-restores — a scheduled kill/restore cycle without actually stopping the process) for fault-injection load patterns (JUL-AUD-019). |
| `scripts/stream-echo.go` | TCP echo backend for `[[stream]]` L4 profiles. |
| `scripts/burn-in-load.go` | HTTP/HTTPS load generator. Mode flags select the traffic pattern (see below); `-duration`/`-workers` control load. |
| `scripts/burn-in-stream-load.go` | L4 TCP load generator (`-target host:port`). |
| `scripts/soak.sh` (`make soak`) | The three in-tree `go test -tags soak` scenarios — pre-flight smoke, not the soak itself. |
| `scripts/soak-repro-smoke.sh` (`make soak-repro-smoke`) | Runs the #287 resilience-soak reproduction at trivial duration; a CI gate against this exact class of doc rot. |
| `scripts/soak-manifest-init.sh` (`make soak-manifest-init`) | Creates a dated, pre-filled evidence directory (JUL-AUD-018). |

The HTTP load generator captures heap and goroutine profiles at `T0` and
`Tend`. Set `-admin` to the actual admin URL and `-adminToken` to a principal
with `admin:manage`; the profiler surface must be enabled. Profile downloads
verify TLS normally, so a private lab CA must be trusted by the load-generator
process. Traffic's separate lab TLS settings do not bypass profiler trust.

Each capture has a ten-second timeout, rejects redirects and non-200 responses,
and publishes a nonempty, fully downloaded body through a temporary file.
Capture failures leave an existing completed destination unchanged and remove
partial temporary files. The tool reports each profile outcome without printing
the credential or response body. It still reports traffic results if capture
fails, then exits 1; only four successful captures produce the completion claim.
A directory-creation or health-preflight failure exits before traffic begins.
These are capture checks, not a substitute for interpreting the profiles or
completing a long-duration soak. See the [#598 repair evidence](audit/2026-10-13-profiler-capture.md).

On Windows, compile the HTTP backend into a temporary workspace instead of
keeping a tracked executable in the repository:

```powershell
$burnInTemp = Join-Path $env:TEMP 'jul-burn-in'
New-Item -ItemType Directory -Force $burnInTemp | Out-Null
go build -o (Join-Path $burnInTemp 'burn-in-backend.exe') .\scripts\burn-in-backend.go
```

Start that executable with its profile-specific port in a separate terminal.
Invoke Jul from the repository root with a profile path under
`scripts/burn-in/`. This preserves the profiles' existing process-working-
directory semantics for relative certificates, fixtures, WAF rules and other
inputs. `make config-check` validates all relocated profiles from that same
working directory.

### Load-generator mode flags (`scripts/burn-in-load.go`)

| Flag | Exercises |
| --- | --- |
| `-full` | The July Phase 2A feature set (cache, rate limit, WAF, auth, compression, TLS/mTLS) — use with `scripts/burn-in/burn-in-full.toml`. |
| `-phase2a` | HTTP proxy/static, DNS discovery, WASM and TLS/mTLS routes in `scripts/burn-in/burn-in-phase2a.toml`. gRPC listeners and secret references are configured, but this request mix does not exercise gRPC, secret rotation, zero-config synthesis, `jul lint`, or the NGINX importer. Do not count it as Y1-08/Y1-09 soak evidence. |
| `-current` | The historically named v2.0.0-era consolidated profile: resilience pools, Unix upstream, DNS discovery, `backend_tls`, routing predicates/response headers/CORS, WASM plugin — use with `scripts/burn-in/burn-in-current.toml` (JUL-AUD-004). It does not imply every feature currently on `main` is exercised. |
| `-cache`, `-ratelimit`, `-waf`, `-compress`, `-http3` | Single-feature patterns for the matching `scripts/burn-in/burn-in-<feature>.toml`. |
| `-slow-client` | Paces a POST body over ~3.2s, exercising slow-client/read-timeout handling. |
| `-slow-upstream` | Requests `/bounded/slow?ms=N`, exercising pending-timeout/circuit accounting against a genuinely slow backend. |
| `-fault` | A weighted mix of every failure class the backend can inject against `/bounded/` (5xx storms, slow responses, mid-body TCP resets, malformed framing), plus a separate goroutine that schedules a kill/restore cycle directly against each backend in turn — exercising retry/circuit/admission behavior against a genuinely, alternately unhealthy pool rather than a clean one. |
| `-rbac` | Runs an allow/deny probe every 10 seconds against `-admin` using `scripts/burn-in/burn-in-current.toml`'s viewer/operator/admin principals. Requires 403 for viewer validation and 415 for operator/admin requests with deliberately omitted Content-Type; 429 and 5xx are violations, not proof of authorization. The cadence leaves room for apply churn within the default shared admission budget. |
| `-apply-churn` | Runs a concurrent config-apply churn against `-admin`, resubmitting `-applyConfig` (default `scripts/burn-in/burn-in-current.toml`) as a semantic no-op reload every `-applyEvery` (default 10s). Adopts the on-disk file as the managed baseline automatically on first use. Requires `config_authority = "managed"` in the target config. |

Combine independent modes freely (e.g. run `-current` in one window and
`-rbac` plus `-apply-churn` in another against the same server) — each is a
separate process. Do not combine two request-pattern flags in the *same*
invocation; the tool selects one pattern per process by design.

## Procedure 0 — in-tree smoke (2–10 minutes, any OS)

Not a soak; a pre-flight check that the soak-relevant code paths have not
regressed before spending real wall-clock time.

```sh
make soak                    # 30s default per scenario (proxy, cache, udp-churn)
make soak-repro-smoke        # the #287 reproduction, at trivial duration
make config-check            # every shipped .toml still loads
```

All three must pass before proceeding to a real-binary run.

## Issue 590 eight-hour real-package candidate

CGC-ROUTE, CGC-RES and SEC-EGRESS have a separate
[predeclared contract](reviews/2026-10-14-ga-soak-590.md). The generic current
profile does not cover its required phases. Use the actual full v2.2.0
download, not a rebuilt current-main product. A short run is only preflight.

On an authorised always-awake Linux host, create an owner-only work directory
outside the repository. Select `arm64` for aarch64 or `amd64` for x86_64:

```sh
WORK=$(mktemp -d /tmp/jul-ga590.XXXXXX)
ARCH=arm64
gh release download v2.2.0 --repo victornife/jul \
  --pattern "*linux_${ARCH}_full.tar.gz*" \
  --pattern SHA256SUMS --dir "$WORK"
python3 -m venv "$WORK/venv"
"$WORK/venv/bin/pip" install -r scripts/ga-soak-requirements.txt
go build -o "$WORK/grpc-backend" scripts/grpc-echo-server.go
"$WORK/venv/bin/python" -m unittest discover -s scripts -p test_ga_soak.py -v
"$WORK/venv/bin/python" scripts/ga-soak.py --arch "$ARCH" \
  --package-directory "$WORK" --grpc-backend "$WORK/grpc-backend" \
  --seconds 120 --out "$WORK/preflight"
```

The harness reuses the release package verifier for checksums, native clean
identity, capabilities and both **binary** attestations. `gh` must be
authenticated for attestation retrieval. Inspect the short result and every
phase before using eight hours of runner time. Preflight failures remain in
their original directories; use a new directory after correcting a fixture.

Start the long run only with explicit host/time/resource authorisation:

```sh
systemd-run --user --unit=jul-ga590-8h \
  --setenv=PATH="$PATH" \
  --property=CPUQuota=200% --property=MemoryMax=2G \
  --property=MemorySwapMax=0 --property=TasksMax=256 \
  --property=WorkingDirectory="$(pwd)" \
  "$WORK/venv/bin/python" "$(pwd)/scripts/ga-soak.py" --arch "$ARCH" \
  --package-directory "$WORK" --grpc-backend "$WORK/grpc-backend" \
  --seconds 28800 --out "$WORK/eight-hour"
systemctl --user status jul-ga590-8h --no-pager
```

Use a unique unit name for each attempt. Verify `live.json` advances and test
the declared loopback listener. The host and user service manager must remain
running; WSL sleep/shutdown invalidates continuity. This procedure does not
alter sleep settings or automatically restart a failed process. Do not stop
an unrelated existing unit.
The explicit PATH is important when `gh` is installed outside the system
directories. If logout must not stop the user service manager, obtain approval
before enabling user lingering with `loginctl enable-linger`.

The sampler uses absolute ten-second deadlines so scrape work does not
accumulate in the cadence. The original #590 run predates that correction:
its count failure and separately authorised same-process observer remain in
[the completed review](reviews/2026-10-14-ga-soak-590-results.md).
Never change a threshold or silently overwrite the original verdict. A
supplement requires explicit authorisation, frozen source/process/clock
identity, separate raw records/digests and a documented impact review.

After eight measured hours plus quiescence/cleanup, inspect `result.json`,
`failure.json` if present, `digests.json`, and the unit's `Result`,
`ExecMainStatus` and `MemoryPeak`. A running service or a zero client error
count alone is not acceptance. Keep `private-runtime/` private; publish only
sanitised bounded measurements/digests. Follow the contract's reviewed
documentation/manifest/issue closure steps; the harness never promotes rows.

## Feature-specific Y1-08 and Y1-09 candidates

`scripts/feature-soak.py` supplies real-binary Linux workloads for the two
features whose long-running evidence is still open. Build the importer-enabled
binary once, then run each workload separately for at least one hour:

```sh
go build -tags importer -o /tmp/jul-feature-soak ./cmd/jul
python3 scripts/feature-soak.py zero-config --jul /tmp/jul-feature-soak \
  --seconds 3600 --out /tmp/jul-soak-zero-config
python3 scripts/feature-soak.py importer --jul /tmp/jul-feature-soak \
  --seconds 3600 --out /tmp/jul-soak-importer
```

- **Y1-08:** two live `jul run` processes serve a temporary static page and
  proxy a local backend under concurrent HTTP traffic. The same binary repeatedly
  lints a valid env-secret config and verifies a literal-token warning plus the
  strict/quiet refusal. The artifact records counts and both processes' RSS/FD
  samples and enforces generous growth bounds.
- **Y1-09:** each cycle invokes the importer on a clean single-file config and
  a blocking directive, checks the expected exit and assessment, lints both
  candidates, and requires byte-stable output hashes. This tests repeated CLI
  invocations, the released single-file path and safe manual-action behavior;
  it does not claim long-lived parser-process leak evidence, include traversal,
  or general NGINX equivalence.

The [feature soak workflow](../.github/workflows/feature-soak.yml) first runs a
20-second preflight, then runs two independent 3600-second jobs on Linux and
uploads `summary.json` and server logs. Its result is **candidate evidence**:
inspect the exact SHA, elapsed active workload, resource samples, failure
counts and artifacts before changing either feature's maturity or criterion 5.
Keep the artifact and a dated conclusion in [soak-evidence.md](soak-evidence.md)
and the [soak evidence directory](../soak-artifacts/README.md). A short preflight
or a long run of the generic Phase 2A profile does not qualify.

## Procedure A — 5-minute local validation

**Goal:** reproduce the CI release gate's scale locally before a real run.
**When:** before every version tag, after any reload-timeout, connection-pool,
or middleware/handler change.

```sh
make soak-manifest-init SCOPE=validation-5m
DIR=$(ls -td soak-artifacts/*-validation-5m | head -1)

FULL_TAGS="brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"
go build -tags "$FULL_TAGS" -o jul ./cmd/jul

go run scripts/burn-in-backend.go -port 8081 &
go run scripts/burn-in-backend.go -port 8082 &
go run scripts/burn-in-backend.go -unix /tmp/jul-burnin-current.sock &
go run scripts/burn-in-backend.go -port 8444 -tls &
go run scripts/stream-echo.go -port 55432 &
sleep 2
./jul -config scripts/burn-in/burn-in-current.toml > "$DIR/jul.log" 2>&1 &

go run scripts/burn-in-load.go -duration 5m -workers 32 -current \
  -health "http://127.0.0.1:8080/bounded/" | tee "$DIR/load-current.log"
go run scripts/burn-in-stream-load.go -duration 5m -workers 16 -target 127.0.0.1:15432 \
  | tee "$DIR/load-stream.log"
```

**Pass criteria:** `errors=0` / `HTTP 5xx = 0`; goroutine growth ≤ `4×workers+32`;
heap growth ≤ 64 MiB. See [Stability indicators](#stability-indicators) below
for what a failure looks like.

## Procedure B — 1-hour stability run

**Goal:** catch slow leaks a 5-minute run misses.
**When:** after any allocator/pooling change (cache, buffer pool), before a
minor release.

Same stack and commands as Procedure A, with `-duration 1h` on both load
generators. `scripts/burn-in/burn-in-current.toml` already includes the bounded/unlimited
resilience pools, so no second profile or port remapping is needed.


## Procedure C — final soak (≥24 hours)

**Goal:** the ADR-0005 release gate. Long enough for memory/goroutine/FD
trends, hundreds of config applies, and multi-hour stream/connection
accounting to become statistically meaningful.
**When:** before a GA declaration or a major version tag.

### Entry criteria

1. `main` green on every gate in this repo (`make ci-pr`, plus `-race` via
   `make test-race`) at the exact soak SHA.
2. Procedure 0 and Procedure A both pass at that SHA.
3. `soak-artifacts/<date>-final/MANIFEST.md` created
   (`make soak-manifest-init SCOPE=final`).
4. Retained metrics at ≤15s for the full run — not stdout tailing.
   `make soak-manifest-init SCOPE=final` starts the repository-owned
   collector ([`scripts/soak-scrape.go`](../scripts/soak-scrape.go)) against
   `JUL_METRICS_URL` automatically (export `SOAK_SCRAPE_BEARER` with the admin
   token when `/metrics` is authenticated). It timestamps every sample, records
   failed scrapes and gaps longer than twice the interval explicitly, flushes
   after every line, and writes a checksummed `metrics-manifest.json` on
   SIGTERM. A Prometheus server is an acceptable substitute if its TSDB
   snapshot is retained with the run.
5. RBAC, `[egress]`, `client_address`, and `backend_tls` all enabled for the
   run (i.e. run `scripts/burn-in/burn-in-current.toml`, not a single-feature profile alone),
   so the soak's evidence covers capabilities that have never been soaked.

### Workload

Run every scenario the profiles below cover, concurrently, for the same
≥24h window:

```sh
DIR=$(ls -td soak-artifacts/*-final | head -1)
FULL_TAGS="brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"
go build -tags "$FULL_TAGS" -o jul ./cmd/jul
cp scripts/burn-in/burn-in-current.toml "$DIR/"
git rev-parse HEAD > "$DIR/build-sha.txt"

# Backends
go run scripts/burn-in-backend.go -port 8081 &
go run scripts/burn-in-backend.go -port 8082 &
go run scripts/burn-in-backend.go -unix /tmp/jul-burnin-current.sock &
go run scripts/burn-in-backend.go -port 8444 -tls &
go run scripts/stream-echo.go -port 55432 &
sleep 2

# Server
./jul -config scripts/burn-in/burn-in-current.toml > "$DIR/jul.log" 2>&1 &

# Load: the v2.0.0-era consolidated profile, sustained
go run scripts/burn-in-load.go -duration 24h -workers 64 -current \
  -health "http://127.0.0.1:8080/bounded/" | tee "$DIR/load-current.log" &

# Load: L4 stream
go run scripts/burn-in-stream-load.go -duration 24h -workers 16 \
  -target 127.0.0.1:15432 | tee "$DIR/load-stream.log" &

# RBAC allow/deny probe, continuous
go run scripts/burn-in-load.go -duration 24h -workers 1 -rbac \
  -admin "https://127.0.0.1:9090" -health "http://127.0.0.1:8080/bounded/" \
  | tee "$DIR/rbac-probe.log" &

# Config-apply churn, continuous (requires config_authority = "managed",
# already set in scripts/burn-in/burn-in-current.toml)
go run scripts/burn-in-load.go -duration 24h -workers 1 -apply-churn \
  -applyEvery 5m -admin "https://127.0.0.1:9090" \
  -health "http://127.0.0.1:8080/bounded/" | tee "$DIR/apply-churn.log" &

# Fault injection, continuous: 5xx storms, slow responses, mid-body resets,
# malformed framing against /bounded/, plus a scheduled kill/restore cycle
# against each backend in turn (JUL-AUD-019)
go run scripts/burn-in-load.go -duration 24h -workers 4 -fault \
  -killEvery 10m -killFor 30s -health "http://127.0.0.1:8080/bounded/" \
  | tee "$DIR/fault.log" &
```

### Fault injection (required — see rationale below)

A clean-path 24-hour run proves memory/goroutine bounds but proves **nothing**
about the resilience capabilities (admission, retry, circuit) the run exists
to certify. `-fault` (added to the workload above) automates the request-path
and backend-outage fault classes continuously for the whole run; the
remaining rows are host-level conditions `-fault` cannot reach from inside the
process and must still be scheduled manually, logged into `$DIR/MANIFEST.md`'s
event log with a UTC timestamp:

| Fault | How |
| --- | --- |
| Backend 5xx storm, mid-body reset, malformed framing, slow response | Automated by `-fault` in the workload above — no manual step |
| Backend kill/restore | Automated by `-fault`'s scheduled kill/restore cycle (`-killEvery`/`-killFor`) — no manual step; for a true process-level kill instead of the in-process kill-switch, `kill` one `burn-in-backend.go` instance for 1–2 minutes and restart it on the same port |
| DNS failure | `scripts/fault-evidence.sh dns` — an isolated resolver on 127.0.0.1:53 inside a private user+network+mount namespace (never the host resolver, never `/etc/hosts`); see [Focused host-fault evidence](#focused-host-fault-evidence-422) |
| FD-limit reduction | `scripts/fault-evidence.sh fd` — a fresh `jul` under `prlimit --nofile=256:256` |
| Disk pressure | `scripts/fault-evidence.sh disk` — cache, logs, config and history on a private size-bounded tmpfs; never fill the host filesystem |
| cgroup CPU/memory constraint | `scripts/fault-evidence.sh cpu` / `mem` — a transient `systemd-run --user --scope` whose `CPUQuota` / `MemoryHigh` are changed live |
| Admin op during apply | Send a deliberately invalid config via a one-off `curl` with a broken TOML body mid-run; confirm the live config is unaffected |

Do not add fault modes beyond this table "for completeness" — each one must
map to a documented recovery behavior in the exit criteria below, or it is
noise a reviewer has to explain away.

> **Expect a high error rate while `-fault` is running against a small
> (two-backend) pool.** If both backends happen to be marked down at the same
> moment (reset/malformed errors and the kill cycle are independent and can
> overlap), the pool has zero healthy backends and every request fast-fails
> with 503 until one recovers. That is the circuit breaker and admission
> control doing their job, not a regression — see the exit criteria's
> distinction between an *expected* fault-window failure and an *unexplained*
> one.

### Observability

Scrape `/metrics` at ≤15s (entry criterion 4; `scripts/soak-scrape.go`
retains every `jul_*`, `process_*` and selected `go_*` family by default, with
histogram buckets dropped unless `-buckets`). At minimum retain:
`jul_http_requests_total`, `jul_http_request_duration_seconds`,
`jul_upstream_active_requests`, `jul_upstream_pending_requests`,
`jul_upstream_admission_rejected_total`, `jul_upstream_circuit_state`,
`jul_upstream_circuit_transitions_total`, `jul_upstream_retry_attempts_total`,
`jul_upstream_retry_budget_denied_total`,
`jul_cache_bytes`, `jul_cache_max_bytes`, `jul_cache_entries`,
`jul_cache_evictions_total` (JUL-AUD-005), `jul_cache_events_total`,
`jul_reload_total`, `jul_reload_duration_seconds`, `jul_reload_in_progress`,
`jul_reload_timeout_total`, `jul_managed_apply_finalized_total`,
`jul_managed_apply_finalization_errors_total`, `jul_transport_retired_total`,
`jul_plugin_invocations_total`, `jul_plugin_panics_total`,
`jul_stream_active_conns`, `jul_stream_udp_sessions_evicted_total`,
`jul_mtls_handshakes_total`, `jul_waf_events_total`, `jul_egress_decisions_total`,
`jul_client_addr_derivations_total`, plus `go_goroutines`, `go_memstats_*`,
`process_resident_memory_bytes`, `process_open_fds`, `process_cpu_seconds_total`.

Capture heap and goroutine pprof profiles at T0, T+2h, T+12h, T+24h into
`$DIR/`:

```sh
for suffix in T0 T2h T12h T24h; do   # run at the appropriate wall-clock time
  curl -sk -H "Authorization: Bearer <admin-role-token>" \
    "https://127.0.0.1:9090/debug/pprof/heap?debug=1" -o "$DIR/heap-$suffix.out"
  curl -sk -H "Authorization: Bearer <admin-role-token>" \
    "https://127.0.0.1:9090/debug/pprof/goroutine?debug=1" -o "$DIR/goroutine-$suffix.out"
done
```

### Stability indicators

| Symptom | Signal |
| --- | --- |
| Memory leak | `process_resident_memory_bytes`/heap rising monotonically after a 2h warm-up, tracking cumulative requests rather than concurrency |
| Goroutine leak | `go_goroutines` trending with cumulative load rather than concurrency |
| FD/socket leak | `process_open_fds` not returning to baseline at a load pause |
| Admission-slot leak | `jul_upstream_active_requests` floor creeping upward across hours |
| Queue unboundedness | any `jul_upstream_pending_requests` excursion above configured `max_pending_requests` |
| Cache runaway | occupancy gauge exceeding configured max, or the disk tier growing without eviction |
| Reload instability | `jul_reload_duration_seconds` p95 drifting upward across applies, or any `jul_reload_timeout_total`/`jul_managed_apply_finalization_errors_total` increment |
| Drain failure | any `jul_transport_retired_total{mode="forced"}` |

### Exit criteria

1. ≥24h continuous, single process, no unplanned restart.
2. Zero unexplained client errors — every 4xx/5xx attributable to an injected
   fault or an expected policy decision (429/403).
3. RSS/heap plateau: last-6h slope ≤ +1%/h, absolute growth after warm-up
   ≤ 64 MiB.
4. `go_goroutines` end-of-run within the bounded gate (`≤ 4×workers+32`) of
   the post-warm-up baseline.
5. `process_open_fds` returns to within 5% of baseline at each load pause.
6. `jul_upstream_active_requests` reaches exactly 0 at every load pause.
7. `jul_upstream_pending_requests` never exceeds configuration.
8. Cache occupancy never exceeds configured maxima; the disk tier
   demonstrably evicts.
9. `-apply-churn` accumulates ≥200 successful applies;
   `jul_reload_timeout_total` = 0; `jul_managed_apply_finalization_errors_total` = 0;
   `jul_transport_retired_total{mode="forced"}` = 0.
10. `-rbac` probe reports `violations=0` for the whole run.
11. Every injected fault produced the expected behavior (circuit opened,
    budget denied, degraded response, or a clean 4xx) **and** full recovery
    afterward.
12. Zero `jul_plugin_panics_total`.
13. Zero secret values in any retained log or artifact (`grep` the directory
    before committing anything).

### After the run

1. Stop the collector (`kill -TERM $(cat "$DIR/scrape.pid")`), attach
   `go run scripts/soak-scrape.go -summarize "$DIR/metrics" > "$DIR/metrics-summary.md"`,
   and fill in the remaining sections of `$DIR/MANIFEST.md` (event log, metric
   snapshot location, exit-criteria table, conclusion).
2. Append a dated entry to [soak-evidence.md](soak-evidence.md) linking to
   `$DIR/`.
3. If any exit criterion failed, file it as a focused issue with exact
   reproduction before considering the release — do not weaken the criterion
   to make the run "pass" (see ADR 0017 Amendment 4 for the precedent: when an
   acceptance criterion proved unachievable by design, the criterion was
   amended in public with reasoning, not the measurement).

## Focused host-fault evidence (#422)

Host-level faults are exercised in short dedicated runs, each on a fresh Jul
process with its own evidence directory, rather than folded into the 24-hour
soak. `scripts/fault-evidence.sh <profile>` builds a full-tag `jul` plus the
helpers (`scripts/fault-backend.go`, `scripts/fault-load.go`,
`scripts/fault-dnsd.go`, `scripts/soak-scrape.go`), writes
`soak-artifacts/<date>-fault-<profile>/` and refuses to overwrite it.

| Profile | Isolation | What it does |
| --- | --- | --- |
| `dns` | `unshare --user --map-root-user --net --mount`; `/etc/resolv.conf` bind-mounted inside the namespace only | DNS-discovered pool; membership grow, then SERVFAIL, dropped queries (timeouts) and NXDOMAIN for a phase each, then recovery to a changed answer |
| `fd` | `prlimit --nofile=256:256` on the Jul process | baseline, then 400 held idle connections plus fresh-connection load, then recovery |
| `cpu` | transient `systemd-run --user --scope` | unconstrained baseline, `CPUQuota=20%` with SIGHUP reload and health probes, quota lifted live, SIGTERM under quota |
| `mem` | transient `systemd-run --user --scope`, `MemoryMax=192M`, swap 0 | 64 MB memory cache filled within budget, then `MemoryHigh` lowered live below the working set, then restored |
| `disk` | `unshare --user --map-root-user --mount`; private 48 MiB tmpfs | disk cache tier, access and audit logs, managed config and history on the tmpfs; fill, near-full, full, managed apply while full, recovery, restart rehydration |
| `storage` (#437) | `unshare --user --map-root-user --mount`; private 48 MiB tmpfs | the #422 exploratory exhaustion (access log on its default 100 MB rotation) with `GET /api/stats` sampled every 0.5 s into `storage-headroom.jsonl`; records each category's state transitions (`storage-transitions.txt`), clears pressure by truncating the access log, restarts, and checks that the tmpfs path never appears in the API, `jul_storage_bytes` or any sample |

Each directory holds `MANIFEST.md` (Jul SHA, harness SHA, limits, workload,
isolation), `jul.toml`, `events.log.gz` (UTC-stamped phases and observations;
every `*.log` is gzip-compressed once the run's helpers have stopped),
per-second client results `load-*.jsonl`, the retained 5-second metrics series
with its checksummed manifest and summary, `/proc` and cgroup snapshots, and
`SHA256SUMS`. `FAULT_SCALE` shortens phases for a dry run; recorded evidence
uses the default. Results are analysed in [soak-evidence.md](soak-evidence.md).

## Interpreting a failure

| Failure mode | Likely cause | Action |
| --- | --- | --- |
| `errors > 0` / `HTTP 5xx > 0` (unexpected) | Handler panic, connection reset, backend failure | Check `jul.log` for a stack trace |
| Goroutine growth beyond bound | Leak in handler, middleware, or connection pool | Compare `goroutine-T0.out` vs the latest capture |
| Heap growth beyond bound | Object retention (cache, buffer pool, session table) | Compare `heap-T0.out` vs the latest capture; check `jul_cache_bytes` |
| Process exits early | Critical bug (panic, deadlock) | Full stack trace in `jul.log`; release blocker |
| `-rbac` reports violations | A permission boundary regressed | Reproduce with a single `curl` against the failing check in the log |
| `-apply-churn` failures | Config-apply/reload regression, or the profile drifted from what `adopt-external` expects | Reproduce manually: `curl` the same `/api/v1/config` → `/api/v1/config/apply` sequence and inspect the error body |

## Related documents

- [soak-evidence.md](soak-evidence.md) — dated run log and artifact links
- [soak-artifacts/README.md](../soak-artifacts/README.md) — the evidence
  retention convention (JUL-AUD-018)
- [Historical pre-soak audit](audit/old/2026-09-16-pre-soak-readiness-audit.md) —
  the audit that identified this document's prior drift from the actual
  harness (JUL-AUD-006) and the full proposed soak plan this page implements
- [ADR 0005](adr/0005-soak-post-ga-gate.md) — why soak is a post-GA gate
