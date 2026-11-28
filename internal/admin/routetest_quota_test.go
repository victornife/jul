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

func TestRouteTestQuotaApprovedPreflightOmitsOperationAndPrincipal(t *testing.T) {
	for _, scenario := range []string{"approved", "denied origin", "repeated method", "disabled CORS"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := config.ProxyTarget("http://127.0.0.1:8081", "127.0.0.1:8080")
			loc := &cfg.Servers[0].Locations[0]
			loc.QuotaPolicy, loc.QuotaOperation = "api", "export"
			loc.CORS = &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://client.example"}, AllowedMethods: []string{"GET"}}
			cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
				"api": {
					Classes: map[string]config.QuotaClassConfig{
						"public": {}, "network": {},
						"account": {Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}}},
					},
					Pools: map[string]config.QuotaPoolConfig{"office": {Class: "network", CIDRs: []string{"192.0.2.0/24"}}},
				},
			}
			input := routeTestRequest{
				Method: http.MethodOptions, Path: "/", ClientAddress: "192.0.2.10",
				Headers:        map[string]string{"Origin": "https://client.example", "Access-Control-Request-Method": "GET"},
				QuotaPrincipal: &routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"},
			}
			switch scenario {
			case "denied origin":
				input.Headers["Origin"] = "https://denied.example"
			case "repeated method":
				input.HeaderValues = []routeTestHeader{{Name: "Access-Control-Request-Method", Value: "GET"}}
			case "disabled CORS":
				loc.CORS.Enabled = false
			}
			result := testRoute(cfg, input)
			if !result.Matched || result.QuotaClassification == nil {
				t.Fatalf("quota route did not match: %+v", result)
			}
			classification := result.QuotaClassification
			if scenario == "approved" {
				if classification.Operation != "" || classification.Class != "network" ||
					!strings.Contains(classification.Note, "unauthenticated class/caller budgets") {
					t.Fatalf("approved preflight accounting = %+v", classification)
				}
				raw, err := json.Marshal(classification)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), `"operation"`) {
					t.Fatalf("approved preflight advertised an operation charge: %s", raw)
				}
			} else if classification.Operation != "export" || classification.Class != "account" {
				t.Fatalf("ordinary route accounting changed: %+v", classification)
			}
		})
	}
}

func TestRouteTestExplainsEffectiveQuotaClassification(t *testing.T) {
	cfg := config.ProxyTarget("http://127.0.0.1:8081", "127.0.0.1:8080")
	cfg.Servers[0].ServerNames = []string{"api.example"}
	cfg.Servers[0].Locations[0].QuotaPolicy = "api"
	cfg.Servers[0].Locations[0].QuotaOperation = "export"
	cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
		"api": {
			Mode:       "enforce",
			Rate:       100,
			Burst:      100,
			MaxCallers: 100,
			Classes: map[string]config.QuotaClassConfig{
				"public":  {},
				"network": {},
				"trusted": {},
				"account": {Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}}},
			},
			Pools: map[string]config.QuotaPoolConfig{
				"office":  {Class: "network", CIDRs: []string{"192.0.2.0/24"}},
				"finance": {Class: "trusted", CIDRs: []string{"192.0.2.128/25"}},
			},
		},
	}

	testCases := []struct {
		name        string
		input       routeTestRequest
		wantClass   string
		wantRule    string
		wantWarning bool
	}{
		{
			name: "principal takes precedence",
			input: routeTestRequest{
				Host:          "api.example",
				Path:          "/",
				ClientAddress: "192.0.2.200",
				QuotaPrincipal: &routeTestQuotaPrincipal{
					Method:  "forward",
					Domain:  "services",
					Subject: "alice",
				},
			},
			wantClass: "account",
			wantRule:  "exact verified principal mapping",
		},
		{
			name:      "longest matching pool wins",
			input:     routeTestRequest{Host: "api.example", Path: "/", ClientAddress: "192.0.2.200"},
			wantClass: "trusted",
			wantRule:  `longest matching CIDR pool "finance" (192.0.2.128/25)`,
		},
		{
			name:      "public fallback",
			input:     routeTestRequest{Host: "api.example", Path: "/", ClientAddress: "198.51.100.10"},
			wantClass: "public",
			wantRule:  "public fallback",
		},
		{
			name:        "invalid address is explicit",
			input:       routeTestRequest{Host: "api.example", Path: "/", ClientAddress: "not-an-address"},
			wantClass:   "public",
			wantRule:    "public fallback",
			wantWarning: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := testRoute(cfg, tc.input)
			if !result.Matched {
				t.Fatalf("route did not match: %s", result.Explanation)
			}
			classification := result.QuotaClassification
			if classification == nil {
				t.Fatal("quota classification missing")
			}
			if classification.Policy != "api" || classification.Operation != "export" {
				t.Fatalf("policy/operation = %q/%q, want api/export", classification.Policy, classification.Operation)
			}
			if classification.Class != tc.wantClass || classification.WinningRule != tc.wantRule {
				t.Fatalf("classification = %q by %q, want %q by %q", classification.Class, classification.WinningRule, tc.wantClass, tc.wantRule)
			}
			if tc.wantWarning && len(classification.Warnings) == 0 {
				t.Fatal("invalid address produced no warning")
			}
			if !strings.Contains(classification.Precedence, "longest matching attributed CIDR") {
				t.Fatalf("precedence explanation missing: %q", classification.Precedence)
			}
			if tc.input.QuotaPrincipal != nil && strings.Contains(classification.Note, tc.input.QuotaPrincipal.Subject) {
				t.Fatal("classification note disclosed the hypothetical principal subject")
			}
		})
	}
}
