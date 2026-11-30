# Experimental constrained-link workload

This is an **unpaced HTTP/1 harness**, not a download-pacing example or
qualification. The #626 candidate is wired into serving but configuration
still rejects enablement. This fixture can establish an unpaced baseline and exercise existing request-rate and
upstream-admission controls while the feature is being developed. It does not
yet test enabled pacing, HTTP/2, HTTP/3, reload, or the Console.

The draft reserves a `[download_pacing]` table with integer
`rate_bytes_per_second` and `burst_bytes` fields for one shared node
response-body budget. Disabled configurations may retain these values; a
nonzero rate must not exceed 1,073,741,824 bytes/s and a nonzero burst must
be between 65,536 and 16,777,216 bytes. Setting `enabled = true` is rejected
until the serving and transport guarantees are implemented. These fields do
not shape traffic in this draft.

The candidate selects GET responses from static and non-gRPC proxy routes;
other methods are unshaped and HEAD has no body. WebSocket refusal bodies can
be shaped, but accepted tunnel frames are excluded. It accounts for
content-encoded body bytes accepted by the response writer, not network
emission; transport queues, framing, retransmissions and unrelated traffic
require separate uplink headroom. The candidate rejects an enabled policy in
runtime preflight and handler construction if an eligible static or proxy
route has plugins; the request-time guard also fails closed. Plugin
compatibility is not yet complete.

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
failure is the baseline the eventual enabled feature must improve.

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
