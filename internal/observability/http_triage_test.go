// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
	"jul/internal/upstream"
)

func TestHTTPTriageScopesAndWindows(t *testing.T) {
	for _, labels := range []bool{true, false} {
		t.Run(fmt.Sprint(labels), func(t *testing.T) {
			const listener = "127.0.0.1:8080"
			route := "api"
			m := NewMetrics(WithRouteLabel(labels))
			servers := []config.ServerConfig{{Listen: listener, Locations: []config.LocationConfig{{RouteID: &route}, {}}}}
			pools := []upstream.PoolSnapshotKey{{Name: "origin", Scheme: "http"}}
			m.PrepareHTTPTriage(1, servers, pools)()
			sampler := m.httpTriage.Load()
			base := time.Now().Add(-TriageSampleInterval)
			sampler.sample(base)
			if got := m.HTTPTriage(1, TriageSampleInterval); got.State != "insufficient_samples" || got.Rows != nil {
				t.Fatalf("first sample: %+v", got)
			}
			reg := respwriter.NewExchangeRegistry()
			drive := func(gen uint64, route string, status int, outcome middleware.HTTPOutcome, pool string) {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, "/path?not-retained=1", nil)
				req = req.WithContext(respwriter.WithExchangeRegistry(req.Context(), reg, gen, listener))
				handler := middleware.RequestID()(m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					middleware.SetHTTPMetricLabels(r, "ignored", route)
					middleware.EnterHTTPProxyPool(r.Context(), pool, "http")
					middleware.RecordHTTPOutcome(r.Context(), outcome, status)
					w.WriteHeader(status)
				})))
				handler.ServeHTTP(httptest.NewRecorder(), req)
			}
			drive(1, route, 503, middleware.HTTPNoEligibleBackend, "origin")
			drive(1, route, 429, middleware.HTTPAdmissionRefused, "")
			drive(1, "_unidentified", 200, middleware.HTTPOutcomeUnknown, "")
			drive(1, "_unmatched", 404, middleware.HTTPOutcomeUnknown, "")
			drive(1, route, 502, middleware.HTTPOutcomeUnknown, "origin")
			drive(1, route, 500, middleware.HTTPRelayedBackend5xx, "attacker.example")
			drive(2, route, 504, middleware.HTTPUpstreamTimeout, "origin")
			sampler.sample(time.Now())
			got := m.HTTPTriage(1, TriageSampleInterval)
			if got.State != "sampled" || got.RouteLabels != labels {
				t.Fatalf("window: %+v", got)
			}
			at := func(key HTTPTriageScope) HTTPTriageCounts {
				t.Helper()
				for _, row := range got.Rows {
					if row.Scope == key {
						return row.Counts
					}
				}
				t.Fatalf("missing %v", key)
				return HTTPTriageCounts{}
			}
			node := at(httpTriageNode)
			if node.Requests != 6 || node.Errors != 3 || node.Affected != 4 || node.Outcomes[middleware.HTTPRelayedBackend5xx] != 1 ||
				node.Outcomes[middleware.HTTPUpstreamTimeout] != 0 || node.LastFailure != middleware.HTTPRelayedBackend5xx {
				t.Fatalf("node: %+v", node)
			}
			pool := at(HTTPTriageScope{Kind: "pool", Name: "origin", Scheme: "http"})
			if pool.Requests != 2 || pool.Affected != 2 || pool.Outcomes[middleware.HTTPNoEligibleBackend] != 1 {
				t.Fatalf("pool: %+v", pool)
			}
			if labels {
				r := at(HTTPTriageScope{Kind: "route", Name: route, Listener: listener})
				if r.Requests != 4 || r.Outcomes[middleware.HTTPAdmissionRefused] != 1 ||
					at(HTTPTriageScope{Kind: "bucket", Name: "_unidentified", Listener: listener}).Requests != 1 ||
					at(HTTPTriageScope{Kind: "bucket", Name: "_unmatched"}).Requests != 1 {
					t.Fatalf("route: %+v", r)
				}
			}
			if _, exists := sampler.index[HTTPTriageScope{Kind: "pool", Name: "attacker.example", Scheme: "http"}]; exists {
				t.Fatal("unconfigured pool became a series")
			}
			m.PrepareHTTPTriage(2, servers, pools)()
			if got := m.HTTPTriage(1, TriageSampleInterval); got.State != "superseded" {
				t.Fatalf("retired counters: %+v", got)
			}
			drive(1, route, 503, middleware.HTTPNoEligibleBackend, "origin")
			next := m.httpTriage.Load()
			next.sample(base)
			next.sample(base.Add(TriageSampleInterval))
			if got := m.HTTPTriage(2, TriageSampleInterval); got.Rows[0].Counts.Requests != 0 {
				t.Fatalf("old request leaked into replacement: %+v", got)
			}
		})
	}
}

