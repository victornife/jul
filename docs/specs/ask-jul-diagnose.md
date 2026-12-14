# Ask Jul read-only route/upstream diagnosis (#792): design and acceptance

**Status: Tranche 1 lab pilot implemented, pending review.** The
[#62 GO](https://github.com/victornife/jul/issues/62#issuecomment-7679298203)
selected the read-only, provider-off, disposable-fixture pilot in the
[decision request](#decision-request-for-62--113) below, under the #113 slot.
[Pilot implementation](#pilot-implementation-tranche-1) records what shipped
and which test proves each acceptance row. Upstream attribution (G3) changes
the runtime evidence contract. It needs its own recorded decision before
implementation. Deployment evidence remains gated by #797.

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

Each scenario is classified under two source profiles:

- **Tail** is the recommended product source. The access record correlates the
  request and carries `status` and `upstream_reason`, but it names no route or
  upstream (G3), so it never establishes which target handled the request.
- **Tail + fixture marker** is lab-only. The fixture upstreams return a body
  marker that stands in for a target-identifying source Jul does not have
  yet. A response that Jul generates itself, such as a 502, has no marker and
  establishes nothing.

| Scenario | Serving | On disk | Request | Tail record | Response (lab) | Serving simulation | Finding: tail | Finding: tail + marker |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| S1 wrong route | `jul.toml` | `jul.toml` | `diag-s1-wrong-route` | 200 | 200 `PORTAL-FALLBACK` | exact `/api/` → 18082 | `evidence.target_unattributed` | `route.unexpected_selection` |
| S4a no observation | `jul.toml` | `jul.toml` | never sent | none | — | exact `/api/` → 18082 | `evidence.observation_unavailable` | same |
| S3 file ≠ active | `jul.toml` | `fixed.toml` | `diag-s3-divergence` | 200 | 200 `PORTAL-FALLBACK` | exact `/api/` → 18082; disk: prefix `/api/` → 18083 | `config.file_active_divergence` | same |
| S3b after reload | `fixed.toml` | `fixed.toml` | `diag-s3b-after-reload` | 200 | 200 `API-EXPECTED` | prefix `/api/` → 18083 | `evidence.target_unattributed` | none |
| S2 upstream error | `fixed.toml`, 18083 stopped | `fixed.toml` | `diag-s2-upstream-error` | 502, `upstream_connect_failed` | 502, no marker | prefix `/api/` → 18083 | `evidence.target_unattributed` | same |
| S4b stale after restart | `fixed.toml` (new boot) | `fixed.toml` | `diag-s2-upstream-error` | not in tail; still in the file sink | — | prefix `/api/` → 18083 | `evidence.stale_generation` | same |

No fixture scenario reaches `upstream.error_observed`: neither source names
the upstream that a failed request attempted. That code becomes reachable only
with a target-identifying source (G3). Until then, the oracle self-test covers
its rule with a synthetic record that names the target.

Recorded runs at `5cce608e`, linux/arm64:
[Full](../reviews/evidence/2026-12-13-792-diagnose-fixture/native-linux-arm64-full-5cce608e.json)
and [Lean](../reviews/evidence/2026-12-13-792-diagnose-fixture/native-linux-arm64-lean-5cce608e.json),
6/6 scenarios under both source profiles and the permission matrix, about
0.6 s each. `python3 scripts/askjul-diagnose-fixture.py --self-test` checks the
classifier against 20 counterexamples, including a 200 response with a 502
record and an absent marker. The native owners
below exist in both profiles.

## Evidence owners

| Fact | Owner | Surface | Permission | Notes |
| --- | --- | --- | --- | --- |
| Local file parses and validates | `config.Parse`, validator | `jul check`, `jul doctor --json` | local file read | Doctor emits versioned checks (`schema_version`, `code`, `status`, `evidence`, `remediation`) |
| Simulated match | `router.Explain` via `testRoute` | `POST /api/v1/routes/test`, Console route tester | `config:write` | Simulates the **source file** (`LoadConfig`), see G1 |
| Serving generation | live snapshot | `jul status`, `GET /api/v1/status` `serving_version`, `boot_id` | `status:read` | `ev1:` HMAC form |
| Persisted / drift | authority state | `GET /api/v1/status`, `/api/v1/config` | `status:read`, `config:read` | Managed authority only, see G4 |
| Observed outcome | `middleware.AccessRecord` | Log tail `GET /api/observability/logs` (512-entry ring, process-local) | `observability:read` | `request_id`, `status`, `upstream_reason`, `time`, redacted path. **No route, upstream or generation** (G3) |
| Observed outcome (file) | access-log JSON file sink | `[observability.access_log]` with `sinks=["file"]`, `format="json"` | local file read | Survives restart; has no boot or generation |
| Upstream error class | `upstream.ClassifyAttemptError` | `upstream_reason` on the access record | as above | Closed taxonomy in `internal/upstream/reason.go`. Says an upstream call failed, not which upstream |
| Request reference | `middleware.RequestID` | `X-Request-ID` (client value kept if a single token ≤128 bytes) | none | Echoed on the response and forwarded to the upstream |

Rejected as correlation sources: `/api/observability/requests` (no request ID
or upstream reason), `/api/observability/failing-routes` (aggregated by path),
and free-text `jul.log` parsing (unstructured, not a contract).

## Gaps found by the native rehearsal

| ID | Finding | Effect on #792 |
| --- | --- | --- |
| G1 | The route tester and `/api/v1/config/export` read the configuration **source**, not the serving snapshot. [console.md](../console.md#route-tester) says "running configuration". In file-owned mode, an edited but unreloaded file is what the tester simulates (S3). | Console diagnosis must simulate the live snapshot, the existing owner of `serving_version`. The docs or the tester need a follow-up. |
| G2 | The tester's `base_version` is a canonical digest. Status reports an `ev1:` HMAC. The two cannot be compared. | The finding must carry the serving version from the same snapshot it simulated. |
| G3 | The access record has no route, upstream name or generation. | With the tail alone, Jul cannot establish which target handled a request. `route.unexpected_selection` and `upstream.error_observed` need a target-identifying source; until one exists, the finding is `evidence.target_unattributed` (unknown) with the simulation and the observed outcome as separate evidence. |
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
| Generation | Current boot; after-reload bound needs G7 | Not attributable |
| Establishes target | No (G3) | No |

**Recommendation.** Use the structured tail in Console and in the remote CLI.
The local file adapter stays out of the pilot until it can establish boot and
generation. If it is added later, its records are always unattributed, and an
operator's statement about which run produced the file does not change that.
Both sources feed one finding contract. Neither source is ever sent to a
provider.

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
upstream"). Classification applies these rules in order:

1. Every correlated observation has a status, and all available observations
   agree on every fact they share. A 200 response joined to a 502 record is
   `evidence.inconsistent`.
2. A fact a source does not carry is never agreement. Only a source that names
   the target can establish it. An absent marker, a Jul-generated error body,
   or an `upstream_reason` with no upstream name establishes no target.
3. An established target that differs from the serving simulation is
   `evidence.inconsistent`.
4. Two valid simulations, disk and serving, that differ are
   `config.file_active_divergence`. This needs no observed target and no
   request record. It applies only when an authorized read-only disk
   simulation exists, which the tail-only pilot does not have (A3). If either
   simulation is empty or failed, the finding is `evidence.malformed`, never
   divergence.
5. With no established target, the finding is `evidence.target_unattributed`.
   It reports the serving simulation and the observed outcome as separate
   evidence, plus whether the simulation matches the intended target.
6. Only with an established target that agrees with the simulation can the
   finding be `route.unexpected_selection` or `upstream.error_observed`.

## Finding contract (draft `jul.diagnosis.v1`)

One versioned object, produced by Jul, rendered by both CLI (`--json` and text)
and Console, and consumed unchanged by #793, #794, #795 and #804 through their
own authority. The example is S1 with the product source (the tail).

```json
{
  "schema": "jul.diagnosis.v1",
  "code": "evidence.target_unattributed",
  "conclusion": "unknown",
  "summary": "Request diag-s1-wrong-route returned 200. The serving configuration selects the exact location /api/, which proxies to http://127.0.0.1:18082, not the intended target. No available source shows which upstream answered.",
  "scope": {"listen": "127.0.0.1:18081", "method": "GET", "path": "/api/", "intended_target": "http://127.0.0.1:18083"},
  "simulation": {"intent": "differs"},
  "target": {"kind": "serving", "serving_version": "ev1:…", "boot_id": "…"},
  "evidence": [
    {"type": "simulated", "source": "router.explain", "against": "serving", "selected": {"match_type": "exact", "match": "/api/", "target": "http://127.0.0.1:18082"}, "candidates": 1},
    {"type": "observed", "source": "access_log.tail", "request_id": "diag-s1-wrong-route", "status": 200, "upstream_reason": null, "time": "…"}
  ],
  "freshness": {"observed_at": "…", "generation_activated_at": "…", "state": "current"},
  "provenance": {"producer": "jul", "build": "v…", "evidence_reads": 2, "provider": "not_used"},
  "next_check": {
    "confirm": "check 127.0.0.1:18082's own log for X-Request-ID diag-s1-wrong-route",
    "jul": [{"cli": "jul status --json", "api": "GET /api/v1/status", "permission": "status:read", "purpose": "compare serving_version and boot_id with target"}],
    "docs": "docs/configuration.md#serverslocations"
  }
}
```

| Code | When | Conclusion |
| --- | --- | --- |
| `route.unexpected_selection` | A source **names the target**, it agrees with the serving simulation, and that target differs from the intended target | `likely` (simulation + observed target) |
| `route.indeterminate` | The serving simulation visited a location where `match.headers`, `match.query` or CORS preflight headers could change the winner for the actual request | `unknown` |
| `upstream.error_observed` | A source **names the target**, it agrees with the serving simulation and the intended target, and the correlated record has an `upstream_reason` | `observed` |
| `config.file_active_divergence` | Two valid simulations, disk and serving, disagree for the request, and no observed target contradicts the serving simulation | `observed` |
| `evidence.target_unattributed` | Correlated, consistent observations, but no source names the target. Carries `simulation.intent` (`matches` or `differs`) and the observed `status` and `upstream_reason` as separate evidence | `unknown` |
| `evidence.observation_unavailable` | Valid simulation, no correlated record | `unknown` |
| `evidence.stale_generation` | Reference predates the current boot or generation | `unknown` |
| `evidence.ambiguous` | More than one record; a method, path or host mismatch; or a supplied path or host that the tail stores only in a lossy form (redacted or shortened path, bracketed IPv6 host), so equality does not identify the request | `unknown` |
| `evidence.inconsistent` | Observations disagree with each other, or an observed target disagrees with the serving simulation | `unknown` |
| `evidence.malformed` | Source unreadable, a record has no status, no route was simulated, or a supplied disk or serving simulation is empty or failed | `unknown` |
| `evidence.permission_denied` | A required native permission is missing | `unknown` |
| `evidence.limit_reached` | Byte, record, duration or concurrency budget hit | `unknown` |
| `target.mismatch` | Supplied version or boot does not match the target | `unknown` |

`conclusion` is closed: `observed`, `likely`, `unknown`. An unknown finding
always names a native next check.

**Next checks are runnable by the diagnosing operator.** A `next_check` may
name only:

- Jul reads covered by the finding's own permissions: `jul status` or
  `GET /api/v1/status` (`status:read`), and `GET /api/observability/logs`
  (`observability:read`), or their Console views;
- checks outside Jul, such as the upstream's own log for the request ID;
- documentation, for example
  [location matching](../configuration.md#serverslocations).

It never names the route tester (`config:write`, and it reads the file on
disk, G1/G5) or a command the build does not ship, such as `jul routes`. The
oracle self-test enforces this on the ground truth.

**Status is compared with the finding, not read alone.** A status read
reports only the current `serving_version` and `boot_id`, so it cannot show
that nothing changed since an earlier request. A next check that uses status
compares the live values with the finding's recorded `target`:

| Live versus recorded `target` | Meaning |
| --- | --- |
| Both `serving_version` and `boot_id` equal | `current`: the finding's simulation describes the version still serving |
| Either differs | `superseded`: diagnose again against the current target |
| Either missing | `unknown` |

`current` does not attribute the earlier request. A reload and revert within
one boot can restore the same version (G7), so which configuration served a
past request stays subject to the correlation rules. The fixture checks this
comparison against real status reads: S1's target is `current` before the S3
reload, S3's is `superseded` after it, and S2's is `superseded` after the
restart. With today's sources the tail-only pilot
cannot reach three codes:

- `route.unexpected_selection` and `upstream.error_observed` wait for a
  target-identifying source (G3).
- `config.file_active_divergence` waits for an authorized read-only disk
  simulation (see "Disk simulation source").

## Disk simulation source

Divergence (A3) needs a simulation of the file on disk next to the serving
simulation. None of today's options fits a read-only pilot:

| Option | Surface | Permission | Why it is not in the pilot |
| --- | --- | --- | --- |
| Existing route tester | Console, remote CLI | `config:write` | Write permission for a read (G5); it also silently simulates the file, not the serving snapshot (G1). |
| New read-only disk simulation endpoint | Console, remote CLI | New permission, which also reads the managed file | Needs its own permission decision and review of what file contents it exposes. |
| Local simulation of an explicitly selected file | CLI only | Local file read by the invoking user | Does not exist (G6), and cannot show the file is the one the target loads. |

The pilot simulates the serving snapshot only and defers A3. The S3 scenario
stays in the fixture as ground truth for the oracle, which reports divergence
with or without a request record. A3 enters scope with its own decision
naming one disk source and its permission.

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
- **Published form only.** Selected targets are projected from the published
  (unresolved) configuration that `status` uses, never from the effective
  configuration. A `${env:...}` or `${file:...}` reference stays unresolved.
  URL userinfo and the query and fragment of every target, including relative
  and protocol-relative redirects, are replaced with `REDACTED`. The target
  and the pool name come from one redacted projection: `upstream` is derived
  from the redacted target and set only when it names a configured pool. If the two
  configurations do not align location by location, the selection is
  withheld.
- **Provider assistance (separately gated).** If approved, only a separate
  `provider_view` is shareable. Jul builds it from closed fields only:
  - `code` and `conclusion`;
  - the scope method, mapped to a closed set of standard methods or `OTHER`;
  - `selected.match_type` and `simulation.intent`;
  - a templated sentence that interpolates nothing else.

  The request path and query are **not** shareable: they can contain customer
  identifiers or secrets. A configured route template could be added later,
  but only through its own review of which configured values it may carry,
  and never with request values. The human `summary`, listener addresses,
  hosts, targets, versions, request IDs, upstream reasons and times are never
  shared. The serialized payload is tested with a canary value for each
  withheld field. Sharing uses the Release 1 preview-and-confirm flow.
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
| A1 | Wrong route (S1), tail only | `evidence.target_unattributed`, `simulation.intent` `differs`; next check names the exact location and the upstream-side request-ID check |
| A1b | Wrong route with a source that names the target | `route.unexpected_selection`, `likely` |
| A2 | Intended route, correlated upstream error (S2), tail only | `evidence.target_unattributed` carrying `upstream_connect_failed`; next check probes the simulated target |
| A2b | Intended route, upstream error, with a source that names the target | `upstream.error_observed` |
| A3 | File ≠ active (S3), with or without a request record | `config.file_active_divergence`, from disk and serving simulations, with no observed target or request record required. **Deferred from the tail-only pilot** until a read-only disk simulation source is approved; the oracle and fixture keep the case |
| A4 | Valid simulation, no observation (S4a) | `evidence.observation_unavailable`; next check: repeat with a fresh request ID |
| A5 | Stale reference after restart (S4b) | `evidence.stale_generation` |
| A6 | Reference older than a reload within one boot | `evidence.stale_generation` |
| A7 | Duplicate request ID in the source | `evidence.ambiguous` |
| A8 | Malformed or truncated record, or a record without a status | `evidence.malformed`; no partial conclusion |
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
| A21 | Observed target disagrees with the serving simulation, no divergence (exact `/api/` → 18083 but `PORTAL-FALLBACK` observed) | `evidence.inconsistent` |
| A22 | Upstream error while a source names an unintended target | `route.unexpected_selection`, not `upstream.error_observed` |
| A23 | Provider payload with canary listener, host, target, version, request ID, path, query, upstream reason and summary | None of the canaries appear in the captured request |
| A24 | No request reference | Next check offers a copyable `GET`/`HEAD` request; Jul sends nothing |
| A25 | Observations disagree (200 response, 502 record for the same reference) | `evidence.inconsistent`; neither observation is used for a conclusion |
| A26 | A source that can name a target names none (Jul-generated 502, absent marker) | `evidence.target_unattributed`; the absence is never agreement |
| A27 | Disk or serving simulation empty or failed, with or without a request record | `evidence.malformed`; never `config.file_active_divergence` |
| A28 | Every finding's `next_check` | Names only `status:read`/`observability:read` reads (including `jul status`), checks outside Jul, or docs; never the route tester, `config:write`, or an unshipped command |
| A29 | Live status compared with the finding's recorded target | `current` only when `serving_version` and `boot_id` both match; `superseded` after a reload or restart; `unknown` if either is missing. Never presented as attribution of the earlier request |
| A30 | Serving target expanded from a `${env:...}` reference holding a canary; literal URL userinfo and query; a pool reference with a query; relative and protocol-relative redirects with a query or fragment | The canary appears in no API, CLI or Console output; targets show the reference or `REDACTED` |
| A31 | A request field that would break shell quoting | No copyable request, or every argument POSIX single-quoted with `--` before the URL; a shell evaluation yields exactly the intended argument vector |
| A32 | A visited location rejected or selected by `match.headers` or `match.query`, or an `OPTIONS` method rejection that CORS preflight could bypass | `route.indeterminate`; never the fallback as a selection. A method rejection without preflight widening stays determinate |
| A33 | Supplied path redacted or shortened by the tail; bracketed IPv6 host | `evidence.ambiguous` |
| A34 | Evidence read still in progress when the 2-second budget expires | `evidence.limit_reached` at the deadline; the simulation is kept; the principal's slot is held until the read returns |
| A34a | The selected location is withdrawn | Show the matched location with action `withdrawn`, no target or upstream, and a separate observed outcome if available |
| A35 | An intended target exactly equals a configured URL with query or userinfo that Diagnose redacts | `simulation.intent` is `unknown`, not `differs`; an intended known pool name still matches |
| A36 | The published target contains an unresolved environment or file reference | `simulation.intent` is `unknown` for a supplied URL, not `differs`; a known pool name still matches |
| A37 | An HTTP listener enables `redirect_https`, with a matching proxy location | Show the listener's `redirect_https` action with no matched location, target, upstream or visited candidates; location predicates do not make the redirect indeterminate |
| A38 | A location rewrite returns a redirect before the proxy action | Show the matched location with action `rewrite_redirect`, no configured target or upstream; the next check names rewrite rules, not upstream logs. Internal rewrites, `last`/`break`, and withdrawal retain serving behavior |
| A39 | A suggested HTTPS request uses a hostname certificate while the listener is an IP address | Preserve the hostname in the URL for SNI and certificate verification, dial the selected listener directly with `--connect-to`, and reject a mismatched certificate |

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

## Pilot implementation (Tranche 1)

The pilot ships `POST /api/v1/diagnose` (`status:read`, plus
`observability:read` for request evidence), `jul diagnose` with text and
`--json` output, and **Operations → Diagnose** in the Console. All three use
the single classifier in `internal/diagnose`. Sources: the serving snapshot's
router (`ExplainListener`), the access-log tail, and the serving
`serving_version`, `boot_id` and generation activation time. It reads no disk
configuration, contacts no provider, and sends no traffic. Attribution is
always `unattributed`.

| Row | Proof |
| --- | --- |
| A1, A2, A4, A5, A6, A7, A8, A9, A10, A11, A14, A20, A24, A27 | `TestDiagnoseMatrix` (`internal/diagnose`) and `TestDiagnoseFindings` (`internal/admin`) |
| A1, A2, A4, A5 (S4b), A6 (sent before the S3b reload), A7, A10, A11, A12, A18, A19, A28 | Live fixture on Full and Lean builds: `scripts/askjul-diagnose-fixture.py --jul …` (`product` column and product controls) |
| A11, A12 | `TestDiagnosePermissionsThroughRoutes`; Console `diagnose.test.tsx` |
| A13, A14 (concurrency, duration) | `TestDiagnoseConcurrencyDurationAndCancellation`; Console cancel test |
| A15 | The fixture passes on a Lean build without `askjul` |
| A29 | `TestCurrency` and the CLI's `freshness` line |
| A30 | `TestDiagnoseNeverShowsResolvedSecrets`, `TestRedactTarget` (`internal/admin`); `TestRemoteDiagnoseNeverPrintsResolvedSecrets` (`cmd/jul`, real admin route stack); Console `e2e/diagnose-real-server.spec.ts` (packaged binary: API, CLI and the rendered page) |
| A31 | `TestCopyableRequestIsShellSafe` (`internal/diagnose`, round-trips through `sh`) |
| A32 | `TestDiagnoseHeaderAndQueryPredicatesAreIndeterminate`, `TestDiagnoseOPTIONSWithPotentialCORSPreflight` |
| A33 | `TestDiagnoseLossyTailFormsAreAmbiguous`, `TestIndeterminateAndInexactCorrelation` |
| A34 | `TestDiagnoseBudgetExpiresDuringRead`; routing reuses one compiled table per serving generation (`TestDiagnoseRouterCompiledOncePerGeneration`) |
| A34a | `TestDiagnoseReportsEffectiveWithdrawal` |
| A37 | `TestDiagnoseReportsListenerHTTPSRedirect` |
| A38 | `TestDiagnoseReportsRedirectingRewrite`, `TestApplyRewritesRedirect`, `TestApplyRewritesPermanent`, `TestApplyRewritesLastBreak`, `TestApplyRewritesDefaultRewrite` |
| A39 | `TestCopyableHTTPSRequestVerifiesHostname`, `TestCopyableRequestForms` |
| A3 | Deferred (no approved read-only disk simulation). The oracle keeps the case, and the product returns `evidence.target_unattributed` for S3 |
| A1b, A2b, A21, A22, A25, A26 | Need a source that names the target (G3). Tranche 2, after its decision |
| A16, A17, A23 | Provider rows. Out of scope: the pilot is provider-off and its finding records `provider: not_used` |

Known limitation: a request that is still in flight on the previous
generation when a reload activates the next one can be recorded after the new
`generation_activated_at`. It is then compared with the new generation. The
G3 generation stamp on the access record removes this window.

## Decision request for #62 / #113

Select #792 for implementation with this exact scope. This supersedes the
request first posted in #62, which included a CLI access-log file adapter.

1. **Evidence sources:** the log tail via `observability:read`, status via
   `status:read`, and the serving snapshot for simulation. The local
   access-log file adapter is excluded until it can establish generation. No
   disk simulation is read in the pilot.
2. **Permissions:** a read-only simulation of the serving snapshot that does
   not require `config:write` (G5); no change to the existing tester.
3. **Outbound contract:** none in the pilot, which runs with the provider
   off. Any later provider explanation is limited to the allowlist above (no
   request path or query) and the Release 1 consent flow, gated on #797.
4. **Budgets:** as in the source comparison table.
5. **Pilot:** the #787 fixture only, with no deployment data, until #797 Release 1
   is recorded.
6. **Supported claims with the tail:** the correlated outcome (status and
   upstream error class); the serving simulation and whether it matches the
   intended target; and every unknown code with its native next check. The
   pilot does **not** claim which upstream served or failed a request, and
   does not claim disk-versus-serving divergence. `route.unexpected_selection`
   and `upstream.error_observed` ship only with a target-identifying source
   (G3) and their own review.
7. **Deferred:** A3 (divergence), until a decision names one read-only disk
   simulation source and its permission (see "Disk simulation source").
8. **Follow-ups outside this scope:** G1 (tester source versus docs), G3 (route
   and generation on the access record) and G4 (file-owned divergence in
   status), each under its own issue.

Rejected options: correlating through request samples or failing-route
aggregates; parsing free-text server logs; letting the provider choose sources;
reusing `config:write` for read-only diagnosis; Jul replaying requests to
obtain evidence (unsafe for non-idempotent methods); sharing the human summary
with a provider.
