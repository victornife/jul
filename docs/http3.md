# HTTP/3 over QUIC

> Feature ID: **Y1-11** · Build tag: `http3` · Since v1.25

Jul.IA can serve HTTP/3 (QUIC) on any TLS-enabled server block. HTTP/3 runs on
UDP alongside the existing TCP listener on the same address, shares the same TLS
certificate provider and server-level client-authentication policy, and
advertises itself to clients via an `Alt-Svc` response header so browsers can
upgrade on a later request.

The `http3` build tag also enables the separate, explicitly selected HTTP/3
WebSocket upstream transport. It applies only to backend WebSocket handshakes;
see [WebSocket upstream protocol](upstreams.md#websocket-upstream-protocol).
It does not require enabling an HTTP/3 listener on the front end.

## Usage

Build with HTTP/3 support:

```bash
go build -tags http3 -o jul ./cmd/jul
```

Enable HTTP/3 per server block (requires TLS):

```toml
[[servers]]
listen = ":443"
server_names = ["example.com"]
  [servers.tls]
  enabled     = true
  cert        = "certs/example.crt"
  key         = "certs/example.key"
  min_version = "1.3"

  [servers.http3]
  enabled         = true
  alt_svc_max_age = 86400   # 24 hours (default)
```

## Behaviour matrix

### Protocol negotiation

| Scenario | TCP path | UDP/QUIC path | Notes |
| --- | --- | --- | --- |
| First request (no prior Alt-Svc) | HTTP/1.1 or HTTP/2 via ALPN | Not used yet | Client needs an Alt-Svc hint to try h3 |
| Subsequent request (Alt-Svc cached) | May be skipped by client | HTTP/3 | Browser decides based on cached Alt-Svc |
| TLS ALPN | `h2`, `http/1.1` | `h3` | QUIC handshake includes h3 ALPN |
| Certificate source | `GetCertificate` callback | Same callback | ACME renewal applies to both; static-file rotation hot-applies to both through the same shared `dynamicCertProvider` callback (#100) |
| Server-level client authentication | Complete `tls.client_auth` policy | Same complete policy | `request`/`require`, CA verification, SAN allow-list, CRL checks and result hooks are equivalent |

### Alt-Svc advertisement

| Header | Example | Meaning |
| --- | --- | --- |
| `Alt-Svc` | `h3=":443"; ma=86400` | "HTTP/3 is available on the same port for 24 hours" |
| `Alt-Svc` | `clear` | "Stop trying HTTP/3 on this port" (RFC 7838 §3) |

Jul replaces origin `Alt-Svc` on TCP unless its state is `none`, and strips
it on HTTP/3. `ma` is the `alt_svc_max_age` value.

`DynamicAltSvc` stores one atomic advertisement state per listener address:

| State | Header sent | When |
| --- | --- | --- |
| `none` | (no `Alt-Svc` header) | Before the QUIC listener's first successful `Activate`, and on any TLS address where HTTP/3 is not compiled in |
| `advertise` | `Alt-Svc: h3="..."; ma=<seconds>` | The QUIC listener is up and accepting connections |
| `clear` | `Alt-Svc: clear` | The QUIC socket failed to bind at startup, the accept loop stopped unexpectedly, or HTTP/3 is compiled in but disabled on this TLS address |

**`alt_svc_max_age` hot-reloads (#161).** Changing it takes effect on the next
response after a successful reload — `ReloadPlan.Publish()` refreshes every
retained listener's advertised `ma` in place, without rebinding the TCP or UDP
socket. `http3.enabled` itself is unaffected: starting or stopping the QUIC
listener still requires a restart (see
[reload-semantics.md](reload-semantics.md)), because whether a UDP socket
exists at all is a bind-time decision.

**Live failure handling.** If the QUIC accept loop exits for any reason other
than an intentional shutdown, the listener is marked degraded, the
advertisement flips to `clear` on the very next TCP/h2 response, and HTTP/3
stays off for that address for the rest of the process's life — Jul does not
attempt to reopen the QUIC socket. TCP/h2 traffic on the same address is
unaffected.

A client that already cached an `advertise` header from before a `clear` may
still attempt HTTP/3 first and fall back to TCP per its own retry policy;
Jul cannot force an immediate re-check. See
[known-limitations.md](known-limitations.md) for this and the
`alt_svc_max_age = 0` schema caveat.

### Build-time behaviour

| Build | `http3` block in config | Result |
| --- | --- | --- |
| `-tags http3` | `enabled = true` | QUIC listener starts, Alt-Svc advertised |
| `-tags http3` | `enabled = false` or absent | No QUIC listener |
| no tag | `enabled = true` | Startup error: "rebuild with -tags http3" |
| no tag | `enabled = false` or absent | No error; TCP only |

### Configuration defaults

| Field | Default | Range |
| --- | --- | --- |
| `enabled` | `false` | boolean |
| `alt_svc_max_age` | `86400` (24h) | positive integer, seconds |

### Listener limits on HTTP/3

The QUIC listener shares its address with a TCP listener and honours that
listener's limits:

| Setting | Effect on HTTP/3 |
| --- | --- |
| `max_header_bytes` | Bounds a request's HEADERS frame (`http3.Server.MaxHeaderBytes`). |
| `idle_timeout` | Closes a connection idle at the QUIC layer (`MaxIdleTimeout`, negotiated down to the client's value if lower) and at the HTTP/3 layer. |
| `[rate_limit].max_conns` | Caps concurrently served QUIC connections per listener, counted separately from TCP. Like the TCP cap, an extra connection waits for a slot; beyond quic-go's accept queue (32) further handshakes are refused. Hot-reloadable. |
| `read_header_timeout` | Not applied. quic-go has no per-stream header deadline; a stalled handshake is bounded by the QUIC handshake idle timeout (5 s) and an idle connection by `idle_timeout`. |
| `read_timeout` / `write_timeout` | Not applied (both are off by default on TCP too). |

0-RTT is disabled explicitly: early data is never accepted, so it cannot be
replayed into a handler.

## Diagnose a listener

With the same authenticated profile or endpoint used for `jul status`, use:

```bash
jul diagnose --question http3
jul diagnose --question http3 --host example.com
jul diagnose --question http3 --host example.com --listen 127.0.0.1:8443 --json
```

The Console's **Operations → Diagnose → Is this listener serving HTTP/3?**
accepts the same selectors; leave both blank to discover bound listeners.
The authorized equivalent is `POST /api/v1/diagnose` with
`{"question":"http3","host":"example.com","listen":"127.0.0.1:8443"}`.
Both `status:read` and `observability:read` are required. A host lookup
prefers installed named matches to default listeners. If multiple bound
listeners match, specify the configured address; Diagnose does not pick one.
The name scopes installed TLS and client-authentication evidence, not
the aggregate protocol samples.

- **Capability unavailable or disabled:** check the build and listener config.
  Neither condition proves a failure on the UDP path. A TLS-only listener
  in an HTTP/3 build may emit `clear` by design.
- **Quiet:** the HTTP/3 acceptor is active, but no current completion was
  sampled. Initial TCP/H2 traffic is normal. An H2 sample cannot establish
  that the same client attempted HTTP/3 or fell back. `jul diagnose
  --question tls --listen ADDRESS --sni NAME` shows the installed TLS and
  client-authentication policy. The admission question on the same
  address distinguishes a current QUIC-cap wait from an earlier wait in
  its cap period; it does not report QUIC-library refusals.
- **Bind failure or runtime degradation:** the local reason and `clear`
  do not depend on traffic logs. For a bind failure, resolve the UDP
  socket conflict or binding issue. For an unexpected accept-loop exit,
  consult the local Jul logs. Perform the normal authorized service
  restart. Changing `alt_svc_max_age` or reloading routes does not recreate
  QUIC. Use the native reload question for an attempted publication, not
  this listener view: a rejected candidate is never installed state. A
  TCP-only startup does not finalize a staged restart or discard its backup
  if required QUIC activation failed or its accept loop already failed when
  startup reconciliation ran. A healthy startup only finalizes a staged
  restart if it loaded the exact staged file. In managed mode, a degraded
  boot serving the staged configuration blocks replacements of that stage,
  so the authorized native discard can still restore the verified backup.
  If a managed write is refused while startup reconciliation is in progress,
  retry once startup completes.
  Discard restores disk only; restart Jul to activate the restored config.

From the affected network, independently request a known benign endpoint
with a trusted CA bundle and a curl build that supports both protocols:

```bash
curl --http3-only --cacert /path/to/approved-ca.pem -i https://example.com:8443/health
curl --http2 --cacert /path/to/approved-ca.pem -i \
  -w '\nprotocol=%{http_version}\n' https://example.com:8443/health
```

Check the returned protocol, expected origin response and the TCP
`Alt-Svc`. Then diagnose again on the intended boot, address and activation.
Look for new H3 and independent H2 samples. A quiet or superseded sample
is inconclusive, even if an acceptor is installed. Jul records up to two
activations per protocol and coalesces updates within one second unless
a fresh QUIC connection replaces a reused sample. Samples expire after
60 seconds. An H3 sample identifies the activation in which
the QUIC connection started when known. A handler on a reused connection
can show local progress but cannot verify fresh QUIC acceptance after
publication. A named host also shows the installed certificate verdict
when known, separately from the handshake. Protocol samples show local
handler completion, not a claim
about response delivery, routing or client trust. Diagnose itself sends
no traffic and cannot see external UDP reachability or browser Alt-Svc
state.

The isolated operator fixtures exercise the packaged and embedded surfaces:

```bash
pnpm --dir internal/admin/ui exec playwright test --project=diagnose-real-server \
  -g 'HTTP/3 Diagnose|Listener Admission Diagnose|Mutual TLS Diagnose'
go test -tags 'http3 console' ./internal/server ./internal/app \
  -run 'TestHTTP3(OccupiedUDPBind|SocketLoss)|TestPlannedRestartPreservesBackupWhenUDPBindFails'
```

The runtime-loss case closes the real QUIC socket in a test-only server,
then recovers with the packaged service. It does not expose a production
fault endpoint. The protected tests use isolated loopback origins and
explicit trust, not an insecure TLS bypass.

## TLS and mutual-TLS parity

HTTP/3 is created from a clone of the fully prepared TLS policy used by the
sibling TCP listener. Jul then applies QUIC's mandatory TLS 1.3 floor and h3
ALPN without discarding the rest of the policy. The QUIC handshake therefore
preserves:

- certificate selection through the shared dynamic provider;
- `tls.client_auth.mode` (`none`, `request`, or `require`);
- the configured client CA pool;
- SAN allow-list and CRL verification;
- the mutual-TLS result hook and verified peer certificate exposed to request
  middleware.

Existing HTTP/3 connections are governed by the policy used for their TLS
handshake. On post-v2.0.0 `main`, data-plane client-auth mode, CA, CRL and SAN
policy can reload for new HTTP/3 handshakes (#486, Beta). Other listener-level
TLS structural settings retain their lifecycle classification; inspect the
[generated reference](generated/config-lifecycle.md) before choosing Apply or
staging. The admin listener's client-auth policy still requires a restart.

## Known limitations

1. **Native HTTP/2 WebSocket upstreams are not yet supported.** HTTP/1.1, HTTP/2
   and HTTP/3 clients can use WebSocket Extended CONNECT
   ([RFC 8441][rfc8441] / RFC 9220) through Jul to an HTTP/1.1 WebSocket backend.
   An HTTP/3 backend is available as an explicit per-upstream option; see
   [WebSocket upstream protocol](upstreams.md#websocket-upstream-protocol).
   Jul validates the backend handshake and prepares the frontend stream before
   returning Extended CONNECT success. Native HTTP/2 upstream support remains
   tracked by [#741](https://github.com/victornife/jul/issues/741).

   Go disables HTTP/2 Extended CONNECT advertisement by default. To enable it,
   set `GODEBUG=http2xconnect=1` before starting Jul; this process-wide switch
   affects HTTP/2 TLS and h2c data listeners. The admin listener uses HTTP/1.1
   and is not an Extended CONNECT endpoint. Changing the switch requires a
   restart. The Status → Protocols panel reports the switch and
   the restart prerequisite. HTTP/3 Extended CONNECT advertisement is
   independent of that switch and requires an `-tags http3` build with an
   HTTP/3 listener configured. Jul does not guarantee that clients will fall
   back to HTTP/1.1 when Extended CONNECT is unavailable.

   The pinned Go runtime enables the switch if the startup `GODEBUG` string
   contains `http2xconnect=1`, even when a later duplicate says
   `http2xconnect=0`. Avoid duplicate settings.

[rfc8441]: https://www.rfc-editor.org/rfc/rfc8441.html

2. **HTTP/3 settings require a restart.** Like tracing, the QUIC listener is
   built once at bind time. Changing `[servers.http3]` after startup has no
   effect until the process is restarted.

3. **UDP port sharing with TCP.** The QUIC listener binds the same address as
   the TCP listener but over UDP. A cold-start UDP bind error leaves TCP
   serving with `Alt-Svc: clear`. Diagnose reports the local reason.
   Reload staging still rejects an unbindable candidate.

4. **Static certificate-file replacement is hot, like the sibling TCP
   listener.** HTTP/3 and TCP share the exact same `dynamicCertProvider`
   object (#100), so a candidate certificate/key file that validates is
   published atomically and observed by new QUIC handshakes without a
   rebind — see `TestReloadRotatesHTTP3CertificateWithoutRebind`. Only
   structural HTTP/3 transitions (`[servers.http3].enabled`, listen address)
   remain restart-bound; see limitation 2 above. ACME renewal continues
   while the process is running either way.

5. **Inherited protocol conformance deviations.** Pinned h3spec v0.1.13
   reports **44/49** with quic-go **v0.67.0**, qpack v0.6.0 and Go 1.27.5
   (reverified 2026-12-27 against Jul in CI). Five exact
   temporary exceptions cover control-stream, request-stream and QPACK
   error handling. The PATH_CHALLENGE and reserved HTTP/2 SETTINGS cases
   now pass. The remaining exceptions require review on
   a dependency/tool change or when a case passes, and remain tracked in
   [#569](https://github.com/victornife/jul/issues/569). The accepted CI verdict
   is not full HTTP/3 RFC conformance; see
   [conformance evidence](security-testing.md#protocol-conformance-lane) and the
   [v0.64.0 upgrade review](reviews/2026-10-18-quic-go-v0.64.0.md).

## Benchmarks

Run with `go test -tags http3 -bench=. ./internal/server/`.

| Benchmark | Scenario | ns/op | allocs/op | bytes/op |
| --- | --- | --- | --- | --- |
| `BenchmarkHTTP3Throughput` | Single QUIC connection, repeated GET / 204 | ~259 000 | 200 | 13 892 |

This measures the per-request overhead of an established HTTP/3 connection,
including stream creation, header compression (QPACK), and response framing. The
QUIC handshake and TLS 1.3 negotiation happen once in setup and are not part of
the measured path. For comparison, the equivalent HTTP/1.1 benchmark on the same
handler is ~3 500 ns/op; QUIC adds ~75× overhead due to crypto framing and the
user-space UDP stack. In practice the benefit is tail-latency reduction on lossy
or high-RTT paths, not raw throughput on localhost.

## Threat note

HTTP/3 shifts the transport from TCP to UDP and from TLS 1.2 to TLS 1.3, which
changes the attack surface:

1. **0-RTT replay.** QUIC can accept 0-RTT early data from resuming clients,
   and replayed early data can reach a handler twice. Jul.IA disables 0-RTT
   explicitly (`quic.Config.Allow0RTT = false`, which is also quic-go's
   default), so early data is rejected and clients fall back to a full
   1-RTT handshake. Enabling 0-RTT would need idempotency controls first.

2. **UDP amplification / reflection.** QUIC's handshake packets are larger than
   the initiating client hello, creating a potential amplification vector for
   DDoS. Jul.IA limits the QUIC receive buffer to standard sizes via the kernel;
   the quic-go library additionally validates address tokens. Counter-measures:
   deploy behind a UDP-aware DDoS scrubber; rate-limit UDP per source at the
   network edge; do not expose HTTP/3 directly to the open internet without
   upstream filtering.

3. **UDP socket exhaustion.** Each QUIC connection consumes one UDP socket
   (shared across all connections on the same listener port) plus state in the
   quic-go connection manager. A SYN-flood equivalent for QUIC (INIT packets
   without completing the handshake) can exhaust connection table memory.
   Counter-measures: `[rate_limit].max_conns` caps concurrently served QUIC
   connections and quic-go refuses handshakes beyond its accept queue; the
   kernel UDP socket backlog provides basic backpressure; deploy behind a CDN
   or load balancer that terminates QUIC and proxies over TCP to Jul.IA for
   untrusted traffic.

4. **Shared TLS policy affects both paths.** HTTP/3 reuses the complete listener
   TLS policy, including certificate selection and server-level mTLS. A
   compromised server certificate or over-broad client CA/SAN policy therefore
   affects both transports simultaneously. Counter-measures: rotate credentials
   promptly, keep client trust roots and SAN allow-lists narrow, maintain CRLs,
   and monitor TCP and QUIC handshake outcomes.

5. **Alt-Svc as a tracking vector.** A malicious middlebox or CDN that injects
   a forged `Alt-Svc: h3=...` header can redirect clients to an attacker-
   controlled QUIC endpoint while keeping the same origin hostname. Because
   browsers cache Alt-Svc aggressively, the redirection persists.
   Counter-measures: serve Alt-Svc only over HTTPS (which the server already
   does); use HSTS with `includeSubDomains` so downgrade is blocked; monitor
   DNS for unexpected A/AAAA records matching the advertised port.

## Runnable example

`testdata/http3.toml` is a minimal TLS + HTTP/3 config (self-signed cert) that
you can validate with a QUIC-capable client such as curl:

```bash
# Generate a self-signed cert
go run -tags http3 ./cmd/jul -check -config testdata/http3.toml
```

See `internal/server/http3_test.go` and `internal/server/http3_mtls_test.go` for
real QUIC tests covering request/response behavior and client-authentication
parity.

## GA status

| Criterion | Status | Evidence |
| --- | --- | --- |
| 1 — Conformance / behaviour matrix | ✅ | Protocol negotiation + Alt-Svc + build-time matrix above |
| 2 — Published benchmark numbers | ✅ | `BenchmarkHTTP3Throughput` in `internal/server/http3_test.go` |
| 3 — Known-limitations list | ✅ | 4-item limitation list above |
| 4 — Semver-guarded config/API contract | ✅ | v1 config freeze (cross-cutting) |
| 5 — Long-running soak test | ✅ | **8h isolated Linux soak** 2026-07-13 (55,302,486 req, 0% err, 100% success) — [evidence](soak-evidence.md#2026-07-13--http3-over-quic-8h-isolated-soak-linux-completed) |
| 6 — Runnable example + docs | ✅ | `testdata/http3.toml` + this doc |
| 7 — Security / threat note | ✅ | 5-row threat note (0-RTT replay, amplification, UDP exhaustion, shared TLS policy, Alt-Svc tracking) |
| 8 — Fuzzing where parsing is involved | n/a | No custom parser (delegates to quic-go) |
| 9 — Self-explanatory Console surface | ✅ | Status row shows HTTP/3 compiled state + active listener count |
