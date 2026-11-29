// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"jul/internal/config"
)

func TestAdmissionProjectionShowsRouteScopeAndReservedSlots(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{
			"edge": {
				MaxCallers: 64,
				Classes: map[string]config.AdmissionClassConfig{
					"public": {
						Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 200},
						MaxActive: 8,
					},
					"ingress": {
						Attempts:          config.QuotaLimitConfig{Rate: 20, Burst: 40},
						PerCallerAttempts: &config.QuotaLimitConfig{Rate: 5, Burst: 10},
						MaxActive:         4,
					},
				},
				Certificates: []config.AdmissionCertificateMatch{{
					SHA256: strings.Repeat("a", 64),
					Class:  "ingress",
				}},
			},
		},
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:           config.MatchConfig{Type: "prefix", Path: "/api"},
				AdmissionPolicy: "edge",
				QuotaPolicy:     "app",
				QuotaOperation:  "export",
			}},
		}},
	}

	route := projectRoutes(cfg)[0].Locations[0]
	if route.AdmissionPolicy != "edge" || route.QuotaPolicy != "app" || route.QuotaOperation != "export" {
		t.Fatalf("route policy projection = admission:%q quota:%q/%q", route.AdmissionPolicy, route.QuotaPolicy, route.QuotaOperation)
	}
	policies := projectAdmissionPolicies(cfg)
	if len(policies) != 1 || policies[0].Name != "edge" || len(policies[0].Classes) != 2 {
		t.Fatalf("admission policy projection = %+v", policies)
	}
	protected := policies[0].Classes[0]
	if protected.Name != "ingress" || protected.MaxActive != 4 ||
		protected.Attempts != (QuotaLimitProjection{Rate: 20, Burst: 40}) ||
		protected.PerCallerAttempts == nil || protected.PerCallerAttempts.Rate != 5 {
		t.Fatalf("protected class projection = %+v", protected)
	}
	if len(policies[0].Certificates) != 1 || policies[0].Certificates[0].Class != "ingress" {
		t.Fatalf("certificate mapping projection = %+v", policies[0].Certificates)
	}
	encoded, err := json.Marshal(projectIssue81TrafficControls(cfg))
	if err != nil {
		t.Fatalf("marshal Traffic Controls projection: %v", err)
	}
	if !strings.Contains(string(encoded), `"admission_policies"`) {
		t.Fatalf("Traffic Controls omitted admission configuration: %s", encoded)
	}
}
