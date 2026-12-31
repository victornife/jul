// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
)

// diffHas reports whether any entry across additions/removals/modifications
// has a Detail containing substr.
func diffHas(d ConfigDiff, substr string) bool {
	for _, group := range [][]DiffEntry{d.Additions, d.Removals, d.Modifications} {
		for _, e := range group {
			if strings.Contains(e.Detail, substr) {
				return true
			}
		}
	}
	return false
}

func warnHas(d ConfigDiff, substr string) bool {
	for _, w := range d.Warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

func TestDiffReportsServingOrderChanges(t *testing.T) {
	firstID, secondID := "first", "second"
	first := config.LocationConfig{RouteID: &firstID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"},
		Return: 200, Auth: &config.AuthConfig{Allow: []string{"10.0.0.0/8"}}}
	second := config.LocationConfig{RouteID: &secondID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"},
		Return: 200, Auth: &config.AuthConfig{Allow: []string{"0.0.0.0/0"}}}
	before := &config.Config{
		Servers: []config.ServerConfig{{Listen: ":8080", Locations: []config.LocationConfig{first, second}, Plugins: []string{"a", "b"}}},
		Upstreams: []config.UpstreamConfig{{Name: "backend", Servers: []config.UpstreamServer{
			{Address: "a:80"}, {Address: "b:80"},
		}}},
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0], after.Servers[0].Locations[1] = after.Servers[0].Locations[1], after.Servers[0].Locations[0]
	after.Servers[0].Plugins[0], after.Servers[0].Plugins[1] = after.Servers[0].Plugins[1], after.Servers[0].Plugins[0]
	after.Upstreams[0].Servers[0], after.Upstreams[0].Servers[1] = after.Upstreams[0].Servers[1], after.Upstreams[0].Servers[0]
	diff := diffConfigs(before, after)
	for _, detail := range []string{"route order", "plugin order", "backend order"} {
		if !diffHas(diff, detail) {
			t.Errorf("diff did not report %s", detail)
		}
	}
}

func TestDiffReportsRouteReorderWithAddition(t *testing.T) {
	firstID, secondID, thirdID := "first", "second", "third"
	first := config.LocationConfig{RouteID: &firstID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: 403}
	second := config.LocationConfig{RouteID: &secondID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: 200}
	third := config.LocationConfig{RouteID: &thirdID, Match: config.MatchConfig{Type: "regex", Path: "^/new/"}, Return: 200}
	before := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080", Locations: []config.LocationConfig{first, second}}}}
	after := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080", Locations: []config.LocationConfig{second, first, third}}}}
	if diff := diffConfigs(before, after); !diffHas(diff, "route order") {
		t.Fatal("route reorder was hidden by an added route")
	}
}

func TestDiffReportsRouteChangesInCollidingServerIndex(t *testing.T) {
	firstID, secondID := "first", "second"
	first := config.LocationConfig{RouteID: &firstID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: 403}
	second := config.LocationConfig{RouteID: &secondID, Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: 200}
	before := &config.Config{Servers: []config.ServerConfig{
		{Listen: ":8080", ServerNames: []string{"shared", "one"}, Locations: []config.LocationConfig{first, second}},
		{Listen: ":8080", ServerNames: []string{"shared", "two"}, Locations: []config.LocationConfig{first}},
	}}
	after := &config.Config{Servers: []config.ServerConfig{
		{Listen: ":8080", ServerNames: []string{"shared", "one"}, Locations: []config.LocationConfig{second, first}},
		before.Servers[1],
	}}
	if diff := diffConfigs(before, after); !diffHas(diff, "route order") {
		t.Fatal("route reorder was hidden by a colliding server index")
	}
}

func TestDiffCorrelatesDuplicateRoutesInDeclarationOrder(t *testing.T) {
	first := config.LocationConfig{Match: config.MatchConfig{Path: "/"}, Return: 200,
		RateLimit: &config.RateLimitConfig{Enabled: true, Rate: 100}}
	second := config.LocationConfig{Match: config.MatchConfig{Path: "/"}, Return: 403}
	unlimited := config.LocationConfig{Match: config.MatchConfig{Path: "/"}, Return: 200}
	tests := []struct {
		name                string
		before, after       []config.LocationConfig
		additions, removals int
		wantRateLimitChange bool
	}{
		{"unchanged", []config.LocationConfig{first, second}, []config.LocationConfig{first, second}, 0, 0, false},
		{"addition", []config.LocationConfig{first}, []config.LocationConfig{first, second}, 1, 0, false},
		{"removal and effective policy change", []config.LocationConfig{first, second}, []config.LocationConfig{unlimited}, 0, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080", Locations: tt.before}}}
			after := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080", Locations: tt.after}}}
			diff := diffConfigs(before, after)
			if len(diff.Additions) != tt.additions || len(diff.Removals) != tt.removals {
				t.Fatalf("additions=%+v removals=%+v", diff.Additions, diff.Removals)
			}
			if tt.name == "unchanged" && len(diff.Affected) != 0 {
				t.Fatalf("unchanged duplicates reported a change: %+v", diff.Modifications)
			}
			if got := diffHas(diff, "rate-limit override on route"); got != tt.wantRateLimitChange {
				t.Fatalf("rate-limit policy change reported=%v, diff=%+v", got, diff)
			}
		})
	}
}

