// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func upstreamCfg(name, strategy string, servers ...string) config.UpstreamConfig {
	srv := make([]config.UpstreamServer, len(servers))
	for i, s := range servers {
		srv[i] = config.UpstreamServer{Address: s, Weight: 1}
	}
	return config.UpstreamConfig{
		Name:        name,
		Strategy:    strategy,
		Servers:     srv,
		MaxFails:    3,
		FailTimeout: config.Duration(10 * time.Second),
	}
}

func TestRegistryReusesUnchangedPool(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, err := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if r.StagedPoolsUnchanged() {
		t.Fatal("new pool was reported as unchanged")
	}
	r.Commit()

	r.Begin()
	p2, err := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80", "10.0.0.2:80"), "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if !r.StagedPoolsUnchanged() {
		t.Fatal("reused pool was reported as changed")
	}
	r.Commit()

	if p1 != p2 {
		t.Fatal("an unchanged upstream should reuse the same pool across reloads")
	}
	if closed(p1.Done()) {
		t.Fatal("a reused pool must not be closed")
	}
	if got := len(p1.Backends()); got != 2 {
		t.Fatalf("reused pool backends = %d, want 2 (UpdateBackends applied)", got)
	}
	r.Begin()
	if _, err := r.For(context.Background(), upstreamCfg("api", "least_conn", "10.0.0.1:80"), "http"); err != nil {
		t.Fatal(err)
	}
	if r.StagedPoolsUnchanged() {
		t.Fatal("replacement pool was reported as unchanged")
	}
	r.Abort()
}

func TestRegistryNoopReloadRetainsDiscoveryFreshness(t *testing.T) {
	discovery := discoveryCfg("dns", "svc.local:80")
	discovery.Discovery.Refresh = config.Duration(time.Hour)
	r := NewRegistry(RegistryOptions{
		NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) {
			return immediateDiscoverer{targets: []Target{{Address: "10.0.0.1:80"}}}, nil
		},
	})
	defer r.CloseAll()

	r.Begin()
	p1, err := r.For(context.Background(), discovery, "http")
	if err != nil {
		t.Fatalf("initial For: %v", err)
	}
	r.Commit()
	r.Activate()
	eventually(t, func() bool { return !p1.DiscoveryLastSuccess().IsZero() })
	firstSuccess := p1.DiscoveryLastSuccess()

	r.Begin()
	p2, err := r.For(context.Background(), discovery, "http")
	if err != nil {
		t.Fatalf("no-op For: %v", err)
	}
	r.Commit()
	r.Activate()

	if p1 != p2 {
		t.Fatal("no-op reload replaced the discovery pool")
	}
	if got := p2.DiscoveryLastSuccess(); !got.Equal(firstSuccess) {
		t.Fatalf("no-op reload freshness = %v, want retained %v", got, firstSuccess)
	}
	freshness := r.DiscoveryFreshness()
	if len(freshness) != 1 || freshness[0].Name != "disco" || !freshness[0].LastSuccess.Equal(firstSuccess) {
		t.Fatalf("registry freshness = %+v, want one current dynamic pool at %v", freshness, firstSuccess)
	}
}

func TestRegistryDiscoveryFreshnessOmitsStaticAndReplacedPools(t *testing.T) {
	discovery := discoveryCfg("dns", "svc.local:80")
	r := NewRegistry(RegistryOptions{
		NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) {
			return immediateDiscoverer{targets: []Target{{Address: "10.0.0.1:80"}}}, nil
		},
	})
	defer r.CloseAll()

	r.Begin()
	dynamic, err := r.For(context.Background(), discovery, "http")
	if err != nil {
		t.Fatalf("dynamic For: %v", err)
	}
	if _, err := r.For(context.Background(), upstreamCfg("static-api", "round_robin", "10.0.0.2:80"), "http"); err != nil {
		t.Fatalf("static For: %v", err)
	}
	r.Commit()
	r.Activate()
	eventually(t, func() bool { return !dynamic.DiscoveryLastSuccess().IsZero() })
	if got := r.DiscoveryFreshness(); len(got) != 1 || got[0].Name != "disco" {
		t.Fatalf("freshness with static and dynamic pools = %+v, want only dynamic pool", got)
	}

	r.Begin()
	replacement, err := r.For(context.Background(), upstreamCfg("disco", "round_robin", "10.0.0.1:80"), "http")
	if err != nil {
		t.Fatalf("static replacement For: %v", err)
	}
	r.Commit()
	r.Activate()

	if replacement == dynamic || !closed(dynamic.Done()) {
		t.Fatal("changing dynamic discovery to static should retire the old pool")
	}
	if got := r.DiscoveryFreshness(); len(got) != 0 {
		t.Fatalf("freshness after dynamic pool replacement = %+v, want no series", got)
	}
}

