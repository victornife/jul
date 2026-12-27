// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/inspection"
	"jul/internal/lifecycle"
	"jul/internal/redact"
	"jul/internal/upstream"
)

func TestPacingTuningOnlyUsesServingComparison(t *testing.T) {
	initial := cfgWithReturn("127.0.0.1:8080", http.StatusOK)
	initial.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"api_v1": {RateBytesPerSecond: 50, BurstBytes: 65536},
		},
	}
	initial.Servers[0].Locations = append(initial.Servers[0].Locations, initial.Servers[0].Locations[0])
	var err error
	initial, err = initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		change func(*config.Config)
		want   bool
	}{
		{"rate", func(c *config.Config) { c.DownloadPacing.RateBytesPerSecond++ }, true},
		{"burst", func(c *config.Config) { c.DownloadPacing.BurstBytes *= 2 }, true},
		{"both", func(c *config.Config) { c.DownloadPacing.RateBytesPerSecond++; c.DownloadPacing.BurstBytes *= 2 }, true},
		{"subpool-rate", func(c *config.Config) {
			pool := c.DownloadPacing.Subpools["api_v1"]
			pool.RateBytesPerSecond++
			c.DownloadPacing.Subpools["api_v1"] = pool
		}, true},
		{"subpool-add", func(c *config.Config) {
			c.DownloadPacing.Subpools["bulk"] = config.PacingSubpoolConfig{
				RateBytesPerSecond: 50, BurstBytes: 65536,
			}
		}, true},
		{"lending-toggle", func(c *config.Config) {
			c.DownloadPacing.LendUnusedCapacity = true
			pool := c.DownloadPacing.Subpools["api_v1"]
			pool.ReservedRateBytesPerSecond = 25
			c.DownloadPacing.Subpools["api_v1"] = pool
		}, true},
		{"unchanged", func(*config.Config) {}, false},
		{"disable", func(c *config.Config) { c.DownloadPacing.Enabled = false }, false},
		{"mixed-global", func(c *config.Config) { c.DownloadPacing.RateBytesPerSecond++; c.Global.LogLevel = "debug" }, false},
		{"mixed-subpool", func(c *config.Config) {
			c.DownloadPacing.RateBytesPerSecond++
			c.DownloadPacing.Subpools = map[string]config.PacingSubpoolConfig{
				"api_v1": {RateBytesPerSecond: 51, BurstBytes: 65536},
			}
		}, false},
		{"mixed-duplicate-route", func(c *config.Config) {
			c.DownloadPacing.RateBytesPerSecond++
			c.Servers[0].Locations[0].Return = http.StatusForbidden
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			tt.change(candidate)
			if got := PacingTuningOnly(initial, candidate); got != tt.want {
				normalized := *candidate
				normalized.DownloadPacing = initial.DownloadPacing
				changes, err := lifecycle.Classify(initial, &normalized, lifecycle.Live{})
				t.Fatalf("tuning-only = %v, want %v; servers equal %v, backends equal %v, changes %+v, error %v",
					got, tt.want, servingServersEqual(initial, &normalized), servingBackendsEqual(initial, &normalized), changes.Changes, err)
			}
		})
	}
	if PacingTuningOnly(nil, initial) || PacingTuningOnly(initial, nil) {
		t.Fatal("missing policy was classified as tuning")
	}
}

func TestDownloadSubpoolTuningDoesNotChangeRouteFenceScope(t *testing.T) {
	initial := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	initial.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"exports": {RateBytesPerSecond: 500, BurstBytes: 65536},
		},
	}
	initial.Servers[0].Locations[0].DownloadPacingSubpool = "exports"
	candidate, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	pool := candidate.DownloadPacing.Subpools["exports"]
	pool.RateBytesPerSecond++
	candidate.DownloadPacing.Subpools["exports"] = pool
	candidate.Servers[0].Locations = append([]config.LocationConfig{
		{Match: config.MatchConfig{Type: "exact", Path: "/unrelated"}, Return: http.StatusNoContent},
	}, candidate.Servers[0].Locations...)

	direction := pacingDirection{
		name: "download", policy: downloadPolicy, poolConfig: downloadPoolConfig,
		routeScope: downloadRouteScope,
	}
	predicates, err := direction.scopePredicates(initial, candidate)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "http://example.test/file", nil)
	affected, candidateEligible := predicates(newPacingRequestScope(initial.Servers[0].Listen, request))
	if affected || candidateEligible {
		t.Fatalf("pool tuning or reindexing an unchanged route fenced it: affected=%t candidateEligible=%t", affected, candidateEligible)
	}
}

func TestPacingPoolConfigCarriesIndependentReservationsAndLending(t *testing.T) {
	cfg := cfgWithReturn("127.0.0.1:8080", http.StatusOK)
	cfg.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536,
		LendUnusedCapacity: true,
		Subpools: map[string]config.PacingSubpoolConfig{
			"media": {RateBytesPerSecond: 800, BurstBytes: 65536, ReservedRateBytesPerSecond: 600},
		},
	}
	cfg.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 500, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"exports": {RateBytesPerSecond: 400, BurstBytes: 65536, ReservedRateBytesPerSecond: 300},
		},
	}
	downloadParent, downloadPools, downloadLending := downloadPoolConfig(cfg)
	if downloadParent.Rate != 1000 || !downloadLending || len(downloadPools) != 1 ||
		downloadPools[0].Name != "media" || downloadPools[0].ReservedRateBytesPerSecond != 600 {
		t.Fatalf("download pool config lost reservation or lending: parent=%+v pools=%+v lending=%t",
			downloadParent, downloadPools, downloadLending)
	}
	uploadParent, uploadPools, uploadLending := uploadPoolConfig(cfg)
	if uploadParent.Rate != 500 || uploadLending || len(uploadPools) != 1 ||
		uploadPools[0].Name != "exports" || uploadPools[0].ReservedRateBytesPerSecond != 300 {
		t.Fatalf("upload pool config inherited download lending or lost reservation: parent=%+v pools=%+v lending=%t",
			uploadParent, uploadPools, uploadLending)
	}
}

func TestDownloadPacingSelectionPrecedesHandlerGeneration(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	manager, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := downloadPolicy(initial)
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()

	entered, release, served := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	oldHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selection, ok := downloadbudget.SelectionFromContext(r.Context())
		if !ok || selection.Budget != manager.Current() || selection.Lease == nil || selection.Err != nil {
			t.Errorf("selection before dispatch = %+v, present %t", selection, ok)
		}
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	srv.baseCtx = context.Background()
	srv.DownloadBudget = manager
	srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{":0": oldHandler}, nil, 1))
	go func() {
		defer close(served)
		srv.dynamicHandler(":0").ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not enter the old handler")
	}

	prepared := make(chan *downloadbudget.Publication, 1)
	errs := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		pub, err := manager.PreparePublication(ctx, policy)
		if err != nil {
			errs <- err
			return
		}
		prepared <- pub
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, _, err := manager.Select()
		if errors.Is(err, downloadbudget.ErrTransition) {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("publication did not fence selection: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case pub := <-prepared:
		pub.Release()
		t.Fatal("publication passed a request holding the old generation")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	<-served
	select {
	case pub := <-prepared:
		pub.Release()
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("publication did not finish after the old request")
	}
}

func TestDownloadPacingServingChangeFencesUnchangedPolicy(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].Match.Path = "/changed"
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	manager, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	srv.DownloadBudget = manager
	pub, err := manager.PreparePublication(context.Background(), downloadPolicy(initial))
	if err != nil {
		t.Fatal(err)
	}
	pub.Commit()
	pub.Release()
	plan := srv.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.SelectTracked(); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("serving change did not fence selection: %v", err)
	}
	plan.Abort()
	if budget, lease, err := manager.SelectTracked(); err != nil || budget == nil || lease == nil {
		t.Fatalf("selection after abort: budget %p lease %p error %v", budget, lease, err)
	} else {
		lease.Done()
	}
}

