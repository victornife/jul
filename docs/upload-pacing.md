# Upload pacing

Upload pacing limits the aggregate rate at which Jul reads request bodies from
clients on explicitly opted-in proxy routes. It uses one process-wide token
bucket, `[upload_pacing]`, which is independent of the
[download pacing](download-pacing.md) budget. A route never borrows from the
other direction. Each direction can also define named hard-capped subpools and
independently opt in to lending unused reserved capacity.

Upload pacing is a byte-rate budget, not a request-rate limit and not link
shaping. Use [rate limiting](ratelimit.md), [early admission](traffic-protection.md)
and upstream admission limits to bound request counts and concurrency.

## Configuration

```toml
[upload_pacing]
enabled = true
rate_bytes_per_second = 10485760   # 10 MiB/s for all paced uploads together
burst_bytes = 1048576              # 64 KiB .. 16 MiB
admission_timeout = "250ms"        # default 250ms, at most 5s
read_stall_timeout = "60s"         # default 60s, at most 1h
max_upload_duration = "1h"         # default 1h, at most 168h

[[servers.locations]]
match = { type = "prefix", path = "/upload/" }
proxy_pass = "http://storage"
upload_pacing_methods = ["PUT", "POST"]
upload_max_duration = "6h"         # optional route override, see below
```

| Field | Meaning |
| --- | --- |
| `enabled` | Enables the budget. Requires a positive rate and a burst of at least 65536 bytes. |
| `rate_bytes_per_second` | Sustained aggregate request-body rate, `0..1073741824`. |
| `burst_bytes` | Bucket capacity, `0` while disabled or `65536..16777216`. |
| `admission_timeout` | Bounded wait for the first grant before any body byte is read, `100 Continue` is sent or the upstream request is dispatched. |
| `read_stall_timeout` | Bounds each wait for client bytes while a grant is held. Budget waits are excluded. |
| `max_upload_duration` | Absolute bound from admission until the upstream has the whole body, covering budget waits, client reads and stalled forwarding. |
| `upload_pacing_methods` | Route opt-in: any of uppercase `POST`, `PUT`, `PATCH`, without duplicates. Omitted or `[]` leaves the route unpaced. |
| `upload_admission_timeout` | Optional route override of `admission_timeout`, at most 5s. |
| `upload_read_stall_timeout` | Optional route override of `read_stall_timeout`, at most 1h. |
| `upload_max_duration` | Optional route override of `max_upload_duration`, at most 168h. |

Every opted-in route shares the one budget (rate and burst). The three route
timer overrides replace the `[upload_pacing]` value for that route only, in
either direction, within the same bounds; omitted or `"0s"` inherits. They
require `upload_pacing_methods` on the same route. For example, a general API
can keep the default `1h` while a backup route allows `6h`, and an interactive
form can fail fast with a `250ms` admission wait while a background sync
endpoint waits `2s` to ride out brief spikes. Per-route rates and borrowing
are not configured by these timer overrides; named child pools are described
below.

## Named pools and lending

