# Getting started

This guide walks you through running Jul.IA for the first time: zero-config
mode, a static site, a reverse proxy with TLS, and a quick look at the admin
console.

## Prerequisites

- A verified Jul.IA release binary in your working directory, or Go 1.27.4+ to
  build it from source (`go build -o jul ./cmd/jul` from the repository root).
  That source command builds the lean profile without Console, WAF or other
  opt-in tags; use a full package or select the needed build tags. The current
  published v2.2.0 packages predate the later capabilities on `main`.
- A terminal (PowerShell on Windows, bash/zsh on Linux/macOS).
- Ports 8080 and 9090 free on your machine.

Current macOS builds require macOS 13 Ventura or later; see
[supported platforms](compatibility.md#supported-build-toolchain-and-platforms).

## Provision the private version key for current-source builds

The published v2.2.0 binary does not have or require this command. For a build
from current `main`, run `./jul version-key init` (`./jul.exe version-key init`
in PowerShell) once as the serving identity before its first start. Keep that
protected key across restarts and in restricted backups; restore the backup,
rather than initializing a replacement, if an established key is lost. Startup
never replaces a missing or corrupt key. A configuration file is not required
for this step. See [provisioning, upgrade and recovery](effective-versions.md).

## Zero-config mode

Jul.IA can run without a config file. This is useful for quick tests and local
development.

### Serve a directory

```bash
# Create a page first (bash/zsh on Linux/macOS).
mkdir -p public
printf '<h1>Hello from Jul.IA</h1>\n' > public/index.html
./jul run --serve ./public --listen :8080
```

In PowerShell, create the same page with
`New-Item -ItemType Directory -Force public` and
`Set-Content public/index.html '<h1>Hello from Jul.IA</h1>'`, then run
`./jul.exe run --serve ./public --listen :8080`.
Open http://localhost:8080 in your browser. Files in `./public` are served
with index and `try_files` defaults. Compression and sensible timeouts are
enabled automatically.

### Proxy to a backend

```bash
./jul run --proxy 127.0.0.1:3000 --listen :8080
```

Start an HTTP backend listening on `127.0.0.1:3000` before running this
command. Every request to `:8080` is then forwarded to that backend. Without
it, Jul returns a backend error; the proxy command does not start an app.

Zero-config mode never writes a config file; use `jul lint` or write a TOML
config when you need more control.

---

## Starting the server with a config file

Once you have a `server.toml`, start the server with:

```bash
jul serve                         # uses ./server.toml by default
jul serve -config /etc/jul/server.toml  # explicit path
```

`jul serve` is the explicit, discoverable form of the default bare `jul`
invocation — both are equivalent. Tab-completion, `--help`, and the usage
block all surface it.

---

## Your first config file

Create a file named `server.toml`:

```toml
[global]
log_level = "info"
log_format = "text"

[[servers]]
listen = "0.0.0.0:8080"
server_names = ["localhost"]

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "./public"
  index = ["index.html"]
```

Run it:

```bash
./jul --config server.toml
```

Reuse the `./public/index.html` created above, or create that directory and
file before starting the server. Open `http://localhost:8080` to verify it.

---

## Reverse proxy with load balancing

Add an upstream and a proxy location:

```toml
[[servers]]
listen = "0.0.0.0:8080"
server_names = ["app.local"]

  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://api"

[[upstreams]]
name = "api"
strategy = "round_robin"
servers = ["127.0.0.1:3000", "127.0.0.1:3001"]
```

Start two backends on ports 3000 and 3001. Jul.IA balances requests between
them and takes a backend out of rotation after `max_fails` consecutive failures
(default 1).

---

## Enable TLS

Generate a self-signed certificate for local testing:

```bash
openssl req -x509 -newkey rsa:4096 -keyout key.pem -out cert.pem -days 365 -nodes -subj "/CN=localhost"
```

Add TLS to your server block:

```toml
[[servers]]
listen = "0.0.0.0:8443"
server_names = ["localhost"]

  [servers.tls]
  enabled = true
  cert = "./cert.pem"
  key  = "./key.pem"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "./public"
```

Visit `https://localhost:8443`. In production, use real certificates or enable
ACME (see [Configuration reference](configuration.md#automatic-https-acme)).

---

## Enable the admin console

In the existing `[global]` block of your writable, non-symlinked
`server.toml`, add `config_authority = "managed"`. Append the `[admin]` block
below. Managed authority is required for Console configuration apply, history
and rollback; the default `file_owned` authority allows read-only Console
operation but rejects those mutations.

Use a `full` release package, which already includes Console, or build from
source with the `console` tag. The following source build includes Console but
not other optional tags such as `waf`:
```bash
go build -tags console -o jul ./cmd/jul
```

```toml
[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "${env:JUL_ADMIN_TOKEN}"
console = true
```

Set `JUL_ADMIN_TOKEN` in the server process environment to a unique strong
secret (for example, generate one with `openssl rand -hex 32`) and restart Jul
with the updated config. Now open http://localhost:9090 and log in with that
token. The console shows:

- Live request metrics and cache hit rates.
- Upstream health graphs.
- Certificate inventory and expiry.
- Config history with one-click rollback.

Keep the admin listener on loopback and protect the token in production.

---

## Validate and format configs

Before reloading, lint your config:

```bash
./jul lint -config server.toml
```

Exit codes: `0` = clean, `1` = errors, `2` = warnings (with `-strict`).

`jul check` also runs local runtime preflight. Published versions such as
v2.3.1 can create configured WAF audit files during preflight. Review text and
JSON diagnostics before sharing them. See the
[release verification guide](release.md#verifying-a-download) when checking a
downloaded binary.

To rewrite a config into canonical TOML:

```bash
./jul fmt -config server.toml -w    # rewrite in place
./jul fmt -config server.toml       # print to stdout, don't write
./jul fmt -config server.toml -diff # show what would change (exit 1 if changes needed)
```

All three forms run the canonical semantic validator before formatting, so an
unknown key or invalid known value is rejected and `-w` never persists it. The
`-diff` mode is useful in CI to enforce canonical formatting without modifying
files — it exits 0 when nothing would change, 1 when changes are needed. Comments
and original formatting are not preserved.

## CLI help, version, and shell completion

Inspect the intent-grouped CLI overview or open a focused page (syntax, flags,
defaults, build-profile notes, and examples) for any command or nested
subcommand without needing a `server.toml`:

```bash
./jul help                  # same overview as ./jul --help
./jul help check            # same page as ./jul check --help
./jul help cache purge      # nested subcommand help
```

Use `jul help <command>` for help without supplying options. In the
`jul <command> --help` form, options before `--help` must parse successfully.

Check what you are running — human-readable, or `-json` for scripts and CI
(keys: `product`, `version`, `commit`, `build_date`, `dirty`, `go_version`,
`os`, `arch`):

```bash
./jul version
./jul version -json
```

Enable tab-completion for your shell (`bash`, `zsh`, `fish`, or `powershell`):

```bash
source <(jul completion bash)                                # current session
jul completion fish > ~/.config/fish/completions/jul.fish    # installed
```

---

## Next steps

- Read the full **[Configuration reference](configuration.md)** for every key
  and default.
- Explore **[examples/](../examples/)** for runnable configs: JWT auth, gRPC
  transcoding, WASM plugins, ACME auto-HTTPS, and more.
- Review **[Deployment](deployment.md)** to run Jul.IA as a systemd or Windows
  service.
- Hit a snag? See **[Troubleshooting](troubleshooting.md)** for common first-run
  and operational issues.
- Check **[Security](../SECURITY.md)** for threat model and hardening
  recommendations.
