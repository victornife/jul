// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
)

func proposalScopeFixture(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(`
[[upstreams]]
name = "pool"
servers = ["127.0.0.1:8080"]
[upstreams.health_check]
enabled = true
type = "http"
path = "/old"
interval = "7s"
timeout = "2s"
healthy_threshold = 2
unhealthy_threshold = 3
headers = { Authorization = "fixture" }

[[servers]]
listen = "127.0.0.1:8081"
[[servers.locations]]
route_id = "route-a"
match = { type = "prefix", path = "/" }
proxy_pass = "http://127.0.0.1:8082"
[servers.locations.rate_limit]
enabled = true
rate = 10
burst = 20
key = "ip"
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func cloneProposalScope(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	clone, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	return clone
}

func TestProposalOnlyRouteTarget(t *testing.T) {
	before := proposalScopeFixture(t)
	candidate := cloneProposalScope(t, before)
	candidate.Servers[0].Locations[0].ProxyPass = "http://pool"
	if !proposalOnlyRouteTarget(before, candidate, "route-a", "http://pool") {
		t.Fatal("one target change should match")
	}
	extra := cloneProposalScope(t, candidate)
	extra.Servers[0].Locations[0].RateLimit.Burst++
	duplicate := cloneProposalScope(t, candidate)
	duplicate.Servers[0].Locations = append(duplicate.Servers[0].Locations, duplicate.Servers[0].Locations[0])
	for _, invalid := range []struct {
		before, after *config.Config
		id, target    string
	}{
		{before, extra, "route-a", "http://pool"},
		{before, duplicate, "route-a", "http://pool"},
		{duplicate, candidate, "route-a", "http://pool"},
		{before, candidate, "route-b", "http://pool"},
		{before, candidate, "route-a", "http://other"},
		{before, before, "route-a", "http://127.0.0.1:8082"},
		{nil, candidate, "route-a", "http://pool"},
		{before, nil, "route-a", "http://pool"},
	} {
		if proposalOnlyRouteTarget(invalid.before, invalid.after, invalid.id, invalid.target) {
			t.Fatal("additional, ambiguous or absent target change was accepted")
		}
	}
}

func TestProposalRouteSelectorRejectsAmbiguousCoordinates(t *testing.T) {
	cfg := proposalScopeFixture(t)
	target, ok := proposalRouteSelector(cfg, "route-a")
	if !ok || target.Listen != "127.0.0.1:8081" || target.MatchType != "prefix" ||
		target.Path != "/" || target.ServerNames == nil || target.Ordinal != nil {
		t.Fatalf("unexpected derived selector: %+v, %v", target, ok)
	}
	for _, mutate := range []func(*config.Config){
		func(c *config.Config) {
			duplicate := c.Servers[0].Locations[0]
			duplicate.RouteID = new("other")
			c.Servers[0].Locations = append(c.Servers[0].Locations, duplicate)
		},
		func(c *config.Config) {
			duplicate := c.Servers[0]
			duplicate.Locations = slices.Clone(duplicate.Locations)
			duplicate.Locations[0].RouteID = new("other")
			c.Servers = append(c.Servers, duplicate)
		},
		func(c *config.Config) {
			duplicate := c.Servers[0].Locations[0]
			duplicate.Match.Path = "/other"
			c.Servers[0].Locations = append(c.Servers[0].Locations, duplicate)
		},
	} {
		ambiguous := cloneProposalScope(t, cfg)
		mutate(ambiguous)
		if _, ok := proposalRouteSelector(ambiguous, "route-a"); ok {
			t.Fatal("duplicate route ID or selector was accepted")
		}
	}
	if _, ok := proposalRouteSelector(nil, "route-a"); ok {
		t.Fatal("nil source was accepted")
	}
	if _, ok := proposalRouteSelector(cfg, "missing"); ok {
		t.Fatal("missing route was accepted")
	}
}

func TestProposalPreservesExplicitEmptyMIMEOverride(t *testing.T) {
	before := proposalScopeFixture(t)
	empty := map[string]string{}
	before.Servers[0].Locations[0].MIME = &config.MIMEConfig{Types: &empty}
	candidate := cloneProposalScope(t, before)
	if candidate.Servers[0].Locations[0].MIME == nil || candidate.Servers[0].Locations[0].MIME.Types == nil {
		t.Fatal("fixture lost the explicit empty MIME override")
	}
	candidate.Servers[0].Locations[0].ProxyPass = "http://pool"
	if !proposalOnlyRouteTarget(before, candidate, "route-a", "http://pool") {
		t.Fatal("equivalent empty MIME maps must preserve the override")
	}
	candidate.Servers[0].Locations[0].MIME.Types = nil
	if proposalOnlyRouteTarget(before, candidate, "route-a", "http://pool") {
		t.Fatal("losing an explicit empty MIME override was accepted")
	}
}

func TestProposalOnlyHealthPath(t *testing.T) {
	before := proposalScopeFixture(t)
	candidate := cloneProposalScope(t, before)
	candidate.Upstreams[0].HealthCheck.Path = "/ready"
	if !proposalOnlyHealthPath(before, candidate, "pool", "/ready") {
		t.Fatal("one health path change should match")
	}
	for _, mutate := range []func(*config.Config){
		func(c *config.Config) { c.Upstreams[0].HealthCheck.Timeout = config.Duration(time.Second) },
		func(c *config.Config) { c.Upstreams[0].HealthCheck.Headers["Authorization"] = "different" },
		func(c *config.Config) { c.Upstreams[0].Servers[0].Address = "127.0.0.1:9999" },
		func(c *config.Config) { c.Upstreams = append(c.Upstreams, c.Upstreams[0]) },
		func(c *config.Config) { c.Servers[0].Locations[0].ProxyPass = "http://elsewhere" },
	} {
		extra := cloneProposalScope(t, candidate)
		mutate(extra)
		if proposalOnlyHealthPath(before, extra, "pool", "/ready") {
			t.Fatal("an extra health, member, or route change was accepted")
		}
	}
	disabled := cloneProposalScope(t, before)
	disabled.Upstreams[0].HealthCheck.Enabled = false
	tcp := cloneProposalScope(t, before)
	tcp.Upstreams[0].HealthCheck.Type = "tcp"
	for _, input := range []struct {
		before, after *config.Config
		pool, path    string
	}{
		{disabled, candidate, "pool", "/ready"},
		{tcp, candidate, "pool", "/ready"},
		{before, candidate, "missing", "/ready"},
		{before, before, "pool", "/old"},
		{nil, candidate, "pool", "/ready"},
		{before, nil, "pool", "/ready"},
	} {
		if proposalOnlyHealthPath(input.before, input.after, input.pool, input.path) {
			t.Fatal("ineligible or absent health change was accepted")
		}
	}
}

func TestProposalHealthDeclinesUnpreservableOrUnboundedChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(source, effective *config.Config, intent *adminapi.ProposalIntent)
		hint string
	}{
		{"missing serving pool", func(_ *config.Config, effective *config.Config, _ *adminapi.ProposalIntent) {
			effective.Upstreams = nil
		}, "does not resolve uniquely"},
		{"already using the intended probe", func(_, _ *config.Config, intent *adminapi.ProposalIntent) {
			intent.ReadinessPath = "/old"
		}, "not a different disclosed literal path"},
		{"private body matcher", func(source, effective *config.Config, _ *adminapi.ProposalIntent) {
			source.Upstreams[0].HealthCheck.ExpectBody = "private-probe-marker"
			effective.Upstreams[0].HealthCheck.ExpectBody = "private-probe-marker"
		}, "cannot export the preserved health policy safely"},
		{"unmatched member", func(_, _ *config.Config, intent *adminapi.ProposalIntent) {
			intent.Member = "127.0.0.1:9999"
		}, "cannot be bound to one configured member"},
		{"undisclosed consumers", func(source, effective *config.Config, _ *adminapi.ProposalIntent) {
			route := source.Servers[0].Locations[0]
			for range maxProposalConsumers {
				source.Servers[0].Locations = append(source.Servers[0].Locations, route)
				effective.Servers[0].Locations = append(effective.Servers[0].Locations, route)
			}
		}, "complete route consumer list cannot be disclosed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := proposalScopeFixture(t)
			source.Servers[0].Locations[0].ProxyPass = "http://pool"
			effective := cloneProposalScope(t, source)
			finding := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{Pool: "pool", PoolScheme: "http"}}
			intent := adminapi.ProposalIntent{OwnerReference: "service-owner", Member: "127.0.0.1:8080", ReadinessPath: "/new"}
			tc.edit(source, effective, &intent)
			recipe, rejection := deriveHealthProposal(source, effective, finding, intent)
			if recipe.op.Op != "" || rejection == nil || rejection.Code != adminapi.CodeInvalidRequest ||
				!strings.Contains(rejection.Message, tc.hint) || strings.Contains(rejection.Message, "private-probe-marker") {
				t.Fatalf("want actionable refusal with no operation, got %+v", rejection)
			}
		})
	}
}

func TestProposalHealthDisclosesDistinctVirtualHostConsumers(t *testing.T) {
	cfg := proposalScopeFixture(t)
	first := &cfg.Servers[0]
	first.ServerNames = []string{"first.example.test"}
	first.Locations[0].RouteID = nil
	first.Locations[0].ProxyPass = "http://pool"
	second := *first
	second.ServerNames = []string{"second.example.test"}
	cfg.Servers = append(cfg.Servers, second)
	consumers, ok := proposalPoolConsumers(cfg, "pool")
	if !ok || len(consumers) != 2 || consumers[0].Listen != consumers[1].Listen ||
		consumers[0].Match != consumers[1].Match || consumers[0].Path != consumers[1].Path ||
		!slices.Equal(consumers[0].ServerNames, []string{"first.example.test"}) ||
		!slices.Equal(consumers[1].ServerNames, []string{"second.example.test"}) {
		t.Fatalf("same-listener consumers are not distinguishable: %+v", consumers)
	}
	for _, tc := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"same selector with no route IDs", func(cfg *config.Config) {
			cfg.Servers[1].ServerNames = cfg.Servers[0].ServerNames
		}},
		{"unresolved server name", func(cfg *config.Config) {
			cfg.Servers[1].ServerNames = []string{"${env:PRIVATE_SERVER_NAME}"}
		}},
		{"too many server names", func(cfg *config.Config) {
			cfg.Servers[1].ServerNames = make([]string, 33)
			for i := range cfg.Servers[1].ServerNames {
				cfg.Servers[1].ServerNames[i] = fmt.Sprintf("host-%d.example.test", i)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unsafe := cloneProposalScope(t, cfg)
			tc.edit(unsafe)
			finding := adminapi.Diagnosis{Scope: adminapi.DiagnosisScope{Pool: "pool", PoolScheme: "http"}}
			intent := adminapi.ProposalIntent{OwnerReference: "service-owner", Member: "127.0.0.1:8080", ReadinessPath: "/new"}
			recipe, rejection := deriveHealthProposal(unsafe, unsafe, finding, intent)
			if recipe.op.Op != "" || rejection == nil || !strings.Contains(rejection.Message, "complete route consumer list") {
				t.Fatalf("unsafe consumer was disclosed: %+v %+v", recipe, rejection)
			}
		})
	}
}

func TestProposalOnlyRouteRate(t *testing.T) {
	before := proposalScopeFixture(t)
	candidate := cloneProposalScope(t, before)
	candidate.Servers[0].Locations[0].RateLimit.Rate = 5
	if !proposalOnlyRouteRate(before, candidate, "route-a", 5) {
		t.Fatal("one tighter rate should match")
	}

	for _, mutate := range []func(*config.Config){
		func(c *config.Config) { c.Servers[0].Locations[0].RateLimit.Burst = 5 },
		func(c *config.Config) { c.Servers[0].Locations[0].RateLimit.Key = "header:X-Client" },
		func(c *config.Config) { c.Servers[0].Locations[0].RateLimit.Enabled = false },
		func(c *config.Config) { c.Upstreams[0].HealthCheck.Path = "/other" },
	} {
		extra := cloneProposalScope(t, candidate)
		mutate(extra)
		if proposalOnlyRouteRate(before, extra, "route-a", 5) {
			t.Fatal("an extra rate or unrelated change was accepted")
		}
	}
	for _, rate := range []int{0, -1, 10, 11} {
		if proposalOnlyRouteRate(before, candidate, "route-a", rate) {
			t.Fatalf("invalid or non-tightening rate %d was accepted", rate)
		}
	}
	if proposalOnlyRouteRate(nil, candidate, "route-a", 5) ||
		proposalOnlyRouteRate(before, nil, "route-a", 5) {
		t.Fatal("absent configuration was accepted")
	}
}

func TestProposalExplicitRouteRateUsesSourcePresence(t *testing.T) {
	const source = `
[[servers]]
listen = "127.0.0.1:8081"
[[servers.locations]]
route_id = "other"
match = { type = "prefix", path = "/" }
return = 204
[[servers.locations]]
route_id = "route-a"
match = { type = "exact", path = "/api" }
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 10
burst = 20
key = "ip"
`
	for _, tc := range []struct {
		name, source, route string
		want, wantErr       bool
	}{
		{"explicit", source, "route-a", true, false},
		{"missing enabled", strings.Replace(source, "enabled = true\n", "", 1), "route-a", false, false},
		{"missing burst", strings.Replace(source, "burst = 20\n", "", 1), "route-a", false, false},
		{"missing key", strings.Replace(source, "key = \"ip\"\n", "", 1), "route-a", false, false},
		{"disabled", strings.Replace(source, "enabled = true", "enabled = false", 1), "route-a", false, false},
		{"other route", source, "other", false, false},
		{"missing route", source, "missing", false, false},
		{"duplicate ID", strings.Replace(source, `route_id = "other"`, `route_id = "route-a"`, 1), "route-a", false, false},
		{"malformed", source + "not-toml", "route-a", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := proposalExplicitRouteRate([]byte(tc.source), tc.route)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("explicit source fields = %v, error %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestProposalScopesAgainstNativePatchExecution(t *testing.T) {
	before := proposalScopeFixture(t)
	health := before.Upstreams[0].HealthCheck
	for _, tc := range []struct {
		name  string
		op    patchRequest
		check func(*config.Config, *config.Config) bool
	}{
		{
			name: "target",
			op: patchRequest{Op: "route_set_target", Listen: "127.0.0.1:8081", ServerNames: []string{},
				MatchType: "prefix", Path: "/", Target: "http://pool"},
			check: func(a, b *config.Config) bool { return proposalOnlyRouteTarget(a, b, "route-a", "http://pool") },
		},
		{
			name: "health",
			op: patchRequest{Op: "upstream_set_health_check", Upstream: "pool",
				HealthCheck: &upstreamHealthCheck{
					Enabled: true, Type: health.Type, Path: "/ready", Interval: time.Duration(health.Interval).String(),
					Timeout: time.Duration(health.Timeout).String(), HealthyThreshold: health.HealthyThreshold,
					UnhealthyThreshold: health.UnhealthyThreshold, ExpectStatus: health.ExpectStatus,
					ExpectBody: health.ExpectBody, Service: health.Service, Host: health.Host,
				}},
			check: func(a, b *config.Config) bool { return proposalOnlyHealthPath(a, b, "pool", "/ready") },
		},
		{
			name: "rate",
			op: patchRequest{Op: "route_set_rate_limit", Listen: "127.0.0.1:8081", ServerNames: []string{},
				MatchType: "prefix", Path: "/", RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(5), Burst: ptr(20), Key: ptr("ip")}},
			check: func(a, b *config.Config) bool { return proposalOnlyRouteRate(a, b, "route-a", 5) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execution, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: before}, "", []patchRequest{tc.op})
			if err != nil {
				t.Fatal(err)
			}
			if !execution.Valid {
				t.Fatalf("native preview is invalid: %+v (%v)", execution.ValidationErrors, config.Validate(execution.CandidateEffective))
			}
			if !tc.check(before, execution.CandidateConfig) || !tc.check(execution.BeforeEffective, execution.CandidateEffective) {
				t.Fatal("native configured or effective candidate changed more than the intended field")
			}
		})
	}
}
