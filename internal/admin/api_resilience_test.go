// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"jul/internal/config"
)

func resilienceServer(t *testing.T, cfg *config.Config, pools []PoolResilience) *Server {
	t.Helper()
	return newTestServer(t, config.AdminConfig{Token: "tok"}, Deps{
		LoadConfig:         func() (*config.Config, error) { return cfg, nil },
		UpstreamResilience: func(string) []PoolResilience { return pools },
	})
}

func getResilience(t *testing.T, s *Server, name string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://h/api/upstreams/"+name+"/resilience", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// A name with no live pool is a 404. A live pool with every backend down is a
// 200 with verdict "down". Collapsing the two would tell an operator their pool
// had vanished at the exact moment it was failing.
func TestResilienceUnknownPoolIs404(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{Token: "tok"}, Deps{
		UpstreamResilience: func(string) []PoolResilience { return nil },
	})
	if rec := getResilience(t, s, "nope"); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestResilienceDoesNotFallBackToAnotherScheme(t *testing.T) {
	s := resilienceServer(t, &config.Config{}, []PoolResilience{
		{Name: "api", Scheme: "http", Backends: []BackendResilience{{Address: "127.0.0.1:80", State: "available"}}},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/upstreams/api/resilience?scheme=https", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("a live HTTP pool must not satisfy an HTTPS query: %d %s", rec.Code, rec.Body.String())
	}
}

func TestResilienceReportsVerdictAndBackends(t *testing.T) {
	pools := []PoolResilience{{
		Name: "api",
		Backends: []BackendResilience{
			{Address: "10.0.0.1:80", State: "available"},
			{Address: "10.0.0.2:80", State: "circuit_open", OpenUntil: "2026-08-19T20:00:00Z", Fails: 3},
		},
	}}
	s := resilienceServer(t, &config.Config{}, pools)

	rec := getResilience(t, s, "api")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got []PoolResilience
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if len(got) != 1 {
		t.Fatalf("got %d pools, want 1", len(got))
	}
	// One available and one tripped is degraded. Reporting healthy here would
	// let a single surviving backend mask the outage.
	if got[0].Verdict != "degraded" {
		t.Errorf("verdict = %q, want degraded", got[0].Verdict)
	}
	if got[0].Backends[1].OpenUntil == "" {
		t.Error("open_until was dropped for a tripped backend")
	}
}

func TestResilienceSelectsServingScheme(t *testing.T) {
	s := resilienceServer(t, &config.Config{}, []PoolResilience{
		{Name: "api", Scheme: "http", Backends: []BackendResilience{{Address: "127.0.0.1:80", State: "available"}}},
		{Name: "api", Scheme: "https", Backends: []BackendResilience{{Address: "127.0.0.1:443", State: "circuit_open"}}},
	})
	for _, tc := range []struct {
		query string
		code  int
		want  []string
	}{
		{"", http.StatusOK, []string{"127.0.0.1:80", "127.0.0.1:443"}},
		{"?scheme=https", http.StatusOK, []string{"127.0.0.1:443"}},
		{"?scheme=http", http.StatusOK, []string{"127.0.0.1:80"}},
		{"?scheme=ftp", http.StatusBadRequest, nil},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/upstreams/api/resilience"+tc.query, nil)
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != tc.code {
			t.Fatalf("%q: %d, want %d: %s", tc.query, rec.Code, tc.code, rec.Body.String())
		}
		if tc.code != http.StatusOK {
			continue
		}
		var got []PoolResilience
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != len(tc.want) {
			t.Fatalf("%q: wrong live pools: %s (%v)", tc.query, rec.Body.String(), err)
		}
		for i, pool := range got {
			if len(pool.Backends) != 1 || pool.Backends[0].Address != tc.want[i] {
				t.Fatalf("%q: wrong live members: %+v", tc.query, pool.Backends)
			}
		}
	}
}

// The base classifier agrees with Apps' ordinary-availability projection.
// The live resilience endpoint additionally knows about free probe slots.
func TestResilienceBaseVerdictMatchesTheAppsProjection(t *testing.T) {
	states := []string{"available", "circuit_open", "circuit_half_open", "health_unhealthy", "at_capacity", ""}
	for _, a := range states {
		for _, b := range states {
			viaApps := poolVerdict([]BackendProjection{{Address: "1", State: a}, {Address: "2", State: b}}, "")
			viaResilience := poolVerdictFromStates([]BackendResilience{{Address: "1", State: a}, {Address: "2", State: b}}, "")
			if viaApps != viaResilience {
				t.Errorf("states (%q,%q): /api/apps says %q, /resilience says %q", a, b, viaApps, viaResilience)
			}
		}
	}
}

func TestResilienceReportsRecoveryOnlyWithAnEligibleProbe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend []BackendResilience
		probes  int
		verdict string
	}{
		{"probe ready", []BackendResilience{{State: "circuit_half_open"}}, 1, "recovering"},
		{"probe unavailable", []BackendResilience{{State: "circuit_half_open"}}, 0, "down"},
		{"mixed", []BackendResilience{{State: "available"}, {State: "circuit_half_open"}}, 1, "degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := resilienceServer(t, &config.Config{}, []PoolResilience{
				{Name: "api", Backends: tc.backend, ProbeEligible: tc.probes},
			})
			rec := getResilience(t, s, "api")
			var got []struct {
				Verdict       string `json:"verdict"`
				ProbeEligible *int   `json:"probe_eligible"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil ||
				len(got) != 1 || got[0].Verdict != tc.verdict || got[0].ProbeEligible == nil || *got[0].ProbeEligible != tc.probes {
				t.Fatalf("want verdict %q and %d probe-eligible members, got %d: %s (%v)",
					tc.verdict, tc.probes, rec.Code, rec.Body.String(), err)
			}
		})
	}
}

// "The value is 3" does not tell an operator which of the two spellings won,
// which is exactly the question they have when a change appears to do nothing.
func TestResilienceReportsWhichKeySuppliedEachCircuitLimit(t *testing.T) {
	probes := 4
	cases := []struct {
		name string
		up   config.UpstreamConfig
		want map[string]string
	}{
		{
			name: "nothing set",
			up:   config.UpstreamConfig{Name: "api"},
			want: map[string]string{"circuit_max_fails": "default", "circuit_fail_timeout": "default", "circuit_half_open_probes": "default"},
		},
		{
			name: "deprecated spelling",
			up:   config.UpstreamConfig{Name: "api", MaxFails: 7, FailTimeout: config.Duration(1)},
			want: map[string]string{"circuit_max_fails": "upstream", "circuit_fail_timeout": "upstream", "circuit_half_open_probes": "default"},
		},
		{
			name: "resilience spelling",
			up: config.UpstreamConfig{Name: "api", Resilience: &config.ResilienceConfig{
				MaxFails: 5, FailTimeout: config.Duration(1), CircuitHalfOpenProbes: &probes,
			}},
			want: map[string]string{"circuit_max_fails": "resilience", "circuit_fail_timeout": "resilience", "circuit_half_open_probes": "resilience"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := circuitLimitSources(&tc.up)
			for k, want := range tc.want {
				if got[k] != want {
					t.Errorf("sources[%s] = %q, want %q", k, got[k], want)
				}
			}
		})
	}
}

// An explicit zero for circuit_half_open_probes is the documented way to ask for
// the old unbounded behaviour. It must read as configured, not as absent — the
// pointer exists for exactly this distinction.
func TestExplicitZeroHalfOpenProbesIsReportedAsConfigured(t *testing.T) {
	zero := 0
	up := config.UpstreamConfig{Name: "api", Resilience: &config.ResilienceConfig{CircuitHalfOpenProbes: &zero}}
	if got := circuitLimitSources(&up)["circuit_half_open_probes"]; got != "resilience" {
		t.Errorf("source = %q, want resilience for an explicit 0", got)
	}
}

func TestResilienceRejectsABadPoolName(t *testing.T) {
	s := resilienceServer(t, &config.Config{}, []PoolResilience{{Name: "api"}})
	req := httptest.NewRequest(http.MethodGet, "http://h/api/upstreams/%20/resilience", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for a blank name", rec.Code)
	}
}

// The endpoint has to degrade rather than fail when its dependencies are not
// wired: a build without the runtime hook must say so, and a configuration that
// cannot be loaded must not take the live state down with it.
func TestResilienceDegradesWhenDependenciesAreMissing(t *testing.T) {
	t.Run("no runtime hook is a 404, not a panic", func(t *testing.T) {
		s := newTestServer(t, config.AdminConfig{Token: "tok"}, Deps{})
		if rec := getResilience(t, s, "api"); rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("an unreadable config still returns live state", func(t *testing.T) {
		s := newTestServer(t, config.AdminConfig{Token: "tok"}, Deps{
			LoadConfig: func() (*config.Config, error) { return nil, errors.New("boom") },
			UpstreamResilience: func(string) []PoolResilience {
				return []PoolResilience{{Name: "api", Backends: []BackendResilience{{Address: "1", State: "available"}}}}
			},
		})
		rec := getResilience(t, s, "api")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: the live state is still knowable", rec.Code)
		}
		var got []PoolResilience
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got[0].Verdict != "healthy" {
			t.Errorf("verdict = %q, want healthy", got[0].Verdict)
		}
		// Sources come from the configuration, so they are absent rather than
		// guessed. A guessed source is worse than none.
		if got[0].Limits.Sources != nil {
			t.Errorf("sources = %+v, want absent when the config cannot be read", got[0].Limits.Sources)
		}
	})

	t.Run("a pool absent from the config still returns live state", func(t *testing.T) {
		s := resilienceServer(t, &config.Config{}, []PoolResilience{
			{Name: "orphan", Backends: []BackendResilience{{Address: "1", State: "available"}}},
		})
		if rec := getResilience(t, s, "orphan"); rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rec.Code)
		}
	})
}

func TestResilienceRejectsANonGETMethod(t *testing.T) {
	s := resilienceServer(t, &config.Config{}, []PoolResilience{{Name: "api"}})
	req := httptest.NewRequest(http.MethodPost, "http://h/api/upstreams/api/resilience", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}

// The two operator surfaces must not count an idle standby as serving capacity.
func TestServingGroupVerdict(t *testing.T) {
	for _, tc := range []struct{ name, primary, backup, group, want string }{
		{"normal", "available", "available", "primary", "healthy"},
		{"saturated primary", "at_capacity", "available", "primary", "down"},
		{"unobserved primary", "", "available", "primary", "unknown"},
		{"unobserved standby", "health_unhealthy", "", "standby", "unknown"},
		{"standby unhealthy", "available", "health_unhealthy", "primary", "degraded"},
		{"failover", "health_unhealthy", "available", "standby", "degraded"},
		{"standby saturated", "health_unhealthy", "at_capacity", "standby", "down"},
		{"no usable tier", "maintenance", "circuit_open", "none", "down"},
		{"configured but not observed", "", "", "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apps := []BackendProjection{{State: tc.primary}, {State: tc.backup, Backup: true}}
			resilience := []BackendResilience{{State: tc.primary}, {State: tc.backup, Backup: true}}
			if got := poolVerdict(apps, tc.group); got != tc.want {
				t.Errorf("Apps verdict=%q want %q", got, tc.want)
			}
			if got := poolVerdictFromStates(resilience, tc.group); got != tc.want {
				t.Errorf("resilience verdict=%q want %q", got, tc.want)
			}
		})
	}
}
