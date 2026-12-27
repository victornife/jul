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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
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
	mw := uploadPacingMiddleware(cfg, config.ServerConfig{}, loc, subpools, nil)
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
			manager, err := downloadbudget.NewSubpoolManager(
				downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk},
				downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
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

func TestNamedDownloadPostRetainsPublicationLeaseWithoutHoldingTransfer(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	entered, release := make(chan struct{}), make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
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
	budget, lease, err := f.DownloadBudget.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	frontend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		}
	}()
	go func() {
		response, err := client.Post(frontend.URL, "text/plain", strings.NewReader("probe"))
		if err == nil {
			err = response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				err = fmt.Errorf("POST status=%d, want 204", response.StatusCode)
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
}

func TestNamedPacingRoutesRejectMethodsWithoutDispatch(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.UploadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	f.UploadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	c := config.ProxyTarget(origin.URL, ":0")
	pools := map[string]config.PacingSubpoolConfig{
		"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
	}
	c.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, Subpools: pools}
	c.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk, Subpools: pools}
	c.Servers[0].Locations = append(c.Servers[0].Locations,
		config.LocationConfig{
			Match: config.MatchConfig{Type: "exact", Path: "/download"}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk",
		}, config.LocationConfig{
			Match: config.MatchConfig{Type: "exact", Path: "/upload"}, ProxyPass: origin.URL,
			UploadPacingSubpool: "bulk", UploadPacingMethods: []string{http.MethodPut},
		}, config.LocationConfig{
			Match: config.MatchConfig{Type: "exact", Path: "/dual"}, ProxyPass: origin.URL,
			DownloadPacingSubpool: "bulk", DownloadPacingPost: true,
			UploadPacingSubpool: "bulk", UploadPacingMethods: []string{http.MethodPost, http.MethodPut},
			CORS: &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}},
		})
	handlers, _, err := f.Build(context.Background(), c, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		method, path, allow string
		status              int
		preflight, upgrade  bool
		dispatch            bool
	}{
		{method: "PUT", path: "/download", status: 405, allow: "GET, HEAD"},
		{method: "HEAD", path: "/download", status: 204, dispatch: true},
		{method: "GET", path: "/download", status: 503, upgrade: true},
		{method: "GET", path: "/upload", status: 405, allow: "PUT"},
		{method: "PROPFIND", path: "/upload", status: 405, allow: "PUT"},
		{method: "PUT", path: "/dual", status: 405, allow: "POST"},
		{method: "HEAD", path: "/dual", status: 405, allow: "POST"},
		{method: "OPTIONS", path: "/dual", status: 405, allow: "POST"},
		{method: "OPTIONS", path: "/dual", status: 204, preflight: true},
	} {
		t.Run(test.method+test.path+fmt.Sprint(test.status), func(t *testing.T) {
			req := httptest.NewRequest(test.method, "http://example.test"+test.path, nil)
			if test.preflight {
				req.Header.Set("Origin", "https://example.test")
				req.Header.Set("Access-Control-Request-Method", "POST")
			}
			if test.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
			}
			w, before := httptest.NewRecorder(), calls.Load()
			handlers[":0"].ServeHTTP(w, req)
			wantCalls := int64(0)
			if test.dispatch {
				wantCalls = 1
			}
			if w.Code != test.status || w.Header().Get("Allow") != test.allow || w.Body.Len() != 0 ||
				calls.Load()-before != wantCalls {
				t.Fatalf("status=%d headers=%v body=%q origin calls=%d", w.Code, w.Header(), w.Body.String(), calls.Load()-before)
			}
		})
	}
}

func TestNamedDownloadSaturationKeepsRequestAttribution(t *testing.T) {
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
	cfg.Servers[0].Locations[0].RouteID = &routeID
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
			resp, err := client.Post(frontend.URL, "text/plain", strings.NewReader("probe"))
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
						entry.PacingPool != "bulk" || entry.PacingTier != test.tier || entry.RouteID != routeID {
						t.Fatalf("incorrect Diagnose evidence for exact request: %+v", entry)
					}
					return
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatalf("no access record for request ID %q", id)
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

				const perPool = 3
				start := time.Now()
				var wg sync.WaitGroup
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
				for i := range perPool {
					wg.Go(func() { clientRequest(http.MethodPost, "media", i) })
					wg.Go(func() { clientRequest(http.MethodPost, "exports", i) })
				}
				wg.Go(func() { clientRequest(http.MethodGet, "direct", 0) })
				wg.Go(func() { clientRequest(http.MethodGet, "interactive", 0) })
				wg.Wait()

				elapsed := time.Since(start)
				check := func(name string, s downloadbudget.Snapshot, want uint64) {
					limit := float64(s.Policy.Burst) + elapsed.Seconds()*float64(s.Policy.Rate)
					if s.ChargedBytes != want || float64(s.ChargedBytes) > limit || s.ReservedBytes != 0 {
						t.Errorf("%s: got %+v, want %d charged bytes within %.0f-byte elapsed envelope", name, s, want, limit)
					}
				}
				check("upload parent", f.UploadSubpools.Snapshot(), 2*perPool*payloadSize)
				check("download parent", f.DownloadSubpools.Snapshot(), (2*perPool+1)*payloadSize)
				for _, direction := range []*downloadbudget.SubpoolManager{f.UploadSubpools, f.DownloadSubpools} {
					for _, s := range direction.LiveSubpoolSnapshots() {
						check(s.Name, s.Snapshot, perPool*payloadSize)
					}
				}
			})
		}
	}
}