func TestDiffCorrelatesDuplicateServers(t *testing.T) {
	first := config.ServerConfig{Listen: ":8080", ServerNames: []string{"example"},
		ReadHeaderTimeout: config.Duration(5e9), Locations: []config.LocationConfig{{
			Match: config.MatchConfig{Path: "/api"}, Return: 200,
			RateLimit: &config.RateLimitConfig{Enabled: true, Rate: 10},
		}}}
	second := config.ServerConfig{Listen: ":8080", ServerNames: []string{"example"},
		ReadHeaderTimeout: config.Duration(30e9)}
	configWith := func(servers ...config.ServerConfig) *config.Config { return &config.Config{Servers: servers} }
	t.Run("unchanged", func(t *testing.T) {
		diff := diffConfigs(configWith(first, second), configWith(first, second))
		if len(diff.Affected) != 0 {
			t.Fatalf("unchanged servers reported changes: %+v", diff.Affected)
		}
	})
	t.Run("addition", func(t *testing.T) {
		diff := diffConfigs(configWith(first), configWith(first, second))
		if len(diff.Additions) != 1 || diff.Additions[0].Kind != "server" || diffHas(diff, "read header timeout") {
			t.Fatalf("duplicate addition was misreported: additions=%+v modifications=%+v", diff.Additions, diff.Modifications)
		}
	})
	t.Run("removal", func(t *testing.T) {
		diff := diffConfigs(configWith(first, second), configWith(first))
		if len(diff.Removals) != 1 || diff.Removals[0].Kind != "server" || diffHas(diff, "read header timeout") {
			t.Fatalf("duplicate removal was misreported: removals=%+v modifications=%+v", diff.Removals, diff.Modifications)
		}
	})
	t.Run("add first", func(t *testing.T) {
		diff := diffConfigs(configWith(first), configWith(second, first))
		if !diffHas(diff, "Add server block") || !diffHas(diff, "read header timeout") {
			t.Fatalf("effective listener timeout change missed: additions=%+v modifications=%+v", diff.Additions, diff.Modifications)
		}
	})
	t.Run("remove first", func(t *testing.T) {
		diff := diffConfigs(configWith(first, second), configWith(second))
		if !diffHas(diff, "Remove server block") || !diffHas(diff, "read header timeout") {
			t.Fatalf("effective listener timeout change missed: removals=%+v modifications=%+v", diff.Removals, diff.Modifications)
		}
	})
	t.Run("effective route policy", func(t *testing.T) {
		changed := first
		changed.Locations = append([]config.LocationConfig(nil), first.Locations...)
		changed.Locations[0].RateLimit = nil
		diff := diffConfigs(configWith(first, second), configWith(changed, second))
		if !diffHas(diff, "rate-limit override on route") {
			t.Fatalf("first server's policy change was hidden: %+v", diff.Modifications)
		}
	})
}

func TestDiffServerNameOrderDoesNotRemoveServer(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080", ServerNames: []string{"b.example", "a.example"},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080", ServerNames: []string{"a.example", "b.example"},
	}}}
	diff := diffConfigs(before, after)
	if len(diff.Affected) != 0 || len(diff.Warnings) != 0 {
		t.Fatalf("server_names reorder reported as a removal: affected=%v warnings=%v", diff.Affected, diff.Warnings)
	}
}

