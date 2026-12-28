// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
	"jul/internal/redact"
	"jul/internal/upstream"
)

// BenchmarkPacingRequestSelection compares the listener boundary independently
// of router, transport and upstream work.
func BenchmarkPacingRequestSelection(b *testing.B) {
	const addr = ":0"
	for _, mode := range []string{"legacy", "disabled", "flat", "named"} {
		b.Run(mode, func(b *testing.B) {
			cfg := config.ProxyTarget("http://127.0.0.1:9001", addr)
			s := New(cfg, cfg, lifecycle.Fingerprint{}, discardLogger(), nil, nil, nil)
			tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(tracker.Close)
			s.DownloadBudget = tracker
			if mode != "legacy" {
				policy := downloadbudget.Policy{Rate: 8_000_000, Burst: downloadbudget.MaxChunk}
				pools, err := downloadbudget.NewSubpoolManager(policy, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(pools.Close)
				s.DownloadSubpools = pools
				if mode == "named" {
					if err := pools.ConfigureWithLending(policy, []downloadbudget.SubpoolPolicy{
						{Name: "bulk", Policy: policy, ReservedRateBytesPerSecond: policy.Rate},
					}, true); err != nil {
						b.Fatal(err)
					}
				}
				if mode != "disabled" {
					pacer, err := pools.SelectGlobal()
					if mode == "named" {
						pacer, err = pools.Select("bulk")
					}
					if err != nil {
						b.Fatal(err)
					}
					s.handlers.Store(s.newGeneration(map[string]http.Handler{addr: middleware.RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
						grant, err := pacer.PacingAcquire(r.Context(), 1)
						if err != nil {
							b.Error(err)
							return
						}
						if err := grant.Settle(1); err != nil {
							b.Error(err)
						}
					}))}, nil, 1))
				}
			}
			if s.handlers.Load() == nil {
				s.handlers.Store(s.newGeneration(map[string]http.Handler{addr: middleware.RequestID()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))}, nil, 1))
			}
			handler := s.listenerHandler(addr, nil)
			req := httptest.NewRequest(http.MethodGet, "/bulk", nil)
			req.Header.Set(middleware.HeaderRequestID, "qualification-req")
			w := httptest.NewRecorder()
			b.ReportAllocs()
			for b.Loop() {
				handler.ServeHTTP(w, req)
			}
		})
	}
}

func TestPacingStartupAbortsPreparedHandlersOnPublicationFailure(t *testing.T) {
	for _, fail := range []string{"manager unavailable", "pacing subpools", "pacing: download"} {
		t.Run(fail, func(t *testing.T) {
			cfg := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
			policy := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
			pools, err := downloadbudget.NewSubpoolManager(policy, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
			if err != nil {
				t.Fatal(err)
			}
			defer pools.Close()
			aborted := false
			s := &Server{
				cfg: cfg, DownloadSubpools: pools,
				factory: func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
					return nil, 0, nil, func() { aborted = true }, nil
				},
			}
			if fail != "manager unavailable" {
				tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
				if err != nil {
					t.Fatal(err)
				}
				defer tracker.Close()
				s.DownloadBudget = tracker
				if fail == "pacing subpools" {
					pools.Close()
				} else {
					tracker.Close()
				}
			}
			err = s.Run(context.Background(), nil, redact.State{})
			if err == nil || !aborted || !strings.Contains(err.Error(), fail) {
				t.Fatalf("startup error=%v aborted=%t, want %q and abort", err, aborted, fail)
			}
		})
	}
}

func TestPacingReloadRejectsUnavailablePublicationWithoutLeakingFence(t *testing.T) {
	for _, fail := range []string{"prepare download pacing publication", "prepare download subpool publication"} {
		t.Run(fail, func(t *testing.T) {
			initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
			candidate := *initial
			parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
			candidate.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
			pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
			if err != nil {
				t.Fatal(err)
			}
			defer pools.Close()
			tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
			if err != nil {
				t.Fatal(err)
			}
			defer tracker.Close()
			var blocked *downloadbudget.SubpoolConfiguration
			if fail == "prepare download pacing publication" {
				tracker.Close()
			} else {
				blocked, err = pools.PrepareConfiguration(parent, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer blocked.Release()
			}
			s := &Server{cfg: initial, DownloadSubpools: pools, DownloadBudget: tracker}
			plan := &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: &candidate}, ctx: context.Background()}
			if err := plan.PreparePacingPublication(); err == nil || !strings.Contains(err.Error(), fail) {
				t.Fatalf("reload error=%v, want %s", err, fail)
			}
			if blocked != nil {
				blocked.Release()
				if err := plan.PreparePacingPublication(); err != nil {
					t.Fatalf("retry still fenced: %v", err)
				}
				releasePacingPublications(plan.pacingPublications)
				releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
			}
		})
	}
}

