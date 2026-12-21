# Configuration reload semantics

> Canonical reference for how Jul.IA applies a configuration change and what
> "applied" actually guarantees. The implementation is a single `ReloadPlan`
> transaction object in [`internal/server/reload_plan.go`](../internal/server/reload_plan.go);
> lifecycle classification is single-sourced from
> [`internal/lifecycle/registry.go`](../internal/lifecycle/registry.go) and
> mirrored in the generated
> [configuration lifecycle reference](generated/config-lifecycle.md),
> [`config-lifecycle.yaml`](config-lifecycle.yaml) and
> [`config-lifecycle.json`](generated/config-lifecycle.json).
>
> For operator symptoms and fixes — a change that did not apply, a
> `restart_required` rejection, a degraded-subsystem apply — see
> [troubleshooting.md](troubleshooting.md#reloads).

> **Lifecycle authority.** The Go registry is the sole machine authority and the
> schema is closed-world: every public TOML leaf has exactly one disposition and
> an unregistered path fails closed rather than being assumed hot. Regenerate
> the mirrors with `make lifecycle-generate`; `make generated-check` fails a PR
> that leaves them stale.
>
> Mixed candidates remain whole-candidate operations: Jul.IA does not silently
> publish a hot subset while another field is staged or restart-bound.
>
> Why a field is promoted to `hot_reload` or deliberately left behind a restart
> boundary is documented in [hot-reload strategy and selection
> criteria](hot-reload-strategy.md). Selection never changes this document's
> descriptive runtime truth ahead of implementation.

Jul.IA applies supported configuration changes through a correlated reload
transaction. Connection continuity depends on the protocol and bounded resource
retirement contract described below; reload is not a universal promise that
every established stream survives. The entry path depends on
`[global].config_authority`:

- **`managed` mode** — authenticated Console/API operations such as
  `POST /api/config/apply` run the full preflight before Jul writes the desired
  configuration, then trigger a correlated live reload and wait for its
  structured outcome. An external edit is not adopted implicitly: SIGHUP and
  file-watch events update drift state, and adoption requires the explicit
  `POST /api/config/adopt-external` workflow.
- **`file_owned` mode (default)** — an external file/GitOps owner changes the
  configuration and SIGHUP (Unix) or the file watcher triggers the live reload.
  Mutating admin endpoints are refused before side effects because Jul is not
  the desired-state writer in this mode.

After the authority-specific gate, every path that actually adopts a candidate
uses the same `ReloadPlan` transaction and the same lifecycle classifier. There
is no reduced SIGHUP/file-watch reload and no separate Admin-API runtime model.

After resolution, validation and lifecycle checks, the transaction proves
whether any input to the serving runtime changed. If it can prove there was no
serving change, it records the terminal success `no_change` before Prepare: no
handler factory, listener staging, runtime commit, post-commit hook or
generation retirement runs. This applies equally to managed apply/adoption and
to file-owned SIGHUP/file-watch reloads.

The managed admin write/adoption path runs the full preflight (parse, dry-run,
bind-probe, and all restart-required checks) *before* Jul persists a candidate.
Nothing is saved unless the configuration is validated to build and bind under
preflight conditions. Because preflight cannot observe every runtime condition
(e.g. a bind race, a late certificate file change, or transient disk errors),
the live reload may still fail after persistence; such failures are recorded in
the structured `ReloadResult` and leave the previous generation authoritative.

SIGHUP and file-watch trigger the same live runtime swap **only in
`file_owned` mode**, but they run restart-required checks *at swap time* rather
than before the external owner wrote the file. This means:

- Changes to **hot-reloadable** fields (routes, handlers, upstreams,
  compression, global rate limiting, admin Console/plugin-upload policy, and
  admin read/write/apply limits plus the shared SSE cap, history retention, the durable audit
  sink path/rotation policy, and the listener connection cap) apply through the same transaction. Admin admission policy is carried by the immutable request
  generation while token buckets and active SSE leases remain process-stable,
  so reload neither resets abuse state nor disconnects existing streams.
- Changes to **restart-required** fields (cache fields that retain that
  lifecycle, `admin.enabled`, `admin.listen`, `admin.history_dir`,
  tracing pipeline identity fields other than `sample_ratio`, ACME manager/account/challenge identity fields other than hot `ocsp_stapling`, and retained-listener bind settings) are **rejected at swap time** — the swap is
  aborted, `LastReload.Outcome=not_applied` is recorded
  with the reason, and the old config remains authoritative. The file on disk
  may contain the new value, but the running process ignores it until a
  restart. `global.worker_threads` is *hot-reloadable* (the GOMAXPROCS cap is
  updated on the next successful reload). **RBAC is fully hot-reloadable**: both
  the `admin.rbac.enabled` toggle and the policy contents (roles, principals,
  token hashes) are rebuilt into a prepared authentication snapshot and
  installed with a single atomic store at the reload Publish boundary, so
  enabling, disabling, or repolicying RBAC takes effect on the next successful
  reload without a restart. **`admin.token` is hot-reloadable** (#95) through
  the same prepared authentication snapshot: a new token is live for the very
  next request after a successful reload, and the prior token is rejected —
  no restart, no overlap window.
- **New-listener-only** fields (a new listen address, or a new L4 listener)
  apply to brand-new listeners without a restart; changing the same property on
  an already-bound listener is treated as restart-required.
- A new listen address that fails to bind aborts the reload before Publish
  (`Outcome=not_applied`); existing listeners continue serving the previous
  handler generation.

The structured App workflow uses that same classifier during preview. It preserves
the exact ordered operations and `base_version` from preview through handoff, and
only Configuration performs the final apply or planned-restart staging. Upstream,
health-check, discovery, and route changes are classified from the complete
candidate. A new dedicated plaintext gRPC listener can carry an h2c toggle as a
`new_listener_only` change; changing h2c on a retained address is
restart-required, so the Apps creator never mutates an existing plaintext
listener and refuses same-address sibling risk before preview.

The sparse global operations use the same path. `global_set`,
`compression_set`, and `rate_limit_global_set` first produce one canonical
complete candidate, then the registry classifies it. `rate_limit.max_conns` is hot (#106): retained listeners publish a new
admission cap in place, new listeners start with the candidate cap, and already
admitted connections are never terminated. `global.log_format`,
`observability.metrics.host_label`, and compression/global rate/key/burst
changes are also hot (#91). Operation summaries contain field
names only, and a stage update preserves the original pre-stage rollback base.

For the strongest guarantees, use the Console or admin API for configuration
changes. Direct file edits followed by SIGHUP are safe for hot-reloadable
changes; for restart-required changes they produce a clearly recorded failed
reload rather than silent mixed state.

## Configuration authority: managed vs file_owned

Jul.IA has exactly one authoritative desired-state writer at a time, declared
by `[global].config_authority` (ADR 0019):

| Value | Meaning |
| --- | --- |
| `managed` | Jul.IA owns the configuration file. Console/API writes are validated and persisted through the coordinator below. An external edit is never silently adopted — it becomes *drift*, resolved only through an explicit, authenticated adoption. |
| `file_owned` (default) | An external file or GitOps pipeline owns the configuration file. SIGHUP and the file watcher behave exactly as described in this document. Every mutating admin endpoint is refused with `409 config_authority_read_only` before any side effect. |

The field is `restart_required`. In managed mode, change it through a complete
`stage_restart` candidate; in file-owned mode, the external owner edits the file
and restarts the process because admin mutations are disabled. It cannot be
hot-applied: it moves ownership of persistence, history and drift detection
between subsystems wired at startup. **Omitted resolves
to `file_owned`** — this is a fixed default, never derived from
`[admin].enabled` or any other field, chosen because a wrong `managed` default
fails silently (SIGHUP becomes a no-op) while a wrong `file_owned` default
fails loudly (every write is refused with a named reason). See
[configuration.md](configuration.md#global) for the
full field reference and [deployment.md](deployment.md#configuration-authority)
for the operational implications, migration, and adoption workflow.

**In `managed` mode:**

- The file watcher and SIGHUP no longer trigger a reload. Both re-assess drift
  — comparing the raw SHA-256 of the file against the digest Jul.IA last
  persisted — and update the status/Console banner. A watcher event whose
  digest matches Jul.IA's own last write is still recognized and suppressed
  exactly as before; anything else becomes drift.
- Drift is assessed at exactly four event-driven points — never polled: the
  watcher, SIGHUP, immediately before every managed write, and an explicit
  `POST /api/config/authority/refresh`. The last of these lets an operator or
  the Console force an up-to-date drift assessment on demand — for example
  before deciding whether to adopt — without waiting for one of the other
  three to fire.
- Managed writes (`POST /api/config/apply`, the structured patch API, the
  listener trust-policy patch, `stage_restart`, and history rollback) are
  refused while drift is unresolved, or before the managed baseline has ever
  been established (a fresh `managed` boot starts `managed_unadopted`).
- An unresolved external edit is adopted through
  `POST /api/config/adopt-external` (preview at
  `GET /api/config/adopt-external/preview`), which requires the dedicated
  `config:adopt` permission and full confirmation. Adoption runs the exact
  same validation/preflight pipeline as any other apply; there is no reduced
  path for externally-authored bytes.
- A restart with unresolved drift still **serves** the file — refusing to
  start would turn a configuration problem into an outage — but the managed
  baseline does not advance, so the external bytes never become Jul.IA's
  desired state merely by surviving a restart.

**In `file_owned` mode**, behavior is unchanged from every description in the
rest of this document: SIGHUP and the watcher adopt external edits exactly as
they always have, and the admin write paths are disabled.

## Two states: *applied* vs *serving*

- **Applied** — the new configuration passed validation, was persisted to disk,
  and a reload was triggered. This is what the apply API confirms.
- **Serving** — the live runtime has finished swapping to the new configuration.

When `[cache].reload_policy = "invalidate"` or a route sets
`[servers.locations.cache_policy].reload_policy = "invalidate"` (#624,
[ADR 0030](adr/0030-cache-purge-recovery-latency-and-cutover.md)), committing a
new serving generation (`Publish`) atomically advances the route's ownership
epoch (`RouteEpoch`) and executes scoped cache invalidation for changed or
removed routes/upstreams, fencing any in-flight pre-cutover origin fills, `304`
revalidations, background `stale-while-revalidate` refreshes, or delayed
old-handler requests while keeping unrelated routes warm. Dry-run previews and
aborted `Prepare` generations never invalidate cached entries.

The admin apply path waits for the live reload outcome up to the **currently
serving** config's `reload_timeout` plus a small scheduling margin. A candidate
that changes `reload_timeout` affects the *next* apply, never the one that
submits it (R15-01). The response includes a `reload` object that carries the
  correlated result: `outcome` (`applied_live`, `applied_degraded`,
`no_change`, `not_applied`, or `saved_not_live`), `started_at`, `completed_at`,
`duration_ms`, `persisted`, per-subsystem status (`http`, `stream`, and
`admin`), per-phase timings in `phase_durations_ms` (milliseconds), and the
`desired_version` / `serving_version` fingerprints. If the reload is still in
flight when the coordinator's wait expires, the response returns
`saved_not_live` so the operator knows the config is persisted but the live
swap has not yet been confirmed.

## Managed apply coordinator

The admin write path is implemented by `ConfigApplyCoordinator` in
[`internal/app/config_apply.go`](../internal/app/config_apply.go). The
coordinator serializes every managed write, keeps the exact previous raw bytes,
runs preflight, persists atomically, suppresses file-watcher echoes, submits a
correlated reload, waits for the result, and — when the reload fails before
`Publish` — restores the exact previous bytes including comments and formatting.

The coordinator is one type split by responsibility across files in
`internal/app`: `config_apply.go` (types, entry points, preflight and hot
publication), `config_apply_baseline.go` (version/baseline CAS and managed
drift), `config_apply_stage.go` (planned-restart staging and discard),
`config_apply_ledger.go` (apply identity, idempotency and terminal
finalization) and `config_apply_restore.go` (restoration and terminal-result
construction). The split is structural only; lock order and transaction truth
are unchanged.

The restoration guarantee applies only to managed admin writes. SIGHUP and
file-watch are external sources: they never rewrite the file, so a failed
external reload leaves the previous runtime serving while the disk may differ.
The Console offers retry or file repair for external failures.

A managed hot apply is refused while a planned restart is pending; the response
includes `pending_restart` and the operator must discard or complete the staged
restart first. Restart-required changes return `restart_required: true` with
`can_stage: true` so the UI can offer staging instead of a flat rejection.

## Managed apply terminal ledger

Every managed write is assigned a **boot-scoped apply ID** of the form
`rl_<instance>_<sequence>`, where `<instance>` is a 12-hex-character identifier
generated once per process (so IDs are never reused across restarts) and
`<sequence>` is a monotonic per-process counter. The coordinator records the
transaction in a bounded in-memory ledger
([`internal/admin/managed_apply_registry.go`](../internal/admin/managed_apply_registry.go))
that carries three lifecycle states:

- **pending** — accepted but not yet terminal. Never evicted.
- **finalizing** — the single terminal callback has been claimed and the
  terminal side effects (history, audit, metrics, ledger) are being applied.
  Never evicted; a duplicate finalization callback is rejected here.
- **terminal** — exactly one terminal result has been recorded. Retained
  subject to the ledger's capacity and TTL bounds.

A browser retrieves the exact record by ID at
`GET /api/config/applies/{id}`, independent of any later transaction, so a
newer apply can never overwrite the result the operator is awaiting. Response
rules:

| Condition | Status |
|---|---|
| malformed ID (neither `rl_<instance>_<sequence>` nor legacy `rl_<sequence>`) | `400 Bad Request` |
| unknown or evicted ID | `404 Not Found` |
| record present, still `pending` | `202 Accepted` with `state=pending` |
| record present, `finalizing` | `202 Accepted` with `state=finalizing` |
| record present, `terminal` | `200 OK` with the terminal record |
| record in an invalid lifecycle state | `500 Internal Server Error` |

`finalizing` is externally observable but remains **non-terminal**: the runtime
outcome exists while history, audit, metrics and terminal-ledger completion are
still running. A record is terminal only when `state=terminal` — HTTP 200 alone
is never the terminal test — so clients must keep polling until then.

Each pending record also carries the **absolute transaction deadline** (see
[Reload timeout and deadlines](#reload-timeout-and-deadlines-globalreload_timeout)),
so the Console can render a deadline-aware "finalization expected by …" hint and
switch to a past-deadline message when the poll expires.

**Legacy IDs.** The lookup parser still accepts `rl_<sequence>` for compatibility.
This does not manufacture a record: an unknown legacy ID returns `404`, just as
an unknown instance-scoped ID does. New operations use instance-scoped IDs.

**Retention.** Terminal results are retained for at least **512 entries or one
hour**, whichever keeps more recent results; pending and finalizing records are
never evicted.

**Permission.** The endpoint is authorized by **any-of** `status:read` **or**
`config:apply`, so a principal privileged enough to apply configuration may read
the secret-free result of its own transaction without also holding
`status:read`.

**Secret-free by construction.** A ledger record never carries raw TOML, bearer
credentials, token digests, secret-expanded configuration, or the caller's
source IP. The owning token id is private and is never serialized to the
endpoint.

## Exactly-once finalization

Every terminal transaction is finalized **exactly once**. The finalizer claims
the terminal callback through the ledger's `finalizing` state; a duplicate
callback for the same ID is rejected without producing duplicate history, audit,
or metric side effects. The terminal side effects then run in a fixed order:

1. Claim `pending` → `finalizing`.
2. Record history according to the snapshot decision matrix.
3. Record the history-outcome metric.
4. Record the terminal managed-apply metric.
5. Emit the operation-specific terminal audit event.
6. Complete the per-ID terminal ledger record.
7. Update the convenience latest pointer only when this record is the newest.
8. Publish the advisory finalization-health state.
9. Release the in-flight gate and expose terminal completion.

The per-ID terminal ledger is deliberately completed **after** history so a
browser retrieving the exact ID observes the record only once its history and
audit provenance are attached; the `finalizing` state (step 1) is the externally
observable window during which those steps run.

**History rules.** An accepted apply (`applied_live`, `applied_degraded`, or
`no_change`) and a rollback each receive a history snapshot. A restoration failure creates an
**emergency recovery snapshot** containing the exact pre-apply configuration
even though the attempted apply failed.

**Finalization degradation is advisory, never a runtime-apply failure.** A
committed apply stays a success (`ok=true`) even if its history snapshot or its
ledger/audit finalization degraded. The degradation is surfaced as a
non-blocking advisory on the ledger record (`history_error` /
`finalization_error`) and rendered alongside — never replacing — the apply
outcome; it is never a readiness or success signal in either direction. A
finalization-callback panic is caught, converted into a finalization error,
surfaced through admin health, and never wedges the coordinator: finalization
failure is an observability/compliance degradation, not a runtime rollback.

## Planned-restart staging

A `stage_restart` apply mode persists a candidate that contains restart-bound
changes without triggering a live reload. The staged configuration takes effect
on the next process restart.

At most one staged candidate is in flight at a time. A second `stage_restart`
request received while a candidate is already pending **updates the existing
managed staged candidate** rather than being rejected: the new candidate
replaces the previously staged one on disk, but the original pre-stage backup
(`.bak`) and the marker's base serving/canonical versions are preserved so the
rollback base and the diff base remain the configuration that was serving when
the *first* stage was created (never the intermediate staged candidate). The
response reports `pending_restart.staged` (surfaced by the Console as the
"staged configuration updated" outcome). The staged diff is always computed
against the original serving config, so successive updates cannot drift the
rollback baseline.

Two sidecar files are written adjacent to the active config:

- `<config-path>.pending-restart.json` — the marker (state, digests, versions,
  pending subsystems); mode `0600`; atomic write.
- `<config-path>.pending-restart.bak` — the exact previous raw bytes; mode
  `0600`; atomic write.

### Crash-consistent staging order

1. Backup written atomically to `.bak`.
2. Marker written in `prepared` state with base and candidate digests.
3. Candidate written atomically to the active config path.
4. Marker updated to `staged` state.

On a crash between steps 2 and 4 the next startup's `Reconcile` repairs the
state:

| Marker state | Disk digest vs marker | Action |
|---|---|---|
| `prepared` | equals base | Write never completed — remove marker + backup |
| `prepared` | equals staged | Write completed, state not updated — promote to `staged` |
| `staged`   | equals staged | Successful startup with staged config — remove marker + backup |
| any | neither | Inconsistent — log warning, preserve backup, require manual recovery |

### Discard

`DiscardPlannedRestart` restores the backup only after verifying:

1. Marker is present and in `staged` state.
2. Current disk digest matches the marker's staged digest (no external edit).
3. Live serving version still matches the marker's base serving version (no
   concurrent reload changed the runtime while the restart was pending).

On any verification failure a `409 Conflict` is returned and no file is touched.

## The apply preflight (truthfulness gate)

Before a configuration is written to disk, the admin write path runs a full
preflight so that a configuration recorded as *applied* is validated to build
and bind under preflight conditions:

1. **Parse + structural validation** — rejects malformed TOML and invalid field
   combinations.
2. **Candidate construction** — resolves secret references exactly once into an
   immutable `config.Candidate{Raw,Effective,Redaction,Digests}`. The same
   candidate is handed to the live reload transaction, so the runtime does not
   re-resolve secrets or re-build the effective config after the preflight
   passes. The redaction state is *not* installed until the asynchronous reload
   commits.
3. **TLS certificate validation** — checks cert/key files using the resolved
   candidate.
4. **Composition-root dry-run** — builds the entire runtime from the candidate
   (plugins, static roots, proxy/gRPC/FastCGI handlers, auth, WAF, router,
   compression) without disturbing the live runtime. A build error (or panic)
   aborts the write.
5. **Stream (L4) dry-run** — builds every `[[stream]]` route set from the
   candidate so a bad target is rejected too.
6. **HTTP listener bind-probe** — every newly introduced HTTP listen address is
   bind-probed and released on TCP. If the server block enables HTTP/3, the
   same address is also bind-probed on UDP, so an apply that adds an unbindable
   TCP port or a conflicting UDP port is rejected before the file is written.
7. **Stream listener bind-probe** — every newly introduced `[[stream]]` listen
   address (TCP and UDP) is bind-probed and released, symmetric with the HTTP
   probe.
8. **Restart-required and listener-rebind checks** — compares the candidate
   against the startup-bound effective fingerprint and the bind-time
   fingerprints of kept listeners. Secret-content rotation is detected via
   file digests. The live bound-listener snapshot is also used for the
   Console's pending-restart indicator, so the indicator reflects actually
   bound listeners rather than the on-disk baseline (R9-11).

Only after all gates pass is the file written and the reload triggered.

### Managed-apply terminal handoff

A managed apply retains its single-writer gate through every possible
restoration and the final disk-state read. Once config-path mutation is complete,
the coordinator releases both its in-flight admission state and the server's
`ReloadRequest.Finalized` gate **before** the per-ID ledger can become terminal.
Consequently, terminal status is a reliable readiness signal: a caller that
observes a terminal record may immediately submit the next valid apply and will
not receive a stale “previous apply is still in flight” rejection.

History snapshots, audit events, metrics, latest-result projection and terminal
ledger publication remain exactly-once and serial. They use a separate managed
finalization lock, so a later apply may begin after restoration without allowing
two managed finalizers to write history concurrently. The synchronous apply
response is still delivered only after its terminal finalization returns.

## The ReloadPlan transaction

The live reload is implemented as a `ReloadPlan` value that owns exactly one
`config.Candidate` per transaction. Secrets are resolved once at Resolve time;
all later phases read the same effective config and redaction state. The phases
are:

1. **Resolve** — obtain the immutable `config.Candidate`. On the admin apply
   path the candidate is the one already built during preflight and handed to
   the reload transaction; on SIGHUP/file-watch it is built here from the raw
   source config. In both cases secrets are resolved exactly once per reload.
2. **Validate** — run structural/runtime validation on `Candidate.Effective`.
3. **Lifecycle** — compare the candidate fingerprint against the startup
   fingerprint; then check kept listeners for bind-time property changes.
4. **ChangeAssessment** — compare the effective candidate with the live
   configuration through the authoritative lifecycle registry, then verify
   independently mutable resource identities. A proof of equality terminates
   as `no_change`; uncertainty fails closed into the normal reload path.
5. **Prepare** — build the handler tree, stage upstream pools and closers, and
   prepare any `PreparedRuntime` components for this transaction (D08, #90):
   #100's candidate certificate providers for retained TLS addresses whose
   certificate identity changed are built and validated here, so a malformed
   candidate aborts the reload before any live mutation.
6. **StageListeners** — bind every newly added listen address; HTTP/3 QUIC
   resources are created but their accept loops are **not** started. A bind
   failure aborts the reload before Publish, leaving the old generation
   authoritative.
7. **Publish** — the ordered commit boundary. Commit the `PreparedRuntime`
   (e.g. #100's certificate provider swaps, applied before the handler
   generation is stored so a new vhost route can never be selected against a
   stale certificate mapping), then commit the handler generation, install the
   candidate's redaction state, assign the live config, and swap the handler
   pointer. Each of these writes is ordered but not a single atomic
   transaction; the swap is race-free because the handler pointer is stored
   with one atomic operation and because downstream readers observe the new
   generation only after it is fully built.
8. **Activate** — start serving on staged TCP and HTTP/3 listeners.
9. **Retire** — remove listeners no longer in the config, retire the old
   handler generation after it drains, and retire the `PreparedRuntime`
   asynchronously (bounded by `[global] shutdown_timeout`, like handler
   generation retirement) so Publish never waits on it.
10. **PostCommit** — apply committed dynamic side effects that do not need a
   prepared resource: log level/format, metrics host-label mode, cache scalar
   policy/capacity, GOMAXPROCS, and stream-proxy reload.

On any failure before Publish, `Abort()` releases all candidate resources
without touching live state. On any failure after Publish, the reload is
recorded as **degraded** (`Outcome=applied_degraded`) but is not rolled back,
because Publish is the point of no return. If the reload deadline expires
after Publish, the outcome is also reported as `applied_degraded` rather than
`not_applied`, because the handler generation has already committed and an
unsafe rollback would risk mixed state. Every phase records its wall-clock
duration in milliseconds; the total `duration_ms`, per-phase
`phase_durations_ms`, and per-subsystem timings are exposed in the
`ReloadResult`.

### Identity planes and the no-change proof

The proof deliberately separates six identities:

| Identity | Meaning | A proven `no_change` does |
| --- | --- | --- |
| Raw source | Exact TOML bytes owned by persistence/history, plus the server's parsed pre-expansion config | Persists and records the bytes normally, and advances the server's parsed raw metadata snapshot |
| Effective/canonical configuration | Resolved values used for versioning and comparison | Advances the effective metadata snapshot; preserves the handler-generation redaction base and replaces its bounded current-metadata overlay |
| Lifecycle semantics | Closed-world disposition of every field, resolved against retained/new listeners | Must contain no restart, validation-reserved, new-listener, or hot serving delta; ignored-only changes are eligible |
| Installed runtime resources | Current content identity of TLS and every reload-sensitive external input | Must be proven equal; an opaque identity forces the normal path |
| Handler generation | Handler pointer, generation ID, listeners, pools, closers, background leases, and retirement ownership | Preserves it exactly and consumes no generation ID |
| Transaction/history | Persistence, authority, audit, exact-ID ledger, and history identity of this accepted event | Advances normally and records the distinct terminal outcome |

Consequently, raw-only edits such as comments/formatting, or changes confined
to lifecycle-`ignored` fields, can be accepted without manufacturing a new
serving generation. An ignored effective change may advance the canonical
configuration version while the handler generation stays fixed; after adoption
`desired_version == serving_version` and `published=false` truthfully states
that no runtime Publish occurred. Raw-only formatting can advance provenance
without changing either canonical version.

The lifecycle comparison preserves server-block order within each listener,
location order, middleware plugin order, and backend order. These orders can
affect default routing, regex precedence, middleware composition or backend
tie-breaking. The reload assessment also rebuilds when blocks are reordered
across distinct listeners because active exchanges retain declaration
coordinates. Duplicate locations retain their own authentication and WAF
policy.

The proof is conservative. Same-path data-plane and admin certificate/key
rotations are detected from the installed content fingerprints. Inputs whose
installed content identity is not yet exposed to the coordinator—plugin and
static-root paths, gRPC descriptors/reflection, htpasswd and WAF files,
backend/discovery TLS policy or HTTPS transport identity, and Kubernetes
in-cluster identity—force the normal reload path. Unknown never means
unchanged.

For `no_change`, `persisted=true`, `published=false`, HTTP/stream/admin
subsystems are `skipped`, the handler pointer and generation ID stay stable,
and no generation-owned resource is allocated, committed, retired or closed.
Only phases that actually ran appear in `phase_durations_ms`; metrics use the
bounded outcome `no_change` and phase `change_assessment`. A prior degraded
subsystem remains degraded because no commit occurred to replace or repair it.

The `admin` subsystem reports RBAC policy update failures independently of the
`stream` subsystem, so a policy installation problem does not mask the L4
stream-proxy reload status.

The admin listener's own TLS certificate joins this same hot-certificate story
(#336): a changed `[admin.tls]` cert/key candidate is built and validated
during the shared admin `Prepare`/`Commit` seam (`PrepareTLS`/`CommitPreparedTLS`,
reusing #100's `CertProvider`/`DynamicCertProvider`) alongside the RBAC policy
candidate, and both commit together, atomically, at the same reload boundary.
A malformed admin candidate aborts the whole apply before persistence, exactly
like the data plane's `PreflightTLS`. `[admin.tls].enabled` and `.min_version`
remain restart-required, matching `servers.*.tls`'s own split.

### Publish-then-Activate ordering

The `Publish` phase installs the new handler generation **before** `Activate`
starts accepting connections on staged listeners. This guarantees that a client
reaching a newly bound address finds handlers ready for it, and that a client
on a kept address is handled by the new generation as soon as the atomic swap
completes — never by the old generation after a listener has started serving
new connections.

## Lifecycle classification: single source of truth

The authoritative classification is the Go registry in
[`internal/lifecycle/registry.go`](../internal/lifecycle/registry.go). It is the
**machine authority**: the runtime never reads lifecycle behavior from YAML,
Markdown or JSON. [`docs/config-lifecycle.yaml`](config-lifecycle.yaml),
[`docs/generated/config-lifecycle.md`](generated/config-lifecycle.md) and
[`docs/generated/config-lifecycle.json`](generated/config-lifecycle.json) are
deterministic renderings of it, produced by `make lifecycle-generate` and
verified by `make generated-check`. Hand-editing them changes nothing at
runtime and fails CI.

The world is closed. Every public TOML leaf reachable from `config.Config` —
inventoried once by [`config.SchemaPaths`](../internal/config/inventory.go) —
has exactly one disposition, and an unregistered path fails closed:
`lifecycle.Lookup` reports absence and `lifecycle.ClassOf` returns an error
naming the regeneration command. Nothing defaults to hot reload.

The classes are:

- **hot_reload** — takes effect on the next successful reload.
- **restart_required** — takes effect only after a process restart. A managed
  admin apply is rejected with HTTP 409 and `restart_required: true` (or can be
  persisted explicitly through `stage_restart`); a `file_owned` SIGHUP/file-watch
  adoption attempt records a failed/not-applied reload while the running value
  remains unchanged.
- **new_listener_only** — honored for a brand-new listen address on reload;
  changing the property on an already-bound listener is restart-required.
- **ignored_deprecated** — parsed for v1 compatibility but read by no runtime
  consumer. Changing `global.access_log`, `global.error_log`,
  `servers.*.access_log` or `servers.*.error_log` never creates a pending
  restart and is never reported as applied. Use
  `[observability.access_log]` instead.
- **validation_rejected_reserved** — a reserved seam that configuration
  validation rejects today, so no running process can have consumed it. This
  covers `servers.*.tls.acme.dns_provider` (DNS-01 is not implemented; `http-01`
  and `tls-alpn-01` are both supported and are ordinary settings) and
  `servers.*.locations.*.rate_limit.max_conns` (connection caps are
  listener-global).

Lifecycle checks compare **effective values** (secret references resolved,
file-backed secrets digested, `worker_threads` auto resolved to the effective
GOMAXPROCS cap). This prevents a saved secret-reference change from hiding a
real structural change and detects file-content rotation. Hot-reloadable
fields such as `worker_threads` are diffed against the live effective value so
that a change is applied on the next successful reload.

Values that carry secrets never leave the process: `admin.token`,
`admin.rbac.principals.*.token`, the discovery tokens, and the TLS
certificate/key/CA/CRL material are compared as digests. Certificate, key,
client-CA and CRL material is digested by **file content**, so rotating a file
in place without editing the configuration is still detected as a change.

### Conditional classification

Some paths do not have one fixed answer: a bind-time value edited on a listen
address that survives the reload strands the running socket, while the same
edit confined to an address the reload adds or removes is adopted when the new
socket binds. `lifecycle.Classify(before, candidate, live)` resolves those
entries against the live listener set. It is pure — no filesystem, no network —
so the configuration preview API and the apply path reach identical verdicts
from the same inputs.

### TLS, PKI, ACME and HTTP/3

These subsystems are classified per exact leaf rather than as one group, so a
restart reason names the field that actually changed:

- `servers.*.tls.enabled`, `.min_version`;
- `servers.*.tls.acme.enabled`, `.email`, `.ca`, `.domains`, `.challenge`,
  `.cache_dir`, `.ocsp_stapling`, plus the reserved `.dns_provider`;
- `servers.*.http3.enabled` — the **http3** QUIC listener itself: whether a
  UDP socket exists at all is a bind-time decision;
- `servers.*.h2c`.

`servers.*.tls.client_auth.mode`, `.ca_file`, `.verify_san` and `.crl_file` are
**hot** (#486): the listener reads its client-certificate policy per handshake
from a holder that Prepare rebuilds — loading the CA bundle and
signature-checking each CRL, so a bad file rejects the reload — and Publish
swaps. The CA and CRL are digested by file content, so rewriting either in
place and reloading refreshes trust without a restart. The new policy applies to
new handshakes, including TLS session resumption; established connections keep
the certificate they were accepted with. `admin.tls.client_auth` stays
restart-bound.

All restart-bound listener fields above are compared per listen address, so
adding or removing an unrelated listener never produces a restart-required
verdict for an address nobody edited. Static `servers.*.tls.cert` and `.key`
are intentionally absent: #100 prepares and atomically publishes a candidate
certificate provider on the retained listener, so both are `hot_reload`.

`servers.*.http3.alt_svc_max_age` is the one HTTP/3 leaf that is **not** in
this restart-required list: the Alt-Svc advertisement is a per-listener atomic
state (`DynamicAltSvc`) updated in place on each successful reload, without
touching the QUIC listener itself (#161). See "HTTP/3 Alt-Svc advertisement"
below.

### Listener property changes

Listener bind-time properties (timeouts, header limits, h2c, HTTP/3, TLS
settings, mutual TLS, and the connection cap) are captured in a
`boundFingerprint` when the listener is created. That fingerprint is a checked
mirror of the registry, not a second lifecycle list:
`TestListenerBindFingerprintMirrorsRegistry` asserts every property it freezes
maps to a registry path classified as listener-bound, and that a new
listener-bound entry is added to the mapping. On reload,
`listenerBoundRebindRequired` compares the bound fingerprint against the
candidate fingerprint for each kept listener. This detects:

- an explicit config change (e.g. new TLS `min_version`);
- an in-place file rotation (e.g. a CA file whose path is unchanged but whose
  contents changed);
- HTTP/3 or h2c toggles on an already-bound address.

These changes are reported as `restart_required` and rejected before Publish.

### Pending-restart indicator

The admin `/api/runtime/overview` endpoint exposes a `pending_restart` array
that lists startup-bound subsystems whose effective values on disk now differ
from what the running process was built from. The check compares effective
values (not raw references), so rotating the contents of a `${file:...}`
secret or changing an `${env:...}` value is detected even when the reference
itself is unchanged. Listener rebind is evaluated against the live
bound-listener snapshot, not the original on-disk baseline, so a kept
listener whose bind-time settings changed is reported correctly even when the
running set has drifted from disk (R9-11).

## Generation-scoped upstream pool snapshot

Each handler generation carries an immutable map of `PoolSnapshot` values for
the upstream pools reachable from that generation's routes. The snapshot is
captured from the live registry when the generation is committed. Handlers
select backends with `PickCtx` / `BackendsCtx`, which prefer the generation-
scoped snapshot over the live registry. This gives every request a stable
backend view for its own lifetime while allowing static upstream changes to
converge on the next request after a reload (R6-04, R7-03). An in-flight
request started on generation *N* continues to see the static backend set that
was live when that generation began, even if a subsequent reload changes the
pool before the request drains.

For **service-discovery-backed pools**, the set of backends is intentionally
not frozen at reload time. The generation snapshot carries the discovery
configuration, and the actual backend list is resolved on each request so that
newly registered or deregistered instances are visible without requiring a
reload. This means discovery pools converge in request time, while static pools
converge on the next reload.

## HTTP handler-generation retirement (resource teardown)

The full per-resource ownership model — scope, identity, liveness override,
Prepare/Publish/Abort/Retire, drain and close for every runtime resource — is
[resource-ownership.md](resource-ownership.md). This section describes the
handler-generation mechanism it builds on.

The HTTP handler swap is **generational**, and a superseded generation's
resources are torn down only after the requests that may still be using them
have finished. This matters because some handlers own backend resources that
become invalid the instant they are closed:

- gRPC-transcoding **backend connections**,
- WASM **plugin runtimes**, and
- **static-file directory handles** (`os.Root`).

The sequence on a successful reload is:

1. The composition root builds the new handler map and returns it together with
   a **retire callback** that closes the *previous* generation's resources. It
   does **not** close them inline.
2. The server installs the new generation with a single atomic pointer store,
   so every request that arrives after the store immediately uses the new
   handlers.
3. The server then retires the previous generation: it marks it *retiring* and
   waits for its in-flight request count to fall to zero (the generation has
   **drained**) before invoking the retire callback. A request still executing
   on the old generation keeps its gRPC connection, plugin runtime, and static
   root alive until it returns.
4. If the old generation does not drain within the shutdown grace period
   (`[global] shutdown_timeout`, default 30s), the server logs a warning and
   closes the resources anyway, so a wedged request cannot leak them forever.

The atomic store plus reference counting makes the swap race-free: a request
increments the generation's in-flight counter **before** it checks the
*retiring* flag, while retirement sets *retiring* **before** it reads the
counter. Under Go's sequentially-consistent atomics, if retirement observes a
zero count and closes resources, any racing request is guaranteed to see
*retiring* set and retry on the live generation instead of touching a closed
connection. A **rejected** reload never reaches step 1's swap: its freshly
built (staged) resources are closed immediately and the live generation is
untouched.

### Long-lived connection matrix

This matrix covers a successful HTTP handler reload on a retained listener,
with the route and backend unchanged. Listener removal, upstream churn and
external backend failure have their own ownership boundaries. "Continues"
does not disable backend read timeouts, RPC deadlines or client cancellation.
The evidence keys below identify named tests, including distinct assertions
for reload, grace expiry and shutdown within the same protocol test.

| Connection | Reload | Forced resource retirement after HTTP grace | HTTP server shutdown | Frontend mTLS/CRL rotation | HTTP `send_timeout` |
| --- | --- | --- | --- | --- | --- |
| HTTP/1.1 request | Unrelated reload: existing request finishes on its old generation (H-R); entry narrowing/withdrawal retires the entry's active exchange within `2s` (#642/#563) | Resources close; no blanket request-context cancellation on unrelated reload. A request using a closed resource can still fail (H-F) | Active response waits for grace (`1s`/`2s` on `ExchangeRegistry`), then the connection is closed (S-S) | Subsequent requests on keep-alive connections re-check current CA/CRL/SAN/mode policy per request (`403` on newly invalid required cert, #642/#563); optional-cert stream continues when route is not narrowed (TLS-1) | Write-inactivity budget, not request lifetime; absolute `write_timeout` remains a separate cap (W) |
| HTTP/2 / HTTP/3 request | Unrelated reload: existing stream keeps its generation (G-R); entry narrowing/withdrawal resets only the narrowed entry's H2/H3 stream within `2s` while sibling entries on the same connection continue (`collateral_count = 0`, #642/#563) | Same resource boundary as HTTP/1; an active native-proxy stream survives idle-connection closure (G-F) | Active streams wait for grace, then the connection is closed (G-S) | Every new H2/H3 stream re-checks current CA/CRL/SAN/mode policy per request and denies newly invalid required certs with `403` without closing the shared connection (#642/#563); optional-cert stream continues when not narrowed (TLS-2) | Per-stream write/flush operation budget, not byte-progress refresh during one large operation (W) |
| HTTP/1.1 WebSocket upgrade | Unrelated reload: existing tunnel continues (WS-R); narrowing/uncertain reload retires the entry's owned WebSocket within `2s` (`1s` RFC 6455 Close `1008` window + `1s` forced cutoff, #642/#562) | Idle backend connection cleanup does not close an un-narrowed tunnel (WS-F) | Owned H1 WebSocket is drained on shutdown/listener removal (`1001 Going Away`, bounded forced fallback, WS-S, #562) | New requests re-check current CA/CRL/SAN/mode policy; narrowing retires active tunnels within `2s` (#642/#563) | Not applied after hijack (WS-W) |
| Proxied SSE / long HTTP response | Unrelated reload: existing response continues (S-R); entry narrowing/withdrawal aborts the narrowed entry's stream within `2s` (#642/#563) | Active proxy response survives idle-connection cleanup (S-F) | Waits for grace, then is cut (S-S) | Narrowing/CRL revocation on a cert-requiring entry aborts that stream within `2s` (#642/#563); optional-cert stream with `require_client_cert = false` continues (TLS-1, TLS-2) | Quiet time between events is not a lifetime limit; blocked output is bounded (W, S-W) |
| Native gRPC proxy stream | Unrelated reload: existing RPC continues (G-R); entry narrowing/withdrawal resets the narrowed entry's H2 stream within `2s` (#642/#563) | Active HTTP/2 backend RPC survives handler `CloseIdleConnections` (G-F) | Waits for grace, then is cut (G-S) | New RPC streams re-check current CA/CRL/SAN/mode policy per request; narrowed active RPC streams reset within `2s` (#642/#563); plaintext h2c is outside mTLS (TLS-2) | HTTP/2 per-stream write operation budget; RPC deadlines remain independent (W) |
| Transcoded gRPC stream | Unrelated reload: RPC may complete normally within grace (T-R); entry narrowing/withdrawal aborts the stream within `2s` (#642/#563) | Handler closure closes its owned gRPC client connection and cancels the backend stream (T-F) | Active downstream response is cut at grace; backend RPC is cancelled (T-S) | Subsequent requests re-check current frontend `client_auth` policy; narrowed active streams end within `2s` (#642/#563); this column is not backend trust rotation (TLS-1, TLS-2) | Uses its downstream HTTP protocol's budget, independently of the backend RPC deadline (W) |
| L4 TCP / UDP session | TCP pool and established UDP session are retained for unchanged targets (L-R) | Not governed by HTTP handler-generation grace | TCP has a separate drain grace; UDP sessions are closed (L-S) | Not applicable: Jul is relaying rather than terminating client TLS here | Not applicable: HTTP `send_timeout` does not configure L4 writes |

HTTP shutdown grace is `[global] shutdown_timeout` (default 30 seconds).
It is not a hard end-to-end process-exit deadline: leased background work has
its own bounded wait and generation resources have their own cleanup. L4 TCP
shutdown uses its separate 30-second drain grace. Owned HTTP/1.1 `101`
WebSocket upgrades initiate a bounded RFC 6455 Close handshake (`1008` on
entry narrowing/withdrawal, `1001` on listener removal/shutdown) within the
`1s` graceful window and force-close both legs by `2s` (#562, #642);
peer-initiated Close handshakes are forwarded transparently in both directions.
HTTP/2 and HTTP/3 Extended CONNECT tunnels use the same bounded retirement
policy: the cutoff is armed independently of blocked tunnel writes, Close
frames are attempted independently on both hops after the current frame
finishes, and no further frames are forwarded on a leg after Jul sends its
Close. Peer Close frames are still observed during the graceful window.
Forced retirement ends only the affected frontend stream, not healthy siblings
on its connection.
On established TLS connections (HTTP/1.1, HTTP/2, HTTP/3), every new request
re-evaluates `r.TLS` against the listener's current `client_auth` policy
(`mode`, CA pool, CRLs, `verify_san`) and the location's `require_client_cert`
flag (#563, #642).

#### Named evidence

- **H-R:** `TestReloadDrainsBeforeRetiringClosers` in
  [server reload tests](../internal/server/reload_test.go).
- **H-F:** `TestLongLivedHTTPForcedRetirementDoesNotCancelRequest` in
  [generation tests](../internal/server/generation_test.go); fake time proves
  that resource closure and ordinary request cancellation are distinct.
- **WS-R / WS-F / WS-S:** `TestLongLivedWebSocketReloadAndShutdown`, subtests
  `reload_and_forced_retirement` and `shutdown`,
  `TestAudit653BackendInitiatedCloseIsForwardedBothWays`, and
  `TestRealProxyWebSocketRetirementHandshakeAndForcedFallback` in
  [proxy stream tests](../internal/handler/proxy_stream_test.go).
- **S-R / S-F / S-S:** `TestLongLivedSSEReloadAndShutdown`, the same two
  lifecycle subtests, in [proxy stream tests](../internal/handler/proxy_stream_test.go),
  plus `TestSharedH2StreamRetirementAndPerRequestCertRecheck`,
  `TestRealH1StreamRetirementAndPerRequestCertRecheck`, and
  `TestSharedH2MultiHostStreamRetirement` in
  [sharing retirement tests](../internal/server/sharing_retirement_test.go) and
  `TestHTTP3SharedConnStreamRetirementAndPerRequestCertRecheck` in
  [HTTP/3 mTLS tests](../internal/server/http3_mtls_test.go).
- **G-R / G-F / G-S:** `TestLongLivedNativeGRPCReloadAndShutdown`, subtests
  `reload_and_forced_retirement` and `shutdown`, in
  [native gRPC tests](../internal/handler/grpcproxy_test.go), plus
  `TestRealNativeGRPCStreamRetirementAndSiblingContinuity` in
  [gRPC retirement tests](../internal/server/grpc_retirement_test.go).
- **T-R / T-F / T-S:** `TestLongLivedTranscodedGRPCReloadAndShutdown`, subtests
  `reload_graceful_completion`, `forced_retirement` and `shutdown`, in
  [transcoder handler tests](../internal/handler/grpctranscode_accounting_test.go),
  plus `TestRealTranscodedGRPCStreamRetirementAndBackendCancellation` in
  [gRPC retirement tests](../internal/server/grpc_retirement_test.go).
- **TLS-1 / TLS-2:** `TestLongLivedMTLSStreamSurvivesClientRevocation`, subtests
  `http1` and `http2`, and `TestReloadRefreshesClientCRLWithoutRestart` in
  [client-auth reload tests](../internal/server/mtls_reload_test.go), plus
  per-request certificate re-check and stream retirement on shared connections
  in `TestSharedH2StreamRetirementAndPerRequestCertRecheck`,
  `TestRealH1StreamRetirementAndPerRequestCertRecheck`, and
  `TestHTTP3SharedConnStreamRetirementAndPerRequestCertRecheck`. Shared
  handshake-policy evidence applies to TLS-terminated protocol rows; it is
  not a claim that plaintext gRPC or TLS passthrough authenticates clients.
- **W / WS-W:** `TestSendTimeoutConnectionKeepsAbsoluteCap`,
  `TestSendTimeoutConnectionTransportBoundaries`,
  `TestSendTimeoutRefreshesWritesAndFlushes`,
  `TestSendTimeoutHeadersAndFinalization` and
  `TestSendTimeoutLeavesHijackedConnectionAlone` in
  [response-writer tests](../internal/respwriter/respwriter_test.go).
  **S-W:** `TestDownstreamSendTimeoutAllowsCompressedProxyStream` in
  [proxy timeout tests](../internal/handler/proxy_timeout_test.go).
- **L-R / L-S:** `TestStreamPoolReusedAcrossReload` in
  [L4 admission tests](../internal/stream/l4_admission_test.go),
  `TestLongLivedUDPSessionReloadAndShutdown` in
  [UDP session tests](../internal/stream/udp_session_test.go), and
  `TestReloadRemovingListenerDoesNotWaitForActiveSessions` /
  `TestCloseWaitsForSessionsThatEndWithinGrace` in
  [L4 drain tests](../internal/stream/removed_listener_drain_test.go).

#### Long-lived connection retirement, certificate re-check and owned upgrades (#519, #642, #563, #562)

- **Entry-scoped stream retirement and per-request certificate re-check: delivered (#642, #563).**
  On every HTTP/1.1, HTTP/2, and HTTP/3 request arriving on a TLS listener, Jul
  re-evaluates `r.TLS` against the listener's current `clientAuthBundle`
  (`mode`, CA pool, CRLs, `verify_san`) and the location's `require_client_cert`
  setting, rejecting newly invalid or revoked required certificates with `403
  Forbidden` on that stream without closing shared HTTP/2 or HTTP/3
  connections. When a publish narrows an entry's effective access (or makes an
  `uncertain` access change without a `keep_open_entries` exception), Jul
  retires that entry's active exchanges across all prior generations within a
  fixed **`2s` bound** (`1s` graceful window + `1s` forced cutoff). Periodic
  maximum connection-age timers and ad-hoc session-termination APIs remain
  non-goals.
- **Owned HTTP/1.1 `101` upgraded session lifecycle: delivered (#562, #642).**
  Hijacked HTTP/1.1 `101 Switching Protocols` connections are wrapped in an
  owned upgraded session registered with `ExchangeRegistry`. For WebSockets
  (`Upgrade: websocket`), Jul serializes writes at RFC 6455 frame boundaries,
  sends an unmasked Close frame to the client (`1008` on narrowing/withdrawal,
  `1001` on listener removal/shutdown) and a masked Close frame to the
  upstream within the `1s` graceful window, and force-closes both legs by `2s`
  (counting only a completed Close control-frame handshake in
  `graceful_count`). Peer-initiated Close handshakes are forwarded
  transparently in both directions. Non-WebSocket opaque `101` upgrades are
  closed directly without fabricating WebSocket frames and counted in
  `forced_count`.
- **Retirement metric and Console totals: available.** The existing
  `jul_transport_retired_total{mode="graceful|forced"}` contract is unchanged.
  Each superseded handler generation whose resource-retirement callback runs
  is counted once: `graceful` after drain, `forced` after grace expiry.
  Aborted candidates and startup without a previous generation are not
  retirements; late drain/repeated cleanup do not count again. `forced`
  describes resource retirement, not proof that every active stream ended.
  The existing warning still supplies generation/grace detail. See
  [retirement alerting](observability.md#handler-generation-retirement).
  The read-only **Connection lifecycle across reloads** card shows graceful/forced generation-retirement totals
  since process start, with explicit zero/unavailable and restart-reset
  behavior. Per-entry exchange retirement outcomes (`ended_exchanges`,
  `graceful_count`, `forced_count`, `completed_within_bound`,
  `collateral_count`, `keep_open`, `claim`) are reported on `/api/config/apply`,
  `/api/config/patch/apply`, and `/api/sharing` (`last_retirement`).

`TestTransportRetirementMetricExactlyOnce`,
`TestTransportRetirementMetricSkipsUnownedGeneration` and
`TestDoReloadDegradedOnBindFailure` back the generation accounting in
[generation tests](../internal/server/generation_test.go) and
[reload tests](../internal/server/reload_test.go); `ExchangeRegistry` and
protocol retirement are backed by
[exchange tests](../internal/respwriter/exchange_test.go),
[sharing retirement tests](../internal/server/sharing_retirement_test.go),
[HTTP/3 mTLS tests](../internal/server/http3_mtls_test.go), and
[proxy stream tests](../internal/handler/proxy_stream_test.go). See
[known limitations](known-limitations.md#long-lived-connections) and
[mTLS operational notes](mtls.md#operational-notes).

### Generation-owned background work

Some work legitimately outlives the request that started it. Today that is the
response cache's `stale_while_revalidate` refresh: the client is served the stale
representation immediately and the origin is contacted afterwards.

Such work is **not** allowed to escape generation accounting. Before the
originating request returns, it takes a **background lease** on its generation
(`internal/background`). The lease increments the *same* in-flight counter used
by requests, so step 3 above applies to it unchanged: a superseded generation
keeps its gRPC connections, plugin runtimes and static roots open until its
leased work finishes.

The lease also fixes the work's lifetime:

- the operation context is rooted in the **process** context, not the client
  connection, so a client disconnect does not abort it;
- it carries an absolute deadline equal to `[global] shutdown_timeout`, so no
  single operation can delay retirement indefinitely;
- forced retirement (step 4) **cancels the lease before closing the
  generation's resources**, so leased work can never be using a resource that is
  being torn down;
- process shutdown cancels the live generation's leased work and then waits for
  it for at most `[global] shutdown_timeout`, so shutdown stays bounded.

A generation that has begun retiring **refuses** new background work rather than
migrating it to the live generation: the work belongs to the handler tree it
captured. A refused acquisition leaves the in-flight accounting balanced, so a
rejected attempt can never pin a generation open.

The operation name is a closed set of constants, never caller-supplied, so it is
safe in metrics and logs. See [Background revalidation
lifecycle](cache.md#background-revalidation-lifecycle) for the cache-side
contract, including the explicit list of request-context values a refresh
inherits.

### Stateless per-reload components

Not every reloaded component owns teardown-sensitive resources. Per-location
**authenticators** (CIDR / Basic / JWT / forward-auth) are rebuilt fresh on each
reload that reaches `Prepare` and the previous set is dropped for the garbage collector: an
authenticator holds no background worker, timer, or long-lived socket — its
JWKS cache refreshes lazily on the request path, never from a goroutine — so
there is nothing to close and no retire callback to schedule. This is validated
at runtime by `internal/auth`'s `TestReloadChurnNoLeak`, which drives sustained
build/exercise/drop churn across every auth permutation and asserts the
goroutine count and post-GC heap return to their pre-churn baseline.

### Trusted-proxy policy (`[servers.client_address]`)

The per-listener trusted-proxy policy is **hot_reload**, and truthfully so: the
policy is compiled into an immutable value while the new handler tree is
prepared, and the identity middleware that reads it is installed in that same
tree. A malformed prefix therefore fails the build during Prepare and aborts the
reload before Publish — no listener ever serves a half-applied policy. Nothing
about the policy is captured at bind time, so a kept listen address adopts the
new policy with the rest of the handler generation.

### Backend trust (`backend_tls`)

The outbound TLS policy is **hot_reload**, and the class was earned rather than
assumed: every consumer demonstrably rebuilds from the candidate policy.

- The HTTP reverse proxy, native gRPC passthrough and the gRPC-JSON transcoder
  build their clients with the handler generation that owns them, so a new
  generation dials with the new policy and cannot reuse a connection
  established under the old one.
- The resolved policy's **fingerprint is part of the upstream pool's identity**,
  so a changed policy rebuilds the pool and with it the active health-check
  client. That is what closed the last gap: a probe would otherwise have kept
  verifying with the trust it started with.

Because the fingerprint digests file *contents*, rotating a certificate in place
— with no configuration edit at all — changes the pool identity and is applied on
the next reload. Detection and action are now the same thing for this field,
where they were deliberately separated while the consumers were still being
wired.

A malformed policy fails while the candidate is prepared, so the reload aborts
before anything is published rather than leaving a backend unverifiable.

## Reload timeout and deadlines (`[global].reload_timeout`)

A managed admin apply runs under **one absolute transaction deadline**. The
deadline is bound at HTTP admission as `now + reload_timeout` and the *same*
deadline governs the whole transaction — candidate resolution → preflight →
persistence → reload — so no single phase can be slow enough to let the overall
apply run unbounded. Following R15-01 the budget is taken from the **currently
serving** config's `reload_timeout`; a candidate that changes `reload_timeout`
governs only the *next* transaction, never the one that submits it.

A reload measures its own duration against `[global].reload_timeout` (default
10s; zero or omitted defaults to 10s). The admin apply path submits a
per-request deadline of `now + reload_timeout` to the live reload transaction.
If the reload cannot reach Publish before the deadline expires, it is
**cancelled before Publish** (`Outcome=not_applied`, `timed_out=true`) and the
previous generation remains authoritative. This is bounded cancellation: only
the side-effect-free preparation phases are interruptible, so a slow factory
never leaves the runtime in a mixed state.

After Publish the timeout no longer cancels work; the remaining activation and
post-commit phases complete even if the deadline has passed, and the outcome is
recorded as `applied_degraded` if a post-commit side effect fails or the
overall duration exceeded the threshold.

The same `reload_timeout` also bounds the **pre-persistence** work of an admin
apply — secret resolution, candidate build, and the full preflight gate (parse,
dry-run handler build, TLS assembly, stream/listener bind probes, startup-
resource construction). If any of those side-effect-free phases exceeds the
deadline **before** the candidate is written to disk, the apply is aborted, the
on-disk configuration is left untouched, and the admin API returns
`504 Gateway Timeout` with a `timed_out_phase` field naming the phase that
overran (one of `resolve`, `preflight_validate`, `preflight_tls`,
`preflight_handlers`, `preflight_stream`, `preflight_listeners`, or
`preflight_startup_resources`). Because nothing was persisted this is a distinct
outcome from a validation failure (`400`) and from an in-flight reload that
saved but could not go live (`202 saved_not_live`): a pre-persistence timeout is
fully roll-back-safe. Following R15-01, the budget is taken from the **currently
serving** config's `reload_timeout`, not the candidate's.

The default 10s should accommodate all normal configs; operators may raise it for
very large configs or environments with slow DNS.

## Changes that require a restart

Use a restart instead of a reload for startup-owned settings.
The authoritative list is the Go registry; the complete per-path table is the
generated [configuration lifecycle reference](generated/config-lifecycle.md),
with the same data in [`config-lifecycle.yaml`](config-lifecycle.yaml) and
[`config-lifecycle.json`](generated/config-lifecycle.json).
`lifecycle.DiffConfig` compares the effective value of every registered path
using schema-derived extractors, so a field cannot be added to the registry
without being diffed. The runtime rejects the following categories with `restart_required` at apply
time (admin path) or at swap time (SIGHUP/file-watch):

- **ACME issued-domain set / issuer** — frozen when the autocert manager is
  built at startup.

`global.worker_threads` is *not* restart-required: the GOMAXPROCS cap is
applied dynamically on the next successful reload. `global.log_format` is also
*not* restart-required (#91): the base structured logger's text/JSON encoding
is a swappable delegate (`DynamicHandler`) that `OnReloaded` installs
atomically on every successful reload, without rebuilding the `*slog.Logger`
or any package reference to it — log *level* was already hot-reloadable, and
now format is too.
- **Listener bind-time settings** — for an address the server already holds,
  the socket is bound once and reused. Changing read/read-header/write/idle
  timeouts, max header bytes, h2c, HTTP/3, or the global connection cap cannot
  rebind the listener live.
- **TLS handshake parameters on an existing listener** — minimum TLS version
  is baked into the listener's TLS config. Static certificate/key content and
  the data-plane **mtls** client-authentication policy are the deliberate
  exceptions: #100 and #486 hot-reload them through prepared per-listener
  holders. **http3** `enabled` and `h2c` are likewise decided when
  the address binds; `http3.alt_svc_max_age` is hot — see below.
- **Tracing** — the provider/exporter/resource/propagator/tracer pipeline is
  wired once at startup. `observability.tracing.sample_ratio` is hot (#99):
  successful Publish atomically swaps only the stable ParentBased sampler's root
  delegate before the candidate handler/config becomes reachable. New root spans
  use the new ratio; parent decisions and already-started traces do not change.
  `enabled`, `endpoint`, `exporter`, `service_name`, and `insecure` remain
  restart-bound.
- **Response cache** — the cache backend (LRU/disk tiers and counters) is
  built once at startup and remains process-scoped across ordinary handler
  reloads. Its five scalar policy/capacity fields (`default_ttl`,
  `disk_max_size`, `memory_max_size`, `stale_if_error`,
  `stale_while_revalidate`) hot-reload through an atomically-swapped policy
  snapshot and in-place memory/disk store resize (#92): a lowered cap evicts
  strict LRU entries/files immediately at Publish, a raised one never evicts,
  and existing entries' `ExpiresAt`/`StaleUntil` timestamps are never
  retroactively changed — only entries created or revalidated after the swap
  observe the new policy. `enable`/`disable` and disk-path replacement remain
  restart-required, gated separately in #93.
- **HTTP/3 Alt-Svc advertisement** — `servers.*.http3.alt_svc_max_age` is
  *not* restart-required (#161): each listener's Alt-Svc state is a per-address
  atomic (`DynamicAltSvc`) that `ReloadPlan.Publish()` refreshes in place after
  every successful reload, so a new `ma` value is advertised on the next
  response without rebinding the QUIC (UDP) socket. This only reprices an
  advertisement already being sent — it cannot start or stop HTTP/3 itself,
  which stays gated on the bind-time `enabled` field above. A live QUIC accept
  loop failure (independent of any reload) also flips the advertisement to
  `Alt-Svc: clear` and disables it for the rest of the process's life; a cold
  restart that leaves `enabled = false` on an HTTP/3-capable binary always
  emits an explicit `clear` too, since Jul keeps no persisted record of what a
  prior process generation advertised. See
  [known-limitations.md](known-limitations.md) for the client-caching and
  max-age transition-boundary caveats.
- **Egress allow-list** — `egress.enabled` and `egress.allow` are
  `hot_reload` (#94). Prepare compiles an immutable candidate generation; Publish
  makes it authoritative for newly admitted auth/plugin/discovery/PKI work. New
  operations cannot reuse H1/H2 pools created under an older policy; Consul/K8s
  worker generations are cancelled/fenced at Publish while their backend-pool
  runtime state survives; process-lifetime ACME/OCSP clients select the current
  generation per exchange. A failed candidate leaves the live policy untouched.
- **Admin structural resources** — `admin.enabled`, `admin.listen`, history
  directory/retention, TLS protocol mode/minimum version and admin mTLS handshake
  policy remain startup-owned. In contrast, Console/plugin-upload policy, admin
  request/SSE limits, durable audit sink path/rotation, `admin.token`, RBAC and
  admin static certificate/key are all hot-reloadable; see the generated
  lifecycle reference for the exact leaves.

### Selected runtime changes and remaining boundaries

Both selected gaps are implemented: #99 hot-reloads
`observability.tracing.sample_ratio` without replacing the tracing pipeline,
and #94 hot-reloads `egress.enabled`/`egress.allow` with generation-correct
auxiliary outbound consumers and connection pools. The egress leaves are
classified `hot_reload` in the lifecycle registry. Structural/startup leaves
remain restart-bound; [hot-reload strategy](hot-reload-strategy.md) explains
the value-based decision rubric for any later change.

Adding a brand-new `listen` address is *not* restart-required: the reload binds
it fresh. Only changes to an address the server is already serving are gated.
Neither is `[observability.metrics].host_label` (#91): it is an atomic flag the
metrics middleware reads per request, flipped by `OnReloaded` on every
successful reload with no registry rebuild and no counter/histogram/gauge
reset. `[observability.access_log]` (`enabled`, sink selection, file/format,
rotation) is fully hot-reloadable too (#98): a candidate sink generation is
built and validated before Publish, committed with the new handler generation,
and the previous generation's file/syslog resources close only after its own
requests drain. The permanent Console Operations-Log tail is never recreated
by an access-log change.

### L4 stream listeners {:#l4-stream-listeners-are-not-affected}

`[[stream]]` routes (`proxy_pass`, `sni_routes`, `alpn_routes`, `proxy_protocol`,
`connect_timeout`, `idle_timeout`, `max_udp_sessions`, `tls_passthrough`) are
swapped atomically per listener and take effect on the next connection.
ALPN rule order is significant; existing connections retain their original
route snapshot and admission ownership. See [offered-ALPN routing](stream-alpn.md).

`protocol` is also hot-reloadable. An L4 listener is keyed by protocol **and**
address, and TCP and UDP occupy independent port spaces, so switching the
protocol on one numeric address is a transactional remove/add: the candidate
protocol's socket is bound before any live state is mutated, and only then is
the previous listener retired. Established TCP connections follow the retired
listener's drain boundary — they keep relaying until they close or hit
`idle_timeout` — while new traffic arrives on the candidate protocol; tracked
UDP sessions of the retired listener are torn down. The reload does **not**
wait for established connections: the retired listener stops accepting at
once and drains in the background, so a long-lived session cannot stall later
reloads or shutdown. Process shutdown bounds that drain (and every live
listener's) at 30 seconds, then closes the sessions still relaying. If the
candidate cannot build its
routes or bind its socket, nothing is mutated and the previous protocol keeps
serving. This is proven by the real-socket matrix in
`internal/stream/protocol_switch_test.go` and
`internal/stream/removed_listener_drain_test.go`.

`listen` keys a different listener, which is bound fresh and drained. See
[stream-proxy.md](stream-proxy.md#hot-reload).

## Optimistic concurrency

The admin apply path is guarded by `base_version`: if the live configuration
changed since the edit was prepared, the apply is rejected with `409 Conflict`
so a stale edit cannot clobber a concurrent change. See
[console.md](console.md) for conflict handling.

## Console planned-restart action selection (#81)

The Console obtains lifecycle paths and subsystems from the canonical Go
registry-backed preview. It does not maintain a frontend hot/restart table.
Until pending-restart state is known, the primary action is disabled. A pending
snapshot change forces a fresh preview of the exact ordered operations; a moved
base blocks instead of substituting a newer token.

The three primary labels are **Apply live**, **Save for next restart**, and
**Update staged configuration**. Restart-required and mixed candidates stage the
complete candidate. `rate_limit.max_conns` is hot on retained and new listeners;
listener-owned timeout/header/protocol settings keep their authoritative
`new_listener_only` or restart-required behavior. A `global.reload_timeout` edit uses the
currently active timeout for that transaction; the new value governs later
transactions.

## HR-06B admin operational generation

`admin.console`, `admin.plugin_upload_enabled`, `admin.plugin_upload_max_size` and `admin.plugin_upload_dir` are `hot_reload` after #157. They publish together with the existing immutable admin authentication/RBAC snapshot, and the outer admin handler pins that single snapshot once per request. Authentication, Console dispatch, upload admission/limit/directory and safe projections cannot mix generations inside one request.

Upload directory preparation occurs before Publish and is reversible. A preparation failure leaves the previous live generation untouched. `admin.enabled` and `admin.listen` remain structural `restart_required` fields; a mixed candidate changing either one is not partially hot-applied. The generated lifecycle registry remains authoritative.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.



## Final bounded runtime-policy transitions (#106)

The final runtime-dynamics tranche adds three policy-only live transitions while
preserving the same whole-candidate transaction boundary.

### `rate_limit.max_conns`

- **Prepare:** canonical validation only; no live cap mutation.
- **Publish:** update each retained listener's stable Jul-owned admission limiter
  before the candidate configuration/runtime snapshot is published. Newly staged
  listeners were already built with the candidate effective cap.
- **Abort:** no cap mutation.
- **Retire/PostCommit:** none.

The cap governs **new admission**. Lowering it never closes admitted TCP/TLS/HTTP
connections; if active connections exceed the new finite cap, no new connection
is admitted until active drops below it. `0` is unlimited. The effective cap
continues to honor the existing `[rate_limit].enabled` master switch live.

### `admin.history_keep`

- **Prepare:** stage only the scalar retention value; no filesystem deletion or
  backend migration.
- **Publish:** atomically install retention on the existing history object before
  the candidate admin snapshot advertises it.
- **Abort:** live retention and files remain unchanged.
- **Retire/PostCommit:** a tightening runs a serialized prune. Failure is bounded
  advisory health (`prune_failed`) and never converts an applied config into a
  failed one.

Managed-apply history finalization happens after terminal commit, so the rollback
snapshot created by the same successful apply observes the **published candidate
retention**. A candidate that also changes `admin.history_dir` remains a complete
staged-restart candidate; Jul never partially applies only `history_keep`.

### `servers.*.tls.acme.ocsp_stapling`

- **Prepare:** validation only; ACME manager/account/cache/provider identity is
  unchanged.
- **Publish:** atomically toggle the stable OCSP provider wrapper before the new
  config snapshot is visible.
- **Abort/Retire/PostCommit:** no manager or listener resource work.

Disabling prevents new lookups from initiating a refresh through the stapler;
already-started refresh work may finish. Cached staple state remains owned by the
stable wrapper and may be reused when re-enabled. Broader ACME domain, challenge,
account, issuer and cache transitions remain outside this seam.

## Effective version confidentiality (#644, unreleased)

Effective desired/serving versions are opaque keyed identifiers scoped to a
private durable context. Raw persisted/base/history revisions retain their
existing meaning. Provision the key before starting or upgrading, including
read-only and container deployments. See [effective versions, migration and
recovery](effective-versions.md) for comparison rules, legacy pending-state
handling, key backup/loss and the binary-downgrade boundary.