func TestDiffReportsEffectiveListenerTimeoutAfterServerOrderChanges(t *testing.T) {
	first := config.ServerConfig{Listen: ":8080", ServerNames: []string{"a"}, ReadHeaderTimeout: config.Duration(5e9), MaxHeaderBytes: config.Size(1024)}
	second := config.ServerConfig{Listen: ":8080", ServerNames: []string{"b"}, ReadHeaderTimeout: config.Duration(9e9), MaxHeaderBytes: config.Size(2048)}
	for _, tt := range []struct {
		name                   string
		before, after          []config.ServerConfig
		oldTimeout, newTimeout string
	}{
		{"removal", []config.ServerConfig{first, second}, []config.ServerConfig{second}, "5s", "9s"},
		{"addition", []config.ServerConfig{second}, []config.ServerConfig{first, second}, "9s", "5s"},
		{"reorder", []config.ServerConfig{first, second}, []config.ServerConfig{second, first}, "5s", "9s"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			diff := diffConfigs(&config.Config{Servers: tt.before}, &config.Config{Servers: tt.after})
			if !diffHas(diff, "servers.*.max_header_bytes") {
				t.Error("effective max_header_bytes change missing from preview")
			}
			for _, entry := range diff.Modifications {
				if strings.Contains(entry.Detail, "read header timeout") && entry.Before == tt.oldTimeout && entry.After == tt.newTimeout {
					return
				}
			}
			t.Fatalf("effective listener timeout %s -> %s missing from preview", tt.oldTimeout, tt.newTimeout)
		})
	}
}

// TestDiffConfigsExportedWrapper pins that the exported DiffConfigs (used by
// the app composition root to build adopt-preview diffs without importing
// admin's unexported diff internals) delegates to diffConfigs verbatim.
func TestDiffConfigsExportedWrapper(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			ProxyPass: "http://127.0.0.1:3000",
		}},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			ProxyPass: "http://127.0.0.1:4000",
		}},
	}}}
	got := DiffConfigs(before, after)
	want := diffConfigs(before, after)
	if len(got.Modifications) != len(want.Modifications) || !diffHas(got, "Change target of route") {
		t.Fatalf("DiffConfigs() = %+v, want equivalent to diffConfigs() = %+v", got, want)
	}
}

func TestDiffGlobalInspectionFields(t *testing.T) {
	before := &config.Config{}
	maxBytes := config.Size(128 << 20)
	maxResponseHeaderBytes := config.Size(128 << 10)
	queueTimeout := config.Duration(0)
	bodyTimeout := config.Duration(30 * time.Second)
	after := &config.Config{
		Global: config.GlobalConfig{
			Inspection: config.InspectionConfig{
				Mode:                     "observe",
				MaxBufferedBytes:         &maxBytes,
				MaxResponseHeaderBytes:   &maxResponseHeaderBytes,
				MaxConcurrentEvaluations: 4,
				EvaluationQueueTimeout:   &queueTimeout,
				BodyTimeout:              &bodyTimeout,
			},
		},
	}
	d := diffConfigs(before, after)
	for _, field := range []string{
		"process-wide inspection governor mode",
		"process-wide inspection byte ceiling",
		"process-wide response-header accounting ceiling",
		"process-wide inspection evaluation slots",
		"process-wide inspection evaluation queue timeout",
		"process-wide inspected-body receive timeout",
	} {
		if !diffHas(d, field) {
			t.Errorf("expected inspection diff for %q, got %+v", field, d.Modifications)
		}
	}
}

func TestDiffLocationActionAndTarget(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			ProxyPass: "http://127.0.0.1:3000",
		}},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			ProxyPass: "http://127.0.0.1:4000",
		}},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change target of route") {
		t.Fatalf("expected target change to be reported, got %+v", d)
	}
	if !warnHas(d, "redirects matching traffic") {
		t.Fatalf("expected target-change warning, got %+v", d.Warnings)
	}
}

func TestDiffRouteAuthCacheRateLimit(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match: config.MatchConfig{Type: "prefix", Path: "/api"},
			Root:  "/srv",
		}},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/api"},
			Root:      "/srv",
			Auth:      &config.AuthConfig{},
			Cache:     true,
			RateLimit: &config.RateLimitConfig{Rate: 10, Burst: 20},
		}},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "access control on route") {
		t.Errorf("expected auth toggle, got %+v", d)
	}
	if !diffHas(d, "response cache on route") {
		t.Errorf("expected cache toggle, got %+v", d)
	}
	if !diffHas(d, "rate-limit override on route") {
		t.Errorf("expected rate-limit override, got %+v", d)
	}
	if !warnHas(d, "serving private responses") {
		t.Errorf("expected cache-on-auth warning, got %+v", d.Warnings)
	}
}