func TestRegistryDiscoveryFreshnessAcrossServingSchemes(t *testing.T) {
	discovery := discoveryCfg("kubernetes", "")
	targets := []Target{{Address: "10.0.0.1:80"}}
	fake := &fakeDiscoverer{}
	fake.set(targets, nil)
	d := authoritativeEmptyDiscoverer{fake}
	members, healthy := -1, -1
	r := NewRegistry(RegistryOptions{
		NewDiscoverer:     func(config.DiscoveryConfig, DialFunc) (Discoverer, error) { return d, nil },
		OnBackends:        func(_ string, n int) { members = n },
		OnBackendsHealthy: func(_ string, n int) { healthy = n },
	})
	defer r.CloseAll()

	r.Begin()
	httpPool, err := r.For(t.Context(), discovery, "http")
	if err != nil {
		t.Fatal(err)
	}
	httpsPool, err := r.For(t.Context(), discovery, "https")
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()

	httpCtx, httpEpoch := httpPool.beginDiscoveryGeneration("kubernetes", 1)
	httpsCtx, httpsEpoch := httpsPool.beginDiscoveryGeneration("kubernetes", 1)
	first := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	now := first
	errs := 0
	hooks := DiscoveryHooks{
		Now: func() time.Time { return now }, OnError: func(string) { errs++ },
		OnBackends: r.opts.OnBackends, OnBackendsHealthy: r.opts.OnBackendsHealthy,
	}
	check := func(at time.Time, empty bool) {
		t.Helper()
		got := r.DiscoveryFreshness()
		if len(got) != 1 || got[0].Name != discovery.Name || !got[0].LastSuccess.Equal(at) || got[0].InstalledEmpty != empty {
			t.Fatalf("freshness = %+v, want one pool at %v, installed empty %t", got, at, empty)
		}
	}

	fake.set(nil, nil)
	httpPool.refreshOnce(httpCtx, httpEpoch, d, hooks, nil)
	check(time.Time{}, false)
	if members != 1 || healthy != 1 {
		t.Fatalf("gauges = %d/%d while https still has a member", members, healthy)
	}
	now = first.Add(time.Minute)
	httpsPool.refreshOnce(httpsCtx, httpsEpoch, d, hooks, nil)
	check(first, true)
	if members != 0 || healthy != 0 {
		t.Fatalf("gauges = %d/%d after both schemes withdrew", members, healthy)
	}
	if len(httpPool.Backends()) != 0 || len(httpsPool.Backends()) != 0 || errs != 0 {
		t.Fatal("accepted empty results should withdraw both origins without counting a discovery failure")
	}

	fake.set(nil, errKubernetesDiscoveryPermission)
	httpPool.refreshOnce(httpCtx, httpEpoch, d, hooks, nil)
	check(first, true)
	h, _ := httpPool.Snapshot().ReadDiscoveryHealth(4)
	if h.Discovery.Outcome != DiscoveryPermissionDenied || !h.Discovery.EmptyInstalledAt.Equal(first) || errs != 1 {
		t.Fatalf("permission denial lost withdrawal evidence: health = %+v, errors = %d", h, errs)
	}

	fake.set(targets, nil)
	now = first.Add(2 * time.Minute)
	httpPool.refreshOnce(httpCtx, httpEpoch, d, hooks, nil)
	check(first.Add(time.Minute), false)
	h, _ = httpPool.Snapshot().ReadDiscoveryHealth(4)
	if h.Total != 1 || !h.Discovery.RecoveredAt.Equal(now) || !h.Discovery.EmptyInstalledAt.IsZero() {
		t.Fatalf("accepted targets did not restore membership: %+v", h)
	}
}

func TestRegistryReplacesPoolOnStrategyChange(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()

	r.Begin()
	p2, _ := r.For(context.Background(), upstreamCfg("api", "least_conn", "10.0.0.1:80"), "http")
	r.Commit()

	if p1 == p2 {
		t.Fatal("a strategy change should build a new pool")
	}
	if !closed(p1.Done()) {
		t.Fatal("the replaced pool should be closed")
	}
	if closed(p2.Done()) {
		t.Fatal("the new pool should be live")
	}
}

