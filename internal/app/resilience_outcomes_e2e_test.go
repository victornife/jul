// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/upstream"
)

func TestCanaryEnableAndRollbackRehearsalUnderMixedTraffic(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	metrics := observability.NewMetrics(observability.WithHostLabel(true), observability.WithRouteLabel(true))
	factory.Metrics = metrics

	var circuitTrips, retryMetricCount, budgetDeniedCount atomic.Int64
	poolReg := upstream.NewRegistry(upstream.RegistryOptions{
		Logger:      factory.Log,
		DialContext: (&net.Dialer{}).DialContext,
		OnCircuitTransition: func(_ string, to upstream.BackendState) {
			if to == upstream.StateCircuitOpen {
				circuitTrips.Add(1)
			}
		},
		OnRetryAttempt: func(_ string, _ upstream.StopReason) {
			retryMetricCount.Add(1)
		},
		OnRetryBudgetDenied: func(string) {
			budgetDeniedCount.Add(1)
		},
	})
	defer poolReg.CloseAll()
	factory.PoolReg = poolReg
	factory.GenRes = NewGenerationResources(poolReg)

	var failing503 atomic.Bool
	failing503.Store(true)
	var b0Hits, b1Hits, b2Hits atomic.Int64

	sseRelease := make(chan struct{})
	sseEntered := make(chan struct{})
	var sseOnce sync.Once

	sseServe := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: hello\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		sseOnce.Do(func() { close(sseEntered) })
		<-sseRelease
	}

	s0 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b0Hits.Add(1)
		if r.URL.Path == "/api/stream" {
			sseServe(w)
			return
		}
		if failing503.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "shedding")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer s0.Close()

	s1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b1Hits.Add(1)
		if r.URL.Path == "/api/stream" {
			sseServe(w)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer s1.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b2Hits.Add(1)
		if r.URL.Path == "/api/stream" {
			sseServe(w)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer s2.Close()

	routeID := "r-406canary00000000000000000"
	buildCfg := func(retryOn, circuitOn []string) *config.Config {
		return &config.Config{
			Global: config.GlobalConfig{ShutdownTimeout: config.Duration(5 * time.Second)},
			Observability: config.ObservabilityConfig{
				Metrics: config.MetricsConfig{RouteLabel: true, HostLabel: true},
			},
			Upstreams: []config.UpstreamConfig{{
				Name:     "api",
				Strategy: "round_robin",
				Servers: []config.UpstreamServer{
					{Address: strings.TrimPrefix(s0.URL, "http://"), Weight: 1},
					{Address: strings.TrimPrefix(s1.URL, "http://"), Weight: 1},
					{Address: strings.TrimPrefix(s2.URL, "http://"), Weight: 1},
				},
				Resilience: &config.ResilienceConfig{
					MaxFails:           2,
					FailTimeout:        config.Duration(40 * time.Millisecond),
					RetryAttempts:      2,
					RetryDeadline:      config.Duration(2 * time.Second),
					RetryBudgetPercent: 25,
					RetryOn:            retryOn,
					CircuitOn:          circuitOn,
				},
			}},
			Servers: []config.ServerConfig{{
				Listen:      "127.0.0.1:18089",
				ServerNames: []string{"canary.example.test"},
				Locations: []config.LocationConfig{{
					RouteID:   &routeID,
					Match:     config.MatchConfig{Type: "prefix", Path: "/api/"},
					ProxyPass: "http://api",
				}},
			}},
		}
	}

	type activeGen struct {
		h      http.Handler
		snaps  upstream.SnapshotMap
		retire func()
	}
	var current atomic.Pointer[activeGen]
	var retired []func()
	defer func() {
		for _, fn := range retired {
			if fn != nil {
				fn()
			}
		}
	}()

	publish := func(cfg *config.Config) {
		t.Helper()
		factory.Metrics.SetHTTPLabelInventory(cfg.Servers)
		handlers, _, commitFn, abortFn, err := factory.Prepare(context.Background(), cfg)
		if err != nil {
			abortFn()
			t.Fatalf("Prepare: %v", err)
		}
		snaps, retire := commitFn()
		poolReg.Activate()
		prev := current.Swap(&activeGen{h: handlers["127.0.0.1:18089"], snaps: snaps, retire: retire})
		if prev != nil {
			retired = append(retired, prev.retire)
		}
	}

	serve := func(path string) int {
		g := current.Load()
		req := httptest.NewRequest(http.MethodGet, "http://canary.example.test"+path, nil)
		req = req.WithContext(upstream.WithSnapshot(req.Context(), g.snaps))
		rec := httptest.NewRecorder()
		g.h.ServeHTTP(rec, req)
		return rec.Code
	}

	// Phase 1: Default-off baseline — 1/3 of requests hit b0 and return 503.
	publish(buildCfg(nil, nil))
	phase1503 := 0
	for range 90 {
		if serve("/api/items") == http.StatusServiceUnavailable {
			phase1503++
		}
	}
	if phase1503 == 0 || circuitTrips.Load() != 0 {
		t.Fatalf("phase 1 default-off: 503=%d trips=%d, want 503>0 and 0 trips", phase1503, circuitTrips.Load())
	}

	// Start a long-lived SSE stream in flight across canary enable and rollback reloads.
	var sseWG sync.WaitGroup
	sseWG.Add(1)
	go func() {
		defer sseWG.Done()
		_ = serve("/api/stream")
	}()
	select {
	case <-sseEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE stream did not start")
	}

	// Phase 2: Hot-enable retry_on + circuit_on on the reused pool while traffic runs concurrently.
	stopWorkers := make(chan struct{})
	var workerWG sync.WaitGroup
	var phase2Errs atomic.Int64
	for range 4 {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for {
				select {
				case <-stopWorkers:
					return
				default:
					if code := serve("/api/items"); code != http.StatusOK {
						phase2Errs.Add(1)
					}
				}
			}
		}()
	}
	publish(buildCfg([]string{"http_503"}, []string{"http_503"}))
	time.Sleep(60 * time.Millisecond)
	close(stopWorkers)
	workerWG.Wait()

	if circuitTrips.Load() == 0 || retryMetricCount.Load() == 0 {
		t.Fatalf("phase 2 enabled canary: trips=%d retries=%d, want both > 0", circuitTrips.Load(), retryMetricCount.Load())
	}

	// Phase 3: Hot-rollback to retry_on = [] and circuit_on = [], remove fault, and let cooldown recover.
	publish(buildCfg([]string{}, []string{}))
	failing503.Store(false)
	close(sseRelease)
	sseWG.Wait()
	time.Sleep(60 * time.Millisecond)

	// Drive post-rollback traffic so any half-open backend closes cleanly.
	for range 30 {
		if code := serve("/api/items"); code != http.StatusOK {
			t.Fatalf("post-rollback recovery status = %d, want 200", code)
		}
	}

	stats := poolReg.Stats()
	if len(stats) != 1 || stats[0].Active != 0 || stats[0].Pending != 0 || stats[0].Eligible != 3 {
		t.Fatalf("steady-state pool stats after rollback = %+v, want Active=0 Pending=0 Eligible=3", stats)
	}
	runtime.GC()
}
