// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"jul/internal/config"
)

func TestStatusAPIApplicationOutcomePolicyDetails(t *testing.T) {
	empty := []string{}
	override := []string{"http_502"}
	cfg := &config.Config{
		Upstreams: []config.UpstreamConfig{{
			Name:    "api",
			Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}},
			Resilience: &config.ResilienceConfig{
				RetryOn:   []string{"http_503"},
				CircuitOn: []string{"http_500", "http_503"},
			},
		}},
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:8080",
			Locations: []config.LocationConfig{
				{
					Match:      config.MatchConfig{Type: "prefix", Path: "/a"},
					ProxyPass:  "http://api",
					Resilience: &config.LocationResilienceConfig{RetryOn: &override},
				},
				{
					Match:      config.MatchConfig{Type: "prefix", Path: "/b"},
					ProxyPass:  "http://api",
					Resilience: &config.LocationResilienceConfig{RetryOn: &empty},
				},
			},
		}},
	}
	row := statusRows(t, cfg)["Application outcome policy"]
	if !row.Active {
		t.Fatal("expected Application outcome policy row to be active")
	}
	want := "1 retry_on pool; 1 circuit_on pool; 1 route retry_on override; 1 route retry_on disable"
	if row.Detail != want {
		t.Fatalf("detail = %q, want %q", row.Detail, want)
	}

	inactive := statusRows(t, &config.Config{})["Application outcome policy"]
	if inactive.Active || inactive.Detail != "" {
		t.Fatalf("inactive row = %+v, want inactive with empty detail", inactive)
	}
}

