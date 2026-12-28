#!/usr/bin/env bash
# Run a Darwin profile and qualify the packaged binary on the native runner.
set -euo pipefail

profile=$1
tags=$2

go build -tags "$tags" ./...
go test -tags "$tags" ./...

arch="$(go env GOARCH)"
source_ref="$(git rev-parse --verify HEAD)"
name="jul_ci-smoke_darwin_${arch}_${profile}"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
staged="$work/stage/$name"
mkdir -p "$staged/docs/assets"
CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X jul/internal/buildmeta.Version=ci-smoke" \
    -tags "$tags" -o "$staged/jul" ./cmd/jul
cp README.md GOVERNANCE.md SECURITY.md LICENSE server.toml "$staged/"
cp docs/effective-versions.md docs/getting-started.md "$staged/docs/"
python scripts/package-readme.py "$staged/README.md" "$source_ref" "$staged/docs/getting-started.md"
cp docs/assets/logo.png docs/assets/jul-demo-preview.png docs/assets/jul-demo.webm "$staged/docs/assets/"
archive="$work/$name.tar.gz"
tar -C "$work/stage" -czf "$archive" "$name"
python scripts/verify-release-packages.py --staged-archive "$archive" --source-ref "$source_ref"
shasum -a 256 "$archive" | awk '{print $1}' > "$archive.sha256"
unpack="$work/unpacked"
mkdir -p "$unpack"
tar -xzf "$archive" -C "$unpack"
python3 scripts/macos-package-first-run.py "$unpack/$name" "$archive" "$archive.sha256"
