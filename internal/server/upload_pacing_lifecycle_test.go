// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
)

func TestUploadPacingReloadTransitions(t *testing.T) {
	base := func(enabled bool) *config.Config {
		c := config.ProxyTarget("http://127.0.0.1:9001", ":0")
		c.UploadPacing = &config.UploadPacingConfig{Enabled: enabled, RateBytesPerSecond: 1000, BurstBytes: 65536}
		c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT"}
		return c
	}
	for _, tc := range []struct {
		name        string
		enabled     bool
		edit        func(*config.Config)
		publication bool
		waits       bool
	}{
		{"dormant opt-in edit", false, func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"POST"} }, false, false},
		{"timeout-only edit", true, func(c *config.Config) { c.UploadPacing.MaxUploadDuration = config.Duration(3 * time.Hour) }, false, false},
		{"scope change", true, func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"} }, true, false},
		{"disable", true, func(c *config.Config) { c.UploadPacing.Enabled = false }, true, false},
		{"enable", false, func(c *config.Config) { c.UploadPacing.Enabled = true }, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, err := config.NewCandidate(base(tc.enabled))
			if err != nil {
				t.Fatal(err)
			}
			initial := current.Effective
			next, err := initial.Clone()
			if err != nil {
				t.Fatal(err)
			}
			tc.edit(next)
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			manager, err := downloadbudget.NewManager(2, 2)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if tc.enabled {
				pub, err := manager.PreparePublication(context.Background(), uploadPolicy(initial))
				if err != nil {
					t.Fatal(err)
				}
				pub.Commit()
				pub.Release()
			}
			// An unpaced in-flight body on an opted-in route holds its lease;
			// a paced one releases it once selected.
			oldBudget, held, err := manager.SelectTracked()
			if err != nil {
				t.Fatal(err)
			}
			if oldBudget != nil {
				held.Done()
			} else {
				defer held.Done()
			}
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.UploadBudget = manager
			srv.baseCtx = context.Background()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
			plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
			err = plan.PreparePacingPublication()
			defer plan.Abort()
			if tc.waits {
				if err == nil || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("enable did not wait for the in-flight unpaced body: %v", err)
				}
				if manager.Current() != nil {
					t.Fatal("aborted enable changed the serving budget")
				}
				return
			}
			if err != nil {
				t.Fatalf("publication blocked behind an in-flight body: %v", err)
			}
			if got := len(plan.pacingPublications) != 0; got != tc.publication {
				t.Fatalf("publication reserved = %t, want %t", got, tc.publication)
			}
			if oldBudget != nil {
				grant, err := oldBudget.Acquire(ctx, 1)
				if err != nil {
					t.Fatalf("in-flight upload lost its budget: %v", err)
				}
				_ = grant.Settle(1)
			}
		})
	}
}
