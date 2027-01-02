// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/resilience"
	"jul/internal/tracing"
	"jul/internal/upstream"
)

func TestProxyApplicationOutcomeMatrix(t *testing.T) {
	emptySlice := []string{}
	replaceSlice := []string{"http_502"}

	cases := []struct {
		name           string
		method         string
		hasBody        bool
		replayableBody bool
		rewindFail     bool
		firstStatus    int
		retryAfter     string
		poolRetryOn    []string
		poolCircuitOn  []string
		locRetryOn     *[]string
		maxAttempts    int
		deadline       time.Duration
		backoffMax     time.Duration
		exhaustBudget  bool
		wantCode       int
		wantFirstHits  int64
		wantSecondHits int64
		wantFirstOpen  bool
		wantReason     string
	}{
		{
			name:           "legacy default-off keeps 503 terminal and healthy",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantFirstOpen:  false,
			wantReason:     "",
		},
		{
			name:           "opt-in 503 retry fails over without tripping circuit when circuit_on omits 503",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			poolCircuitOn:  []string{"http_500"},
			wantCode:       http.StatusOK,
			wantFirstHits:  1,
			wantSecondHits: 1,
			wantFirstOpen:  false,
			wantReason:     "",
		},
		{
			name:           "opt-in 503 in both retry_on and circuit_on fails over and trips failing backend",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			poolCircuitOn:  []string{"http_503"},
			wantCode:       http.StatusOK,
			wantFirstHits:  1,
			wantSecondHits: 1,
			wantFirstOpen:  true,
			wantReason:     "",
		},
		{
			name:           "circuit_on without retry_on trips circuit and returns 500 response intact",
			method:         http.MethodGet,
			firstStatus:    http.StatusInternalServerError,
			poolRetryOn:    []string{"http_503"},
			poolCircuitOn:  []string{"http_500"},
			wantCode:       http.StatusInternalServerError,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantFirstOpen:  true,
			wantReason:     string(upstream.ReasonUpstreamApplicationFailure),
		},
		{
			name:           "429 with valid Retry-After retries and stays healthy unless in circuit_on",
			method:         http.MethodGet,
			firstStatus:    http.StatusTooManyRequests,
			retryAfter:     "0",
			poolRetryOn:    []string{"http_429"},
			wantCode:       http.StatusOK,
			wantFirstHits:  1,
			wantSecondHits: 1,
			wantFirstOpen:  false,
		},
		{
			name:           "429 with excessive Retry-After suppresses retry and retains 429 + Retry-After",
			method:         http.MethodGet,
			firstStatus:    http.StatusTooManyRequests,
			retryAfter:     "10",
			poolRetryOn:    []string{"http_429"},
			deadline:       200 * time.Millisecond,
			wantCode:       http.StatusTooManyRequests,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRetryAfterExceeded),
		},
		{
			name:           "unsafe POST with replayable body is never retried on 503",
			method:         http.MethodPost,
			hasBody:        true,
			replayableBody: true,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRequestNotReplayable),
		},
		{
			name:           "unsafe PATCH with replayable body is never retried on 503",
			method:         http.MethodPatch,
			hasBody:        true,
			replayableBody: true,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRequestNotReplayable),
		},
		{
			name:           "idempotent PUT with replayable body retries on 503",
			method:         http.MethodPut,
			hasBody:        true,
			replayableBody: true,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			wantCode:       http.StatusOK,
			wantFirstHits:  1,
			wantSecondHits: 1,
		},
		{
			name:           "idempotent PUT with non-replayable body keeps 503 intact",
			method:         http.MethodPut,
			hasBody:        true,
			replayableBody: false,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRequestNotReplayable),
		},
		{
			name:           "GetBody rewind failure keeps received 503 intact instead of fabricating 502",
			method:         http.MethodPut,
			hasBody:        true,
			replayableBody: true,
			rewindFail:     true,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRequestNotReplayable),
		},
		{
			name:           "location explicit empty retry_on = [] disables pool retry_on",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			locRetryOn:     &emptySlice,
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
		},
		{
			name:           "location non-empty retry_on replaces pool retry_on",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			locRetryOn:     &replaceSlice,
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
		},
		{
			name:           "exhausted retry budget retains 503 response and records retry_budget_exhausted",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			exhaustBudget:  true,
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonRetryBudgetExhausted),
		},
		{
			name:           "retry_attempts = 1 caps at primary attempt and retains 503",
			method:         http.MethodGet,
			firstStatus:    http.StatusServiceUnavailable,
			poolRetryOn:    []string{"http_503"},
			maxAttempts:    1,
			wantCode:       http.StatusServiceUnavailable,
			wantFirstHits:  1,
			wantSecondHits: 0,
			wantReason:     string(upstream.ReasonUpstreamApplicationFailure),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var firstHits, secondHits atomic.Int64
			var firstSawBody, secondSawBody atomic.Value
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstHits.Add(1)
				b, _ := io.ReadAll(r.Body)
				firstSawBody.Store(string(b))
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.Header().Set("X-Upstream-Origin", "first")
				w.WriteHeader(tc.firstStatus)
				_, _ = io.WriteString(w, "first-body")
			}))
			defer first.Close()

			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				secondHits.Add(1)
				b, _ := io.ReadAll(r.Body)
				secondSawBody.Store(string(b))
				w.Header().Set("X-Upstream-Origin", "second")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "second-body")
			}))
			defer second.Close()

			reg := upstream.NewRegistry(upstream.RegistryOptions{})
			t.Cleanup(reg.CloseAll)
			reg.Begin()

			budgetPct := 0
			if tc.exhaustBudget {
				budgetPct = 1
			}
			upCfg := config.UpstreamConfig{
				Name:     "pool",
				Strategy: "round_robin",
				Servers: []config.UpstreamServer{
					{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
					{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
				},
				Resilience: &config.ResilienceConfig{
					MaxFails:           1,
					FailTimeout:        config.Duration(time.Hour),
					RetryAttempts:      tc.maxAttempts,
					RetryDeadline:      config.Duration(tc.deadline),
					RetryBudgetPercent: budgetPct,
					RetryOn:            tc.poolRetryOn,
					CircuitOn:          tc.poolCircuitOn,
				},
			}
			if tc.backoffMax > 0 {
				upCfg.Resilience.RetryBackoffInitial = config.Duration(10 * time.Millisecond)
				upCfg.Resilience.RetryBackoffMax = config.Duration(tc.backoffMax)
			}

			locCfg := config.LocationConfig{
				Match:     config.MatchConfig{Type: "prefix", Path: "/"},
				ProxyPass: "http://pool",
			}
			if tc.locRetryOn != nil {
				locCfg.Resilience = &config.LocationResilienceConfig{RetryOn: tc.locRetryOn}
			}

			var dialFailures atomic.Int64
			h, err := NewProxy(context.Background(), config.ServerConfig{}, locCfg,
				map[string]config.UpstreamConfig{"pool": upCfg}, reg, nil, func(string) { dialFailures.Add(1) })
			if err != nil {
				reg.Abort()
				t.Fatalf("NewProxy: %v", err)
			}
			reg.Commit()
			reg.Activate()
			pool := h.(*proxyHandler).pool

			if tc.exhaustBudget {
				for pool.Budget().Allow() {
				}
			}

			var records []middleware.AccessRecord
			wrapped := middleware.AccessLog(sinkFunc(func(rec middleware.AccessRecord) {
				records = append(records, rec)
			}))(h)

			var body io.Reader
			if tc.hasBody {
				body = bytes.NewReader([]byte("payload-bytes"))
			}
			req := httptest.NewRequest(tc.method, "http://edge/test", body)
			if tc.hasBody {
				if tc.replayableBody {
					req.GetBody = func() (io.ReadCloser, error) {
						if tc.rewindFail {
							return nil, errors.New("rewind failed")
						}
						return io.NopCloser(strings.NewReader("payload-bytes")), nil
					}
				} else {
					req.GetBody = nil
					req.ContentLength = int64(len("payload-bytes"))
				}
			}

			rec := httptest.NewRecorder()
			wrapped.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if firstHits.Load() != tc.wantFirstHits || secondHits.Load() != tc.wantSecondHits {
				t.Fatalf("hits = (%d, %d), want (%d, %d)", firstHits.Load(), secondHits.Load(), tc.wantFirstHits, tc.wantSecondHits)
			}
			if tc.wantSecondHits == 0 && tc.retryAfter != "" && rec.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatalf("retained response lost Retry-After header: got %q want %q", rec.Header().Get("Retry-After"), tc.retryAfter)
			}
			if tc.hasBody && tc.wantSecondHits == 1 && secondSawBody.Load() != "payload-bytes" {
				t.Fatalf("replayed body on second backend = %v, want payload-bytes", secondSawBody.Load())
			}
			if dialFailures.Load() != 0 {
				t.Fatalf("application HTTP statuses incremented dialFailure %d times, want 0", dialFailures.Load())
			}
			b0 := pool.Backends()[0]
			if gotOpen := !b0.Available(); gotOpen != tc.wantFirstOpen {
				t.Fatalf("first backend open = %t (state=%s), want %t", gotOpen, b0.State(), tc.wantFirstOpen)
			}
			// A RoundTripper may close a replayable request body asynchronously
			// after returning its response. The member-drain owner intentionally
			// retains backend admission until that close actually completes.
			// Require bounded eventual zero, not a false synchronous zero.
			deadline := time.Now().Add(time.Second)
			for _, b := range pool.Backends() {
				for b.Inflight() != 0 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if b.Inflight() != 0 {
					t.Fatalf("backend %s leaked inflight = %d", b.Address, b.Inflight())
				}
			}
			if pool.Admission().Active() != 0 {
				t.Fatalf("pool admission leaked active = %d", pool.Admission().Active())
			}
			if len(records) != 1 || records[0].UpstreamReason != tc.wantReason {
				t.Fatalf("access log upstream_reason = %+v, want %q", records, tc.wantReason)
			}
		})
	}
}

