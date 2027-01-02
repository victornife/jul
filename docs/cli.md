# Local CLI reference

This page documents commands that run locally and do not contact an
administrative endpoint, except `healthcheck`, which probes a running Jul
server. Live administration commands are documented in the
[remote CLI reference](remote-cli.md).

Use the running source or binary's help as the command authority:

```text
jul help
jul help <command> [subcommand]
jul <command> --help
```

The overview separates local workflows, read-only remote inspection and remote
mutations. Focused help covers nested topics such as `jul help cache purge` and
`jul help waf evaluate`. Both `--flag` and `-flag` forms are accepted where a
command has flags. Legacy root flags `jul -check` and `jul -version` remain
supported; prefer the corresponding subcommands.

## At a glance

| Command | Purpose |
| --- | --- |
| `jul [flags]` / `jul serve` | Start configured serving from TOML. |
| `jul version-key init` | Create or verify a protected effective-version key. |
| `jul run --serve DIR` / `jul run --proxy TARGET` | Start a synthesized server without TOML. |
| `jul check` | Validate configuration structure and stateless runtime prerequisites. |
| `jul doctor` / `jul support-bundle` | Run local diagnostics or collect a bounded archive. |
| `jul healthcheck` | Probe a running server's health or readiness endpoint. |
| `jul lint` / `jul fmt` | Review findings or format TOML. |
| `jul import nginx` | Assess or translate an NGINX configuration (`importer` tag). |
| `jul version` / `jul capabilities` | Report build identity or compiled features. |
| `jul ask` | Ask release-aware documentation questions (`askjul` tag); provider use is opt-in and confirmed per request. |
| `jul posture` | Evaluate local security posture. |
| `jul waf evaluate`, `jul waf manifest`, `jul waf verify-assets` | Run local WAF policy tools (`waf` tag). |
| `jul completion SHELL` | Generate a shell-completion script. |

## Configured serving and effective-version keys

`jul` and `jul serve` are equivalent configured-server entry points:

```bash
jul
jul serve --config /etc/jul/server.toml
```

Configured serving, services, containers and embeddings require a protected
effective-version key. Initialize it once as the serving identity, then back it
up alongside the server state. Startup does not create, repair or rotate it.
Restore the original key if established key state is lost; do not initialize a
replacement to mask key loss. See [provisioning and recovery](effective-versions.md).

`--effective-version-key-file PATH` selects a protected key for the root server
command and `jul serve`. It takes precedence over
`JUL_EFFECTIVE_VERSION_KEY_FILE`, which takes precedence over the platform
default. An explicit path must already identify a valid protected key.

The configured-server command accepts:

| Flag | Meaning |
| --- | --- |
| `--config FILE` | TOML configuration; defaults to `server.toml`. |
| `--effective-version-key-file PATH` | Protected key used for effective-version identity. |
| `--check` | Legacy root form for validation; prefer `jul check`. |
| `--version` | Legacy root form for version output; prefer `jul version`. |

`jul serve` accepts `--config` and `--effective-version-key-file`; it is the
explicit form of the root server command.

## `jul version-key init`

Creates a cryptographically random 32-byte key without replacing an existing
file. Keep the file private and include it in protected backups.

| Flag | Meaning |
| --- | --- |
| `--file PATH` | Initialize this path; defaults to `JUL_EFFECTIVE_VERSION_KEY_FILE` or the platform path. |

Exit codes: `0` initialized or valid key already present, `1` initialization
or path error, `2` invalid usage.

```bash
jul version-key init
jul version-key init --file /etc/jul/effective-version.key
```

## `jul run`

