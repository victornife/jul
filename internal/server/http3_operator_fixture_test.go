// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build console && http3

package server_test

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"testing"
	"time"

	"jul/internal/admin"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/versionid"
)

func TestHTTP3OperatorRuntimeFixture(t *testing.T) {
	path := os.Getenv("JUL_H3_RUNTIME_FIXTURE_CONFIG")
	if path == "" {
		t.Skip("used by the browser fixture to close a real QUIC socket without a production fault hook")
	}
	src := config.NewTOMLSource(path)
	cfg, err := src.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) == 0 || cfg.Servers[0].HTTP3 == nil || !cfg.Servers[0].HTTP3.Enabled {
		t.Fatal("expected the first listener to be a QUIC fixture listener")
	}
	validateHTTP3FixtureLoopback(t, cfg.Admin.Listen)
	handlers := make(map[string]http.Handler, len(cfg.Servers))
	for _, v := range cfg.Servers {
		validateHTTP3FixtureLoopback(t, v.Listen)
		if len(v.Locations) != 1 {
			t.Fatalf("fixture listener %s needs one origin route", v.Listen)
		}
		target, err := url.Parse(v.Locations[0].ProxyPass)
		if err != nil || target.Scheme != "http" || target.User != nil {
			t.Fatalf("fixture listener %s needs a local HTTP origin", v.Listen)
		}
		validateHTTP3FixtureLoopback(t, target.Host)
		handlers[v.Listen] = httputil.NewSingleHostReverseProxy(target)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	versions, err := versionid.Load(os.Getenv("JUL_EFFECTIVE_VERSION_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(cfg, cfg, lifecycle.Fingerprint{}, log,
		func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
			return handlers, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, nil, nil
		}, nil, nil, versions)
	operator := admin.New(cfg.Admin, log, admin.Deps{
		Product: "Jul.IA", Version: "http3-fixture", HTTP3Compiled: true,
		LiveSnapshot: srv.LiveSnapshot, TryPinServingPublication: srv.TryPinServingPublication,
		EffectiveVersions: versions,
	})
	roles := make(map[string][]string, len(cfg.Admin.RBAC.Roles))
	for _, role := range cfg.Admin.RBAC.Roles {
		roles[role.Name] = role.Permissions
	}
	principals := make([]rbac.PrincipalDef, 0, len(cfg.Admin.RBAC.Principals))
	for _, principal := range cfg.Admin.RBAC.Principals {
		principals = append(principals, rbac.PrincipalDef{
			Name: principal.Name, Role: principal.Role, Token: principal.Token,
			Disabled: principal.Disabled, ExpiresAt: principal.ExpiresAt,
		})
	}
	policy, err := rbac.Build(cfg.Admin.RBAC.Enabled, cfg.Admin.RBAC.DefaultRole, roles, principals, cfg.Admin.Token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	operator.UpdatePolicy(policy)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ready := make(chan struct{})
	srv.OnInitialGenerationReady = func() { close(ready) }
	exit := make(chan error, 2)
	go func() { exit <- srv.Run(ctx, nil, redact.EmptyState()) }()
	select {
	case <-ready:
	case err := <-exit:
		t.Fatalf("serving listener failed to activate: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("serving listener activation timed out")
	}
	go func() { exit <- operator.Run(ctx) }()
	actions := make(chan error, 1)
	go func() {
		input := bufio.NewScanner(os.Stdin)
		for input.Scan() {
			if input.Text() != "close-quic" {
				actions <- fmt.Errorf("unexpected fixture action")
				return
			}
			if err := server.CloseFixtureQUICSocket(srv, cfg.Servers[0].Listen); err != nil {
				actions <- err
				return
			}
		}
		actions <- input.Err()
	}()
	select {
	case err := <-exit:
		t.Fatalf("fixture listener exited before shutdown: %v", err)
	case err := <-actions:
		if err != nil {
			t.Fatal(err)
		}
	case <-t.Context().Done():
		t.Fatal("fixture did not receive shutdown")
	}
	stop()
	for range 2 {
		if err := <-exit; err != nil {
			t.Error(err)
		}
	}
}

func validateHTTP3FixtureLoopback(t *testing.T, listen string) {
	t.Helper()
	host, port, err := net.SplitHostPort(listen)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !ip.IsLoopback() || port == "" || port == "0" {
		t.Fatalf("expected a reserved fixture loopback address")
	}
}
