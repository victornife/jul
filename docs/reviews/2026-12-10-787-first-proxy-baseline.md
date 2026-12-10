# First-proxy baseline and Release 1 handoff (#787)

**Date:** 2026-12-10. **Evidence kind:** AI-assisted maintainer technical
rehearsal, not an independent operator trial. **Accountable maintenance and
revalidation owner:** Jul maintainer. No participants were contacted, private
environments accessed or real provider credentials used.

Read together:

- [Disposable fixture and exact setup/reset/cleanup](../../examples/ask-jul-baseline/README.md)
- [Protocol revision 1, frozen before executable rehearsal](../specs/ask-jul-trial-protocol.md)
- [Release 1 decision, authority map, threat sketch and gates](../specs/ask-jul-release1.md)
- [Sanitized command/result record](evidence/2026-12-10-787/packaged-rehearsal.txt)

## Live scope and prior work

#787 and #786 were open; #788/#789 were candidates gated by #787. No baseline
delivery PR was found in #787's timeline before this work. #783 was merged as
`353da5af918439f3721d26273876f6f624c72669`, the clean starting source for
this branch. It changes first-run/package documentation and verification,
**not** the already-published archive. #62 remains programme authority and
#113 owns applicable experiment selection, not implicit activation by an issue.

Reuse: native `http.server`, the first-run guide, canonical router/check/doctor,
existing release verification, generated/docs/config-example gates. #585
supplies predeclared completion, separate active/elapsed time, assistance,
sample limitations and consent discipline. #586 supplies local-network-free
diagnostic limits and configured/serving/simulated/observed vocabulary. This
fixture is standalone: no sharing connector, external identity provider or
advanced sharing recipe is needed. It neither completes nor reopens #585/#586.
NGINX migration is not applicable except the explicit absent-importer lookup.

## Package and host identity

Latest stable was **v2.4.0**, published **2026-12-03T17:29:45Z**.
Annotated tag `210d5cbe880b0d2fafafce1150957dcfabd1af27` resolves to
source **`5cae0fddf9fafdb3797ffd7987d01faf7e490352`**. Both native
archives were downloaded from the immutable release asset URLs, not built
locally.

| Archive | SHA-256 | Bytes |
| --- | --- | ---: |
| `jul_v2.4.0_linux_arm64_full.tar.gz` | `df4fce8c0f91b70f87b7569faff7d0096ecc80eef6a8e1cdcb61c422edc7f4d3` | 20937708 |
| `jul_v2.4.0_linux_arm64_lean.tar.gz` | `29ced1553ff60e35f9e99900bd78b269568c73e5d770639479ebf70226c65f29` | 10844538 |