Named pools are Beta and shipped in [v2.5.0](release.md#v250-release-verification).
On v2.4.0, use the flat upload budget above. That release's validator
does not accept the named-pool fields.

### Upload pool setup and evidence

Set a maximum rate and burst under `[upload_pacing.subpools.NAME]`. Bind a
proxy route with `upload_pacing_subpool` and opt in with `upload_pacing_methods`.
Unbound opted-in traffic uses Global with no reservation. Upload lending is
independent of download lending. Turning it off preserves hard caps, saved
reservations and outstanding grants.
Use the exact request ID to diagnose a parent or child refusal. For aggregate
evidence, run `jul diagnose --question pacing_pool --pool media --pacing-direction upload`
or follow the pool link in Traffic Controls. [Pool samples](download-pacing.md#named-hard-capped-pools-and-lending)
report effective lending and shared scheduler rate changes, not request causes.

### Upload pool policy details

Bind an opted-in route with `upload_pacing_subpool` to add a child cap under
the upload parent. Eligible unbound traffic uses the parent directly.
`lend_unused_capacity` defaults to `false` independently of download pacing.
Its reservation, reclaim and reload accounting follow the
[same rules as download pools](download-pacing.md#named-hard-capped-pools-and-lending).
Turning lending off preserves saved reservations and grants already issued.
An approved, verifiably bodyless CORS preflight may complete locally without
consuming payload bytes. HTTP/2 and HTTP/3 use the same framing rules as
[named download pacing](download-pacing.md#named-hard-capped-pools-and-lending).
Use **Upload pacing → Observed for named pools** and the
[named-pool metrics](observability.md#named-pacing-pool-metrics) for aggregate upload body accounting,
not request attribution or wire rate.

## Eligibility

A request is paced only when all of the following hold:

- its route lists the request method in `upload_pacing_methods`;
- the route is a non-gRPC HTTP `proxy_pass` route without plugins (validated
  before publication; `fastcgi_pass`, static, `return`, gRPC and plugin routes
  are rejected);
- the request carries a body (`Content-Length` greater than zero, or a chunked
  or HTTP/2 or HTTP/3 body with unknown length).

On an opted-in route, these requests are refused with `400` and pacing reason
`upload_unsupported_request` instead of silently bypassing the budget:
WebSocket and other `Upgrade` requests, `CONNECT` and extended CONNECT, and
`application/grpc*` bodies. This is the flat contract: requests with unlisted
methods or no body are served unchanged. With an enabled named binding, only
opted-in `POST`, `PUT` or `PATCH` can dispatch; other methods receive a
bodyless `405` with `Allow`. Unsupported protocol modes receive
`503`. On a route bound for both directions, both method policies must allow
the request. When pacing is disabled, its bindings do not constrain methods.

## Request flow and ordering

Upload pacing runs after listener and route mTLS, authentication, early
admission and request quotas, so those refusals keep their existing statuses and
never consume upload budget. On WAF routes, the paced body wraps the
inspection reader: the WAF reads (and is charged for) bytes before the proxy
forwards them, and replayed inspection bytes are not charged again. Each byte
read from the client is charged exactly once.

Admission acquires the first grant within `admission_timeout`:

- On WAF routes, header-only rules run first, so their refusals keep their
  status even when the budget is empty. Admission happens immediately before
  the WAF reads the body.
- On other proxy routes, admission happens after upstream admission and route
  selection and before the upstream request is dispatched.

On HTTP/1.1, paced requests run in full-duplex mode: an origin that answers
before the body ends (for example `422` or `413`) reaches the client at once.
The unread remainder is not drained at the paced rate; the connection is
closed after the response instead.

Admission completes before any body byte is read, so Go does not send an
automatic `100 Continue` to a refused client.

| Outcome | Status | Pacing reason |
| --- | --- | --- |
| No grant within `admission_timeout` | `429` with `Retry-After` | `upload_admission_timeout` |
| Wait queue full | `429` with `Retry-After` | `upload_admission_queue_full` |
| Budget unavailable | `503` | `upload_admission_unavailable` / `upload_unavailable` |
| Upload in the scope of a pacing publication (fenced, or not yet reading when its route became paced) | `503` | `upload_transition` |
| No per-request deadline owner (for example a non-standard listener) | `503` | `upload_unsupported_deadline` |
| Unsupported request on an opted-in route | `400` | `upload_unsupported_request` |
| Client sends no bytes for `read_stall_timeout` while a grant is held | `408` | `upload_read_stall_timeout` |
| Body not finished within `max_upload_duration` | `408` | `upload_max_duration` |
| Listener `read_timeout` reached during the upload | `408` | `upload_read_timeout` |
| Client cancels while waiting for admission | none | `upload_canceled` |

Refusals of an unread HTTP/1.1 body use the same bounded cleanup as download
pacing refusals and may close the connection instead of draining it.

`Retry-After` is the time the configured rate needs to refill one 64 KiB grant,
rounded up to whole seconds. A timeout after admission cancels the upstream
request; the access log records `408` with the pacing reason and upstream
reason `client_request_body`. If the upstream already committed a response, its
status is preserved and the stream ends early. An interrupted upload does not
prove that the backend discarded the partial request; make upload endpoints
idempotent or resumable.

## Accounting

Grants are at most 64 KiB and never exceed the remaining declared
`Content-Length`. A grant settles when it is fully read, at EOF or error, when
the body is closed, or when the request ends. Only bytes actually read are
charged, so short bodies and aborted uploads return unused credit. The
`client_max_body_size` limit reads at most one byte past the limit to detect
overflow; that byte may be charged before the `413`.

The budget measures bytes Jul reads from the client after TLS and HTTP/2 or
HTTP/3 framing are removed. It does not include headers, framing,
retransmissions or other listeners. Kernel and transport receive buffers
(TCP windows, HTTP/2 and QUIC flow-control windows) can hold data that has
not been paced yet, so instantaneous link use can exceed the configured rate
by those buffers. Size the budget below the measured downlink, for example 80
to 85 percent of the raw link (`bits ÷ 8` for bytes), and validate under load.

At most 1024 grants can be outstanding and 1024 requests can wait for an
initial grant; further admissions fail with `429 upload_admission_queue_full`.
[Publishing named pools](download-pacing.md#download-pool-policy-and-rollout) can fail if existing
grants or waiters occupy protected lanes. Let them clear and retry.
Each named child has 64 waiter lanes shared by admitted transfers and
waiters without a transfer slot.
Parent admission uses the same [scheduler and overflow limits as downloads](download-pacing.md#waiting-and-reloads).
Each admitted upload also reserves a transfer slot (normally one of 1024), which
lets its later grants wait for credit even when the admission queue is full. An
admitted upload is therefore never refused mid-transfer by queue pressure; it
waits until credit arrives, it is canceled or a deadline below ends it. The
slot is returned as soon as the client body ends or the upstream has the whole
body, so an origin that is still preparing its response does not hold it.

## Sizing

Start at 80 to 85 percent of the measured downlink in bytes per second
(`bits ÷ 8`). At rate `R`, a body of `S` bytes needs at least `S ÷ R` seconds
when it has the whole budget and proportionally longer when `N` uploads share
it, so choose `max_upload_duration` of at least `S × N ÷ R` for the largest
expected body `S` at the expected concurrency `N`. Managed preview shows the
time for 1 GiB and the largest single upload that fits within
`max_upload_duration`.

`client_max_body_size` does not extend the duration limit. The largest body a
route can actually accept is the smaller of `client_max_body_size` and
`rate × max_upload_duration` (divided by `N` when shared). For example, with
`rate_bytes_per_second = 1048576` (1 MiB/s) and `client_max_body_size = "10g"`,
the default `1h` ends a lone 10 GB upload with `408 upload_max_duration` after
about 3.8 GB (3.5 GiB). A 10 GB body at 1 MiB/s needs about 2.7 hours with the
whole budget, so raise `max_upload_duration`, or set `upload_max_duration` on
that route only, to at least `3h`, as
[`examples/upload-pacing/large-upload.toml`](../examples/upload-pacing/large-upload.toml)
does. Keep the listener `read_timeout` above it too.

## Deadlines

The middleware uses per-request timers and the request deadline owner, never a
connection-wide deadline, so sibling HTTP/2 and HTTP/3 streams continue.

- `read_stall_timeout` counts only time spent waiting for client bytes with a
  grant held. Waiting for budget never counts as a stall.
- `max_upload_duration` covers everything from admission until the upstream
  has the whole body, so client EOF does not end it while the final bytes are
  still being forwarded. Choose it for the largest expected body at the
  expected concurrency: a 2 GiB upload at 1 MiB/s needs about 35 minutes with
  the whole budget, and longer when shared.
- When set, the listener `read_timeout` also bounds paced uploads on every
  protocol, including admission and budget waits (reason
  `upload_read_timeout`). It runs from the request's arrival, so time spent
  before pacing begins counts against it. On HTTP/1.1 it uses the transport's
  own deadline, which starts before the request headers are read, so slow
  headers also count. An upload whose deadline has already passed is refused
  with `408` before admission, a body read or upstream dispatch. The absolute
  timer ends at whichever deadline comes first. The value is the listener's
  effective `read_timeout`: the first server block on the listen address
  wins, and every virtual host and protocol on that address (HTTP/1.1, HTTP/2,
  and HTTP/3) uses the same value the TCP transport applies.
  It defaults to no limit. Set it above `max_upload_duration` on listeners
  serving large paced uploads.
- On HTTP/1.1 an origin may answer before the upload ends. Jul then ends the
  unread body instead of draining it at the client's pace, so the response
  completes promptly and the connection closes afterwards.
- `proxy_send_timeout` bounds the gap between successive writes to the
  upstream. Budget waits can lengthen that gap; keep it larger than the time a
  64 KiB grant needs at the expected per-upload share of the rate.

## Lifecycle

`[upload_pacing]`, `upload_pacing_methods` and the route timer overrides are
hot-reloadable.

- Rate- or burst-only edits to an enabled budget keep admission open and update
  the existing budget without replenishing credit. A reload that does not
  change the serving configuration does not fence uploads.
- Edits that only change route timer overrides (`upload_admission_timeout`,
  `upload_read_stall_timeout`, `upload_max_duration`), with `[upload_pacing]`
  and opt-ins unchanged, neither fence nor drain. Timers are bound when a
  request is selected and pinned to a handler generation: requests selected
  after publication use the new values, and requests already pinned keep the
  previous ones for their whole life, including requests still in
  authentication or waiting for upload admission. Edits to the global `admission_timeout`,
  `read_stall_timeout` or `max_upload_duration` are upload policy changes and
  use the route-scoped fence below.
- Upload-only edits leave download admission open only if download scope
  and loaded serving inputs stay unchanged. A named upload binding can
  restrict the route's methods and trigger the flat download listener fence.
- Every other publication that touches the upload policy or the serving
  configuration (enable, disable, global timer or opt-in edits, and changes
  mixed with other serving edits) is route-scoped. The scope is the route and method
  each request selects, evaluated with both the current and the candidate
  route table:
  1. **Fence.** New uploads that either configuration paces receive `503
     upload_transition` after the serving route's WAF header checks and
     before any body byte is read or `100 Continue` is sent, also where the
     serving route is not opted in yet. Other requests are unaffected.
  2. **Drain.** Wait for newly eligible unpaced bodies and affected bodies
     changing named pacing scope, up to `reload_timeout`. Re-enabling flat
     pacing does not wait for bodies already on Global. Unrelated active
     uploads and response streaming do not delay publication.
  3. **Refuse.** Affected uploads still waiting for upstream admission or
     initial pacing credit are refused with `503 upload_transition` at the
     pre-body checkpoint during disable or when the candidate would drain
     their active bodies. This includes requests pinned to the old generation.
- In-flight paced uploads keep the budget and timeouts they were admitted with
  until they finish, so disable and scope removals never wait for them. A
  selected request that has not retained its old pool cannot attach to a
  different pool recreated with the same name.
- If the drain does not finish within `reload_timeout`, the reload is rolled
  back: the fence is lifted and the previous budget and handlers keep
  serving.

Managed preview reports the same transitions as warnings, lists the changed
binding's route and eligible methods, and shows sizing for
the largest upload that fits in `max_upload_duration` at the configured rate.
A route-override-only edit is explained (`upload_pacing.override_change`)
instead of warned. With unchanged download scope, an upload-only edit
explains that downloads stay open (`download_pacing.upload_only`) if loaded inputs are
unchanged at publication; otherwise the download fence applies.
If an upload-only edit changes download eligibility (for example, adding a
named upload binding to a route that previously accepted paced GETs), only
the affected download selections are fenced when the loaded inputs are unchanged.
A download-only pool edit, including a rebind bundled with a change to
lending, likewise leaves unchanged uploads open
when those inputs are unchanged.

## Qualification

`TestUploadPacingLargeStreamQualification` in `internal/app` streams a 2 GiB
unsized upload on HTTP/1.1, HTTP/2 and HTTP/3 while paced downloads and an API
route keep serving, and repeats it behind a constrained client link and a
slow origin. It checks SHA-256 integrity, exact charged bytes, the rate
ceiling, bounded heap growth and sibling latency. It is opt-in:

```sh
JUL_UPLOAD_QUALIFICATION_BYTES=2147483648 \
JUL_UPLOAD_QUALIFICATION_OUT=$PWD/large-upload-qualification.json \
go test -tags http3 -count=1 -timeout 20m \
  -run TestUploadPacingLargeStreamQualification ./internal/app
```

Recorded results are in
[`docs/reviews/evidence/2026-12-02-768-upload-pacing`](reviews/evidence/2026-12-02-768-upload-pacing/README.md).

## Operator surfaces

- Admin API: `upload_pacing_set` patches `enabled`, `rate_bytes_per_second`,
  `burst_bytes` and the three timeouts (Go duration strings; `""` restores the
  default). `location_set_upload_pacing_methods` replaces a route's method set
  (`[]` disables it) using the projected route selector or `route_id`. Both can
  be previewed in one batch.
- Console: **Traffic Controls → Upload pacing** edits the policy and a route's
  methods, offers a link-headroom calculator, and shows sampled runtime state.
  The Overview reports an **Upload pacing** feature row.
- Metrics: `jul_upload_pacing_waiters` and the other upload pacing gauges and counters, including bounded
  `selections_total{outcome}`, `refusals_total{reason}` and
  `failures_total{reason}` (see [observability](observability.md)). Every
  `503 upload_transition` refusal, at the fence or from a revoked lease,
  counts once as `refusals_total{reason="transition"}`.
- Access logs: `pacing_reason` carries the `upload_*` reasons above.

## Compatibility and NGINX

NGINX has no request-body rate limit equivalent to `limit_rate` for uploads;
deployments usually rely on `client_body_timeout` (comparable to
`read_stall_timeout`) and external shaping. Jul does not change
`client_max_body_size` or request buffering behavior. FastCGI back ends such as
Nextcloud on PHP-FPM are not supported by upload pacing; proxy to an HTTP
front end instead.

The runnable [large-upload example](../examples/upload-pacing/README.md)
shows a 3-hour `max_upload_duration` sizing.
