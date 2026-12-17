// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"jul/internal/admin"
	"jul/internal/config"
	"jul/internal/mcpserver"
)

func startMCP(cfg *config.MCPConfig, target *admin.Server, jwksClient *http.Client, log *slog.Logger, running *atomic.Bool) (func(), error) {
	if cfg == nil || !cfg.Enabled {
		return func() {}, nil
	}
	srv, listener, err := mcpserver.ListenHTTPS(*cfg, target, jwksClient)
	if err != nil {
		return nil, err
	}
	running.Store(true)
	go func() {
		defer running.Store(false)
		log.Info("MCP HTTPS listener started", "addr", listener.Addr())
		if err := srv.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("MCP listener failed", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Warn("MCP listener did not drain before shutdown", "error", err)
			if err := srv.Close(); err != nil {
				log.Warn("MCP listener close failed", "error", err)
			}
		}
	}, nil
}
