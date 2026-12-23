# Verify and recover native changes in the Diagnose fixtures

This runbook is for the disposable, provider-off [S1 fixture](README.md) only.
It continues the [#793 review/export handoff][handoff] under the [#794 GO][go]
and [active slot][slot]. Do not reuse the handoff's expired IDs, substitute a
deployment, enable a provider, or approve any different change. Verification
does not apply anything or trigger recovery. [#814][g814] extends the same
checks to one operator-authored change beyond S1 ([P1](#verify-an-operator-authored-change-p1))
and to explicit outcomes for every case that cannot be verified.

## Run a fresh rehearsal

Use the repository root, Python 3.11+, curl 8.4+ (including the cap on
unknown-length bodies), and a pinned Lean or Full Jul executable. On Linux,
check for listeners on 18081–18085 and 18090 first:

```sh
ss -H -ltn '( sport = :18081 or sport = :18082 or sport = :18083 or sport = :18084 or sport = :18085 or sport = :18090 )'
```

Stop on a collision. Do not stop or reuse a listener you do not own. The
runner repeats the bind check, creates a new private directory and credentials
for each authority, and reaps only its own children. It does not import a Jul
endpoint, credential, or proxy from the shell. It keeps generated credentials
in process memory and hands tokens to the native CLI on stdin
(`--token-file -`). No provider credentials are needed.

```sh
umask 077
work=$(mktemp -d)
go build -buildvcs=true -tags console -o "$work/jul" ./cmd/jul
"$work/jul" version
python3 -B scripts/askjul-verify-fixture.py \
  --jul "$work/jul" --evidence "$work/s1-operator.json" --operator
```

`--operator` requires a terminal and asks separately before the S1
correction, the P1 change, and each recovery; managed setup also needs explicit
adoption of the unchanged initial source. Each prompt prints a private native
plan, rollback or restore preview path to inspect first. Inspect the private native plan at the printed path before typing
`yes`. Decline or interrupt to end the rehearsal; the runner tears down the
lab, not a deployment. On an uncertain native result, reconcile inside the
still-running lab if operating manually; the automated runner records the
failure instead of retrying a write. After teardown, start over with fresh
bindings. Evidence is created exclusively at the new output path and does not
contain configuration, credentials, or raw logs.

For automation, substitute `--rehearse` and a new evidence path. It runs the
same native paths without prompts, then checks the failing-backend and
managed staging/discard controls. It is not independent operator evidence.
Each authority ends with a one-line summary of every observed stage and the
distinct control outcomes; the evidence schema is `jul.fixture.verify.v2`.

```sh
python3 -B scripts/test_askjul_verify_fixture.py
python3 -B scripts/askjul-diagnose-fixture.py --self-test
python3 -B scripts/qualify-askjul-package.py --out "$work/packages" \
  --version v0.0.0-s1-verify --keep
target="$(go env GOOS)_$(go env GOARCH)"
(
  set -e
  for profile in lean full; do
    python3 -B scripts/askjul-verify-fixture.py \
      --jul "$work/packages/extracted/$profile/jul_v0.0.0-s1-verify_${target}_${profile}/jul" \
      --evidence "$work/s1-$profile.json" --rehearse
  done
)
JUL_S1_CONSOLE_BIN="$work/packages/extracted/full/jul_v0.0.0-s1-verify_${target}_full/jul" \
  xvfb-run -a pnpm --dir internal/admin/ui exec playwright test \
    --project=diagnose-real-server --headed
```

Use a clean checkout for revision-pinned packaging. Record the archive SHA-256,
platform, `jul version`, and exact source revision separately from source
builds, hosted artifacts, signed releases, or an operator trial. Both Lean and
Full have native CLI/API; embedded Console is Full only. `xvfb-run` is the Linux
headed-browser option; the test does not require the `askjul` tag or a model.

## Use the native evidence, in order

These are different claims. An earlier row never proves a later one.

| Claim | Owner and minimum permission | What to keep |
| --- | --- | --- |
| Validated and reviewed | Local `jul check`; `jul diagnose` (`status:read`, `observability:read`); `jul propose`, candidate view and native plan/diff (`config:write`, `config:raw` for the privileged candidate and full details) | Current finding/request ID and target, one typed operation, candidate SHA-256, canonical source `base_version`, complete diff/warnings, lifecycle, sharing acknowledgement |
| Persisted or staged | `jul status`, `/api/v1/config`; named pending-restart read (`config:read`, `config:write`, or `config:apply`) | Authority, drift, persisted and staged version, pending marker; file-owned source hash and `check` independently |
| Terminal apply / rollback | `jul status --apply-id` (`status:read`, `config:apply`, or ownership-scoped `history:rollback`); history (`history:read`) and audit (`audit:read`) | Same-boot receipt ID, `terminal`, outcome, degraded conditions, history entry, relevant audit event IDs |
| What serves | `jul status` (`status:read`), `/api/v1/routes/test` (`config:write`), serving **Diagnose** (`status:read`) | Effective `ev1:` serving version, boot and Diagnose generation. Verify Route Test's raw `source_version` equals both the expected canonical revision and its raw `serving_base_version`; Route Test itself simulates the editable source. Confirm the same selection in the serving Diagnose simulation. |
| Configured sharing | [`jul postcondition`](../../../docs/remote-cli.md#sharing-postcondition-evaluation-jul-postcondition) (`status:read`, `config:read`; `config:raw` for privileged facts) | Same-process keyed candidate comparison and configured entry presence/withdrawal, access/fingerprint and external-input limitations. An old key after a restart is `unverifiable`. This is not a backend, response, or request test. |
| Observed | Operator's fixed loopback GET and the bounded access tail / `jul diagnose` (`observability:read`) | Request ID, dispatch time, method, host, path, client vantage, generation, HTTP status, exact marker and actual responder. An upstream attempt is not a responder. |

1. Start at HTTP 200 / `PORTAL-FALLBACK`, exact `/api/` and responder
   `127.0.0.1:18082`. Use the reader or the Console **Operations → Diagnose**
   to correlate a fresh ID. `route.unexpected_selection` is the expected
   finding against the intended `http://127.0.0.1:18083`.
2. Save the current `jul diagnose --json` finding; see the [CLI and Console
   example](../../../docs/ask-jul.md#review-a-route-correction) for
   `jul propose --json` and `--export --review-file`. Revalidate export
   immediately before acting. The operation must be `location_remove` on
   `127.0.0.1:18081`, `server_names: []`, `match_type: exact`, `path: /api/`.
   Compare the exact candidate from the privileged read-only patch candidate
   view with native `jul plan` / `jul diff` on identical candidate bytes and
   pinned `--base-version`. The expected change is one removal; 65 value-free
   wildcard lifecycle rows are not additional changes. Check the warning,
   hot lifecycle and sharing acknowledgement. Compare with
   [`fixed.toml`](../fixed.toml), keeping the lab overlay. Abort if the source,
   target, authority, permission, binding or diff has changed.
3. **Managed only:** after review/acknowledgement, use the supported
   [`jul apply`](../../../docs/remote-cli.md#plan-apply-and-stage) command
   with the exact canonical candidate, its reviewed base, a fresh stable
   idempotency key and a bounded local wait. The lab uses
   `jul apply --config "$candidate" --base-version "$base" --idempotency-key "$operation" --poll-timeout 10s --json`
   with explicit loopback endpoint and a token holding `config:apply` and
   `status:read`. The Console configuration workflow has its own native
   sharing acknowledgement and confirmation; review/export does not supply
   either. A 202 or `saved_not_live` is not live. On cancellation or ambiguous
   delivery, use `jul status --apply-id "$apply_id"` and same-boot history/audit
   to reconcile. If no receipt is known, inspect status/history/audit before
   doing anything else; do not blindly retry. `Ctrl-C` stops the CLI's poll,
   not the server's transaction. Stage/restart is not a fallback for this
   approved hot change.
4. **File-owned only:** keep a private snapshot of the original source plus
   overlay. Edit only the approved block in a private copy and check those
   exact bytes with `jul check -config "$copy"`. Only after it passes, stop
   the lab-owned process, write the same bytes to the source, and start it
   with the same lab key; confirm readiness. Do not use any managed admin
   mutation.
   Expect a new boot ID, not a specific generation number.
5. In both paths, prove the intended candidate serves before sending the
   request. Require prefix `/api/` to `18083`, HTTP 200 with exactly one
   `API-EXPECTED` marker line, and a fresh correlated responder `18083`.
   The runner and browser rehearsal use the same fixed, bounded request. To
   send it independently from the owned lab:

   ```sh
   id="s1-$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
   curl -q --noproxy '*' --proto '=http' --connect-timeout 1 --max-time 2 \
     --max-filesize 4096 --silent --show-error --header "X-Request-ID: $id" \
     --output "$work/response" --write-out '%{http_code}\t%header{x-request-id}\n' \
     --url http://127.0.0.1:18081/api/
   grep -x 'API-EXPECTED' "$work/response"
   ```

   No redirects or retries, one request in flight. Compare the echoed ID;
   read the access tail for that ID, not the last generic 200. Compare boot
   and generation before and after the request and compare the record's
   dispatch generation. Assign a new ID on every retry. Origin-direct results
   are controls only. Route selection to `18083` with a 502, no responder,
   or conflicting evidence keeps the postcondition unresolved.

## Recover explicitly, then observe again

**Managed:** Before applying, identify the original canonical revision and
record the current history list. A newly adopted fixture can have empty
history; the apply receipt creates the pre-apply snapshot. Select by the
correction's apply ID and the original `previous_version`, never simply
“latest.” Review the inverse diff with `jul diff --history-id "$history_id"
--json` (`history:rollback` and `config:raw`) and require that only the original
exact route will be put back. In `--operator` mode, open the private rollback
preview path printed before confirmation and inspect the native diff and
warnings before typing `yes`. The runner checks the preview and serving
identity again after confirmation and removes the private preview at teardown.
Confirm the current base and authority; apply
permission alone is not rollback permission. Continue via Console **History**
or `jul rollback --history-id "$history_id" --base-version "$current_base"
--idempotency-key "$recovery_operation" --poll-timeout 10s --json` with the
lab endpoint and rollback credential. Reconcile its own terminal receipt.
Do not force a stale, missing, or no-longer-applicable revision.

**File-owned:** Confirm no intervening edits, `jul check` the exact original
source and overlay bytes in a private copy, and only then stop, write and
restart the owned process and check readiness. A refused check leaves Jul
serving and the source untouched. Do not attempt Console or CLI managed
rollback.

In either mode, recheck serving identity and exact route selection; run a
new labeled request through Jul and require HTTP 200, exact `PORTAL-FALLBACK`
marker and responder `127.0.0.1:18082` in that boot/generation. Compare the
restored semantic configuration and controls with the baseline. Managed
history and audit advance; recovery does not rewind runtime time or identifiers.
If recovery is refused, leave the current state intact and review a fresh
history diff (managed), or inspect the original source and `jul check`
failure (file-owned) before any new action.

For missing/evicted or duplicate correlation, get one fresh ID and diagnose
promptly. For a changed generation/authority/base or lost permission, stop,
restore legitimate access if needed, and re-diagnose and re-review. For
transient failure, timeout, body limit, wrong marker/status, or unexpected
responder, retain the native and partial observed facts. Use Diagnose's
read-only next check; never infer that recovery is authorized or automatic.

## Verify an operator-authored change (P1)

After the S1 correction is verified, and the failing-backend control in
`--rehearse`, the runner verifies one change that Diagnose never proposes.
[`pool.toml`](pool.toml) moves `/api/` from `http://127.0.0.1:18083` to the
named pool `http://apipool`. The new pool's round robin starts at its dead
first member, so the first request fails on `18084` before `18083` responds.
Before formatting, the runner requires
the operator source to equal the corrected source plus exactly that pool: the
two loopback members in order, `max_fails = 100`, and no health checks,
discovery or other routes. The operator formats it with
`jul fmt`, so the candidate's SHA-256 prefix is its canonical revision, checks
it, and reviews `jul plan` against the corrected base. The native diff must
add only the upstream `apipool` and change only the `/api/` prefix target;
the other rows are value-free `upstreams.*` projections. After confirmation,
managed mode uses `jul apply` with the `config:apply` credential and its own
terminal receipt. File-owned mode runs `jul check` on the exact bytes before
it stops Jul, then stops, writes and restarts the owned source.

Verification then reads only native state before the operator's one request:

- Route Test and serving Diagnose must select prefix `/api/` to
  `http://apipool` on the new canonical revision, in the receipt's boot and
  version (managed), with nothing staged and no drift.
- The fresh labeled request must return `API-EXPECTED` with responder
  `127.0.0.1:18083` in the same generation, and its one correlated record must
  show the retry in order: `18084` `upstream_connect_failed`, then `18083`
  `response`. A single successful attempt is `partial`, not `verified`.
  Diagnose must report `route.selection_observed` for intended target
  `http://apipool`.

The evidence's `postcondition` object keeps three facts apart: the
`target_identity` (boot, effective serving version and generation), what was
`intended` (target, canonical source version, configured route and the
required attempt sequence), and what was `observed` (status, marker,
responder and each upstream attempt). A pool target, an attempt, and a
responder are different facts; only the observed sequence and responder
verify.

If Jul stops answering at any native read in a stage, before or after the
request, the stage ends as `unavailable` with its next check. Every other stop
is typed too: a serving identity, route or simulation that shifts before the
request is `changed` and sends nothing. A native read refused with HTTP 401 or
403 (status, Route Test, Diagnose or the access-log tail) is `denied`: the
evidence records the read, its HTTP status and the permission it needs
(`status:read`, `config:write` or `observability:read`), and the next check
says to re-authenticate (401) or restore that permission (403). After the
request it points to Diagnose for the recorded request ID; before the request
it says to restart verification, because no request ID exists yet. Any other
native read that fails while Jul still answers is `partial`. Each stop keeps
whatever was already collected (identity, request ID, response, dispatch
record), records the `phase`, `reason` and `requests_sent`, and never sends
another request.

Recovery is explicit and reviewed like S1: a managed rollback of the P1
history entry, or a file-owned restore of the corrected source. The
file-owned restore runs `jul check` on the exact restore bytes, previews them
with a read-only `jul plan`, asks for confirmation, and only then stops Jul
and writes the same bytes. The runner then requires the corrected S1 route
to be observed again before the S1 recovery.

## Selective proposal fixtures

The `native selective reviews` Playwright journey uses a Lean native CLI,
the same admin API as the product, and a real Console build without an Ask
Jul provider. For each row it runs `file_owned` and `managed` independently.
The native serving/Console owners maintain the [fixture](../../../internal/admin/ui/e2e/diagnose-real-server.spec.ts).

| ID | Reviewed field | Before and after | Independent check and control |
| --- | --- | --- | --- |
| SP3-R | `api-route.proxy_pass` | Direct `127.0.0.1:18082` to `apipool` | Correlate `WRONG-ORIGIN` versus `INTENDED-POOL`, unchanged route ID and actual responder. Check `/control/` reaches the original healthy pool. The sole native audience warning requires acknowledgement; old exchanges retire within 2s in this fixture. |
| SP3-H | `healthpool.health_check.path` | `/old-ready` to `/new-ready` | Require direct 404 failures before publication, then three successful scheduled 202s and eligibility. The origin returns 202 only for the new path with the preserved Host and header. Preserve the 750ms interval, 300ms timeout, and 2/3 unhealthy/healthy thresholds. Check `apipool` separately. |
| SP3-L | `rate-fixture.rate_limit.rate` | 2/s to 1/s | Confirm the effective route rate, burst 2 and key `ip`. After refill, issue two immediate requests and a third 650ms later, stopping within one second. Require attributed allow/allow/allow before and after recovery, allow/allow/refuse after publication. Check `/control/` independently. |
| SP3-T | `backend-tls-fixture.backend_tls.server_name` | `wrong.fixture` to `backend.fixture` | Correlate a hostname mismatch with one completed request and no upstream responder. Compare the candidate to the canonical source with exactly one field changed. In managed mode, separately rotate an HTTPS control route's CA and its pool probe's CA in place; each must reject the prepared reload and restore the source. Restore the CAs, require the corrected request to return its verified application marker, repeat `/control/` and restore the original mismatch through explicit recovery. |

Run from the repository root:

```sh
pnpm --dir internal/admin/ui run build
pnpm --dir internal/admin/ui exec playwright test \
  --project=diagnose-real-server --grep 'native selective reviews' --reporter=list,html
```

The fixture attaches CLI and Console transcripts, source and serving identities,
operator receipts, and pre-change, changed, denied and recovered observations to
the Playwright report (CI artifact `selective-proposal-browser-evidence`).
It compares source bytes, serving identity, history, the access log and origin
request counts across review/export. Route intents are not executable and the bound native
preview refuses an extra operation, denied reader, or ineligible destination
at the same source base. A direct bound apply without acknowledgement is
refused before publication. Console submits the acknowledgement for the
current native assessment only after the operator checks the audience box.
The file-owned health fixture has two ID-less consumers with identical
listener, match and path; CLI, API and Console distinguish their server names.
The separately authorized managed apply is verified
against its exact terminal receipt. The file owner checks and publishes the
exact candidate; admin apply is refused. Recovery is distinct in both modes
and repeats the same observation against the restored base. An observation with
insufficient grants returns no evidence and does not send traffic or recover.

For a TLS hostname mismatch, save the exact request diagnosis and use
`jul propose --diagnosis-file finding.json --recipe backend_tls_server_name
--member <observed-host:port> --server-name <owner-confirmed-name>
--owner-reference <approval-reference>`. Save the JSON review, then use
`jul propose --diagnosis-file finding.json --review-file review.json --export`.
In the Console, confirm the failed backend and name under **Review correction**,
then select **Open native configuration review**. Neither review dials the
backend or applies a change. Check the sole edit and the native trust warning;
the managed apply requires audience acknowledgement. File-owned publication
is a separate source-owner action.

The fixture rejects a different failed member, a tampered patch, a changed
target or TLS policy on disk, and an in-place replacement CA file. It also
publishes a separately reviewed but incorrect name and requires verification
to continue rejecting the backend instead of accepting an application response.

## Observe separately authorized changes

The checks below use native evidence without a proposal. They do not qualify
new Apply/Verify scope. Diagnose does not publish a change, send a request, or
recover a previous revision. Stop on an unexpected result; keep the evidence
and leave any further test or recovery to the operator.

- **Cache invalidation:** Review the exact selector through [native cache
  invalidation](../../../docs/cache.md#scoped-cache-invalidation-and-origin-grouping-tags).
  After a separately authorized invalidation, check its result for incomplete
  work. Use [`jul cache inspect`](../../../docs/cache.md#bounded-cache-inspection)
  with `cache:inspect` for the exact host and path, then send one authorized
  request with a fresh ID. Correlate its outcome using the [cache Diagnose
  question](../../../docs/specs/ask-jul-diagnose.md#cache-question-804).
  Compare the observed decision and origin evidence with what the lab
  predeclared, and check an out-of-scope control. A missing inspector entry
  alone does not prove invalidation; a later request may have repopulated it.
- **Traffic-policy publication:** Verify the reviewed source and its terminal
  serving publication before testing. Predeclare the lab route, control,
  request count, time window, cadence and expected decisions. Use fresh
  request IDs and the [traffic Diagnose question](../../../docs/specs/ask-jul-diagnose.md#traffic-protection)
  with `status:read` and `observability:read`. Check the actual local control
  and refusal category, and ensure the serving target did not change. An
  origin 429 is not a local rate decision; absence of a recorded refusal
  does not identify which controls allowed a request.
- **WAF policy publication:** After the reviewed revision is serving, check
  the [effective WAF policy and investigation
  views](../../../docs/waf.md#bounded-waf-outcome-investigation-632-and-gateway-posture-633).
  Send one authorized benign fixture request and use the exact issued event
  ID with the [WAF Diagnose question](../../../docs/specs/ask-jul-diagnose.md#waf-transaction).
  Compare the current generation, policy digest, route scope and observed
  outcome to the expected publication. A historical event or client request
  ID alone is not evidence of the new policy. A response status alone does
  not prove what WAF inspected.

## Read verification outcomes

Only `verified` proves the observed postcondition. The other outcomes say why
not, and the controls below show them without sending any request.

| Outcome | Meaning | Fixture control |
| --- | --- | --- |
| `verified` | One fresh request in the reviewed generation shows the intended route, marker and responder | Every observed stage |
| `changed` | Serving identity, route or receipt no longer matches the reviewed intent, or changed during the check | Previous intent (`18083` direct) after P1 is live |
| `pending` | Persisted or staged only; nothing new serves | Managed stage/discard control |
| `stale` | The evidence belongs to an earlier boot or serving version (`evidence.stale_generation`) | S1 request ID read under the P1 target |
| `unknown` | No record carries the request ID (`evidence.observation_unavailable`) | Diagnose with a never-sent ID |
| `denied` | The credential lacks evidence permission (`evidence.permission_denied`), or a native read returned 401/403 mid-stage | `status:read`-only principal; mid-stage 401/403 in unit tests |
| `unavailable` | Jul's admin endpoint does not answer, at any native read in a stage | Owned server stopped (file-owned P1 restart; both modes at teardown); mid-stage disconnects in unit tests |
| `backend_failure` | The intended route was selected but its upstream failed | `18083` stopped after the S1 correction |
| `recovery_failed` | Native recovery was refused and serving is unchanged | Managed rollback with a stale base; a damaged file-owned restore refused by the same restore path before Jul stops, with the source unchanged |
| `partial`, `probe_failed` | Conflicting or missing correlation, or the bounded client failed | Unit tests in `scripts/test_askjul_verify_fixture.py` |

Every outcome other than `verified` records a native next check. None
authorizes another write, retry, or recovery.

This document and the fixture evidence's `finding_reference`, `review`,
`corrected`, `pool`, and `recovered` objects are the stable handoff to #796 and a
future Watch link. No Ask Jul conversation or Watch workflow is activated here.

[go]: https://github.com/victornife/jul/issues/62#issuecomment-7732203027
[slot]: https://github.com/victornife/jul/issues/113#issuecomment-7732209526
[handoff]: https://github.com/victornife/jul/issues/794#issuecomment-7730631999
[g814]: https://github.com/victornife/jul/issues/814