func TestNoApplicationOrTransportRetryAfterForwarded1xxEarlyHints(t *testing.T) {
	for _, mode := range []string{"103_then_503", "103_then_reset"} {
		t.Run(mode, func(t *testing.T) {
			var firstHits, secondHits atomic.Int64
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				firstHits.Add(1)
				w.Header().Set("Link", "</app.css>; rel=preload")
				w.WriteHeader(http.StatusEarlyHints)
				if mode == "103_then_reset" {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err == nil {
						_ = conn.Close()
					}
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "committed-after-103")
			}))
			defer first.Close()

			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				secondHits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer second.Close()

			ups := map[string]config.UpstreamConfig{
				"pool": {
					Name:     "pool",
					Strategy: "round_robin",
					Servers: []config.UpstreamServer{
						{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
						{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
					},
					Resilience: &config.ResilienceConfig{
						MaxFails: 10,
						RetryOn:  []string{"http_503"},
					},
				},
			}
			var records []middleware.AccessRecord
			h := middleware.AccessLog(sinkFunc(func(rec middleware.AccessRecord) {
				records = append(records, rec)
			}))(newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups))

			front := httptest.NewServer(h)
			defer front.Close()

			var got103 atomic.Int64
			traceCtx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
					if code == http.StatusEarlyHints {
						got103.Add(1)
					}
					return nil
				},
			})
			req, err := http.NewRequestWithContext(traceCtx, http.MethodGet, front.URL+"/hints", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := front.Client().Do(req)
			if err == nil {
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
			if got103.Load() != 1 {
				t.Fatalf("client observed %d 103 responses, want 1", got103.Load())
			}
			if firstHits.Load() != 1 || secondHits.Load() != 0 {
				t.Fatalf("upstream hits after 103 commitment = (%d, %d), want (1, 0)", firstHits.Load(), secondHits.Load())
			}
			if mode == "103_then_503" {
				if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
					t.Fatalf("103_then_503 final resp=%v err=%v, want 503", resp, err)
				}
				if len(records) != 1 || records[0].UpstreamReason != string(upstream.ReasonRequestNotReplayable) {
					t.Fatalf("upstream_reason = %+v, want request_not_replayable", records)
				}
			}
		})
	}
}

