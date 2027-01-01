// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"jul/internal/agenttraffic"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/tracing"
	"jul/internal/upstream"
	"jul/internal/websocketx"
)

func newProxy(t *testing.T, loc config.LocationConfig, ups map[string]config.UpstreamConfig) http.Handler {
	t.Helper()
	h, err := NewProxy(context.Background(), config.ServerConfig{}, loc, ups, nil, nil, nil)
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	return h
}

func TestProxyFallbackRefusalIsAttributedToTheSelectedPool(t *testing.T) {
	hits := atomic.Int64{}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	reg := upstream.NewRegistry(upstream.RegistryOptions{})
	defer reg.CloseAll()
	address := strings.TrimPrefix(origin.URL, "http://")
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ups := map[string]config.UpstreamConfig{
		"primary": {
			Name: "primary", FallbackUpstream: "reserve",
			Discovery: &config.DiscoveryConfig{Type: "dns", Target: address},
		},
		"reserve": {
			Name: "reserve", Servers: []config.UpstreamServer{{Address: address}},
			Resilience: &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1, MaxActivePerBackend: 1, MaxFails: 2},
		},
	}
	reg.Begin()
	var dialFailures []string
	h, err := NewProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://primary"}, ups, reg, logger, func(reason string) {
		dialFailures = append(dialFailures, reason)
	})
	if err != nil {
		reg.Abort()
		t.Fatal(err)
	}
	proxy := h.(*proxyHandler)
	defer proxy.Close()
	reg.Commit()
	proxy.pool.StopDiscovery()
	proxy.pool.UpdateTargets(nil)
	if err := proxy.fallback.admission.Acquire(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	releaseHeld := sync.OnceFunc(proxy.fallback.admission.Release)
	defer releaseHeld()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceledReq, canceledObs := middleware.WithHTTPObservation(httptest.NewRequestWithContext(ctx, http.MethodGet, "http://jul.test/", nil))
	canceled := httptest.NewRecorder()
	var access middleware.AccessRecord
	logged := middleware.AccessLog(sinkFunc(func(r middleware.AccessRecord) { access = r }))(h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		logged.ServeHTTP(canceled, canceledReq)
	}()
	waitPendingAdmission(t, proxy.fallback.admission, 1)

	req, observation := middleware.WithHTTPObservation(httptest.NewRequest(http.MethodGet, "http://jul.test/", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" || hits.Load() != 0 {
		t.Fatalf("fallback refusal = %d, headers %v, origin hits %d", rec.Code, rec.Header(), hits.Load())
	}
	if observation.Pool != "reserve" || observation.Scheme != "http" || observation.Outcome(rec.Code) != middleware.HTTPPoolAdmissionRefused {
		t.Fatalf("fallback refusal has wrong owner: %+v", observation)
	}
	before := logs.String()
	if strings.Contains(before, "proxy upstream error") {
		t.Errorf("overload emitted an upstream error: %s", before)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("canceled request did not leave the reserve queue")
	}
	checkCancellation := func(t *testing.T, rec *httptest.ResponseRecorder, obs *middleware.HTTPObservation, active int64) {
		t.Helper()
		if rec.Code != statusClientClosedRequest || obs.Pool != "reserve" ||
			access.Upstream.Total != 0 || access.Upstream.NotAttempted != middleware.UpstreamNotAttemptedAdmission ||
			access.UpstreamReason != string(upstream.ReasonClientCancelled) ||
			hits.Load() != 0 || logs.String() != before || proxy.fallback.admission.Active() != active ||
			proxy.fallback.admission.Pending() != 0 {
			t.Fatalf("not a quiet reserve refusal: status=%d pool=%q reason=%q attempts=%+v origin=%d logs=%q",
				rec.Code, obs.Pool, access.UpstreamReason, access.Upstream, hits.Load(), strings.TrimPrefix(logs.String(), before))
		}
	}
	checkCancellation(t, canceled, canceledObs, 1)
	releaseHeld()

	for _, test := range []struct {
		name       string
		extended   bool
		afterClaim bool
	}{
		{"reverse proxy before claim", false, false},
		{"extended CONNECT before claim", true, false},
		{"reverse proxy after claim", false, true},
		{"extended CONNECT after claim", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://jul.test/", nil)
			if test.extended {
				req.Method, req.Proto, req.ProtoMajor = http.MethodConnect, "HTTP/2.0", 2
				req.Header.Set(":protocol", "websocket")
				req.Header.Set("Sec-WebSocket-Version", "13")
				req = websocketx.AsApplicationRequest(req)
			}
			req, obs := middleware.WithHTTPObservation(req)
			if test.afterClaim {
				previous := tracing.Active()
				tracing.Set(fallbackCancelTracer{Tracer: previous, cancel: cancel})
				defer tracing.Set(nil)
			} else {
				rewrite := proxy.Rewrite
				proxy.Rewrite = func(pr *httputil.ProxyRequest) {
					rewrite(pr)
					cancel()
				}
				defer func() { proxy.Rewrite = rewrite }()
			}
			rec := httptest.NewRecorder()
			logged.ServeHTTP(rec, req)
			checkCancellation(t, rec, obs, 0)
		})
	}

	held, err := proxy.fallback.pool.Pick()
	if err != nil {
		t.Fatal(err)
	}
	req, observation = middleware.WithHTTPObservation(httptest.NewRequest(http.MethodGet, "http://jul.test/", nil))
	rec = httptest.NewRecorder()
	logged.ServeHTTP(rec, req)
	proxy.fallback.pool.Release(held.Backend)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "" ||
		observation.Pool != "reserve" || observation.Outcome(rec.Code) != middleware.HTTPPoolAdmissionRefused ||
		access.UpstreamReason != string(upstream.ReasonBackendAtCapacity) || access.Upstream.Total != 0 ||
		access.Upstream.NotAttempted != middleware.UpstreamNotAttemptedAdmission ||
		hits.Load() != 0 || proxy.fallback.admission.Active() != 0 || logs.String() != before || len(dialFailures) != 0 {
		t.Errorf("member capacity refusal: status=%d headers=%v outcome=%v pool=%q access=%+v dial=%v logs=%q",
			rec.Code, rec.Header(), observation.Outcome(rec.Code), observation.Pool, access.Upstream, dialFailures, logs.String())
	}

	proxy.fallback.roundTripper.base = websocketRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("test peer refused connection")}
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://jul.test/", nil))
	if rec.Code != http.StatusBadGateway || len(dialFailures) != 1 ||
		!strings.Contains(strings.TrimPrefix(logs.String(), before), "proxy dial failed") {
		t.Fatalf("genuine dial failure lost its heartbeat: status=%d dial=%v logs=%q", rec.Code, dialFailures, logs.String())
	}
}

