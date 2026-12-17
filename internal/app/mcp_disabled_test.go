// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !mcp

package app

import (
	"testing"

	"jul/internal/config"
)

func TestMCPRejectsEnabledListenerWithoutBuildTag(t *testing.T) {
	stop, err := startMCP(&config.MCPConfig{Enabled: true}, nil, nil, nil, nil)
	if err == nil || stop != nil {
		t.Fatal("an enabled MCP listener must fail closed in a build without MCP")
	}
}