func TestWebSocketUpgradeStatus503IsNeverRetriedWhileCircuitOnStillCounts(t *testing.T) {
	var firstHits, secondHits atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		serveWebSocketEcho(w, r)
	}))
	defer second.Close()

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				RetryOn:     []string{"http_503"},
				CircuitOn:   []string{"http_503"},
			},
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)
	front := httptest.NewServer(h)
	defer front.Close()

	req, _ := http.NewRequest(http.MethodGet, front.URL+"/ws", nil)
	req.Header = http.Header{
		"Connection":            {"Upgrade"},
		"Upgrade":               {"websocket"},
		"Sec-WebSocket-Version": {"13"},
		"Sec-WebSocket-Key":     {"dGhlIHNhbXBsZSBub25jZQ=="},
	}
	resp, err := front.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	if firstHits.Load() != 1 || secondHits.Load() != 0 {
		t.Fatalf("WebSocket 503 hits = (%d, %d), want (1, 0)", firstHits.Load(), secondHits.Load())
	}
	if h.(*proxyHandler).pool.Backends()[0].Available() {
		t.Fatal("expected circuit_on=[http_503] to trip the failing WebSocket backend")
	}
}

type recordedAttemptSpan struct {
	name     string
	strings  map[string]string
	ints     map[string]int64
	statuses []int
}