func TestRegistryClosesRemovedPool(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()

	// A reload that no longer references "api".
	r.Begin()
	r.Commit()

	if !closed(p1.Done()) {
		t.Fatal("a removed upstream's pool should be closed")
	}
}

func TestRegistryAbortKeepsLiveClosesStaged(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()

	// A failed reload that reshapes the pool (new staged pool) then aborts.
	r.Begin()
	p2, _ := r.For(context.Background(), upstreamCfg("api", "least_conn", "10.0.0.1:80"), "http")
	r.Abort()

	if closed(p1.Done()) {
		t.Fatal("the live pool must survive an aborted reload")
	}
	if !closed(p2.Done()) {
		t.Fatal("a staged pool from an aborted reload must be closed")
	}

	// The next successful build still reuses the live pool.
	r.Begin()
	p3, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()
	if p3 != p1 {
		t.Fatal("after abort the live pool should still be reusable")
	}
}

func TestRegistryAbortDoesNotMutateLiveBackends(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()
	if got := len(p1.Backends()); got != 1 {
		t.Fatalf("initial backends = %d, want 1", got)
	}

	// A failed reload that keeps the same shape but adds a backend, then aborts.
	r.Begin()
	if _, err := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80", "10.0.0.2:80"), "http"); err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Abort()

	// The deferred UpdateBackends must NOT have been applied: the live pool keeps
	// its previous backend set so the reload stays atomic.
	if got := len(p1.Backends()); got != 1 {
		t.Fatalf("aborted reload mutated live pool backends = %d, want 1", got)
	}
}

func TestRegistryDedupsWithinBuild(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	r.Begin()
	a, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	b, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()
	if a != b {
		t.Fatal("two references to one upstream in a build should share a pool")
	}
}

func TestRegistryCloseAll(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("a", "round_robin", "10.0.0.1:80"), "http")
	p2, _ := r.For(context.Background(), upstreamCfg("b", "round_robin", "10.0.0.2:80"), "http")
	r.Commit()

	r.CloseAll()
	if !closed(p1.Done()) || !closed(p2.Done()) {
		t.Fatal("CloseAll should close every live pool")
	}
}

// TestRegistryPreflightSeedsDiscoveryPool (R10-03) verifies that a freshly
// built discovery pool performs a synchronous one-shot resolve during
// Registry.For, so it has backends before Activate starts the periodic
// refresher.
func TestRegistryPreflightSeedsDiscoveryPool(t *testing.T) {
	d := &fakeDiscoverer{}
	d.set([]Target{{Address: "10.0.0.1:80"}, {Address: "10.0.0.2:80"}}, nil)

	var backendEvents atomic.Int64
	r := NewRegistry(RegistryOptions{
		OnBackends:    func(string, int) { backendEvents.Add(1) },
		NewDiscoverer: func(config.DiscoveryConfig, DialFunc) (Discoverer, error) { return d, nil },
	})

	up := discoveryCfg("dns", "svc.local:80")
	r.Begin()
	p, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	if got := backendEvents.Load(); got != 0 {
		t.Fatalf("staged discovery changed serving backend telemetry: %d writes", got)
	}
	r.Commit()
	defer r.CloseAll()

	if got := len(p.Backends()); got != 2 {
		t.Fatalf("preflight discovery seed backends = %d, want 2", got)
	}
	if got := backendEvents.Load(); got != 1 {
		t.Fatalf("OnBackends called %d times, want 1 at publication", got)
	}

	// Activate starts the periodic refresher. The pool already has backends,
	// so the first request does not see an empty pool.
	r.Activate()
	if got := len(p.Backends()); got != 2 {
		t.Fatalf("backends after Activate = %d, want 2", got)
	}
}

func TestRegistryStartsHealthChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	var probes atomic.Int64
	r := NewRegistry(RegistryOptions{
		OnProbe: func(string, string, bool, time.Duration) { probes.Add(1) },
	})

	up := upstreamCfg("api", "round_robin", addr)
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/",
		Interval: config.Duration(5 * time.Millisecond), Timeout: config.Duration(2 * time.Millisecond),
		HealthyThreshold: 1, UnhealthyThreshold: 1, ExpectStatus: []int{200},
	}

	r.Begin()
	if _, err := r.For(context.Background(), up, "http"); err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Commit()
	r.Activate()
	defer r.CloseAll()

	deadline := time.Now().Add(2 * time.Second)
	for probes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("registry did not start the health checker for an enabled upstream")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRegistryProbeEvidenceTracksPolicyReplacement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/ready" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, req)
	}))
	defer srv.Close()
	r := NewRegistry(RegistryOptions{})
	defer r.CloseAll()
	up := upstreamCfg("api", "round_robin", strings.TrimPrefix(srv.URL, "http://"))
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/old", Interval: config.Duration(50 * time.Millisecond),
		Timeout: config.Duration(40 * time.Millisecond), HealthyThreshold: 2, UnhealthyThreshold: 3,
	}
	build := func() *Pool {
		t.Helper()
		r.Begin()
		p, err := r.For(context.Background(), up, "http")
		if err != nil {
			t.Fatal(err)
		}
		r.Commit()
		r.Activate()
		return p
	}
	wait := func(p *Pool, wantStatus int, wantPasses, wantFailures uint64) MemberHealth {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			view, current := p.Snapshot().ReadHealth(1)
			if current() && len(view.Members) == 1 {
				member := view.Members[0]
				if member.ProbeHTTPStatus == wantStatus && member.ProbeDirectPasses >= wantPasses &&
					member.ProbeDirectFailures >= wantFailures && member.MatchesHTTPProbe(*up.HealthCheck) {
					return member
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("scheduled probes did not reach the expected policy and threshold")
		return MemberHealth{}
	}
	old := build()
	oldPolicy := *up.HealthCheck
	failed := wait(old, http.StatusNotFound, 0, 3)
	if failed.Active != "unhealthy" || failed.ProbeDirectFailSince.IsZero() {
		t.Fatalf("failed probe threshold was not reflected in health: %+v", failed)
	}
	_, oldCurrent := old.Snapshot().ReadHealth(1)
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/ready", Interval: oldPolicy.Interval,
		Timeout: oldPolicy.Timeout, HealthyThreshold: 2, UnhealthyThreshold: 3,
	}
	current := build()
	if current == old || oldCurrent() || failed.MatchesHTTPProbe(*up.HealthCheck) {
		t.Fatal("a replaced policy must not reuse or authorize the old observation")
	}
	passed := wait(current, http.StatusOK, 2, 0)
	if passed.Active != "healthy" || !passed.Eligible || passed.ProbeDirectPassSince.IsZero() ||
		passed.MatchesHTTPProbe(oldPolicy) {
		t.Fatalf("new policy did not independently reach its success threshold: %+v", passed)
	}
}

// TestRegistryWiresPassiveHealthHookWithoutActiveChecks pins that a pool built
// with no [upstreams.health_check] still gets OnHealth, so a passive
// (dial-triggered) cooldown transition reaches the same gauge/Console
// health-history entry as an active checker's verdict (issue #275). It reuses
// the registry's existing hook rather than requiring health checks to be
// enabled.
func TestRegistryWiresPassiveHealthHookWithoutActiveChecks(t *testing.T) {
	var events []string
	r := NewRegistry(RegistryOptions{
		OnHealth: func(pool, backend string, healthy bool) {
			events = append(events, fmt.Sprintf("%s/%s=%v", pool, backend, healthy))
		},
	})

	up := upstreamCfg("api", "round_robin", "10.0.0.1:80")
	up.MaxFails = 1

	r.Begin()
	pool, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Commit()
	defer r.CloseAll()

	b := pool.Backends()[0]
	if !pool.MarkFailure(admitOn(t, b)) {
		t.Fatal("failure did not trip with maxFails=1")
	}
	if len(events) != 1 || events[0] != "api/10.0.0.1:80=false" {
		t.Fatalf("events = %v, want one api/10.0.0.1:80=false event", events)
	}
}

func TestRegistrySnapshot(t *testing.T) {
	r := NewRegistry(RegistryOptions{})
	r.Begin()
	_, _ = r.For(context.Background(), upstreamCfg("z", "round_robin", "10.0.0.1:80"), "http")
	_, _ = r.For(context.Background(), upstreamCfg("a", "round_robin", "10.0.0.2:80"), "http")
	r.Commit()

	snap := r.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("len = %d", len(snap))
	}
	if snap[0].Name != "a" || snap[0].Scheme != "http" || snap[1].Name != "z" || snap[1].Scheme != "http" {
		t.Errorf("order = %v/%v, %v/%v", snap[0].Name, snap[0].Scheme, snap[1].Name, snap[1].Scheme)
	}
}

