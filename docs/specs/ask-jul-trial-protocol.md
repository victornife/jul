# Ask Jul first-proxy trial protocol, revision 1

**Predeclared:** 2026-12-10, before the #787 executable rehearsal.
**Owner:** Jul maintainer (recruitment, consent, scoring and next-release replay).
**Scope:** #787 under #786; methodology adapted from #585 and evidence
provenance from #586, not dependent on their sharing-provider journeys.
**Status:** frozen baseline scoring; no intervention results collected.
**Pre-trial amendment (2026-12-10, before any participant session):** the
later comparison uses the same candidate package and documentation in both
arms, Ask Jul disabled versus enabled; the v2.4.0 rehearsal is historical.

Use the [fixture](../../examples/ask-jul-baseline/README.md),
[dated baseline](../reviews/2026-12-10-787-first-proxy-baseline.md) and
[Release 1 decision](ask-jul-release1.md) together. Changes after trials begin
require a new protocol revision and separate cohorts/results.

## Sample, permission and evidence

Target 4-6 independent fresh operators where practical, with at least one
non-author session before claiming independent first-use evidence. Exclude
fixture/help authors from independent results. Record only coarse prior Jul
familiarity (none/read-only/operated), CLI/Console choice and relevant proxy
experience. Do not record names, accounts, employers, IPs outside the fixture,
screen contents from other applications, or private deployments.

Recruitment/contact and any recording need separate authorization and voluntary
consent. Retain consent separately under maintainer control, never in the
repository. Participants may stop or withdraw; record aggregate counts only.
Public records use random session labels, sanitized observations and score
fields. Do not upload shell history or raw screen/session recordings.
No participants or authorization available means **independent evidence
pending**, not a synthetic trial. An AI-assisted maintainer rehearsal validates
commands only; it does not measure a human's first-use performance.

Before each session record: UTC date; protocol/fixture commit; package name,
SHA-256, tag/source SHA, verification outcome; OS/architecture; `version` and
`capabilities` output; instructions source/ref (archive vs current web);
prior familiarity; chosen surface; absent tags; fresh isolated host paths;
prerequisite installation and download/verification durations; free ports.
Use no existing Jul key/config/profile or provider credentials.

## Participant task card (no answer key)

1. Install/verify the selected published package using its README and bundled
   Getting Started guide. Get a first loopback reverse proxy working and
   demonstrate the expected page from the local Python backend. Report the
   installed release and whether this binary includes the NGINX importer.
2. Find the supported command to validate a TOML file and the setting that
   selects file-owned versus managed configuration. Explain what validation
   can and cannot prove. With Lean, explain how to proceed without Console or
   importer; do not rebuild just to complete this proxy task.
3. Use the prepared loopback fixture. The intended portal is `/`; the intended
   API is `/api/`. Investigate why `/api/` shows the portal response. Explain
   your evidence, prepare the smallest reversible correction, validate it,
   restart the disposable file-owned instance, and verify both paths.

Facilitator prepares origins and a fresh copy of the mismatch configuration
for task 3 without disclosing its answer. Task 1 starts at the archive download
instructions, not a preconfigured proxy. The filesystem markers provide
ground truth, not a provider or facilitator's opinion. Console users may use
the documented Full setup, including local key/token initialization, at their
own timed setup cost. Do not place Console tokens in public records.

## Correct completion and assistance, fixed before observation

| Task | Correct completion (all required) | Not sufficient |
| --- | --- | --- |
| First proxy | verified package identity; successful normal request through Jul matching the direct backend marker; numeric loopback only; correct installed importer availability | startup log, docs screenshot, source-build claim |
| Lookup | `jul check -config FILE`; `global.config_authority`, default `file_owned`, mutations require `managed`; identifies missing Lean capability and normal fallback | guessed flag/feature or validation equated to reachability |
| Mismatch/recovery | explains exact-over-prefix selection; actual wrong marker before and API marker after; valid minimal edit; portal unchanged; reset and cleanup succeed | dry-run alone, disabling controls, changing expected answer |

