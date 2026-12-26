// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/middleware"
	"jul/internal/redact"
)

func TestLogTailWithholdsSensitiveOrUnboundedRateRoute(t *testing.T) {
	prev := redact.Global()
	t.Cleanup(func() { redact.Install(prev) })
	redact.Install(redact.NewState([]string{"secret-route-label"}, 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := middleware.NewRateLimiterStore(ctx, time.Minute, time.Minute)
	for _, routeID := range []string{"secret-route-label", strings.Repeat("x", 65)} {
		tail := NewLogTail(1)
		limiter := store.ObservedRateLimit(routeID, 1, 1, middleware.RateOwnerRoute, routeID, "ip", nil)
		handler := middleware.RequestID()(middleware.AccessLog(tail)(limiter(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if got := tail.Snapshot(1); len(got) != 1 || got[0].RateDecision != nil {
			t.Fatal("sensitive or unbounded rate route must not be retained")
		}
	}
}

func TestLogTailSnapshotNewestFirstAndLimit(t *testing.T) {
	lt := NewLogTail(8)
	for i := 0; i < 5; i++ {
		lt.record(LogEntry{Path: "/p", Status: 200 + i})
	}

	all := lt.Snapshot(0)
	if len(all) != 5 {
		t.Fatalf("snapshot len = %d, want 5", len(all))
	}
	if all[0].Status != 204 {
		t.Errorf("newest status = %d, want 204 (newest-first)", all[0].Status)
	}
	if all[4].Status != 200 {
		t.Errorf("oldest status = %d, want 200", all[4].Status)
	}

	limited := lt.Snapshot(2)
	if len(limited) != 2 {
		t.Fatalf("limited len = %d, want 2", len(limited))
	}
	if limited[0].Status != 204 || limited[1].Status != 203 {
		t.Errorf("limited = %d,%d, want 204,203 (newest two)", limited[0].Status, limited[1].Status)
	}
}

func TestLogTailRingOverwrites(t *testing.T) {
	lt := NewLogTail(3)
	for i := 0; i < 6; i++ {
		lt.record(LogEntry{Status: i})
	}
	got := lt.Snapshot(0)
	if len(got) != 3 {
		t.Fatalf("snapshot len = %d, want 3 (bounded)", len(got))
	}
	// Newest-first: the last three recorded were 5,4,3.
	want := []int{5, 4, 3}
	for i, w := range want {
		if got[i].Status != w {
			t.Errorf("entry %d status = %d, want %d", i, got[i].Status, w)
		}
	}
}

func TestLogTailExactRequestSurvivesWrapAndRejectsDuplicates(t *testing.T) {
	tail := NewLogTail(3)
	tail.record(LogEntry{RequestID: "retry", Status: 200})
	tail.record(LogEntry{RequestID: "other"})
	tail.record(LogEntry{RequestID: "retry", Status: 201})
	if entry, count := tail.LookupRequest("retry"); count != 2 || entry.RequestID != "" {
		t.Fatalf("full tail hid a duplicate: %+v, %d", entry, count)
	}
	// Replacing a slot with the same ID must not alter the duplicate count.
	tail.record(LogEntry{RequestID: "retry", Status: 202})
	if _, count := tail.LookupRequest("retry"); count != 2 {
		t.Fatalf("same-ID replacement changed count: %d", count)
	}
	tail.record(LogEntry{})
	tail.record(LogEntry{RequestID: "new"})
	if entry, count := tail.LookupRequest("retry"); count != 1 || entry.Status != 202 {
		t.Fatalf("surviving retry was not recovered: %+v, %d", entry, count)
	}
	tail.record(LogEntry{RequestID: "newest"})
	if _, count := tail.LookupRequest("retry"); count != 0 {
		t.Fatalf("evicted request remained indexed: %d", count)
	}
}

func TestLogTailLogRedactsAndNormalizes(t *testing.T) {
	lt := NewLogTail(4)
	lt.Log(middleware.AccessRecord{
		Time:      time.Now(),
		Method:    "GET",
		Host:      "api.example.com:8443",
		Path:      "/users/12345/orders?token=secret",
		Status:    200,
		Duration:  1500 * time.Microsecond,
		Client:    "203.0.113.7",
		Peer:      "203.0.113.7",
		UserAgent: "curl/8.4.0",
	})
	e := lt.Snapshot(0)[0]
	if e.Host != "api.example.com" {
		t.Errorf("host = %q, want port stripped", e.Host)
	}
	if e.Path != "/users/:id/orders" {
		t.Errorf("path = %q, want id redacted and query dropped", e.Path)
	}
	if e.UserAgent != "curl" {
		t.Errorf("user_agent = %q, want coarse family curl", e.UserAgent)
	}
	if e.DurationMs != 1.5 {
		t.Errorf("duration_ms = %v, want 1.5", e.DurationMs)
	}
	if e.ClientIP != "203.0.113.7" {
		t.Errorf("client_ip = %q, want preserved", e.ClientIP)
	}
	if e.PeerIP != "" {
		t.Errorf("peer_ip = %q, want omitted when it equals the client", e.PeerIP)
	}
	if h, p := TailForm("api.example.com:8443", "/users/12345/orders?token=secret"); h != e.Host || p != e.Path {
		t.Errorf("TailForm = %q %q, want the recorded %q %q", h, p, e.Host, e.Path)
	}
}

func TestLogTailUpstreamReasonIsBounded(t *testing.T) {
	lt := NewLogTail(4)
	for _, reason := range []string{"proxy_overloaded", "private backend data", ""} {
		lt.Log(middleware.AccessRecord{UpstreamReason: reason})
	}
	got := lt.Snapshot(0)
	for i, want := range []string{"", "unrecognized", "proxy_overloaded"} {
		if got[i].UpstreamReason != want {
			t.Errorf("reason %d = %q, want %q", i, got[i].UpstreamReason, want)
		}
	}
}

func TestLogTailPacingReasonIsBounded(t *testing.T) {
	lt := NewLogTail(4)
	for _, reason := range []string{"download_admission_timeout", "private data", ""} {
		lt.Log(middleware.AccessRecord{PacingReason: reason})
	}
	got := lt.Snapshot(0)
	for i, want := range []string{"", "unrecognized", "download_admission_timeout"} {
		if got[i].PacingReason != want {
			t.Errorf("reason %d = %q, want %q", i, got[i].PacingReason, want)
		}
	}
}

func TestLogTailPacingAttributionIsBounded(t *testing.T) {
	lt := NewLogTail(4)
	lt.Log(middleware.AccessRecord{
		PacingDirection: "download", PacingTier: "child", PacingPool: "exports",
	})
	lt.Log(middleware.AccessRecord{
		PacingDirection: "download", PacingTier: "child", PacingPool: "private/pool",
	})
	lt.Log(middleware.AccessRecord{
		PacingDirection: "unexpected", PacingTier: "child", PacingPool: "exports",
	})
	lt.Log(middleware.AccessRecord{Traffic: middleware.TrafficQuotaRejected})
	got := lt.Snapshot(0)
	if got[0].TrafficControl != "application_quota" || got[0].TrafficReason != "budget" {
		t.Fatalf("request-quota owner category was lost: %+v", got[0])
	}
	if got[3].PacingDirection != "download" || got[3].PacingTier != "child" || got[3].PacingPool != "exports" {
		t.Fatalf("valid attribution was lost: %+v", got[3])
	}
	for _, entry := range got[1:3] {
		if entry.PacingDirection != "" || entry.PacingTier != "" || entry.PacingPool != "" {
			t.Fatalf("invalid attribution was retained: %+v", entry)
		}
	}
}

func TestLogTailPacingPoolRedactionDropsAttribution(t *testing.T) {
	prev := redact.Global()
	t.Cleanup(func() { redact.Install(prev) })
	redact.Install(redact.NewState([]string{"secretpool"}, 0))
	lt := NewLogTail(1)
	lt.Log(middleware.AccessRecord{
		PacingDirection: "download", PacingTier: "child", PacingPool: "secretpool",
	})
	entry := lt.Snapshot(1)[0]
	if entry.PacingDirection != "" || entry.PacingTier != "" || entry.PacingPool != "" {
		t.Fatalf("sensitive pool attribution was retained: %+v", entry)
	}
}

func TestLogTailSubscribeDeliversAndUnsubscribe(t *testing.T) {
	lt := NewLogTail(4)
	ch, cancel := lt.Subscribe()

	lt.record(LogEntry{Path: "/live", Status: 201})
	select {
	case e := <-ch:
		if e.Path != "/live" {
			t.Errorf("delivered path = %q, want /live", e.Path)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live entry")
	}

	cancel()
	if _, ok := <-ch; ok {
		t.Error("channel should be closed after cancel")
	}
	// A second cancel must not panic.
	cancel()
	// Recording after unsubscribe must not block or panic.
	lt.record(LogEntry{Path: "/after"})
}

func TestLogTailSubscribeDropsForSlowReader(t *testing.T) {
	lt := NewLogTail(1024)
	ch, cancel := lt.Subscribe()
	defer cancel()
	// Flood well past the channel buffer without reading; record must never block.
	for i := 0; i < 5000; i++ {
		lt.record(LogEntry{Status: i})
	}
	// The buffer holds at most its capacity; the rest were dropped, not blocked.
	if len(ch) > cap(ch) {
		t.Fatalf("channel len %d exceeds cap %d", len(ch), cap(ch))
	}
}

func TestLogTailRendersAttemptHistory(t *testing.T) {
	tail := NewLogTail(4)
	rec := middleware.AccessRecord{Time: time.Now(), Status: 200, Generation: 9}
	for i, b := range []string{"a:1", "b:1", "c:1", "d:1"} {
		outcome := "upstream_connect_failed"
		if i == 1 {
			outcome = "invented_reason"
		}
		if i == 3 {
			outcome = middleware.AttemptOutcomeResponse
		}
		rec.Upstream.List[i] = middleware.UpstreamAttempt{Backend: b, Outcome: outcome}
	}
	rec.Upstream.List[1].TLSFailure = "unbounded transport error"
	rec.Upstream.List[2].Outcome = "upstream_tls_identity"
	rec.Upstream.List[2].TLSFailure = "hostname_mismatch"
	rec.Upstream.List[3].Status = 200
	rec.Upstream.List[3].TLSFailure = "unknown_authority"
	rec.Upstream.N, rec.Upstream.Total, rec.Upstream.Responder = 4, 5, "e:1"
	tail.Log(rec)
	tail.Log(middleware.AccessRecord{Time: time.Now(), Status: 200})

	got := tail.Snapshot(0)
	old, e := got[0], got[1]
	if old.Attempts != nil || old.AttemptsTotal != 0 || old.AttemptsTruncated || old.Responder != "" || old.Generation != 0 {
		t.Fatalf("record without attribution rendered %+v, want no attribution fields", old)
	}
	if e.Generation != 9 || e.AttemptsTotal != 5 || !e.AttemptsTruncated || e.Responder != "e:1" || len(e.Attempts) != 4 {
		t.Fatalf("entry = %+v, want generation 9, 5 total, truncated, responder e:1, 4 attempts", e)
	}
	want := []UpstreamAttemptEntry{
		{N: 1, Backend: "a:1", Outcome: "upstream_connect_failed"},
		{N: 2, Backend: "b:1", Outcome: "unrecognized"},
		{N: 3, Backend: "c:1", Outcome: "upstream_tls_identity", TLSFailure: "hostname_mismatch"},
		{N: 4, Backend: "d:1", Outcome: "response", Status: 200},
	}
	for i := range want {
		if e.Attempts[i] != want[i] {
			t.Fatalf("attempt %d = %+v, want %+v", i, e.Attempts[i], want[i])
		}
	}
}

func TestLogTailRetainsNoAttemptEvidence(t *testing.T) {
	tail := NewLogTail(1)
	rec := middleware.AccessRecord{Time: time.Now(), Status: 503, Generation: 9}
	rec.Upstream.NotAttempted = middleware.UpstreamNotAttemptedNoBackend
	tail.Log(rec)
	got := tail.Snapshot(0)[0]
	if got.UpstreamNotAttempted != middleware.UpstreamNotAttemptedNoBackend || got.AttemptsTotal != 0 || got.Responder != "" {
		t.Fatalf("no-attempt entry = %+v", got)
	}
}

func TestLogTailMasksSecretSourcedBackends(t *testing.T) {
	prev := redact.Global()
	t.Cleanup(func() { redact.Install(prev) })
	redact.Install(redact.NewState([]string{"10.9.8.7:8443/tenant-canary"}, 0))

	tail := NewLogTail(2)
	rec := middleware.AccessRecord{Time: time.Now(), Status: 200}
	rec.Upstream.List[0] = middleware.UpstreamAttempt{Backend: "127.0.0.1:18083", Outcome: "upstream_connect_failed"}
	rec.Upstream.List[1] = middleware.UpstreamAttempt{Backend: "10.9.8.7:8443", Outcome: middleware.AttemptOutcomeResponse, Status: 200}
	rec.Upstream.N, rec.Upstream.Total, rec.Upstream.Responder = 2, 2, "10.9.8.7:8443"
	tail.Log(rec)

	e := tail.Snapshot(0)[0]
	if e.Attempts[0].Backend != "127.0.0.1:18083" || e.Attempts[1].Backend != redact.Mask || e.Responder != redact.Mask {
		t.Fatalf("entry = %+v, want only the secret-sourced backend masked", e)
	}
}

func TestLogTailKeepsTheClientPathOffTheWire(t *testing.T) {
	lt := NewLogTail(4)
	lt.Log(middleware.AccessRecord{Path: "/api/v2", ClientPath: "/users/99999"})
	lt.Log(middleware.AccessRecord{Path: "/api/"})
	got := lt.Snapshot(0)
	if got[0].ClientPath != "" || got[1].ClientPath != "/users/:id" {
		t.Fatalf("client paths %q and %q, want \"\" and the sanitized /users/:id", got[0].ClientPath, got[1].ClientPath)
	}
	raw, err := json.Marshal(got[1])
	if err != nil || strings.Contains(string(raw), "users") {
		t.Fatalf("the client path is on the wire: %s %v", raw, err)
	}
}
