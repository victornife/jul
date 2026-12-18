// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"errors"
	"strings"
	"testing"
)

func TestMCPConfigRequiresExplicitSecureDeployment(t *testing.T) {
	c := &Config{MCP: &MCPConfig{
		Enabled: true, Resource: "https://jul.example/mcp", Issuer: "https://auth.example",
		JWKSURL: "https://auth.example/jwks", Cert: "mcp.crt", Key: "mcp.key",
		SubjectRoles: map[string]string{"operator": "viewer"},
	}}
	c.Admin.Enabled, c.Admin.RBAC.Enabled = true, true
	err := errors.Join(validateMCP(c)...)
	if mcpCompiled && err != nil || !mcpCompiled && (err == nil || !strings.Contains(err.Error(), "MCP-enabled build")) {
		t.Fatalf("valid deployment for compiled=%t: %v", mcpCompiled, err)
	}
	c.Admin.RBAC.Enabled = false
	c.MCP.Resource = "http://jul.example/mcp"
	c.MCP.AllowedOrigins = []string{"https://ide.example/path"}
	c.MCP.SubjectRoles["operator"] = "not-a-native-role"
	err = errors.Join(validateMCP(c)...)
	for _, want := range []string{"admin.rbac", "HTTPS URL ending in /mcp", "exact HTTPS origins", "unknown native RBAC role"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	c.MCP.Enabled = false
	if err := errors.Join(validateMCP(c)...); err != nil {
		t.Fatalf("disabled configuration blocked startup: %v", err)
	}
}

func TestMCPConfigRejectsInvalidListenerSettings(t *testing.T) {
	tests := []struct {
		name, diagnostic string
		change           func(*MCPConfig)
	}{
		{"ephemeral port", "nonzero numeric port", func(m *MCPConfig) { m.Listen = "127.0.0.1:0" }},
		{"issuer with a query", "issuer must be an HTTPS URL", func(m *MCPConfig) { m.Issuer += "?tenant=one" }},
		{"insecure JWKS", "jwks_url must be an HTTPS URL", func(m *MCPConfig) { m.JWKSURL = "http://auth.example/jwks" }},
		{"missing key", "cert and key are required", func(m *MCPConfig) { m.Key = "" }},
		{"no subject mapping", "explicitly map at least one subject", func(m *MCPConfig) { m.SubjectRoles = nil }},
		{"empty subject", "nonempty subjects and role names", func(m *MCPConfig) { m.SubjectRoles = map[string]string{"": "viewer"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{MCP: &MCPConfig{
				Enabled: true, Listen: "127.0.0.1:9443", Resource: "https://jul.example/mcp",
				Issuer: "https://auth.example", JWKSURL: "https://auth.example/jwks",
				Cert: "mcp.crt", Key: "mcp.key", SubjectRoles: map[string]string{"operator": "viewer"},
			}}
			cfg.Admin.Enabled, cfg.Admin.RBAC.Enabled = true, true
			tt.change(cfg.MCP)
			if err := errors.Join(validateMCP(cfg)...); err == nil || !strings.Contains(err.Error(), tt.diagnostic) {
				t.Fatalf("wanted %q, got %v", tt.diagnostic, err)
			}
		})
	}
}
