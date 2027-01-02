# Ask Jul: first-time guide

Ask Jul answers questions about Jul from the documentation built into the
binary you are running. It works in the terminal (`jul ask`) and in the
Console (**Help → Ask Jul**). Without any setup it shows the relevant
documentation sections and cites them. With an optional, operator-approved
provider, it can also write an answer from those same sections, but only
after you review and confirm each request.

> **Maturity:** Release 1 candidate, opt-in. Ask Jul is compiled only with the
> `askjul` build tag and is **not** in the published release archives. Answer
> quality with a real provider and operator benefit are still being qualified
> ([#797](https://github.com/victornife/jul/issues/797)). Everything else in
> Jul works the same with or without it.

This guide takes about ten minutes without a provider. It covers:

1. [What Ask Jul does and does not do](#what-ask-jul-does-and-does-not-do)
2. [Check or build a binary with Ask Jul](#check-or-build-a-binary-with-ask-jul)
3. [Your first conversation in the terminal](#your-first-conversation-in-the-terminal)
4. [Ask about this build](#ask-about-this-build)
5. [Edit or clear the conversation](#edit-or-clear-the-conversation)
6. [Optional: connect a provider](#optional-connect-a-provider)
7. [Use Ask Jul in the Console](#use-ask-jul-in-the-console)
8. [Read a result](#read-a-result)
9. [Diagnose a request](#diagnose-a-request)
10. [Review a route correction](#review-a-route-correction)
11. [Review a selective correction](#review-a-selective-correction)
11. [Troubleshooting](#troubleshooting)
12. [Turn it off or remove it](#turn-it-off-or-remove-it)
13. [Privacy questions](#privacy-questions)

A runnable, no-secret version of steps 3, 4 and 6 is in
[`examples/ask-jul`](../examples/ask-jul/README.md).

## What Ask Jul does and does not do

| Ask Jul does | Ask Jul does not |
| --- | --- |
| Find documentation sections that match your question in **this** binary's embedded docs | Read `server.toml`, routes, logs, metrics, support bundles or the clipboard |
| Cite each section with its file and anchor, and say whether the citation is pinned to a clean source commit | Test, plan, apply or reload configuration |
| Answer "does this build include X?" from the binary's own compiled capabilities | Run commands from an answer; answers are plain text |
| Carry a short, editable reference to earlier turns or an explicitly attached, current Diagnose finding | Inspect configuration or logs itself; a finding is only a bounded categorical projection |
| Show you exactly what a provider would receive before anything is sent | Contact a provider unless you confirm that specific request |

Ask Jul explains documentation. To check your own configuration, use the
commands it points you to: `jul check`, `jul lint`, `jul doctor`, the
Console route tester, and plan/apply. Those work whether or not Ask Jul is
present. To ask why one request went to the wrong upstream or failed, use
[Diagnose a request](#diagnose-a-request). It reads Jul's own evidence, is in
every build, and never uses a provider.

## Check or build a binary with Ask Jul

Check whether your binary includes it:

```bash
jul capabilities --json
# In "features", look for "ask_jul": true.
```

If `ask_jul` is false or absent, the binary lacks Ask Jul. A build that
recognizes `jul ask` without the tag prints this pointer to ordinary help
and exits `1`:

```text
Ask Jul is not available in this build. Use jul help, jul check, or jul capabilities.
```

Build from a source checkout (Go toolchain from `go.mod`):

```bash
# Terminal only
go build -tags askjul -o jul ./cmd/jul

# Terminal and Console
go build -tags 'console askjul' -o jul ./cmd/jul

# Add Ask Jul to any other profile by appending the tag, for example
go build -tags 'console importer askjul' -o jul ./cmd/jul
```

On Windows, use `-o jul.exe` and run `.\jul.exe`. Adding `askjul` changes
nothing else in the build: `jul help`, serving and reload behave exactly as in
the same profile without it.

## Your first conversation in the terminal

Run `jul ask` with no question on an interactive terminal. You do not need a
settings file.

```text
$ ./jul ask
Ask Jul — Jul.IA dev (linux/arm64)
Provider: not_configured · credential owner: operator-local
Nothing is sent unless you review and confirm each request.
Suggested questions:
  configuration-authority — What does config_authority mean and how do I change it?
  first-proxy — How do I start and validate a first reverse proxy?
  nginx-importer — Does this build include the NGINX importer?
  route-mismatch — Why can a valid config route a request to the wrong upstream?
Commands: /new, /context, /include, /standalone, /finding clear, /quit. Use `jul ask --settings FILE` to configure provider help.
ask>
```

Type a question in your own words, or a suggested question:

```text
ask> How do I start and validate a first reverse proxy?
Provider egress: not_sent
Ask Jul: disabled (feature_disabled)

Proxy to a backend — docs/getting-started.md#proxy-to-a-backend
Run this local Python upstream in one terminal (bash/zsh):
  …
`jul check` — docs/cli.md#jul-check
Checks configuration structure, stateless runtime prerequisites and configured
static-root directories. …
Source: docs/getting-started.md#proxy-to-a-backend (Jul dev, local source reference; this build is not pinned to a clean commit)
Source: docs/cli.md#jul-check (Jul dev, local source reference; this build is not pinned to a clean commit)
Local help: jul help (docs/cli.md)
```

`disabled (feature_disabled)` only means provider help is off. The excerpts and
sources above **are** the answer, taken from the documentation of the exact
build you are running. `Provider egress: not_sent` confirms that nothing left
your machine.

Now ask a follow-up without repeating yourself:

```text
ask> How do I validate that?
Provider egress: not_sent
Ask Jul: disabled (feature_disabled)

Proxy to a backend — docs/getting-started.md#proxy-to-a-backend
  …
`jul check` — docs/cli.md#jul-check
  …
Earlier conversation: included (chosen by Jul).
Type /standalone to ask it again without the earlier conversation.
```

Jul resolves "that" from the earlier turn, and every turn says whether the
earlier conversation was used and who decided. Jul's decision is a best
reading of your wording, not a rule you have to satisfy, so you can always
reverse it in one step:

- `/standalone` asks the last question again on its own.
- `/include` asks it again with the earlier conversation. Use this for a
  follow-up that Jul read as a new topic. Short follow-ups with nothing of
  their own, such as "Why?", already use the earlier conversation.
- At a provider review, answer `c` to prepare the same question with the
  opposite choice. Jul withdraws the earlier review, so it can never be sent,
  and shows a fresh one for you to confirm.
- `/include` and `/standalone` apply to the last turn. After `/new` or a
  `/context` edit there is no turn to repeat, so ask the question again.
- The repeated turn replaces the one it corrects only when it adds a new
  turn to the conversation. If the repeat is cancelled, fails, is declined at
  its review, or ends without an answer to carry (a clarification, for
  example), the corrected turn stays and you can try again; Jul then shows
  that turn's decision and the step that reverses it. A review shows the decision once; after it, Jul prints only the step
  that reverses it.
- Including the earlier conversation sends it with the question for review.
  If Jul reads the question as complete on its own, it still chooses the
  documentation from the question's own words, so an earlier topic cannot
  displace the sources the question needs. If it finds nothing on its own
  words, Jul looks it up against the turns you included, but only when its own
  words already cover a real share of an included topic. An unrelated
  question that shares one word, such as "What is the best route for a
  hiking trip in Patagonia?" after a routing answer, still finds nothing.

If there is no earlier turn and the question has nothing else to look up, as
in "How do I validate that?", Jul asks you to name what you mean
(`clarification_needed`). Type `/standalone` to look it up as written instead.
If a question that refers back could follow more than one earlier question
and its own words do not point to one of them, as with "Why?", "What should I
change?", "Which is better?", "Is it supported?" or "Is that the default?"
after answers about different topics, Jul asks which one
(`ambiguous_context`); remove the others with `/context drop N`. "Why does
that route have priority?" names the route answer, so it goes on. `jul ask --standalone` needs a question; in a session, use
`/standalone` instead. A question such as "How do I configure that route for HTTPS
traffic?" is looked up from its own words. A dummy "it", as in "Is it possible
to validate a configuration?", is not a reference, so that question is
answered directly.

Earlier turns only resolve references. A self-contained question, such as
"How do I configure retries for an upstream?" after the first-proxy answer,
gets exactly the sources it would get in a new conversation, so you can
change topic without clearing anything; the old conversation is not included
in its provider preview or request. "That" introducing a clause is also
self-contained: "How do I check that the configuration is valid?" reaches the
configuration-check guidance. An unrelated question is never treated as a
follow-up:

```text
ask> What is the capital of France?
Provider egress: not_sent
Ask Jul: insufficient_evidence (no_matching_sources)
Local help: jul help (docs/cli.md)
Try one of these:
  …
```

Type `/quit` (or press Ctrl+C at the prompt) to leave. To try the commands the
answer recommends, follow the [Getting started](getting-started.md#proxy-to-a-backend)
section it cited.

One-shot use is also available. Without an interactive terminal (a script,
a pipe or CI), Ask Jul reads local documentation only and never sends:

```bash
jul ask "What does jul check do?"
printf '%s\n' "How do I validate a configuration with jul check?" | jul ask
jul ask --standalone "Does it support TLS?"
```

A one-shot question has no earlier conversation. `--standalone` looks it up as
written instead of asking you to name what "it" refers to; if the
documentation has nothing on it, Jul says so.

## Ask about this build

Questions about optional features are answered from the running binary:

```text
$ ./jul ask "Does this build include the NGINX importer?"
Provider egress: not_sent
Ask Jul: unsupported (required_capability_not_compiled)
This build does not include: importer.

Source: jul capabilities --json (generated from this binary, Jul dev)
```

`unsupported` is a correct answer, not an error: the feature exists in Jul
but not in this binary. Jul cites the running build's capability list without
including setup excerpts for the unavailable feature. In a build that includes
the importer, the same question returns the importer guidance. Naming the
feature in words works the same way: "Web Application
Firewall", "WebAssembly", "QUIC" and "HTTP 3" are read as `waf`,
`wasm_plugins` and `http3`. Naming a feature only to rule it out does not: "How do I configure a
reverse proxy without using WebAssembly?" answers with the core reverse-proxy
guidance on every build. Ask Jul recognises "without", "instead of", "rather
than", "avoid", "except", "excluding", "neither", "not using", "don't use",
"don't need", "with no" and "with disabled". It also recognises a feature
that "with", "while", "leaving", "keeping", "when" or "but" switches off
("with WAF disabled", "while leaving WAF disabled", "keep WebAssembly plugins
turned off", "with WAF and WebAssembly both disabled", "with WAF set to off")
or names as not on ("with WAF not enabled", "with WASM never loaded"). "Why
is WAF disabled?", "How do I get WAF disabled?" and "Why is WAF not enabled?"
still ask about `waf`, as does "with WAF enabled". An exclusion covers a list
("without WAF or WebAssembly", "neither WAF nor WASM") and ordinary modifiers
("without enabling the optional WebAssembly plugins"). It ends where the
question turns positive: "without WAF and with WebAssembly plugins" still
asks about `wasm_plugins`, as does a new clause after a comma ("We don't use
WAF, WASM plugins are what we need"). "no-WAF" and "WAF-free" exclude `waf`,
and "not without WAF" requires it. Filler after an exclusion is skipped
("without having to enable WAF", "without the need for a WAF", "without
relying on WAF"), `&` and `/` join a list ("without WAF & WASM", "without
WAF/WASM"), and a contracted or plain negation excludes too ("when WAF isn't
enabled", "WASM isn't compiled in", "we don't have WAF"). An exclusion never
changes which curated answer you get. Asking for the lacking feature is not an
exclusion ("I don't have WAF enabled, how do I turn it on?"), nor is "keep"
or "leave" as the question's own verb ("How do I keep the WAF off for
/health?"). An excluded feature stays excluded in follow-ups: "Which rules
does it apply?" after a reverse proxy "without WAF" is not a WAF question,
until a later turn asks for WAF.

A curated question answers only for the features its sources cover: "How do
I start a reverse proxy with WAF?" is a WAF question, unsupported on a build
without `waf`. A feature that no page documents on its own ("Kubernetes
discovery", "Kubernetes service discovery", "discover upstreams from
Kubernetes", "EndpointSlices", "Consul") is still reported as unsupported on a build that lacks
it, citing the build's capability list.

A feature you want only where the build has it does not block the answer
either: "How do I set up HTTP/3, optionally with WAF?" ("with or without",
"if available", "if possible", "where supported") answers with the HTTP/3
guidance on a build with HTTP/3 and without WAF, and adds "This build does
not include: waf." A tail marks only a feature joined to something the
question names before it, by another feature, "with", "behind", "using",
"protected by", "in front of", "on top of", "as well as" or a similar word,
or "and" or a comma after a subject ("HTTP/3 with WAF if
available", "With WAF if available, how do I configure caching?", "HTTP/3 and configure WAF if available", "caching and WAF if
available", "How do I set up HTTP/3? WAF if available."), and the missing
feature's "if available" does not steer the answer. Verbs alone do not: "How
do I configure WAF if possible?", "How do I tune WAF rules if available?" and
"How do I install, configure and enable WAF if available?" still ask about
WAF, and so does "How do I start using WAF if available?", where nothing
comes before "using". A leading optional phrase is still an add-on when the
rest of its clause names a subject ("Using WASM plugins where supported, how
do I rewrite headers?"). The product name also counts as a subject despite
being ignored as a ranking stopword ("How do I start Jul with HTTP/3 if
available?"). A follow-up that only adds such a feature ("Optionally
with zstd?" after a caching question) stays on the earlier topic. DNS or
Consul discovery on Kubernetes needs no `kubernetes` support. A feature that
only qualifies what you ask about ("How do I avoid ACME rate limits?", "Why
is my browser not using HTTP/3?", "How do I avoid ACME challenge failures?",
"How do I renew certificates without ACME downtime?", "How do I renew
certificates without ACME failing?", "How do I avoid WAF blocking uploads?")
is the subject, not an exclusion, while "avoid a Consul dependency" or "avoid
WASM lock-in" excludes it. Only words in the same clause qualify the feature:
"How do I serve HTTPS without ACME? Failing that, how do I use my own
certificate?" excludes ACME. A list of excluded features continues into a
parenthesis that only extends it ("without WAF (or WebAssembly)", "with WAF
(and WASM) disabled", "with WAF (disabled)", "without (WAF)", "with WAF
(if available)"), and "a reverse proxy (no WAF)", "(WAF disabled)", "(no
WebAssembly plugins)", "(both WAF and WebAssembly disabled)" or "(no WAF, no
WebAssembly)" excludes what it names; anything else in a parenthesis stays
inside it, so "rate limiting (without WAF) and WebAssembly plugins" asks
about WebAssembly. A list continues past a sentence break only for "nor" or for "or" and a feature that ends
the sentence ("Without WAF. Or WebAssembly." excludes both). A new sentence
starts a new question: "How do I serve HTTPS without ACME? And HTTP/3 too?"
asks about HTTP/3, and "I run Jul with Consul. Removed services still get
traffic, why?" asks about Consul. A feature
you leave out never blocks the answer and its pages are left out ("How do I
monitor latency without OpenTelemetry traces?" answers from the metrics and
tracing configuration on a build without `otel`; "How do I serve HTTPS without
ACME? Rate limits are a problem." answers on a build without `acme` or
`http3` rather than refusing over an HTTP/3 page the question never asks
about), but the rest of the question
still needs what it needs: "How do I proxy TCP without OpenTelemetry metrics?"
is unsupported on a build without `stream_proxy`, and "How do I proxy gRPC
streams without WAF?" is unsupported on a build without `grpc`. A feature is named only by its whole name: "How do I route
application traffic to a web server through a firewall?" is not a WAF
question, because those words occur apart.

[Ask Jul feature coverage](ask-jul-coverage.md) lists each feature family and
the builds that include it. It also shows how far Ask Jul goes for that family:
whether it explains, diagnoses, proposes or verifies. Where Ask Jul stops, the
page names the native command to use instead.

## Edit or clear the conversation

Jul keeps up to three earlier turns. For each one it keeps the question, a
one-line answer reference and the cited topic IDs. A turn answered from local
documentation carries only `Local guidance: <section headings>`, not the
excerpt text. Inspect it with `/context`:

```text
ask> /context
{
  "turns": [
    {
      "question": "How do I start and validate a first reverse proxy?",
      "answer": "Local guidance: Proxy to a backend; `jul check`",
      "topic_ids": [
        "first-proxy",
        "cli-check"
      ]
    }
  ]
}
Edit with /context clear, /context drop N, /context question N TEXT, /context answer N TEXT, /context topic add|drop ID.
```

| Command | Effect |
| --- | --- |
| `/context` | Show what will be carried into the next question |
| `/context drop N` | Remove turn N |
| `/context question N TEXT` / `/context answer N TEXT` | Replace a carried question or answer; Jul screens edited text again |
| `/context topic add ID` / `/context topic drop ID` | Add or remove a cited topic |
| `/context clear` | Remove all carried context |
| `/new` | Start a fresh conversation |
| `/include` | Ask the last question again with the earlier conversation (not after `/new` or a `/context` edit) |
| `/standalone` | Ask the last question again on its own, or look up a question Jul asked you to clarify as written |

When the carried turns grow too large, Jul drops the oldest first. Nothing is
written to disk.

## Optional: connect a provider

Provider help is off unless you choose it. With a provider, Jul sends the
question, the carried turns, public build facts and the cited excerpts so the
model can write an answer grounded in them. Before you start:

- Use a provider and model your organisation has approved for this data.
- Keep the credential in your secret manager. The settings file only
  *references* it.
- Budget a few minutes for setup. In trials, provider setup time counts
  toward the time Ask Jul costs you.

### 1. Write a private settings file

Start from [`examples/ask-jul/provider.example.toml`](../examples/ask-jul/provider.example.toml):

```toml
enabled = true
endpoint = "https://api.example.invalid/v1/chat/completions"
allowed_host = "api.example.invalid"
model = "YOUR_APPROVED_MODEL"
credential_ref = "${env:JUL_ASK_JUL_CREDENTIAL}"
```

| Key | Rule |
| --- | --- |
| `enabled` | `false` keeps provider help off; local help still works |
| `endpoint` | `https://`, port 443, path exactly `/v1/chat/completions` (an OpenAI-compatible Chat Completions API), no user info, query or fragment |
| `allowed_host` | Must equal the endpoint host; IP addresses are refused |
| `model` | Required, at most 128 characters |
| `credential_ref` | Exactly one `${env:NAME}` or `${file:/path}` [secret reference](secrets.md); never the key itself |

No other keys are accepted. The file must be at most 8 KiB and readable only
by its owner:

```bash
mkdir -p ~/.config/jul
cp examples/ask-jul/provider.example.toml ~/.config/jul/ask-jul.toml
$EDITOR ~/.config/jul/ask-jul.toml        # set your approved endpoint, host and model
chmod 600 ~/.config/jul/ask-jul.toml      # Linux and macOS
```

On Windows, keep the file in your user profile, where only your account can
read it.

### 2. Make the credential available

Inject the credential with your secret manager so it is not stored in shell
history:

```bash
# Example only; prefer your secret manager's run/inject command.
export JUL_ASK_JUL_CREDENTIAL="$(your-secret-tool read ask-jul-key)"
```

Jul reads the credential only after you confirm a send, and only for that
request. It never writes it to the terminal, logs, the Console or the
provider request body.

### 3. Ask, review, then confirm or cancel

```bash
jul ask --settings ~/.config/jul/ask-jul.toml
```

Each question now stops at a review screen before anything is sent. The
screen shows the destination, model, credential owner, exact question, every
carried turn, the build facts and the complete documentation excerpts. Read
it, then answer the prompt, for example
`Send this request? Type K7MX to send, or press Enter to cancel:`. Each review
shows its own fresh four-character code, and only typing that code (in either
case) sends that request. Enter or `n` cancels; any other answer, including
`y`, `yes` or an earlier review's code, also cancels and tells you so. A
cancelled review is retired and nothing is sent. Because consent names the
review it answers, nothing typed early, or delivered late by the terminal, can
send a request you have not seen. Lines typed while Jul prepares a review,
including after `c`, are also ignored, and Jul says how many it ignored.

To check your settings without sending, run any question without a terminal.
Jul parses the file and shows local help:

```bash
jul ask --settings ~/.config/jul/ask-jul.toml "How do I validate a configuration with jul check?" </dev/null
# No provider request was sent: confirmation requires an interactive terminal.
# Provider egress: not_sent
```

**Ctrl+C:** during a request it cancels only that request and keeps your
conversation. Jul reports whether the provider received it (`not_sent`, `sent`
or `unknown`). At the `ask>` prompt it ends the session with exit code 130.

The CLI confirms only when both standard input and standard output are
interactive terminals. If the review screen cannot be fully written, Jul stops
without asking.

## Use Ask Jul in the Console

The Console panel needs a binary built with **both** `console` and `askjul`.

### 1. Grant `ask:use`

Ask Jul requires [Console RBAC](security-posture.md#console-rbac-hp-02--adr-0010--delivered-opt-in) and a role that lists `ask:use` by
name. No built-in role grants it, and neither do wildcards such as `*` or the
legacy single admin token. Add a role that includes it and assign it to the
people who should use the panel:

```toml
[admin.rbac]
enabled = true
default_role = "viewer"

[[admin.rbac.roles]]
name = "viewer_with_help"
permissions = ["status:read", "config:read", "ask:use"]

# RBAC requires at least one admin principal so you cannot lock yourself out.
[[admin.rbac.principals]]
name = "deployment-admin"
role = "admin"
token = "${env:JUL_DEPLOYMENT_ADMIN_TOKEN}"

[[admin.rbac.principals]]
name = "first-operator"
role = "viewer_with_help"
token = "${env:JUL_FIRST_OPERATOR_TOKEN}"
```

The built-in `admin` role does not include `ask:use`. Give an administrator
a custom role if they also need the panel. Validate the configuration with
`jul check -config server.toml` before you restart. A user without `ask:use` still has the rest of the Console. The
server checks the permission when it prepares a request and again before it
sends one.

### 2. Optional: point the server at provider settings

The Console server reads provider settings only from the
`JUL_ASK_JUL_SETTINGS` environment variable. The CLI does not read it.

```bash
chmod 600 /etc/jul/ask-jul.toml
JUL_ASK_JUL_SETTINGS=/etc/jul/ask-jul.toml ./jul -config /etc/jul/server.toml
```

This file and its credential belong to the deployment administrator; the
panel shows the credential owner as `deployment-admin`. Jul reads the file on
every request, so edits take effect without a restart. Any review prepared
before an edit is refused with `settings_changed`. Without the variable,
the panel gives local documentation help only.

### 3. Ask and follow up

1. Open the Console (for example `http://127.0.0.1:9090/`), sign in with your
   token, and choose **Help → Ask Jul**.
2. The **Build and provider** section shows the binary's version, commit,
   platform, compiled capabilities, documentation-manifest digest and provider
   state.
3. Pick a **Suggested questions** button or type a question, then choose
   **Prepare answer**.
4. Read the cited excerpts. Ask a follow-up such as "How do I validate that?"
   **Follow-up context (editable, in memory)** shows the carried turns and
   topics, and you can edit or remove them.
5. Every answer and review shows **Earlier conversation: included** or **not
   included**, and whether Jul or you decided. Choose **Include earlier
   conversation** or **Leave out earlier conversation** to prepare the same
   question again with the opposite choice. If Jul asks you to clarify a
   question in a new conversation, **Look this up as a standalone question**
   looks it up as written.
6. With a provider configured, **Review before sending** lists the exact
   question, each **Carried turn**, the build facts and the **Documentation
   excerpts**. Excerpts render as Markdown; expand **Show exact source text
   sent** to inspect the raw text. Choose **Send to provider** or **Cancel**.

The review always matches what will be sent:

- Editing, removing or clearing carried context **withdraws** an open review.
  **Send to provider** disappears at once, and the status line first says the
  review was dismissed here, then reports Jul's answer:
  - "Jul withdrew the earlier review" — the server retired its token.
  - "Jul did not confirm the withdrawal" — the Console could not reach Jul
    after one retry. The review still cannot be sent from the page, and Jul
    discards it at the expiry time shown.
- Switching the earlier conversation on a review withdraws it the same way.
  The fresh review appears only after Jul confirms the withdrawal, as in the
  CLI. If Jul cannot confirm it, the new request is withdrawn too, nothing is
  shown to send, and the corrected turn stays so you can switch again. The
  corrected turn also stays, with its answer and decision, if you cancel the
  fresh review, leave the page, or the repeat carries nothing forward. A
  clarification adds no turn, so **Look this up as a standalone question**
  shows that lookup's own result, even when it finds nothing.
- **Cancel** on a review, **New conversation**, leaving Help, or closing the
  tab withdraws the same way. Withdrawal never needs a working provider: it
  succeeds even if the settings file is invalid, disabled or gone. Prepare
  again to review the new request.
- Leaving the page clears the local review before Jul is asked to withdraw
  it. Returning with browser Back also clears any restored review, including
  when the withdrawal failed; prepare again for a fresh consent token. Answers
  that had already arrived stay, with their decision and switch action.
- If the context changes while Jul is still preparing, that preparation is
  discarded and withdrawn.
- **Cancel request** while a send is in flight stops waiting and keeps the
  conversation. Provider egress is reported as `unknown` because the provider
  may already have received the request.

The **Routes** page links to Ask Jul with the route-selection topic
preselected. That link carries no route, host, upstream or configuration
value. To test a real route, use the route tester on that page.

From a Diagnose finding, **Open Ask Jul with this finding** moves to Help while
keeping the finding in the current Console session's memory. The related
finding stays visible with its target, its freshness at capture and its next
check. Jul checks the serving target when preparing and confirming a review;
new traffic can still make its evidence stale. Stale or invalid findings cannot
be attached. **Return to
Diagnose** restores the same view without rereading evidence. A current finding
can be included in an Ask Jul request only as its schema, allowlisted code,
conclusion, freshness and up to eight categorical evidence entries. The summary,
request, host, path, IDs, target versions, listener/upstream names and raw
evidence are not included in the provider request. Target identifiers are sent
privately to Jul to bind the review to the serving snapshot; they never enter
the provider payload. The exact projection appears in the normal
provider review and requires per-request confirmation. Provider-off Ask Jul
uses the finding categories to select local documentation and suggest checks,
and sends nothing to a provider. Ask Jul does not analyze free-form details.
Use **Ask about route selection** to prepare a documentation question; provider
use still requires the usual exact-request review and confirmation.
Your Ask Jul conversation, its answers and editable follow-up context stay in
the same Console memory while you visit Diagnose or another page, so reopening
Ask Jul continues where you left off. A review that was open when you left is
withdrawn and must be prepared again; Ask Jul says so when you return.
Replacing or removing the finding invalidates the previous finding's retry and
any open review.
Reopening Ask Jul from a finding adds the route-selection topic to a kept
conversation only when it fits the published carried-topic limit. When the
conversation already carries the maximum, Ask Jul leaves the conversation
unchanged and says so; remove a topic or start a new conversation to add it.
**Remove local finding** detaches only the finding and keeps the conversation;
use **New conversation** to start over.
Refreshing or changing the Console identity clears the in-memory handoff and
the conversation.
Diagnose and its direct workflow remain usable without `ask:use` or an Ask Jul
build, and returning to a finding does not make it fresh; choose **Diagnose**
again when you need current evidence.

## Read a result

Every result has a **status**, an optional **reason**, and a **provider
egress** value.

The Console renders Markdown in answers and local guidance excerpts, including
headings, lists, tables, links, quotes and fenced code. Raw HTML and images are
not rendered. Plain text keeps its original line breaks, and links open in a new
tab without an opener relationship. Excerpts may be truncated.

| Status | Meaning | What to do |
| --- | --- | --- |
| `available` | A provider answer grounded in the cited excerpts | Check it against the sources before acting |
| `disabled` | Provider help is off; the excerpts are the answer | Read the cited sections |
| `unsupported` | The feature needs a build tag this binary lacks | Build with the tag named in the cited section |
| `insufficient_evidence` | No matching documentation in this release | Rephrase, use a suggested question or `jul help` |
| `clarification_needed` | "that" or "it" has nothing to refer to, or the provider asked for detail | Name the command, setting or feature |
| `input_refused` | The question looked like a secret, config, log or bundle | Remove private material; ask about the concept |
| `consent_required` | You cancelled the review | Nothing was sent |
| `unavailable` | Settings, credential, provider or helper problem | See [Troubleshooting](#troubleshooting) |
| `permission_denied` | Console user lacks `ask:use` | Ask an administrator for the permission |
| `busy` / `rate_limited` | Too many requests at once | Wait, then retry |

| Provider egress | Meaning |
| --- | --- |
| `not_sent` | Nothing left this machine |
| `sent` | The provider received the request |
| `unknown` | The request may have reached the provider (for example, cancelled in flight) |

Each source line says how far you can trust its provenance:

| Label | Meaning |
| --- | --- |
| `source pinned to commit C; package not verified` | A clean build; the citation links to that commit's documentation |
| `local source reference; this build is not pinned to a clean commit` | A modified or development build; the excerpt came from the binary, but there is no commit link |
| `generated from this binary, Jul X` | Facts produced by `jul capabilities --json` in this binary |
| `package verified` | Reserved for attested release packages; not yet issued |

Exit codes for `jul ask`: `0` help shown, request completed, or provider use
cancelled; `1` Ask Jul unavailable or the provider request failed; `2` invalid
usage, oversized input or locally refused input; `130` Ctrl+C at the prompt.

## Diagnose a request

> **Maturity:** provider-off source qualification for the scenarios and build
> profiles in the [coverage matrix](ask-jul-coverage.md). The
> [qualification ledger](reviews/2026-12-13-797-release1-ledger.md#merged-source-qualification)
> separates these disposable fixtures from published-package and operator-trial
> evidence.

`jul diagnose` and **Operations → Diagnose** in the Console show the same
`jul.diagnosis.v1` finding from `POST /api/v1/diagnose`. Start with an exact
request, [triage a route without a request ID](#triage-without-a-request-id),
inspect [listener or backend TLS](reviews/2026-12-13-797-release1-ledger.md#integrated-operator-walkthrough),
or [investigate a change](#investigate-a-change-and-verify-recovery).
The command is in every build; individual questions may require optional
capabilities. It does not need the `askjul` tag, a provider or `ask:use`.
Reading a finding sends no traffic and changes nothing. An explicit check
or native action requires its own authorization.

For a withdrawn upstream member, use the [bounded member-drain
status API or Console member detail](upstreams.md#bounded-observation-and-explicit-forced-termination)
to establish process-local safe-to-stop evidence. The request diagnosis is not a
drain-status observation, and Ask Jul cannot authorize or execute forced member
termination. Its explanation does not replace the operator's explicit confirmation
and independently authorized force permission.

For the default route question, the finding keeps four facts apart:

| Field | Source | Meaning |
| --- | --- | --- |
| Simulated | The serving configuration's router | The location and target the serving generation selects for this method, host and path now. This is not the configuration file on disk. |
| Observed | The access-log tail | The status and `upstream_reason` that Jul recorded for this `X-Request-ID` |
| Upstream attribution | The same access record: each upstream attempt in order, and the responder | `observed` when the record lists every attempt; `unattributed` when no attempt was made or the record predates attribution; `unknown` when attempts were truncated or the record contradicts itself. Jul never infers a responder from a status or a Jul-generated error. |
| Conclusion | The rules in the [diagnosis specification](specs/ask-jul-diagnose.md) | `observed`, `likely` or `unknown`; without observed attribution it is `unknown` |

The record states attempts and the responder separately: a backend that was
attempted but failed is not the responder, and a 502 that Jul generated has no
responder. The record also carries the generation that handled the request. A
request that a reload overtook is compared with nothing in the new generation:
the finding is `evidence.stale_generation` and still lists its attempts.

**Permissions.** `status:read` shows the simulation. `observability:read` adds
the request's access record. Without it the finding is
`evidence.permission_denied` and still shows the simulation. `config:write` is
not needed, and `ask:use` alone grants nothing here (HTTP 403).

**Limits.** One request ID, at most 512 records and 1 MiB read, 2 seconds,
and one diagnosis at a time per principal. The 2-second budget covers routing
and the evidence read: when it expires, the finding is
`evidence.limit_reached` without waiting for a slow read to finish, and that
diagnosis keeps your slot until the read returns.

**What the finding shows.** Targets appear as the published configuration
writes them, as in `jul status`: a `${env:NAME}` or `${file:...}` reference
stays unresolved. URL userinfo and the query and fragment of any target,
including a relative redirect, become `REDACTED`. An upstream pool is named
only when the redacted target names a configured pool.
When redaction changes a target or the published target contains an unresolved
reference, `simulation.intent` is `unknown` for a URL comparison; an intended
pool name that matches the configured `upstream` can still be reported as
`matches`. The published display is not compared as though it were the
resolved target.
Attempted backends appear as `host:port`. A backend address that contains, or
is part of, a resolved secret appears as `***`; the finding then compares
nothing and says so.
An attempt's response status does not by itself identify the responder:
`responder` appears only when Jul relays that upstream response. If WAF
replaces an origin 200 with a 403, the 200 remains an attempt and no responder
is named. An empty attempt list in an attribution-capable record also does not
prove that no attempt occurred; Diagnose reports unknown attribution and
points to the upstream logs. When the record has no attempt count, CLI and
Console say the count is unavailable rather than displaying zero.
The finding never carries a resolved secret. If the published and serving
configurations cannot be aligned, the simulation is withheld.
A withdrawn location still appears as the match, with action `withdrawn`
and no upstream target: the withdrawal gate returns 403 before proxying.
The simulation uses HTTP. If the server block enables `redirect_https`, the
finding instead shows the listener's `redirect_https` action with no location
or upstream target; the redirect runs before location selection.
A redirecting location rewrite shows action `rewrite_redirect`, retaining
the matched location but omitting its configured target and upstream. Internal
rewrites that continue to the configured action still show that action.
Suggested HTTPS requests preserve the request hostname in the URL for TLS SNI
and certificate verification, using `--connect-to` to dial the selected listener
directly. They do not disable certificate verification.

**What it cannot decide.** The diagnosis takes no request headers or query
string. When `match.headers`, `match.query`, or the CORS preflight headers
`Origin` and `Access-Control-Request-Method` could change the winner, the
finding is `route.indeterminate` and names the missing routing inputs.
It does not guess the fallback. The access-log tail stores a redacted or
shortened path and only part of a bracketed IPv6 host. If the supplied path or
host differs from what the tail can store, the match by request ID cannot be
confirmed, and the finding is `evidence.ambiguous`.
When a supplied intended target cannot be compared, Diagnose does not
conclude whether the simulated route is right or wrong; it reports
`evidence.target_unattributed` and a native next check. A matching configured
pool name remains comparable.

The request scheme defaults to HTTP. Pass `--scheme https` (or choose
**HTTPS (TLS)** in the Console) when diagnosing a request that arrived over
TLS; this matters for listeners that redirect plain HTTP to HTTPS.

### Diagnose an exact reload

The **reload** question answers what one managed apply recorded and what is
serving now. It reads the exact process-local managed-apply ID and joins that
receipt with a separate current serving-status read; it never substitutes
`last_apply`. In the Console, select **What happened to this exact managed
apply?** and enter the ID. In the CLI:

```bash
jul diagnose --question reload --apply-id rl_abcdef123456_4 \
  --endpoint http://127.0.0.1:9090 --token-file ./reader.token
```

This question requires `status:read`, is provider-off, and makes no changes.
Pending and finalizing transactions (including `saved_not_live`) are
provisional. Re-read the same ID with `jul status --apply-id ID --json` after
the reported deadline; a terminal receipt is historical if its effective
`serving_version` or recorded publication identity differs from current
status. A matching fingerprint alone does not establish that the same
publication is current. `no_change` remains `no_change`: persisted source or
metadata may change without a new published generation. A staged restart is
reported only when its recorded candidate fingerprint matches the current
managed pending candidate; that match does not prove which stage operation is
current. Source `base_version` and persisted fingerprints are not comparable to
the effective serving identity. If the record is missing, expired, malformed,
from another boot, or inaccessible, the finding says what could not be
established. A file-owned reload without a compatible managed receipt is not
inferred from the disk or a global latest result.

### Investigate a change and verify recovery

Select **What changed, and is recovery verified?** in **Operations → Diagnose**,
or use `question: "change"` at `POST /api/v1/diagnose`. Supply a stable route
ID and the HTTP method, host, path without query, and bound listener. For a
managed change, include the exact original apply ID. When authorized, the
finding shows the exact receipt, its publication activation, the current
disk and serving source identities, and the History snapshot bound to that
operation. Neither a later failure nor a matching fingerprint proves cause.

To compare traffic, enter the current route request ID and, for a current
publication, an optional prior route request ID. Jul checks that the completed
requests match the same method, host, path and listener. You can enter the path
as sent, including repeated slashes; lookup applies the same normalization as
exact-request lifecycle diagnosis. Jul also checks that the earlier
request belongs to the preceding serving publication. A rejected candidate
can consume a generation number without serving. A missing or duplicate
match does not establish a comparison.

Recover separately through the managed History workflow or the file owner.
Then observe fresh requests on the affected and distinct control routes.
Submit both request IDs, the expected **canonical source** fingerprint (not an
`ev1:` serving version), and the exact rollback receipt or consecutive prior
and expected restored activations on the same boot:

```bash
jul diagnose --question change --route-id api --host example.com \
  --listen 127.0.0.1:8080 --path /catalog --apply-id "$original" \
  --recovery-apply-id "$rollback" --restored-source-version "$source" \
  --control-route-id control --route-request-id "$affected_request" \
  --control-request-id "$control_request" --json
```

For file-owned restore, replace the apply flags with
`--prior-activation`, `--restored-activation`, and `--target-boot`. A
restart or intervening publication cannot verify a previously named activation.
Recovery requires matching persisted and serving source and two distinct
exchanges with attributable upstream success, both completed in the same
healthy sample window. A cache hit, a local response, or an unsupported
protocol without native upstream attribution cannot verify recovery. Recovery
also remains partial when access records or compatible route samples are
unavailable.
Reads require `status:read`; disk comparison, History and traffic also require
`diagnose:disk`, `history:read` and `observability:read`, respectively. The
question neither sends verification traffic nor publishes, rolls back or
writes History.

### Follow one completed request

In **Operations → Diagnose**, select **What happened in this exact request?**
and enter the method, host, path without query, and `X-Request-ID`. Add the
listener and use HTTPS where needed. The equivalent CLI is:

```bash
jul diagnose --endpoint http://127.0.0.1:18094 --token-file ./reader.token \
  --question lifecycle --host example.com --path /catalog --request-id follow-1 --json
```

Use `question: "lifecycle"` with the same scope at `POST /api/v1/diagnose`.
Jul first binds exactly one retained completed exchange in the current
generation. The ID is a lookup hint, not an authorization or a join key.
The result separates recorded response status from delivery and shows ordered
attempts without inventing a responder for a truncated prefix. Cache and WAF
evidence join only when a private reference recorded during the request can
still be verified by its owner. Cache samples require `cache:inspect`; WAF and
access evidence require `observability:read`. Independent sources can expire
or be disabled. A missing source or attempt does not establish non-dispatch.
If the node-wide cache ring overwrote recent decisions, the finding still
shows retained, verified decisions and discloses possible omissions. A
recorded stale-cache response keeps the failed origin dispatch in the
lifecycle and identifies the cache as the last observed stage, unless a
later stage was recorded. A gRPC transport failure does not imply a backend
application status.
When exact evidence is unavailable, use route triage.

**Open Cache Invalidation** rechecks the current cache finding and purge
grant. It opens the native tool with only host and route display context and
an empty selector. It does not copy the query, request a preview, or purge
anything. The separate guided exact-URL action still requires its native
preview and approval.

### Triage without a request ID

In **Operations → Diagnose**, select **Which scope is affected without a
request ID?**. Choose a stable route, named HTTP(S) pool, bound HTTP
listener, or the node. This works with access records and the provider
off and does not need a metrics collector. For example:

```bash
jul diagnose --endpoint http://127.0.0.1:18094 --token-file ./reader.token \
  --question triage --route-id catalog --window-seconds 10 --json
```

Use `--pool catalog-origin --pool-scheme http` or `--listen 127.0.0.1:18084`
instead of `--route-id`, or omit the selector for the node. For the disposable
[loopback configuration](../examples/ask-jul-baseline/diagnose/triage.toml),
start `jul serve -config examples/ask-jul-baseline/diagnose/triage.toml`,
omit `--token-file`, and send `curl -i http://127.0.0.1:18084/catalog`
after the initial window becomes available to produce a relayed backend 503.
Refresh triage after the next sample. The API accepts
`{"question":"triage","route_id":"catalog","window_seconds":10}` at
`POST /api/v1/diagnose`. The API's `triage` object is also in CLI JSON
under `.diagnosis`.

Compare the **sampled** completed exchanges and owner-classified failures
with any **current** pool eligibility and active/pending pressure. `affected`
counts the union of final HTTP 5xx and classified refusals, not the sum
of two counters. A class describes a completed exchange in the sampled
population, not a particular request. A relayed backend 5xx differs from
Jul's own timeout or refusal; an unclassified 5xx does not identify a stage.
Named pool counts include only exchanges that entered that proxy pool.
An early admission refusal can be visible at route/listener/node scope
without appearing at pool scope. Pre-HTTP connections, health probes and
individual retries are not part of the sampled population.

The result says when it fell back to a pool or listener. Route labels are
off by default; enable `[observability.metrics] route_label = true` and
configure `route_id` to get route-level series. Inspect `_unmatched` and
`_unidentified` separately from ranked configured routes. A status-only
principal can read current pool pressure but not sampled impact or rankings.
After start or publication, wait for compatible samples. An unavailable,
expired, reset or gapped window is not evidence of zero traffic; a
`no_traffic` window is. Refreshing the read neither sends requests nor
changes configuration.

### First use

You need a running Jul with access logging enabled, which also feeds the
access-log tail. You also need a token with `status:read` and
`observability:read`, and a request with a known `X-Request-ID`:

```bash
# 1. Note the serving target before you send the request.
jul status --json --endpoint http://127.0.0.1:9090 --token-file ./reader.token \
  | jq '{serving_version, boot_id}'

# 2. Send the request with your own request ID.
curl -sS -o /dev/null -w '%{http_code}\n' \
  -H 'X-Request-ID: walk-1' http://127.0.0.1:18081/api/

# 3. Ask why it went where it went.
jul diagnose --endpoint http://127.0.0.1:9090 --token-file ./reader.token \
  --host 127.0.0.1:18081 --path /api/ \
  --request-id walk-1 --intended-target http://127.0.0.1:18083
```

On the [diagnosis fixture](../examples/ask-jul-baseline/diagnose/README.md),
where `/api/` is wrongly captured by an exact location, the output is:

```text
Diagnosis: route.unexpected_selection (conclusion: likely)
Request walk-1 returned 200. Jul attempted 127.0.0.1:18082 (response 200); 127.0.0.1:18082 produced the response Jul relayed. The serving configuration selects the exact location /api/ on 127.0.0.1:18081, which proxies to http://127.0.0.1:18082, not the intended target http://127.0.0.1:18083.

Simulated (serving):  exact /api/ on 127.0.0.1:18081 -> proxy http://127.0.0.1:18082 (intended target: differs)
Observed (access_log.tail):  GET 127.0.0.1 /api/ status 200 at 2026-12-13T23:48:44.455099078Z in generation 1; 1 upstream attempt(s)
  Attempt 1:  127.0.0.1:18082 response 200
  Responded:  127.0.0.1:18082
Upstream attribution:  observed
Target:  serving_version ev1:8934…32b7, boot_id 1307d710c7ae, generation 1 (freshness: current)
Next check:
  Change the exact location /api/, or add a more specific one, so /api/ reaches http://127.0.0.1:18083; then send the request again.
  Request (Jul sends nothing):  curl -sS -o /dev/null -w '%{http_code}\n' -H 'Host: 127.0.0.1:18081' -H 'X-Request-ID: diag-…' -- 'http://127.0.0.1:18081/api/'
  jul status --json  (GET /api/v1/status)  [status:read]: compare serving_version and boot_id with the finding's target: both equal is current, either different is superseded
  Docs:  docs/configuration.md#serverslocations
Read:  2 evidence reads, 1 records, 369 bytes, 0 ms; provider not_used
```

Read it top-down. The simulation shows that the serving configuration sends
`/api/` to `:18082`, not the intended `:18083`, and the record agrees: Jul
attempted `:18082` once, and `:18082` answered. Because the attempts match the
simulation and the simulation misses the intended target, the conclusion is
`likely` rather than `observed`: the route choice is what you change. If you
pass `--sent-under-version` and `--sent-under-boot` from step 1 and the
serving target has changed since, the finding becomes
`evidence.stale_generation`. The request then belongs to an older generation,
and the simulation no longer describes it.

When the intended upstream is down, the same command reports what Jul
attempted and that nothing answered:

```text
Diagnosis: upstream.error_observed (conclusion: observed)
Request walk-3 returned 502 with upstream error upstream_connect_failed. Jul attempted 127.0.0.1:18083 (upstream_connect_failed); no upstream response was relayed. ...
  Attempt 1:  127.0.0.1:18083 upstream_connect_failed (no response)
Upstream attribution:  observed
Next check:
  Check whether 127.0.0.1:18083 accepts connections, and its own log for X-Request-ID walk-3.
```

With a pool, a retry shows each attempt in order, then the member that
answered:

```text
Diagnosis: route.selection_observed (conclusion: observed)
Request walk-2a returned 200. Jul attempted 127.0.0.1:18084 (upstream_connect_failed), then 127.0.0.1:18083 (response 200); 127.0.0.1:18083 produced the response Jul relayed. The serving configuration selects the prefix location /api/ on 127.0.0.1:18081, which proxies to upstream apipool, the intended target. The recorded attempts agree with it.
...
  Attempt 1:  127.0.0.1:18084 upstream_connect_failed (no response)
  Attempt 2:  127.0.0.1:18083 response 200
  Responded:  127.0.0.1:18083
```

### When the answer is unknown

Attribution stays `unknown` or `unattributed`, and the conclusion `unknown`,
when the record cannot name the upstream: Jul retried more than the 4
attempts a record keeps, the backend address is masked as a secret, the pool's
members are discovered at runtime, or the record was written by a build
without attribution. The finding then lists what it has and points to the
upstream's own log for the request ID.

Attempts may be observed while the intent comparison is still unknown. If
redaction changed the configured URL, Diagnose does not compare the redacted
display with the supplied intended URL and does not conclude the route is
right or wrong. A matching configured pool name remains comparable.

If no record carries the request ID, for example because it aged out of the
tail or was never sent, Jul says so and draws no conclusion:

```text
Diagnosis: evidence.observation_unavailable (conclusion: unknown)
The serving configuration selects the exact location /api/ on 127.0.0.1:18081, which proxies to http://127.0.0.1:18082, but no access record carries request ID walk-missing.
...
Next check:
  Repeat the request with a fresh X-Request-ID and diagnose it promptly.
  Request (Jul sends nothing):  curl -sS -o /dev/null -w '%{http_code}\n' -H 'Host: 127.0.0.1:18081' -H 'X-Request-ID: diag-…' -- 'http://127.0.0.1:18081/api/'
  GET /api/observability/logs  [observability:read]: read the recent access records, including request_id, status, upstream_reason, the upstream attempts and the responder
```

| Code | Meaning | Next step |
| --- | --- | --- |
| `route.unexpected_selection` | The recorded attempts went to the simulated target, which is not the intended one | Fix the location that the simulation names |
| `route.selection_observed` | The recorded attempts went to the simulated target, which is the intended one (or none was stated), with no upstream error | Confirm in the responder's own log |
| `route.indeterminate` | A header or query predicate or CORS preflight could change the winner, and the diagnosis has no headers or query | Compare what the client sent with the named routing conditions, or use the Route Tester with those inputs |
| `upstream.error_observed` | The recorded attempts went to the intended upstream, and the call failed | Check the last attempted backend |
| `evidence.target_unattributed` | The upstream is unknown, or the supplied intended target cannot be compared; any observed attempts are shown separately | The next check names where to confirm it |
| `evidence.observation_unavailable` | No record for the request ID | Resend with a fresh ID and diagnose promptly |
| `evidence.stale_generation` | The request was sent under another serving version or boot | Resend under the current target |
| `evidence.ambiguous` / `evidence.inconsistent` / `evidence.malformed` | Several records share the ID; the records contradict each other or the simulation (an attempt outside the simulated target); or the tail cannot be read | Use a unique ID, or read the records directly |
| `evidence.permission_denied` | Missing `observability:read` | Ask for it; the simulation is still shown |
| `evidence.limit_reached` | A budget stopped the read, or another diagnosis by you is running | Retry when it finishes |
| `target.mismatch` | `--target-version`/`--target-boot` is not the serving target | Read `jul status` and diagnose again |

Exit codes for `jul diagnose` without `--ask`: `0` a finding was produced,
whatever its code; `130` cancelled before a finding was produced. With
`--ask`, subsequent Ask Jul failures or cancellation use the Ask Jul exit
codes; the native finding was already printed. Other Diagnose failures use the
[automation exit codes](remote-cli.md#automation-exit-codes), for example `2`
for invalid usage, `7` for a missing token or HTTP 403, and `8` for
connectivity. Add `--json` for
`{"command":"diagnose","ok":true,"diagnosis":{...},"error":null}`.

The `Request` line appears only for `GET` and `HEAD`, a valid host and a
listener address Jul can name. Each argument is single-quoted for a POSIX
shell, and `--` ends the options, so the line is safe to paste. Jul never
runs it.

To continue from the native finding in the terminal, add `--ask` to
`jul diagnose`. The finding is printed first, then an interactive Ask Jul
session opens with the same bounded categories attached to each request.
`--ask-settings FILE` selects the private operator settings file. The handoff
requires an interactive terminal; without one, run `jul ask` separately.
`/finding clear` detaches the finding for later turns, and `/new` clears both
the conversation and finding. Stale or unsupported findings are refused before
the Ask Jul session starts. Handoff requires explicit `ask:use`, `status:read`,
`observability:read`, and, for cache findings, `cache:inspect`. The CLI checks
the `X-Jul-Ask-Handoff: allowed` permission attestation on the native Diagnose
response, and checks an authenticated status attestation without rereading
diagnostic evidence before preparing and immediately before confirming a provider
request. Older servers without these attestations cannot authorize the handoff.
Those remote checks and the local send are not atomic across processes. `--ask`
cannot be combined with `--json`.

```bash
jul diagnose --endpoint http://127.0.0.1:9090 --token-file ./reader.token \
  --host 127.0.0.1:18081 --path /api/ --request-id walk-1 \
  --intended-target http://127.0.0.1:18083 --ask \
  --ask-settings ~/.config/jul/ask-jul.toml
```

The CLI and Console use the same provider projection and require confirmation
for every send. Removing the finding does not remove carried documentation
context; use `/new` in the CLI or **New conversation** in the Console to clear
the conversation too.

### Ask about the cache

> **Maturity:** lab pilot ([#804](https://github.com/victornife/jul/issues/804)),
> qualified only on the cache scenarios of the
> [diagnosis fixture](../examples/ask-jul-baseline/diagnose/README.md).

A second question, `--question cache` (Console: *Why did the cache bypass,
store or reuse it?*), asks why the response cache bypassed, did not store,
stored or reused a response for the host and path. It shows the serving cache
policy for the selected location and up to 8 recent sampled cache decisions
for that exact path. The decisions need `[cache].decision_samples = true` and
`cache:inspect`, and they are path-level samples kept for 60 seconds. With
`--request-id`, only the decisions the cache made for that request decide the
finding (marked *made for this request*); the others stay visible as
path-level context, and a request with none reports `cache.no_evidence`.
A background refresh the request triggered is marked as such and never
decides how the client was served, two requests sharing one ID report
`evidence.ambiguous`, and the deciding decision is always among the 8 shown.
A decision counts for the request only when its method and listener also
match the diagnosis (`--method`, `--listen`); an ID whose decisions belong to
another method or listener reports `evidence.ambiguous`. Without
`--request-id`, only a decision for the same method, listener and path can
decide; the others stay as context. Decisions are bound to the path the
client sent, so diagnose a request a location rewrite changed (for example
`/legacy/` to `/api/`) by its original path. A decision made by the serving
generation before a reload reports `evidence.stale_generation`. Validation
steps such as `stale_if_error` are context, not reuse: the finding names
them and reports `cache.no_evidence` unless the request also has a completed
outcome. When the origin forbids storage, the finding names
`response_no_store` or `response_private` rather than `capture_not_stored`.
Without `--question`, `jul diagnose` sends no question and the server answers
the route question, so the CLI also works against a server that predates
the cache question.
Request IDs can be client-supplied and are not guaranteed unique, so a cache
finding is `likely` at best. `--sent-under-*` binds the diagnosis to the boot
and serving version the request was sent under, as for routes;
`--intended-target` applies to the route question only and is refused with
the cache question.

```bash
jul diagnose --question cache --endpoint http://127.0.0.1:9090 \
  --token-file ./cache-reader.token --host 127.0.0.1:18081 --path /api/
```

```text
Diagnosis: cache.bypass_observed (conclusion: likely)
The serving configuration selects the prefix location /api/ on 127.0.0.1:18081, which proxies to http://127.0.0.1:18083, which the cache handles. The newest cache decision for this path is cookie_bypass (bypass stage): the request skipped cache lookup and storage.

Simulated (serving):  prefix /api/ on 127.0.0.1:18081 -> proxy http://127.0.0.1:18083
Simulated (serving):  cache policy: cache enabled, location cache on, action cacheable, method cacheable, cookie bypass configured, decision samples on
Observed (cache.decisions):  127.0.0.1:18081 /api/ decision cookie_bypass (bypass stage) at 2026-12-15T23:08:23.77744486Z
Target:  serving_version ev1:8327…f4eb, boot_id 60323ab3c7d0, generation 1 (freshness: current)
Limitations:
  - Cache decisions are sampled per host and path for 60 seconds; without a request ID the newest decision may belong to any request to the same path.
  - Aggregate cache counters are not used.
Next check:
  Inspect the route's cache_policy.bypass_cookies or bypass_any_cookie settings; cookie values are never recorded.
  jul cache inspect --host '127.0.0.1:18081' --prefix /api/ --json  (POST /api/v1/cache/inspect)  [cache:inspect]: read the cached representations and the sampled decisions for the path; inspection changes nothing
  Docs:  docs/cache.md#diagnose-a-cache-outcome
Read:  2 evidence reads, 0 records, 0 bytes, 0 ms; provider not_used
```

The codes, permissions and limits are in
[Diagnose a cache outcome](cache.md#diagnose-a-cache-outcome). In the Console,
**Open Ask Jul with this finding** attaches the *cache decisions*
documentation topic instead of route selection. Only a current finding's
allowlisted categorical projection can be included in the exact provider
review; request and response details stay in the browser.

### Native fallback

Everything the diagnosis reads is available directly:

```bash
# Serving target (status:read)
jul status --json --endpoint http://127.0.0.1:9090 --token-file ./reader.token
# Recent access records (observability:read); find your request_id
curl -sS -H "Authorization: Bearer $(cat ./reader.token)" \
  'http://127.0.0.1:9090/api/observability/logs?limit=512' \
  | jq '.[] | select(.request_id == "walk-1")
         | {status, upstream_reason, generation, attempts, attempts_total, responder}'
```

To see which location a request would match in the configuration source,
not the serving generation, use the Console route tester (`config:write`). It
reports which source it evaluated.

## Review a route correction

> **Maturity:** bounded S1 pilot (#793). This is a separate native Jul workflow,
> not an Ask Jul action. It stops at review/export and never applies, stages,
> writes or reloads configuration.

For the approved fixture case only, Jul can review the proposed removal of the
competing exact `/api/` route on `127.0.0.1:18081`. The existing prefix
`/api/` route to `127.0.0.1:18083` remains. The server accepts no client-chosen
operation or target, and reruns the diagnosis and native plan before review
and again before export.

You need one token holding `status:read`, `observability:read`, `config:write`
and `config:raw`, plus the `jul.diagnosis.v1` JSON from a current finding:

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

The CLI uses the base version and authority from the saved review. If either
changes, export is refused; generate and inspect a new review before retrying.

In the Console, open **Operations → Diagnose**, run the same request, choose
**Review route correction**, then either **Revalidate and export patch**,
**Copy patch JSON**, or **Reject proposal**. Changing the diagnosis inputs,
credentials or permission identity clears the finding and its proposal.

Read the complete native assessment, not just the headline. For this fixture,
the native diff contains one exact route removal and 65 value-free
`servers.*.locations.*.*` lifecycle projections with empty before/after
values. Those projections are part of the native plan; they are not 65 extra
route edits. Review also displays native warnings, validation, lifecycle
metadata and sharing/postcondition details. Direct `jul plan`/`jul diff` output
is authoritative; representation-specific postcondition fields need not be
byte-for-byte identical to the typed preview.

The exported payload is only the typed `location_remove` operation pinned to
the reviewed source `base_version`; it contains no candidate TOML or resolved
secrets. A changed diagnosis, serving target, authorization or authority
returns `stale_evidence`; changed source returns `stale_base_version`; drift
returns `drift_detected`. Diagnose and review again instead of reusing stale
output. Export is not approval to apply. Managed apply or file-owned source
control changes are separate, explicitly authorized workflows.

For the disposable S1 fixture only, follow the
[verify and recover runbook](../examples/ask-jul-baseline/diagnose/verify-recover.md)
to separate native validation, persisted and serving state, and the result of a
fresh observed request. The operator owns both the correction and recovery;
Diagnose and the proposal do not perform either. The same runbook verifies an
operator-authored route change beyond S1 (P1, a named upstream pool), which
verifies only when one correlated request shows the failed attempt on the
dead pool member before the responder. It keeps `verified`, `changed`,
`stale`, `unknown`, `denied`, `unavailable`, `pending` and `recovery_failed`
outcomes distinct; the controls never send a request, and losing Jul
mid-stage is `unavailable` without a second one.

**Separate post-change check:** only after a separately approved correction
has been applied to the disposable fixture, send a fresh labeled `GET
/api/` through `127.0.0.1:18081` and require `API-EXPECTED` with the observed
responder `127.0.0.1:18083`. Diagnose that request against the serving
generation. The expected route selection alone is not proof of an observed
response. For recovery in the file-owned fixture, stop Jul, restore the
original `jul.toml`, run `jul check`, restart, and confirm `PORTAL-FALLBACK`;
managed rollback is a separate human-owned operation. Neither this proposal
flow nor a failed/unknown post-change check performs automatic recovery.

## Review a selective correction

**Operations → Diagnose** and `jul propose --recipe` can review exactly one
operator-specified correction. They use native evidence and the native patch
planner without an Ask Jul provider, and never send a request to the proxy.
Review and export require `status:read`, `observability:read`, `config:write`
and `config:raw`; they do not require or grant apply or rollback permission.

| Recipe | What you need | Independent check after publication |
| --- | --- | --- |
| `route_target` | A fresh observed request on one uniquely selectable route with a stable ID. Diagnose with the intended existing static HTTP(S) pool, which must have a currently eligible member. | One fresh request: unchanged route ID, intended pool, observed responder, expected status and endpoint marker. |
| `http_health_path` | A direct scheduled 404 or 410 under the exact static member's current HTTP probe; confirm the literal replacement path with the service owner. Only the path can change. If the existing body matcher cannot be preserved by the typed operation, use the owning source. | Wait for fresh scheduled passes at the new path to meet the preserved threshold in the new generation. Check eligibility and the unchanged control pool. |
| `route_rate_limit` | A fresh request attributed to the same route-local limiter under its actual active policy. A bare 429 is insufficient. Confirm a positive lower sustained rate with the policy owner; the source must explicitly set enabled, burst and key. | Inspect the effective rate and compare a predeclared, bounded sequence of fresh local allows/refusals with the control route. A lower rate may refuse more requests. |
| `backend_tls_server_name` | An exact observed `hostname_mismatch` on a stable HTTPS route with one static backend and an existing route-local verified policy. Confirm both the backend address and its intended name with the service owner. | Confirm a fresh handshake and the expected application response from the same route and backend. Repeat an unaffected control request. Review sends no traffic and cannot verify the supplied name. |

For the CLI, save `jul diagnose --json` as `finding.json`. Save a review
and inspect its exact diff, authority, warning and evidence expiry before
exporting:

```bash
jul propose --profile lab --diagnosis-file finding.json \
  --recipe http_health_path --member 127.0.0.1:18082 \
  --readiness-path /new-ready --owner-reference service-owner --json > review.json
jul propose --profile lab --diagnosis-file finding.json \
  --review-file review.json --export
```

For route targets use `--recipe route_target --pool <name>`; for the rate
recipe use `--recipe route_rate_limit --rate <requests-per-second>`. For
backend TLS use `--recipe backend_tls_server_name --member <host:port>
--server-name <confirmed-name>`. The
owner or approval reference records operator confirmation, not proof of
prior approval. In the Console, fill the corresponding intent fields, then
choose **Review correction**, revalidate/export, copy or reject. A bounded
review lasts at most one minute. If source, authority, permissions, serving
state, native assessment or evidence changes, run Diagnose and review again;
resolve drift before continuing.

For a health-path review, fresh failures in the same streak can refresh the
probe evidence without invalidating the review. Recovery followed by a new
failure streak requires a new review, even if both streaks start in the same
second and report the same HTTP status.

**Native sharing review required:** changing a route target does not prove
that its audience is unchanged. Jul hands off only a non-executable intent
when the route target is the sole native sharing uncertainty. The default
retirement still ends old-target exchanges. For managed authority, use
**Open native sharing review** in the Console, compare the exact diff and
explicitly acknowledge the warning in the normal apply confirmation.
`jul propose --native-review` revalidates the saved route review but cannot
acknowledge, approve or apply it.

For health, rate and TLS-name corrections, use **Open native configuration review**
or carry the whole exported patch envelope, including `proposal_review`,
to native review. Keep the exact base and single operation together. A
different operator credential needs its own fresh Diagnose and review.
For TLS names, check that only `backend_tls.server_name` changes, and
acknowledge the native trust and audience warning before managed publication.
Use the source owner's workflow for inherited policies or multi-member pools.

For every recipe, wait for the exact managed terminal receipt before
verifying. Pending, staged or saved-but-not-live changes are not verified.
For file-owned authority, the source owner checks the reviewed exact
candidate and base, then publishes through the owning workflow. Recover
separately through native History review and rollback, or through the source
owner's reviewed restoration of the prior revision. After recovery, repeat
the independent observation; never roll back automatically. See the
[selective fixture and controls](../examples/ask-jul-baseline/diagnose/verify-recover.md#selective-proposal-fixtures).

## Troubleshooting

| Reason | Cause | Fix |
| --- | --- | --- |
| `feature_disabled` (banner shows `Provider: not_configured`) | No settings selected, or `enabled = false` | Normal; local help is shown. Add settings to use a provider. |
| `settings_invalid` | The selected file is missing, unreadable, too large, readable by others, has unknown keys, or the endpoint/host/model breaks a rule | Check the `--settings` path or `JUL_ASK_JUL_SETTINGS`, run `chmod 600`, and compare with the [settings rules](#1-write-a-private-settings-file) |
| `settings_changed` | The file changed after the review was prepared | Prepare again |
| `credential_missing` / `credential_invalid` / `credential_unavailable` | The referenced variable or file is empty, unreadable, or not 1–8,192 visible ASCII bytes | Fix the secret injection; never paste the key into a question |
| `destination_refused` | The endpoint resolves to a loopback, private or otherwise refused address | Use a public HTTPS provider host |
| `ambiguous_reference` | "that" or "it" points back to an earlier turn that does not exist ("How do I validate that?" as a first question). A dummy "it", as in "Is it possible to validate a configuration?", is not a reference and is answered directly | Name what you mean, for example "How do I validate a configuration with jul check?", or look it up as written with `/standalone`, `jul ask --standalone` or **Look this up as a standalone question** |
| `ambiguous_context` | A question that refers back, such as "Why?" or "Is it supported?", could follow more than one earlier question and its own words do not point to one | Remove the carried turns it does not follow, or ask with more detail |
| `context_use_invalid` | A client sent an unknown `context_use` value | Send `include`, `omit` or leave it unset |
| `no_matching_sources` / `question_not_curated` | The question is outside this release's documentation | Rephrase, or choose a suggested question |
| `required_capability_not_compiled` | The topic needs a build tag this binary lacks | Rebuild with the named tag, or use a build that has it |
| `credential_like_input`, `config_like_input`, `log_like_input`, `bundle_like_input`, `pasted_text_too_long` | The question looks like private material or a long paste (more than 12 lines) | Ask about the concept without pasting configuration, logs or secrets |
| `context_too_large`, `context_invalid`, `context_topic_unknown` | Edited carried context breaks the limits (3 turns, 600-byte answers, 4 KiB total, 6 topics) | `/context clear` or **Clear context** |
| `preview_expired_or_unknown` | The review was withdrawn, declined, already used or expired | Prepare again |
| `operator_confirmation_required` | No interactive terminal for the confirmation | Run on a terminal; scripts get local help only |
| `ask_use_not_granted` / `ask_use_revoked` | The Console user lacks `ask:use` | Grant a role with `ask:use` |
| `provider_unavailable`, `provider_rejected`, `provider_rate_limited`, `request_timeout` | The provider failed, refused the key or model, or was slow | Check the model name and key, then retry later. Ordinary Jul is unaffected. |
| `provider_response_unsafe`, `provider_answer_invalid`, `provider_citations_invalid` | Jul withheld a provider answer that echoed sensitive data or cited sources it was not given | Use the cited local excerpts. Report repeats. |

Ask Jul runs outside serving and reload. A provider outage, a bad settings
file or a refused request never affects proxying, `jul check`, plan/apply or
the rest of the Console.

## Turn it off or remove it

- **Stop provider use, keep local help:** set `enabled = false`, delete the
  settings file, or stop passing `--settings` / `JUL_ASK_JUL_SETTINGS`.
- **Hide the Console panel from a user:** remove `ask:use` from their role.
- **Remove Ask Jul entirely:** rebuild without the `askjul` tag. `jul ask`
  then prints a pointer to `jul help`, and the Console has no Ask Jul routes.

## Privacy questions

**What exactly can be sent?** Only after you confirm:

- the current question;
- up to three carried turns you can see and edit;
- public build facts (product, version, commit, dirty flag, OS,
  architecture, documentation-manifest digest, compiled capabilities);
- up to four documentation excerpts from this release.

The [Release 1 decision record](specs/ask-jul-release1.md#approved-release-1-outbound-contract)
is the authoritative contract.

**What is never sent?** Deployment configuration, routes, upstream addresses,
status, plans, logs, support bundles, the settings path, the credential or its
reference, your identity, hostname, local paths and files.

**Can I paste my configuration to get help with it?** No. Jul refuses text
that looks like configuration, logs, bundles or secrets. Pattern checks cannot
recognise every secret, so do not try to work around them. Use `jul check`,
`jul lint` and `jul doctor` on your configuration locally.

**Is the conversation stored?** No. It is kept in the CLI process or the
browser tab, and ends with `/quit`, **New conversation**, or closing the tab.