Creates a static-file server or reverse proxy without reading a TOML file.
Exactly one of `--serve` and `--proxy` is required. The default listen address
remains `:8080`; specify the address explicitly when local-only access is
intended.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--serve DIR` | — | Serve static files from a directory. |
| `--proxy TARGET` | — | Reverse-proxy to a URL, host:port or :port target. |
| `--listen ADDR` | `:8080` | Listener address. |
| `--effective-version-key-file PATH` | Key-selection rules above | Select the protected key for this process. |

If the platform-default key is verified absent, current source may use a
process-only context for an explicitly numeric IPv4/IPv6 loopback listener.
This writes no durable key or marker; identifiers from separate launches are
incomparable. An explicitly selected key always takes precedence and must be
protected. Omitted, wildcard and other non-loopback binds still require a
protected key. Invalid or unsafe key paths fail closed.

The published v2.3.1 binary predates the loopback exception and requires a
protected key for `jul run`; initialize that binary's key once with
`jul version-key init`. For an established deployment, restore or select its
original protected key. Do not initialize a replacement after losing key state.
See [effective-version behavior](effective-versions.md#startup-path-selection).

The zero-config profile has no TLS or admin authentication. A non-loopback
listener prints a notice and can be reached from other hosts. See the tested
[static and proxy first-run paths](getting-started.md#zero-config-mode).

```bash
jul run --serve ./public --listen 127.0.0.1:8080
jul run --proxy http://127.0.0.1:3000 --listen 127.0.0.1:8080
```

## `jul check`

Checks configuration structure, stateless runtime prerequisites and configured
static-root directories. It does not construct every serving handler, bind the
actual listeners or check live backends; a successful check is not a startup
guarantee.

| Flag | Meaning |
| --- | --- |
| `--config FILE` | Configuration file; defaults to `server.toml`. |
| `--json` | Emit a JSON result. |
| `--quiet` | Suppress non-error output. |
| `--skip-static-roots` | Do not open configured static-content directories. |

Exit codes: `0` checks passed, `1` validation/runtime check failed, `2` invalid
flags or usage. Legacy `jul --check` remains supported.

## `jul route-assert`

Check route selection against an explicit unresolved TOML candidate and a local
fixture suite. This never runs handlers, connects to a server, or resolves
secrets. Use `listen` in a fixture case when more than one HTTP listener can
take the request.

```bash
jul route-assert --config candidate.toml --fixtures assertions.toml --json
```

Exit `0` means all cases passed, `1` means a routing assertion did not match,
and `2` means input was invalid or the result was indeterminate. See the
[route assertions guide](route-assertions.md) for the fixture schema, JSON
contract, file-owned CI example, and managed candidate export.

## `jul doctor`

Runs deterministic, read-only checks for configuration, configured files and
certificates, admin exposure, bounded topology, and build/process state. It is
network-free by default. `--check-network` opts into bounded secret resolution,
stateless runtime preflight and immediate-close local listener bind probes.
Even then, doctor does not build every serving handler or probe live backends.
See [diagnostics and support bundles](diagnostics.md).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--config FILE` | `server.toml` | Configuration file. |
| `--json` | off | Emit the versioned JSON report. |
| `--strict` | off | Exit 2 when warning results are present. |
| `--check-network` | off | Enable bounded network-capable checks and local bind probes. |
| `--timeout D` | `20s` | Total diagnostic timeout. |
| `--per-check-timeout D` | `5s` | Timeout for each check. |

Exit codes: `0` no errors (warnings allowed unless strict), `1` diagnostic
errors or output failure, `2` invalid usage or warnings under `--strict`.

## `jul support-bundle`