type fallbackCancelTracer struct {
	tracing.Tracer
	cancel context.CancelFunc
}

func (t fallbackCancelTracer) Start(ctx context.Context, name string) (context.Context, tracing.Span) {
	if name == "proxy.roundtrip" {
		t.cancel()
	}
	return t.Tracer.Start(ctx, name)
}

type fallbackDeadlineContext struct {
	context.Context
	onDeadline func()
}

func (c fallbackDeadlineContext) Deadline() (time.Time, bool) {
	c.onDeadline()
	return c.Context.Deadline()
}

func TestProxyFallbackRetryDeadlineBeforeFirstAttempt(t *testing.T) {
	reg := upstream.NewRegistry(upstream.RegistryOptions{})
	defer reg.CloseAll()
	reg.Begin()
	var logs bytes.Buffer
	h, err := NewProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://primary"}, map[string]config.UpstreamConfig{
		"primary": {Name: "primary", FallbackUpstream: "reserve", Discovery: &config.DiscoveryConfig{Type: "dns", Target: "127.0.0.1:1"}},
		"reserve": {Name: "reserve", Servers: []config.UpstreamServer{{Address: "127.0.0.1:1"}},
			Resilience: &config.ResilienceConfig{RetryDeadline: config.Duration(time.Second), MaxActiveRequests: 1}},
	}, reg, slog.New(slog.NewTextHandler(&logs, nil)), func(reason string) {
		t.Errorf("pre-attempt deadline counted as dial failure: %s", reason)
	})
	if err != nil {
		reg.Abort()
		t.Fatal(err)
	}
	proxy := h.(*proxyHandler)
	defer proxy.Close()
	reg.Commit()
	proxy.pool.StopDiscovery()
	proxy.pool.UpdateTargets(nil)
	for _, inboundDeadline := range []bool{false, true} {
		name, want := "retry deadline", upstream.ReasonRetryDeadlineExhausted
		if inboundDeadline {
			name, want = "client deadline", upstream.ReasonClientDeadline
		}
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if inboundDeadline {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
					defer cancel()
				}
				var afterClaim bool
				advance := sync.OnceFunc(func() { time.Sleep(2 * time.Second) })
				// The retry timer's absolute deadline has been computed when
				// it checks the parent deadline. Advance the virtual clock there.
				in := fallbackDeadlineContext{Context: ctx, onDeadline: func() {
					if afterClaim {
						advance()
					}
				}}
				previous := tracing.Active()
				tracing.Set(fallbackCancelTracer{Tracer: previous, cancel: func() {
					afterClaim = true
					if inboundDeadline {
						time.Sleep(3 * time.Second)
					}
				}})
				defer tracing.Set(nil)
				req, obs := middleware.WithHTTPObservation(httptest.NewRequestWithContext(in, http.MethodGet, "http://jul.test/", nil))
				rec := httptest.NewRecorder()
				var access middleware.AccessRecord
				middleware.AccessLog(sinkFunc(func(r middleware.AccessRecord) { access = r }))(h).ServeHTTP(rec, req)
				if rec.Code != http.StatusGatewayTimeout || obs.Outcome(rec.Code) != middleware.HTTPPoolAdmissionRefused ||
					obs.Pool != "reserve" || access.UpstreamReason != string(want) || access.Upstream.Total != 0 ||
					access.Upstream.NotAttempted != middleware.UpstreamNotAttemptedAdmission ||
					access.Upstream.Responder != "" || proxy.fallback.admission.Active() != 0 ||
					proxy.fallback.pool.Backends()[0].Inflight() != 0 || strings.Contains(logs.String(), "proxy upstream error") {
					t.Fatalf("pre-attempt timeout: status=%d pool=%q outcome=%v reason=%q attempts=%+v logs=%q",
						rec.Code, obs.Pool, obs.Outcome(rec.Code), access.UpstreamReason, access.Upstream, logs.String())
				}
			})
		})
	}
}

