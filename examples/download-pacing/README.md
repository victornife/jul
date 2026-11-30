# Experimental constrained-link workload

This HTTP/1 workload can compare disabled and enabled download pacing on an
isolated constrained link. It also exercises existing request-rate and
upstream-admission controls. It does not qualify HTTP/2, HTTP/3, reload, or
the Console.

The `[download_pacing]` table configures one shared node response-body budget.
Pacing is disabled by default; enabling requires an integer rate of 1 through
1,073,741,824 bytes/s and burst of 65,536 through 16,777,216 bytes. Disabled
configurations may retain these values.

The candidate selects GET responses from static and non-gRPC proxy routes;
other methods are unshaped and HEAD has no body. WebSocket refusal bodies can
be shaped, but accepted tunnel frames are excluded. It accounts for
content-encoded body bytes accepted by the response writer, not network
emission; transport queues, framing, retransmissions and unrelated traffic
require separate uplink headroom. The candidate rejects an enabled policy in
runtime preflight and handler construction if an eligible static or proxy
route has plugins; the request-time guard also fails closed. Plugin
compatibility is not yet complete.

On eligible routes, HTTP/1 GET requests with a body, visible `Expect` headers,
unrecognized upgrades, and requests whose content type identifies gRPC are
rejected with 503 rather than silently bypassing the budget. Requests with
unverified framing or without a supported per-stream write deadline are also
rejected. HTTP/2 writes must fit the 65,536-byte atomic grant bound; Jul's
supported body producers cooperate with that bound. The implementation and
qualification do not cover arbitrary response-writer extensions.

The budget uses bounded grants of at most 65,536 bytes, with up to 1,024
waiters and 1,024 outstanding grants. A full queue rejects additional grant
requests. Tiny, short and large waiters use bounded-overtaking queues; progress
depends on outstanding writers completing and the clock advancing. In addition
to the configured rate and burst, delayed grants can admit up to 65,536 bytes
times the sum of the waiter and outstanding limits into a later acceptance
interval. Transport queues can delay emission further and are not included.

An enabled policy change preserves one process-owned budget and does not
replenish its burst. Active paced responses use that budget through rate
changes and rollback. Disabling stops pacing newly selected requests; already
paced responses retain the budget. Re-enabling waits for unpaced requests to
finish and temporarily returns 503 to new requests while fenced. Long-lived
streams can cause the reload to exceed its configured timeout.

Pacing waits and writes have a 24-hour upper bound, but configured downstream
write and send deadlines can be shorter. A disconnect cancels waiting; failures
after response headers are committed abort the response. A slow paced proxy
response can hold its upstream admission slot, so use static/cache paths or
separately bounded upstream pools when interactive traffic needs capacity.
Request-rate limiting remains independent of this shared byte budget.

NGINX `limit_rate` is a per-response limit and is not equivalent to this
shared node budget. The importer does not translate it into
`[download_pacing]`; operators must select and validate a separate aggregate
policy rather than assuming an automatic migration.

The script uses disposable Linux user and network namespaces and a private
chroot for Jul; it does not change host interfaces or qdiscs. It requires
unprivileged user namespaces, `unshare`, `ip`, `tc`, `chroot`, `curl`, `cmp`,
`grep`, `sed`, the core utilities, Python 3 and Go. The default build is a lean
Linux binary with `CGO_ENABLED=0`; this is the tested build profile, not a
full-featured deployment. Some systems disable user namespaces; the script
fails instead of modifying host networking.

From the repository root, build one static binary and use it for all runs:

```sh
fixture_dir=$(mktemp -d)
CGO_ENABLED=0 go build -o "$fixture_dir/jul" ./cmd/jul
sha256sum "$fixture_dir/jul"
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh baseline > baseline.json
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh downloads > downloads.json
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh downloads proxy > proxy-downloads.json
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh downloads cache > cached-downloads.json
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh range static
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh range proxy
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh range cache
if ! JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh flood > flood.json; then
  echo "Flood run failed; inspect flood.json and stderr."
fi
JUL_BINARY="$fixture_dir/jul" JUL_DOWNLOAD_PACING_RATE=262144 \
  JUL_DOWNLOAD_PACING_BURST=65536 sh examples/download-pacing/run.sh flood > paced-flood.json
JUL_BINARY="$fixture_dir/jul" sh examples/download-pacing/run.sh limits
sha256sum "$fixture_dir/jul"
rm -f "$fixture_dir/jul"
rmdir "$fixture_dir"
```

