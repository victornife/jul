# Verify and recover the S1 route correction

This runbook is for the disposable, provider-off [S1 fixture](README.md) only.
It continues the [#793 review/export handoff][handoff] under the [#794 GO][go]
and [active slot][slot]. Do not reuse the handoff's expired IDs, substitute a
deployment, enable a provider, or approve any different change. Verification
does not apply anything or trigger recovery.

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

`--operator` requires a terminal and asks separately before correction and
recovery; managed setup also needs explicit adoption of the unchanged initial
source. Inspect the private native plan at the printed path before typing
`yes`. Decline or interrupt to end the rehearsal; the runner tears down the
lab, not a deployment. On an uncertain native result, reconcile inside the
still-running lab if operating manually; the automated runner records the
failure instead of retrying a write. After teardown, start over with fresh
bindings. Evidence is created exclusively at the new output path and does not
contain configuration, credentials, or raw logs.

For automation, substitute `--rehearse` and a new evidence path. It runs the
same native paths without prompts, then checks the failing-backend and
managed staging/discard controls. It is not independent operator evidence.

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
   overlay. Edit only the approved block, check with `jul check -config
   "$source"`, then use stop/check/start of the lab-owned process with the
   same lab key and confirm readiness. Do not use any managed admin mutation.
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

**File-owned:** Confirm no intervening edits, restore the original source
and overlay, and repeat the owned stop/check/start procedure and readiness
check. Do not attempt Console or CLI managed rollback.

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

This document and the fixture evidence's `finding_reference`, `review`,
`corrected`, and `recovered` objects are the stable handoff to #796 and a
future Watch link. No Ask Jul conversation or Watch workflow is activated here.

[go]: https://github.com/victornife/jul/issues/62#issuecomment-7732203027
[slot]: https://github.com/victornife/jul/issues/113#issuecomment-7732209526
[handoff]: https://github.com/victornife/jul/issues/794#issuecomment-7730631999
