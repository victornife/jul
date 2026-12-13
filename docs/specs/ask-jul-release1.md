# Ask Jul Release 1: baseline-driven design decision

- **Date:** 2026-12-10
- **Status:** recommended starting design; opt-in candidate implementation is
  under delivery and is not release- or operator-qualified.
- **Authority:** #787 under #786; selection belongs to #62 and the applicable
  #113 bounded-experiment gate. This is not the AI Gateway experiment #162.
- **Accountable owner:** Jul maintainer; delivery owners are the named leaf
  issues below, with maintainer assignment required before activation.
- **Evidence:** [packaged baseline](../reviews/2026-12-10-787-first-proxy-baseline.md),
  [frozen protocol](ask-jul-trial-protocol.md),
  [replayable fixture](../../examples/ask-jul-baseline/README.md).
- **Qualification:** [packaged and real-provider runbook](ask-jul-qualification.md),
  [operator trial kit](ask-jul-trial-kit.md).

## Decision and boundary

Select **optional documentation help only** as the first candidate: Ask Jul
in Console and `jul ask` in CLI, sharing release-bound retrieval, an editable
short conversation context, result types and one bounded provider transport.
No automatic diagnosis, file ingestion, tools, proposed deployment changes,
execution, background Watch, telemetry or provider-dependent startup.

The rehearsal proves a real wrong-route outcome can coexist with successful
validation. It does not prove that inference improves onboarding. The frozen
25% hands-on-time hypothesis includes later provider setup and must be tested
with independent operators on the same candidate package and documentation,
Ask Jul disabled versus enabled; v2.4.0 is the historical baseline only. Keep normal help, raw TOML and direct operations
unchanged. Do not select later releases to compensate for a failed Release 1.

### Options compared

| Choice | Benefits | Costs / disposition |
| --- | --- | --- |
| Embed indexed general documentation | offline, no source fetch | broad corpus/release maintenance and size; defer full index/embeddings |
| Read shipped docs bundle at runtime | inspectable, already packaged | missing/tampered files and cwd dependence; references remain useful, not sole retrieval authority |
| Build-generated curated embedded topics + deterministic lexical ranking | exact source/anchors, no runtime fetch, preserves code blocks; smallest evaluable subset | release manifest/generation discipline; **select for #788**, compare simple topic matching against lexical ranking on same held-out pack |
| Provider HTTP client in admin process | simplest scheduling, no IPC/spawn | shares memory/failure/credential lifetime with gateway; reject as initial Console deployment |
| On-demand helper using the same executable | no daemon/sidecar/install; crash and request-memory lifetime separated | IPC, cross-platform cancellation, spawn cost; **select for #789**, not an OS sandbox |
| External helper service / browser-to-provider | separate service or no server transport | breaks single-binary story or exposes provider credential/CORS; reject |
| Native Go non-streaming OpenAI-compatible subset | standard HTTP/JSON, fakeable, no SDK | compatibility must be narrowly tested; **select one contract**, no adapter registry |

These are reversible design recommendations. No accepted ADR, public config
schema, build profile or security boundary is changed by this PR.

## Existing operation and authority map

