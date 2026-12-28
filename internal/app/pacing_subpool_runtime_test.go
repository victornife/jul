// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/reqdeadline"
	"jul/internal/server"

	"golang.org/x/crypto/bcrypt"
)

type pacingDeadlineWriter struct{ *httptest.ResponseRecorder }

func (pacingDeadlineWriter) SetReadDeadline(time.Time) error { return nil }
func (pacingDeadlineWriter) SupportsReadDeadline() bool      { return true }

func pacingTestSubpoolManager(t *testing.T) *downloadbudget.SubpoolManager {
	t.Helper()
	manager, err := downloadbudget.NewSubpoolManager(
		downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk},
		downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	if err := manager.Configure(downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}, []downloadbudget.SubpoolPolicy{
		{Name: "bulk", Policy: downloadbudget.Policy{Rate: 100_000, Burst: downloadbudget.MaxChunk}},
	}); err != nil {
		t.Fatal(err)
	}
	return manager
}

func settlePacingBytes(t *testing.T, budget downloadbudget.PacingBudget, size int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	slot, err := budget.PacingReserveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Release()
	grant, err := slot.Acquire(ctx, size)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(size); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadSubpoolRouteSelectionAndAggregateParent(t *testing.T) {
	manager := pacingTestSubpoolManager(t)
	bulk, err := manager.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := selectDownloadPacingBudget(manager, config.LocationConfig{DownloadPacingSubpool: "bulk"})
	if err != nil || bound != bulk {
		t.Fatalf("bound download selection = %v, %v; want child %p", bound, err, bulk)
	}
	direct, err := selectDownloadPacingBudget(manager, config.LocationConfig{})
	if err != nil || direct != manager {
		t.Fatalf("unbound download selection = %v, %v; want shared parent", direct, err)
	}

	settlePacingBytes(t, bound, 8)
	if got := bulk.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("download child charged %d bytes, want 8", got)
	}
	if got := manager.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("download parent charged %d bytes, want 8", got)
	}
	settlePacingBytes(t, direct, 8)
	if got := manager.Snapshot().ChargedBytes; got != 16 {
		t.Fatalf("direct-global traffic escaped shared parent: charged=%d", got)
	}
	if got := bulk.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("direct-global traffic was charged to a child: %d", got)
	}
}

func TestUploadSubpoolRouteSelectionChargesBothTiers(t *testing.T) {
	manager := pacingTestSubpoolManager(t)
	bulk, err := manager.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := selectUploadPacingBudget(manager, config.LocationConfig{UploadPacingSubpool: "bulk"})
	if err != nil || bound != bulk {
		t.Fatalf("bound upload selection = %v, %v; want child %p", bound, err, bulk)
	}
	direct, err := selectUploadPacingBudget(manager, config.LocationConfig{})
	if err != nil || direct != manager {
		t.Fatalf("unbound upload selection = %v, %v; want shared parent", direct, err)
	}

	settlePacingBytes(t, bound, 8)
	if got := bulk.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("upload child charged %d bytes, want 8", got)
	}
	if got := manager.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("upload parent charged %d bytes, want 8", got)
	}
	settlePacingBytes(t, direct, 8)
	if got := manager.Snapshot().ChargedBytes; got != 16 {
		t.Fatalf("direct-global upload escaped shared parent: charged=%d", got)
	}
}

func TestUploadMiddlewareUsesNamedPoolWhenParentSelectionExists(t *testing.T) {
	subpools := pacingTestSubpoolManager(t)
	bulk, err := subpools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	flat, err := downloadbudget.New(
		downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk},
		downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer flat.Close()

	cfg := &config.Config{
		UploadPacing: &config.UploadPacingConfig{
			Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		},
	}
	loc := config.LocationConfig{
		UploadPacingMethods: []string{http.MethodPut},
		UploadPacingSubpool: "bulk",
	}
	mw := uploadPacingMiddleware(cfg, config.ServerConfig{}, loc, subpools, nil, nil)
	req := httptest.NewRequest(http.MethodPut, "http://example.test/upload", strings.NewReader("12345678"))
	req.Proto, req.ProtoMajor = "HTTP/2.0", 2
	req.ContentLength = 8
	w := pacingDeadlineWriter{httptest.NewRecorder()}
	req = req.WithContext(reqdeadline.With(req.Context(), reqdeadline.NewForRequest(w, req)))
	req = req.WithContext(downloadbudget.WithUploadSelection(req.Context(), downloadbudget.Selection{Budget: flat}))

	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read paced upload: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("upload response status=%d body=%q", w.Code, w.Body.String())
	}
	if got := subpools.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("named upload parent charged %d bytes, want 8", got)
	}
	if got := bulk.Snapshot().ChargedBytes; got != 8 {
		t.Fatalf("named upload child charged %d bytes, want 8", got)
	}
	if got := flat.Snapshot().ChargedBytes; got != 0 {
		t.Fatalf("legacy flat selection charged %d bytes, want zero", got)
	}
}

func TestNamedDownloadSelectionFailsClosedWhenBindingIsMissing(t *testing.T) {
	manager := pacingTestSubpoolManager(t)
	if _, err := selectDownloadPacingBudget(manager, config.LocationConfig{DownloadPacingSubpool: "removed"}); err == nil {
		t.Fatal("missing bound download subpool fell back to the aggregate parent")
	}
}

func TestUnboundFlatPacingKeepsFullGrantConcurrency(t *testing.T) {
	for name, selectBudget := range map[string]func(*downloadbudget.SubpoolManager, config.LocationConfig) (downloadbudget.PacingBudget, error){
		"upload": selectUploadPacingBudget, "download": selectDownloadPacingBudget,
	} {
		t.Run(name, func(t *testing.T) {
			for _, lend := range []bool{false, true} {
				t.Run(fmt.Sprintf("lending=%t", lend), func(t *testing.T) {
					manager, err := downloadbudget.NewSubpoolManager(
						downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk},
						downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding,
					)
					if err != nil {
						t.Fatal(err)
					}
					defer manager.Close()
					if err := manager.ConfigureWithLending(downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}, nil, lend); err != nil {
						t.Fatal(err)
					}
					if manager.LendingEnabled() {
						t.Fatal("lending reported active without any named pools")
					}
					pacer, err := selectBudget(manager, config.LocationConfig{})
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					for i := range downloadbudget.MaxOutstanding {
						grant, err := pacer.PacingAcquire(ctx, 1)
						if err != nil {
							t.Fatalf("flat grant %d: %v", i+1, err)
						}
						defer func() {
							if err := grant.Settle(1); err != nil {
								t.Error(err)
							}
						}()
					}
					if got := manager.Snapshot().Outstanding; got != downloadbudget.MaxOutstanding {
						t.Fatalf("shared parent recorded %d grants", got)
					}
				})
			}
		})
	}
}

func TestFlatDownloadGETAndPOSTDoNotRequireTransferSlots(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	defer pools.Close()
	f.DownloadSubpools = pools
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, "paced reply")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	flat, err := pools.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	for range downloadbudget.MaxWaiters {
		slot, err := flat.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
	}
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Pacer: flat}))
		handlers[":0"].ServeHTTP(w, r)
	}))
	defer frontend.Close()
	response, err := frontend.Client().Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent || calls.Load() != 1 {
		t.Fatalf("GET refused before dispatch: status=%d calls=%d", response.StatusCode, calls.Load())
	}
	post, err := frontend.Client().Post(frontend.URL, "text/plain", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(post.Body)
	_ = post.Body.Close()
	if err != nil || post.StatusCode != http.StatusOK || string(body) != "paced reply" || calls.Load() != 2 {
		t.Fatalf("POST failed with available grant capacity: status=%d body=%q calls=%d err=%v", post.StatusCode, body, calls.Load(), err)
	}
	if got := pools.Snapshot().ChargedBytes; got != uint64(len(body)) {
		t.Fatalf("POST probe or body charged %d bytes, want %d", got, len(body))
	}
}

