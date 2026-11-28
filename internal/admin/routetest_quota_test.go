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
			loc.Auth = &config.AuthConfig{
				ForwardAuth:    &config.ForwardAuthConfig{URL: "http://127.0.0.1:8082"},
				QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
			}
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
	cfg.Servers[0].Locations[0].Auth = &config.AuthConfig{
		ForwardAuth:    &config.ForwardAuthConfig{URL: "http://127.0.0.1:8082"},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
	}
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

func TestRouteTestQuotaRequiresSelectedRouteAuthority(t *testing.T) {
	cfg := config.ProxyTarget("http://127.0.0.1:8081", "127.0.0.1:8080")
	base := cfg.Servers[0].Locations[0]
	base.QuotaPolicy = "api"
	public := base
	public.Match = config.MatchConfig{Type: "exact", Path: "/public"}
	forward := base
	forward.Match = config.MatchConfig{Type: "exact", Path: "/forward"}
	forward.Auth = &config.AuthConfig{
		ForwardAuth:    &config.ForwardAuthConfig{URL: "http://127.0.0.1:8082"},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
	}
	basic := base
	basic.Match = config.MatchConfig{Type: "exact", Path: "/basic"}
	basic.Auth = &config.AuthConfig{Basic: &config.BasicAuthConfig{}, QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "staff"}}
	jwt := base
	jwt.Match = config.MatchConfig{Type: "exact", Path: "/jwt"}
	jwt.Auth = &config.AuthConfig{
		JWT:            &config.JWTAuthConfig{Issuer: "issuer-a", Audience: "api"},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "accounts"},
	}
	noOptIn := forward
	noOptIn.Match.Path = "/no-opt-in"
	noOptIn.Auth = &config.AuthConfig{ForwardAuth: forward.Auth.ForwardAuth}
	badHeader := forward
	badHeader.Match.Path = "/bad-header"
	badHeader.Auth = &config.AuthConfig{
		ForwardAuth:    forward.Auth.ForwardAuth,
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "Keep-Alive"},
	}
	noAudience := jwt
	noAudience.Match.Path = "/no-audience"
	noAudience.Auth = &config.AuthConfig{
		JWT:            &config.JWTAuthConfig{Issuer: "issuer-a"},
		QuotaPrincipal: jwt.Auth.QuotaPrincipal,
	}
	cfg.Servers[0].Locations = []config.LocationConfig{public, forward, basic, jwt, noOptIn, badHeader, noAudience}
	cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{"api": {
		Classes: map[string]config.QuotaClassConfig{
			"public": {}, "network": {},
			"account": {Principals: []config.QuotaPrincipalMatch{
				{Method: "forward", Domain: "services", Subject: "alice"},
				{Method: "forward", Domain: "services", Subject: "alice,bob"},
				{Method: "forward", Domain: "services", Subject: " alice "},
				{Method: "basic", Domain: "staff", Subject: "alice"},
				{Method: "basic", Domain: "staff", Subject: "alice:bob"},
				{Method: "jwt", Domain: "accounts", Issuer: "issuer-a", Subject: "alice"},
				{Method: "jwt", Domain: "accounts", Issuer: "issuer-a", Subject: "alice,bob"},
				{Method: "jwt", Domain: "accounts", Issuer: "issuer-b", Subject: "alice"},
			}},
		},
		Pools: map[string]config.QuotaPoolConfig{"office": {Class: "network", CIDRs: []string{"192.0.2.0/24"}}},
	}}
	for _, tt := range []struct {
		name, path, address, want string
		principal                 routeTestQuotaPrincipal
	}{
		{"public uses network", "/public", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"}},
		{"public falls back", "/public", "", "public", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"}},
		{"missing quota opt-in", "/no-opt-in", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"}},
		{"invalid response header", "/bad-header", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"}},
		{"forward authority", "/forward", "192.0.2.10", "account", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice"}},
		{"forward combined subject", "/forward", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: "alice,bob"}},
		{"forward subject preserved by HTTP2", "/forward", "192.0.2.10", "account", routeTestQuotaPrincipal{Method: "forward", Domain: "services", Subject: " alice "}},
		{"wrong method", "/forward", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "basic", Domain: "staff", Subject: "alice"}},
		{"basic authority", "/basic", "192.0.2.10", "account", routeTestQuotaPrincipal{Method: "basic", Domain: "staff", Subject: "alice"}},
		{"basic colon in account", "/basic", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "basic", Domain: "staff", Subject: "alice:bob"}},
		{"JWT authority", "/jwt", "192.0.2.10", "account", routeTestQuotaPrincipal{Method: "jwt", Domain: "accounts", Issuer: "issuer-a", Subject: "alice"}},
		{"JWT missing audience", "/no-audience", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "jwt", Domain: "accounts", Issuer: "issuer-a", Subject: "alice"}},
		{"JWT subject with comma", "/jwt", "192.0.2.10", "account", routeTestQuotaPrincipal{Method: "jwt", Domain: "accounts", Issuer: "issuer-a", Subject: "alice,bob"}},
		{"wrong JWT issuer", "/jwt", "192.0.2.10", "network", routeTestQuotaPrincipal{Method: "jwt", Domain: "accounts", Issuer: "issuer-b", Subject: "alice"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := testRoute(cfg, routeTestRequest{Method: http.MethodGet, Path: tt.path,
				ClientAddress: tt.address, QuotaPrincipal: &tt.principal})
			if !got.Matched || got.QuotaClassification == nil || got.QuotaClassification.Class != tt.want {
				t.Fatalf("classification = %+v, want %s", got.QuotaClassification, tt.want)
			}
		})
	}
}

func TestRouteTestWithdrawnQuotaIsNotCharged(t *testing.T) {
	cfg := config.ProxyTarget("http://127.0.0.1:8081", "127.0.0.1:8080")
	loc := &cfg.Servers[0].Locations[0]
	loc.QuotaPolicy = "api"
	loc.Withdrawn = true
	cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{"api": {Classes: map[string]config.QuotaClassConfig{"public": {}}}}

	got := testRoute(cfg, routeTestRequest{Method: http.MethodGet, Path: "/"})
	if !got.Matched || got.QuotaClassification != nil || !strings.Contains(got.Explanation, "before quota admission") {
		t.Fatalf("withdrawn route test = %+v", got)
	}
}