func TestDisabledPacingCanRestoreSavedDefinitionWhilePoolRetires(t *testing.T) {
	initial := cfgWithReturn(":0", http.StatusNoContent)
	parent := downloadbudget.Policy{Rate: 100_000, Burst: downloadbudget.MaxChunk}
	initial.DownloadPacing = &config.DownloadPacingConfig{RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	pools, err := downloadbudget.NewSubpoolManager(parent, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	if err := pools.Configure(parent, []downloadbudget.SubpoolPolicy{{Name: "media", Policy: parent}}); err != nil {
		t.Fatal(err)
	}
	pool, err := pools.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	held, err := pool.ReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if err := pools.Configure(parent, nil); err != nil {
		t.Fatal(err)
	}
	if got := pools.RetiringNames(); len(got) != 1 || got[0] != "media" {
		t.Fatalf("test did not retain the retiring pool: %v", got)
	}
	tracker, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracker.Close)
	s := &Server{cfg: initial, DownloadBudget: tracker, DownloadSubpools: pools}
	prepare := func(enabled bool) error {
		candidate, err := initial.Clone()
		if err != nil {
			t.Fatal(err)
		}
		candidate.DownloadPacing.Enabled = enabled
		candidate.DownloadPacing.Subpools = map[string]config.PacingSubpoolConfig{
			"media": {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst},
		}
		plan := &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: candidate}, ctx: t.Context()}
		defer plan.Abort()
		return plan.PreparePacingPublication()
	}
	if err := prepare(false); err != nil {
		t.Fatalf("disabled saved definition should not instantiate the retiring pool: %v", err)
	}
	var retiring *downloadbudget.RetiringPoolError
	if err := prepare(true); !errors.As(err, &retiring) || retiring.Name != "media" {
		t.Fatalf("enabled candidate did not report the retiring pool: %v", err)
	}
	held.Release()
	if err := prepare(true); err != nil {
		t.Fatalf("enable was still blocked after retirement: %v", err)
	}
}

