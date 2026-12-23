# Route/upstream and cache diagnosis fixture (#792, #804)

Lab-only additions to the [#787 first-proxy fixture](../README.md) for the
[#792 diagnosis design](../../../docs/specs/ask-jul-diagnose.md). This is native-tool
evidence plus the shipped `jul diagnose` product. It contacts no model
provider and reads no deployment data.

To continue the approved S1 route correction through verification and
human-operated recovery, and to verify the operator-authored P1 change (#814),
use the [verify/recover runbook](verify-recover.md).

## Client-facing TLS walkthrough

With the same prerequisites as the reload walkthrough and OpenSSL installed:

```bash
pnpm --dir internal/admin/ui run build
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  --grep 'Client TLS Diagnose'
```

The fixture uses a Lean CLI and embedded Console on loopback, asserts that the
server build has no ACME capability, and uses no model provider. It generates
its own key pairs, runs `jul check`, and compares the native API, CLI JSON and
rendered Console for an installed certificate and a missing listener. It also tests a status-only
principal and rotates the certificate in both authorities: an owner reload
after replacing the file in place, and a separate managed `jul apply` that
changes the certificate path after adopting the source. The managed fixture
checks the exact terminal apply receipts for rotation and recovery. Both
fixtures check that a diagnosis bound to the previous generation is refused
and that a fresh diagnosis observes the restored fingerprint.

| Input or observation | What Diagnose can establish |
| --- | --- |
| Explicit bound listener, DNS SNI, installed file leaf | Exact local leaf fingerprint, hostname coverage and validity window; not client trust or a previous handshake |
| Non-TLS, missing listener or dynamic certificate | No static leaf finding; authorized exact-domain renewal history may be available separately |
| Explicit **Run local TLS check** or `jul diagnose --question tls --listen LISTEN --sni NAME --tls-check` | One pre-HTTP TCP TLS client result using system roots; no request ID or HTTP |
| Unauthenticated admin mode or missing `diagnose:tls-check` | Denied before connecting; inventory still requires only the normal `status:read` access |
| Wildcard/non-loopback bind, PROXY framing, mTLS, or ACME | No local handshake; use an authorized client from the intended vantage point instead |
| Serving generation or installed leaf changes during the check | No handshake attribution to the original target |

On a mismatch, confirm the client SNI and native listener binding before
considering rotation. To recover from a certificate change in the lab, restore
the approved pair and run `jul check`. In file-owned mode, reload as the source
owner. In managed mode, validate and separately apply a candidate pointing to the
approved pair, then verify the terminal receipt. In either case, rerun Diagnose
and a fresh client handshake. A rewrite of the files by itself is not
publication. Inspect ACME renewal history separately when the scoped event is
missing. The browser fixture does not issue or renew an ACME certificate. To
verify the real loopback DNS-01 renewal producer separately, run
`go test -race -tags acme ./internal/server -run '^TestDNS01InProcessACMEIssuanceRenewalAndRestart$'`.
It uses a disposable local CA and observes the exact domain, not an unrelated
SNI or a past client handshake. A local check
cannot speak for an outside client's trust.

## Mutual TLS walkthrough

With the same prerequisites and a disposable configuration, run:

```bash
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  --grep 'Mutual TLS Diagnose'
go test -race -tags 'grpc http3' ./internal/server ./internal/transcode ./internal/upstream \
  -run 'Test(ClientAuthHandshakeEvidence|HTTP3ClientAuthHandshakeEvidence|TranscodeSeparatesReflectionAndServingTLS|ProbeGRPCTrustMatrix)$'
```

Use `--question tls --listen LISTEN` without SNI for a listener-wide
client-authentication finding; with `--sni NAME`, only matching observations
and the separately selected server leaf are shown. No observed SNI is required
to investigate a connection that never reached HTTP. Unattributed alerts
remain unknown, and a configured stream forwarding listener does not
terminate TLS. HTTP/3 reports whether that listener is serving, degraded,
disabled, or unavailable in the build.

Use `--question backend_tls --route-id ID` for a traffic transport or
`--question backend_tls --pool NAME` for the pool's existing HTTPS health
checks. The browser lab compares CLI JSON, the API, and the embedded Console
with access logging disabled. A missing credential and an installed
certificate invalid for client authentication are different fixture conditions;
an unattributed peer alert alone identifies neither. Recent observations
belong to the serving listener/transport and are bounded to one minute.
Build-time reflection and scheduled probes are not live traffic observations.
Records from before a serving activation or without a verifiable member
are not attributed to current traffic.

Installed policy requires `status:read`, observations require
`observability:read`, and the configured expected backend name requires
`config:read`. Neither lookup opens a connection or initiates a check.

## Exact-URL cache invalidation

From the repository root, run the disposable CLI/API lab and the browser
fixtures for file-owned and managed authority:

```bash
go build -o /tmp/jul-cache-diagnose ./cmd/jul
python3 scripts/askjul-diagnose-fixture.py --jul /tmp/jul-cache-diagnose
pnpm --dir internal/admin/ui run build
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  --grep 'Cache Diagnose reviews'
```

The CLI/API lab and Console-tagged browser fixtures fill a target and an
unaffected URL, allow the target to become stale, then send an authenticated
request. The cache refuses to reuse the stale copy; the origin's replacement
is independently refused storage with `no-store`.

The browser fixture also holds a cold anonymous fill until a concurrent
authenticated range request joins it. Once the fill publishes, the range
request cannot reuse the shared response and instead receives the origin's
206. CLI, API and Console agree on `cache.reuse_refused_observed`; this
request is separate from the `cache.not_stored_observed` case.

| Evidence and grant | Handoff |
| --- | --- |
| Current request, matching access record, stable route, exact queryless URL, inspect/read grants and `cache:purge` | Native exact-URL preview only |
| Path-only sample, background refresh, missing or stale request, duplicate request ID, ambiguous route, unsupported selector | No purge handoff |
| `cache:inspect` without `cache:purge`, or purge without access to the diagnosis evidence | No diagnosis handoff; the native endpoints enforce their own grants |
| Authorization changes during a correlated read | Withhold the access-log record and purge handoff; start a fresh diagnosis |
| Changed selector or removed route | The native workflow rejects the preview token or selector |
| Changed route policy with the same stable route ID | Stale request evidence cannot offer a new invalidation handoff |

In Console, open **Review exact URL cache invalidation**, then preview the
selector. In CLI, run the `jul cache purge --preview` next check with the
same credentials and URL. Inspect the matched resources, tier counts and
node-local scope. Separately approve the native operation with its
`--preview-token` and `--idempotency-key` in CLI, or **Confirm & invalidate**
in Console. A diagnosis is not approval; invalidation does not change
the policy that refused reuse. Verify a terminal successful receipt, a
fresh target `MISS` followed by a `HIT`, and a `HIT` on the control.
The route ID validates hostname scope, not cached representation ownership.
Both browser fixtures compare the CLI with the Console's native diagnosis.
After verifying the refill and control, they publish a policy change without
renaming the route and verify that the old request can no longer offer a
handoff. The native purge contract is distinct: it re-evaluates the selector
and fences matching fills at execution.

## Exact reload and disk-source walkthrough

With Go, Node, pnpm, the Console dependencies and Playwright Chromium already
installed, run from the repository root:

```bash
pnpm --dir internal/admin/ui run build
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  --grep 'S1 Console|Reload Diagnose tracks'
```

The tests use disposable directories, generated credentials and loopback only.
They run `jul check` on the configurations, then compare the API finding with
CLI JSON and the finding rendered by the embedded Console. The provider is off.
Ports 18081, 18082, 18083 and 18090 must be free. Expect `2 passed`.

| Walkthrough | Native evidence |
| --- | --- |
| `S1 Console` | A comment-only managed apply is `no_change`. A route correction publishes, a rollback restores the old route, and a later apply restoring the first fingerprint does not make the first receipt current. An unavailable ID stays unavailable. Revoking `status:read` removes access through all three surfaces. A second restart stage supersedes the first, and restarting makes its old boot-scoped receipt stale. A staged managed route divergence is compared by API, CLI and Console; its History preview is bound to the serving target and leaves state unchanged. In file-owned mode, the same source comparison reports route equivalence and offers no managed rollback handoff. An owner-operated file reload changes the live route without creating a managed receipt. The Console can switch from a populated request diagnosis to reload. |
| `Reload Diagnose tracks` | [reload.toml](reload.toml) runs against the real coordinator, reload loop, ledger and Admin handler in a test-only Console build, with a Lean CLI. A controlled preparation failure is rejected and restores the old source; a controlled stream failure after publication leaves HTTP serving the new route. A gated reload returns `202 saved_not_live`; the new bytes are on disk while the old route still serves. Releasing preparation makes the same ID terminal `applied_live`, and the earlier degraded receipt becomes historical. Switching the Console's expected serving version discards an outstanding response for the old target. The changed route has a distinct marker and `/control` is unchanged. |

The fault hooks exist only in the Go test binary. The delayed case advances
the coordinator's wait clock separately from the real reload deadline, so
the provisional state can be checked without sleeping or making publication
depend on runner timing.

| File | Purpose |
| --- | --- |
| `lab-overlay.toml.in` | Fragment adding a JSON access-log file, a loopback admin listener on 18090 with a finite fixture-only read budget, and five RBAC principals: an admin, the diagnosis reader (`status:read` and `observability:read`), the cache reader (adds `cache:inspect`), and two negative controls holding only `status:read` or only `ask:use`. Not a standalone configuration. |
| `retry.toml` | Serving configuration for R1 and R2 (G3): `/api/` proxies to the pool `apipool`, whose first member, 18084, never listens, with one retry to 18083 |
| `pool.toml` | Operator-authored P1 change for the [verification runbook](verify-recover.md#verify-an-operator-authored-change-p1): starting from `../fixed.toml`, `/api/` moves to the pool `apipool` (dead 18084, then 18083). Diagnose never proposes it. |
| `cache.toml` | Serving configuration for the cache scenarios C1 to C18b (#804): the response cache with `decision_samples = true`; `/` proxies to 18082 uncached, `/api/` proxies to 18083 with `cache = true` and `bypass_cookies = ["session"]`, `/legacy/` is rewritten to `/api/` before it proxies to 18083, and `/api/swr/`, `/api/slow/`, `/api/sie/` and `/api/origin/` proxy to the lab upstream on 18085 (stale-while-revalidate, a slow answer, a `stale-if-error` origin that fails on its second request, and an origin that sets the `Cache-Control` named by the last path segment) |
| `ground-truth.json` | Expected native facts and the finding code for each scenario under each source profile, the expected product finding (`product`), the product negative controls, and the permission matrix |

Run the oracle from the repository root with an extracted package binary:

```bash
python3 scripts/askjul-diagnose-fixture.py --jul /absolute/path/to/jul \
  --evidence /tmp/diagnose-native.json
```

Ports 18081 to 18085 and 18090 must be free. If any has a listener, the
script stops before starting anything. It builds `server.toml` from
`../jul.toml` or `../fixed.toml` plus the overlay inside a new `0700`
directory, validates each with `jul check`, generates per-run tokens that are
never written to disk, and removes the directory unless `--keep` is given.
The overlay's 6000-requests-per-minute read budget is finite but avoids making
the fixture's combined status, log, diagnosis and cache-inspection calls
depend on runner timing; production rate-limit defaults are unchanged.
Every `JUL_*` variable and proxy setting from your shell is removed before
anything starts, so the lab never uses your `JUL_TOKEN_FILE`, `JUL_TOKEN` or
endpoint. `jul status --json` receives the reader token on stdin
(`--token-file -`). The evidence file replaces the lab path with `$LAB` and
never contains a token.

To check the reference classifier against its counterexamples without a
binary, ports or a lab directory, run:

```bash
python3 scripts/askjul-diagnose-fixture.py --self-test
```

Expected output ends with:

```text
S1-wrong-route                     tail=route.unexpected_selection     tail+marker=route.unexpected_selection     product=route.unexpected_selection
S4a-no-observation                 tail=evidence.observation_unavailable tail+marker=evidence.observation_unavailable product=evidence.observation_unavailable
S3-file-active-divergence          tail=config.file_active_divergence  tail+marker=config.file_active_divergence  product=route.unexpected_selection
S3b-after-reload                   tail=None                           tail+marker=None                           product=route.selection_observed
S2-intended-route-upstream-error   tail=upstream.error_observed        tail+marker=upstream.error_observed        product=upstream.error_observed
S4b-stale-after-restart            tail=evidence.stale_generation      tail+marker=evidence.stale_generation      product=evidence.stale_generation
R1-retry-first-fails               tail=None                           tail+marker=None                           product=route.selection_observed
R2-request-crossing-reload         tail=evidence.stale_generation      tail+marker=evidence.stale_generation      product=evidence.stale_generation
C1-cookie-bypass                   oracle=cache.bypass_observed          product=cache.bypass_observed
C2-stored-then-reused              oracle=cache.reuse_observed           product=cache.reuse_observed
C3-location-not-cached             oracle=cache.disabled                 product=cache.disabled
C4-no-cache-inspect                oracle=evidence.permission_denied     product=evidence.permission_denied
C6-other-request-bypassed          oracle=cache.stored_observed          product=cache.stored_observed
C7-never-sent                      oracle=cache.no_evidence              product=cache.no_evidence
C16-rewritten-path                 oracle=cache.stored_observed          product=cache.stored_observed
C16b-cache-path-diagnosed          oracle=evidence.ambiguous             product=evidence.ambiguous
C17-purge-during-stale-if-error    oracle=cache.no_evidence              product=cache.no_evidence
C18-origin-no-store                oracle=cache.not_stored_observed      product=cache.not_stored_observed
C18b-origin-private                oracle=cache.not_stored_observed      product=cache.not_stored_observed
C8-stale-then-refreshed            oracle=cache.reuse_observed           product=cache.reuse_observed
C10-deciding-sample-capped         oracle=cache.stored_observed          product=cache.stored_observed
C14-reload-in-flight               oracle=evidence.stale_generation      product=evidence.stale_generation
C9-shared-request-id               oracle=evidence.ambiguous             product=evidence.ambiguous
C11-get-diagnosed-as-head          oracle=evidence.ambiguous             product=evidence.ambiguous
C12-other-listener                 oracle=evidence.ambiguous             product=evidence.ambiguous
C15-no-id-other-listener           oracle=cache.no_evidence              product=cache.no_evidence
C15b-no-id-other-method            oracle=cache.no_evidence              product=cache.no_evidence
C15c-no-id-same-scope              oracle=cache.stored_observed          product=cache.stored_observed
C13-env-backed-listener            oracle=cache.stored_observed          product=cache.stored_observed
C13b-env-backed-listener-named     oracle=cache.stored_observed          product=cache.stored_observed
C16c-cache-path-no-access-log      oracle=evidence.ambiguous             product=evidence.ambiguous
C16d-rewritten-path-no-access-log  oracle=cache.stored_observed          product=cache.stored_observed
C19-escaped-path                   oracle=cache.stored_observed          product=cache.stored_observed
C20-escaped-plain-path             oracle=cache.stored_observed          product=cache.stored_observed
C21-no-cache-revalidated           oracle=cache.stored_observed          product=cache.stored_observed
C21b-no-cache-replaced-no-store    oracle=cache.not_stored_observed      product=cache.not_stored_observed
C21c-no-cache-no-store-no-id       oracle=cache.not_stored_observed      product=cache.not_stored_observed
C5-samples-off                     oracle=cache.no_evidence              product=cache.no_evidence
permissions {'anonymous_logs_tail': 401, 'reader_logs_tail': 200, 'reader_status': 200, 'reader_route_test': 403, 'admin_route_test': 200}
product controls {'target_mismatch': [200, 'target.mismatch', 0], 'status_only': [200, 'evidence.permission_denied', False], 'ask_only': [403], 'anonymous': [401], 'duplicate_request_id': [200, 'evidence.ambiguous'], 'no_request_id': [200, 'evidence.observation_unavailable', True], 'sent_before_reload': [200, 'evidence.stale_generation']}
PASS 8 route and 30 cache scenarios in 24.7s
```

Each scenario is classified twice. The `tail` column uses only the product
source, the access-log tail, which records each upstream attempt in order and
the backend whose response Jul relayed. The `tail+marker` column adds the
fixture upstreams' response marker, a lab-only independent check that must
agree with the tail. `None` means the request reached its intended target
with no finding to report. A response Jul generates itself, such as the S2
502, carries no marker and names no responder; the attempt still names the
backend that failed.

The `tail` and `tail+marker` codes come from the script's reference
classifier, the acceptance oracle for #792. The `product` column is the
finding Jul itself returns; its `route.selection_observed` is the product's
name for the oracle's `None`. For every scenario the oracle diagnoses the
request as the reader through `POST /api/v1/diagnose`, the Console's source,
and through `jul diagnose --json`. It then checks that:

- the finding matches the `product` row in `ground-truth.json`, including the
  attempts and responder it lists;
- the CLI and API findings are equal apart from `freshness.observed_at`,
  `provenance.duration_ms` and the suggested `next_check.request` (A18);
- every suggested check is a read-only native command;
- the diagnosis leaves `serving_version`, `boot_id` and the access-log tail
  unchanged (A19).

R1 serves `retry.toml` and sends two requests (`diag-r1-retry-a`, `-b`),
because round robin may start on either member; at least one must record a
failed attempt on 18084 followed by a 200 from 18083, the responder. R2 holds
a request in flight on the lab slow upstream, 18085, and reloads to a
configuration that drops the dead pool member and leaves `/slow/` unchanged.
The record carries the generation that dispatched it, which is no longer
serving, so the finding is `evidence.stale_generation` and lists its attempts
without comparing them.

The product controls cover a target that is not serving, the status-only and
`ask:use`-only principals, an anonymous call, a duplicated request ID, a
diagnosis with no request ID, and a request sent before a reload. The reader
diagnoses without `config:write`, which the route tester needs.

The cache scenarios (#804) restart Jul into `cache.toml`, because enabling
`[cache]` needs a restart, and diagnose each as the cache reader with
`question = "cache"`:

| Scenario | Request | Expected finding |
| --- | --- | --- |
| C1 | `/api/` with `Cookie: session=fixture` | `cache.bypass_observed` (`cookie_bypass`) |
| C2 | `/api/` twice: stored, then reused | `cache.reuse_observed` (`fresh_hit`, then `response_stored`, then the C1 bypass) |
| C3 | `/index.html`, an uncached location | `cache.disabled`, naming `cache = false` |
| C4 | `/api/`, diagnosed by the reader without `cache:inspect` | `evidence.permission_denied`, with the policy still shown |
| C6 | `/api/c6` stored for request A, then bypassed by request B with a cookie; A is diagnosed | `cache.stored_observed`; B's `cookie_bypass` is path-level context only |
| C7 | The C6 path, diagnosed with a request ID that was never sent | `cache.no_evidence` (`unknown`), with a copyable request |
| C16 | `/legacy/c16`, which a `break` rewrite sends to `/api/c16`, diagnosed by the path the client sent | `cache.stored_observed`; the evidence says the client sent `/legacy/c16` and the rewrite changed it to `/api/c16` |
| C16b | The C16 request ID diagnosed as `/api/c16` | `evidence.ambiguous` (`unknown`): the record says the request was sent to `/legacy/c16`, so the `/api/c16` decision is not claimed |
| C17 | `/api/sie/c17` stored with `stale-if-error`, then requested after it expires; the origin answers 503 slowly and a purge removes the entry while it waits | `cache.no_evidence` (`unknown`): the client gets the 503 with `X-Cache: MISS`; the `stale_if_error` and `revalidation_required` steps are named as context, not reuse |
| C18 | `/api/origin/no-store`, whose origin answers `Cache-Control: no-store` | `cache.not_stored_observed`, naming `response_no_store` rather than the generic `capture_not_stored` |
| C18b | `/api/origin/private`, whose origin answers `Cache-Control: private` | `cache.not_stored_observed`, naming `response_private` |
| C8 | `/api/swr/` stored, then after it expires requested again: the client gets `X-Cache: STALE` and the old body while a background refresh stores a new one | `cache.reuse_observed`; the refresh's `response_stored` is marked as background context |
| C10 | `/api/c10` stored for request A, then ten later requests reuse it; A is diagnosed | `cache.stored_observed`, with A's `response_stored` kept among the eight decisions shown |
| C14 | Access logging off; `/api/slow/c14` sent, and while the origin waits a reload changes `default_ttl`; the response is stored after the reload | `evidence.stale_generation` (`unknown`): the generation that handled the request is named, not the current one |
| C9 | Access logging off; `/api/c9` sent twice under one request ID, stored and then bypassed with a cookie | `evidence.ambiguous` (`unknown`), with both decisions shown and a request to resend with a unique ID |
| C11 | Access logging off; `/api/c11` sent as `GET` on 18081, then its ID diagnosed as `HEAD` | `evidence.ambiguous` (`unknown`); the `GET`'s `response_stored` is path-level context, not `for_request` |
| C12 | A restart adds a second listener, 18086, for the same host; `/api/c12` sent as `GET` on 18081, then its ID diagnosed with `listen = "127.0.0.1:18086"` | `evidence.ambiguous` (`unknown`); the 18081 decision is path-level context, not `for_request` |
| C15 | The C12 request diagnosed without a request ID, with `listen = "127.0.0.1:18086"` | `cache.no_evidence` (`unknown`); the 18081 decision is context only |
| C15b | The C12 request diagnosed without a request ID as `HEAD` on 18081 | `cache.no_evidence` (`unknown`); the `GET` decision is context only |
| C15c | The C12 request diagnosed without a request ID as `GET` on 18081 | `cache.stored_observed` (`likely`), from the decision that matches the method, listener and path |
| C13 | A restart writes the 18081 listener as `listen = "${env:FIXTURE_CACHE_LISTEN}"` (the lab sets it to `127.0.0.1:18081`); `/api/c13` sent, then diagnosed without `listen` | `cache.stored_observed` (`likely`), bound by the resolved address; the address is not disclosed |
| C13b | The C13 request diagnosed again with `listen = "127.0.0.1:18081"` | `cache.stored_observed` (`likely`) |
| C16c | A restart turns access logging off; `/legacy/c16c` sent, then its ID diagnosed as `/api/c16c` | `evidence.ambiguous` (`unknown`): the cache decision records the client's path, `/legacy/c16c` |
| C16d | The C16c request diagnosed as `/legacy/c16c` | `cache.stored_observed` (`likely`), bound by the client's path |
| C19 | `/api/café` sent (escaped as `/api/caf%C3%A9` on the wire), then diagnosed by its decoded path | `cache.stored_observed` (`likely`): the cache keys the escaped path, Diagnose compares the decoded one |
| C20 | `/api/page` sent as `/api/%70age`, then diagnosed as `/api/page` | `cache.stored_observed` (`likely`): every escaped spelling of a plain path is read, not only the canonical one |
| C21 | `/api/validated/c21/stored` stored, then a `Cache-Control: no-cache` request whose validation gets a replacement 200 | `cache.stored_observed` (`likely`): the synchronous validation's store is the second request's own outcome |
| C21b | The same, with the replacement marked `no-store` | `cache.not_stored_observed` (`likely`): `response_no_store` is bound to the second request |
| C21c | C21b without a request ID | `cache.not_stored_observed` (`likely`): the newest bound decision is the replacement's `no-store`, not the first request's store |
| C5 | A restart sets `decision_samples = false` (and drops the C12 listener), then a request | `cache.no_evidence`, with a copyable request |

The cache oracle classifies each decision by its stage, independently of the
product's reason table, and reads the decisions itself through
`POST /api/v1/cache/inspect`. The product finding must match the oracle code,
the serving cache policy, the newest-first decision list and the decisions
marked `for_request`, and the CLI must equal the API. Cache inspection does not
disclose request IDs, so the lab sends one request at a time and attributes
each new decision to the request sent just before it; the oracle lets only the
diagnosed request's decisions decide. A publication that follows a response
the client got from the cache (`X-Cache: HIT` or `STALE`) is attributed to the
background refresh, which never decides, and decisions from two sends under
one request ID are ambiguous. Each send also records the method and listener
it used, and only a send with the diagnosed ID, method and listener decides;
an ID whose decisions all belong to another method or listener is ambiguous. The lab upstream answers `/api/swr/` with a new
version and no validator, so the refresh stores a new body rather than
revalidating with a 304.

The `disk` question compares the configured source with a pinned serving
snapshot; it does not inspect a request record or claim what handled past
traffic. It needs `status:read` and `diagnose:disk`, not `config:write` or
`observability:read`. The source is read twice by the bounded diagnosis worker,
and a source, authority or serving change makes the result inconclusive. The
managed fixture stages route changes without publishing them, compares
virtual-host and route identity as well as the displayed selection, then
completes a diagnosis-bound History rollback. It checks the rollback's exact
terminal receipt and makes a fresh disk diagnosis against the current serving
target. The Console submits the reviewed `base_version` and diagnosis binding;
the CLI test checks that the same target and base bind both preview and
submission. In file-owned mode, a source change before owner publication
reports `route_divergent` without offering managed rollback. After owner
publication the same source reports `route_equivalent`; a later recovery
change is also observed as divergent before publication and equivalent after
the owner reloads it.
