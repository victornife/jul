// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
)

func uploadDirectionsConfig() *config.Config {
	cfg := config.ProxyTarget("http://127.0.0.1:9001", ":8080")
	cfg.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 1 << 20}
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"}
	return cfg
}

// The upload classifiers separate override-only, upload-only and wider edits.
func TestUploadChangeClassification(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		edit                     func(*config.Config)
		scopeEqual, only, timers bool
	}{
		{"unchanged", func(*config.Config) {}, true, false, false},
		{"global timer", func(c *config.Config) { c.UploadPacing.MaxUploadDuration = config.Duration(3 * time.Hour) }, true, true, false},
		{"route override", func(c *config.Config) {
			c.Servers[0].Locations[0].UploadAdmissionTimeout = config.Duration(time.Second)
		}, true, true, true},
		{"method order", func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"POST", "PUT"} }, true, false, false},
		{"opt-in", func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"PATCH"} }, false, true, false},
		{"upload pool binding", func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingSubpool = "uploads" }, false, true, false},
		{"rate", func(c *config.Config) { c.UploadPacing.RateBytesPerSecond = 2 << 20 }, true, true, false},
		{"disable", func(c *config.Config) { c.UploadPacing = nil }, true, true, false},
		{"timer with other serving edit", func(c *config.Config) {
			c.UploadPacing.ReadStallTimeout = config.Duration(time.Minute)
			c.Compression.Enabled = config.Bool(false)
		}, true, false, false},
		{"route match", func(c *config.Config) { c.Servers[0].Locations[0].Match.Path = "/other" }, false, false, false},
		{"grpc", func(c *config.Config) { c.Servers[0].Locations[0].GRPC = true }, false, false, false},
		{"server names", func(c *config.Config) { c.Servers[0].ServerNames = []string{"example.test"} }, false, false, false},
		{"route count", func(c *config.Config) {
			c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/x"}, Return: 204})
		}, false, false, false},
		{"server count", func(c *config.Config) { c.Servers = append(c.Servers, c.Servers[0]) }, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, candidate := uploadDirectionsConfig(), uploadDirectionsConfig()
			tc.edit(candidate)
			if got := UploadPacingScopeEqual(current, candidate); got != tc.scopeEqual {
				t.Errorf("UploadPacingScopeEqual = %t, want %t", got, tc.scopeEqual)
			}
			if got := UploadOnlyChange(current, candidate); got != tc.only {
				t.Errorf("UploadOnlyChange = %t, want %t", got, tc.only)
			}
			if got := UploadOverrideOnlyChange(current, candidate); got != tc.timers {
				t.Errorf("UploadOverrideOnlyChange = %t, want %t", got, tc.timers)
			}
		})
	}
	if UploadPacingScopeEqual(nil, uploadDirectionsConfig()) || UploadOnlyChange(uploadDirectionsConfig(), nil) {
		t.Fatal("nil configuration classified as unchanged")
	}
}

// Eligibility follows the route each request selects and its method opt-ins.
func TestUploadEligibilitySelectsRoute(t *testing.T) {
	cfg := uploadDirectionsConfig()
	cfg.Servers[0].Locations = append([]config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/health"}, Return: 204}}, cfg.Servers[0].Locations...)
	eligible, err := uploadEligibility(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"PUT", "/upload", true},
		{"PATCH", "/upload", false},
		{"PUT", "/health", false},
	} {
		if got := eligible(newPacingRequestScope(":8080", httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil))); got != tc.want {
			t.Errorf("%s %s eligible = %t, want %t", tc.method, tc.path, got, tc.want)
		}
	}
	if !eligible("unknown scope") {
		t.Error("an unknown scope must be treated as eligible")
	}
	cfg.UploadPacing = nil
	if disabled, err := uploadEligibility(cfg); err != nil || disabled(newPacingRequestScope(":8080", httptest.NewRequest("PUT", "http://example.test/upload", nil))) {
		t.Fatalf("disabled pacing is eligible: %v", err)
	}
}