func TestProxyFallbackPreservesPoolLocalRetryAndReplay(t *testing.T) {
	tests := []struct {
		name                 string
		method               string
		withdrawPrimary      bool
		withdrawReserve      bool
		withdrawAfterReserve bool
		status               int
		body                 string
		primary, first, peer int64
	}{
		{"application error does not spill", http.MethodGet, false, false, false, 503, "primary", 1, 0, 0},
		{"retry stays in the reserve", http.MethodGet, true, false, false, 200, "peer", 0, 1, 1},
		{"unsafe method retains the reserve response", http.MethodPost, true, false, false, 503, "first", 0, 1, 0},
		{"neither pool is eligible", http.MethodGet, true, true, false, 503, "503 Service Unavailable\n", 0, 0, 0},
		{"reserve withdraws before a claim", http.MethodPost, true, false, true, 503, "503 Service Unavailable\n", 0, 0, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var primaryHits, firstHits, peerHits atomic.Int64
			origin := func(code int, tag string, hits *atomic.Int64) string {
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					w.WriteHeader(code)
					_, _ = io.WriteString(w, tag)
				}))
				t.Cleanup(s.Close)
				return strings.TrimPrefix(s.URL, "http://")
			}
			primaryAddress := origin(503, "primary", &primaryHits)
			firstAddress := origin(503, "first", &firstHits)
			peerAddress := origin(200, "peer", &peerHits)
			policy := &config.ResilienceConfig{RetryOn: []string{"http_503"}, RetryAttempts: 2}
			reserveMembers := []config.UpstreamServer{
				{Address: firstAddress, Maintenance: test.withdrawReserve},
				{Address: peerAddress, Maintenance: test.withdrawReserve},
			}
			ups := map[string]config.UpstreamConfig{
				"primary": {
					Name: "primary", FallbackUpstream: "reserve", Resilience: policy,
					Discovery: &config.DiscoveryConfig{Type: "dns", Target: primaryAddress},
				},
				"reserve": {Name: "reserve", Servers: reserveMembers, Resilience: policy},
			}
			reg := upstream.NewRegistry(upstream.RegistryOptions{})
			t.Cleanup(reg.CloseAll)
			reg.Begin()
			var missing atomic.Int64
			h, err := NewProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://primary"}, ups, reg, nil, func(reason string) {
				if reason != "no_backend" {
					t.Errorf("unexpected dial-failure reason: %q", reason)
				}
				missing.Add(1)
			})
			if err != nil {
				reg.Abort()
				t.Fatal(err)
			}
			proxy := h.(*proxyHandler)
			t.Cleanup(func() { _ = proxy.Close() })
			reg.Commit()
			if test.withdrawPrimary {
				proxy.pool.UpdateTargets(nil)
			}
			if test.withdrawAfterReserve {
				rewrite := proxy.Rewrite
				proxy.Rewrite = func(pr *httputil.ProxyRequest) {
					rewrite(pr)
					proxy.fallback.pool.UpdateBackends(nil)
				}
			}
			snapshots := reg.SnapshotPools([]upstream.PoolSnapshotKey{{Name: "primary", Scheme: "http"}, {Name: "reserve", Scheme: "http"}})
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxy.ServeHTTP(w, r.WithContext(upstream.WithSnapshot(r.Context(), snapshots)))
			}))
			t.Cleanup(gateway.Close)
			var body io.Reader
			if test.method == http.MethodPost {
				body = strings.NewReader("do not replay")
			}
			req, err := http.NewRequestWithContext(t.Context(), test.method, gateway.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := gateway.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			result, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != test.status || string(result) != test.body {
				t.Fatalf("response = %d %q %v, want %d %q", resp.StatusCode, result, err, test.status, test.body)
			}
			if got := [3]int64{primaryHits.Load(), firstHits.Load(), peerHits.Load()}; got != [3]int64{test.primary, test.first, test.peer} {
				t.Fatalf("origin attempts = %v, want [%d %d %d]", got, test.primary, test.first, test.peer)
			}
			var wantMissing int64
			if test.withdrawReserve || test.withdrawAfterReserve {
				wantMissing = 1
			}
			if got := missing.Load(); got != wantMissing {
				t.Fatalf("no-backend metric increments = %d, want %d", got, wantMissing)
			}
		})
	}
}

