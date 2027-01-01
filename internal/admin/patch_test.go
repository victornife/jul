// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"slices"
	"strings"
	"testing"

	"jul/internal/config"
)

// boolPtr returns a pointer to b, for building *bool patch fields in tests. It
// lives here (an untagged test file) so both the default and -tags console test
// builds can use it.
func boolPtr(b bool) *bool { return &b }

func patchTestConfig() *config.Config {
	return &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "prefix", Path: "/api"},
				ProxyPass: "http://old",
			}},
		}},
		Upstreams: []config.UpstreamConfig{{
			Name:    "pool",
			Servers: []config.UpstreamServer{{Address: "10.0.0.1:80", Weight: 1}},
		}},
	}
}

func TestApplyPatchRouteSetTarget(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/api", Target: "http://new"}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := c.Servers[0].Locations[0].ProxyPass; got != "http://new" {
		t.Errorf("proxy_pass = %q, want http://new", got)
	}
}

func TestApplyPatchRouteToggleCache(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{Op: "route_toggle_cache", Listen: ":8080", MatchType: "prefix", Path: "/api", Enabled: boolPtr(true)}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !c.Servers[0].Locations[0].Cache {
		t.Error("cache not enabled")
	}
}

func TestApplyPatchRouteToggleRateLimit(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{Op: "route_toggle_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api", Enabled: boolPtr(true)}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if c.Servers[0].Locations[0].RateLimit == nil || !c.Servers[0].Locations[0].RateLimit.Enabled {
		t.Error("rate limit not enabled")
	}
	if c.Servers[0].Locations[0].RateLimit.Rate != 100 {
		t.Errorf("rate = %d, want 100", c.Servers[0].Locations[0].RateLimit.Rate)
	}
	if c.Servers[0].Locations[0].RateLimit.Burst != 100 {
		t.Errorf("burst = %d, want 100", c.Servers[0].Locations[0].RateLimit.Burst)
	}
	if c.Servers[0].Locations[0].RateLimit.Key != "ip" {
		t.Errorf("key = %q, want ip", c.Servers[0].Locations[0].RateLimit.Key)
	}
}

// TestApplyPatchRouteTargetingDisambiguation proves the route target resolves to
// exactly one location even when a listen is shared by several virtual hosts and
// a path is reused under different match types: the wrong match type or wrong
// server-name set must not be silently patched, and a request that omits the
// disambiguators when the target is ambiguous must be rejected.
func TestApplyPatchRouteTargetingDisambiguation(t *testing.T) {
	newCfg := func() *config.Config {
		return &config.Config{
			Servers: []config.ServerConfig{
				{
					Listen:      ":443",
					ServerNames: []string{"a.example"},
					Locations: []config.LocationConfig{
						{Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://a-prefix"},
						{Match: config.MatchConfig{Type: "exact", Path: "/api"}, ProxyPass: "http://a-exact"},
					},
				},
				{
					Listen:      ":443",
					ServerNames: []string{"b.example"},
					Locations: []config.LocationConfig{
						{Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://b-prefix"},
					},
				},
			},
		}
	}

	// Targets the exact-match location on vhost a.example only.
	c := newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_target", Listen: ":443", ServerNames: []string{"a.example"},
		MatchType: "exact", Path: "/api", Target: "http://new",
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if c.Servers[0].Locations[1].ProxyPass != "http://new" {
		t.Errorf("exact location not updated: %q", c.Servers[0].Locations[1].ProxyPass)
	}
	if c.Servers[0].Locations[0].ProxyPass != "http://a-prefix" || c.Servers[1].Locations[0].ProxyPass != "http://b-prefix" {
		t.Error("a different location was modified")
	}

	// Targets vhost b.example specifically (same listen, same path+type as a's prefix).
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_target", Listen: ":443", ServerNames: []string{"b.example"},
		MatchType: "prefix", Path: "/api", Target: "http://new-b",
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if c.Servers[1].Locations[0].ProxyPass != "http://new-b" || c.Servers[0].Locations[0].ProxyPass != "http://a-prefix" {
		t.Error("server-name disambiguation targeted the wrong vhost")
	}

	// A wrong server-name set matches nothing.
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_target", Listen: ":443", ServerNames: []string{"missing.example"},
		MatchType: "prefix", Path: "/api", Target: "http://x",
	}); err == nil {
		t.Error("expected not-found error for an unknown server-name set")
	}

	// A wrong match type matches nothing even though the path exists.
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_target", Listen: ":443", ServerNames: []string{"a.example"},
		MatchType: "regex", Path: "/api", Target: "http://x",
	}); err == nil {
		t.Error("expected not-found error for a mismatched match type")
	}
}

// TestApplyPatchRouteAmbiguousRejected proves a target that resolves to more
// than one location is refused rather than silently patching the first.
func TestApplyPatchRouteAmbiguousRejected(t *testing.T) {
	c := &config.Config{
		Servers: []config.ServerConfig{{
			Listen:      ":443",
			ServerNames: []string{"a.example"},
			Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://one"},
				{Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://two"},
			},
		}},
	}
	_, err := applyPatch(c, patchRequest{
		Op: "route_set_target", Listen: ":443", ServerNames: []string{"a.example"},
		MatchType: "prefix", Path: "/api", Target: "http://x",
	})
	if err == nil {
		t.Fatal("expected an ambiguous-target error, got nil")
	}
	if c.Servers[0].Locations[0].ProxyPass != "http://one" || c.Servers[0].Locations[1].ProxyPass != "http://two" {
		t.Error("an ambiguous patch must not mutate any location")
	}
}