Without `JUL_BINARY`, the script builds its own lean binary per invocation.
A supplied binary must be statically linked. Each run creates an isolated
4 Mbit/s TBF link with a 64 KiB burst and 300 ms latency setting. `baseline`
offers 50 proxied API requests at 200 ms intervals using ten API workers.
`flood` offers the same API workload using the same worker capacity, alongside
two separate workers downloading a 2 MiB static body each. `downloads` runs
only those two downloads. Add `static` (the default), `proxy`, or `cache` after
the mode to select the download source; use the same source for a matched
baseline and flood. The fixture enables a 16 MiB memory cache with a 4 MiB
entry limit; the cached origin response has a 60-second lifetime. The cache
source is warmed before the workload and each download must report
`X-Cache: HIT`. The Python workload uses a fresh HTTP/1 connection with
`Connection: close` for each request. The backend is a local Python HTTP server.
`range` verifies a single 1 KiB partial response, its `Content-Range`, and
matching and stale `If-Range` validators. The mock backend implements that
one range only. The sample has distinct 1 KiB blocks so the returned data
distinguishes the requested offset.

Each workload response's HTTP status, version, byte count and SHA-256 are
checked. The API p95 and p99 limits are 150 ms and 250 ms, measured from
scheduled offer to completed response. Flood also requires at least 20 API
requests overlapping a download. The JSON includes every API latency and
download result; qdisc
statistics are written to stderr. A missed threshold or integrity check returns
nonzero. **An unpaced flood can legitimately fail these thresholds**, and that
failure is the baseline to compare with the enabled policy.

For enabled runs set both `JUL_DOWNLOAD_PACING_RATE` and
`JUL_DOWNLOAD_PACING_BURST` in bytes; the example uses 262,144 bytes/s and
65,536 bytes. Download and flood runs also apply the receiver-sample check
with a default 524,288-byte tolerance, configurable through
`JUL_DOWNLOAD_PACING_TOLERANCE`. Compare at least three runs per mode/source;
the targets are intact response hashes, 50 successful API requests, at least
20 overlapping requests and the p95/p99 thresholds above. The sample tolerance
is a fixture observation, not a guarantee about network emission.

### Candidate measurements

On 2026-11-30, a lean Go 1.27.4 Linux/arm64 build on WSL2
(`6.18.58.1-microsoft-standard-WSL2`) used the workload above with a 4 Mbit/s
link, 262,144 bytes/s rate and 65,536-byte burst. The binary SHA-256 was
`5f02b14a91370866a1dd1718194cfcc62eba2928e91443ec0df60a22c2a03a7f`;
this was a candidate build, not a release artifact.

Three runs per static, proxy and cache source produced the following ranges.
All downloaded bodies matched their expected SHA-256; cache runs verified hits.

| Workload | Download duration per response | API p95 | API p99 | Result |
| --- | --- | --- | --- | --- |
| Downloads only, disabled | 4.46–8.65 s | — | — | 9/9 runs passed |
| Downloads only, enabled | 15.36–15.91 s | — | — | 9/9 runs passed |
| Flood, disabled | 4.46–8.70 s | 577–789 ms | 585–1,681 ms | 9/9 missed latency targets; 50/50 requests succeeded in each |
| Flood, enabled | 15.50–15.85 s | 2.86–6.13 ms | 5.53–20.06 ms | 9/9 passed; 50/50 requests succeeded and overlapped downloads in each |

Enabled receiver observations stayed within the predeclared 524,288-byte
tolerance; the largest sampled excess over rate times interval was 65,577
bytes, including the configured burst. These are HTTP/1 receiver observations
on this fixture, not a server-emission guarantee or a general deployment
latency claim. Enabled Range/If-Range checks passed for all three sources;
the separate limits run returned `204`, `429`, `503`, and `200` as expected.
HTTP/2, HTTP/3, real network and operator-browser qualification are separate.

An isolated two-worker fence benchmark on the same host measured 178–193
ns/op and 24 B/op with pacing disabled, versus 1.07–1.11 ns/op and zero
allocation without the fence; enabled selection measured 270–286 ns/op and
368 B/op. These are handler-fence microbenchmarks, not end-to-end throughput
measurements. Reproduce with
`go test ./internal/app -run '^$' -bench '^BenchmarkDownloadPacingFence$' -benchmem -count=3`.

`limits` checks a request-rate sequence of `204`, `429`, and a separate
upstream-admission `503` while one slow backend request occupies its only
slot; the admitted slow request must finish with `200` and `ok`. It does not
establish a Console reason or a download-pacing signal.

The driver can also calculate a receiver-sample window excess when explicitly
given a rate, burst and tolerance. Receiver scheduling and buffering can shift
bytes between observations, so a passing receiver check **cannot prove** a
server-emission envelope; the completed feature needs an independently
verified server-side accounting boundary and tolerance.

Run the driver tests with:

```sh
python3 -m unittest discover -s examples/download-pacing -p 'workload_test.py'
```
