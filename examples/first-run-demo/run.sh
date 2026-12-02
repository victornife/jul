#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PYTHON="${PYTHON:-python3}"
JUL_BIN="${JUL_BIN:-}"
FULL_TAGS="brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"
WORK=""
origin_pid=""
jul_pid=""
helper_pid=""

cleanup() {
	if [ -n "$jul_pid" ] && kill -0 "$jul_pid" 2>/dev/null; then
		kill -INT "$jul_pid"
		wait "$jul_pid" || true
	fi
	if [ -n "$origin_pid" ] && kill -0 "$origin_pid" 2>/dev/null; then
		kill -TERM "$origin_pid"
		wait "$origin_pid" || true
	fi
	if [ -n "$helper_pid" ] && kill -0 "$helper_pid" 2>/dev/null; then
		kill -TERM "$helper_pid"
		wait "$helper_pid" || true
	fi
	if [ -n "$WORK" ] && [ -d "$WORK" ]; then
		rm -rf -- "$WORK"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

for command in go openssl curl; do
	if ! command -v "$command" >/dev/null 2>&1; then
		printf 'error: required command not found: %s\n' "$command" >&2
		exit 1
	fi
done
if ! command -v "$PYTHON" >/dev/null 2>&1; then
	printf 'error: Python 3 is required to serve the local demo origin\n' >&2
	exit 1
fi

cd "$ROOT"
umask 077
WORK="$(mktemp -d "${TMPDIR:-/tmp}/jul-first-run-demo.XXXXXX")"
if [ -z "$JUL_BIN" ]; then
	JUL_BIN="$WORK/jul"
	printf '== building jul with the full feature tags\n'
	(cd "$ROOT" && go build -tags "$FULL_TAGS" -o "$JUL_BIN" ./cmd/jul)
elif [ ! -x "$JUL_BIN" ]; then
	printf 'error: JUL_BIN is not executable: %s\n' "$JUL_BIN" >&2
	exit 1
fi
case "$JUL_BIN" in
	/*) ;;
	*) JUL_BIN="$(cd "$(dirname "$JUL_BIN")" && pwd)/$(basename "$JUL_BIN")" ;;
esac

printf '== importing the checked-in NGINX fixture\n'
if ! "$JUL_BIN" import nginx -o "$WORK/imported.toml" "$ROOT/examples/first-run-demo/nginx.conf"; then
	printf 'error: NGINX import failed; use a full build with the importer tag\n' >&2
	exit 1
fi
sed -n '1,100p' "$WORK/imported.toml"
"$JUL_BIN" check -config "$WORK/imported.toml" -quiet

openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
	-keyout "$WORK/demo.key" -out "$WORK/demo.crt" \
	-subj '/CN=127.0.0.1' -addext 'subjectAltName=IP:127.0.0.1' >/dev/null 2>&1
token="$(openssl rand -hex 32)"
printf '%s' "$token" > "$WORK/console-token"
cp "$WORK/imported.toml" "$WORK/final.toml"
cat >> "$WORK/final.toml" <<EOF

# Local demo additions: TLS, a loopback Console, and the demo-only WAF rule.
[servers.tls]
enabled = true
cert = "$WORK/demo.crt"
key = "$WORK/demo.key"
min_version = "1.2"

[waf]
enabled = true
mode = "block"
crs_enabled = true
directives_files = ["$ROOT/examples/first-run-demo/rules/demo.conf"]

[admin]
enabled = true
listen = "127.0.0.1:19091"
token = "\${env:JUL_DEMO_ADMIN_TOKEN}"
console = true
EOF
printf '\n== validating the final configuration before launch\n'
JUL_DEMO_ADMIN_TOKEN="$token" "$JUL_BIN" check -config "$WORK/final.toml" -quiet

printf '\n== provisioning an isolated demo key\n'
"$JUL_BIN" version-key init -file "$WORK/effective-version.key" >/dev/null

printf '\n== starting the local origin and Jul\n'
"$PYTHON" -m http.server 19002 --bind 127.0.0.1 \
	--directory "$ROOT/examples/first-run-demo/origin" \
	>"$WORK/origin.log" 2>&1 &
origin_pid=$!
origin_ready=0
for _ in $(seq 1 50); do
	if ! kill -0 "$origin_pid" 2>/dev/null; then
		cat "$WORK/origin.log" >&2
		printf 'error: local origin exited before startup\n' >&2
		exit 1
	fi
	if curl --silent --fail http://127.0.0.1:19002/ >/dev/null 2>&1; then
		origin_ready=1
		break
	fi
	sleep 0.1
done
if [ "$origin_ready" != 1 ]; then
	cat "$WORK/origin.log" >&2
	printf 'error: local origin did not start within 5 seconds\n' >&2
	exit 1
fi

JUL_DEMO_ADMIN_TOKEN="$token" "$JUL_BIN" serve \
	-config "$WORK/final.toml" \
	-effective-version-key-file "$WORK/effective-version.key" \
	>"$WORK/jul.log" 2>&1 &
jul_pid=$!
ready=0
for _ in $(seq 1 100); do
	if ! kill -0 "$jul_pid" 2>/dev/null; then
		cat "$WORK/jul.log" >&2
		printf 'error: Jul exited before startup\n' >&2
		exit 1
	fi
	if curl --silent --fail --cacert "$WORK/demo.crt" \
		https://127.0.0.1:18443/ -o "$WORK/clean-body" 2>/dev/null; then
		ready=1
		break
	fi
	sleep 0.1
done
if [ "$ready" != 1 ]; then
	cat "$WORK/jul.log" >&2
	printf 'error: Jul did not serve HTTPS within 10 seconds\n' >&2
	exit 1
fi
if ! grep -q 'Response from the local demo origin' "$WORK/clean-body"; then
	printf 'error: the clean HTTPS request did not reach the local origin\n' >&2
	exit 1
fi

go build -o "$WORK/token-helper" "$ROOT/examples/first-run-demo/token-helper.go"
"$WORK/token-helper" -token-file "$WORK/console-token" \
	>"$WORK/token-helper.log" 2>&1 &
helper_pid=$!
helper_ready=0
for _ in $(seq 1 50); do
	if ! kill -0 "$helper_pid" 2>/dev/null; then
		cat "$WORK/token-helper.log" >&2
		printf 'error: local Console token helper exited before startup\n' >&2
		exit 1
	fi
	if curl --silent --fail -H 'Origin: http://127.0.0.1:19091' \
		http://127.0.0.1:19092/token -o "$WORK/helper-token" 2>/dev/null &&
		cmp -s "$WORK/helper-token" "$WORK/console-token"; then
		helper_ready=1
		break
	fi
	sleep 0.1
done
if [ "$helper_ready" != 1 ]; then
	cat "$WORK/token-helper.log" >&2
	printf 'error: local Console token helper did not serve its private token within 5 seconds\n' >&2
	exit 1
fi

printf 'HTTPS clean request: 200 (verified with the demo certificate)\n'

status="$(curl --silent --show-error --cacert "$WORK/demo.crt" \
	-D "$WORK/blocked.headers" -o "$WORK/blocked.body" \
	-w '%{http_code}' -H 'X-Jul-Demo-Block: true' \
	https://127.0.0.1:18443/)"
event_id="$(awk 'tolower($1) == "x-jul-waf-event:" { gsub("\r", "", $2); print $2 }' "$WORK/blocked.headers")"
if [ "$status" != 403 ]; then
	printf 'error: demo WAF request returned HTTP %s, expected 403\n' "$status" >&2
	exit 1
fi
if [[ ! "$event_id" =~ ^wev_[[:xdigit:]]{32}$ ]]; then
	printf 'error: expected an opaque X-Jul-WAF-Event ID; got %q\n' "$event_id" >&2
	exit 1
fi
printf 'HTTPS WAF request: %s (request-phase interruption, X-Jul-WAF-Event: %s)\n' "$status" "$event_id"

printf '\nConsole: http://127.0.0.1:19091/\n'
printf 'Console token: read the private file %s/console-token; it is not printed here.\n' "$WORK"
printf 'The WAF investigation drawer should show the matching event and request-phase interruption.\n'
printf 'Press Ctrl-C to stop Jul and remove only this demo workspace and its processes.\n'
while kill -0 "$jul_pid" 2>/dev/null; do
	sleep 1
done
cat "$WORK/jul.log" >&2
printf 'error: Jul exited unexpectedly\n' >&2
exit 1