func TestDownloadSubpoolBindingPublicationIsRouteLocalAndAtomic(t *testing.T) {
	initial := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	initial.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
	}
	initial.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
			"safe": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}

	initial.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	safe := initial.Servers[0].Locations[0]
	safe.Match = config.MatchConfig{Type: "exact", Path: "/safe"}
	safe.DownloadPacingSubpool = "safe"
	safe.UploadPacingMethods = []string{http.MethodPost}
	initial.Servers[0].Locations = append(initial.Servers[0].Locations, safe)

	candidate := *initial
	candidate.DownloadPacing = func() *config.DownloadPacingConfig {
		policy := *initial.DownloadPacing
		policy.LendUnusedCapacity = true
		policy.Subpools = map[string]config.PacingSubpoolConfig{
			"replacement": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
			"safe":        {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
		}
		return &policy
	}()
	candidate.Servers = append([]config.ServerConfig(nil), initial.Servers...)
	candidate.Servers[0].Locations = append([]config.LocationConfig(nil), initial.Servers[0].Locations...)
	candidate.Servers[0].Locations[0].DownloadPacingSubpool = "replacement"

	tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	children := []downloadbudget.SubpoolPolicy{
		{Name: "bulk", Policy: downloadbudget.Policy{Rate: 500_000, Burst: downloadbudget.MaxChunk}},
		{Name: "safe", Policy: downloadbudget.Policy{Rate: 500_000, Burst: downloadbudget.MaxChunk}},
	}
	pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	if err := pools.Configure(parent, children); err != nil {
		t.Fatal(err)
	}
	s := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
	s.DownloadBudget, s.DownloadSubpools = tracker, pools
	s.UploadBudget, err = downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.UploadBudget.Close)
	s.UploadSubpools, err = downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.UploadSubpools.Close)
	addr := initial.Servers[0].Listen
	s.handlers.Store(s.newGeneration(map[string]http.Handler{addr: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selected, ok := downloadbudget.UploadSelectionFromContext(r.Context())
		if !ok || selected.Err != nil {
			http.Error(w, "upload selection refused", http.StatusServiceUnavailable)
			return
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != "upload during rebind" {
			t.Errorf("invalid upload body %q: %v", body, err)
		}
		w.WriteHeader(http.StatusNoContent)
	})}, nil, 1))
	s.loadedAccessFiles = newEmptyLoadedAccessFiles()
	s.loadedAccessFiles.servingInputsKnown = true
	s.loadedAccessFiles.handlerInputs = make([]LoadedHandlerInput, len(initial.Servers[0].Locations))
	preparedInputs := *s.loadedAccessFiles
	preparedInputs.poolsUnchanged = true
	plan := &ReloadPlan{
		s: s, Candidate: &config.Candidate{Effective: &candidate, Raw: &candidate},
		ctx: context.Background(), nextAccessFiles: &preparedInputs,
	}

	affectedReq, _ := http.NewRequest(http.MethodGet, "http://example.test/target", nil)
	_, affectedLease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, affectedReq))
	if err != nil {
		t.Fatal(err)
	}
	_, activeLease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, affectedReq))
	if err != nil {
		t.Fatal(err)
	}
	defer activeLease.Done()
	if err := activeLease.Begin(); err != nil {
		t.Fatal(err)
	}
	safeReq, _ := http.NewRequest(http.MethodGet, "http://example.test/safe", nil)
	_, safeLease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, safeReq))
	if err != nil {
		t.Fatal(err)
	}
	defer safeLease.Done()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	plan.ctx = ctx
	prepared := make(chan error, 1)
	go func() { prepared <- plan.PreparePacingPublication() }()
	for {
		_, lease, selectErr := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, affectedReq))
		if lease != nil {
			lease.Done()
		}
		if errors.Is(selectErr, downloadbudget.ErrTransition) {
			break
		}
		select {
		case err := <-prepared:
			t.Fatalf("publication bypassed the active transfer: %v", err)
		case <-ctx.Done():
			t.Fatal("publication never fenced the affected route")
		case <-time.After(time.Millisecond):
		}
	}
	if _, lease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, safeReq)); err != nil {
		t.Fatalf("unaffected route was fenced while the active transfer drained: %v", err)
	} else {
		lease.Done()
	}
	upload := httptest.NewRequest(http.MethodPost, "http://example.test/safe", strings.NewReader("upload during rebind"))
	recorder := httptest.NewRecorder()
	s.listenerHandler(addr, nil).ServeHTTP(recorder, upload)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("download-only rebind refused an unrelated flat upload: %d %s", recorder.Code, recorder.Body)
	}
	activeLease.Done()
	if err := <-prepared; err != nil {
		t.Fatal(err)
	}
	if err := affectedLease.Begin(); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("old binding began during candidate publication: %v", err)
	}
	affectedLease.Done()
	if err := safeLease.Begin(); err != nil {
		t.Fatalf("unaffected route was fenced: %v", err)
	}
	if _, err := pools.Select("replacement"); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("candidate membership visible before publish: %v", err)
	}
	if _, _, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, affectedReq)); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("changed route was not fenced: %v", err)
	}
	if _, lease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(addr, safeReq)); err != nil {
		t.Fatalf("unaffected route selection failed: %v", err)
	} else {
		lease.Done()
	}

	published := false
	callbackVisible := false
	commitPacingPublications(plan.pacingPublications, func() {
		commitSubpoolConfigurations(plan.pacingSubpoolPublications, func() {
			if _, err := pools.Select("replacement"); !errors.Is(err, downloadbudget.ErrTransition) {
				callbackVisible = true
			}
			published = true
		})
	})
	releasePacingPublications(plan.pacingPublications)
	releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	if !published {
		t.Fatal("generation publish callback was not run")
	}
	if callbackVisible {
		t.Fatal("candidate membership was visible before the generation swap")
	}
	if _, err := pools.Select("replacement"); err != nil {
		t.Fatalf("new child unavailable after publish: %v", err)
	}
	if _, err := pools.Select("bulk"); !errors.Is(err, downloadbudget.ErrUnknownSubpool) {
		t.Fatalf("old child still selectable after publish: %v", err)
	}
}