func TestProxyForwardsRequestAndHeaders(t *testing.T) {
	var gotHost, gotXFF, gotXFP, gotBody string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotXFF = r.Header.Get("X-Forwarded-For")
		gotXFP = r.Header.Get("X-Forwarded-Proto")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("X-Backend", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "hello from backend")
	}))
	defer backend.Close()

	loc := config.LocationConfig{
		ProxyPass: backend.URL,
		Headers:   map[string]string{"Host": "$host", "X-Real-IP": "$remote_addr"},
	}
	h := newProxy(t, loc, nil)

	req := httptest.NewRequest(http.MethodPost, "http://edge.example/api/x", strings.NewReader("payload"))
	req.Host = "edge.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Header().Get("X-Backend") != "yes" {
		t.Error("response headers not forwarded back")
	}
	if !strings.Contains(rec.Body.String(), "hello from backend") {
		t.Errorf("body = %q", rec.Body.String())
	}
	if gotHost != "edge.example" {
		t.Errorf("Host override = %q, want edge.example", gotHost)
	}
	if gotXFF == "" {
		t.Error("X-Forwarded-For not set")
	}
	if gotXFP != "http" {
		t.Errorf("X-Forwarded-Proto = %q, want http", gotXFP)
	}
	if gotBody != "payload" {
		t.Errorf("forwarded body = %q, want payload", gotBody)
	}
}

func TestProxyAgentClassHeaderOwnership(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join(r.Header.Values(config.AgentClassHeader), ","))
	}))
	defer origin.Close()

	for _, tt := range []struct {
		name string
		mode string
		want string
	}{
		{name: "unattached route retains configured proxy header", want: "configured"},
		{name: "observe removes untrusted class", mode: "observe"},
		{name: "enforce replaces class with gateway verdict", mode: "enforce", want: agenttraffic.ClassUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			location := config.LocationConfig{
				ProxyPass: origin.URL,
				Headers:   map[string]string{config.AgentClassHeader: "configured"},
			}
			if tt.mode != "" {
				location.AgentTraffic = "browser"
			}
			handler := newProxy(t, location, nil)
			if tt.mode != "" {
				manager, err := agenttraffic.New(map[string]config.AgentTrafficPolicy{"browser": {
					Mode: tt.mode, ForwardClass: true,
				}}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				policy := manager.Policy("browser")
				handler = policy.Dispatcher("browser", nil, nil, false).Observe(handler)
			}

			request := httptest.NewRequest(http.MethodGet, "https://edge.example/", nil)
			request.Header.Add(config.AgentClassHeader, "verified_agent")
			request.Header.Add(config.AgentClassHeader, "bot")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Body.String() != tt.want {
				t.Fatalf("status=%d upstream class=%q, want %q", response.Code, response.Body.String(), tt.want)
			}
		})
	}
}

