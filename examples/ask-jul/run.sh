#!/usr/bin/env sh
# Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
# SPDX-License-Identifier: agpl
# Runs the Ask Jul example without a provider, credential or network access.
# Usage: examples/ask-jul/run.sh [path/to/jul]
# The binary must be built with the askjul tag, for example:
#   go build -tags askjul -o jul ./cmd/jul
set -eu

JUL=${1:-./jul}
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT INT TERM

if ! "$JUL" ask --help >/dev/null 2>&1; then
	echo "This jul binary does not include Ask Jul. Rebuild with: go build -tags askjul -o jul ./cmd/jul" >&2
	exit 1
fi

# Settings must be private to their owner; copies keep the committed files untouched.
cp "$HERE/provider.example.toml" "$WORK/provider.toml"
cp "$HERE/disabled.toml" "$WORK/disabled.toml"
chmod 600 "$WORK/provider.toml" "$WORK/disabled.toml"
unset JUL_ASK_JUL_CREDENTIAL || true

step() { printf '\n== %s\n' "$1"; }

step "1. Local help, no settings"
"$JUL" ask "How do I start and validate a first reverse proxy?"

step "2. Build question answered from this binary"
"$JUL" ask "Does this build include the NGINX importer?"

step "3. Provider settings parsed; without a terminal nothing is sent"
"$JUL" ask --settings "$WORK/provider.toml" "How do I validate a configuration with jul check?" </dev/null

step "4. Provider help switched off"
"$JUL" ask --settings "$WORK/disabled.toml" "How do I validate a configuration with jul check?"

printf '\nDone. No provider request was sent. Run "%s ask" in a terminal for a conversation.\n' "$JUL"