Writes a bounded, secret-safe `tar.gz` archive locally and never uploads it
automatically. Logs are opt-in and limited to a tail of the configured Jul
access log. Review a bundle before sharing it; see the
[diagnostics guide](diagnostics.md) for contents and privacy limits.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--config FILE` | `server.toml` | Configuration file. |
| `--output FILE` | Timestamped file in the current directory | Archive destination. |
| `--json` | off | Emit generation status and manifest as JSON. |
| `--check-network` | off | Include bounded network-capable doctor checks. |
| `--include-logs` | off | Include a bounded tail of the configured access log. |
| `--log-tail-bytes N` | `65536` | Maximum configured log bytes to inspect. |
| `--timeout D` | `30s` | Total collection timeout. |
| `--per-collector-timeout D` | `8s` | Timeout for each collector. |
| `--max-artifact-bytes N` | `2097152` | Maximum uncompressed size per artifact. |
| `--max-uncompressed-bytes N` | `12582912` | Maximum total uncompressed archive content. |
| `--max-compressed-bytes N` | `8388608` | Maximum compressed archive size. |

Exit codes: `0` bundle generated, `1` collection or output failure, `2` invalid
usage or limits.

## `jul healthcheck`

Probes a running server's admin health endpoint: `/healthz` by default, or
`/readyz` with `--ready`. The admin listener must be enabled. HTTPS uses system
trust roots unless CA or client-certificate flags are supplied.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--config FILE` | `server.toml` | Read the admin listen address from this config. |
| `--addr HOST:PORT` | — | Override the address and retain the selected path. |
| `--url URL` | — | Probe a full URL instead of discovering it from config. |
| `--ready` | off | Probe readiness at `/readyz` instead of liveness at `/healthz`. |
| `--timeout D` | `3s` | Overall request timeout. |
| `--ca-file FILE` | — | Additional PEM CA bundle for HTTPS. |
| `--client-cert FILE` and `--client-key FILE` | — | Client certificate and key for an mTLS probe. |
| `--json` | off | Emit the result as JSON. |
| `--quiet` | off | Suppress output; use the exit code. |

