#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
PYTHON="${PYTHON:-python3}"
JUL_BIN="${JUL_BIN:-}"
FULL_TAGS="brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"
WORK=""
origin_pid=""
jul_pid=""

cleanup() {
	if [ -n "$jul_pid" ] && kill -0 "$jul_pid" 2>/dev/null; then
		kill -INT "$jul_pid"
		wait "$jul_pid" || true
	fi
	if [ -n "$origin_pid" ] && kill -0 "$origin_pid" 2>/dev/null; then
		kill -TERM "$origin_pid"
		wait "$origin_pid" || true
	fi
	if [ -n "$WORK" ] && [ -d "$WORK" ]; then
		rm -rf -- "$WORK"
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# wait_ready PID SECONDS CURL-ARGS... retries curl until it succeeds, PID
# exits, or the overall deadline passes. Each probe is capped at one second, so
# a listener that accepts without responding cannot stall readiness.
# Every destination is a fixed loopback address, so every request bypasses any
# configured proxy (http_proxy, https_proxy, ALL_PROXY) with --noproxy '*'.
# A leading -q skips any user .curlrc, which could otherwise enable verbose
# output that echoes the admin Authorization header.
wait_ready() {
	local pid="$1" deadline=$((SECONDS + $2))
	shift 2
	while [ "$SECONDS" -lt "$deadline" ]; do
		if ! kill -0 "$pid" 2>/dev/null; then
			return 1
		fi
		if curl -q --noproxy '*' --max-time 1 "$@" 2>/dev/null; then
			return 0
		fi
		sleep 0.1
	done
	return 1
}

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
WORK="$(cd "$WORK" && pwd -P)"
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
# The origin writes its ready marker only after it owns the listening socket,
# so another server already answering on port 19002 cannot pass for it.
"$PYTHON" - "$ROOT/examples/first-run-demo/origin" "$WORK/origin.ready" \
	>"$WORK/origin.log" 2>&1 <<'PY' &
import functools, http.server, os, sys
directory, ready = sys.argv[1], sys.argv[2]
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=directory)
server = http.server.ThreadingHTTPServer(("127.0.0.1", 19002), handler)
with open(ready + ".tmp", "w") as marker:
    marker.write(str(os.getpid()))
os.replace(ready + ".tmp", ready)
server.serve_forever()
PY
origin_pid=$!
origin_deadline=$((SECONDS + 5))
while [ ! -e "$WORK/origin.ready" ] && kill -0 "$origin_pid" 2>/dev/null &&
	[ "$SECONDS" -lt "$origin_deadline" ]; do
	sleep 0.1
done
if [ ! -e "$WORK/origin.ready" ] ||
	! wait_ready "$origin_pid" $((origin_deadline - SECONDS + 1)) \
		--silent --fail http://127.0.0.1:19002/ -o /dev/null; then
	cat "$WORK/origin.log" >&2
	printf 'error: local origin did not start within 5 seconds; is port 19002 in use?\n' >&2
	exit 1
fi

JUL_DEMO_ADMIN_TOKEN="$token" "$JUL_BIN" serve \
	-config "$WORK/final.toml" \
	-effective-version-key-file "$WORK/effective-version.key" \
	>"$WORK/jul.log" 2>&1 &
jul_pid=$!
if ! wait_ready "$jul_pid" 10 --silent --fail --cacert "$WORK/demo.crt" \
	https://127.0.0.1:18443/ -o "$WORK/clean-body"; then
	cat "$WORK/jul.log" >&2
	printf 'error: Jul did not serve HTTPS within 10 seconds; are ports 18443 and 19091 free?\n' >&2
	exit 1
fi
if ! grep -q 'Response from the local demo origin' "$WORK/clean-body"; then
	printf 'error: the clean HTTPS request did not reach the local origin\n' >&2
	exit 1
fi

# Jul logs "admin listener started" only after it has bound the Console port.
# Until then another process may own 19091, so no credential is sent before it.
admin_deadline=$((SECONDS + 5))
until grep -q 'msg="admin listener started" addr=127.0.0.1:19091' "$WORK/jul.log"; do
	if grep -q 'msg="admin listener failed"' "$WORK/jul.log" ||
		! kill -0 "$jul_pid" 2>/dev/null || [ "$SECONDS" -ge "$admin_deadline" ]; then
		cat "$WORK/jul.log" >&2
		printf 'error: Jul did not bind the Console on 127.0.0.1:19091; is port 19091 in use?\n' >&2
		exit 1
	fi
	sleep 0.1
done

printf 'HTTPS clean request: 200 (verified with the demo certificate)\n'

status="$(curl -q --noproxy '*' --silent --show-error --max-time 5 --cacert "$WORK/demo.crt" \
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

printf 'Authorization: Bearer %s\n' "$token" > "$WORK/admin.headers"
if ! curl -q --noproxy '*' --silent --fail --max-time 5 -H "@$WORK/admin.headers" \
	"http://127.0.0.1:19091/api/v1/waf/events?event_id=$event_id" -o "$WORK/event.json"; then
	cat "$WORK/jul.log" >&2
	printf 'error: the Console admin API did not answer the event query\n' >&2
	exit 1
fi
if ! "$PYTHON" - "$WORK/event.json" "$event_id" <<'PY'
import json, sys
with open(sys.argv[1]) as response:
    events = json.load(response).get("events") or []
matches = [e for e in events if isinstance(e, dict) and e.get("event_id") == sys.argv[2]]
sys.exit(0 if len(matches) == 1
         and matches[0].get("outcome") == "interrupted_request"
         and matches[0].get("origin_reached") is False else 1)
PY
then
	printf 'error: the Console did not record event %s as an interrupted request that never reached the origin\n' "$event_id" >&2
	exit 1
fi
printf 'Console event: %s recorded as interrupted_request, origin not reached\n' "$event_id"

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