func TestPacingPublicationSelectsRoutesWithNormalizedRequestID(t *testing.T) {
	const addr = ":8080"
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			before := uploadDirectionsConfig()
			before.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536}
			loc := before.Servers[0].Locations[0]
			loc.Match = config.MatchConfig{Type: "exact", Path: "/target", Headers: []config.HeaderMatch{
				{Name: middleware.HeaderRequestID, Op: "present"},
			}}
			loc.UploadPacingMethods = []string{http.MethodPost}
			before.Servers[0].Locations = append([]config.LocationConfig{loc}, before.Servers[0].Locations...)
			after, err := before.Clone()
			if err != nil {
				t.Fatal(err)
			}
			target := &after.Servers[0].Locations[0]
			s := New(before, before, lifecycle.Fingerprint{}, discardLogger(), nil, nil, nil)
			tracker, err := downloadbudget.NewManager(3, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer tracker.Close()
			var selection func(context.Context) (downloadbudget.Selection, bool)
			var dir pacingDirection
			if method == http.MethodGet {
				target.DownloadPacingSubpool = "new"
				s.DownloadBudget = tracker
				s.DownloadSubpools, err = downloadbudget.NewSubpoolManager(*downloadPolicy(before), 3, 3)
				if err != nil {
					t.Fatal(err)
				}
				defer s.DownloadSubpools.Close()
				selection = downloadbudget.SelectionFromContext
				dir = pacingDirections()[1]
			} else {
				target.UploadPacingSubpool = "new"
				s.UploadBudget = tracker
				selection = downloadbudget.UploadSelectionFromContext
				dir = pacingDirections()[0]
			}
			predicates, err := dir.scopePredicates(before, after)
			if err != nil {
				t.Fatal(err)
			}
			fence := func(scope any) bool {
				affected, _ := predicates(scope)
				return affected
			}
			drain := func(scope any) bool {
				_, newlyEligible := predicates(scope)
				return newlyEligible
			}
			begun := make(chan error, 1)
			finish := make(chan struct{})
			finished := make(chan struct{})
			active := middleware.RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				sel, _ := selection(r.Context())
				if sel.Lease == nil {
					begun <- errors.New("missing unpaced lease")
					return
				}
				begun <- sel.Lease.Begin()
				<-finish
			}))
			s.handlers.Store(s.newGeneration(map[string]http.Handler{addr: active}, nil, 1))
			go func() {
				defer close(finished)
				s.listenerHandler(addr, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "http://example.test/target", strings.NewReader("body")))
			}()
			t.Cleanup(func() {
				select {
				case <-finish:
				default:
					close(finish)
				}
				<-finished
			})
			if err := <-begun; err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			blocked, err := tracker.PrepareScopedPublication(ctx, nil, fence, drain)
			cancel()
			if blocked != nil {
				blocked.Release()
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("publication did not wait for the generated-ID route: %v", err)
			}
			close(finish)
			<-finished
			pub, err := tracker.PrepareScopedPublication(context.Background(), nil, fence, drain)
			if err != nil {
				t.Fatal(err)
			}
			defer pub.Release()
			var servedID string
			handler := middleware.RequestID()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				servedID = middleware.GeneratedRequestIDFrom(r.Context())
				sel, _ := selection(r.Context())
				if errors.Is(sel.Err, downloadbudget.ErrTransition) {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			s.handlers.Store(s.newGeneration(map[string]http.Handler{addr: handler}, nil, 1))
			for path, want := range map[string]int{"/target": http.StatusServiceUnavailable, "/fallback": http.StatusNoContent} {
				w := httptest.NewRecorder()
				s.listenerHandler(addr, nil).ServeHTTP(w, httptest.NewRequest(method, "http://example.test"+path, strings.NewReader("body")))
				if w.Code != want || servedID == "" || w.Header().Get(middleware.HeaderRequestID) != servedID {
					t.Fatalf("%s: status=%d want=%d, echoed=%q generated=%q", path, w.Code, want, w.Header().Get(middleware.HeaderRequestID), servedID)
				}
			}
		})
	}
}

func TestPacingScopeKeepsRepeatedHeaderValuesAfterRequestMutation(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/target?before=1", nil)
		r.Header["X-Tenant"] = []string{"first", "second"}
		if fallback {
			r.Header["X-Extra"] = []string{"one", "two", "three"}
		}
		snapshot := newPacingRequestScope(":8080", r)
		r.Header["X-Tenant"][0] = "changed"
		r.Header.Del("X-Extra")
		r.URL.RawQuery = "after=1"
		got := snapshot.request()
		if values := got.Header.Values("X-Tenant"); strings.Join(values, ",") != "first,second" || got.URL.RawQuery != "before=1" {
			t.Fatalf("fallback=%t: scope was changed: headers=%v query=%q", fallback, got.Header, got.URL.RawQuery)
		}
		if fallback && len(got.Header.Values("X-Extra")) != 3 {
			t.Fatalf("fallback lost a routing header: %v", got.Header)
		}
	}
}

func TestMixedDownloadRateChangeDoesNotDrainUnchangedRoute(t *testing.T) {
	for _, named := range []bool{false, true} {
		label := "flat"
		if named {
			label = "named"
		}
		t.Run(label, func(t *testing.T) {
			testMixedDownloadRateChange(t, named)
		})
	}
}