// TestApplyPatchLocationWAFSetAndClear proves a per-location WAF override can be
// created, updated, and removed through the structured patch ops, so the guided
// editor never has to splice nested [[servers.locations.waf]] TOML by hand.
func TestApplyPatchLocationWAFSetAndClear(t *testing.T) {
	c := patchTestConfig()
	loc := &c.Servers[0].Locations[0]
	if loc.WAF != nil {
		t.Fatal("fixture should start without a per-location WAF override")
	}

	// Create: a fresh override with block mode + CRS.
	summary, err := applyPatch(c, patchRequest{
		Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api",
		WAF: &locationWAF{Enabled: true, Mode: "block", CRSEnabled: true},
	})
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if loc.WAF == nil || !loc.WAF.Enabled || loc.WAF.Mode != "block" || !loc.WAF.CRSEnabled {
		t.Fatalf("override not created as expected: %+v", loc.WAF)
	}
	if summary == "" {
		t.Error("expected a non-empty summary")
	}

	// Update: switch to detect, drop CRS — the override is replaced wholesale
	// from the editor's full field set.
	if _, err := applyPatch(c, patchRequest{
		Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api",
		WAF: &locationWAF{Enabled: true, Mode: "detect", CRSEnabled: false},
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if loc.WAF == nil || loc.WAF.Mode != "detect" || loc.WAF.CRSEnabled {
		t.Fatalf("override not updated: %+v", loc.WAF)
	}

	// Clear: the override is removed so the location inherits the global policy.
	if _, err := applyPatch(c, patchRequest{
		Op: "location_waf_clear", Listen: ":8080", MatchType: "prefix", Path: "/api",
	}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if loc.WAF != nil {
		t.Errorf("override not cleared: %+v", loc.WAF)
	}
}

// TestApplyPatchLocationWAFSetDefaultsMode proves an empty mode defaults to
// "block" so a minimal payload produces an enforcing override.
func TestApplyPatchLocationWAFSetDefaultsMode(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api",
		WAF: &locationWAF{Enabled: true},
	}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := c.Servers[0].Locations[0].WAF; got == nil || got.Mode != "block" {
		t.Fatalf("empty mode should default to block, got %+v", got)
	}
}

// TestApplyPatchLocationWAFSetAdvanced proves the override carries the full
// SecLang field set — block status, paranoia, request-body limit, response-body
// inspection, rule files, inline rules — not just the basic knobs. As of Phase
// 4e the editor surfaces and seeds every field, so location_waf_set REPLACES the
// override wholesale and a save round-trips faithfully.
func TestApplyPatchLocationWAFSetAdvanced(t *testing.T) {
	c := patchTestConfig()

	if _, err := applyPatch(c, patchRequest{
		Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api",
		WAF: &locationWAF{
			Enabled:           true,
			Mode:              "block",
			CRSEnabled:        true,
			BlockStatus:       429,
			Paranoia:          3,
			RequestBodyLimit:  "256k",
			ResponseBodyCheck: true,
			DirectivesFiles:   []string{"/etc/jul/waf/custom.conf", " "},
			InlineRules:       `SecRule REQUEST_URI "@contains /x" "id:200,phase:1,deny"`,
		},
	}); err != nil {
		t.Fatalf("set: %v", err)
	}

	got := c.Servers[0].Locations[0].WAF
	if got == nil {
		t.Fatal("override not created")
	}

	var wantLimit config.Size
	if err := wantLimit.UnmarshalText([]byte("256k")); err != nil {
		t.Fatalf("parse want limit: %v", err)
	}

	if !got.Enabled || got.Mode != "block" || !got.CRSEnabled ||
		got.BlockStatus != 429 || got.Paranoia != 3 ||
		got.RequestBodyLimit != wantLimit || !got.ResponseBodyCheck ||
		got.InlineRules == "" {
		t.Fatalf("advanced fields not applied: %+v", got)
	}
	// Blank rule-file entries are dropped so the override stays clean.
	if len(got.DirectivesFiles) != 1 || got.DirectivesFiles[0] != "/etc/jul/waf/custom.conf" {
		t.Errorf("blank rule files not trimmed: %+v", got.DirectivesFiles)
	}
}

// TestApplyPatchLocationWAFErrors proves the WAF ops reject malformed payloads
// and missing targets without mutating the config.
func TestApplyPatchLocationWAFErrors(t *testing.T) {
	cases := []patchRequest{
		// nil payload
		{Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api"},
		// invalid mode
		{Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api", WAF: &locationWAF{Enabled: true, Mode: "warn"}},
		// unparseable request-body limit
		{Op: "location_waf_set", Listen: ":8080", MatchType: "prefix", Path: "/api", WAF: &locationWAF{Enabled: true, RequestBodyLimit: "not-a-size"}},
		// no such route
		{Op: "location_waf_set", Listen: ":9999", MatchType: "prefix", Path: "/api", WAF: &locationWAF{Enabled: true}},
		// clear with no existing override
		{Op: "location_waf_clear", Listen: ":8080", MatchType: "prefix", Path: "/api"},
		// clear on a missing route
		{Op: "location_waf_clear", Listen: ":9999", MatchType: "prefix", Path: "/api"},
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for op %q payload %+v", req.Op, req.WAF)
		}
		if c.Servers[0].Locations[0].WAF != nil {
			t.Errorf("a rejected op must not create an override: %+v", c.Servers[0].Locations[0].WAF)
		}
	}
}

// TestApplyPatchLocationSetAuth proves each auth method builds the right
// config.AuthConfig and that clear removes the rule, so the guided auth editor
// never has to splice nested [servers.locations.auth] TOML by hand.
func TestApplyPatchLocationSetAuth(t *testing.T) {
	loc := func(c *config.Config) *config.LocationConfig { return &c.Servers[0].Locations[0] }

	t.Run("cidr", func(t *testing.T) {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
			Auth: &locationAuth{Method: "cidr", Allow: []string{"10.0.0.0/8", " "}, Deny: []string{"10.1.2.3/32"}},
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		a := loc(c).Auth
		if a == nil || len(a.Allow) != 1 || a.Allow[0] != "10.0.0.0/8" || len(a.Deny) != 1 {
			t.Fatalf("cidr auth not built (blanks should be dropped): %+v", a)
		}
	})

	t.Run("basic", func(t *testing.T) {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
			Auth: &locationAuth{Method: "basic", BasicFile: "/etc/jul/htpasswd", BasicRealm: "Staff"},
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		a := loc(c).Auth
		if a == nil || a.Basic == nil || a.Basic.File != "/etc/jul/htpasswd" || a.Basic.Realm != "Staff" {
			t.Fatalf("basic auth not built: %+v", a)
		}
	})

	t.Run("jwt", func(t *testing.T) {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
			Auth: &locationAuth{Method: "jwt", JWTJWKSURL: "https://idp/jwks", JWTIssuer: "iss", JWTAudience: "aud"},
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		a := loc(c).Auth
		if a == nil || a.JWT == nil || a.JWT.JWKSURL != "https://idp/jwks" || a.JWT.Issuer != "iss" || a.JWT.Audience != "aud" {
			t.Fatalf("jwt auth not built: %+v", a)
		}
	})

	t.Run("forward", func(t *testing.T) {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
			Auth: &locationAuth{Method: "forward", ForwardURL: "https://authz/verify"},
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		a := loc(c).Auth
		if a == nil || a.ForwardAuth == nil || a.ForwardAuth.URL != "https://authz/verify" {
			t.Fatalf("forward auth not built: %+v", a)
		}
	})

	t.Run("set replaces wholesale then clear removes", func(t *testing.T) {
		c := patchTestConfig()
		c.Servers[0].Locations[0].Auth = &config.AuthConfig{Allow: []string{"1.2.3.0/24"}}
		// Setting jwt replaces the prior cidr rule entirely.
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
			Auth: &locationAuth{Method: "jwt", JWTJWKSURL: "https://idp/jwks"},
		}); err != nil {
			t.Fatalf("set: %v", err)
		}
		if a := loc(c).Auth; a.JWT == nil || len(a.Allow) != 0 {
			t.Fatalf("set did not replace wholesale: %+v", a)
		}
		if _, err := applyPatch(c, patchRequest{
			Op: "location_clear_auth", Listen: ":8080", MatchType: "prefix", Path: "/api",
		}); err != nil {
			t.Fatalf("clear: %v", err)
		}
		if loc(c).Auth != nil {
			t.Errorf("auth not cleared: %+v", loc(c).Auth)
		}
	})
}

// TestApplyPatchLocationAuthErrors proves malformed payloads and missing targets
// are rejected without mutating the config.
func TestApplyPatchLocationAuthErrors(t *testing.T) {
	cases := []patchRequest{
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api"},                                                              // nil payload
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "cidr"}},                         // empty cidr
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "basic"}},                        // missing file
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "jwt"}},                          // missing jwks
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "forward"}},                      // missing url
		{Op: "location_set_auth", Listen: ":8080", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "saml"}},                         // unknown method
		{Op: "location_set_auth", Listen: ":9999", MatchType: "prefix", Path: "/api", Auth: &locationAuth{Method: "jwt", JWTJWKSURL: "https://x"}}, // no route
		{Op: "location_clear_auth", Listen: ":8080", MatchType: "prefix", Path: "/api"},                                                            // nothing to clear
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for %q %+v", req.Op, req.Auth)
		}
		if c.Servers[0].Locations[0].Auth != nil {
			t.Errorf("a rejected op must not set auth: %+v", c.Servers[0].Locations[0].Auth)
		}
	}
}

