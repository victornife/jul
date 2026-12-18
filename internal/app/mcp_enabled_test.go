// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package app

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/admin"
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

func TestMCPListenerLifecycle(t *testing.T) {
	_, cert, key, roots, _, _ := generateTestPKI(t, t.TempDir())
	addr := freePort(t)
	cfg := &config.MCPConfig{
		Enabled: true, Listen: addr, Resource: "https://" + addr + "/mcp",
		Issuer: "https://issuer.example", JWKSURL: "https://issuer.example/jwks",
		Cert: cert, Key: key,
	}
	target := admin.New(config.AdminConfig{Enabled: true}, nil, admin.Deps{})
	var running atomic.Bool
	stop, err := startMCP(cfg, target, http.DefaultClient, slog.New(slog.DiscardHandler), &running)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	resp, err := client.Get("https://" + addr + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !running.Load() {
		t.Fatalf("listener did not become ready: HTTP %d", resp.StatusCode)
	}
	stop()
}

func TestMCPListenerStartupFailsClosed(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dir := t.TempDir()
	_, cert, key, _, _, _ := generateTestPKI(t, dir)
	addr := listener.Addr().String()
	cfg := &config.Config{
		Admin: config.AdminConfig{Enabled: true, Listen: freePort(t), Token: "local-admin"},
		MCP: &config.MCPConfig{
			Enabled: true, Listen: addr, Resource: "https://" + addr + "/mcp",
			Issuer: "https://issuer.example", JWKSURL: "https://issuer.example/jwks",
			Cert: cert, Key: key,
			SubjectRoles: map[string]string{"operator": "admin"},
		},
		Servers: []config.ServerConfig{{
			Listen: freePort(t),
			Locations: []config.LocationConfig{{
				Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200,
			}},
		}},
	}
	cfg.Admin.RBAC.Enabled = true
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "jul.toml")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var output safeBuffer
	if code := Serve(ctx, nil, config.NewTOMLSource(path), cfg, "Jul", "test", WithLogOutput(&output)); code != 1 ||
		!strings.Contains(output.String(), "MCP listener failed to start") ||
		!strings.Contains(output.String(), "bind MCP listener") {
		t.Fatalf("wanted MCP startup failure, exit %d: %s", code, output.String())
	}
}
