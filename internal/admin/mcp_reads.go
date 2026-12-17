// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"jul/internal/adminapi"
	"jul/internal/rbac"
)

type mcpReadContextKey struct{}

type mcpReadBinding struct {
	server *Server
	role   rbac.Identity
}

// BindMCPRead pins the native policy generation and grants only permissions
// present in both that role and this access token.
func (s *Server) BindMCPRead(ctx context.Context, principal, role string, scopes []string) (context.Context, error) {
	snap := s.currentAuth()
	if snap.mode != authModeRBAC {
		return nil, rbac.ErrUnauthenticated
	}
	id, err := snap.policy.ExternalIdentity(principal, role, principal)
	if err != nil {
		return nil, err
	}
	binding := mcpReadBinding{server: s, role: id}
	granted := make([]rbac.Permission, 0, 3)
	for _, p := range []rbac.Permission{rbac.StatusRead, rbac.ObservabilityRead, rbac.CacheInspect} {
		if snap.policy.Authorize(id, p) && slices.Contains(scopes, string(p)) {
			granted = append(granted, p)
		}
	}
	id.Permissions = granted
	ctx = context.WithValue(ctx, adminRuntimeContextKey{}, snap)
	ctx = context.WithValue(ctx, mcpReadContextKey{}, binding)
	return rbac.WithIdentity(ctx, id), nil
}

func (s *Server) MCPAllows(ctx context.Context, permissions ...rbac.Permission) bool {
	if _, ok := s.currentMCPBinding(ctx); !ok {
		return false
	}
	id, ok := rbac.IdentityFromContext(ctx)
	return ok && hasMCPPermissions(id, permissions)
}

// MCPRoleAllows is for discovery and scope challenges only. Native reads must
// use MCPAllows, which also enforces the verified token's scopes.
func (s *Server) MCPRoleAllows(ctx context.Context, permissions ...rbac.Permission) bool {
	binding, ok := s.currentMCPBinding(ctx)
	return ok && hasMCPPermissions(binding.role, permissions)
}

func (s *Server) currentMCPBinding(ctx context.Context) (mcpReadBinding, bool) {
	binding, ok := ctx.Value(mcpReadContextKey{}).(mcpReadBinding)
	return binding, ok && binding.server == s && ctx.Err() == nil &&
		ctx.Value(adminRuntimeContextKey{}) == s.currentAuth()
}

func hasMCPPermissions(id rbac.Identity, permissions []rbac.Permission) bool {
	for _, p := range permissions {
		if !id.Has(p) {
			return false
		}
	}
	return true
}

func (s *Server) mcpCacheAccess(ctx context.Context) (allowed, isMCP bool) {
	binding, ok := ctx.Value(mcpReadContextKey{}).(mcpReadBinding)
	if !ok || binding.server != s {
		return false, false
	}
	return s.MCPAllows(ctx, rbac.CacheInspect), true
}

func (s *Server) MCPStatus(ctx context.Context) (adminapi.StatusResponse, error) {
	if !s.MCPAllows(ctx, rbac.StatusRead) {
		return adminapi.StatusResponse{}, rbac.ErrForbidden
	}
	return s.readV1Status(s.liveSnapshot()), nil
}

func (s *Server) MCPCapabilities(ctx context.Context) (adminapi.CapabilitiesResponse, error) {
	if !s.MCPAllows(ctx, rbac.StatusRead) {
		return adminapi.CapabilitiesResponse{}, rbac.ErrForbidden
	}
	return s.readV1Capabilities(), nil
}

func (s *Server) MCPDiagnose(ctx context.Context, req adminapi.DiagnoseRequest) (adminapi.Diagnosis, error) {
	scope, msg := normalizeDiagnoseScope(req)
	if msg != "" {
		return adminapi.Diagnosis{}, errors.New(msg)
	}
	evidence := rbac.ObservabilityRead
	if scope.Question == adminapi.DiagnosisQuestionCache {
		evidence = rbac.CacheInspect
	}
	if !s.MCPAllows(ctx, rbac.StatusRead, evidence) {
		return adminapi.Diagnosis{}, rbac.ErrForbidden
	}
	r := (&http.Request{}).WithContext(ctx)
	ctx, cancel := context.WithTimeout(ctx, diagnoseBudget)
	defer cancel()
	start := time.Now()
	d, _, err := s.diagnose(ctx, r, scope, req)
	if err == nil && !s.MCPAllows(r.Context(), rbac.StatusRead, evidence) {
		return adminapi.Diagnosis{}, rbac.ErrForbidden
	}
	d.Provenance.DurationMs = time.Since(start).Milliseconds()
	return d, err
}

func (s *Server) AuditMCP(ctx context.Context, operation, outcome string) {
	s.recordAudit((&http.Request{}).WithContext(ctx), operation, "mcp", outcome, "")
}
