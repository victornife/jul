// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package admin

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/rbac"
)

func TestMCPReadsDoNotRetainPermissionsAcrossPolicyChanges(t *testing.T) {
	cfg := config.AdminConfig{Enabled: true, Token: "local-admin"}
	cfg.RBAC.Enabled = true
	s := New(cfg, nil, Deps{})
	policy, err := rbac.Build(true, "admin", nil, nil, cfg.Token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	if _, err := s.BindMCPRead(t.Context(), "mcp:operator", "missing", nil); err == nil {
		t.Fatal("expected a missing native role to be rejected")
	}
	bound, err := s.BindMCPRead(t.Context(), "mcp:operator", "admin", []string{"status:read", "cache:inspect"})
	if err != nil {
		t.Fatal(err)
	}
	req := (&http.Request{}).WithContext(bound)
	if state, _ := s.cacheDecisionAccess(req); state != diagnose.CacheRead {
		t.Fatalf("bound cache read state = %v, want access", state)
	}
	s.UpdatePolicy(policy)
	if state, _ := s.cacheDecisionAccess(req); state != diagnose.CacheDenied {
		t.Fatalf("stale cache read state = %v, want denial", state)
	}
	if _, err := s.MCPStatus(bound); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("stale status read returned %v, want forbidden", err)
	}
	if _, err := s.MCPCapabilities(bound); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("stale capabilities read returned %v, want forbidden", err)
	}
	if _, err := s.MCPDiagnose(bound, adminapi.DiagnoseRequest{Host: "demo.example", Path: "/"}); !errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("stale diagnosis returned %v, want forbidden", err)
	}
	if _, err := s.MCPDiagnose(bound, adminapi.DiagnoseRequest{Host: "demo.example", Path: "/?secret=fixture"}); err == nil || errors.Is(err, rbac.ErrForbidden) {
		t.Fatalf("invalid diagnosis scope returned %v, want a scope validation error", err)
	}
}
