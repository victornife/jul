// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !mcp

package main

import "fmt"

func cmdMCP(args []string) int {
	fs, _, _, _ := newMCPFlagSet()
	if code, ok := parseCommandFlags(fs, "mcp", args); !ok {
		return code
	}
	fmt.Fprintln(stderr, "MCP requires a Jul binary built with the mcp tag.")
	return 1
}