type recordingTracer struct {
	mu    sync.Mutex
	spans []*recordedAttemptSpan
}

func (rt *recordingTracer) Start(ctx context.Context, name string) (context.Context, tracing.Span) {
	s := &recordedAttemptSpan{name: name, strings: map[string]string{}, ints: map[string]int64{}}
	rt.mu.Lock()
	rt.spans = append(rt.spans, s)
	rt.mu.Unlock()
	return ctx, spanRecorder{s: s}
}

func (*recordingTracer) Inject(context.Context, http.Header) {}

type spanRecorder struct{ s *recordedAttemptSpan }

func (spanRecorder) End()                       {}
func (spanRecorder) RecordError(error)          {}
func (r spanRecorder) SetStatus(code int)       { r.s.statuses = append(r.s.statuses, code) }
func (r spanRecorder) SetString(k, v string)    { r.s.strings[k] = v }
func (r spanRecorder) SetInt(k string, v int64) { r.s.ints[k] = v }

func TestTracesDistinguishTransportAndApplicationRetries(t *testing.T) {
	recTracer := &recordingTracer{}
	tracing.Set(recTracer)
	t.Cleanup(func() { tracing.Set(nil) })

	// 1. Application status retry -> retry.trigger = "application".
	s503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer s503.Close()
	s200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer s200.Close()

	hApp := newProxy(t, config.LocationConfig{ProxyPass: "http://app-pool"}, map[string]config.UpstreamConfig{
		"app-pool": {
			Name:     "app-pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(s503.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(s200.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
		},
	})
	rec1 := httptest.NewRecorder()
	hApp.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "http://edge/", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("app retry status = %d", rec1.Code)
	}

	// 2. Transport retry -> retry.trigger = "transport".
	hTrans := newProxy(t, config.LocationConfig{ProxyPass: "http://trans-pool"}, map[string]config.UpstreamConfig{
		"trans-pool": {
			Name:     "trans-pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: "127.0.0.1:1", Weight: 1},
				{Address: strings.TrimPrefix(s200.URL, "http://"), Weight: 1},
			},
		},
	})
	rec2 := httptest.NewRecorder()
	hTrans.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://edge/", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("transport retry status = %d", rec2.Code)
	}

	var triggers []string
	var parentStatuses [][]int
	recTracer.mu.Lock()
	for _, s := range recTracer.spans {
		if s.name == "upstream.request" && s.ints["retry.attempt"] == 2 {
			triggers = append(triggers, s.strings["retry.trigger"])
		}
		if s.name == "proxy.roundtrip" {
			parentStatuses = append(parentStatuses, append([]int(nil), s.statuses...))
		}
	}
	recTracer.mu.Unlock()
	if len(triggers) != 2 || triggers[0] != "application" || triggers[1] != "transport" {
		t.Fatalf("attempt-2 retry.trigger spans = %v, want [application transport]", triggers)
	}
	if len(parentStatuses) != 2 || len(parentStatuses[0]) != 1 || parentStatuses[0][0] != http.StatusOK {
		t.Fatalf("parent proxy.roundtrip statuses on 503->200 failover = %v, want [[200] [200]]", parentStatuses)
	}
}