func TestWithdrawnNamedDownloadDoesNotUsePacingCredit(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	policy := downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}
	pools, err := downloadbudget.NewSubpoolManager(policy, downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	if err := pools.Configure(policy, []downloadbudget.SubpoolPolicy{{Name: "bulk", Policy: policy}}); err != nil {
		t.Fatal(err)
	}
	f.DownloadSubpools = pools
	f.DownloadBudget = enabledPacingManager(t, policy.Rate, policy.Burst)
	bulk, err := pools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	available := bulk.Snapshot().AvailableBytes
	if available > 0 {
		settlePacingBytes(t, bulk, available)
	}
	if got := bulk.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("child still has %d bytes of credit", got)
	}
	cfg := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst},
		},
	}
	loc := &cfg.Servers[0].Locations[0]
	loc.DownloadPacingSubpool, loc.Withdrawn = "bulk", true
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(handlers[":0"])
	defer frontend.Close()
	frontend.Client().Timeout = time.Second
	response, err := frontend.Client().Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden || len(body) == 0 || err != nil {
		t.Fatalf("withdrawn request returned status=%d body=%q err=%v", response.StatusCode, body, err)
	}
	if parent, child := pools.Snapshot(), bulk.Snapshot(); parent.ChargedBytes != uint64(available) ||
		child.ChargedBytes != uint64(available) || parent.Waiters != 0 || child.Waiters != 0 {
		t.Fatalf("withdrawn response used pacing: parent=%+v child=%+v", parent, child)
	}
}

func TestDisabledNamedDownloadHoldsLeaseUntilUnpacedReplyEnds(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	tracker, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracker.Close)
	entered, release := make(chan struct{}), make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	c := config.ProxyTarget(origin.URL, ":0")
	c.DownloadPacing = &config.DownloadPacingConfig{RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		}}
	c.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	handlers, _, err := f.Build(context.Background(), c, true)
	if err != nil {
		t.Fatal(err)
	}
	budget, lease, err := tracker.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	r := httptest.NewRequest(http.MethodPost, "http://example.test/", nil)
	r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		handlers[":0"].ServeHTTP(httptest.NewRecorder(), r)
	}()
	defer func() {
		close(release)
		<-done
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("unpaced request did not reach origin")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	affected := func(scope any) bool { return scope == "affected" }
	pub, err := tracker.PrepareScopedPublication(ctx, nil, affected, affected)
	if !errors.Is(err, context.DeadlineExceeded) {
		if pub != nil {
			pub.Release()
		}
		t.Fatalf("activation did not drain the in-flight unpaced download: %v", err)
	}
}

func TestFlatDownloadReenableDoesNotWaitForPacedGET(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	var err error
	f.DownloadSubpools, err = downloadbudget.NewSubpoolManager(parent, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.DownloadSubpools.Close)
	f.DownloadBudget, err = downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.DownloadBudget.Close)

	entered, release := make(chan struct{}), make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "paced")
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	_, lease, err := f.DownloadBudget.SelectScopedWith(nil, "old GET")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Lease: lease}))
		handlers[":0"].ServeHTTP(w, r)
	}))
	defer frontend.Close()
	done := make(chan error, 1)
	go func() {
		response, err := frontend.Client().Get(frontend.URL)
		if err == nil {
			var body []byte
			body, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && (response.StatusCode != http.StatusOK || string(body) != "paced") {
				err = fmt.Errorf("status=%d body=%q", response.StatusCode, body)
			}
		}
		done <- err
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Errorf("old GET failed: %v", err)
		}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("paced GET did not reach origin")
	}
	disable, err := f.DownloadBudget.PrepareFlatFence(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	disable.Commit()
	disable.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	enable, err := f.DownloadBudget.PrepareFlatFence(ctx, true)
	if err != nil {
		t.Fatalf("flat re-enable waited for an already-paced GET: %v", err)
	}
	enable.Release()
}

func TestNamedDownloadGETRetainsSelectedPoolAcrossDisable(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	const payload = "the previously selected GET response"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	selected, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	f.wrapPacingBudget = func(_ *http.Request, budget downloadbudget.PacingBudget) downloadbudget.PacingBudget {
		close(selected)
		<-resume
		return budget
	}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := f.DownloadSubpools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	handlerDone := make(chan struct{})
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		handlers[":0"].ServeHTTP(w, r)
	}))
	defer frontend.Close()
	defer release()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, frontend.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("alice", "pw")
	result := make(chan error, 1)
	go func() {
		resp, err := frontend.Client().Do(req)
		if err == nil {
			var body []byte
			body, err = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err == nil && (resp.StatusCode != http.StatusOK || string(body) != payload) {
				err = fmt.Errorf("status=%d body=%q", resp.StatusCode, body)
			}
		}
		result <- err
	}()
	select {
	case <-selected:
	case <-time.After(2 * time.Second):
		t.Fatal("GET did not select its pool")
	}
	if got := pool.Snapshot().Transfers; got != 0 {
		t.Fatalf("selection occupied %d transfer slots before authentication", got)
	}
	if err := f.DownloadSubpools.ConfigureWithLending(parent, nil, false); err != nil {
		t.Fatal(err)
	}
	if got := f.DownloadSubpools.RetiringNames(); len(got) != 1 || got[0] != "bulk" {
		t.Fatalf("selected pool not retained through disable: %v", got)
	}
	release()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	<-handlerDone
	if got := pool.Snapshot(); !got.Closed || got.ChargedBytes != uint64(len(payload)) || got.Transfers != 0 {
		t.Fatalf("response did not settle on the retiring child: %+v", got)
	}
}

func TestPoolRebindRevokesUploadQueuedAtUpstream(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.UploadSubpools = pacingTestSubpoolManager(t)
	parent := f.UploadSubpools.Snapshot().Policy
	f.UploadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	entered, release := make(chan struct{}), make(chan struct{})
	var uploads atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			close(entered)
			<-release
		} else {
			uploads.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	cfg := config.ProxyTarget("http://target", ":0")
	cfg.Upstreams = []config.UpstreamConfig{{
		Name: "target", Servers: []config.UpstreamServer{{Address: origin.Listener.Addr().String(), Weight: 1}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1, PendingTimeout: config.Duration(3 * time.Second)},
	}}
	cfg.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	baseRoute := cfg.Servers[0].Locations[0]
	cfg.Servers[0].Locations[0].Match = config.MatchConfig{Type: "exact", Path: "/hold"}
	baseRoute.Match = config.MatchConfig{Type: "exact", Path: "/upload"}
	baseRoute.UploadPacingSubpool = "bulk"
	baseRoute.UploadPacingMethods = []string{http.MethodPut}
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, baseRoute)
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		budget, lease, err := f.UploadBudget.SelectScopedWith(nil, r.URL.Path)
		if lease != nil {
			defer lease.Done()
		}
		ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		handlers[":0"].ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
	}))
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()
	defer unblock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	do := func(method, path string, body io.Reader) <-chan error {
		result := make(chan error, 1)
		go func() {
			req, err := http.NewRequestWithContext(ctx, method, frontend.URL+path, body)
			if err != nil {
				result <- err
				return
			}
			resp, err := frontend.Client().Do(req)
			if err == nil {
				defer resp.Body.Close()
				want := http.StatusNoContent
				if method == http.MethodPut {
					want = http.StatusServiceUnavailable
				}
				if got := resp.StatusCode; got != want {
					err = fmt.Errorf("%s %s returned %d, want %d", method, path, got, want)
				}
			}
			result <- err
		}()
		return result
	}
	held := do(http.MethodGet, "/hold", nil)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("origin did not enter the held request")
	}
	queued := do(http.MethodPut, "/upload", strings.NewReader("queued body"))
	for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
		status := f.PoolReg.Resilience("target")
		if len(status) == 1 && status[0].Pending == 1 {
			break
		}
		select {
		case err := <-queued:
			t.Fatalf("upload returned before queueing: %v; access log=%+v", err, f.AccessLogTail.Snapshot(4))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("upload did not queue upstream: %+v", status)
		}
	}
	prepareCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	affected := func(scope any) bool { return scope == "/upload" }
	pub, err := f.UploadBudget.PrepareScopedPublication(prepareCtx, nil, affected, affected)
	if err != nil {
		t.Fatalf("pool rebind drained a request that had not begun reading: %v", err)
	}
	pub.Commit()
	pub.Release()
	unblock()
	if err := errors.Join(<-held, <-queued); err != nil {
		t.Fatal(err)
	}
	if got := f.UploadSubpools.Snapshot(); uploads.Load() != 0 || got.Transfers != 0 || got.Outstanding != 0 || got.ChargedBytes != 0 {
		t.Fatalf("revoked upload dispatched or retained credit: calls=%d snapshot=%+v", uploads.Load(), got)
	}
}

