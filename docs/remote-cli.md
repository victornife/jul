# Remote automation CLI

Jul's remote automation commands use the supported `/api/v1` control plane,
except `jul postcondition`, which calls the sharing evaluator at
`/api/sharing/postcondition/evaluate`. The server remains authoritative for
TOML validation, lifecycle, diffing, authority, apply/stage decisions, rollback,
adoption and terminal state. The CLI never falls back to the private Console
API. The sharing evaluator exception is described below.

## Commands

| Command | Stable API workflow |
| --- | --- |
| `jul plan` | `POST /api/v1/config/plan` |
| `jul diff --config ...` | `POST /api/v1/config/plan` |
| `jul diff --history-id ...` | `GET /api/v1/config/history/{id}/diff` |
| `jul apply` | `POST /api/v1/config/apply?mode=hot` + apply-result polling |
| `jul stage` | `POST /api/v1/config/apply?mode=stage_restart` + polling |
| `jul status` | `GET /api/v1/status`, optionally `GET /api/v1/config/applies/{apply_id}` |
| `jul rollback` | history diff + `POST /api/v1/config/rollback` + polling |
| `jul export` | `GET /api/v1/config/export` |
| `jul diagnostics` | `GET /api/v1/status` + `GET /api/v1/capabilities` |
| `jul diagnose` | `POST /api/v1/diagnose` (read-only; see [Diagnose a request](ask-jul.md#diagnose-a-request)) |
| `jul diagnose --ask` | Continue interactively with a bounded current finding projection; provider use remains opt-in and per-send confirmed |
| `jul propose` | `POST /api/v1/diagnose/proposal` (fixed S1 review/export; see [route-correction walkthrough](ask-jul.md#review-a-route-correction)) |
| `jul postcondition` | `POST /api/sharing/postcondition/evaluate` (read-only sharing evaluator; outside `/api/v1`) |
| `jul apply --adopt-external` | adoption preview + mutation + polling |
| `jul cache inspect` | `POST /api/v1/cache/inspect` |
| `jul cache purge` | `POST /api/v1/cache/purge/preview`, `POST /api/v1/cache/purge`, `GET /api/v1/cache/purges/{operation_id}` |
| `jul waf events` | `GET /api/v1/waf/events` (bounded, read-only WAF event query) |

Remote export is the redacted structured projection of the configuration
source (the saved configuration under managed authority, the configuration file
under file-owned authority), not of the serving generation; its `provenance`
object names which one and the serving version it was compared with. Exact raw TOML remains a
local expert workflow and is deliberately not part of v1. Remote diagnostics is
also deliberately smaller than local `jul doctor` / `jul support-bundle` because
v1 does not publish a remote support-bundle endpoint.

### Route-correction proposal (`jul propose`)

`jul propose --diagnosis-file finding.json` asks Jul to revalidate a
`jul.diagnosis.v1` finding and review the native plan for the one supported S1
operation: removing the exact `/api/` location on `127.0.0.1:18081`. Save the
JSON review and inspect it before running `--export --review-file` to revalidate
that review and print the typed patch handoff. The endpoint requires
`status:read`, `observability:read`, `config:write` and
`config:raw`.

The command never applies, stages, writes or reloads configuration. Export is
bound to the reviewed source `base_version` and authority; if the diagnosis,
serving target or authority is stale, rerun Diagnose. If the base or authority
changed, save and inspect a fresh review before retrying export. A changed
source returns `stale_base_version`; changed diagnosis/serving/auth/authority returns
`stale_evidence` (exit 5). Managed and file-owned modes both stop at the
review/export boundary. The assessment shows the full native diff, including
the 65 value-free wildcard lifecycle projections emitted for this route
removal; those are not additional route edits.

```bash
jul diagnose --endpoint http://127.0.0.1:9090 --token-file ./proposal.token \
  --host 127.0.0.1:18081 --path /api/ --request-id diag-s1 \
  --intended-target http://127.0.0.1:18083 --json > finding.json
jul propose --endpoint http://127.0.0.1:9090 --token-file ./proposal.token \
  --diagnosis-file finding.json --json > review.json
# Inspect review.json before exporting.
jul propose --endpoint http://127.0.0.1:9090 --token-file ./proposal.token \
  --diagnosis-file finding.json --export --review-file review.json
```

See the [full review, export and rejection flow](ask-jul.md#review-a-route-correction).

Run `jul help` (or `jul --help`) for the full command overview separating
read-only inspection commands from live deployment mutations, and `jul help
<command>` (including nested commands such as `jul help cache purge` or `jul
help waf events`) for syntax, flags, defaults, and examples without contacting
an endpoint or reading credentials.

## Diagnose route authentication

For route authentication without a request ID, use
`jul diagnose --question auth --route-id ID --json` with your remote profile or
endpoint and reader credential. See [Route authentication](auth.md#diagnose-route-authentication).

## Diagnose process pressure and listener admission

Run `jul diagnose --question pressure` for process measurements and inspection
capacity or `jul diagnose --question admission --listen ADDRESS` for observed
pre-HTTP connection waits. Both accept `--json` and an optional expected
serving target; neither accepts a request ID or `--ask`. See
[Diagnose resource pressure](diagnostics.md#diagnose-resource-pressure).

## Diagnose a discovery pool

Use `jul diagnose --question discovery --pool NAME --json` with
`status:read` and `observability:read`. Add `--pool-scheme https` for the
TLS pool of that name. No request selector or `--ask` is accepted.
See [Service discovery](service-discovery.md#diagnose-discovery).

## Diagnose an HTTP/3 listener

Use `jul diagnose --question http3` to discover bound listeners,
`--host NAME` to narrow the list, and `--listen ADDRESS` to select an
installed listener. The finding shows its local QUIC and Alt-Svc state,
recent protocol completions, and the native TLS and admission evidence
available to `status:read` and `observability:read`. See
[Diagnose a listener](http3.md#diagnose-a-listener) for verification steps.

## Endpoint and profile resolution

Precedence is:

1. explicit command flags and explicit `--profile` selection;
2. fields in the selected named profile;
3. `JUL_ENDPOINT`, `JUL_TOKEN_FILE`, `JUL_TOKEN`;
4. no endpoint.

There is no implicit localhost/default remote endpoint. A missing endpoint is a
usage error.

Named profiles live at the platform user configuration directory returned by
`os.UserConfigDir()`, under `jul/profiles.json`. For example on typical systems:

```json
{
  "profiles": {
    "prod": {
      "endpoint": "https://jul-admin.example.net",
      "token_file": "/secure/path/jul-prod.token",
      "ca_file": "/secure/path/company-ca.pem",
      "client_cert_file": "/secure/path/client.pem",
      "client_key_file": "/secure/path/client-key.pem",
      "timeout": "15s"
    }
  }
}
```

Unknown profile fields are rejected. On POSIX, the CLI warns when an existing
profile or token file is group/other-readable or writable. Windows uses its
platform ACL model rather than pretending POSIX mode bits are a security
boundary. Profiles must be regular files of at most 1 MiB; token files must
be regular files of at most 64 KiB. Stdin tokens have the same 64 KiB cap.

## Credentials and TLS

Bearer credentials may come from a token file, `JUL_TOKEN`, a profile token-file
reference, or stdin via `--token-file -`. The shared remote-automation commands
intentionally expose no raw `--token` argument because command-line secrets
leak into shell history/process listings. (`jul waf events` has a separate
`-token` option, described below.) Environment variables are convenient but are
not a perfect secret store; a restricted token file/profile reference is
preferred for automation.

The client rejects credential-bearing endpoint URLs. HTTPS verifies certificates
and hostnames normally. `--ca-file` adds a trust bundle and `--client-cert` plus
`--client-key` enable mTLS. There is no generic `--insecure` verification bypass.
The common `--timeout` flag sets the ordinary HTTP request timeout (default
`15s`); the named-profile `timeout` field sets the same value.
Plain HTTP is accepted only for loopback. Plaintext dials resolve `localhost`
to loopback addresses only and ignore environment proxies, so a bearer token
cannot travel to a changed localhost mapping. Control-plane redirects are not
followed, so credentials cannot be forwarded to a different host/origin or an
HTTPS-to-HTTP downgrade.

`--verbose` emits only bounded operation/phase/request identifiers. It never
prints Authorization headers, token values, request bodies, raw configuration,
or URL credentials.

## Plan, apply and stage

Review a candidate without side effects:

```sh
jul plan --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --config candidate.toml --json
```

Apply an already-reviewed candidate against its optimistic-concurrency fence:

```sh
jul apply --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --config candidate.toml \
  --base-version sha256:REVIEWED_BASE \
  --idempotency-key deploy-20260910-001 \
  --json
```

If the server returns `restart_required`, `apply` does not silently switch to
stage. Stage explicitly instead:

```sh
jul stage --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --config candidate.toml \
  --base-version sha256:REVIEWED_BASE \
  --idempotency-key deploy-20260910-001-stage \
  --json
```

For `plan`, `diff --config`, `apply` and `stage`, pass `--config -` to read
candidate TOML from stdin (up to 2 MiB); otherwise pass a file path.

Human-readable `plan` and `diff --config` output includes the server's assessed
apply mode, affected scope, and candidate explanations when supplied. With
`--json`, the CLI preserves the server response, including the additive
`diff.explanations` array; it does not infer missing explanations or change
server decisions. Human-readable output reports when no explanations were
returned; omission can mean there were no entries or that an older server
does not support the field, not that the candidate has no consequences.
Explanations use configuration-only evidence where marked
`candidate_only`; `not_observed` means the preview did not assess the outcome
at runtime. Older servers may omit this field without breaking JSON or human
output.

`--confirm-admin` is the narrow explicit acknowledgement used only when the
server reports that a candidate affects the current admin reachability path. It
is not a general force switch.

## Optimistic concurrency and idempotency

Every mutation carries the reviewed `base_version` required by the stable API.
The CLI does not silently refresh it immediately before writing because that
would erase the review/CAS boundary.

Every applicable mutation sends `Idempotency-Key`. When it is omitted, the CLI
generates a unique valid key for that logical invocation. CI/deployment systems
that need safe retry across process restarts should provide a stable job/deploy
identity with `--idempotency-key`.
The server rejects repeated `Idempotency-Key` fields before a mutation, so an
intermediary cannot select a different key from the one bound by the ledger.
An explicitly empty key is invalid; omit the header to request a mutation
without replay binding.

A prepared mutation freezes its method, path, query, content type, key and exact
request body bytes before the first send. A contractually safe retry reuses
those exact bytes. The client checks `boot_id` after transport ambiguity; if the
server boot changed, the old in-memory idempotency ledger can no longer be
assumed and the CLI reports the uncertainty rather than claiming replay safety.

`idempotency_key_reused` and `idempotency_key_in_flight` are conflicts and are
not silently retried.

## Polling and Ctrl-C

Apply, stage, rollback and adoption poll `GET /api/v1/config/applies/{apply_id}`.
The server's `terminal` boolean is authoritative. `saved_not_live` is progress,
not success, so polling continues. `no_change` is terminal success and stops
polling immediately.

Polling uses a bounded interval. The local deadline is controlled by
`--poll-timeout` on `apply` (including adoption), `stage` and `rollback`
(default `2m`). Ctrl-C or that deadline stops only the local wait; neither
cancels the server transaction. Human output surfaces the `apply_id`; inspect it
later with:

```sh
jul status --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --apply-id APPLY_ID
```

## Rollback and adoption

Rollback is server-driven: the CLI asks the server for the safe history diff,
preserves that preview's base fence, submits the history id and polls the normal
transaction ledger. It never downloads a raw historical snapshot to rebuild or
diff locally.

`jul rollback` can bind a managed disk finding with its serving version, boot
ID and generation; all three flags and `--base-version` are required. Values
come from the finding and reviewed base. File-owned rollback remains
owner-controlled.

External adoption stays under the apply namespace:

```sh
jul apply --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --adopt-external \
  --base-version sha256:REVIEWED_BASE \
  --idempotency-key adopt-20260910-001 \
  --json
```

The CLI performs the server adoption preview, carries the returned observed
raw digest/base fence into the confirmed mutation, and polls the normal apply
ledger. Drift/adoption rules remain server-owned.

## Sharing postcondition evaluation (`jul postcondition`)

This read-only command evaluates a plan's sharing postcondition against the
server's current serving snapshot. It requires `status:read` and `config:read`
(`config:raw` for privileged access facts), and uses
`POST /api/sharing/postcondition/evaluate`, outside the versioned `/api/v1`
control plane.

```sh
jul plan --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --config candidate.toml --json > plan.json

jul postcondition --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --file plan.json --json
```

`--file` accepts either a direct postcondition JSON object or plan JSON
containing `.sharing.postcondition`; use `--file -` to read JSON from stdin
(stdin reader limited to 2 MiB). The result reports candidate and access
state, with a summary and recovery guidance when available. It compares a
process-keyed configuration digest and configured sharing facts, not an
observed response or responder. Reuse across boots cannot verify the old
plan's keyed digest. Common endpoint,
profile, credential and TLS flags apply.

## Authority modes

Read operations (`plan`, `diff`, `status`, safe `export`, diagnostics) work in
`managed` and `file_owned` wherever the server contract permits. Operational
cache invalidation (`jul cache purge`) also works in both `managed` and
`file_owned` modes because it mutates runtime cache state rather than
configuration files. A remote configuration mutation rejected by file-owned
authority returns the stable `config_authority_read_only` error and exit 6. The
client does not infer or bypass authority locally.

## Scoped cache invalidation (`jul cache purge`)

Preview a scoped cache invalidation without side effects (#621):

```sh
jul cache purge --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --host portal.example.com \
  --tag article:42 \
  --preview --include-samples --json
```

Execute the invalidation bound to the reviewed `preview_token` and an
idempotency key:

```sh
jul cache purge --endpoint https://jul-admin.example.net \
  --token-file /secure/path/token \
  --host portal.example.com \
  --tag article:42 \
  --preview-token "$PREVIEW_TOKEN" \
  --idempotency-key publish-article-42-rev-7 \
  --json
```

Supported selector flags are `--url`, `--host` with `--uri` / `--prefix` /
`--glob` / `--tag` (`--tag-match any|all`), `--host --confirm-broad`, `--key`,
and `--all --confirm-broad` (plus optional `--route-id`). Use
`--kind exact_url|prefix|glob|tag|host|key|all` to specify the selector kind
explicitly. Optional `--max-scan-entries` bounds a preview scan, and
`--operation-timeout-ms` sets the server-side operation timeout. Inspect an
operation by ID with `--operation-id cp_...` or retry an incomplete operation at
its original fence with `--retry-operation-id cp_...`. On an operation-ID retry, omit
`--idempotency-key` or reuse the operation's original key; a newly supplied
key is rejected rather than silently ignored. A runnable deployment/content-update
helper script is provided in
[`examples/cache-invalidation/purge-on-deploy.sh`](../examples/cache-invalidation/purge-on-deploy.sh).

## JSON output

`--json` writes exactly one JSON object to stdout and no headings, ANSI, spinner
or progress stream. Stable API errors preserve the server error envelope.
Failures that happen before an API envelope exists use a bounded CLI-local error
shape (`transport_error` / `boot_changed`) without exposing Go internals or
credentials. Scripts never need to parse stderr to determine the outcome.

## Automation exit codes

The canonical table is `internal/adminapi.ExitCodes()` and is also exposed by
`jul capabilities`; the remote client does not define another mutable table.

| Exit | Meaning |
| ---: | --- |
| 0 | successful live/no-change/read/ordinary operation |
| 1 | validation/configuration failure |
| 2 | usage/request error |
| 3 | successful operation requiring restart/convergence |
| 4 | successful degraded outcome |
| 5 | conflict / uncertain state after failed restoration |
| 6 | configuration-authority denial |
| 7 | authentication/authorization/insecure transport |
| 8 | connectivity/TLS/rate-limit failure |
| 9 | server/capability/storage/operation-timeout/internal failure |

A non-zero automation exit is not always a failed write. In particular exits 3
and 4 are successful special outcomes and should be handled explicitly by CI.

Example shell policy:

```sh
set +e
jul apply --endpoint "$JUL_ENDPOINT" \
  --token-file "$JUL_TOKEN_FILE" \
  --config candidate.toml \
  --base-version "$REVIEWED_BASE" \
  --idempotency-key "$DEPLOYMENT_ID" \
  --json > result.json
rc=$?
set -e
case "$rc" in
  0) echo "live success" ;;
  3) echo "accepted, restart/convergence required" ;;
  4) echo "successful but degraded; inspect result.json" ;;
  5) echo "conflict/uncertain state; re-read authoritative status" >&2; exit 5 ;;
  6) echo "server is file-owned/read-only" >&2; exit 6 ;;
  7) echo "authentication/authorization/transport policy denied" >&2; exit 7 ;;
  8) echo "connectivity/TLS/rate-limit failure" >&2; exit 8 ;;
  9) echo "server/capability/storage/timeout/internal failure" >&2; exit 9 ;;
  *) exit "$rc" ;;
esac
```

Never place realistic credentials in repository examples or idempotency keys.


## Cache metadata inspection

```sh
jul cache inspect --endpoint URL --token-file FILE \
  [--host HOST] [--route-id ID] \
  [--url URL | --uri URI | --prefix PREFIX | --glob GLOB | --tag TAG | --key KEY] \
  [--cursor CURSOR] [--page-size N] [--json]
```

Exact `--url` and `--key` selectors can be used without `--host`; URI,
prefix, glob and tag selectors require `--host`. `--route-id` can be used by
itself or added as a scope. Choose at most one URL/URI/prefix/glob/tag/key
selector. Page size defaults to 50 resources and is limited to 1–50. Repeat the
same selector for later pages; never automatically restart an expired capture.
Successful reads exit zero even for explicit partial/truncated states; inspect
the result fields. See [permissions, errors and limits](cache.md#bounded-cache-inspection).

## WAF outcome events (`jul waf events`)

`jul waf events` reads the bounded server-side WAF outcome ring through
`GET /api/v1/waf/events`; it requires `observability:read` and does not mutate
configuration.

```sh
jul waf events -url https://jul-admin.example.net \
  -token-file /secure/path/token \
  -event-id wev_... -outcome interrupted_request \
  -rule-id 942100 -route-id public-api -limit 50 -json
```

The URL defaults to `http://127.0.0.1:9090`. Filters are optional:
`-event-id`, `-outcome`, `-rule-id`, and `-route-id`; `-limit` defaults to 50
and accepts 1–256. Authentication can use `-token-file`, `JUL_ADMIN_TOKEN`, or
`-token`; prefer the file or environment variable to avoid exposing a token in
process arguments. This command has a fixed 10-second request timeout and a
separate connection interface: it does not accept `--endpoint`, `--profile`,
`--ca-file`, `--client-cert`, `--client-key`, or `--timeout`. It rejects
plaintext URLs except loopback, uses the system TLS trust store, disables
proxies, and does not follow redirects. On success, `-json` writes the event
response; failures use a small `status`/`error` object. Successful requests
exit 0, request/API failures exit 1, and usage errors exit 2; these codes are
separate from the remote automation exit table above.

Only `jul waf events` is remote. `jul waf evaluate`, `jul waf manifest`, and
`jul waf verify-assets` use local configuration and files; `jul posture` also
evaluates locally. See the [WAF guide](waf.md) and
[security posture guide](security-posture.md) for those workflows. Remote WAF
policy changes use `plan` and `apply`/`stage`; there is no separate remote
WAF policy mutation command.

## Cache cutover on configuration changes

Managed live previews/applies and history rollback accept optional
`cache_cutover=retain|invalidate`; omit it to use configured `reload_policy`.
Raw TOML requests use the query parameter, and structured patch/rollback requests
can use the JSON field. Preview and execution use the same choice. Invalid,
conflicting or repeated options fail before mutation. The choice affects one
live change and does not rewrite persistent policy. `stage_restart` rejects a
one-change override; configure persistent `reload_policy` instead.

`jul apply --cache-cutover=invalidate` and the Console Config/History choice
controls use this server-owned contract. Mandatory matcher/policy/security
invalidation is preserved under retain. An unchanged configuration remains a
no-op; content invalidation uses the versioned cache purge workflow.

A cleanup failure after publication reports the configuration as committed:
`applied_degraded`, `published: true`, and a structured `reload.cache_cutover`
on the Console/reload result. Versioned mutation and exact-ID polling responses
expose `cache_cutover_state` and `cache_cutover_result` with effectiveness,
counts and recovery guidance. Staging reports `staged_for_restart` without live
cleanup. Repair storage and use the versioned purge flow for the previewed
scopes; do not reapply or roll back solely to retry cache cleanup.

See [cache reload behavior](cache.md#cache-data-across-reloads) and
[ADR 0030](adr/0030-cache-purge-recovery-latency-and-cutover.md).
## Diagnose long-lived traffic

```sh
jul diagnose --question grpc_stream --json
jul diagnose --question grpc_stream --route-id RPC_ROUTE --stream-ref REF --json
jul diagnose --question stream --transport tcp --pool POOL --json
jul diagnose --question stream --transport udp --listen ADDR --json
```

Omit selectors to discover installed scopes. Both questions require
`status:read` and `observability:read`. Find `REF` in the native gRPC response
header `Jul-Stream-Reference`; UDP and TCP do not expose exact references.
Diagnose reads bounded native observations without replaying traffic. Follow
the [gRPC](grpc-proxy.md#diagnose-a-native-grpc-call) or
[L4](stream.md#diagnose-tcp-and-udp-serving) next checks to verify recovery
on a new activation or listener using independent traffic.