func TestFlatUploadPublicationDoesNotDrainPacedBody(t *testing.T) {
	t.Run("matcher edit", func(t *testing.T) { testFlatUploadPublicationDoesNotDrainPacedBody(t, false) })
	t.Run("disable and re-enable", func(t *testing.T) { testFlatUploadPublicationDoesNotDrainPacedBody(t, true) })
}

func testFlatUploadPublicationDoesNotDrainPacedBody(t *testing.T, reenable bool) {
	before := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	before.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
	}
	before.Servers[0].Locations[0].UploadPacingMethods = []string{http.MethodPost}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].Match.Methods = []string{http.MethodPost}
	tracker, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	parent, _, _ := uploadPoolConfig(before)
	pools, err := downloadbudget.NewSubpoolManager(parent, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	scope := newPacingRequestScope(":0", httptest.NewRequest(http.MethodPost, "http://example.test/", strings.NewReader("body")))
	_, held, err := tracker.SelectScopedWith(nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Done()
	if err := held.BeginGlobalUpload(); err != nil {
		t.Fatal(err)
	}
	srv := &Server{cfg: before, UploadBudget: tracker, UploadSubpools: pools}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if reenable {
		_, pending, err := tracker.SelectScopedWith(nil, scope)
		if err != nil {
			t.Fatal(err)
		}
		defer pending.Done()
		disabled, err := before.Clone()
		if err != nil {
			t.Fatal(err)
		}
		disabled.UploadPacing.Enabled = false
		disable := &ReloadPlan{s: srv, ctx: ctx, Candidate: &config.Candidate{Effective: disabled}}
		if err := disable.PreparePacingPublication(); err != nil {
			t.Fatalf("disable waited for the paced body: %v", err)
		}
		for _, p := range disable.pacingPublications {
			p.Commit()
		}
		for _, p := range disable.pacingSubpoolPublications {
			p.CommitWith(nil)
		}
		releasePacingPublications(disable.pacingPublications)
		releaseSubpoolConfigurations(disable.pacingSubpoolPublications)
		if err := pending.Check(); !errors.Is(err, downloadbudget.ErrTransition) {
			t.Fatalf("disable did not revoke the unstarted upload: %v", err)
		}
		srv.cfg = disabled
		_, unpaced, err := tracker.SelectScopedWith(nil, scope)
		if err != nil {
			t.Fatal(err)
		}
		defer unpaced.Done()
		if err := unpaced.Begin(); err != nil {
			t.Fatal(err)
		}
		short, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
		blocked := &ReloadPlan{s: srv, ctx: short, Candidate: &config.Candidate{Effective: after}}
		err = blocked.PreparePacingPublication()
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			blocked.Abort()
			t.Fatalf("re-enable did not wait for the newly eligible body: %v", err)
		}
		unpaced.Done()
	}
	plan := &ReloadPlan{s: srv, ctx: ctx, Candidate: &config.Candidate{Effective: after}}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatalf("flat upload publication waited for a body on the same parent: %v", err)
	}
	defer releasePacingPublications(plan.pacingPublications)
	defer releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	if _, lease, err := tracker.SelectScopedWith(nil, scope); !errors.Is(err, downloadbudget.ErrScopedTransition) {
		if lease != nil {
			lease.Done()
		}
		t.Fatalf("matcher change did not fence new POSTs: %v", err)
	}
}