func TestApplyPatchUpstreamAddRemoveBackend(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{Op: "upstream_add_backend", Upstream: "pool", Address: "10.0.0.2:80", Weight: 3}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(c.Upstreams[0].Servers) != 2 || c.Upstreams[0].Servers[1].Weight != 3 {
		t.Fatalf("backend not added with weight: %+v", c.Upstreams[0].Servers)
	}
	if _, err := applyPatch(c, patchRequest{Op: "upstream_remove_backend", Upstream: "pool", Address: "10.0.0.2:80"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(c.Upstreams[0].Servers) != 1 {
		t.Errorf("backend not removed: %+v", c.Upstreams[0].Servers)
	}
}

func TestApplyPatchUpstreamMemberMaintenance(t *testing.T) {
	c := patchTestConfig()
	before := c.Upstreams[0].Servers[0]
	op := patchRequest{Op: "upstream_set_member_maintenance", Upstream: "pool", Address: before.Address}
	if _, err := applyPatch(c, op); err == nil {
		t.Fatal("accepted a request with no maintenance value")
	}
	for _, want := range []bool{true, false} {
		op.Maintenance = &want
		if _, err := applyPatch(c, op); err != nil {
			t.Fatalf("maintenance=%v: %v", want, err)
		}
		if got := c.Upstreams[0].Servers[0]; got.Maintenance != want || got.Weight != before.Weight {
			t.Fatalf("member = %+v, want maintenance=%v with weight kept", got, want)
		}
	}
	op.Address = "10.9.9.9:1"
	if _, err := applyPatch(c, op); err == nil {
		t.Fatal("accepted an unknown member")
	}
}

func TestDiffNamesMemberDrain(t *testing.T) {
	base, next := patchTestConfig(), patchTestConfig()
	next.Upstreams[0].Servers[0].Maintenance = true
	var got []string
	for _, entry := range DiffConfigs(base, next).Modifications {
		got = append(got, entry.Detail)
	}
	if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "Drain backend ") }) {
		t.Fatalf("diff details = %q, want a drain entry", got)
	}
}

