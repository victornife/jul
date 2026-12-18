#!/bin/sh
# Compatibility wrapper for the repository-managed pre-commit hook.
#
# Prefer:
#   git config core.hooksPath .githooks
#
# Legacy copy installation remains supported:
#   cp scripts/pre-commit-hook.sh .git/hooks/pre-commit
set -eu

root=$(git rev-parse --show-toplevel)
exec sh "$root/.githooks/pre-commit" "$@"
