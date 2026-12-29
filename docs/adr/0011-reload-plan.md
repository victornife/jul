# ADR 0011 — ReloadPlan: a single, side-effect-free reload transaction

- **Status:** Accepted — ReloadPlan transaction implemented; the Go lifecycle registry is the sole machine authority for configuration lifecycle behavior and its human/machine mirrors are generated and checked (R5-01 through R5-17, 2026-07-19; closed-world amendment 2026-08-07; semantic no-op amendment 2026-09-15). HTTP/3 startup amendment dated 2026-12-30.
- **Date:** 2026-07-16 (updated 2026-07-19; amended 2026-08-07 for #89 and 2026-09-15 for #408 and 2026-12-30 for #854)
- **Deciders:** Jul.IA maintainers
- **Applies to:** configuration reload, secret resolution, listener lifecycle, upstream pool lifecycle, HTTP/3, ACME, admin preflight, lifecycle governance
- **Source:** Round 5 external re-audit (R5-01 through R5-17)

## Context

The reload path had evolved into an ordered sequence of in-place mutations across several independently mutable states: the global redaction registry, the handler generation pointer, upstream registry live/staged maps, TCP and HTTP/3 listener goroutines, raw and effective config pointers, certificate providers, the L4 stream runtime, and dynamic runtime policy (`log_level`, `worker_threads`).

Round 5 found that this ordering allowed candidate state to leak into live state before commit: secret expansion mutated global redaction during validation; HTTP/3 accept loops started before publish; TCP listeners served the previous generation while the new handler tree was still being built; upstream pool backends were visible before the new handler generation was published; and restart-required classification was duplicated across preflight, direct reload, pending-restart checks, and documentation.

## Decision

Adopt a single **`ReloadPlan`** value that owns every piece of candidate state from resolution through publish or abort, and a **`lifecycle.Registry`** that is the single source of truth for restart-required classification.

### 1. ReloadPlan transaction

`internal/server/reload_plan.go` defines `ReloadPlan` with the phases:

1. **Resolve** — expand secrets once and build the immutable `config.Candidate` (raw config, effective config, redaction state, secret digests, candidate fingerprint).
2. **Validate** — run structural/runtime validation on `Candidate.Effective`.
3. **Lifecycle** — compare `CandidateFP` against the bound startup fingerprint.
4. **ChangeAssessment** — prove whether effective serving inputs changed, including independently mutable external resources.
5. **Prepare** — build handlers and stage upstream/generation resources.
6. **StageListeners** — bind new TCP listeners and HTTP/3 resources without serving.
7. **Publish** — atomically install redaction state, swap configs, publish handler generation, and commit pool/generation resources.
8. **Activate** — start serving on staged listeners.
9. **Retire** — stop listeners no longer in the config, retire the old handler generation, and retire committed `PreparedRuntime` resources within their bounded lifetime.
10. **PostCommit** — apply committed dynamic side effects that do not need a prepared resource (currently log level/format, metrics host-label mode, cache scalar policy/capacity, `GOMAXPROCS`, and stream reload).

Static certificate rotation is no longer a separate `Refresh` phase: since #100, candidate certificate providers are built during **Prepare** and published through `PreparedRuntime` before the new handler generation becomes reachable.

On any failure before Publish, `Abort` releases all candidate resources without touching live state.

### 1a. Semantic no-op terminal path (#408)

After Lifecycle and before Prepare, the plan may terminate with `no_change`
only after a proof that every classified difference is lifecycle-`ignored` (or
there is no effective difference) and every independently mutable resource
with an exposed installed identity is unchanged. Resources without such an
identity force the normal Prepare/Publish path. Same-path static and admin TLS
certificate rotations are real changes because the proof compares installed
content fingerprints, not path strings.

This path adopts raw/effective configuration and current redaction metadata,
but it preserves the handler pointer, generation ID, listener set and all
generation-owned resources. It runs no Prepare, StageListeners, Publish,
Activate, Retire or PostCommit side effect. `no_change` is therefore a terminal
success with `persisted=true` and `published=false`, not a synonym for the
non-terminal `saved_not_live` outcome.

### 2. Pure secret resolution and redaction state

Secret expansion was moved from `internal/config/secrets.go` into `config.NewCandidate`, which returns a deep-copied effective config and a self-contained `redact.State`. The global redaction registry is updated only inside `ReloadPlan.Publish`, so validation, preflight, and aborted reloads cannot alter live redaction behavior.

### 3. Lifecycle registry

`internal/lifecycle/registry.go` declares the disposition of every public
configuration path in a single registry. `lifecycle.RestartRequired`,
`lifecycle.Classify`, `lifecycle.Lookup` and `lifecycle.StartupFields` are
consumed by:

- `Preflight.Apply` (admin write gate);
- `Server.doReload` (direct reload gate);
- pending-restart checks for the Console banner;
- diff warnings;
- docs generation/validation.

The registry also drives the effective startup fingerprint, which captures
resolved values and file-content digests for startup-bound fields.

### 3a. Closed-world Go authority and generated mirrors (amendment, #89)

The 2026-07-19 registry was flat but not closed: it grouped whole subtrees such
as `servers.*.tls` behind one entry, and `FieldClass` returned `hot_reload` for
an unregistered path. A newly added startup-consumed field was therefore
persisted and reported as applied while the running process kept serving the
startup value. This amendment closes that gap.

1. **One schema inventory.** `config.SchemaPaths` / `config.SchemaLeaves`
   (`internal/config/inventory.go`) is the single reflection over the TOML
   schema. It represents every dynamic collection key as the canonical wildcard
   segment `*`, is deterministic, and is independent of build tags. Lifecycle
   classification, generated references and later configuration-contract tooling
   consume it instead of re-walking the struct tree.

2. **Closed world.** Every leaf of `config.SchemaLeaves` has exactly one
   disposition in `lifecycle.Registry`, or an explicit entry in
   `lifecycle.SchemaExemptions` carrying a specific source-backed justification.
   The exemption map is currently empty. Tests reject a schema leaf with no
   disposition, a registry path the schema does not expose, a duplicate path, and
   two entries that can match the same concrete path.

3. **Fail-closed lookup.** `lifecycle.Lookup` returns `(Entry, bool)` and
   `lifecycle.ClassOf` returns an `*ErrUnclassified` naming the regeneration
   command. No API returns `hot_reload` for an unknown path.

4. **Human and machine mirrors are generated.** `docs/config-lifecycle.yaml`,
   `docs/generated/config-lifecycle.md` and
   `docs/generated/config-lifecycle.json` are rendered from the registry by
   `go generate ./internal/lifecycle` (`make lifecycle-generate`). Generation is
   deterministic: sorted, network-free, and free of timestamps, absolute paths
   and map-iteration order. `make generated-check` compares the rendered bytes,
   writes nothing, and fails with the exact regeneration command. The runtime
   never reads lifecycle behavior from YAML, Markdown or JSON.

5. **One conditional classification service.** `lifecycle.Classify(before,
   candidate, live)` is side-effect-free and resolves the entries whose
   disposition depends on the live listener set: a bind-time value edited on a
   retained address is restart-required, while the same edit confined to an
   address the reload adds or removes is adopted when the socket binds. Reload
   gating, managed apply preflight, planned restart, diff projections and the
   Phase 5 preview API consume this one service, so preview cannot disagree with
   apply. `internal/server.listenerBindFingerprint` remains the socket-level
   comparator but is a *checked mirror*: a test asserts each property it freezes
   maps to a registry path classified as listener-bound, and that a new
   listener-bound registry entry is added to that mapping.

6. **Bounded, secret-free output.** Registry metadata and classification results
   contain canonical paths, closed class names, bounded subsystem identifiers and
   fixed reason text. Secret-bearing paths are extracted as digests, and
   certificate, key, CA and CRL material is digested by file content so an
   in-place rotation is still detected without the bytes leaving the process.
   `lifecycle.DiffEntry` carries no before/after values.

7. **Classification records proven behavior.** Splitting a coarse entry never
   promotes a field to `hot_reload` in anticipation of unlanded work. At the
   time of the closed-world amendment, cache policy, static certificate material,
   access-log sinks and tracing were deliberately restart-bound pending their
   focused implementation issues. Later work promoted only the leaves whose
   runtime semantics were actually proved (#92 cache scalars, #100 static
   certificate/key rotation, #98 access-log sinks); tracing remains restart-bound
   at this baseline. `stream.*.protocol` was likewise reclassified to
   `hot_reload` only after a real-socket characterization matrix proved the
   listener transaction binds the candidate protocol before retiring the previous
   one.

### 4. Activation order

Successful reload now publishes the handler generation before listeners start accepting:

```
commitFn()              // promote pools/generation
s.handlers.Store(...)   // publish new handler generation
stagedTCP.Activate()    // start serving TCP
stagedHTTP3.Activate()  // start serving HTTP/3
```

### 4a. HTTP/3 startup degradation and staged restart recovery (#854)

Cold start can serve the TCP listener when its configured QUIC listener
cannot bind UDP. The installed listener records the bind failure and TCP
responses send `Alt-Svc: clear`. An unexpected loss of the live QUIC accept
loop records a distinct degraded reason and also clears the advertisement.
The process keeps serving TCP. The affected address needs a normal restart
to recreate the UDP listener.

Reload retains the atomic staging rule above. Failure to bind candidate
QUIC resources rejects publication and leaves the prior serving generation
in place. A failed candidate is visible in the native reload outcome and
does not become installed listener state. This preserves existing service
during a change while allowing a fresh process to offer the TCP service it
can actually start.

Startup reconciliation of a planned restart needs the exact staged source
and successful required listener activation. If QUIC bind or early accept
fails by that check, preserve the stage and verified backup. In managed
authority a degraded boot serving the staged source blocks replacements of
that stage until native recovery. Authorized discard restores the disk
source only. Activation of the restored config needs a restart. Verify
recovery from the affected vantage with a fresh TLS-verified QUIC exchange
on the intended activation and an independent TCP control. Installed state,
reused connections and local advertisements alone do not establish
external reachability or client fallback.

See [#854](https://github.com/victornife/jul/pull/854),
[HTTP/3 listener diagnosis](../http3.md#diagnose-a-listener) and
[ADR 0036](0036-native-diagnosis-evidence-and-selective-proposals.md).

### 5. Generation-scoped pool snapshots

The handler factory receives an immutable `upstream.SnapshotMap` at commit time. In-flight requests from the previous generation continue using their own snapshot, so they never observe backends introduced or removed by a newer generation.

## Completed implementation table

| Component | File | Responsibility |
|-----------|------|----------------|
| `ReloadPlan` | `internal/server/reload_plan.go` | Transaction object owning candidate state and reload phases |
| `config.Candidate` | `internal/config/candidate.go` | Immutable raw + effective config, redaction state, and secret digests |
| `redact.State` | `internal/redact/state.go` | Self-contained redaction state installed only at Publish |
| `lifecycle.Registry` | `internal/lifecycle/registry.go` | Sole machine authority for the disposition of every public configuration path |
| `config.SchemaPaths` | `internal/config/inventory.go` | The one schema-path inventory; closed-world coverage is measured against it |
| `lifecycle.Classify` | `internal/lifecycle/classify.go` | Side-effect-free conditional classification shared by preview and apply |
| `lifecyclegen` | `internal/lifecycle/lifecyclegen/main.go` | Deterministic generator and non-mutating check mode for the YAML/Markdown/JSON mirrors |
| `Preflight.Apply` | `internal/app/preflight.go` | Admin write gate using live snapshot and lifecycle registry |
| `Server.doReload` | `internal/server/server.go` | Orchestrates `ReloadPlan` phases |
| `GenerationResources` | `internal/app/generation.go` | Generational handler-closer and pool staging lifecycle |
| `Registry` | `internal/upstream/registry.go` | Pool staging/reuse across reloads |
| `listenerEntry` | `internal/server/listener.go` | Staged TCP listeners with deferred activation |
| `h3Listener` | `internal/server/http3.go` | Staged HTTP/3 listeners with `Activate`/`Abort` |
| Stream reload | `internal/stream/server.go` | L4 stream runtime reload invoked in PostCommit |

## Consequences

- **Positive:** one object owns the reload transaction; validation and preflight are side-effect-free; secret rotation is detected via effective-value fingerprints; HTTP/3 obeys the staging contract; activation order guarantees listeners serve only a published generation; lifecycle classification is single-sourced across preflight, reload, pending-restart checks, and docs; older in-flight requests never observe a newer generation's backends.
- **Negative / trade-off:** a cross-cutting change touching config, redaction, app, server, upstream, admin, and docs; the orchestration in `internal/server/server.go` remains a policy choke-point.
- **Invariant:** no endpoint or failed reload can alter live redaction behavior; no listener serves a candidate generation before it is published; no old request observes a newer generation's pool backends.

## Related

- Round 5 audit findings R5-01 through R5-17
- `internal/server/server.go` — reload orchestration
- `internal/server/reload_plan.go` — `ReloadPlan` implementation
- `internal/app/serve.go` — composition root and file-watch
- `internal/app/factory.go` — `HandlerFactory.Prepare`
- `internal/app/generation.go` — generational resource lifecycle
- `internal/app/preflight.go` — admin write preflight
- `internal/upstream/registry.go` — pool staging
- `internal/config/candidate.go` — immutable candidate
- `internal/config/secrets.go` — secret expansion
- `internal/redact/state.go` — redaction state
- `internal/lifecycle/registry.go` — lifecycle registry
- `docs/config-lifecycle.yaml` — field lifecycle manifest
- `docs/reload-semantics.md` — operator-facing reload semantics
- `docs/specs/reload-plan.md` — detailed implementation design
- `docs/specs/reload-tasks.md` — file-level task breakdown
