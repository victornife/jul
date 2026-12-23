// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
)

// cacheDiagnoseConfig serves example.com with one cached proxy location.
func cacheDiagnoseConfig(samples bool) *config.Config {
	return &config.Config{
		Cache: config.CacheConfig{Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute), DecisionSamples: samples},
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:18081", ServerNames: []string{"example.com"},
			Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "/srv/www"},
				{Match: config.MatchConfig{Type: "prefix", Path: "/app/"}, ProxyPass: diagAPI, Cache: true,
					CachePolicy: &config.LocationCachePolicy{BypassCookies: []string{"session"}}},
			},
		}},
	}
}

func cacheDiagnoseDeps(cfg *config.Config, c Purger) Deps {
	return Deps{
		Version: "v-test",
		Cache:   c,
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: cfg, RawConfig: cfg, EffectiveVersion: "ev1:cache", Generation: 1, ActivatedAt: time.Now().Add(-time.Hour)}
		},
		BootID: func() string { return "boot-1" },
	}
}

// countingInspector records the reads diagnosis makes through cache inspection.
type countingInspector struct {
	inspectionFake
	calls     int
	decisions []cache.CacheDecision
	warnings  []string
	selectors []cache.NormalizedSelector
	// during runs inside the read, as a concurrent policy change would.
	during func()
}

func (f *countingInspector) InspectScope(ctx context.Context, sel cache.NormalizedSelector) (cache.Inspection, error) {
	f.calls++
	if f.during != nil {
		f.during()
	}
	f.selectors = append(f.selectors, sel)
	d, err := f.inspectionFake.InspectScope(ctx, sel)
	d.Decisions = append(d.Decisions, f.decisions...)
	d.Warnings = append(d.Warnings, f.warnings...)
	return d, err
}

func cacheDiagnose(t *testing.T, handler http.Handler, token, body string) (int, adminapi.Diagnosis, string) {
	t.Helper()
	req := withLocalAddr(httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(body)), "127.0.0.1:43210")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var d adminapi.Diagnosis
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, d, rec.Body.String()
}

const cacheBody = `{"question":"cache","host":"example.com","path":"/app/page"}`

func TestDiagnoseCachePurgeHandoffChecksNativeSelectorAndGrants(t *testing.T) {
	const id, listen = "cache-app", "127.0.0.1:18081"
	cfg := cacheDiagnoseConfig(true)
	cfg.Servers[0].Locations[1].RouteID = ptr(id)
	now := time.Now()
	inspector := &countingInspector{decisions: []cache.CacheDecision{{
		Reason: "auth_reuse_restricted", Stage: "reuse", Host: "example.com", Path: "/app/page",
		ObservedAt: now, RequestID: "specific", Exchange: 1, Method: "GET", Listen: listen, Generation: 1,
	}}}
	deps := cacheDiagnoseDeps(cfg, inspector)
	deps.RecentLogs = func(int) []observability.LogEntry {
		return []observability.LogEntry{{
			Time: now, Method: "GET", Host: "example.com", Path: "/app/page", Status: http.StatusOK,
			RequestID: "specific", RouteID: id, Generation: 1, ServingListener: listen,
		}}
	}
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, deps)
	tokens := map[string]string{
		"inspect-only": "cache-inspect-only-0123456789abcd",
		"purge-only":   "cache-purge-only-0123456789abcde",
		"operator":     "cache-full-operator-0123456789ab",
	}
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"inspect-only": {string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.CacheInspect)},
		"purge-only":   {string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.CachePurge)},
		"operator":     {string(rbac.StatusRead), string(rbac.ObservabilityRead), string(rbac.CacheInspect), string(rbac.CachePurge)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "cache-purge-root-0123456789abcde"},
		{Name: "inspect-only", Role: "inspect-only", Token: tokens["inspect-only"]},
		{Name: "purge-only", Role: "purge-only", Token: tokens["purge-only"]},
		{Name: "operator", Role: "operator", Token: tokens["operator"]},
	}, "", now)
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()
	request := `{"question":"cache","host":"example.com","path":"/app/page","request_id":"specific"}`
	for principal, token := range tokens {
		t.Run(principal, func(t *testing.T) {
			code, d, body := cacheDiagnose(t, handler, token, request)
			if code != http.StatusOK {
				t.Fatalf("diagnose: %d %s", code, body)
			}
			if principal != "operator" {
				if d.CachePurge != nil {
					t.Fatalf("unexpected purge handoff: %s", body)
				}
				if principal == "purge-only" && d.Code != adminapi.DiagnosisPermissionDenied {
					t.Fatalf("purge-only principal read inspect evidence: %s", body)
				}
			} else if d.CachePurge == nil || d.CachePurge.Selector.Kind != "exact_url" ||
				d.CachePurge.Selector.URL != "http://example.com/app/page" || d.CachePurge.Selector.RouteID != id {
				t.Fatalf("expected a normalized native URL and route selector: %s", body)
			}
		})
	}
	inspector.during = func() {
		revoked, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
			"operator": {string(rbac.StatusRead), string(rbac.CacheInspect), string(rbac.CachePurge)},
		}, []rbac.PrincipalDef{
			{Name: "root", Role: rbac.RoleAdmin, Token: "cache-purge-root-0123456789abcde"},
			{Name: "operator", Role: "operator", Token: tokens["operator"]},
		}, "", now)
		if err != nil {
			t.Error(err)
			return
		}
		s.UpdatePolicy(revoked)
	}
	code, d, body := cacheDiagnose(t, handler, tokens["operator"], request)
	if code != http.StatusOK || d.CachePurge != nil ||
		slices.ContainsFunc(d.Evidence, func(e adminapi.DiagnosisEvidence) bool {
			return e.Source == "access_log.tail" && e.Type == "observed"
		}) ||
		!strings.Contains(body, "missing permission observability:read") {
		t.Fatalf("revoked log permission leaked evidence or handoff: %d %s", code, body)
	}
}

type coarseClockInspector struct{ *cache.Cache }

func (c coarseClockInspector) InspectScope(ctx context.Context, sel cache.NormalizedSelector) (cache.Inspection, error) {
	data, err := c.Cache.InspectScope(ctx, sel)
	now := time.Now()
	for i := range data.Decisions {
		data.Decisions[i].ObservedAt = now
	}
	return data, err
}

