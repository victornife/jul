// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
)

// throttled limits a stream to rate bytes per second, as a constrained link.
type throttled struct {
	r     io.Reader
	rate  int64
	start time.Time
	n     int64
}

func (t *throttled) Read(p []byte) (int, error) {
	if t.start.IsZero() {
		t.start = time.Now()
	}
	if ahead := time.Duration(float64(t.n)/float64(t.rate)*float64(time.Second)) - time.Since(t.start); ahead > 0 {
		time.Sleep(ahead)
	}
	n, err := t.r.Read(p[:min(len(p), 32<<10)])
	t.n += int64(n)
	return n, err
}

type latencySummary struct {
	Samples int     `json:"samples"`
	P50Ms   float64 `json:"p50_ms"`
	P95Ms   float64 `json:"p95_ms"`
	P99Ms   float64 `json:"p99_ms"`
	MaxMs   float64 `json:"max_ms"`
	Errors  int     `json:"errors"`
}

func summarize(samples []time.Duration, errors int) latencySummary {
	s := latencySummary{Samples: len(samples), Errors: errors}
	if len(samples) == 0 {
		return s
	}
	slices.Sort(samples)
	at := func(q float64) float64 {
		i := int(math.Ceil(q*float64(len(samples)))) - 1
		return float64(samples[max(0, i)].Microseconds()) / 1000
	}
	s.P50Ms, s.P95Ms, s.P99Ms, s.MaxMs = at(0.50), at(0.95), at(0.99), float64(samples[len(samples)-1].Microseconds())/1000
	return s
}

type largeUploadResult struct {
	Protocol          string         `json:"protocol"`
	Scenario          string         `json:"scenario"`
	Pacing            bool           `json:"pacing"`
	Bytes             int64          `json:"bytes"`
	ConfiguredRateBps int64          `json:"configured_rate_bytes_per_second"`
	ClientLinkBps     int64          `json:"client_link_bytes_per_second,omitempty"`
	OriginReadBps     int64          `json:"origin_read_bytes_per_second,omitempty"`
	Seconds           float64        `json:"seconds"`
	AchievedBps       float64        `json:"achieved_bytes_per_second"`
	Status            int            `json:"status"`
	DigestMatch       bool           `json:"sha256_match"`
	ChargedBytes      uint64         `json:"charged_bytes"`
	ReceivedBytes     int64          `json:"received_bytes"`
	BudgetWaits       uint64         `json:"budget_waits"`
	HeapGrowthPeakMiB float64        `json:"heap_inuse_growth_peak_mib"`
	GoroutinesPeak    int            `json:"goroutines_peak"`
	GoroutinesBase    int            `json:"goroutines_base"`
	SiblingGET        latencySummary `json:"sibling_paced_get"`
	API               latencySummary `json:"api_204"`
	Refusals          int            `json:"refusals_or_terminations"`
}