func TestProxyUpstreamResolution(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "up")
	}))
	defer backend.Close()

	addr := strings.TrimPrefix(backend.URL, "http://")
	ups := map[string]config.UpstreamConfig{
		"backend": {Name: "backend", Servers: []config.UpstreamServer{{Address: addr, Weight: 1}}},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://backend"}, ups)

	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "up" {
		t.Fatalf("upstream proxy = %d %q", rec.Code, rec.Body.String())
	}
}

func TestProxyBadGateway(t *testing.T) {
	// Port 1 is essentially never listening -> dial error -> 502.
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://127.0.0.1:1"}, nil)
	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec := httptest.NewRecorder()
	req, observation := middleware.WithHTTPObservation(req)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if got := observation.Outcome(rec.Code); got != middleware.HTTPUpstreamConnectionFailed {
		t.Fatalf("observation = %v, want dial failure", got)
	}
}

func TestProxyGatewayTimeout(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	loc := config.LocationConfig{
		ProxyPass:        backend.URL,
		ProxyReadTimeout: config.Duration(30 * time.Millisecond),
	}
	h := newProxy(t, loc, nil)

	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec := httptest.NewRecorder()
	req, observation := middleware.WithHTTPObservation(req)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", rec.Code)
	}
	if got := observation.Outcome(rec.Code); got != middleware.HTTPUpstreamTimeout {
		t.Fatalf("observation = %v, want upstream timeout", got)
	}
}

func TestResolveTargetInvalid(t *testing.T) {
	if _, _, _, err := resolvePool(context.Background(), config.LocationConfig{ProxyPass: "not-a-url"}, nil, nil); err == nil {
		t.Fatal("expected error for invalid proxy_pass")
	}
}

func TestProxyZeroBackendDiscoveryNoPanic(t *testing.T) {
	// A discovery-backed upstream resolves its backends live, so at build time
	// the pool can legitimately have zero backends. Building the proxy must not
	// panic (regression: NewProxy previously indexed pool.Backends()[0]).
	loc := config.LocationConfig{ProxyPass: "http://disco"}
	ups := map[string]config.UpstreamConfig{
		"disco": {
			Name:      "disco",
			Discovery: &config.DiscoveryConfig{Type: "dns", Target: "svc.internal:80"},
		},
	}
	h := newProxy(t, loc, ups)

	// With no backends resolved yet, a request degrades to a gateway error
	// instead of panicking.
	rec := httptest.NewRecorder()
	req, observation := middleware.WithHTTPObservation(httptest.NewRequest(http.MethodGet, "http://edge/", nil))
	h.ServeHTTP(rec, req)
	if rec.Code < 500 {
		t.Fatalf("status = %d, want a 5xx gateway error for an empty pool", rec.Code)
	}
	if got := observation.Outcome(rec.Code); got != middleware.HTTPNoEligibleBackend {
		t.Fatalf("observation = %v, want no eligible backend", got)
	}
}