func TestHTTPTriageOrdersFailuresOnTheSameClockTick(t *testing.T) {
	m := NewMetrics()
	m.PrepareHTTPTriage(1, nil, nil)()
	sampler := m.httpTriage.Load()
	base := time.Now().Add(-2 * TriageSampleInterval)
	sampler.shards[0].current[0].record(middleware.HTTPAdmissionRefused, 429, base, 1)
	sampler.sample(base)
	sampler.shards[3].current[0].record(middleware.HTTPNoEligibleBackend, 503, base, 2)
	sampler.shards[5].current[0].record(middleware.HTTPRelayedBackend5xx, 500, base, 3)
	sampler.sample(base.Add(TriageSampleInterval))
	if got := m.HTTPTriage(1, TriageSampleInterval); got.State != "sampled" ||
		got.Rows[0].Counts.LastFailure != middleware.HTTPRelayedBackend5xx ||
		got.Rows[0].Counts.Affected != 2 {
		t.Fatalf("equal timestamps hid the last in-window failure: %+v", got)
	}
	sampler.sample(base.Add(2 * TriageSampleInterval))
	if got := m.HTTPTriage(1, TriageSampleInterval); got.State != "sampled" ||
		got.Rows[0].Counts.LastFailure != middleware.HTTPOutcomeUnknown {
		t.Fatalf("empty window inherited a previous failure: %+v", got)
	}
}

func TestHTTPTriageRejectsGapAndCounterReset(t *testing.T) {
	m := NewMetrics()
	m.PrepareHTTPTriage(1, nil, nil)()
	sampler := m.httpTriage.Load()
	base := time.Now()
	sampler.shards[0].current[0].Affected = 1
	sampler.sample(base)
	sampler.shards[0].current[0].Affected = 0
	sampler.sample(base.Add(TriageSampleInterval))
	if got := sampler.window(base.Add(TriageSampleInterval), TriageSampleInterval); got.State != "reset" || got.Rows != nil {
		t.Fatalf("reset: %+v", got)
	}
	afterGap := base.Add(4 * TriageSampleInterval)
	sampler.sample(afterGap)
	if got := sampler.window(afterGap, 2*TriageSampleInterval); got.State != "sample_gap" || got.Rows != nil {
		t.Fatalf("gap: %+v", got)
	}
	sampler.sample(afterGap.Add(TriageSampleInterval))
	if got := sampler.window(afterGap.Add(TriageSampleInterval), TriageSampleInterval); got.State != "sampled" || got.Rows[0].Counts.Requests != 0 {
		t.Fatalf("fresh zero interval: %+v", got)
	}
	if got := sampler.window(afterGap.Add(4*TriageSampleInterval), TriageSampleInterval); got.State != "sample_gap" || got.Rows != nil {
		t.Fatalf("expired sample: %+v", got)
	}
}

func TestHTTPTriageBoundsInventoryAcrossPublication(t *testing.T) {
	m := NewMetrics(WithRouteLabel(true))
	if got := m.HTTPTriage(1, TriageSampleInterval); got.State != "unavailable" {
		t.Fatalf("before publication: %+v", got)
	}
	const listener = "127.0.0.1:8080"
	server := config.ServerConfig{Listen: listener}
	for i := range TriageMaxScopes + 1 {
		server.Locations = append(server.Locations, config.LocationConfig{RouteID: new(fmt.Sprintf("route-%04d", i))})
	}
	m.PrepareHTTPTriage(1, []config.ServerConfig{server}, nil)()
	retired := m.httpTriage.Load()
	replace := m.PrepareHTTPTriage(2, []config.ServerConfig{{Listen: listener}}, nil)
	if m.httpTriage.Load() != retired {
		t.Fatal("prepare published a candidate's inventory")
	}
	base := time.Now().Add(-TriageSampleInterval)
	retired.sample(base)
	retired.record(listener, *server.Locations[len(server.Locations)-1].RouteID, &middleware.HTTPObservation{}, 503)
	retired.sample(base.Add(TriageSampleInterval))
	if got := m.HTTPTriage(1, TriageSampleInterval); !got.InventoryCap || len(got.Rows) != TriageMaxScopes ||
		got.Rows[0].Counts.Requests != 1 || got.Rows[0].Counts.Errors != 1 {
		t.Fatalf("truncated inventory lost aggregate traffic, cap=%v rows=%d state=%s", got.InventoryCap, len(got.Rows), got.State)
	}
	replace()
	if got := m.HTTPTriage(2, TriageSampleInterval); got.InventoryCap || got.State != "insufficient_samples" || len(got.Rows) > 0 {
		t.Fatalf("scope churn reused old samples: %+v", got)
	}
}

func BenchmarkHTTPTriageMiddleware(b *testing.B) {
	for _, mode := range []string{"baseline", "node", "route-baseline", "route"} {
		b.Run(mode, func(b *testing.B) {
			const listener = "127.0.0.1:8080"
			route := "api"
			m := NewMetrics(WithRouteLabel(mode == "route" || mode == "route-baseline"))
			if mode == "node" || mode == "route" {
				m.PrepareHTTPTriage(1, []config.ServerConfig{{Listen: listener, Locations: []config.LocationConfig{{RouteID: &route}}}},
					[]upstream.PoolSnapshotKey{{Name: "origin", Scheme: "http"}})()
			}
			reg := respwriter.NewExchangeRegistry()
			h := middleware.RequestID()(m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				middleware.SetHTTPMetricLabels(r, "edge.test", route)
				middleware.EnterHTTPProxyPool(r.Context(), "origin", "http")
				w.WriteHeader(http.StatusOK)
			})))
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				req := httptest.NewRequest(http.MethodGet, "http://edge.test/api", nil)
				req = req.WithContext(respwriter.WithExchangeRegistry(req.Context(), reg, 1, listener))
				for pb.Next() {
					h.ServeHTTP(httptest.NewRecorder(), req)
				}
			})
		})
	}
}
