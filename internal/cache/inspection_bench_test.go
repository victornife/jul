// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
)

func BenchmarkInspectionVariants(b *testing.B) {
	for _, variants := range []int{1, 64} {
		b.Run(fmt.Sprintf("256resources_%dvariants", variants), func(b *testing.B) {
			c, err := New(config.CacheConfig{Enabled: true, MemoryMaxSize: 64 << 20, DefaultTTL: config.Duration(time.Hour)}, testLogger())
			if err != nil {
				b.Fatal(err)
			}
			h := c.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Vary", "X-Variant")
				_, _ = w.Write([]byte("x"))
			}))
			for i := 0; i < 256; i++ {
				for j := 0; j < variants; j++ {
					r := httptest.NewRequest("GET", fmt.Sprintf("http://example.com/%d", i), nil)
					r.Header.Set("X-Variant", fmt.Sprint(j))
					h.ServeHTTP(httptest.NewRecorder(), r)
				}
			}
			sel := inspectSelector(b, SelectorHost, "")
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := c.InspectScope(context.Background(), sel); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// This measures maximum continuously admitted metadata-owner load, rather than
// a normal operator refresh rate. B/op includes background builder allocations.
func BenchmarkCacheHitWithInspectionLoad(b *testing.B) {
	for _, workers := range []int{0, 2} {
		b.Run(fmt.Sprint(workers), func(b *testing.B) {
			c, err := New(config.CacheConfig{Enabled: true, MemoryMaxSize: 64 << 20, DefaultTTL: config.Duration(time.Hour)}, testLogger())
			if err != nil {
				b.Fatal(err)
			}
			h := c.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("x")) }))
			for i := 0; i < 2000; i++ {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", fmt.Sprintf("http://example.com/%d", i), nil))
			}
			r := httptest.NewRequest("GET", "http://example.com/0", nil)
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sel := inspectSelector(b, SelectorHost, "")
					for ctx.Err() == nil {
						_, _ = c.InspectScope(ctx, sel)
					}
				}()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h.ServeHTTP(httptest.NewRecorder(), r)
			}
			b.StopTimer()
			cancel()
			wg.Wait()
		})
	}
}

func TestInspectionMaximumSampleRetentionBudget(t *testing.T) {
	c := newTestCache(t, config.CacheConfig{MemoryMaxSize: 1 << 20, DecisionSamples: true})
	defer c.setDecisionSampling(false)
	// Host + path is the maximum admitted 512-byte display. Query backing
	// buffers are intentionally much larger and must not contribute to retention.
	path := "/" + strings.Repeat("a", 500)
	for i := 0; i < DecisionCapacity*2; i++ {
		r := httptest.NewRequest("GET", "http://example.com"+path+"?value="+strings.Repeat("s", 4096), nil)
		c.recordDecision(r, "fresh_hit")
	}
	buf := c.samples.Load()
	buf.mu.Lock()
	defer buf.mu.Unlock()
	if len(buf.records) != DecisionCapacity {
		t.Fatal(len(buf.records))
	}
	// Round each cloned display string up to 64 bytes, conservatively above
	// allocator slack at these <=512-byte lengths, plus 64-byte HMAC identity.
	bound := uint64(cap(buf.records))*uint64(unsafe.Sizeof(CacheDecision{})) + uint64(unsafe.Sizeof(*buf)) + 1024
	for _, d := range buf.records {
		bound += uint64((len(d.Host)+63)/64*64 + (len(d.Path)+63)/64*64 + 64)
	}
	t.Logf("retained sample storage conservative bound=%d bytes; capacity=%d; record=%d", bound, cap(buf.records), unsafe.Sizeof(CacheDecision{}))
	if bound > 256<<10 {
		t.Fatalf("sample retention budget exceeded: %d", bound)
	}
}

