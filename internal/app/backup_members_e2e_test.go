// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/upstream"
)

func TestBackupMemberFailoverFailbackRealTraffic(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	poolReg := upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer poolReg.CloseAll()
	factory.PoolReg = poolReg
	factory.GenRes = NewGenerationResources(poolReg)

	var primaryDown, secondPrimaryDown, standbyDown atomic.Bool
	backend := func(name string, down *atomic.Bool) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, name)
		}))
		t.Cleanup(server.Close)
		return strings.TrimPrefix(server.URL, "http://")
	}
	routeID := "r-886backup000000000000000000"
	cfg := &config.Config{
		Global: config.GlobalConfig{ShutdownTimeout: config.Duration(5 * time.Second)},
		Upstreams: []config.UpstreamConfig{{
			Name: "api",
			Servers: []config.UpstreamServer{
				{Address: backend("primary", &primaryDown), Weight: 1},
				{Address: backend("second-primary", &secondPrimaryDown), Weight: 1},
				{Address: backend("standby", &standbyDown), Weight: 1, Backup: true},
			},
			HealthCheck: &config.HealthCheckConfig{Enabled: true, Type: "http", Path: "/healthz",
				Interval: config.Duration(10 * time.Millisecond), Timeout: config.Duration(time.Second),
				HealthyThreshold: 1, UnhealthyThreshold: 1},
		}},
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:18886",
			Locations: []config.LocationConfig{{
				RouteID:   &routeID,
				Match:     config.MatchConfig{Type: "prefix", Path: "/"},
				ProxyPass: "http://api",
			}},
		}},
	}
	handlers, _, commit, abort, err := factory.Prepare(context.Background(), cfg)
	if err != nil {
		abort()
		t.Fatalf("Prepare: %v", err)
	}
	snaps, retire := commit()
	t.Cleanup(retire)
	poolReg.Activate()

	await := func(group string, status int, body string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
			rec := httptest.NewRecorder()
			handlers["127.0.0.1:18886"].ServeHTTP(rec, req.WithContext(upstream.WithSnapshot(req.Context(), snaps)))
			live := poolReg.Snapshot()[0].ServingGroup
			if live == group && rec.Code == status && (body == "" || rec.Body.String() == body) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("group = %q status = %d body = %q, want %q %d %q", live, rec.Code, rec.Body, group, status, body)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	await(upstream.ServingPrimary, http.StatusOK, "primary")
	await(upstream.ServingPrimary, http.StatusOK, "second-primary")
	primaryDown.Store(true)
	await(upstream.ServingPrimary, http.StatusOK, "second-primary")
	secondPrimaryDown.Store(true)
	await(upstream.ServingStandby, http.StatusOK, "standby")
	standbyDown.Store(true)
	await(upstream.ServingNone, http.StatusServiceUnavailable, "")
	primaryDown.Store(false)
	await(upstream.ServingPrimary, http.StatusOK, "primary")
}