func TestProductionFlatPacingFencesChangedInputsWithoutDraining(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	candidate, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(candidate.Effective, candidate.Raw, lifecycle.ComputeFingerprint(candidate.Effective), quietLogger(), nil, nil, nil)
	tracker, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	srv.DownloadBudget = tracker
	pools, err := downloadbudget.NewSubpoolManager(*downloadPolicy(candidate.Effective), 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	srv.DownloadSubpools = pools
	_, old, err := tracker.SelectScopedWith(nil, "old request")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Done()
	if err := old.Begin(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
	defer plan.Abort()
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingRuntimeInputChanged}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatalf("unchanged flat policy drained an existing request: %v", err)
	}
	if _, lease, err := tracker.SelectScopedWith(nil, "new request"); !errors.Is(err, downloadbudget.ErrTransition) {
		lease.Done()
		t.Fatalf("new selection was not fenced: %v", err)
	}
}

func TestProductionFlatPacingDrainsPreviouslyUnpacedSelection(t *testing.T) {
	for _, alreadyEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("already_enabled=%t", alreadyEnabled), func(t *testing.T) {
			testProductionFlatPacingDrains(t, alreadyEnabled)
		})
	}
}

func testProductionFlatPacingDrains(t *testing.T, alreadyEnabled bool) {
	t.Helper()
	initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	next := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	next.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	if alreadyEnabled {
		initial.DownloadPacing = next.DownloadPacing
		next.Servers[0].Locations[0].DownloadPacingPost = true
	}
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	tracker, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracker.Close)
	pools, err := downloadbudget.NewSubpoolManager(*downloadPolicy(candidate.Effective), 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	srv.DownloadBudget, srv.DownloadSubpools = tracker, pools
	scope := newPacingRequestScope(":0", httptest.NewRequest(http.MethodPost, "http://example.test/unpaced", nil))
	_, held, err := tracker.SelectScopedWith(nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Done()
	if err := held.Begin(); err != nil {
		t.Fatal(err)
	}
	if alreadyEnabled {
		getScope := newPacingRequestScope(":0", httptest.NewRequest(http.MethodGet, "http://example.test/paced", nil))
		_, paced, err := tracker.SelectScopedWith(nil, getScope)
		if err != nil {
			t.Fatal(err)
		}
		defer paced.Done()
		if err := paced.Begin(); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
	result := make(chan error, 1)
	go func() { result <- plan.PreparePacingPublication() }()
	for {
		_, lease, err := tracker.SelectScopedWith(nil, scope)
		if lease != nil {
			lease.Done()
		}
		if errors.Is(err, downloadbudget.ErrTransition) && !errors.Is(err, downloadbudget.ErrScopedTransition) {
			break
		}
		select {
		case err := <-result:
			plan.Abort()
			t.Fatalf("flat publication did not drain an old unpaced selection: %v", err)
		case <-ctx.Done():
			<-result
			plan.Abort()
			t.Fatal("flat publication did not globally fence an unrelated request")
		case <-time.After(time.Millisecond):
		}
	}
	held.Done()
	if err := <-result; err != nil {
		t.Fatalf("flat publication did not resume after the held selection finished: %v", err)
	}
	defer plan.Abort()
}

func TestDownloadPacingSamePolicyPublicationFenceDecisions(t *testing.T) {
	for _, tt := range []struct {
		name        string
		enabled     bool
		change      func(*config.Config)
		shouldFence bool
	}{
		{
			name:    "enabled backend change with unchanged eligibility",
			enabled: true,
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9002"
			},
			shouldFence: true,
		},
		{
			name: "disabled POST eligibility change",
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].DownloadPacingPost = true
			},
		},
		{
			name: "disabled unrelated backend change",
			change: func(c *config.Config) {
				c.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9002"
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
			initial.DownloadPacing = &config.DownloadPacingConfig{
				Enabled: tt.enabled, RateBytesPerSecond: 100, BurstBytes: 65536,
			}
			initialCandidate, err := config.NewCandidate(initial)
			if err != nil {
				t.Fatal(err)
			}
			initial = initialCandidate.Effective
			next, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			tt.change(next)
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			srv := New(initial, initialCandidate.Raw, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			manager, err := downloadbudget.NewManager(2, 2)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			srv.DownloadBudget = manager
			if tt.enabled {
				pub, err := manager.PreparePublication(context.Background(), downloadPolicy(initial))
				if err != nil {
					t.Fatal(err)
				}
				pub.Commit()
				pub.Release()
			}
			plan := srv.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
			plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
			if err := plan.PreparePacingPublication(); err != nil {
				t.Fatal(err)
			}
			defer plan.Abort()
			_, lease, err := manager.SelectTracked()
			if lease != nil {
				lease.Done()
			}
			if fenced := errors.Is(err, downloadbudget.ErrTransition); fenced != tt.shouldFence {
				t.Fatalf("selection fence=%t, want %t (error: %v)", fenced, tt.shouldFence, err)
			}
		})
	}
}

func TestDownloadPacingSameScopeFenceDoesNotWaitForOldSelection(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	initialCandidate, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	initial = initialCandidate.Effective
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9002"
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(initial, initialCandidate.Raw, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	manager, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	srv.DownloadBudget = manager
	publication, err := manager.PreparePublication(context.Background(), downloadPolicy(initial))
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	_, held, err := manager.SelectTracked()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Done()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatalf("same-scope publication waited for an old selection: %v", err)
	}
	defer plan.Abort()
	if _, _, err := manager.SelectTracked(); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("same-scope publication did not fence new selections: %v", err)
	}
}