// Diagnose correlates a decision to the request that made it; inspection
// output never discloses that request ID.
func TestDecisionSamplesCarryTheRequestIDPrivately(t *testing.T) {
	c := newTestCache(t, config.CacheConfig{MemoryMaxSize: 1 << 20, DecisionSamples: true})
	defer c.setDecisionSampling(false)
	r := httptest.NewRequest("GET", "http://example.com/a", nil)
	c.recordDecision(r.WithContext(middleware.WithRequestID(r.Context(), "req-secret-1")), "cookie_bypass")
	c.recordDecision(r, "fresh_hit")
	c.recordKeyDecision(keyFor("GET", "example.com", "/a"), "memory_eviction", decisionOrigin{})
	buf := c.samples.Load()
	buf.mu.Lock()
	got := []string{buf.records[0].RequestID, buf.records[1].RequestID, buf.records[2].RequestID}
	raw, err := json.Marshal(buf.records)
	buf.mu.Unlock()
	if got[0] != "req-secret-1" || got[1] != "" || got[2] != "" {
		t.Fatalf("request IDs = %q", got)
	}
	if err != nil || strings.Contains(string(raw), "req-secret-1") {
		t.Fatalf("inspection JSON discloses the request ID: %s %v", raw, err)
	}
}

func TestRefreshDecisionsAreMarkedAsTheRefresh(t *testing.T) {
	c := newTestCache(t, config.CacheConfig{MemoryMaxSize: config.Size(1 << 20), DecisionSamples: true})
	defer c.setDecisionSampling(false)
	g := testLease(t, 1)
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = w.Write([]byte("fresh"))
	}), CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
	r := leased(httptest.NewRequest(http.MethodGet, "http://x/", nil), g)
	r = r.WithContext(middleware.WithRequestID(r.Context(), "client-1"))
	now := time.Now()
	c.set(key(r), &Entry{Status: 200, Header: http.Header{"Cache-Control": {"max-age=60"}}, Body: []byte("stale"),
		CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(-time.Second), StaleUntil: now.Add(time.Minute)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Header().Get("X-Cache") != "STALE" {
		t.Fatalf("X-Cache = %q", rec.Header().Get("X-Cache"))
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var stored, foreground *CacheDecision
		buf := c.samples.Load()
		buf.mu.Lock()
		for i := range buf.records {
			d := buf.records[i]
			switch d.Reason {
			case "response_stored":
				stored = &d
			case "stale_reuse":
				foreground = &d
			}
		}
		buf.mu.Unlock()
		if stored != nil {
			if foreground == nil || foreground.Refresh || foreground.RequestID != "client-1" {
				t.Fatalf("foreground decision = %+v", foreground)
			}
			// background.Detach drops the cache's context values; the refresh
			// must still carry the client's exchange, method and listener.
			if !stored.Refresh || stored.RequestID != "client-1" || stored.Exchange == 0 ||
				stored.Exchange != foreground.Exchange || stored.Method != "GET" || stored.Listen != "127.0.0.1:18081" {
				t.Fatalf("refresh publication = %+v, want marked as the refresh of client-1 on its exchange %+v", stored, foreground)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the refresh stored nothing")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSynchronousValidationDecisionsKeepTheLeaderExchange(t *testing.T) {
	for _, tc := range []struct{ cc, want string }{{"max-age=60", "response_stored"}, {"no-store", "response_no_store"}} {
		c := newTestCache(t, config.CacheConfig{MemoryMaxSize: config.Size(1 << 20), DecisionSamples: true})
		g := testLease(t, 1)
		calls := 0
		h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			cc := "max-age=60"
			if calls > 1 {
				cc = tc.cc
			}
			w.Header().Set("Cache-Control", cc)
			w.Header().Set("ETag", fmt.Sprintf("%q", fmt.Sprint(calls)))
			_, _ = w.Write([]byte("body"))
		}), CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
		for _, id := range []string{"first", "second"} {
			r := leased(httptest.NewRequest(http.MethodGet, "http://x/", nil), g)
			r = r.WithContext(middleware.WithRequestID(r.Context(), id))
			if id == "second" {
				r.Header.Set("Cache-Control", "no-cache")
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
		buf := c.samples.Load()
		buf.mu.Lock()
		var got *CacheDecision
		for i := range buf.records {
			if d := buf.records[i]; d.Reason == tc.want && d.RequestID == "second" {
				got = &d
			}
		}
		buf.mu.Unlock()
		c.setDecisionSampling(false)
		if got == nil || got.Exchange == 0 || got.Refresh || got.Method != "GET" || got.Listen != "127.0.0.1:18081" {
			t.Fatalf("%s: validation outcome = %+v, want bound to the second request's exchange", tc.want, got)
		}
	}
}

func TestRequestsSharingAnIDGetDistinctExchanges(t *testing.T) {
	c := newTestCache(t, config.CacheConfig{MemoryMaxSize: config.Size(1 << 20), DecisionSamples: true})
	g := testLease(t, 1)
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = w.Write([]byte("body"))
	}), CompileRouteCacheConfig("r", false, &config.LocationCachePolicy{BypassCookies: []string{"session"}}).WithListen("127.0.0.1:18081"))
	for _, cookie := range []string{"", "session=1"} {
		r := leased(httptest.NewRequest(http.MethodGet, "http://x/", nil), g)
		r = r.WithContext(middleware.WithRequestID(r.Context(), "shared"))
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	buf := c.samples.Load()
	buf.mu.Lock()
	exchanges := map[uint64]string{}
	for _, d := range buf.records {
		if d.RequestID == "shared" && d.Exchange != 0 {
			exchanges[d.Exchange] += d.Reason + " "
		}
		if d.Method != http.MethodGet || d.Listen != "127.0.0.1:18081" {
			t.Errorf("decision %s bound to %q on %q, want GET on the route listener", d.Reason, d.Method, d.Listen)
		}
	}
	buf.mu.Unlock()
	if len(exchanges) != 2 {
		t.Fatalf("exchanges = %v, want the store and the bypass told apart", exchanges)
	}
	head := leased(httptest.NewRequest(http.MethodHead, "http://x/", nil), g)
	h.ServeHTTP(httptest.NewRecorder(), head)
	buf.mu.Lock()
	newest := buf.records[len(buf.records)-1]
	buf.mu.Unlock()
	if newest.Method != http.MethodHead {
		t.Fatalf("HEAD decision %s bound to %q, want HEAD", newest.Reason, newest.Method)
	}
	c.setDecisionSampling(false)
	if r := httptest.NewRequest(http.MethodGet, "http://x/", nil); c.withExchange(r, nil) != r {
		t.Fatal("sampling off still numbers requests")
	}
}

// The dispatch identity is captured when the request enters the cache, so a
// decision recorded later still names the generation and client path that
// dispatched it.
func TestDecisionsRecordTheDispatchIdentity(t *testing.T) {
	c := newTestCache(t, config.CacheConfig{MemoryMaxSize: config.Size(1 << 20), DecisionSamples: true})
	h := c.HandlerForRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "max-age=60")
		_, _ = w.Write([]byte("body"))
	}), CompileRouteCacheConfig("", false, nil).WithListen("127.0.0.1:18081"))
	r := httptest.NewRequest(http.MethodGet, "http://x/api/", nil)
	r = r.WithContext(respwriter.WithExchangeRegistry(r.Context(), respwriter.NewExchangeRegistry(), 9))
	h.ServeHTTP(httptest.NewRecorder(), middleware.WithClientPath(r, "/legacy/"))
	direct := httptest.NewRequest(http.MethodGet, "http://x/api/", nil)
	direct.Header.Set("Cache-Control", "no-store")
	h.ServeHTTP(httptest.NewRecorder(), direct)

	buf := c.samples.Load()
	buf.mu.Lock()
	defer buf.mu.Unlock()
	var stored, bypass bool
	for _, d := range buf.records {
		switch d.Reason {
		case "response_stored":
			stored = d.Path == "/api/" && d.ClientPath == "/legacy/" && d.Generation == 9
		case "request_no_store":
			bypass = d.Path == "/api/" && d.ClientPath == "" && d.Generation == 0
		}
	}
	if !stored || !bypass {
		t.Fatalf("records: %+v", buf.records)
	}
}