func TestSimultaneousPolicySwapMidAttemptKeepsFrozenOperationSemantics(t *testing.T) {
	enteredFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredFirst)
		<-releaseFirst
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer second.Close()

	pool, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "swap-pool",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
			{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			MaxFails: 1,
			RetryOn:  []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	tr := &balancingTransport{
		pool: pool,
		base: http.DefaultTransport.(*http.Transport).Clone(),
	}

	done := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
		resp, rerr := tr.RoundTrip(req)
		if rerr != nil {
			done <- 0
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- resp.StatusCode
	}()

	<-enteredFirst
	// Swap live policy to disable retry_on and enable circuit_on while attempt 1 is in flight.
	disabled, err := resilience.Resolve(resilience.Options{CircuitOn: []string{"http_503"}})
	if err != nil {
		t.Fatal(err)
	}
	pool.SetPolicy(disabled)
	close(releaseFirst)

	if code := <-done; code != http.StatusOK {
		t.Fatalf("in-flight operation lost its frozen retry_on policy: status=%d want 200", code)
	}
	// Shared breaker updates consult the live policy when the result arrives:
	// enabling circuit_on=[http_503] before attempt 1's 503 returned trips b0.
	if pool.Backends()[0].Available() {
		t.Fatal("expected live circuit_on=[http_503] active at response arrival to trip b0")
	}
}

func TestLateResponseAfterCircuitOnRollbackDoesNotOpenLiveCircuit(t *testing.T) {
	// Subcase A: retained 503 response arriving after circuit_on rollback.
	enteredA := make(chan struct{})
	releaseA := make(chan struct{})
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredA)
		<-releaseA
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("late-503"))
	}))
	defer srvA.Close()

	poolA, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "rollback-retained",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srvA.URL, "http://"), Weight: 1}},
		Resilience: &config.ResilienceConfig{
			MaxFails:    1,
			FailTimeout: config.Duration(time.Hour),
			CircuitOn:   []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer poolA.Close()

	trA := &balancingTransport{
		pool: poolA,
		base: http.DefaultTransport.(*http.Transport).Clone(),
	}
	doneA := make(chan int, 1)
	go func() {
		resp, rerr := trA.RoundTrip(httptest.NewRequest(http.MethodGet, "http://edge/", nil))
		if rerr != nil {
			doneA <- 0
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		doneA <- resp.StatusCode
	}()

	<-enteredA
	rolledBack, err := resilience.Resolve(resilience.Options{})
	if err != nil {
		t.Fatal(err)
	}
	poolA.SetPolicy(rolledBack)
	close(releaseA)

	if code := <-doneA; code != http.StatusServiceUnavailable {
		t.Fatalf("retained late 503 status = %d, want 503", code)
	}
	if !poolA.Backends()[0].Available() {
		t.Fatal("late retained 503 opened live circuit after circuit_on rollback")
	}

	// Subcase B: abandoned retryable 503 arriving after circuit_on rollback (request-local retry_on stays frozen).
	enteredB := make(chan struct{})
	releaseB := make(chan struct{})
	srvB1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(enteredB)
		<-releaseB
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srvB1.Close()
	srvB2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srvB2.Close()

	poolB, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "rollback-abandoned",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: strings.TrimPrefix(srvB1.URL, "http://"), Weight: 1},
			{Address: strings.TrimPrefix(srvB2.URL, "http://"), Weight: 1},
		},
		Resilience: &config.ResilienceConfig{
			MaxFails:    1,
			FailTimeout: config.Duration(time.Hour),
			RetryOn:     []string{"http_503"},
			CircuitOn:   []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer poolB.Close()

	trB := &balancingTransport{
		pool: poolB,
		base: http.DefaultTransport.(*http.Transport).Clone(),
	}
	doneB := make(chan int, 1)
	go func() {
		resp, rerr := trB.RoundTrip(httptest.NewRequest(http.MethodGet, "http://edge/", nil))
		if rerr != nil {
			doneB <- 0
			return
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		doneB <- resp.StatusCode
	}()

	<-enteredB
	poolB.SetPolicy(rolledBack)
	close(releaseB)

	if code := <-doneB; code != http.StatusOK {
		t.Fatalf("frozen retry_on status = %d, want 200", code)
	}
	if !poolB.Backends()[0].Available() {
		t.Fatal("late abandoned 503 opened live circuit after circuit_on rollback")
	}

	// Subcase C: 503 headers arrive BEFORE rollback, then circuit_on rolls back while retained 503 body streams.
	headersSentC := make(chan struct{})
	releaseBodyC := make(chan struct{})
	srvC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("part1-"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(headersSentC)
		<-releaseBodyC
		_, _ = w.Write([]byte("part2"))
	}))
	defer srvC.Close()

	poolC, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "rollback-mid-body",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srvC.URL, "http://"), Weight: 1}},
		Resilience: &config.ResilienceConfig{
			MaxFails:    1,
			FailTimeout: config.Duration(time.Hour),
			CircuitOn:   []string{"http_503"},
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer poolC.Close()

	trC := &balancingTransport{
		pool: poolC,
		base: http.DefaultTransport.(*http.Transport).Clone(),
	}
	doneC := make(chan string, 1)
	go func() {
		resp, rerr := trC.RoundTrip(httptest.NewRequest(http.MethodGet, "http://edge/", nil))
		if rerr != nil {
			doneC <- ""
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		doneC <- string(b)
	}()

	<-headersSentC
	poolC.SetPolicy(rolledBack)
	close(releaseBodyC)

	if body := <-doneC; body != "part1-part2" {
		t.Fatalf("streaming 503 body = %q, want part1-part2", body)
	}
	if !poolC.Backends()[0].Available() {
		t.Fatal("retained 503 body finishing after circuit_on rollback opened live circuit")
	}

	// Subcase D: retained 503 with circuit_on empty whose body truncates mid-stream records transport failure.
	srvD := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("cut"))
		if conn, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
			_ = conn.Close()
		}
	}))
	defer srvD.Close()
	poolD, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "retained-503-trunc",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srvD.URL, "http://"), Weight: 1}},
		Resilience: &config.ResilienceConfig{
			MaxFails:    1,
			FailTimeout: config.Duration(time.Hour),
		},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer poolD.Close()
	var dialFails atomic.Int64
	trD := &balancingTransport{
		pool:        poolD,
		base:        http.DefaultTransport.(*http.Transport).Clone(),
		dialFailure: func(string) { dialFails.Add(1) },
	}
	respD, err := trD.RoundTrip(httptest.NewRequest(http.MethodGet, "http://edge/", nil))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(respD.Body)
	_ = respD.Body.Close()
	if poolD.Backends()[0].Available() || dialFails.Load() != 1 {
		t.Fatalf("truncated retained 503 body: avail=%t dialFails=%d, want false/1", poolD.Backends()[0].Available(), dialFails.Load())
	}
}

