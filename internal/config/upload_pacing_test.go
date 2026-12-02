// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"strings"
	"testing"
	"time"
)

func TestUploadPacingConfiguration(t *testing.T) {
	for _, tt := range []struct {
		name   string
		policy *UploadPacingConfig
		want   string
	}{
		{"omitted", nil, ""},
		{"enabled defaults", &UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}, ""},
		{"enabled missing values", &UploadPacingConfig{Enabled: true}, "requires a positive rate and burst"},
		{"small burst", &UploadPacingConfig{BurstBytes: 65535}, "burst_bytes"},
		{"excessive rate", &UploadPacingConfig{RateBytesPerSecond: 1<<30 + 1}, "rate_bytes_per_second"},
		{"maximum timeouts", &UploadPacingConfig{
			AdmissionTimeout: Duration(5 * time.Second), ReadStallTimeout: Duration(time.Hour), MaxUploadDuration: Duration(7 * 24 * time.Hour),
		}, ""},
		{"admission too long", &UploadPacingConfig{AdmissionTimeout: Duration(5*time.Second + 1)}, "admission_timeout"},
		{"stall too long", &UploadPacingConfig{ReadStallTimeout: Duration(time.Hour + 1)}, "read_stall_timeout"},
		{"duration too long", &UploadPacingConfig{MaxUploadDuration: Duration(7*24*time.Hour + 1)}, "max_upload_duration"},
		{"negative duration", &UploadPacingConfig{MaxUploadDuration: -1}, "max_upload_duration"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validKnownValueConfig()
			cfg.UploadPacing = tt.policy
			err := Validate(cfg)
			if tt.want == "" && err != nil {
				t.Fatal(err)
			}
			if tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("Validate() = %v, want %q", err, tt.want)
			}
		})
	}
	var nilPolicy *UploadPacingConfig
	if nilPolicy.EffectiveAdmissionTimeout() != 250*time.Millisecond ||
		nilPolicy.EffectiveReadStallTimeout() != time.Minute || nilPolicy.EffectiveMaxUploadDuration() != time.Hour {
		t.Fatal("omitted timeouts did not use the documented defaults")
	}
}

func TestUploadPacingMethodsRouteValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		methods []string
		edit    func(*Config)
		want    string
	}{
		{"proxy", []string{"POST", "PUT", "PATCH"}, func(*Config) {}, ""},
		{"empty is unpaced", []string{}, func(c *Config) { c.Servers[0].Locations[0].GRPC = true }, ""},
		{"lowercase", []string{"post"}, func(*Config) {}, "not one of POST, PUT, PATCH"},
		{"GET", []string{"GET"}, func(*Config) {}, "not one of POST, PUT, PATCH"},
		{"duplicate", []string{"PUT", "PUT"}, func(*Config) {}, "duplicate method"},
		{"grpc", []string{"POST"}, func(c *Config) { c.Servers[0].Locations[0].GRPC = true }, "non-gRPC HTTP proxy_pass"},
		{"static", []string{"POST"}, func(c *Config) {
			loc := &c.Servers[0].Locations[0]
			loc.ProxyPass, loc.Root = "", t.TempDir()
		}, "non-gRPC HTTP proxy_pass"},
		{"plugin", []string{"POST"}, func(c *Config) { c.Servers[0].Plugins = []string{"example"} }, "plugins are not supported"},
		{"route timer overrides", []string{"PUT"}, func(c *Config) {
			loc := &c.Servers[0].Locations[0]
			loc.UploadAdmissionTimeout, loc.UploadReadStallTimeout, loc.UploadMaxDuration = Duration(2*time.Second), Duration(time.Minute), Duration(6*time.Hour)
		}, ""},
		{"override without opt-in", []string{}, func(c *Config) { c.Servers[0].Locations[0].UploadMaxDuration = Duration(time.Hour) }, "upload_max_duration: requires upload_pacing_methods"},
		{"override above bound", []string{"PUT"}, func(c *Config) {
			c.Servers[0].Locations[0].UploadAdmissionTimeout = Duration(MaxUploadAdmissionTimeout + time.Second)
		}, "upload_admission_timeout: must be positive"},
		{"negative override", []string{"PUT"}, func(c *Config) { c.Servers[0].Locations[0].UploadReadStallTimeout = Duration(-time.Second) }, "upload_read_stall_timeout: must be positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ProxyTarget("http://127.0.0.1:9001", ":8080")
			cfg.Servers[0].Locations[0].UploadPacingMethods = tc.methods
			tc.edit(cfg)
			err := Validate(cfg)
			if tc.want == "" && err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}
	cfg := ProxyTarget("http://127.0.0.1:9001", ":8080")
	cfg.UploadPacing = &UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1024, BurstBytes: 65536, MaxUploadDuration: Duration(3 * time.Hour)}
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT"}
	cfg.Servers[0].Locations[0].UploadMaxDuration = Duration(6 * time.Hour)
	raw, err := Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil || parsed.UploadPacing == nil || parsed.UploadPacing.MaxUploadDuration.Std() != 3*time.Hour ||
		len(parsed.Servers[0].Locations[0].UploadPacingMethods) != 1 ||
		parsed.UploadPacing.RouteMaxUploadDuration(parsed.Servers[0].Locations[0]) != 6*time.Hour ||
		parsed.UploadPacing.RouteReadStallTimeout(parsed.Servers[0].Locations[0]) != parsed.UploadPacing.RouteReadStallTimeout(LocationConfig{}) {
		t.Fatalf("upload pacing did not round-trip: %+v %v", parsed, err)
	}
}