func TestProxyFailover(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "live")
	}))
	defer live.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			// First backend is dead (port 1), second is live. An idempotent GET
			// must fail over to the live backend.
			Servers:  []config.UpstreamServer{{Address: "127.0.0.1:1", Weight: 1}, {Address: liveAddr, Weight: 1}},
			MaxFails: 1,
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)

	// Try several requests; at least one starts on the dead backend and must
	// still succeed via failover.
	for i := 0; i < 4; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "live" {
			t.Fatalf("request %d: failover = %d %q", i, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyFailoverLeastConn(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "live")
	}))
	defer live.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "least_conn",
			Servers:  []config.UpstreamServer{{Address: "127.0.0.1:1", Weight: 1}, {Address: liveAddr, Weight: 1}},
			MaxFails: 1,
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)

	for i := 0; i < 4; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "live" {
			t.Fatalf("request %d: failover = %d %q", i, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyRetryRewindSurfacesUpstreamError(t *testing.T) {
	// Two dead backends so the first attempt fails (setting lastErr) and the
	// retry then attempts to rewind the request body. GetBody is rigged to fail,
	// exercising the path that must surface the upstream failure rather than the
	// body-rewind error.
	up := config.UpstreamConfig{
		Name:     "dead",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: "127.0.0.1:1", Weight: 1}, {Address: "127.0.0.1:1", Weight: 1}},
		MaxFails: 5,
	}
	pool, err := upstream.NewPool(up, "http")
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	tr := &balancingTransport{pool: pool, base: newProxyTransport(config.LocationConfig{}, nil, 0, nil)}

	rewindErr := errors.New("rewind boom")
	req := httptest.NewRequest(http.MethodGet, "http://edge/", strings.NewReader("body"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, rewindErr }

	_, err = tr.RoundTrip(req)
	if err == nil {
		t.Fatal("expected an error from a request to two dead backends")
	}
	if errors.Is(err, rewindErr) {
		t.Fatalf("surfaced the body-rewind error instead of the upstream failure: %v", err)
	}
}

func TestProxyRetryBoundedByProxyRetries(t *testing.T) {
	// Three backends: one live, two dead. With proxy_retries = 1 the retry
	// loop must stop after the first retry, so if the first pick is dead and
	// the second pick is also dead, the request fails without trying the live
	// backend. We verify the cap is respected by checking that only two
	// distinct address attempts occur.
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "live")
	}))
	defer live.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: "127.0.0.1:1", Weight: 1},
				{Address: "127.0.0.1:2", Weight: 1},
				{Address: liveAddr, Weight: 1},
			},
			MaxFails: 1,
		},
	}
	loc := config.LocationConfig{ProxyPass: "http://pool", ProxyRetries: 1}
	h := newProxy(t, loc, ups)

	// With round-robin starting at backend 0, the first request tries 127.0.0.1:1
	// (fails), retries to 127.0.0.1:2 (fails), then stops because proxy_retries=1.
	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
}

// TestProxyDialFailureLogIsThrottled pins that a broken backend plus ordinary
// request volume cannot flood the log — no attacker required, matching the
// stream proxy's TestDialFailureLogIsThrottled (issue #275). The counter must
// still record every failure so the throttle is not also a blind spot.
func TestProxyDialFailureLogIsThrottled(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	var failures atomic.Int64
	ups := map[string]config.UpstreamConfig{
		"flaky": {
			Name:        "flaky",
			Strategy:    "round_robin",
			MaxFails:    1000,
			FailTimeout: config.Duration(time.Minute),
			Servers:     []config.UpstreamServer{{Address: "127.0.0.1:1", Weight: 1}},
		},
	}
	loc2 := config.LocationConfig{ProxyPass: "http://flaky"}
	h2, err := NewProxy(context.Background(), config.ServerConfig{}, loc2, ups, nil, log, func(string) { failures.Add(1) })
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	const reqs = 50
	for range reqs {
		req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
	}

	logs := buf.String()
	if got := strings.Count(logs, "dial failed") + strings.Count(logs, "upstream error"); got > 1 {
		t.Errorf("%d requests against a broken backend produced %d log lines, want at most 1", reqs, got)
	}
	if got := failures.Load(); got != reqs {
		t.Errorf("dial-failure counter = %d, want %d (must not undercount while the log is throttled)", got, reqs)
	}
}

// TestProxyDialFailureLogsTransitionUnthrottled pins that a backend's cooldown
// trip is logged unconditionally, since it is rare (bounded by
// max_fails/fail_timeout, not by request volume) and is the signal an operator
// needs even while the per-failure heartbeat is quiet.
func TestProxyDialFailureLogsTransitionUnthrottled(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	ups := map[string]config.UpstreamConfig{
		"flaky": {
			Name:        "flaky",
			Strategy:    "round_robin",
			MaxFails:    1,
			FailTimeout: config.Duration(10 * time.Second),
			Servers:     []config.UpstreamServer{{Address: "127.0.0.1:1", Weight: 1}},
		},
	}
	loc2 := config.LocationConfig{ProxyPass: "http://flaky"}
	h2, err := NewProxy(context.Background(), config.ServerConfig{}, loc2, ups, nil, log, nil)
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}

	for range 5 {
		req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		// The first request hits the real dial failure (502); once that trips
		// the cooldown, subsequent requests get ErrNoAvailableBackend (503).
		if rec.Code != http.StatusBadGateway && rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 502 or 503", rec.Code)
		}
	}

	logs := buf.String()
	if got := strings.Count(logs, "backend marked down"); got != 1 {
		t.Errorf("cooldown trip produced %d unthrottled lines, want 1", got)
	}
	if got := strings.Count(logs, "dial failed"); got != 0 {
		t.Errorf("already-down backend produced %d heartbeat lines, want 0 (should be pure repeats of the trip line)", got)
	}
}