func TestDiffNamesMemberRoleChange(t *testing.T) {
	primary, standby := patchTestConfig(), patchTestConfig()
	standby.Upstreams[0].Servers[0].Backup = true
	for _, tc := range []struct {
		before, after *config.Config
		want          string
	}{
		{primary, standby, "Make backend "},
		{standby, primary, "Promote backend "},
	} {
		var got []string
		for _, entry := range DiffConfigs(tc.before, tc.after).Modifications {
			got = append(got, entry.Detail)
		}
		if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, tc.want) }) {
			t.Errorf("diff details = %q, want %q", got, tc.want)
		}
	}
}

func TestApplyPatchUpstreamSetStrategy(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{Op: "upstream_set_strategy", Upstream: "pool", Strategy: "least_conn"}); err != nil {
		t.Fatalf("set strategy: %v", err)
	}
	if c.Upstreams[0].Strategy != "least_conn" {
		t.Errorf("strategy = %q, want least_conn", c.Upstreams[0].Strategy)
	}
	if _, err := applyPatch(c, patchRequest{Op: "upstream_set_strategy", Upstream: "pool", Strategy: "bogus"}); err == nil {
		t.Error("expected error for invalid strategy")
	}
}

func TestApplyPatchUpstreamSetHealthCheck(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op:       "upstream_set_health_check",
		Upstream: "pool",
		HealthCheck: &upstreamHealthCheck{
			Enabled: true, Type: "http", Path: "/healthz", Interval: "5s", Timeout: "2s",
			HealthyThreshold: 2, UnhealthyThreshold: 3, ExpectStatus: []int{200, 204},
		},
	}); err != nil {
		t.Fatalf("set health check: %v", err)
	}
	hc := c.Upstreams[0].HealthCheck
	if hc == nil || !hc.Enabled || hc.Path != "/healthz" || hc.Timeout.Std().String() != "2s" {
		t.Fatalf("health check not applied: %+v", hc)
	}
	if len(hc.ExpectStatus) != 2 || hc.ExpectStatus[1] != 204 {
		t.Errorf("expect_status = %v, want [200 204]", hc.ExpectStatus)
	}
	// http probe with no path is rejected near-side.
	if _, err := applyPatch(c, patchRequest{Op: "upstream_set_health_check", Upstream: "pool", HealthCheck: &upstreamHealthCheck{Enabled: true, Type: "http"}}); err == nil {
		t.Error("expected error for http probe with no path")
	}
	// Disabling removes the block entirely.
	if _, err := applyPatch(c, patchRequest{Op: "upstream_set_health_check", Upstream: "pool", HealthCheck: &upstreamHealthCheck{Enabled: false}}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if c.Upstreams[0].HealthCheck != nil {
		t.Errorf("disabled health check should drop the block, got %+v", c.Upstreams[0].HealthCheck)
	}
}

func TestApplyPatchUpstreamSetDiscovery(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op:        "upstream_set_discovery",
		Upstream:  "pool",
		Discovery: &upstreamDiscovery{Type: "dns", Target: "svc.internal:8080", Refresh: "15s"},
	}); err != nil {
		t.Fatalf("set dns discovery: %v", err)
	}
	d := c.Upstreams[0].Discovery
	if d == nil || d.Type != "dns" || d.Target != "svc.internal:8080" || d.Refresh.Std().String() != "15s" {
		t.Fatalf("dns discovery not applied: %+v", d)
	}
	// Static type drops the block.
	if _, err := applyPatch(c, patchRequest{Op: "upstream_set_discovery", Upstream: "pool", Discovery: &upstreamDiscovery{Type: "static"}}); err != nil {
		t.Fatalf("static: %v", err)
	}
	if c.Upstreams[0].Discovery != nil {
		t.Errorf("static discovery should drop the block, got %+v", c.Upstreams[0].Discovery)
	}
}

