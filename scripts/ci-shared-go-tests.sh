#!/usr/bin/env bash
# Report whether the primary CI tests cover this specialist checkout.
set -euo pipefail

reuse=false
# Manual runs and other target branches keep their standalone suites.
if [[ "${GITHUB_EVENT_NAME:-}" == pull_request ]]; then
	case "${GITHUB_BASE_REF:-}" in
		main|feat/diagnose-http3|feat/diagnose-waf-verification)
			# Some specialist jobs check out the PR head instead of the merge ref.
			# Compare the immutable event SHA's tree, or keep the local suite if
			# the merge revision cannot be fetched or has different contents.
			if git rev-parse --verify --quiet "${GITHUB_SHA}^{tree}" >/dev/null ||
				git fetch --no-tags origin "$GITHUB_SHA"; then
				shared_tree="$(git rev-parse --verify "${GITHUB_SHA}^{tree}")"
				local_tree="$(git rev-parse --verify 'HEAD^{tree}')"
				if [[ "$shared_tree" == "$local_tree" ]]; then
					reuse=true
				fi
			fi
			;;
	esac
fi

echo "reuse=$reuse" >> "$GITHUB_OUTPUT"
if [[ "$reuse" == true ]]; then
	echo "Primary CI runs the equivalent Go suites for this source tree."
else
	echo "Running the specialist's standalone Go suites."
fi
