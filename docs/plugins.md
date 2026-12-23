# WebAssembly plugins

Jul.IA runs sandboxed extensions compiled to WebAssembly on the embedded
[wazero](https://wazero.io) runtime. wazero is a pure-Go WebAssembly runtime with
no cgo, so enabling plugins keeps the server a single static binary.

Plugins are opt-in behind the `wasmplugins` build tag:

The `jul-abi/v1` request phase shipped in published v2.0.0 and remains the
default. The bounded `jul-abi/v2` response phase is Beta and is in the proposed
v2.1.0 tree, not in v2.0.0.

```bash
go build -tags wasmplugins -o jul ./cmd/jul
```

A binary built without the tag still parses a `[plugins]` table but rejects it at
startup if it is populated, so misconfiguration fails loudly.

## Contents

- [Concepts](#concepts)
- [Which ABI? v1 or v2](#which-abi-v1-or-v2)
- [Configuration](#configuration)
- [Signed media and download URLs](#signed-media-and-download-urls)
- [Writing a plugin](#writing-a-plugin)
- [Writing a response-phase plugin (jul-abi/v2)](#writing-a-response-phase-plugin-jul-abiv2)
- [Building a plugin](#building-a-plugin)
- [The guest SDK](#the-guest-sdk)
- [The `jul-abi/v1` ABI](#the-jul-abiv1-abi)
- [Sandbox & capabilities](#sandbox--capabilities)
- [Uploading modules (Console API)](#uploading-modules-console-api)
- [Observability](#observability)
- [Limits and reserved features](#limits-and-reserved-features)

## Concepts

A plugin is a WebAssembly module that exports a single request handler. There are
two shapes, chosen by the `type` field:

- **`middleware`** wraps the next handler in the chain. Its handler returns
  `Continue` to pass the (possibly mutated) request on, or `Stop` to short-circuit
  and serve its own response.
- **`handler`** is a *terminal* location action, like `root` or `proxy_pass`. Its
  response is always sent; there is no next handler.

Each plugin runs in its own wazero runtime with a memory cap and a per-invocation
deadline. A guest that panics or overruns its deadline is contained: the request
fails with `500` and the server keeps serving every other request.

## Which ABI? v1 or v2

Two ABIs are supported side by side; [abi.md](abi.md) is the full comparison.

- **`jul-abi/v1`** (the default) covers everything that happens *before* the
  request is forwarded: inspect/rewrite/block the request, answer it yourself,
  act as a handler, set a response header up front, KV and fetch.
- **`jul-abi/v2`** adds an opt-in **response phase**: a `handle_response`
  callback that sees the status and headers the location actually produced and,
  when eligible, a bounded buffered body it may replace — or reject.

Choose v2 only when the plugin needs the real response (add headers based on the
upstream status, redact a small JSON body, fail closed on a backend error page).
v1 is not deprecated, and a v1 guest never needs rebuilding.

## Configuration

Declare modules under `[plugins]`, then attach them to traffic by name.

```toml
[plugins.header-inject]
path = "./plugins/header-inject.wasm"   # OR inline = "<base64 module bytes>"
type = "middleware"                     # "middleware" (default) or "handler"
memory_limit = "16m"                    # guest linear-memory cap (default 16 MiB)
timeout = "100ms"                       # per-invocation deadline (default 100ms)
config = { header = "X-Plugin", value = "header-inject" }  # JSON to the guest

[plugins.kv-counter]
path = "./plugins/kv-counter.wasm"
kv = true                               # grant the key/value store

[plugins.request-block]
path = "./plugins/request-block.wasm"
type = "handler"

[[servers]]
listen = "0.0.0.0:8080"
plugins = ["header-inject"]             # middleware for every location here

  [[servers.locations]]
  match = { type = "prefix", path = "/api/" }
  proxy_pass = "http://backend"
  plugins = ["kv-counter"]              # additional middleware for this location

  [[servers.locations]]
  match = { type = "exact", path = "/blocked" }
  plugin = "request-block"              # terminal handler — no root/proxy_pass
```

| Key | Meaning |
| --- | ------- |
| `path` / `inline` | Module source — supply exactly one |
| `type` | `middleware` (default) or `handler` |
| `abi` | `jul-abi/v1` (default) or `jul-abi/v2`; must match the SDK the module was built with, checked before Publish. See [abi.md](abi.md#selecting-an-abi) |
| `config` | String map handed to the guest as a JSON object via `get_config` |
| `memory_limit` | Guest linear-memory ceiling (default 16 MiB); positive values must be at least 64 KiB and are rounded down to whole 64 KiB pages, with an effective maximum of 4 GiB |
| `timeout` | Deadline for a single invocation (default 100ms) |
| `kv` | Grant the key/value store host functions (namespaced per plugin) |
| `kv_max_entries` / `kv_max_bytes` | Per-plugin KV quota (defaults 1024 keys / 1 MiB); a `kv_set` past either is rejected |
| `fetch` / `allowed_hosts` | Grant guarded outbound HTTP to the allow-listed hosts (SSRF-guarded) |
| `fetch_timeout` / `max_fetch_response` | Per-call deadline and response-size cap for `fetch` (defaults 5s / 1 MiB) |
| `max_request_body` / `max_response_body` | Body buffering caps (defaults 1 MiB / 8 MiB); overflow fails the request, never truncates. See [Request bodies](#request-bodies). For v2, `max_response_body` also bounds the response-phase body and its replacement (at most `1g`) |
| `max_invocations` | Retire a pooled instance after this many calls (default 1000) |
| `max_instances` | Cap on live module instances, idle and in use (default 64). A call that finds them all busy waits up to one `timeout`, then the request fails with `503` and `Retry-After: 1`. See [Sizing](#sizing-instances-and-memory) |
| `sha256` | Optional pin: the exact module bytes' SHA-256 (64 hex digits; a `sha256:` prefix is accepted). See [Module content identity](#module-content-identity-and-pinning) |

The Console's guided plugin editor edits the module source, `type`, `abi`,
`config`, capabilities, `memory_limit` and `timeout`; it sends `abi` only when
you change it, and the change is part of the review diff. Every other field above — the
`sha256` pin and the `max_*`, `kv_max_*` and `fetch_timeout` limits — is
*omitted-means-keep* in its `plugin_set` payload: an edit that does not send a
field keeps the configured value, an explicit value replaces it, and an explicit
`""` (or `0` for `kv_max_entries`/`max_invocations`/`max_instances`) restores the default.
`GET /api/plugins` reports the explicitly configured limits as `limits`.

Opaque plugin parameters are shown only to a principal with `config:raw`.
Other permitted readers receive the metadata projection with
`config_visible = false`; the guided parameter field is disabled. A metadata
edit sends `preserve_config = true` so stored parameters remain unchanged.
That flag cannot be combined with a replacement `config` map. Privileged
parameter editing and newly authored declarations retain their normal path.
Full `plugin_set` previews additionally require `config:raw` plus `config:write`
(#645), including metadata-only edits: preview envelopes compare the complete
configuration. An absent replacement map follows full-replacement semantics;
`preserve_config = true` explicitly preserves the stored map, an empty map
clears it, and preserve-plus-map is invalid. No hidden keys or map size are
returned to a caller denied comparison access. Direct mutation semantics are
unchanged.
This is an internal Console API contract, not a new TOML configuration key or
a change to the guest ABI.

Validation rules:

- exactly one of `path` or `inline` must be set;
- `type` must be `middleware` or `handler`;
- `abi`, when set, must be `jul-abi/v1` or `jul-abi/v2`, and the module must
  declare the same ABI (checked when the plugin set is built, before Publish);
- `path`, when set, must exist on disk;
- `fetch = true` requires a non-empty `allowed_hosts`;
- `sha256`, when set, must be 64 hexadecimal digits;
- a server/location `plugins = [...]` entry must name a `middleware` plugin;
- a location `plugin = "..."` must name a `handler` plugin, and a location may
  use only one terminal action.

Middleware ordering: server-level `plugins` wrap location-level `plugins`, and
plugin middleware sits outside auth and rate limiting. Within a list, the first
name is the outermost wrapper.

### Module content identity and pinning

A path is not a content identity: the bytes behind an unchanged `path` can
change. Every module Jul loads therefore has an **effective digest** —
`sha256:` plus the SHA-256 of the exact bytes Jul compiles — for `path` and
`inline` sources alike.

Request Diagnose can show a retained WASM invocation failure when the
request ID, stable route ID, and serving generation agree. The evidence
reports the installed digest, ABI, and request or response phase. It
distinguishes an explicit guest exit from a call failure the runtime cannot
attribute; it does not include guest error text. A timeout, cancellation,
load failure, or HTTP status alone is not evidence of a guest exit.
An exact terminal managed reload receipt can separately name a rejected
module candidate if native load, compilation, ABI negotiation, or activation
produced a typed failure. The receipt includes a digest only if the loader
verified the candidate bytes. It does not mark that candidate as serving.

If a managed hot apply rejects a typed module failure during preflight,
the validation error includes a `diagnosis_ref`, not an apply ID. Use
`jul diagnose --question reload --apply-id <diagnosis_ref>` or enter the
same reference in **Operations → Diagnose → Reload**. The submitting
principal needs `config:apply` and `status:read`; references expire after
15 minutes, can be evicted, and do not survive restart or an auth change.
The finding confirms the candidate was neither persisted nor published.

- **One snapshot.** A candidate build reads the module once (bounded at
  128 MiB), checks the WebAssembly header, digests those bytes, verifies the
  optional pin, and compiles the *same* bytes. Rewriting the file after the
  read cannot make Jul compile bytes under a digest they do not have.
- **Reload.** A byte change at an unchanged path is a real replacement, never
  a semantic no-op: the next reload (SIGHUP, file watch, or admin apply)
  compares each module's current digest with the one serving and rebuilds the
  plugin set if any differs. Byte-identical modules keep the running
  generation (a true `no_change`). Jul does not watch module files; content
  identity is evaluated whenever a reload is evaluated.
- **Pinning.** `sha256 = "<64 hex>"` asserts the expected bytes. A mismatch
  fails startup, the admin apply preflight and every reload **before
  Publish**, with an error naming the plugin and both digests (never module
  bytes); the serving generation is untouched. `jul check` validates the pin's
  format only, because it does not load modules.
- **Surfaces.** `GET /api/plugins` reports each serving plugin's `digest`,
  `digest_short` and whether it is `pinned`; the Console shows the short
  digest and never computes one itself. A published reload lists module
  changes as `plugin_modules` (`name`, `before`, `after`) in its reload
  result; a managed apply also records them in the history metadata sidecar
  and as `plugin.module_identity_changed` audit events, and every publish logs
  `plugin module identity changed`. None of these carry module bytes.
- **Compilation cache.** wazero's process-lifetime compilation cache keys
  compiled code by the SHA-256 of the exact bytes plus the compile-affecting
  runtime flags, so changed bytes are always recompiled and unchanged bytes
  are not. Capabilities, limits and host ABI functions are bound when a
  plugin's runtime is built and instantiated, never taken from the cache.

A pin protects against accidental or unreviewed module changes — a rebuilt
artifact, a mistaken copy, a volume that drifted. It does **not** protect
against anyone who can edit both the configuration and the module; that needs
signature/provenance verification, which is tracked separately.

### Review a known WASM revision

| Evidence | Native review decision |
| --- | --- |
| Recent correlated `guest_exit`, current loaded digest and ABI, one stable location consumer | Review an explicitly selected prior revision. |
| Successful managed History entry whose pre-apply configuration pins the same module digest with the same consumer and host grants | Use it as evidence of prior use, not as proof of the bytes currently staged. |
| Uploaded `.wasm` asset exists, matches the prior pin and negotiates the declared ABI | Preview only the module path and pin; preserve plugin scope, ABI, and host grants. |
| Access records disabled, request evidence unavailable, or a trap without a typed guest exit | No revision review; these observations do not establish that a guest exited. |
| Missing usable History, stale generation, unknown failure, shared consumers, missing asset, changed bytes, wrong digest or incompatible ABI | No handoff. Inspect native History, the rejected reload receipt, or plugin inventory as applicable. |
| File-owned authority | Native review does not grant publication rights or create missing managed History. The file owner retains control of publication and recovery. |

On a managed node, stage the exact prior bytes with the native plugin upload
form (`POST /api/plugins/upload`), and identify the History snapshot from the
transition **away from** that revision. Use the snapshot ID, not its apply ID.
The owner reference records the operator's confirmation; it is not a signature.
Save `jul diagnose --json` for the failing request as `finding.json`, then run:

```sh
jul propose --endpoint "$JUL_ADMIN" --token-file "$JUL_TOKEN_FILE" --json \
  --diagnosis-file finding.json --recipe plugin_revision \
  --owner-reference "$APPROVAL_REFERENCE" --history-id "$HISTORY_ID" \
  --staged-module prior.wasm --module-digest "$PRIOR_DIGEST" > review.json
jul propose --endpoint "$JUL_ADMIN" --token-file "$JUL_TOKEN_FILE" --json \
  --diagnosis-file finding.json --review-file review.json --export
```

In the Console use **Operations → Diagnose**, enter the request scope and ID,
then complete **Review a bounded correction** with the same values. Review and
export do not publish or send traffic. Open native configuration review, check
the exact path and pin and the affected route, and acknowledge retirement before
separately approving publication. Inspect the terminal apply receipt and
`GET /api/plugins` for the installed digest. Send fresh requests to the reviewed
route and an unaffected control. Preserve the pre-change source and pinned asset
for recovery; use a separate native plan and publication, then verify both routes
again.

If the same node is now file-owned and retains the qualifying managed History,
open the exact native candidate for owner review rather than using admin Apply.
The file owner validates it with `jul check`, replaces the authoritative source
and triggers the native reload. Verify the installed digest and both routes.
Restoring the original source requires a separate owner publication. Review
cannot attest to unrelated file inputs subsequently changed by the owner.

Run the disposable managed and file-owned walkthroughs from the repository root:

```sh
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  --grep 'WASM revision review'
```

## Writing a plugin

A plugin is an ordinary Go program that imports the guest SDK and sets a single
handler in `init`:

```go
package main

import "juliaplugins/sdk"

func init() {
	sdk.Handle = func(req *sdk.Request) sdk.Action {
		req.SetResponseHeader("X-Plugin", "header-inject")
		return sdk.Continue
	}
}

func main() {}
```

A middleware that blocks some requests:

```go
func init() {
	sdk.Handle = func(req *sdk.Request) sdk.Action {
		if v, _ := req.Header("X-Block"); v == "1" {
			sdk.SetResponseStatus(403)
			sdk.WriteResponseBody([]byte("blocked by request-block plugin\n"))
			return sdk.Stop
		}
		return sdk.Continue
	}
}
```

## Writing a response-phase plugin (jul-abi/v2)

Import the v2 SDK (`juliaplugins/sdk/v2`), subscribe from `HandleRequest`, and
act in `HandleResponse`:

```go
package main

import sdk "juliaplugins/sdk/v2"

func init() {
	sdk.HandleRequest = func(req *sdk.Request) sdk.Action {
		_ = req.SubscribeResponse(sdk.Body) // or sdk.Headers: no buffering
		return sdk.Continue
	}
	sdk.HandleResponse = func(resp *sdk.Response) sdk.Verdict {
		body, err := resp.Body()
		if err != nil { // resp.BodyState() says why
			return sdk.Deliver
		}
		_ = resp.ReplaceBody(redact(body))
		return sdk.Deliver
	}
}

func main() {}
```

```toml
[plugins.redact]
path = "./plugins/v2-redact.wasm"
abi = "jul-abi/v2"
memory_limit = "32m"        # a body transform needs ~2x max_response_body
config = { secrets = "hunter2" }
```

Rules worth knowing before you start (all detailed in [abi.md](abi.md)):

- The response hook runs inside the location's WAF and outside its cache: on
  every response including cache hits, before `response_headers`/CORS and
  compression. Policy denials (auth, rate limit, WAF) are never presented.
- The two callbacks may run on different instances; use `req.SetState` /
  `resp.State()` for per-request data, never package variables.
- A `Body` subscription buffers up to `max_response_body` and delivers the
  response once it completes; declared streams (SSE, gRPC, …), `HEAD`/`204`/`304`,
  `206`, encoded and oversized bodies are presented headers-only with a
  `BodyState` saying why.
- **Keep body subscriptions off large media and download routes.** Each
  subscribed response holds up to `max_response_body` of host memory and
  reaches the client only when complete, so on video, audio or file-download
  routes it adds memory per concurrent request and removes progressive
  delivery; bodies above the cap are presented headers-only anyway. Attach
  body-transform plugins to the API or HTML locations that need them, and use a
  headers-only subscription (or no plugin) on media locations.
- `sdk.Reject` discards the response (status set with `SetStatus` if 4xx/5xx,
  else `502`); a trap or timeout discards it with `500`.
- For HTTP/2 and HTTP/3 WebSocket Extended CONNECT, plugins see the HTTP
  handshake, never tunnel frames. Request-body readers receive an empty body.
  A response-body subscription runs before handshake commitment with
  `UPGRADED` body state and no buffering; header changes and denials still
  apply. A request hook stopping with non-final `1xx` or `2xx` (including
  implicit `200`), or a response hook changing a status to a different `2xx`,
  fails with `500`:
  only the proxy can establish a successful tunnel.

Runnable examples: [`v2-status-header`](../examples/plugins/v2-status-header)
(headers only) and [`v2-redact`](../examples/plugins/v2-redact) (bounded body
transform).

## Building a plugin

Plugins are built for the WASI preview-1 target with the standard Go toolchain;
the example module requires Go 1.27.5 or later. `c-shared` build mode produces
a reactor module (one that exposes a `_initialize` start function instead of
`main`), which is how the host runs guest `init` functions before invoking the
export:

```bash
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o header-inject.wasm ./header-inject
```

The runnable [examples/plugins](../examples/plugins) directory is a self-contained
Go module with the SDK, several example plugins, and a build script that emits the
`.wasm` files used by the test suite.

## The guest SDK

The SDK lives at [`examples/plugins/sdk`](../examples/plugins/sdk) (package
`sdk`). It wraps the raw ABI in a small, allocation-light API.

| Symbol | Purpose |
| ------ | ------- |
| `var Handle func(*Request) Action` | Set in `init`; the host calls it per request |
| `Continue`, `Stop` (`Action`) | Pass the request on / short-circuit with the guest's response |
| `LevelDebug/Info/Warn/Error` | Levels for `Log` |
| `Log(level int, msg string)` | Write to the host log |
| `Request.Method() string` | Request method |
| `Request.URI() string` / `SetURI(string)` | Read / rewrite the request URI |
| `Request.Header(name) (string, bool)` | Read a request header |
| `Request.SetHeader(name, value)` | Set a request header for the next handler |
| `Request.SetResponseHeader(name, value)` / `SetResponseHeader(...)` | Set a response header |
| `SetResponseStatus(code int)` | Set the response status |
| `WriteResponseBody(b []byte)` | Append to the response body |
| `Request.Body() []byte` | Buffered request body (up to the host limit) |
| `Request.Config() []byte` | The plugin's `config` table as a JSON object |
| `KVGet(key) ([]byte, bool)` / `KVSet(key, value) bool` | Key/value store (needs `kv`) |
| `Fetch(method, url string, body []byte) (int, []byte, error)` | Guarded outbound HTTP (needs `fetch`); reads the response body via `last_fetch_len`+`fetch_read`. When the response exceeds `max_fetch_response`, the body is truncated and `LastFetchTruncated()` returns `true`. |

The v2 SDK, [`examples/plugins/sdk/v2`](../examples/plugins/sdk/v2) (import
`sdk "juliaplugins/sdk/v2"`), keeps the same request API (`sdk.Handle` becomes
`sdk.HandleRequest`) and adds `Request.SubscribeResponse`, `Request.SetState`,
`sdk.HandleResponse`, and a `Response` type (`Status`/`SetStatus`,
`Header`/`HeaderValues`/`HeaderNames`/`SetHeader`/`AddHeader`/`DelHeader`,
`BodyState`/`Body`/`ReplaceBody`, `State`, and read-only `Method`/`URI`/
`RequestHeader`), returning `sdk.Deliver` or `sdk.Reject`.

## The `jul-abi/v1` ABI

The SDK talks to the host over the `jul` WebAssembly import module. Authors using
the SDK never call these directly, but the contract is stable and versioned so
other languages can target it. The compatibility guarantees (additive-only in
v1, golden-pinned, prebuilt-guest tested) are documented in
[abi.md](abi.md).

- **Export (guest → host):** `handle_request() -> u32` returns the `Action`
  (`0` = Stop, `1` = Continue). The module is a reactor; the host runs
  `_initialize` once at instantiation.
- **Imports (host functions, module `jul`):**

  | Function | Signature | Notes |
  | -------- | --------- | ----- |
  | `log` | `(level, ptr, n u32)` | Level 0/1/2/3 = debug/info/warn/error |
  | `get_method` | `(buf, limit u32) -> u32` | Caller-allocates; returns full length |
  | `get_uri` | `(buf, limit u32) -> u32` | Caller-allocates |
  | `set_uri` | `(ptr, n u32)` | Rewrites the request URI |
  | `get_request_header` | `(namePtr, nameLen, buf, limit u32) -> i32` | `-1` if absent |
  | `set_request_header` | `(namePtr, nameLen, valPtr, valLen u32)` | |
  | `set_response_header` | `(namePtr, nameLen, valPtr, valLen u32)` | |
  | `read_request_body` | `(buf, limit u32) -> u32` | Caller-allocates; returns the complete body prepared before the call (see [Request bodies](#request-bodies)) |
  | `write_response_body` | `(ptr, n u32)` | Appends to the response body; overflow past `max_response_body` fails the call |
  | `set_response_status` | `(code u32)` | A code outside `100–599` is replaced with `500` |
  | `get_config` | `(buf, limit u32) -> u32` | Caller-allocates; JSON object |
  | `kv_get` | `(keyPtr, keyLen, buf, limit u32) -> i32` | `-1` absent, `-2` capability denied |
  | `kv_set` | `(keyPtr, keyLen, valPtr, valLen u32) -> i32` | `0` ok, `-2` capability denied, `-3` quota exceeded |
  | `fetch` | `(methodPtr,methodLen,urlPtr,urlLen,bodyPtr,bodyLen,buf,limit u32) -> i32` | status on success, `-2` denied (no `fetch` capability), `-3` blocked (plugin `allowed_hosts` / SSRF guard), `-4` error, `-5` blocked by the global `[egress]` allow-list |
  | `last_fetch_len` | `() -> u32` | Retained/capped length of the last `fetch` response |
  | `last_fetch_truncated` | `() -> i32` | `1` if the last `fetch` response was capped at `max_fetch_response`, else `0` |
  | `fetch_read` | `(buf, limit u32) -> u32` | Caller-allocates; re-reads the last retained/capped `fetch` body without another outbound call |

**Caller-allocates convention.** Getters never allocate guest memory. The guest
passes a buffer pointer and its size; the host copies up to that many bytes and
always returns the value's *full* length. If the return is larger than the buffer
the guest grows it and calls again. The SDK helpers (`readInto`, `KVGet`,
`Request.Header`) implement this retry loop.

## Sandbox & capabilities

- **Memory** is capped at `memory_limit` (default 16 MiB) of WebAssembly linear
  memory per guest.
- **Time** is bounded by `timeout` (default 100ms) per invocation. A guest that
  overruns is torn down and the request fails with `500`.
- **Panics** in the guest are contained; the instance is discarded, the request
  fails with `500`, and the server keeps running.
- **Instances** are capped at `max_instances` per plugin (default 64), counting
  idle and in-use instances. Request concurrency above the cap waits up to one
  `timeout` for an instance, then fails with `503` and `Retry-After: 1`; it is
  not counted as a panic.
- **No ambient authority.** Guests get no file system, no network, and no host
  clock beyond the deadline. The only granted capabilities are:
  - **`kv`** — a per-plugin namespaced key/value store shared across that
    plugin's instances. Without the capability `kv_get`/`kv_set` return "denied".
  - **`fetch`** — a guarded outbound HTTP capability restricted to
    `allowed_hosts`. The host validates each URL against the allow-list, refuses
    addresses that resolve to loopback/private/link-local/CGNAT/multicast,
    `0.0.0.0/8`, `240.0.0.0/4`, or the benchmarking range (`198.18.0.0/15`)
    (SSRF guard), re-checks the allow-list on every redirect, and caps the
    response at `max_fetch_response` within `fetch_timeout`. When the server-wide
    [egress allow-list](egress.md#plugin-fetch) is enabled, a fetch must ALSO
    satisfy it — the two are intersected, so a destination the plugin allows but
    the global policy refuses is blocked at dial time and returns the distinct
    `-5` code (versus `-3` for a plugin-local block). Failed fetches log only
    a bounded reason; guest URLs and transport errors are omitted.

  Capability grants are evaluated on every activation/build of a plugin. A new
  generation re-checks the current config's capability policy instead of carrying
  forward the grants from an earlier generation, so a plugin that loses `kv` or
  `fetch` in a later activation is denied those host functions immediately.

### WASM engine

wazero runs guests with one of two engines, chosen once per process:

| Engine | When | Characteristics |
| --- | --- | --- |
| `compiler` | amd64 (with SSE4.1) or arm64 on Linux, macOS, Windows, FreeBSD or NetBSD, **and** the process may map memory as executable | Modules are compiled ahead of time to native code in read+execute memory; fastest |
| `interpreter` | Any other platform, or when executable memory is denied | Pure-Go interpretation; no generated native code; noticeably slower for compute-heavy guests |

Executable memory is denied by W^X policies, most notably systemd's
`MemoryDenyWriteExecute=yes`, which both shipped units set (see
[deployment.md](deployment.md#plugins-and-memorydenywriteexecute)). Jul makes
the same decision wazero would and then selects that engine explicitly, so the
reported engine is the one in use:

- the startup log line `wasm plugin engine` with `mode` and `reason`;
- the Console Status row *WASM plugins* (`engine: …`) and `GET /api/plugins`
  (`engine`);
- `jul doctor` (`SYSTEM_RUNTIME` evidence `wasm_engine`). The engine is a
  property of the process, so run doctor under the same sandbox as the service
  (for example `systemd-run -p MemoryDenyWriteExecute=yes jul doctor ...`) or
  read the running service's log or Console instead.

Benchmarks in this guide were measured with the `compiler` engine.

## Observability

Every invocation updates Prometheus metrics:

- `jul_plugin_invocations_total{plugin,result}` — `result` is `continue`, `stop`,
  or `error` (`handle_request` invocations only, in v1 and v2);
- `jul_plugin_duration_seconds{plugin}` — invocation latency histogram
  (`handle_request`);
- `jul_plugin_panics_total{plugin}` — guest panics/timeouts contained, in either
  phase;
- `jul_plugin_response_invocations_total{plugin,result}` — v2 `handle_response`
  invocations, `result` is `continue`, `reject` or `error`;
- `jul_plugin_response_duration_seconds{plugin}` — `handle_response` latency;
- `jul_plugin_response_body_unavailable_total{plugin,reason}` — body
  subscriptions presented without a body (`none`, `too_large`, `streaming`,
  `encoded`, `partial`, `upgraded`);
- `jul_plugin_instances{plugin}` — live module instances (idle and in use),
  read at scrape time;
- `jul_plugin_instance_waits_total{plugin,result}` — calls that found every
  allowed instance busy: `acquired` after waiting, or `rejected` with `503`;
- `jul_plugin_request_body_failures_total{plugin,reason}` — request bodies a
  body-reading plugin could not prepare, so the guest never ran: `too_large`,
  `read_error` (including an expired `read_timeout`), `canceled` or `retired`.
  These requests are not in `jul_plugin_invocations_total`. An expired
  `body_timeout` or an inspection overload is counted by the
  `jul_inspection_rejections_total` and `jul_inspection_body_timeouts_total` instead (see
  [Inspection governor](#inspection-governor)).

Guest `log` output is emitted on the server log with the plugin name attached.
A contained guest failure logs at most one warning per plugin every 10 s,
`plugin guest failure contained`, with a bounded `reason`: `timeout`,
`canceled`, `guest_exit`, `host_panic` or `unknown`. A wasm trap (including a
Go `wasip1` panic) is `unknown`: wazero does not expose its trap kind through
a stable API. The guest's error text is never logged.

### Request bodies

A module that imports `read_request_body` (either ABI) has each request body
**prepared** before the guest runs. A Go SDK plugin carries the import only
when its code can reach `Request.Body()`; the linker drops it otherwise, as in
the shipped non-reading examples (check with `wasm-objdump -j Import -x`).
Preparation works as follows
([#699](https://github.com/victornife/jul/issues/699)):

1. Jul reads the whole body, up to the plugin's `max_request_body`. A declared
   `Content-Length` above the limit is rejected without reading; otherwise at
   most `max_request_body + 1` bytes are read, whatever the declared length.
   The buffer grows as bytes arrive (at most 32 KiB before the first byte), so
   a declared length alone does not reserve memory. Each buffer, and each
   growth copy, is charged to the
   [inspection governor](#inspection-governor) before it is allocated.
2. Only then is an instance acquired and `handle_request` called with its
   normal `timeout`. `read_request_body` returns the prepared bytes, as often
   as the guest calls it.
3. The next handler receives the exact same bytes, with `Content-Length` set
   to their length. Trailers are kept.

Upload time is not bounded by `timeout`. It is bounded by
`[global.inspection].body_timeout` (default `60s`, in `enforce` mode,
measured from the first body read and never refreshed), a client disconnect,
an explicitly configured server `read_timeout` (HTTP/1.1 and HTTP/2; HTTP/3
does not apply it, see [http3.md](http3.md)) and a reload that retires the
plugin, whichever comes first. No instance is held while the body arrives.

A body over the limit, a read error, a client cancel or a retired plugin
answers `500 plugin error`. The guest and the next handler do not run, and no
instance is acquired. These requests are counted in
`jul_plugin_request_body_failures_total`, not in the invocation metrics. An
expired `body_timeout` answers `408` and an exhausted budget `503`; see
[Inspection governor](#inspection-governor).

In a chain, the first body-reading plugin prepares the body and later ones
reuse it without copying, each still enforcing its own `max_request_body`.

Eligibility is the module's static import, not what a request actually does.
A module that reads the body only on some branch is prepared on every request.
For such a *conditional reader*:

- its early rejection (for example a `403` on a header) is sent only after the
  body has arrived;
- a body over its `max_request_body` answers `500` even when the guest would
  not have read it.

Raise `max_request_body`, or split the header check into its own plugin that
does not import `read_request_body`. Modules without the import are unchanged:
they never read or buffer the body, and it streams to the next handler.

### Inspection governor

Every request that reaches a plugin is admitted to the process-wide
inspection governor configured by
[`[global.inspection]`](configuration.md#globalinspection)
([ADR 0032](adr/0032-aggregate-inspection-resource-governor.md), slice I2 of
[#700](https://github.com/victornife/jul/issues/700)).

**Lease.** The outermost plugin on a route takes one lease before any body is
read or guest runs, and later plugins in the chain reuse it. The lease is held
until the whole downstream handler, including response-phase callbacks, has
returned, so a prepared body stays charged while an origin may still replay
it. WAF-only routes also acquire a lease; routes with neither plugin nor WAF
take no inspection lease.

**What is charged, before it is allocated.**

| Allocation | Charged | Released |
| --- | --- | --- |
| Prepared request body | Its capacity, re-charged before each growth; old and new arrays both stay charged during the copy | When the request ends |
| `fetch` request-body copy | Its length | When the `fetch` call ends. The copy is first detached from every reader, closed or not, and from the request's `GetBody`. A reader the transport still holds 2 s after the response, or when the request ends, is revoked and can no longer read |
| `fetch` response | `Content-Length + 1` when that is within `max_fetch_response`, otherwise `max_fetch_response + 1`, before reading | At the next `fetch`, or when the call ends |
| Per-request state (`set_request_state`) | Its length; an overwrite replaces the charge | When the downstream handler returns, if a response callback is subscribed; otherwise before the request continues |
| Generated response body (`write_response_body`) | Its capacity, before each growth | After the response is written |
| `jul-abi/v2` response-body replacement | Its length | After it is written, or replaced again |
| `jul-abi/v2` response subscription | Its buffer capacity, including both arrays while growing | After the subscription no longer owns the buffer |

Not charged: short strings copied from guest memory (header names and values,
URIs, KV keys), KV values (persistent, bounded by the KV quotas), or compiled
modules. Guest linear-memory ceilings are tracked separately from request
bytes; see [Sizing instances and memory](#sizing-instances-and-memory).

**Outcomes.**

| Condition | `enforce` | `observe` |
| --- | --- | --- |
| Budget exhausted at admission, while a body arrives, or in a host call | `503`, `Retry-After: 1`, body `inspection_overloaded`; gRPC `UNAVAILABLE`. Refusal before guest or origin admission prevents that work; a host-call refusal fails the invocation. On HTTP/1 the connection is closed, so a stalled upload cannot delay the response | Request continues; `jul_inspection_rejections_total{mode="observe"}` counts each charge enforce would refuse, so one request can count several |
| Configured guest-capacity ceiling prevents a new instance | `503` / gRPC `UNAVAILABLE` with `inspection_overloaded`; the metric reason is `guest_capacity`. A failed reload candidate leaves the old generation serving | Instantiation continues and the would-refuse decision is counted |
| At least 64 guest tickets have unresolved teardown | New guest reservations, including candidate prewarming, are refused with the same overload response and an enforced `guest_capacity` decision; already-idle instances remain reusable. Restart if unresolved runtime errors prevent the count from draining | Same safety refusal; `observe` does not bypass this ownership bound |
| Body still arriving after `body_timeout` | `408` (HTTP/1.1 adds `Connection: close`); gRPC `DEADLINE_EXCEEDED` | Request continues; `would_timeout` counted once |
| Response writer cannot set a read deadline, or refuses the abort when `body_timeout` expires | `500`, `unsupported` counted; a refused abort still ends the upload, through the connection's read deadline on HTTP/1 and by closing the request body on HTTP/2 and HTTP/3. An HTTP/1 request on a server that does not register its connections (an embedding, not Jul's own listeners) fails before its body is read, and the connection is closed | Request continues; `unsupported` counted |
| Plugin limits, guest traps, timeouts, instance exhaustion | Unchanged: `500`, or `503` for instance exhaustion | Unchanged |

A guest cannot avoid an overload by ignoring a host function's error return:
the call still ends with `503`. An overload is not counted as a guest panic.
When a request-phase call fails, the response headers set by plugins for that
request (for example `Content-Encoding`), including those set by an earlier
plugin that continued, are removed from the replacement `503`, `408` or `500`.
Headers set by other middleware are kept.
Bytes never wait for budget. A request that waits for a busy instance keeps
its lease and its prepared body for that finite wait.

**Body deadline.** `body_timeout` starts at the first body read and is never
refreshed by later chunks, plugins or replays. It only ever shortens the
transport's own read deadline. It is removed once the body has arrived, so
downloads, SSE, WebSockets and response streaming are not limited by it.
`body_timeout = "0s"` disables it, but not `read_timeout` or the abort on
plugin retirement. On HTTP/2 and HTTP/3 it ends only the affected stream.

**Reloads.** A reload publishes new limits for new admissions and new body
reads only. Requests already admitted keep their charges, and a body already
arriving keeps the deadline it started with. A lowered budget is drained, not
revoked. A limits-only change can publish without rebuilding guest instances;
other candidates warm against the currently published guest ceiling and cannot
borrow an increase that has not yet been published.

A slow upload therefore holds governed bytes, not an instance or guest time:
the budget, not `max_instances`, bounds concurrent body preparation.

### Sizing instances and memory

#### Idle and unused plugin declarations

Jul compiles every configured WASM declaration at startup or reload and eagerly
creates one idle instance, even if never invoked. WASM support alone declares
none. Remove unused declarations to avoid this cost;
`max_instances` caps later pool growth. Inspect `jul_plugin_instances` and
process memory separately: logical capacity is not RSS.

#### Instance and buffer budgets

A plugin holds at most `max_instances` module instances. Each can grow to
`memory_limit` of linear memory. A request holds one only for the duration
of a guest call, not the whole request, and never while its body arrives (see
[Request bodies](#request-bodies)). Worst-case guest memory per plugin is:

```text
max_instances × memory_limit          (default 64 × 16 MiB = 1 GiB)
```

Host-side buffers are separate and follow request concurrency: up to
`max_request_body` per request with a body-reading plugin (one copy, shared by
the chain and kept until the request ends) and, for a `jul-abi/v2`
body subscription, up to `max_response_body` per subscribed response.
Request-side buffers are capped together by `max_buffered_bytes` (see
[Inspection governor](#inspection-governor)), as are response-subscription
buffers and calibrated WAF-state charges. Upstream admission occurs after
request plugins and WAF on proxy routes and does not cap earlier inspection
or routes without an upstream. Account for all enabled layers and overlapping
generations when sizing the host.

`[global.inspection].max_guest_capacity_bytes` defaults to 1 GiB and reserves
the effective page-rounded `memory_limit` for each Jul-managed starting/live
instance across plugin names and generations. Reservation happens before
instantiation; idle reuse is not charged twice. Successful managed teardown
releases the logical reservation after calls and host callbacks return, stock
module close succeeds, and Jul drops its aliases. Startup/close failures retain
known outstanding ownership until cleanup resolves.

This is a logical capacity reservation, not a hard ceiling on memory that
unmodified Wazero may still reference asynchronously, nor a measurement of
committed memory, Go heap or RSS. Jul cannot prove the engine's last-alias
release or bound its reclamation time through the examined public API. The
engine tail is outside this guarantee; use process/container limits as a
separate deployment safeguard. Cancellation remains enabled. `jul check`
validates that the ceiling fits one eager instance of each configured plugin.
The limit is published across reloads; candidates warm against the currently
published ceiling. Size for expected pools and old/candidate overlap.

#### Guest admission recovery and restart

The `unresolved_teardowns` safety gate blocks **new reservations** at 64
unresolved failed guest teardowns, in both enforce and observe modes. It does
not disable reuse of an already-idle instance. Work admitted earlier can take
the count above 64. Merely moving a failed ticket back to `closing` does not
clear the gate: successful managed cleanup must refund its reservation and
decrement the unresolved count. Once the count is below 64, the gate clears
automatically; the byte ceiling and ordinary per-plugin instance limits still
apply. No manual reset or process restart is needed for that recovery, and it
does not reactivate a plugin that has already been retired.

| Condition | Recovery |
| --- | --- |
| Calls/callbacks or pool handoffs are still active | Keep ownership and charges until the work ends and managed teardown can finish. This is drainage, not proof that a failed runtime can be retried. |
| A module close failed, but its owning runtime subsequently closes successfully | Release the retained tickets and slots; new reservations can succeed subject to the remaining limits. The original close error is still reported. |
| The owning runtime's close failed | Jul caches the error and does not call that runtime's close again. Its retained charges require process restart to clear. This can exhaust the byte ceiling even with fewer than 64 unresolved tickets. |
| The count cannot fall below 64 through successful cleanup | Restart the process to restore new-reservation admission. Hot reload, increasing the byte ceiling or switching to observe mode does not override this gate. |

There is no administrative operation that discards an unresolved ownership
charge. See [resource ownership](resource-ownership.md).

#### Guest allocation failures and recycling

The default `max_invocations = 1000` is a recycling interval, not a guarantee
that every guest can handle 1000 calls within its `memory_limit`. A Go guest
can exhaust its own linear-memory allocator and return a contained `500`
before that interval, independently of Jul's host-buffer budget.

The [closeout diagnostic](reviews/evidence/2026-11-19-721-guest-diagnostic/README.md)
used the assessment's byte-identical Go guest with repeated 768 KiB bodies.
Both main and #721 trapped in the guest allocator at call 322 with a 16 MiB
ceiling, and at call 333 with 32 MiB. Setting `max_invocations = 16` completed
1000 calls in that synthetic workload. This is a tested workload-specific
mitigation, not a new default: earlier recycling incurs more instantiation
work, and guest size, body size and response callbacks change the appropriate
interval. Increasing the memory ceiling alone need not eliminate the failure.
Plan v7 of the [maintained assessment](../scripts/inspection-assessment/README.md)
applies this setting to both plugins in the allocation-heavy p1/p2 and additional
bounded s3/s4 profiles; it is no longer only a diagnostic recommendation.
Production logs retain only bounded trap reasons; raw guest errors can contain
request data and are captured only by the synthetic diagnostic.

Size `max_instances` to peak concurrent guest calls, roughly request rate ×
call latency, with headroom. `jul_plugin_instance_waits_total{result="rejected"}`
rising means the cap is too low for the traffic; lower it (or `memory_limit`)
when the memory product above is more than the host can spare.

Callers waiting for an instance are not limited in number. Each waits one
`timeout` while holding its request. In the
[#695 assessment](reviews/2026-11-09-695-waf-wasm-resource-assessment.md)
(2 vCPU / 768 MiB), a 4.4 MB Go (`wasip1`) guest used up to 10–33 MiB of process
memory per live instance, including host buffers. Two subscribing plugins at
16–32 concurrent H2 requests peaked at 516–741 MiB, and 64 slow-uploading
instances led to an OOM kill. Under CPU saturation, guest calls that exceed
`timeout` fail with `500`. Smaller guests (TinyGo, Rust) need less memory.

Since #699, slow uploads no longer hold instances, so `max_instances` no longer
limits how many requests prepare bodies at once. In `enforce` mode,
`max_buffered_bytes` bounds the prepared bodies and other charged host
allocations of all concurrent plugin requests together; excess requests get
`503`. In `observe` mode, concurrent body-reading requests ×
`max_request_body` remains the bound. The guest-memory product above is not
part of that byte budget; `max_guest_capacity_bytes` is the separate logical
reservation ceiling described above, not a physical-memory bound.

## Uploading modules (Console API)

The Console can upload a `.wasm` module to the server over
`POST /api/plugins/upload` (multipart form, file field `wasm`). This is the
highest-consequence write the admin API exposes — it places executable code on
the server — so it is guarded and **off unless explicitly configured**.

**Enablement.** The endpoint is disabled by default. To enable it, set both
`plugin_upload_enabled = true` and a positive `plugin_upload_max_size` (MB) in
`[admin]`. Uploading executable code is a high-consequence write and must be
explicitly opt-in. Uploaded files are written to
`plugin_upload_dir` (default `./jul-data/plugins`).

**Validation performed before anything is written:**

- **Authentication.** Like every admin write, the request requires the admin
  bearer token; keep the admin listener on loopback (see
  [docs/console.md](console.md)).
- **Size cap.** The body is bounded by `plugin_upload_max_size`; an oversized
  upload is rejected with `413` and nothing is stored.
- **Format check.** The first bytes must be the WebAssembly magic (`\0asm`) and
  version `1`; anything else is rejected with `400`. (This is a shape check, not
  a proof of safety — the sandbox is the real containment boundary.)
- **Filename hardening.** The stored name is reduced to its base name and must be
  a simple `<name>.wasm` using only letters, digits, `.`, `_` or `-`. Names with
  path separators, `..`, a leading dot, a non-`.wasm` extension, or any other
  character are rejected, and the resolved path is re-checked to sit directly
  inside `plugin_upload_dir` — an uploaded module can never escape that
  directory (path-traversal defense).
- **Atomic write.** The module is written via a temp file + rename at mode
  `0600`, so a concurrent reader never sees a partially-written module and
  re-uploads replace atomically.

**Trust model.** An uploaded module is still *untrusted code*: it is confined by
the wazero sandbox and the capability rules above (no ambient file/network/clock;
`kv`/`fetch` only when granted). Because upload lets an authenticated operator
add code, treat the admin token as a code-execution credential: restrict the
admin listener to loopback or mTLS, rotate the token, and prefer
`plugin_upload_enabled = false` in environments that ship modules out-of-band.

## Limits and reserved features

The `jul-abi/v1` ABI is request-phase only:

- **No separate response phase in v1.** There is no `handle_response` export in
  v1. Response headers and status set during `handle_request` apply because they
  are written before the next handler runs. The response phase is `jul-abi/v2`
  ([abi.md](abi.md)).

## Conformance matrix

| Scenario | Input | Expected | Covered by |
| -------- | ----- | -------- | ---------- |
| Middleware injects header | `header-inject.wasm`, no special headers | `X-Plugin: header-inject`, next called, `200` | TestMiddlewareInjectsResponseHeader |
| Middleware blocks request | `request-block.wasm`, `X-Block: 1` | `403`, next **not** called | TestMiddlewareBlocksRequest |
| Middleware passes through | `request-block.wasm`, no `X-Block` | `200`, next called | TestMiddlewarePassesThrough |
| Handler plugin blocks | `request-block.wasm` as handler, `X-Block: 1` | `403` | TestHandlerPluginBlocks |
| Guest panic contained | `testguest-panic.wasm` | `500`, next **not** called, server stable | TestPanicIsContained |
| Guest timeout contained | `testguest-loop.wasm`, 150 ms timeout | `500`, next **not** called | TestTimeoutIsContained |
| Slow upload to a body reader | 64 KiB paced over ~400 ms, 100 ms timeout, v1/v2, middleware/handler | `200`, exact body to guest and next, no instance held while it arrives | TestSlowUploadDoesNotConsumeGuestTimeout, TestBodyPreparationHoldsNoInstance |
| Body preparation failures | over limit, read error, cancel, `read_timeout`, retirement (H1/H2/H3) | `500`, guest and next **not** called, reason counted | TestPreparedBodyLimits, TestPreparationFailuresSkipGuestAndOrigin, TestPreparationEndsOnTransportControls, TestForcedRetirementAbortsPreparation |
| One lease per request | Chain of body/non-body plugins, v1/v2, Continue/Stop/error, downstream still running | One lease, body charged once, closed once after downstream returns; uninspected routes take none | TestRequestLeaseSpansChainAndDownstream, TestRequestLeaseClosesOnEveryOutcome |
| Inspection overload | Budget below one request, mid-body exhaustion, refused host call ignored by the guest, gRPC | `503` + `Retry-After: 1` (gRPC 14); no guest, origin or panic count | TestLeaseAdmissionOverloadDoesNoWork, TestBodyChargeOverloadMidRead, TestOverloadReachesStalledH1Upload, TestGuestIgnoringFetchRefusalGets503, TestOverloadGRPCMapping |
| Charged growth | Every growth step refused; overflow; arbitrary chunking (fuzz) | Unchanged buffer on refusal, no false-complete body, charges drain | TestChargedBufGrowHoldsBothArrays, TestReadBoundedRefusedAtEveryStep, FuzzReadBoundedCharged |
| Body deadline | Stalled, slow-valid and empty uploads; `0s`; unsupported writer; observe (H1/H2/H3, full server stack) | `408` in enforce, `would_timeout` in observe, sibling streams unaffected | TestBodyDeadlineOutcomes, TestInspectionOutcomesOverH1H2, TestInspectionOutcomesOverH3, TestServeInspectionDeadlineThroughFullStack |
| KV capability granted | `kv-counter.wasm`, `kv = true` | Counter increments across requests, `X-Count` grows | TestKVCounterWithCapability |
| KV capability denied | `kv-counter.wasm`, `kv = false` | Counter resets every request, `X-Count = 1` | TestKVDeniedWithoutCapability |
| Reload reuses compilation cache | Same module, two generations | Second generation works, first can be closed | TestReloadReusesManager |
| Reload under concurrent load | Live gen + 12 reload cycles while traffic flows | Zero failures (≤5 tolerated for jitter) | TestReloadUnderLoad |
| Fetch allow-list match | `allowed_hosts = ["api.example.com"]` | Allowed host succeeds | TestFetchBlocksDisallowedHost |
| Fetch blocked (evil host) | `allowed_hosts = ["api.example.com"]`, fetch evil.com | `errFetchBlocked` | TestFetchBlocksDisallowedHost |
| Fetch blocks loopback | `allowed_hosts = ["127.0.0.1"]`, fetch loopback | Blocked by SSRF guard | TestFetchBlocksLoopbackEvenIfAllowed |
| Fetch blocks DNS rebinding | Allow-listed host resolves to `127.0.0.1` | Blocked by SSRF guard after resolution | TestFetchBlocksDNSRebinding |
| Fetch honours global egress | Plugin allows host, global `[egress]` does not | Blocked (`-5`) before dial; SSRF still applies when global allows | TestFetchDialIntersection / TestFetchGlobalEgressBlocksDoFetch |
| KV enforces max entries | `kv_max_entries = 2`, three distinct keys | Third `kv_set` rejected | TestKVSetEnforcesBounds |
| KV enforces max bytes | `kv_max_bytes = 100`, 200-byte value | `kv_set` rejected | TestKVSetEnforcesBounds |
| Flush rejects invalid status | Guest status `700` | Host replaces with `500` | TestFlushRejectsInvalidStatus |
| Fetch truncation detected | Response 200 B, `max_fetch_response = 100` | Body capped at 100 B, `lastFetchTruncated = true` | TestFetchTruncationDetected |
| Fetch not truncated | Response 5 B, `max_fetch_response = 100` | Body完整, `lastFetchTruncated = false` | TestFetchNotTruncated |
| Build rejects missing module | `path` points to non-existent file | Build error | TestBuildRejectsMissingModule |
| Set.Has membership | Plugin declared vs missing | `true` / `false` | TestSetHas |
| v2 ABI negotiation | v1/v2 fixtures and hand-assembled modules under both configured ABIs | Matching loads; every mismatch/malformed declaration rejected before Publish | TestNegotiateABIMatrix |
| v2 golden contract | Live `jul-abi/v2` host module + constants | Equals `abi-v2.golden`; v1 surface has no v2 function | TestABIV2Golden / TestABIV1HostModuleHasNoV2Surface |
| v2 metadata hook | Headers subscription, duplicate headers, state | Status/headers/state/request visible; body `NOT_REQUESTED` | TestResponsePhaseEchoMetadata |
| v2 body read/replace | Body subscription | Replaced body, host-owned `Content-Length`, validators dropped | TestResponsePhaseBodyReadAndReplace |
| v2 unavailable bodies | HEAD/204/304/206/encoded/SSE/gRPC/trailer/oversized | Closed body state, body passes untouched, metric counted | TestResponsePhaseBodyUnavailableReasons |
| v2 mutation rules | Forbidden/invalid headers, splitting, header flood, status table | Closed return codes, no injected header | TestResponsePhaseHeaderMutation / TestResponsePhaseStatusMutation |
| v2 reject | `Reject` with/without status | `502`/guest 4xx, empty body, pre-action headers kept | TestResponsePhaseReject |
| v2 failures | trap, loop, OOB pointer, wrong-phase call, reserved result | `500 plugin error`, nothing partially mutated | TestResponsePhaseFailuresFailClosed / TestV2ContractViolationsFailInvocation |
| v2 upgrade | Real hijack and `101` | Hook observes read-only after commit | TestResponsePhaseUpgradeIsObservedReadOnly |
| v2 ordering | cache, gzip/br/zstd, WAF, `response_headers`/CORS, rate-limit denial, upstream error | See [abi.md](abi.md#pipeline) | TestV2* in `internal/app` |
| v2 lifecycle | reload under load, pinned generation, v1↔v2 replacement, churn quiescence | No failures, no leak | TestV2ReloadUnderLoadAndChurnQuiesces / TestResponsePhasePinsRequestGeneration / TestResponsePhaseV1V2Replacement |

## Benchmarks

All benchmarks are relative to `BenchmarkNativeHandler` (plain Go handler, no
plugin overhead). The delta is the guest-invocation cost: ABI boundary crossing,
import trampolines, linear-memory reads/writes, and (for KV) store access.

Run: `go test -tags wasmplugins -bench='BenchmarkPlugin.*' -run='^$' -benchmem ./internal/plugins/`

| Benchmark | Ops | Time/op | B/op | Allocs/op | vs Native |
| --- | --- | --- | --- | --- | --- |
| NativeHandler (baseline) | 6,086,704 | 192 ns | 0 | 0 | 1× |
| PluginMiddleware (Continue, set header) | 61,150 | 16,521 ns | 15,405 | 46 | ~86× |
| PluginHandler (Stop, set status + body) | 57,481 | 20,150 ns | 15,615 | 58 | ~105× |
| PluginKVCounterWithCapability | 45,710 | 23,019 ns | 16,919 | 63 | ~120× |
| PluginParallel (16 threads) | 323,972 | 3,423 ns | 14,725 | 43 | ~18× (amortised) |

**The cost of the v2 response phase** (2026-09-26, same machine class,
`-benchtime 2s`; `guest-calls/op` counts both phases):

| Benchmark | Time/op | B/op | Allocs/op | Guest calls/op |
| --- | --- | --- | --- | --- |
| V1RequestOnly (`v1-current-header-inject`) | 17.1 µs | 19,659 | 65 | 1 |
| V2RequestOnly (no subscription) | 16.2 µs | 23,465 | 68 | 1 |
| V2ResponseMetadata (`v2-status-header`) | 32.4 µs | 39,354 | 136 | 2 |
| V2BodyInspect (`v2-redact`, 1 KiB JSON, no match) | 98.2 µs | 66,931 | 178 | 2 |
| V2BodyReplace (`v2-redact`, 1 KiB JSON, redacted) | 89.9 µs | 82,459 | 197 | 2 |

A v2 plugin that does not subscribe costs what v1 costs. A headers-only
subscription is a second guest call (~2×). The body examples are dominated by the
example's own work — it decodes its JSON config and scans the body on every
call — plus copying the body into and out of guest memory; a body subscription
also holds up to `max_response_body` of host memory until the response is sent.

Run: `go test -tags wasmplugins -bench='BenchmarkV[12]' -run='^$' -benchmem ./internal/plugins/`

**Interpretation.** A single guest call adds ~16–23 μs of wall-clock latency and
~15 KB of transient allocations (mostly wazero runtime state per instance). The
parallel benchmark shows that under concurrency the effective per-request cost
drops to ~3.4 μs because the runtime keeps warm instances and the host reuses
the compilation cache. This is acceptable for middleware that performs
non-trivial work (auth, transformation, enrichment) but not for passthrough
paths where every microsecond counts.

## Known limitations

1. **No streaming hooks.** `jul-abi/v1` is request-phase only; `jul-abi/v2` adds a
   bounded response phase (status, headers, a buffered body up to
   `max_response_body`) but no chunk, SSE, WebSocket-frame or gRPC-message
   hooks (research in #444).
2. **No shared plugin state across names.** Each plugin name gets its own wazero
   runtime and KV namespace. Two plugins cannot share memory or KV keys even if
   they load the same `.wasm` file.
3. **No streaming request/response bodies.** For a module importing
   `read_request_body`, the host buffers the full request body (up to
   `max_request_body`) before the call; the guest accumulates the full response
   body (up to `max_response_body`) before anything is written to the HTTP
   response writer. Large uploads/downloads should bypass the plugin (use a
   handler route without plugins).
4. **Two native ABIs.** `jul-abi/v1` and `jul-abi/v2` are implemented; other
   ABIs (proxy-wasm, http-wasm) would need their own ABI id and host-module
   registrar.
5. **Build-tag required.** Binaries compiled without `wasmplugins` reject any
   config that declares plugins at startup. This is intentional (fail loud) but
   means plugin-enabled builds are larger and have a wider dependency surface
   (wazero).

## Threat model

WASM plugins run untrusted code inside the request path. The following threats
are addressed by design, configuration, or runtime containment:

| Threat | Vector | Mitigation | Residual risk |
| ------ | ------ | ---------- | ------------- |
| Guest escape via memory corruption | Malformed `.wasm`, or a bug in wazero's code generator or interpreter | Where the platform allows it, wazero compiles each module ahead of time to native machine code in executable memory (the "compiler" engine); otherwise, and under W^X policies such as systemd `MemoryDenyWriteExecute=yes`, it interprets (see [WASM engine](#wasm-engine)). No cgo in either mode. The linear-memory cap bounds the blast radius, and Go memory safety protects the host runtime | Unknown bug in wazero's compiler or interpreter (defense in depth: keep wazero updated; the interpreter avoids generated native code) |
| Infinite loop / CPU exhaustion | Guest spins without yielding | Per-invocation `timeout` (default 100 ms) enforced by context cancellation; guest torn down on overrun | Very short spike before cancellation (~timeout + scheduler jitter) |
| Slow request body to a body-reading plugin | Client trickles a valid upload | Body prepared before instance acquisition and outside `timeout`; bounded by `max_request_body`, the absolute inspection `body_timeout` (`408`), client disconnect, a finite `read_timeout` (H1/H2) and plugin retirement (#699, #700) | With `observe` mode or `body_timeout = "0s"` and `read_timeout = 0`, a stalled upload keeps its bytes until the client gives up |
| Memory exhaustion by concurrent plugin requests | Many concurrent body-reading or allocating requests | Request-side host buffers and response-subscription buffers are charged to `max_buffered_bytes`; Jul-managed instance ceilings are reserved against `max_guest_capacity_bytes` (#700) | WAF state is an estimate; engine-retained references are outside the logical guest reservation, and `observe` mode does not enforce ordinary capacity limits |
| Memory or CPU exhaustion by concurrency | Many concurrent requests on a plugin route, each instantiating a module | `max_instances` (default 64) caps live instances per plugin; excess calls wait one `timeout`, then get `503` and are counted in `jul_plugin_instance_waits_total` (#506) | Operator sets `max_instances × memory_limit` above what the host can hold |
| SSRF via `fetch` | Guest calls allowed host that redirects to private or special-use IP | `dialValidatedIPs` blocks loopback/private/link-local/CGNAT/multicast, `0.0.0.0/8`, `240.0.0.0/4`, and `198.18.0.0/15` at dial time; redirect targets re-check allow-list | DNS rebinding to a *public* IP that later changes (low probability; TTL-dependent) |
| KV DoS (unbounded growth) | Guest fills KV with unbounded keys/values | `kv_max_entries` (default 1024) and `kv_max_bytes` (default 1 MiB) enforced per plugin; `kv_set` returns "quota exceeded" | Admin misconfigures quotas to very large values |
| Admin uploads malicious module | Attacker with admin token uploads crafted `.wasm` | Admin endpoint requires bearer token; upload disabled by default; filename hardened; path-traversal defense; module still sandboxed | Compromised admin token (rotate tokens, restrict admin to loopback/mTLS) |
| Information leak via guest error | Guest panics and leaks stack or data in error message | Panic is contained; the host returns generic "plugin error" `500`; guest log goes to server log, not the HTTP client | Server log exposed to attacker (standard log-hardening hygiene) |
| ABI compatibility breakage | New host release changes host function signature | ABI surface is golden-pinned (`abi-v1.golden`); additive-only policy within v1; breaking changes require new ABI id | Operator overrides golden check or builds from unreviewed ABI patch |
| v1/v2 confusion or ABI spoofing | A module built for one ABI configured as the other, or claiming v2 | Explicit `abi` config **and** a static module declaration must agree; separate host modules (`jul` / `jul-abi/v2`); mismatch rejected before Publish | A module can always claim v2 — the check is compatibility, not authenticity (#439) |
| Response-phase bypass of security policy | Plugin rewrites a denial, removes a security header, widens CORS, or injects content after WAF inspection | Response point sits inside WAF and after Auth/RateLimit; `response_headers`/CORS apply after it; policy denials never presented | Where no policy exists a plugin has the origin's authority over its own response |
| Redaction bypass via request shaping | Client sends `Range` or `Accept-Encoding` so the body is partial/encoded | Body subscriptions forward the identity representation (those headers removed); an origin that ignores it yields a closed body state the plugin can reject | Origin that force-compresses or force-ranges |
| Unbounded buffering / framing corruption | Large or streaming response, guest-set framing headers, CR/LF in values | Buffer bounded by `max_response_body`; declared streams never buffered; framing headers forbidden and host-computed; values validated | Undeclared slow streams are delayed until complete or at the cap |
| Cross-request state leak | Guest keeps request data in globals across phases | Per-phase instance model is documented; host-owned per-request state (≤ 4 KiB) released with the request | Guest code that ignores the rule leaks between its own requests, as in v1 |

## Fuzz coverage

The following fuzz targets exercise the ABI boundary and guard logic:

| Target | File | What it fuzzes | Oracle |
| ------ | ---- | -------------- | ------ |
| `FuzzPluginInvoke` | `internal/plugins/fuzz_test.go` | Random request shape (method, URI, headers, body) into `header-inject.wasm` | No host panic; status ∈ [100,599]; no cross-invocation state leak |
| `FuzzHostAllowed` | `internal/plugins/fuzz_test.go` | Adversarial host strings and allow-lists | No panic; deterministic allow/block decision |
| `FuzzResponsePhase` | `internal/plugins/fuzz_response_test.go` | Random action status, header, body and flush pattern through a v2 body subscription with every guest op | No host panic; final status in range; host-owned `Content-Length` matches the bytes; transforms exact |

Run one target at a time: `go test -tags wasmplugins -run='^$' -fuzz='^FuzzResponsePhase$' -fuzztime=30s ./internal/plugins/`

## GA status

| Criterion | Status | Evidence |
| --------- | ------ | -------- |
| ① Behaviour conformance matrix | **Met** | Conformance matrix above +
`internal/plugins/plugins_test.go` |
| ② Benchmarks | **Met** | `internal/plugins/bench_test.go` (v1) and `bench_v2_test.go` (v2 response phase) |
| ③ Known limitations | **Met** | List above |
| ④ Compatibility policy | **Met** | Additive-only ABI policy, golden-pinned surface, prebuilt-guest tested; documented in [abi.md](abi.md) |
| ⑤ Soak test | **Met** | 8h Linux soak 2026-07-16 (21.7M+ requests at ~10K–20K req/s, 0 missing plugin headers, plugin executed correctly on 100% of successful responses) — [evidence](soak-evidence.md#2026-07-16--wasm-plugin-8h-isolated-soak-linux--authoritative-run) |
| ⑥ Feature documentation | **Met** | This document + [abi.md](abi.md) +
[configuration.md](configuration.md) |
| ⑦ Threat model | **Met** | Threat table above |
| ⑧ Parser/input fuzzing | **Met** | `FuzzPluginInvoke`, `FuzzHostAllowed` in `internal/plugins/fuzz_test.go` |
| ⑨ Console surface | **Met** | Plugins panel (declare, attach, detach, upload) shipped in Console v2 |

## Hot upload policy (HR-06B)

`[admin].plugin_upload_enabled`, `plugin_upload_max_size` and `plugin_upload_dir` are hot-reloadable on an existing admin server. A request captures all three values once before multipart processing. If uploads are disabled, Jul rejects the request with `403` **before reading the request body**. Tightening/loosening the size cap or switching directories affects new requests after Publish; an upload already in flight finishes under the generation that admitted it.

Changing directory `A → B` does not migrate, copy or delete plugin files. Disabling uploads also leaves existing files intact and does not activate/deactivate plugins: activation remains configuration-driven. Candidate storage is checked before Publish with reversible probes that do not create the configured final directory. Request writes are confined with `os.Root`, use owner-only temporary/final files on Unix, reject symlink/special-file destinations and retain atomic replacement semantics.

See [Admin runtime hot reload (HR-06B)](admin-runtime-hot-reload.md) for the complete request-generation, Prepare/Publish, rollback and filesystem-safety contract.

## Signed media and download URLs

The [signed-url example](../examples/plugins/signed-url/README.md) protects GET/HEAD
media and download paths with HMAC-SHA256, expiry and key rotation. It includes
Go/WASI source, Bash/PowerShell builds, a runnable `jul.toml` and a Go link issuer:

```bash
# From examples/plugins, with the same unpadded base64url secret as Jul:
go run ./signed-url/sign -path /media/demo.txt -kid current -ttl 300
```

The guest deliberately uses `jul-abi/v1`: authorization completes in the
request phase before the location runs. It works in the v2-capable runtime and
can share a chain with v2 response plugins; compiled-guest tests cover both
orders, GET/HEAD, Range 206 and rejection before the handler/response hook.
Keep its declaration at `abi = "jul-abi/v1"`; selecting v2 requires a guest
built with the v2 SDK and matching marker/imports. See [which ABI to use](abi.md#which-abi-should-i-use).

Use `${env:SIGNED_URL_KEY}` or `${file:/run/secrets/signed-url-key}` in the plugin's
`config` under `key.<kid>`. The verifier uses constant-time MAC comparison and
403 for every denial, including expiry; fixed plugin logs distinguish reasons
without recording credentials. The [protocol and recipe](../examples/plugins/signed-url/README.md#exact-signing-protocol)
define canonical paths, authenticated key IDs, configurable query names, skew,
lifetime bounds and caching/logging/replay limitations. This is a bounded
reference extension, not built-in `secure_link` compatibility. NGINX signature
formats require issuer migration; the importer keeps those directives blocking.

WASI guests receive the host wall clock for time-based validation. This supplies
no filesystem/environment/network access; the guest still receives secrets only
through Jul's resolved plugin config. Existing invocation, instance and memory
limits apply.