func TestQueuedDownloadGETDoesNotHoldTransferSlot(t *testing.T) {
	t.Run("scoped rebind", func(t *testing.T) { testQueuedDownloadGET(t, false) })
	t.Run("parent publication", func(t *testing.T) { testQueuedDownloadGET(t, true) })
}

func testQueuedDownloadGET(t *testing.T, global bool) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := f.DownloadSubpools.Snapshot().Policy
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	cacheConfig := config.CacheConfig{Enabled: true, MemoryMaxSize: 1 << 20, RangeEnabled: true}
	var err error
	f.Cache, err = cache.New(cacheConfig, f.Log)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var queuedOriginCalls atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			close(entered)
			<-release
		} else {
			queuedOriginCalls.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()
	var readyCalls atomic.Int32
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		readyCalls.Add(1)
		w.Header().Set("Cache-Control", "max-age=120")
		w.Header().Set("ETag", `"ready"`)
		_, _ = io.WriteString(w, "ready")
	}))
	defer ready.Close()
	cfg := config.ProxyTarget("http://slow", ":0")
	cfg.Cache = cacheConfig
	cfg.Upstreams = []config.UpstreamConfig{
		{
			Name: "slow", Servers: []config.UpstreamServer{{Address: slow.Listener.Addr().String(), Weight: 1}},
			Resilience: &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1, PendingTimeout: config.Duration(3 * time.Second)},
		},
		{Name: "ready", Servers: []config.UpstreamServer{{Address: ready.Listener.Addr().String(), Weight: 1}}},
	}
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	cfg.Servers[0].Locations = []config.LocationConfig{
		{Match: config.MatchConfig{Type: "exact", Path: "/hold"}, ProxyPass: "http://slow"},
		{Match: config.MatchConfig{Type: "exact", Path: "/queued"}, ProxyPass: "http://slow", DownloadPacingSubpool: "bulk"},
		{Match: config.MatchConfig{Type: "exact", Path: "/ready"}, ProxyPass: "http://ready", DownloadPacingSubpool: "bulk", Cache: true},
	}
	if global {
		cfg.Servers[0].Locations[1].DownloadPacingSubpool = ""
	}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		budget, lease, err := f.DownloadBudget.SelectScopedWith(nil, r.URL.Path)
		if lease != nil {
			defer lease.Done()
		}
		sel := downloadbudget.Selection{Budget: budget, Lease: lease, Err: err}
		handlers[":0"].ServeHTTP(w, r.WithContext(downloadbudget.WithSelection(r.Context(), sel)))
	}))
	defer frontend.Close()
	defer unblock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	do := func(method, path string, status int, want string, headers ...[2]string) error {
		req, err := http.NewRequestWithContext(ctx, method, frontend.URL+path, nil)
		if err != nil {
			return err
		}
		for _, header := range headers {
			req.Header.Set(header[0], header[1])
		}
		resp, err := frontend.Client().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || (want != "" && string(body) != want) ||
			((status == http.StatusTooManyRequests || (global && status == http.StatusServiceUnavailable)) &&
				(resp.Header.Get("Retry-After") != "1" || len(body) != 0)) {
			return fmt.Errorf("%s %s: status %d, body %q, error %v", method, path, resp.StatusCode, body, err)
		}
		return nil
	}
	held, queued := make(chan error, 1), make(chan error, 1)
	go func() { held <- do(http.MethodHead, "/hold", http.StatusNoContent, "") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("origin did not enter the held request")
	}
	go func() {
		want := "download pacing transition unavailable\n"
		if global {
			want = ""
		}
		queued <- do(http.MethodGet, "/queued", http.StatusServiceUnavailable, want,
			[2]string{middleware.HeaderRequestID, "queued-download"})
	}()
	for {
		if status := f.PoolReg.Resilience("slow"); len(status) == 1 && status[0].Pending == 1 {
			break
		}
		select {
		case err := <-queued:
			t.Fatalf("request returned before upstream admission: %v", err)
		case <-ctx.Done():
			t.Fatal("request did not queue upstream")
		case <-time.After(time.Millisecond):
		}
	}
	if got := f.DownloadSubpools.Snapshot().Transfers; got != 0 {
		t.Errorf("queued request held %d download transfer slots", got)
	}
	if err := do(http.MethodGet, "/ready", http.StatusOK, "ready"); err != nil {
		t.Fatal(err)
	}
	prepareCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	if global {
		next := parent
		next.Rate++
		pending, err := f.DownloadSubpools.PrepareConfigurationWithLending(next, []downloadbudget.SubpoolPolicy{
			{Name: "bulk", Policy: downloadbudget.Policy{Rate: 100_000, Burst: downloadbudget.MaxChunk}},
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer pending.Release()
		pending.CommitWith(func() {
			unblock()
			err = errors.Join(<-held, <-queued)
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range f.AccessLogTail.Snapshot(0) {
			if entry.RequestID == "queued-download" {
				if entry.PacingReason != "download_transition" || entry.PacingTier != "" || queuedOriginCalls.Load() != 0 {
					t.Fatalf("publication refusal was misattributed or dispatched: record=%+v origin calls=%d", entry, queuedOriginCalls.Load())
				}
				return
			}
		}
		t.Fatal("missing exact-request publication refusal record")
	}
	affected := func(scope any) bool { return scope == "/queued" }
	pub, err := f.DownloadBudget.PrepareScopedPublication(prepareCtx, nil, affected, affected)
	if err != nil {
		t.Fatalf("publication waited for an undispatched GET: %v", err)
	}
	defer pub.Release()
	pub.Commit()
	pub.Release()
	unblock()
	if err := errors.Join(<-held, <-queued); err != nil {
		t.Fatal(err)
	}
	if err := do(http.MethodGet, "/ready", http.StatusOK, "ready"); err != nil {
		t.Fatal(err)
	}
	if got := readyCalls.Load(); got != 1 {
		t.Fatalf("expected one origin call and a cached delivery, got %d origin calls", got)
	}
	pool, err := f.DownloadSubpools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	var slots []downloadbudget.PacingTransferSlot
	for range downloadbudget.MaxClassWaiters {
		slot, err := pool.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
		slots = append(slots, slot)
	}
	if err := do(http.MethodGet, "/ready", http.StatusTooManyRequests, ""); err != nil {
		t.Fatal(err)
	}
	logs := f.AccessLogTail.Snapshot(1)
	if len(logs) != 1 || !logs[0].DownloadDeliveryRefusal {
		t.Fatalf("cached delivery refusal did not record its checkpoint: %+v", logs)
	}
	if err := do(http.MethodGet, "/ready", http.StatusTooManyRequests, "", [2]string{"Cache-Control", "no-cache"}); err != nil {
		t.Fatal(err)
	}
	if err := do(http.MethodGet, "/ready?cold=1", http.StatusTooManyRequests, "", [2]string{"Range", "bytes=0-0"}); err != nil {
		t.Fatal(err)
	}
	if got := readyCalls.Load(); got != 1 {
		t.Fatalf("saturated cached delivery or capture dispatched to the origin, got %d origin calls", got)
	}
	for _, slot := range slots {
		slot.Release()
	}
	if err := do(http.MethodGet, "/ready?cold=1", http.StatusPartialContent, "r", [2]string{"Range", "bytes=0-0"}); err != nil {
		t.Fatal(err)
	}
}

func TestOldHandlerDoesNotChargeRecreatedPacingPool(t *testing.T) {
	for _, upload := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload=%t", upload), func(t *testing.T) {
			f, cleanup := minimalFactory(t)
			t.Cleanup(cleanup)
			pools := pacingTestSubpoolManager(t)
			parent := pools.Snapshot().Policy
			tracker := enabledPacingManager(t, parent.Rate, parent.Burst)
			old, err := pools.Select("bulk")
			if err != nil {
				t.Fatal(err)
			}
			child := old.Snapshot().Policy
			var originCalls atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				originCalls.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(origin.Close)
			cfg := config.ProxyTarget(origin.URL, ":0")
			loc := &cfg.Servers[0].Locations[0]
			policy := map[string]config.PacingSubpoolConfig{
				"bulk": {RateBytesPerSecond: child.Rate, BurstBytes: child.Burst},
			}
			var bindings downloadbudget.GenerationPoolBindings
			if upload {
				f.UploadBudget, f.UploadSubpools = tracker, pools
				cfg.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, Subpools: policy}
				loc.UploadPacingMethods, loc.UploadPacingSubpool = []string{http.MethodPut}, "bulk"
				bindings.Upload = pools.SnapshotBindings()
			} else {
				f.DownloadBudget, f.DownloadSubpools = tracker, pools
				cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, Subpools: policy}
				loc.DownloadPacingSubpool = "bulk"
				bindings.Download = pools.SnapshotBindings()
			}
			handlers, _, err := f.Build(t.Context(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			budget, lease, err := tracker.SelectScopedWith(nil, "/")
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Done()
			if err := pools.Configure(parent, nil); err != nil {
				t.Fatal(err)
			}
			if err := pools.Configure(parent, []downloadbudget.SubpoolPolicy{{Name: "bulk", Policy: child}}); err != nil {
				t.Fatal(err)
			}
			recreated, err := pools.Select("bulk")
			if err != nil || recreated == old {
				t.Fatalf("pool identity was not recreated: %v", err)
			}
			method := http.MethodGet
			reason, direction := "download_transition", "download"
			var body io.Reader
			if upload {
				method, body = http.MethodPut, strings.NewReader("unread")
				reason, direction = "upload_transition", "upload"
			}
			r := httptest.NewRequest(method, "http://example.test/", body)
			ctx := downloadbudget.WithGenerationPoolBindings(r.Context(), bindings)
			sel := downloadbudget.Selection{Budget: budget, Lease: lease}
			if upload {
				ctx = downloadbudget.WithUploadSelection(ctx, sel)
			} else {
				ctx = downloadbudget.WithSelection(ctx, sel)
			}
			w := pacingDeadlineWriter{httptest.NewRecorder()}
			owner := reqdeadline.NewForRequest(w, r)
			defer owner.End()
			handlers[":0"].ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
			logs := f.AccessLogTail.Snapshot(1)
			if w.Code != http.StatusServiceUnavailable || originCalls.Load() != 0 ||
				recreated.Snapshot().ChargedBytes != 0 || recreated.Snapshot().Outstanding != 0 ||
				len(logs) != 1 || logs[0].PacingReason != reason || logs[0].PacingDirection != direction ||
				logs[0].PacingPool != "bulk" || logs[0].PacingTier != "" {
				t.Fatalf("old request escaped into the new pool or lost route attribution: status=%d calls=%d snapshot=%+v record=%+v",
					w.Code, originCalls.Load(), recreated.Snapshot(), logs)
			}
		})
	}
}