func TestNewProxyInvalidLocationRetryOnClockLoggerAndBodyBudgetStop(t *testing.T) {
	bad := []string{"http_404"}
	if _, err := NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{
		ProxyPass:  "http://127.0.0.1:9001",
		Resilience: &config.LocationResilienceConfig{RetryOn: &bad},
	}, nil, nil, nil, nil); err == nil {
		t.Fatal("NewProxy accepted invalid location retry_on")
	}

	// Logger records marked-down and recovery transitions on application outcomes;
	// custom clock parses HTTP-date Retry-After; budget stop on PUT closes nextAttemptBody.
	var failMode atomic.Bool
	failMode.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failMode.Load() {
			w.Header().Set("Retry-After", "Sun, 29 Nov 2026 12:00:10 GMT")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srv.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:           1,
				FailTimeout:        config.Duration(10 * time.Millisecond),
				RetryBudgetPercent: 1,
				RetryOn:            []string{"http_503"},
				CircuitOn:          []string{"http_503"},
			},
		},
	}
	h, err := NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://pool"}, ups, nil, logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	ph := h.(*proxyHandler)
	bt := ph.Transport.(*balancingTransport)
	bt.now = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	for ph.pool.Budget().Allow() {
	}

	var rewoundClosed atomic.Bool
	req := httptest.NewRequest(http.MethodPut, "http://edge/item", strings.NewReader("abc"))
	req.GetBody = func() (io.ReadCloser, error) {
		return closeTracker{Reader: strings.NewReader("abc"), closed: &rewoundClosed}, nil
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !rewoundClosed.Load() {
		t.Fatalf("status=%d rewoundClosed=%t", rec.Code, rewoundClosed.Load())
	}
	if !strings.Contains(logBuf.String(), "proxy backend marked down") {
		t.Fatalf("expected marked down log, got: %s", logBuf.String())
	}

	// Let cooldown elapse and prove half-open recovery logs cleanly.
	failMode.Store(false)
	time.Sleep(20 * time.Millisecond)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://edge/item", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(logBuf.String(), "proxy backend recovered") {
		t.Fatalf("recovery status=%d log=%s", rec2.Code, logBuf.String())
	}
}

type closeTracker struct {
	io.Reader
	closed *atomic.Bool
}

func (c closeTracker) Close() error {
	c.closed.Store(true)
	return nil
}