func TestFlatStaticToProxyPublicationDoesNotDrainActiveDownload(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	loc := &initial.Servers[0].Locations[0]
	loc.ProxyPass, loc.Root = "", t.TempDir()
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	before, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	loc = &next.Servers[0].Locations[0]
	loc.ProxyPass, loc.Root = "http://127.0.0.1:9001", ""
	after, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(before.Effective, before.Raw, lifecycle.ComputeFingerprint(before.Effective), quietLogger(), nil, nil, nil)
	tracker, err := downloadbudget.NewManager(3, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	srv.DownloadBudget = tracker
	pools, err := downloadbudget.NewSubpoolManager(*downloadPolicy(before.Effective), 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	srv.DownloadSubpools = pools
	scope := newPacingRequestScope(":0", httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	_, active, err := tracker.SelectScopedWith(nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Done()
	if err := active.Begin(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	plan := srv.newReloadPlan(ctx, after.Raw, after, nil)
	defer plan.Abort()
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatalf("static-to-proxy publication waited for an active flat download: %v", err)
	}
	if _, lease, err := tracker.SelectScopedWith(nil, scope); !errors.Is(err, downloadbudget.ErrTransition) {
		if lease != nil {
			lease.Done()
		}
		t.Fatalf("static-to-proxy publication did not fence the changed route: %v", err)
	}
}

func TestDownloadPacingDisabledReloadWithoutManager(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].DownloadPacingPost = true
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	plan := srv.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatalf("disabled reload unexpectedly required a pacing manager: %v", err)
	}
}

func TestDownloadPacingDisablePublicationDoesNotDrainUnrelatedRequests(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("initially_enabled=%t", enabled), func(t *testing.T) {
			initial := config.ProxyTarget("http://127.0.0.1:9001", ":0")
			initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: enabled, RateBytesPerSecond: 100, BurstBytes: 65536}
			next, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			next.DownloadPacing.Enabled = false
			next.Servers[0].Locations[0].DownloadPacingPost = true
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			manager, err := downloadbudget.NewManager(2, 2)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if enabled {
				pub, err := manager.PreparePublication(context.Background(), downloadPolicy(initial))
				if err != nil {
					t.Fatal(err)
				}
				pub.Commit()
				pub.Release()
			}
			oldBudget, held, err := manager.SelectTracked()
			if err != nil {
				t.Fatal(err)
			}
			defer held.Done()
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.DownloadBudget = manager
			if !enabled {
				pools, err := downloadbudget.NewSubpoolManager(downloadbudget.Policy{Rate: 100, Burst: 65536}, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
				if err != nil {
					t.Fatal(err)
				}
				defer pools.Close()
				srv.DownloadSubpools = pools
			}
			srv.baseCtx = context.Background()
			srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{
				":0": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
			}, nil, 1))
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
			plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
			if err := plan.PreparePacingPublication(); err != nil {
				t.Fatalf("publication blocked behind held unpaced request: %v", err)
			}
			defer plan.Abort()
			if enabled {
				if len(plan.pacingPublications) != 1 {
					t.Fatal("disable did not reserve publication")
				}
				plan.pacingPublications[0].Commit()
				plan.pacingPublications[0].Release()
			} else if len(plan.pacingPublications) != 0 {
				t.Fatal("dormant eligibility edit fenced publication")
			}
			response := httptest.NewRecorder()
			srv.dynamicHandler(":0").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/unrelated", nil))
			if response.Code != http.StatusNoContent || manager.Current() != nil {
				t.Fatalf("unrelated response=%d active budget=%p", response.Code, manager.Current())
			}
			if oldBudget != nil {
				grant, err := oldBudget.Acquire(ctx, 1)
				if err != nil {
					t.Fatalf("active paced response lost budget after disable: %v", err)
				}
				if err := grant.Settle(1); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestNamedUploadBindingScopesFlatDownloadFence(t *testing.T) {
	t.Run("unrestricted route", func(t *testing.T) { testNamedUploadBindingScopesFlatDownloadFence(t, nil) })
	t.Run("upload-only route", func(t *testing.T) { testNamedUploadBindingScopesFlatDownloadFence(t, []string{http.MethodPut}) })
}

func testNamedUploadBindingScopesFlatDownloadFence(t *testing.T, methods []string) {
	before := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	const rate = 1 << 20
	before.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: rate, BurstBytes: downloadbudget.MaxChunk}
	before.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: rate, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{"exports": {RateBytesPerSecond: rate, BurstBytes: downloadbudget.MaxChunk}},
	}
	before.Servers[0].Locations[0].UploadPacingMethods = []string{http.MethodPut}
	before.Servers[0].Locations[0].Match = config.MatchConfig{Type: "exact", Path: "/exports", Methods: methods}
	unrelated := before.Servers[0].Locations[0]
	unrelated.Match = config.MatchConfig{Type: "exact", Path: "/unrelated"}
	unrelated.UploadPacingMethods = nil
	before.Servers[0].Locations = append(before.Servers[0].Locations, unrelated)
	before, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].UploadPacingSubpool = "exports"
	tracker, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	downloads, err := downloadbudget.NewSubpoolManager(*downloadPolicy(before), 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer downloads.Close()
	uploads, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer uploads.Close()
	uploadPools, err := downloadbudget.NewSubpoolManager(*uploadPolicy(before), 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer uploadPools.Close()
	loaded := &LoadedAccessFiles{handlerInputs: make([]LoadedHandlerInput, 2)}
	s := &Server{
		cfg: before, rawCfg: before, loadedAccessFiles: loaded,
		DownloadBudget: tracker, DownloadSubpools: downloads, UploadBudget: uploads,
		UploadSubpools: uploadPools,
	}
	s.handlers.Store(&handlerGen{})
	plan := &ReloadPlan{s: s, ctx: t.Context(), Candidate: &config.Candidate{Raw: after, Effective: after}, nextAccessFiles: loaded}
	if !UploadOnlyChange(before, after) {
		t.Fatal("test candidate is not an upload-only change")
	}
	if got, want := DownloadPacingScopeEqual(before, after), len(methods) != 0; got != want {
		t.Fatalf("download scope equal = %t, want %t", got, want)
	}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatal(err)
	}
	defer plan.Abort()
	for _, path := range []string{"/exports", "/unrelated"} {
		scope := newPacingRequestScope(":0", httptest.NewRequest(http.MethodGet, path, nil))
		_, lease, err := tracker.SelectScopedWith(nil, scope)
		if lease != nil {
			lease.Done()
		}
		if path == "/exports" && len(methods) == 0 {
			if !errors.Is(err, downloadbudget.ErrTransition) {
				t.Errorf("%s was not fenced: %v", path, err)
			}
		} else if err != nil {
			t.Errorf("%s was unexpectedly fenced: %v", path, err)
		}
	}
}

func TestDownloadPacingGenerationSelectionStaysCoherent(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	srv.baseCtx = context.Background()
	manager, err := downloadbudget.NewManager(16, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	srv.DownloadBudget = manager
	var mismatches atomic.Int64
	newGeneration := func(enabled bool, id uint64) *handlerGen {
		return newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{
			":0": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				selection, ok := downloadbudget.SelectionFromContext(r.Context())
				if !ok || (selection.Err == nil && (selection.Budget != nil) != enabled) {
					mismatches.Add(1)
				}
				w.WriteHeader(http.StatusNoContent)
			}),
		}, nil, id)
	}
	srv.handlers.Store(newGeneration(false, 0))
	done := make(chan struct{})
	var requests sync.WaitGroup
	for range 4 {
		requests.Go(func() {
			handler := srv.dynamicHandler(":0")
			for {
				select {
				case <-done:
					return
				default:
					handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
				}
			}
		})
	}
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(done) }); requests.Wait() }
	defer stop()
	for id := uint64(1); id <= 100; id++ {
		enabled := id%2 == 1
		var policy *downloadbudget.Policy
		if enabled {
			policy = &downloadbudget.Policy{Rate: 100, Burst: 65536}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pub, err := manager.PreparePublication(ctx, policy)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		generation := newGeneration(enabled, id)
		pub.CommitWith(func() { srv.handlers.Store(generation) })
		pub.Release()
	}
	stop()
	if got := mismatches.Load(); got != 0 {
		t.Fatalf("%d requests paired a budget with the wrong handler generation", got)
	}
}

func TestDownloadPacingPublicationBoundsUnscheduledReload(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	initial.Global.ReloadTimeout = config.Duration(40 * time.Millisecond)
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].Match.Path = "/changed"
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	manager, err := downloadbudget.NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	srv.DownloadBudget = manager
	pub, err := manager.PreparePublication(context.Background(), downloadPolicy(initial))
	if err != nil {
		t.Fatal(err)
	}
	pub.Commit()
	pub.Release()
	budget, held, err := manager.SelectTracked()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Done()
	plan := srv.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
	plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
	start := time.Now()
	err = plan.PreparePacingPublication()
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("unbounded publication: elapsed=%v error=%v", time.Since(start), err)
	}
	selected, lease, err := manager.SelectTracked()
	if err != nil || selected != budget || lease == nil {
		t.Fatalf("timed-out publication changed serving state: budget=%p lease=%p error=%v", selected, lease, err)
	}
	lease.Done()
}

