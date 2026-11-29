#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

# Local trust-boundary exercise. All certificates and keys are disposable.
set -euo pipefail
umask 077

root="$(cd "$(dirname "$0")/../.." && pwd)"
dir="$(mktemp -d "${TMPDIR:-/tmp}/jul-verified-ingress.XXXXXX")"
port="${JUL_EARLY_DEMO_PORT:-18443}"
pid=""

cleanup() {
	if [ -n "$pid" ]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" 2>/dev/null || true
	fi
	rm -f -- "$dir/jul" "$dir/jul.toml" "$dir/jul.log" "$dir/version-key" \
		"$dir/ca.key" "$dir/ca.pem" "$dir/ca.srl" \
		"$dir/server.key" "$dir/server.csr" "$dir/server.pem" "$dir/server.ext" \
		"$dir/ingress.key" "$dir/ingress.csr" "$dir/ingress.pem" "$dir/ingress.ext" \
		"$dir/untrusted.key" "$dir/untrusted.pem"
	rmdir -- "$dir"
}
trap cleanup EXIT

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=Jul local test CA' \
	-addext 'basicConstraints=critical,CA:TRUE' -keyout "$dir/ca.key" -out "$dir/ca.pem" >/dev/null 2>&1
openssl req -new -newkey rsa:2048 -nodes -subj '/CN=localhost' \
	-keyout "$dir/server.key" -out "$dir/server.csr" >/dev/null 2>&1
printf 'subjectAltName=DNS:localhost\nextendedKeyUsage=serverAuth\n' > "$dir/server.ext"
openssl x509 -req -in "$dir/server.csr" -CA "$dir/ca.pem" -CAkey "$dir/ca.key" \
	-CAcreateserial -days 1 -extfile "$dir/server.ext" -out "$dir/server.pem" >/dev/null 2>&1
openssl req -new -newkey rsa:2048 -nodes -subj '/CN=local ingress' \
	-keyout "$dir/ingress.key" -out "$dir/ingress.csr" >/dev/null 2>&1
printf 'extendedKeyUsage=clientAuth\n' > "$dir/ingress.ext"
openssl x509 -req -in "$dir/ingress.csr" -CA "$dir/ca.pem" -CAkey "$dir/ca.key" \
	-CAserial "$dir/ca.srl" -days 1 -extfile "$dir/ingress.ext" -out "$dir/ingress.pem" >/dev/null 2>&1
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=untrusted client' \
	-keyout "$dir/untrusted.key" -out "$dir/untrusted.pem" >/dev/null 2>&1
fingerprint="$(openssl x509 -in "$dir/ingress.pem" -outform DER | openssl dgst -sha256 -r | cut -d ' ' -f 1)"

cat > "$dir/jul.toml" <<EOF
[admission_policies.demo]
max_callers = 128
certificates = [{ sha256 = "$fingerprint", class = "ingress" }]

  [admission_policies.demo.classes.public]
  attempts = { rate = 1, burst = 1 }
  max_active = 1

  [admission_policies.demo.classes.ingress]
  attempts = { rate = 10, burst = 10 }
  max_active = 1

[[servers]]
listen = "127.0.0.1:$port"
server_names = ["localhost"]

  [servers.tls]
  enabled = true
  cert = "$dir/server.pem"
  key = "$dir/server.key"

    [servers.tls.client_auth]
    mode = "request"
    ca_file = "$dir/ca.pem"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  admission_policy = "demo"
  return = 204
EOF

cd "$root"
go build -o "$dir/jul" ./cmd/jul
export JUL_EFFECTIVE_VERSION_KEY_FILE="$dir/version-key"
"$dir/jul" version-key init
"$dir/jul" check -config "$dir/jul.toml"
"$dir/jul" serve -config "$dir/jul.toml" >"$dir/jul.log" 2>&1 &
pid=$!
url="https://localhost:$port/"
status=""
for _ in {1..100}; do
	status="$(curl --noproxy '*' -s -o /dev/null -w '%{http_code}' --cacert "$dir/ca.pem" "$url" || true)"
	if [ "$status" = "204" ]; then
		break
	fi
	if ! kill -0 "$pid" 2>/dev/null; then
		echo "Jul exited before becoming ready:" >&2
		cat "$dir/jul.log" >&2
		exit 1
	fi
	sleep 0.1
done
if [ "$status" != "204" ]; then
	echo "Jul did not become ready; last HTTP status: $status" >&2
	cat "$dir/jul.log" >&2
	exit 1
fi

status=""
for _ in {1..20}; do
	status="$(curl --noproxy '*' -sS -o /dev/null -w '%{http_code}' --cacert "$dir/ca.pem" \
		-H 'X-Verified-Ingress: trusted' "$url")"
	[ "$status" = "429" ] && break
done
if [ "$status" != "429" ]; then
	echo "Expected public requests with a spoofed ingress header to reach the attempt limit, got $status" >&2
	exit 1
fi
status="$(curl --noproxy '*' -sS -o /dev/null -w '%{http_code}' --cacert "$dir/ca.pem" \
	--cert "$dir/ingress.pem" --key "$dir/ingress.key" "$url")"
if [ "$status" != "204" ]; then
	echo "Expected verified ingress to retain its independent allocation, got $status" >&2
	exit 1
fi
if curl --noproxy '*' -s -o /dev/null --cacert "$dir/ca.pem" \
	--cert "$dir/untrusted.pem" --key "$dir/untrusted.key" "$url"; then
	echo "Unexpectedly accepted an untrusted client certificate" >&2
	exit 1
fi
status="$(curl --noproxy '*' -sS -o /dev/null -w '%{http_code}' --cacert "$dir/ca.pem" \
	--cert "$dir/ingress.pem" --key "$dir/ingress.key" "$url")"
if [ "$status" != "204" ]; then
	echo "Verified ingress did not remain reachable after the untrusted attempt, got $status" >&2
	exit 1
fi
echo "Verified: spoofed public traffic reached 429; authorized ingress returned 204; untrusted certificate rejected."
