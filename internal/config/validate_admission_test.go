// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"strings"
	"testing"
)

func validAdmissionConfig() *Config {
	return &Config{
		Servers: []ServerConfig{{
			TLS: &TLSConfig{
				Enabled: true,
				ClientAuth: &ClientAuthConfig{
					Mode:   "request",
					CAFile: "client-ca.pem",
				},
			},
			Locations: []LocationConfig{{AdmissionPolicy: "edge"}},
		}},
		AdmissionPolicies: map[string]AdmissionPolicyConfig{
			"edge": {
				MaxCallers: 128,
				Classes: map[string]AdmissionClassConfig{
					"public": {
						Attempts:           QuotaLimitConfig{Rate: 100, Burst: 200},
						PerCallerAttempts:  &QuotaLimitConfig{Rate: 10, Burst: 20},
						MaxActive:          8,
						MaxActivePerCaller: 2,
					},
					"ingress": {
						Attempts:  QuotaLimitConfig{Rate: 20, Burst: 40},
						MaxActive: 4,
					},
				},
				Certificates: []AdmissionCertificateMatch{{
					SHA256: strings.Repeat("a", 64),
					Class:  "ingress",
				}},
			},
		},
	}
}

func admissionValidationErrors(c *Config) string {
	var messages []string
	for _, err := range validateAdmissionPolicies(c) {
		messages = append(messages, err.Error())
	}
	return strings.Join(messages, "\n")
}

func TestAdmissionPolicyValidationUsesListenerClientAuth(t *testing.T) {
	cfg := validAdmissionConfig()
	cfg.Servers[0].Listen = ":8443"
	sibling := ServerConfig{Listen: ":8443", Locations: cfg.Servers[0].Locations}
	cfg.Servers[0].Locations = nil
	cfg.Servers = append(cfg.Servers, sibling)
	if got := admissionValidationErrors(cfg); got != "" {
		t.Fatalf("shared listener rejected: %s", got)
	}
	cfg.Servers[0].Listen = ":9443"
	if got := admissionValidationErrors(cfg); !strings.Contains(got, "TLS listener with client_auth") {
		t.Fatalf("different listener accepted: %s", got)
	}
}

func TestAdmissionPolicyValidationCallerStoreLimit(t *testing.T) {
	cfg := validAdmissionConfig()
	policy := cfg.AdmissionPolicies["edge"]
	policy.MaxCallers = 4096
	for i := 0; i < 2; i++ {
		name := fmt.Sprintf("protected%d", i)
		policy.Classes[name] = AdmissionClassConfig{Attempts: QuotaLimitConfig{Rate: 1, Burst: 1}, MaxActive: 1}
		policy.Certificates = append(policy.Certificates, AdmissionCertificateMatch{
			SHA256: fmt.Sprintf("%064x", i+1), Class: name,
		})
	}
	cfg.AdmissionPolicies["edge"] = policy
	if got := admissionValidationErrors(cfg); got != "" {
		t.Fatalf("four full caller stores rejected: %s", got)
	}
	policy.Classes["extra"] = AdmissionClassConfig{Attempts: QuotaLimitConfig{Rate: 1, Burst: 1}, MaxActive: 1}
	policy.Certificates = append(policy.Certificates, AdmissionCertificateMatch{SHA256: fmt.Sprintf("%064x", 3), Class: "extra"})
	cfg.AdmissionPolicies["edge"] = policy
	if got := admissionValidationErrors(cfg); !strings.Contains(got, "caller stores across classes are limited to 16384 entries") {
		t.Fatalf("five full caller stores were not rejected: %s", got)
	}
}

func TestAdmissionPolicyValidation(t *testing.T) {
	if got := admissionValidationErrors(validAdmissionConfig()); got != "" {
		t.Fatalf("valid admission config rejected: %s", got)
	}

	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{
			name: "unknown route policy",
			edit: func(c *Config) { c.Servers[0].Locations[0].AdmissionPolicy = "missing" },
			want: "unknown policy",
		},
		{
			name: "missing public allocation",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				delete(p.Classes, "public")
				c.AdmissionPolicies["edge"] = p
			},
			want: "public fallback",
		},
		{
			name: "certificate mapping on plaintext listener",
			edit: func(c *Config) { c.Servers[0].TLS = nil },
			want: "TLS listener with client_auth",
		},
		{
			name: "invalid fingerprint",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				p.Certificates[0].SHA256 = "not-a-fingerprint"
				c.AdmissionPolicies["edge"] = p
			},
			want: "lowercase 64-character",
		},
		{
			name: "public class cannot be certificate selected",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				p.Certificates[0].Class = "public"
				c.AdmissionPolicies["edge"] = p
			},
			want: "non-public class",
		},
		{
			name: "unmapped protected class",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				p.Certificates = nil
				c.AdmissionPolicies["edge"] = p
			},
			want: "no authorized certificate mapping",
		},
		{
			name: "class reservation exceeds ceiling",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				public := p.Classes["public"]
				public.MaxActive = maxAdmissionActive
				p.Classes["public"] = public
				c.AdmissionPolicies["edge"] = p
			},
			want: "total class reservations exceed",
		},
		{
			name: "attempt allocations exceed aggregate ceiling",
			edit: func(c *Config) {
				p := c.AdmissionPolicies["edge"]
				public := p.Classes["public"]
				public.Attempts = QuotaLimitConfig{Rate: maxQuotaRate, Burst: maxQuotaRate}
				p.Classes["public"] = public
				c.AdmissionPolicies["edge"] = p
			},
			want: "total class attempt allocations exceed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validAdmissionConfig()
			tt.edit(cfg)
			if got := admissionValidationErrors(cfg); !strings.Contains(got, tt.want) {
				t.Fatalf("validation errors %q do not contain %q", got, tt.want)
			}
		})
	}
}