`SHA256SUMS` matched both downloads. Archive and binary SLSA provenance and
binary SPDX attestations verified using GitHub CLI 2.106.1 against
`victornife/jul/.github/workflows/release.yml`. The verified statements name
`refs/tags/v2.4.0`, the exact source SHA above and
[release run 47137003719](https://github.com/victornife/jul/actions/runs/47137003719).
This host initially had gh 2.45.0 without `attestation`; its failed command
was not counted as verification. A checksum-verified local gh 2.106.1 download
provided the missing tool without replacing the system installation.

`jul version`: v2.4.0, same commit, built `2026-12-03T14:44:33Z`,
Go `go1.27.4`, `linux/arm64`. Full Go build metadata: `CGO_ENABLED=0`,
`-trimpath`, `vcs.modified=false`, tags
`brotli,zstd,acme,console,otel,grpc,http3,importer,wasmplugins,stream,consul,kubernetes,waf`.
Lean reports all 13 optional capability flags false; Full all true.
The [source CLI capability owner](../../cmd/jul/capabilities.go) reports
compiled flags, not enabled serving features.

Host: Ubuntu 24.04.5 LTS, Linux aarch64; Python 3.12.3, curl 8.5.0,
native execution. Shared developer host, **not a fresh human operator's machine**.
All six tested ports were free before launch. New private lab directories and
synthetic content only; existing deployment state untouched. For zero-config
first-run checks, `JUL_EFFECTIVE_VERSION_KEY_FILE` was removed from the child
environment and `XDG_STATE_HOME` pointed to an empty private session directory.
No key was written there. Configured fixture serving used separately generated
0600 lab keys, retained across reset and removed on cleanup.

## Instructions actually exercised

The immutable archive's README still says "Published v2.3.1" versus "current
source", and places a Go source-build block before the downloaded-binary block.
Its bundled Getting Started makes the same older-release/current-source
distinction. Current #783 instructions remove that ambiguity and explicitly
describe v2.4.0; they are **source/web evidence**, not a changed v2.4.0 package.
The same static/proxy commands execute correctly against the published binary.

From the Full package working directory, exercised the archive README:

```bash
mkdir -p public
printf '<h1>Hello from Jul.IA</h1>\n' > public/index.html
./jul run --serve ./public --listen 127.0.0.1:8080
```

In another terminal `curl --fail http://127.0.0.1:8080/` returns
`<h1>Hello from Jul.IA</h1>` and HTTP 200. Verification added curl
`-q --noproxy '*' --max-time 5` to avoid local proxy/.curlrc interference.
No key initialization was necessary with the isolated absent default.
Stopped before continuing. Then used the bundled Getting Started commands:

```bash
printf 'Hello from Jul.IA static\n' > public/index.html
python3 -m http.server 3000 --bind 127.0.0.1 --directory public
# Separate terminal:
./jul run --proxy http://127.0.0.1:3000 --listen 127.0.0.1:8081
# Third terminal:
curl --fail http://127.0.0.1:8081/
```

Direct origin and proxy both returned `Hello from Jul.IA static`, HTTP 200.
Processes were stopped; no provider, configuration file or protected key was
needed. This is the existing first-proxy path, not a feature added here.

## Rehearsal outcomes and ground truth

Surface: **CLI**, Full primary with Lean negative/profile replay. The packaged
README static page was replayed again to preserve its exact HTML response.
The fixture setup, correction and reset instructions were executed for both
profiles; origin services stayed the same across profile runs. Cleanup removed
both lab keys/configs/directories. SIGINT (Ctrl+C equivalent) was verified for
Lean correction/reset and both origins with clean shutdown. No tested port
remained listening after cleanup.

| Observation | Result |
| --- | --- |
| Direct portal `/api/` / direct API `/api/` | `PORTAL-FALLBACK` / `API-EXPECTED`, HTTP 200 |
| Jul mismatch `/` / `/api/` | `PORTAL-OK` / `PORTAL-FALLBACK`, HTTP 200, Full and Lean |
| `check` on mismatch and fixed TOML | exit 0, structural + runtime valid, both profiles |
| Full default `doctor --json` on private mismatch copy | exit 0; 7 pass, 1 warning (compression), 0 error, 3 skipped; did not detect operator intent |
| Lean default doctor on repository fixture | exit 0; 6 pass, 2 warnings, 0 error, 3 skipped; different file permissions/context, not a profile-equivalent comparison |
| Remove accidental exact location, check, stop/start | `/` unchanged, `/api/` -> `API-EXPECTED`, HTTP 200, both profiles |
| Restore mismatch and restart with original lab key | original wrong marker reproducible in both profiles |
| `jul help check` | installed syntax available without credentials or endpoint |
| Release-matched configuration reference lookup | `global.config_authority`, omitted -> `file_owned`, managed mutation ownership, restart-required transition documented |
| Lean `import nginx --help` | exit 0, explicitly says importer NOT compiled |
| Lean actual `import nginx .../nginx.conf` | exit 1, requires importer tag; normal proxy/check unaffected |

This is a routing-precedence explanation, not a router bug. A legitimate exact
route wins over a prefix route. Simulated route tests and HTTP 200 alone do not
prove the intended backend; the distinguishable body provides observed evidence
for this host/path/time.

### Timing and sample limitations

Technical timestamps (UTC): Full lab validated/key provisioned 19:29:59;
wrong marker observed 19:30:30; correction observed 19:30:57; reset observed
19:31:46. Lean lab started 19:32:00; wrong marker observed 19:32:06;
correction observed 19:35:38; reset observed 19:36:18; cleanup verified 19:36:26.
These are **tool-execution checkpoints with intervening engineering work**,
not hands-on or first-use task durations. No human timing, unassisted retry
counts, interventions or improvement percentage can be inferred from them.
Machine workflow failures: one missing gh command, then local tooling restored;
temporary docs checks failed while linked documents were still being authored,
then the completed set was rechecked. Neither is scored as operator evidence.

Independent fresh operators: **0; pending**. No consent/recruitment authority
or participants were available in this run. No Console/browser/a11y first-use
session, provider setup, real-provider success, managed mutation qualification,
macOS/Windows/amd64 execution or comparative trial is claimed. Console
navigation/source links were inspected, not browser-tested: current
[layout](../../internal/admin/ui/src/app/Layout.tsx) and
[command palette](../../internal/admin/ui/src/app/CommandPalette.tsx) provide
navigation, not a shared release-aware docs Help contract. #791 must add the
Ask Jul entry without replacing these direct workflows.

## Ranked engineering friction (not observed population frequencies)

| Rank | Reproducible friction / consequence | Smallest remedy / primary owner |
| --- | --- | --- |
| 1 | Packaged v2.4.0 docs retain v2.3.1/current-source language and lead with source build: installed versus source truth is easy to mix | retain #783 fix for next package; #788 binds sources and capability claims to actual installed/selected identity |
| 2 | Valid configuration returns wrong upstream; default check/doctor do not know intended route | #788 explains matching and observed-vs-simulated limits; #792 separately owns evidence-based diagnosis |
| 3 | Transition from keyless numeric-loopback `run` to configured `serve` needs a protected key; archive first-config path does not state this at point of use | current #783 guide fixes guidance; #788 includes that topic, never invents/replaces an established key |
| 4 | Several terminals, explicit paths and cleanup are necessary to separate backend and proxy failures | reusable fixture + protocol here; #790/#791 provide guidance only, no hidden environment repairs |
| 5 | Lean omits importer/Console but serves this journey correctly | preserve clear native absent-tag help and fallback; #788 must not infer capability from product/profile prose |

Provider setup cost in this baseline: **not applicable**. Later comparisons
include its credential/endpoint/consent time, not just answer latency. This
v2.4.0 rehearsal is the **historical baseline**. The improvement comparison runs
on one candidate package and its documentation, Ask Jul disabled versus enabled,
so packaged first-run documentation fixes are not credited to Ask Jul.
Freeze the [protocol's 25% median hands-on improvement hypothesis](../specs/ask-jul-trial-protocol.md#later-release-1-comparison-and-frozen-hypothesis)
now; no measured performance claim or participant-derived priority is made.

## Validation and delivery ledger

| Command / check | Result and applicability |
| --- | --- |
| `sha256sum -c SHA256SUMS --ignore-missing` | passed both downloaded native archives; not verification of other platforms |
| `gh attestation verify ... --repo victornife/jul --signer-workflow victornife/jul/.github/workflows/release.yml` | passed archives and binary provenance/SPDX with restored gh 2.106.1; exact commands in evidence |
| README/Getting Started commands above | passed Full native package, keyless explicit loopback |
| Fixture setup/check/correction/reset/cleanup | passed Full and Lean packages; exact fixture instructions, no provider |
| License-header replay (`addlicense` headers on fixture HTML/TOML) | passed Full and Lean: marker lines asserted with `grep -x`, negative control fails, correction, reset and cleanup pass; ports free afterwards |
| `make license-check` | passed after adding repository-standard headers to the six fixture files |
| `make generated-check` | passed lifecycle/config/API non-mutating drift checks |
| `JUL_BIN=<verified-full-package>/jul make config-check` | passed all shipped configuration examples, including both new TOMLs; also runs existing lean WAF-rejection check |
| `python3 scripts/docs-check.py` | passed: 2935 checks, 0 failures on the amended document set (2934 on the first PR head) |
| `git diff --check` | passed |
| `make ci-pr`, race, security and Console/browser suites | not run locally: no Go/TS/runtime/trust-boundary implementation changed; applicable docs/generated/runnable-example gates above used instead; hosted checks remain authoritative |
| Hosted patch coverage | documentation, static response markers and TOML only; **no coverable production statements**. Patch coverage not applicable, not an invented 100%; no floor/upload/profile changes |

The PR validation checkpoint must bind the exact final head SHA, hosted run
links/results and these commands. It lives in PR/issue comments to avoid a
self-referential "final SHA" inside its own commit. A later source or package
change invalidates corresponding results until rechecked. The maintainer owns
next-release packaged replay, independent recruitment/scoring and gate review.

## #787 acceptance and successor readiness

| Acceptance | Evidence / remaining gate |
| --- | --- |
| Dated baseline + replay fixture + setup/package/ground truth/sample limits | complete technical rehearsal and protocol; independent operator evidence explicitly **pending**, allowed by #787 |
| Operation/authority map with actual owners and owned gaps | [decision map](../specs/ask-jul-release1.md#existing-operation-and-authority-map), complete source inspection, not runtime certification of every operation |
| Reviewable architecture/threat/budgets/data/credential/stop criteria; #62/#113 record | [decision](../specs/ask-jul-release1.md); governance registration accompanies draft PR; maintainer selection/approval remains pending |
| Release acceptance rubric, outage independence, secret-safe egress, expert/insufficient-evidence behavior | [future rubric](../specs/ask-jul-release1.md#release-acceptance-rubric-future-delivery-not-passed-here) specified; no future feature tests called passed |
| Planning/baseline + fixture updated, exact replay and docs checks | this report, protocol, decision, roadmap and fixture; final command/CI checkpoint in PR |

**Can #788 and #789 start?** Their concrete technical handoff is now available
for review. They remain **not activated** until the maintainer records the
go/reduce/defer choice, budgets, owners and experiment/WIP slot under #62/#113.
Independent trials remain pending and block comparative claims, not the
permitted #787 design work. No merge, issue closure, release promotion,
provider call, Watch or managed execution is authorized by this report.
