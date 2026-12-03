# First-run import, TLS, Console, and WAF demo

This repeatable local demo imports a checked-in NGINX fixture, extends the
generated TOML with HTTPS, the authenticated loopback Console, and one
demo-only request-phase WAF rule, then validates and serves the final config.
It uses a local Python HTTP origin and a short-lived self-signed certificate;
the HTTPS checks trust only that demo certificate. Nothing is installed into
the system trust store.

## Requirements

- Linux or macOS with Go, OpenSSL, curl, Python 3, and Bash
- the Jul source checkout; by default the launcher builds a full binary in its
  private temporary workspace
- loopback ports `18443`, `19002`, and `19091` available

To build the same full feature profile explicitly:

```bash
go build -tags "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf" -o jul ./cmd/jul
```

From the repository root, run:

```bash
JUL_BIN=./jul ./examples/first-run-demo/run.sh
```

Or omit `JUL_BIN` to let the launcher build an isolated full-feature binary.
The launcher creates a private temporary directory, provisions an isolated
effective-version key and random admin token, validates both the importer
output and final config, and verifies HTTPS `200` and WAF `403` responses.
It prints the private token-file path, never the token. Paste that token into
the Console's password prompt; it is held in that browser tab's session storage.
Press Ctrl-C in the launcher terminal to stop only its own Jul/origin processes
and remove its temporary files. The token is never served over HTTP or placed
in a URL. Recording tools must read the private file directly and authenticate
before recording, without displaying the token.

The [README recording](../../docs/assets/jul-demo.webm) runs about 34 seconds
and shows real CLI output (rendered as readable terminal panes), both
successful configuration checks, verified HTTPS `200`, the live Console request
total increasing from 2 to 3, and a new WAF `403` correlated with its Console
event. Authentication happens before recording; no token retrieval endpoint is
used.

Setup time is separate from the walkthrough and is not part of the recording.
With a prebuilt `JUL_BIN`, the launcher finishes its import, checks,
certificate, origin, Jul startup, and HTTPS/WAF/Console verification in about
1 second on a 12-core arm64 Linux workstation. Without `JUL_BIN`, it also
builds the full-feature binary: about 2.6 seconds in total with a warm Go build
cache, and about 25 seconds for the build alone with a cold cache on the same
machine. The launcher allows up to
5 seconds for the origin to bind port `19002` and 10 seconds for Jul to serve
HTTPS; a port conflict fails within those limits instead of hanging.

The launcher also refuses to report success against a different server on a
demo port. The origin signals readiness only after it has bound `19002`, and
HTTPS is trusted only through the freshly generated demo certificate. The admin
token is sent only after Jul logs that it has bound the Console on `19091`, so
another server on that port never receives it. The launcher then requires the
admin API to return the new WAF event as `interrupted_request` with the origin
not reached. Every launcher request targets a fixed loopback address and
bypasses any configured `http_proxy`, `https_proxy`, or `ALL_PROXY`, and
ignores any user `.curlrc` so a `verbose` setting cannot print the token.
`scripts/test_first_run_demo.py` covers these port conflicts, the proxy
bypass, and token secrecy with a verbose `.curlrc`.

## Imported configuration

The fixture at [`nginx.conf`](nginx.conf) has one local upstream and one proxy
route. The real `jul import nginx` output includes this readable TOML excerpt:

```toml
[[servers]]
listen = '127.0.0.1:18443'
server_names = ['127.0.0.1']

[[servers.locations]]
proxy_pass = 'http://demo_origin'

[servers.locations.match]
path = '/'
type = 'prefix'

[[upstreams]]
name = 'demo_origin'
servers = ['127.0.0.1:19002']
```

The launcher appends these local-only capabilities to that candidate before
running `jul check` on the final config:

```toml
[servers.tls]
enabled = true
cert = "<private demo workspace>/demo.crt"
key = "<private demo workspace>/demo.key"
min_version = "1.2"

[waf]
enabled = true
mode = "block"
crs_enabled = true
directives_files = ["examples/first-run-demo/rules/demo.conf"]

[admin]
enabled = true
listen = "127.0.0.1:19091"
token = "${env:JUL_DEMO_ADMIN_TOKEN}"
console = true
```

## Observe the live result

The launcher prints the event ID and the checks it performed. Open
`http://127.0.0.1:19091/`, paste the token from the private file into the
Console prompt, and open **Security → Investigate outcomes**. Search for the
printed `wev_...` reference: it should be `interrupted_request`, with the
origin not reached. The ordinary HTTPS request returns the local origin page
with `200`; adding `X-Jul-Demo-Block: true` returns `403` and the matching
`X-Jul-WAF-Event` header. The Console's live request metrics show both results.

The header and rule are confined to this local demo. The self-signed
certificate is trusted by curl only for these checks and is not installed
globally.
