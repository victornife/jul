// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"strings"
	"testing"
)

func TestAgentTrafficConfigBoundaries(t *testing.T) {
	for _, test := range []struct {
		name   string
		policy AgentTrafficPolicy
		change func(*Config, *LocationConfig)
		want   string
	}{
		{name: "unknown mode", policy: AgentTrafficPolicy{Mode: "block"}, want: "mode must be observe or enforce"},
		{name: "unknown attachment", change: func(c *Config, r *LocationConfig) { r.AgentTraffic = "missing" }, want: "unknown agent_traffic policy"},
		{name: "unguarded refresh", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "https://agent.example/keys", Refresh: true}}}, want: "requires enabled guarded egress"},
		{name: "malformed local key", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "https://agent.example/keys", PublicKeys: []string{"not-an-ed25519-key"}}}}, want: "unpadded base64url"},
		{name: "noncanonical CIDR", policy: AgentTrafficPolicy{Networks: []AgentTrafficNetwork{{CIDR: "192.0.2.1/24"}}}, want: "canonical IPv4 or IPv6"},
		{name: "unsupported feed", policy: AgentTrafficPolicy{Feeds: []AgentTrafficFeed{{URL: "https://network.example/cidr", Format: "raw"}}}, want: "feed format"},
		{name: "missing ASN information", policy: AgentTrafficPolicy{Feeds: []AgentTrafficFeed{{URL: "https://network.example/cidr", Format: "aws", ASNs: []uint32{64500}}}}, want: "ASN filters require"},
		{name: "missing sustained rate", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Burst: 8}}}, want: "a positive rate and burst"},
		{name: "duplicate action", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{
			{Class: "unknown", Rate: 8, Burst: 8}, {Class: "unknown", Rate: 8, Burst: 8},
		}}, want: "at most one action per class"},
		{name: "literal alternate", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "https://backend.invalid/path"}}}, want: "HTTP(S) reference to a named upstream"},
		{name: "alternate needs exact route", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "http://shadow"}}},
			change: func(c *Config, r *LocationConfig) { r.Match.Type = "prefix" }, want: "dedicated exact HTTP proxy route"},
		{name: "alternate needs protected response headers", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "http://shadow"}}},
			change: func(c *Config, r *LocationConfig) {
				r.ResponseHeaders = []ResponseHeaderOp{{Name: "Cache-Control", Op: "remove"}}
			}, want: "gateway-owned cache, cookie and sandbox headers"},
		{name: "cannot match client-supplied classification",
			change: func(c *Config, r *LocationConfig) {
				r.Match.Headers = []HeaderMatch{{Name: AgentClassHeader, Op: "present"}}
			}, want: "is reserved"},
		{name: "probe callback must select its route", policy: AgentTrafficPolicy{Probe: true},
			change: func(c *Config, r *LocationConfig) { r.Match.Methods = []string{"GET"} }, want: "route accepting POST"},
		{name: "valid alternate", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "http://shadow"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := &Config{
				AgentTraffic: map[string]AgentTrafficPolicy{"browser": test.policy},
				Upstreams:    []UpstreamConfig{{Name: "shadow", Servers: []UpstreamServer{{Address: "127.0.0.1:8082"}}}},
				Servers: []ServerConfig{{Listen: "127.0.0.1:8080", Locations: []LocationConfig{{
					Match: MatchConfig{Type: "exact", Path: "/public"}, AgentTraffic: "browser", ProxyPass: "http://127.0.0.1:8081",
				}}}},
			}
			if test.change != nil {
				test.change(cfg, &cfg.Servers[0].Locations[0])
			}
			err := Validate(cfg)
			if test.want == "" && err != nil {
				t.Fatalf("valid config: %v", err)
			}
			if test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("validation = %v, want %q", err, test.want)
			}
		})
	}
}