func TestListenerServerUsesFirstBlockOnCanonicalAddress(t *testing.T) {
	servers := []ServerConfig{{Listen: ":8081"}, {Listen: " :8080 ", ReadTimeout: Duration(time.Second)}, {Listen: ":8080", ReadTimeout: Duration(time.Hour)}}
	if got := ListenerServer(servers, ":8080"); got != &servers[1] {
		t.Fatalf("ListenerServer = %+v, want the first block on :8080", got)
	}
	if ListenerServer(servers, ":9") != nil || ListenerServer(servers, "") != nil {
		t.Fatal("resolved a block for an unknown address")
	}
}

// Route timers replace the global value in either direction; unset values
// inherit the configured global or its default, also without a section.
func TestUploadPacingRouteTimers(t *testing.T) {
	var unset *UploadPacingConfig
	empty := LocationConfig{}
	if unset.RouteAdmissionTimeout(empty) != DefaultUploadAdmissionTimeout ||
		unset.RouteReadStallTimeout(empty) != DefaultUploadReadStallTimeout ||
		unset.RouteMaxUploadDuration(empty) != DefaultUploadMaxUploadDuration {
		t.Fatal("unset section did not use the defaults")
	}
	global := &UploadPacingConfig{AdmissionTimeout: Duration(time.Second), ReadStallTimeout: Duration(2 * time.Second), MaxUploadDuration: Duration(3 * time.Hour)}
	if global.RouteAdmissionTimeout(empty) != time.Second || global.RouteReadStallTimeout(empty) != 2*time.Second ||
		global.RouteMaxUploadDuration(empty) != 3*time.Hour {
		t.Fatal("route without overrides did not inherit the global values")
	}
	route := LocationConfig{UploadAdmissionTimeout: Duration(100 * time.Millisecond), UploadReadStallTimeout: Duration(time.Hour), UploadMaxDuration: Duration(6 * time.Hour)}
	if global.RouteAdmissionTimeout(route) != 100*time.Millisecond || global.RouteReadStallTimeout(route) != time.Hour ||
		global.RouteMaxUploadDuration(route) != 6*time.Hour {
		t.Fatal("route overrides did not replace the global values")
	}
}
