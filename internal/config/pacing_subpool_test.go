// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func pacingSubpoolConfig() *Config {
	c := validKnownValueConfig()
	c.DownloadPacing = &DownloadPacingConfig{
		RateBytesPerSecond: 1000,
		BurstBytes:         65536,
		LendUnusedCapacity: true,
		Subpools: map[string]PacingSubpoolConfig{
			"api_v1": {RateBytesPerSecond: 500, BurstBytes: 65536, ReservedRateBytesPerSecond: 200},
		},
	}
	c.UploadPacing = &UploadPacingConfig{
		RateBytesPerSecond: 1000,
		BurstBytes:         65536,
		Subpools: map[string]PacingSubpoolConfig{
			"uploads": {RateBytesPerSecond: 500, BurstBytes: 65536},
		},
	}
	return c
}

func TestPacingSubpoolsValidateWhileDisabledAndRoundTrip(t *testing.T) {
	c := pacingSubpoolConfig()
	loc := &c.Servers[0].Locations[0]
	loc.DownloadPacingSubpool = "api_v1"
	loc.UploadPacingMethods = []string{"PUT"}
	loc.UploadPacingSubpool = "uploads"

	if err := Validate(c); err != nil {
		t.Fatalf("disabled policies with declared pools and bindings should validate: %v", err)
	}
	raw, err := Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(parsed); err != nil {
		t.Fatalf("round-tripped configuration did not validate: %v", err)
	}
	parsedLocation := parsed.Servers[0].Locations[0]
	if parsedLocation.DownloadPacingSubpool != "api_v1" || parsedLocation.UploadPacingSubpool != "uploads" ||
		parsedLocation.DownloadPacingPost ||
		!parsed.DownloadPacing.LendUnusedCapacity ||
		parsed.DownloadPacing.Subpools["api_v1"].ReservedRateBytesPerSecond != 200 {
		t.Fatalf("subpool configuration did not round-trip: %+v", parsed)
	}
}

