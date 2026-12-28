# Ask Jul read-only route/upstream diagnosis (#792): design and acceptance

**Status:** #792 is closed at the provider-off lab-pilot scope. The
[coverage matrix](../ask-jul-coverage.md) and
[source qualification ledger](../reviews/2026-12-13-797-release1-ledger.md#merged-source-qualification)
record the later native Diagnose scenarios and their limits. This spec
preserves the original pilot design and acceptance evidence. The
[#62 GO](https://github.com/victornife/jul/issues/62#issuecomment-7679298203)
selected the read-only, provider-off, disposable-fixture pilot in the
[decision request](#decision-request-for-62--113) below, under the #113 slot.
[Pilot implementation](#pilot-implementation-tranche-1) records what shipped
and which test proves each acceptance row. Upstream attribution (G3) changes
the runtime evidence contract. Its scope was approved separately
([#62](https://github.com/victornife/jul/issues/62#issuecomment-7681445492),
[#113](https://github.com/victornife/jul/issues/113#issuecomment-7681448397)),
and [Upstream attribution](#upstream-attribution-tranche-2) records it.
Published-package qualification and release promotion remain gated by #797.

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

## Native long-lived evidence

The additive `jul.diagnosis.v1` `long_lived` projection answers `grpc_stream`
and `stream`. It binds the read to the authenticated boot and target; scope
inventory, bounded population and any exact reference remain separate. The
gRPC native handler owner uses the HTTP publication and handler generation;
the L4 listener owner uses its own transaction number. The original `grpc`,
`lifecycle` and HTTP triage contracts are unchanged.

While L4 installation is pending for the serving HTTP target, or if that
installation failed, previous listener scopes are not shown as installed for
that target. Retained rows remain historical. A TCP or UDP row can retain its
old route activation but show unknown pool decision provenance if admission
or backend selection overlapped a reused pool's policy change. Dial failures
count attempts; a previous attempt's failure does not end a connection with
fallback still in progress. Pending shutdown dials and forced two-socket
relay teardown are local events, not peer failures. A TCP listener route
ID still aggregates its traffic; compiled SNI, ALPN and fallback IDs can
isolate individual selectors on that same listener.

A native gRPC call keeps its handler activation. If admission or selection
overlapped a reused pool publication, its policy attribution is unknown.
Application status requires real terminal trailers or transport-confirmed
trailers-only headers. A zero content length is not confirmation. Local
body-limit rejection and cancellation by the owning route's forced
withdrawal are separate from backend transport errors.

Each native owner keeps up to 256 active units and 256 terminal observations.
Terminal observations are readable for up to 60 seconds; ring pressure can
evict them earlier. Retained active units do not expire merely because of
age. Over-cap units are not retained while active and do not receive exact
references, but their outcomes can enter the terminal ring on completion. Active
omissions and terminal evictions are owner-wide signals, not estimates for
the selected route. An installed scope with no matching observations is
unverified rather than quiet while active units are omitted or evicted
evidence would still be in the terminal window. Inventory displays up to 64
matching scopes. Each retained population row identifies its listener, route and
named pool when known. Populations can mix unit types (e.g. UDP sessions and new-datagram cap
decisions), so do not turn them into a success rate or assume a quiet window
means no traffic. A change of authorization or serving target invalidates
the scoped read. Diagnosis does not correlate peer addresses, payloads,
request headers, identities or source policy content, and it does not do
probes, publication, replay or recovery.

Run the controlled local paths from the checkout:

```sh
go test -race -tags 'grpc stream console http3' ./internal/streamevidence ./internal/handler ./internal/stream ./internal/server ./internal/admin -run 'Test(Native|RealNativeGRPC|RealTranscodedGRPC|GRPC|L4|UDP|HTTP3|Diagnose)' -count=1
go test -tags 'grpc stream' ./internal/handler ./internal/stream -run '^$' -bench 'Benchmark(GRPCNativeStreamRelay|TCPPassthrough|TCPParallel|UDPRelay)$' -benchmem
make console-build
cd internal/admin/ui
pnpm exec playwright test --project=diagnose-real-server diagnose-long-lived-real-server.spec.ts
```

The tagged handler fixtures use a real grpc-go client and backend in server,
client and bidirectional streaming, with separate caller cancellation and RPC
deadline cases. The browser fixture starts real Jul and independently checks
origin receipt across file-owned reload and managed plan/apply, current
controls and TCP/UDP recovery. The same-listener TCP peers independently
verify exact selector isolation. The owner fixtures also force a pending
dial cancellation and pause a real TCP peer to verify socket cleanup. The
Console-only build separately checks capability absence.
See [gRPC](../grpc-proxy.md#diagnose-a-native-grpc-call) and
[L4](../stream.md#diagnose-tcp-and-udp-serving) for peer postconditions.

## Fixture and ground truth

The fixture reuses [examples/ask-jul-baseline](../../examples/ask-jul-baseline/)
unchanged and adds a lab-only overlay and machine-readable ground truth in
[diagnose/](../../examples/ask-jul-baseline/diagnose/). The runnable oracle is
`scripts/askjul-diagnose-fixture.py`:

```bash
python3 scripts/askjul-diagnose-fixture.py --jul /path/to/extracted/jul \
  --evidence /tmp/diagnose-native.json
```

It uses loopback ports 18081–18085 and 18090 in a disposable `0700`
directory, generates per-run tokens that are never written to disk, contacts no
provider and exits non-zero on any mismatch. It stops without starting anything
if a port already has a listener.

Each scenario is classified under two source profiles:

- **Tail** is the product source. The access record correlates the request
  and carries `status`, `upstream_reason`, the serving generation, every
  upstream attempt it recorded and the responder (G3), so it establishes which
  backends were attempted and which one answered.
- **Tail + fixture marker** is lab-only. The fixture upstreams return a body
  marker, checked against the recorded responder. A response that Jul
  generates itself, such as a 502, has no marker and establishes nothing.

The table states the product finding (`jul diagnose` and the Console) next to
the oracle's. They differ only where the oracle has no code for an agreeing
attribution (`route.selection_observed`) and for A3, whose disk simulation is
deferred.

| Scenario | Serving | On disk | Request | Tail record (attempts → responder) | Response (lab) | Serving simulation | Product finding | Oracle (both profiles) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| S1 wrong route | `jul.toml` | `jul.toml` | `diag-s1-wrong-route` | 200; 18082 response 200 → 18082 | 200 `PORTAL-FALLBACK` | exact `/api/` → 18082 | `route.unexpected_selection` | same |
| S4a no observation | `jul.toml` | `jul.toml` | never sent | none | — | exact `/api/` → 18082 | `evidence.observation_unavailable` | same |
| S3 file ≠ active | `jul.toml` | `fixed.toml` | `diag-s3-divergence` | 200; 18082 response 200 → 18082 | 200 `PORTAL-FALLBACK` | exact `/api/` → 18082; disk: prefix `/api/` → 18083 | `route.unexpected_selection` (A3 deferred) | `config.file_active_divergence` |
| S3b after reload | `fixed.toml` | `fixed.toml` | `diag-s3b-after-reload` | 200; 18083 response 200 → 18083 | 200 `API-EXPECTED` | prefix `/api/` → 18083 | `route.selection_observed` | none |
| S2 upstream error | `fixed.toml`, 18083 stopped | `fixed.toml` | `diag-s2-upstream-error` | 502, `upstream_connect_failed`; 18083 `upstream_connect_failed` → none | 502, no marker | prefix `/api/` → 18083 | `upstream.error_observed` | same |
| S4b stale after restart | `fixed.toml` (new boot) | `fixed.toml` | `diag-s2-upstream-error` | not in tail; still in the file sink | — | prefix `/api/` → 18083 | `evidence.stale_generation` | same |
| R1 retry | `retry.toml` | `retry.toml` | `diag-r1-retry-a`, `-b` | 200; 18084 `upstream_connect_failed`, then 18083 response 200 → 18083 | 200 `API-EXPECTED` | prefix `/api/` → pool `apipool` (18084, 18083) | `route.selection_observed` | none |
| R2 request crossing a reload | `retry.toml` → reload during the request | `retry.toml` minus 18084 | `diag-r2-reload` | 200, generation before the reload; 18085 response 200 → 18085 | 200 `SLOW-OK` | prefix `/slow/` → 18085 | `evidence.stale_generation`, attempts shown | same |

`retry.toml` adds a pool whose first member (18084) never listens and a
`/slow/` location whose upstream (18085) answers after 3 seconds. R1 sends two
`/api/` requests across the round-robin pool and diagnoses one that was
retried. R2 starts a `/slow/` request, reloads to
a configuration that keeps `/slow/` but drops 18084, and diagnoses the request
after it completes: its record carries the generation that handled it, so it
is compared with nothing in the new generation.

Recorded runs and costs are in
[Upstream attribution](#upstream-attribution-tranche-2).
`python3 scripts/askjul-diagnose-fixture.py --self-test` checks the
classifier against 43 counterexamples, including a 200 response with a 502
record, an absent marker, and attempt targets derived from each
configuration. The native owners below exist in both profiles.

## Evidence owners

| Fact | Owner | Surface | Permission | Notes |
| --- | --- | --- | --- | --- |
| Local file parses and validates | `config.Parse`, validator | `jul check`, `jul doctor --json` | local file read | Doctor emits versioned checks (`schema_version`, `code`, `status`, `evidence`, `remediation`) |
| Simulated match | `router.Explain` via `testRoute` | `POST /api/v1/routes/test`, Console route tester | `config:write` | Simulates the **source file** (`LoadConfig`), see G1 |
| Serving generation | live snapshot | `jul status`, `GET /api/v1/status` `serving_version`, `boot_id` | `status:read` | `ev1:` HMAC form |
| Persisted / drift | authority state | `GET /api/v1/status`, `/api/v1/config` | `status:read`, `config:read` | Managed authority only, see G4 |
| Observed outcome | `middleware.AccessRecord` | Log tail `GET /api/observability/logs` (512-entry ring, process-local) | `observability:read` | `request_id`, `status`, `upstream_reason`, `time`, redacted path, serving `generation` |
| Upstream attempts and responder (G3) | `handler.Proxy` per attempt into the request-scoped `middleware.UpstreamAttempts` | The same tail entry: `attempts[]` (`n`, `backend`, `outcome`, `status`), `attempts_total`, `attempts_truncated`, `responder` | `observability:read` | First 4 attempts in order. An attempt status is not a relayed response; `responder` is set only when Jul relays that response. An empty attempt list is unknown, not proof that no attempt occurred. `backend` is `host:port` or `unix:<hash>`; a label overlapping a resolved secret is `***`. Not written to stdout, file or syslog sinks |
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
| G3 | The access record had no upstream or generation. | **Resolved in Tranche 2.** The tail entry carries the serving generation, the ordered attempts and the responder. Records without them (older builds, no proxy) stay `evidence.target_unattributed`. |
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
| Generation | Current boot; the record's own `generation` | Not attributable |
| Establishes target | Attempted backends and responder (G3) | No |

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
   evidence, plus whether the simulation matches the intended target. Intent
   is `unknown` if the published target is redacted or unresolved and the
   supplied intent is not the selected known pool name.
6. Only with an established target that agrees with the simulation can the
   finding be `route.unexpected_selection`, `upstream.error_observed` or
   `route.selection_observed`.

With G3 the established target is the record's attempts. These rules apply in
order to a current record that carries them:

1. A record that contradicts itself (counts that disagree with the list, a
   gap in attempt order, a status on a failed attempt, a responder that is not
   the last attempt's response) is `evidence.inconsistent`.
2. No attempt, or a truncated list, is `evidence.target_unattributed`.
3. A masked (secret-sourced) backend or a discovered pool cannot be compared
   with the simulation: `evidence.target_unattributed` with a limitation.
4. An attempt outside the simulated target's members in this generation is
   `evidence.inconsistent`.
5. If a supplied intended target cannot be compared, the
   finding is `evidence.target_unattributed` with `conclusion: unknown`, even
   when attempts agree with the simulated target. The observed attempts
   remain visible. A matching configured pool name remains comparable.
6. A simulated target that is known to differ from the intended target:
   `route.unexpected_selection` (`likely`), even with an upstream error (A22).
7. An `upstream_reason` on the record: `upstream.error_observed` (`observed`).
8. Otherwise `route.selection_observed` (`observed`).

A record from another generation is `evidence.stale_generation`: its attempts
are shown but compared with nothing. The responder is never inferred from a
status, a Jul-generated error or an absent response.
Synchronous cache validation can record an origin attempt without naming a
responder when Jul serves a stored representation instead. Detached background
refreshes do not add attempts to the client request.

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
| `route.unexpected_selection` | The recorded attempts agree with the serving simulation, and that target differs from the intended target | `likely` (simulation + observed attempts) |
| `route.selection_observed` | The recorded attempts agree with the serving simulation, which matches the intended target or none was stated, and the record has no `upstream_reason` (G3) | `observed` |
| `route.indeterminate` | The serving simulation visited a location where `match.headers`, `match.query` or CORS preflight headers could change the winner for the actual request | `unknown` |
| `upstream.error_observed` | The recorded attempts agree with the serving simulation and the intended target, and the correlated record has an `upstream_reason` | `observed` |
| `config.file_active_divergence` | Two valid simulations, disk and serving, disagree for the request, and no observed target contradicts the serving simulation | `observed` |
| `evidence.target_unattributed` | Correlated, consistent observations, but no attempt details are available for comparison, or a supplied intended target cannot be compared. Retains the recorded attempt details and outcome independently from `simulation.intent` | `unknown` |
| `evidence.observation_unavailable` | Valid simulation, no correlated record | `unknown` |
| `evidence.stale_generation` | Reference predates the current boot or generation | `unknown` |
| `evidence.ambiguous` | More than one record; a method, path or host mismatch; or a supplied path or host that the tail stores only in a lossy form (redacted or shortened path, bracketed IPv6 host), so equality does not identify the request | `unknown` |
| `evidence.inconsistent` | Observations disagree with each other, a record contradicts itself, or an attempted backend is not a member of the simulated target | `unknown` |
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
  (`observability:read`), or their Console views; for the cache question,
  also `jul cache inspect` or `POST /api/v1/cache/inspect` (`cache:inspect`);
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
restart. `config.file_active_divergence` remains unreachable: it waits for an
authorized read-only disk simulation (see "Disk simulation source").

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

### PR 2 design: compare the configured source with serving

The proposed A3 question requires `status:read` and a dedicated
`diagnose:disk` grant. It will not add this grant to existing named roles or
change the route tester's permission. The only disk input is the source the
target Jul is configured to load, in either authority mode. Callers cannot
supply a file path or candidate TOML. Return only redacted route selections,
source and serving provenance, and freshness. Do not expose source paths,
raw TOML, resolved secrets, or underlying loader errors.

Simulate the same method, listener, host and path on that source and a pinned
serving snapshot through the native routing consumers. Compare selections, not
configuration bytes: a different source revision with equivalent routing is
not route divergence. Keep raw source revisions separate from effective
`serving_version`. If the source, serving generation, authority or caller's
authorization changes during the read, or if the source cannot be verified,
return an inconclusive finding. Neither simulation sends traffic or publishes
configuration. Route equivalence includes the selected virtual host and route
identity (`server_names`, selected server/location indices and `route_id`),
not only the displayed listener, match, action and target.

A proven managed regression can lead to the existing native rollback preview
for an operator-selected retained revision. Use the server-side History diff
under `history:rollback` and bind the review to the revision, reviewed base,
authority and serving target. If a revision is deleted, pruned or unreadable
at preview or revalidation, refuse the handoff. A preview never executes a
rollback. Under `file_owned`, direct the operator to review the source and use
the owner's existing publication workflow instead.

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
  withheld. If redaction changes the target, `simulation.intent` is `unknown`
  for a URL comparison; the selected known pool name remains comparable.
- **Attempt labels.** The tail records each attempted backend as `host:port`
  (or `unix:<hash>`) from the effective configuration, so a label can be a
  resolved address. When it records an entry, the tail masks any label that
  contains, or is part of, a secret value of a live generation with `***`.
  Diagnose then compares nothing for that record (rule 3). The member set it
  compares against is never shown.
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
| G3-1 | Observed wrong upstream (S1) | `route.unexpected_selection`, `likely`; attempt 18082 response 200; responder 18082 |
| G3-2 | Identified attempt that fails without a response (S2) | `upstream.error_observed`; attempt 18083 `upstream_connect_failed`; no responder |
| G3-3 | Retry: first member fails, second responds (R1) | Attempts in order, then the responder; `route.selection_observed` |
| G3-4 | Request that crosses a reload (R2) | `evidence.stale_generation`; the record's generation, attempts and responder shown, compared with nothing |
| G3-5 | More attempts than recorded | `evidence.target_unattributed`, `attribution` `unknown`, the count not recorded stated |
| G3-6 | A record that contradicts itself, or an attempt outside the simulated target | `evidence.inconsistent` |
| G3-7 | Older record without attribution | Tranche 1 output unchanged: `evidence.target_unattributed`, no attribution fields |
| G3-8 | A backend label from a secret reference | `***` in the tail, API, CLI and Console; `evidence.target_unattributed` with a limitation |
| A44 | Origin returns 200, then WAF replaces it with 403 | Keep the 200 attempt; omit `responder` |
| A45 | Attribution-capable record has no attempt details | `attribution` is `unknown`; no inference that an upstream was not attempted; CLI and Console show the count as unavailable, not zero |
| A46 | Request handled in generation 1; its route is absent in generation 2 | `evidence.stale_generation` before the current route's absence is classified |
| A47 | URL target is redacted but the intended target matches the configured pool name | `simulation.intent` is `matches`; redaction does not suppress the pool-based finding |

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
configuration, contacts no provider, and sends no traffic. In Tranche 1,
attribution is always `unattributed`; Tranche 2 adds it.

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
| A1b, A2b, A21, A22, A25, A26 | Tranche 2, below |
| A16, A17, A23 | Provider rows. Out of scope: the pilot is provider-off and its finding records `provider: not_used` |

Tranche 1 limitation, closed by Tranche 2: a request still in flight on the
previous generation when a reload activates the next one could be recorded
after the new `generation_activated_at` and compared with the new generation.
A record that carries its generation is now bound to it (G3-4); an older record
without one keeps the time bound.

## Upstream attribution (Tranche 2)

Approved scope: one draft PR stacked on #809, the disposable fixture, the
provider disabled. It adds the observed upstream to the shared finding without
changing Tranche 1 output for records that lack it.

**Source.** Extending the structured access record was chosen over joining a
separate request-scoped observation. The proxy already knows each attempt and
the access record is already the correlated, permissioned source. A join would
add a second store, a second correlation rule and a second retention bound.
`handler.Proxy` appends each attempt (backend label, outcome from the closed
upstream taxonomy, status when a response arrived) to a fixed array in the
request scope, and sets the responder only when it relays an upstream
response. The access-log middleware copies it, with the dispatching
generation, into the record. Only the log tail renders it.

**Four facts, kept separate.** The finding states them as distinct evidence:

- `simulated`: the target the serving simulation selects;
- `fact: "attempt"`: each attempt the record holds, in order;
- `fact: "responder"`: the backend whose response Jul relayed, only when one did;
- `fact: "outcome"`: Jul's terminal status, `upstream_reason`, the handling
  generation and the attempt count.

**Permissions, retention, payload.** Attempts need `observability:read`. A
`status:read`-only caller gets the simulation and `evidence.permission_denied`
with no attempts. Retention is the 512-entry in-memory tail only. Stdout, file
and syslog formats are unchanged. A record grows by at most about 300 bytes of
JSON (4 attempts, a generation and a responder), within the 1 MiB read budget.

**Runtime cost** (`internal/handler`, linux/arm64, interleaved runs of the
#809 head and this head, `benchstat`):

The final fixture commands and outputs, plus the measured costs, are recorded
in [`docs/reviews/evidence/2026-12-14-792-g3-attribution/`](../reviews/evidence/2026-12-14-792-g3-attribution/).

| Benchmark | Before → after (ns/op) | B/op | allocs/op |
| --- | --- | --- | --- |
| `ProxyRoundTrip` (n=10) | 412.7µ → 400.2µ, ~ (p=0.97) | 8.160Ki → 8.167Ki, ~ | 96 → 96 |
| `ProxyRoundTripParallel` (n=10) | 60.37µ → 59.87µ, ~ (p=0.80) | 8.299Ki → 8.320Ki, ~ | 91 → 91 |
| `ProxyRoundTripAccessLog/tail-disabled` (n=8) | 373.0µ → 354.2µ, ~ | +4.7% | 108 → 108 |
| `ProxyRoundTripAccessLog/tail-enabled` (n=8) | 361.3µ → 361.3µ, ~ | +5.9% | 109 → 110 |
| `ProxyRoundTripAccessLog/tail-secrets` (new, 3 secrets) | 370.9µ | 8.990Ki | 110 |

The decision's budget holds: no ns/op regression on the two gate benchmarks,
no extra allocation with the tail disabled and one with it enabled. The
access-log path carries about 400 more bytes per request for the attempt array.

| Row | Proof |
| --- | --- |
| A1b, G3-1 | Fixture S1 (Full, Lean); `TestDiagnoseAttribution` "A35" |
| A2b, G3-2, A26 | Fixture S2; "A36" (a Jul-generated 502 names no responder); `TestProxyRecordsFailedAttemptWithoutResponder` |
| G3-3 | Fixture R1; "A37"; `TestProxyRecordsRetryOrderAndResponder` (`internal/handler`) |
| G3-4, A6 | Fixture R2; "A38"; `TestAttributedRecordWithoutBinding` |
| G3-5 | "A39"; `TestAttributionStates` |
| A21, A25, G3-6 | "A40", "A40b"; `TestAttributionStates` |
| A22 | "A22 upstream error on an unintended target" |
| G3-7 | "A41"; Tranche 1 matrix unchanged |
| G3-8 | `TestLogTailMasksSecretSourcedBackends`, `TestStateOverlaps`, "masked secret-sourced backend"; Console `e2e/diagnose-real-server.spec.ts` |
| A35 | `TestDiagnoseNeverShowsResolvedSecrets`, `TestDiagnoseAttribution` redacted URL query case; `TestDescribeSelection` pool-name comparison |
| A36 | `TestDiagnoseUnresolvedTargetIntent`, `TestDiagnoseUnresolvedIntendedTargetPreservesFailedAttempt` |
| A11 | `TestDiagnosePermissionsThroughRoutes` (status-only: no attempt, responder or outcome evidence) |
| A18 | Fixture `cli_matches_api` for every scenario; the real-server Playwright spec compares CLI JSON and API attempts and renders them in the Console |

**Limitations.**

- Only the first 4 attempts are kept; a longer history is `unknown`.
- A discovered (DNS) pool has no static member set to compare.
- A masked backend cannot be compared or named.
- The responder is a backend, not a location; with two locations sharing one
  backend, the simulation decides which location applies.
- The tail is process-local: a restart or 512 newer records lose the evidence
  (`evidence.observation_unavailable` or `stale_generation`).
- File and syslog sinks do not carry attempts; the file adapter stays
  deferred.

## Cache question (#804)

`"question": "cache"` (CLI `--question cache`) asks why the response cache
bypassed, did not store, stored, reused or refused to reuse a response for one
scheme, method, host and path. `scheme` is optional (`http` by default); set it
to `https` to simulate TLS, including when a server also has `redirect_https`.
The omitted or `"route"` question is unchanged.
`intended_target` is rejected with `invalid_request` on the cache question,
because it compares no upstream. `request_id` and `sent_under` stay optional
context. The finding adds two evidence kinds:

| Evidence | Source | Meaning |
| --- | --- | --- |
| `cache_policy` (simulated) | `cache.policy`, against the serving generation | `enabled`, `route`, `action_cacheable` (proxy, FastCGI, plugin), `method_cacheable` (GET, HEAD), `cookie_bypass` (`bypass_cookies` or `bypass_any_cookie`), `decision_samples` |
| `decision` (observed) | `cache.decisions`, the inspection decision buffer | Up to 8 decisions for the exact host and path, newest first: `reason`, `stage`, `has_query`, time, `for_request` (the cache made it for the diagnosed `request_id`) and `background` (a background refresh made it after the client response was served) |

Rules, applied in order. The first that matches decides the finding:

1. Diagnosis or cache-inspection budget reached: `evidence.limit_reached`.
2. A correlated request record, when `request_id` is given, adds attempts and
   responder as context. Several records: `evidence.ambiguous`. A missing
   `observability:read` or an unreadable tail is reported, not fatal.
3. `sent_under` or record staleness: `evidence.stale_generation`.
4. A header, query or CORS predicate could change the location:
   `route.indeterminate`.
5. No location or no policy: `evidence.malformed`.
6. The first policy switch that keeps the cache from handling the request,
   checked as `enabled`, `action_cacheable`, `route`, `method_cacheable`:
   `cache.disabled` (`likely`), naming the setting.
7. Decision read state: no `cache:inspect`, `evidence.permission_denied`, with
   the policy still shown; inspector absent or failed, `evidence.malformed`;
   host not named by a server block, or samples off, `cache.no_evidence`.
   After the read, `cache:inspect` is checked again, as cache inspection
   does. If it was revoked, the decisions are withheld and the finding is
   `evidence.permission_denied`. If authorization changed but still grants
   it, the decisions are withheld and the finding is `evidence.malformed`,
   asking for a fresh diagnosis.
8. With `request_id`, only decisions the cache made for that request ID,
   with the scope's method and on the selected server block's listener, are
   candidates. The cache handler records the client's method on entry (before
   a `HEAD` fill becomes a `GET`) and the route's listener with each sample.
   The selected listener is compared by its resolved address (an
   `${env:NAME}` reference is expanded, as the cache records it); the
   published finding keeps the configured value, never the expanded one.
   A decision with no recorded listener, or a request ID whose decisions all
   carry another method or listener, decides nothing: when no candidate
   decides and such a decision exists, the finding is `evidence.ambiguous`
   (`unknown`), the decisions stay listed as context, and the next check asks
   to confirm the method and listener or resend with a unique `X-Request-ID`. When the path has outcome decisions but none for the request,
   the finding is `cache.no_evidence` (`unknown`). The path's decisions are
   still listed as context. A background refresh inherits the request's ID
   but runs after the client response was served, so its decisions are
   `background` context and never decide. Each sample also keeps, in memory,
   the serial, method and listener of the exchange that made it (a refresh
   keeps its trigger's, carried past `background.Detach` by the cache);
   when the request ID's decisions come from more than one exchange, the
   finding is `evidence.ambiguous` (`unknown`) and asks for a unique
   `X-Request-ID`. Without `request_id`, a decision is a candidate only when
   it carries the scope's method and the selected listener; the others stay
   context. Each sample keeps the path the client sent, captured by the
   router before location rewrites, and the decisions are read and matched
   by that path; the access record keeps the same client path privately (no
   sink renders it) so a rewritten request's record correlates too. The
   newest candidate whose reason records a completed outcome decides:
   `cache.bypass_observed`, `cache.not_stored_observed`,
   `cache.stored_observed`, `cache.reuse_observed` or
   `cache.reuse_refused_observed` (`likely`). Context-only reasons
   (`revalidation_required`, `vary_changed`, `stale_if_error`,
   `stale_if_error_extended`, `memory_eviction`, `disk_eviction`) never
   decide: `stale_if_error` records eligibility, not that the stale copy was
   served. The generic `capture_not_stored` yields to a specific admission
   cause of the same exchange (`response_no_store`, `response_private`, …).
   With no outcome decision the finding is `cache.no_evidence`; when the
   request has only context steps, the summary names them and the next check
   is the first step's own check. Of more than 8 decisions, the
   deciding one and the newest made for the request are shown first, then
   the newest for the path, newest first, with a limitation naming the count.
9. Each sample keeps the serving generation that dispatched its request. A
   deciding decision from an earlier generation reports
   `evidence.stale_generation` (`unknown`), naming both generations.
10. The conclusion becomes `unknown`, with a copyable request, when that
    decision predates the serving generation's activation, or when it is a
    reuse and the correlated record names an upstream responder.

Every decision reason in the cache's catalogue is either classified or listed
as context. A Go test fails when a new reason is neither. Observed cache codes
are never `observed`: samples are lossy and kept per host and path for 60
seconds, and a client-supplied `X-Request-ID` need not be unique. Each sample
keeps the request ID in memory for this correlation. Cache inspection never
serializes it, the exchange serial, method or listener, and the finding reports only
`for_request` and `background`.

**Permissions and data.** The policy needs `status:read`, like the route
simulation. Decisions need `cache:inspect`, checked exactly as cache
inspection checks it. Under RBAC the live bearer or OIDC session is
re-authenticated and must be the same principal. Legacy mode needs the admin
token. Each decision read is audited as a `cache.inspect` event and uses one
cache-inspection builder slot, so it shares that concurrency budget. Decisions
retain no cookie, query value, header or body, and neither does the finding.
The next check is the read-only `jul cache inspect` for the path (`--prefix`,
or `--uri` for `/` and paths a prefix selector refuses).

**Acceptance.** The fixture's C1 to C5 scenarios
([README](../../examples/ask-jul-baseline/diagnose/README.md)) cover bypass,
store then reuse, an uncached location, a caller without `cache:inspect` and
samples off. Lean and Full binaries both pass, with the CLI equal to the API
and an independent stage-based oracle. Console tests cover the question
selector, the policy and decision sections, the missing-permission note and
the cache-topic handoff to Ask Jul. Packaged run evidence:
[2026-12-16-804-cache-diagnose](../reviews/evidence/2026-12-16-804-cache-diagnose/run-commands.txt).

## Named upstream pool

`jul diagnose --question upstream --pool apipool` reads the serving handler's
named HTTP pool snapshot. Add `--pool-scheme https` for the separate HTTPS pool.
In **Operations → Diagnose**, select **Is this upstream pool eligible to serve?**
and enter the same pool. No request is sent, no provider is used, and Lean
supports this operation without `askjul`.

`status:read` owns the pool evidence. The finding shows the serving membership
count and whether discovery supplies it. For each displayed member it separates
the last probe's outcome and time from its hysteresis verdict, its passive
circuit state, and whether the current backend capacity cap excludes it. The
last HTTP response status is shown when a response was received; a transport
failure or non-HTTP probe has no HTTP status. This outcome alone does not
identify the probe path or justify changing it. When a direct HTTP response
matches the current serving health-check settings, the finding marks the
policy as bound and shows consecutive direct successes or failures and their
start time. It does not disclose the path, headers, or body matcher. A streak
may predate publication; its time and the serving generation must be checked
before using it as post-change evidence. Selection eligibility is a
point-in-time read, not a reserved slot, a health
guarantee, or a statement about an earlier request.

To inspect a retry, add `--request-id`, `--host` and `--path` (and the request's
method, scheme, or listener where needed). This reads the exact request's
access-tail attempts only with `observability:read`. This path requires a
verifiable static proxy pool, one unambiguous record in the serving generation,
and a complete attempt sequence. Dynamic membership, missing or masked labels
and ambiguous request scopes cannot establish a retry for the selected pool.

Target mismatch, superseded references, and denied authority stop evidence
access. A membership or serving change invalidates the snapshot. An over-limit
or incomplete read cannot produce a positive inference from its prefix. In a
complete standalone view, any probe from before generation activation, from
the future, or older than twice the configured interval yields
`evidence.stale_generation`. Pending and disabled probes are distinct and
yield `upstream.health_unknown`, as does a missing pool. A complete current
view yields `upstream.eligible` or `upstream.no_eligible_members`. With a
request reference, separately bound attempts can establish a retry with a
responder (`upstream.retry_observed`), a failed attempt with no responder
(`upstream.error_observed`), or an application error sent by the observed
responder (`route.selection_observed`). A bounded `tls_failure` belongs to
one recorded attempt, not to the current pool or an HTTP status. These
conclusions do not require an active probe verdict; the current member view
never explains the earlier request.

The member view reads up to 32 members and reserves 32 KiB of the shared 1 MiB
evidence budget for their projection. The access-log owner keeps a request-ID
index over all 512 retained records, evicting index entries with the ring.
The exact lookup reads at most one record, even when the tail is full, and
returns ambiguous if that ID occurs more than once. The matched record must fit
the remaining byte budget. The two-second deadline and one in-flight slot per
principal still apply. Check the named pool at `GET /api/v1/upstreams/{name}`, the
[active probe settings](../health.md), and, for a retry, the authorized
access-log tail. Neither Ask Jul nor proposal review consumes this finding.

The live [fixture ground truth](../../examples/ask-jul-baseline/diagnose/ground-truth.json)
defines `U1` (disabled), `U2` (request evidence denied), `U3` (superseded),
`U4`/`U5` (active exclusion and recovery), and `U6` (retry and responder in a full tail).

## Traffic protection

```sh
jul diagnose --profile lab --question traffic --host localhost:18081 \
  --path /diagnose-rate --request-id T1-rate
```

Use the original method and scheme, and set `--listen` when more than one
serving listener accepts the host. In **Operations → Diagnose**, select
**Which traffic control decided this request?** The access-log tail must be
enabled and the principal needs both `status:read` and `observability:read`.
Lean supports this without `askjul`.

`traffic.decision_observed` requires one current completed record, bound to the
request method, host, path, scheme and listener. Legacy rate limiting,
enforced application quotas and early admission record refusal categories at
the decision owner. The supported pacing decisions are terminal admission
refusals for opted-in POST response credit and the upload's first-grant
admission; they occur before dispatch. A matching upstream status, a slow
request and missing or evicted evidence cannot establish a local refusal.
For pacing, the access-log owner also records the direction and budget tier;
named-pool records include the canonical pool name. Diagnose checks that
attribution against the currently selected route binding. A flat-policy record
without tier fields is treated as a parent decision only when that route has
no named binding. Missing legacy child attribution is unavailable, and a
pool/direction mismatch is inconsistent rather than guessed. The typed
traffic evidence carries direction, tier, exact bounded refusal reason,
freshness, and pool when safe to disclose. Its Ask Jul handoff retains only a
categorical parent-versus-child refusal and omits the request and pool details.
An attributable allow or refusal from a route-local rate limiter can also
report that its exact recorded policy matches the current selected route.
The accounting key value is never included. An allow does not explain the
final client status, which may have another cause. The evidence time still
needs to be checked for the intended verification or proposal workflow.
Use the [traffic-control status and metrics](../ratelimit.md), the
[download failure counters](../download-pacing.md), or the
[upload admission counters](../upload-pacing.md) for context. Connection
caps can refuse traffic before an HTTP request ID exists; check listener
counters instead. Successful waits, later body pacing and observed-only quota
decisions are not attributed by this question.

The read is limited to 512 tail entries and 1 MiB of record data, including
internal request correlation fields. A duplicate
ID, incompatible scope or conflicting decisions yields `evidence.ambiguous`;
no corroborating record yields `traffic.no_decision_evidence`. The
[fixture ground truth](../../examples/ask-jul-baseline/diagnose/ground-truth.json)
defines `T1`–`T9`.

## WAF transaction

```sh
jul diagnose --profile lab --question waf --event-id "$JUL_WAF_EVENT_ID"
```

Copy the Jul-issued ID from `X-Jul-WAF-Event` or the authorized `jul waf events`
view for a detect-only match. In **Operations → Diagnose**, select **What did
WAF record for this transaction?** Request/trace ID hints alone never establish
identity and return `waf.unbound_hint`. The server must include `waf`; callers
need `status:read` and `observability:read`.

The bounded investigation ring holds up to 256 records for 15 minutes, at
4 KiB per event. The exact lookup charges 128 bytes of metadata per inspected
slot, including expired ones, and 4 KiB for each copied match (at most two,
to detect duplicate IDs). It projects at most one event. A current override
event also requires complete route coordinates and an exact match in up to 64 compiled
override entries, charged at 2 KiB each against the shared budget. A full ring
and the maximum override view fit within 320 records and 164 KiB when an
exact match is unique. An exact retained event bound to the serving generation
and compiled policy returns `waf.event_observed`.
It keeps declared mode, transaction-effective enforcement, native decision
type, phases, outcome, origin contact/status, client status and partial
delivery separate; it does not copy matched rule details or request data. A
superseded generation or policy yields historical context only. On a non-WAF
build the result is `waf.capability_unavailable`; disabled collection and a
missing event are `waf.evidence_disabled` and `waf.no_event` respectively.
None establishes that a request passed inspection. See the
[investigation event view](../waf.md#bounded-waf-outcome-investigation-632-and-gateway-posture-633)
and [fixture ground truth](../../examples/ask-jul-baseline/diagnose/ground-truth.json),
`W1`–`W10`, including an exact override event in a full ring.

`waf_verify` accepts a signed native review, an authorized publication
reference, and independent exact traffic references. It returns separate
evaluation, publication, installed and previous policy, assets, benign exchange,
protection control and sibling control postconditions. A scoped `wob_…` observation is a
native decision, not a request ID hint: it is stamped by the WAF transaction
and can bind a native proxy responder even with access logs and tracing off.
The separate 64-entry, two-minute observational ring holds no raw request
data. A private node-keyed projection of eligible bodyless traffic binds the
benign and protection observations to the reviewed controls. Neither a similar
status nor a guard rejection substitutes for the reviewed enforcing policy.
The baseline benign control must match the incident's uniquely attributed
native denying rule; the original request itself is not retained or replayed.
The current boot, published activation, stable route and listener, effective
WAF owner and mode, and keyed compiled and external policy identities must
agree. For managed configuration the native terminal publication receipt is
required; for file ownership use the immediately consecutive installed
activation and matched config. Recovery requires the immediately preceding
native activation to have installed the reviewed route and effective selector
on that listener under the reviewed candidate scope; a matching policy alone
does not prove this. The fresh native asset check must start after restoration
and match the paths and bytes actually resolved for the deployment.
No external assets and unavailable asset provenance are distinct. See the
[WAF verification runbook](../waf.md#verify-a-policy-change-and-exact-recovery).
The finding never evaluates, publishes, reads asset files or sends traffic.

For these questions, selector rejection precedes evidence access. The handler
then checks target, authority, reference generation and read admission in that
order. Readers enforce the two-second deadline and one-in-flight slot per
principal; authority and serving identity must still hold before evidence can
be returned. Exceeded limits return `evidence.limit_reached`, not a conclusion
from a prefix.

## Exact reload diagnosis (PR 1)

The opt-in `question: "reload"` answers: “I submitted this change. What
happened, and what is serving now?” Its only required reference is the exact
native `apply_id`; an optional `target` fences the current
`serving_version`/`boot_id`/`generation`. The server reads that ID from the
bounded process-local managed-apply ledger and reads current serving status
independently. The CLI and Console consume the same finding and do not read
`last_apply` as a fallback. The question is provider-off, read-only, and
requires `status:read`.

| Exact receipt / current evidence | Finding | Claim and next check |
| --- | --- | --- |
| `pending` or `finalizing` | `reload.in_progress`, `unknown` | Show the native state and deadline. `saved_not_live` remains provisional: persistence alone does not establish a serving outcome. Re-read the same apply ID after its deadline. |
| Terminal `applied_live` or `applied_degraded`, matching effective fingerprint and publication identity | `reload.outcome_observed`, `observed` | The exact published activation is current. For degraded outcomes show bounded subsystem status and direct the operator to inspect failed or timed-out phases. |
| Terminal outcome with matching fingerprint but no publication identity | `reload.outcome_observed`, `observed` | The receipt's outcome and fingerprint match are observed separately; the match alone does not establish that the exact operation is current. |
| Terminal `no_change`, `published=false`, and effective receipt version equals current status | `reload.outcome_observed`, `observed` | Preserve `no_change`. Persisted source or metadata may differ without a new serving generation. |
| Terminal `not_applied`, `published=false`, and receipt version equals current status | `reload.outcome_observed`, `observed` | The rejected change was not published; the matching effective receipt version identifies the still-serving configuration. |
| Terminal recognized outcome without a comparable serving fingerprint | `evidence.observation_unavailable`, `unknown` | Preserve the receipt's outcome (for example `not_applied` after a preparation failure), but do not attribute the independently observed serving identity to that receipt. |
| Terminal recognized outcome, but receipt effective version or known publication identity differs from current status | `reload.historical`, `unknown` | The receipt is historical, including a later return to the same fingerprint. Use current status to describe what serves now. |
| Terminal `staged`, current `managed_staged`, and comparable staged candidate fingerprints match | `reload.restart_staged`, `observed` | The recorded candidate matches the pending candidate, not serving; fingerprint equality alone does not prove which stage operation is current. A differing candidate is historical; missing comparison evidence is unknown. |
| Malformed ID or inconsistent lifecycle/outcome fields | `evidence.malformed` or `evidence.inconsistent`, `unknown` | Do not infer success from a partial or contradictory receipt. |
| Valid ID with no retained record, including expired/evicted records | `evidence.observation_unavailable`, `unknown` | Name the exact receipt as unavailable; inspect the native history or status path if retained. |
| Boot-scoped ID from another process | `evidence.stale_generation`, `unknown` | The old process-local ledger cannot prove the current outcome. |
| Caller loses `status:read`, supplied target mismatches, or auth/target changes during the read | `evidence.permission_denied`, `target.mismatch`, or `evidence.stale_generation` | Do not disclose the receipt. Re-authorize or re-read status and repeat against the intended target. |
| File-owned reload with no compatible managed receipt | `evidence.observation_unavailable`, `unknown` | Current serving status remains available, but no file fingerprint or global latest apply is treated as an exact native receipt. |

Only effective serving identities in the `ev1:` domain are compared:
the receipt's `ReloadResult.ServingVersion` and current status's
`serving_version`. Persisted/source `base_version` and canonical disk
fingerprints are a different domain and are not compared. Current-publication
claims also require matching process-local activation identities recorded at
publication. A separate current pending-restart read is the only source for
staged/restart state and is compared with the receipt's staged effective
candidate. Both reads are subject to the diagnosis duration and concurrency
budgets. The finding
retains the receipt's persisted status and safe subsystem outcomes but omits
free-form errors and configuration bytes.

The [exact reload walkthrough](../../examples/ask-jul-baseline/diagnose/README.md#exact-reload-walkthrough)
checks the real CLI, Admin API and embedded Console against native receipts
and data-plane responses. It qualifies only reload diagnosis; it does not
compare file and serving route simulations.

## Configured source versus serving (PR 2)

The opt-in `question: "disk"` answers: “Does the configured source select a
different route than the current serving snapshot?” It takes the request
coordinates (`method`, `host`, `path`, and optional `scheme`/`listen`) plus an
optional serving `target`; it accepts no request ID, intended target, source
path or candidate TOML. For example:

```sh
jul diagnose --question disk --host example.test --path /api/ \
  --target-version ev1:… --target-boot <boot-id>
```

The API is `POST /api/v1/diagnose` with the same fields and
`"question":"disk"`. Operations → Diagnose exposes the same question. The
finding is provider-off and read-only. It requires `status:read` and the
dedicated `diagnose:disk` permission; it needs neither `observability:read`
nor `config:write`. `diagnose:disk` is not added to predefined non-admin roles.

The bounded diagnosis worker reads the target's configured source twice,
simulates the same request against that source and a pinned serving snapshot,
then verifies that source, authority, authorization and serving identity did
not change. A stalled worker cannot block the HTTP request beyond the shared
two-second budget; it retains that principal's diagnosis slot until it exits.
Only route selections and safe provenance are returned: source and serving
base versions are not compared to `serving_version`, and destination URL
paths, raw configuration, resolved secrets and loader errors are not exposed.
Selection equality includes virtual-host and route identity as well as the
displayed routing outcome, preventing same-looking routes on different hosts
or route entries from being called equivalent.

| Comparison | Finding | Claim and next check |
| --- | --- | --- |
| Same selected route | `route.selection_observed`, `observed` | `disk.relation` is `route_equivalent`; this does not establish what handled a past request. |
| Different selected routes | `config.file_active_divergence`, `observed` | `disk.relation` is `route_divergent`; this compares routing outcomes, not config fingerprints. |
| Redacted/indeterminate target or unreadable source | `evidence.observation_unavailable` | No divergence claim; inspect the named next check. |
| Changed source, authority or serving target | `evidence.stale_generation`; a supplied target that is already stale returns `target.mismatch` | No comparison claim; retry against a verified target. |
| Missing `diagnose:disk` grant | HTTP 403 `forbidden` | Ask an administrator for the dedicated read-only grant. |
| Exhausted duration or per-principal slot budget | `evidence.limit_reached` | Retry when the diagnosis slot is available. Authorization changes during a read fail closed. |

For managed authority, a proven divergence can offer a link to Configuration
History. The operator chooses a retained revision; the server computes the
preview and revalidates the serving target, authority, revision and reviewed
base. The final rollback request carries the same diagnosis target fence, so a
target change after preview is rejected rather than applied. Preview is
read-only and never triggers rollback. In `file_owned` mode, no managed
rollback handoff is offered: the source owner retains the publication
boundary. The real-server Console walkthrough covers a bound managed rollback
through its terminal receipt and fresh serving observation, plus file-owned
divergence before owner publication and recovery after publication. CLI tests
verify that the diagnosis target and reviewed base bind both preview and
submission.

## vNext PR 1: route triage without an exact request

Baseline: `62dc9187c4d05f5406d8518c93d794434320d5b5` on `main`; #836–#843
are already landed. Today an operator needs request coordinates for route
simulation or a retained record for attribution. The new `triage` question
takes a stable route ID, named HTTP(S) pool, bound HTTP listener, or no
selector (node). It reads no access records, sends no traffic and has no
proposal or provider handoff.

| Owner | Scope and lifetime | Eligibility and refusal |
| --- | --- | --- |
| HTTP metrics recorder and router | Completed HTTP exchange population, with the same request and final-5xx definitions as RED. Existing RED series persist through reloads; use a separate bounded, generation-owned counter view rather than subtract lifetime totals. | `status:read` and `observability:read`; exact route identity must be unique and its route labels enabled. Otherwise use the verified pool, listener or node and say why. Keep unmatched and unidentified rows separate from configured route rankings. |
| Admission and HTTP proxy | Fixed outcome classes at the owner's refusal, actual backend transport, and relayed-response boundaries. Pool traffic counts completed HTTP exchanges entering that named proxy pool, not attempts or health probes. | Only owner-marked outcomes qualify. An unclassified HTTP 5xx does not identify the failed stage. No claim about requests answered outside the metrics middleware. |
| Upstream snapshot | Current membership eligibility and current active/pending pressure, read separately from sampled request traffic. | `status:read`; exact serving generation, named pool and scheme. Superseded or truncated reads cannot establish exact eligible membership. |

A recent window compares bounded periodic snapshots from one collector
and serving publication. Report the actual sampled interval, not the
requested interval if they differ. No compatible baseline is unavailable,
not zero traffic. A reset, a publication, or a sample gap cannot contribute
to a later interval. The existing Diagnose worker and target/authentication
fences apply to asynchronous reads.

The ring retains 14 five-second samples for windows of 5–60 seconds.
Only configured keys allocate scopes (480 maximum, including buckets).
Rankings are capped at five. The last classified failure's time is the
completion observation time, not the start of the failed operation. The
recorder orders failures across shards even when observations share a clock
tick; sample membership comes from the captured counters, not timestamp
comparisons.
Capture and display never retain headers, raw queries, error text or
request identifiers for triage.

The fixture plan is one disposable loopback binary with access logs disabled,
a controllable failing HTTP origin, and a healthy control. Drive saturation,
unavailable membership, transport failure, response timeout and a real
relayed 5xx independently; then observe recovery. Compare CLI JSON, the
versioned response and the real embedded Console. Repeat with labels
disabled and with a route without a stable ID. Exercise denied and
superseded reads without creating application requests or apply records.

## HTTP/3 serving listener

`question: "http3"` takes an optional `listen` address, `host` name or IP,
and expected `target`. Both `status:read` and `observability:read` are
required before inventory or evidence lookup. No request fields, probe,
provider handoff or mutation are supported. A request with no selector lists
up to 32 installed addresses; a host resolves against the installed router.
Prefer named matches over default fallback, and require an address when
multiple matches remain. The stable listener key is the configured address
within the target boot, not a server block index.

The `http3` object carries the serving activation, build capability, and
installed listener if one is selected. `alt_svc` and the local failure reason
are sampled from the same atomic listener owner. Starting with a failed UDP
bind is distinct from a running accept loop ending. Neither condition is
repaired by a route publication or an advertisement max-age change. The
installed listener view does not read a rejected candidate as serving.

The listener keeps two samples per measured protocol (HTTP/1.1, H2, H3)
from separate handler activations, coalescing updates within one second
unless a fresh QUIC connection replaces a reused sample. Samples expire
after 60 seconds. The sample is a local handler
completion, not proof of successful content, origin reachability, client
delivery or successful network negotiation outside Jul. Completion on an
older handler activation never verifies the current one. The sibling TCP
sample and current advertisement do not establish that a client attempted
H3 or fell back. The findings reuse the TLS policy/mTLS and connection
admission owners with their own windows and permissions. External UDP
reachability, client caching and client trust remain unknown to Diagnose.

For recovery, follow the [listener runbook](../http3.md#diagnose-a-listener)
and compare independent TLS-verified H3 and TCP exchanges on the intended
boot and activation. Use the native reload question to investigate a
rejected publication.

## Route authentication and guarded egress

`question: "auth"` resolves a unique, bound stable route ID under `status:read`
and `observability:read`. Its process and activation fence is the verified
serving target; its decision owner is the particular installed authenticator.
An in-progress publication or superseded target returns no route evidence.
`auth.decisions_observed`, `auth.quiet_window`, `auth.window_expired` and
`auth.not_installed` distinguish the outcomes of that read. Missing owners use
`evidence.observation_unavailable`; permission refusals resolve no route.
The route-local window does not join requests or consult a shared egress tail.
See [the operator contract](../auth.md#diagnose-route-authentication).

## Process pressure and listener admission

`question: "pressure"` samples the existing process collector and the process
inspection governor. A sample is `pressure.sampled` when at least one usable
measurement or denominator is present. Missing measurements remain absent;
RSS has no denominator. Refused and would-refuse counts are distinct and
accumulate across governor limit versions for the process lifetime.

`question: "admission"` requires the configured `listen` address. Its
`admission.queue_observed`, `admission.quiet` and `admission.cap_disabled`
codes summarize measured transports only. A missing or degraded transport
reports no count; `evidence.observation_unavailable` means neither gate yielded
a sample, or the address did not identify a bound listener. Each gate reports
its own sampling time and cap period. These outcomes are not refusals or
route/request attribution. Both questions require `status:read` and
`observability:read` and revalidate the publication before disclosure.

## Discovery worker and serving pool

`question: "discovery"` requires `status:read` and `observability:read` before
resolving the serving pool and validates the serving publication before return.
The native worker owns its latest bounded result. Successful acceptance and
membership publication share the worker epoch lock; the health read invalidates
its sample if worker progress, membership or policy changes. A successful
reader returns the coherent sample at that fence, not a promise that the worker
will remain idle. Runtime member eligibility is independently sampled without
reserving a slot or claiming evidence for a past request.
See [the operator contract](../service-discovery.md#diagnose-discovery).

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
