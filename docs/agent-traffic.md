# Browser-agent traffic

**Beta · Released in v2.5.0.** Use a v2.5.0 or later package that includes
this feature. The v2.4.0 validator rejects `[agent_traffic]`. See
[release verification](release.md#v250-release-verification) and
[feature status](status.md) for availability and evidence.

Jul can verify HTTP requests signed by a configured automated client, collect
network and browser signals, and apply route-level policies. The gateway
operates on one node. Local public keys and network prefixes work offline.
Remote sources use operator-approved HTTPS through the existing egress policy.

The classification identifies evidence available to Jul. It does not identify a
human, authorize an application account, or establish that a user approved an
action. Unsigned traffic can include real users, automated browsers, indexing
services and integrations.

## Configure a route

The following example assumes a normal Jul instance and an HTTP app on port
3000. The sample public key is a fixture. Replace it with the key provisioned by
the named signer when deploying.

```toml
[agent_traffic.browser]
mode = "observe"

[[agent_traffic.browser.signers]]
directory = "https://agent.example/.well-known/http-message-signatures-directory"
public_keys = ["11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"]

[[agent_traffic.browser.networks]]
cidr = "192.0.2.0/24"
asn = 64500

[[servers]]
listen = "127.0.0.1:8080"
server_names = ["localhost"]

[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://127.0.0.1:3000"
agent_traffic = "browser"
```

Observation reports what the policy would apply. Opt into enforcement with
`mode = "enforce"`. Routes that omit the policy keep the normal pipeline.
The early admission guard runs before the verifier. Authentication, quotas,
WAF and applicable Wasm controls still wrap the configured route action.

For a signed-request fixture and behavior checks, run:

```sh
go test ./internal/agenttraffic ./internal/app -run 'Agent'
```

## Verification and trust

The supported profile uses Ed25519 with RFC 9421 HTTP Message Signatures and
the Web Bot Auth workgroup draft `-01`. It supports a labelled dictionary
`Signature-Agent` and the single-signature legacy String form. Jul requires
authority or target-URI binding, the matching directory component,
`created`, `expires`, a JWK thumbprint and the profile tag. The maximum
signature lifetime is 24 hours, with up to 30 seconds of future creation
skew. Sign the method, path and query when request-specific attribution is
required. Signatures can be replayed while valid. Jul uses the original
incoming URI before rewrites and does not infer a trusted scheme from
forwarded headers. The verifier reads signed HTTP components without consuming request bodies.
When a request covers a Content-Digest header, verification authenticates
that header value. Jul does not compare the digest to the body. The
application must verify body integrity wherever it requires that guarantee.
Additional component parameter forms beyond the signer label are unsupported.

Use `public_keys` for pre-provisioned 32-byte Ed25519 keys encoded with
unpadded base64url. Include the old and new keys during an intentional
rollover, then remove the old key and reload. Config rollback can restore
the local trust list it contains. Review that trust list before publishing
a rollback.

For automated refresh, set `refresh = true` on a signer and omit
`public_keys`. Enable `[egress]` and allow only the approved destination. Jul checks DNS
answers and dials a validated IP. Non-public source addresses require an
explicitly approved CIDR.
Remote JWKS snapshots refresh every five minutes. Jul follows no redirects
and performs no inbound-request-triggered fetches. A failed refresh retains
a validated snapshot for up to 30 minutes from acquisition. A valid empty
key set removes the directory's keys. A fresh deployment asynchronously loads the configured remote sources. Reload
carries forward matching snapshots and their original expiry when egress
policy is unchanged.

Verification outcomes are `verified`, `unsigned`, `unconfigured_signer`,
`invalid`, and `unavailable`. Multiple signatures that authenticate distinct
configured directories in one request are ambiguous. Verification covers
the signed components only. Application and service authorization remain
under their own policies.

## Network and browser signals

`[[agent_traffic.browser.feeds]]` accepts a `url` and optional `format`.
`cidr_asn` accepts a canonical IPv4 or IPv6 prefix per line with an optional
ASN separated by a comma or whitespace. Examples are `192.0.2.0/24,64500`
and `2001:db8::/32 AS64501`. Use `asns = [64501]` to select origins in
that feed. The `aws` and `google` formats accept their published IP-range
JSON and contribute network membership. Refresh uses the same guarded
egress, failure and freshness rules as directories. Jul uses the most
specific match and resolves equal prefixes by configured source order
with local prefixes first.

Set `probe = true` or `decoy = true` independently to enable the two browser
signals for eligible HTTPS HTML. The probe records browser automation,
basic WebGL availability and the presence of a trusted pointer or keyboard
event. It sends a three-boolean result with no event contents, motion
history, hardware identifier or renderer string. The hidden, non-interactive
link records traversal through a local endpoint. Browser observations use
a host-only signed cookie scoped to the policy and retained for 15 minutes.
Reload preserves the cookie key for an unchanged browser signal policy and egress configuration. Neither a missing cookie nor
absent graphics support is proof of automation.

Jul avoids shared and browser caching by requiring an origin `no-store`
response. It skips non-HTML, encoded responses, streaming, bodies without a
bounded Content-Length, restrictive CSP, and documents with a base tag.
The optional probe callback requires a route that accepts POST. Browser
signal callbacks run through the configured route controls.

A valid recognized signature yields `verified_agent`. A combination of
network membership, an automation signal and decoy traversal can yield
`bot`. Two corroborating signals can yield `suspected_agent`. Other
requests are `unknown`. Treat heuristic classes as operational signals.
Keep ordinary clients and approved integrations within their configured
baseline controls.

## Propagation, limits and alternate upstreams

With `forward_class = true` on an enforced HTTP reverse-proxy policy, Jul
supplies `X-Jul-Client-Class` at the upstream boundary. When any agent
traffic policy is configured, Jul reserves the header across its routes.
It replaces inbound and proxy-override values on attached routes and
strips client values from unattached routes. Only trust it over an
authenticated, operator-controlled ingress. The Wasm v2
[request API](abi.md) exposes the read-only request class in enforce mode.

If an upstream changes its representation based on the class header, return
`Vary: X-Jul-Client-Class` so Jul skips shared caching for that response.
Use `Cache-Control: private` or `no-store` for personalized output. With
`reload_policy = "invalidate"`, changes to the attached enforcement policy
also advance the cache route epoch.

Set limits and alternate routing with an explicit class action. A limit is
per canonical client within the named policy and class. It tightens any
existing application and operation budgets.

```toml
[[agent_traffic.browser.actions]]
class = "suspected_agent"
rate = 3
burst = 3
alternate = "http://readonly"
```

The example requires a named upstream `readonly` and an explicitly
configured exact proxy route without rewrites. The alternate receives one
bodyless GET or HEAD once the request passes the original route controls.
Jul removes credentials, inbound headers, client IP forwarding and the
query string from the alternate request. The alternate owns its upstream
resources and returns the response to the client. Browser subresource requests retain the primary route. A top-level browser
navigation can receive the alternate document under a sandbox CSP. Clients
without Fetch Metadata receive inert text. Jul adds no-store and forwards only
selected representation headers from the alternate. Use an
operator-controlled, read-only endpoint. Other methods keep the primary
route. Observe mode reports a would-route action while serving the primary
response.

## Console, rollback and qualification

Open **Traffic → Browser-agent traffic** to see configured policies,
verification reasons, attached routes, class totals, actions and refresh outcomes. The totals
count eligible requests that reached the verifier. Absent attachments,
out-of-profile requests and early terminal decisions are outside the
denominator. The admin stats API and Prometheus counters expose the same
bounded class, verdict, action and source status dimensions. They contain
no request targets, signature bytes or directory URLs.

Save the previous reviewed configuration before switching policies to
enforce. Switch the mode to observation, remove the route attachment, or
restore the reviewed previous configuration through Jul's normal
[configuration workflow](configuration.md). Check the effective config
version, reviewed trust list, and traffic results. For managed rollback,
use the existing preview and authorization workflow.

Vendor compatibility depends on a client's signature profile and the
browsing paths on which it signs. Qualification of a named client requires
an interoperability run and recorded scope. Use the signed fixture for a
repeatable standalone walkthrough without an external service.

[Web Bot Auth Internet-Draft](https://www.ietf.org/archive/id/draft-ietf-webbotauth-httpsig-protocol-01.html) · [RFC 9421](https://www.rfc-editor.org/rfc/rfc9421)
