// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

// TestDownloadPacingLowRateContentionMeasurement records grant reservations,
// waiter peaks, small-response latency and accepted-body accounting while
// large POST exports saturate a low-rate shared budget.
func TestDownloadPacingLowRateContentionMeasurement(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-second low-rate measurement")
	}
	const (
		rate       = 256 << 10
		burst      = 64 << 10
		largeCount = 16
		largeSize  = 64 << 10
		smallSize  = 1 << 10
		smallCount = 40
	)
	// Incompressible payloads make accepted encoded bytes equal body bytes.
	random := rand.NewChaCha8([32]byte{7, 6, 8})
	large := make([]byte, largeSize)
	small := make([]byte, smallSize)
	_, _ = random.Read(large)
	_, _ = random.Read(small)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write(large)
			return
		}
		_, _ = w.Write(small)
	}))
	defer backend.Close()

	for _, protocol := range []string{"HTTP/1.1", "HTTP/2"} {
		t.Run(protocol, func(t *testing.T) {
			f, cleanup := minimalFactory(t)
			defer cleanup()
			manager, err := downloadbudget.NewManager(downloadbudget.MaxWaiters, downloadbudget.MaxOutstanding)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			policy := &downloadbudget.Policy{Rate: rate, Burst: burst}
			publication, err := manager.PreparePublication(context.Background(), policy)
			if err != nil {
				t.Fatal(err)
			}
			publication.Commit()
			publication.Release()
			f.DownloadBudget = manager
			cfg := config.ProxyTarget(backend.URL, ":0")
			cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: rate, BurstBytes: burst}
			cfg.Servers[0].Locations[0].DownloadPacingPost = true
			handlers, _, err := f.Build(context.Background(), cfg, true)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(handlers[":0"])
			server.Config.ConnContext = reqdeadline.ConnContext
			if protocol == "HTTP/2" {
				server.EnableHTTP2 = true
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			client := server.Client()
			client.Timeout = 30 * time.Second

			var peak struct {
				sync.Mutex
				reserved    int64
				outstanding int
				waiters     int
			}
			stopSampling := make(chan struct{})
			sampled := make(chan struct{})
			go func() {
				defer close(sampled)
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopSampling:
						return
					case <-ticker.C:
					}
					s := manager.Current().Snapshot()
					peak.Lock()
					peak.reserved = max(peak.reserved, s.ReservedBytes)
					peak.outstanding = max(peak.outstanding, s.Outstanding)
					peak.waiters = max(peak.waiters, s.Waiters)
					peak.Unlock()
				}
			}()

			before := manager.Current().Snapshot().ChargedBytes
			fetch := func(method string, want []byte) (time.Duration, int) {
				startedAt := time.Now()
				request, err := http.NewRequest(method, server.URL+"/", nil)
				if err != nil {
					t.Error(err)
					return 0, 0
				}
				response, err := client.Do(request)
				if err != nil {
					t.Error(err)
					return 0, 0
				}
				data, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != http.StatusOK || !bytes.Equal(data, want) {
					t.Errorf("%s status=%d bytes=%d error=%v", method, response.StatusCode, len(data), err)
				}
				return time.Since(startedAt), len(data)
			}

			var wg sync.WaitGroup
			var mu sync.Mutex
			received := 0
			startedAt := time.Now()
			for range largeCount {
				wg.Go(func() {
					_, n := fetch(http.MethodPost, large)
					mu.Lock()
					received += n
					mu.Unlock()
				})
			}
			// Let the exports exhaust the burst before sampling small responses.
			time.Sleep(300 * time.Millisecond)
			latencies := make([]time.Duration, 0, smallCount)
			for range smallCount {
				latency, n := fetch(http.MethodGet, small)
				latencies = append(latencies, latency)
				mu.Lock()
				received += n
				mu.Unlock()
				time.Sleep(50 * time.Millisecond)
			}
			wg.Wait()
			elapsed := time.Since(startedAt)
			close(stopSampling)
			<-sampled

			wantCharged := before + uint64(received)
			deadline := time.Now().Add(2 * time.Second)
			snapshot := manager.Current().Snapshot()
			for (snapshot.ChargedBytes != wantCharged || snapshot.Outstanding != 0) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
				snapshot = manager.Current().Snapshot()
			}
			slices.Sort(latencies)
			// Nearest-rank percentiles; the maximum is reported separately.
			rank := func(p int) time.Duration { return latencies[(len(latencies)*p+99)/100-1] }
			p50, p95, maxLatency := rank(50), rank(95), latencies[len(latencies)-1]
			peak.Lock()
			defer peak.Unlock()
			t.Logf("rate=%dB/s burst=%dB large=%dx%dB small=%dx%dB elapsed=%s peak_reserved=%dB peak_outstanding=%d peak_waiters=%d small_p50=%s small_p95=%s small_max=%s charged=%dB received=%dB",
				rate, burst, largeCount, largeSize, smallCount, smallSize, elapsed.Round(time.Millisecond),
				peak.reserved, peak.outstanding, peak.waiters, p50.Round(time.Millisecond),
				p95.Round(time.Millisecond), maxLatency.Round(time.Millisecond),
				snapshot.ChargedBytes-before, received)

			if snapshot.ChargedBytes != wantCharged || snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
				t.Fatalf("accounting charged=%d want=%d outstanding=%d reserved=%d",
					snapshot.ChargedBytes, wantCharged, snapshot.Outstanding, snapshot.ReservedBytes)
			}
			// Total bytes beyond the initial burst cannot be accepted faster
			// than the configured rate; allow scheduling slack only.
			if minimum := time.Duration(int64(received-burst) * int64(time.Second) / rate); elapsed < minimum*9/10 {
				t.Fatalf("elapsed %s below rate floor %s", elapsed, minimum)
			}
			// Reservations stay far below the 64 MiB outstanding ceiling:
			// at most one maximum chunk per concurrent response.
			if limit := int64(largeCount+1) * downloadbudget.MaxChunk; peak.reserved > limit {
				t.Fatalf("peak reserved=%d exceeds %d", peak.reserved, limit)
			}
			if peak.outstanding > largeCount+1 || peak.waiters > largeCount+1 {
				t.Fatalf("peak outstanding=%d waiters=%d exceed one per response", peak.outstanding, peak.waiters)
			}
			// Tiny/short-grant priority keeps 1 KiB responses responsive while
			// 1 MiB of exports drains at 256 KiB/s.
			if p95 > time.Second {
				t.Fatalf("small-response p95=%s under contention", p95)
			}
		})
	}
}
