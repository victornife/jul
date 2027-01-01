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

func TestMemberMaintenanceDrainResumeRealTraffic(t *testing.T) {
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	poolReg := upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer poolReg.CloseAll()
	factory.PoolReg = poolReg
	factory.GenRes = NewGenerationResources(poolReg)

	entered := make(chan string, 1)
	release := make(chan struct{})
	backend := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/stream" {
				_, _ = io.WriteString(w, name)
				return
			}
			_, _ = io.WriteString(w, "open;")
			w.(http.Flusher).Flush()
			entered <- name
			<-release
			_, _ = io.WriteString(w, "done")
		}))
	}
	a, b := backend("a"), backend("b")
	defer a.Close()
	defer b.Close()
	address := map[string]string{"a": strings.TrimPrefix(a.URL, "http://"), "b": strings.TrimPrefix(b.URL, "http://")}

	routeID := "r-877maintenance00000000000000"
	build := func(accessLog bool, drained ...string) *config.Config {
		servers := []config.UpstreamServer{{Address: address["a"], Weight: 1}, {Address: address["b"], Weight: 1}}
		for _, name := range drained {
			for i := range servers {
				servers[i].Maintenance = servers[i].Maintenance || servers[i].Address == address[name]
			}
		}
		cfg := &config.Config{
			Global:    config.GlobalConfig{ShutdownTimeout: config.Duration(5 * time.Second)},
			Upstreams: []config.UpstreamConfig{{Name: "api", Strategy: "round_robin", Servers: servers}},
			Servers: []config.ServerConfig{{
				Listen: "127.0.0.1:18877",
				Locations: []config.LocationConfig{{
					RouteID:   &routeID,
					Match:     config.MatchConfig{Type: "prefix", Path: "/api/"},
					ProxyPass: "http://api",
				}},
			}},
		}
		// An unrelated change, so the pool is carried across a real rebuild.
		if accessLog {
			cfg.Servers[0].ServerNames = []string{"example.com"}
		}
		return cfg
	}

	type generation struct {
		h     http.Handler
		snaps upstream.SnapshotMap
	}
	var current atomic.Pointer[generation]
	publish := func(cfg *config.Config) {
		t.Helper()
		handlers, _, commit, abort, err := factory.Prepare(context.Background(), cfg)
		if err != nil {
			abort()
			t.Fatalf("Prepare: %v", err)
		}
		snaps, retire := commit()
		t.Cleanup(retire)
		poolReg.Activate()
		current.Store(&generation{h: handlers["127.0.0.1:18877"], snaps: snaps})
	}
	serveOn := func(g *generation, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://example.com"+path, nil)
		req = req.WithContext(upstream.WithSnapshot(req.Context(), g.snaps))
		rec := httptest.NewRecorder()
		g.h.ServeHTTP(rec, req)
		return rec
	}
	member := func(name string) upstream.BackendStatus {
		t.Helper()
		for _, pool := range poolReg.Snapshot() {
			for _, m := range pool.Backends {
				if m.Address == address[name] {
					return m
				}
			}
		}
		t.Fatalf("member %s is not in the live pool", name)
		return upstream.BackendStatus{}
	}
	hits := func(g *generation) map[string]int {
		t.Helper()
		got := map[string]int{}
		for range 8 {
			rec := serveOn(g, "/api/items")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			got[rec.Body.String()]++
		}
		return got
	}

	publish(build(false))
	before := current.Load()
	stream := make(chan string, 1)
	go func() { stream <- serveOn(before, "/api/stream").Body.String() }()
	var drained string
	select {
	case drained = <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not start")
	}
	peer := map[string]string{"a": "b", "b": "a"}[drained]

	publish(build(false, drained))
	for label, g := range map[string]*generation{"serving": current.Load(), "retired": before} {
		if got := hits(g); got[peer] != 8 {
			t.Fatalf("%s generation after drain = %v, want only %s", label, got, peer)
		}
	}
	if m := member(drained); m.State != upstream.StateMaintenance || m.Inflight != 1 {
		t.Fatalf("draining member = %+v, want maintenance with the held stream", m)
	}

	close(release)
	select {
	case body := <-stream:
		if body != "open;done" {
			t.Fatalf("stream body = %q, want it to finish on the draining member", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not finish")
	}
	if m := member(drained); m.State != upstream.StateMaintenance || m.Inflight != 0 {
		t.Fatalf("drained member = %+v, want maintenance with nothing in flight", m)
	}

	publish(build(true, drained))
	if got := hits(current.Load()); got[peer] != 8 {
		t.Fatalf("after unrelated reload = %v, want only %s", got, peer)
	}

	publish(build(false, "a", "b"))
	if rec := serveOn(current.Load(), "/api/items"); rec.Code < http.StatusInternalServerError ||
		rec.Body.String() == "a" || rec.Body.String() == "b" {
		t.Fatalf("all members drained: status = %d body = %q, want a gateway error", rec.Code, rec.Body)
	}

	publish(build(false, peer))
	if got := hits(current.Load()); got[drained] != 8 {
		t.Fatalf("after resume = %v, want only %s", got, drained)
	}
	publish(build(false))
	if got := hits(current.Load()); got["a"] != 4 || got["b"] != 4 {
		t.Fatalf("after rollback = %v, want both members", got)
	}
	// Load persisted intent into a fresh factory/registry as on restart.
	encoded, err := config.Marshal(build(false, drained))
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := config.Parse(encoded)
	if err != nil {
		t.Fatal(err)
	}
	factory, cleanup = minimalFactory(t)
	defer cleanup()
	poolReg = upstream.NewRegistry(upstream.RegistryOptions{Logger: factory.Log, DialContext: (&net.Dialer{}).DialContext})
	defer poolReg.CloseAll()
	factory.PoolReg = poolReg
	factory.GenRes = NewGenerationResources(poolReg)
	publish(persisted)
	if got := hits(current.Load()); got[peer] != 8 {
		t.Fatalf("after fresh registry from persisted drain = %v, want only %s", got, peer)
	}
	publish(build(false))
	if got := hits(current.Load()); got["a"] != 4 || got["b"] != 4 {
		t.Fatalf("after repeated resume = %v, want both members", got)
	}

}