func TestUploadSubpoolBindingPublicationFencesOnlyChangedEligibleMethod(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
	regional := config.PacingSubpoolConfig{
		RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, ReservedRateBytesPerSecond: 500_000,
	}
	initial.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{"old": regional, "replacement": regional},
	}
	initial.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
	}
	direct := &initial.Servers[0].Locations[0]
	direct.UploadPacingMethods = []string{http.MethodPut}
	named := *direct
	named.Match = config.MatchConfig{Type: "exact", Path: "/named"}
	initial.Servers[0].Locations = append(initial.Servers[0].Locations, named)

	toggle := *initial
	settings := *initial.UploadPacing
	settings.LendUnusedCapacity = true
	toggle.UploadPacing = &settings
	if !PacingTuningOnly(initial, &toggle) {
		t.Fatal("upload lending toggle unexpectedly changed serving scope")
	}
	settings.RateBytesPerSecond++
	if PacingTuningOnly(initial, &toggle) {
		t.Fatal("mixed parent policy and lending changes were treated as tuning only")
	}

	candidate := *initial
	candidate.Servers = append([]config.ServerConfig(nil), initial.Servers...)
	candidate.Servers[0].Locations = append([]config.LocationConfig(nil), initial.Servers[0].Locations...)
	candidate.Servers[0].Locations[1].UploadPacingSubpool = "replacement"

	tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	parent, children, lend := uploadPoolConfig(initial)
	pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	if err := pools.ConfigureWithLending(parent, children, lend); err != nil {
		t.Fatal(err)
	}
	downloadTracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	defer downloadTracker.Close()
	loaded := &LoadedAccessFiles{handlerInputs: make([]LoadedHandlerInput, len(initial.Servers[0].Locations))}
	s := &Server{
		cfg: initial, rawCfg: initial, loadedAccessFiles: loaded,
		UploadBudget: tracker, UploadSubpools: pools, DownloadBudget: downloadTracker,
	}
	s.handlers.Store(&handlerGen{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	plan := &ReloadPlan{
		s: s, Candidate: &config.Candidate{Raw: &candidate, Effective: &candidate},
		ctx: ctx, nextAccessFiles: loaded,
	}
	if !plan.pacingInputsUnchanged() {
		t.Fatal("test did not establish unchanged external and route identity inputs")
	}
	selectUpload := func(path, method string) (*downloadbudget.UnpacedLease, error) {
		req := httptest.NewRequest(method, "http://example.test"+path, nil)
		_, lease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(initial.Servers[0].Listen, req))
		return lease, err
	}
	active, err := selectUpload("/named", http.MethodPut)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Done()
	if err := active.Begin(); err != nil {
		t.Fatal(err)
	}
	prepared := make(chan error, 1)
	go func() { prepared <- plan.PreparePacingPublication() }()
	for {
		lease, err := selectUpload("/named", http.MethodPut)
		if lease != nil {
			lease.Done()
		}
		if errors.Is(err, downloadbudget.ErrTransition) {
			break
		}
		select {
		case err := <-prepared:
			t.Fatalf("publication bypassed the active upload: %v", err)
		case <-ctx.Done():
			t.Fatal("publication never fenced the affected upload")
		case <-time.After(time.Millisecond):
		}
	}
	otherMethod, err := selectUpload("/named", http.MethodPost)
	if err != nil {
		t.Fatalf("upload with unaffected method was fenced: %v", err)
	}
	otherMethod.Done()
	for _, method := range []string{http.MethodGet, http.MethodOptions} {
		req := httptest.NewRequest(method, "http://example.test/named", nil)
		_, lease, err := downloadTracker.SelectScopedWith(nil, newPacingRequestScope(initial.Servers[0].Listen, req))
		if err != nil {
			t.Fatalf("upload binding edit fenced unrelated download-side %s: %v", method, err)
		}
		lease.Done()
	}
	active.Done()
	if err := <-prepared; err != nil {
		t.Fatal(err)
	}
	defer releasePacingPublications(plan.pacingPublications)
	defer releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	for _, tc := range []struct {
		path, method, listen string
		err                  error
	}{
		{"/named", http.MethodPut, initial.Servers[0].Listen, downloadbudget.ErrTransition},
		{"/named", http.MethodPost, initial.Servers[0].Listen, nil},
		{"/direct", http.MethodPut, initial.Servers[0].Listen, nil},
		{"/named", http.MethodPut, "127.0.0.1:8081", nil},
	} {
		req := httptest.NewRequest(tc.method, "http://example.test"+tc.path, nil)
		_, lease, err := tracker.SelectScopedWith(nil, newPacingRequestScope(tc.listen, req))
		if lease != nil {
			lease.Done()
		}
		if !errors.Is(err, tc.err) {
			t.Errorf("%s %s on %s: selection error = %v, want %v", tc.method, tc.path, tc.listen, err, tc.err)
		}
	}
}

