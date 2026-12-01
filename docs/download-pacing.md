# Download pacing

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

If a hard aggregate link cap is required, pair these per-process budgets with
operator-managed shaping at the actual shared egress bottleneck, such as a
host or router. Reserve headroom there for framing, retransmissions, queued
bytes and traffic outside Jul's budget. Jul does not configure host or router
QoS, adapt the rate, or guarantee a physical wire-rate ceiling.

## Accounting and supported traffic

The budget counts content-encoded body bytes **accepted by the downstream
response writer**, not bytes emitted on the network. HTTP/TLS/QUIC framing,
retransmissions, writer and kernel queues, and unrelated traffic are outside
the budget. It therefore cannot guarantee a wire-rate ceiling.

Eligible responses are GETs on static and non-gRPC proxy routes, including
cache hits and ranges, over supported HTTP/1, HTTP/2 and HTTP/3 paths. HEAD
has no body; POST, PUT, PATCH and other methods are unshaped. Accepted
WebSocket tunnel frames are excluded, although handshake refusal bodies can be
paced. Eligible plugin-bearing routes are rejected when pacing is enabled.
POST response pacing and a separate inbound upload budget are tracked in
[#768](https://github.com/victornife/jul/issues/768).

To avoid bypassing the budget, eligible requests with unsupported framing or
without a supported per-stream write deadline are rejected. In particular,
HTTP/1 GETs with a body, visible `Expect` headers, unrecognized upgrades and
gRPC content types are rejected with 503. Supported HTTP/2 body producers
must respect the 65,536-byte atomic write bound.

## Waiting and reloads

Grants are at most 65,536 bytes; the process allows at most 1,024 waiters and
1,024 outstanding grants. A full wait queue rejects additional grant requests.
Tiny, short and large requests use bounded-overtaking queues. Progress depends
on the clock advancing and outstanding writers completing; a slow downstream
writer can hold a grant and a paced proxy response can hold an upstream
admission slot.

In addition to rate and burst, delayed use of existing grants can add up to
65,536 bytes times the sum of the waiter and outstanding limits to a later
writer-acceptance interval. Transport buffering adds a separate, unbounded
emission delay. Pacing waits and writes have a 24-hour upper bound, subject to
shorter configured downstream write and send deadlines. A disconnect cancels
waiting; failure after headers have been committed aborts the response.

An enabled rate and/or burst-only edit keeps admission open and reuses the
existing budget. At commit, elapsed credit accrues at the previous rate and is
clamped to the new burst; raising the burst or rolling back does not replenish
credit. Existing grants remain valid. Requests can still fail for independent
reasons, such as a full pacing queue or a deadline.

Disabling affects new selections; already-paced responses keep their budget.
Enabling waits for unpaced requests to finish; a long-lived response can cause
the reload to exceed its configured timeout. An enable, disable, or a pacing
edit combined with another serving change temporarily fences selections and
may return 503 to any new serving-listener request, including requests outside
the paced route or method scope. A simultaneous change to externally loaded
inputs, such as a static root, a backend trust policy or a certificate, or an
input that cannot be proven unchanged, can also make a reload mixed. Editing
retained values while disabled does not fence selections. A tuning reload keeps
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

## Operate and verify

The Console Traffic Controls editor supports preview, apply and rollback.
For an enabled candidate, preview estimates the shared budget time for 1 GiB
at the sustained rate. Actual download time also depends on the initial burst,
other downloads and network and client speeds.
Overview shows current waiters and outstanding grants, plus process-lifetime
wait and queue-rejection counts. The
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