// TestUploadPacingLargeStreamQualification streams a 2 GB-class unsized
// upload per protocol while paced downloads and an API route keep serving,
// then repeats it behind a constrained client link and a slow origin. It is
// opt-in: JUL_UPLOAD_QUALIFICATION_BYTES sets the large body size and
// JUL_UPLOAD_QUALIFICATION_OUT receives the JSON evidence.
func TestUploadPacingLargeStreamQualification(t *testing.T) {
	size, _ := strconv.ParseInt(os.Getenv("JUL_UPLOAD_QUALIFICATION_BYTES"), 10, 64)
	if size <= 0 {
		t.Skip("set JUL_UPLOAD_QUALIFICATION_BYTES to run the large-upload qualification")
	}
	const rate = 96 << 20
	scenarios := []struct {
		name               string
		bytes              int64
		clientBps, origBps int64
		pacingOff          bool
	}{
		// Baselines: sibling and API latency with no upload in flight, and
		// the constrained-link upload with both pacing sections disabled.
		{name: "api_only", bytes: 0},
		{name: "pacing_off_constrained_client_link", bytes: size / 16, clientBps: 24 << 20, pacingOff: true},
		{name: "large", bytes: size},
		// The client link is slower than the budget: pacing never stalls it.
		{name: "constrained_client_link", bytes: size / 16, clientBps: 24 << 20},
		// The origin reads slower than the budget: backpressure holds memory.
		{name: "slow_origin", bytes: size / 16, origBps: 24 << 20},
	}
	var results []largeUploadResult
	for _, protocol := range []int{1, 2, 3} {
		for _, sc := range scenarios {
			name := fmt.Sprintf("HTTP/%d %s", protocol, sc.name)
			t.Run(name, func(t *testing.T) {
				results = append(results, runLargeUpload(t, protocol, sc.name, sc.bytes, rate, sc.clientBps, sc.origBps, !sc.pacingOff))
			})
		}
	}
	if out := os.Getenv("JUL_UPLOAD_QUALIFICATION_OUT"); out != "" {
		data, _ := json.MarshalIndent(map[string]any{
			"go": runtime.Version(), "goos": runtime.GOOS, "goarch": runtime.GOARCH, "cpus": runtime.NumCPU(),
			"results": results,
		}, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// sampleEvery spaces sibling and API probes; dense enough for a p99 over a
// few seconds of transfer.
const sampleEvery = 20 * time.Millisecond

// apiOnlyWindow is how long the api_only baseline samples with no upload.
const apiOnlyWindow = 5 * time.Second

func runLargeUpload(t *testing.T, protocol int, scenario string, size, rate, clientBps, originBps int64, pacing bool) largeUploadResult {
	small := make([]byte, 4<<10)
	var received atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(small)
			return
		}
		var body io.Reader = r.Body
		if originBps > 0 {
			body = &throttled{r: r.Body, rate: originBps}
		}
		sum := sha256.New()
		n, err := io.Copy(sum, body)
		received.Store(n)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("X-Sum", hex.EncodeToString(sum.Sum(nil)))
		w.WriteHeader(http.StatusCreated)
	}))
	defer backend.Close()
	f, manager, h := uploadPacingHandler(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: rate, BurstBytes: 1 << 20,
		AdmissionTimeout: config.Duration(time.Second), ReadStallTimeout: config.Duration(10 * time.Second),
		MaxUploadDuration: config.Duration(time.Hour),
	}, func(c *config.Config) {
		c.Servers[0].Locations[0].ClientMaxBodySize = config.Size(size + 1)
		c.DownloadPacing = &config.DownloadPacingConfig{Enabled: pacing, RateBytesPerSecond: 64 << 20, BurstBytes: 64 << 10}
		c.UploadPacing.Enabled = pacing
		api := config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/api/"}, Return: http.StatusNoContent}
		c.Servers[0].Locations = append([]config.LocationConfig{api}, c.Servers[0].Locations...)
	})
	frontend := startUploadFrontend(t, protocol, h)
	defer frontend.close()
	frontend.client.Timeout = 0

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	baseHeap, baseG := ms.HeapInuse, runtime.NumGoroutine()
	var peakHeap uint64
	var peakG int
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				runtime.ReadMemStats(&ms)
				peakHeap = max(peakHeap, ms.HeapInuse)
				peakG = max(peakG, runtime.NumGoroutine())
			}
		}
	})
	var getLat, apiLat []time.Duration
	getCh, apiCh := make(chan time.Duration, 1<<16), make(chan time.Duration, 1<<16)
	var getE, apiE atomic.Int64
	sample := func(path string, want int, out chan<- time.Duration, errs *atomic.Int64) {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(sampleEvery):
				}
				start := time.Now()
				resp, err := frontend.client.Get(frontend.base + path)
				if err == nil {
					_, err = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != want {
						err = fmt.Errorf("status %d", resp.StatusCode)
					}
				}
				if err != nil {
					errs.Add(1)
					continue
				}
				out <- time.Since(start)
			}
		})
	}
	sample("/download", http.StatusOK, getCh, &getE)
	sample("/api/health", http.StatusNoContent, apiCh, &apiE)

	if size == 0 {
		time.Sleep(apiOnlyWindow)
		close(stop)
		wg.Wait()
		close(getCh)
		close(apiCh)
		for d := range getCh {
			getLat = append(getLat, d)
		}
		for d := range apiCh {
			apiLat = append(apiLat, d)
		}
		res := largeUploadResult{
			Protocol: fmt.Sprintf("HTTP/%d", protocol), Scenario: scenario, Pacing: pacing, ConfiguredRateBps: rate,
			Seconds: apiOnlyWindow.Seconds(), GoroutinesPeak: peakG, GoroutinesBase: baseG,
			HeapGrowthPeakMiB: float64(int64(peakHeap)-int64(baseHeap)) / (1 << 20),
			SiblingGET:        summarize(getLat, int(getE.Load())), API: summarize(apiLat, int(apiE.Load())),
		}
		t.Logf("%+v", res)
		if res.SiblingGET.Errors != 0 || res.API.Errors != 0 {
			t.Errorf("baseline errors: sibling=%d api=%d", res.SiblingGET.Errors, res.API.Errors)
		}
		return res
	}
	stream := newGeneratedStream(int(size), 7)
	var body io.Reader = stream
	if clientBps > 0 {
		body = &throttled{r: stream, rate: clientBps}
	}
	req, _ := http.NewRequest(http.MethodPut, frontend.base+"/objects", body)
	start := time.Now()
	resp, err := frontend.client.Do(req)
	elapsed := time.Since(start)
	status := 0
	var sum string
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		status, sum = resp.StatusCode, resp.Header.Get("X-Sum")
	} else {
		t.Errorf("upload: %v", err)
	}
	close(stop)
	wg.Wait()
	close(getCh)
	close(apiCh)
	for d := range getCh {
		getLat = append(getLat, d)
	}
	for d := range apiCh {
		apiLat = append(apiLat, d)
	}
	getErrs, apiErrs := int(getE.Load()), int(apiE.Load())

	var snap downloadbudget.Snapshot
	if current := manager.Current(); current != nil {
		snap = current.Snapshot()
	}
	refusals := 0
	for _, e := range f.AccessLogTail.Snapshot(0) {
		if e.Status == http.StatusTooManyRequests || e.PacingReason != "" {
			refusals++
		}
	}
	res := largeUploadResult{
		Protocol: fmt.Sprintf("HTTP/%d", protocol), Scenario: scenario, Pacing: pacing, Bytes: size,
		ConfiguredRateBps: rate, ClientLinkBps: clientBps, OriginReadBps: originBps,
		Seconds: elapsed.Seconds(), AchievedBps: float64(size) / elapsed.Seconds(),
		Status: status, DigestMatch: sum == hex.EncodeToString(stream.sum.Sum(nil)),
		ChargedBytes: snap.ChargedBytes, ReceivedBytes: received.Load(), BudgetWaits: snap.Waits,
		HeapGrowthPeakMiB: float64(int64(peakHeap)-int64(baseHeap)) / (1 << 20),
		GoroutinesPeak:    peakG, GoroutinesBase: baseG,
		SiblingGET: summarize(getLat, getErrs), API: summarize(apiLat, apiErrs), Refusals: refusals,
	}
	t.Logf("%+v", res)
	wantCharged := uint64(size)
	if !pacing {
		wantCharged = 0
	}
	if status != http.StatusCreated || !res.DigestMatch || res.ReceivedBytes != size || res.ChargedBytes != wantCharged {
		t.Errorf("integrity: status=%d digest=%t received=%d charged=%d sent=%d", status, res.DigestMatch, res.ReceivedBytes, res.ChargedBytes, size)
	}
	if res.Refusals != 0 || res.SiblingGET.Errors != 0 || res.API.Errors != 0 {
		t.Errorf("refusals=%d sibling errors=%d api errors=%d", res.Refusals, res.SiblingGET.Errors, res.API.Errors)
	}
	// The budget is the ceiling: one burst of credit plus 2% timing slack.
	if limit := float64(rate)*1.02 + float64(1<<20)/elapsed.Seconds(); res.AchievedBps > limit {
		t.Errorf("achieved %.0f B/s above the %d B/s budget", res.AchievedBps, rate)
	}
	if res.HeapGrowthPeakMiB > 128 {
		t.Errorf("heap grew %.1f MiB while streaming; buffering is not bounded", res.HeapGrowthPeakMiB)
	}
	if res.SiblingGET.P95Ms > 150 || res.API.P95Ms > 150 || res.SiblingGET.P99Ms > 250 || res.API.P99Ms > 250 {
		t.Errorf("sibling p95/p99 %.1f/%.1fms, api p95/p99 %.1f/%.1fms; pacing delayed unrelated requests",
			res.SiblingGET.P95Ms, res.SiblingGET.P99Ms, res.API.P95Ms, res.API.P99Ms)
	}
	return res
}
