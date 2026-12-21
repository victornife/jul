// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jul/internal/config"
	"jul/internal/middleware"
)

// ADR 0018 §10's preflight rate guard is its own scope, evaluated a second
// time relative to the identity-aware limiter that guards actual requests.
// These tests exercise the real factory wiring (locPreflightRateLimit +
// middleware.Preflight), not a fake rate limiter, so a bug in how the two are
// spliced together would be caught here.

func preflightRateLimitConfig(t *testing.T, rl *config.RateLimitConfig) *config.Config {
	t.Helper()
	return &config.Config{
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:0",
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "prefix", Path: "/"},
				Return:    204,
				RateLimit: rl,
				CORS: &config.CORSConfig{
					Enabled:        true,
					AllowedOrigins: []string{"https://a.example.test"},
				},
			}},
		}},
	}
}

func doPreflight(h http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodOptions, "http://h/", nil)
	req.Header.Set("Origin", "https://a.example.test")
	req.Header.Set("Access-Control-Request-Method", "GET")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestPreflightRateLimitAppliesLocationOverride proves the guard is wired
// through the real factory: a per-location rate_limit of rate=1/burst=1 lets
// exactly one approved preflight through per window, then 429s the next.
func TestPreflightRateLimitAppliesLocationOverride(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := preflightRateLimitConfig(t, &config.RateLimitConfig{Enabled: true, Rate: 1, Burst: 1, Key: "ip"})
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	handlers, _, err := f.Build(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	h := handlers["127.0.0.1:0"]

	if rec := doPreflight(h); rec.Code != http.StatusNoContent {
		t.Fatalf("first preflight = %d, want 204", rec.Code)
	}
	if rec := doPreflight(h); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second preflight = %d, want 429 from the preflight's own rate scope", rec.Code)
	}
}

// TestPreflightRateLimitDisabledInstallsNoGuard proves a location with no
// effective rate policy gets no preflight guard, consistent with an ordinary
// request to the same route.
func TestPreflightRateLimitDisabledInstallsNoGuard(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := preflightRateLimitConfig(t, nil)
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	handlers, _, err := f.Build(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	h := handlers["127.0.0.1:0"]

	for i := 0; i < 5; i++ {
		if rec := doPreflight(h); rec.Code != http.StatusNoContent {
			t.Fatalf("preflight %d = %d, want 204 (no rate policy, no guard)", i, rec.Code)
		}
	}
}

// TestPreflightRateLimitScopeIsSeparateFromTheRequestLimiter proves the
// preflight guard's own scope does not share a bucket with the ordinary
// per-request limiter guarding actual requests on the same route: exhausting
// the preflight bucket must not affect a normal GET to the same location.
func TestPreflightRateLimitScopeIsSeparateFromTheRequestLimiter(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()

	cfg := preflightRateLimitConfig(t, &config.RateLimitConfig{Enabled: true, Rate: 1, Burst: 1, Key: "ip"})
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	handlers, _, err := f.Build(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	h := handlers["127.0.0.1:0"]

	doPreflight(h) // consumes the preflight scope's single token
	if rec := doPreflight(h); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second preflight = %d, want 429", rec.Code)
	}

	get := httptest.NewRequest(http.MethodGet, "http://h/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, get)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("ordinary GET after the preflight scope was exhausted = %d, want 204 (separate scope)", rec.Code)
	}
}

func TestRateDecisionEvidenceUsesRealFactoryOwnership(t *testing.T) {
	f, cleanup := minimalFactory(t)
	defer cleanup()
	cfg := preflightRateLimitConfig(t, &config.RateLimitConfig{Enabled: true, Rate: 1, Burst: 1, Key: "header:X-Client-Token"})
	routeID := "private-route-id"
	cfg.Servers[0].Locations[0].RouteID = &routeID
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	handlers, _, err := f.Build(context.Background(), cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	h := handlers["127.0.0.1:0"]
	doPreflight(h)
	entry := f.AccessLogTail.Snapshot(1)[0]
	if entry.RateDecision == nil || entry.RateDecision.Owner() != middleware.RateOwnerPreflight ||
		entry.RateDecision.MatchesRoute(routeID, 1, 1, "header:X-Client-Token") {
		t.Fatal("preflight must not qualify as a route rate decision")
	}
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "http://h/", nil)
		req.Header.Set("X-Client-Token", "private-client-value")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		entry = f.AccessLogTail.Snapshot(1)[0]
		if entry.RateDecision == nil || !entry.RateDecision.MatchesRoute(routeID, 1, 1, "header:X-Client-Token") ||
			entry.RateDecision.Allowed() != (i == 0) {
			t.Fatalf("GET %d missing matching route decision", i)
		}
	}
	wire, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{routeID, "X-Client-Token", "private-client-value", "RateDecision"} {
		if strings.Contains(string(wire), private) {
			t.Fatalf("public log entry exposed %q", private)
		}
	}
}