func TestRetiredDownloadSelectionRespectsRouteAuthentication(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := f.DownloadSubpools.Snapshot().Policy
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request reached the origin after the pool retired")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	route := &cfg.Servers[0].Locations[0]
	route.DownloadPacingSubpool, route.DownloadPacingPost = "bulk", true
	route.Auth = pacingTestBasicAuth(t)
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	assertRefusal := func(t *testing.T, selectBudget func() downloadbudget.Selection) {
		t.Helper()
		for _, authenticated := range []bool{false, true} {
			r := httptest.NewRequest(http.MethodPost, "http://example.test/", strings.NewReader("unread"))
			if selectBudget != nil {
				r = r.WithContext(downloadbudget.WithSelection(r.Context(), selectBudget()))
			}
			if authenticated {
				r.SetBasicAuth("alice", "pw")
			}
			w := pacingDeadlineWriter{httptest.NewRecorder()}
			handlers[":0"].ServeHTTP(w, r)
			if !authenticated {
				if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" || w.Header().Get("Retry-After") != "" {
					t.Fatalf("download transition masked authentication: %d %v", w.Code, w.Header())
				}
			} else if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" || w.Header().Get("Connection") != "close" {
				t.Fatalf("missing bounded transition refusal: %d %v", w.Code, w.Header())
			}
		}
	}
	var oldSelections []downloadbudget.Selection
	for range 2 {
		budget, lease, err := f.DownloadBudget.SelectScopedWith(nil, "/")
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Done()
		oldSelections = append(oldSelections, downloadbudget.Selection{Budget: budget, Lease: lease})
	}
	affected := func(scope any) bool { return scope == "/" }
	pub, err := f.DownloadBudget.PrepareScopedPublication(t.Context(), &parent, affected, affected)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Release()
	t.Run("publication fence", func(t *testing.T) {
		assertRefusal(t, func() downloadbudget.Selection {
			budget, lease, err := f.DownloadBudget.SelectScopedWith(nil, "/")
			return downloadbudget.Selection{Budget: budget, Lease: lease, Err: err}
		})
	})
	pub.Commit()
	pub.Release()
	t.Run("revoked selection", func(t *testing.T) {
		assertRefusal(t, func() downloadbudget.Selection {
			sel := oldSelections[0]
			oldSelections = oldSelections[1:]
			return sel
		})
	})
	if err := f.DownloadSubpools.ConfigureWithLending(parent, nil, false); err != nil {
		t.Fatal(err)
	}
	t.Run("retired pool", func(t *testing.T) { assertRefusal(t, nil) })
}