func TestRegistryActivationDeferred(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	var probes atomic.Int64
	r := NewRegistry(RegistryOptions{
		OnProbe: func(string, string, bool, time.Duration) { probes.Add(1) },
	})

	up := upstreamCfg("api", "round_robin", addr)
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/",
		Interval: config.Duration(5 * time.Millisecond), Timeout: config.Duration(2 * time.Millisecond),
		HealthyThreshold: 1, UnhealthyThreshold: 1, ExpectStatus: []int{200},
	}

	r.Begin()
	if _, err := r.For(context.Background(), up, "http"); err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Commit()

	// No probes should have run before Activate.
	time.Sleep(20 * time.Millisecond)
	if probes.Load() != 0 {
		t.Fatalf("probes before Activate = %d, want 0", probes.Load())
	}

	r.Activate()
	defer r.CloseAll()

	deadline := time.Now().Add(2 * time.Second)
	for probes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("health checker did not start after Activate")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRegistryAbortBeforeActivateClosesFreshPool(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	up := upstreamCfg("api", "round_robin", "10.0.0.1:80")
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/",
		Interval: config.Duration(5 * time.Millisecond), Timeout: config.Duration(2 * time.Millisecond),
		HealthyThreshold: 1, UnhealthyThreshold: 1, ExpectStatus: []int{200},
	}

	r.Begin()
	p, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Abort()

	if !closed(p.Done()) {
		t.Fatal("fresh pool from aborted build must be closed before Activate")
	}
}

func TestRegistryCandidateSnapshotUsesPendingServers(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	r.Begin()
	p1, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), "http")
	r.Commit()
	r.Activate()
	defer r.CloseAll()

	// Reuse the pool but change the candidate backend list.
	r.Begin()
	p2, _ := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.2:80"), "http")
	if p1 != p2 {
		t.Fatal("pool should be reused")
	}

	cs := r.CandidateSnapshot("api", "http")
	if cs == nil {
		t.Fatal("CandidateSnapshot returned nil")
	}
	backends := cs.Backends()
	if len(backends) != 1 || backends[0].Address != "10.0.0.2:80" {
		t.Fatalf("candidate snapshot backends = %v, want [10.0.0.2:80]", backends)
	}

	// Before Commit the live pool still has the old backend.
	if got := len(p1.Backends()); got != 1 || p1.Backends()[0].Address != "10.0.0.1:80" {
		t.Fatalf("live pool before Commit = %v, want [10.0.0.1:80]", p1.Backends())
	}
	r.Commit()
}

func TestRegistryActivateSkipsReusedPools(t *testing.T) {
	var starts atomic.Int64
	r := NewRegistry(RegistryOptions{})
	r.startHealthChecks = func(*Pool, config.HealthCheckConfig, HealthHook, ProbeHook) {
		starts.Add(1)
	}

	up := upstreamCfg("api", "round_robin", "127.0.0.1:80")
	up.HealthCheck = &config.HealthCheckConfig{
		Enabled: true, Type: "http", Path: "/",
		Interval: config.Duration(5 * time.Millisecond), Timeout: config.Duration(2 * time.Millisecond),
		HealthyThreshold: 1, UnhealthyThreshold: 1, ExpectStatus: []int{200},
	}

	r.Begin()
	p1, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For first build: %v", err)
	}
	r.Commit()
	r.Activate()
	defer r.CloseAll()

	if got := starts.Load(); got != 1 {
		t.Fatalf("health-check starts after first Activate = %d, want 1", got)
	}

	// Reuse the pool on a subsequent build; Activate must not start a second
	// health checker for the already-running pool.
	r.Begin()
	p2, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For reused build: %v", err)
	}
	if p2 != p1 {
		t.Fatal("unchanged upstream did not reuse its live pool")
	}
	r.Commit()
	r.Activate()

	if got := starts.Load(); got != 1 {
		t.Fatalf("health-check starts after reused Activate = %d, want 1", got)
	}
}