// TestApplyPatchUpstreamDiscoveryPreservesToken proves a re-edit of a Consul
// pool keeps the existing ACL token (which is never sent by the console) rather
// than wiping it.
func TestApplyPatchUpstreamDiscoveryPreservesToken(t *testing.T) {
	c := patchTestConfig()
	passing := true
	c.Upstreams[0].Discovery = &config.DiscoveryConfig{
		Type:   "consul",
		Consul: &config.ConsulDiscovery{Service: "web", Token: "secret-acl", PassingOnly: &passing},
	}
	if _, err := applyPatch(c, patchRequest{
		Op:       "upstream_set_discovery",
		Upstream: "pool",
		Discovery: &upstreamDiscovery{
			Type:   "consul",
			Consul: &consulDiscoveryFields{Service: "web", Tag: "v2"},
		},
	}); err != nil {
		t.Fatalf("re-edit consul: %v", err)
	}
	cd := c.Upstreams[0].Discovery.Consul
	if cd == nil || cd.Token != "secret-acl" {
		t.Fatalf("token not preserved: %+v", cd)
	}
	if cd.Tag != "v2" {
		t.Errorf("tag = %q, want v2", cd.Tag)
	}
	// Switching provider type does NOT carry the old token over.
	if _, err := applyPatch(c, patchRequest{
		Op:       "upstream_set_discovery",
		Upstream: "pool",
		Discovery: &upstreamDiscovery{
			Type:       "kubernetes",
			Kubernetes: &k8sDiscoveryFields{Namespace: "default", Service: "web"},
		},
	}); err != nil {
		t.Fatalf("switch to k8s: %v", err)
	}
	if kd := c.Upstreams[0].Discovery.Kubernetes; kd == nil || kd.Token != "" {
		t.Errorf("token should not carry across provider types: %+v", kd)
	}
}

func TestApplyPatchServerSetLimits(t *testing.T) {
	c := patchTestConfig()
	summary, err := applyPatch(c, patchRequest{
		Op:     "server_set_limits",
		Listen: ":8080",
		Limits: &serverLimits{ClientMaxBodySize: "10m", ReadTimeout: "30s"},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if c.Servers[0].ClientMaxBodySize.Bytes() != 10*1024*1024 {
		t.Errorf("client_max_body_size = %d, want 10MiB", c.Servers[0].ClientMaxBodySize.Bytes())
	}
	if c.Servers[0].ReadTimeout.Std().String() != "30s" {
		t.Errorf("read_timeout = %s, want 30s", c.Servers[0].ReadTimeout.Std())
	}
	// Fields not supplied are left untouched (idle_timeout stays zero here).
	if c.Servers[0].IdleTimeout.Std() != 0 {
		t.Errorf("idle_timeout = %s, want 0 (untouched)", c.Servers[0].IdleTimeout.Std())
	}
	if summary == "" {
		t.Error("expected a non-empty summary")
	}
}

func TestApplyPatchServerSetLimitsErrors(t *testing.T) {
	cases := []patchRequest{
		{Op: "server_set_limits", Listen: ":8080"},                                                   // nil payload
		{Op: "server_set_limits", Listen: ":8080", Limits: &serverLimits{}},                          // no fields
		{Op: "server_set_limits", Listen: ":9999", Limits: &serverLimits{ReadTimeout: "1s"}},         // no server
		{Op: "server_set_limits", Listen: ":8080", Limits: &serverLimits{ReadTimeout: "xyz"}},        // bad duration
		{Op: "server_set_limits", Listen: ":8080", Limits: &serverLimits{ClientMaxBodySize: "nope"}}, // bad size
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for limits %+v", req.Limits)
		}
	}
}

// tlsPatchConfig is patchTestConfig with TLS enabled on the :8080 server, used
// by the HTTP/3 and h2c toggle tests (HTTP/3 requires TLS; h2c forbids it).
func tlsPatchConfig() *config.Config {
	c := patchTestConfig()
	c.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: "/etc/cert.pem", Key: "/etc/key.pem"}
	return c
}

func TestApplyPatchServerToggleHTTP3(t *testing.T) {
	t.Run("enable on a TLS server", func(t *testing.T) {
		c := tlsPatchConfig()
		if _, err := applyPatch(c, patchRequest{Op: "server_toggle_http3", Listen: ":8080", Enabled: boolPtr(true)}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if c.Servers[0].HTTP3 == nil || !c.Servers[0].HTTP3.Enabled {
			t.Error("HTTP/3 not enabled")
		}
	})
	t.Run("disable removes the block", func(t *testing.T) {
		c := tlsPatchConfig()
		c.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true}
		if _, err := applyPatch(c, patchRequest{Op: "server_toggle_http3", Listen: ":8080", Enabled: boolPtr(false)}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if c.Servers[0].HTTP3 != nil {
			t.Error("HTTP/3 block not removed on disable")
		}
	})
	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name string
			cfg  *config.Config
			req  patchRequest
		}{
			{"enable without TLS", patchTestConfig(), patchRequest{Op: "server_toggle_http3", Listen: ":8080", Enabled: boolPtr(true)}},
			{"nil enabled", tlsPatchConfig(), patchRequest{Op: "server_toggle_http3", Listen: ":8080"}},
			{"no server", tlsPatchConfig(), patchRequest{Op: "server_toggle_http3", Listen: ":9999", Enabled: boolPtr(true)}},
		}
		for _, tc := range cases {
			if _, err := applyPatch(tc.cfg, tc.req); err == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		}
	})
}