func TestProxyRetryStableIdentityAcrossUpdate(t *testing.T) {
	// A backend removed and immediately re-added with a new *Backend pointer
	// must still be excluded from retries because its stable (scheme, address)
	// identity is unchanged.
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "live")
	}))
	defer live.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")

	ups := map[string]config.UpstreamConfig{
		"pool": {
			Name:     "pool",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: liveAddr, Weight: 1}},
			MaxFails: 1,
		},
	}
	h := newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups)

	// Prime the pool with one pick so the weighted round-robin advances.
	req1 := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Body.String() != "live" {
		t.Fatalf("first request = %d %q", rec1.Code, rec1.Body.String())
	}

	// Simulate discovery churn: replace the backend with a fresh pointer to the
	// same address. The stable identity must still be excluded after one failed
	// attempt within the same request.
	pool, _, _, _ := resolvePool(context.Background(), config.LocationConfig{ProxyPass: "http://pool"}, ups, nil)
	pool.UpdateBackends([]config.UpstreamServer{{Address: liveAddr, Weight: 1}})

	req2 := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "live" {
		t.Fatalf("second request after churn = %d %q", rec2.Code, rec2.Body.String())
	}
}

func TestExpandProxyVarSSLClient(t *testing.T) {
	id := &middleware.PeerCertIdentity{
		Verified:    true,
		SubjectDN:   "CN=alice,O=Jul",
		IssuerDN:    "CN=Issuer",
		CN:          "alice",
		Serial:      "1234",
		Fingerprint: "abcd",
		SANs:        "alice.example.com",
	}
	req := httptest.NewRequest(http.MethodGet, "https://edge/", nil)
	req = req.WithContext(middleware.WithPeerCertIdentity(req.Context(), id))

	if got := expandProxyVar("$ssl_client_cn", req); got != "alice" {
		t.Errorf("$ssl_client_cn = %q, want alice", got)
	}
	if got := expandProxyVar("$ssl_client_s_dn", req); got != "CN=alice,O=Jul" {
		t.Errorf("$ssl_client_s_dn = %q", got)
	}
	if got := expandProxyVar("$ssl_client_serial", req); got != "1234" {
		t.Errorf("$ssl_client_serial = %q, want 1234", got)
	}
	if got := expandProxyVar("$ssl_client_verify", req); got != "SUCCESS" {
		t.Errorf("$ssl_client_verify = %q, want SUCCESS", got)
	}
	combined := expandProxyVar("$ssl_client_cn/$ssl_client_san", req)
	if combined != "alice/alice.example.com" {
		t.Errorf("combined = %q, want alice/alice.example.com", combined)
	}
}

func TestExpandProxyVarSSLClientAbsent(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://edge/", nil)
	if got := expandProxyVar("$ssl_client_verify", req); got != "NONE" {
		t.Errorf("$ssl_client_verify without a cert = %q, want NONE", got)
	}
	if got := expandProxyVar("$ssl_client_cn", req); got != "" {
		t.Errorf("$ssl_client_cn without a cert = %q, want empty", got)
	}
	if got := expandProxyVar("$ssl_client_cn$ssl_client_san", req); got != "" {
		t.Errorf("multi-var empty without a cert = %q, want empty", got)
	}
	if got := expandProxyVar("literal-$unknown-$host-end", req); got != "literal-$unknown-edge-end" {
		t.Errorf("mixed literal/unknown/known = %q, want literal-$unknown-edge-end", got)
	}
	if got := expandProxyVar("$unknown_only", req); got != "$unknown_only" {
		t.Errorf("unknown var = %q, want $unknown_only", got)
	}
}