func TestPacingPublicationKeepsLastParentPolicyForPinnedTransfers(t *testing.T) {
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	children := map[string]config.PacingSubpoolConfig{
		"bulk": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
	}
	initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, Subpools: children}
	initial.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, Subpools: children}
	download, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	defer download.Close()
	upload, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Close()
	s := &Server{cfg: initial, DownloadSubpools: download, UploadSubpools: upload}
	var slots []*downloadbudget.SubpoolTransferSlot
	for _, dir := range s.pacingDirections() {
		policy, children, lend := dir.poolConfig(initial)
		if err := dir.pools.ConfigureWithLending(policy, children, lend); err != nil {
			t.Fatal(err)
		}
		pool, err := dir.pools.Select("bulk")
		if err != nil {
			t.Fatal(err)
		}
		slot, err := pool.ReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
		slots = append(slots, slot)
	}
	candidate := *initial
	candidate.DownloadPacing = &config.DownloadPacingConfig{RateBytesPerSecond: 1, BurstBytes: downloadbudget.MaxChunk}
	candidate.UploadPacing = &config.UploadPacingConfig{RateBytesPerSecond: 2, BurstBytes: downloadbudget.MaxChunk}
	plan := &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: &candidate}, ctx: context.Background()}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatal(err)
	}
	commitSubpoolConfigurations(plan.pacingSubpoolPublications, func() {})
	releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	for _, dir := range s.pacingDirections() {
		if got := dir.pools.Snapshot().Policy; got != parent {
			t.Fatalf("%s parent changed for a pinned transfer: %+v", dir.name, got)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, slot := range slots {
		grant, err := slot.AcquireAtLeast(ctx, 1024, 1024)
		if err != nil {
			t.Fatal(err)
		}
		if err := grant.Settle(1024); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPacingPublicationAdmitsOwnerWhileFlatTransfersDrain(t *testing.T) {
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
	initial.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	initial.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	children := map[string]config.PacingSubpoolConfig{
		"owner": {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, ReservedRateBytesPerSecond: parent.Rate},
	}
	candidate := *initial
	candidateDownload, candidateUpload := *initial.DownloadPacing, *initial.UploadPacing
	candidateDownload.Subpools, candidateDownload.LendUnusedCapacity = children, true
	candidateUpload.Subpools, candidateUpload.LendUnusedCapacity = children, true
	candidate.DownloadPacing, candidate.UploadPacing = &candidateDownload, &candidateUpload

	newPools := func() *downloadbudget.SubpoolManager {
		pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pools.Close)
		return pools
	}
	s := &Server{cfg: initial, DownloadSubpools: newPools(), UploadSubpools: newPools()}
	held := make(map[string]downloadbudget.PacingTransferSlot)
	for _, dir := range s.pacingDirections() {
		flat, err := dir.pools.SelectGlobal()
		if err != nil {
			t.Fatal(err)
		}
		for range downloadbudget.MaxWaiters {
			slot, err := flat.PacingReserveTransfer()
			if err != nil {
				t.Fatalf("%s: fill flat slots: %v", dir.name, err)
			}
			defer slot.Release()
			held[dir.name] = slot
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	plan := &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: &candidate}, ctx: ctx}
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatal(err)
	}
	commitSubpoolConfigurations(plan.pacingSubpoolPublications, func() {})
	releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	for _, dir := range s.pacingDirections() {
		if got := dir.pools.Snapshot(); got.Transfers != downloadbudget.MaxWaiters || got.Outstanding != 0 || got.AvailableBytes != parent.Burst {
			t.Fatalf("%s: publication did not preserve existing transfers: %+v", dir.name, got)
		}
		shared, err := dir.pools.ReserveTransfer()
		if err != nil {
			t.Fatalf("%s: direct-global first-source transfer refused: %v", dir.name, err)
		}
		defer shared.Release()
		owner, err := dir.pools.Select("owner")
		if err != nil {
			t.Fatal(err)
		}
		slot, err := owner.PacingReserveTransfer()
		if err != nil {
			t.Fatalf("%s: owner refused after publication: %v", dir.name, err)
		}
		defer slot.Release()
		if second, err := owner.ReserveTransfer(); !errors.Is(err, downloadbudget.ErrQueueFull) {
			if second != nil {
				second.Release()
			}
			t.Fatalf("%s: owner obtained a second protected slot: %v", dir.name, err)
		}
		for _, admitted := range []downloadbudget.PacingTransferSlot{slot, held[dir.name]} {
			grant, err := admitted.Acquire(ctx, 1)
			if err != nil {
				t.Fatalf("%s: admitted transfer could not obtain credit: %v", dir.name, err)
			}
			if err := grant.Settle(1); err != nil {
				t.Fatal(err)
			}
		}
		if got := dir.pools.Snapshot(); got.ChargedBytes != 2 || got.Outstanding != 0 {
			t.Fatalf("%s: parent failed to account for both transfers: %+v", dir.name, got)
		}
	}
}

func TestPacingPublicationProtectsGrantRoomAcrossDirections(t *testing.T) {
	const limit = 4
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
	download := config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	upload := config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	initial.DownloadPacing, initial.UploadPacing = &download, &upload
	candidate := *initial
	nextDownload, nextUpload := download, upload
	owner := map[string]config.PacingSubpoolConfig{
		"owner": {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, ReservedRateBytesPerSecond: parent.Rate},
	}
	nextDownload.Subpools, nextDownload.LendUnusedCapacity = owner, true
	nextUpload.Subpools, nextUpload.LendUnusedCapacity = owner, true
	candidate.DownloadPacing, candidate.UploadPacing = &nextDownload, &nextUpload
	newPools := func() *downloadbudget.SubpoolManager {
		pools, err := downloadbudget.NewSubpoolManager(parent, limit, limit)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pools.Close)
		return pools
	}
	s := &Server{cfg: initial, DownloadSubpools: newPools(), UploadSubpools: newPools()}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	acquire := func(pools *downloadbudget.SubpoolManager, name string) downloadbudget.PacingGrant {
		t.Helper()
		var pacer downloadbudget.PacingBudget
		var err error
		if name == "" {
			pacer, err = pools.SelectGlobal()
		} else {
			pacer, err = pools.Select(name)
		}
		if err != nil {
			t.Fatal(err)
		}
		grant, err := pacer.PacingAcquire(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	for _, dir := range s.pacingDirections() {
		for range limit - 1 {
			held := acquire(dir.pools, "")
			t.Cleanup(func() { _ = held.Settle(0) })
		}
	}
	lastDownload := acquire(s.DownloadSubpools, "")
	newPlan := func() *ReloadPlan {
		return &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: &candidate}, ctx: ctx}
	}
	rejected := newPlan()
	if err := rejected.PreparePacingPublication(); !errors.Is(err, downloadbudget.ErrGrantHeadroom) {
		rejected.Abort()
		t.Fatalf("saturated download publication: %v", err)
	}
	for _, dir := range s.pacingDirections() {
		if dir.pools.LendingEnabled() {
			t.Fatalf("%s: partial activation after refusal", dir.name)
		}
	}
	// Failed download preparation must release the upload direction's staged guard.
	lastUpload := acquire(s.UploadSubpools, "")
	for _, grant := range []downloadbudget.PacingGrant{lastDownload, lastUpload} {
		if err := grant.Settle(0); err != nil {
			t.Fatal(err)
		}
	}
	plan := newPlan()
	if err := plan.PreparePacingPublication(); err != nil {
		t.Fatal(err)
	}
	commitSubpoolConfigurations(plan.pacingSubpoolPublications, func() {})
	releaseSubpoolConfigurations(plan.pacingSubpoolPublications)
	for _, dir := range s.pacingDirections() {
		if !dir.pools.LendingEnabled() {
			t.Fatalf("%s: selected policy did not become active", dir.name)
		}
		grant := acquire(dir.pools, "owner")
		if got := dir.pools.Snapshot().Outstanding; got != limit {
			t.Fatalf("%s: got %d outstanding grants, want %d with legacy grants retained", dir.name, got, limit)
		}
		if err := grant.Settle(1); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDownloadSubpoolPolicyTuningPreservesIdentityWithoutFencing(t *testing.T) {
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	initialPolicy := downloadbudget.Policy{Rate: 500_000, Burst: downloadbudget.MaxChunk}
	pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	if err := pools.Configure(parent, []downloadbudget.SubpoolPolicy{{Name: "bulk", Policy: initialPolicy}}); err != nil {
		t.Fatal(err)
	}
	initial, err := pools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}

	nextPolicy := downloadbudget.Policy{Rate: 600_000, Burst: downloadbudget.MaxChunk}
	prepared, err := pools.PrepareConfiguration(parent, []downloadbudget.SubpoolPolicy{{Name: "bulk", Policy: nextPolicy}})
	if err != nil {
		t.Fatal(err)
	}
	if selected, err := pools.Select("bulk"); err != nil || selected != initial {
		prepared.Release()
		t.Fatalf("rate-only staging fenced or replaced the live pool: pool=%p err=%v", selected, err)
	}
	prepared.CommitWith(nil)
	prepared.Release()

	updated, err := pools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	if updated != initial || updated.Snapshot().Policy != nextPolicy {
		t.Fatalf("tuning changed pool identity or failed to publish policy: same=%t policy=%+v",
			updated == initial, updated.Snapshot().Policy)
	}
}