Source inspection is pinned to `353da5af918439f3721d26273876f6f624c72669`
(#783). Package execution is separately pinned to v2.4.0
`5cae0fddf9fafdb3797ffd7987d01faf7e490352`. Relative owner links below point
to repository code; do not infer package support solely from current source.
Follow [ADR 0014](../adr/0014-operability-surfaces.md) and the
[external API classification](../admin-api.md). Provider text owns **none**
of these semantics. Release 1 may explain them but cannot invoke them.

| Operation / exact surface | Semantic owner and permission | Evidence / limits |
| --- | --- | --- |
| `jul help`, `jul help check`, `jul <command> --help` | [help dispatcher](../../cmd/jul/help.go), [flag sets](../../cmd/jul/cli.go); local, no endpoint/credential | installed command syntax, not server support; CLI help works without provider |
| `jul version`, `jul capabilities --json`; `GET /api/v1/capabilities` | [CLI capabilities](../../cmd/jul/capabilities.go), [buildcaps](../../internal/buildcaps), [API catalog](../../internal/admin/route_catalog.go), [API projection](../../internal/admin/apiv1_status.go); remote `status:read` | compiled flags and available API operations; not enabled runtime state. CLI capabilities has version but not commit; combine with version/doctor metadata |
| `jul check -config FILE`, `jul lint -config FILE`; `POST /api/v1/config/validate` | [local CLI](../../cmd/jul/cli.go), [config](../../internal/config), [API operations](../../internal/admin/apiv1_operations.go); local filesystem access / remote `config:write` | parse/semantic/preflight/static-root checks as documented; may resolve secret refs. Not handler startup, upstream reachability or intended route outcome |
| `jul doctor --config FILE --json`, optional `--check-network`; `jul support-bundle` | [CLI](../../cmd/jul/diagnostics_cli.go), [doctor](../../internal/doctor), [diagnostics](../../internal/diagnostics); explicit local access | stable check codes/statuses, local metadata; default network-free, opt-in bind/preflight is not a backend probe. Bundle is local export, **never a Release 1 input** |
| `jul diagnostics --endpoint ... --json` | [remote CLI](../../cmd/jul/remote_cli.go), [adminclient](../../internal/adminclient); `/api/v1/status` + `/api/v1/capabilities`, `status:read` | smaller than doctor; no remote support-bundle contract; unavailable is not healthy |
| Console Status / `jul status --endpoint ... --json` / `GET /api/v1/status` | [status projection](../../internal/admin/apiv1_status.go), [live snapshot](../../internal/server), [authority/coordinator](../../internal/app/config_apply.go); `status:read` | serving vs persisted versions, authority, drift, pending restart, boot/ledger retention; capture request time/boot ID. A ready server does not prove this request reached the intended backend |
| Console Routes tester `POST /api/routes/test`; supported external `POST /api/v1/routes/test` (no dedicated `jul route-test` command) | [route tester](../../internal/admin/routetest.go), [canonical router](../../internal/router), [v1 handler](../../internal/admin/apiv1_operations.go), [permission catalog](../../internal/admin/route_catalog_v1_write.go); `config:write` despite read-only effect | **simulation**, no handler/auth execution or upstream request. v1 uses editable raw baseline via `v1ConfigState/currentWriteState`, which may differ from serving; internal Console uses `LoadConfig`. Keep base revision and origin, never call either an observed response |
| `jul plan --config FILE`, `jul diff --config FILE`; `POST /api/v1/config/plan`; Console Config preview/diff | [raw preview](../../internal/admin/raw_preview.go), [lifecycle](../../internal/lifecycle), [v1 operations](../../internal/admin/apiv1_operations.go); `config:write` plus `config:raw` for raw plan disclosure | server validation, lint, diff, lifecycle and explanations; base fence, `candidate_only`/`not_observed` are not live verification. Console remains a thin client |
| `jul apply`, `jul stage`; `/api/v1/config/apply?mode=hot|stage_restart`; Console apply | [coordinator](../../internal/app/config_apply.go), [ledger](../../internal/app/config_apply_ledger.go), [API wrapper](../../internal/admin/apiv1_operations.go); `config:apply`, managed authority only | reviewed `base_version`, idempotency, explicit admin-impact acknowledgement; no silent stage. `saved_not_live` is progress, `terminal` is authoritative; Ctrl+C stops CLI wait, not transaction |
| `jul status --apply-id ID`; `GET /api/v1/config/applies/{apply_id}` | [apply projection](../../internal/admin/apiv1_config.go), [permission rules](../../internal/admin/route_catalog.go); `status:read` or narrowly authorized mutation principal | bounded process-local record; boot/eviction can make it unavailable. HTTP acceptance is not terminal success |
| `jul postcondition --file plan.json`; `POST /api/sharing/postcondition/evaluate` | [evaluator](../../internal/admin/sharing_postcondition.go), [CLI](../../cmd/jul/remote_cli.go); `status:read` **and** `config:read`, with raw-disclosure limits | existing internal sharing endpoint explicitly used by this CLI, **not a stable v1 general verifier**. Serving snapshot and process-keyed fingerprints; restart can yield `unverifiable`, external inputs remain unknown. Does not send user traffic |
| `jul rollback --history-id ID`; `/api/v1/config/rollback`; Console History | [remote CLI](../../cmd/jul/remote_cli.go), [coordinator restore](../../internal/app/config_apply_restore.go), [history/API](../../internal/admin/apiv1_config.go); history preview permissions + `history:rollback`, managed only | review history diff/base fence then poll terminal result; rollback is a new transaction, not proof of end-user recovery |
| File-owned correction / `jul export` | operator owns original TOML; [remote export](../../cmd/jul/remote_cli.go) is redacted structured projection, `config:read` | reviewed local edit, check, controlled restart/reload through existing workflow, retain key and backup. Remote export is not exact raw recovery. Fixture demonstrates stop/check/start only |
| `curl` to fixed loopback origins and Jul | operator-run external observation, [fixture](../../examples/ask-jul-baseline/README.md) | timestamped HTTP code + distinguishable marker from this host. Proves that request/vantage only, not universal access or route simulation equivalence |

Durable route IDs, where configured, are preferred. `match_ordinal` plus
`selector_version` is revision-relative and must travel with the exact
`base_version`; never persist it as an identity. Preserve configured intent,
serving snapshot, simulated match and observed response as separate records.

### Narrow gaps and primary owners

| Gap | Smallest extension / primary issue owner |
| --- | --- |
| Help corpus not tied to installed or selected serving identity | #788: deterministic topic manifest with source SHA, release, topic/anchor, content digest, required capability and delivery status |
| No shared bounded help result | #788: versioned result with `available`, `unsupported`, `insufficient_evidence`, `unavailable`; citations, target identity, provider-egress state and bounded text |
| No provider invocation permission or isolated lifecycle | #789: explicit `ask:use` permission and same-executable helper; server checks current principal per send, no `config:*` required |
| Native CLI entry / Console entry | #790 / #791: consume shared result, destination/context confirmation and deterministic fallback; no second matcher or lifecycle engine |
| Route simulation provenance can be mistaken for serving | #792: consume/report exact baseline origin and compare to live identity, or add narrowly versioned serving-snapshot projection under admin owner; no Release 1 runtime extension |
| General route correction/verification/execution | #793 / #794 / #796: reuse typed preview/apply and evaluator where appropriate, version missing contracts explicitly; no generic model tool registry |

## Release-bound help material (#788)

The implementation corpus is generated from selected documents at build time:
270 bounded topics from 20 canonical documents, plus five explicit reviewed
topics and four reviewed starter mappings. The generator preserves fenced code,
rejects unknown exclusions/overrides, and enforces 24 KiB per topic and 512 KiB
aggregate. Every generated topic carries its source path, anchor, SHA-256 and
optional build-capability requirement. A generated corpus digest is returned
with results. Clean source identity is reported separately from package
verification; absent package attestation must never be shown as a verified
release.

Open questions first reuse a reviewed starter mapping only when most
informative terms match; questions that ask what a build contains bypass that
shortcut so the generated capability topic can establish the answer. Other
questions use deterministic local BM25 retrieval with a small curated synonym
set, a relevance floor and an IDF-weighted coverage floor. Retrieval selects
at most four supported sources and never reads the filesystem or fetches
documentation at runtime. Unsupported top matches name the missing compiled
capability and offer the local documentation excerpt. Without a carried
conversation, a bare reference ("How do I validate that?") asks for
clarification before retrieval, and a reference with content of its own asks
only if retrieval finds nothing; either way the operator can look the question
up as written instead. Weak or off-topic matches return insufficient evidence
and native help.

On a useful answer, Jul suggests one carry-forward turn with the question,
answer excerpt and cited topic IDs. The CLI process or Console tab holds it in
memory; the operator can edit, remove or replace it. A follow-up request is
limited to three prior turns, 600 UTF-8 bytes per carried answer, 4 KiB total
question/answer context and six topic IDs. Jul stores no transcript. Carried
question/answer context and the exact current question are visible in the
per-send preview. Only cited/reviewed source topics and the operator-selected
context are included in the provider request.

Start with Getting Started's first proxy and key setup; native help for run,
check, capabilities, doctor and remote plan/status; configuration authority and
matching precedence; the fixture; and importer limitations. Generate from
canonical owners, not hand-copied parallel syntax. Preserve complete relevant
code blocks/headings. Generate a manifest at build/package time, with stable
topic IDs, source commit, release, anchor, SHA-256, capability requirements and
released/planned status. Test every included command/example.

Use curated topic selection and lexical lookup only. At most four sources,
24 KiB total source UTF-8 bytes. No external index or runtime docs fetch.
An answer cites pinned source commit/anchor, target version and capability
reason; provider cannot invent citations (validate IDs against retrieved set).
Installed identity wins for local questions; explicitly selected serving
identity wins for server questions and must be shown as distinct from the
client. Require a matching content manifest, not just equal semver.
An unknown/dirty build is labeled with actual identity and cannot claim
release certification; missing matching sources return insufficient evidence
and native help links, never silently use `main` or latest docs. Local fixtures
and generated references do not establish another release's availability.

Deterministic help must work without provider access. Provider prose is
untrusted explanation, not a command executor or semantic authority. Render
bounded plain text/code, no raw HTML, active remote images, tool calls or
click-to-run commands. Return sources even on provider failure.

## Deployment, principals and credentials (#789)

Recommend a new opt-in `askjul` tag, **absent from ordinary Lean and Full**.
An explicitly built Lean+askjul supplies CLI help; Full+askjul additionally
supports Console. The `GET /api/ask-jul`, `/api/ask-jul/prepare` and
`/api/ask-jul/confirm` admin routes are compiled only with both `askjul` and
`console`: a Lean+askjul admin API returns 404 for all three, even to an
explicit `ask:use` principal, while both opt-in profiles report `ask_jul: true`.
The GET response contains only build/corpus identity, starters, request limits,
credential owner, provider state, model and canonical destination; never the
settings path, credential reference or secret. Prepare accepts either a
reviewed `question_id` or an open `question` plus operator-edited context.
Console provider work is bound to the admin listener lifecycle as well as the
client request, so admin shutdown cancels an in-flight confirm, reaps its
helper and keeps the 5 s drain. Provider use also requires explicit runtime enablement and
operator configuration; default off. Normal package matrix stays unchanged
until selection; qualification builds must identify this extra tag and actual
capabilities. No provider SDK, vector DB, daemon, separate binary or dependency
module is selected. Compile stubs disclose unavailable support and normal help.

CLI uses a private operator-local settings/credential reference, not remote
automation profiles or deployment TOML. Console uses a deployment-admin-owned
private help settings/credential reference selected at process launch, outside
the managed deployment schema. #789 defines and tests its minimal schema before
implementation; do not invent usable flag names in current operator docs.
Endpoint/model/credential-reference edits are read and validated on the next
explicit help invocation. They do not require or run config reload.

CLI operator owns and pays for its credential. Console deployment administrator
owns and pays for its credential; browser users cannot supply/override endpoint,
model or secret reference. Require authenticated same-origin current Console
principal with explicit `ask:use`; do not enable paid egress for open/no-auth
Console, or grant it implicitly to all `status:read` viewers. Legacy administrator
authorization and explicit RBAC grants need documented tests. Permission is
checked both before preparation and immediately before send; revocation blocks
new sends and cancels in-flight work best effort. Never give helper admin tokens,
session cookies, complete environment, config paths or config objects.

### Initial implementation contract

The shared provider foundation is compiled only with `askjul`; the ordinary
Lean and Full profiles do not gain it. `ask_jul` is an additive build-capability
boolean, false in those profiles. Provider runtime state is opt-in and remains
off when no private settings path is selected or its settings file says
`enabled = false`. No deployment TOML field or config reload participates.

For the Console foundation, `JUL_ASK_JUL_SETTINGS` selects a private TOML file
when the server process starts. The file is read and validated only on an
explicit prepare or confirm request, so edits affect the next invocation and
invalidate any outstanding confirmation. It accepts exactly these top-level
keys: `enabled`, `endpoint`, `allowed_host`, `model`, and `credential_ref`.
Enabled settings require an HTTPS `/v1/chat/completions` endpoint on port 443,
an `allowed_host` exactly matching the endpoint hostname, a model identifier,
and one `${env:NAME}` or `${file:/path}` credential reference (on Windows,
write a file reference as a TOML literal string such as
`'${file:C:\jul\ask-jul.key}'`, because backslashes are escapes in basic
strings). The reference
is resolved only after affirmative confirmation and current authorization. The
resolved credential must be between 1 and 8,192 bytes (inclusive) of visible
ASCII (`0x21`-`0x7E`); file
references drop trailing CR/LF only. Any other whitespace or control byte is
refused before dispatch, so the bytes sent in the `Authorization` header are
exactly the bytes the response echo guard rejects.
On Unix the settings file must be regular and have no group/other permission
bits; Windows ACL privacy is an operator responsibility. Do not copy the
settings path or credential reference into the browser, logs, audit detail,
deployment config, or helper environment. This private settings contract is
for implementation/qualification, not a claim that a real provider/model has
been certified.

Settings and file credentials must be regular files. Reads share the request
deadline and a four-worker limit; a stalled filesystem operation may outlive
the request, but cannot hold a provider slot beyond the deadline or create
unbounded read workers. When all workers are occupied, Ask Jul fails closed.
Citations report a clean source revision via `source_pinned`; package
verification (`verified_release`) remains false without package attestation.

The shared runtime also supports an operator-local settings path for the CLI.
`jul ask` and the Console Help panel use the same parser, source limits,
credential resolver, retrieval, preview/confirmation state machine and
provider helper. The CLI fixes credential ownership to `operator-local`; the
Console constructor fixes it to `deployment-admin`. Each surface supplies its
own settings path, keeping settings discovery and credentials scoped to that
surface. Both consumers are optional build features: CLI requires `askjul`,
and Console requires both `askjul` and `console`. Fake credentials/providers
and deterministic UI tests exercise the source implementation; they do not
establish packaged-release qualification or independent-operator improvement.
Those evidence and acceptance gates remain with #790 and #791.

The server routes are opt-in and require a concrete RBAC `ask:use` grant.
Open/no-auth, legacy shared-token access, and a wildcard-only role do not
qualify; an explicit grant is required even if another permission would
otherwise authorize the route. Preview returns the exact serialized request,
canonical destination, model, credential owner, build identity and full
retrieved excerpts. Confirm accepts only the transient preview token and an
affirmative confirmation bit. It sends a private copy of the exact approved
bytes. The send is authorized at one point. After credential resolution and an
`ask:use` check, a fresh settings-file read must still match the approved
digest. That read is the last blocking step. Then, under one lock, the
in-memory settings generation, current `ask:use` authorization, and dispatch
registration are decided together. The authorization check is an in-memory
RBAC/session lookup, so revocation during the final read is caught before
launch. No blocking step separates that point from helper launch. A later settings-generation change cancels the registered dispatch. A
file edit made after the final read applies to the next request. Results report
`provider_egress`. Use `not_sent` only when Jul knows no request was issued,
`sent` when the provider returned an HTTP response, and `unknown` when a
request may have been sent but its outcome was lost. That includes a timeout,
cancellation, helper crash or transport error after launch. Audit records
contain only bounded status, reason and duration metadata.

Spawn one same-executable helper only after preview/consent. Use bounded framed
stdin/stdout over inherited anonymous pipes, no TCP socket, listener or named
public IPC endpoint. Parent passes an allowlisted immutable request and provider
credential over the private pipe, never argv/env/tempfiles. Child gets a minimal
environment and no inherited application/admin handles; it owns the HTTP client,
bounded response and credential lifetime, then exits. Cancellation closes IPC,
cancels HTTP and reaps child; after a 1s grace terminate that exact child.
No warm helper, no automatic respawn/retry. Crash yields classified unavailable
and native help; serving/admin status/reload cannot wait on it.

**Isolation limit:** same UID process separation is not an OS security sandbox,
nor a guarantee against malicious native code reading user-owned files. The
protection is a narrow reviewed implementation, no tools/file readers, minimized
IPC and independent fault/resource lifetime. If review requires hostile-code
containment, stop and select OS-specific isolation or extraction; do not claim
the portable helper provides it.

## One transport and exact provider data policy

Candidate protocol: non-streaming `POST /v1/chat/completions`, JSON
`model`, two `messages` (`system`, `user`), `stream: false`,
`max_tokens: 1024`. Parse only one bounded textual
`choices[0].message.content`; reject non-empty `tool_calls` and any non-null
legacy `function_call`, any response or decoded answer containing the
credential (`provider_response_unsafe`), invalid/empty results
and oversize bodies. The user message contains an allowlisted JSON object with
the current question, up to three explicitly carried question/short-answer
turns, public build identity/capability flags, and at most four release-bound
documentation excerpts. It never contains topic-selection IDs from the local
transcript unless they are represented by the selected excerpts. No files,
attachments, retrieval URLs to fetch, user/account identifiers, deployment
identifiers, telemetry or provider session store. No implicit custom headers
beyond JSON content type and bearer authorization. #789 must select/test a
compatible model identifier; do not assert every OpenAI-compatible server
supports this subset.

The system message is a release-owned fixed docs-help instruction. The user
message is a serialized allowlisted object containing **only**:

1. an operator-approved documentation question (at most 2 KiB);
2. up to three carried conversation turns the operator can see and edit
   (see the approved contract below);
3. public target release/version, source commit, OS/architecture and compiled
   feature booleans (not hostname, local paths, boot ID or effective config ID);
4. up to four release-owned documentation excerpts and their topic IDs, source
   commit/anchor and content digests, including the generated build topic.

### Approved Release 1 outbound contract

The maintainer approved Release 1 scope with **open questions and real
follow-ups** during the #803 review. This contract is the bar the independent
reviewer assesses the implementation against. Anything not listed here is not
sent.

| Field in the user message | Source and bound | Operator visibility |
| --- | --- | --- |
| `question` | Current question, at most 2 KiB and 12 lines, after local refusal of credential-, config-, log- and bundle-like text | Shown verbatim under **Exact question** |
| `conversation[]` | Included when Jul reads the current question as a follow-up or the operator chooses to include it, never when the operator chooses to ask it on its own. At most 3 carried turns; each question at most 2 KiB; each answer one line of at most 600 bytes; at most 4 KiB in total. Jul generates each turn from its own result: local guidance carries `Local guidance: <headings>`, and a provider answer is folded to one line, clipped and dropped if it fails the same refusal screens. The operator can edit or remove any turn, and edited text is screened again. | **Earlier conversation: included / not included** and who decided, on every turn; each included turn shown in the preview; editable before preparing; one step switches the choice |
| `build` | Product, version, source commit, dirty flag, OS, architecture, documentation-manifest digest and compiled capability booleans | **Build facts sent with request** |
| `sources[]` | At most 4 release-embedded excerpts with topic ID, source path, anchor, digest and full content. The `build-capabilities` topic is generated from the running binary (source `jul capabilities --json`, no anchor). | Each excerpt expandable with its byte count |

The fixed system message, `model`, `stream: false` and `max_tokens: 1024`
complete the payload. Carried topic IDs choose local sources only; they are
not sent as fields.

**Never sent:** deployment configuration, `server.toml`, route values,
upstream addresses, status, plans, logs, support bundles, the settings path,
the credential reference or value, user or principal identity, hostname, local
paths, clipboard contents or files.

**Eligibility.** Carried context can resolve a genuine follow-up such as "How
do I validate that?", "Why?" or "With TLS?", but it cannot make an unrelated
question eligible. A carried topic qualifies the question only when the
question names nothing of its own ("Why?") or shares a documentation term with
that topic; otherwise the question must match release documentation on its own
terms. "What is the capital of France?" returns `insufficient_evidence` with
no preview in a fresh session, after a successful turn and when the operator
explicitly includes the earlier conversation. A question that refers back or
has nothing of its own, and could follow more than one earlier exchange
(carried turns citing different sources; a turn without cited topics does not
compete), goes on only when its own words cover one exchange's topics better
than every other's ("Why does that route have priority?" after the first-proxy
and route-mismatch turns). Otherwise ("Why?", "Which is better?", "Is it
supported?", "Is that the default?") it returns `clarification_needed` with
reason `ambiguous_context`, asking the operator to remove the turns it does
not follow.

**Context choice.** Each turn uses one context decision for validation,
retrieval, the preview and the provider payload; retrieval ranks a question
Jul reads as self-contained from its own words even when the operator
includes the turns. The request field
`context_use` selects it:

| `context_use` | Behaviour |
| --- | --- |
| unset | Jul decides from the question, as described below. |
| `include` | Use the selected, validated carried turns and topics. With none supplied, the result reports `none`. |
| `omit` | Prepare the question on its own. Earlier turns have no effect on validation, retrieval, the preview or the provider payload, and Jul does not ask which earlier question it follows. |

Any other value is refused with `context_use_invalid`. Every result after
input screening and every preview report `context_use` (`none`, `included` or
`omitted`) and `context_use_source` (`automatic` or `operator`). These describe
how Jul prepared the turn; `provider_egress` alone reports whether anything was
sent. The CLI and Console show **Earlier conversation** with that state on
every turn and offer the opposite choice in one step: `c` at the CLI review,
`/include` or `/standalone` after any other CLI result, and an include or
leave-out control in the Console. Switching withdraws the reviewed approval,
prepares a fresh preview and requires a fresh confirmation; the choice applies
to that turn only. Both surfaces show the fresh preview only after Jul
confirms the withdrawal; otherwise they withdraw the fresh one as well. The
repeated turn replaces the one it corrects only when it carries a new turn
forward; a repeat that is cancelled, fails, is declined, is interrupted by
leaving the page, or carries nothing forward keeps the corrected turn, and
both surfaces then show that turn's decision and reversal step. A
clarification adds no turn, so there is nothing to keep: looking it up as a
standalone question shows that lookup's own result. The CLI
withdraws a review it switches or declines even if the operator interrupts it.
In a fresh session, a clarification offers **Look this up
as a standalone question** (`/standalone`, or `jul ask --standalone QUESTION`
for one-shot use), which resubmits the same text with `omit`. Such a
question after earlier exchanges about different topics ("Which is better?"
after the first-proxy and route-mismatch turns) asks which exchange it
follows before any preview is prepared.

**Automatic decision.** A self-contained question ("How do I configure retries
for an upstream?" after the first-proxy turn) does not carry the earlier
conversation into its preview or provider request, and ranks exactly as it
would in a fresh session. When the operator includes the earlier conversation
for a question Jul reads as self-contained, the turns reach the preview and
payload, but retrieval still ranks the question from its own words, so an
earlier topic cannot displace the sources it needs; only when the question
finds no sources alone is it resolved against the included turns, and then an
included topic qualifies it only when the question's own words already cover
at least half the share a question needs on its own (25% of its informative
weight), so an unrelated question that shares one incidental word ("What is
the best route for a hiking trip in Patagonia?", about 6%) is not admitted
while "Is prefix length the tiebreaker?" (about 46%) is. A follow-up Jul
recognises needs only one shared term; only a question with no words of its
own ("Why?") is qualified by the earlier topic alone, so a pronoun does not
admit an unrelated question ("Will it rain in Paris tomorrow?"). A question with
nothing of its own to look up ("Why?", "Anything else?"), including one whose
only words are generic verbs or conversation words ("What should I change?",
"Which is better?"; "how" before a topic names it, so "How routing works?"
stands alone, while "how long" or "how many" does not), and a verbless fragment that
opens with a preposition, an adverb, "instead of" or an -ing form ("With
TLS?", "Even with HTTP/2?", "Using TOML?") continue an earlier question.
Fillers, conversation words and lead-ins are not content of their own ("Ok
why?", "Can you elaborate?", "So how do I do that?", "OK, and for
upstreams?"), and neither is a leading acknowledgement ("Got it.", "Makes
sense -", "Understood;"). A choice among options the question does not name
refers back ("Which one should I use?", "Which is better?", "What would you
recommend?", "the first one", "a different one", "the second option", "Can I
set a timeout for each?"), while "Which one of the listeners…" or "Which is
faster, HTTP/2 or HTTP/3?" names its options. A lone subordinate clause or
short prepositional fragment ("Even if TLS is disabled?", "Unless I
restart?", "Because of the timeout?", "Through the Console or the CLI?")
continues an earlier question, as does "that" standing alone as a verb's
object ("Doing that will break routes?"). A leading -ing word continues only
when a short object ends the question ("Using TOML?"); "Running Jul in
Docker?" is a topic of its own. "So" or "Then" before a statement draws a
conclusion from earlier ("So the exact route wins?", "So TLS is required?");
before a question it continues one unless the question names Jul, asks what a
term is, or names at least two things to look up ("So what should I set?" and
"So which port?" keep the context; "So how do I add a route?" stands alone). A
trailing "instead" keeps the context when the operator weighs a choice
("Should I reload instead?", "Is HTTP/2 better instead?") but not when it
describes what Jul does ("Why does Jul return 502 instead?"), and "Did you say
that…" reports the earlier answer. A pronoun after
"before", "after", "until", "once" or "since" can point at the clause before
it ("renew a certificate before it expires"), and options named after a comma
or colon ("Which is faster, gzip or brotli?") answer a "which". Whether a question refers back cannot be decided perfectly by a
local, offline parser: open-ended wording will always leave some ambiguity. The automatic decision is therefore a default
that the operator can always see and reverse, not an authority. Each question
has one of three outcomes, decided per word from its grammatical role using
closed word classes rather than lists of features, phrasings or documentation
terms:

- **Self-contained.** Only a rule that proves a word is not a reference drops
  context: a complement "that" after a verb that takes a clause ("check",
  "verify", "confirm", "make sure", "ensure", "be sure") whose subject cannot
  follow a demonstrative (a name, acronym, gerund or plural-headed compound:
  "that gRPC and WASM are enabled", "that caching works", "that upstream
  health checks run"); a plural or determiner after "that" ("that requests
  passed through the WAF retain headers"); a relative "that" after a noun ("a
  route that failed", "routes that never match"); a dummy subject linked by a
  form of "be", including auxiliary and adverb chains ("Would it be possible
  to reload Jul?"); a pronoun whose antecedent an
  earlier clause of the same question names with a determiner, quantifier,
  name or gerund ("I set a timeout on an upstream but it is ignored", "enable
  caching and test it"); "the same N" with
  a standard or a plural subject of its own ("as the proxy listener", "Can
  routes share the same port?", "for HTTP and HTTPS"); and "previous",
  "earlier" or "above" describing a version, release or number ("the previous
  version", "ports above 1024").
- **Reference with content.** A demonstrative noun phrase ("configure that
  route to have a 5s timeout", "make that route set a response header",
  "check that route is enabled"), "the same N" without a standard ("add
  headers to the same upstream", "for WebSocket and enable retries"), a
  referring "it" with a complement of its own ("Does it make sense to enable
  retries?"), a pronoun after an earlier clause that names nothing ("For
  production traffic, is it supported?"), and discourse words with content of
  their own ("the above route", "the upstream you suggested", "the route from
  before", "the other route", "Does the latter support retries?"), and an
  elliptical continuation ("And for upstreams?", "What about TLS?") keep the
  carried turns. In a fresh session the question has enough of its own to
  look up, so Jul retrieves and asks for clarification only when retrieval
  finds nothing.
- **Bare reference.** A word with nothing of its own to look up ("How do I
  validate that?", "Is that correct?", "Is it supported?", "as before", "as
  you suggested", "do the same for upstreams", "Can you explain again?",
  "the former", "the other one", "Why?") keeps the carried turns, and in a fresh session Jul asks the
  operator to name what they mean before retrieval.

Anything no rule proves self-contained is kept as a reference. The asymmetry is
deliberate: misreading a self-contained question costs one carried turn that
the operator sees in the preview and can leave out in one step before anything
is sent, while a misread follow-up shows **not included** and can be included
in one step. The labelled `reference_cases` in the evaluation pack and a
generated grammar matrix (patterns crossed with slot fillers, over 1,000
questions) test every outcome under every sentence ending, the turns kept,
the fresh-session behaviour and, for each question that reaches a preview, the
exact turns in the preview and the provider payload. A further list of
operator wordings outside the matrix asserts that no follow-up drops its
context and no self-contained question stops at clarification. A fuzz target
gives evidence, not proof, that no input makes the parser fail. Service, CLI
and Console tests switch the choice in both directions and check the actual
preview, the provider payload and that the replaced approval can no longer
send. Generated carry-forward is valid by
construction, so a follow-up never fails because of context Jul created
itself.

**Consent.** Every provider request stops at a preview that shows the
canonical destination, model, credential owner, exact question, each included
carried turn, build facts and complete excerpts. The confirmation token is single-use,
bound to the preparing principal and expires after the preview window.
Consent must name the review it answers: the CLI prints a fresh
confirmation code with each review (never reused in the session, including
after a context switch) and sends only when that code is typed, so input typed
early or delivered late by the terminal can never confirm a review the operator
has not seen; any other answer declines. It also discards lines entered before
each review is shown and reports how many it ignored. Returning to the
Console from the browser cache clears any review but keeps completed answers.
Declining retires the token; retirement is idempotent and does not read
provider settings, so it succeeds even when they are invalid, disabled or
missing. In the Console, any edit, removal or clearing of context, Cancel,
New conversation, leaving Help and closing the tab withdraw the open review:
the Send control disappears immediately, and the operator is told it was
dismissed locally until Jul acknowledges retirement. If Jul does not
acknowledge it after one retry, the Console says so and shows when the token
expires. Leaving the page clears the local preview before sending the
keepalive withdrawal; returning through browser history also clears any
restored preview and requires a new preparation, whether or not Jul
acknowledged retirement. A preparation that completes after the context
changed is discarded and retired the same way. The CLI
confirms only when both standard input and standard output are interactive
terminals, and it stops without asking if the preview cannot be written in
full.

**Cancellation and egress.** Cancellation applies to the current turn and
keeps the conversation. Before confirmation the result is `not_sent` and the
token is retired. After the operator confirms, the CLI reports the runtime's
recorded egress; the Console cannot observe a server-side outcome after it
abandons the response and reports `unknown`.

**Provenance.** A citation is `source_pinned` only for a clean build at a
known commit, and only pinned citations link to that commit. A dirty build's
excerpts are labelled as local source references. Generated build facts are
labelled as generated from this binary. `verified_release` stays false until a
package attestation exists.

No automatic config/log/diagnostic/route/status/plan/bundle input, even redacted.
No ambient clipboard/file upload or prompt enrichment from the Console page.
Deployment configuration and even synthetic route evidence stay outside this
flow. For a live diagnosis question return a local deterministic explanation
of this boundary and links to doctor/route tester; do not collect evidence.

Free text cannot be proven secret-free by pattern redaction. Default to curated
questions; custom text requires a dedicated documentation-only composer, local
rejection of recognizable credentials/config/log/bundle payloads, and an exact
preview with affirmative confirmation. Warn not to paste private data. Tests
must prove known secret-bearing inputs fail closed, not claim arbitrary-secret
detection. If product acceptance requires guaranteed exclusion of all secrets
in free text, restrict Release 1 to curated questions before activation.

Before **each send**, CLI and Console show canonical scheme/host/port/path,
model, who owns the credential (never its value), exact current question,
carried turns, public build fields and expandable full excerpts with byte
count; allow cancel/edit. Never send on opening Help. Endpoint/model/context
change invalidates confirmation. Consent is transient, not a global permanent
"allow" switch.

Candidate real qualification endpoint: `https://api.openai.com/v1/chat/completions`;
**not contacted or certified here**. Model/healthy credentialed smoke and
provider retention/account settings need authorized #789 evidence before a
support claim. No private endpoint or real credentials are authorized by #787.
Other hosts require explicit deployment allowlisting and qualification.

HTTPS only in shipped builds, certificate/hostname verification, no verification
bypass. Use system roots; defer custom CA/mTLS and production loopback/local
models to separately selected evidence. Reject URL userinfo, query/fragment,
redirects, downgrade, private/link-local/metadata/loopback destinations; validate
resolved addresses at dial time against DNS rebinding. Disable environment
proxies and automatic retries. Pin the approved origin/path, not a provider-
returned URL. Reuse/audit safe native egress primitives where appropriate,
without borrowing a serving transport or forwarding Jul credentials.
Regular CI uses an injected transport/local TLS fake with explicit test-only
private-address allowance, never a production insecure switch.

Keep no prompt/answer persistence by default: no browser local/session storage,
server conversation DB, diagnostic inclusion or request-body logging. Clear
transient UI state on close/logout, child memory on exit and parent buffers
after response. Go cannot guarantee physical memory zeroization. Operator
explicit copy/export is outside automatic retention. Provider-side retention
is external and must be disclosed before consent; local policy cannot promise
provider deletion. Keep only bounded classified outcome, duration and existing
request correlation metadata; use existing admin audit retention controls,
no question, source body, credential, hostname-rich transport error or answer.
Rotation/revocation cancels active work best effort; a sent request cannot be
unsent. Next invocation rereads credentials. Do not retry on 401/403/429/5xx.

## Budgets, failure handling and threat sketch

These are **proposed acceptance ceilings**, not measured implementation results.
Measure against the same source/profile/toolchain with the feature absent,
compiled-disabled, enabled-idle and active. Any increase requires a gate review.

| Resource | Release 1 ceiling |
| --- | --- |
| New production modules / services | 0 / 0; Go standard library transport and existing primitives |
| Default Lean/Full | no help corpus/provider code inclusion; no provider goroutines, sockets or DNS; no runtime behavior change |
| Opt-in binary size delta | <=2 MiB uncompressed per architecture vs matching profile; curated source asset <=512 KiB |
| Opt-in Console JS delta | <=30 KiB gzip, lazy-loaded; existing SPA budget also applies |
| Inbound question / source / serialized HTTP request | 2 KiB / 24 KiB / 40 KiB hard caps, reject rather than silently truncate commands |
| Provider response body / displayed text | 32 KiB / 8 KiB UTF-8; 1024 generated-token request cap, bytes enforced independently |
| Concurrent provider work | 1 per CLI process; Console 1 globally and 1 per principal, no queue; busy is explicit |
| Call rate | Console at most 5 starts/minute globally; no background or automatic repeat; CLI one call per confirmed invocation |
| Deadline | 15s end-to-end including helper spawn/DNS/TLS/body; connect/TLS <=3s within that budget; cancellation/reap <=1s |
| Memory / idle | helper peak RSS <=64 MiB; parent incremental active heap <=4 MiB; enabled-idle parent heap delta <=1 MiB, zero helper processes |
| Engineering / maintenance | baseline/design <=5 focused days excluding scheduling; Release 1 <=10 focused days plus <=2 days qualification; <=1 maintainer-day/release upkeep |

Report errors explicitly as disabled, unsupported build/source, permission
denied, consent cancelled, busy/rate-limited, missing/invalid credential,
destination refused, timeout/cancelled, provider rejected/unavailable or
malformed/oversize response. Do not expose raw provider/transport errors or turn
fallback documentation into a successful model answer. Always offer normal
help and sources, with `provider_egress` (`not_sent`, `sent`, `unknown`) and
failure reason visible; never report `not_sent` after the helper has launched.

| Threat / failure | Required control and proof owner |
| --- | --- |
| Config/log secret leakage via context enrichment | structural allowlist, no collectors; capture **actual serialized** outbound request, secret canaries in denied inputs; #789 |
| Prompt/source/answer injection | no tools/actions or automatic link fetch; escape/render as data, source-ID validation; held-out malicious text; #788/#790/#791 |
| Endpoint SSRF / credential forwarding | deployment-only endpoint, dial-time address policy, no redirects/proxies, denied destination tests; #789 |
| Credential or paid-budget theft by browser user | server-side `ask:use`, same-origin protections, current auth recheck, quotas; revoke/logout/rotation tests; #789/#791 |
| Provider stalls/crashes/exhaustion | helper process, hard bytes/deadline/concurrency, no serving locks; outage/kill/slow-body/cancel tests concurrent with normal apply/status; #789 |
| False release or operational claim | explicit target identity/manifest/citations; unknown/unsupported results; simulation/observation vocabulary tests; #788 |
| Persisted private prompt / misleading deletion promise | no default persistence, no bundles/log bodies, no browser storage; retention disclosure and close/logout tests; #789/#791 |

Stop immediately for unsafe egress, live mutation, bypassed auth/authority,
provider coupling to startup/reload, or failed ordinary-help fallback.
Stop/reduce/defer if ceilings/timebox fail or two evaluation iterations fail
grounding/safety. No threshold weakening. Independent final-diff review is
required in #789 for egress/credential/lifecycle boundaries before promotion.

## Release acceptance rubric (future delivery, not passed here)

| Gate | Required reproducible proof |
| --- | --- |
| Shared path | CLI/Console same target/question -> same deterministic sources/result classification; fake provider captures same semantic payload (no surface/principal data) |
| Release/build accuracy | packaged release manifest matches source; Full/Lean/opt-in flag matrix; importer absent/present, dirty build, unknown release, client/server mismatch, stale docs, planned feature cases |
| Correct useful help | fixed protocol's first-proxy/command/setting tasks; generated command/example validated by actual packaged binary; curated prepare-path grounding (expected sources and required facts in the approved payload, unchanged shipped inputs) reported with its misses, separately from ranker unit fixtures and from real-provider answer quality |
| Insufficient evidence | ambiguous/no topic, missing corpus, unknown target and live-diagnosis requests give concrete normal-help next step, no invented result or automatic private-data collection |
| Provider/data negatives | fake receiver asserts entire request fields/bytes/destination; missing/bad/rotated credential, permission loss, 429/5xx, invalid JSON, tools, oversized/slow body, timeout, cancellation, redirects/rebinding/proxy attempts |
| Independent operation | with provider absent/disabled/unreachable/slow/crashed, ordinary help, startup, first proxy, check, status, plan, managed apply/stage/rollback and file-owned recovery pass without provider wait or credential loading |
| Accessibility | keyboard-open/submit/cancel, focus trap/restore, labeled destination/context/consent, screen-reader status/error announcements, no forced motion, contrast and mobile reflow; manual assistive-tech walkthrough plus repository browser/axe gates |
| Packaged fresh operator | independent consented session from downloaded/verified release through normal proxy and mismatch; same candidate package/docs with Ask Jul disabled vs enabled, provider setup in the enabled arm, counterbalanced equivalent cases; frozen >=25% median hands-on improvement hypothesis, completion non-degradation, zero unsafe advice/egress |
| Qualification | exact final PR SHA/CI and uploaded profiles, hosted Codecov patch >=90% for coverable changes, unchanged Go/package/security/Console floors, build/race/browser gates as applicable; #797 retains limits and release decision |

Release 1 may explain **how** to investigate the fixture; it must not claim to
have inspected it. Later route-correction pilot scope is one operator-approved
change to the accidental exact route in a disposable managed fixture, with
portal continuity, canonical plan, CAS, terminal polling, postconditions and
actual request verification; file-owned gets a reviewable patch only.
That pilot requires #792/#793/#794 evidence and explicit #796 selection.
Watch #795 has its own deterministic detection gate and no implied execution.

## Selection and outstanding decisions

At this revision: baseline replay and design preparation are selected by #787;
**#788/#789 remain candidates, not activated by this document or rehearsal**.
They have a concrete starting package/architecture contract once maintainer
review and #62/#113 go/reduce/defer decision are recorded. Independent baseline
evidence is pending, explicitly allowed by #787; it is still mandatory before
claiming comparative improvement or qualification.

**Settled in #803 review:** Release 1 includes open questions and real
follow-ups under the approved outbound contract above, with local refusal
screens and per-request preview. Promotion beyond that still requires the
authorized real-provider run and fresh-operator trial recorded in #797.
The [Release 1 ledger](../reviews/2026-12-13-797-release1-ledger.md) records
per-criterion status at `5cce608e`. The [#792 diagnosis design](ask-jul-diagnose.md)
is design-only pending its own #62/#113 decision.

Maintainer review must settle before implementation: acceptance of these
budgets and optional-profile policy; helper isolation limit; explicit
`ask:use` permission/default grant; custom-text residual leakage risk versus
curated-only launch; one model/endpoint qualification and account retention
policy; named implementer/reviewer and available experiment/WIP slot.
Recommendation: accept the bounded helper/curated-corpus design for a small
tranche, keep free-text default off until reviewed, and defer production
loopback/custom providers. Do not contact participants or send real provider
requests until separately authorized.