func TestDownloadPacingScopeEqualityIncludesOrderedSelection(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", ":8080")
	initial.Servers[0].Locations = append(initial.Servers[0].Locations, initial.Servers[0].Locations[0])
	var err error
	initial, err = initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		change func(*config.Config)
		equal  bool
	}{
		{"unchanged", func(*config.Config) {}, true},
		{"target-only", func(c *config.Config) { c.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9002" }, true},
		{"post-opt-in", func(c *config.Config) { c.Servers[0].Locations[0].DownloadPacingPost = true }, false},
		{"match", func(c *config.Config) { c.Servers[0].Locations[0].Match.Path = "/other" }, false},
		{"redirect", func(c *config.Config) { c.Servers[0].RedirectHTTPS = http.StatusPermanentRedirect }, false},
		{"action", func(c *config.Config) {
			loc := &c.Servers[0].Locations[0]
			loc.ProxyPass, loc.Return = "", http.StatusNoContent
		}, false},
		{"grpc", func(c *config.Config) { c.Servers[0].Locations[0].GRPC = true }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			next, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			tt.change(next)
			if got := DownloadPacingScopeEqual(initial, next); got != tt.equal {
				t.Fatalf("scope equality = %t, want %t", got, tt.equal)
			}
		})
	}
}

func TestDownloadPacingTuningWithChangedLoadedInputKeepsFence(t *testing.T) {
	for _, mode := range []string{"unchanged", "waf", "prepared-certificate", "prepared-client-auth", "prepared-admin", "prepared-egress", "raw-route-transition"} {
		t.Run(mode, func(t *testing.T) {
			initial := cfgWithReturn("127.0.0.1:8080", http.StatusOK)
			initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
			candidate, err := config.NewCandidate(initial)
			if err != nil {
				t.Fatal(err)
			}
			s := New(candidate.Effective, candidate.Raw, lifecycle.ComputeFingerprint(candidate.Effective), quietLogger(), nil, nil, nil)
			s.baseCtx = context.Background()
			s.handlers.Store(newHandlerGen(s.baseCtx, time.Second, nil, nil, 1))
			s.loadedAccessFiles = newEmptyLoadedAccessFiles()
			s.loadedAccessFiles.servingInputsKnown = true
			manager, err := downloadbudget.NewManager(1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			s.DownloadBudget = manager
			publication, err := manager.PreparePublication(context.Background(), downloadPolicy(candidate.Effective))
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			next, err := candidate.Effective.Clone()
			if err != nil {
				t.Fatal(err)
			}
			next.DownloadPacing.RateBytesPerSecond++
			nextCandidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			plan := s.newReloadPlan(context.Background(), nextCandidate.Raw, nextCandidate, nil)
			if err := plan.Resolve(); err != nil {
				t.Fatal(err)
			}
			if err := plan.AssessServingChange(); err != nil {
				t.Fatal(err)
			}
			if !plan.pacingTuningOnly {
				t.Fatal("effective configuration was not initially classified as tuning")
			}
			plan.nextAccessFiles = newEmptyLoadedAccessFiles()
			plan.nextAccessFiles.servingInputsKnown = true
			plan.nextAccessFiles.poolsUnchanged = true
			switch mode {
			case "waf":
				plan.nextAccessFiles.globalWAFDigest = "changed"
			case "prepared-certificate":
				plan.Runtime.add(&certRotationComponent{})
			case "prepared-client-auth":
				plan.Runtime.add(&clientAuthRotationComponent{})
			case "prepared-admin":
				plan.PreparedAdmin = &PreparedCommit{ExternalInputsChanged: true}
			case "prepared-egress":
				plan.nextAccessFiles.egressChanged = true
			case "raw-route-transition":
				raw, err := plan.Candidate.Raw.Clone()
				if err != nil {
					t.Fatal(err)
				}
				id := "new-route-identity"
				raw.Servers[0].Locations[0].RouteID = &id
				plan.Candidate.Raw = raw
			}
			if err := plan.PreparePacingPublication(); err != nil {
				t.Fatal(err)
			}
			selected, _, err := manager.Select()
			if mode == "unchanged" {
				if err != nil || selected != manager.Current() {
					t.Fatalf("unchanged inputs fenced selection: %v", err)
				}
			} else if !errors.Is(err, downloadbudget.ErrTransition) {
				t.Fatalf("changed loaded input did not fence selection: %v", err)
			}
			plan.Abort()
			if selected, _, err := manager.Select(); err != nil || selected != manager.Current() {
				t.Fatalf("selection after abort: budget %p, error %v", selected, err)
			}
		})
	}
}

func TestDownloadPacingBorrowedPreparationRebuildsChangedInputs(t *testing.T) {
	for _, failRebuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("rebuild_failure=%t", failRebuild), func(t *testing.T) {
			initial := cfgWithReturn("127.0.0.1:8080", http.StatusOK)
			initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
			startup, err := config.NewCandidate(initial)
			if err != nil {
				t.Fatal(err)
			}
			rebuildErr := errors.New("full generation could not be prepared")
			var builds, commits int
			var aborted []string
			factory := func(ctx context.Context, _ *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
				builds++
				name := "full"
				if PacingTuningProof(ctx) {
					name = "borrowed"
					MarkPacingTuningBorrowed(ctx)
				} else if failRebuild {
					return nil, 0, nil, nil, rebuildErr
				}
				handlers := WrapHandlersWithLoadedAccess(
					map[string]http.Handler{initial.Servers[0].Listen: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})},
					nil, "new-waf-input", nil, nil, &LoadedServingInputs{UpstreamPoolsUnchanged: true},
				)
				return handlers, uint64(builds + 1), func() (upstream.SnapshotMap, func()) {
					commits++
					return nil, nil
				}, func() { aborted = append(aborted, name) }, nil
			}
			s := New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective), quietLogger(), factory, nil, nil)
			s.baseCtx = context.Background()
			s.handlers.Store(newHandlerGen(s.baseCtx, time.Second, nil, nil, 1))
			s.loadedAccessFiles = newEmptyLoadedAccessFiles()
			s.loadedAccessFiles.servingInputsKnown = true
			s.loadedAccessFiles.globalWAFDigest = "old-waf-input"
			manager, err := downloadbudget.NewManager(1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			s.DownloadBudget = manager
			publication, err := manager.PreparePublication(context.Background(), downloadPolicy(startup.Effective))
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			next, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			next.DownloadPacing.RateBytesPerSecond++
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			plan := s.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
			planAborted := false
			defer func() {
				if !planAborted {
					plan.Abort()
				}
			}()
			if err := plan.Resolve(); err != nil {
				t.Fatal(err)
			}
			if err := plan.AssessServingChange(); err != nil {
				t.Fatal(err)
			}
			if err := plan.Prepare(); err != nil {
				t.Fatal(err)
			}
			err = plan.PreparePacingPublication()
			if failRebuild {
				if !errors.Is(err, rebuildErr) {
					t.Fatalf("rebuild error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			_, _, selectErr := manager.Select()
			if failRebuild && selectErr != nil {
				t.Fatalf("failed rebuild interrupted traffic: %v", selectErr)
			}
			if !failRebuild && !errors.Is(selectErr, downloadbudget.ErrTransition) {
				t.Fatalf("changed input did not use the normal fence: %v", selectErr)
			}
			plan.Abort()
			planAborted = true
			wantAborts := []string{"borrowed"}
			if !failRebuild {
				wantAborts = append(wantAborts, "full")
			}
			if builds != 2 || commits != 0 || !slices.Equal(aborted, wantAborts) {
				t.Fatalf("builds=%d commits=%d aborts=%v, want %v", builds, commits, aborted, wantAborts)
			}
			if selected, _, err := manager.Select(); err != nil || selected != manager.Current() {
				t.Fatalf("selection after abort: budget %p, error %v", selected, err)
			}
		})
	}
}