func TestApplyPatchServerToggleH2C(t *testing.T) {
	t.Run("enable on a plaintext server", func(t *testing.T) {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{Op: "server_toggle_h2c", Listen: ":8080", Enabled: boolPtr(true)}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if !c.Servers[0].H2C {
			t.Error("h2c not enabled")
		}
	})
	t.Run("disable", func(t *testing.T) {
		c := patchTestConfig()
		c.Servers[0].H2C = true
		if _, err := applyPatch(c, patchRequest{Op: "server_toggle_h2c", Listen: ":8080", Enabled: boolPtr(false)}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if c.Servers[0].H2C {
			t.Error("h2c not disabled")
		}
	})
	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name string
			cfg  *config.Config
			req  patchRequest
		}{
			{"enable on a TLS server", tlsPatchConfig(), patchRequest{Op: "server_toggle_h2c", Listen: ":8080", Enabled: boolPtr(true)}},
			{"nil enabled", patchTestConfig(), patchRequest{Op: "server_toggle_h2c", Listen: ":8080"}},
			{"no server", patchTestConfig(), patchRequest{Op: "server_toggle_h2c", Listen: ":9999", Enabled: boolPtr(true)}},
		}
		for _, tc := range cases {
			if _, err := applyPatch(tc.cfg, tc.req); err == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		}
	})
}

func TestApplyPatchErrors(t *testing.T) {
	cases := []patchRequest{
		{Op: "route_set_target", Listen: ":9999", Path: "/x", Target: "http://x"}, // no route
		{Op: "upstream_add_backend", Upstream: "nope", Address: "1.2.3.4:80"},     // no upstream
		{Op: "upstream_remove_backend", Upstream: "pool", Address: "10.0.0.1:80"}, // last backend
		{Op: "bogus"}, // unknown op
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for op %q", req.Op)
		}
	}
}

func TestApplyPatchCompressionSet(t *testing.T) {
	c := patchTestConfig()
	_, err := applyPatch(c, patchRequest{
		Op: "compression_set",
		Compression: &compressionPatch{
			Enabled:  boolPtr(true),
			Encoders: ptr([]string{"gzip", "br"}),
			Level:    ptr(6),
			MinSize:  ptr("2k"),
			Types:    ptr([]string{"text/html", "application/json"}),
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !c.Compression.IsEnabled() {
		t.Error("compression not enabled")
	}
	if got := c.Compression.Encoders; len(got) != 2 || got[0] != "gzip" || got[1] != "br" {
		t.Errorf("encoders = %v, want [gzip br]", got)
	}
	if c.Compression.Level != 6 {
		t.Errorf("level = %d, want 6", c.Compression.Level)
	}
	if c.Compression.MinSize.String() != "2k" {
		t.Errorf("min_size = %s, want 2k", c.Compression.MinSize.String())
	}
	if got := c.Compression.Types; len(got) != 2 || got[0] != "text/html" || got[1] != "application/json" {
		t.Errorf("types = %v", got)
	}

	// Disabling clears active compression.
	_, err = applyPatch(c, patchRequest{Op: "compression_set", Compression: &compressionPatch{Enabled: boolPtr(false)}})
	if err != nil {
		t.Fatalf("disable: %v", err)
	}
	if c.Compression.IsEnabled() {
		t.Error("compression not disabled")
	}
}

func TestApplyPatchCompressionSetErrors(t *testing.T) {
	cases := []patchRequest{
		{Op: "compression_set"}, // nil payload
		{Op: "compression_set", Compression: &compressionPatch{MinSize: ptr("x")}}, // bad size
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for compression payload %+v", req.Compression)
		}
	}
}

// TestApplyPatchLocationSetMatch proves a route's match (type + path) can be
// changed in place, that the change is rejected when it would collide with a
// sibling route or leaves the match untouched, and that an invalid type/path is
// refused before the diff is generated.
func TestApplyPatchLocationSetMatch(t *testing.T) {
	c := patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op: "location_set_match", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Match: &locationMatch{Type: "exact", Path: "/v2"},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if m := c.Servers[0].Locations[0].Match; m.Type != "exact" || m.Path != "/v2" {
		t.Errorf("match = %+v, want {exact /v2}", m)
	}

	// Renaming onto an existing sibling route is rejected.
	c2 := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://a"},
			{Match: config.MatchConfig{Type: "prefix", Path: "/web"}, ProxyPass: "http://b"},
		},
	}}}
	if _, err := applyPatch(c2, patchRequest{
		Op: "location_set_match", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Match: &locationMatch{Type: "prefix", Path: "/web"},
	}); err == nil {
		t.Error("expected a collision error renaming onto an existing route")
	}

	// An unchanged match, an invalid type, and an empty path are all rejected.
	for _, m := range []*locationMatch{
		{Type: "prefix", Path: "/api"}, // unchanged
		{Type: "glob", Path: "/x"},     // invalid type
		{Type: "prefix", Path: "  "},   // empty path
	} {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_match", Listen: ":8080", MatchType: "prefix", Path: "/api", Match: m,
		}); err == nil {
			t.Errorf("expected error for match %+v", m)
		}
	}
}

