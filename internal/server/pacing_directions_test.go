// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/config"
)

func uploadDirectionsConfig() *config.Config {
	cfg := config.ProxyTarget("http://127.0.0.1:9001", ":8080")
	cfg.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 1 << 20}
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"}
	return cfg
}

// The upload classifiers separate override-only, upload-only and wider edits.
func TestUploadChangeClassification(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		edit                     func(*config.Config)
		scopeEqual, only, timers bool
	}{
		{"unchanged", func(*config.Config) {}, true, false, false},
		{"global timer", func(c *config.Config) { c.UploadPacing.MaxUploadDuration = config.Duration(3 * time.Hour) }, true, true, false},
		{"route override", func(c *config.Config) {
			c.Servers[0].Locations[0].UploadAdmissionTimeout = config.Duration(time.Second)
		}, true, true, true},
		{"method order", func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"POST", "PUT"} }, true, false, false},
		{"opt-in", func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"PATCH"} }, false, true, false},
		{"rate", func(c *config.Config) { c.UploadPacing.RateBytesPerSecond = 2 << 20 }, true, true, false},
		{"disable", func(c *config.Config) { c.UploadPacing = nil }, true, true, false},
		{"timer with other serving edit", func(c *config.Config) {
			c.UploadPacing.ReadStallTimeout = config.Duration(time.Minute)
			c.Compression.Enabled = config.Bool(false)
		}, true, false, false},
		{"route match", func(c *config.Config) { c.Servers[0].Locations[0].Match.Path = "/other" }, false, false, false},
		{"grpc", func(c *config.Config) { c.Servers[0].Locations[0].GRPC = true }, false, false, false},
		{"server names", func(c *config.Config) { c.Servers[0].ServerNames = []string{"example.test"} }, false, false, false},
		{"route count", func(c *config.Config) {
			c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/x"}, Return: 204})
		}, false, false, false},
		{"server count", func(c *config.Config) { c.Servers = append(c.Servers, c.Servers[0]) }, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, candidate := uploadDirectionsConfig(), uploadDirectionsConfig()
			tc.edit(candidate)
			if got := UploadPacingScopeEqual(current, candidate); got != tc.scopeEqual {
				t.Errorf("UploadPacingScopeEqual = %t, want %t", got, tc.scopeEqual)
			}
			if got := UploadOnlyChange(current, candidate); got != tc.only {
				t.Errorf("UploadOnlyChange = %t, want %t", got, tc.only)
			}
			if got := UploadOverrideOnlyChange(current, candidate); got != tc.timers {
				t.Errorf("UploadOverrideOnlyChange = %t, want %t", got, tc.timers)
			}
		})
	}
	if UploadPacingScopeEqual(nil, uploadDirectionsConfig()) || UploadOnlyChange(uploadDirectionsConfig(), nil) {
		t.Fatal("nil configuration classified as unchanged")
	}
}

// Eligibility follows the route each request selects and its method opt-ins.
func TestUploadEligibilitySelectsRoute(t *testing.T) {
	cfg := uploadDirectionsConfig()
	cfg.Servers[0].Locations = append([]config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/health"}, Return: 204}}, cfg.Servers[0].Locations...)
	eligible, err := uploadEligibility(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"PUT", "/upload", true},
		{"PATCH", "/upload", false},
		{"PUT", "/health", false},
	} {
		if got := eligible(newUploadScope(":8080", httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil))); got != tc.want {
			t.Errorf("%s %s eligible = %t, want %t", tc.method, tc.path, got, tc.want)
		}
	}
	if !eligible("unknown scope") {
		t.Error("an unknown scope must be treated as eligible")
	}
	cfg.UploadPacing = nil
	if disabled, err := uploadEligibility(cfg); err != nil || disabled(newUploadScope(":8080", httptest.NewRequest("PUT", "http://example.test/upload", nil))) {
		t.Fatalf("disabled pacing is eligible: %v", err)
	}
}