Exit codes: `0` healthy (HTTP 2xx), `1` unhealthy or unreachable, `2` usage or
configuration error. See [deployment health checks](deployment.md#health-checks).

## `jul lint`

Parses and validates configuration, then reports findings with remediation
hints. Findings include warnings, informational guidance and security errors;
examples include risky backend TLS, unsafe admin exposure, disabled compression,
missing TLS minimums, unreachable locations and directory-listing exposure.

| Flag | Meaning |
| --- | --- |
| `--config FILE` | Configuration file; defaults to `server.toml`. |
| `--strict` | Return exit code 2 when warnings are present. |
| `--json` | Emit findings as JSON. |
| `--quiet` | Suppress warning/info output; errors remain visible. Strict mode still fails on warnings. |

Exit codes: `0` no errors (warnings allowed unless strict), `1` configuration
or error-severity finding, `2` invalid usage or warnings under `--strict`.
JSON lint findings are under `warnings`, with an individual severity. Parse
errors include the source location.

## `jul fmt`

Validates and rewrites TOML into canonical form. By default, formatted TOML is
written to stdout; comments and original whitespace are not preserved.

| Flag | Meaning |
| --- | --- |
| `--config FILE` | Input file; defaults to `server.toml`. |
| `-w` | Write the formatted file in place. |
| `--diff` | Print a unified diff without writing. |

Exit codes: `0` formatting succeeded or no diff is needed, `1` validation/I/O
error or changes found with `--diff`, `2` invalid usage.

## `jul import nginx`

Translate or assess NGINX configuration with a binary built using
`-tags importer`. Include traversal is off by default; enable it explicitly
and confine it to a root. See the [NGINX importer guide](nginx-importer.md)
and [assessment guide](nginx-assessment.md).

| Flag | Meaning |
| --- | --- |
| `-o FILE`, `--output FILE` | Write generated TOML; otherwise print it to stdout. |
| `--input FILE` | Input path alternative to the positional argument. |
| `--strict` | Exit 3 on approximated, ignored, blocking or Jul lint findings. |
| `--assess` | Emit the human migration assessment without generated TOML. |
| `--report FILE` | Write the versioned JSON assessment to a file. |
| `--json` | Emit only the versioned JSON assessment to stdout. |
| `--path-style` | Assessment path style: `relative` (default) or `absolute`. |
| `--source-order` | Preserve source order in a human assessment; requires `--assess`. |
| `--follow-includes` | Resolve includes using bounded, root-confined traversal. Off by default. |
| `--root DIR`, `--include-root DIR` | Include root; requires `--follow-includes`, defaults to input directory. |
| `--max-include-depth N` | Maximum nested include depth; default `16`. |
| `--max-include-files N` | Maximum source files including root; default `256`. |
| `--max-include-file-bytes N` | Maximum bytes per source file; default `4194304`. |
| `--max-include-total-bytes N` | Maximum source-tree bytes; default `33554432`. |
| `--max-include-glob-matches N` | Maximum matches per include glob; default `1024`. |

Exit codes: `0` success, `1` internal/missing-tag error, `2` usage error,
`3` blocking or strict findings, `4` NGINX parse error, `5` candidate
validation error, `6` file I/O error.

```bash
jul import nginx --assess /etc/nginx/nginx.conf
jul import nginx -o server.toml --strict /etc/nginx/nginx.conf
jul import nginx --assess --follow-includes --root /etc/nginx /etc/nginx/nginx.conf
```

## `jul version` and `jul capabilities`

`jul version` prints version/build metadata. `--json` includes product,
version, commit, build date, dirty state, Go version, operating system and
architecture. Legacy `jul --version` remains supported.

`jul capabilities` reports compiled features and the automation exit-code
contract. It prints JSON automatically when stdout is not a terminal;
`--json` forces JSON. See [diagnostics](diagnostics.md) for build profiles.

## `jul ask`

`jul ask` is optional documentation help compiled with the `askjul` build tag.
New to it? Follow the [Ask Jul first-time guide](ask-jul.md).
It uses the documentation corpus embedded in the running binary and reports
that build's version, source revision and compiled capabilities. It does not
read `server.toml`, deployment state, logs or support bundles. Without provider
settings it still returns local documentation excerpts, citations and native
help suggestions.

```bash
# Start an in-memory conversation. Nothing is sent without a per-request review.
jul ask

# Ask once; on a terminal this previews and asks before any provider call.
jul ask "How do I start and validate a first reverse proxy?"

# Without a terminal, positional or piped questions use local help only.
printf '%s\n' "How do I validate a configuration with jul check?" | jul ask
```

In interactive mode, ask follow-ups such as "How do I validate that?". Jul
carries up to three earlier turns: the question, a one-line answer reference
(`Local guidance: …` for local answers) and the cited topic IDs. An unrelated
question is classified on its own and never inherits an earlier topic. `/new`
clears the current conversation, `/context` shows the carried turns and cited
topics, `/context clear` removes them, and `/context drop N`,
`/context question N TEXT`, `/context answer N TEXT`, or
`/context topic add|drop ID` edits them. Context stays in process memory, is
bounded, and is not saved by Jul. Ctrl+C during a request cancels only that
request, reports its provider egress and keeps the conversation; Ctrl+C at
the prompt ends the session with exit code `130`.

Questions about optional features, such as "Does this build include the NGINX
importer?", are answered from the running binary. Jul cites the generated
`jul capabilities --json` facts alongside the relevant section. Each source
line states its provenance: `source pinned to commit C` for a clean build,
`local source reference` for a modified build (no commit link), or
`generated from this binary`.

Provider use requires a private operator-owned TOML file selected only with
`--settings FILE`. The CLI does **not** read `JUL_ASK_JUL_SETTINGS`; that
environment variable is reserved for the Console server. Use an approved
provider endpoint/model and a secret reference rather than putting the
credential in TOML:

```toml
enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "YOUR_APPROVED_MODEL"
credential_ref = "${env:JUL_ASK_JUL_CREDENTIAL}"
```

Protect the settings file so only its owner can read it (`chmod 600` on Unix).
The referenced credential is resolved only after affirmative confirmation;
the accepted value is 1–8,192 visible ASCII bytes without whitespace. Do not
put deployment configuration or private data in a question. Jul locally
refuses recognizable credentials, config, logs, support-bundle material and
long pastes, but pattern checks cannot identify every secret.

```bash
# Make the credential available through your secret manager's environment injection.
jul ask --settings ~/.config/jul/ask-jul.toml
jul ask --settings ~/.config/jul/ask-jul.toml "How do I configure retries?"
```

Before every provider call, inspect the canonical destination, model,
credential owner, exact question, carried context, build identity, documentation
manifest, compiled capabilities and complete source excerpts. The result also
reports whether provider egress was not sent, sent or unknown. Answer prose is
untrusted: Jul never executes commands from it. Non-interactive invocations
never send, even when `--settings` is present.
Provider errors do not affect ordinary help, startup, validation or direct Jul
workflows. If the binary lacks the tag, use `jul help`, `jul check`,
`jul capabilities` and the [Getting Started guide](getting-started.md).

The confirmation prompt is
`Send this request? Type CODE to send, or press Enter to cancel:`, where CODE
is a fresh four-character code shown only with that review. It appears only
when standard input and standard output are both interactive terminals and the
complete review was written. Only typing that review's code (case-insensitive)
sends; Enter or `n` cancels, and any other answer, such as `y` or an earlier
review's code, cancels with a note. Lines typed while Jul prepared the review
are ignored and reported.

Exit codes: `0` local help displayed, request completed, or provider use
cancelled; `1` Ask Jul unavailable or provider request failed; `2` invalid
usage, oversized input or locally refused unsafe input; `130` Ctrl+C at the
interactive prompt. A runnable no-secret example is in
[`examples/ask-jul`](../examples/ask-jul/README.md).

## `jul posture`

Evaluates Jul's seven-area gateway security posture locally from the supplied
configuration; it does not query a running server.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--config FILE` | `server.toml` | Configuration file. |
| `--json` | off | Emit the report as JSON. |
| `--timeout D` | `30s` | Evaluation timeout. |

Exit codes: `0` no error findings, `1` report contains errors or evaluation
failed, `2` invalid usage. See [security posture](security-posture.md).

## `jul waf`

`evaluate`, `manifest` and `verify-assets` are local WAF policy commands and
require a binary built with `-tags waf`. They accept `--timeout D` (default
`30s`) and `--json`.

| Command | Important options | Purpose |
| --- | --- | --- |
| `jul waf evaluate` | `--config`, `--baseline`, `--fixtures`, `--scope`, `--version-key-file` | Evaluate a candidate policy against built-in or supplied fixtures. |
| `jul waf manifest` | `--config`, `--scope`, `--out`, `--version-key-file` | Write or print a manifest of selected policy and external assets. |
| `jul waf verify-assets` | `--config`, required `--manifest`, `--version-key-file` | Verify policy and external assets against a saved manifest. |

A scope is `global`, a durable route ID or a location path. The version-key
flag is optional for offline operations. See
[WAF evaluation and asset recovery](waf.md). Exit codes: `0` completed,
`1` evaluation/verification or configuration error, `2` invalid usage.
`jul waf events` queries the remote admin API and is documented in the
[remote CLI reference](remote-cli.md).

## `jul completion`

Generates scripts for `bash`, `zsh`, `fish` and `powershell` (also accepted as
`pwsh`). Completion is partial and may not list every local nested command;
use `jul help` for the authoritative current command list. Install or source
the output according to your shell's conventions.

## Troubleshooting

For a broader incident playbook covering startup, reloads, restart-required
changes, service discovery, plugins and soak interpretation, see
[troubleshooting](troubleshooting.md).

- **Configuration rejected on start or reload?** Run `jul lint -config server.toml`
  for findings and `jul doctor -config server.toml` for read-only diagnostics.
  A running server keeps its last valid configuration after a failed reload.
- **Not sure a change is safe?** Run `jul check -config server.toml`, then
  exercise the relevant routes in a running instance.
- **Need a quick local server?** Use `jul run --serve DIR` or
  `jul run --proxy TARGET`; no TOML file is read.
- **Withdrawing a maintenance member?** Use the [versioned member-drain API or
  Console Apps member detail](upstreams.md#bounded-observation-and-explicit-forced-termination)
  after publishing maintenance. No standalone force-drain CLI command is
  provided; local configuration validation and `jul diagnose` do not establish
  runtime safe-to-stop evidence.
- **Key error?** See [effective-version provisioning and recovery](effective-versions.md).
