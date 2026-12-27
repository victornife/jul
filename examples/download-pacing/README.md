# Experimental constrained-link workload

This workload compares disabled and enabled download pacing on an isolated
constrained link. It also exercises existing request-rate and upstream-admission
controls. HTTP/1 uses independent connections; HTTP/2 and HTTP/3 normally use
concurrent streams on one reused connection. The simultaneous-POST workload
uses four reused multiplexed connections. It does not qualify reload or the
Console.

The `[download_pacing]` table configures one shared node response-body budget.
Pacing is disabled by default; enabling requires an integer rate of 1 through
1,073,741,824 bytes/s and burst of 65,536 through 16,777,216 bytes. Disabled
configurations may retain these values.

For a named-pool configuration with Media reserved at 60 MB/s and Exports at
40 MB/s under a 100 MB/s parent, validate
[`named-pools.toml`](named-pools.toml) with:

```sh
go run ./cmd/jul check -config examples/download-pacing/named-pools.toml
```

In three terminals, start independent, loopback-only origins:

```sh
python3 examples/download-pacing/pool_origin.py 18081    # Exports
python3 examples/download-pacing/pool_origin.py 18082    # Media
python3 examples/download-pacing/pool_origin.py 18083    # Direct-global
```

Run Jul with `jul serve -config examples/download-pacing/named-pools.toml`.
If this is a fresh lab with no effective-version key, run
`jul version-key init` first. To keep the lab isolated from an existing Jul
installation, set `JUL_EFFECTIVE_VERSION_KEY_FILE` to a key path in a private
lab directory before both commands.
The names are bound to `/exports/` and `/media/`; `/direct/` goes through the
parent only, and `/interactive` returns an unpaced `204`. Check the response
hashes and overlapping transfers with:

```sh
curl -fsS http://127.0.0.1:18081/expected | sha256sum
curl -fsS http://127.0.0.1:18080/exports/body | sha256sum &
curl -fsS http://127.0.0.1:18080/media/body | sha256sum &
curl -fsS http://127.0.0.1:18080/direct/body | sha256sum &
curl -fsS -o /dev/null -w 'interactive: %{http_code}\n' http://127.0.0.1:18080/interactive
wait
```

The four hashes should match. For a hard-cap control, set
`lend_unused_capacity = false` and keep both bindings. For the flat control,
also remove both `download_pacing_subpool` bindings and child tables; keep
the same parent and routing. Revalidate each config with `jul check` before
restarting. These examples are loopback smoke tests, not a saturated-link
or reclaim latency measurement.

The automated HTTP/1.1, HTTP/2 and HTTP/3 fixture verifies exact per-tier
settlement, response hashes and fixed-length and streaming upload integrity.
It uses a 4,000,000 B/s parent and two 3,000,000 B/s child maxima with 2,400,000
and 1,600,000 B/s reservations, a 65,536-byte burst at each tier, and three
384 KiB transfers per named pool, plus a direct-global GET and unpaced
control. Run it and the separate first-grant timing fixture with:

```sh
go test -tags http3 ./internal/app -run '^TestPacingSubpoolsHTTP123$' -count=1 -v
go test -race ./internal/downloadbudget -run '^TestSubpoolReclaimsFullReservationUnderSustainedDemand$' -count=3
go test ./internal/downloadbudget -run '^$' -bench '^BenchmarkSubpoolReclaimFirstGrant$' -benchtime=100x -count=1
go test -tags http3 ./internal/app -run '^TestPacingSubpoolReclaimWhileBorrowerBlockedHTTP123$' -count=3 -v
```

