#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
# Guide-specific topology check for examples/compose-gateway. It builds Jul from
# source and does not verify any release package. It only creates and removes
# resources named after its own run.
set -euo pipefail
cd "$(dirname "$0")"

run="jul-compose-smoke-$$"
work="$(mktemp -d)"
export JUL_APPS_NETWORK="${run}-apps_default"
export JUL_IMAGE="${JUL_SMOKE_IMAGE:-${run}:local}"
export JUL_TLS_DIR="$work/generated/tls"
export JUL_HTTPS_PORT="${JUL_HTTPS_PORT:-18443}" JUL_ADMIN_PORT="${JUL_ADMIN_PORT:-19090}"
mirror="${JUL_DOCKERHUB_MIRROR:-docker.io}"
holder_image="$mirror/library/busybox:1.37@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"

apps() { docker compose -p "${run}-apps" -f apps.compose.yaml "$@"; }
gateway() { docker compose -p "${run}-gateway" -f compose.yaml --env-file "$work/generated/gateway.env" "$@"; }

cleanup() {
	status=$?
	if [ "$status" -ne 0 ]; then
		echo "--- gateway log ---" >&2
		gateway logs --tail 50 jul >&2 || true
	fi
	docker rm -f "${run}-ipholder" >/dev/null 2>&1 || true
	gateway down -v >/dev/null 2>&1 || true
	apps down -v >/dev/null 2>&1 || true
	[ -n "${JUL_SMOKE_IMAGE:-}" ] || docker image rm "$JUL_IMAGE" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT

step() { echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
expect() { [ "$2" = "$3" ] || fail "$1: got '$2', want '$3'"; }

ca="$work/generated/tls/ca.crt"
# get HOST prints the status code and leaves the body in $work/body.
get() {
	curl -sS --max-time 10 --cacert "$ca" --resolve "$1:$JUL_HTTPS_PORT:127.0.0.1" \
		-o "$work/body" -w '%{http_code}' "https://$1:$JUL_HTTPS_PORT/"
}
admin() {
	curl -sS --max-time 10 --cacert "$ca" -o "$work/body" -w '%{http_code}' "$@"
}
serving_version() {
	expect "status API" "$(admin -H "Authorization: Bearer $token" "https://127.0.0.1:$JUL_ADMIN_PORT/api/v1/status")" 200
	grep -o '"serving_version": *"[^"]*"' "$work/body"
}
container_ip() {
	docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(apps ps -q "$1")"
}

step "setup, apps, image and version key"
./setup.sh "$work/generated" >/dev/null
token="$(sed -n 's/^JUL_ADMIN_TOKEN=//p' "$work/generated/gateway.env")"
apps up -d --wait
[ -n "${JUL_SMOKE_IMAGE:-}" ] || gateway build -q
gateway run --rm --no-deps jul version-key init >/dev/null
gateway up -d --wait

step "routes"
for app in app-one app-two; do
	expect "$app status" "$(get "$app.localhost")" 200
	expect "$app body" "$(cat "$work/body")" "$app"
done
unknown="$(curl -sS --cacert "$ca" -H 'Host: unknown.example' -o /dev/null -w '%{http_code}' "https://localhost:$JUL_HTTPS_PORT/")"
expect "unknown host" "$unknown" 404

step "TLS trust and exposure"
if curl -sS --max-time 10 -o /dev/null "https://localhost:$JUL_HTTPS_PORT/" 2>/dev/null; then
	fail "the lab certificate was trusted without its CA"
fi
for app in app-one app-two; do
	expect "$app published ports" "$(docker port "$(apps ps -q "$app")")" ""
done
jul="$(gateway ps -q jul)"
expect "admin publication" "$(docker port "$jul" 9090)" "127.0.0.1:$JUL_ADMIN_PORT"
expect "healthz" "$(admin "https://127.0.0.1:$JUL_ADMIN_PORT/healthz")" 200
expect "readyz" "$(admin "https://127.0.0.1:$JUL_ADMIN_PORT/readyz")" 200
expect "status without token" "$(admin "https://127.0.0.1:$JUL_ADMIN_PORT/api/status")" 401
version="$(serving_version)"

step "application recreation with a new address"
before="$(container_ip app-one)"
apps rm -sf app-one >/dev/null
code="$(get app-one.localhost)"
case "$code" in 502 | 503 | 504) ;; *) fail "absent app returned $code" ;; esac
echo "app-one absent: HTTP $code"
expect "other app during outage" "$(get app-two.localhost)" 200
# Occupy the released address so the replacement must receive another one.
docker run -d --name "${run}-ipholder" --network "$JUL_APPS_NETWORK" "$holder_image" sleep 600 >/dev/null
apps up -d --wait app-one >/dev/null
after="$(container_ip app-one)"
[ "$before" != "$after" ] || fail "app-one kept address $before; the check proves nothing"
started=$SECONDS
until [ "$(get app-one.localhost)" = 200 ] && [ "$(cat "$work/body")" = app-one ]; do
	[ $((SECONDS - started)) -lt 60 ] || fail "app-one did not recover within 60s"
	sleep 1
done
echo "app-one recovered after $((SECONDS - started))s: $before -> $after"

step "gateway recreation"
docker cp "$jul:/var/log/jul/access.log" "$work/access.before"
gateway up -d --wait --force-recreate jul >/dev/null
jul_new="$(gateway ps -q jul)"
[ "$jul" != "$jul_new" ] || fail "gateway was not recreated"
expect "app-one after gateway recreation" "$(get app-one.localhost)" 200
expect "serving version" "$(serving_version)" "$version"
docker cp "$jul_new:/var/log/jul/access.log" "$work/access.after"
lines="$(wc -l <"$work/access.before")"
[ "$lines" -gt 0 ] || fail "no access log before recreation"
head -n "$lines" "$work/access.after" | cmp -s - "$work/access.before" || fail "access log was not preserved"

echo "PASS: compose gateway topology"