func TestDownloadPacingFencedPublicationReleasesCoherentState(t *testing.T) {
	initial := cfgWithReturn("127.0.0.1:8080", http.StatusOK)
	next, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	var live *Server
	var checked bool
	factory := func(ctx context.Context, _ *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		RegisterPublishCheck(ctx, func() (func(), error) {
			return func() {
				snapshot := live.LiveSnapshot()
				budget := manager.Current()
				checked = snapshot.EffectiveConfig.DownloadPacing != nil &&
					snapshot.EffectiveConfig.DownloadPacing.Enabled && budget != nil &&
					budget.Snapshot().Policy == *downloadPolicy(snapshot.EffectiveConfig)
			}, nil
		})
		return map[string]http.Handler{"127.0.0.1:8080": http.NotFoundHandler()}, 2,
			func() (upstream.SnapshotMap, func()) { return nil, func() {} }, func() {}, nil
	}
	live = New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), factory, nil, nil)
	live.baseCtx = context.Background()
	live.DownloadBudget = manager
	live.handlers.Store(newHandlerGen(live.baseCtx, time.Second, nil, nil, 1))
	live.loadedAccessFiles = newEmptyLoadedAccessFiles()
	live.publishRuntimeStateDirect(1)
	plan := live.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
	for _, phase := range []func() error{plan.Resolve, plan.AssessServingChange, plan.Prepare, plan.StageListeners} {
		if err := phase(); err != nil {
			plan.Abort()
			t.Fatal(err)
		}
	}
	if _, err := plan.Publish(); err != nil {
		plan.Abort()
		t.Fatal(err)
	}
	if !checked {
		t.Fatal("publication guard released before the policy and runtime snapshot agreed")
	}
}

func TestDownloadPacingTuningComparesLoadedRootPools(t *testing.T) {
	before, after := newEmptyLoadedAccessFiles(), newEmptyLoadedAccessFiles()
	before.servingInputsKnown, after.servingInputsKnown = true, true
	after.poolsUnchanged = true
	before.handlerInputs = []LoadedHandlerInput{{Identity: "tls:same"}}
	after.handlerInputs = []LoadedHandlerInput{{Identity: "tls:same"}}
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Locations: []config.LocationConfig{{ProxyPass: "https://example.test"}},
	}}}
	if !before.samePacingInputs(after, cfg) {
		t.Fatal("identical default trust was reported as changed")
	}
	roots := x509.NewCertPool()
	before.handlerInputs[0].RootCAs = roots
	after.handlerInputs[0].RootCAs = roots.Clone()
	if !before.samePacingInputs(after, cfg) {
		t.Fatal("identical loaded root pools were reported as changed")
	}
	cert, err := x509.ParseCertificate(makeCertDER(t, "changed-root", nil))
	if err != nil {
		t.Fatal(err)
	}
	after.handlerInputs[0].RootCAs.AddCert(cert)
	if before.samePacingInputs(after, cfg) {
		t.Fatal("different loaded root pools were treated as unchanged")
	}
}

func TestDownloadPacingManagedEnableRechecksAfterDrain(t *testing.T) {
	for _, mode := range []string{"stable", "stale-during-drain", "stale-before-drain", "auth-during-drain", "runtime-during-drain", "version-during-drain", "timeout-during-drain"} {
		t.Run(mode, func(t *testing.T) {
			addr := freePort(t)
			initial := cfgWithReturn(addr, 200)
			path := filepath.Join(t.TempDir(), "jul.toml")
			write := func(cfg *config.Config) []byte {
				t.Helper()
				raw, err := config.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			initialRaw := write(initial)
			var generation atomic.Uint64
			factory := func(_ context.Context, _ *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
				gen := generation.Add(1)
				if gen > 1 && mode == "stale-before-drain" {
					if err := os.WriteFile(path, initialRaw, 0600); err != nil {
						return nil, 0, nil, nil, err
					}
				}
				return map[string]http.Handler{addr: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, "ok")
				})}, gen, func() (upstream.SnapshotMap, func()) { return nil, nil }, func() {}, nil
			}
			manager, err := downloadbudget.NewManager(4, 4)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), factory, config.NewTOMLSource(path), nil)
			srv.DownloadBudget = manager
			ctx, cancel := context.WithCancel(context.Background())
			reloads := make(chan ReloadRequest, 1)
			done := make(chan error, 1)
			go func() { done <- srv.Run(ctx, reloads, redact.EmptyState()) }()
			t.Cleanup(func() { cancel(); <-done })
			waitForServe(t, "http://"+addr+"/", "ok")
			before := waitForInitialGeneration(t, srv).Generation
			beforeVersion := srv.LiveSnapshot().EffectiveVersion
			_, lease, err := manager.Select()
			if err != nil || lease == nil {
				t.Fatalf("unpaced selection: %v", err)
			}
			defer lease.Done()
			enabled, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			enabled.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536}
			candidate, err := config.NewCandidate(enabled)
			if err != nil {
				t.Fatal(err)
			}
			raw := write(enabled)
			result := make(chan ReloadResult, 1)
			var authChanged atomic.Bool
			request := ReloadRequest{Source: ReloadSourceAdmin, Candidate: candidate, RawDigest: sha256Digest(raw), ExpectedGeneration: before, ExpectedServingVersion: beforeVersion,
				AuthGeneration: "authorized", ValidateAuthGeneration: func(string) bool { return !authChanged.Load() }, Result: result}
			if mode == "timeout-during-drain" {
				request.Deadline = time.Now().Add(time.Second)
			}
			reloads <- request
			if mode == "stale-before-drain" {
				select {
				case got := <-result:
					if got.Outcome != ReloadNotApplied || got.FailedPhase != "persisted_cas" || got.Published || manager.Current() != nil {
						t.Fatalf("stale result before drain: %+v", got)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("stale candidate waited for the unpaced lease")
				}
				_, probe, err := manager.Select()
				if err != nil {
					t.Fatalf("selection after stale preparation: %v", err)
				}
				probe.Done()
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, probe, err := manager.Select()
				if errors.Is(err, downloadbudget.ErrTransition) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				probe.Done()
				if time.Now().After(deadline) {
					t.Fatal("pacing transition did not begin")
				}
				time.Sleep(time.Millisecond)
			}
			if mode == "stale-during-drain" {
				write(initial)
			}
			if mode == "auth-during-drain" {
				authChanged.Store(true)
			}
			expectedGeneration := before
			if mode == "runtime-during-drain" {
				snapshot := *srv.runtimeState.Load()
				snapshot.Generation++
				expectedGeneration = snapshot.Generation
				srv.runtimeState.Store(&snapshot)
			}
			if mode == "version-during-drain" {
				snapshot := *srv.runtimeState.Load()
				snapshot.EffectiveVersion = "updated-policy"
				srv.runtimeState.Store(&snapshot)
			}
			if mode == "timeout-during-drain" {
				select {
				case got := <-result:
					if got.Outcome != ReloadNotApplied || got.FailedPhase != "publish" || !got.TimedOut || got.TimedOutPhase != "publish" || got.Published || srv.LiveSnapshot().Generation != before || manager.Current() != nil {
						t.Fatalf("timeout result: %+v", got)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("publication did not time out")
				}
				_, probe, err := manager.Select()
				if err != nil || probe == nil {
					t.Fatalf("selection after timeout: %v", err)
				}
				probe.Done()
				return
			}
			lease.Done()
			got := <-result
			if mode != "stable" {
				phase := map[string]string{"stale-during-drain": "persisted_cas", "auth-during-drain": "auth_cas", "runtime-during-drain": "runtime_cas", "version-during-drain": "runtime_cas"}[mode]
				if got.Outcome != ReloadNotApplied || got.FailedPhase != phase || got.Published || srv.LiveSnapshot().Generation != expectedGeneration || manager.Current() != nil {
					t.Fatalf("conflict result: %+v, generation %d (want %d), budget %v", got, srv.LiveSnapshot().Generation, expectedGeneration, manager.Current())
				}
			} else if !got.Published || got.Outcome != ReloadAppliedLive || manager.Current() == nil {
				t.Fatalf("stable result: %+v", got)
			}
			_, nextLease, err := manager.Select()
			if err != nil {
				t.Fatalf("selection after reload: %v", err)
			}
			if nextLease != nil {
				nextLease.Done()
			}
		})
	}
}

