// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"strings"
	"testing"
)

func TestFallbackUpstreamTopology(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"dns and static", func(*Config) {}, ""},
		{"https with independent trust", func(c *Config) {
			c.Servers[0].Locations[0].ProxyPass = "https://primary"
			c.Upstreams[0].BackendTLS = &BackendTLSConfig{ServerName: "primary.example.test"}
			c.Upstreams[1].BackendTLS = &BackendTLSConfig{ServerName: "fallback.example.test"}
		}, ""},
		{"missing", func(c *Config) { c.Upstreams[0].FallbackUpstream = "missing" }, "not a named fallback upstream"},
		{"self", func(c *Config) { c.Upstreams[0].FallbackUpstream = "primary" }, "cannot reference itself"},
		{"cycle", func(c *Config) { c.Upstreams[1].FallbackUpstream = "primary" }, "chains and cycles"},
		{"dynamic fallback", func(c *Config) {
			c.Upstreams[1].Discovery = c.Upstreams[0].Discovery
		}, "must have static membership"},
		{"static primary", func(c *Config) { c.Upstreams[0].Discovery = nil }, "requires dns or kubernetes"},
		{"SRV primary", func(c *Config) { c.Upstreams[0].Discovery.Type = "dns_srv" }, "requires dns or kubernetes"},
		{"shared fallback", func(c *Config) {
			secondary := c.Upstreams[0]
			secondary.Name = "secondary"
			c.Upstreams = append(c.Upstreams, secondary)
		}, "already owned"},
		{"direct fallback route", func(c *Config) { c.Servers[0].Locations[0].ProxyPass = "http://reserve" }, "only be used via the pair"},
		{"native grpc", func(c *Config) { c.Servers[0].Locations[0].GRPC = true }, "only be used via the pair"},
		{"grpc transcoding", func(c *Config) {
			c.Servers[0].Locations[0].GRPCTranscode = &GRPCTranscodeConfig{Target: "primary"}
		}, "only be used via the pair"},
		{"FastCGI", func(c *Config) {
			c.Servers[0].Locations[0].FastCGIPass = "reserve"
		}, "only be used via the pair"},
		{"uWSGI", func(c *Config) {
			c.Servers[0].Locations[0].UWSGIPass = "reserve"
		}, "only be used via the pair"},
		{"tcp", func(c *Config) {
			c.Streams = []StreamServer{{Listen: "127.0.0.1:8888", ProxyPass: "primary"}}
		}, "only be used via the pair"},
		{"agent alternate", func(c *Config) {
			c.AgentTraffic = map[string]AgentTrafficPolicy{
				"bots": {Mode: "enforce", Actions: []AgentTrafficAction{{Class: "unknown", Alternate: "http://reserve"}}},
			}
			c.Servers[0].Locations = append(c.Servers[0].Locations, LocationConfig{
				ProxyPass: "http://127.0.0.1:8083", Match: MatchConfig{Type: "exact", Path: "/public"}, AgentTraffic: "bots",
			})
		}, "agent_traffic.bots.actions[0].alternate: upstream \"reserve\""},
		{"unrelated literal route", func(c *Config) {
			c.Servers[0].Locations = append(c.Servers[0].Locations, LocationConfig{
				ProxyPass: "http://127.0.0.1:8083", Match: MatchConfig{Type: "prefix", Path: "/other"},
			})
		}, ""},
		{"authentication dependency", func(c *Config) {
			c.Servers[0].Locations[0].Auth = &AuthConfig{ForwardAuth: &ForwardAuthConfig{URL: "http://reserve:8080/auth"}}
		}, "only be used via the pair"},
		{"JWT key source", func(c *Config) {
			c.Servers[0].Locations[0].Auth = &AuthConfig{JWT: &JWTAuthConfig{JWKSURL: "http://reserve/keys"}}
		}, "only be used via the pair"},
		{"Unix member", func(c *Config) {
			c.Upstreams[1].Servers[0].Address = "unix:/tmp/origin.sock"
		}, "unsupported fallback transport"},
		{"HTTP/3 WebSocket", func(c *Config) {
			c.Upstreams[1].WebSocketUpstreamProtocol = "http3"
		}, "unsupported fallback transport"},
		{"cached route", func(c *Config) { c.Servers[0].Locations[0].Cache = true }, "cannot enable cache"},
		{"route trust override", func(c *Config) {
			c.Servers[0].Locations[0].ProxyPass = "https://primary"
			c.Servers[0].Locations[0].BackendTLS = &BackendTLSConfig{ServerName: "primary.example.test"}
		}, "cannot enable cache or override pool backend_tls"},
		{"insecure fallback", func(c *Config) {
			c.Servers[0].Locations[0].ProxyPass = "https://primary"
			c.Upstreams[1].BackendTLS = &BackendTLSConfig{InsecureSkipVerify: true}
		}, "cannot disable backend TLS verification"},
		{"plaintext with unused trust", func(c *Config) {
			c.Upstreams[1].BackendTLS = &BackendTLSConfig{ServerName: "fallback.example.test"}
		}, "fallback pair has backend_tls; use https"},
		{"mixed serving schemes", func(c *Config) {
			c.Servers[0].Locations = append(c.Servers[0].Locations, LocationConfig{
				ProxyPass: "https://primary", Match: MatchConfig{Type: "prefix", Path: "/other"},
			})
		}, "must use one serving scheme"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := &Config{
				Upstreams: []UpstreamConfig{
					{Name: "primary", Servers: []UpstreamServer{{Address: "127.0.0.1:8081", Weight: 1}},
						Discovery: &DiscoveryConfig{Type: "dns", Target: "origin.example.test:8081"}, FallbackUpstream: "reserve"},
					{Name: "reserve", Servers: []UpstreamServer{{Address: "127.0.0.1:8082", Weight: 1}}},
				},
				Servers: []ServerConfig{{
					Listen:    "127.0.0.1:8080",
					Locations: []LocationConfig{{ProxyPass: "http://primary", Match: MatchConfig{Type: "prefix", Path: "/"}}},
				}},
			}
			test.edit(cfg)
			err := ValidateStructure(cfg)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation = %v, want %q", err, test.want)
			}
		})
	}
}