// TestReloadRetunesTheBreakerWithoutForgettingIt pins that max_fails and
// fail_timeout are applied in place.
//
// They used to be part of the pool's identity, so changing either rebuilt the
// pool — and a rebuild forgets which backends are currently out of rotation,
// putting all of them back under full load at the moment the operator was
// reaching for the knob precisely because they were failing.
func TestReloadRetunesTheBreakerWithoutForgettingIt(t *testing.T) {
	r := NewRegistry(RegistryOptions{})

	up := upstreamCfg("api", "round_robin", "10.0.0.1:80")
	up.MaxFails = 3

	r.Begin()
	pool, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	r.Commit()
	defer r.CloseAll()

	b := pool.Backends()[0]
	pool.MarkFailure(admitOn(t, b))
	pool.MarkFailure(admitOn(t, b))
	if got := b.FailCount(); got != 2 {
		t.Fatalf("fail count = %d, want 2 before the reload", got)
	}

	up.MaxFails = 5
	r.Begin()
	reloaded, err := r.For(context.Background(), up, "http")
	if err != nil {
		t.Fatalf("For after reload: %v", err)
	}
	r.Commit()

	if reloaded != pool {
		t.Fatal("retuning max_fails rebuilt the pool instead of updating it in place")
	}
	if got := reloaded.Backends()[0].FailCount(); got != 2 {
		t.Fatalf("fail count = %d after reload, want the accumulated 2 preserved", got)
	}
	// The new threshold has to be the one in force, not the old one.
	nb := reloaded.Backends()[0]
	for i := 3; i < 5; i++ {
		if reloaded.MarkFailure(admitOn(t, nb)) {
			t.Fatalf("failure %d tripped under the old threshold of 3", i)
		}
	}
	if !reloaded.MarkFailure(admitOn(t, nb)) {
		t.Fatal("failure 5 did not trip under the new threshold of 5")
	}
}

// TestPoolRetirementIsReportedByName pins that a pool identity leaving the live
// set is reported, so its metric series can be deleted.
func TestPoolRetirementIsReportedByName(t *testing.T) {
	var retired []string
	r := NewRegistry(RegistryOptions{
		OnPoolRetired: func(name string) { retired = append(retired, name) },
	})
	defer r.CloseAll()

	r.Begin()
	if _, err := r.For(context.Background(), upstreamCfg("keep", "round_robin", "10.0.0.1:80"), "http"); err != nil {
		t.Fatalf("For keep: %v", err)
	}
	if _, err := r.For(context.Background(), upstreamCfg("drop", "round_robin", "10.0.0.2:80"), "http"); err != nil {
		t.Fatalf("For drop: %v", err)
	}
	r.Commit()
	if len(retired) != 0 {
		t.Fatalf("retired = %v on the first commit, want none", retired)
	}

	r.Begin()
	if _, err := r.For(context.Background(), upstreamCfg("keep", "round_robin", "10.0.0.1:80"), "http"); err != nil {
		t.Fatalf("For keep again: %v", err)
	}
	r.Commit()

	if len(retired) != 1 || retired[0] != "drop" {
		t.Fatalf("retired = %v, want exactly [drop]", retired)
	}
}

// TestPoolRetirementWaitsForEverySchemeOfAName pins the subtlety that makes this
// worth a test at all: pools are keyed by (name, scheme) but the metric label is
// the name alone. Retiring on the key would delete series the surviving sibling
// is still writing, turning a series leak into missing data during a reload.
func TestPoolRetirementWaitsForEverySchemeOfAName(t *testing.T) {
	var retired []string
	r := NewRegistry(RegistryOptions{
		OnPoolRetired: func(name string) { retired = append(retired, name) },
	})
	defer r.CloseAll()

	both := func(schemes ...string) {
		r.Begin()
		for _, scheme := range schemes {
			if _, err := r.For(context.Background(), upstreamCfg("api", "round_robin", "10.0.0.1:80"), scheme); err != nil {
				t.Fatalf("For %s: %v", scheme, err)
			}
		}
		r.Commit()
	}

	both("http", "https")
	both("http") // the https pool goes; the name is still served
	if len(retired) != 0 {
		t.Fatalf("retired = %v while one scheme still serves the name, want none", retired)
	}

	r.Begin()
	r.Commit() // now the name is gone entirely
	if len(retired) != 1 || retired[0] != "api" {
		t.Fatalf("retired = %v, want exactly [api]", retired)
	}
}