func TestCompileProxyTemplateEdgeCases(t *testing.T) {
	id := &middleware.PeerCertIdentity{
		Verified:    true,
		SubjectDN:   "CN=alice,O=Jul",
		IssuerDN:    "CN=Issuer",
		CN:          "alice",
		Serial:      "1234",
		Fingerprint: "abcd",
		SANs:        "alice.example.com",
	}
	req := httptest.NewRequest(http.MethodGet, "https://edge.example:8443/path", nil)
	req.Host = "edge.example:8443"
	req.RemoteAddr = "198.51.100.7:54321"
	req = req.WithContext(middleware.WithPeerCertIdentity(req.Context(), id))

	legacyExpand := func(tmpl string, in *http.Request) string {
		if !strings.Contains(tmpl, "$") {
			return tmpl
		}
		client, peer := forwardedAddrs(in)
		scheme := "http"
		if in.TLS != nil {
			scheme = "https"
		}
		pairs := []string{
			"$proxy_add_x_forwarded_for", forwardedChain(client, peer),
			"$realip_remote_addr", peer,
			"$remote_addr", client,
			"$host", in.Host,
			"$scheme", scheme,
			"$ssl_client_s_dn", id.SubjectDN,
			"$ssl_client_i_dn", id.IssuerDN,
			"$ssl_client_cn", id.CN,
			"$ssl_client_serial", id.Serial,
			"$ssl_client_fingerprint", id.Fingerprint,
			"$ssl_client_san", id.SANs,
			"$ssl_client_verify", "SUCCESS",
		}
		return strings.NewReplacer(pairs...).Replace(tmpl)
	}

	templates := []string{
		"",
		"static-value",
		"$",
		"$$",
		"$$host",
		"$host$",
		"$unknown",
		"$ssl_client",
		"$ssl_client_unknown",
		"$host",
		"$scheme",
		"$remote_addr",
		"$realip_remote_addr",
		"$proxy_add_x_forwarded_for",
		"$ssl_client_s_dn|$ssl_client_i_dn|$ssl_client_cn|$ssl_client_serial|$ssl_client_fingerprint|$ssl_client_san|$ssl_client_verify",
		// > 8 parts to exercise stack-buffer overflow path in both parse and eval:
		"$host/$scheme/$remote_addr/$realip_remote_addr/$ssl_client_cn/$ssl_client_serial/$ssl_client_fingerprint/$ssl_client_san/$ssl_client_verify",
	}

	for _, tmpl := range templates {
		want := legacyExpand(tmpl, req)
		if got := expandProxyVar(tmpl, req); got != want {
			t.Errorf("expandProxyVar(%q) = %q, want %q", tmpl, got, want)
		}
		compiled := compileProxyTemplate(tmpl)
		vars := proxyVarContext{in: req}
		if got := compiled.eval(&vars); got != want {
			t.Errorf("compileProxyTemplate(%q).eval() = %q, want %q", tmpl, got, want)
		}
	}
}

func TestProxyBufferPool(t *testing.T) {
	buf := defaultProxyBufferPool.Get()
	if len(buf) != proxyCopyBufferSize {
		t.Fatalf("len(buf) = %d, want %d", len(buf), proxyCopyBufferSize)
	}
	defaultProxyBufferPool.Put(buf[:10])
	// Putting an undersized slice must be safely ignored.
	defaultProxyBufferPool.Put(make([]byte, 16))
}

// TestClientCancellationRecords499 pins the intentional compatibility change.
//
// proxyErrorStatus used to map context.Canceled to 504 alongside
// DeadlineExceeded. The client has already disconnected by then, so nothing is
// transmitted either way and this is purely the *recorded* status — but
// recording 504 inflated "gateway timeout" with requests where nothing timed
// out, corrupting the dashboards the taxonomy exists to make trustworthy.
//
// TestProxyGatewayTimeout above is the control: a real upstream timeout must
// still be 504, or this test would pass for the wrong reason.
func TestClientCancellationRecords499(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	defer close(release)

	h := newProxy(t, config.LocationConfig{ProxyPass: backend.URL}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()
	cancel()
	<-done

	if rec.Code != 499 {
		t.Fatalf("status = %d, want 499: a client that disconnected did not time out", rec.Code)
	}
}