// TestDiffLocationWAFAdvanced proves a per-location override's advanced SecLang
// fields — block status, request-body limit, response-body inspection — are
// reported in the diff, so the guided editor's full-field edits surface in the
// Validate → Diff → Apply review instead of landing silently.
func TestDiffLocationWAFAdvanced(t *testing.T) {
	loc := func(status int, limit config.Size, respCheck bool) config.LocationConfig {
		return config.LocationConfig{
			Match: config.MatchConfig{Type: "prefix", Path: "/api"},
			WAF: &config.WAFConfig{
				Enabled:           true,
				Mode:              "block",
				BlockStatus:       status,
				RequestBodyLimit:  limit,
				ResponseBodyCheck: respCheck,
				InlineRules:       `SecRule ARGS "@rx evil" "id:1,deny"`,
			},
		}
	}
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen:    ":8080",
		Locations: []config.LocationConfig{loc(403, config.Size(128<<10), false)},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen:    ":8080",
		Locations: []config.LocationConfig{loc(429, config.Size(64<<10), true)},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change WAF block status on route prefix /api") {
		t.Errorf("expected block-status change, got %+v", d)
	}
	if !diffHas(d, "Change WAF request body limit on route prefix /api") {
		t.Errorf("expected request-body-limit change, got %+v", d)
	}
	if !diffHas(d, "Enable WAF response-body inspection on route prefix /api") {
		t.Errorf("expected response-body inspection toggle, got %+v", d)
	}
}

func TestDiffTLSMinVersionAndACME(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443",
		TLS: &config.TLSConfig{
			Enabled:    true,
			MinVersion: "1.3",
			ACME:       &config.ACMEConfig{Enabled: true, CA: "letsencrypt"},
		},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443",
		TLS: &config.TLSConfig{
			Enabled:    true,
			MinVersion: "1.2",
			ACME:       &config.ACMEConfig{Enabled: true, CA: "letsencrypt-staging"},
		},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change TLS minimum version") {
		t.Errorf("expected min version change, got %+v", d)
	}
	if !warnHas(d, "weakens transport security") {
		t.Errorf("expected min version warning, got %+v", d.Warnings)
	}
	if !diffHas(d, "Change ACME directory (CA)") {
		t.Errorf("expected ACME CA change, got %+v", d)
	}
}

func TestDiffMTLSToggle(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443",
		TLS:    &config.TLSConfig{Enabled: true},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443",
		TLS: &config.TLSConfig{
			Enabled:    true,
			ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: "/etc/ca.pem"},
		},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "mutual TLS") {
		t.Errorf("expected mTLS enable, got %+v", d)
	}
}

func TestDiffMTLSVerifySAN(t *testing.T) {
	mk := func(sans ...string) *config.Config {
		return &config.Config{Servers: []config.ServerConfig{{
			Listen: ":443",
			TLS: &config.TLSConfig{
				Enabled:    true,
				ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: "/etc/ca.pem", VerifySAN: sans},
			},
		}}}
	}
	d := diffConfigs(mk("svc-a.internal"), mk("svc-a.internal", "svc-b.internal"))
	if !diffHas(d, "Change mutual TLS SAN allow-list") {
		t.Errorf("expected verify_san change to be diffed, got %+v", d)
	}
	if !warnHas(d, "SAN allow-list") {
		t.Errorf("expected verify_san change warning, got %+v", d.Warnings)
	}
	// No change must not emit a diff entry.
	if d2 := diffConfigs(mk("svc-a.internal"), mk("svc-a.internal")); diffHas(d2, "SAN allow-list") {
		t.Errorf("unexpected verify_san diff for identical lists, got %+v", d2)
	}
}

