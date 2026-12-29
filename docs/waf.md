# Web application firewall (WAF)

Jul.IA can inspect requests (and optionally responses) against
[ModSecurity](https://github.com/SpiderLabs/ModSecurity)-compatible rules and
block or merely record attacks at the edge — no separate WAF appliance. The
engine is [Coraza](https://github.com/corazawaf/coraza) (pure Go, SecLang), and
the [OWASP Core Rule Set](https://coreruleset.org/) (CRS) is **embedded in the
binary**, so a working SQLi/XSS/RCE ruleset is one flag away. Rules can also be
supplied as your own SecLang files or an inline snippet, enabled globally or per
location, and run in **block** or **detect** mode.

The WAF lives behind the `waf` build tag, so lean builds carry none of the
engine or rule-set weight.

> **Maturity:** The historical released WAF contract is GA/soaked. The later
> #630–#632 WAF operations and #633/#634 security-operations additions shipped
> as separate Beta capabilities in v2.3.1. The original GA evidence applies
> to the original contract.
> See [feature status](status.md). The WAF is off by default; turn it on per
> scope. The recommended rollout is **detect → block**.

> **Logging privacy contract:** matched-rule logs retain the rule ID, mode,
> phase, severity, and a bounded/redacted request **path**. Raw query strings and
> Coraza's macro-expanded rule message are omitted. See
> [matched-rule log privacy](#matched-rule-log-privacy) for the fields and
> privacy boundary. URI/path values never become metric labels.

## Contents

- [Build tag](#build-tag)
- [How it works](#how-it-works)
- [Configuration](#configuration)
- [Modes](#modes)
- [The OWASP Core Rule Set](#the-owasp-core-rule-set)
- [Custom rules](#custom-rules)
- [Per-location policy](#per-location-policy)
- [Rule ordering](#rule-ordering)
- [Request and response bodies](#request-and-response-bodies)
- [Metrics](#metrics)
- [Middleware ordering](#middleware-ordering)
- [Operational notes](#operational-notes)
- [Effective policy and provenance](#effective-policy-and-provenance)
- [Limitations and threat considerations](#threat-note)
- [GA status](#ga-status)

## Build tag

The WAF compiles only into builds that include the `waf` tag:

```sh
go build -tags waf ./cmd/jul        # WAF available
go build ./cmd/jul                  # lean build — no WAF
```

A lean binary still *parses* a `[waf]` config block, but it refuses to start
when the WAF is enabled rather than silently serving without protection:

```
waf: configuration enables the WAF but this binary was built without the "waf" tag
```

Build with `-tags waf` (combine with others, e.g. `-tags "console waf stream"`)
to run it. The check is performed once at startup by `waf.Check`.

## How it works

1. At startup (and on each reload that reaches `Prepare`) Jul.IA assembles a SecLang directive program
   from your policy — the embedded CRS, Jul's generated guards and defaults,
   your directive files, your inline rules, and finally the enforcement-mode
   line — and compiles it into a Coraza engine.
   A rule that fails to compile fails the reload, so a typo never leaves a
   location unprotected.
2. Each request to a location with the WAF enabled is run through the engine
   (phases 1–4: request line, request headers, request body, and — when
   `response_body_check` is set — the response). Coraza buffers the request body
   up to `request_body_limit` for inspection.
3. Before dispatching to the origin, Jul checks Coraza's transaction state
   directly for `REQBODY_PROCESSOR_ERROR`, independently of rule removal, skips or
   `allow`. A detected error fails closed with `400`, regardless of CRS
   presence, WAF block/detect mode, or inspection governor enforce/observe
   mode; an existing interruption retains its original outcome. Clean
   multipart uploads and supported partial-body policies remain available.
   Argument-count overflow alone is handled separately by the argument-limit
   guard; Coraza's broader `REQBODY_ERROR` flag covers both conditions.
   The signal is intentionally conservative: it does not distinguish storage
   failures from malformed syntax, and cannot detect failures Coraza does not
   expose. Body-size limits, argument limits and partial processing are not
   treated as parser failures by this guard.
4. If a rule **interrupts** the transaction in **block** mode, the request is
   short-circuited with the configured status (default **403**) and never
   reaches the upstream. In ordinary **detect** mode the same match is recorded
   but the request proceeds; custom runtime engine controls can change this.
5. Rules see Jul's **canonical client address** in `REMOTE_ADDR`: the transport
   peer unless the listener's
   [`client_address`](configuration.md#client-address-and-trusted-proxies)
   policy trusts that peer as a proxy. Coraza normally derives `REMOTE_ADDR`
   from `RemoteAddr` itself; Jul substitutes the canonical address through
   Coraza's transaction-options seam, so a rule behind a declared proxy matches
   the end client rather than the proxy — without mutating `RemoteAddr` and
   without forking the engine. A forwarding header from an untrusted sender is
   never consulted, so a rule cannot be evaded by asserting another address.
   The substitution also bypasses Coraza's own address split, which leaves the
   brackets on an IPv6 peer, so IPv6 rules match the same normalized form as
   IPv4 ones.

   The **connection port is reported as `0`**. An address asserted by a proxy
   has no port on the connection Jul actually accepted, and reporting the
   proxy's port beside the client's address would be a value a rule could match
   on and be wrong about. A rule that inspects `REMOTE_PORT` will therefore see
   `0` for every request on a listener with a trusted-proxy policy.
6. Every matched rule that logs is reported to metrics and structured-log
   hooks. The metric keeps only bounded action/rule labels. The structured warning
   records `rule_id`, `mode`, `phase`, `severity`, a bounded/redacted `path`, and
   `query_omitted`; it never records the raw query or Coraza's macro-expanded
   matched-rule message.

## Configuration

The WAF is configured under `[waf]` for a process-wide default, and can be
overridden per location with `[servers.locations.waf]`. The smallest useful
configuration turns on the embedded CRS:

```toml
[waf]
enabled = true
crs_enabled = true        # load the embedded OWASP Core Rule Set
mode = "block"            # block (default) | detect
```

The full set of keys (identical for the global block and a per-location
override):

| Key | Type | Default | Description |
| --- | ---- | ------- | ----------- |
| `enabled` | bool | `false` | Turn the firewall on for the scope it appears in |
| `mode` | string | `block` | `block` or normally non-blocking `detect`; runtime rule-engine controls can override it |
| `block_status` | int | `403` | HTTP status returned when a request is blocked in `block` mode. A rule may still set its own status |
| `crs_enabled` | bool | `false` | Load the embedded OWASP Core Rule Set (no external files needed) |
| `paranoia` | int | `1` | CRS paranoia level `1`–`4` (only with `crs_enabled`). Higher catches more, with more false positives |
| `blocking_paranoia` | int | `paranoia`, otherwise CRS default | CRS blocking level `1`–`4`; cannot conflict with legacy `paranoia` |
| `detection_paranoia` | int | effective blocking level | CRS detection level `1`–`4`, at least the blocking level |
| `exceptions` | array | empty | Structured, reviewable narrow rule or target exceptions |
| `directives_files` | string list | — | SecLang rule files to `Include`, in order, before the inline rules |
| `inline_rules` | string | — | A SecLang snippet appended last — handy for small tuning/allow-list rules |
| `request_body_limit` | size | `128kb` | Request-body inspection threshold (e.g. `1mb`); in block mode with the default Reject action, a body reaching or exceeding it is rejected with `413` |
| `response_body_check` | bool | `false` | Inspect `text/plain`, `text/html` and `text/xml` response bodies (phase 4), with or without CRS. `false` turns response-body inspection off, including the CRS recommended default. Rule directives can override either way. Adds latency + memory |

At least one rule source — `crs_enabled`, a `directives_files` entry, or
`inline_rules` — must be present when `enabled` is set; otherwise the config is
rejected at validation.

## Modes

- **`block`** (default) — when a rule interrupts the transaction, Jul.IA returns
  `block_status` (403 unless a rule sets its own status) and the request never
  reaches the upstream. Compiles to `SecRuleEngine On`.
- **`detect`** — compiles to `SecRuleEngine DetectionOnly`: ordinarily rules
  evaluate and matches are recorded without blocking. Use it to measure false
  positives before switching to `block`, but review custom runtime controls
  and body-read failures as described below.

The mode line is always written **last** in the assembled program, so it wins
over any static `SecRuleEngine` directive an included rule file might set.
A rule's per-transaction `ctl:ruleEngine=On` can still enable blocking in
`detect` mode; review inline and external rules before relying on observation
only. Read or processing failures can also reject a request in either mode.

## The OWASP Core Rule Set

With `crs_enabled = true` the CRS ships **inside the binary** (via
`coraza-coreruleset`) — there is nothing to download or mount. Jul.IA includes,
in order, the recommended Coraza base config, the CRS setup, an optional
paranoia override, and then the rules:

```
Include @coraza.conf-recommended
SecRuleUpdateTargetById 200002 "!REQBODY_ERROR|REQBODY_PROCESSOR_ERROR"
Include @crs-setup.conf.example
SecAction "id:900000,phase:1,nolog,pass,t:none,setvar:tx.blocking_paranoia_level=N,setvar:tx.detection_paranoia_level=N"
Include @owasp_crs/*.conf
SecRule ARGUMENTS_LIMIT_REACHED "@eq 1" "id:900001,phase:2,deny,status:413,log,…"
```

The last line is Jul's **argument-limit guard** (see
[Request and response bodies](#request-and-response-bodies)).

`paranoia` (1–4) sets both the blocking and detection paranoia levels. Level 1
is the default and the most production-safe; raising it catches more subtle
attacks at the cost of more false positives, which is why the recommended path
is to raise paranoia in `detect` mode first.

### `block_status` and the CRS

Custom `block_status` (for example `block_status = 451`) is injected via a
leading `SecDefaultAction` so that rules without an explicit `status:` action
inherit it.  When the CRS is loaded (`crs_enabled = true`) the embedded
`@crs-setup.conf.example` also defines `SecDefaultAction` for each phase.
Because Coraza does **not** allow the same phase to be declared twice, Jul.IA
does **not** emit its own `SecDefaultAction` when `crs_enabled = true`.  As a
result CRS-triggered anomaly blocks use the status configured by the CRS setup
(403 by default) rather than `block_status`.

If you need a custom block status with the CRS, either:
1. Apply a post-files override such as `SecDefaultAction` in `inline_rules`, or
2. Set up a per-rule `status:` action inside a custom `directives_files` entry.

## Custom rules

Bring your own SecLang rules with `directives_files` (paths on disk) and/or
`inline_rules` (a snippet in the config). Either can be used **with or without**
the CRS:

```toml
[waf]
enabled = true
mode = "block"
directives_files = ["/etc/jul/waf/site-rules.conf"]
inline_rules = """
SecRule REQUEST_HEADERS:User-Agent "@contains sqlmap" \
  "id:100001,phase:1,deny,status:403,log,msg:'blocked scanner'"
"""
```

External files read by the rule parser (including files reached through
`Include` or file-backed operators) are limited to 16 MiB each. A larger file
fails startup or reload; on reload, the previous compiled policy keeps serving.

When upgrading to [Coraza 3.9](https://github.com/corazawaf/coraza/releases/tag/v3.9.0),
re-run fixtures for custom rules and upload routes. `REQUEST_URI` now decodes
percent escapes once; use `REQUEST_URI_RAW` to match the wire spelling and review
existing `t:urlDecode` transforms. `@rx` anchors match the whole value by default;
use `(?m)` for line anchors. Multipart parsing is stricter, and Coraza defaults
to 100 uploaded file parts per request (`SecUploadFileLimit`). This is not an
aggregate temporary-file or disk quota. With `SecAuditEngine RelevantOnly`,
a rule that marks the transaction for audit logging can produce a record even
when the status does not match `SecAuditLogRelevantStatus`.

> **Tip:** add the `log` action to inline rules you want surfaced in
> `jul_waf_events_total` and the logs — only rules that log fire the event hook
> (CRS rules log by default).

## Per-location policy

A `[servers.locations.waf]` block overrides the global policy for that location;
locations without one inherit the global `[waf]` (when it is enabled). This lets
you run the CRS site-wide but, say, switch an upload endpoint to a higher body
limit or relax a noisy API to detect mode:

```toml
[waf]
enabled = true
crs_enabled = true
mode = "block"

[[servers]]
listen = "0.0.0.0:443"

  # Inherits the global block-mode CRS.
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://127.0.0.1:9000"

  # Larger bodies allowed and only observed, not blocked.
  [[servers.locations]]
  match = { type = "prefix", path = "/api/upload" }
  proxy_pass = "http://127.0.0.1:9001"

    [servers.locations.waf]
    enabled = true
    crs_enabled = true
    mode = "detect"
    request_body_limit = "8mb"
```

A location override replaces the global policy for that location wholesale.
Repeat the rule sources that the override should keep. To turn the WAF off
for one intended location, set `enabled = false` in that location's
`[servers.locations.waf]` block. An absent override inherits the global
policy. After applying any change, confirm both the intended location and
its siblings in [effective policy and provenance](#effective-policy-and-provenance).

### In the console

The Security panel discloses per-location overrides explicitly: it lists each
location that defines its own `[servers.locations.waf]` (with its mode and CRS
state). The WAF edit button is labelled **Edit global** because the guided
*global* editor seeds from and writes only the global `[waf]`.

Each listed override has its own **Edit** action that opens a guided per-location
editor. It controls the three knobs the panel discloses — enabled, mode
(block/detect) and the embedded CRS — and applies the change through structured
patch operations (`location_waf_set` / `location_waf_clear`) rather than splicing
nested TOML, so the edit lands on exactly one location and is reviewed as a diff
before it is applied. Advanced fields an override may carry (`block_status`,
`paranoia`, `directives_files`, `inline_rules`, body inspection) are **preserved**
— the editor never clears rules it does not display. **Clear override** removes
the per-location block so the location inherits the global policy again.

A route that still inherits the global policy can gain an override from the
**route detail** drawer (Routes → a route): its quick edits offer **Add WAF
override** (seeded detect-first), and a route that already overrides offers **Edit
WAF override**. Use the raw TOML editor for the advanced fields above. See
[console.md](console.md#web-application-firewall-waf).

## Rule ordering

The SecLang program is assembled deterministically:

1. the embedded CRS (recommended base → setup → optional paranoia → rules), when
   `crs_enabled`, followed by the generated argument-limit guard (rule
   `900001`);
2. Jul's response-inspection default from `response_body_check`
   (`SecResponseBodyAccess On|Off`, `SecResponseBodyMimeTypesClear`, then
   `SecResponseBodyMimeType text/plain text/html text/xml`);
3. each `directives_files` entry, in order;
4. the `inline_rules` snippet;
5. the enforcement-mode line (`SecRuleEngine On`/`DetectionOnly`), last.

Because your files and inline rules come **after** the CRS and Jul's defaults,
they can tune or disable specific CRS rules (e.g. `SecRuleRemoveById`) and
deliberately override response inspection. Jul sets response inspection with
directives, not Coraza's Go configuration options, because those options are
applied after every directive and would silently override yours. The final mode line wins
over static directives, not per-transaction `ctl:ruleEngine` actions.

## Request and response bodies

- **WebSocket Extended CONNECT** authorizes the HTTP/2 or HTTP/3 handshake
  without reading its live request stream. Request phases still run, with an
  empty representation body, and response-header policy can deny the handshake.
  Once the successful handshake is authorized, WebSocket frames bypass HTTP
  body inspection and buffering, even with request/response body access enabled.
  Ordinary rejected HTTP responses retain their normal inspection behavior.
- **Request bodies** are read and inspected up to `request_body_limit` (128 KiB
  by default) before the action. In block mode with the default Reject action,
  a body **reaching or exceeding** the threshold is **rejected with `413`**.
  Set that threshold strictly above the largest body the route must accept
  (uploads included), balancing memory use; `jul lint` warns when it is below
  the route's `client_max_body_size`. Ordinary detect mode forwards an oversized
  body after partial inspection; a custom `SecRequestBodyLimitAction
  ProcessPartial` can also permit this in block mode.
- **Native gRPC does not fit behind the WAF.** Buffering before the action can
  stall client and bidirectional gRPC streams or hit the body limit, and CRS
  rule 920420 rejects the `application/grpc` content type in block mode. Turn
  the WAF off for `grpc = true` routes
  (`[servers.locations.waf] enabled = false`) or expose the service through
  `grpc_transcode`, whose JSON the WAF can inspect; `jul lint` warns otherwise.
  WebSocket upgrades and streamed (e.g. SSE) responses pass through normally.
- **Response bodies** are inspected when `response_body_check = true`, with or
  without CRS, for `text/plain`, `text/html` and `text/xml` only. This is the
  engine's recommended selection: the text documents CRS outbound rules (for
  example data-leakage detection) target. JSON, binary, streamed types such as
  `text/event-stream`, and every other type pass through uninspected.
  Inspection buffers an eligible response up to the engine's 512 KiB response
  limit and then processes the rest partially, so it adds latency and memory.
  With `response_body_check = false` (the default) response bodies are not
  buffered or inspected, including with CRS; response headers (phase 3) and
  all request phases still are. Rule directives override the field
  deliberately, because they come later. Starting with Coraza v3.8.2,
  `SecResponseBodyMimeType` adds to the current list instead of replacing it.
  If your existing directives were meant to replace the list, put
  `SecResponseBodyMimeTypesClear` before the MIME types you want:

  ```toml
  [waf]
  response_body_check = true
  # Inspect JSON instead of the default text types:
  inline_rules = '''
  SecResponseBodyMimeTypesClear
  SecResponseBodyMimeType application/json
  '''
  # Or keep the field but turn access off: "SecResponseBodyAccess Off"
  # Or select nothing: "SecResponseBodyMimeTypesClear"
  ```

  The effective policy reports the compiled result, not the field
  ([Effective policy](#effective-policy-and-provenance)). A request-specific
  `ctl:responseBodyAccess` action can still change one transaction and is not
  reported.
- **Arguments beyond `SecArgumentsLimit` fail closed with CRS.** The engine
  stops collecting arguments at `SecArgumentsLimit` (1000 by default, counted
  separately for query, body and path arguments), and CRS would not see an
  argument after that point. Coraza 3.9 also counts multipart form fields and
  XML values. With `crs_enabled = true` Jul adds rule `900001`
  after the CRS: a request whose argument collection reached the limit
  (1,001 or more body arguments with the default) is **rejected with `413`**
  in block mode before it reaches the upstream or the cache, and recorded
  without blocking in detect mode. This is separate from the
  `request_body_limit` byte threshold; the investigation outcome is
  `interrupted_request` attributed to generated rule `900001`, not
  `rejected_body_limit`. The guard follows a `SecArgumentsLimit` you set in
  your rules. Raise that limit, rather than removing the guard, when a route
  legitimately needs more arguments. Removing the guard deliberately
  (`SecRuleRemoveById 900001`) restores partial inspection of large requests
  and is shown in the effective policy. Without CRS, policies are entirely
  your own rules and Jul adds no guard.

  **Retiring the interim guard.** Before this fix, `docs/waf.md` told operators
  to add `SecRule ARGUMENTS_LIMIT_REACHED "@eq 1" "id:1695190,…"` to CRS
  locations ([#697](https://github.com/victornife/jul/issues/697)). It still
  compiles alongside rule `900001`, which runs first and is the rule that
  rejects. Delete the interim rule from `inline_rules` or your rule file when
  you upgrade; keep it only if you also remove `900001`.

  **Published packages.** Released packages up to and including the current
  release predate both fixes. On them, add the interim `1695190` guard to every
  CRS location and, where `response_body_check = false` must hold with CRS, add
  `SecResponseBodyAccess Off` to `inline_rules`.
- **Bodies above 128 KiB spill to temporary files.** With CRS and a larger
  `request_body_limit`, Coraza copies the buffered body and subsequent bytes to the OS
  temporary directory (`TMPDIR` on Unix, `TMP`/`TEMP` on Windows) for the
  duration of the request. Multipart uploads can also create temporary files.
  On `tmpfs` this counts as memory.

  Operators can place the process temporary directory on a dedicated,
  access-restricted filesystem with externally enforced byte and inode limits.
  Set the temporary-directory environment before starting Jul and verify that
  the service can write to the intended mount in its own filesystem namespace.
  The directory applies to the whole process, not only WAF inspection.
  Coraza's `SecUploadDir` can direct multipart files elsewhere; review all
  effective rules and ensure that destination is also isolated. Keep both
  temporary and upload directories outside any served static roots.
  `PrivateTmp=yes` isolates a systemd service's temporary directory but does
  not itself impose byte or inode quotas. A full temporary filesystem can
  affect other process operations; size and monitor it accordingly.

  This is physical containment, **not** Jul's inspection spool quota: it does
  not provide per-file ownership, cleanup-debt accounting, or reliable rejection
  of every Coraza storage failure before forwarding. It does not complete
  [I3b](https://github.com/victornife/jul/issues/713) or A19. Choose a disk-backed
  filesystem where tmpfs memory pressure is unacceptable.

### Sizing and concurrency

On this source tree, WAF work shares the process-wide
[inspection governor](plugins.md#inspection-governor), including its byte and
evaluation controls; observe mode records ordinary refusals without enforcing
them. WAF-state charges are calibrated estimates, not a whole-process memory
bound. WAF runs before upstream admission, on cache hits and on routes without
an upstream, and Coraza can keep evaluating after its client disconnects. The
[#695 assessment](reviews/2026-11-09-695-waf-wasm-resource-assessment.md)
measured one 2 vCPU / 768 MiB envelope (CRS 4.25, block mode). It recorded:

- an idle baseline of about 90 MiB;
- about 3–4 MiB per concurrent 16 KiB string-field JSON request, and about
  106–114 ms of CPU per request (about 18 requests/s on 2 vCPUs);
- about 18–19 MiB per concurrent 256 KiB request;
- about 90 MiB per concurrent many-field JSON request (about 742 arguments).
  Eight concurrent requests exceeded 768 MiB, and the kernel OOM-killed the process.

These are observations for that envelope, not capacity guarantees. Size memory
as **peak concurrent inspected requests × per-request working set**, plus the
baseline. Then bound concurrency where you can:

- `[rate_limit] max_conns`: per listener, counting H1 and QUIC connections;
  it does not cap H2/H3 streams.
- Rate limits.
- A small `request_body_limit`.
- An external connection or stream limit in front of Jul for H2/H3 fan-out.

Upstream admission protects origins, not inspection.

These limits interact with the global request body limit (Y1-03) and with
compression: the WAF runs **before** response compression so it inspects the
uncompressed body.

## Metrics

| Metric | Type | Labels | Meaning |
| ------ | ---- | ------ | ------- |
| `jul_waf_events_total` | counter | `action`, `rule` | A rule that logs matched. `action` is the configured policy mode (`block` or `detect`); `rule` is the matched rule ID |
| `jul_waf_transactions_total` | counter | `mode`, `outcome` | Final outcome of each WAF-inspected HTTP transaction: `clean`, `matched_observed`, `interrupted_request`, `interrupted_response`, `rejected_body_limit`, `inspection_error`, or `inspection_refused` |
| `jul_waf_investigation_events_total` | counter | `result` | Bounded WAF investigation buffer collection events: `recorded`, `truncated`, `dropped`, or `sampled_out` |

`jul_waf_events_total` reflects **logged rule matches** (standard ModSecurity
behaviour) — CRS rules log by default; raw inline rules need an explicit `,log`
action to be counted. A logged match is **not** identical to a blocked request:
in `block` mode, a single transaction can match multiple CRS scoring rules or
match a non-disruptive/below-threshold rule without being interrupted, while a
disruptive `nolog` rule or a request-body limit rejection (`413`) interrupts a
transaction without firing `jul_waf_events_total`.

Use `jul_waf_transactions_total` to measure actual transaction outcomes and
inspected request volume. When the WAF interrupts a request or response before
headers are flushed, Jul emits an opaque server-owned support reference header
(`X-Jul-WAF-Event: wev_<32-hex>`) that correlates the rejection with the bounded
in-memory investigation buffer without exposing rule IDs or policy digests.
Client-supplied `X-Request-ID` values remain untrusted correlation hints, and
`X-Jul-WAF-Event` is never stored in or replayed from the response cache.

## Middleware ordering

When several per-location features are active, the WAF runs **after**
authentication and rate limiting and **before** the upstream/global compression.
The request flow, outer → inner, is:

```
plugins → client-cert → auth → rate-limit → WAF → action (proxy/static/…)
```

Running after auth means unauthenticated traffic is rejected before it reaches
the (more expensive) rule engine; running before compression means the WAF sees
the original, uncompressed request and response bodies.

## Operational notes

- **Reload-safe.** The WAF policy is compiled on startup and on every reload
  that reaches `Prepare`; a proven semantic no-op retains the current engine. A
  policy with `directives_files`, or whose `inline_rules` include or load a file
  (`Include`, `@pmFromFile`/`@pmf`, `@ipMatchFromFile`/`@ipMatchF`,
  `@validateSchema`), is never treated as a no-op, so a reload always recompiles
  it and picks up an in-place file edit. Every route that inherits the global
  policy shares one compiled engine per generation.
  A
  rule that fails to compile fails the reload with an error, so a bad rule never
  silently disables protection — the previous good configuration keeps serving.
  Each prepared reload compiles a fresh Coraza engine and drops the previous one; that
  build-drop cycle is proven **leak-free** (flat goroutines, bounded heap) under
  sustained reconfiguration churn by the `TestWAFReloadChurnNoLeak` lane — see the
  [reload-churn evidence](soak-evidence.md#2026-07-09--waf-reload-churn-leakstability-validation-local-windows-aux-06-50)
  and rerun locally with `make waf-churn`.
- **Embedded CRS, no external assets.** With `crs_enabled` the rule set is
  compiled into the binary; there is nothing to ship or mount alongside it. The
  CRS version is whatever the build pinned (see `go.mod`) and is reported by
  the Console from the embedded rule set itself (see below). Jul never updates
  the rule set online: a CRS upgrade is a Jul release.
- **Detect first.** Roll a new ruleset (or a paranoia bump) out in `detect` mode,
  watch `jul_waf_events_total` and the `waf rule matched` logs for false
  positives, tune with `SecRuleRemoveById`/allow-list rules, then switch to
  `block`. The log intentionally omits query values and macro-expanded match
  messages; reproduce a request in a controlled environment when deeper payload
  inspection is required.
- **Console.** The Console **Status** and **Security** panels report *Web
  application firewall (WAF)* with the active mode and how many locations it
  covers, so you can confirm enforcement at a glance.

## Effective policy and provenance

This visibility is Beta/merged on post-v2.0.0 `main` and requires the `waf`
build tag (`console` as well for the Security panel). It is absent from the
stable v2.0.0 release, although its base WAF is GA there.

`GET /api/security` (`status:read`) carries `waf_effective`, and the Security
panel renders it as **Serving WAF policy** (#440). It answers "what is this
serving generation actually enforcing?" from the compiled engines, recorded
when the generation was prepared and published with it — it is never
reconstructed from the on-disk configuration, so a staged, failed, aborted or
not-yet-reloaded candidate never appears active.

| Field | Source |
| --- | --- |
| `generation`, `compiled_at` | the serving handler generation and when its policies were compiled |
| `compiled`, `engine_version` | whether the binary links Coraza (the `waf` tag), and its module version from build info when present |
| `embedded_crs_version` | read from the embedded rule set's own `SecComponentSignature "OWASP_CRS/…"`, i.e. what the binary actually embeds; `""` without the `waf` tag |
| route coverage | routes inheriting the global policy, with their own override, turned off by an override, and not inspected at all |
| `policy_digest` | context-keyed `ev1:<128-bit context id>:<256-bit tag>` HMAC-SHA-256 digest (`waf-compiled-policy-v1`) over the complete compiled policy inputs |
| `evaluation` | serving policy fixture evaluation state (`unrun`, `verified`, `stale`, `failed`, `unknown`), fixtures passed/total, false positives, false negatives, evaluated timestamp, and staleness reason |
| `global`, `overrides[].policy` | one summary per compiled policy: mode, block status, CRS version, paranoia (flagged when it is the CRS default), request-body limit, compiled argument limit and whether the argument-limit guard is active, compiled response-body access and MIME selection (and whether rule directives overrode `response_body_check`), rule-file and rule counts, content identity |

**Resolved server-side.** Inheritance is resolved before the Console sees it:
an override replaces the global policy for its route, a disabled override is
reported as such, and `request_body_limit_bytes` is authoritative because Jul
applies it after the rule directives. The response-body limit is left to the
engine and to any `SecResponseBodyLimit` in your rules (Coraza and the CRS
recommended config both default it to 512 KiB), so it is reported as "not
reported" rather than guessed. A paranoia level is what Jul set; a post-CRS
rule file can still change the CRS variables.

**Source classes.** Compiled rules (`SecRule`, `SecAction`, `SecMarker`) are
counted by where the parser read them: `embedded` (the CRS and Coraza
configuration shipped in the binary), `external` (files on disk), `inline`
(`inline_rules`), and `generated` (Jul's own paranoia `SecAction`, structured
exceptions and argument-limit guard `900001`). The guard is counted as
generated even after `SecRuleRemoveById 900001`; `argument_limit_guard` reports
whether it is active.

**Compiled response and argument settings.** `response_body_inspection`,
`response_body_mime_types` and `argument_limit` are read from the compiled
engine after every directive, so a `SecResponseBodyAccess`,
`SecResponseBodyMimeType` or `SecArgumentsLimit` in your rules is reflected.
`response_body_operator_override` is true when your directives changed the
result of `response_body_check`. Access applies only to the listed MIME types;
the MIME list is bounded to 16 entries in the report. A Jul upgrade that
changes generated directives changes `policy_digest`, so an earlier
evaluation becomes stale.

**Content identity.** Rule files, the files they include and operator data
files (`@pmFromFile`, `@ipMatchFromFile`, …) are read through a recording
filesystem: each file is read once, hashed, and the parser is served exactly
the hashed bytes, so there is no hash-then-reread window. `external_files` is
the number of distinct files read and `external_digest` is a context-keyed
`ev1:<128-bit context id>:<256-bit tag>` HMAC-SHA-256 digest (domain
`waf-external-source` under the server's private [effective-version context](effective-versions.md), #649)
over the per-file digests in read order. The same path with changed bytes
therefore yields a new digest after the next reload, and equality is preserved
across reloads and restarts under the same key without exposing an unkeyed
offline dictionary verifier to `status:read` callers; a file that no longer
compiles fails the reload before Publish and the serving projection keeps the
previous generation. Private in-memory content-change detection (`Firewall.SourceChanged`)
is kept separate from the public identifier. The recorder property is fuzzed:
`go test -tags waf -run='^$' -fuzz='^FuzzSourceRecorderServesHashedBytes$' -fuzztime=30s ./internal/waf`.

On Windows, reference a data file from a rule file by a path relative to that
rule file (`@pmFromFile bad-words.data`): Coraza treats only `/`-rooted paths
as absolute, so a drive-letter path such as `C:/rules/bad-words.data` is joined
onto the rule file's directory and fails to load.

**Bounded and secret-safe.** No rule file path, rule text, rule message or
matched data appears in `waf_effective`. The configuration projection
(`waf_directives_files`, `waf_inline_rules`, `location_wafs`) is unchanged and
remains the editor's seed. This is visibility and disposable-fixture evaluation
only: there is no rule feed, online CRS update, marketplace or arbitrary rule
editor.

### Policy evaluation, promotion and exact asset recovery (#630)

Before or after activating a WAF policy change, operators can evaluate the
compiled policy against a versioned synthetic fixture pack (`jul-waf-fixtures-v1`,
see [examples/waf-policy/](../examples/waf-policy/README.md)) and record a
reproducible policy manifest (`jul-waf-manifest-v1`):

### Evaluate a suspected false positive from Diagnose

When an operator recognizes a benign application request, use the Jul-issued
event ID to diagnose the recorded WAF outcome. The handoff is context only:
it contains the event ID, the keyed compiled policy identity, the serving
target and the evaluation scope. It does not export request data, replay the
request, suggest an exception, or write a policy.

| Evidence or intent | Result |
| --- | --- |
| Current rule match or interruption on the global policy or a stable override route; operator explicitly classifies the request as benign | Export a short-lived context for native local evaluation. |
| Missing, superseded, ambiguous, truncated or expired event; changed target or policy; override without a stable route ID | Refuse. Obtain a new exact finding. |
| Inspection refusal, body-limit rejection, or engine error | No false-positive evaluation handoff. Use the Diagnose next check. |
| Build lacks WAF or caller lacks `status:read`, `observability:read`, or `config:write` | Do not export. |

In **Operations → Diagnose**, classify the event with the checkbox and export the
displayed JSON. The CLI uses the same read-only endpoint:

```bash
jul diagnose --question waf --event-id "$event" --json > finding.json
jul propose --diagnosis-file finding.json --recipe waf_evaluation \
  --classify-benign --json | jq '.evaluation_context' > waf-context.json
jul waf evaluate -config jul.toml -version-key-file /path/to/node-version.key \
  -diagnosis-context waf-context.json -fixtures benign-fixtures.json -json
```

Use the intended admin endpoint and operator credentials for the remote
commands. Run the evaluator locally with the exact config and protected node
version key; never export the key with the review. Provide your own synthetic
fixture pack. The evaluator verifies the context's node-keyed binding, the
effective configuration and the exact compiled policy before running the pack
against synthetic traffic. It does
not contact the live listener, and `-scope` cannot override the reviewed
selector. Review the outcome separately before authoring any policy change.

Run the disposable tagged real-server fixture from `internal/admin/ui` with
`npx playwright test --project=diagnose-real-server --grep 'Diagnose never shows a resolved secret' --workers=1`.
Set `JUL_DIAGNOSE_NO_WAF=1` to exercise the capability-absent build.

### Verify a policy change and exact recovery

For an exact **pre-origin WAF rule interruption** on a stable `route_id`, the
evaluation context also binds the original authority, activation, effective
route selector, compiled assets, and a keyed identity of the denying rule.
Start native evaluation within two minutes of the event. Request or trace IDs, unrelated 403s, body limits,
admission refusals, response-phase interruptions, and detect-only matches
cannot establish this before-state. Eligible response-phase or detect-only
events can still use the separate evaluation handoff above.
Diagnose distinguishes policy decisions from parse, size and inspection
guards and records the engine mode at the transaction's native phase
boundaries, not just the declared policy mode. Review requires a uniquely
attributed direct request-rule denial or a bound embedded CRS inbound
anomaly-score decision. A CRS binding includes the ordered native match path,
matched field keys (not values), and final score under the exact policy, not
just the shared blocking rule. Field keys are not disclosed by the binding.
Ambiguous matches, other aggregate decisions, and missing native evidence
cannot prove exact verification.

1. Keep a protected copy of the original TOML and external rule/data files.
   Save a native manifest for the context's evaluation scope. Keep the
   manifest local; it includes paths and raw file hashes.
2. Author a separate candidate and your own synthetic fixture pack. Include
   a benign case that is interrupted by the same rule or CRS match path under the exact baseline
   and passes under the candidate, and a separate protection case
   interrupted before dispatch by both. Use harmless test-only markers,
   not captured application traffic. Review fixture files are limited to 256 KiB.
   For the live verification handoff, use distinct controls where
   the engine remains enforcing. Jul compares their method, HTTP version
   (the evaluator uses HTTP/1.1), Host, evaluated request target (including
   query) and single-valued headers at the WAF boundary using the node's
   private key. For body-dependent controls, Jul also compares the exact
   bytes of the fully buffered body, up to 64 KiB with a known content length.
   A policy denial during request headers binds only the request head and
   declared length; Jul does not read the body to prove that denial.
   The passing exchange must independently match the full inspected body.
   Use a protection fixture with the same inspected input under both policies.
   Chunked, partial, or uninspected bodies cannot prove a full match. Generated Jul correlation and WAF
   support headers and peer metadata are not compared; no captured inputs
   appear in the artifact. Keep client-added headers consistent with the
   fixtures, including headers like `Connection` for HTTP/1.1. An unsupported
   or mismatched input cannot count as the reviewed control. The original
   interrupted transaction is not replayed; only its native denial identity,
   not its request inputs, is compared with the synthetic case.

   ```sh
   jul waf manifest -config original.toml -scope "$scope" -out original-manifest.json
   jul waf evaluate -config candidate.toml -baseline original.toml \
     -diagnosis-context waf-context.json -fixtures synthetic-fixtures.json \
     -verification-review-out review.json -json
   ```

   Run both commands locally with the protected node version key (see below).
   The 24-hour review binds the native evaluation to the before-state and to
   the exact candidate config, compiled policy and assets. It does not authorize
   publication or prove live behavior.
3. Review and publish separately. With managed authority, use native
   configuration preview/apply and keep the terminal apply ID. With file
   authority, the file owner publishes and reloads the reviewed source; supply
   the resulting activation rather than a managed receipt. A rejected,
   staged, superseded or out-of-order publication is not a successful check.
   Let the native file watcher publish an atomic file replacement; do not
   also signal a second reload for the same file change.
4. From an independent client, send fresh benign, protection and sibling
   requests after publication; add `X-Jul-WAF-Observation: 1` to each. Inspect
   their actual responses and confirm independently which origins received
   them. The protection control must not reach the origin. The sibling must
   have a different stable route ID and its own current observation. It can
   have no WAF policy (for example, when only the affected route has an
   override), but this never substitutes for enforced affected-route controls.
   The operator selects the sibling separately; the signed evaluator review
   binds only the benign and protection inputs.
   Copy the opaque `wob_…` reference from each response's
   `X-Jul-WAF-Observation` header. The opted-in WAF strips the selector before
   inspection and forwarding; the observation does not influence policy.
   For positive origin proof, both success routes need a direct HTTP(S)
   backend or a static named upstream pool with up to 64 members. Jul checks the exact
   configured logical pool and that the responding backend is one of its
   configured members. This does not pin a specific pool member or a physical
   DNS destination. Cache hits or local responses do not prove an origin
   response, and a header alone does not prove evidence was retained.
5. In **Operations → Diagnose**, select **Is the reviewed WAF policy change
   or recovery verified?** Paste the signed review, publication receipt or
   file activation, and the three observations with their expected statuses.
   The CLI and authorized API read the same postconditions without replaying
   any requests. For a managed publication, for example:

   ```sh
   jq -n --slurpfile review review.json \
     --arg apply "$apply_id" --arg benign "$benign_observation" \
     --arg protection "$protection_observation" --arg sibling "$sibling_observation" \
     --arg sibling_route "$sibling_route_id" \
     '{review:$review[0],apply_id:$apply,benign_observation:$benign,
       protection_observation:$protection,sibling_observation:$sibling,
       sibling_route_id:$sibling_route,expected_benign_status:200,expected_sibling_status:200}' \
     > verification.json
   jul diagnose --question waf_verify --waf-verification-file verification.json --json
   ```

   For a file-owned deployment use the numeric `activation` instead of
   `apply_id`; if unknown, read a partial verification and use its reported
   current activation. API clients post `{"question":"waf_verify","waf_verification":{…}}`
   to `/api/v1/diagnose`, with `verification.json` as the inner object.
   Reads need `status:read` and `observability:read`; context export
   additionally needs `config:write`. Diagnose does not grant publication or
   asset access. `waf.live_verified` requires all three observations, not only
   a synthetic evaluation pass and a matching installed policy.

To verify **exact recovery**, restore the actual original files, then use
managed History/`jul rollback` or the file owner's native reload. After it is
serving, use the native asset verifier with the saved manifest and review:

```sh
jul waf verify-assets -config original.toml -manifest original-manifest.json \
  -verification-review review.json -verification-proof-out asset-proof.json -json
```

Send three **new** controls; the old benign fixture must again be interrupted
by the original rule before dispatch, the separate protection control must
still be interrupted, and the sibling must still reach its origin. Select **Verify exact recovery**
in the Console, or add `recovery: true` and `assets` (the redacted proof JSON)
to the verification references. For managed deployments use the rollback ID
as `apply_id` and the candidate's receipt as `promotion_apply_id`. For
file-owned deployments use the exact consecutive restored `activation` and no
receipt IDs. Both authorities require an uninterrupted sequence from the
reviewed baseline to the signed candidate and then the restored policy.
The previous native activation must have installed the reviewed route at the
same listener and effective selector under the reviewed WAF scope, with the
compiled candidate and deployment-resolved asset set. A matching source or
global policy alone does not prove the route was served under it. Jul retains
one predecessor proof per configured protected stable route.
Run the verifier in the deployment's asset resolution context, including its
working directory for relative paths. A
byte-identical copy at a different resolved path cannot certify deployment
assets. A compiled policy with positively no external assets instead reports
`no_external_assets`; missing provenance is not equivalent. The asset proof
requires the entire check, including its first read, to occur after restoration.
It expires two minutes after the check began. Diagnose rechecks the restored
policy's recorded external files against the installed paths and bytes, so a
later edit at the same path invalidates recovery even while the proof is fresh.
Diagnose streams the files through SHA-256 without retaining their contents.
This check permits the native 16 MiB file limit plus one growth-check byte per
file. The remaining diagnosis record slots bound the number of files, and
the scan shares the two-second diagnosis deadline. At most four bounded
filesystem workers run concurrently across the process. File I/O is
separate from `provenance.bytes_read`, which counts diagnosis evidence bytes;
checked files still count toward the record budget. If the asset check
cannot finish within these limits or the diagnosis deadline, recovery remains
unverified. `waf.recovery_verified` requires the exact installed original policy
and config as well as asset and live proofs.

Verification is same-boot. The observation ring stores up to 64 opted-in
exchanges for two minutes, separately from the WAF incident ring. If a
reference expires or is evicted, take fresh independent observations. A
superseding publication, changed scope or mode, changed asset, or another
process makes this verification inconclusive. Without a unique stable route,
current WAF policy, or proxy-origin response, use the native evaluation,
publication and origin-side checks without claiming live verification.

The disposable WAF + Console fixture covers a managed global policy and a
file-owned route override, with access logs and provider use off:

```sh
cd internal/admin/ui
pnpm exec playwright test --project=diagnose-real-server \
  e2e/diagnose-waf-verification-real-server.spec.ts --workers=1
```

Set `JUL_WAF_VERIFY_NO_WAF=1` to qualify the Console build without WAF.

### Native evaluation and asset recovery

- `jul waf evaluate -config jul.toml [-baseline baseline.toml] [-fixtures fixtures.json] [-scope global|<route_id>|<path>] [-version-key-file path] [-json]`
  resolves `${env:...}` and `${file:...}` references through `config.NewCandidateContext`,
  compiles the candidate (and optional baseline) policy in-process under the
  node's durable `versionid.Context` (loaded from `-version-key-file`,
  `JUL_EFFECTIVE_VERSION_KEY_FILE`, or the default protected node key path when
  readable, falling back to an ephemeral process context for offline runs), and
  runs each synthetic fixture through the real `waf.Middleware` and origin
  counter, checking outcome, HTTP status, origin execution, and expected rule
  matches.
- `POST /api/security/waf/evaluate` (`config:write` or `config:apply`) evaluates
  the currently serving compiled policy (or accepts a CLI `WAFEvaluationReport`
  for the target scope after stripping private unkeyed digests) and binds the
  verification result per scope (`global` or route override) to the serving
  `policy_digest` and `external_digest`. If an external directive or
  `@pmFromFile` asset is modified on disk at the same path without reloading,
  both `POST /api/security/waf/evaluate` and `GET /api/security` report
  `waf_effective.evaluation.state = "stale_asset_changed"` (and if any fixture
  fails, `state = "failed"`).
- `jul waf manifest -config jul.toml [-scope global|<route_id>|<path>] -out waf-manifest.json [-version-key-file path] [-json]`
  writes the privileged local recovery manifest (`schema_version: 1`) containing
  the linked Coraza and embedded CRS versions plus the exact ordered external
  asset paths, sizes, and raw SHA-256 digests (`config:raw` / local CLI boundary,
  preserving #649 so raw file hashes never appear on `status:read`).
- `jul waf verify-assets -config jul.toml -manifest waf-manifest.json [-version-key-file path] [-json]`
  verifies that the running binary and on-disk external rule/data files still
  match the recorded manifest (`verified`, `package_mismatch`, `asset_missing`,
  `asset_changed`, `policy_mismatch`, or `compile_failed`), proving exact policy
  recovery after same-path external file edits or restarts.

Managed configuration history/`jul rollback` restores configuration, not the
contents of external rule or data files. Before changing policy, keep a
protected, versioned backup of those files and the manifest. For recovery,
restore the matching files as well as the configuration, then run
`jul waf verify-assets` against the saved manifest before serving or promoting
the policy. A manifest records identities; it is not an asset backup. See the
[runnable recovery example](../examples/waf-policy/README.md).

### Narrow tuning, reviewable exceptions and separate paranoia (#631)

When legitimate requests trigger a specific CRS or custom rule on a single
form field, query parameter, header, or cookie, prefer a structured narrow
exception (`[[waf.exceptions]]` or `[[servers.locations.waf.exceptions]]`)
over broad `SecRuleRemoveById` snippets:

```toml
[servers.locations.waf]
enabled = true
mode = "block"
crs_enabled = true
blocking_paranoia = 1
detection_paranoia = 2

  [[servers.locations.waf.exceptions]]
  id = "allow-bio-sql-keywords"
  rule_id = 942100
  scope = "narrow_target"
  target = "ARGS:profile_bio"
  methods = ["POST"]
  rationale = "Markdown biography field accepts SQL snippets"
  owner = "secops"
  reference = "SEC-631"
  created_at = "2026-11-01"
  review_at = "2027-02-01"
  fixtures = ["benign-bio"]
```

- **Engine semantics.** Jul compiles each structured exception into a
  deterministic `phase:1` `SecAction`/`SecRule` (`id:890001` to `890064`)
  emitted **before** `Include @owasp_crs/*.conf`, `directives_files`, and
  `inline_rules`. Jul uses the runtime `ctl:ruleRemoveTargetById` operation
  to apply the exception to phase-1 and phase-2 rules, including chain
  children, within the selected scope. The structured exception tests
  verify the affected field and the surrounding method and route boundaries.
- **Target & rule validation.** `target` must be a non-empty literal
  `<COLLECTION>:<KEY>` (`ARGS`, `ARGS_GET`, `ARGS_POST`, `ARGS_NAMES`,
  `REQUEST_HEADERS`, or `REQUEST_COOKIES` followed by a 1–64 byte token key).
  Empty keys (`ARGS:`) and wildcards/regexes are rejected at validation time so
  an exception can never accidentally strip an entire variable collection.
  During engine compilation, Jul verifies that every `rule_id` referenced by an
  exception exists in the compiled ruleset and fails closed if a target rule is
  missing or removed.
- **Advisory review dates (`review_at`).** Past-due `review_at` dates emit a
  `waf_exception_review_due` diagnostic in `jul lint` and surface in
  `waf_effective.global.exceptions_review_due` without automatically expiring
  runtime enforcement on a wall-clock boundary.
- **Disclosure boundary.** Exception `rationale`, `owner`, and `reference`
  metadata is returned to `config:read` principals to seed the guided Console
  editors and stripped for `status:read`-only principals (which see only
  bounded counts in `waf_effective`).
- **Separate blocking and detection paranoia.** `blocking_paranoia` (1–4) and
  `detection_paranoia` (1–4, `>= blocking_paranoia`) configure CRS
  `tx.blocking_paranoia_level` and `tx.detection_paranoia_level` independently,
  allowing higher-paranoia rules to execute and log without contributing to the
  blocking anomaly threshold.

### Bounded WAF outcome investigation (#632) and gateway posture (#633)

- `GET /api/v1/waf/events` (`observability:read`), `jul waf events`, and the
  Console **Investigate outcomes** drawer query the bounded in-memory WAF
  transaction outcome ring buffer (`256` events, `4096 B` cap, `15m` TTL).
  Operators can look up an opaque `X-Jul-WAF-Event` (`wev_...`) support
  reference, distinguish request-phase interruption (`interrupted_request`,
  origin not reached) from response-phase interruption (`interrupted_response`,
  origin reached) or detect-only observation (`matched_observed`), inspect
  sanitized `matched_targets` (`ARGS:field_name`, `REQUEST_HEADERS:Header-Name`),
  and click **Tune `<target>` →** in the Console to seed a narrow `#631`
  exception directly in the guided WAF editor.
  Secret-backed header/query matches remain usable in this workflow without
  exposing their values or reloading their providers during investigation.
  Route selection and its configuration version describe one snapshot; a
  later configuration change requires refreshing the selection before tuning.
- `GET /api/v1/security/posture` (`status:read`), `jul posture -config jul.toml`,
  and the Console **Posture review** drawer evaluate the finite 7-area gateway
  security posture (`admin`, `trust`, `waf`, `cache`, `certificates`, `intent`,
  `maintenance`) with explicit epistemic states (`observed`, `configured`,
  `inferred`, `external_unknown`, `unanalysed_custom`, `unavailable`) and publish
  `jul_security_posture_findings` and `jul_security_evidence_state` metrics for
  `#628-B` alerting.

## Behaviour matrix

The matrix below enumerates every supported rule source and mode combination
so operators can reason about what is available and what would change when
switching modes or rule sources.

| Capability | `block` mode | `detect` mode | Notes |
| --- | :-: | :-: | --- |
| **Rule sources** ||||
| Embedded OWASP CRS (`crs_enabled`) | ✅ | ✅ | Paranoia 1–4 configurable; separate `blocking_paranoia` and `detection_paranoia` supported |
| Structured narrow exceptions (`[[waf.exceptions]]`) | ✅ | ✅ | Pre-CRS `phase:1` `ctl:ruleRemoveTargetById` / `ctl:ruleRemoveById` (`890001..890064`) |
| Custom directive files (`directives_files`) | ✅ | ✅ | Include order respected |
| Inline rules (`inline_rules`) | ✅ | ✅ | Useful for allow-lists / tuning |
| Enabled with no rule source | ☐ | ☐ | Configuration validation rejects it |
| **Match actions** ||||
| Block on rule interruption | ✅ | ☐ | Ordinary `detect` records but allows; runtime `ctl:ruleEngine` can enable blocking |
| Record log-enabled matches in metrics + logs | ✅ | ✅ | Both modes use `jul_waf_events_total`; `nolog` matches do not fire the match-log callback |
| Rule-set specific status codes | ✅ | ☐ | Rule-level `status:` or CRS default; ordinary detect mode forwards the origin response |
| **Scope control** ||||
| Global default (`[waf]`) | ✅ | ✅ | Applies to all locations without override |
| Per-location override (`[servers.locations.waf]`) | ✅ | ✅ | Wholesale replacement; not merged |
| Console global editor | ✅ | ✅ | Seeds from `[waf]`, writes global |
| Console per-location editor | ✅ | ✅ | Three knobs (enabled, mode, CRS) + Clear override |
| **Request / response handling** ||||
| Request line + headers (phases 1–2) | ✅ | ✅ | Always inspected |
| Request body (phase 2 cont.) | ✅ | ✅ | Up to `request_body_limit` |
| Public request-body processing error | ❌ `400` before origin dispatch | ❌ `400` before origin dispatch | Jul's transaction-state guard applies in CRS/no-CRS, block/detect, and enforce/observe independently of rule removal; generic parser/I/O failure signal, excluding hidden/late failures |
| Arguments beyond `SecArgumentsLimit` (CRS) | ✅ `413` | ☐ recorded | Generated rule `900001`; removable with `SecRuleRemoveById 900001` |
| Response body (phase 4) | ✅ | ✅ | Opt-in via `response_body_check`, text MIME types only; rule directives can override |
| Uncompressed body inspection | ✅ | ✅ | WAF runs before compression middleware |
| **Integration** ||||
| Prometheus `jul_waf_events_total` | ✅ | ✅ | Labeled by `action` and `rule` (logged rule matches) |
| Prometheus `jul_waf_transactions_total` | ✅ | ✅ | Labeled by `mode` and final transaction `outcome` |
| Prometheus `jul_waf_investigation_events_total` | ✅ | ✅ | Labeled by bounded buffer `result` |
| Prometheus `jul_waf_serving_routes` | ✅ | ✅ | Gauge of serving routes by effective WAF `state` |
| Prometheus `jul_waf_protection_changes_total` | ✅ | ✅ | Counter of committed serving WAF `transition` values |
| Rejection support header `X-Jul-WAF-Event` | ✅ | ✅ | Opaque `wev_...` reference on WAF-rejected responses, including detect-mode read errors; never cached |
| Structured log `waf rule matched` | ✅ | ✅ | Path-only, bounded/redacted; raw query and macro-expanded message omitted |
| Flapping / health history | ☐ | ☐ | Not yet integrated (future) |
| Durable WAF audit sink | ☐ | ☐ | The bounded investigation buffer is not a durable audit trail |
| **Build-time** ||||
| Opt-in via `waf` build tag | ✅ | ✅ | Lean builds reject WAF config |
| Reload-safe compilation | ✅ | ✅ | Bad rule fails reload; old config keeps serving |
| Stub (no-op lean build) | ✅ | ✅ | `Check` rejects enabled config; `Middleware` no-op |

## Threat note

The WAF is a **defense-in-depth** layer, not a single point of protection.
Operators should understand the following risks and limitations:

### Matched-rule log privacy

The ordinary `waf rule matched` warning includes bounded metadata
(`rule_id`, mode, phase, severity), a sanitized path, and `query_omitted`.
Query and fragment text are discarded without URL-decoding. Identifier-,
email-, and token-like path segments are normalized. The remaining path
is capped at 256 bytes and passes through configured secret redaction.

The warning omits macro-expanded Coraza messages and matched values. The
callback can carry query text in `MatchedRule.URI()` and request data in
`MatchedRule.Message()`. Metric labels exclude the URI, path, query,
messages, and matched values. Check the engine and embedded CRS versions
in [the source module](../go.mod) or the
[SBOM for your release archive](release.md#what-ships).

This policy covers both operating modes and applies to bundled and custom
policies. Keep credentials out of URLs: upstream applications and
independently configured access logs have their own retention policies.

### False positives

The OWASP CRS is tuned for broad coverage and can flag legitimate traffic,
especially at higher paranoia levels (`paranoia ≥ 2`). Recommended mitigation:

1. **Deploy in `detect` mode first** for every new rule source or paranoia bump.
2. **Monitor `jul_waf_events_total`** and the `waf rule matched` logs for 24–48
   hours of representative traffic.
3. Use a reviewed [narrow exception](#narrow-tuning-reviewable-exceptions-and-separate-paranoia-631)
   and evaluate its synthetic fixtures before switching to `block`. Inline
   rules run after the CRS and cannot express every request-time phase-1
   exclusion safely.

### Bypass scenarios

- **Over-broad `trusted_proxies`:** `REMOTE_ADDR` is the canonical client, so an
  address range trusted by the listener's `client_address` policy can assert any
  client address to the rule engine. Keep the trusted set to the proxies you
  operate; `jul lint` warns when an entry covers everything. With no policy
  configured — the default — rules always see the transport peer.
- **Request-size evasion:** In block mode with the default Reject action, a
  body reaching or exceeding `request_body_limit` receives `413`, preventing
  padding past the inspected portion. Ordinary detect mode, or a custom
  `ProcessPartial` action, can forward an oversized body after partial
  inspection. Size the blocking threshold above legitimate bodies.
- **Response-body evasion:** When `response_body_check = false`, outbound data
  leakage evades phase-4 inspection; with `true`, response types outside the
  selected MIME types do. Enable only when your threat model requires it (adds
  latency/memory).
- **Argument-count evasion:** With CRS, a request whose arguments exceed
  `SecArgumentsLimit` is rejected (`413`) by rule `900001` unless you remove it.
  Without CRS, add your own `ARGUMENTS_LIMIT_REACHED` rule if your rules depend
  on seeing every argument.
- **Coraza engine bugs:** The rule engine is Coraza, not Jul.IA code. Follow
  Coraza security advisories and rebuild when the upstream publishes fixes. The
  CRS version is pinned at build time (`go.mod`); there is no live update
  channel.
- **TLS termination order:** The WAF sees decrypted traffic, so a misconfigured
  TLS termination before the proxy could expose payloads to intermediate
  inspection. This is a deployment-architecture concern, not a Jul.IA code bug.

### Replay and detection gaps

- **No dedicated durable WAF audit sink.** Non-clean outcomes can also appear in
  the bounded, temporary investigation buffer, which is not a complete or
  tamper-evident audit trail. Forward structured logs to an appropriate external
  system when durable retention is required.
- **Detect mode is not a blocking control.** Without runtime engine controls,
  matched requests normally reach the upstream, including oversized bodies
  inspected only in part. Custom `ctl:ruleEngine` actions and body-read errors
  can still cause rejection.

### Configuration trust

Config is trusted per [SECURITY.md](../SECURITY.md). A compromised or mistaken
operator with config-write access could:

- Disable the WAF (`enabled = false`).
- Switch to `detect` mode without intending to.
- Remove rules with `SecRuleRemoveById` in `inline_rules`.

These are operator-error / insider-threat vectors, not request-driven exploits.
Use the Console’s diff-and-apply flow and, in managed mode, configuration
history to catch accidental changes. Configuration rollback alone does not
restore external WAF assets; follow the recovery procedure above.

## GA status

The following GA matrix is historical evidence for the original WAF contract,
not a certification of the later WAF/security-operations additions.

| # | GA criterion | Status |
| --- | --- | --- |
| 1 | Behaviour matrix published | ✅ [Matrix above](#behaviour-matrix) |
| 2 | Published benchmark numbers | ✅ `BenchmarkWAF_*` (internal/waf/bench_test.go) |
| 3 | Documented known-limitations | ✅ [Limitations](#threat-note) |
| 4 | Stable config/API contract (semver-guarded) | ✅ Covered by v1 freeze ([compatibility.md](compatibility.md)) |
| 5 | Long-running soak test passed | ✅ soaked 1h windows 2026-07-04 (1.67M req, 0% err) — [evidence](soak-evidence.md#2026-07-04--waf-soak-local-windows-1-hour-50-workers) |
| 6 | Runnable example + docs | ✅ [testdata/waf.toml](../testdata/waf.toml) + this doc |
| 7 | Security / threat note | ✅ [Threat note](#threat-note) above |
| 8 | Fuzzing where parsing is involved | n/a — SecLang parsing is owned by Coraza (no custom parser) |
| 9 | Self-explanatory Console surface | ✅ Console **Status**/**Security** report *Web application firewall (WAF)* with mode + location count |

The original released WAF contract remains **GA**; later additions keep their
separate [Beta delivery and maturity records](status.md#beta).


### Reading scoped fixture evidence in Console

The serving WAF card shows a fixture result for the global policy and each
enabled route override, plus the count of active policies with a current passing
evaluation. A verified report on one scope does not verify its siblings. Untested,
failed and stale policies remain visible individually; disabled overrides are
not counted as active policies. Report scope labels identify scoped evidence.