func TestPacingSubpoolValidation(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{
			name: "canonical name",
			edit: func(c *Config) {
				c.DownloadPacing.Subpools = map[string]PacingSubpoolConfig{"Not_Canonical": {}}
			},
			want: "name must match [a-z][a-z0-9_-]{0,31}",
		},
		{
			name: "maximum count",
			edit: func(c *Config) {
				for i := 0; i < 33; i++ {
					c.DownloadPacing.Subpools[fmt.Sprintf("pool%d", i)] = PacingSubpoolConfig{RateBytesPerSecond: 1, BurstBytes: 65536}
				}
			},
			want: "must contain at most 32 pools",
		},
		{
			name: "rate limit",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.RateBytesPerSecond = 1 << 31
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "rate_bytes_per_second: must be between",
		},
		{
			name: "rate must be positive",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.RateBytesPerSecond = 0
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "rate_bytes_per_second: must be between 1 and",
		},
		{
			name: "burst minimum",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.BurstBytes = 1
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "burst_bytes: must be between",
		},
		{
			name: "burst must not be zero",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.BurstBytes = 0
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "burst_bytes: must be between",
		},
		{
			name: "rate above parent",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.RateBytesPerSecond = 1001
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "must not exceed parent rate",
		},
		{
			name: "burst above parent",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.BurstBytes = 65537
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "must not exceed parent burst",
		},
		{
			name: "reservation above child rate",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.ReservedRateBytesPerSecond = 501
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "must not exceed subpool rate",
		},
		{
			name: "reservation numeric limit",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.ReservedRateBytesPerSecond = 1 << 31
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "reserved_rate_bytes_per_second: must be between",
		},
		{
			name: "negative reservation",
			edit: func(c *Config) {
				p := c.DownloadPacing.Subpools["api_v1"]
				p.ReservedRateBytesPerSecond = -1
				c.DownloadPacing.Subpools["api_v1"] = p
			},
			want: "reserved_rate_bytes_per_second: must be between",
		},
		{
			name: "reservation sum above parent",
			edit: func(c *Config) {
				c.DownloadPacing.Subpools = map[string]PacingSubpoolConfig{
					"first":  {RateBytesPerSecond: 600, BurstBytes: 65536, ReservedRateBytesPerSecond: 600},
					"second": {RateBytesPerSecond: 600, BurstBytes: 65536, ReservedRateBytesPerSecond: 600},
				}
			},
			want: "sum of reserved rates 1200 exceeds parent rate 1000",
		},
		{
			name: "upload pool numeric bounds",
			edit: func(c *Config) {
				c.UploadPacing.Subpools["uploads"] = PacingSubpoolConfig{
					RateBytesPerSecond: 1 << 31,
					BurstBytes:         1 << 31,
				}
			},
			want: "[upload_pacing].subpools[\"uploads\"].rate_bytes_per_second",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := pacingSubpoolConfig()
			tc.edit(c)
			err := Validate(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestNamedDownloadHEADRequiresGET(t *testing.T) {
	for _, tc := range []struct {
		match, want []string
	}{
		{[]string{"HEAD"}, nil},
		{[]string{"HEAD", "POST"}, []string{"POST"}},
		{[]string{"GET", "HEAD"}, []string{"GET", "HEAD"}},
	} {
		c := pacingSubpoolConfig()
		c.DownloadPacing.Enabled = true
		loc := &c.Servers[0].Locations[0]
		loc.DownloadPacingSubpool = "api_v1"
		loc.Match.Methods = tc.match
		loc.DownloadPacingPost = slices.Contains(tc.match, "POST")
		if err := Validate(c); (err == nil) != (len(tc.want) != 0) {
			t.Fatalf("validate methods %v: %v", tc.match, err)
		}
		if got := NamedPacingMethods(c, *loc); !slices.Equal(got, tc.want) {
			t.Fatalf("methods %v became %v, want %v", tc.match, got, tc.want)
		}
	}
}

func TestPacingSubpoolRouteBindings(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
		want string
	}{
		{
			name: "unknown download pool",
			edit: func(c *Config) {
				c.Servers[0].Locations[0].DownloadPacingPost = true
				c.Servers[0].Locations[0].DownloadPacingSubpool = "missing"
			},
			want: "unknown download pacing subpool",
		},
		{
			name: "download binding without policy",
			edit: func(c *Config) {
				c.DownloadPacing = nil
				c.Servers[0].Locations[0].DownloadPacingPost = true
				c.Servers[0].Locations[0].DownloadPacingSubpool = "api_v1"
			},
			want: "no [download_pacing] policy is configured",
		},
		{
			name: "download binding wrong action",
			edit: func(c *Config) {
				loc := &c.Servers[0].Locations[0]
				loc.DownloadPacingPost = true
				loc.DownloadPacingSubpool = "api_v1"
				loc.GRPC = true
			},
			want: "requires a static or non-gRPC proxy route",
		},
		{
			name: "unknown upload pool",
			edit: func(c *Config) {
				loc := &c.Servers[0].Locations[0]
				loc.UploadPacingMethods = []string{"POST"}
				loc.UploadPacingSubpool = "missing"
			},
			want: "unknown upload pacing subpool",
		},
		{
			name: "upload binding without opt in",
			edit: func(c *Config) {
				c.Servers[0].Locations[0].UploadPacingSubpool = "uploads"
			},
			want: "requires upload_pacing_methods",
		},
		{
			name: "upload binding wrong action",
			edit: func(c *Config) {
				loc := &c.Servers[0].Locations[0]
				loc.UploadPacingMethods = []string{"POST"}
				loc.UploadPacingSubpool = "uploads"
				loc.GRPC = true
			},
			want: "requires a non-gRPC HTTP proxy_pass route",
		},
		{
			name: "named download redirect rewrite",
			edit: func(c *Config) {
				loc := &c.Servers[0].Locations[0]
				loc.DownloadPacingSubpool = "api_v1"
				loc.Rewrites = []RewriteConfig{{Pattern: "^/old$", Replacement: "/new", Flag: "redirect"}}
			},
			want: "redirect rewrites are incompatible with named pacing bindings",
		},
		{
			name: "named upload permanent rewrite",
			edit: func(c *Config) {
				loc := &c.Servers[0].Locations[0]
				loc.UploadPacingSubpool = "uploads"
				loc.UploadPacingMethods = []string{"PUT"}
				loc.Rewrites = []RewriteConfig{{Pattern: "^/old$", Replacement: "/new", Flag: "permanent"}}
			},
			want: "redirect rewrites are incompatible with named pacing bindings",
		},
		{
			name: "dual binding excludes every configured method",
			edit: func(c *Config) {
				c.DownloadPacing.Enabled, c.UploadPacing.Enabled = true, true
				loc := &c.Servers[0].Locations[0]
				loc.DownloadPacingSubpool = "api_v1"
				loc.UploadPacingSubpool = "uploads"
				loc.UploadPacingMethods = []string{"PUT"}
				loc.Match.Methods = []string{"PUT"}
			},
			want: "no route method satisfies all enabled named pacing bindings",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := pacingSubpoolConfig()
			tc.edit(c)
			err := Validate(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}
