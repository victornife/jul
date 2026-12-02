// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
)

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
