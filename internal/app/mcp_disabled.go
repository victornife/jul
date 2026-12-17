// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !mcp

package app

import (
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"

	"jul/internal/admin"
	"jul/internal/config"
)

func startMCP(cfg *config.MCPConfig, _ *admin.Server, _ *http.Client, _ *slog.Logger, _ *atomic.Bool) (func(), error) {
	if cfg != nil && cfg.Enabled {
		return nil, errors.New("MCP listener requires an MCP-enabled build")
	}
	return func() {}, nil
}