// TestDiagnoseCacheReadsEverySpelling: the cache keys a decision by the
// client's escaped URI and Host, so one sent as /app/%70age or with the
// listener port in Host still decides the diagnosis of /app/page on
// example.com.
func TestDiagnoseCacheReadsEverySpelling(t *testing.T) {
	for name, tc := range map[string]struct {
		target, path, host string
		// unlisted: no host selector names the recorded Host spelling, so
		// the suggested inspection parses but cannot list the decision.
		unlisted bool
	}{
		"escaped path": {"http://example.com/app/%70age", "/app/page", "example.com", false},
		"port in Host": {"http://example.com:18081/app/page", "/app/page", "example.com", false},
		// An exact URI cannot name the query, so the whole Host is inspected.
		"query on an exact URI": {"http://example.com/app/a*b?x=1", "/app/a*b", "example.com", false},
		// The router serves /app//b as /app/b, where the cache records it.
		"query with //": {"http://example.com/app/b?x=1", "/app//b", "example.com", false},
		// A selector refuses a backslash; the path is JSON-escaped here.
		"backslash": {"http://example.com/app/a%5Cb", "/app/a\\\\b", "example.com", false},
		// The router serves these Host spellings as example.com.
		"zero-padded port":         {"http://example.com:080/app/page", "/app/page", "example.com", true},
		"trailing dot":             {"http://example.com./app/page", "/app/page", "example.com", true},
		"trailing dot and port":    {"http://example.com.:18081/app/page", "/app/page", "example.com", true},
		"trailing dot in question": {"http://example.com/app/page", "/app/page", "example.com.", false},
		"port in question":         {"http://example.com:18081/app/page", "/app/page", "example.com:18081", false},
	} {
		target := tc.target
		t.Run(name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			c, err := cache.New(cfg.Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }),
				cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
			req := httptest.NewRequest("GET", target, nil)
			req.Header.Set("Cache-Control", "no-store")
			h.ServeHTTP(httptest.NewRecorder(), req)
			s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
			req = httptest.NewRequest(http.MethodPost, "/api/v1/diagnose",
				strings.NewReader(`{"question":"cache","host":"`+tc.host+`","path":"`+tc.path+`"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
			rec := httptest.NewRecorder()
			s.handleV1Diagnose(rec, req)
			var d adminapi.Diagnosis
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if d.Code != adminapi.DiagnosisCacheBypassObserved {
				t.Fatalf("%s: %s %q", target, d.Code, d.Summary)
			}
			// The suggested inspection shows the decision diagnosis matched.
			var cli, purpose string
			for _, c := range d.NextCheck.Jul {
				if strings.HasPrefix(c.CLI, "jul cache inspect ") {
					cli, purpose = c.CLI, c.Purpose
				}
			}
			if strings.Contains(purpose, "cannot be selected") != tc.unlisted {
				t.Fatalf("purpose %q, want unlisted=%v", purpose, tc.unlisted)
			}
			f := strings.Fields(cli)
			if len(f) < 6 || f[3] != "--host" {
				t.Fatalf("next check: %q", cli)
			}
			sel := adminapi.CacheSelector{Kind: "host", Host: strings.Trim(f[4], "'")}
			switch {
			case len(f) == 8 && f[5] == "--prefix":
				sel.Kind, sel.Prefix = "prefix", strings.Trim(f[6], "'")
			case len(f) == 8 && f[5] == "--uri":
				sel.Kind, sel.URI = "exact_url", strings.Trim(f[6], "'")
			case len(f) != 6:
				t.Fatalf("next check: %q", cli)
			}
			rec = postV1JSON(t, s, "/api/v1/cache/inspect", cacheLegacyToken, "", adminapi.CacheInspectRequest{Selector: sel})
			var got struct {
				Inspection struct {
					Decisions []json.RawMessage `json:"decisions"`
				} `json:"inspection"`
			}
			want := 1
			if tc.unlisted {
				want = 0
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Inspection.Decisions) != want {
				t.Fatalf("%q shows no decision: %d %s", cli, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestDiagnoseCacheNoEvidenceCheckRuns: with no decision to name, the
// suggested inspection still selects the host the router serves for the
// question's Host spelling.
func TestDiagnoseCacheNoEvidenceCheckRuns(t *testing.T) {
	for _, host := range []string{"example.com.", "example.com:080", "example.com.:18081", "EXAMPLE.com"} {
		t.Run(host, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			c, err := cache.New(cfg.Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose",
				strings.NewReader(`{"question":"cache","host":"`+host+`","path":"/app/page"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
			rec := httptest.NewRecorder()
			s.handleV1Diagnose(rec, req)
			var d adminapi.Diagnosis
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if d.Code != adminapi.DiagnosisCacheNoEvidence {
				t.Fatalf("%s: %s %q", host, d.Code, d.Summary)
			}
			var cli string
			for _, c := range d.NextCheck.Jul {
				if strings.HasPrefix(c.CLI, "jul cache inspect ") {
					cli = c.CLI
				}
			}
			f := strings.Fields(cli)
			if len(f) != 8 || f[3] != "--host" || f[5] != "--prefix" {
				t.Fatalf("next check: %q", cli)
			}
			sel := adminapi.CacheSelector{Kind: "prefix", Host: strings.Trim(f[4], "'"), Prefix: strings.Trim(f[6], "'")}
			if rec := postV1JSON(t, s, "/api/v1/cache/inspect", cacheLegacyToken, "", adminapi.CacheInspectRequest{Selector: sel}); rec.Code != http.StatusOK {
				t.Fatalf("%q: %d %s", cli, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestDiagnoseCacheNoEvidenceCheckListsEntry: with no decision sample left
// (expired or overwritten), the suggested inspection still lists the entry
// stored under the client's Host spelling, port included, also when the
// diagnosis stops at a budget before reading; for a spelling inspection
// refuses, it names the routed host and says it may not list the entry.
func TestDiagnoseCacheNoEvidenceCheckListsEntry(t *testing.T) {
	for _, tc := range []struct {
		client, asked string
		busy, caveat  bool
		matched       int
	}{
		{"example.com:18081", "example.com:18081", false, false, 1},
		{"example.com:18081", "example.com:18081", true, false, 1},
		{"example.com", "example.com", false, false, 1},
		{"example.com", "example.com.", false, true, 1},
		{"example.com.", "example.com.", false, true, 0},
		{"example.com:080", "example.com:080", true, true, 0},
	} {
		t.Run(fmt.Sprint(tc.asked, tc.busy), func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			c, err := cache.New(cacheDiagnoseConfig(false).Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "max-age=600")
				_, _ = w.Write([]byte("x"))
			}), cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
			req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
			req.Host = tc.client
			h.ServeHTTP(httptest.NewRecorder(), req)
			s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
			if tc.busy {
				s.diagnoses.Store("shared", struct{}{})
			}
			req = httptest.NewRequest(http.MethodPost, "/api/v1/diagnose",
				strings.NewReader(`{"question":"cache","host":"`+tc.asked+`","path":"/app/page"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
			rec := httptest.NewRecorder()
			s.handleV1Diagnose(rec, req)
			var d adminapi.Diagnosis
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			var cli, purpose string
			for _, c := range d.NextCheck.Jul {
				if strings.HasPrefix(c.CLI, "jul cache inspect ") {
					cli, purpose = c.CLI, c.Purpose
				}
			}
			code := adminapi.DiagnosisCacheNoEvidence
			if tc.busy {
				code = adminapi.DiagnosisLimitReached
			}
			f := strings.Fields(cli)
			if d.Code != code || len(f) != 8 || f[3] != "--host" || f[5] != "--prefix" {
				t.Fatalf("%s: %q", d.Code, cli)
			}
			if caveat := strings.Contains(purpose, "may not list"); caveat != tc.caveat {
				t.Fatalf("%q: purpose %q", cli, purpose)
			}
			sel := adminapi.CacheSelector{Kind: "prefix", Host: strings.Trim(f[4], "'"), Prefix: strings.Trim(f[6], "'")}
			rec = postV1JSON(t, s, "/api/v1/cache/inspect", cacheLegacyToken, "", adminapi.CacheInspectRequest{Selector: sel})
			var got adminapi.CacheInspectResponse
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Inspection.MatchedResources != tc.matched {
				t.Fatalf("%q: %d %s", cli, rec.Code, rec.Body.String())
			}
		})
	}
}

// TestDiagnoseCacheUnscopedHostSuggestsNoInspection: a host only a wildcard
// server name covers cannot be inspected, so no finding suggests inspecting
// it, whether diagnosis stopped early or the target moved.
func TestDiagnoseCacheUnscopedHostSuggestsNoInspection(t *testing.T) {
	for _, tc := range []struct {
		name, body              string
		busy, noCache, noConfig bool
	}{
		{"limit", `{"question":"cache","host":"a.example.com","path":"/app/page"}`, true, false, false},
		{"stale", `{"question":"cache","host":"a.example.com","path":"/app/page","sent_under":{"serving_version":"old"}}`, false, false, false},
		{"unscoped", `{"question":"cache","host":"a.example.com","path":"/app/page"}`, false, false, false},
		{"unavailable", `{"question":"cache","host":"a.example.com","path":"/app/page"}`, false, true, false},
		{"no config", `{"question":"cache","host":"example.com","path":"/app/page"}`, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			cfg.Servers[0].ServerNames = []string{"*.example.com"}
			c, err := cache.New(cfg.Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			var purger Purger = c
			if tc.noCache {
				purger = nil
			}
			if tc.noConfig {
				cfg = nil
			}
			s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, purger))
			if tc.busy {
				s.diagnoses.Store("shared", struct{}{})
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
			rec := httptest.NewRecorder()
			s.handleV1Diagnose(rec, req)
			var d adminapi.Diagnosis
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			for _, c := range d.NextCheck.Jul {
				if strings.Contains(c.CLI, "cache inspect") || c.CLI == "" && c.API == "" {
					t.Fatalf("%s: check %+v", d.Code, c)
				}
			}
			if strings.Contains(strings.ToLower(d.NextCheck.Confirm), "inspect") {
				t.Fatalf("%s: confirm %q", d.Code, d.NextCheck.Confirm)
			}
		})
	}
}

// TestDiagnoseCacheIgnoresUnroutedHostSpellings: the router sends a Host with
// an invalid port to the listener's default server, so its decision is not
// the named host's, whatever the text before the colon.
func TestDiagnoseCacheIgnoresUnroutedHostSpellings(t *testing.T) {
	for _, host := range []string{"example.com:abc", "example.com:99999", "example.com:", "example.com::18081"} {
		t.Run(host, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			c, err := cache.New(cfg.Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }),
				cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
			req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
			req.Host = host
			req.Header.Set("Cache-Control", "no-store")
			h.ServeHTTP(httptest.NewRecorder(), req)
			s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
			req = httptest.NewRequest(http.MethodPost, "/api/v1/diagnose",
				strings.NewReader(`{"question":"cache","host":"example.com","path":"/app/page"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
			rec := httptest.NewRecorder()
			s.handleV1Diagnose(rec, req)
			var d adminapi.Diagnosis
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			if d.Code != adminapi.DiagnosisCacheNoEvidence {
				t.Fatalf("%s: %s %q", host, d.Code, d.Summary)
			}
		})
	}
}

// TestDiagnoseCacheRangeFallbackNamesTheFill: a range request that misses,
// fills from an origin answering no-store and is then passed to the origin
// whole records range_bypass last; the finding is the fill's outcome, not a
// skipped lookup.
func TestDiagnoseCacheRangeFallbackNamesTheFill(t *testing.T) {
	for _, tc := range []struct {
		lock         bool
		status       int
		cacheControl string
		reason       string
	}{
		{false, 200, "no-store", "response_no_store"},
		{true, 200, "no-store", "response_no_store"},
		{false, 404, "no-store", "response_no_store"},
		// Only a whole 200 fills a range, whatever its freshness.
		{false, 404, "max-age=60", "response_policy_rejected"},
		{true, 404, "max-age=60", "response_policy_rejected"},
	} {
		lock := tc.lock
		cfg := cacheDiagnoseConfig(true)
		cfg.Cache.RangeEnabled, cfg.Cache.Lock = true, lock
		c, err := cache.New(cfg.Cache, nil)
		if err != nil {
			t.Fatal(err)
		}
		h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", tc.cacheControl)
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("hello world"))
		}), cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
		req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
		req.Header.Set("Range", "bytes=0-1")
		h.ServeHTTP(httptest.NewRecorder(), req)
		s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, coarseClockInspector{c}))
		req = httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(cacheBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
		rec := httptest.NewRecorder()
		s.handleV1Diagnose(rec, req)
		var d adminapi.Diagnosis
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		if d.Code != adminapi.DiagnosisCacheNotStored || !strings.Contains(d.Summary, tc.reason) || !strings.Contains(d.Summary, "whole (range_bypass)") {
			t.Fatalf("%+v: %s %q", tc, d.Code, d.Summary)
		}
	}
}

// TestDiagnoseCacheFillLockTimeoutIsNotARefusedReuse: a waiter that gives up
// on a running fill goes to the origin uncached. No cached response existed,
// so the finding must not say one was refused.
func TestDiagnoseCacheFillLockTimeoutIsNotARefusedReuse(t *testing.T) {
	cfg := cacheDiagnoseConfig(true)
	cfg.Cache.Lock, cfg.Cache.LockTimeout = true, config.Duration(20*time.Millisecond)
	c, err := cache.New(cfg.Cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	release, started := make(chan struct{}), make(chan struct{}, 2)
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if middleware.RequestIDFrom(r.Context()) == "leader" {
			started <- struct{}{}
			<-release
		}
		_, _ = w.Write([]byte("x"))
	}), cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
	send := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(middleware.WithRequestID(req.Context(), id)))
		return rec
	}
	done := make(chan struct{})
	go func() { send("leader"); close(done) }()
	<-started
	if got := send("waiter").Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("waiter X-Cache = %q", got)
	}
	close(release)
	<-done
	s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(`{"question":"cache","host":"example.com","path":"/app/page","request_id":"waiter"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
	rec := httptest.NewRecorder()
	s.handleV1Diagnose(rec, req)
	var d adminapi.Diagnosis
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if d.Code != adminapi.DiagnosisCacheNotStored || !strings.Contains(d.Summary, "stopped waiting for another request's fill") || strings.Contains(d.Summary, "existed") {
		t.Fatalf("%s %q", d.Code, d.Summary)
	}
}

// TestDiagnoseCacheThroughRoutes runs the cache question against a real
// cache on the real route table: cache:inspect reads the path's decisions,
// status:read alone receives only the serving policy, and the read is audited.
func TestDiagnoseCacheThroughRoutes(t *testing.T) {
	cfg := cacheDiagnoseConfig(true)
	c, err := cache.New(cfg.Cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }),
		cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
	for _, path := range []string{"/app/page?debug=1", "/app/other"} {
		req := httptest.NewRequest("GET", "http://example.com"+path, nil)
		req.Header.Set("Cache-Control", "no-store")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, cacheDiagnoseDeps(cfg, c))
	tokens := map[string]string{
		"cache-reader": "diagnose-cache-reader-0123456789abc",
		"status-only":  "diagnose-cache-status-0123456789abc",
	}
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"cache-reader": {string(rbac.StatusRead), string(rbac.CacheInspect)},
		"status-only":  {string(rbac.StatusRead)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "diagnose-cache-root-0123456789abcde"},
		{Name: "cache-reader", Role: "cache-reader", Token: tokens["cache-reader"]},
		{Name: "status-only", Role: "status-only", Token: tokens["status-only"]},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)
	handler := s.routes()

	code, d, body := cacheDiagnose(t, handler, tokens["cache-reader"], cacheBody)
	if code != http.StatusOK || d.Code != adminapi.DiagnosisCacheBypassObserved || d.Conclusion != adminapi.ConclusionLikely || d.Scope.Question != "cache" {
		t.Fatalf("cache reader: %d %s", code, body)
	}
	var decisions, policies int
	for _, ev := range d.Evidence {
		switch {
		case ev.Source == "cache.decisions" && ev.Decision != nil:
			decisions++
			if ev.Decision.Reason != "request_no_store" || !ev.Decision.HasQuery || ev.Path != "/app/page" {
				t.Fatalf("decision: %+v", ev)
			}
		case ev.Source == "cache.policy":
			policies++
			if p := ev.CachePolicy; p == nil || !p.Enabled || !p.Route || !p.ActionCacheable || !p.CookieBypass || !p.DecisionSamples {
				t.Fatalf("policy: %+v", ev.CachePolicy)
			}
		}
	}
	if decisions != 1 || policies != 1 || d.Provenance.EvidenceReads != 2 || d.Provenance.Provider != "not_used" {
		t.Fatalf("decisions=%d policies=%d reads=%d: %s", decisions, policies, d.Provenance.EvidenceReads, body)
	}
	if strings.Contains(body, "session") || strings.Contains(body, "debug") {
		t.Fatalf("finding leaks a cookie name or query: %s", body)
	}
	if n := len(s.audit.snapshot("cache.inspect", "success", 0)); n != 1 {
		t.Fatalf("cache.inspect audit events = %d, want 1", n)
	}

	code, d, body = cacheDiagnose(t, handler, tokens["status-only"], cacheBody)
	if code != http.StatusOK || d.Code != adminapi.DiagnosisPermissionDenied || !strings.Contains(d.Summary, "cache:inspect") {
		t.Fatalf("status-only: %d %s", code, body)
	}
	for _, ev := range d.Evidence {
		if ev.Decision != nil {
			t.Fatalf("status-only received a decision: %+v", ev)
		}
	}
	if n := len(s.audit.snapshot("cache.inspect", "success", 0)); n != 1 {
		t.Fatalf("a denied caller was audited as inspecting: %d", n)
	}

	if code, _, _ = cacheDiagnose(t, handler, tokens["cache-reader"], `{"question":"latency","host":"example.com","path":"/"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown question: %d", code)
	}
	if code, _, body := cacheDiagnose(t, handler, tokens["cache-reader"], `{"question":"cache","host":"example.com","path":"/","intended_target":"http://u"}`); code != http.StatusBadRequest || !strings.Contains(body, "route question only") {
		t.Fatalf("intended_target on the cache question: %d %s", code, body)
	}
}

