// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"net/http/httptest"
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
	scope := func(method string) any {
		return newUploadScope(":0", httptest.NewRequest(method, "http://example.test/upload", nil))
	}
	addPost := func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"} }
	for _, tc := range []struct {
		name        string
		enabled     bool
		edit        func(*config.Config)
		inflight    string // method of an in-flight unpaced upload
		begun       bool   // whether it has started reading its body
		publication bool
		waits       bool // drains the in-flight body until reload_timeout
		revoked     bool // the unbegun in-flight upload is refused on Begin
		fenced      string
	}{
		{name: "dormant opt-in edit", edit: func(c *config.Config) { c.Servers[0].Locations[0].UploadPacingMethods = []string{"POST"} }, inflight: "POST", begun: true},
		{name: "timeout-only edit", enabled: true, edit: func(c *config.Config) { c.UploadPacing.MaxUploadDuration = config.Duration(3 * time.Hour) }, inflight: "POST", begun: true, publication: true, fenced: "PUT"},
		{name: "scope change drains newly eligible body", enabled: true, edit: addPost, inflight: "POST", begun: true, publication: true, waits: true},
		{name: "scope change refuses unbegun body", enabled: true, edit: addPost, inflight: "POST", publication: true, revoked: true, fenced: "POST"},
		{name: "scope change ignores other methods", enabled: true, edit: addPost, inflight: "PATCH", begun: true, publication: true, fenced: "POST"},
		{name: "mixed rate and scope change", enabled: true, edit: func(c *config.Config) { addPost(c); c.UploadPacing.RateBytesPerSecond = 2000 }, inflight: "POST", begun: true, publication: true, waits: true},
		{name: "disable", enabled: true, edit: func(c *config.Config) { c.UploadPacing.Enabled = false }, inflight: "POST", begun: true, publication: true, fenced: "PUT"},
		{name: "enable drains opted-in body", edit: func(c *config.Config) { c.UploadPacing.Enabled = true }, inflight: "PUT", begun: true, publication: true, waits: true},
		{name: "combined enable and opt-in", edit: func(c *config.Config) { c.UploadPacing.Enabled = true; addPost(c) }, inflight: "POST", begun: true, publication: true, waits: true},
		{name: "enable ignores unrelated body", edit: func(c *config.Config) { c.UploadPacing.Enabled = true }, inflight: "POST", begun: true, publication: true, fenced: "PUT"},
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
			// In-flight unpaced uploads hold a scoped lease for their body
			// phase; paced uploads release theirs once selected.
			_, held, err := manager.SelectScopedWith(nil, scope(tc.inflight))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Done()
			if tc.begun {
				if err := held.Begin(); err != nil {
					t.Fatal(err)
				}
			}
			before := manager.Current()
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.UploadBudget = manager
			srv.baseCtx = context.Background()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
			plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
			err = plan.PreparePacingPublication()
			if tc.waits {
				plan.Abort()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("publication did not drain the in-flight body: %v", err)
				}
				if manager.Current() != before {
					t.Fatal("rolled-back publication changed the serving budget")
				}
				// The fence lifts on rollback.
				_, lease, err := manager.SelectScopedWith(nil, scope(tc.inflight))
				if err != nil {
					t.Fatalf("fence survived rollback: %v", err)
				}
				lease.Done()
				return
			}
			defer plan.Abort()
			if err != nil {
				t.Fatalf("publication blocked behind an in-flight body: %v", err)
			}
			if got := len(plan.pacingPublications) != 0; got != tc.publication {
				t.Fatalf("publication reserved = %t, want %t", got, tc.publication)
			}
			if tc.fenced != "" {
				if _, _, err := manager.SelectScopedWith(nil, scope(tc.fenced)); !errors.Is(err, downloadbudget.ErrTransition) {
					t.Fatalf("%s upload in scope was not fenced: %v", tc.fenced, err)
				}
				_, lease, err := manager.SelectScopedWith(nil, scope("GET"))
				if err != nil {
					t.Fatalf("out-of-scope request was fenced: %v", err)
				}
				lease.Done()
			}
			for _, pub := range plan.pacingPublications {
				pub.Commit()
			}
			if err := held.Begin(); tc.revoked != errors.Is(err, downloadbudget.ErrTransition) {
				t.Fatalf("Begin after publication = %v, revoked want %t", err, tc.revoked)
			}
		})
	}
}
