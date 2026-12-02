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

// With both directions enabled, an upload-only edit keeps download admission
// open, including while the upload publication drains a newly eligible body.
// A serving change outside upload pacing keeps the download fence.
func TestUploadOnlyEditLeavesDownloadAdmissionOpen(t *testing.T) {
	base := func() *config.Config {
		c := config.ProxyTarget("http://127.0.0.1:9001", ":0")
		c.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1000, BurstBytes: 65536}
		c.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 65536}
		c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT"}
		return c
	}
	readStall := func(c *config.Config) { c.UploadPacing.ReadStallTimeout = config.Duration(5 * time.Second) }
	for _, tc := range []struct {
		name          string
		edit          func(*config.Config)
		wafChanged    bool // the loaded WAF ruleset changed under the same configuration
		drains        bool
		downloadFence bool
		uploadFence   bool
	}{
		{name: "read_stall_timeout edit", edit: readStall, uploadFence: true},
		{name: "route timer override edit", edit: func(c *config.Config) {
			c.Servers[0].Locations[0].UploadMaxDuration = config.Duration(6 * time.Hour)
		}},
		{name: "opt-in edit", edit: func(c *config.Config) {
			c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "PATCH"}
		}, uploadFence: true},
		{name: "opt-in edit held draining", edit: func(c *config.Config) {
			c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "POST"}
			c.UploadPacing.ReadStallTimeout = config.Duration(5 * time.Second)
		}, drains: true},
		{name: "non-upload serving change", edit: func(c *config.Config) { c.Compression.Enabled = config.Bool(false) }, downloadFence: true, uploadFence: true},
		{name: "external input only", edit: func(*config.Config) {}, wafChanged: true, downloadFence: true, uploadFence: true},
		{name: "read_stall_timeout edit with external input", edit: readStall, wafChanged: true, downloadFence: true, uploadFence: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, err := config.NewCandidate(base())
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
			managers := map[string]*downloadbudget.Manager{}
			for name, policy := range map[string]*downloadbudget.Policy{"upload": uploadPolicy(initial), "download": downloadPolicy(initial)} {
				m, err := downloadbudget.NewManager(4, 4)
				if err != nil {
					t.Fatal(err)
				}
				defer m.Close()
				pub, err := m.PreparePublication(context.Background(), policy)
				if err != nil {
					t.Fatal(err)
				}
				pub.Commit()
				pub.Release()
				managers[name] = m
			}
			_, held, err := managers["upload"].SelectScopedWith(nil, newUploadScope(":0", httptest.NewRequest("POST", "http://example.test/upload", nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Done()
			if err := held.Begin(); err != nil {
				t.Fatal(err)
			}
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.UploadBudget, srv.DownloadBudget = managers["upload"], managers["download"]
			srv.baseCtx = context.Background()
			srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, nil, nil, 1))
			srv.loadedAccessFiles = newEmptyLoadedAccessFiles()
			srv.loadedAccessFiles.servingInputsKnown = true
			srv.loadedAccessFiles.poolsUnchanged = true
			srv.loadedAccessFiles.handlerInputs = []LoadedHandlerInput{{Identity: "proxy"}}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			plan := srv.newReloadPlan(ctx, candidate.Raw, candidate, nil)
			plan.ServingChange = ServingChangeAssessment{Evidence: ServingConfigChanged}
			plan.nextAccessFiles = newEmptyLoadedAccessFiles()
			plan.nextAccessFiles.servingInputsKnown = true
			plan.nextAccessFiles.poolsUnchanged = true
			plan.nextAccessFiles.handlerInputs = []LoadedHandlerInput{{Identity: "proxy"}}
			if tc.wafChanged {
				plan.nextAccessFiles.globalWAFDigest = "changed"
			}
			done := make(chan error, 1)
			go func() { done <- plan.PreparePacingPublication() }()
			prepared := false
			defer func() {
				cancel()
				if !prepared {
					<-done
				}
				plan.Abort()
			}()
			if tc.drains {
				time.Sleep(100 * time.Millisecond) // the publication is draining the POST body
			} else if err := <-done; err != nil {
				prepared = true
				t.Fatal(err)
			} else {
				prepared = true
			}
			_, lease, err := managers["download"].SelectTrackedWith(nil)
			if lease != nil {
				lease.Done()
			}
			if fenced := errors.Is(err, downloadbudget.ErrTransition); fenced != tc.downloadFence {
				t.Fatalf("unrelated GET selection err = %v, download fence want %t", err, tc.downloadFence)
			}
			if !tc.drains {
				_, put, err := managers["upload"].SelectScopedWith(nil, newUploadScope(":0", httptest.NewRequest("PUT", "http://example.test/upload", nil)))
				if put != nil {
					put.Done()
				}
				if fenced := errors.Is(err, downloadbudget.ErrTransition); fenced != tc.uploadFence {
					t.Fatalf("opted-in PUT selection err = %v, upload fence want %t", err, tc.uploadFence)
				}
			}
			if tc.drains {
				err := <-done
				prepared = true
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("publication did not hold on the in-flight body: %v", err)
				}
			}
		})
	}
}
