// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
)

func TestPoolSnapshotHealthTransitions(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer origin.Close()
	servers := []config.UpstreamServer{{Address: strings.TrimPrefix(origin.URL, "http://")}, {Address: "localhost:1"}}
	pool, err := NewPool(config.UpstreamConfig{Name: "origin", Strategy: "round_robin", Servers: servers}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	snap := pool.Snapshot()
	view, fence := snap.ReadHealth(1)
	if view.Total != 2 || len(view.Members) != 1 || view.Members[0].Active != "disabled" || !fence() {
		t.Fatalf("disabled and bounded view: %+v", view)
	}
	pool.probeInterval.Store(int64(time.Second))
	view, _ = snap.ReadHealth(1)
	if view.Members[0].Active != "pending" || !view.Members[0].ProbeAt.IsZero() {
		t.Fatalf("pending member: %+v", view.Members[0])
	}

	params := healthParamsFrom(config.HealthCheckConfig{HealthyThreshold: 1, UnhealthyThreshold: 1})
	checker := healthChecker{pool: pool, client: origin.Client(), params: params, states: make(map[*Backend]*probeState)}
	for _, step := range []struct {
		status int
		active string
		pass   bool
	}{
		{http.StatusOK, "healthy", true},
		{http.StatusServiceUnavailable, "unhealthy", false},
		{http.StatusOK, "healthy", true},
	} {
		status.Store(int32(step.status))
		checker.probeOne(pool.Backends()[0])
		view, _ = snap.ReadHealth(1)
		member := view.Members[0]
		if member.Active != step.active || member.ProbePassed != step.pass ||
			member.Eligible != step.pass || member.ProbeAt.IsZero() || member.Circuit != StateAvailable {
			t.Fatalf("after probe status %d: %+v", step.status, member)
		}
	}

	c, clock := testCircuit(1, time.Second, 2)
	passive := pool.Backends()[1]
	passive.circuit = c
	if !c.failure(c.admit()) {
		t.Fatal("passive failure did not open circuit")
	}
	view, _ = snap.ReadHealth(2)
	if !view.Members[0].Eligible || view.Members[1].Active != "pending" ||
		view.Members[1].Eligible || view.Members[1].Circuit != StateCircuitOpen {
		t.Fatalf("active and passive state were not independent in mixed pool: %+v", view)
	}
	clock.advance(time.Second)
	view, _ = snap.ReadHealth(2)
	if !view.Members[1].Eligible || view.Members[1].Circuit != StateCircuitHalfOpen {
		t.Fatalf("expired passive cooldown should permit a probe: %+v", view.Members[1])
	}
	if !c.admit().ok() {
		t.Fatal("diagnosis must not consume a half-open slot")
	}
	second := c.admit()
	if !second.ok() {
		t.Fatal("second half-open probe slot was consumed")
	}
	view, _ = snap.ReadHealth(2)
	if view.Members[1].Eligible {
		t.Fatalf("occupied half-open slots must exclude the backend: %+v", view.Members[1])
	}
	c.releaseProbe(second)
	view, _ = snap.ReadHealth(2)
	if !view.Members[1].Eligible {
		t.Fatalf("the released probe slot must be eligible before the timeout: %+v", view.Members[1])
	}
	clock.advance(time.Second)
	view, _ = snap.ReadHealth(2)
	if view.Members[1].Eligible || c.admit().ok() {
		t.Fatalf("an expired half-open window cannot admit a probe: %+v", view.Members[1])
	}

	pool.UpdateBackends([]config.UpstreamServer{servers[1], servers[0]})
	view, _ = snap.ReadHealth(2)
	if fence() || !view.Superseded || len(view.Members) != 0 {
		t.Fatalf("superseded view must not misclassify reordered members: %+v", view)
	}
}
