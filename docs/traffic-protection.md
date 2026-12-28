# Single-node traffic protection

This guide composes Jul's Beta request controls without requiring a bot
provider. The #745 application quotas and #746 early-admission controls are
merged on `main`, but are absent from stable v2.3.1 and earlier releases.
Local examples are not production qualification or a GA claim.
The Console workflow additionally requires a build with the `console` tag and
an enabled, authenticated admin server.

## What each layer protects

For an attached route, Jul selects the route and derives the trusted client
address, runs early admission, then the route's certificate checks, CORS,
authentication and application-quota admission before dispatch. The
[complete ordering and semantics](ratelimit.md#early-admission-746-beta)
matter: an early ingress certificate identifies a verified peer, not the user
behind it. It cannot grant an account or service quota by itself. A browser
challenge, crawler label, header or unverified cookie is not authorization.

| Layer | Unit | Example outcome |
| --- | --- | --- |
| Early admission | Attempts/s and active HTTP handlers before expensive route work | `429` for exhausted attempts; `503` for capacity |
| Application quota | Requests/s for the application, class, caller and optional operation | `429` with retry guidance |
| Operation and upstream admission | Active HTTP handlers, pending work and connections | `503` on saturation |
| Application/database | Business operations and actual database work | Application-owned bounded work and diagnostics |

These policies are process-local. They are neither fleet-wide quotas nor
network scrubbing. A `503` can have other causes; check the corresponding
bounded reason and upstream health rather than assuming every `503` is a
quota decision.

Jul can also apply [native browser-agent traffic policies](agent-traffic.md) on selected routes using local trust material or operator-approved HTTPS sources.

## Provider-free recipes

### Public traffic and approved integrations

Use the [application-quota example](../examples/application-quotas/README.md)
and its [TOML](../examples/application-quotas/jul.toml). It requires Go,
Python 3, `curl` and `htpasswd`; it runs only on loopback with local Basic
authentication. Follow its setup and start commands, then send a burst:

```bash
for i in $(seq 1 30); do
  curl -sS -o /dev/null -w '%{http_code}\n' \
    -H 'Host: quota.example.test' http://127.0.0.1:8080/public/
done
curl -i -u integration -H 'Host: quota.example.test' \
  http://127.0.0.1:8080/export/
```

The public per-caller burst is 20, so a sufficiently fast burst yields `429`;
the verified `integration` principal has a separate class allocation, subject
to the shared application and export budgets. The fixture's Basic identity is
for local demonstration, not a deployment identity recommendation. A real
integration needs a verified, scoped service identity and application
authorization. Provision credentials privately and use TLS.

For the pre-auth guard independently, run the
[early-admission example](../examples/early-admission/README.md): it validates
its TOML and demonstrates a public attempt limit. Its separate local TLS
exercise generates a verified ingress and checks spoofed headers and an
untrusted certificate; it is not a managed-edge deployment qualification.

### Exports sharing a database with ordinary actions

The same application-quota TOML attaches the `export` operation to `/export`
and caps both shared and per-caller HTTP handler concurrency. The
[SQLite workload instructions](../examples/application-quotas/README.md#mixed-authenticated-workload)
provide baseline and mixed-load commands, diagnostic output and a staging run
plan. The app reserves its own database slots for ordinary actions. It must
hold a database permit until work finishes or termination is confirmed, even
after a client disconnects; background jobs and other database paths must
share the same application-side budget. Jul's handler slot is not proof that
database work stopped.

### Downloads

Request rates, handler concurrency and response bytes/s are different units.
The [download pacing reference](download-pacing.md) and
[workload](../examples/download-pacing/README.md) demonstrate an opt-in,
process-local response-body budget independently of these quota examples. It
accounts for writer-accepted body bytes, not network emission, and needs uplink
headroom. The 130/130 constrained-link matrix in #764 used an earlier feature
head; it is lab evidence, not production ISP/NIC qualification or a wire-rate
guarantee.

### Uploads

The independent [upload pacing](upload-pacing.md) budget limits request-body
bytes/s on opted-in non-gRPC proxy routes. It runs after these admission and
quota checks and refuses with `429` when no grant is available within
`admission_timeout`. See the [large-upload example](../examples/upload-pacing/README.md).
Selected POST response bodies can share the download budget, independently of
request quotas. Request uploads use the separate process-wide budget and are
paced only for opted-in methods on supported proxy routes. Plan for longer
upstream-slot holds and application-level reconciliation if a mutation
completes before a response fails.
Do not interpret request quotas as bandwidth protection.

## Size, observe and enforce

1. Measure normal and burst traffic by route and authenticated caller, including
   shared NATs, approved integrations and slow work. Declare success-rate,
   p95/p99 and overload/abort thresholds before testing.
2. Set application, fixed class and per-caller budgets, then add a tighter
   operation budget where necessary. Class allocations do not borrow. Bound
   database work and use [upstream admission and bounded retries](upstreams.md)
   where applicable; retries must not amplify overload.
3. Begin application quota rate evaluation with `mode = "observe"` in a
   reviewed candidate. Inspect would-limit reasons and legitimate journeys
   before deciding to enforce. Observe uses separate counterfactual state;
   early admission and configured operation concurrency ceilings still reject.
   Preview is not observed traffic.
4. On representative staging hardware, auth and database, run the example's
   baseline and mixed workload with declared limits and record build, duration,
   concurrency, result counts, latency and diagnostics. Stop at an abort
   threshold. Local fixture timings do not establish deployment SLOs.

## Operate and recover

In **Traffic Controls**, inspect **Early admission** for attempt decisions and
reserved slots, and **Application quotas** for admitted, would-limit and
enforced decisions plus operation HTTP capacity. Upstream and database
signals are separate; provider-only challenges and blocks are visible at the
provider, not invented by Jul. Metrics use bounded policy and reason labels,
not caller identities.

Managed configuration uses typed preview and server-authoritative publish;
file-owned configuration remains read-only remotely. Save the last known-good
configuration and its version before changing a rule. If legitimate traffic is
blocked, inspect the active reason, then restore a reviewed previous
configuration through the appropriate file or managed rollback workflow and
verify both traffic and resulting version. See [Console](console.md) and
[configuration authority](configuration.md).

## Managed edge: qualification pending

No live provider deployment has been verified for this guide. A future
reference must authenticate the intended ingress to the origin, prevent direct
origin bypass, configure trusted client-address derivation, and test browser,
crawler, monitoring and authorized machine paths. Provider challenges must
not replace service authorization or baseline quotas. Missing or unavailable
classification means automation status is unknown; it must not grant
protected capacity. Do not trust incoming provider-looking headers without a
verified, explicitly configured ingress boundary. See [mTLS](mtls.md) and
[client address](configuration.md#client-address-and-trusted-proxies).

Dedicated staging, actual provider plan and rule order, sanctioned tests,
origin-bypass checks and detector-unavailable evidence remain required under
[#747](https://github.com/victornife/jul/issues/747).