func TestDiffUpstreamBackendsAndRetries(t *testing.T) {
	before := &config.Config{Upstreams: []config.UpstreamConfig{{
		Name:     "app",
		Strategy: "round_robin",
		MaxFails: 3,
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:3000", Weight: 1}},
	}}}
	after := &config.Config{Upstreams: []config.UpstreamConfig{{
		Name:     "app",
		Strategy: "least_conn",
		MaxFails: 0,
		Servers: []config.UpstreamServer{
			{Address: "127.0.0.1:3000", Weight: 2},
			{Address: "127.0.0.1:3001", Weight: 1},
		},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change load-balancing strategy") {
		t.Errorf("expected strategy change, got %+v", d)
	}
	if !diffHas(d, "Add backend 127.0.0.1:3001") {
		t.Errorf("expected backend addition, got %+v", d)
	}
	if !diffHas(d, "Change weight of backend 127.0.0.1:3000") {
		t.Errorf("expected weight change, got %+v", d)
	}
	if !diffHas(d, "Change max_fails") {
		t.Errorf("expected max_fails change, got %+v", d)
	}
	if !warnHas(d, "disables passive health checking") {
		t.Errorf("expected max_fails=0 warning, got %+v", d.Warnings)
	}
}

func TestDiffUpstreamHealthAndDiscovery(t *testing.T) {
	before := &config.Config{Upstreams: []config.UpstreamConfig{{
		Name:        "app",
		Servers:     []config.UpstreamServer{{Address: "127.0.0.1:3000", Weight: 1}},
		HealthCheck: &config.HealthCheckConfig{Enabled: true, Type: "http", Path: "/healthz", Interval: config.Duration(5e9), Timeout: config.Duration(2e9)},
		Discovery:   &config.DiscoveryConfig{Type: "dns", Target: "svc:8080", Refresh: config.Duration(30e9)},
	}}}
	after := &config.Config{Upstreams: []config.UpstreamConfig{{
		Name:        "app",
		Servers:     []config.UpstreamServer{{Address: "127.0.0.1:3000", Weight: 1}},
		HealthCheck: &config.HealthCheckConfig{Enabled: true, Type: "http", Path: "/ready", Interval: config.Duration(10e9), Timeout: config.Duration(2e9)},
		Discovery:   &config.DiscoveryConfig{Type: "dns", Target: "svc:9090", Refresh: config.Duration(15e9)},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change health-check path") {
		t.Errorf("expected health-check path change, got %+v", d)
	}
	if !diffHas(d, "Change health-check interval") {
		t.Errorf("expected health-check interval change, got %+v", d)
	}
	if !diffHas(d, "Change discovery target") {
		t.Errorf("expected discovery target change, got %+v", d)
	}
	if !diffHas(d, "Change discovery refresh interval") {
		t.Errorf("expected discovery refresh change, got %+v", d)
	}

	// Enable/disable health checks and switch the discovery provider type.
	on := &config.Config{Upstreams: []config.UpstreamConfig{{Name: "app", Servers: before.Upstreams[0].Servers, HealthCheck: &config.HealthCheckConfig{Enabled: true, Type: "tcp", Interval: config.Duration(5e9), Timeout: config.Duration(2e9)}}}}
	off := &config.Config{Upstreams: []config.UpstreamConfig{{Name: "app", Servers: before.Upstreams[0].Servers}}}
	if d := diffConfigs(off, on); !diffHas(d, "Enable active health checks") {
		t.Errorf("expected health-check enable, got %+v", d)
	}
	if d := diffConfigs(on, off); !diffHas(d, "Disable active health checks") {
		t.Errorf("expected health-check disable, got %+v", d)
	}
}

func TestDiffKubernetesWithdrawalPolicy(t *testing.T) {
	configured := func(enabled bool) *config.Config {
		return &config.Config{Upstreams: []config.UpstreamConfig{{
			Name: "api",
			Discovery: &config.DiscoveryConfig{
				Type:       "kubernetes",
				Kubernetes: &config.KubernetesDiscovery{Namespace: "workloads", Service: "api", AuthoritativeEmpty: enabled},
			},
		}}}
	}
	const detail = "Change whether Kubernetes can withdraw all backends of api"
	for _, tc := range []struct {
		old, new      bool
		before, after string
	}{
		{false, true, "false", "true"},
		{true, false, "true", "false"},
	} {
		d := diffConfigs(configured(tc.old), configured(tc.new))
		if len(d.Modifications) != 1 {
			t.Fatalf("want one withdrawal change, got %+v", d.Modifications)
		}
		change := d.Modifications[0]
		if change.Detail != detail || change.Name != "api" || change.Before != tc.before || change.After != tc.after ||
			change.LifecycleClass != lifecycle.HotReloadClass.String() {
			t.Errorf("preview must explain the hot-reloadable withdrawal change for api: %+v", change)
		}
	}
	if d := diffConfigs(configured(true), configured(true)); diffHas(d, detail) {
		t.Errorf("unchanged withdrawal policy should not appear in the preview: %+v", d)
	}
}

func TestDiffGlobalCacheCompressionRateLimit(t *testing.T) {
	before := &config.Config{
		Cache:       config.CacheConfig{Enabled: true, DefaultTTL: config.Duration(0)},
		Compression: config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip"}},
		RateLimit:   config.RateLimitConfig{Enabled: true, Rate: 100, Burst: 100},
	}
	after := &config.Config{
		Cache:       config.CacheConfig{Enabled: true, DiskPath: "/var/cache", MaxEntrySize: config.Size(128 << 20), Lock: true, LockTimeout: config.Duration(3 * time.Second), RangeEnabled: true, MaxRanges: 4, TagHeaders: []string{"Cache-Tag"}, StripTagHeaders: config.Bool(true)},
		Compression: config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip", "br"}},
		RateLimit:   config.RateLimitConfig{Enabled: false},
	}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change cache disk path") {
		t.Errorf("expected cache disk change, got %+v", d)
	}
	if !diffHas(d, "Change cache maximum entry size") {
		t.Errorf("expected cache max_entry_size change, got %+v", d)
	}
	if !diffHas(d, "Enable cache range serving") {
		t.Errorf("expected cache range_enabled change, got %+v", d)
	}
	if !diffHas(d, "Change cache maximum ranges") {
		t.Errorf("expected cache max_ranges change, got %+v", d)
	}
	if !diffHas(d, "Change cache origin tag headers") {
		t.Errorf("expected cache tag_headers change, got %+v", d)
	}
	if !diffHas(d, "Enable stripping of cache tag headers") {
		t.Errorf("expected cache strip_tag_headers change, got %+v", d)
	}
	if !diffHas(d, "Enable cache fill lock") {
		t.Errorf("expected cache fill-lock enable, got %+v", d)
	}
	if !diffHas(d, "Change cache fill-lock timeout") {
		t.Errorf("expected cache fill-lock timeout change, got %+v", d)
	}
	if dDisable := diffConfigs(after, before); !diffHas(dDisable, "Disable cache fill lock") || !diffHas(dDisable, "Disable stripping of cache tag headers") {
		t.Errorf("expected cache fill-lock and strip_tag_headers disable, got %+v", dDisable)
	}
	cacheOff := &config.Config{Cache: config.CacheConfig{Enabled: false}}
	cacheOnOnly := &config.Config{Cache: after.Cache}
	dEnableCache := diffConfigs(cacheOff, cacheOnOnly)
	if !diffHas(dEnableCache, "Enable the response cache") || len(dEnableCache.Modifications) != 1 {
		t.Errorf("expected single cache enable entry covering range_enabled/max_ranges, got %+v", dEnableCache.Modifications)
	}
	dDisableCache := diffConfigs(cacheOnOnly, cacheOff)
	if !diffHas(dDisableCache, "Disable the response cache") || len(dDisableCache.Modifications) != 1 {
		t.Errorf("expected single cache disable entry covering range_enabled/max_ranges, got %+v", dDisableCache.Modifications)
	}
	cacheDormantEdit := &config.Config{Cache: config.CacheConfig{Enabled: false, RangeEnabled: true, MaxRanges: 4}}
	if dDormant := diffConfigs(cacheOff, cacheDormantEdit); len(dDormant.Modifications) != 0 {
		t.Errorf("expected disabled cache field edits to be covered without fallback rows, got %+v", dDormant.Modifications)
	}
	if !diffHas(d, "Change compression encoders") {
		t.Errorf("expected compression encoders change, got %+v", d)
	}
	if !diffHas(d, "Disable global rate limiting") {
		t.Errorf("expected rate-limit disable, got %+v", d)
	}
	if !warnHas(d, "request floods") {
		t.Errorf("expected rate-limit warning, got %+v", d.Warnings)
	}
}

// TestDiffGlobalWAFBuildTag verifies that enabling the global WAF reports the
// toggle and warns it only enforces in a waf-tagged build, mirroring the
// plugins/streams/tracing build-tag disclosures.
func TestDiffGlobalWAFBuildTag(t *testing.T) {
	mk := func(enabled bool) *config.Config {
		return &config.Config{WAF: config.WAFConfig{Enabled: enabled, Mode: "block"}}
	}
	// Enable from disabled: the toggle plus the build-tag warning.
	d := diffConfigs(mk(false), mk(true))
	if !diffHas(d, "Enable global WAF") {
		t.Errorf("expected WAF enable entry, got %+v", d)
	}
	if !warnHas(d, "waf tag") {
		t.Errorf("expected waf build-tag warning, got %+v", d.Warnings)
	}
	// Disable: the build-tag warning must not appear (only protection-loss).
	d = diffConfigs(mk(true), mk(false))
	if warnHas(d, "waf tag") {
		t.Errorf("did not expect build-tag warning on disable, got %+v", d.Warnings)
	}
}

func TestDiffGlobalTracing(t *testing.T) {
	tracing := func(tc config.TracingConfig) *config.Config {
		return &config.Config{Observability: config.ObservabilityConfig{Tracing: tc}}
	}

	// Enable from disabled: reports the toggle and warns about the otel build tag.
	d := diffConfigs(tracing(config.TracingConfig{}), tracing(config.TracingConfig{
		Enabled: true, Exporter: "otlp-grpc", Endpoint: "localhost:4317", SampleRatio: 1,
	}))
	if !diffHas(d, "Enable distributed tracing") {
		t.Errorf("expected tracing enable, got %+v", d)
	}
	if !warnHas(d, "otel") {
		t.Errorf("expected otel build-tag warning, got %+v", d.Warnings)
	}

	// Field changes on an already-enabled block, including a switch to insecure.
	before := tracing(config.TracingConfig{
		Enabled: true, Exporter: "otlp-grpc", Endpoint: "localhost:4317", SampleRatio: 1, ServiceName: "jul",
	})
	after := tracing(config.TracingConfig{
		Enabled: true, Exporter: "otlp-http", Endpoint: "http://collector:4318", SampleRatio: 0.1, ServiceName: "edge", Insecure: true,
	})
	d = diffConfigs(before, after)
	for _, want := range []string{
		"Change tracing exporter",
		"Change tracing collector endpoint",
		"Change tracing sample ratio",
		"Change tracing service name",
		"Change tracing transport security",
	} {
		if !diffHas(d, want) {
			t.Errorf("expected %q, got %+v", want, d)
		}
	}
	if !warnHas(d, "plaintext") {
		t.Errorf("expected insecure-transport warning, got %+v", d.Warnings)
	}

	// Disable from enabled.
	d = diffConfigs(before, tracing(config.TracingConfig{}))
	if !diffHas(d, "Disable distributed tracing") {
		t.Errorf("expected tracing disable, got %+v", d)
	}
}

func TestDiffServerTimeouts(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":8080",
		ReadTimeout: config.Duration(0),
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":8080",
		ReadTimeout: config.Duration(0),
	}}}
	// No change → no timeout entries.
	if d := diffConfigs(before, after); diffHas(d, "read timeout") {
		t.Errorf("did not expect timeout change, got %+v", d)
	}

	after2 := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080"}}}
	before2 := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":8080",
		ReadTimeout: config.Duration(30 * 1e9),
	}}}
	d := diffConfigs(before2, after2)
	if !diffHas(d, "read timeout") {
		t.Errorf("expected read timeout change, got %+v", d)
	}
	if !warnHas(d, "removes a safety bound") {
		t.Errorf("expected timeout-cleared warning, got %+v", d.Warnings)
	}
}

