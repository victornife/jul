# Local early admission example

This loopback-only, public-class example demonstrates the candidate early
attempt guard. It has no upstream or authentication dependency and does not
reserve capacity for a verified ingress. Its small limits are for demonstration,
not deployment sizing.

From the repository root, validate the configuration:

```bash
go run ./cmd/jul check -config examples/early-admission/jul.toml
```

In one terminal, provision a private key in a temporary directory and start Jul:

```bash
demo_dir=$(mktemp -d)
export JUL_EFFECTIVE_VERSION_KEY_FILE="$demo_dir/version-key"
go run ./cmd/jul version-key init -file "$JUL_EFFECTIVE_VERSION_KEY_FILE"
go run ./cmd/jul -config examples/early-admission/jul.toml
```

In another terminal, send several requests in quick succession:

```bash
for i in 1 2 3 4 5; do
  curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8088/
done
```

The first requests return `204`; once the burst is exhausted, requests return
`429`. Waiting allows the bucket to refill. The guard charges attempts before
checking active slots; slot or caller-store exhaustion returns `503` instead.
This immediate response does not itself demonstrate slot saturation. Stop Jul
and remove the temporary directory after the demonstration. Real deployments
should provision and retain the effective-version key securely.

## Protected ingress

From the repository root, run the disposable local TLS exercise with Bash,
Go, OpenSSL and curl:

```bash
bash examples/early-admission/verified-ingress.sh
```

It generates a temporary CA, server certificate and two client certificates,
checks the generated TOML, and starts Jul on `127.0.0.1:18443`. If that port is
unavailable, set `JUL_EARLY_DEMO_PORT` to a free loopback port. Public requests
with a spoofed ingress header must reach `429`; the mapped, CA-verified ingress
certificate must still receive `204`; an untrusted certificate must fail the
TLS handshake. The script stops Jul and removes its generated private keys.

The sample deliberately has no protected class: a header or cookie must not
grant reserved capacity. The TLS exercise uses a separate generated policy.
For a deployment with an authenticated ingress, enable
TLS and listener client-certificate verification, then explicitly map the
verified ingress leaf certificate's lowercase SHA-256 DER fingerprint to a
non-public class. Add independent attempts and active-slot allocations for
that class. See [Early admission](../../docs/ratelimit.md#early-admission-746-candidate)
and [mutual TLS](../../docs/mtls.md) for the trust and listener requirements.
The ingress certificate authenticates the peer, not the end user; user and
service authorization and application quotas still apply separately.

Qualify the chosen limits, verifier, failure behavior and mixed workload on
the actual deployment before relying on reserved capacity. This example does
not establish production latency, availability, or managed-edge behavior.
