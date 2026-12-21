# Response compression

Jul.IA can **compress responses** on the fly using `gzip` (always available),
`brotli`, or `zstd` (build-tagged). The best codec is negotiated with the
client via `Accept-Encoding`, and static files can be served from precompressed
sidecar files (`.gz`, `.br`) to avoid recompression cost.

This is **Y1-02**. `gzip` is in **core**; `brotli` requires the `brotli` build
tag and `zstd` requires the `zstd` build tag.

> **Maturity:** **GA** (see [ADR 0003](adr/0003-maturity-and-ga.md)).

## Contents

- [Supported encoders](#supported-encoders)
- [Negotiation](#negotiation)
- [When compression applies](#when-compression-applies)
- [Precompressed sidecars](#precompressed-sidecars)
- [Config reference](#config-reference)
- [Structured sparse updates](#structured-sparse-updates)
- [Benchmarks](#benchmarks)
- [Security / threat note](#security--threat-note)
- [GA status](#ga-status)

## Supported encoders

### Encoder selection

Gzip is available in every build. Brotli and Zstandard are optional codecs;
their build requirements and settings are described separately below.

Configure preference order in `[compression].encoders`. The first encoder the
client accepts (by q-value) is chosen, with server preference as the tie-break.

### gzip (core)

`gzip` uses Go's `compress/gzip` and is always available. Its compression level
is 1–9, with 6 as the default. It is the universal fallback when optional codecs
are not compiled in.

First, enable gzip so Jul compresses responses:

```toml
[compression]
enabled = true
encoders = ["gzip"]
```

Negotiation avoids breaking old clients: check `Accept-Encoding: gzip`,
`Content-Encoding: gzip` and `Vary: Accept-Encoding`. Clients that do not accept
gzip receive an uncompressed response, not an incompatible encoding.

### Brotli

`br` uses `github.com/andybalholm/brotli` and requires the `brotli` build tag.
Its compression level is 0–11, with 6 as the default. It can provide a better
compression ratio than gzip at a higher CPU cost.

### Zstandard

`zstd` uses `github.com/klauspost/compress/zstd` and requires the `zstd` build
tag. Jul maps configured levels 1–4 to the library's Speed* levels; it is fast
and can provide a ratio near gzip level 9.

To enable the Zstandard response encoder, set `enabled = true` and
`encoders = ["zstd", "gzip"]` in `[compression]` for gzip fallback.

## Negotiation

The middleware parses `Accept-Encoding` q-values and selects the best match from
the configured `encoders`. If the client sends no `Accept-Encoding`, or q=0 for
every configured encoder, the response passes through uncompressed. The `Vary:
Accept-Encoding` header is always added so caches do not serve a compressed
response to a client that cannot decompress it.

### Behaviour matrix

| Scenario | Expected behaviour | Test coverage |
| --- | --- | --- |
| Client sends `Accept-Encoding: gzip` | Response compressed with gzip | ✅ `TestCompressNegotiation` |
| Client sends no `Accept-Encoding` | Pass-through, `Vary` added | ✅ `TestCompressNegotiation` |
| Client sends `Accept-Encoding: br` but build lacks `brotli` tag | Pass-through (startup would have errored) | ✅ startup validation |
| Response already has `Content-Encoding` | No double-compression | ✅ `TestCompressNoDoubleEncode` |
| Request has `Range` header | No compression (pass-through) | ✅ `TestCompressSkipsRange` |
| Compressed response carries a strong `ETag` | Tag re-emitted weak (`W/"…"`); weak or absent tags unchanged | ✅ `TestCompressionWeakensStrongETag` |
| Resume with `If-Range` holding the compressed representation's tag | Full `200` (never identity bytes spliced onto a coded partial) | ✅ `TestCompressedETagCannotSatisfyIfRange` |
| Request has `Cache-Control: no-transform` | No compression; original representation preserved | ✅ `TestCompressionRespectsCacheControlNoTransform` |
| Response has `Cache-Control: no-transform` | No compression; original representation preserved | ✅ `TestCompressionRespectsCacheControlNoTransform` |
| Response smaller than `min_size` | Pass-through | ✅ `TestCompressMinSize` |
| Content-Type not in `types` | Pass-through | ✅ `TestCompressMIMEGate` |
| SSE stream with `Flush()` | Decision forced, encoder flushed + underlying flushed | ✅ `TestCompressSSEFlush` |
| WebSocket upgrade (Hijack) | No finalisation, raw connection preserved | ✅ `TestCompressHijack` |
| Empty body (204/304) | No compression, `Vary` still added | ✅ `TestCompressEmptyResponseHasVary` |
| `103 Early Hints` (or any other 1xx) ahead of the real status | Passes through untouched; the compression decision is made against the final status alone | ✅ `TestCompressInterimResponseDoesNotLatchTheFinalStatus`, `TestCompressInterimThenImplicitOKStillCompresses` |
| Encoder pool reuse | Same encoder instance reset across requests | ✅ `TestCompressEncoderReuse` |
| Unknown encoder in config | Startup error: "not compiled in this build" | ✅ `TestCompressUnknownEncoderErrors` |

## When compression applies

All gates must pass:

1. **Client accepts** — `Accept-Encoding` includes a configured coding with q > 0.
2. **Body allowed** — not 204 or 304. A `1xx` (`103 Early Hints`, etc.) never reaches this gate at
   all: it passes straight through, without latching, so the decision is made once against the real
   final status (#331).
3. **Not already encoded** — `Content-Encoding` header is absent.
4. **Transformation allowed** — neither the request nor response carries the case-insensitive `Cache-Control: no-transform` directive.
5. **No Range** — request does not carry a `Range` header.
6. **Above min_size** — buffered body ≥ `min_size` (default 1 KiB).
7. **MIME type matches** — response `Content-Type` matches the `types` allow-list.

`no-transform` is evaluated before Jul changes representation metadata. The
original body, `Content-Length`, response cache policy and existing encoding are
therefore preserved. The middleware still adds `Vary: Accept-Encoding` because
the same resource may be transformable for a different request or response.

The middleware buffers the first `min_size` bytes before deciding, so very small
responses are not penalised by compression overhead.

### Validators (`ETag`)

A compressed body is a different byte sequence from the identity body the
handler or upstream produced, so a strong `ETag` cannot name both (RFC 9110
§8.8.1 and §8.8.3.3). When Jul compresses on the fly, a strong `ETag` is
re-emitted as weak (`"abc"` becomes `W/"abc"`); weak and absent tags are left
unchanged, and uncompressed responses keep their original tag. This matches
NGINX (1.7.3 and later).

- `If-None-Match` uses weak comparison, so revalidation still returns `304`.
- `If-Range` requires a strong match, so a download resumed with the weak tag
  receives the full `200` body instead of identity bytes appended to a
  compressed partial file.
- A `304` carries the handler's tag unchanged because it has no body to
  compress (NGINX behaves the same way).

Precompressed sidecars are separate files with their own tags and are not
affected.

## Precompressed sidecars

The static-file handler (`root` locations) can serve pre-generated `.gz` or `.br`
files when `precompressed = true` and the client accepts the matching encoding.
This avoids on-the-fly compression CPU cost for static assets.

```toml
[compression]
enabled = true
encoders = ["br", "gzip"]
precompressed = true
```

Rules:

- Sidecar files must sit next to the original (`app.js` + `app.js.gz` + `app.js.br`).
- Only `gzip` and `br` sidecars are supported (zstd sidecars are not implemented).
- The sidecar bytes are served verbatim; they must be valid compressed data.
- `no-transform` governs dynamic intermediary compression. A precompressed sidecar is an operator-provided stored representation and remains subject to the static-file negotiation rules.

## Config reference

```toml
[compression]
enabled         = true
encoders        = ["zstd", "br", "gzip"]   # server-preference order
level           = 0                         # 0 = encoder default; 1–9 for gzip, 0–11 for br
min_size        = "1k"                      # smallest body to compress
types           = ["text/*", "application/json", "application/javascript", "application/xml", "application/wasm", "image/svg+xml"]
precompressed   = true
```

Validation:

- Each encoder in `encoders` must be compiled into the build (or startup fails).
- `level` must be in the configured 0–11 range; `0` selects the encoder default.
- `min_size` must be ≥ 0.
- `enabled = true` with an explicit `encoders = []` is **not** "no encoders": it
  is defaulted to `["gzip"]`, like an omitted list. `jul lint` warns about the
  explicit empty list (#511). To turn compression off, set `enabled = false`.

## Structured sparse updates

`compression_set` updates `[compression]` without regenerating a whole TOML
table. Omitted fields are preserved. Supplying `enabled = false` disables the
middleware while retaining dormant encoder, level, size, type, and sidecar
settings for a later re-enable. Explicit `level: 0` selects the encoder default,
and explicit `precompressed: false` is retained.

Supplied encoder and MIME arrays replace the current arrays and are defensively
copied. An empty `encoders` or `types` array resets that field through the
normal parser defaults after the complete candidate is marshaled and reparsed.
Blank entries and malformed sizes are rejected. Duplicate behavior stays the
same as raw configuration validation. An unavailable `br` or `zstd` encoder
fails authoritative build-tag preflight; it is never silently removed.

The operation validates a copy before assigning, so a malformed late field
cannot partially mutate earlier fields. Its audit/preview summary lists only
changed field names. Compression changes remain hot-reloadable according to the
canonical lifecycle registry. The current Traffic Controls form uses this
operation through completed #81; its guided TOML path also remains supported.

## Benchmarks

From `go test ./internal/middleware/ -bench=. -benchmem` on a modest VM (gzip
only; brotli/zstd tags not enabled):

| Benchmark | ops/sec | time/op | allocs/op |
| --- | --- | --- | --- |
| `CompressionPassThrough` (no Accept-Encoding) | ~150 K | ~7.3 μs | 19 |
| `CompressionGzipSmall` (~80 B JSON) | ~35 K | ~49 μs | 28 |
| `CompressionGzipLarge` (~8 KiB HTML) | ~5.5 K | ~306 μs | 31 |
| `CompressionEncoderReuse` (pool hot path) | ~30 K | ~41 μs | 28 |

**Key take-away:** pass-through is ~7 μs; small-body gzip adds ~42 μs;
large-body gzip is dominated by the compression algorithm (not the middleware
overhead). Encoder pooling keeps allocation count flat.

## Security / threat note

| Threat | Risk | Mitigation |
| --- | --- | --- |
| **BREACH attack** | Compression + reflection of a secret in the response body can leak the secret byte-by-byte via response-size side channel | Jul.IA has no built-in BREACH mitigation. Defences: disable compression for pages that echo user input mixed with secrets; use CSRF tokens that rotate per request; deploy TLS with no compression at the record layer |
| **CRIME attack** | Historic TLS-level compression attack | TLS compression is disabled by default in Go's TLS stack; not applicable to HTTP response compression |
| **Compression bomb (zip bomb)** | Attacker sends a tiny request that triggers a huge compression ratio, exhausting memory | Min-size gate prevents tiny triggers; the encoder operates on a streaming basis (bounded memory). No defence against intentionally-decompressable huge payloads — that is an upstream/application concern |
| **Cache poisoning via Vary** | Incorrect `Vary` handling causes a compressed response to be served to a non-compressible client | `Vary: Accept-Encoding` is set on **every** response, including pass-through and empty-body |
| **Prohibited transformation** | A sender or requester uses `no-transform` because representation changes would break signatures, media semantics, or policy | Jul checks request and response `Cache-Control` case-insensitively and passes the original representation through unchanged |
| **Sidecar data leak** | `app.js.gz` contains stale/dev data and is served in production | Sidecars are opt-in (`precompressed = true`); operators control what files exist on disk |
| **CPU exhaustion** | Many unique URLs with large bodies cause continuous recompression | Precompressed sidecars eliminate CPU for static assets; dynamic responses are the application domain |

## GA status

Per [ADR 0003](adr/0003-maturity-and-ga.md), compression is **GA**:
the soak test (criterion 5) was completed on 2026-07-04.

| # | GA criterion | Status |
| --- | --- | --- |
| 1 | Behaviour matrix published | ✅ [Supported encoders + Behaviour matrix](#supported-encoders) |
| 2 | Published benchmark numbers | ✅ [Benchmarks](#benchmarks) |
| 3 | Documented known-limitations | ✅ brotli/zstd build-tagged; zstd sidecars not supported; no BREACH mitigation |
| 4 | Stable config/API contract (semver-guarded) | ✅ `CompressionConfig` frozen under [compatibility policy](compatibility.md) |
| 5 | Long-running soak test passed | ✅ soaked 1h windows 2026-07-04 (11.6M req, 0% err) — [evidence](soak-evidence.md#2026-07-04--compression-soak-local-windows-1-hour-50-workers) |
| 6 | Runnable example + docs | ✅ [testdata/compression.toml](../testdata/compression.toml) + this doc |
| 7 | Security / threat note | ✅ [Security / threat note](#security--threat-note) |
| 8 | Fuzzing where parsing is involved | n/a — uses go-toml parser (Y1-08); q-value parser is covered by unit tests |
| 9 | Self-explanatory Console surface | ✅ Console **Status** panel shows compression enabled + active encoders |

## Console round-trip behavior (#81)

The Traffic Controls editor now initializes all six editable compression fields
from the complete safe projection and sends one sparse `compression_set`.
Reviewing without edits emits no operation. Disabling compression changes only
`enabled`; dormant encoder order, `level`, `min_size`, MIME types, and
`precompressed` remain intact. Explicit `false`, `0`, and intentionally empty
encoder/type arrays are transmitted rather than dropped by truthiness checks.

## MIME and NGINX migration

Configured static MIME tables apply to the original resource before choosing a
precompressed sidecar. This lets explicit content types drive the existing
compression allow-list consistently. The NGINX importer maps static HTTP
gzip_types into compression.types and retains NGINX's implicit text/html.
Repeated HTTP declarations accumulate unique types; `*` makes the whole set unrestricted.
Only exact media types and the all-types `*` form of NGINX gzip_types translate.
Family patterns such as `text/*` and `*/*` remain blocking: Jul would interpret
them as wildcards, while NGINX treats them as literal type names.

See [MIME policy](configuration.md#mime-policy-and-response-expiration) and
[bounded importer rules](nginx-importer.md#common-idioms-expiration-and-mime-523).