func TestProxy1xxCommitTrackingUsesGenerationSnapshotAcrossShrinkReload(t *testing.T) {
	var firstHits, secondHits atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstHits.Add(1)
		w.Header().Add("Link", "</app.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if conn, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
			_ = conn.Close()
		}
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer second.Close()

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
			},
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)
	ph := h.(*proxyHandler)
	oldSnap := ph.pool.Snapshot()

	// Shrink live pool to 1 backend (empty retry_on), while an in-flight old-generation
	// request still carries the 2-backend PoolSnapshot in its context.
	ph.pool.UpdateBackends([]config.UpstreamServer{{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1}})

	ctx := upstream.WithSnapshot(context.Background(), upstream.SnapshotMap{oldSnap.Key(): oldSnap})
	req := httptest.NewRequest(http.MethodGet, "http://edge/hint", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if firstHits.Load() != 1 || secondHits.Load() != 0 {
		t.Fatalf("old-generation 1xx request retried after live shrink: hits=(%d, %d), want (1, 0)", firstHits.Load(), secondHits.Load())
	}
}

func TestProxyAbandoned503WithoutCircuitOnDoesNotCloseHalfOpenProbe(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer second.Close()

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(second.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(10 * time.Millisecond),
				RetryOn:     []string{"http_503"},
				// CircuitOn intentionally empty: 503 retries onto peer, and must NOT close HALF_OPEN.
			},
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)
	pool := h.(*proxyHandler).pool

	// Put backend[0] into HALF_OPEN.
	at, err := pool.Pick()
	if err != nil {
		t.Fatal(err)
	}
	pool.MarkFailure(at)
	pool.Release(at.Backend)
	time.Sleep(20 * time.Millisecond)
	if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
		t.Fatalf("backend[0] before probe = %s, want circuit_half_open", st)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://edge/probe", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 from healthy peer", rec.Code)
	}
	if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
		t.Fatalf("abandoned 503 probe changed backend[0] state to %s, want circuit_half_open", st)
	}
	if inf := pool.Backends()[0].Inflight(); inf != 0 {
		t.Fatalf("backend[0] inflight = %d, want 0", inf)
	}
}

func TestProxyPrepareAttemptErrorClosesRewoundBody(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer first.Close()

	pool, err := upstream.NewPool(config.UpstreamConfig{
		Name:     "prep-err-pool",
		Strategy: "round_robin",
		Servers: []config.UpstreamServer{
			{Address: strings.TrimPrefix(first.URL, "http://"), Weight: 1},
			{Address: "bad host:9999", Weight: 1},
		},
		Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Make backend[1] use an unrecognized network so prepareProxyAttempt fails on n=2.
	pool.Backends()[1].Network = "bogus"

	tr := &balancingTransport{
		pool: pool,
		base: http.DefaultTransport.(*http.Transport).Clone(),
	}
	var closed atomic.Bool
	req := httptest.NewRequest(http.MethodPut, "http://edge/upload", strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) {
		return closeTracker{Reader: strings.NewReader("payload"), closed: &closed}, nil
	}
	_, rerr := tr.RoundTrip(req)
	if rerr == nil {
		t.Fatal("expected prepareProxyAttempt error on invalid second backend network")
	}
	if !closed.Load() {
		t.Fatal("rewound body was leaked when prepareProxyAttempt failed")
	}
}

func TestProxyRetained503WithoutCircuitOnDoesNotCloseHalfOpenProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("still-warming-up"))
	}))
	defer srv.Close()

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srv.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:      1,
				FailTimeout:   config.Duration(10 * time.Millisecond),
				RetryAttempts: 1,
				RetryOn:       []string{"http_503"},
			},
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)
	pool := h.(*proxyHandler).pool

	at, err := pool.Pick()
	if err != nil {
		t.Fatal(err)
	}
	pool.MarkFailure(at)
	pool.Release(at.Backend)
	time.Sleep(20 * time.Millisecond)
	if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
		t.Fatalf("backend before retained probe = %s, want circuit_half_open", st)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://edge/probe", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "still-warming-up" {
		t.Fatalf("retained 503 status=%d body=%q", rec.Code, rec.Body.String())
	}
	if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
		t.Fatalf("retained retry-only 503 closed half-open circuit: state=%s", st)
	}
	if inf := pool.Backends()[0].Inflight(); inf != 0 {
		t.Fatalf("inflight = %d, want 0", inf)
	}
}