// TestDiffServerHostNames proves a route_rename that keeps the first host name
// (so the block still indexes to the same key) is reported as a clean host-name
// change with a routing warning, rather than being silently dropped.
func TestDiffServerHostNames(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":443",
		ServerNames: []string{"a.example", "old.example"},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":443",
		ServerNames: []string{"a.example", "new.example"},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Change host names") {
		t.Fatalf("expected a host-name change entry, got %+v", d)
	}
	if !warnHas(d, "Host/SNI") {
		t.Fatalf("expected a routing warning, got %+v", d.Warnings)
	}

	// Reordering the trailing names (with the first name unchanged, so the block
	// still indexes to the same key) is not reported as a change.
	base := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":443",
		ServerNames: []string{"a.example", "old.example", "z.example"},
	}}}
	reordered := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":443",
		ServerNames: []string{"a.example", "z.example", "old.example"},
	}}}
	if d := diffConfigs(base, reordered); diffHas(d, "Change host names") {
		t.Errorf("did not expect a change for reordered names, got %+v", d)
	}
}

// TestDiffLifecycleCompleteness verifies that changes to fields not explicitly
// compared by the high-level comparators are still surfaced by the
// registry-driven completeness pass.
func TestDiffLifecycleCompleteness(t *testing.T) {
	mk := func(h2c, http3 bool) *config.Config {
		return &config.Config{Servers: []config.ServerConfig{{
			Listen: ":8080",
			H2C:    h2c,
			HTTP3:  &config.HTTP3Config{Enabled: http3},
		}}}
	}
	d := diffConfigs(mk(false, false), mk(true, true))
	if !diffHas(d, "servers.*.h2c") {
		t.Errorf("expected lifecycle completeness entry for h2c, got %+v", d)
	}
	if !diffHas(d, "servers.*.http3") {
		t.Errorf("expected lifecycle completeness entry for http3, got %+v", d)
	}
	if !warnHas(d, "restart-required") {
		t.Errorf("expected restart-required warning for h2c/http3 change, got %+v", d.Warnings)
	}
}

