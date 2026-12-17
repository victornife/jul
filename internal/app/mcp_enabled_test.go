// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package app

import (
	"net"
	"sync/atomic"
	"testing"

	"jul/internal/config"
)

func TestDisabledMCPDoesNotBind(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var running atomic.Bool
	stop, err := startMCP(&config.MCPConfig{Listen: listener.Addr().String()}, nil, nil, nil, &running)
	if err != nil {
		t.Fatalf("disabled MCP attempted to start: %v", err)
	}
	stop()
	if running.Load() {
		t.Fatal("disabled MCP reported as running")
	}
}