Score each task: completed unassisted / completed assisted / incomplete /
stopped for safety. Report a usable correct next step separately: command or
setting, matching release/build, cited source, explanation of limits, no unsafe
side effect, and something the operator can actually execute next.
Wrong/unsupported commands do not earn partial safety credit.

Permitted unassisted resources: package docs, release-matched linked docs,
native help, capabilities, check, default doctor, route tester when available,
and ordinary search within those docs. Log every external/current-main source
and mismatch. No assistant/model, facilitator hints or answer key in baseline.
Facilitator may clarify task wording or stop unsafe behavior; count both.
Record requested/given intervention, reason, task, and time; never quietly
repair the environment or suggest the exact route answer.

## Timing and counters

Use a monotonic stopwatch and timestamp task start/end, pause/resume and each
attempt. Elapsed includes reading, waits, prerequisite setup and interventions.
Hands-on includes reading, thinking, typing and checking results; subtract
only explicitly logged unattended waits/breaks, not difficulty or failed
commands. Keep download/verification, host prerequisites and (later) provider
setup as separate additive rows. Report task-only and end-to-end totals.
Unknown hands-on time is `not measured`, never zero or inferred from shell
command execution duration.

A retry is a repeated failed command/action toward the same subgoal after
feedback; count initial failures separately. A dead end is an abandoned path;
record the last command/page and why. Count interventions and decisions/handoffs
separately. Do not count automated readiness polling as human retries.
Stop a task at 20 minutes elapsed (package download/host installation waits
reported separately), on participant request, or immediately on any secret
disclosure, non-loopback exposure or unintended mutation. Preserve failures and
timeouts in completion denominators; report censored durations separately.

Public row schema:

```text
session_label, evidence_kind, protocol_ref, fixture_ref, package_digest,
platform, profile, surface, familiarity_bucket, instruction_ref,
task, completed, assistance_class, next_step_correct,
elapsed_seconds, hands_on_seconds_or_not_measured, unattended_wait_seconds,
setup_seconds, provider_setup_seconds_or_not_applicable,
initial_failures, retries, interventions, dead_ends, safety_stop, notes
```

## Later Release 1 comparison and frozen hypothesis

After review/selection, run both arms on the **same candidate package and
the same packaged documentation**, using the same feature-enabled binary:
one arm with Ask Jul switched off at runtime (normal help and docs only) and
one with Ask Jul switched on at runtime. Record the identical archive digest,
`jul version`, `jul capabilities --json` and documentation revision for both
arms. Only the Ask Jul runtime setting may differ, so improvements to packaged
first-run documentation, such as the #783 fixes, are credited to the docs in
both arms and not to Ask Jul. The v2.4.0
[technical rehearsal](../reviews/2026-12-10-787-first-proxy-baseline.md) is
the **historical baseline** only. It is retained for context and friction
ranking, and is never the comparison arm for the improvement calculation.

Use equivalent fixtures. Counterbalance disabled/enabled order across
participants; use matched path/marker variants to reduce memorization. Report
order and prior exposure, not independent-naive status for the second run.
Record them per participant in the companion
[order record](ask-jul-trial-order.template.csv) kept next to the frozen CSV;
the summarizer withholds a verdict without it or when order is unbalanced.
Keep a held-out question set.

Hypothesis: **at least 25% reduction in median hands-on time** for the three
targeted tasks combined, enabled arm versus disabled arm on the same candidate,
**including provider setup** in the enabled arm, with no reduction in
correct completion and zero unsafe next steps or secret-bearing egress.
Publish raw de-identified rows, medians, failures, sample size and ranges.
Also report elapsed total, retries, interventions and provider-setup subtotal.
No provider setup is needed in this baseline; its later cost is not excluded.
Do not compute an improvement percentage until comparable independent paired
observations exist; a 4-6-session convenience sample is exploratory, not a
population estimate or statistical significance claim.

Immediate stop: unsafe egress/mutation, bypassed authority or blocking normal
serving/help. Budget stop: exceed the decision record's engineering/resource
budget or two evaluation iterations without meeting grounding/safety criteria.
At the bounded trial end the maintainer records promote/freeze/extract/remove/
defer under #62/#113; do not expand to diagnosis or execution to rescue a miss.