func TestDownloadPacingReloadPublishPreservesBudgetAcrossRollback(t *testing.T) {
	addr := freePort(t)
	initial := cfgWith(addr)
	var generation atomic.Uint64
	factory := func(_ context.Context, _ *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		return map[string]http.Handler{addr: http.NotFoundHandler()}, generation.Add(1),
			func() (upstream.SnapshotMap, func()) { return nil, nil }, func() {}, nil
	}
	srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), factory, nil, nil)
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	srv.DownloadBudget = manager
	publish := func(cfg *config.Config) {
		t.Helper()
		candidate, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		plan := srv.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
		for _, phase := range []func() error{plan.Resolve, plan.AssessServingChange, plan.Prepare, plan.StageListeners} {
			if err := phase(); err != nil {
				plan.Abort()
				t.Fatal(err)
			}
		}
		if plan.ServingChange.NoChange || plan.ServingChange.Evidence != ServingConfigChanged {
			plan.Abort()
			t.Fatalf("budget change was not classified as serving change: %+v", plan.ServingChange)
		}
		if _, err := plan.Publish(); err != nil {
			plan.Abort()
			t.Fatal(err)
		}
	}
	enabled, err := initial.Clone()
	if err != nil {
		t.Fatal(err)
	}
	enabled.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
	publish(enabled)
	budget := manager.Current()
	if budget == nil {
		t.Fatal("enabled publication did not activate budget")
	}
	grant, err := budget.Acquire(context.Background(), 60000)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(grant.Size()); err != nil {
		t.Fatal(err)
	}
	before := budget.Snapshot().AvailableBytes
	start := time.Now()
	updated, err := enabled.Clone()
	if err != nil {
		t.Fatal(err)
	}
	updated.DownloadPacing.RateBytesPerSecond = 2
	publish(updated)
	if got := budget.Snapshot().Policy.Rate; got != 2 {
		t.Fatalf("updated rate = %d, want 2", got)
	}
	publish(enabled)
	publish(initial)
	if manager.Current() != nil {
		t.Fatal("rollback did not disable new selections")
	}
	publish(enabled)
	if manager.Current() != budget {
		t.Fatal("reload replaced the process budget")
	}
	if available, maximum := budget.Snapshot().AvailableBytes, before+2*int64(time.Since(start)/time.Second)+2; available > maximum {
		t.Fatalf("reload minted burst credit: %d bytes available", available)
	}
}

func TestPoolLendingApplyAndRollbackKeepHandlerGeneration(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusOK)
	initial.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"exports": {RateBytesPerSecond: 80, BurstBytes: 65536, ReservedRateBytesPerSecond: 40},
		},
	}
	live, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(live.Effective, live.Raw, lifecycle.ComputeFingerprint(live.Effective), quietLogger(), nil, nil, nil)
	ctx := context.Background()
	generation := newHandlerGen(ctx, time.Second, nil, nil, 1)
	srv.handlers.Store(generation)
	srv.loadedAccessFiles = newEmptyLoadedAccessFiles()
	srv.loadedAccessFiles.servingInputsKnown = true
	dir := pacingDirections()[1]
	parent, children, lend := dir.resolvedPoolConfig(live.Effective)
	pools, err := downloadbudget.NewSubpoolManager(parent, 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	srv.DownloadSubpools = pools
	if err := pools.ConfigureWithLending(parent, children, lend); err != nil {
		t.Fatal(err)
	}
	pool, err := pools.Select("exports")
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		cfg, err := live.Raw.Clone()
		if err != nil {
			t.Fatal(err)
		}
		cfg.DownloadPacing.LendUnusedCapacity = enabled
		candidate, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
		t.Cleanup(plan.Abort)
		if err := plan.Resolve(); err != nil {
			t.Fatal(err)
		}
		if err := plan.AssessServingChange(); err != nil {
			t.Fatal(err)
		}
		if !plan.pacingTuningOnly {
			t.Fatal("lending-only update was classified as requiring a new handler generation")
		}
		plan.nextAccessFiles = newEmptyLoadedAccessFiles()
		plan.nextAccessFiles.servingInputsKnown = true
		plan.nextAccessFiles.poolsUnchanged = true
		if _, err := plan.Publish(); err != nil {
			t.Fatal(err)
		}
		selected, err := pools.Select("exports")
		if err != nil || selected != pool || srv.handlers.Load() != generation || pools.LendingEnabled() != enabled ||
			srv.LiveSnapshot().RawConfig.DownloadPacing.LendUnusedCapacity != enabled {
			t.Fatalf("publishing lend_unused_capacity=%t did not tune the retained generation: %v", enabled, err)
		}
	}
}

func TestDownloadPacingUnavailableManagerAbortsStartupAndReload(t *testing.T) {
	for _, mode := range []string{"missing", "closed"} {
		t.Run(mode, func(t *testing.T) {
			addr := freePort(t)
			initial := cfgWith(addr)
			enabled, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			enabled.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1, BurstBytes: 65536}
			manager, err := downloadbudget.NewManager(4, 4)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "closed" {
				manager.Close()
			} else {
				defer manager.Close()
				manager = nil
			}
			var commits, aborts int
			factory := func(_ context.Context, _ *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
				return map[string]http.Handler{addr: http.NotFoundHandler()}, 1,
					func() (upstream.SnapshotMap, func()) { commits++; return nil, nil },
					func() { aborts++ }, nil
			}
			startup := New(enabled, enabled, lifecycle.ComputeFingerprint(enabled), quietLogger(), factory, nil, nil)
			startup.DownloadBudget = manager
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err = startup.Run(ctx, nil, redact.EmptyState())
			if err == nil || !strings.Contains(err.Error(), "download pacing") || commits != 0 || aborts != 1 {
				t.Fatalf("startup error %v, commits %d, aborts %d", err, commits, aborts)
			}
			aborts = 0
			live := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), factory, nil, nil)
			live.DownloadBudget = manager
			candidate, err := config.NewCandidate(enabled)
			if err != nil {
				t.Fatal(err)
			}
			plan := live.newReloadPlan(context.Background(), candidate.Raw, candidate, nil)
			for _, phase := range []func() error{plan.Resolve, plan.AssessServingChange, plan.Prepare, plan.StageListeners} {
				if err := phase(); err != nil {
					plan.Abort()
					t.Fatal(err)
				}
			}
			_, err = plan.Publish()
			plan.Abort()
			if err == nil || !strings.Contains(err.Error(), "download pacing") || commits != 0 || aborts != 1 {
				t.Fatalf("reload error %v, commits %d, aborts %d", err, commits, aborts)
			}
			if live.cfg.DownloadPacing != nil {
				t.Fatal("failed publication changed the live configuration")
			}
		})
	}
}