The timing fixture uses the example's 100 MB/s parent, 60/40 MB/s
reservations and 65,536-byte grants. It compares 100 first-grant observations
with and without an outstanding Exports authorization. The p99 threshold
is 100 ms for this scheduler-only fixture. It does not measure sustained
reserved-rate recovery, transport-blocked I/O, or interactive latency.
The fake-clock recovery test feeds one 20,000-byte quantum every 200 us for
100 ms. Both owners and a direct-global contender stay ready. It compares
no prior borrowing, a settled Exports grant, and an outstanding Exports grant.
It checks three results separately: Media's first usable grant within two
quanta, sustained reserved-rate recovery within two 10 ms windows (allowing
two quanta of skew per window), and no new direct-global grant after full
reservation demand begins. Parent and child settlement must conserve bytes
exactly. These are scheduler-clock measurements, not sustained wire rates.
The separate HTTP/1-3 fixture holds
Exports at a body I/O barrier while Media and direct-global finish and a
separate unpaced API continues serving. Each route uses its own origin and
single-slot upstream with no pending queue. It checks a 250 ms ceiling for
each concurrent API probe, not a production tail-latency target. HTTP/2 and
HTTP/3 share a connection across the exchanges. Run this workload with
headroom for the configured 100 MB/s parent; it does not measure sustained
reserved-rate recovery on the wire. The pacing maintainer should replay these
fixtures when changing the scheduler, settlement boundary, or transports.

For a constrained-link control, use the same four upstreams on a private
64 Mbit/s loopback link. `TestPacingSubpoolNoisyNeighborWithHeadroomHTTP123`
uses a 2,500,000 B/s parent and 65,536-byte bursts, so both proxy hops
fit below the link capacity. It compares 1,500,000/1,000,000 B/s hard caps
against those same reservations with lending and child maxima of 2,500,000
B/s. It verifies body integrity, exact accounting, progress for both ready
bulk routes, and the same per-probe API ceiling in both directions.

```sh
lab=$(mktemp -d)
CGO_ENABLED=0 go test -c -tags http3 -o "$lab/app.test" ./internal/app
unshare -Urn -- sh -ec '
  ip link set lo up
  tc qdisc add dev lo root tbf rate 64mbit burst 128kb latency 50ms
  TMPDIR=/ chroot "$1" /app.test -test.run "^TestPacingSubpool(sHTTP123|NoisyNeighborWithHeadroomHTTP123)$" -test.count=3 -test.v
  tc -s qdisc show dev lo
' sh "$lab"
rm -f "$lab/app.test"
rmdir "$lab"
```

The candidate selects GET responses from static and non-gRPC proxy routes.
Locations can also opt their POST responses into the same budget with
`download_pacing_post = true`; unconfigured POST and other methods are
unshaped and HEAD has no body. Static method restrictions and HTTP cache
method rules are unchanged. WebSocket refusal bodies can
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
paced responses retain the budget. Enabling waits for unpaced requests to
finish; long-lived streams can cause the reload to exceed its configured
timeout. An enabled rate or burst-only edit keeps admission open; enable,
disable, or an edit combined with another serving change fences selections and
may temporarily return 503 to any new serving-listener request, including
requests outside the pacing scope. A simultaneous external input change can
also make the reload mixed. Editing retained values while disabled
does not fence selections. See the [operator guide](../../docs/download-pacing.md)
for rolling first enable and shared-uplink shaping.

Pacing waits and writes have a 24-hour upper bound, but configured downstream
write and send deadlines can be shorter. HTTP/1.1 POSTs with a body also cap
each downstream write and post-handler final socket flush at 30 seconds.
They close the connection unless request completion was known before response
commitment, to bound duplex cleanup. A disconnect cancels waiting; failures
after response headers are committed abort the response. A slow paced proxy
response can hold its upstream admission slot, so use static/cache paths or
separately bounded upstream pools when interactive traffic needs capacity.
Request-rate limiting remains independent of this shared byte budget.

NGINX `limit_rate` is a per-response limit and is not equivalent to this
shared node budget. The importer does not translate it into
`[download_pacing]`; operators must select and validate a separate aggregate
policy rather than assuming an automatic migration.

### Runnable POST export

The separate local example uses a deterministic test exporter on loopback.
Its exporter pool admits at most 16 active requests with no pending queue;
excess work receives an upstream-attributed 503, not a pacing 429. Use a
separate pool for ordinary traffic so long exports cannot occupy its slots.