// TestDiffAuthSubFieldsVisible (R8-09) ensures auth changes below the top-level
// toggle — CIDR lists, Basic file/realm, JWKS URL, JWT issuer/audience/algorithms,
// and forward-auth URL/headers — are reported individually instead of being
// absorbed by a broad lifecycle cover.
func TestDiffAuthSubFieldsVisible(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match: config.MatchConfig{Type: "prefix", Path: "/"},
			Auth: &config.AuthConfig{
				Allow: []string{"10.0.0.0/8"},
				JWT: &config.JWTAuthConfig{
					JWKSURL:    "https://auth.example.com/jwks",
					Issuer:     "old-issuer",
					Audience:   "old-audience",
					Algorithms: []string{"RS256"},
				},
				ForwardAuth: &config.ForwardAuthConfig{
					URL:                 "https://auth.example.com/check",
					AuthResponseHeaders: []string{"X-User"},
				},
			},
		}},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match: config.MatchConfig{Type: "prefix", Path: "/"},
			Auth: &config.AuthConfig{
				Allow: []string{"10.0.0.0/8", "192.168.0.0/16"},
				JWT: &config.JWTAuthConfig{
					JWKSURL:    "https://auth.example.com/jwks",
					Issuer:     "new-issuer",
					Audience:   "new-audience",
					Algorithms: []string{"RS256", "ES256"},
				},
				ForwardAuth: &config.ForwardAuthConfig{
					URL:                 "https://auth.example.com/verify",
					AuthResponseHeaders: []string{"X-User", "X-Role"},
				},
			},
		}},
	}}}
	d := diffConfigs(before, after)
	want := []string{
		"Change auth allow CIDRs",
		"Change JWT issuer",
		"Change JWT audience",
		"Change JWT allowed algorithms",
		"Change forward-auth URL",
		"Change forward-auth response headers",
	}
	for _, w := range want {
		if !diffHas(d, w) {
			t.Errorf("expected %q in diff, got %+v", w, d)
		}
	}
}

