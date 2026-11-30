# Audit Register

This page identifies the current audit disposition and preserves earlier audit
evidence. Issue closure alone is not audit evidence, and a dated audit is not a
live issue tracker.

## Latest dated audit record

| Record | Source baseline | Current role | Disposition |
| --- | --- | --- | --- |
| [2026-11-30 current documentation state review](audit/2026-11-30-documentation-current-state-review.md) | Current `main` `81ceda98`; post-v2.3.1 merges #761/#766, #751/#752, #743/#744 | Focused current-state reconciliation of capability maturity, release boundary, navigation and affected claims | Four documented drift findings corrected; docs checks pass; no line-by-line whole-repository or external-link certification claimed |
| [2026-10-13 D11 closure review](audit/2026-10-13-d11-final.md) | Frozen main616f0ca; actual16-row review at integrated `c33c6de2`; per-area source/CI identities retained | All112 original dispositions and7 supplemental rows; selected repairs merged; maintainer-authorized AI acceptance record | Scoped review complete with metadata corrections; final integration tracked by #515; no independent human or whole-product certification |
| [2026-10-08 admin security continuation](audit/2026-10-08-admin-security-continuation.md) | Post-#549 `33e946d0`; remediation #550 | Maintainer-accepted risk-focused #514 checklist, route/Console inventories, corrections and private finding dispositions | Scoped review completed through #550 (`8d45cfbf`); subsequent fixed v2.2.0 packages and advisory publication are recorded separately on #514; no every-line or independent-human certification |
| [2026-10-06 admin route-policy foundation](audit/2026-10-06-admin-security-review.md) | Post-#548 `1b449614` | Targeted #514 boundary review and CI-enforced permission/transport inventory | Historical partial installment, superseded by the maintainer-accepted risk-focused #514 continuation and merged #550; the original every-line ambition is not retrospectively certified |
| [2026-09-30 read-only product and technical audit](audit/jul-audit-report-2026-09-30.md) | Frozen candidate `3258f1a3`; delivery status appended against main `9bcc9333` on 2026-10-01 | Current post-release findings plus a dated implementation/PR status snapshot; not an exhaustive certification | Findings F-01–F-19 and original evidence remain pinned to their audited baseline; the addendum distinguishes merged work from green-but-pending PRs and open phase issues |

## Archived records

Earlier point-in-time audits are stored under [`audit/old/`](audit/old/). The
archive location is organizational only: unresolved findings remain open and
their current disposition belongs to the issue tracker and #62.

| Record | Source baseline | Current role | Disposition |
| --- | --- | --- | --- |
| [2026-09-27 documentation review](audit/old/2026-09-27-documentation-review.md) | `36e0411a` at clean `main`; remediation on isolated branch | Historical **partial** documentation review and findings/coverage ledger; no exhaustive certification or 10/10 claim | D11's original inventory is reconciled with maintainer-authorized AI review under #515; D12 completed its selected controlled-CI scope through merged #575 (`39b93efb`) and closed #516; source/package and environment limits remain explicit |
| [2026-09-29 high-risk continuation](audit/old/2026-09-29-high-risk-continuation.md) | PR #482 head `bd8f5b0`; stacked PR #495 at `731fced8` | Targeted security and runtime boundary review; nine branch workflows passed on the exact PR head | Authentication ambiguity, admin mutation admission, bounded dependency and file reads; remaining scopes and verification limits explicit |
| [2026-09-29 cache/WAF/plugin continuation](audit/old/2026-09-29-cache-waf-plugin-continuation.md) | Stacked after PR #495 head `731fced8` | Merged via #496; tree matches `ed302aae` | Conditional/cache timing and occupancy, WAF compilation input/deadline, plugin fetch/module/request integrity; other ledger rows remain open |
| [2026-09-29 final high-impact batch](audit/old/2026-09-29-final-high-impact-batch.md) | Stacked tip `5a592d40` | Merged via #497; integrated tree matches that tip at `23c68d6f` | CGI/uWSGI framing, short stream writes, bounds and host routing; not a full audit |
| [2026-09-16 pre-soak readiness audit](audit/old/2026-09-16-pre-soak-readiness-audit.md) | `b1e2dfc5` plus PR #416 | Historical readiness evidence at its dated baseline; #421/#425 record the subsequent soak and stable release | P0 items BL-01..BL-07 and P1 items BL-08..BL-10/BL-13/BL-16/BL-24..BL-26 closed via PR #416 (merged `03fda9f8`); its remaining backlog table describes that baseline, not current issue state |
| [2026-08-31 NGINX migration corpus closure](audit/old/2026-08-31-nginx-migration-corpus-closure.md) | PR #352 merge `ec098502` plus the #154 closure tranche | Bounded migration-corpus and selected-dimension E2E evidence at the time | Closure contract; exact-head CI and merge are recorded on #154 and its closure PR |
| [2026-08-07 response-cache recertification](audit/old/2026-08-07-cache-recertification.md) | Post-#131/#132/#133 cache tree | Cache conformance and retained-GA evidence at the time | Complete; #107/#134 closed |
| [2026-08-03 combined repository re-audit](audit/old/combined-audit-2026-08-03.md) | `66c71b2c...` | Dated programme-opening audit and historical finding source | Superseded for current issue state by #62 and later implementation evidence; not rewritten retrospectively |
| [Stage 0/1 programme closure](audit/old/2026-08-05-stage-0-1-programme-closure.md) | `0de8541e...` | Exact-SHA programme-foundation disposition | Complete, with residuals transferred explicitly |
| [2026-07-31 full repository audit](audit/old/2026-07-31-full-repository-audit.md) | `e8865615` plus recorded remediations | Historical audit and remediation evidence | Maintainer-certified and superseded under #130; no independent two-human certification claimed |