func TestNamedDownloadPostRetainsPublicationLeaseWithoutHoldingTransfer(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	entered, release := make(chan struct{}), make(chan struct{})
	const payload = "the already-dispatched POST response"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, payload)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		}}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	oldPool, err := f.DownloadSubpools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	budget, lease, err := f.DownloadBudget.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	responseFinished := make(chan struct{})
	frontend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(responseFinished)
		r = r.WithContext(downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease}))
		handlers[":0"].ServeHTTP(w, r)
	}))
	frontend.EnableHTTP2 = true
	frontend.StartTLS()
	defer frontend.Close()
	client := frontend.Client()
	client.Timeout = 2 * time.Second
	done := make(chan error, 1)
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
			return
		}
		<-responseFinished
		parent, child := f.DownloadSubpools.Snapshot(), oldPool.Snapshot()
		if want := uint64(len(payload)); parent.ChargedBytes != want || child.ChargedBytes != want ||
			parent.Transfers != 0 || child.Transfers != 0 || !child.Closed {
			t.Errorf("retired POST did not charge both tiers and release the child: parent=%+v child=%+v", parent, child)
		}
	}()
	go func() {
		response, err := client.Post(frontend.URL, "text/plain", strings.NewReader("probe"))
		if err == nil {
			body, readErr := io.ReadAll(response.Body)
			err = errors.Join(readErr, response.Body.Close())
			if response.StatusCode != http.StatusOK || string(body) != payload {
				err = fmt.Errorf("POST status=%d body=%q, read error=%v", response.StatusCode, body, err)
			}
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("POST did not pass the download probe")
	}
	if got := f.DownloadSubpools.Snapshot().Transfers; got != 0 {
		t.Fatalf("download probe retained %d transfer slots", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	affected := func(scope any) bool { return scope == "affected" }
	pub, err := f.DownloadBudget.PrepareScopedPublication(ctx, nil, affected, affected)
	if pub != nil {
		pub.Release()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("affected publication did not wait for the admitted POST: %v", err)
	}
	disable, err := f.DownloadSubpools.PrepareConfigurationWithLending(
		f.DownloadSubpools.Snapshot().Policy, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	disable.SetEnabled(false)
	defer disable.Release()
	publication, err := f.DownloadBudget.PrepareScopedPublication(context.Background(), nil, affected, func(any) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	publication.CommitWith(func() { disable.CommitWith(nil) })
	publication.Release()
	if _, err := f.DownloadSubpools.Select("bulk"); err == nil {
		t.Fatal("disabled child accepted a new request")
	}
}

func TestGlobalDownloadPostCompletesInsideParentPublication(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	manager := f.DownloadSubpools
	parent := manager.Snapshot().Policy
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	const payload = "completed mutation"
	dispatched, respond := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(respond) })
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(dispatched)
		<-respond
		_, _ = io.WriteString(w, payload)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: parent.Burst},
		},
	}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.EnableHTTP2 = true
	frontend.StartTLS()
	defer frontend.Close()
	defer unblock()
	client := frontend.Client()
	client.Timeout = 2 * time.Second
	done := make(chan error, 1)
	go func() {
		resp, err := client.Post(frontend.URL, "text/plain", strings.NewReader("probe"))
		if err == nil {
			var body []byte
			body, err = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err == nil && (resp.StatusCode != http.StatusOK || string(body) != payload) {
				err = fmt.Errorf("response status %d, body %q", resp.StatusCode, body)
			}
		}
		done <- err
	}()
	select {
	case <-dispatched:
	case err := <-done:
		t.Fatalf("POST ended before origin dispatch: %v", err)
	case <-time.After(time.Second):
		t.Fatal("POST did not pass the download probe")
	}
	if got := manager.Snapshot().Transfers; got != 0 {
		t.Fatalf("probe held %d transfer slots", got)
	}
	updated := parent
	updated.Rate *= 2
	publication, err := manager.PrepareConfiguration(updated, []downloadbudget.SubpoolPolicy{
		{Name: "bulk", Policy: downloadbudget.Policy{Rate: 100_000, Burst: parent.Burst}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer publication.Release()
	publication.CommitWith(func() {
		if _, err := manager.SelectGlobal(); !errors.Is(err, downloadbudget.ErrTransition) {
			t.Errorf("new Global selection was not fenced: %v", err)
		}
		unblock()
		if err := <-done; err != nil {
			t.Errorf("previously dispatched POST: %v", err)
		}
	})
	if got := manager.Snapshot().ChargedBytes; got != uint64(len(payload)) {
		t.Fatalf("parent charged %d, want %d bytes", got, len(payload))
	}
}

func TestGlobalDownloadPolicyRefusalDoesNotWaitForReservedShare(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	manager := pacingTestSubpoolManager(t)
	f.DownloadSubpools = manager
	parent := downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}
	if err := manager.ConfigureWithLending(parent, []downloadbudget.SubpoolPolicy{
		{Name: "bulk", Policy: downloadbudget.Policy{Rate: 100_000, Burst: parent.Burst}, ReservedRateBytesPerSecond: 1},
	}, true); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		LendUnusedCapacity: true, Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: parent.Burst, ReservedRateBytesPerSecond: parent.Rate},
		},
	}
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	bulk, err := manager.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	probeCtx, probeCancel := context.WithTimeout(t.Context(), time.Second)
	defer probeCancel()
	exhausted, err := bulk.AcquireAtLeast(probeCtx, parent.Burst, parent.Burst)
	if err != nil {
		t.Fatal(err)
	}
	if err := exhausted.Settle(exhausted.Size()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		grant, err := bulk.AcquireAtLeast(ctx, 16, 16)
		if grant != nil {
			err = errors.Join(err, grant.Settle(0))
		}
		done <- err
	}()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(time.Second); manager.Snapshot().Waiters == 0; {
		if time.Now().After(end) {
			t.Fatal("owner did not queue at the parent")
		}
		time.Sleep(time.Millisecond)
	}
	frontend := httptest.NewServer(handlers[":0"])
	defer frontend.Close()
	client := frontend.Client()
	client.Timeout = time.Second
	resp, err := client.Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" ||
		len(body) == 0 || calls.Load() != 0 {
		t.Fatalf("local auth refusal did not survive zero Global share: status=%d body=%q err=%v", resp.StatusCode, body, err)
	}
}

