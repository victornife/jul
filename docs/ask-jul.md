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
9. [Troubleshooting](#troubleshooting)
10. [Turn it off or remove it](#turn-it-off-or-remove-it)
11. [Privacy questions](#privacy-questions)

A runnable, no-secret version of steps 3, 4 and 6 is in
[`examples/ask-jul`](../examples/ask-jul/README.md).

## What Ask Jul does and does not do

| Ask Jul does | Ask Jul does not |
| --- | --- |
| Find documentation sections that match your question in **this** binary's embedded docs | Read `server.toml`, routes, logs, metrics, support bundles or the clipboard |
| Cite each section with its file and anchor, and say whether the citation is pinned to a clean source commit | Test, plan, apply or reload configuration |
| Answer "does this build include X?" from the binary's own compiled capabilities | Run commands from an answer; answers are plain text |
| Carry a short, editable reference to earlier turns so "How do I validate that?" works | Save the conversation; it lives in process or tab memory only |
| Show you exactly what a provider would receive before anything is sent | Contact a provider unless you confirm that specific request |

Ask Jul explains documentation. To check your own configuration, use the
commands it points you to: `jul check`, `jul lint`, `jul doctor`, the
Console route tester, and plan/apply. Those work whether or not Ask Jul is
present.

## Check or build a binary with Ask Jul

Check whether your binary includes it:

```bash
jul capabilities --json | grep ask_jul
#   "ask_jul": true      <- included
#   "ask_jul": false     <- not included; build one as shown below
```

A binary without the tag still answers `jul ask` with a pointer to ordinary
help and exits `1`:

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
Commands: /new, /context, /include, /standalone, /quit. Use `jul ask --settings FILE` to configure provider help.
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

`jul import nginx` — docs/cli.md#jul-import-nginx
Translate or assess NGINX configuration with a binary built using
`-tags importer`. …
Source: docs/cli.md#jul-import-nginx (Jul dev, local source reference; this build is not pinned to a clean commit)
Source: jul capabilities --json (generated from this binary, Jul dev)
```

`unsupported` is a correct answer, not an error: the feature exists in Jul
but not in this binary, and the cited section tells you which build tag adds
it. In a build that includes the importer, the same question returns the
importer guidance. Jul never sends documentation for a feature your binary
lacks.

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
   excerpts**. Choose **Send to provider** or **Cancel**.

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
preselected. The link carries no route, host, upstream or configuration
value. To test a real route, use the route tester on that page.

## Read a result

Every result has a **status**, an optional **reason**, and a **provider
egress** value.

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
