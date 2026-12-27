// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/redact"
	"jul/internal/upstream"
)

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

func TestDownloadSubpoolBindingPublicationIsRouteLocalAndAtomic(t *testing.T) {
	initial := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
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
	initial.Servers[0].Locations = append(initial.Servers[0].Locations, safe)

	candidate := *initial
	candidate.DownloadPacing = func() *config.DownloadPacingConfig {
		policy := *initial.DownloadPacing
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
	s := &Server{cfg: initial, DownloadBudget: tracker, DownloadSubpools: pools}
	plan := &ReloadPlan{
		s: s, Candidate: &config.Candidate{Effective: &candidate},
		ctx: context.Background(),
	}

	addr := initial.Servers[0].Listen
	affectedReq, _ := http.NewRequest(http.MethodGet, "http://example.test/target", nil)
	_, affectedLease, err := tracker.SelectScopedWith(nil, newDownloadScope(addr, affectedReq))
	if err != nil {
		t.Fatal(err)
	}
	safeReq, _ := http.NewRequest(http.MethodGet, "http://example.test/safe", nil)
	_, safeLease, err := tracker.SelectScopedWith(nil, newDownloadScope(addr, safeReq))
	if err != nil {
		t.Fatal(err)
	}
	defer safeLease.Done()

	if err := plan.PreparePacingPublication(); err != nil {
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
	if _, _, err := tracker.SelectScopedWith(nil, newDownloadScope(addr, affectedReq)); !errors.Is(err, downloadbudget.ErrTransition) {
		t.Fatalf("changed route was not fenced: %v", err)
	}
	if _, lease, err := tracker.SelectScopedWith(nil, newDownloadScope(addr, safeReq)); err != nil {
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

func TestUploadSubpoolBindingPublicationFencesOnlyChangedEligibleMethod(t *testing.T) {
	initial := config.ProxyTarget("http://127.0.0.1:9001", "127.0.0.1:8080")
	regional := config.PacingSubpoolConfig{
		RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, ReservedRateBytesPerSecond: 500_000,
	}
	initial.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{"old": regional, "replacement": regional},
	}
	direct := &initial.Servers[0].Locations[0]
	direct.UploadPacingMethods = []string{http.MethodPut}
	named := *direct
	named.Match = config.MatchConfig{Type: "exact", Path: "/named"}
	named.UploadPacingSubpool = "old"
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
	s := &Server{cfg: initial, UploadBudget: tracker, UploadSubpools: pools}
	plan := &ReloadPlan{s: s, Candidate: &config.Candidate{Effective: &candidate}, ctx: context.Background()}
	if err := plan.PreparePacingPublication(); err != nil {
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
		_, lease, err := tracker.SelectScopedWith(nil, newUploadScope(tc.listen, req))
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
	candidate.DownloadPacing = nil
	candidate.UploadPacing = &config.UploadPacingConfig{}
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
		if shared, err := dir.pools.ReserveTransfer(); !errors.Is(err, downloadbudget.ErrQueueFull) {
			if shared != nil {
				shared.Release()
			}
			t.Fatalf("%s: shared transfer admitted above the ordinary limit: %v", dir.name, err)
		}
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
