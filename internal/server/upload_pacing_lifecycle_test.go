// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
)

type uploadReadGate struct {
	entered chan struct{}
	release chan struct{}
}

func (b *uploadReadGate) Read(p []byte) (int, error) {
	close(b.entered)
	<-b.release
	p[0] = 'x'
	return 1, nil
}

func (*uploadReadGate) Close() error { return nil }

type uploadTestWriter struct{ *httptest.ResponseRecorder }

func (uploadTestWriter) SetReadDeadline(time.Time) error { return nil }

func TestListenerHoldsUploadLeaseAfterEarlyResponseUntilReadSettles(t *testing.T) {
	for _, variant := range []struct {
		name  string
		paced bool
	}{
		{"paced rebind", true},
		{"unpaced activation", false},
	} {
		t.Run(variant.name, func(t *testing.T) {
			manager, err := downloadbudget.NewManager(4, 4)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := downloadbudget.Policy{Rate: 1000, Burst: 65536}
			prepare := func(ctx context.Context) (*downloadbudget.Publication, error) {
				affected := func(any) bool { return true }
				return manager.PrepareScopedPublication(ctx, &policy, affected, affected)
			}
			if variant.paced {
				pub, err := prepare(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				pub.Commit()
				pub.Release()
			}
			cfg := config.ProxyTarget("http://127.0.0.1:9001", ":0")
			srv := New(cfg, cfg, lifecycle.ComputeFingerprint(cfg), quietLogger(), nil, nil, nil)
			srv.baseCtx = t.Context()
			srv.UploadBudget = manager
			gate := &uploadReadGate{entered: make(chan struct{}), release: make(chan struct{})}
			unblock := sync.OnceFunc(func() { close(gate.release) })
			defer unblock()
			settled := make(chan error, 1)
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !middleware.AdmitUploadPacing(w, r) {
					return
				}
				go func() {
					_, err := r.Body.Read(make([]byte, 2))
					settled <- err
				}()
				select {
				case <-gate.entered:
					w.WriteHeader(http.StatusNoContent)
				case <-time.After(time.Second):
					t.Error("body read did not start")
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			wrapped := middleware.UploadPacing(middleware.UploadPacingOptions{
				Methods: map[string]bool{http.MethodPut: true}, AdmissionTimeout: time.Second, TrackPoolBinding: true,
			})(h)
			srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{":0": wrapped}, nil, 1))
			req := httptest.NewRequest(http.MethodPut, "http://example.test/upload", gate)
			req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
			req.ContentLength = 2
			rec := uploadTestWriter{httptest.NewRecorder()}
			srv.dynamicHandler(":0").ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("early response: %d", rec.Code)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			if pub, err := prepare(ctx); !errors.Is(err, context.DeadlineExceeded) {
				if pub != nil {
					pub.Release()
				}
				t.Fatalf("listener released the lease while still reading: %v", err)
			}
			unblock()
			if err := <-settled; err != nil {
				t.Fatal(err)
			}
			pub, err := prepare(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			pub.Commit()
			pub.Release()
			if variant.paced {
				if got := manager.Current().Snapshot(); got.ChargedBytes != 1 || got.Outstanding != 0 || got.Transfers != 0 {
					t.Fatalf("early response lost body accounting: %+v", got)
				}
			}
		})
	}
}

func TestUploadPacingReloadTransitions(t *testing.T) {
	base := func(enabled bool) *config.Config {
		c := config.ProxyTarget("http://127.0.0.1:9001", ":0")
		c.UploadPacing = &config.UploadPacingConfig{Enabled: enabled, RateBytesPerSecond: 1000, BurstBytes: 65536}
		c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT"}
		return c
	}
	scope := func(method string) any {
		return newPacingRequestScope(":0", httptest.NewRequest(method, "http://example.test/upload", nil))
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
	tuneDownload := func(c *config.Config) { c.DownloadPacing.RateBytesPerSecond++ }
	for _, tc := range []struct {
		name          string
		edit          func(*config.Config)
		wafChanged    bool // the loaded WAF ruleset changed under the same configuration
		drains        bool
		downloadFence bool
		uploadFence   bool
		namedDownload bool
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
		{name: "named download tune", edit: tuneDownload, namedDownload: true},
		{name: "named download tune with external input", edit: tuneDownload, namedDownload: true, wafChanged: true, downloadFence: true, uploadFence: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			if tc.namedDownload {
				cfg.DownloadPacing.Subpools = map[string]config.PacingSubpoolConfig{
					"media": {RateBytesPerSecond: 1000, BurstBytes: 65536},
				}
			}
			current, err := config.NewCandidate(cfg)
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
			_, held, err := managers["upload"].SelectScopedWith(nil, newPacingRequestScope(":0", httptest.NewRequest("POST", "http://example.test/upload", nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Done()
			if err := held.Begin(); err != nil {
				t.Fatal(err)
			}
			_, active, err := managers["upload"].SelectScopedWith(nil, newPacingRequestScope(":0", httptest.NewRequest("PUT", "http://example.test/upload", nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer active.Done()
			if err := active.Begin(); err != nil {
				t.Fatal(err)
			}
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.UploadBudget, srv.DownloadBudget = managers["upload"], managers["download"]
			for _, setup := range []struct {
				target **downloadbudget.SubpoolManager
				policy downloadbudget.Policy
			}{
				{&srv.UploadSubpools, *uploadPolicy(initial)},
				{&srv.DownloadSubpools, *downloadPolicy(initial)},
			} {
				pools, err := downloadbudget.NewSubpoolManager(setup.policy, 4, 4)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(pools.Close)
				*setup.target = pools
			}
			if tc.namedDownload {
				parent, children, _ := downloadPoolConfig(initial)
				if err := srv.DownloadSubpools.Configure(parent, children); err != nil {
					t.Fatal(err)
				}
			}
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
			if tc.namedDownload {
				plan.pacingTuningOnly = PacingTuningOnly(initial, candidate.Effective)
				if !plan.pacingTuningOnly {
					t.Fatal("named parent rate edit was not classified as tuning")
				}
			}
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
			_, lease, err := managers["download"].SelectScopedWith(nil, newPacingRequestScope(":0", httptest.NewRequest("GET", "http://example.test/", nil)))
			if lease != nil {
				lease.Done()
			}
			if fenced := errors.Is(err, downloadbudget.ErrTransition); fenced != tc.downloadFence {
				t.Fatalf("unrelated GET selection err = %v, download fence want %t", err, tc.downloadFence)
			}
			if !tc.drains {
				method := "PUT"
				if tc.name == "opt-in edit" {
					method = "PATCH"
				}
				_, put, err := managers["upload"].SelectScopedWith(nil, newPacingRequestScope(":0", httptest.NewRequest(method, "http://example.test/upload", nil)))
				if put != nil {
					put.Done()
				}
				if fenced := errors.Is(err, downloadbudget.ErrTransition); fenced != tc.uploadFence {
					t.Fatalf("opted-in %s selection err = %v, upload fence want %t", method, err, tc.uploadFence)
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