func TestUpstreamResilienceReadbackPatchAnd429Warning(t *testing.T) {
	c := patchTestConfig()
	summary, err := applyPatch(c, patchRequest{
		Op:       "upstream_set_resilience",
		Upstream: "pool",
		Resilience: &upstreamResilience{
			RetryOn:   []string{"http_503", "http_429"},
			CircuitOn: []string{"http_500", "http_429"},
		},
	})
	if err != nil {
		t.Fatalf("applyPatch: %v", err)
	}
	if !strings.Contains(summary, "retry_on=[http_503,http_429]") || !strings.Contains(summary, "circuit_on=[http_500,http_429]") {
		t.Fatalf("summary = %q, missing retry_on/circuit_on", summary)
	}

	diff := diffConfigs(patchTestConfig(), c)
	found429Warn := false
	foundRetryWarn := false
	for _, ex := range diff.Explanations {
		if ex.Code == "resilience.circuit_on_429" {
			found429Warn = true
		}
		if ex.Code == "resilience.retry_repeats_work" {
			foundRetryWarn = true
		}
	}
	if !found429Warn || !foundRetryWarn {
		t.Fatalf("expected resilience.circuit_on_429 and resilience.retry_repeats_work explanations, got %+v", diff.Explanations)
	}

	// Invalid token rejected by typed patch identically to raw validation.
	if _, err := applyPatch(patchTestConfig(), patchRequest{
		Op:         "upstream_set_resilience",
		Upstream:   "pool",
		Resilience: &upstreamResilience{RetryOn: []string{"http_401"}},
	}); err == nil {
		t.Fatal("applyPatch accepted invalid retry_on token http_401")
	}

	// /api/upstreams/{name}/resilience projects retry_on and circuit_on.
	s := resilienceServer(t, c, []PoolResilience{{
		Name: "pool",
		Limits: ResilienceLimits{
			RetryOn:   []string{"http_503", "http_429"},
			CircuitOn: []string{"http_500", "http_429"},
		},
		Backends: []BackendResilience{{Address: "127.0.0.1:9001", State: "available"}},
	}})
	rec := getResilience(t, s, "pool")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var pools []PoolResilience
	if err := json.Unmarshal(rec.Body.Bytes(), &pools); err != nil {
		t.Fatal(err)
	}
	if len(pools) != 1 || len(pools[0].Limits.RetryOn) != 2 || len(pools[0].Limits.CircuitOn) != 2 {
		t.Fatalf("projected limits = %+v", pools)
	}

	// Route-level retry_on diff distinguishes inherit, explicit [] (disabled), and canonical token sets.
	locBase := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass: "http://127.0.0.1:9001",
			}},
		}},
	}
	overrideA := []string{"http_503", "http_502"}
	locOverride := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass:  "http://127.0.0.1:9001",
				Resilience: &config.LocationResilienceConfig{RetryOn: &overrideA},
			}},
		}},
	}
	dInheritToOverride := DiffConfigs(locBase, locOverride)
	if len(dInheritToOverride.Modifications) != 1 ||
		dInheritToOverride.Modifications[0].Before != "inherit" ||
		dInheritToOverride.Modifications[0].After != "[http_502, http_503]" {
		t.Fatalf("inherit -> override diff = %+v", dInheritToOverride.Modifications)
	}

	overrideReordered := []string{"http_502", "http_503"}
	locReordered := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass:  "http://127.0.0.1:9001",
				Resilience: &config.LocationResilienceConfig{RetryOn: &overrideReordered},
			}},
		}},
	}
	if dReorder := DiffConfigs(locOverride, locReordered); len(dReorder.Modifications) != 0 {
		t.Fatalf("reordered location retry_on produced unexpected diff: %+v", dReorder.Modifications)
	}

	emptyDisable := []string{}
	locDisabled := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass:  "http://127.0.0.1:9001",
				Resilience: &config.LocationResilienceConfig{RetryOn: &emptyDisable},
			}},
		}},
	}
	dInheritToDisabled := DiffConfigs(locBase, locDisabled)
	if len(dInheritToDisabled.Modifications) != 1 ||
		dInheritToDisabled.Modifications[0].Before != "inherit" ||
		dInheritToDisabled.Modifications[0].After != "[] (disabled)" {
		t.Fatalf("inherit -> disabled diff = %+v", dInheritToDisabled.Modifications)
	}

	// Route max_connections_per_backend change is surfaced, not hidden by resilience subtree coverage.
	locConnCap := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass:  "http://127.0.0.1:9001",
				Resilience: &config.LocationResilienceConfig{MaxConnectionsPerBackend: 32},
			}},
		}},
	}
	dConnCap := DiffConfigs(locBase, locConnCap)
	if len(dConnCap.Modifications) != 1 ||
		dConnCap.Modifications[0].Before != "0" ||
		dConnCap.Modifications[0].After != "32" {
		t.Fatalf("max_connections_per_backend diff = %+v", dConnCap.Modifications)
	}

	// Console Status does not report Application outcome policy as Active for an inert return=503 route.
	inertReturn := []string{"http_503"}
	inertRow := statusRows(t, &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/down"},
				Return:     http.StatusServiceUnavailable,
				Resilience: &config.LocationResilienceConfig{RetryOn: &inertReturn},
			}},
		}},
	})["Application outcome policy"]
	if inertRow.Active || inertRow.Detail != "" {
		t.Fatalf("inert return=503 route marked Application outcome policy active: %+v", inertRow)
	}

	// Switching a route with retry_on away from HTTP proxy via location_set_action clears orphaned retry_on cleanly.
	withRetryRoute := &config.Config{
		Upstreams: []config.UpstreamConfig{{
			Name:    "pool",
			Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}},
		}},
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:      config.MatchConfig{Type: "prefix", Path: "/api/"},
				ProxyPass:  "http://pool",
				Resilience: &config.LocationResilienceConfig{RetryOn: &inertReturn},
			}},
		}},
	}
	if _, err := applyPatch(withRetryRoute, patchRequest{
		Op:        "location_set_action",
		Listen:    ":8080",
		MatchType: "prefix",
		Path:      "/api/",
		Action:    &locationActionPayload{Kind: "return", Status: http.StatusServiceUnavailable},
	}); err != nil {
		t.Fatalf("location_set_action on route with retry_on failed: %v", err)
	}
	if err := config.Validate(withRetryRoute); err != nil {
		t.Fatalf("patched return route failed config.Validate: %v", err)
	}
}
