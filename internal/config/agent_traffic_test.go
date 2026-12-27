// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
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
		{name: "invalid policy name", change: func(c *Config, _ *LocationConfig) {
			c.AgentTraffic["invalid.name"] = AgentTrafficPolicy{}
		}, want: "policy name must contain"},
		{name: "too many policies", change: func(c *Config, _ *LocationConfig) {
			for i := range 32 {
				c.AgentTraffic[fmt.Sprintf("extra-%d", i)] = AgentTrafficPolicy{}
			}
		}, want: "at most 32 policies"},
		{name: "too many signers", policy: AgentTrafficPolicy{Signers: make([]AgentTrafficSigner, 9)},
			want: "limits per policy are"},
		{name: "unknown mode", policy: AgentTrafficPolicy{Mode: "block"}, want: "mode must be observe or enforce"},
		{name: "unknown attachment", change: func(c *Config, r *LocationConfig) { r.AgentTraffic = "missing" }, want: "unknown agent_traffic policy"},
		{name: "unguarded refresh", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "https://agent.example/keys", Refresh: true}}}, want: "requires enabled guarded egress"},
		{name: "untrusted signer URL", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "http://agent.example/keys"}}}, want: "unique absolute HTTPS directory URL"},
		{name: "local signer without keys", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "https://agent.example/keys"}}}, want: "a local signer needs 1–16 public_keys"},
		{name: "malformed local key", policy: AgentTrafficPolicy{Signers: []AgentTrafficSigner{{Directory: "https://agent.example/keys", PublicKeys: []string{"not-an-ed25519-key"}}}}, want: "unpadded base64url"},
		{name: "noncanonical CIDR", policy: AgentTrafficPolicy{Networks: []AgentTrafficNetwork{{CIDR: "192.0.2.1/24"}}}, want: "canonical IPv4 or IPv6"},
		{name: "unsupported feed", policy: AgentTrafficPolicy{Feeds: []AgentTrafficFeed{{URL: "https://network.example/cidr", Format: "raw"}}}, want: "feed format"},
		{name: "missing ASN information", policy: AgentTrafficPolicy{Feeds: []AgentTrafficFeed{{URL: "https://network.example/cidr", Format: "aws", ASNs: []uint32{64500}}}}, want: "ASN filters require"},
		{name: "invalid ASN", policy: AgentTrafficPolicy{Feeds: []AgentTrafficFeed{{URL: "https://network.example/cidr", Format: "cidr_asn", ASNs: []uint32{0}}}}, want: "feed ASNs must be positive"},
		{name: "too many remote sources", change: func(c *Config, _ *LocationConfig) {
			c.Egress.Enabled = true
			feeds := []AgentTrafficFeed{
				{URL: "https://network.example/one"}, {URL: "https://network.example/two"},
				{URL: "https://network.example/three"}, {URL: "https://network.example/four"},
			}
			for i := range 9 {
				c.AgentTraffic[fmt.Sprintf("feeds-%d", i)] = AgentTrafficPolicy{Feeds: feeds}
			}
		}, want: "at most 32 remote sources"},
		{name: "invalid action class", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "human", Rate: 1, Burst: 1}}}, want: "invalid action class"},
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
		{name: "unattached route cannot configure a class header",
			change: func(_ *Config, r *LocationConfig) {
				r.AgentTraffic = ""
				r.Headers = map[string]string{"x-jul-client-class": "verified_agent"}
			}, want: "is reserved"},
		{name: "probe callback must select its route", policy: AgentTrafficPolicy{Probe: true},
			change: func(c *Config, r *LocationConfig) { r.Match.Methods = []string{"GET"} }, want: "route accepting POST"},
		{name: "decoy callback cannot rely on request headers", policy: AgentTrafficPolicy{Decoy: true},
			change: func(_ *Config, r *LocationConfig) {
				r.Match.Headers = []HeaderMatch{{Name: "X-Preview", Op: "present"}}
			}, want: "browser signal routes must match without query or header predicates"},
		{name: "route without HTTP handling", change: func(_ *Config, r *LocationConfig) {
			r.ProxyPass = ""
		}, want: "requires static hosting or an HTTP reverse proxy"},
		{name: "static host cannot propagate to an upstream", policy: AgentTrafficPolicy{ForwardClass: true},
			change: func(_ *Config, r *LocationConfig) {
				r.ProxyPass = ""
				r.Root = "/srv/www"
			}, want: "forward_class requires an HTTP reverse proxy"},
		{name: "alternate must differ from primary", policy: AgentTrafficPolicy{Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "http://shadow"}}},
			change: func(_ *Config, r *LocationConfig) {
				r.ProxyPass = "http://shadow"
			}, want: "alternate must use a different upstream"},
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