// TestApplyPatchLocationSetAction proves an action switch clears every other
// action field (so no conflicting leftover remains) and applies the chosen one,
// including the static-clears-cache and redirect/return status rules.
func TestApplyPatchLocationSetAction(t *testing.T) {
	// proxy → static clears proxy_pass, sets root, and clears cache (cache + root
	// is rejected by validation).
	c := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match: config.MatchConfig{Type: "prefix", Path: "/api"}, ProxyPass: "http://old", Cache: true,
		}},
	}}}
	if _, err := applyPatch(c, patchRequest{
		Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Action: &locationActionPayload{Kind: "static", Target: "/var/www"},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loc := &c.Servers[0].Locations[0]
	if loc.ProxyPass != "" || loc.Root != "/var/www" || loc.Cache {
		t.Errorf("static switch left proxy=%q root=%q cache=%v", loc.ProxyPass, loc.Root, loc.Cache)
	}

	// redirect with a 3xx status sets both redirect and return.
	c = patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Action: &locationActionPayload{Kind: "redirect", Target: "https://new", Status: 301},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loc = &c.Servers[0].Locations[0]
	if loc.ProxyPass != "" || loc.Redirect != "https://new" || loc.Return != 301 {
		t.Errorf("redirect switch = proxy=%q redirect=%q return=%d", loc.ProxyPass, loc.Redirect, loc.Return)
	}

	// deny clears the proxy and sets deny.
	c = patchTestConfig()
	if _, err := applyPatch(c, patchRequest{
		Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Action: &locationActionPayload{Kind: "deny"},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if loc := &c.Servers[0].Locations[0]; loc.ProxyPass != "" || !loc.Deny {
		t.Errorf("deny switch = proxy=%q deny=%v", loc.ProxyPass, loc.Deny)
	}

	// grpc passthrough sets proxy_pass, marks the location as GRPC, and clears
	// any conflicting action discriminator.
	c = patchTestConfig()
	c.Servers[0].Locations[0].Redirect = "https://old"
	c.Servers[0].Locations[0].Return = 302
	if _, err := applyPatch(c, patchRequest{
		Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Action: &locationActionPayload{Kind: "grpc_proxy", Target: "http://backend:9000"},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loc = &c.Servers[0].Locations[0]
	if loc.ProxyPass != "http://backend:9000" || !loc.GRPC || loc.Redirect != "" || loc.Return != 0 {
		t.Errorf("grpc switch = proxy=%q grpc=%v redirect=%q return=%d", loc.ProxyPass, loc.GRPC, loc.Redirect, loc.Return)
	}

	// Invalid payloads are rejected: unknown kind, proxy without a target, return
	// without a status, and a redirect status outside the 3xx range.
	for _, a := range []*locationActionPayload{
		{Kind: "wat"},
		{Kind: "proxy"},
		{Kind: "return"},
		{Kind: "redirect", Target: "https://x", Status: 200},
	} {
		c := patchTestConfig()
		if _, err := applyPatch(c, patchRequest{
			Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api", Action: a,
		}); err == nil {
			t.Errorf("expected error for action %+v", a)
		}
	}
}

func TestApplyPatchUpstreamSetWebSocketProtocol(t *testing.T) {
	c := patchTestConfig()
	for _, protocol := range []string{"http3", "http1", ""} {
		if _, err := applyPatch(c, patchRequest{
			Op: "upstream_set_websocket_protocol", Upstream: "pool",
			WebSocketUpstreamProtocol: &protocol,
		}); err != nil {
			t.Fatalf("set %q: %v", protocol, err)
		}
		if got := c.Upstreams[0].WebSocketUpstreamProtocol; got != protocol {
			t.Fatalf("protocol=%q, want %q", got, protocol)
		}
	}
	invalid := "h3"
	for _, request := range []patchRequest{
		{Op: "upstream_set_websocket_protocol", Upstream: "pool"},
		{Op: "upstream_set_websocket_protocol", Upstream: "missing", WebSocketUpstreamProtocol: &invalid},
		{Op: "upstream_set_websocket_protocol", Upstream: "pool", WebSocketUpstreamProtocol: &invalid},
		{Op: "upstream_add", Upstream: "new", Address: "127.0.0.1:443", WebSocketUpstreamProtocol: &invalid},
	} {
		if _, err := applyPatch(c, request); err == nil {
			t.Errorf("invalid WebSocket protocol request succeeded: %+v", request)
		}
	}
	protocol := "http3"
	if _, err := applyPatch(c, patchRequest{
		Op: "upstream_add", Upstream: "new", Address: "127.0.0.1:443", WebSocketUpstreamProtocol: &protocol,
	}); err != nil || c.Upstreams[len(c.Upstreams)-1].WebSocketUpstreamProtocol != protocol {
		t.Fatalf("create HTTP/3 upstream: %v", err)
	}
}

// TestApplyPatchRouteRename proves a server block's host names can be renamed in
// place, that an exact-target match is required, and that an unchanged or
// colliding rename is rejected.
func TestApplyPatchRouteRename(t *testing.T) {
	newCfg := func() *config.Config {
		return &config.Config{Servers: []config.ServerConfig{
			{Listen: ":443", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://a"},
			}},
			{Listen: ":443", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://b"},
			}},
		}}
	}

	c := newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_rename", Listen: ":443", ServerNames: []string{"a.example"},
		NewServerNames: []string{"c.example", "d.example"},
	}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !stringSetsEqual(c.Servers[0].ServerNames, []string{"c.example", "d.example"}) {
		t.Errorf("server_names = %v, want [c.example d.example]", c.Servers[0].ServerNames)
	}
	if !stringSetsEqual(c.Servers[1].ServerNames, []string{"b.example"}) {
		t.Error("the other server block was modified")
	}

	// Renaming onto another block's host names on the same listen is rejected.
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_rename", Listen: ":443", ServerNames: []string{"a.example"},
		NewServerNames: []string{"b.example"},
	}); err == nil {
		t.Error("expected a collision error renaming onto another block's names")
	}

	// An unchanged rename and a missing target are rejected.
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_rename", Listen: ":443", ServerNames: []string{"a.example"},
		NewServerNames: []string{"a.example"},
	}); err == nil {
		t.Error("expected an unchanged-rename error")
	}
	c = newCfg()
	if _, err := applyPatch(c, patchRequest{
		Op: "route_rename", Listen: ":443", ServerNames: []string{"missing.example"},
		NewServerNames: []string{"x.example"},
	}); err == nil {
		t.Error("expected a not-found error for an unknown target")
	}
}

