// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import "jul/internal/docscorpus"

func currentBuildIdentity() buildIdentity {
	identity := docscorpus.CurrentBuildIdentity("Jul.IA")
	return identity
}