// TestDiagnoseCacheReadsTheRoutedPath: the router serves /app//page as
// /app/page, so the cache records the decision under the canonical path and
// a diagnosis of the path as sent reads it there.
func TestDiagnoseCacheReadsTheRoutedPath(t *testing.T) {
	cfg := cacheDiagnoseConfig(true)
	c, err := cache.New(cfg.Cache, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }),
		cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
	req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
	req.Header.Set("Cache-Control", "no-store")
	h.ServeHTTP(httptest.NewRecorder(), req)
	s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, c))
	handler := s.routes()
	for _, path := range []string{"/app//page", "/app/./page", "/app/x/../page"} {
		t.Run(path, func(t *testing.T) {
			code, d, body := cacheDiagnose(t, handler, cacheLegacyToken, `{"question":"cache","host":"example.com","path":"`+path+`"}`)
			if code != http.StatusOK || d.Code != adminapi.DiagnosisCacheBypassObserved {
				t.Fatalf("%d %s", code, body)
			}
			if !slices.ContainsFunc(d.Limitations, func(l string) bool { return strings.Contains(l, "The router serves "+path+" as /app/page") }) {
				t.Fatalf("limitations: %q", d.Limitations)
			}
			for _, check := range d.NextCheck.Jul {
				if strings.Contains(check.CLI, "cache inspect") && !strings.Contains(check.CLI, " /app/page --") {
					t.Fatalf("check: %+v", check)
				}
			}
		})
	}
	// Stopped before the simulation, the suggested inspection still reads
	// the routed path.
	s.diagnoses.Store("shared", struct{}{})
	code, d, body := cacheDiagnose(t, handler, cacheLegacyToken, `{"question":"cache","host":"example.com","path":"/app//page"}`)
	s.diagnoses.Delete("shared")
	if code != http.StatusOK || d.Code != adminapi.DiagnosisLimitReached || !slices.ContainsFunc(d.NextCheck.Jul, func(c adminapi.DiagnosisNativeCheck) bool {
		return strings.Contains(c.CLI, "cache inspect") && strings.Contains(c.CLI, " /app/page --")
	}) {
		t.Fatalf("limit: %d %s", code, body)
	}
	code, d, body = cacheDiagnose(t, handler, cacheLegacyToken, `{"question":"cache","host":"example.com","path":"/app//other"}`)
	if code != http.StatusOK || d.Code != adminapi.DiagnosisCacheNoEvidence {
		t.Fatalf("%d %s", code, body)
	}
	for _, check := range d.NextCheck.Jul {
		if strings.Contains(check.CLI, "cache inspect") && !strings.Contains(check.CLI, " /app/other --") {
			t.Fatalf("no-evidence check: %+v", check)
		}
	}
}