func TestNamedPacingRoutesRejectMethodsWithoutDispatch(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.UploadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	f.UploadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "123")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	c := config.ProxyTarget(origin.URL, ":0")
	pools := map[string]config.PacingSubpoolConfig{
		"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
	}
	c.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, Subpools: pools}
	c.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, Subpools: pools}
	c.Servers[0].Locations = []config.LocationConfig{
		{
			Match: config.MatchConfig{Type: "exact", Path: "/download"}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk",
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/post-only", Methods: []string{http.MethodPost}}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk", DownloadPacingPost: true,
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/post-options", Methods: []string{http.MethodPost, http.MethodOptions}}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk", DownloadPacingPost: true, Auth: pacingTestBasicAuth(t),
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/head", Methods: []string{http.MethodPost}}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk", DownloadPacingPost: true,
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/head", Methods: []string{http.MethodHead}}, ProxyPass: origin.URL,
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/upload"}, ProxyPass: origin.URL,
			UploadPacingSubpool: "bulk", UploadPacingMethods: []string{http.MethodPut},
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/upload-auth"}, ProxyPass: origin.URL,
			UploadPacingSubpool: "bulk", UploadPacingMethods: []string{http.MethodPut}, Auth: pacingTestBasicAuth(t),
		}, {
			Match: config.MatchConfig{Type: "exact", Path: "/dual"}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk", DownloadPacingPost: true,
			UploadPacingSubpool: "bulk", UploadPacingMethods: []string{http.MethodPost, http.MethodPut},
			CORS: &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}},
		}}
	handlers, _, err := f.Build(context.Background(), c, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		method, path, allow string
		status              int
		extendedProtocol    int
		preflight, upgrade  bool
		dispatch            bool
		authenticated       bool
	}{
		{method: "PUT", path: "/download", status: 405, allow: "GET, HEAD"},
		{method: "HEAD", path: "/download", status: 200, dispatch: true},
		{method: "HEAD", path: "/post-only", status: 405, allow: "POST"},
		{method: "HEAD", path: "/post-options", status: 401},
		{method: "HEAD", path: "/post-options", status: 405, allow: "POST", authenticated: true},
		{method: "HEAD", path: "/head", status: 200, dispatch: true},
		{method: "GET", path: "/download", status: 503, upgrade: true},
		{method: "CONNECT", path: "/download", status: 405, allow: "GET, HEAD", extendedProtocol: 2},
		{method: "CONNECT", path: "/download", status: 405, allow: "GET, HEAD", extendedProtocol: 3},
		{method: "GET", path: "/upload", status: 405, allow: "PUT"},
		{method: "PROPFIND", path: "/upload", status: 405, allow: "PUT"},
		{method: "PUT", path: "/dual", status: 405, allow: "POST"},
		{method: "HEAD", path: "/dual", status: 405, allow: "POST"},
		{method: "OPTIONS", path: "/dual", status: 405, allow: "POST"},
		{method: "OPTIONS", path: "/dual", status: 204, preflight: true},
	} {
		t.Run(fmt.Sprintf("%s%s/%d/proto=%d", test.method, test.path, test.status, test.extendedProtocol), func(t *testing.T) {
			req := httptest.NewRequest(test.method, "http://example.test"+test.path, nil)
			if test.authenticated {
				req.SetBasicAuth("alice", "pw")
			}
			if test.extendedProtocol != 0 {
				req.URL.Path, req.Host = test.path, "example.test"
				req.ProtoMajor, req.ProtoMinor = test.extendedProtocol, 0
				if test.extendedProtocol == 2 {
					req.Proto = "HTTP/2.0"
					req.Header[":protocol"] = []string{"websocket"}
				} else {
					req.Proto = "websocket"
				}
				req.Header.Set("Sec-WebSocket-Version", "13")
			}
			if test.preflight {
				req.Header.Set("Origin", "https://example.test")
				req.Header.Set("Access-Control-Request-Method", "POST")
			}
			if test.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			w, before := httptest.NewRecorder(), calls.Load()
			beforeDownload := f.DownloadSubpools.Snapshot()
			handlers[":0"].ServeHTTP(w, req)
			wantCalls := int64(0)
			if test.dispatch {
				wantCalls = 1
			}
			if w.Code != test.status || w.Header().Get("Allow") != test.allow ||
				(test.status != http.StatusUnauthorized && w.Body.Len() != 0) ||
				(test.status == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "") ||
				calls.Load()-before != wantCalls {
				t.Fatalf("status=%d headers=%v body=%q origin calls=%d record=%+v",
					w.Code, w.Header(), w.Body.String(), calls.Load()-before, f.AccessLogTail.Snapshot(1))
			}
			if test.extendedProtocol != 0 {
				logs := f.AccessLogTail.Snapshot(1)
				if len(logs) != 1 || logs[0].PacingReason != "download_unsupported_method" || logs[0].PacingPool != "bulk" {
					t.Fatalf("wrong Extended CONNECT attribution: %+v", logs)
				}
			}
			if test.method == http.MethodHead && test.dispatch {
				after := f.DownloadSubpools.Snapshot()
				if w.Header().Get("Content-Length") != "123" || after.ChargedBytes != beforeDownload.ChargedBytes ||
					after.Outstanding != beforeDownload.Outstanding || after.ReservedBytes != beforeDownload.ReservedBytes {
					t.Fatalf("HEAD lost origin metadata or consumed pacing credit: headers=%v; before=%+v after=%+v", w.Header(), beforeDownload, after)
				}
			}
		})
	}
	t.Run("framed HEAD cannot dispatch over HTTP1", func(t *testing.T) {
		frontend := httptest.NewServer(handlers[":0"])
		defer frontend.Close()
		before := calls.Load()
		req, err := http.NewRequest(http.MethodHead, frontend.URL+"/download", strings.NewReader("framed body"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := frontend.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || calls.Load() != before {
			t.Fatalf("framed HEAD status=%d, origin calls=%d", resp.StatusCode, calls.Load()-before)
		}
	})
	t.Run("only the committed upload refusal increments metrics", func(t *testing.T) {
		observed, before := f.Metrics.UploadPacingRefusalCount(), calls.Load()
		for _, authenticated := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodPut, "/upload-auth", strings.NewReader("framed body"))
			req.Header.Set("Content-Type", "application/grpc")
			wantStatus, wantCount := http.StatusUnauthorized, observed
			if authenticated {
				req.SetBasicAuth("alice", "pw")
				wantStatus, wantCount = http.StatusServiceUnavailable, observed+1
			}
			w := pacingDeadlineWriter{httptest.NewRecorder()}
			handlers[":0"].ServeHTTP(w, req)
			if w.Code != wantStatus || f.Metrics.UploadPacingRefusalCount() != wantCount || calls.Load() != before {
				t.Fatalf("authenticated=%t: status=%d, refusals=%d, origin calls=%d", authenticated, w.Code, f.Metrics.UploadPacingRefusalCount()-observed, calls.Load()-before)
			}
		}
	})
	t.Run("HEAD pinned before pool rename", func(t *testing.T) {
		pinned := downloadbudget.GenerationPoolBindings{Download: f.DownloadSubpools.SnapshotBindings()}
		parent := f.DownloadSubpools.Snapshot().Policy
		if err := f.DownloadSubpools.Configure(parent, []downloadbudget.SubpoolPolicy{
			{Name: "renamed", Policy: downloadbudget.Policy{Rate: 100_000, Burst: parent.Burst}},
		}); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodHead, "/download", nil)
		req = req.WithContext(downloadbudget.WithGenerationPoolBindings(req.Context(), pinned))
		w, before := httptest.NewRecorder(), calls.Load()
		handlers[":0"].ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Content-Length") != "123" || calls.Load() != before+1 {
			t.Fatalf("HEAD depended on retired budget: status=%d headers=%v origin calls=%d", w.Code, w.Header(), calls.Load()-before)
		}
	})
}

func TestNamedDownloadFramingRefusalFollowsRouteAuthentication(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(handlers[":0"])
	defer front.Close()
	for _, grpcType := range []bool{false, true} {
		for _, authorized := range []bool{false, true} {
			var body io.Reader
			if !grpcType {
				body = strings.NewReader("unexpected body")
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, front.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			if grpcType {
				req.Header.Add("Content-Type", "application/octet-stream")
				req.Header.Add("Content-Type", "Application/GRPC+proto; charset=utf-8")
			}
			want := http.StatusUnauthorized
			if authorized {
				req.SetBasicAuth("alice", "pw")
				want = http.StatusServiceUnavailable
			}
			res, err := front.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != want || (!authorized && res.Header.Get("WWW-Authenticate") == "") {
				t.Fatalf("gRPC=%t authorized=%t: status=%d headers=%v, want %d", grpcType, authorized, res.StatusCode, res.Header, want)
			}
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("framing refusals dispatched %d requests", got)
	}
	entries := f.AccessLogTail.Snapshot(0)
	if len(entries) != 4 {
		t.Fatalf("expected four recorded requests, got %d", len(entries))
	}
	for i := 0; i < len(entries); i += 2 {
		if entries[i+1].PacingPool != "" || entries[i].PacingReason != "download_unsupported_request" ||
			entries[i].PacingDirection != "download" || entries[i].PacingTier != "" || entries[i].PacingPool != "bulk" {
			t.Fatalf("compatibility refusal lost the route binding or overrode authentication: %+v", entries[i:i+2])
		}
	}
}

func TestUnboundPoolActivationKeepsGETAdmissionInsideRoutePolicy(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	if err := f.DownloadSubpools.Configure(parent, nil); err != nil {
		t.Fatal(err)
	}
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst}
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	candidate := *cfg
	settings := *cfg.DownloadPacing
	settings.Subpools = map[string]config.PacingSubpoolConfig{
		"bulk": {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst},
	}
	candidate.DownloadPacing = &settings
	if !server.PacingTuningOnly(cfg, &candidate) {
		t.Fatal("unbound first pool does not exercise the retained-handler path")
	}
	if err := f.DownloadSubpools.Configure(parent, []downloadbudget.SubpoolPolicy{{Name: "bulk", Policy: parent}}); err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.EnableHTTP2 = true
	frontend.StartTLS()
	defer frontend.Close()
	client := frontend.Client()
	client.Timeout = 2 * time.Second
	unauthorized, err := client.Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	refusalBody, err := io.ReadAll(unauthorized.Body)
	_ = unauthorized.Body.Close()
	if err != nil || len(refusalBody) == 0 {
		t.Fatalf("read policy refusal: got %d bytes, err=%v", len(refusalBody), err)
	}
	if unauthorized.StatusCode != http.StatusUnauthorized || unauthorized.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("retained handler ran admission before auth: status=%d", unauthorized.StatusCode)
	}
	if got := f.DownloadSubpools.Snapshot().ChargedBytes; got != uint64(len(refusalBody)) {
		t.Fatalf("policy refusal charged %d bytes, want %d", got, len(refusalBody))
	}
	for range downloadbudget.MaxTieredWaiters {
		slot, err := f.DownloadSubpools.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Release()
	}
	unauthorized, err = client.Get(frontend.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, unauthorized.Body)
	_ = unauthorized.Body.Close()
	if readErr != nil || unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("saturated admission changed the policy refusal: status=%d, err=%v", unauthorized.StatusCode, readErr)
	}
	req, err := http.NewRequest(http.MethodGet, frontend.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("alice", "pw")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" || calls.Load() != 0 {
		t.Fatalf("retained handler dispatched saturated Global GET: status=%d retry=%q origin calls=%d", resp.StatusCode, resp.Header.Get("Retry-After"), calls.Load())
	}
}

