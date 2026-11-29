// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

// remoteExtendedUsage writes the shared top-level command overview (including
// the remote /api/v1 surface and exit contract) to stderr for legacy callers.
func remoteExtendedUsage() {
	writeOverviewHelp(stderr)
}
