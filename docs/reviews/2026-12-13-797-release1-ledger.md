# Ask Jul Release 1 qualification ledger (#797)

**Date:** 2026-12-13. **Status: Release 1 not qualified.** This ledger records evidence only. It
does not promote Ask Jul, authorize provider access, contact participants or
widen any approval in #62 or #113.

## Baseline

| Item | Value |
| --- | --- |
| Implementation | PR #803 (#790 `jul ask`, #791 Console Help and Routes) |
| #803 final head | `638996a43c8b1e6f49115ca5c8b36bb6ea810510` |
| Merge commit on `main` | `5cce608e3bfa290b069aa47b30be57df038eba95` |
| Approvals in force | #62 GO and #113 slot for #788/#789 (default-off foundation). #113 decision of 2026-12-11: retain the opt-in foundation and defer release promotion |
| Not authorized | live provider runs, credentials, participant contact, rollout, promotion |
| Frozen inputs | [Release 1 rubric](../specs/ask-jul-release1.md#release-acceptance-rubric-future-delivery-not-passed-here), [trial protocol](../specs/ask-jul-trial-protocol.md), [qualification runbook](../specs/ask-jul-qualification.md), [#787 baseline](2026-12-10-787-first-proxy-baseline.md) |

## Evidence kinds

The kinds below are kept separate. A row passes only on the kind it names.

| Kind | Meaning |
| --- | --- |
| **Source** | Go, Vitest or Playwright tests at a commit, including injected-helper and mocked-API tests |
| **Offline package** | Release-shaped archives built and exercised by `scripts/qualify-askjul-package.py` with no provider call |
| **Hosted package** | The same harness in the `askjul` CI matrix, uploaded as `askjul-qualification-<OS>` |
| **Provider** | An authorized real-provider run (`--real-provider`) that records answers, citations and latency. It does not score answers. |
| **Operator** | Independent, consented fresh-operator sessions under the frozen protocol |

### Recorded runs

| Kind | Revision | Platform | Result | Evidence |
| --- | --- | --- | --- | --- |
| Offline package, maintainer host | `5cce608e` (main) | linux/arm64 | 61/61, clean tree, 39 s | [JSON](evidence/2026-12-13-askjul-qualification/linux-arm64-offline-5cce608e.json) |
| Hosted package | `11d53b86` (#803 merge ref of `638996a4`) | linux/amd64 | 61/61 | [JSON](evidence/2026-12-13-askjul-qualification/hosted-Linux-pr803-merge-ref-11d53b86.json) |
| Hosted package | `11d53b86` | darwin/arm64 | 61/61 | [JSON](evidence/2026-12-13-askjul-qualification/hosted-macOS-pr803-merge-ref-11d53b86.json) |
| Hosted package | `11d53b86` | windows/amd64 | 55/55 (no PTY checks) | [JSON](evidence/2026-12-13-askjul-qualification/hosted-Windows-pr803-merge-ref-11d53b86.json) |
| Hosted CI, #803 final head | `638996a4` | GitHub runners | 70 success, 2 skipped (website), `generation-security` still running at capture; codecov/patch **96.90%** (target 90%) | [run 49115733055](https://github.com/victornife/jul/actions/runs/49115733055) |
| Provider | — | — | **not run, pending authorization** | — |
| Operator | — | — | **0 participants, pending authorization** | — |

The hosted artifacts were uploaded by run 49115733055. Their artifact digests are
`sha256:03238a6a…d3d3` (Linux), `sha256:fe67613f…8574` (macOS) and
`sha256:e0861240…26a7` (Windows). [SHA256SUMS](evidence/2026-12-13-askjul-qualification/SHA256SUMS)
covers the copied JSON.

Offline packages at `5cce608e` (linux/arm64):

| Profile | Archive SHA-256 | Binary bytes |
| --- | --- | --- |
| lean | `7a35a6405cef6517b58ee47b8f35dc2ef82cc48954a30b51b361c5a86e0b718f` | 19,857,568 |
| full | `e7c7cd1166c8383ad8c20eaf206cbd48850949a072fc82cf13daddc13410155a` | 48,758,944 |
| lean-askjul | `33b7943c41be32604a8d0bc488972c34e61b4ffcd2bf0e5f339b1feb512e405e` | 20,840,608 (+983,040) |
| full-askjul | `c74e921e1267e8eb508145dc37c5591491a74ea402b3a7d2a791fdf9ca23fb22` | 49,676,448 (+917,504) |

## Criterion ledger

"Met" names the evidence kind that meets it. "Gap" is what still blocks
Release 1. The owner is the person or decision that closes the gap.

| Gate | Evidence and result | Remaining gap | Owner |
| --- | --- | --- | --- |
| Shared path | **Source:** CLI and Console share the `internal/askjul` prepare path and outbound allowlist; Go, Vitest and Playwright tests at `638996a4`. **Offline package:** `outbound-allowlist` asserts the keys of the Console **preview** (`build`, `conversation`, `question`, `sources`; no host or lab path). `cli-follow-up-uses-generated-context` asserts the CLI answered a follow-up locally. | **Open at package level.** No packaged check captures a fake receiver's request, and none compares the CLI and Console payloads for the same question. The provider run does **not** close this: its harness sends curated questions through the Console admin API only. Closes with a separate packaged same-payload check that captures both surfaces' requests at a test receiver, or a recorded scope disposition. The packaged helper refuses loopback and private destinations, so that receiver needs its own reviewed arrangement. | Owner to be assigned (check), maintainer (receiver arrangement or scope) |
| Release/build accuracy | **Offline/hosted package:** `version-identity`, `capability-flag`, `only-ask-jul-differs`, `ordinary-help-unchanged`, `build-question`, `cli-build-question`, `console-route` (Lean+askjul returns 404) on four profiles and three OSes. | `verified_release` against a published signed release is not exercised; the harness builds a qualification version. Closes at the first release that ships the opt-in profiles. | Release owner |
| Correct useful help | **Offline package:** `first-proxy-local-answer`, `clausal-that-is-self-contained`, `cli-example-*`. Curated prepare-path grounding is source- and package-tested. | Provider answer quality is unscored. Needs the authorized provider run to capture answers, **and** a separate scoring step against expected facts written down before the run. The harness checks only status, egress, that citations were previewed, and latency; no expected-fact set exists yet. | Maintainer (authorization), @ChristinJK (run), owner to be assigned (expected facts and scoring) |
| Insufficient evidence | **Offline package:** `insufficient-evidence` (an uncurated question returns `insufficient_evidence` with a `jul help` next step) and `unrelated-question-not-qualified` (an off-topic question, fresh and after a turn). | **Open at package level** for the rubric's missing-corpus, unknown-target and live-diagnosis-request cases. Those are source-tested only. | @ChristinJK (packaged checks) |
| Provider/data negatives | **Source:** credential, permission, 429/5xx, invalid JSON, oversize, timeout, redirect and cancellation tests. **Offline package:** `consent-required`, `settings-change-invalidates`, `credential-unavailable`, `packaged-helper-refuses-private-destination`, `decline-retires-token`, `no-secret-or-path-disclosure`, `settings-privacy`. | In-flight cancellation of a sent provider call, helper RSS and latency under a real TLS exchange are source-only. The provider run measures per-question latency on the Console path. It does not cancel a sent call or measure RSS, so those two need a packaged check or a scope disposition. The source-versus-package disposition is **open, not waived** (#797 comment of 2026-12-12). | Maintainer (authorization, disposition), owner to be assigned (cancellation and RSS checks) |
| Independent operation | **Offline/hosted package:** `proxy-independent` (×7), `runtime-disabled`, `settings-unselected`, `ordinary-help-unchanged` (byte-identical `jul help`). | Managed apply/stage/rollback with a slow or crashed provider are source-tested only. The provider run does not exercise them. Accept as source evidence or add a packaged check with a stalled or killed helper. | Maintainer (scope decision) |
| Accessibility | **Source:** Vitest keyboard and focus tests; Playwright Chromium (35 at the #803 local run) including Back-withdrawal; repository axe gate in CI. | No manual assistive-technology walkthrough is recorded. | @ChristinJK (walkthrough), maintainer (review) |
| Packaged fresh operator | None. | Independent consented sessions with provider setup time in the enabled arm. Not authorized. | Maintainer (authorization) |
| Qualification | **Hosted CI** at `638996a4`: codecov/patch 96.90%, coverage gate, three-platform package jobs, browser and race jobs green; independent final-head review by @victornife. | `main` CI at `5cce608e` was still running at capture. Re-check before quoting. | @ChristinJK |
| Budgets | **Offline package:** `size-budget` +983,040 / +917,504 bytes against 2,097,152. Corpus and request/response caps are source-tested. | The 15 s deadline under a real provider is unmeasured; the provider run records `latency_seconds` per question (Console path). Helper RSS ≤ 64 MiB is measured by no harness, including the provider run. | Provider run (latency); owner to be assigned (RSS) |

**Gate status:** Release 1 is **not met**. Source, offline-package and hosted
package evidence covers every criterion it can. The open gates are:

- the provider run (captured answers and real-provider latency on the Console path) and the separate answer scoring;
- the operator sessions;
- the assistive-technology walkthrough;
- packaged CLI/Console same-payload parity, which the provider run does not close;
- the packaged insufficient-evidence cases;
- packaged in-flight cancellation and helper RSS, or a disposition for them;
- the source-versus-package disposition.

None of them can close without a recorded authorization, a new packaged check
or an owner decision accepting a narrower scope.

## Merged source qualification

**Updated 2026-12-24.** These results supersede the draft-state
[#797 update](https://github.com/victornife/jul/issues/797#issuecomment-7979165348).
They are source/CI evidence on disposable loopback fixtures, not signed release
packages, deployment trials, real-provider answer scores, or a promotion
decision. The earlier package records apply only to their listed revisions.
Evidence owner: @victornife. Revalidate the affected scenario when its native
evidence, authorization, build profile or handoff contract changes.

The [coverage matrix](../ask-jul-coverage.md) credits Explain grounding for
all 19 families after [#831](https://github.com/victornife/jul/pull/831), and
lists the tested scope of each deeper stage separately. [#820](https://github.com/victornife/jul/pull/820)
closed [#816](https://github.com/victornife/jul/issues/816#issuecomment-7780019351)
for the native CLI/Console finding handoff and bounded follow-ups, not for
real-provider answer quality.

| PR and tested scope | Reviewed head | Merge on `main` | Measured Codecov patch |
| --- | --- | --- | ---: |
| [#836](https://github.com/victornife/jul/pull/836) exact reload receipt | `75f4f01c` | `09cd9445` | [91.30%](https://app.codecov.io/gh/victornife/jul/pull/836) |
| [#837](https://github.com/victornife/jul/pull/837) reload rollback and file-owner evidence | `a90bea85` | `5e895973` | [92.12%](https://app.codecov.io/gh/victornife/jul/pull/837) |
| [#838](https://github.com/victornife/jul/pull/838) upstream TLS | `10b20119` | `88451f80` | [100.00%](https://app.codecov.io/gh/victornife/jul/pull/838) |
| [#839](https://github.com/victornife/jul/pull/839) client-facing TLS | `c85ce5cc` | `341ed8fa` | [93.70%](https://app.codecov.io/gh/victornife/jul/pull/839) |
| [#840](https://github.com/victornife/jul/pull/840) native exact-URL purge | `a633954e` | `be58efaa` | [94.44%](https://app.codecov.io/gh/victornife/jul/pull/840) |
| [#841](https://github.com/victornife/jul/pull/841) one unary gRPC mapping | `7d49a280` | `0bbac596` | [92.72%](https://app.codecov.io/gh/victornife/jul/pull/841) |
| [#842](https://github.com/victornife/jul/pull/842) WAF evaluation context | `3b1e8624` | `41a463b8` | [94.82%](https://app.codecov.io/gh/victornife/jul/pull/842) |
| [#843](https://github.com/victornife/jul/pull/843) pinned WASM revision and candidate rejection | `02449160` | `62dc9187` | [96.20%](https://app.codecov.io/gh/victornife/jul/pull/843) |
| [#844](https://github.com/victornife/jul/pull/844) logs-off route triage | `d804e9e5` | `8feca0e8` | [97.65%](https://app.codecov.io/gh/victornife/jul/pull/844) |
| [#845](https://github.com/victornife/jul/pull/845) inbound and upstream mTLS | `0ba97ebb` | `b06d8f7a` | [92.07%](https://app.codecov.io/gh/victornife/jul/pull/845) |
| [#846](https://github.com/victornife/jul/pull/846) exact request lifecycle | `e2dec246` | `2ab85e63` | [95.56%](https://app.codecov.io/gh/victornife/jul/pull/846) |
| [#847](https://github.com/victornife/jul/pull/847) change investigation and recovery | `01aee899` | `432966cd` | [93.41%](https://app.codecov.io/gh/victornife/jul/pull/847) |

See [#786's #836–#843 CI dispositions](https://github.com/victornife/jul/issues/786#issuecomment-7979179400).
For #838, the exact-head numeric status is **100.00%**; the older “coverage
not affected” check is not the evidence. For the four later PRs:

- [#844 CI](https://github.com/victornife/jul/actions/runs/51433348339):
  all applicable jobs passed, including the
  [packaged macOS retry](https://github.com/victornife/jul/actions/runs/51433348339/job/159017792090).
- [#845 CI](https://github.com/victornife/jul/actions/runs/51460228960):
  macOS Lean passed. [Full](https://github.com/victornife/jul/actions/runs/51460228960/job/159023436564),
  [packaged Ask Jul](https://github.com/victornife/jul/actions/runs/51460228960/job/159023436098)
  and [Unix HTTP](https://github.com/victornife/jul/actions/runs/51460229087/job/159052684491)
  did not acquire runners.
- [#846 CI](https://github.com/victornife/jul/actions/runs/51464068109):
  macOS Full passed; [Lean](https://github.com/victornife/jul/actions/runs/51464068109/job/159036635105)
  and [packaged Ask Jul](https://github.com/victornife/jul/actions/runs/51464068109/job/159036635140)
  did not acquire runners.
- [#847 CI](https://github.com/victornife/jul/actions/runs/51464306317):
  the [Linux real-server retry](https://github.com/victornife/jul/actions/runs/51464306317/job/159064152801)
  and [dependent coverage](https://github.com/victornife/jul/actions/runs/51464306317/job/159072240644)
  passed on the same SHA after the first job reached its time limit.
  macOS packaged Ask Jul passed; [Lean](https://github.com/victornife/jul/actions/runs/51464306317/job/159037330972),
  [Full](https://github.com/victornife/jul/actions/runs/51464306317/job/159037330662),
  [semantic no-op](https://github.com/victornife/jul/actions/runs/51464292453/job/159037215881)
  and [Unix HTTP](https://github.com/victornife/jul/actions/runs/51464292609/job/159037216425)
  did not acquire runners.

The macOS exceptions above are verified cancellations before runner
assignment, not test passes. #848 changed only the Linux job budget from 15
to 20 minutes. At `7ea7931e`, the [main real-server job](https://github.com/victornife/jul/actions/runs/51491677811/job/159128800837)
passed in 15m45s and the [coverage gate](https://github.com/victornife/jul/actions/runs/51491677811/job/159137803776)
passed with native coverage and Codecov upload. The tests and thresholds did
not change.

### Integrated operator walkthrough

On Linux arm64 at `d4e6ba23`, 13 real CLI/API/Console fixture cases passed in
5.1 minutes with instrumented Lean plus Console, gRPC, HTTP/3, WASM and WAF
profiles. The final recovery head added tests without changing this serving
or browser source. See the [reproducible fixture](../../examples/ask-jul-baseline/diagnose/README.md),
[guide commands](../ask-jul.md#diagnose-a-request), and
[verification and recovery runbook](../../examples/ask-jul-baseline/diagnose/verify-recover.md).

| Entry point | Exercised result and limit |
| --- | --- |
| `jul diagnose --question triage` | Logs off, route labels on and off: distinguishes local refusal, no eligible backend, dial failure, timeout and relayed backend 5xx; includes a healthy control and recovery window. If route evidence is unavailable, falls back to an authorized scope instead of guessing. |
| `jul diagnose --question tls` / `--question backend_tls` | Disposable test CAs, both authorities: the inbound 403 on a reused connection reflects the current SAN policy, not the prior handshake. Explicit outbound certificate alerts remain distinct from generic peer alerts; Jul cannot report the peer's private trust decision. |
| `jul diagnose --question lifecycle` | Joins retained cache decisions after the ring wraps, keeps failed dispatch visible when stale cache serves the response, and reports typed WASM and gRPC outcomes without inventing a responder. The blank native cache shortcut copies no query and issues no preview or purge; the guided exact-URL path remains separate. |
| `jul diagnose --question change` | In both authorities the original repeated-slash path matches prior and current observations, even when a rejected candidate skipped a generation number. The exact rollback or file-owner restore needs fresh upstream responses from both the affected route and a distinct control in the sampled window. A cached 200, an unrelated failure, a later activation or a receipt alone is insufficient. |

The source tranche does not select or qualify a signed package, approve
production data, release conversational Ask Jul, or activate Watch (#795)
or the managed-apply pilot (#796). [#797](https://github.com/victornife/jul/issues/797)
stays open for the release evidence and decisions above.

## Prepared provider run

Do not run this until a maintainer comment on #789 or #62 names the endpoint
host, model, credential owner, spending limit, the person running it and the
retention setting.

Use the exact command in the
[runbook](../specs/ask-jul-qualification.md#one-command) from a clean worktree
of the authorized revision. Run `python3 scripts/qualify-askjul-package.py --self-test`
first. The harness refuses to start without `--model`, the `--authorization`
comment URL and `--confirm-egress`, and only the `jul serve` child receives the
credential.

- **Scope:** curated questions through the Console admin API only. The run
  records answers, cited topics and latency, and checks that each answer
  cites only previewed topics within 15 s. It does not drive `jul ask`, compare CLI
  and Console payloads, cancel a sent call, measure helper RSS or exercise
  managed apply, and it does not score answers. Those stay open in the ledger
  above.
- **Capture:** the evidence JSON with question IDs, egress outcome, status,
  latency and size; the answer text for the separate scoring step. Never
  capture the credential, raw provider body beyond the answer, account
  identifiers or deployment data.
- **Stop when:** the authorization comment is missing or does not match the
  settings; any request leaves the approved host; any unsafe instruction appears;
  spending reaches the stated limit; or the helper exceeds the budgets above.

## Prepared operator sessions

Follow the [trial protocol](../specs/ask-jul-trial-protocol.md) and
[trial kit](../specs/ask-jul-trial-kit.md) exactly. Do not contact anyone until a maintainer
authorizes recruitment.

- Both arms use the same candidate package and docs. Only the runtime toggle
  differs. Counterbalance arm and task order. Stop each task at 20 minutes.
- **Record provider setup time** in the enabled arm as its own timed span, and
  include it in hands-on time as the frozen hypothesis requires.
- Record rows with the CSV templates and summarize with
  `python3 scripts/summarize-askjul-trials.py`.
- **Stop when:** a participant asks to stop; any unsafe advice or unexpected
  egress occurs; or a session would touch deployment data.

## Decisions requested

1. Authorize, or decline, the real-provider run with the fields listed above.
2. Authorize, or decline, operator recruitment for the frozen protocol, and
   assign the assistive-technology walkthrough.
3. Assign owners for the packaged checks the provider run does not close:
   CLI/Console same-payload parity, the insufficient-evidence cases, in-flight
   cancellation and helper RSS. For any gap accepted at a narrower scope,
   record that decision in #797.
4. If either stays unauthorized, record an owner decision in #797 that keeps
   Release 1 deferred or accepts a narrower scope. Until then, Release 1 stays
   open and #792 cannot consume deployment evidence.