func TestDiagnoseCacheReadDecisions(t *testing.T) {
	post := func(s *Server, body string) adminapi.Diagnosis {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
		rec := httptest.NewRecorder()
		s.handleV1Diagnose(rec, req)
		var d adminapi.Diagnosis
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return d
	}
	legacy := config.AdminConfig{Token: cacheLegacyToken}
	now := time.Now()

	t.Run("newest decision for the exact path", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now.Add(-2 * time.Second), Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "fresh_hit", Stage: "reuse", Path: "/app/page", ObservedAt: now.Add(-time.Second), NextStep: "Inspect its age.", Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "cookie_bypass", Stage: "bypass", Path: "/app/page2", ObservedAt: now, Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		d := post(s, cacheBody)
		if d.Code != adminapi.DiagnosisCacheReuseObserved || d.NextCheck.Confirm != "Inspect its age." || fake.calls != 1 {
			t.Fatalf("%s %q calls=%d", d.Code, d.NextCheck.Confirm, fake.calls)
		}
		if sel := fake.selectors[0]; sel.Kind != cache.SelectorHost || sel.Host != "example.com" {
			t.Fatalf("selector: %+v", sel)
		}
	})

	t.Run("only the diagnosed request's decisions decide", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now.Add(-2 * time.Second), RequestID: "req-1", Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "cookie_bypass", Stage: "bypass", Path: "/app/page", ObservedAt: now.Add(-time.Second), RequestID: "req-2", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		d := post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"req-1"}`)
		if d.Code != adminapi.DiagnosisCacheStoredObserved || d.Conclusion != adminapi.ConclusionLikely {
			t.Fatalf("req-1: %s %s %q", d.Code, d.Conclusion, d.Summary)
		}
		d = post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"never-sent"}`)
		if d.Code != adminapi.DiagnosisCacheNoEvidence || d.Conclusion != adminapi.ConclusionUnknown {
			t.Fatalf("never-sent: %s %s %q", d.Code, d.Conclusion, d.Summary)
		}
		shown := 0
		for _, ev := range d.Evidence {
			if ev.Decision != nil {
				shown++
				if ev.Decision.ForRequest || ev.RequestID != "" {
					t.Fatalf("path sample attributed to the request: %+v", ev)
				}
			}
		}
		if shown != 2 {
			t.Fatalf("path samples shown = %d, want 2", shown)
		}
	})

	t.Run("refresh and shared-ID markers reach the classifier", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "stale_reuse", Stage: "reuse", Path: "/app/page", ObservedAt: now.Add(-3 * time.Second), RequestID: "swr", Exchange: 1, Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now.Add(-2 * time.Second), RequestID: "swr", Exchange: 1, Refresh: true, Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now.Add(-2 * time.Second), RequestID: "dup", Exchange: 2, Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "cookie_bypass", Stage: "bypass", Path: "/app/page", ObservedAt: now.Add(-time.Second), RequestID: "dup", Exchange: 3, Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		if d := post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"swr"}`); d.Code != adminapi.DiagnosisCacheReuseObserved {
			t.Fatalf("swr: %s %q", d.Code, d.Summary)
		}
		if d := post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"dup"}`); d.Code != adminapi.DiagnosisAmbiguous {
			t.Fatalf("dup: %s %q", d.Code, d.Summary)
		}
	})

	t.Run("an overwritten decision buffer is reported, not called empty", func(t *testing.T) {
		fake := &countingInspector{warnings: []string{"decision_samples_overwritten"}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cacheDiagnoseConfig(true), fake))
		d := post(s, `{"question":"cache","host":"example.com","path":"/app/page"}`)
		if d.Code != adminapi.DiagnosisCacheNoEvidence || !strings.Contains(d.Summary, "may have been dropped") ||
			strings.Contains(d.Summary, "was recorded in the last") {
			t.Fatalf("overwritten buffer: %s %q", d.Code, d.Summary)
		}
		limited := false
		for _, l := range d.Limitations {
			limited = limited || strings.Contains(l, fmt.Sprintf("at most %d cache decisions", cache.DecisionCapacity))
		}
		if !limited || !strings.Contains(d.NextCheck.Confirm, "before other traffic overwrites") {
			t.Fatalf("overwrite not explained: %q / %q", d.Limitations, d.NextCheck.Confirm)
		}
	})

	t.Run("the access log's canonical path binds a request ID", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now.Add(-time.Second), RequestID: "r1", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		deps := cacheDiagnoseDeps(cfg, fake)
		deps.RecentLogs = func(int) []observability.LogEntry {
			return []observability.LogEntry{{Time: now.Add(-time.Second), Method: "GET", Host: "example.com", Path: "/app/page", Status: 200, RequestID: "r1"}}
		}
		s := newTestServer(t, legacy, deps)
		for _, path := range []string{"/app/page", "/app//page", "/app/x/../page"} {
			if d := post(s, `{"question":"cache","host":"example.com","path":"`+path+`","request_id":"r1"}`); d.Code != adminapi.DiagnosisCacheStoredObserved {
				t.Fatalf("cache %s: %s %q", path, d.Code, d.Summary)
			}
			if d := post(s, `{"host":"example.com","path":"`+path+`","request_id":"r1"}`); d.Code == adminapi.DiagnosisAmbiguous {
				t.Fatalf("route %s: %s %q", path, d.Code, d.Summary)
			}
		}
	})

	t.Run("an escaped path binds in its decoded form", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/caf%C3%A9", ObservedAt: now.Add(-time.Second), RequestID: "esc-1", Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "cookie_bypass", Stage: "bypass", Path: "/app/caf%c3%a9", ObservedAt: now, RequestID: "esc-2", Method: "GET", Listen: "127.0.0.1:18081"},
			{Reason: "fresh_hit", Stage: "reuse", Path: "/app/cafe", ObservedAt: now, RequestID: "plain", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		if d := post(s, `{"question":"cache","host":"example.com","path":"/app/café","request_id":"esc-1"}`); d.Code != adminapi.DiagnosisCacheStoredObserved {
			t.Fatalf("esc-1: %s %q", d.Code, d.Summary)
		}
		if sel := fake.selectors[0]; sel.Kind != cache.SelectorHost {
			t.Fatalf("a path that needs escaping is read by host: %+v", sel)
		}
		d := post(s, `{"question":"cache","host":"example.com","path":"/app/café"}`)
		if d.Code != adminapi.DiagnosisCacheBypassObserved {
			t.Fatalf("newest decision: %s %q", d.Code, d.Summary)
		}
		for _, ev := range d.Evidence {
			if ev.Decision != nil && ev.Path != "/app/café" {
				t.Fatalf("decision for another path: %+v", ev)
			}
		}
		d = post(s, `{"question":"cache","host":"example.com","path":"/app/café","request_id":"plain"}`)
		if d.Code != adminapi.DiagnosisCacheNoEvidence {
			t.Fatalf("another path's ID: %s %q", d.Code, d.Summary)
		}
		escaped := false
		for _, c := range d.NextCheck.Jul {
			escaped = escaped || strings.Contains(c.CLI, "--prefix '/app/caf%C3%A9'")
		}
		if !escaped {
			t.Fatalf("next check does not name the escaped path: %+v", d.NextCheck.Jul)
		}
	})

	t.Run("an env-backed listener binds by its resolved address", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		raw := cacheDiagnoseConfig(true)
		raw.Servers[0].Listen = "${JUL_CACHE_LISTEN}"
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now, RequestID: "env-1", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		deps := cacheDiagnoseDeps(cfg, fake)
		deps.LiveSnapshot = func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: cfg, RawConfig: raw, EffectiveVersion: "ev1:cache", Generation: 1, ActivatedAt: time.Now().Add(-time.Hour)}
		}
		s := newTestServer(t, legacy, deps)
		for _, body := range []string{
			`{"question":"cache","host":"example.com","path":"/app/page","request_id":"env-1"}`,
			`{"question":"cache","host":"example.com","path":"/app/page","request_id":"env-1","listen":"127.0.0.1:18081"}`,
		} {
			d := post(s, body)
			if d.Code != adminapi.DiagnosisCacheStoredObserved || d.Conclusion != adminapi.ConclusionLikely {
				t.Fatalf("%s: %s %s %q", body, d.Code, d.Conclusion, d.Summary)
			}
			if strings.Contains(d.Summary, "127.0.0.1:18081") {
				t.Fatalf("the resolved listener must not be shown: %q", d.Summary)
			}
		}
	})

	t.Run("method and listener bind the decision to the request", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now, RequestID: "get-1", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		if d := post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"get-1"}`); d.Code != adminapi.DiagnosisCacheStoredObserved {
			t.Fatalf("GET: %s %q", d.Code, d.Summary)
		}
		d := post(s, `{"question":"cache","method":"HEAD","host":"example.com","path":"/app/page","request_id":"get-1"}`)
		if d.Code != adminapi.DiagnosisAmbiguous || d.Conclusion != adminapi.ConclusionUnknown {
			t.Fatalf("HEAD: %s %s %q", d.Code, d.Conclusion, d.Summary)
		}
		for _, ev := range d.Evidence {
			if ev.Decision != nil && ev.Decision.ForRequest {
				t.Fatalf("HEAD: GET sample attributed to the request: %+v", ev)
			}
		}
	})

	t.Run("a rewriting location reads the rewritten path and binds the client path", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		cfg.Servers[0].Locations[1].Rewrites = []config.RewriteConfig{{Pattern: "^/app/old$", Replacement: "/app/page", Flag: "last"}}
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ClientPath: "/app/old", ObservedAt: now, RequestID: "old-1", Method: "GET", Listen: "127.0.0.1:18081"},
		}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		d := post(s, `{"question":"cache","host":"example.com","path":"/app/old","request_id":"old-1"}`)
		if d.Code != adminapi.DiagnosisCacheStoredObserved || fake.selectors[0].Kind != cache.SelectorHost {
			t.Fatalf("/app/old: %s %q %+v", d.Code, d.Summary, fake.selectors)
		}
		d = post(s, `{"question":"cache","host":"example.com","path":"/app/page","request_id":"old-1"}`)
		if d.Code == adminapi.DiagnosisCacheStoredObserved || d.Conclusion != adminapi.ConclusionUnknown {
			t.Fatalf("/app/page: %s %q", d.Code, d.Summary)
		}
	})

	t.Run("a decision from an earlier serving generation is stale", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		fake := &countingInspector{decisions: []cache.CacheDecision{
			{Reason: "response_stored", Stage: "publication", Path: "/app/page", ObservedAt: now, Method: "GET", Listen: "127.0.0.1:18081", Generation: 2},
		}}
		deps := cacheDiagnoseDeps(cfg, fake)
		deps.LiveSnapshot = func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: cfg, RawConfig: cfg, EffectiveVersion: "ev1:cache", Generation: 3, ActivatedAt: time.Now().Add(-time.Hour)}
		}
		d := post(newTestServer(t, legacy, deps), cacheBody)
		if d.Code != adminapi.DiagnosisStaleGeneration || d.Freshness.State != "stale" {
			t.Fatalf("%s %q", d.Code, d.Summary)
		}
	})

	t.Run("root path falls back to the host selector", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		cfg.Servers[0].Locations[1].Match.Path = "/"
		cfg.Servers[0].Locations = cfg.Servers[0].Locations[1:]
		fake := &countingInspector{decisions: []cache.CacheDecision{{Reason: "response_private", Stage: "admission", Path: "/", ObservedAt: now, Method: "GET", Listen: "127.0.0.1:18081"}}}
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
		d := post(s, `{"question":"cache","host":"example.com","path":"/"}`)
		if d.Code != adminapi.DiagnosisCacheNotStored || fake.selectors[0].Kind != cache.SelectorHost {
			t.Fatalf("%s %+v", d.Code, fake.selectors)
		}
	})

	for _, c := range []struct {
		name  string
		cfg   func(*config.Config)
		body  string
		code  string
		calls int
	}{
		{"samples off reads nothing", func(*config.Config) {}, cacheBody, adminapi.DiagnosisCacheNoEvidence, 0},
		{"static location is not cached", func(*config.Config) {}, `{"question":"cache","host":"example.com","path":"/index.html"}`, adminapi.DiagnosisCacheDisabled, 0},
		{"global cache off", func(c *config.Config) { c.Cache.Enabled = false }, cacheBody, adminapi.DiagnosisCacheDisabled, 0},
		{"unsafe method", func(*config.Config) {}, `{"question":"cache","method":"POST","host":"example.com","path":"/app/page"}`, adminapi.DiagnosisCacheDisabled, 0},
		{"unnamed host is not inspected", func(c *config.Config) { c.Cache.DecisionSamples = true; c.Servers[0].ServerNames = nil }, `{"question":"cache","host":"other.test","path":"/app/page"}`, adminapi.DiagnosisCacheNoEvidence, 0},
		{"no route", func(*config.Config) {}, `{"question":"cache","host":"example.com:9","listen":"127.0.0.1:1","path":"/app/page"}`, adminapi.DiagnosisMalformed, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(false)
			c.cfg(cfg)
			fake := &countingInspector{}
			s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, fake))
			if d := post(s, c.body); d.Code != c.code || fake.calls != c.calls {
				t.Fatalf("got %s with %d reads: %s", d.Code, fake.calls, d.Summary)
			}
		})
	}

	t.Run("inspector failure, absence and busy", func(t *testing.T) {
		cfg := cacheDiagnoseConfig(true)
		s := newTestServer(t, legacy, cacheDiagnoseDeps(cfg, &countingInspector{inspectionFake: inspectionFake{fail: true}}))
		if d := post(s, cacheBody); d.Code != adminapi.DiagnosisMalformed || strings.Contains(d.Summary+d.Evidence[len(d.Evidence)-1].Detail, "SECRET") {
			t.Fatalf("failure: %s %+v", d.Code, d.Evidence)
		}
		s = newTestServer(t, legacy, cacheDiagnoseDeps(cfg, nil))
		if d := post(s, cacheBody); d.Code != adminapi.DiagnosisMalformed {
			t.Fatalf("absent inspector: %s", d.Code)
		}
		s = newTestServer(t, legacy, cacheDiagnoseDeps(cfg, &countingInspector{}))
		s.inspectionBuilders.Add(2)
		if d := post(s, cacheBody); d.Code != adminapi.DiagnosisLimitReached {
			t.Fatalf("busy: %s", d.Code)
		}
		if s.inspectionBuilders.Load() != 2 {
			t.Fatalf("builder slot leaked: %d", s.inspectionBuilders.Load())
		}
	})
}

const cacheLegacyToken = "diagnose-cache-legacy-0123456789abc"

func TestCacheDecisionAccessModes(t *testing.T) {
	req := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return r
	}
	open := newTestServer(t, config.AdminConfig{}, Deps{})
	if st, detail := open.cacheDecisionAccess(req("")); st != diagnose.CacheDenied || !strings.Contains(detail, "admin token or RBAC") {
		t.Fatalf("open mode: %d %q", st, detail)
	}
	legacy := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, Deps{})
	if st, _ := legacy.cacheDecisionAccess(req(cacheLegacyToken)); st != diagnose.CacheRead {
		t.Fatalf("legacy token: %d", st)
	}
	if st, _ := legacy.cacheDecisionAccess(req("wrong")); st != diagnose.CacheDenied {
		t.Fatalf("wrong legacy token: %d", st)
	}
	rbacServer := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, nil, []rbac.PrincipalDef{{Name: "root", Role: rbac.RoleAdmin, Token: "diagnose-cache-root-0123456789abcde"}}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rbacServer.UpdatePolicy(policy)
	r := req("diagnose-cache-root-0123456789abcde")
	if st, _ := rbacServer.cacheDecisionAccess(r); st != diagnose.CacheDenied {
		t.Fatalf("no context identity must be denied: %d", st)
	}
	r = r.WithContext(rbac.WithIdentity(r.Context(), rbac.Identity{Principal: "someone-else"}))
	if st, _ := rbacServer.cacheDecisionAccess(r); st != diagnose.CacheDenied {
		t.Fatalf("principal mismatch must be denied: %d", st)
	}
}

func TestDiagnoseCachePolicyNonServingSelections(t *testing.T) {
	cfg := cacheDiagnoseConfig(true)
	if diagnoseCachePolicy(cfg, diagnose.Simulation{}, "GET") != nil || diagnoseCachePolicy(nil, diagnose.Simulation{}, "GET") != nil {
		t.Fatal("policy without a selection")
	}
	loc := cfg.Servers[0].Locations[1]
	for _, action := range []string{adminapi.DiagnosisActionRedirectHTTPS, adminapi.DiagnosisActionRewriteRedirect, adminapi.DiagnosisActionWithdrawn} {
		p := diagnoseCachePolicy(cfg, diagnose.Simulation{Selected: &adminapi.DiagnosisSelection{Action: action}, Location: &loc}, "GET")
		if p == nil || !p.Enabled || p.Route || p.ActionCacheable {
			t.Fatalf("%s: %+v", action, p)
		}
	}
	if p := diagnoseCachePolicy(cfg, diagnose.Simulation{Selected: &adminapi.DiagnosisSelection{Action: "proxy"}}, "HEAD"); p == nil || p.Route || !p.MethodCacheable {
		t.Fatalf("selection without a location: %+v", p)
	}
}

// TestDiagnoseCacheRechecksAuthorizationAfterRead mirrors cache inspection's
// post-read check: a permission revoked, or authorization replaced, while the
// decisions are read withholds them.
func TestDiagnoseCacheRechecksAuthorizationAfterRead(t *testing.T) {
	const reader = "diagnose-cache-reader-0123456789abc"
	build := func(perms ...rbac.Permission) *rbac.Policy {
		var granted []string
		for _, p := range perms {
			granted = append(granted, string(p))
		}
		policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{"cache-reader": granted}, []rbac.PrincipalDef{
			{Name: "root", Role: rbac.RoleAdmin, Token: "diagnose-cache-root-0123456789abcde"},
			{Name: "cache-reader", Role: "cache-reader", Token: reader},
		}, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return policy
	}
	for _, c := range []struct {
		name   string
		after  []rbac.Permission
		code   string
		detail string
	}{
		{"revoked", []rbac.Permission{rbac.StatusRead}, adminapi.DiagnosisPermissionDenied, "revoked during the cache read"},
		{"replaced", []rbac.Permission{rbac.StatusRead, rbac.CacheInspect}, adminapi.DiagnosisMalformed, "authorization changed during the cache read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			fake := &countingInspector{decisions: []cache.CacheDecision{
				{Reason: "cookie_bypass", Stage: "bypass", Path: "/app/page", ObservedAt: time.Now()},
			}}
			s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, cacheDiagnoseDeps(cfg, fake))
			s.UpdatePolicy(build(rbac.StatusRead, rbac.CacheInspect))
			fake.during = func() { s.UpdatePolicy(build(c.after...)) }
			code, d, body := cacheDiagnose(t, s.routes(), reader, cacheBody)
			if code != http.StatusOK || d.Code != c.code || fake.calls != 1 {
				t.Fatalf("%d %s calls=%d: %s", code, d.Code, fake.calls, body)
			}
			if !strings.Contains(body, c.detail) || strings.Contains(body, `"reason":"cookie_bypass"`) {
				t.Fatalf("decisions must be withheld with the reason: %s", body)
			}
			if n := len(s.audit.snapshot("cache.inspect", "success", 0)); n != 0 {
				t.Fatalf("withheld read audited as success: %d", n)
			}
			if n := len(s.audit.snapshot("cache.inspect", "denied", 0)); n != 1 {
				t.Fatalf("withheld read audit events = %d, want 1", n)
			}
		})
	}
}

// TestDiagnoseCacheEventStreamWasLookedUp: sse_bypass and a 101 are recorded
// when the origin's headers arrive, after the lookup, so the finding must not
// say the request skipped lookup; after a validation it says so. It holds while the stream is
// still open, after it ends (capture_not_stored names the stream as its
// cause), and for a range fill.
func TestDiagnoseCacheEventStreamWasLookedUp(t *testing.T) {
	diagnoseID := func(t *testing.T, cfg *config.Config, c *cache.Cache, id string) adminapi.Diagnosis {
		t.Helper()
		s := newTestServer(t, config.AdminConfig{Token: cacheLegacyToken}, cacheDiagnoseDeps(cfg, coarseClockInspector{c}))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(`{"question":"cache","host":"example.com","path":"/app/page","request_id":"`+id+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+cacheLegacyToken)
		rec := httptest.NewRecorder()
		s.handleV1Diagnose(rec, req)
		var d adminapi.Diagnosis
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return d
	}
	for _, tc := range []struct {
		name     string
		rng      bool
		live     bool
		validate bool
		reply    func(w http.ResponseWriter)
		cause    string
	}{
		{name: "live stream", live: true, cause: "sse_bypass"},
		{name: "ended stream", cause: "sse_bypass"},
		{name: "range fill", rng: true, cause: "sse_bypass"},
		{name: "validation", validate: true, cause: "cached response needed validation"},
		// A protocol switch answering a plain request.
		{name: "switching protocols", cause: "interim_response_not_captured", reply: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusSwitchingProtocols)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheDiagnoseConfig(true)
			cfg.Cache.RangeEnabled = tc.rng
			c, err := cache.New(cfg.Cache, nil)
			if err != nil {
				t.Fatal(err)
			}
			release, sent := make(chan struct{}), make(chan struct{})
			first := tc.validate
			h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.reply != nil {
					tc.reply(w)
					return
				}
				if first {
					first = false
					w.Header().Set("Cache-Control", "no-cache")
					w.Header().Set("ETag", `"a"`)
					_, _ = w.Write([]byte("x"))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("data: x\n\n"))
				if tc.live {
					close(sent)
					<-release
				}
			}), cache.CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
			if tc.validate {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://example.com/app/page", nil))
			}
			req := httptest.NewRequest("GET", "http://example.com/app/page", nil)
			if tc.rng {
				req.Header.Set("Range", "bytes=0-1")
			}
			req = req.WithContext(middleware.WithRequestID(req.Context(), "s1"))
			done := make(chan struct{})
			go func() { h.ServeHTTP(httptest.NewRecorder(), req); close(done) }()
			if tc.live {
				<-sent
				defer func() { close(release); <-done }()
			} else {
				<-done
			}
			d := diagnoseID(t, cfg, c, "s1")
			if d.Code != adminapi.DiagnosisCacheNotStored || !strings.Contains(d.Summary, tc.cause) || strings.Contains(d.Summary, "skipped cache lookup") {
				t.Fatalf("%s %q", d.Code, d.Summary)
			}
		})
	}
}
