#!/usr/bin/env bash
# Soak reproduction smoke test (JUL-AUD-003).
#
# docs/soak-evidence.md publishes exact reproduction commands so a soak run can
# be repeated rather than taken on faith. A stale command in that document is
# worse than no command at all — it fails silently until someone actually tries
# to run a 24-hour soak from it. This script runs the #287 resilience-soak
# reproduction (the currently open, actively-relied-upon one) at a trivial
# duration and asserts every step succeeds.
#
# Usage:
#   scripts/soak-repro-smoke.sh
#   SMOKE_DURATION=5s scripts/soak-repro-smoke.sh
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

FULL_TAGS="${FULL_TAGS:-brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf}"
DURATION="${SMOKE_DURATION:-2s}"

WORKDIR="$(mktemp -d "${TMPDIR:-/tmp}/jul-soak-repro-smoke.XXXXXX")"
PIDS=()

cleanup() {
	local pid
	for pid in "${PIDS[@]:-}"; do
		[ -n "$pid" ] && kill "$pid" >/dev/null 2>&1 || true
	done
	wait 2>/dev/null || true
	rm -rf "$WORKDIR"
}
trap cleanup EXIT

echo "== building full-tag jul binary"
go build -tags "$FULL_TAGS" -o "$WORKDIR/jul" ./cmd/jul

export JUL_EFFECTIVE_VERSION_KEY_FILE="$WORKDIR/private/effective-version.key"
"$WORKDIR/jul" version-key init >/dev/null

# Build helpers instead of `go run`: killing `go run` does not kill the child
# it execs, which left backends holding :8081/:8082 after the smoke exited.
go build -o "$WORKDIR/burn-in-backend" scripts/burn-in-backend.go
go build -o "$WORKDIR/stream-echo" scripts/stream-echo.go
go build -o "$WORKDIR/soak-scrape" scripts/soak-scrape.go

echo "== starting backend :8081"
"$WORKDIR/burn-in-backend" -port 8081 >"$WORKDIR/backend-8081.log" 2>&1 &
PIDS+=("$!")
echo "== starting backend :8082"
"$WORKDIR/burn-in-backend" -port 8082 >"$WORKDIR/backend-8082.log" 2>&1 &
PIDS+=("$!")
echo "== starting TCP echo :55432"
"$WORKDIR/stream-echo" -port 55432 >"$WORKDIR/echo.log" 2>&1 &
PIDS+=("$!")

sleep 2

echo "== starting jul -config scripts/burn-in/burn-in-resilience.toml"
"$WORKDIR/jul" -config scripts/burn-in/burn-in-resilience.toml >"$WORKDIR/jul.log" 2>&1 &
JUL_PID="$!"
PIDS+=("$JUL_PID")

sleep 2
if ! kill -0 "$JUL_PID" 2>/dev/null; then
	echo "jul failed to start; log:" >&2
	cat "$WORKDIR/jul.log" >&2
	exit 1
fi

echo "== retained metrics collector (#422)"
SOAK_SCRAPE_BEARER=burnintoken "$WORKDIR/soak-scrape" -url http://127.0.0.1:9090/metrics \
	-out "$WORKDIR/metrics" -interval 1s -label smoke=1 >"$WORKDIR/scrape.log" 2>&1 &
SCRAPE_PID="$!"
PIDS+=("$SCRAPE_PID")

echo "== HTTP admission/resilience load (${DURATION})"
go run scripts/burn-in-load.go -duration "$DURATION" -workers 4 \
	-health "http://127.0.0.1:8080/bounded/" \
	-out "$WORKDIR/pprof"

echo "== L4 TCP stream load (${DURATION})"
go run scripts/burn-in-stream-load.go -duration "$DURATION" -workers 4 \
	-target 127.0.0.1:15432

kill -TERM "$SCRAPE_PID"
wait "$SCRAPE_PID" || true
python3 - "$WORKDIR/metrics/metrics-manifest.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
assert m["ok"] >= 2 and m["series"] > 10 and len(m["sha256"]) == 64, m
print(f"soak-scrape: {m['ok']} samples, {m['series']} series, sha256 {m['sha256'][:12]}")
PY
# Drain the complete summary: grep -q can close the pipe after its first
# match and turn an otherwise successful producer into SIGPIPE (exit 141).
"$WORKDIR/soak-scrape" -summarize "$WORKDIR/metrics" | grep 'process_open_fds' >/dev/null

echo "soak-repro-smoke: the documented #287 resilience-soak reproduction runs end to end"