func pacingTestBasicAuth(t *testing.T) *config.AuthConfig {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("pw"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(t.TempDir(), "users.htpasswd")
	if err := os.WriteFile(credentials, []byte(fmt.Sprintf("alice:%s\n", hash)), 0o600); err != nil {
		t.Fatal(err)
	}
	return &config.AuthConfig{Basic: &config.BasicAuthConfig{File: credentials}}
}

type staticPacingDeadlineWriter struct{ *httptest.ResponseRecorder }

func (staticPacingDeadlineWriter) SetWriteDeadline(time.Time) error { return nil }

func TestStaticDownloadTransitionRecordsLocalDelivery(t *testing.T) {
	root := t.TempDir()
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := f.DownloadSubpools.Snapshot().Policy
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	cfg := config.ProxyTarget("http://127.0.0.1:9001", ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{"bulk": {RateBytesPerSecond: 100_000, BurstBytes: parent.Burst}},
	}
	cfg.Servers[0].Locations = []config.LocationConfig{{
		Match: config.MatchConfig{Type: "exact", Path: "/asset.txt"},
		Root:  root, DownloadPacingSubpool: "bulk",
	}}
	selected, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	f.wrapPacingBudget = func(_ *http.Request, budget downloadbudget.PacingBudget) downloadbudget.PacingBudget {
		close(selected)
		<-resume
		return budget
	}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	_, active, err := f.DownloadBudget.SelectScopedWith(nil, "/asset.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer active.Done()
	if err := active.Begin(); err != nil {
		t.Fatal(err)
	}
	budget, pending, err := f.DownloadBudget.SelectScopedWith(nil, "/asset.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Done()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/asset.txt", nil).WithContext(downloadbudget.WithSelection(ctx,
		downloadbudget.Selection{Budget: budget, Lease: pending}))
	req.Header.Set(middleware.HeaderRequestID, "static-during-rebind")
	w := staticPacingDeadlineWriter{httptest.NewRecorder()}
	done := make(chan struct{})
	go func() {
		handlers[":0"].ServeHTTP(w, req)
		close(done)
	}()
	select {
	case <-selected:
	case <-ctx.Done():
		t.Fatal("static request never selected its pool")
	}
	published := make(chan error, 1)
	go func() {
		affected := func(scope any) bool { return scope == "/asset.txt" }
		pub, err := f.DownloadBudget.PrepareScopedPublication(ctx, nil, affected, affected)
		if pub != nil {
			pub.Release()
		}
		published <- err
	}()
	for pending.Check() == nil {
		select {
		case <-ctx.Done():
			t.Fatal("publication did not fence the pending static request")
		case <-time.After(time.Millisecond):
		}
	}
	unblock()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("pending static request did not return")
	}
	select {
	case err := <-published:
		t.Fatalf("publication stopped draining before attribution was recorded: %v", err)
	default:
	}
	logs := f.AccessLogTail.Snapshot(1)
	if w.Code != http.StatusServiceUnavailable || len(logs) != 1 ||
		logs[0].RequestID != "static-during-rebind" || logs[0].PacingReason != "download_transition" || !logs[0].DownloadDeliveryRefusal ||
		logs[0].PacingDirection != "download" || logs[0].PacingPool != "bulk" || logs[0].PacingTier != "" {
		t.Fatalf("static refusal lost local delivery evidence: status=%d record=%+v", w.Code, logs)
	}
	active.Done()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
}

func TestNamedDownloadSaturationKeepsRequestAttribution(t *testing.T) {
	root := t.TempDir()
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		}}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	routeID := "saturated-download"
	cfg.Servers[0].Locations[0].ClientMaxBodySize = 5
	cfg.Servers[0].Locations[0].RouteID = &routeID
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	staticRouteID := "saturated-static"
	cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/asset.txt"},
		Root:  root, DownloadPacingSubpool: "bulk", RouteID: &staticRouteID,
	})
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.EnableHTTP2 = true
	frontend.StartTLS()
	defer frontend.Close()
	client := frontend.Client()
	client.Timeout = 2 * time.Second
	bulk, err := f.DownloadSubpools.Select("bulk")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		tier  string
		pacer downloadbudget.PacingBudget
		slots int
	}{
		{"parent", f.DownloadSubpools, downloadbudget.MaxTieredWaiters},
		{"child", bulk, downloadbudget.MaxClassWaiters},
	} {
		t.Run(test.tier, func(t *testing.T) {
			for range test.slots {
				slot, err := test.pacer.PacingReserveTransfer()
				if err != nil {
					t.Fatal(err)
				}
				defer slot.Release()
			}
			if test.tier == "parent" {
				slot, err := bulk.ReserveTransfer()
				if err != nil {
					t.Fatalf("reserve first named lane: %v", err)
				}
				defer slot.Release()
			}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				var requestBody io.Reader
				if method == http.MethodPost {
					requestBody = strings.NewReader("probe")
				}
				request, err := http.NewRequestWithContext(t.Context(), method, frontend.URL, requestBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(request)
				if err != nil {
					t.Fatalf("%s auth response: %v", method, err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Retry-After") != "" ||
					resp.Header.Get("WWW-Authenticate") == "" || string(body) != "401 Unauthorized\n" || calls.Load() != 0 {
					t.Fatalf("%s saturation masked auth: status=%d headers=%v body=%q err=%v", method, resp.StatusCode, resp.Header, body, err)
				}
			}
			oversize, err := http.NewRequestWithContext(t.Context(), http.MethodGet, frontend.URL, strings.NewReader("oversize"))
			if err != nil {
				t.Fatal(err)
			}
			oversize.SetBasicAuth("alice", "pw")
			rejected, err := client.Do(oversize)
			if err != nil {
				t.Fatal(err)
			}
			_ = rejected.Body.Close()
			if rejected.ProtoMajor != 2 || rejected.StatusCode != http.StatusRequestEntityTooLarge ||
				rejected.Header.Get("Retry-After") != "" || calls.Load() != 0 {
				t.Fatalf("saturation masked the declared body limit: proto=%s status=%d headers=%v calls=%d",
					rejected.Proto, rejected.StatusCode, rejected.Header, calls.Load())
			}
			for _, request := range []struct {
				name, method, path, routeID string
				delivery                    bool
			}{
				{"proxy GET", http.MethodGet, "/", routeID, false},
				{"proxy POST", http.MethodPost, "/", routeID, false},
				{"static GET", http.MethodGet, "/asset.txt", staticRouteID, true},
			} {
				t.Run(request.name, func(t *testing.T) {
					var requestBody io.Reader
					if request.method == http.MethodPost {
						requestBody = strings.NewReader("probe")
					}
					req, err := http.NewRequest(request.method, frontend.URL+request.path, requestBody)
					if err != nil {
						t.Fatal(err)
					}
					req.SetBasicAuth("alice", "pw")
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer resp.Body.Close()
					body, err := io.ReadAll(resp.Body)
					if err != nil || resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" || len(body) != 0 || calls.Load() != 0 {
						t.Fatalf("status=%d headers=%v body=%q err=%v origin calls=%d", resp.StatusCode, resp.Header, body, err, calls.Load())
					}
					id := resp.Header.Get("X-Request-ID")
					deadline := time.Now().Add(time.Second)
					for id != "" && time.Now().Before(deadline) {
						for _, entry := range f.AccessLogTail.Snapshot(0) {
							if entry.RequestID != id {
								continue
							}
							if entry.PacingReason != "download_admission_queue_full" || entry.PacingDirection != "download" ||
								entry.PacingPool != "bulk" || entry.PacingTier != test.tier || entry.RouteID != request.routeID ||
								!entry.Route.Recorded || entry.DownloadDeliveryRefusal != request.delivery {
								t.Fatalf("incorrect Diagnose evidence for exact request: %+v", entry)
							}
							return
						}
						time.Sleep(time.Millisecond)
					}
					t.Fatalf("no access record for request ID %q", id)
				})
			}
		})
	}
}

