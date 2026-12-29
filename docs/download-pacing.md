# Download pacing

## Configuration and sizing

Download pacing is an opt-in, process-wide response-body budget. It is
independent of request quotas and upstream admission. Set it below the
available uplink capacity, leaving headroom for traffic outside the budget:

```toml
[download_pacing]
enabled = true
rate_bytes_per_second = 262144
burst_bytes = 65536
```

The sustained rate must be between 1 and 1,073,741,824 bytes/s and the burst
between 65,536 and 16,777,216 bytes. Pacing is disabled by default; disabled
settings may be retained. Every Jul process has its own budget, not a
fleet-wide allocation. Account for the sum of rates and bursts across all
replicas sharing an uplink, including capacity needed by replicas still
serving traffic during maintenance.

## Named hard-capped pools and lending

Named pools are Beta and shipped in [v2.5.0](release.md#v250-release-verification).
On v2.4.0, use the flat download budget above. That release's validator
does not accept the named-pool fields.

### Download pool setup and evidence

Set a child's caps (`rate_bytes_per_second`, `burst_bytes`) under
`[download_pacing.subpools.NAME]`. Bind routes with `download_pacing_subpool`.
Eligible unbound routes use the parent directly.
With `lend_unused_capacity = true`, `reserved_rate_bytes_per_second` sets the
child's share under contention. Direct-global traffic has no reservation and
can lose borrowed capacity when reserved owners become ready. A readiness event
means reserved demand became schedulable while another source held a parent
permit; it does not prove reclaim or identify a request cause. For a parent
refusal, check shared credit, waiters and grants. For a child refusal, check
the route's pool binding, caps, waiters and grants. Turning lending off leaves
reservations dormant and hard caps active; issued grants stay accounted until
settled. Pool samples are aggregate evidence, not request attribution.

### Download pool policy and rollout

An optional named pool adds a child rate and burst cap while retaining the
same process-wide parent cap. Bind an eligible location with
`download_pacing_subpool`; eligible traffic without a binding uses the parent
directly. Child maximum rates and bursts may oversubscribe the parent, but
neither a child nor direct-global traffic can exceed the parent accounting
envelope. See the runnable
[Media and Exports example](../examples/download-pacing/named-pools.toml).
Named bindings do not support terminal redirect rewrites. Preview and `jul
check` warn separately when the summed child maximum rates or summed child
bursts exceed the corresponding parent value. Preview also shows
changes to allowed route methods separately from paced methods, including
methods that can begin returning `405`.

Named download bindings allow GET, HEAD on routes that also allow GET, and
opted-in POST, subject to route matching. Otherwise they return bodyless `405` with `Allow`, except
approved, bodyless CORS preflight. If no route matches HEAD but a POST
to the same target would select a named download route whose only eligible
application method is POST, Jul returns `405` with `Allow: POST` after
the route's applicable pre-body checks, without dispatching its action.
A normal HEAD match takes precedence. Route Test and Diagnose identify
when a named method policy prevents application dispatch, even if the
request matches the route. They do not predict earlier policy decisions.
Over HTTP/2, end the stream with HEADERS
or declare a valid `Content-Length: 0`. Jul presents these preflights to
inspection with an empty body while retaining header checks. It cannot safely probe an open,
unknown-length HTTP/2 stream: Go hides `Expect: 100-continue` from handlers
but may send `100` on a zero-length read. HTTP/3 checks for end of stream
within 50 ms without consuming payload bytes. WebSocket Extended CONNECT is refused as
`CONNECT`, even though Jul uses GET matching to locate the route. Unsupported
modes of allowed methods receive `503`, including a HEAD request with a
framed request body. HTTP/3 HEAD verifies end of stream without consuming
request payload. A bodyless HEAD does not hold up a
pool-name-only rebind.

Each direction has its own `lend_unused_capacity` switch, defaulting to
`false`. With it off, saved reservations are dormant and ready pools compete
under the hard-cap scheduler. With it on, a pool can set
`reserved_rate_bytes_per_second`; each reservation must fit its pool maximum,
and their sum must fit the parent rate. Reservations are scheduler
entitlements for eligible work ready to progress, not physical link
guarantees. Idle reserved capacity is available to other eligible pools and
direct-global traffic as best effort. Zero-reservation pools and direct-global
traffic receive no minimum share. If all reservations are active and sum to
the parent rate, there is no unreserved headroom under simultaneous demand;
reserve less than the parent rate when direct-global traffic needs headroom.
Readiness requires queued parent demand and room for a physical grant.
Settled bytes buy a short handoff credit (settled bytes divided by the
reserved rate, capped at 20 ms of saved time). It is spent between queued
acquisitions, not while the owner is waiting for its next grant. This can
pause new best-effort grants; a stalled body or refunded grant cannot renew it.
When full reservation demand pauses best-effort traffic, a waiting atomic
grant keeps any bytes reserved for it during an earlier idle window. It
cannot receive another batch until spare capacity returns. Cancelling it
refunds the held bytes, subject to the parent burst.

Turning lending off makes reservations dormant without revoking grants already
issued. The pool and parent remain charged for an in-flight grant until it is
settled, and the transfer continues under its existing grant. Rate and
reservation changes retain the child bucket identity; route eligibility or
binding changes use scoped publication. A removed name cannot be re-added
while an older transfer still holds that pool. A request pinned to an earlier
generation cannot attach to a different pool recreated with the same name.

With lending on, parent admission protects the first transfer for each reserved pool.
When named pools are configured, the first transfer per source can temporarily
exceed the ordinary limit by at most 65 transfers per direction: one each
for up to 32 live pools, 32 retiring pools, and direct-global traffic.
Existing transfers are not evicted, and all sources share the parent byte
budget. With lending off, saved reservations do not hold
ordinary slots; first-source admission still prevents one class monopolizing
the transfer limit.

Existing grants aren't revoked. Retained flat transfers compete as Global
for new grants. Apply needs one free parent grant slot per protected source
without a grant across both policies: every named pool and Global, whether
lending is on or off. Both modes also need free waiter lanes for these sources.
Admission headroom is not a reservation of byte credit.
With no room, Apply leaves policy unchanged; retry when grants or waiters clear.

GET transfer saturation is checked after route authorization, request
inspection and, for proxy misses and synchronous cache fills or revalidation,
upstream admission. A request queued for an upstream does not hold a download
transfer slot, and a rebind can revoke it before dispatch instead of draining
it. Static and cached responses check admission before delivery. Diagnose
distinguishes a static or cached delivery refusal from a pre-dispatch refusal.
Scoped publication refusals and retired named
selections preserve route authorization. A refusal records its serving route
even when header or query predicates selected it and it has no configured
`route_id`.
Named-route compatibility refusals identify the binding without assigning a
parent or child budget tier.
Ask Jul can review the parent or child refusal category from a current exact
traffic finding; the pool sample, request identity and timestamps stay local.

In **Traffic Controls → Download pacing → Observed for named pools**, child
grants include work waiting for the parent. Settled throughput uses the last
30 complete seconds; it is unavailable until a full window exists. A readiness event records a
transition to schedulable reserved demand while another source held a parent
permit. The count and UTC timestamp are aggregate scheduler evidence: they
do not establish that any bytes were reclaimed, a wire rate, or why a
particular request was slow or refused. Use request Diagnose separately for
an attributable parent or child refusal.

Open **Diagnose download pool NAME** from the pool's activity, or run:

```sh
jul diagnose --question pacing_pool --pool media --pacing-direction download --json
```

`POST /api/v1/diagnose` accepts
`{"question":"pacing_pool","pool":"media","pacing_direction":"download"}`.
With `status:read` and `observability:read`, it samples lending and the latest
drop in shared scheduler rate when the owner became ready alongside another
source. Evidence expires after 30 seconds or at the next serving generation.
This does not measure reclaimed bytes or recovery time, read request history,
or hand off to Ask Jul.

The [named-pool metrics](observability.md#named-pacing-pool-metrics) expose current waiters, grants,
child queue rejections, charged bytes, and reserved-demand readiness. Use a named
window such as `rate(jul_download_pacing_subpool_charged_bytes_total[30s])`
to estimate settled body-byte throughput, not network emission. Only live
configured pools are exported, using the `pool` label. After a rename the
old label disappears from Jul's next scrape; historical Prometheus series
remain until retention expires. Prefer stable names.

Roll out in one direction on a few routes. In managed mode, start with
**Use idle reserved capacity** off, preview and apply the named bindings,
then preview the scheduling change before enabling it. In file-owned mode,
make the same change in TOML and validate with `jul -check` before reloading.
Preview lists named and direct-global route methods separately from unpaced
routes and from any reload-fence warning.
Check the sampled serving policy and the two tiers' counters; compare bulk
throughput and interactive latency against workload-specific limits chosen
before rollout. If a limit is missed, switch lending off via Preview and
Apply, or set `lend_unused_capacity = false` and reload. This keeps hard
caps active and reservations saved for later re-enablement.
In the Console, a hard-cap edit below a saved reservation reveals the
conflicting reservation so you can explicitly lower or clear it without
turning lending on.

## Capacity calculations

As an initial estimate, try 80–85% of measured raw ISP/NIC capacity, then
validate against the actual bottleneck and latency under load. Convert bits/s
to bytes/s by dividing by eight: 100 Mbit/s is 12,500,000 bytes/s, so an
80–85% starting range is 10,000,000–10,625,000 bytes/s. Size directions
separately. This policy controls responses only; request bodies use the independent
[upload pacing](upload-pacing.md) budget.

## External link shaping

If a hard aggregate link cap is required, pair these per-process budgets with
operator-managed shaping at the actual shared egress bottleneck, such as a
host or router. Reserve headroom there for framing, retransmissions, queued
bytes and traffic outside Jul's budget. Jul does not configure host or router
QoS, adapt the rate, or guarantee a physical wire-rate ceiling.

## Accounting and supported traffic

The budget counts content-encoded body bytes **accepted by the downstream
response writer**, not bytes emitted on the network. HTTP/TLS/QUIC framing,
retransmissions, writer and kernel queues, and unrelated traffic are outside
the budget. It therefore cannot guarantee a wire-rate ceiling. The
`jul_download_pacing_charged_bytes_total` counter records settled charges;
if a writer panics during a grant, its entire grant is conservatively charged.

Eligible responses are GETs on static and non-gRPC proxy routes, including
cache hits and ranges, over supported HTTP/1, HTTP/2 and HTTP/3 paths. To add
POST responses from a selected route to the **same** budget, set
`download_pacing_post = true` on that location. The flag defaults to false;
route method predicates still decide whether the location matches. Static
handlers keep their normal method restrictions, including 405 for POST, and
POST opt-in does not make POST responses cacheable. HEAD has no body; PUT,
PATCH and other methods are unshaped on routes without a named binding.
Unbound WebSocket frames remain unpaced. Middleware plugin response bytes are
also paced.

With named pools, GET policy refusals precede transfer admission. Jul limits
their grant wait to 100 ms, then preserves the refusal without pacing.

An opted-in proxy POST probes credit for up to 100 ms before dispatch.
A full queue or timeout returns a bodyless `429` with `Retry-After: 1`;
unavailable credit infrastructure returns `503`. The probe refunds its
grant immediately and reserves neither a response byte nor a concurrency
slot beyond the probe. An admitted POST keeps its selected budget through
publication, even if pacing is disabled before the origin replies.
Bound origin work independently with `max_active_requests`,
`max_pending_requests` and `pending_timeout`; a zero active limit is unlimited.
After response commitment, a pacing failure ends the stream without changing
its status. Jul does not retry the POST, and a failed response does not prove
the mutation failed. Check `pacing_reason` and `jul_download_pacing_failures_total`
for cancellation, budget or write timeout, and pre/post-commit failures.

For an ordinary selected proxy route, the existing early admission, route
certificate, authentication, rate/quota, WAF and declared-length body-limit
checks precede upstream admission and the POST credit probe. Streaming
body-limit failures can instead occur while the body is read. These checks
retain their own status and attribution. With named pools, a local POST
refusal before the credit probe is sent without requiring a transfer slot.
An unscoped publication fence rejects
before route selection, rechecking the listener certificate policy. Scoped
fences defer the refusal through the selected route's header checks without
dispatching or reading the body. Unsupported framing, deadlines or runtime
plugin conflicts can also be rejected before route middleware. These
exceptional 503 paths do not dispatch the request; they can take precedence
over a route's usual 4xx refusal. Fence and listener-certificate refusal
bodies are outside the selected response budget.

## Protocol-specific deadlines

A named-policy POST releases the download probe's transfer slot before waiting
for upload credit and acquires a response slot when body pacing begins. Passing
the probe does not guarantee a later response slot.

To avoid bypassing the budget, eligible requests with unsupported framing or
without a supported per-stream write deadline are rejected. In particular,
HTTP/1 GETs with a body, visible `Expect` headers on GET, unrecognized
upgrades and gRPC content types are rejected with 503. A supported HTTP/1.1
POST body may be fixed-length or chunked and may use `Expect: 100-continue`.
Jul enables full duplex. If clean request completion is known before response
commitment, ordinary HTTP/1.1 framing can retain keep-alive. Otherwise Jul
closes that connection after the response instead of draining an unbounded
unread body; the next request needs a new TCP and, where applicable, TLS
handshake. HTTP/2 or HTTP/3 can reuse a connection with
independent streams. A blocked downstream write on this path is capped at
30 seconds, or a shorter configured deadline, including the server's final
socket flush of buffered bytes, chunk framing and trailers after handler
return. The finalization deadline remains installed until the HTTP server
finishes the response; it does not extend an existing absolute deadline.
The access record for this path waits for finalization: a socket flush timeout
keeps the committed response status (for example, `200`) and records
`pacing_reason=download_write_timeout`, with a committed-phase pacing failure
metric. Normal request-context cancellation after handler return is not
misreported as the cause of a final socket timeout.
This breaks a
bidirectional write deadlock. Existing request-read and upstream deadlines
continue to apply; this is not an absolute upload deadline. HTTP/2 and HTTP/3
operate per stream so an unrelated stream need not wait for the POST body.
Supported HTTP/2 body producers
must respect the 65,536-byte atomic write bound.

## Waiting and reloads

Serving pins the handler generation and selected budget together. Disabling
can publish without draining unrelated work: an already selected request keeps
its old generation and budget, while new disabled-generation requests select no
budget. Editing a dormant POST opt-in while pacing remains disabled neither
fences admission nor produces a preview warning about pacing transition `503`s.

A first binding or rebind fences the affected route and eligible methods while
already-started responses drain under their old budget. Unrelated routes keep
serving. If the drain exceeds `reload_timeout`, Jul keeps the old binding and
lifts the fence. Preview lists the affected route and its before/after methods.

Ordinary grants are at most 65,536 bytes. The parent caps outstanding grants and
scheduler lanes at 1,024 each. Retained flat waiters share those lanes.
Tiered transfers and slotless acquisitions share 1,024 ordinary places;
up to 65 extra first-source slots can each park one acquisition outside
the scheduler without holding credit.
Each named child has 64 waiter lanes, shared by admitted transfers and
waiters without a transfer slot.
Tiny, short and large requests use bounded-overtaking queues. Progress depends
on the clock advancing and outstanding writers completing; a slow downstream
writer can hold a grant and a paced proxy response can hold an upstream
admission slot.

An overlong HTTP/2 write with buffered headers may need one native write
to preserve Go's Content-Length handling. One waiter per budget tier
prefunds the write, up to 1 GiB. It can release that accumulated credit
in one write even when it exceeds one burst. When HTTP/2 fails with an
unknown partial count, Jul retains the grant. Content-Length rejections
refund unused credit.

Ordinary grants and queued minimums can retain up to 64 MiB each, or
about 54 seconds of link capacity each at 10 Mbit/s. Credit accumulates
at the configured rate and occupies waiter or grant slots until settled.
The 30-second cap limits each blocked HTTP/1.1 POST write.

At 262,144 bytes/s, one 65,536-byte grant represents 250 ms of refill; at
1 byte/s it represents over 18 hours. The configured minimum burst is also
65,536 bytes to support one ordinary HTTP/2 grant. Very low rates can
therefore have a large burst relative to the link and very long waits. Choose
the smallest supported burst when appropriate, bound concurrent work and use
link shaping when a tighter physical burst limit is required. Transport
buffering adds a separate, unbounded emission delay. Pacing waits and writes
have a 24-hour upper bound, subject to shorter configured downstream write and
send deadlines and the HTTP/1.1 POST write cap described above.

Measured contention (`TestDownloadPacingLowRateContentionMeasurement`): at
262,144 bytes/s with a 65,536-byte burst, 16 concurrent 64 KiB incompressible
POST exports plus 40 sequential 1 KiB GETs completed in 3.92-3.93 s over both
HTTP/1.1 and HTTP/2, against a 3.91 s rate floor. Across three runs per
protocol, charged bytes equalled received bytes exactly (1,089,536) with zero
outstanding grants afterwards. Nearest-rank 1 KiB latency was p50 3-5 ms, p95
6-10 ms and maximum 7-14 ms; the test gates on p95 and reports the maximum
separately; one run alongside a broader concurrent suite observed a 1.19 s
HTTP/1.1 maximum.
HTTP/1.1 peaked at about 3.8 KB reserved, one outstanding grant and 16 waiters,
because large waiters refill in ~10 ms batches. HTTP/2 peaked at about
430-490 KB reserved: queued 64 KiB atomic minimums accumulate partial credit,
which delays but never accelerates
acceptance. The default 64 KiB maximum grant is kept: the measured reservations
stay well inside the documented bound, throughput stays at the configured rate,
and smaller response latency is protected by the tiny and short grant
classes. Reducing it would break HTTP/2 atomic writes without changing the
aggregate rate. Bound concurrent exports with upstream admission limits and use
link shaping for tighter physical bursts. A disconnect cancels
waiting; failure after headers have been committed aborts the response.

An enabled rate and/or burst-only edit keeps admission open and reuses the
existing budget. At commit, elapsed credit accrues at the previous rate and is
clamped to the new burst; raising the burst or rolling back does not replenish
credit. Existing grants remain valid. Requests can still fail for independent
reasons, such as a full pacing queue or a deadline.

Disabling affects new selections; already-paced responses keep their budget.
Disabling does not wait for unrelated unpaced responses. Changes while both
the current and candidate policy are disabled, including dormant POST opt-ins,
do not install a pacing publication fence.
Enabling waits for unpaced requests to finish; a long-lived response can cause
the reload to exceed its configured timeout. Enablement, disablement, a route
eligibility change, or a serving or external-input change while pacing is
enabled temporarily fences selections and may return 503 to any new
serving-listener request, including requests outside the paced route or method
scope. Externally loaded inputs include static roots, backend trust policies and
certificates; inputs that cannot be proven unchanged also take the fenced path.
When the policy and eligible scope are unchanged, the fence does not wait for
existing selections; normal generation retirement and route revocation still
apply. When flat pacing is already enabled, scope changes wait for previously
unpaced responses that become eligible, not for responses already using the
same parent budget. Initial enablement still waits for tracked unpaced work.
Re-enablement does not wait on older responses already using that budget.
While pacing is disabled, editing retained values or unrelated serving inputs
without changing eligibility does not fence selections. A tuning reload keeps
the current handlers, authentication caches, and their resources; a later
scope-changing reload or process shutdown uses the normal bounded retirement
grace period. Existing upstream TLS connections are also retained: a tuning
edit does not trigger a new backend certificate handshake. New connections
continue to validate the configured backend trust policy. If immediate
revalidation after a backend certificate rotation is required, drain backend
connections or plan a separate serving change that replaces the handler
generation, accounting for its transition and retirement behavior.

For an HA fleet with spare capacity, remove one replica from load balancing,
drain it, enable pacing and verify its effective policy before returning it to
service; repeat for the remaining replicas. Size the remaining replicas and
their shared uplink for the temporary redistribution. On a single node, plan
for the enable fence and allow existing unpaced work to finish within the
current reload timeout. A timed-out or rejected enable leaves the live policy
unchanged and releases the fence. Rolling back to disabled also fences new
selections briefly; already-paced downloads continue on the retained budget.
Re-enabling uses that budget rather than granting a fresh burst.
Re-enabling the direction or rolling back to a removed pool can be temporarily
blocked if an old response still retains that pool, including a POST waiting
for the upstream reply. If Apply reports that a named pool is still retiring,
let that pool's existing work finish before retrying. The failed publication
does not change the active policy. An off-switch edit that only disables
lending keeps the named pools live and does not have this restriction.

## Operate and verify

The Console Traffic Controls editor supports preview, apply and rollback,
including the route POST opt-in. The typed API operation is
`location_set_download_pacing_post` with an `enabled` boolean and a
server-owned route selector (or durable `route_id`). It can be batched with
`download_pacing_set`; preview against the projected configuration revision.
For an enabled candidate, preview estimates the shared budget time for 1 GiB
at the sustained rate. Actual download time also depends on the initial burst,
other downloads and network and client speeds.
Overview shows current waiters and outstanding grants, plus process-lifetime
wait, queue-rejection and POST admission-refusal counts, plus available credit.
Access-log `pacing_reason` distinguishes admission, transition, unsupported-mode
and stream-failure outcomes from quota and upstream reasons. The
[pacing metrics](observability.md) are separate from request-quota and upstream
admission metrics. A held grant alone does not prove a slow client.
Transition refusals that pass listener client-certificate checks are logged as
503 responses and counted separately as `rejected_transition` selections.
For external configuration adoption, the CLI prints preview warnings to
stderr before submitting the adoption, including when `--json` is used.

Use the [constrained-link example](../examples/download-pacing/README.md)
for configuration, commands, declared latency and integrity targets, and
HTTP/1, HTTP/2 and HTTP/3 measurements. Its receiver samples are not a
network-emission guarantee. See the [traffic protection guide](traffic-protection.md)
for combining pacing with request and upstream controls.
