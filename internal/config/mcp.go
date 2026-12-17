// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"jul/internal/rbac"
)

type MCPConfig struct {
	// Enabled starts the dedicated HTTPS MCP listener.
	Enabled bool `toml:"enabled"`
	// Listen binds the MCP listener. Defaults to 127.0.0.1:9443.
	Listen string `toml:"listen,omitempty"`
	// Resource is the canonical HTTPS /mcp URL and token audience.
	Resource string `toml:"resource"`
	// Issuer is the exact trusted OAuth authorization-server issuer.
	Issuer string `toml:"issuer"`
	// JWKSURL is the trusted issuer's HTTPS signing-key endpoint.
	JWKSURL string `toml:"jwks_url"`
	// Cert is the PEM certificate chain file for the MCP listener.
	Cert string `toml:"cert"`
	// Key is the PEM private key file for the MCP listener.
	Key string `toml:"key"`
	// AllowedOrigins permits the listed exact HTTPS origins when Origin is supplied.
	AllowedOrigins []string `toml:"allowed_origins,omitempty"`
	// AllowDiagnose opts the deployment into read-only request diagnosis.
	AllowDiagnose bool `toml:"allow_diagnose"`
	// SubjectRoles explicitly maps issuer subject identifiers to native RBAC roles.
	SubjectRoles map[string]string `toml:"subject_roles"`
}

func (c MCPConfig) ListenAddress() string {
	if c.Listen == "" {
		return "127.0.0.1:9443"
	}
	return c.Listen
}

func mcpHTTPSURL(value string) (*url.URL, bool) {
	u, err := url.Parse(value)
	return u, err == nil && len(value) <= 2048 && u.Scheme == "https" &&
		u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery &&
		!strings.Contains(value, "#")
}

func validateMCP(c *Config) (errs []error) {
	m := c.MCP
	if m == nil || !m.Enabled {
		return nil
	}
	bad := func(msg string) { errs = append(errs, fmt.Errorf("[mcp] %s", msg)) }
	if !mcpCompiled {
		bad("enabled listener requires an MCP-enabled build")
	}
	if !c.Admin.Enabled || !c.Admin.RBAC.Enabled {
		bad("requires [admin] and [admin.rbac] enabled for native reads and auditing")
	}
	_, port, err := net.SplitHostPort(m.ListenAddress())
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || number == 0 {
		bad("listen must be a host and nonzero numeric port")
	}
	if u, ok := mcpHTTPSURL(m.Resource); !ok || u.EscapedPath() != "/mcp" {
		bad("resource must be an HTTPS URL ending in /mcp")
	}
	if _, ok := mcpHTTPSURL(m.Issuer); !ok {
		bad("issuer must be an HTTPS URL")
	}
	if _, ok := mcpHTTPSURL(m.JWKSURL); !ok {
		bad("jwks_url must be an HTTPS URL")
	}
	if strings.TrimSpace(m.Cert) == "" || strings.TrimSpace(m.Key) == "" {
		bad("cert and key are required, including on loopback")
	}
	for _, origin := range m.AllowedOrigins {
		if u, ok := mcpHTTPSURL(origin); !ok || u.Path != "" {
			bad("allowed_origins must contain exact HTTPS origins without a path")
			break
		}
	}
	if len(m.SubjectRoles) == 0 {
		bad("subject_roles must explicitly map at least one subject")
	}
	for sub, role := range m.SubjectRoles {
		if strings.TrimSpace(sub) == "" || len(sub) > 255 || strings.TrimSpace(role) == "" {
			bad("subject_roles requires nonempty subjects and role names")
			break
		}
		known := rbac.IsPredefined(role)
		for _, definition := range c.Admin.RBAC.Roles {
			known = known || definition.Name == role
		}
		if !known {
			bad("subject_roles refers to an unknown native RBAC role")
			break
		}
	}
	return errs
}