## Current programme disposition

- Stable [v2.2.0](https://github.com/victornife/jul/releases/tag/v2.2.0)
  was published from immutable `b12e051139f652b400cff37d9f063f5637a7d550`.
  The [GA decision](reviews/2026-10-12-ga-220.md) separately certifies the
  existing CGC-ROUTE, CGC-RES and SEC-EGRESS bounded contracts. They remain
  **GA-soak-pending / released**, criterion 5 false. The dedicated
  [#590](https://github.com/victornife/jul/issues/590) owns that remaining soak;
  short release/deployment checks are not substitutes.
- The approved [public vision](vision/README.md) and canonical website were
  published through [#576](https://github.com/victornife/jul/pull/576), merge
  `f2d68fb74ff2a22061204dd03439914839c37d37`. The bounded consumer cleanup
  [#591](https://github.com/victornife/jul/pull/591) merged as
  `616f0ca0ec7ef3f7568ec8b11d0fc1c783df14bc`. These do not certify D11's
  original112-row review by themselves. The #515/#517 hardening implementation
  and selected repairs are merged; D11's16-row review is explicitly AI with
  maintainer authorization, not independent human certification. Final closing
  integration and live programme scope remain in #515/#62.
- Stable [v2.1.0](https://github.com/victornife/jul/releases/tag/v2.1.0),
  published 2026-09-30 at `0951090a6fb7703769a15b4749be9664a9842c98`, includes the source-bound four-hour
  measurements and the #501 access-log ownership correction, followed by
  affected logging/reload/rotation revalidation. See
  [soak evidence](soak-evidence.md) and [#480](https://github.com/victornife/jul/issues/480)
  for exact source boundaries, measurements, retained failures and final gates.
  The same-path rotation-policy boundary that remained at release was fixed
  after publication by [#537](https://github.com/victornife/jul/pull/537);
  [#502](https://github.com/victornife/jul/issues/502) is completed and closed.
  This correction does not relabel the immutable release's behavior or soak.
  [Actual package verification](release.md#published-v210-verification) records
  twelve archives, signed attestations and native execution limits. These
  publication-status edits are post-tag, not inside the release archives.
  This is release closure, not an exhaustive audit.
- Cache correctness/recertification, closed-world lifecycle authority and
  structured configuration Phase 5 are complete.
- ADRs 0016–0019 are accepted. Canonical client identity, backend trust,
  routing/response policy, configuration authority and generated contracts are
  implemented on `main`.
- Stable `v2.0.0` was published from the post-#420 exact SHA recorded in
  [#425](https://github.com/victornife/jul/issues/425), after the #421 final
  soak. #422 completed focused host-fault evidence on post-release `main`;
  it does not change the tagged release's certification.
- The pre-RC and post-RC additive capabilities included in that stable tag
  retain separate Beta maturity and now have `released` delivery in
  [status.md](status.md); release alone does not promote them to GA.
- Generic resilience includes the cross-protocol failure-attribution
  correction and its existing bounded contract is GA-soak-pending / released
  under #527; no deferred resilience expansion is implied.
- NGINX assessment, provenance and bounded include traversal are published
  Beta. #426/#365/#366/#367 added post-v2.0.0 migration translation/E2E
  evidence on `main`; #368 established the permanent migration-impact rule.
  Optional full-corpus work remains #456 CANDIDATE/LATER.
- The versioned external Admin API, remote CLI, selected runtime dynamics,
  support bundles and `jul doctor` are published Beta with separate maturity
  rows. Internal Console routes do not inherit the external API contract.
  The bounded AI experiment remains a later portfolio decision.
- Wave 6 (#437 storage headroom, #440 WAF policy visibility and #445
  diagnostics guidance) shipped in v2.1.0. These Beta/released
  additions do not inherit the stable v2.0.0 release or base-feature GA.
- The 2026-09-27 documentation ledger's **D11** has all112 original dispositions
  and a completed16-row maintainer-authorized AI review under #515; the frozen
  inventory and historical exclusions remain unchanged. **D12** now
  has executed evidence for all seven journeys in the maintainer-selected
  GitHub CI scope: real systemd/Windows identities, private-chain trust,
  routed client/firewall checks, pre-existing ACL fixtures, Docker persistence,
  AF_UNIX and registry MIME, followed by existing native macOS/archive
  reconciliation. The [deployment ledger](audit/2026-10-12-deployment-journeys.md)
  retains reports, failures, corrections and exact source/package identities;
  #575 merged as `39b93efbe43e7dc89fcb36350b9761eb218dee53` and #516 is
  closed/completed. Disposable native fixtures, shared-kernel
  namespaces and private lab PKI do not certify private production hosts,
  enterprise trust/ACL inventories, Internet/cloud firewall policy or long soak.
  This does not make the repository fully audited.
- #434 is no-go for v2.1.0. It stays CANDIDATE/LATER.

Volatile issue-level sequencing is owned by
[#62](https://github.com/victornife/jul/issues/62). Feature maturity/delivery is
owned by [`feature-status.yaml`](feature-status.yaml). The
[roadmap](roadmap/README.md) records only durable portfolio order.

A release closure entry must identify the exact SHA, commands actually run,
workflow evidence, unavailable lanes and residual risk.

---

## Rounds 9-13 evidence register

| Finding | Title | Fix location | Test | Evidence | Status | Date |
|---|---|---|---|---|---|---|
| R9-01 | Startup redaction installed before runtime use | `internal/app/serve.go` | `TestCompositionRootStartupRedactionIsolation` | Unit/integration test output | ✅ Implemented | 2026-07-17 |
| R9-02 | Typed reload requests avoid global candidate slot | `internal/app/serve.go` | `TestAdminWriteAndWatcherEcho`, `TestConcurrentAdminAppliesSerialize` | Integration/race test output | ✅ Implemented | 2026-07-17 |
| R9-03 | Graceful shutdown drains and bounded stop | `internal/server/server.go` | `TestShutdownBoundedByGraceTimeout`, `TestReloadDrainsBeforeRetiringClosers` | Unit test output | ✅ Implemented | Phase 0 |
| R9-04 | Preflight listener gates use live snapshot | `internal/app/preflight.go`, `internal/server/server.go` | `TestPreflightApplyUsesLiveSnapshotForRebind`, `TestPreflightRebindRequiredUsesLiveSnapshot` | Unit test output | ✅ Implemented | Phase 1 |
| R9-05 | Listener fingerprint detects cert rotation | `internal/server/listener_fingerprint.go` | `TestListenerBindFingerprintDetectsCertRotation` | Unit test output | ✅ Implemented | Phase 1 |
| R9-06 | gRPC reflection uses candidate snapshot | `internal/transcode/reflection.go` | `TestGRPCReflectionUsesCandidate` | Integration test output | ✅ Implemented | Phase 2 |
| R9-07 | Upstream candidate correctness | `internal/upstream/registry.go` | `TestRegistryCandidateIsolation` | Unit test output | ✅ Implemented | Phase 2 |
| R9-08 | Handler factory builds from candidate | `internal/app/factory.go` | `TestHandlerFactoryBuildMinimalConfigDryRun` | Unit test output | ✅ Implemented | Phase 2 |
| R9-09 | Pool snapshot isolation across reloads | `internal/server/generation.go` | `TestDynamicHandlerInstallsGenerationSnapshots` | Unit test output | ✅ Implemented | Phase 2 |
| R9-10 | Reflection A→B migration | `internal/transcode/reflection.go` | `TestGRPCReflectionUsesCandidate` | Integration test output | ✅ Implemented | Phase 2 |
| R9-11 | Pending-restart baseline uses effective values and live snapshot | `internal/app/serve.go`, `internal/admin/api.go` | `TestPendingRestartCheck*` in `internal/app/pending_restart_test.go` | Unit test output | ✅ Implemented | 2026-07-17 |
| R9-12 | Listener candidate lifecycle | `internal/server/server.go` | `TestReloadAddsAndRemovesListener`, `TestDoReloadDegradedOnBindFailure` | Unit test output | ✅ Implemented | Phase 1 |
| R9-13 | Candidate preflight with bound state | `internal/app/preflight.go`, `internal/server/server.go` | `TestPreflightApplyUsesLiveSnapshotForRebind` | Unit test output | ✅ Implemented | Phase 1 |
| R9-14.1 | Composition-root startup redaction test | `internal/app/startup_redaction_test.go` | `TestCompositionRootStartupRedactionIsolation` | Integration test output | ✅ Implemented | 2026-07-17 |
| R9-14.2 | Admin write + watcher echo test | `internal/app/admin_watcher_test.go` | `TestAdminWriteAndWatcherEcho` | Integration test output | ✅ Implemented | 2026-07-17 |
| R9-14.3 | Event-race test for typed reload requests | `internal/admin/operational_test.go` | `TestConcurrentAdminAppliesSerialize` | Race test output | ✅ Implemented | 2026-07-17 |
| R9-14.4 | Never-draining shutdown test | final lifecycle/soak closure | Existing bounded-shutdown coverage; final integrated evidence remains in #106 | transferred, not silently closed | ↪ Superseded/non-blocking | 2026-08-05 |
| R9-14.5 | Hot-added TLS rotation test | #100 static certificate generation | Real TCP/QUIC rotation evidence required by #100 | transferred to selected runtime-dynamics work | ↪ Superseded/non-blocking | 2026-08-05 |
| R9-14.6 | Reflection A→B migration acceptance test | — | Covered by R9-06 / R9-10 | — | ✅ N/A (duplicate) | Phase 2 |

### Round 10

| Finding | Title | Fix location | Test | Evidence | Status | Commit |
|---|---|---|---|---|---|---|
| R10-01 | Durable reload coordinator with sync enqueue ack and watcher echo suppression | `internal/app/serve.go`, `internal/app/wiring.go`, `internal/admin/server.go` | `TestMergeReloadSuppressesWatcherEcho`, `TestReloadReturns503OnEnqueueFailure` | Unit/integration test output | ✅ Implemented | `24de060` |
| R10-02 | Publish coherent runtime snapshot atomically | `internal/server/server.go`, `internal/server/reload_plan.go` | `TestLiveSnapshotCoherentDuringReload` | Race test output | ✅ Implemented | `c80d4e1` |
| R10-03 | One-shot discovery resolution during preflight | `internal/upstream/registry.go` | `TestRegistryPreflightSeedsDiscoveryPool` | Unit test output | ✅ Implemented | `b146d20` |
| R10-04 | Run listener and restart gates with LiveSnapshot even when prev is nil | `internal/app/preflight.go`, `internal/server/server.go` | `TestPreflightApplyUsesLiveSnapshotWithoutPrev` | Unit test output | ✅ Implemented | `bd87561` |
| R10-05 | Address-aware lifecycle diff and pending-restart alignment | `internal/lifecycle/lifecycle.go`, `internal/app/serve.go` | `TestDiffAddressAwareReaddedAddress` | Unit test output | ✅ Implemented | `6cb1a2d` |
| R10-06 | Evict stale gRPC transcoder connections | `internal/transcode/invoke.go` | `TestTranscoderEvictsStaleConnections` | Unit test output | ✅ Implemented | `957d838` |
| R10-07 | HTTP/3 UDP bind probe in preflight | `internal/server/server.go`, `internal/app/preflight.go` | `TestPreflightListenersHTTP3UDP` | Unit test output | ✅ Implemented | `b7ba281` |
| R10-08 | Round 10 audit register | `docs/audit-register.md` | `scripts/docs-check.py` | Docs check output | ✅ Implemented | historical audit commit |

### Round 11

| Finding | Title | Fix location | Test | Evidence | Status | Commit |
|---|---|---|---|---|---|---|
| R11-01 | Consume admin digest after suppressing watcher echo | `internal/app/wiring.go` | `TestMergeReloadConsumesAdminDigest` | Unit/integration test output | ✅ Implemented | `e174f0c` |
| R11-02 | Restore live-aware preflight gates when `prev` is `nil` | `internal/app/preflight.go` | `TestPreflightApplyUsesLiveSnapshotWithoutPrev` | Unit test output | ✅ Implemented | `79aa1c0` |
| R11-03 | Compare admin candidate digest against raw source bytes | `internal/server/server.go`, `internal/config/parser.go` | `TestAdminReloadRawDigestMatchesRawBytes` | Unit test output | ✅ Implemented | `ba4ddf5` |
| R11-04 | Discovery-only upstream candidate snapshot for reflection | `internal/upstream/registry.go` | `TestTranscodeReflectionWithDiscoveryUpstream` | Integration test output | ✅ Implemented | `c2549df` |
| R11-05 | Graceful retirement of removed gRPC backend connections | `internal/transcode/invoke.go` | `TestTranscoderRetiresStaleConnectionsDuringRequest`, `TestTranscoderEvictsStaleConnections` | Unit/integration test output | ✅ Implemented | `d1b5b92` |

### Round 12

| Finding | Title | Fix location | Test | Evidence | Status | Commit |
|---|---|---|---|---|---|---|
| R12-01 | Reused discovery pool loses reflection candidate backends | `internal/upstream/registry.go` | `TestTranscodeReflectionWithReusedDiscoveryUpstream` | Integration test output | ✅ Implemented | `a63ad49` |
| R12-02 | Retired connection promotion closes the connection it returns | `internal/transcode/invoke.go` | `TestTranscoderRetiredConnectionReappearsUsable` | Unit test output | ✅ Implemented | `2457aea` |

### Round 13

| Finding | Title | Fix location | Test | Evidence | Status | Commit |
|---|---|---|---|---|---|---|
| R13-01 | Concurrent retired connection promotion closes the shared connection | `internal/transcode/invoke.go` | `TestTranscoderRetiredConnectionConcurrentReappearance` | Race test output | ✅ Implemented | `2bdf43e` |

## Historical deferral disposition

- **R9-14.4 (never-draining shutdown test)** — transferred to and completed by the final selected lifecycle closure in #106; it is no longer deferred work.
- **R9-14.5 (hot-added TLS rotation)** — transferred to and completed by #100. HTTP/3 mTLS parity was separately corrected by #121; certificate rotation is no longer future runtime-dynamics work.

## Running the historical evidence tests

```bash
# R9-11 + R9-14.1 + R9-14.2
go test ./internal/app -run 'TestPendingRestartCheck|TestCompositionRootStartupRedactionIsolation|TestAdminWriteAndWatcherEcho' -race -count=1

# R9-14.3
go test ./internal/admin -run TestConcurrentAdminAppliesSerialize -race -count=1

# Round 10
go test ./internal/app -run 'TestMergeReloadSuppressesWatcherEcho|TestReloadReturns503OnEnqueueFailure|TestPreflightApplyUsesLiveSnapshotWithoutPrev' -race -count=1
go test ./internal/server -run TestLiveSnapshotCoherentDuringReload -race -count=1
go test ./internal/upstream -run TestRegistryPreflightSeedsDiscoveryPool -race -count=1
go test ./internal/lifecycle -run TestDiffAddressAwareReaddedAddress -race -count=1
go test -tags grpc ./internal/transcode -run TestTranscoderEvictsStaleConnections -race -count=1
go test -tags grpc ./internal/server -run TestPreflightListenersHTTP3UDP -race -count=1

# Round 11
go test ./internal/app -run 'TestMergeReloadConsumesAdminDigest|TestPreflightApplyUsesLiveSnapshotWithoutPrev' -race -count=1
go test ./internal/server -run TestAdminReloadRawDigestMatchesRawBytes -race -count=1
go test -tags grpc ./internal/transcode -run 'TestTranscodeReflectionWithDiscoveryUpstream|TestTranscoderRetiresStaleConnectionsDuringRequest|TestTranscoderEvictsStaleConnections' -race -count=1

# Round 12
go test -tags grpc ./internal/transcode -run 'TestTranscodeReflectionWithReusedDiscoveryUpstream|TestTranscoderRetiredConnectionReappearsUsable' -race -count=1

# Round 13
go test -tags grpc ./internal/transcode -run TestTranscoderRetiredConnectionConcurrentReappearance -race -count=1
```

For the authoritative reload contract, see [reload-semantics.md](reload-semantics.md). For current programme sequencing, see the [roadmap](roadmap/README.md) and #62; the combined audit remains historical evidence, while #62 owns current programme execution.
