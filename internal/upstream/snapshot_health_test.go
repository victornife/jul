// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"maps"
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

	cfg := config.HealthCheckConfig{
		Enabled: true, Path: "/health", HealthyThreshold: 1, UnhealthyThreshold: 1,
		Headers: map[string]string{"Authorization": "fixture-token"}, ExpectStatus: []int{http.StatusOK, http.StatusNoContent},
	}
	params := healthParamsFrom(cfg)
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
		if member.Active != step.active || member.ProbePassed != step.pass || member.ProbeHTTPStatus != step.status ||
			member.Eligible != step.pass || member.ProbeAt.IsZero() || member.Circuit != StateAvailable {
			t.Fatalf("after probe status %d: %+v", step.status, member)
		}
		if !member.MatchesHTTPProbe(cfg) {
			t.Fatal("response was not bound to the checker's HTTP policy")
		}
	}
	for _, change := range []struct {
		name string
		edit func(*config.HealthCheckConfig)
	}{
		{"path", func(c *config.HealthCheckConfig) { c.Path = "/other" }},
		{"host", func(c *config.HealthCheckConfig) { c.Host = "other" }},
		{"headers", func(c *config.HealthCheckConfig) { c.Headers["Authorization"] = "different" }},
		{"body", func(c *config.HealthCheckConfig) { c.ExpectBody = "different" }},
		{"status", func(c *config.HealthCheckConfig) { c.ExpectStatus = []int{http.StatusOK} }},
		{"interval", func(c *config.HealthCheckConfig) { c.Interval = config.Duration(10 * time.Second) }},
		{"timeout", func(c *config.HealthCheckConfig) { c.Timeout = config.Duration(time.Second) }},
		{"healthy threshold", func(c *config.HealthCheckConfig) { c.HealthyThreshold = 2 }},
		{"unhealthy threshold", func(c *config.HealthCheckConfig) { c.UnhealthyThreshold = 2 }},
		{"service", func(c *config.HealthCheckConfig) { c.Service = "different" }},
		{"type", func(c *config.HealthCheckConfig) { c.Type = "tcp" }},
		{"disabled", func(c *config.HealthCheckConfig) { c.Enabled = false }},
	} {
		changed := cfg
		changed.Headers = maps.Clone(cfg.Headers)
		change.edit(&changed)
		if view.Members[0].MatchesHTTPProbe(changed) {
			t.Fatalf("changed %s matched the observed response", change.name)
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

	checker.probeOne(pool.Backends()[1])
	view, _ = snap.ReadHealth(2)
	if view.Members[1].ProbePassed || view.Members[1].ProbeHTTPStatus != 0 || view.Members[1].MatchesHTTPProbe(cfg) {
		t.Fatalf("a connection failure must not invent an HTTP response: %+v", view.Members[1])
	}

	pool.UpdateBackends([]config.UpstreamServer{servers[1], servers[0]})
	view, _ = snap.ReadHealth(2)
	if fence() || !view.Superseded || len(view.Members) != 0 {
		t.Fatalf("superseded view must not misclassify reordered members: %+v", view)
	}
}

func TestSnapshotHTTPProbeRejectsRedirectedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := singlePool(t, strings.TrimPrefix(srv.URL, "http://"))
	b := p.Backends()[0]
	p.probeInterval.Store(int64(time.Second))
	defer p.Close()
	cfg := config.HealthCheckConfig{
		Enabled: true, Path: "/health", HealthyThreshold: 1, UnhealthyThreshold: 1,
	}
	checker := testChecker(p, healthParamsFrom(cfg))
	checker.client = srv.Client()
	checker.probeOne(b)

	view, fence := p.Snapshot().ReadHealth(1)
	if !fence() || len(view.Members) != 1 || view.Members[0].ProbeHTTPStatus != http.StatusNotFound {
		t.Fatalf("unexpected probe result: %+v", view)
	}
	if view.Members[0].MatchesHTTPProbe(cfg) {
		t.Fatal("redirect target response must not be attributed to the configured path")
	}
}

func TestSnapshotHTTPProbeThresholdStreaks(t *testing.T) {
	var status atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	p := singlePool(t, strings.TrimPrefix(srv.URL, "http://"))
	defer p.Close()
	p.probeInterval.Store(int64(time.Second))
	cfg := config.HealthCheckConfig{Enabled: true, Path: "/ready", HealthyThreshold: 2, UnhealthyThreshold: 3}
	checker := testChecker(p, healthParamsFrom(cfg))
	b := p.Backends()[0]
	for _, step := range []struct {
		status           int
		passes, failures uint64
		active           string
	}{
		{http.StatusNotFound, 0, 1, "healthy"},
		{http.StatusNotFound, 0, 2, "healthy"},
		{http.StatusNotFound, 0, 3, "unhealthy"},
		{http.StatusOK, 1, 0, "unhealthy"},
		{http.StatusOK, 2, 0, "healthy"},
	} {
		status.Store(int32(step.status))
		checker.probeOne(b)
		view, fence := p.Snapshot().ReadHealth(1)
		if !fence() || len(view.Members) != 1 {
			t.Fatalf("snapshot unavailable: %+v", view)
		}
		m := view.Members[0]
		if !m.MatchesHTTPProbe(cfg) || m.Active != step.active ||
			m.ProbeDirectPasses != step.passes || m.ProbeDirectFailures != step.failures ||
			(m.ProbeDirectPassSince.IsZero() != (step.passes == 0)) ||
			(m.ProbeDirectFailSince.IsZero() != (step.failures == 0)) {
			t.Fatalf("unexpected probe streak: %+v", m)
		}
	}
	srv.Close()
	checker.probeOne(b)
	view, _ := p.Snapshot().ReadHealth(1)
	m := view.Members[0]
	if m.ProbeHTTPStatus != 0 || m.ProbeDirectPasses != 0 || m.ProbeDirectFailures != 0 ||
		!m.ProbeDirectPassSince.IsZero() || !m.ProbeDirectFailSince.IsZero() {
		t.Fatalf("transport failure must end both attributable streaks: %+v", m)
	}
}