func testMixedDownloadRateChange(t *testing.T, named bool) {
	t.Helper()
	before := uploadDirectionsConfig()
	before.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536}
	if named {
		before.DownloadPacing.Subpools = map[string]config.PacingSubpoolConfig{
			"exports": {RateBytesPerSecond: 500, BurstBytes: 65536},
		}
		before.Servers[0].Locations = append(before.Servers[0].Locations, config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: "/exports"},
			ProxyPass: "http://127.0.0.1:9001", DownloadPacingSubpool: "exports",
		})
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.DownloadPacing.RateBytesPerSecond *= 2
	after.Servers[0].Locations = append(after.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/new"}, ProxyPass: "http://127.0.0.1:9001",
	})
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	pools, err := downloadbudget.NewSubpoolManager(*downloadPolicy(before), 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	if named {
		parent, children, lend := downloadPoolConfig(before)
		if err := pools.ConfigureWithLending(parent, children, lend); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{cfg: before, DownloadBudget: manager, DownloadSubpools: pools}
	scope := newPacingRequestScope(":8080", httptest.NewRequest(http.MethodGet, "/same", nil))
	_, lease, err := manager.SelectScopedWith(nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	if err := lease.Begin(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	plan := ReloadPlan{s: s, Candidate: &config.Candidate{Effective: after}, ctx: ctx}
	pub, err := plan.prepareScopedSubpoolPacing(ctx, s.pacingDirections()[1])
	if err != nil {
		t.Fatalf("mixed publication waited for unchanged transfer: %v", err)
	}
	defer pub.Release()
	changed := newPacingRequestScope(":8080", httptest.NewRequest(http.MethodGet, "/new", nil))
	if _, next, err := manager.SelectScopedWith(nil, changed); !errors.Is(err, downloadbudget.ErrTransition) {
		if next != nil {
			next.Done()
		}
		t.Fatalf("changed route was not fenced: %v", err)
	}
}

func TestDownloadPoolRebindFencesGETButNotHEAD(t *testing.T) {
	before := uploadDirectionsConfig()
	before.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"media":   {RateBytesPerSecond: 500, BurstBytes: 65536},
			"exports": {RateBytesPerSecond: 500, BurstBytes: 65536},
		},
	}
	before.Servers[0].Locations[0].DownloadPacingSubpool = "media"
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].DownloadPacingSubpool = "exports"
	predicates, err := pacingDirections()[1].scopePredicates(before, after)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req := httptest.NewRequest(method, "https://example.test/", nil)
		fenced, drains := predicates(newPacingRequestScope(":8080", req))
		if want := method == http.MethodGet; fenced != want || drains != want {
			t.Errorf("%s: fence=%t drain=%t, want %t", method, fenced, drains, want)
		}
	}
}

func TestDownloadActivationFencesExtendedWebSocketHandshake(t *testing.T) {
	before := uploadDirectionsConfig()
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536}
	predicates, err := pacingDirections()[1].scopePredicates(before, after)
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []int{2, 3} {
		r := httptest.NewRequest(http.MethodConnect, "https://example.test/", nil)
		r.ProtoMajor = protocol
		if protocol == 2 {
			r.Proto = "HTTP/2.0"
			r.Header[":protocol"] = []string{"websocket"}
		} else {
			r.Proto = "websocket"
		}
		r.Header.Set("Sec-WebSocket-Version", "13")
		if fence, drain := predicates(newPacingRequestScope(":8080", r)); !fence || !drain {
			t.Errorf("HTTP/%d valid handshake: fence=%t drain=%t", protocol, fence, drain)
		}
		r.Header.Del("Sec-WebSocket-Version")
		if fence, drain := predicates(newPacingRequestScope(":8080", r)); fence || drain {
			t.Errorf("HTTP/%d invalid handshake: fence=%t drain=%t", protocol, fence, drain)
		}
	}
}

func TestDownloadFenceFollowsDualBoundMethodIntersection(t *testing.T) {
	before := uploadDirectionsConfig()
	before.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536}
	loc := &before.Servers[0].Locations[0]
	loc.DownloadPacingPost = true
	loc.UploadPacingSubpool = "uploads"
	loc.UploadPacingMethods = []string{http.MethodPost}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].DownloadPacingSubpool = "downloads"
	predicates, err := pacingDirections()[1].scopePredicates(before, after)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "http://example.test/target", nil)
		fenced, drains := predicates(newPacingRequestScope(":8080", req))
		if want := method == http.MethodPost; fenced != want || drains != want {
			t.Fatalf("%s: fence=%t drain=%t, want %t", method, fenced, drains, want)
		}
	}
}