func TestDownloadPacingActivationWithInspectionPublication(t *testing.T) {
	limits := inspection.Limits{
		Mode: inspection.Enforce, MaxBytes: 32 << 20, MaxResponseHeaderBytes: 64 << 10,
		EvaluationSlots: 1, BaseChargeBytes: inspection.BaseChargeBytes,
	}
	governor, err := inspection.New(limits, inspection.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	staleVersion := governor.Snapshot().LimitsVersion
	newer := limits
	newer.MaxGuestCapacityBytes = 1
	if err := governor.PublishLimitsIfVersion(staleVersion, newer); err != nil {
		t.Fatal(err)
	}
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	tracker, err := downloadbudget.NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	first := pacingTestTransport(tracker)
	defer first.Close()
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	policy := downloadbudget.Policy{Rate: 1, Burst: 10}
	candidate := newer
	candidate.Mode = inspection.Observe
	if err := guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return tracker.TryAdoptOpenWithFinalizer(1, func() (func(), error) {
			return governor.TryPublishLimitsWithFinalizer(staleVersion, candidate)
		})
	}); !errors.Is(err, inspection.ErrLimitsVersionConflict) {
		t.Fatalf("stale publication: %v", err)
	}
	if manager.Current() != nil || governor.Limits() != newer {
		t.Fatal("failed publication changed live state")
	}
	probe := pacingTestTransport(tracker)
	if err := probe.Track(); err != nil {
		t.Fatalf("failed publication adopted existing connection: %v", err)
	}
	probe.Close()
	version := governor.Snapshot().LimitsVersion
	if err := guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return tracker.TryAdoptOpenWithFinalizer(1, func() (func(), error) {
			return governor.TryPublishLimitsWithFinalizer(version, candidate)
		})
	}); err != nil {
		t.Fatalf("valid publication: %v", err)
	}
	if manager.Current() == nil || governor.Limits() != candidate {
		t.Fatal("successful publication did not install both policies")
	}
	probe = pacingTestTransport(tracker)
	defer probe.Close()
	if err := probe.Track(); !errors.Is(err, downloadbudget.ErrTransportCapacity) {
		t.Fatalf("successful publication did not adopt existing connection: %v", err)
	}
	first.Close()
	if err := probe.Track(); err != nil {
		t.Fatalf("capacity not released after transport teardown: %v", err)
	}
}

type pacingTransportKey struct{}

func pacingTestTransport(tracker *downloadbudget.TransportTracker) *downloadbudget.TrackedTransport {
	transport, err := tracker.NewTransport()
	if err != nil {
		panic(err)
	}
	return transport
}

func TestDownloadPacingHTTP2TransportCapacitySurvivesResponseCompletion(t *testing.T) {
	tracker, err := downloadbudget.NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	var handles sync.Map
	var overflow atomic.Bool
	created := make(chan *downloadbudget.TrackedTransport, 16)
	closed := make(chan *downloadbudget.TrackedTransport, 16)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tracked" {
			transport := r.Context().Value(pacingTransportKey{}).(*downloadbudget.TrackedTransport)
			if err := transport.Track(); err != nil {
				if !errors.Is(err, downloadbudget.ErrTransportCapacity) {
					t.Errorf("track connection: %v", err)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ok"))
	}))
	s.EnableHTTP2 = true
	s.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		transport := pacingTestTransport(tracker)
		handles.Store(conn, transport)
		select {
		case created <- transport:
		default:
			overflow.Store(true)
		}
		return context.WithValue(ctx, pacingTransportKey{}, transport)
	}
	s.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			if value, ok := handles.LoadAndDelete(conn); ok {
				transport := value.(*downloadbudget.TrackedTransport)
				transport.Close()
				select {
				case closed <- transport:
				default:
					overflow.Store(true)
				}
			}
		}
	}
	s.StartTLS()
	defer s.Close()
	base := s.Client().Transport.(*http.Transport)
	first, second := base.Clone(), base.Clone()
	defer first.CloseIdleConnections()
	defer second.CloseIdleConnections()
	request := func(transport *http.Transport, path string, status int) {
		t.Helper()
		response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if err != nil || response.ProtoMajor != 2 || response.StatusCode != status {
			t.Fatalf("%s: protocol %s, status %d, body error %v", path, response.Proto, response.StatusCode, err)
		}
	}
	request(first, "/tracked", http.StatusOK)
	firstHandle := <-created
	request(second, "/tracked", http.StatusServiceUnavailable)
	<-created
	request(second, "/free", http.StatusOK)
	request(first, "/tracked", http.StatusOK)
	first.CloseIdleConnections()
	select {
	case handle := <-closed:
		if handle != firstHandle {
			t.Fatal("wrong connection closed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first HTTP/2 connection did not close")
	}
	request(second, "/tracked", http.StatusOK)
	if overflow.Load() {
		t.Fatal("too many HTTP/2 connection events")
	}
}

func TestDownloadPacingHTTP1HijackIsNotTransportTeardown(t *testing.T) {
	tracker, err := downloadbudget.NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	handle := pacingTestTransport(tracker)
	defer handle.Close()
	hijacked := make(chan net.Conn, 1)
	hijackErrors := make(chan error, 1)
	states := make(chan http.ConnState, 8)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := handle.Track(); err != nil {
			hijackErrors <- err
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			hijackErrors <- err
			return
		}
		hijacked <- conn
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) { states <- state }
	server.Start()
	defer server.Close()
	client, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	var conn net.Conn
	select {
	case conn = <-hijacked:
		defer conn.Close()
	case err := <-hijackErrors:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not hijack the connection")
	}
	waitHijacked := false
	for !waitHijacked {
		select {
		case state := <-states:
			if state == http.StateClosed {
				t.Fatal("connection marked closed before hijack")
			}
			waitHijacked = state == http.StateHijacked
		case <-time.After(5 * time.Second):
			t.Fatal("missing hijacked state")
		}
	}
	other := pacingTestTransport(tracker)
	defer other.Close()
	if err := other.Track(); !errors.Is(err, downloadbudget.ErrTransportCapacity) {
		t.Fatalf("hijacked connection lost its claim: %v", err)
	}
	if _, err := io.WriteString(conn, "still open"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("still open"))
	if _, err := io.ReadFull(client, buf); err != nil || string(buf) != "still open" {
		t.Fatalf("hijacked connection read %q: %v", buf, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	handle.Close()
	if err := other.Track(); err != nil {
		t.Fatalf("claim not released after explicit teardown: %v", err)
	}
}

type pacingBlockingListener struct {
	net.Listener
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *pacingBlockingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pacingBlockingConn{Conn: conn, listener: l}, nil
}

type pacingBlockingConn struct {
	net.Conn
	listener *pacingBlockingListener
}

type pacingGateListener struct {
	net.Listener
	enabled atomic.Bool
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *pacingGateListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pacingGateConn{Conn: conn, listener: l}, nil
}

type pacingGateConn struct {
	net.Conn
	listener *pacingGateListener
}

func (c *pacingGateConn) Write(p []byte) (int, error) {
	if c.listener.enabled.Load() {
		c.listener.once.Do(func() { close(c.listener.started) })
		<-c.listener.release
	}
	return c.Conn.Write(p)
}

func (c *pacingBlockingConn) Write(p []byte) (int, error) {
	c.listener.once.Do(func() { close(c.listener.started) })
	<-c.listener.release
	return c.Conn.Write(p)
}

func TestDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t *testing.T) {
	testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t, false)
}

