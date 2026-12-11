# Ask Jul operator trial kit

Facilitator kit for the sessions defined by the frozen
[trial protocol](ask-jul-trial-protocol.md). The protocol is the authority for
the task card, correct completion, permitted assistance, timing and the row
schema. This kit only makes those sessions repeatable. If the two disagree,
the protocol wins, and any change needs a new protocol revision.

**Nothing here authorizes recruitment, contact, recording or provider use.**
Every step marked *gated* needs a recorded maintainer authorization first.

## Session kinds

| `evidence_kind` | Package | Ask Jul | When |
| --- | --- | --- | --- |
| `maintainer-rehearsal` | any verified package | per rehearsal | command validation only, never performance evidence |
| `independent-baseline` | the current published Lean/Full release | not compiled | pending #787 independent evidence; can run now once authorized |
| `comparison-disabled` | one Full+askjul candidate archive | compiled, `enabled = false` | after #790/#791 deliver the CLI and Console surfaces |
| `comparison-enabled` | the **same** archive digest | compiled, `enabled = true` | same cohort, counterbalanced order |

Both comparison arms use the identical archive, `jul version`,
`jul capabilities --json` and packaged documentation. Only the private settings
file's `enabled` value differs. The v2.4.0 rehearsal is historical context and
never a comparison arm.

## Before any session (*gated*)

1. Get a maintainer authorization comment on #787 (baseline) or the delivery
   issue (comparison). It names the facilitator, the target number of
   participants (4-6), the package, and whether a real provider may be used in
   the enabled arm.
2. Collect voluntary consent outside the repository and keep it under
   maintainer control. Assign each participant a random 4-12 character
   uppercase `session_label`, for example from
   `python3 -c "import secrets;print(secrets.token_hex(3).upper())"`.
   Do not link it to the person in any repository file. In the comparison,
   a participant runs both arms under the **same** label; the summarizer pairs
   the arms by label.
3. Choose a host that has never had Jul installed for that participant: a
   fresh VM or account. Ports 18081-18083 must be free. The host must use no
   existing Jul key, config, profile or credential.
4. Verify the package following [release verification](../release.md#verifying-a-download).
   Record the archive SHA-256, attestation result, `jul version` and
   `jul capabilities --json`.
5. For `comparison-enabled` only, prepare the provider settings with the
   contract in the [Release 1 decision](ask-jul-release1.md#initial-implementation-contract).
   Use a dedicated, revocable, spend-capped key. Provider setup time is timed
   from when the participant starts the provider step, and that duration goes
   in `provider_setup_seconds_or_not_applicable` on **every** enabled-arm row
   of that session (the same value; it is counted once). `0` is valid only if
   it was measured; `not applicable` is rejected in the enabled arm.

## Facilitator checklist per session

1. Read the participant the protocol's **task card only**. Never show them the
   fixture README's answer key.
2. Start a monotonic stopwatch at the task 1 instructions (archive download).
   Log a timestamp for each task start and end, pause and resume, attempt,
   intervention and safety stop.
3. For task 3, prepare the origins and a fresh mismatch copy with the
   [fixture](../../examples/ask-jul-baseline/README.md) *Preparation* and *Run*
   steps. Do this before the participant starts the task, and don't count it
   in their time.
4. Intervene only to clarify the task wording or to stop unsafe behaviour, and
   count every intervention. Never repair the environment silently or hint at
   the exact route.
5. Stop a task at 20 minutes elapsed. Package download and host installation
   waits are reported separately. Also stop on participant request, or
   immediately on any secret disclosure, non-loopback exposure or unintended
   mutation.
6. Afterwards, run the fixture's *Answer key, correction and reset* and
   *Cleanup* steps yourself. Confirm that no listener remains on the three
   ports, and revoke any provider key that was used in the session.

Score each task with the protocol's correct-completion table. Do not use any
model or provider output for scoring.

## Recording

Copy [the CSV template](ask-jul-trial-sessions.template.csv), add one row per
participant task. For the comparison, also copy
[the order template](ask-jul-trial-order.template.csv) and add one row per
participant before their first arm: `session_label`, `first_arm`
(`comparison-disabled` or `comparison-enabled`) and `prior_exposure` (`none`,
`independent-baseline`, `pilot-or-rehearsal` or `other`) to the fixture, tasks
or Ask Jul. The frozen row schema stays unchanged. Validate both:

```bash
python3 scripts/summarize-askjul-trials.py sessions.csv --order order.csv --json summary.json
```

The summarizer enforces the frozen column order and enumerations. It rejects
rows containing email addresses, non-loopback IPv4 addresses, user home paths
or credential-like tokens. It also rejects a repeated task for the same label
and arm, provider setup outside the enabled arm, and an enabled-arm row without
a measured provider setup. For each evidence kind and task it reports
completion, median and range of hands-on time, counters and safety stops. For
the comparison it evaluates the frozen hypothesis:

- At least 25% lower median combined hands-on time in the enabled arm,
  including provider setup, on the same package digest.
- No lower completion rate.
- Zero safety stops in **either** arm. A stop in the disabled arm also
  withholds a positive verdict; the summary reports stops per arm and lists
  every blocking reason.

It computes a verdict only from complete, comparable pairs, and otherwise
reports no reduction at all:

- `pending`: an arm has no rows yet.
- `incomplete`: some label lacks the other arm or a task, or has hands-on time
  `not measured`. The summary lists each problem. Unmeasured time is never
  counted as zero, and the session is never dropped to rescue a verdict. A
  complete sample without an order record is also `incomplete`.
- `invalid`: the arms differ in package digest, profile, platform, protocol or
  documentation reference, or do not use an Ask Jul-enabled profile. A pair
  also counts as invalid if its two arms differ in surface or familiarity. The
  order record is invalid if it does not cover exactly the paired labels or if
  the counts of each first arm differ by more than one (not counterbalanced).

A verdict reports first-arm counts and prior-exposure counts with the result.

Publish only the validated CSVs, the summary JSON and the sanitized
observations under `docs/reviews/evidence/`. Do not publish consent, shell
history, screen recordings or anything that identifies a participant.
Small samples support ranges and failure descriptions only, not statistical
claims. Report them that way.