func TestAdmissionPolicyValidationBoundsAndMappings(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{
			name: "policy count",
			edit: func(c *Config) {
				for i := 0; i < maxAdmissionPolicies; i++ {
					c.AdmissionPolicies[fmt.Sprintf("extra%d", i)] = c.AdmissionPolicies["edge"]
				}
			},
			want: "at most 8 policies",
		},
		{
			name: "invalid policy name",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				delete(c.AdmissionPolicies, "edge")
				c.AdmissionPolicies["bad.name"] = policy
			},
			want: "name must be 1..64 ASCII",
		},
		{
			name: "caller bound",
			edit: func(c *Config) { c.AdmissionPolicies["edge"] = AdmissionPolicyConfig{MaxCallers: 0} },
			want: "max_callers: must be between",
		},
		{
			name: "empty classes",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Classes = nil
				c.AdmissionPolicies["edge"] = policy
			},
			want: "at least one class",
		},
		{
			name: "class count",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				for i := 0; i < maxAdmissionClasses-1; i++ {
					policy.Classes[fmt.Sprintf("extra%d", i)] = AdmissionClassConfig{
						Attempts:  QuotaLimitConfig{Rate: 1, Burst: 1},
						MaxActive: 1,
					}
				}
				c.AdmissionPolicies["edge"] = policy
			},
			want: "at most 8 classes",
		},
		{
			name: "invalid class name",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Classes["bad.class"] = AdmissionClassConfig{
					Attempts:  QuotaLimitConfig{Rate: 1, Burst: 1},
					MaxActive: 1,
				}
				c.AdmissionPolicies["edge"] = policy
			},
			want: "invalid class name",
		},
		{
			name: "invalid attempt limit",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				class := policy.Classes["public"]
				class.Attempts.Rate = 0
				policy.Classes["public"] = class
				c.AdmissionPolicies["edge"] = policy
			},
			want: "attempts: rate and burst",
		},
		{
			name: "per-caller attempt limit",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				class := policy.Classes["public"]
				class.PerCallerAttempts = &QuotaLimitConfig{Rate: 101, Burst: 20}
				policy.Classes["public"] = class
				c.AdmissionPolicies["edge"] = policy
			},
			want: "cannot exceed the class attempts limit",
		},
		{
			name: "active limit lower bound",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				class := policy.Classes["public"]
				class.MaxActive = 0
				policy.Classes["public"] = class
				c.AdmissionPolicies["edge"] = policy
			},
			want: "max_active: must be between",
		},
		{
			name: "active aggregate bound",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				class := policy.Classes["public"]
				class.MaxActive = maxAdmissionActive
				policy.Classes["public"] = class
				c.AdmissionPolicies["edge"] = policy
			},
			want: "total class reservations exceed",
		},
		{
			name: "per-caller active bound",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				class := policy.Classes["public"]
				class.MaxActivePerCaller = class.MaxActive + 1
				policy.Classes["public"] = class
				c.AdmissionPolicies["edge"] = policy
			},
			want: "max_active_per_caller",
		},
		{
			name: "certificate count",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Certificates = make([]AdmissionCertificateMatch, maxAdmissionCertificates+1)
				c.AdmissionPolicies["edge"] = policy
			},
			want: "at most 256 mappings",
		},
		{
			name: "non-hex fingerprint",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Certificates[0].SHA256 = strings.Repeat("z", 64)
				c.AdmissionPolicies["edge"] = policy
			},
			want: "must be hexadecimal",
		},
		{
			name: "duplicate fingerprint",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Certificates = append(policy.Certificates, policy.Certificates[0])
				c.AdmissionPolicies["edge"] = policy
			},
			want: "fingerprint is already assigned",
		},
		{
			name: "certificate names unknown class",
			edit: func(c *Config) {
				policy := c.AdmissionPolicies["edge"]
				policy.Certificates[0].Class = "missing"
				c.AdmissionPolicies["edge"] = policy
			},
			want: "unknown class",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validAdmissionConfig()
			tt.edit(cfg)
			if got := admissionValidationErrors(cfg); !strings.Contains(got, tt.want) {
				t.Fatalf("validation errors %q do not contain %q", got, tt.want)
			}
		})
	}
}