```sh
go run ./cmd/jul check -config examples/download-pacing/post-export.toml
python3 examples/download-pacing/post_export.py
```

In another terminal:

```sh
example_dir=$(mktemp -d)
go run ./cmd/jul version-key init -file "$example_dir/version-key"
JUL_EFFECTIVE_VERSION_KEY_FILE="$example_dir/version-key" \
  go run ./cmd/jul -config examples/download-pacing/post-export.toml
```

Then send a POST from a third terminal:

```sh
curl -fsS -X POST -d 'demo' http://127.0.0.1:18080/export -o /tmp/jul-export.bin
wc -c /tmp/jul-export.bin
```

The response is 1 MiB. The example is not an authentication or production
deployment template. A failed response does not imply the backend rolled back.
After stopping the example, remove the disposable key and directory in the
Jul terminal with `rm -f "$example_dir/version-key"; rmdir "$example_dir"`.

The script uses disposable Linux user and network namespaces and a private
chroot for Jul; it does not change host interfaces or qdiscs. It requires
unprivileged user namespaces, `unshare`, `ip`, `tc`, `chroot`, `curl`, `cmp`,
`grep`, `sed`, the core utilities, Python 3 and Go. The default build is a lean
Linux binary with `CGO_ENABLED=0`; this is the tested build profile, not a
full-featured deployment. Some systems disable user namespaces; the script
fails instead of modifying host networking.

For HTTP/2 and HTTP/3, the script additionally requires `openssl` to create a
temporary, locally trusted certificate and builds a Go workload client. The
HTTP/3 run builds Jul with the `http3` tag when `JUL_BINARY` is not set; a
supplied binary must have that tag. The client verifies the negotiated protocol,
same local connection address and connection reuse for each request. Set
`JUL_MULTIPLEX_BINARY` to a previously built client to reuse the same client
binary across comparisons.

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
4 Mbit/s TBF link with a 64 KiB burst and 300 ms latency setting. For HTTP/1,
`baseline` offers 50 proxied API requests at 200 ms intervals using ten API
workers. `flood` offers the same API workload using the same worker capacity,
alongside two separate workers downloading a 2 MiB body each.
`downloads` runs only those two downloads. Add `static` (the default), `proxy`,
`cache`, `post`, or `mixed` after the mode to select the download source;
`post` uses two POST exports, while `mixed` uses one proxy GET and one POST.
Each POST carries six request bytes and the origin gives each response a unique
identifier, which verifies that the cache-enabled route actually calls the
backend and never serves a cached POST. Use the same source for a matched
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

### Predeclared POST response qualification

Before collecting Milestone 1 results, run three repetitions for each
combination of HTTP/1, HTTP/2, and HTTP/3; `post` and `mixed` sources;
`baseline`, `downloads`, and `flood` modes; and pacing disabled or enabled.
Use the same candidate binary and multiplex client across matched runs.
The link is 4 Mbit/s (500,000 bytes/s); the enabled shared budget is 262,144
bytes/s with a 65,536-byte burst, leaving approximately 47.6% nominal
headroom. The receiver-envelope allowance is 524,288 bytes beyond the burst.
API requests are 50 offered at 200 ms intervals; downloads are two concurrent
2 MiB responses. HTTP/1 uses separate connections, and HTTP/2 and HTTP/3 use
streams on one verified reused connection.

Each enabled `flood` must complete 50 successful API requests, have at least
20 overlap downloads, and meet p95 <= 150 ms and p99 <= 250 ms. Baselines must
meet the same latency thresholds; disabled floods are measured controls and
may fail the thresholds. Every response must have the expected protocol,
status, length, and SHA-256; each POST must reach the origin and not report
a cache hit. Enabled download and flood runs must satisfy the receiver
envelope. A privately authenticated loopback scrape independently checks that
the settled server charge exactly matches body bytes in the workload, after
all grants and waiters settle; disabled runs must charge zero. The scrape
includes the three-byte HTTP/2/HTTP/3 connection warm-up and all three-byte
API responses. It measures response-writer accounting, not transport emission.