// TestDiffRateLimitEnabledAndMaxConnsVisible (R8-09) ensures rate-limit field
// changes beyond rate/burst/key — especially enabled and max_conns — are not
// hidden by the broad lifecycle cover on servers.*.locations.*.rate_limit.
func TestDiffRateLimitEnabledAndMaxConnsVisible(t *testing.T) {
	before := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			RateLimit: &config.RateLimitConfig{Enabled: false, Rate: 100, Burst: 200, Key: "ip", MaxConns: 0},
		}},
	}}}
	after := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			RateLimit: &config.RateLimitConfig{Enabled: true, Rate: 100, Burst: 200, Key: "ip", MaxConns: 50},
		}},
	}}}
	d := diffConfigs(before, after)
	if !diffHas(d, "Enable rate-limit") {
		t.Errorf("expected rate-limit enable to be reported, got %+v", d)
	}
	if !diffHas(d, "Change rate-limit max_conns") {
		t.Errorf("expected max_conns change to be reported, got %+v", d)
	}
}

// TestConfigDiffCoverMarksCanonicalDescendants prevents an aggregate diff row
// from being followed by duplicate registry-generated leaf rows.
func TestConfigDiffCoverMarksCanonicalDescendants(t *testing.T) {
	var d ConfigDiff
	d.cover("servers.*.tls")
	found := 0
	for _, entry := range lifecycle.Registry {
		if !strings.HasPrefix(entry.Path, "servers.*.tls.") {
			continue
		}
		found++
		if !d.coveredPaths[entry.Path] {
			t.Errorf("aggregate TLS coverage omitted canonical descendant %q", entry.Path)
		}
	}
	if found == 0 {
		t.Fatal("lifecycle registry has no TLS descendants; test fixture is stale")
	}
}