func TestDownloadPacingHTTP2ExplicitFlushCanPrecedeSocketFlush(t *testing.T) {
	testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t, true)
}

func testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t *testing.T, explicitFlush bool) {
	t.Helper()
	var returned atomic.Bool
	handlerDone := make(chan struct{})
	idle := make(chan struct{}, 1)
	proceed := make(chan struct{})
	var listener *pacingGateListener
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer func() {
			returned.Store(true)
			close(handlerDone)
		}()
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		_, _ = w.Write([]byte("buffered"))
		if explicitFlush {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("explicit flush: %v", err)
			}
		}
	}))
	listener = &pacingGateListener{Listener: s.Listener, started: make(chan struct{}), release: make(chan struct{})}
	s.Listener = listener
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateIdle && returned.Load() {
			select {
			case idle <- struct{}{}:
			default:
			}
		}
	}
	s.StartTLS()
	defer s.Close()
	var release sync.Once
	defer release.Do(func() { close(listener.release) })
	var start sync.Once
	defer start.Do(func() { close(proceed) })
	headers := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		response, err := s.Client().Get(s.URL)
		if err == nil {
			close(headers)
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-headers:
	case err := <-result:
		t.Fatalf("headers failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("response headers did not reach client")
	}
	listener.enabled.Store(true)
	start.Do(func() { close(proceed) })
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP/2 socket flush did not start")
	}
	if explicitFlush {
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Fatal("explicit response flush did not return before blocked socket flush")
		}
	} else {
		select {
		case <-idle:
		case <-time.After(5 * time.Second):
			t.Fatal("HTTP/2 connection did not become idle before blocked flush")
		}
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	release.Do(func() { close(listener.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after flush was released")
	}
}

func TestDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t *testing.T) {
	testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t, 250, 1)
}

func TestDownloadPacingHTTP2BufferedBytesAccumulateAcrossConnections(t *testing.T) {
	testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t, 32, 4)
}

func testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t *testing.T, requests, connections int) {
	t.Helper()
	const size = 4 << 10
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: size}, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	payload := bytes.Repeat([]byte("x"), size)
	proceed := make(chan struct{})
	turn := make(chan struct{}, requests)
	type writeResult struct {
		remote string
		err    error
	}
	writes := make(chan writeResult, requests)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/warmup" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		<-turn
		grant, err := budget.AcquireAtLeast(r.Context(), size, size)
		if err != nil {
			writes <- writeResult{r.RemoteAddr, err}
			return
		}
		n, writeErr := w.Write(payload)
		settleErr := grant.Settle(int64(n))
		if writeErr != nil || settleErr != nil || n != size {
			writes <- writeResult{r.RemoteAddr, fmt.Errorf("write %d: %v; settle: %v", n, writeErr, settleErr)}
			return
		}
		writes <- writeResult{r.RemoteAddr, nil}
	}))
	listener := &pacingGateListener{Listener: s.Listener, started: make(chan struct{}), release: make(chan struct{})}
	s.Listener = listener
	s.EnableHTTP2 = true
	s.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: requests + 1}
	s.StartTLS()
	defer s.Close()
	var release, start sync.Once
	defer release.Do(func() { close(listener.release) })
	defer start.Do(func() { close(proceed) })
	defer close(turn)
	clients := make([]*http.Client, connections)
	for i := range clients {
		transport := s.Client().Transport.(*http.Transport).Clone()
		transport.MaxConnsPerHost = 1
		t.Cleanup(transport.CloseIdleConnections)
		clients[i] = &http.Client{Transport: transport, Timeout: 10 * time.Second}
		response, err := clients[i].Get(s.URL + "/warmup")
		if err != nil {
			t.Fatalf("warm up client %d: %v", i, err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusNoContent {
			t.Fatalf("warm up client %d: protocol %s, status %d, read %v, close %v",
				i, response.Proto, response.StatusCode, readErr, closeErr)
		}
	}
	headers := make(chan struct{}, requests)
	results := make(chan error, requests)
	for i := range requests {
		client := clients[i%len(clients)]
		go func() {
			response, err := client.Get(s.URL)
			if err != nil {
				results <- err
				return
			}
			if response.ProtoMajor != 2 {
				_ = response.Body.Close()
				results <- fmt.Errorf("protocol = %s", response.Proto)
				return
			}
			headers <- struct{}{}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && !bytes.Equal(body, payload) {
				err = fmt.Errorf("body length = %d", len(body))
			}
			results <- err
		}()
	}
	remotes := make(map[string]bool)
	for range requests {
		select {
		case <-headers:
		case err := <-results:
			t.Fatalf("request failed before headers: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("response headers did not reach client")
		}
	}
	listener.enabled.Store(true)
	start.Do(func() { close(proceed) })
	for range requests {
		time.Sleep(time.Millisecond)
		turn <- struct{}{}
		select {
		case result := <-writes:
			if result.err != nil {
				t.Fatal(result.err)
			}
			remotes[result.remote] = true
		case <-time.After(5 * time.Second):
			t.Fatal("handler writes did not complete")
		}
	}
	if len(remotes) != connections {
		t.Fatalf("used %d connections, want %d", len(remotes), connections)
	}
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("socket write did not block")
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
		t.Fatalf("settled budget retains grants: %+v", snapshot)
	}
	select {
	case err := <-results:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	release.Do(func() { close(listener.release) })
	for range requests {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("client did not complete")
		}
	}
}

func TestDownloadPacingHTTP1ContextEndsBeforeFinalFlush(t *testing.T) {
	requestContext := make(chan context.Context, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestContext <- r.Context()
		_, _ = w.Write([]byte("buffered"))
	}))
	listener := &pacingBlockingListener{
		Listener: s.Listener,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	s.Listener = listener
	s.Start()
	defer s.Close()
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(listener.release) })

	result := make(chan error, 1)
	go func() {
		response, err := s.Client().Get(s.URL)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	var ctx context.Context
	select {
	case ctx = <-requestContext:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach handler")
	}
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("final socket write did not begin")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("request context remained active while final flush blocked")
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	releaseOnce.Do(func() { close(listener.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after flush was released")
	}
}

func TestDownloadPacingHTTP2ConnIdleDoesNotProveHandlerReturned(t *testing.T) {
	var running atomic.Bool
	idle := make(chan struct{}, 1)
	returned := make(chan struct{})
	release := make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Store(true)
		defer func() {
			running.Store(false)
			close(returned)
		}()
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		<-release
	}))
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateIdle && running.Load() {
			select {
			case idle <- struct{}{}:
			default:
			}
		}
	}
	s.StartTLS()
	defer s.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if response.ProtoMajor != 2 {
		t.Fatalf("protocol = %s, want HTTP/2", response.Proto)
	}
	cancel()
	_ = response.Body.Close()
	select {
	case <-idle:
	case <-returned:
		t.Fatal("handler returned before the connection became idle")
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled stream did not make its connection idle")
	}
	select {
	case <-returned:
		t.Fatal("connection idle was treated as handler completion")
	default:
	}
}