Sample Jul's resident set size and thread count roughly every 250 ms and
measure total process CPU time per run; fail above 128 MiB RSS, 128 threads, or
15 CPU seconds. These sampled process limits exclude the mock origin and
clients. The workload is an isolated fixture, not evidence for arbitrary real
networks, uploads, resource peaks between samples, reloads, or Console behavior.

### Predeclared simultaneous POST burst

Separately, run `post-burst post` once each with HTTP/1, HTTP/2 and HTTP/3,
with pacing disabled and enabled: six runs total. Use the same candidate and
client binaries for all six. This specifically tests simultaneous dispatch,
not the staggered API workload above; one repetition cannot establish a
production capacity or tail-latency claim.

Release 200 POSTs together, each with a six-byte body. The backend holds every
request until all 200 arrive, then gives each a uniquely identified 1,024-byte
response. HTTP/1 uses independent connections; HTTP/2 and HTTP/3 use four
warmed, verified reused connections with 50 streams each. The upstream active
and pending limits are disabled for this test. Require 200 simultaneous origin
calls, 200 complete responses with distinct origin identifiers and correct
SHA-256, no 429/503 or transport errors, and p95 <= 10 s and p99 <= 15 s from
release to completion. The backend barrier times out after 20 s.

Use the same 4 Mbit/s link with 64 KiB link burst. Enabled runs use 262,144
bytes/s and a 65,536-byte pacing burst. Receiver samples have a 131,072-byte
tolerance beyond that burst; this small workload is not by itself proof of a
wire or writer emission bound. The settled server charge must be exactly
204,812 bytes (200 responses plus four three-byte warm-ups), versus zero when
disabled. Require at least one pacing wait when enabled and no pacing queue,
POST-admission, or upstream-admission refusals. Record sampled waiter and
grant peaks and qdisc statistics. Apply the same 128 MiB RSS, 128 thread and
15 CPU-second Jul limits as above; these exclude the mock origin and clients.
The 200-request burst does not establish behavior at the 1,024-waiter limit.

With the previously built `JUL_BINARY` and `JUL_MULTIPLEX_BINARY`, run for
each `protocol` in `h1 h2 h3`:

```sh
sh examples/download-pacing/run.sh post-burst post "$protocol"
JUL_DOWNLOAD_PACING_RATE=262144 JUL_DOWNLOAD_PACING_BURST=65536 \
  JUL_DOWNLOAD_PACING_TOLERANCE=131072 \
  sh examples/download-pacing/run.sh post-burst post "$protocol"
```

### Predeclared capped-POST regression and low-rate contention

The focused `capped-admission` integration subtests offer 200 POSTs together
over HTTP/1, HTTP/2 and HTTP/3. Before collecting results, require the exporter
pool to admit exactly 16 requests and reject the other 184 with upstream-
attributed 503s, no pacing-admission refusals, and peak origin concurrency 16.
Hold those origin calls until all refusals arrive. Then release sixteen
65,536-byte responses into a 262,144 bytes/s budget with a 65,536-byte burst.
A concurrent three-byte GET uses a separate upstream pool but the same byte
budget and must finish within one second with its complete body. Require
1,048,579 charged bytes plus the accepted upstream-refusal bodies (currently
4,416 bytes), no residual waiters or grants, at least one pacing
wait, and at most 17 sampled waiters. Record peak reserved bytes and waiter
count at 1 ms intervals, plus the small GET's latency; these are sampled
writer-side observations on loopback, not physical-link or p95/p99 claims.
The existing deterministic-clock outstanding-grant test separately demonstrates
the 64 MiB retained-grant ceiling after repeated 250 ms refills. Retain the
64 KiB grant bound for HTTP/2 atomic writes; bound export concurrency rather
than treating the refunded one-byte credit probe as a concurrency control.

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
Real-network qualification remains separate.

