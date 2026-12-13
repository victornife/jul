// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !askjul

package main

import (
	"fmt"
)

func cmdAskJul(args []string) int {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "-help") {
		return cmdHelp([]string{"ask"})
	}
	fmt.Fprintln(stderr, "Ask Jul is not available in this build. Use jul help, jul check, or jul capabilities.")
	return 1
}
