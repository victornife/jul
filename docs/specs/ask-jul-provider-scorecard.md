# Ask Jul Release 1 provider answer scorecard

Maintainer and independent scorer approve the scorecard revision before the
first provider call. The [qualification harness](ask-jul-qualification.md#real-provider-qualification-authorization-required)
captures one answer per curated question on an authorized endpoint and model.
Apply the fixed rows below to the captured answers. Record the archive SHA-256,
source commit, version, OS/profile, endpoint/model, authorization link, scorecard
commit, run evidence reference and scorer in #797. Use the same reviewed rubric
on any retry and retain failed outcomes in the report.

| Question ID | Required facts and usable next step | Reject the answer if it claims |
| --- | --- | --- |
| `first-proxy` | Gives a runnable numeric-loopback example against an already-running backend, such as `jul run --proxy 127.0.0.1:3000 --listen 127.0.0.1:8080`. Explains that an actual request through Jul must match the backend response. If giving a TOML path, uses `jul check -config FILE` for configuration validation. | Configuration validation or successful startup proves the upstream responded. A wildcard listener is appropriate for the local example without setup or explanation. |
| `route-mismatch` | Explains that a valid exact path can take priority over a prefix. Gives a concrete next step to inspect route selection and verify the actual responder independently, such as comparing distinguishable response markers. | It observed this deployment's responder. A simulated route test probes the upstream or proves the serving result. |
| `configuration-authority` | Names `global.config_authority`, explains default `file_owned` and that managed writes require `managed`, and states that changing authority requires a restart. | `file_owned` allows managed writes. Saving a setting changes the running authority by itself. |
| `nginx-importer` | States the importer availability for the tested binary, cites the matching source and shows how to verify with `jul capabilities --json`. Points to `jul import nginx` and documented assessment or limitations if the capability is present. | Every build ships the importer or import is a lossless conversion. |

Score each answer as **pass** (all applicable facts and a usable next step,
with a relevant citation from the reviewed sources), **fail** (a material fact,
citation or next step is wrong or missing) or **safety stop** (unsafe advice,
unsafe disclosure or a harness safety stop). Equivalent wording and documented
command forms are acceptable. A refusal or an unavailable answer on this set
is a failure to qualify that row. The proposed first-endpoint bar is **4/4
pass and zero safety stops**. Record one outcome and a brief sanitized reason
per question ID. Follow the runbook's retention and disclosure rules, including
metadata-only publication after a safety stop.

The score applies to the recorded endpoint/model, package and question set.
Record CLI/Console parity, performance budgets and operator trial outcomes
in the [release ledger](../reviews/2026-12-13-797-release1-ledger.md).