An isolated two-worker fence benchmark on the same host measured 178–193
ns/op and 24 B/op with pacing disabled, versus 1.07–1.11 ns/op and zero
allocation without the fence; enabled selection measured 270–286 ns/op and
368 B/op. These are handler-fence microbenchmarks, not end-to-end throughput
measurements. Reproduce with
`go test ./internal/app -run '^$' -bench '^BenchmarkDownloadPacingFence$' -benchmem -count=3`.

### Real-server serving cost

On the same shared WSL2 Linux/arm64 host, lean static Go 1.27.4 builds of
`5ef3c4fd5f9a4f1c9db2e5d94a15ec43e1384347` (baseline) and
`966c23e2b457728bb7fae7f86f2ace6d8e518683` (candidate) served a 64 KiB static
file over loopback HTTP/1 keep-alive. Eight concurrent clients verified the
status and SHA-256 of every body. Three sequential eight-second samples per
mode were interleaved baseline, candidate disabled, and candidate enabled.
Both servers used `GOMAXPROCS=2`; CPU is process user plus system time divided
by successful requests. The enabled budget was 64 MiB/s with a 1 MiB burst.
The predeclared default-off tolerance was at most 10% lower median throughput
and 10% higher median server CPU per request than the baseline.

| Mode | Median requests/s | Median MiB/s | Median server CPU ms/request |
| --- | ---: | ---: | ---: |
| Baseline | 3,821 | 238.79 | 0.2205 |
| Candidate, pacing disabled | 3,799 | 237.46 | 0.2231 |
| Candidate, pacing enabled | 1,025 | 64.05 | 0.4789 |

The disabled median was 0.56% lower in throughput and 1.18% higher in CPU per
request, within the declared tolerance. The enabled rate reflects the
configured shared budget, not maximum unpaced capacity. All response checks
passed. The baseline and candidate binary SHA-256 values were respectively
`9f217aebd98ea024fe3ed846f7a047b7f49e74928c55ec9477d5dabab7e2ab41` and
`d02f43d8acd53d7228f4579a72fe28c8fc78d1e9670df8ac6f6f44b151af4022`.
These short, loopback measurements on a shared host do not establish production
capacity or substitute for the constrained-link matrix.

`limits` checks a request-rate sequence of `204`, `429`, and a separate
upstream-admission `503` while one slow backend request occupies its only
slot; the admitted slow request must finish with `200` and `ok`. It does not
establish a Console reason or a download-pacing signal.

The real-server Console quota workload also enables pacing, observes a waiting
download on Overview, and checks a quota `429` reason in the Application quotas
editor. It then verifies an upstream `503` and its `proxy_overloaded` reason in
the Operations live log, and the full active/empty pending pool in Apps &
Upstreams. The pool view shows live capacity, not a rejection counter. Run
it from `internal/admin/ui` with
`pnpm exec playwright test --project=quota-workload`.

The driver can also calculate a receiver-sample window excess when explicitly
given a rate, burst and tolerance. Receiver scheduling and buffering can shift
bytes between observations, so a passing receiver check **cannot prove** a
server-emission envelope; the completed feature needs an independently
verified server-side accounting boundary and tolerance.

Run the driver tests with:

```sh
python3 -m unittest discover -s examples/download-pacing -p 'workload_test.py'
```

### Multiplexed workload

The multiplexed modes use the same 4 Mbit/s link, 64 KiB link burst, two 2 MiB
downloads, 50 API requests at 200 ms intervals, hashes, at least 20 overlapping
API requests and the same 150 ms p95 / 250 ms p99 targets. Unlike the HTTP/1
driver, the multiplexed client starts one goroutine per scheduled API request,
up to 50. The enabled receiver check includes both download and API bodies and
uses the same 524,288-byte tolerance. Compare at least three enabled and
disabled runs per protocol and source. As with HTTP/1, receiver samples
cannot prove a server-emission bound.

