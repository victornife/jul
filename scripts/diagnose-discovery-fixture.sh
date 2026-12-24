#!/usr/bin/env bash
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
set -euo pipefail
cd "$(dirname "$0")/.."

dir="$(mktemp -d)"
trap 'rm -f -- "$dir/jul" "$dir/jul-dns" "$dir/jul-lean" "$dir/dns" "$dir/overlay.json"; rmdir -- "$dir"' EXIT
python3 -c 'import json, pathlib; print(json.dumps({"Replace": {
    str(pathlib.Path("cmd/jul/fixture_discovery_resolver.go").resolve()):
    str(pathlib.Path("testdata/discovery-fixture/resolver_test.go").resolve())}}))' > "$dir/overlay.json"
coverage=()
dns_coverage=()
if [[ -n "${GOCOVERDIR:-}" ]]; then
  coverage=(-cover -coverpkg jul/cmd/jul,jul/internal/admin,jul/internal/adminapi,jul/internal/app,jul/internal/server,jul/internal/upstream)
  dns_coverage=(-cover)
fi
# Go's cover tool does not instrument a main package with an overlay-only file.
# Keep the resolver overlay isolated to DNS; measure HTTP workers and CLI normally.
go build -tags 'console consul kubernetes' -overlay "$dir/overlay.json" -o "$dir/jul-dns" ./cmd/jul
go build -tags 'console consul kubernetes' "${coverage[@]}" -o "$dir/jul" ./cmd/jul
go build -tags console "${coverage[@]}" -o "$dir/jul-lean" ./cmd/jul
go build "${dns_coverage[@]}" -o "$dir/dns" scripts/fault-dnsd.go
JUL_DISCOVERY_CONSOLE_BIN="$dir/jul" JUL_DISCOVERY_DNS_CONSOLE_BIN="$dir/jul-dns" \
  JUL_DISCOVERY_LEAN_BIN="$dir/jul-lean" JUL_DISCOVERY_DNS_BIN="$dir/dns" \
  pnpm --dir internal/admin/ui exec playwright test --project=discovery-real-server "$@"
