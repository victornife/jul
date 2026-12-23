// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/upstream"
)

func TestReloadPublishCancellationDuringPreflightPreventsCommit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	guard := NewPublishGuard()
	srv := &Server{cfg: &config.Config{}}
	releases := 0
	RegisterPublishCheck(WithPublishGuard(ctx, guard), func() (func(), error) {
		if release := srv.TryPinServingPublication(); release != nil {
			release()
			t.Error("serving publication allowed a concurrent cache fence")
		}
		cancel()
		return func() { releases++ }, nil
	})
	budget, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	srv.DownloadBudget = budget
	plan := &ReloadPlan{
		ctx: ctx, publishGuard: guard, phaseDurations: make(map[string]time.Duration),
		s: srv,
		Candidate: &config.Candidate{Effective: &config.Config{DownloadPacing: &config.DownloadPacingConfig{
			Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536,
		}}},
		handlerCommit: func() (upstream.SnapshotMap, func()) {
			t.Fatal("cancelled publication reached the first live commit")
			return nil, nil
		},
	}
	if _, err := plan.Publish(); !errors.Is(err, context.Canceled) {
		t.Fatalf("publication error = %v, want cancellation", err)
	}
	if releases != 1 || plan.published {
		t.Fatalf("cancelled publication releases=%d published=%v", releases, plan.published)
	}
	if release := srv.TryPinServingPublication(); release == nil {
		t.Fatal("canceled publication did not release its serving fence")
	} else {
		release()
	}
	if budget.Current() != nil {
		t.Fatal("cancelled publication activated download pacing")
	}
	_, unpaced, err := budget.Select()
	if err != nil {
		t.Fatalf("selection remained fenced after cancellation: %v", err)
	}
	unpaced.Done()
}

func TestPublishGuardReleasesChecksInReverseOrderOnFailure(t *testing.T) {
	guard := NewPublishGuard()
	ctx := WithPublishGuard(context.Background(), guard)
	var released []int
	RegisterPublishCheck(ctx, func() (func(), error) {
		return func() { released = append(released, 1) }, nil
	})
	RegisterPublishCheck(ctx, func() (func(), error) {
		return func() { released = append(released, 2) }, errors.New("publication preflight failed")
	})

	if _, err := guard.PauseAndCheck(); err == nil {
		t.Fatal("failed preflight returned no error")
	}
	if !reflect.DeepEqual(released, []int{2, 1}) {
		t.Fatalf("release order = %v, want [2 1]", released)
	}
}

func TestPublishGuardSuccessfulChecksReleaseOnce(t *testing.T) {
	ctx := context.Background()
	if RegisterPublishCheck(ctx, func() (func(), error) {
		return nil, nil
	}) {
		t.Fatal("registered a check without a publish guard")
	}

	guard := NewPublishGuard()
	ctx = WithPublishGuard(ctx, guard)
	released := 0
	RegisterPublishCheck(ctx, func() (func(), error) {
		return nil, nil
	})
	RegisterPublishCheck(ctx, func() (func(), error) {
		return func() { released++ }, nil
	})
	release, err := guard.PauseAndCheck()
	if err != nil {
		t.Fatalf("preflight failed: %v", err)
	}
	release()
	release()
	if released != 1 {
		t.Fatalf("release callback ran %d times, want once", released)
	}
	if _, err := guard.PauseAndCheck(); err == nil {
		t.Fatal("reused a completed publish guard")
	}
}