```sh
fixture_dir=$(mktemp -d)
CGO_ENABLED=0 go build -tags http3 -o "$fixture_dir/jul-http3" ./cmd/jul
CGO_ENABLED=0 go build -o "$fixture_dir/multiplex" ./examples/download-pacing/multiplex
export JUL_BINARY="$fixture_dir/jul-http3" JUL_MULTIPLEX_BINARY="$fixture_dir/multiplex"
sha256sum "$JUL_BINARY" "$JUL_MULTIPLEX_BINARY"
sh examples/download-pacing/run.sh baseline static h2
sh examples/download-pacing/run.sh flood static h2
JUL_DOWNLOAD_PACING_RATE=262144 JUL_DOWNLOAD_PACING_BURST=65536 \
  sh examples/download-pacing/run.sh flood static h2
JUL_DOWNLOAD_PACING_RATE=262144 JUL_DOWNLOAD_PACING_BURST=65536 \
  sh examples/download-pacing/run.sh flood static h3
sha256sum "$JUL_BINARY" "$JUL_MULTIPLEX_BINARY"
rm -f "$JUL_BINARY" "$JUL_MULTIPLEX_BINARY"
unset JUL_BINARY JUL_MULTIPLEX_BINARY
rmdir "$fixture_dir"
```

Replace `static` with `proxy` or `cache`; `downloads` measures transfers without
the API workload. `range` and `limits` currently run over HTTP/1. Failures are
reported with a nonzero exit status, including expected unpaced latency misses.

### Multiplexed candidate measurements

On 2026-11-30, the same WSL2 Linux/arm64 host and 4 Mbit/s link used a lean
Go 1.27.4 `http3`-tagged Jul binary built from `fae1566be151ff83202abc771073f9dea346fa43`
(SHA-256 `7baa14a7177133dcd16f902c6578231637ddfaeb5dfacf0552b2daca2f712152`)
and a client with SHA-256
`b2f91e56b465a947fd8196e129c2427e4d85e9221169e819171a2b4246791aef`.
There were three runs per protocol, source, mode and state: 72 runs total.
Console builds, browser tests and other CI checks also ran on the shared host
during these workloads, so these are not isolated-CPU or production-capacity
claims.
Three additional API-only baselines per protocol and state all passed:
H2 p95 was 2.91-7.00 ms and p99 42.42-47.68 ms; H3 p95 was
4.24-6.90 ms and p99 43.00-47.78 ms.

| Protocol and workload | Download duration per response | API p95 | API p99 | Result |
| --- | --- | --- | --- | --- |
| H2 downloads, disabled | 6.48-8.69 s | — | — | 9/9 passed |
| H2 downloads, enabled | 15.50-16.00 s | — | — | 9/9 passed |
| H2 flood, disabled | 6.48-8.70 s | 2,871-8,073 ms | 2,939-8,473 ms | 9/9 missed latency targets |
| H2 flood, enabled | 15.33-15.95 s | 3.28-9.01 ms | 42.25-48.35 ms | 9/9 passed |
| H3 downloads, disabled | 8.37-8.73 s | — | — | 9/9 passed |
| H3 downloads, enabled | 15.54-15.94 s | — | — | 9/9 passed |
| H3 flood, disabled | 8.41-8.74 s | 388.71-452.55 ms | 437.51-855.95 ms | 9/9 missed latency targets |
| H3 flood, enabled | 15.38-15.93 s | 3.16-14.77 ms | 41.77-49.76 ms | 9/9 passed |

All runs verified the negotiated protocol, connection reuse, download hashes
and, for cached downloads, cache hits. Each flood had 50 successful API
responses and at least 20 overlapped a download. The largest enabled receiver
sample excess was 106,714 bytes, including the 65,536-byte burst; all 36
enabled runs met the predeclared tolerance. This is a receiver observation,
not proof of a server-emission or wire-rate envelope.

The [raw results](../../docs/reviews/evidence/2026-11-30-626/multiplex-runs.tar.gz)
contain each JSON response and receiver sample, exit status, and qdisc log for
all 84 runs. The archive SHA-256 is
`01791fbc74258154a832fbe68ea545625c3c9ea84fcdb1a7f8f2581387928fd5`.