// TestApplyPatchRouteSetRateLimit proves the detailed rate-limit editor sets
// rate, burst and key explicitly, validates them, and round-trips disable.
func TestApplyPatchRouteSetRateLimit(t *testing.T) {
	c := patchTestConfig()
	loc := &c.Servers[0].Locations[0]

	// Enable with explicit values.
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api",
		RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(50), Burst: ptr(80), Key: ptr("ip")},
	}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if loc.RateLimit == nil || !loc.RateLimit.Enabled {
		t.Fatal("rate limit not enabled")
	}
	if loc.RateLimit.Rate != 50 {
		t.Errorf("rate = %d, want 50", loc.RateLimit.Rate)
	}
	if loc.RateLimit.Burst != 80 {
		t.Errorf("burst = %d, want 80", loc.RateLimit.Burst)
	}
	if loc.RateLimit.Key != "ip" {
		t.Errorf("key = %q, want ip", loc.RateLimit.Key)
	}

	// Disable.
	if _, err := applyPatch(c, patchRequest{
		Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api",
		RateLimit: &rateLimitPatch{Enabled: ptr(false)},
	}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if loc.RateLimit == nil || loc.RateLimit.Enabled {
		t.Error("rate limit not disabled")
	}
}

// TestApplyPatchRouteSetRateLimitErrors proves route_set_rate_limit rejects
// invalid payloads while leaving existing state untouched.
func TestApplyPatchRouteSetRateLimitErrors(t *testing.T) {
	cases := []patchRequest{
		// nil payload
		{Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api"},
		// zero rate
		{Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api", RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(0)}},
		// negative rate
		{Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api", RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(-1)}},
		// invalid key
		{Op: "route_set_rate_limit", Listen: ":8080", MatchType: "prefix", Path: "/api", RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(10), Key: ptr("bogus")}},
		// no such route
		{Op: "route_set_rate_limit", Listen: ":9999", MatchType: "prefix", Path: "/api", RateLimit: &rateLimitPatch{Enabled: ptr(true), Rate: ptr(10)}},
	}
	for _, req := range cases {
		c := patchTestConfig()
		if _, err := applyPatch(c, req); err == nil {
			t.Errorf("expected error for op %q payload %+v", req.Op, req.RateLimit)
		}
		if c.Servers[0].Locations[0].RateLimit != nil {
			t.Errorf("a rejected op must not create a rate_limit: %+v", c.Servers[0].Locations[0].RateLimit)
		}
	}
}

func TestApplyPatchLocationSetTranscode(t *testing.T) {
	c := patchTestConfig()
	_, err := applyPatch(c, patchRequest{
		Op: "location_set_transcode", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Transcode: &transcodePatch{
			Target:        "grpc://localhost:50051",
			UseReflection: true,
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	loc := c.Servers[0].Locations[0]
	if loc.ProxyPass != "" {
		t.Errorf("proxy_pass must be empty after transcode patch, got %q", loc.ProxyPass)
	}
	if loc.GRPCTranscode == nil {
		t.Fatal("grpc_transcode not set")
	}
	if loc.GRPCTranscode.Target != "grpc://localhost:50051" {
		t.Errorf("grpc_transcode.target = %q, want grpc://localhost:50051", loc.GRPCTranscode.Target)
	}
	if loc.GRPCTranscode.UseReflection != true {
		t.Error("use_reflection not preserved")
	}
	if err := config.Validate(c); err != nil {
		t.Errorf("validated config after transcode patch: %v", err)
	}
}

func TestApplyPatchLocationSetTranscodeClearsProxyPass(t *testing.T) {
	c := patchTestConfig()
	c.Servers[0].Locations[0].ProxyPass = "http://old"
	_, err := applyPatch(c, patchRequest{
		Op: "location_set_transcode", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Transcode: &transcodePatch{
			Target:        "grpc://localhost:50051",
			UseReflection: true,
			Streaming:     true,
			StreamMode:    "ndjson",
			PreserveNames: true,
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	loc := c.Servers[0].Locations[0]
	if loc.ProxyPass != "" {
		t.Errorf("proxy_pass must be cleared, got %q", loc.ProxyPass)
	}
	if !loc.GRPCTranscode.Streaming {
		t.Error("streaming flag not preserved")
	}
	if loc.GRPCTranscode.StreamMode != "ndjson" {
		t.Errorf("stream_mode = %q, want ndjson", loc.GRPCTranscode.StreamMode)
	}
	if !loc.GRPCTranscode.PreserveNames {
		t.Error("preserve_names flag not preserved")
	}
	if err := config.Validate(c); err != nil {
		t.Errorf("validated config after transcode patch: %v", err)
	}
}