// This loopback test qualifies body accounting and integrity, not a wire-rate
// or reclaim latency target. Both named locations share a parent per direction.
func testPacingSubpoolsHTTP123(t *testing.T, startFrontend func(*testing.T, int, http.Handler) (*http.Client, string, func())) {
	t.Helper()
	const payloadSize = 384 << 10
	parent := downloadbudget.Policy{Rate: 4_000_000, Burst: downloadbudget.MaxChunk}
	child := downloadbudget.Policy{Rate: 3_000_000, Burst: downloadbudget.MaxChunk}
	policies := []downloadbudget.SubpoolPolicy{
		{Name: "media", Policy: child, ReservedRateBytesPerSecond: 2_400_000},
		{Name: "exports", Policy: child, ReservedRateBytesPerSecond: 1_600_000},
	}
	frontBody := bytes.Repeat([]byte{1, 2, 3, 4}, payloadSize/4)
	wantUpload := fmt.Sprintf("%x", sha256.Sum256(frontBody))
	wantDownload := make(map[string][sha256.Size]byte)
	upstreams := make(map[string]string)
	for i, name := range []string{"media", "exports", "direct"} {
		payload := bytes.Repeat([]byte{byte(i + 5)}, payloadSize)
		wantDownload[name] = sha256.Sum256(payload)
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				sum := sha256.New()
				if n, err := io.Copy(sum, r.Body); n != payloadSize || err != nil {
					http.Error(w, "upload not received", http.StatusBadGateway)
					return
				}
				w.Header().Set("X-Body-SHA256", fmt.Sprintf("%x", sum.Sum(nil)))
			}
			_, _ = w.Write(payload)
		}))
		t.Cleanup(backend.Close)
		upstreams[name] = backend.URL
	}
	for _, protocol := range []int{1, 2, 3} {
		for _, lending := range []bool{false, true} {
			t.Run(fmt.Sprintf("HTTP/%d/lending=%t", protocol, lending), func(t *testing.T) {
				f, cleanup := minimalFactory(t)
				t.Cleanup(cleanup)
				newPools := func() *downloadbudget.SubpoolManager {
					m, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(m.Close)
					if err := m.ConfigureWithLending(parent, policies, lending); err != nil {
						t.Fatal(err)
					}
					return m
				}
				f.DownloadSubpools, f.UploadSubpools = newPools(), newPools()
				f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
				f.UploadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
				c := config.ProxyTarget(upstreams["direct"], ":0")
				configChildren := make(map[string]config.PacingSubpoolConfig, len(policies))
				for _, p := range policies {
					configChildren[p.Name] = config.PacingSubpoolConfig{
						RateBytesPerSecond: p.Policy.Rate, BurstBytes: p.Policy.Burst,
						ReservedRateBytesPerSecond: p.ReservedRateBytesPerSecond,
					}
				}
				c.DownloadPacing = &config.DownloadPacingConfig{
					Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
					LendUnusedCapacity: lending, Subpools: configChildren,
				}
				c.UploadPacing = &config.UploadPacingConfig{
					Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
					LendUnusedCapacity: lending, Subpools: configChildren,
					AdmissionTimeout: config.Duration(3 * time.Second),
				}
				for _, p := range policies {
					c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
						Match:               config.MatchConfig{Type: "exact", Path: "/" + p.Name, Methods: []string{http.MethodPost}},
						ProxyPass:           upstreams[p.Name],
						UploadPacingMethods: []string{http.MethodPost}, UploadPacingSubpool: p.Name,
						DownloadPacingPost: true, DownloadPacingSubpool: p.Name,
					})
				}
				direct := &c.Servers[0].Locations[0]
				direct.UploadPacingMethods = []string{http.MethodPost}
				direct.DownloadPacingPost = true
				c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
					Match: config.MatchConfig{Type: "exact", Path: "/interactive"}, Return: http.StatusNoContent,
				})
				handlers, _, err := f.Build(context.Background(), c, true)
				if err != nil {
					t.Fatal(err)
				}
				h := handlers[":0"]
				client, base, closeFrontend := startFrontend(t, protocol, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					budget, lease, err := f.UploadBudget.SelectTrackedWith(func() {})
					if lease != nil {
						defer lease.Done()
					}
					ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
					owner := reqdeadline.NewForRequest(w, r)
					defer owner.End()
					h.ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
				}))
				defer closeFrontend()

				clientRequest := func(method, name string, slot int) {
					var body io.Reader
					if method == http.MethodPost {
						if slot%2 == 0 {
							body = bytes.NewReader(frontBody)
						} else {
							body = io.LimitReader(bytes.NewReader(frontBody), payloadSize)
						}
					}
					req, err := http.NewRequest(method, base+"/"+name, body)
					if err != nil {
						t.Error(err)
						return
					}
					resp, err := client.Do(req)
					if err != nil {
						t.Errorf("%s %s: %v", method, name, err)
						return
					}
					defer resp.Body.Close()
					data, err := io.ReadAll(resp.Body)
					if err != nil || resp.ProtoMajor != protocol {
						t.Errorf("%s %s: protocol %s, error %v", method, name, resp.Proto, err)
						return
					}
					if name == "interactive" {
						if resp.StatusCode != http.StatusNoContent || len(data) != 0 {
							t.Errorf("interactive route: status %d, bytes %d", resp.StatusCode, len(data))
						}
						return
					}
					if resp.StatusCode != http.StatusOK || sha256.Sum256(data) != wantDownload[name] ||
						(method == http.MethodPost && resp.Header.Get("X-Body-SHA256") != wantUpload) {
						t.Errorf("%s %s: status %d, bytes %d, upload digest %q", method, name, resp.StatusCode, len(data), resp.Header.Get("X-Body-SHA256"))
					}
				}
				snapshot := func(m *downloadbudget.SubpoolManager) map[string]downloadbudget.Snapshot {
					out := map[string]downloadbudget.Snapshot{"parent": m.Snapshot()}
					for _, s := range m.LiveSubpoolSnapshots() {
						out[s.Name] = s.Snapshot
					}
					return out
				}
				const perPool = 3
				for _, paths := range [][]string{{"media"}, {"exports"}, {"direct"}, {"media", "exports", "direct"}} {
					// A solo child must enforce its own cap even with idle parent
					// credit. Snapshot only between fully settled windows.
					before := []map[string]downloadbudget.Snapshot{snapshot(f.UploadSubpools), snapshot(f.DownloadSubpools)}
					start := time.Now()
					var wg sync.WaitGroup
					for _, path := range paths {
						for i := range perPool {
							wg.Go(func() { clientRequest(http.MethodPost, path, i) })
						}
					}
					wg.Go(func() { clientRequest(http.MethodGet, "interactive", 0) })
					wg.Wait()
					elapsed := time.Since(start)
					want := map[string]uint64{"parent": uint64(len(paths) * perPool * payloadSize)}
					for _, path := range paths {
						if path != "direct" {
							want[path] = perPool * payloadSize
						}
					}
					for i, m := range []*downloadbudget.SubpoolManager{f.UploadSubpools, f.DownloadSubpools} {
						for name, current := range snapshot(m) {
							previous := before[i][name]
							carry := previous.Policy.Burst
							limit := float64(carry) + elapsed.Seconds()*float64(current.Policy.Rate)
							charged := current.ChargedBytes - previous.ChargedBytes
							if charged != want[name] || float64(charged) > limit ||
								previous.ReservedBytes != 0 || current.ReservedBytes != 0 {
								t.Errorf("paths %v direction %d %s: charged %d, want %d, cap %.0f (%d carried credit, %s elapsed); before=%+v after=%+v",
									paths, i, name, charged, want[name], limit, carry, elapsed, previous, current)
							}
						}
					}
				}
			})
		}
	}
}
