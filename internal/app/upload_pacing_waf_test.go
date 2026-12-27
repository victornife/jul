// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

func TestUnpacedUploadReplaysCompleteInspectedBody(t *testing.T) {
	const payload = "complete inspected body"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if data, err := io.ReadAll(r.Body); err != nil || string(data) != payload {
			t.Errorf("origin body=%q, err=%v", data, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	_, _, frontend := uploadPacingFrontend(t, backend.URL, nil, func(c *config.Config) {
		budget := config.Size(8 << 30)
		c.Global.Inspection.MaxBufferedBytes = &budget
		c.Servers[0].Locations[0].WAF = &config.WAFConfig{
			Enabled: true, Mode: "block",
			InlineRules: `SecRequestBodyAccess On
SecRule REQUEST_HEADERS:X-Probe "@streq attack" "id:9720,phase:2,deny,status:403"`,
		}
	})
	// Hide the length so both inspection and the replay reader need EOF.
	body := io.NopCloser(strings.NewReader(payload))
	resp, err := frontend.Client().Post(frontend.URL, "text/plain", body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("unpaced WAF upload returned %d", resp.StatusCode)
	}
}

// Header-only WAF rules decide before upload admission, so an exhausted
// upload budget never turns their 403 into a pacing 429.
func TestUploadPacingKeepsHeaderOnlyWAFRefusal(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) }))
	defer backend.Close()
	const burst = 64 << 10
	f, manager, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1, BurstBytes: burst,
		AdmissionTimeout: config.Duration(50 * time.Millisecond),
	}, func(c *config.Config) {
		budget := config.Size(8 << 30)
		c.Global.Inspection.MaxBufferedBytes = &budget
		c.Servers[0].Locations[0].WAF = &config.WAFConfig{
			Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden,
			InlineRules: `SecRule REQUEST_HEADERS:X-Probe "@streq attack" "id:9711,phase:1,deny,status:403,log"`,
		}
	})
	drainUploadBucket(t, manager, burst)
	post := func(probe string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, frontend.URL+"/upload", strings.NewReader("payload"))
		req.Header.Set("X-Probe", probe)
		resp, err := frontend.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	if resp := post("attack"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("header-only WAF denial = %d, want 403", resp.StatusCode)
	}
	// Admission still precedes the WAF body read for allowed headers.
	if resp := post("benign"); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("admission refusal = %d retry=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if calls.Load() != 0 {
		t.Fatalf("refused uploads reached the origin %d times", calls.Load())
	}
	var refusal bool
	for _, e := range f.AccessLogTail.Snapshot(0) {
		refusal = refusal || (e.Status == http.StatusTooManyRequests && e.PacingReason == "upload_admission_timeout")
	}
	if !refusal {
		t.Fatalf("admission refusal not attributed: %+v", f.AccessLogTail.Snapshot(0))
	}
}

func TestNamedUploadRefusesBeforeWAFBodyReadAndContinue(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	const burst = 64 << 10
	f, _, frontend := uploadPacingFrontend(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 100_000, BurstBytes: burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"exports": {RateBytesPerSecond: 50_000, BurstBytes: burst},
		},
	}, func(c *config.Config) {
		budget := config.Size(8 << 30)
		c.Global.Inspection.MaxBufferedBytes = &budget
		loc := &c.Servers[0].Locations[0]
		loc.UploadPacingSubpool = "exports"
		loc.WAF = &config.WAFConfig{
			Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden,
			InlineRules: `SecRequestBodyAccess On
SecRule REQUEST_HEADERS:X-Probe "@streq attack" "id:9711,phase:1,deny,status:403,log"`,
		}

	})
	for _, test := range []struct {
		probe string
		want  int
	}{
		{probe: "attack", want: http.StatusForbidden},
		{probe: "benign", want: http.StatusMethodNotAllowed},
	} {
		req, err := http.NewRequest(http.MethodGet, frontend.URL+"/upload", strings.NewReader("unexpected payload"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Probe", test.probe)
		req.Header.Set("Expect", "100-continue")
		var continued atomic.Bool
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			Got100Continue: func() { continued.Store(true) },
		}))
		resp, err := frontend.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != test.want || continued.Load() ||
			(test.want == http.StatusMethodNotAllowed && resp.Header.Get("Allow") != "POST, PUT") {
			t.Fatalf("probe=%s status=%d allow=%q sent 100 Continue=%t", test.probe, resp.StatusCode, resp.Header.Get("Allow"), continued.Load())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("refusals reached the origin %d times", calls.Load())
	}
	for _, e := range f.AccessLogTail.Snapshot(0) {
		if e.Status == http.StatusMethodNotAllowed && e.PacingReason == "upload_unsupported_method" {
			return
		}
	}
	t.Fatalf("named refusal not attributed: %+v", f.AccessLogTail.Snapshot(0))
}

func TestPendingNamedUploadRemovalPreservesHeaderWAF(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(backend.Close)
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	pools := pacingTestSubpoolManager(t)
	f.UploadSubpools = pools
	parent := pools.Snapshot().Policy
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: parent.Burst},
		},
	}
	budget := config.Size(8 << 30)
	cfg.Global.Inspection.MaxBufferedBytes = &budget
	loc := &cfg.Servers[0].Locations[0]
	loc.UploadPacingMethods, loc.UploadPacingSubpool = []string{http.MethodPost}, "bulk"
	loc.WAF = &config.WAFConfig{
		Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden,
		InlineRules: `SecRequestBodyAccess On
SecRule REQUEST_HEADERS:X-Probe "@streq attack" "id:9711,phase:1,deny,status:403,log"`,
	}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	bindings := downloadbudget.GenerationPoolBindings{Upload: pools.SnapshotBindings()}
	removal, err := pools.PrepareConfiguration(parent, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(removal.Release)
	frontend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := downloadbudget.WithGenerationPoolBindings(r.Context(), bindings)
		ctx = downloadbudget.WithUploadSelection(ctx, downloadbudget.Selection{})
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		handlers[":0"].ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
	}))
	t.Cleanup(frontend.Close)
	for _, test := range []struct {
		probe, pacingReason string
		status              int
	}{
		{probe: "attack", status: http.StatusForbidden},
		{probe: "benign", status: http.StatusServiceUnavailable, pacingReason: "upload_transition"},
	} {
		req, err := http.NewRequest(http.MethodPost, frontend.URL, strings.NewReader("unread"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Probe", test.probe)
		req.Header.Set("Expect", "100-continue")
		var continued atomic.Bool
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			Got100Continue: func() { continued.Store(true) },
		}))
		resp, err := frontend.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		entries := f.AccessLogTail.Snapshot(1)
		if resp.StatusCode != test.status || continued.Load() || calls.Load() != 0 ||
			len(entries) != 1 || entries[0].PacingReason != test.pacingReason {
			t.Fatalf("probe=%s status=%d continue=%t origin=%d entries=%+v",
				test.probe, resp.StatusCode, continued.Load(), calls.Load(), entries)
		}
	}
}
