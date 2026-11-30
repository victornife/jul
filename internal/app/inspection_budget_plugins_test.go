// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package app

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jul/internal/admin"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/inspection"
	"jul/internal/lifecycle"
	"jul/internal/server"
)

func pluginBudgetConfig(t *testing.T, mode string) *config.Config {
	t.Helper()
	guest, err := filepath.Abs(v2GuestPath())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(`
[global.inspection]
mode = "` + mode + `"
max_buffered_bytes = "4m"

[plugins.p]
path = "` + filepath.ToSlash(guest) + `"
abi = "jul-abi/v2"
max_request_body = "16m"

[[servers]]
listen = "127.0.0.1:0"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  plugins = ["p"]
  return = 204
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A plugin allowed a 16 MiB request body cannot fit a 4 MiB aggregate
// budget: enforce refuses it in check and in the shared handler build, and
// observe only warns.
func TestPluginBodyAboveBudget(t *testing.T) {
	enforce := pluginBudgetConfig(t, "enforce")
	_, err := CheckInspectionBudget(context.Background(), enforce)
	if err == nil || !strings.Contains(err.Error(), "plugin request bodies") {
		t.Fatalf("check err = %v", err)
	}
	f, cleanup := minimalFactory(t)
	defer cleanup()
	if _, _, _, _, err := f.Prepare(context.Background(), enforce); err == nil || !strings.Contains(err.Error(), "plugin request bodies") {
		t.Fatalf("Prepare err = %v", err)
	}

	observe := pluginBudgetConfig(t, "observe")
	warning, err := CheckInspectionBudget(context.Background(), observe)
	if err != nil || warning == nil {
		t.Fatalf("observe check: warning=%v err=%v", warning, err)
	}
	_, genID, commit, _, err := f.Prepare(context.Background(), observe)
	if err != nil {
		t.Fatalf("observe Prepare: %v", err)
	}
	commit()
	// base + 2 × (16 MiB + 1) for the body reader + v2 response buffers.
	minimum, _, ok := f.InspectionRequirement(genID)
	if !ok || minimum < 2*(16<<20+1) {
		t.Fatalf("observe requirement = %d %v", minimum, ok)
	}
}

func TestGuestCapacityChecksEagerMinimumWithoutInstantiation(t *testing.T) {
	cfg := provisionedInspection(pluginBudgetConfig(t, "enforce"))
	second := cfg.Plugins["p"]
	second.MemoryLimit = config.Size(32 << 20)
	cfg.Plugins["second"] = second
	capacity := config.Size(47 << 20)
	cfg.Global.Inspection.MaxGuestCapacityBytes = &capacity

	if warning, err := CheckInspectionBudget(context.Background(), cfg); err == nil || warning != nil ||
		!strings.Contains(err.Error(), "guest") {
		t.Fatalf("enforce check: warning=%v err=%v, want guest-capacity error", warning, err)
	}
	cfg.Global.Inspection.Mode = "observe"
	if warning, err := CheckInspectionBudget(context.Background(), cfg); err != nil || warning == nil ||
		!strings.Contains(warning.Error(), "guest") {
		t.Fatalf("observe check: warning=%v err=%v, want guest-capacity warning", warning, err)
	}
	cfg.Global.Inspection.Mode = "enforce"
	capacity = 48 << 20
	if warning, err := CheckInspectionBudget(context.Background(), cfg); err != nil || warning != nil {
		t.Fatalf("exact-capacity check: warning=%v err=%v", warning, err)
	}
}

func TestDownloadPacingTuningAtPluginCapacity(t *testing.T) {
	cfg := provisionedInspection(pluginBudgetConfig(t, "enforce"))
	plugin := cfg.Plugins["p"]
	plugin.MemoryLimit = config.Size(16 << 20)
	cfg.Plugins["p"] = plugin
	capacity := config.Size(16 << 20)
	cfg.Global.Inspection.MaxGuestCapacityBytes = &capacity
	cfg.Servers[0].Listen = freePort(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("paced"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Locations[0] = config.LocationConfig{
		Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: root,
	}
	credentials, err := os.ReadFile(filepath.Join("..", "..", "testdata", "htpasswd"))
	if err != nil {
		t.Fatal(err)
	}
	credentialsPath := filepath.Join(dir, "htpasswd")
	if err := os.WriteFile(credentialsPath, credentials, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match:  config.MatchConfig{Type: "exact", Path: "/private"},
		Return: http.StatusNoContent,
		Auth:   &config.AuthConfig{Basic: &config.BasicAuthConfig{File: credentialsPath}},
	})
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	write := func(c *config.Config) [32]byte {
		t.Helper()
		raw, err := config.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(raw)
	}
	write(cfg)
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.Inspection = factory.RT.Inspection
	limits, err := inspection.LimitsFromConfig(startup.Effective, lifecycle.InitialGOMAXPROCS())
	if err != nil {
		t.Fatal(err)
	}
	if err := factory.Inspection.PublishLimitsIfVersion(factory.Inspection.Snapshot().LimitsVersion, limits); err != nil {
		t.Fatal(err)
	}
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, config.NewTOMLSource(path), ValidateRuntimeConfig)
	factory.servingSnapshot = live.LiveSnapshot
	live.DownloadBudget = manager
	live.Inspection = factory.Inspection
	live.InspectionRequirement = factory.InspectionRequirement
	live.PluginModulesUnchanged = factory.PluginModulesUnchanged
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-ready:
	case <-time.After(45 * time.Second):
		t.Fatal("server did not start")
	}
	before := factory.Inspection.Snapshot()
	if before.GuestCapacity.ReservedBytes != uint64(capacity) {
		t.Fatalf("guest capacity = %+v, want exactly %d bytes", before.GuestCapacity, capacity)
	}
	preflight := Preflight{BuildHandlers: factory.Build, Stream: factory.RT.Stream, LiveSnapshot: live.LiveSnapshot}
	tune := func(next *config.Config) server.ReloadResult {
		t.Helper()
		candidate, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preflight.ApplyCandidate(context.Background(), candidate, cfg, PreflightHot)
		if err != nil {
			t.Fatalf("tuning preflight at capacity: %v", err)
		}
		defer prepared.PreparedAdmin.Abort()
		results := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(next), Result: results}
		select {
		case result := <-results:
			return result
		case <-time.After(5 * time.Second):
			t.Fatal("tuning reload did not complete")
			return server.ReloadResult{}
		}
	}
	next, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.DownloadPacing.RateBytesPerSecond++
	if result := tune(next); !result.Published || result.Outcome != server.ReloadAppliedLive {
		t.Fatalf("tuning reload at capacity: %+v", result)
	}
	next.DownloadPacing.RateBytesPerSecond++
	if err := os.WriteFile(credentialsPath, append([]byte("# changed\n"), credentials...), 0600); err != nil {
		t.Fatal(err)
	}
	if result := tune(next); result.Published || !strings.Contains(result.Error, "guest_capacity") {
		t.Fatalf("changed credentials should require a full generation and fail safely: %+v", result)
	}
	if err := os.WriteFile(credentialsPath, credentials, 0600); err != nil {
		t.Fatal(err)
	}
	if result := tune(next); !result.Published || result.Outcome != server.ReloadAppliedLive {
		t.Fatalf("tuning after failed full rebuild: %+v", result)
	}
	if after := factory.Inspection.Snapshot(); after.GuestCapacity != before.GuestCapacity {
		t.Fatalf("tuning changed guest capacity: before %+v, after %+v", before.GuestCapacity, after.GuestCapacity)
	}
	response, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + cfg.Servers[0].Listen + "/file")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK || string(body) != "paced" {
		t.Fatalf("paced response = %d %q, error %v", response.StatusCode, body, readErr)
	}

	baselineRaw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	baseline := NewManagedBaselineStore(path)
	if err := baseline.CommitMark(baselineRaw, server.CanonicalVersion(next)); err != nil {
		t.Fatal(err)
	}
	coordinator := &ConfigApplyCoordinator{
		BaseCtx: context.Background(), Path: path, Preflight: &preflight,
		Authority: AuthorityManaged, ManagedBaseline: baseline, LiveSnapshot: live.LiveSnapshot,
		SubmitReload: func(req server.ReloadRequest) error {
			reloads <- req
			return nil
		},
	}
	adopted, err := next.Clone()
	if err != nil {
		t.Fatal(err)
	}
	adopted.DownloadPacing.RateBytesPerSecond++
	write(adopted)
	assessment, err := coordinator.AssessAdoptExternal()
	if err != nil || !assessment.OK || assessment.RestartRequired {
		t.Fatalf("adoption preview at capacity: %+v, error %v", assessment, err)
	}
	preview := toAdminAdoptPreviewResult(assessment)
	foundPacing := false
	if preview.Diff != nil {
		for _, change := range preview.Diff.Modifications {
			foundPacing = foundPacing || change.Kind == "download_pacing"
		}
	}
	if !foundPacing {
		t.Fatalf("adoption preview omitted pacing change: %+v", preview.Diff)
	}
	req := admin.AdoptExternalRequest{
		ObservedDigest: assessment.ObservedDigest, BaseVersion: assessment.BaselineVersion,
		Mode: "stage_restart", Confirm: true,
	}
	staged, err := coordinator.AdoptExternal(admin.ApplyRequestContext{}, req)
	if err != nil || staged.OK || !strings.Contains(strings.Join(staged.ValidationErrors, " "), "guest_capacity") {
		t.Fatalf("stage-restart adoption should retain full validation: %+v, error %v", staged, err)
	}
	budget := manager.Current()
	req.Mode = "hot"
	result, err := coordinator.AdoptExternal(admin.ApplyRequestContext{}, req)
	if err != nil || !result.OK || result.Reload == nil {
		t.Fatalf("hot adoption at capacity: %+v, error %v", result, err)
	}
	if manager.Current() != budget || live.LiveSnapshot().EffectiveConfig.DownloadPacing.RateBytesPerSecond != adopted.DownloadPacing.RateBytesPerSecond {
		t.Fatal("hot adoption did not update the existing pacing budget")
	}
}
