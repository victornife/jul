# Getting started

Start with a [static page](#serve-a-directory) or a
[reverse proxy](#proxy-to-a-backend) on your own machine. Next, validate a
[first config file](#your-first-config-file), add [local TLS](#enable-tls),
or turn on the [admin Console](#enable-the-admin-console).

## Prerequisites

- The latest stable [release archive](https://github.com/victornife/jul/releases/latest)
  for your OS and architecture. [Verify it](release.md#verifying-a-download),
  extract it, and open a terminal in the extracted directory; or use Go 1.27.5+ to
  build it from source (`go build -o jul ./cmd/jul` from the repository root).
  That source command builds the lean profile without Console, WAF or other
  opt-in tags; the static and proxy examples work with lean. The
  [local demo](../examples/first-run-demo/README.md#requirements) needs the
  full profile and its other prerequisites.
- A terminal (PowerShell on Windows, bash/zsh on Linux/macOS).
- Python 3 for the local upstream in the proxy example.
- The examples use ports 8080 (static or configured), 8081 (local proxy),
  and 3000 (Python backend). The optional examples also use ports 3001,
  8443 (TLS), and 9090 (Console).

Current macOS builds require macOS 13 Ventura or later; see
[supported platforms](compatibility.md#supported-build-toolchain-and-platforms).

## Effective-version key behavior

In v2.4.0+, `jul run --serve` and `jul run --proxy` can start without a key
when the listener is explicit numeric loopback, the protected platform-default
key is verified absent, and no key path is explicitly selected. Existing valid
keys can be used. The default listener is still `:8080`; configured serving,
omitted or non-loopback binds, explicitly selected keys and unsafe stores do
not use the keyless exception. See [key selection and recovery](effective-versions.md)
for the process-only identity, provisioning and older-release guidance.

## Zero-config mode

Jul.IA can run without a config file. This is useful for quick tests and local
development.

### Serve a directory

Use an explicit loopback address:

```bash
# Create a page first (bash/zsh on Linux/macOS).
mkdir -p public
printf 'Hello from Jul.IA static\n' > public/index.html
./jul run --serve ./public --listen 127.0.0.1:8080
```

Leave Jul running. In a separate terminal, request the page:

```bash
curl --fail http://127.0.0.1:8080/
# Expected body: Hello from Jul.IA static
```

In PowerShell:

```powershell
New-Item -ItemType Directory -Force public | Out-Null
Set-Content public/index.html 'Hello from Jul.IA static' -NoNewline
.\jul.exe run --serve .\public --listen 127.0.0.1:8080
# In another terminal:
(Invoke-WebRequest http://127.0.0.1:8080/).Content
# Expected body: Hello from Jul.IA static
```

Files in `./public` are served with index and `try_files` defaults.
Compression and standard timeouts are enabled automatically. Press Ctrl+C in
the terminal running Jul to stop it.

### Proxy to a backend

If you jumped here from the index or Ask Jul, create the test page first.
Run this local Python upstream in one terminal from the Jul directory:

```bash
mkdir -p public
printf 'Hello from Jul.IA static\n' > public/index.html
python3 -m http.server 3000 --bind 127.0.0.1 --directory public
```

Start Jul in a second terminal:

```bash
./jul run --proxy http://127.0.0.1:3000 --listen 127.0.0.1:8081
```

Leave both processes running. In a third terminal, request the index page:

```bash
curl --fail http://127.0.0.1:8081/
# Expected body: Hello from Jul.IA static
```

In PowerShell, run the upstream in one terminal and Jul in another:

```powershell
New-Item -ItemType Directory -Force public | Out-Null
Set-Content public/index.html 'Hello from Jul.IA static' -NoNewline
py -m http.server 3000 --bind 127.0.0.1 --directory public
```

```powershell
.\jul.exe run --proxy http://127.0.0.1:3000 --listen 127.0.0.1:8081
# In a third terminal:
(Invoke-WebRequest http://127.0.0.1:8081/).Content
# Expected body: Hello from Jul.IA static
```

If the proxy returns an error, request `http://127.0.0.1:3000/` directly.
Fix the upstream first if it cannot serve the page. If it responds directly,
check the `--proxy` target and Jul's terminal output. Press Ctrl+C in both
the Jul and Python terminals to stop them. The zero-config commands leave
you with a local preview. To keep the settings, create a TOML file below.

---

## Starting the server with a config file

Configured serving requires a protected effective-version key, even on
loopback. For a fresh deployment, initialize it once as the serving identity
with `./jul version-key init` (PowerShell: `.\jul.exe version-key init`) and
keep a protected backup. For an established deployment, [restore the original
key](effective-versions.md#install-or-upgrade) instead of initializing a
replacement. From the directory containing the extracted binary and your
`server.toml`, validate it before starting:

```bash
./jul check -config server.toml
./jul serve -config server.toml
```

On Windows use `.\jul.exe` with the same arguments. A successful check
validates local configuration. The request examples below verify that the
running server serves the expected content.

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
listen = "127.0.0.1:8080"
server_names = ["localhost"]

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "./public"
  index = ["index.html"]
```

Reuse the `./public/index.html` created above, or create it before
checking the config. After initializing or restoring the protected key as
described above, stop any preview on port 8080, then run:

```bash
./jul check -config server.toml
./jul serve -config server.toml
```

Open `http://localhost:8080/` and confirm the page you placed in `./public`
appears. If the check reports a missing root, create the directory or
correct its path before starting.

---

## Reverse proxy with load balancing

For this example, replace the previous `[[servers]]` block with the
following block and append the named upstream. Keep your `[global]`
settings. The listener remains local to your machine.

```toml
[[servers]]
listen = "127.0.0.1:8080"
server_names = ["localhost"]

  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://api"

[[upstreams]]
name = "api"
strategy = "round_robin"
servers = ["127.0.0.1:3000", "127.0.0.1:3001"]
```

Start two backends on ports 3000 and 3001 that both serve `/api/`.
Check the config, start Jul with it, then request the route from another
terminal:

```bash
curl --fail http://localhost:8080/api/
```

Expect HTTP 2xx and your application's response. Use a different response
marker on each backend to see round-robin selection on repeated requests.
If the response is unexpected, check both upstreams directly at `/api/`
and compare the selected location with the
[location selection](core-http.md#location-selection). See
[upstream retry and circuit behavior](upstreams.md#retry) for backend failures.

---

## Enable TLS

For a local test on Linux/macOS, generate a certificate containing
`localhost` as a DNS subject alternative name. Run this in the directory
containing your config:

```bash
(
  umask 077
  openssl req -x509 -newkey rsa:2048 -keyout key.pem -out cert.pem -days 7 \
    -nodes -subj "/CN=localhost" -addext "subjectAltName=DNS:localhost"
)
```

This example adds a separate HTTPS listener on local port 8443. Keep the
`./public` directory from the static example for its content.

```toml
[[servers]]
listen = "127.0.0.1:8443"
server_names = ["localhost"]

  [servers.tls]
  enabled = true
  cert = "./cert.pem"
  key  = "./key.pem"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "./public"
```

Run `jul check` and start or restart the local configuration. Use the
certificate you created as the trust anchor for this request:

```bash
curl --fail --cacert ./cert.pem https://localhost:8443/
```

Expect the static page and a successful TLS verification. A certificate error
means the local certificate, hostname, or trust anchor differs from this
example. For deployments, use a certificate trusted by your clients or
[configure ACME](tls-acme.md).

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
secret (for example, generate one with `openssl rand -hex 32`). Check and
restart Jul with the updated config. Open `http://127.0.0.1:9090/` and enter
the token when prompted. The console shows:

- Live request metrics and cache hit rates.
- Upstream health graphs.
- Certificate inventory and expiry.
- Config history with one-click rollback.

Keep the admin listener on loopback and protect the token in production.

### Optional Ask Jul documentation help

The standard build above does not include Ask Jul. To try the optional
documentation-help candidate, build with both `console` and `askjul` tags,
grant the `ask:use` permission, and follow the
[Ask Jul first-time guide](ask-jul.md). Provider settings are optional. In the
terminal, run `jul ask`; in the Console, open **Help → Ask Jul**. Ask:

> How do I start and validate a first reverse proxy?

then follow up with:

> How do I validate that?

Review the cited documentation and the running build identity. Use the existing
route tester and `jul check` to validate your own configuration; Ask Jul
explains documentation and never tests or changes a live route. Provider use
is optional and requires a review-and-confirm step for every request. With no
provider configured, use the local excerpts, `jul help`, and the ordinary
Console Routes tools.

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
- Publishing apps that already run under Docker Compose? Follow the
  **[Compose gateway example](../examples/compose-gateway/README.md)**.
- Review **[Deployment](deployment.md)** to run Jul.IA as a systemd or Windows
  service.
- Hit a snag? See **[Troubleshooting](troubleshooting.md)** for common first-run
  and operational issues.
- Check **[Security](../SECURITY.md)** for threat model and hardening
  recommendations.
