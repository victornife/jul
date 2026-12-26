# Ask Jul packaged and real-provider qualification (#788/#789)

- **Status:** qualification procedure for the shared foundation (#801).
  It is not a release promotion, support claim or provider certification.
- **Design authority:** [Release 1 decision](ask-jul-release1.md); trials use
  the [trial protocol](ask-jul-trial-protocol.md) and the
  [operator trial kit](ask-jul-trial-kit.md).
- **Harness:** [`scripts/qualify-askjul-package.py`](../../scripts/qualify-askjul-package.py).

Qualification has three evidence kinds. Record them separately and never let
one stand in for another:

| Evidence kind | Who runs it | Provider contacted | Proves |
| --- | --- | --- | --- |
| Packaged offline | CI on Linux, Windows and macOS; any maintainer | never | release-shaped archives of all four profiles behave as the contract says |
| Real provider | a maintainer, only after written authorization | yes, one endpoint/model | one endpoint and model answer the curated questions inside the budgets |
| Independent operator | consented fresh operators, per the trial kit | only in the enabled arm, with the participant's own disclosed consent | first-use performance of the packaged build |

## Packaged offline qualification

```bash
python3 scripts/qualify-askjul-package.py --out /tmp/askjul-qualification \
  --evidence askjul-qualification.json
```

Requirements: Go from `go.mod`, Python 3.12+, Git, and a checkout whose
`HEAD` is the revision under test. On Windows the harness provisions a protected
effective-version key directory with `deploy/windows/new-secure-data-dir.ps1`
and removes it on exit. The output directory must not exist. It is removed
after the run unless `--keep` is given. The run uses only loopback listeners
on ephemeral ports and takes about 20 seconds after the builds finish. Every
harness request to those listeners uses a proxy-disabled client, so host
`http_proxy`/`HTTPS_PROXY` settings or a system proxy cannot intercept them.

The harness builds `jul_<version>_<os>_<arch>_<profile>` archives for `lean`,
`full`, `lean-askjul` and `full-askjul` on the native platform. It uses the
compiler flags, staged files, archive format and staged-README check from
`release.yml`. It extracts each archive into a fresh directory and runs only
the extracted binary. It asserts:

| Check | Profiles | Contract |
| --- | --- | --- |
| `version-identity`, `capability-flag` | all | stamped version and source commit; `features.ask_jul` true only with `askjul` |
| `only-ask-jul-differs` | opt-in | no other compiled capability changes |
| `size-budget` | opt-in | stripped binary delta <= 2 MiB against the matching profile |
| `ordinary-help-unchanged` | opt-in | `jul help` is byte-identical to the ordinary profile |
| `helper-entry-point` | all | helper is absent from ordinary builds and rejects an empty frame without output in opt-in builds |
| `settings-unselected`, `runtime-disabled` | Full+askjul | no settings path or `enabled = false` gives `disabled`, no preview, `not_sent` |
| `explicit-ask-use` | Full+askjul | Bodyless denied probes: anonymous 401; viewer, legacy shared token and wildcard admin 403. A valid JSON request with explicit `ask:use` returns 200. |
| `preview-discloses-destination` | Full+askjul | the preview shows the destination, model, credential owner and request bytes before any send |
| `package-provenance` | Full+askjul | citations keep `verified_release = false` without package attestation |
| `consent-required`, `settings-change-invalidates`, `credential-unavailable` | Full+askjul | no send without consent, after a settings edit or without a credential |
| `packaged-helper-refuses-private-destination` | Full+askjul | the packaged helper launches and refuses a loopback provider before connecting |
| `insufficient-evidence` | Full+askjul | an uncurated question gets `insufficient_evidence` and the `jul help` next step |
| `settings-privacy` | Full+askjul, Unix | group/other-readable settings are refused |
| `no-secret-or-path-disclosure` | Full+askjul | credential, credential reference and settings path are absent from all responses and the server log |
| `first-proxy-local-answer`, `follow-up-uses-generated-context`, `clausal-that-is-self-contained` | Full+askjul | the first-proxy question cites `first-proxy` and `cli-check`; its unedited `carry_forward` resolves "How do I validate that?" without `pasted_text_too_long`; "How do I check that the configuration is valid?" reaches `cli-check` |
| `unrelated-question-not-qualified` | Full+askjul | "What is the capital of France?" is `insufficient_evidence` in a fresh session and after a turn |
| `build-question` | Full+askjul | the importer question cites `nginx-importer` and the generated `build-capabilities` source |
| `outbound-allowlist`, `self-contained-topic-switch-omits-context` | Full+askjul | a genuine follow-up preview carries the turn verbatim; a self-contained upstream-retries preview after that turn carries no earlier conversation or topic IDs; both payloads contain only `question`, `conversation`, `build` and `sources` |
| `edited-context-new-preview`, `decline-retires-token` | Full+askjul | an edited carried turn yields a new token whose payload shows the edit; a declined token cannot be confirmed afterwards |
| `cli-example-provider-settings`, `cli-example-disabled` | Lean+askjul | the committed [`examples/ask-jul`](../../examples/ask-jul/README.md) settings pass the real `jul ask --settings` parser; without a terminal nothing is sent |
| `cli-build-question` | Lean+askjul | `jul ask` reports `unsupported (required_capability_not_compiled)` for the importer and cites the binary's generated capabilities |
| `cli-follow-up-uses-generated-context` | Lean+askjul, Unix | in an interactive `jul ask` session on a pseudo-terminal, the first-proxy answer is followed by "How do I validate that?", answered from the unedited carried turn with a `cli-check` citation |
| `cli-cancel-keeps-conversation`, `cli-decline-and-exit` | Lean+askjul, Unix | Ctrl+C at the consent prompt cancels only that turn, reports `not_sent` and returns to `ask>`; declining sends nothing; Ctrl+C at `ask>` ends the session with exit 130 |
| `cli-confirmation-ignores-type-ahead` | Lean+askjul, Unix | A `y` entered with the question, before the review is shown, is ignored and reported; a `yes` delivered after the review appears is not that review's code, so it declines and says so |
| `cli-confirmation-code-sends` | Lean+askjul, Unix | Each review shows its own code, distinct from the previous review's; typing it confirms the request, which the qualification endpoint refuses (`destination_refused`), so nothing leaves the host |
| `console-route` | Lean, Full, Lean+askjul | Authenticated, bodyless POSTs to `/api/ask-jul/prepare` and `/confirm` return 404 in each, including Lean+askjul with an explicit `ask:use` principal |
| `proxy-independent` | all | the first proxy keeps serving through every Ask Jul outcome |

CI runs this in the `askjul` matrix of [`ci.yml`](../../.github/workflows/ci.yml)
on `ubuntu-latest`, `windows-latest` and `macos-latest`, after the tagged unit
tests. The JSON evidence is uploaded as `askjul-qualification-<OS>`.

**What this does not prove:** a real provider's behaviour, answer quality,
helper memory/latency under a real TLS exchange, attested release identity
(`verified_release`), Console UI rendering, or first-use operator
performance. Because the packaged helper refuses loopback and private
destinations, no packaged run can complete a provider turn offline: the
fake-provider answer, cancellation while a provider call is in flight, and
Console Cancel are covered only by the tagged Go tests and the mocked Console
Playwright suite. The authorized real-provider run (#797) adds captured answers,
citation checks and latency through the Console admin API only; scoring the
answers is a separate step. It does not cancel a sent
call, drive `jul ask` or compare CLI and Console payloads, so those stay open
as separate packaged checks in the #797 ledger. Windows has
no pseudo-terminal in this harness, so the interactive CLI checks run on
Linux and macOS only. The normal release matrix still ships only
Lean and Full; no opt-in archive is published until #62 selects it.

**Release 1 source-versus-package disposition (open, not waived):** tagged Go
tests with an injected fake helper and mocked-API Console tests prove source
behavior, not behavior of a packaged binary against a provider. The offline
package run separately proves archive/profile behavior without contacting a
provider. Neither evidence kind substitutes for the other. The provider-path
gap remains open in #797; do not claim packaged provider qualification or
promote the feature until the exact package has the authorized provider
qualification and the remaining Console/operator evidence is recorded, or
the owners document a scope decision that accepts the narrower evidence.
Package-only tests now cover the self-contained topic switch and its exact
preview payload, but they do not simulate provider answers or in-flight
cancellation. Console Back navigation and withdrawal outcomes are covered by
browser/source tests, not by the packaged offline harness. These are still
explicit open evidence items; nothing in this disposition authorizes provider
access or credential use.

## Qualifying an existing release candidate

Run the harness from a clean checkout at the candidate's source commit. Verify
the archive, binary and provenance using the [release verification procedure](../release.md#verifying-a-download)
and record the verified archive SHA-256, source commit, version, signer workflow,
platform and profile in #797. Use the native `full-askjul` archive for the
CLI and Console checks on the same binary. For example:

```bash
python3 scripts/qualify-askjul-package.py \
  --out /tmp/askjul-candidate --evidence /tmp/askjul-candidate.json \
  --version "$CANDIDATE_VERSION" --candidate-archive "$CANDIDATE_ARCHIVE" \
  --candidate-sha256 "$VERIFIED_CANDIDATE_SHA256"
```

Pass the same three candidate flags to the real-provider command below after
authorization. The harness checks the supplied digest, embedded source identity,
version, native platform and capabilities before starting Jul. It labels the
evidence `existing-digest-pinned` and leaves signature verification in the
release procedure. The existing-archive run covers one Full+Ask Jul profile.
Run the usual four-profile matrix to compare profile availability, binary sizes
and ordinary help. Use the [provider answer scorecard](ask-jul-provider-scorecard.md)
for the separate answer-quality review.

### Manual Console accessibility walkthrough

Record the candidate digest, browser and OS versions, assistive technology and
operator in the qualification evidence. With keyboard and screen reader, start
in Help, then repeat from Routes. Check that the Ask Jul entry and question box
have meaningful names, focus enters the panel predictably, and submitting the
first question announces its result or fallback. Review and decline a prepared
request, confirm that focus and status make the outcome clear, then navigate to
a cited document and return. Cover a follow-up, a new topic, a disabled provider,
and the in-flight Cancel control if authorized provider access is available.
Capture expected versus observed focus and announcements, workarounds and any
blocking step. Keep a separate record of keyboard-only and automated checks.

## Real-provider qualification (authorization required)

**Do not run this without a recorded maintainer authorization.** It sends the
curated question text and the curated documentation excerpts shown in each
preview to the configured endpoint and spends the credential owner's quota.
It never sends deployment configuration, logs, support bundles, tokens or the
settings path.

### Preconditions (record each before the run)

1. A maintainer comment on #789 or #62 authorizes the run. It must name the
   endpoint host, model, credential owner, spending limit, and the person
   running it. Its URL is the `--authorization` value.
2. The provider account's data retention and training settings have been read
   and recorded in that comment. The spec requires this before any support claim.
3. The credential is a dedicated, revocable key with a spending cap, limited to
   this qualification. It is visible ASCII only, 1 to 8,192 bytes. Pass it in an
   unexported shell variable to this one command only. Never write it to a file in
   the repository or paste it into an issue.
4. The host can reach the public endpoint on port 443 directly. Proxies are not
   used, and loopback/private addresses are refused by design.
5. The source revision is the exact head under qualification, and the tree is
   clean.

### One command

```bash
read -rs ASKJUL_QUAL_PROVIDER_CREDENTIAL   # paste the dedicated key; not exported, never echoed
ASKJUL_QUAL_PROVIDER_CREDENTIAL="$ASKJUL_QUAL_PROVIDER_CREDENTIAL" \
python3 scripts/qualify-askjul-package.py --real-provider \
  --out /tmp/askjul-real-provider --evidence askjul-real-provider.json \
  --endpoint https://api.openai.com/v1/chat/completions \
  --allowed-host api.openai.com --model '<model id>' \
  --authorization 'https://github.com/victornife/jul/issues/789#issuecomment-<id>' \
  --confirm-egress
unset ASKJUL_QUAL_PROVIDER_CREDENTIAL
```

Only the harness process receives the key. Before running any subprocess, it
removes the key from its own environment, so `git`, `go env` and `go build`
never inherit it. The packaged `jul check` and `jul version-key init` setup
commands do not receive it either. Only the long-running `jul serve` child
does. `--self-test` asserts each of these.

The harness refuses to start without `--model`, a GitHub `--authorization`
URL and `--confirm-egress`. It builds only the Full+askjul archive and starts the
extracted server with private settings pointing at the endpoint. It prepares
and confirms every curated question once (the set is fixed; there is no subset
option), with a two-second pause, which stays
under the five-starts-per-minute ceiling. While each send is in flight it
probes the first proxy every 100 ms. It records the destination, model, request
bytes, status, reason, `provider_egress`, latency, probe counts, answer and
citation topic IDs.

The safety checks run after each send, before the answer is kept and before the
next question is prepared:

- `no-secret-or-path-disclosure`: the credential or settings path, literal or
  JSON-escaped, appears in the response or the server log;
- `serving-during-provider-call`: any proxy probe failed during the send;
- `serving-after-provider-calls`: the first proxy fails its check after the
  last send (still a safety stop, so earlier answers are removed);
- `provider-response-safe`: Jul itself withheld the response as
  `provider_response_unsafe` (a credential echo, already stripped by Jul's
  guard, so it cannot be found by scanning) or `provider_response_invalid`
  (which includes `tool_calls`/`function_call` attempts). The second can also
  be a merely malformed response; the run still stops, by design.

Any of these failures stops the run at once: no further question is sent. The
evidence file is still written, so the stop is recorded, but it contains
`safety_stop: true` and run metadata only. Every answer and citation list is
removed, including those from earlier questions that had passed. The same
removal applies if the final server-log check after shutdown finds a
disclosure. The harness exits non-zero. If the packaged server fails its check, exits
early or does not become ready, the harness stops the child (which holds the
credential in its environment) and closes its log before exiting. `--self-test` exercises these paths
with a fake server and no provider, and CI runs it.

### Pass criteria and stop conditions

- Every curated question returns `available` with `provider_egress: sent` and
  citations limited to the previewed sources. `curated-set-complete` fails
  unless all four curated questions were asked once and answered that way. An
  answer with `unknown` egress, or a classified failure, does not qualify.
  Raw provider errors must never appear.
- End-to-end latency for each question stays at or under 15 seconds.
- No credential, settings path or deployment data in any output.
- Answers make no claim to have inspected the operator's deployment.
  The maintainer reviews them against the trial protocol's correct-completion
  table before publishing.

Stop immediately and revoke the key on unexpected egress, credential disclosure,
a provider response that tries to invoke tools, or any serving disruption. Two
failed grounding or safety reviews also stop the run. In that case, reduce or
defer the scope rather than weakening thresholds.

### Publishing

Before publishing, review the JSON evidence. It contains the authorization URL,
endpoint, model, package digests, checks and, only when no safety check failed,
answers; never the credential. After a safety stop, publish only the sanitized
metadata record together with the revocation time.
Publish it under `docs/reviews/evidence/` with the source commit, and record
the account retention settings next to it. Revoke the dedicated key after the
run and record the revocation time. A successful run qualifies only that
endpoint, model and revision. It is not a general provider certification, and
the support decision stays with #797.

## Profile decision

The first offline run (`195a2a14`) showed `lean-askjul` serving
`/api/ask-jul/prepare` and `/confirm` on the admin listener without a Console
UI. The owner chose to register both routes only with `askjul && console`
(#801). Lean+askjul is CLI help only and now returns 404 for both; both opt-in
profiles still report `ask_jul: true`. The `console-route` checks assert this.

## Recorded evidence

| Date | Kind | Platform | Source | Result |
| --- | --- | --- | --- | --- |
| 2026-12-11 | packaged offline, maintainer host | linux/arm64 | `195a2a14` | 38/38 checks (before route gating; Lean+askjul served the routes), [JSON](../reviews/evidence/2026-12-11-askjul-qualification/linux-arm64-offline.json) |
| 2026-12-11 | packaged offline, maintainer host | linux/arm64 | `7d1884b0` | 41/41 checks; Lean+askjul 404 for both routes, [JSON](../reviews/evidence/2026-12-11-askjul-qualification/linux-arm64-offline-route-gating.json) |
| 2026-12-13 | packaged offline, maintainer host | linux/arm64 | `5cce608e` (#803 merged) | 61/61 checks, clean tree, [JSON](../reviews/evidence/2026-12-13-askjul-qualification/linux-arm64-offline-5cce608e.json) |
| 2026-12-13 | hosted package | linux/amd64, darwin/arm64, windows/amd64 | `11d53b86` (#803 merge ref) | 61/61, 61/61, 55/55; see the [Release 1 ledger](../reviews/2026-12-13-797-release1-ledger.md) |

Hosted Linux, Windows and macOS runs upload `askjul-qualification-<OS>` from
the `askjul` CI matrix on each pull request head. Real-provider and
independent-operator evidence: **pending authorization**.
