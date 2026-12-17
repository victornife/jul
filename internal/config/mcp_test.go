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
