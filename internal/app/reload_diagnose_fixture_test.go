// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build console

package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jul/internal/admin"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/server"
	"jul/internal/upstream"
)

// TestReloadDiagnoseFixture serves the production data plane and embedded
// Console over loopback. Only the test binary can inject these phase faults.
func TestReloadDiagnoseFixture(t *testing.T) {
	dir := os.Getenv("JUL_RELOAD_DIAGNOSE_FIXTURE")
	if dir == "" {
		t.Skip("started by the real-server Playwright fixture")
	}
	path := filepath.Join(dir, "server.toml")
	source := config.NewTOMLSource(path)
	raw, err := source.Load()
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := config.NewCandidate(raw)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	go func() {
		defer cancel()
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err == nil {
			close(release)
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
	}()

	factory, cleanup := minimalFactory(t)
	defer cleanup()
	preparing := make(chan struct{})
	fingerprint := lifecycle.ComputeFingerprint(candidate.Effective)
	srv := server.New(candidate.Effective, candidate.Raw, fingerprint, factory.Log,
		func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
			switch cfg.Servers[0].Locations[0].Return {
			case http.StatusNonAuthoritativeInfo:
				return nil, 0, nil, nil, errors.New("fixture pre-publication failure")
			case http.StatusAccepted:
				close(preparing)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, 0, nil, nil, ctx.Err()
				}
			}
			return factory.Prepare(ctx, cfg)
		}, source, nil)
	srv.OnReloaded = func(cfg *config.Config) (error, error) {
		if cfg.Servers[0].Locations[0].Return == http.StatusCreated {
			return nil, errors.New("fixture post-publication stream failure")
		}
		return nil, nil
	}
	ready := make(chan struct{})
	srv.OnInitialGenerationReady = func() { close(ready) }
	reloads := make(chan server.ReloadRequest)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Run(ctx, reloads, candidate.Redaction); err != nil {
			t.Error(err)
		}
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-ready:
	case <-done:
		t.Fatal("data plane exited before becoming ready")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	clock := newFakeClock(time.Now())
	coordinator := &ConfigApplyCoordinator{
		BaseCtx: ctx, Path: path, LiveSnapshot: srv.LiveSnapshot,
		Preflight:      &Preflight{BuildHandlers: factory.Build, Stream: factory.RT.Stream, StartupFP: fingerprint},
		PlannedRestart: &PlannedRestartStore{},
		clock:          clock,
		waitMargin:     time.Millisecond,
		SubmitReload: func(req server.ReloadRequest) error {
			select {
			case reloads <- req:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	registry, _, _ := wireProductionLedger(coordinator)
	adminSrv := admin.New(candidate.Effective.Admin, factory.Log, admin.Deps{
		ManagedApplies: registry,
		BootID:         coordinator.BootID,
		ReadConfigRaw:  func() ([]byte, error) { return os.ReadFile(path) },
		LoadConfig:     source.Load,
		LiveSnapshot:   srv.LiveSnapshot,
		ApplyConfigRaw: func(req admin.ApplyRequestContext, data []byte, mode string) (admin.ConfigApplyResult, error) {
			if req.Candidate != nil && req.Candidate.Effective.Servers[0].Locations[0].Return == http.StatusAccepted {
				// Spend only the coordinator's synchronous wait budget. The
				// separate wall-clock server deadline still permits Publish.
				timerCount := clock.timerCount() + 2
				go func() {
					select {
					case <-preparing:
					case <-ctx.Done():
						return
					}
					if clock.WaitForTimerCount(ctx, timerCount) {
						clock.Advance(clock.Until(req.Deadline) + 2*coordinator.waitMargin)
					}
				}()
			}
			result, err := coordinator.ApplyRaw(req, data, ApplyMode(mode))
			return toAdminConfigApplyResult(result), err
		},
	})
	policy, err := buildRBACPolicy(candidate.Effective.Admin)
	if err != nil {
		t.Fatal(err)
	}
	adminSrv.UpdatePolicy(policy)
	httpSrv := httptest.NewServer(adminSrv.Handler())
	defer httpSrv.Close()
	if err := os.WriteFile(filepath.Join(dir, "admin-url.tmp"), []byte(httpSrv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "admin-url.tmp"), filepath.Join(dir, "admin-url")); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
}
