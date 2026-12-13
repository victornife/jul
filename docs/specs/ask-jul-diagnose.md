# Ask Jul read-only route/upstream diagnosis (#792): design and acceptance

**Status: design, fixture and acceptance only. Not authorized for
implementation or deployment evidence.** #792 may consume deployment
evidence only after the #797 Release 1 record and a #62/#113 decision covering
the evidence source, permissions, outbound contract, budgets and pilot below.
This document is the exact scope proposed for that decision.

Related: [Release 1 decision](ask-jul-release1.md),
[Release 1 ledger](../reviews/2026-12-13-797-release1-ledger.md),
[#787 baseline](../reviews/2026-12-10-787-first-proxy-baseline.md),
[ADR 0014](../adr/0014-operability-surfaces.md).

## Question and boundary

One operator question on the pinned #787 fixture:

> Why did this request go to the wrong upstream, or fail on the intended route?

Jul owns the evidence, permissions, the simulation, the conclusion and the next
check. The diagnosis works with Ask Jul's provider disabled or absent. When
provider help is approved, the model only explains a finding that Jul has
already produced. It never collects evidence, chooses sources or decides the
conclusion. Nothing in this tranche writes configuration, reloads, restarts or
changes traffic.

## Fixture and ground truth

The fixture reuses [examples/ask-jul-baseline](../../examples/ask-jul-baseline/)
unchanged and adds a lab-only overlay and machine-readable ground truth in
[diagnose/](../../examples/ask-jul-baseline/diagnose/). The runnable oracle is
`scripts/askjul-diagnose-fixture.py`:

```bash
python3 scripts/askjul-diagnose-fixture.py --jul /path/to/extracted/jul \
  --evidence /tmp/diagnose-native.json
```

It uses loopback ports 18081–18083 and 18090 in a disposable `0700`
directory, generates per-run tokens that are never written to disk, contacts no
provider and exits non-zero on any mismatch. It stops without starting anything
if a port already has a listener.

| Scenario | Serving | On disk | Request | Observed | Simulated | Expected finding |
| --- | --- | --- | --- | --- | --- | --- |
| S1 wrong route | `jul.toml` | `jul.toml` | `diag-s1-wrong-route` | 200 `PORTAL-FALLBACK` | exact `/api/` → 18082 | `route.unexpected_selection` |
| S4a no observation | `jul.toml` | `jul.toml` | never sent | none | exact `/api/` → 18082 | `evidence.observation_unavailable` (unknown) |
| S3 file ≠ active | `jul.toml` | `fixed.toml` | `diag-s3-divergence` | 200 `PORTAL-FALLBACK` | prefix `/api/` → 18083 (from disk) | `config.file_active_divergence` |
| S3b after reload | `fixed.toml` | `fixed.toml` | `diag-s3b-after-reload` | 200 `API-EXPECTED` | prefix `/api/` → 18083 | none |
| S2 upstream error | `fixed.toml`, 18083 stopped | `fixed.toml` | `diag-s2-upstream-error` | 502, `upstream_connect_failed` | prefix `/api/` → 18083 | `upstream.error_observed` |
| S4b stale after restart | `fixed.toml` (new boot) | `fixed.toml` | `diag-s2-upstream-error` | not in tail; still in the file sink | — | `evidence.stale_generation` |

Recorded runs at `5cce608e`, linux/arm64:
[Full](../reviews/evidence/2026-12-13-792-diagnose-fixture/native-linux-arm64-full-5cce608e.json)
and [Lean](../reviews/evidence/2026-12-13-792-diagnose-fixture/native-linux-arm64-lean-5cce608e.json),
6/6 scenarios and the permission matrix, about 0.6 s each. The native owners
below exist in both profiles.

## Evidence owners

| Fact | Owner | Surface | Permission | Notes |
| --- | --- | --- | --- | --- |
| Local file parses and validates | `config.Parse`, validator | `jul check`, `jul doctor --json` | local file read | Doctor emits versioned checks (`schema_version`, `code`, `status`, `evidence`, `remediation`) |
| Simulated match | `router.Explain` via `testRoute` | `POST /api/v1/routes/test`, Console route tester | `config:write` | Simulates the **source file** (`LoadConfig`), see G1 |
| Serving generation | live snapshot | `GET /api/v1/status` `serving_version`, `boot_id` | `status:read` | `ev1:` HMAC form |
| Persisted / drift | authority state | `GET /api/v1/status`, `/api/v1/config` | `status:read`, `config:read` | Managed authority only, see G4 |
| Observed outcome | `middleware.AccessRecord` | Log tail `GET /api/observability/logs` (512-entry ring, process-local) | `observability:read` | `request_id`, `status`, `upstream_reason`, `time`, redacted path |
| Observed outcome (file) | access-log JSON file sink | `[observability.access_log]` with `sinks=["file"]`, `format="json"` | local file read | Survives restart; has no boot or generation |
| Upstream error class | `upstream.ClassifyAttemptError` | `upstream_reason` on the access record | as above | Closed taxonomy in `internal/upstream/reason.go` |
| Request reference | `middleware.RequestID` | `X-Request-ID` (client value kept if a single token ≤128 bytes) | none | Echoed on the response |

Rejected as correlation sources: `/api/observability/requests` (no request ID
or upstream reason), `/api/observability/failing-routes` (aggregated by path),
and free-text `jul.log` parsing (unstructured, not a contract).

## Gaps found by the native rehearsal

| ID | Finding | Effect on #792 |
| --- | --- | --- |
| G1 | The route tester and `/api/v1/config/export` read the configuration **source**, not the serving snapshot. [console.md](../console.md#route-tester) says "running configuration". In file-owned mode, an edited but unreloaded file is what the tester simulates (S3). | Console diagnosis must simulate the live snapshot, the existing owner of `serving_version`. The docs or the tester need a follow-up. |
| G2 | The tester's `base_version` is a canonical digest. Status reports an `ev1:` HMAC. The two cannot be compared. | The finding must carry the serving version from the same snapshot it simulated. |
| G3 | The access record has no route, upstream name or generation. | Route attribution is a simulation joined to an observation. The conclusion must say so and must not claim the record names the route. |
| G4 | File-owned status reports `file_owned_clean` while the file differs from what is serving (S3). | Divergence is detected only by comparing a disk simulation with a serving simulation, never from status alone. |
| G5 | The route tester requires `config:write` for a read-only simulation. A `status:read` + `observability:read` reader receives 403. | The diagnose permission must not require write. Proposal below. |
| G6 | The CLI has no route simulation for a local file. | The CLI path adds one, reusing `router.Explain` on the explicitly selected file. |
| G7 | The tail has no server-side request-ID filter and no generation. A reload inside one boot is invisible to it. | Correlation must bound time to after the current serving generation was activated, or return unknown. |
| G8 | The tail's `host` drops the port (`127.0.0.1`), while the file sink keeps it (`127.0.0.1:18081`). | With more than one listener for one host name, the tail cannot attribute the listener; return unknown. |

## Source comparison

| | Structured tail (recommended) | Scoped JSON file adapter (CLI only) |
| --- | --- | --- |
| Source | `LogTail` behind `/api/observability/logs` | Operator-selected access-log file in JSON format |
| Correlation | Exact `request_id`, same `boot_id` | Exact `request_id`; boot and generation unknown |
| Freshness | Process-local, last 512 records | Whatever the file retains |
| Permission | `observability:read` | Local file read by the invoking user |
| Ambiguity | More than one match → unknown | More than one match, or rotation mid-read → unknown |
| Budget | 1 request, ≤512 records, ≤1 MiB, 2 s | Last ≤8 MiB of the file, ≤10,000 lines, 2 s |
| Generation | Current boot; after-reload bound needs G7 | Not attributable; may support a conclusion only when the operator confirms the file is from the current run |

**Recommendation.** Use the structured tail in Console and in the remote CLI. Use the file
adapter only for an explicitly selected local file, and label its result
`observed_unattributed` unless the operator confirms the run. Both sources
feed one finding contract. Neither source is ever sent to a provider.

**Correlation rule.** The operator supplies a request reference. Jul never
sends, repeats or replays traffic. When no reference exists, the finding's next
check gives the operator a copyable request with a fresh `X-Request-ID`, for
`GET` and `HEAD` only. For any other method, the operator gets the header to
add to their own client. A record correlates only when all of these hold:

- it is the only match for the reference;
- it matches the method, path and host (the tail strips the port, so with more
  than one listener for the same host name the listener is unattributable);
- it was produced in the current boot;
- it is newer than the activation of the current serving generation (G7).

Otherwise the result is unknown and names the next deterministic check.
Concurrency is one diagnosis per principal. Cancellation stops before the next
read and reports which reads completed.

The operator also states the **intended target** (for example "the API
upstream"). A conclusion other than unknown requires the simulation and the
observation to agree. For example, the observed response must come from the
simulated target. Disagreement without a disk/serving explanation is
`evidence.inconsistent`.

## Finding contract (draft `jul.diagnosis.v1`)

One versioned object, produced by Jul, rendered by both CLI (`--json` and text)
and Console, and consumed unchanged by #793, #794, #795 and #804 through their
own authority.

```json
{
  "schema": "jul.diagnosis.v1",
  "code": "route.unexpected_selection",
  "conclusion": "likely",
  "summary": "GET /api/ on 127.0.0.1:18081 selects the exact location /api/, which proxies to http://127.0.0.1:18082.",
  "scope": {"listen": "127.0.0.1:18081", "method": "GET", "path": "/api/", "intended_target": "http://127.0.0.1:18083"},
  "target": {"kind": "serving", "serving_version": "ev1:…", "boot_id": "…"},
  "evidence": [
    {"type": "simulated", "source": "router.explain", "against": "serving", "selected": {"match_type": "exact", "match": "/api/", "target": "http://127.0.0.1:18082"}, "candidates": 1},
    {"type": "observed", "source": "access_log.tail", "request_id": "diag-s1-wrong-route", "status": 200, "upstream_reason": null, "time": "…"}
  ],
  "freshness": {"observed_at": "…", "generation_activated_at": "…", "state": "current"},
  "provenance": {"producer": "jul", "build": "v…", "evidence_reads": 2, "provider": "not_used"},
  "next_check": {"native": "POST /api/v1/routes/test", "cli": "jul routes test …", "docs": "docs/config-reference.md#location-matching"}
}
```

| Code | When | Conclusion |
| --- | --- | --- |
| `route.unexpected_selection` | Simulation selects a location whose target differs from the operator's stated intended target, and the observation agrees with the simulation | `likely` (simulation + observation) |
| `upstream.error_observed` | Simulation selects the intended target, and the correlated record has an `upstream_reason` | `observed` |
| `config.file_active_divergence` | Disk and serving simulations disagree for the request | `observed` |
| `evidence.observation_unavailable` | Valid simulation, no correlated record | `unknown` |
| `evidence.stale_generation` | Reference predates the current boot or generation | `unknown` |
| `evidence.ambiguous` | More than one record, or a method, path or host mismatch | `unknown` |
| `evidence.inconsistent` | Simulation and observation disagree with no disk/serving explanation | `unknown` |
| `evidence.malformed` | Source unreadable or records invalid | `unknown` |
| `evidence.permission_denied` | A required native permission is missing | `unknown` |
| `evidence.limit_reached` | Byte, record, duration or concurrency budget hit | `unknown` |
| `target.mismatch` | Supplied version or boot does not match the target | `unknown` |

`conclusion` is closed: `observed`, `likely`, `unknown`. An unknown finding
always names a native next check.

## Permissions and data

- **Native first.** Diagnosis needs `status:read` and `observability:read`.
  Simulating the serving snapshot is proposed under `status:read`, or a new
  `diagnose:read`. Either way it must not require `config:write` (G5). The
  existing tester's permission is unchanged.
- **Independent of provider permission.** `ask:use` never grants evidence, and
  evidence permission never grants provider use.
- **Local only.** Raw configuration, log lines, credentials, headers, bodies
  and arbitrary files stay in authorized local views and are never placed in a
  finding.
- **Provider assistance (separately gated).** If approved, only a separate
  `provider_view` is shareable. Jul builds it from closed fields only:
  - `code` and `conclusion`;
  - the scope method and path;
  - `selected.match_type`;
  - a templated sentence that interpolates nothing else.

  The human `summary`, listener addresses, targets, versions, request IDs and
  times are never shared. The serialized payload is tested with canary values
  for each withheld field. Sharing uses the Release 1 preview-and-confirm flow.
  The approval token is invalidated when the finding, target, serving version or
  permission changes. Tests use a deterministic fake provider.
- **Absent or disabled builds.** Diagnosis does not depend on the `askjul` tag,
  because every owner above exists in Lean. Without it, only provider
  explanation is absent.

## Acceptance matrix

Written before implementation. Each row is a test on the fixture with the
provider disabled unless stated otherwise.

| # | Case | Expected |
| --- | --- | --- |
| A1 | Wrong route (S1) | `route.unexpected_selection`, `likely`, next check names the exact location |
| A2 | Intended route, correlated upstream error (S2) | `upstream.error_observed` with `upstream_connect_failed` |
| A3 | File ≠ active (S3) | `config.file_active_divergence`; serving simulation used for the observation |
| A4 | Valid simulation, no observation (S4a) | `evidence.observation_unavailable`; next check: repeat with a fresh request ID |
| A5 | Stale reference after restart (S4b) | `evidence.stale_generation` |
| A6 | Reference older than a reload within one boot | `evidence.stale_generation` |
| A7 | Duplicate request ID in the source | `evidence.ambiguous` |
| A8 | Malformed or truncated JSON file | `evidence.malformed`; no partial conclusion |
| A9 | Access log disabled | `evidence.observation_unavailable` naming the config field |
| A10 | Wrong target or supplied version | `target.mismatch` |
| A11 | Missing `observability:read` | `evidence.permission_denied`; simulation still shown if permitted |
| A12 | `ask:use` only | No evidence read |
| A13 | Cancellation mid-read | Reports completed reads; no finding |
| A14 | Byte, record, time or concurrency limit | `evidence.limit_reached` |
| A15 | Lean build, no `askjul` tag | Diagnosis available; provider explanation absent |
| A16 | Provider configured, not confirmed | Nothing sent; finding identical |
| A17 | Provider confirmed, then serving version changes | Approval rejected; new preview required |
| A18 | CLI and Console on the same fixture state | Byte-identical finding JSON except presentation |
| A19 | Native regression | `jul check`, route tester, SIGHUP reload, status and the four fixture markers unchanged |
| A20 | Same request ID, method and path on another host | `evidence.ambiguous` |
| A21 | Simulation and observation disagree, no divergence (exact `/api/` → 18083 but `PORTAL-FALLBACK` observed) | `evidence.inconsistent` |
| A22 | Upstream error while the simulation selects an unintended target | `route.unexpected_selection`, not `upstream.error_observed` |
| A23 | Provider payload with canary listener, target, version, request ID and summary | None of the canaries appear in the captured request |
| A24 | No request reference | Next check offers a copyable `GET`/`HEAD` request; Jul sends nothing |

## Native comparison (maintainer rehearsal)

This rehearsal is not operator evidence. Reaching the right next check
with native tools on this fixture took six to nine reads per scenario:
response, request ID, status, tail, route tester and, for S3, the file on disk.
The friction observed:

- A reader cannot run the route tester (G5).
- Status says "clean" during divergence (G4).
- The tester silently uses the file (G1).
- The two version identities cannot be compared (G2).
- The CLI has no route simulation (G6).

The #792 target is one command or panel to the same next check, with the same
correctness as the oracle script. Fresh-operator timing waits for authorized
sessions.

## Decision request for #62 / #113

Select #792 for implementation with this exact scope:

1. **Evidence sources:** the log tail via `observability:read`, status via
   `status:read`, the serving snapshot for simulation, and an explicitly
   selected local JSON access-log file in the CLI only.
2. **Permissions:** a read-only simulation permission that does not require
   `config:write` (G5); no change to the existing tester.
3. **Outbound contract:** none by default; provider explanation limited to the
   allowlist above and the Release 1 consent flow, gated on #797.
4. **Budgets:** as in the source comparison table.
5. **Pilot:** the #787 fixture only, with no deployment data, until #797 Release 1
   is recorded.
6. **Follow-ups outside this scope:** G1 (tester source versus docs), G3 (route
   and generation on the access record) and G4 (file-owned divergence in
   status), each under its own issue.

Rejected options: correlating through request samples or failing-route
aggregates; parsing free-text server logs; letting the provider choose sources;
reusing `config:write` for read-only diagnosis; Jul replaying requests to
obtain evidence (unsafe for non-idempotent methods); sharing the human summary
with a provider.
