// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/resilience"
	"jul/internal/upstream"
)

func TestForwardAuthDenialsNeverRetryOrTripBreakerUnderAllApplicationPolicies(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		location   string
		wantStatus int
	}{
		{"401 unauthorized denial", http.StatusUnauthorized, "", http.StatusUnauthorized},
		{"403 forbidden denial", http.StatusForbidden, "", http.StatusForbidden},
		{"302 login redirect", http.StatusFound, "https://login.example/start", http.StatusFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var authCalls, protectedCalls atomic.Int64
			authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				authCalls.Add(1)
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
				}
				w.WriteHeader(tc.status)
			}))
			defer authSrv.Close()

			addr := strings.TrimPrefix(authSrv.URL, "http://")
			pool, err := upstream.NewPool(config.UpstreamConfig{
				Name:     "authpool",
				Strategy: "round_robin",
				Servers:  []config.UpstreamServer{{Address: addr, Weight: 1}, {Address: addr, Weight: 1}},
				Resilience: &config.ResilienceConfig{
					MaxFails:    1,
					FailTimeout: config.Duration(time.Hour),
					RetryOn:     []string{"http_500", "http_502", "http_503", "http_504", "http_429"},
					CircuitOn:   []string{"http_500", "http_502", "http_503", "http_504", "http_429"},
				},
			}, "http")
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()

			a, err := New(context.Background(), config.AuthConfig{
				ForwardAuth: &config.ForwardAuthConfig{URL: authSrv.URL},
			}, Options{ForwardPool: pool})
			if err != nil {
				t.Fatal(err)
			}

			h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				protectedCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://app.example/secret", nil))

			if protectedCalls.Load() != 0 {
				t.Fatal("denied request reached protected handler")
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if authCalls.Load() != 1 {
				t.Fatalf("auth calls = %d, want 1 (valid denial must never retry)", authCalls.Load())
			}
			for _, b := range pool.Backends() {
				if !b.Available() || b.FailCount() != 0 || b.Inflight() != 0 {
					t.Fatalf("denial altered circuit state: available=%t fails=%d inflight=%d", b.Available(), b.FailCount(), b.Inflight())
				}
			}
		})
	}
}

func TestForwardAuthApplicationFailureRetryCircuitAndFailClosed(t *testing.T) {
	failover := func(t *testing.T, status int, outcome string) {
		t.Helper()
		var badCalls, goodCalls, protectedCalls atomic.Int64
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			badCalls.Add(1)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(status)
		}))
		defer badSrv.Close()

		goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			goodCalls.Add(1)
			w.Header().Set("X-Auth-User", "alice")
			w.WriteHeader(http.StatusOK)
		}))
		defer goodSrv.Close()

		pool, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "authpool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(badSrv.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(goodSrv.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				RetryOn:     []string{outcome},
				CircuitOn:   []string{outcome},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		a, err := New(context.Background(), config.AuthConfig{
			ForwardAuth: &config.ForwardAuthConfig{
				URL:                 "http://authpool/verify",
				AuthResponseHeaders: []string{"X-Auth-User"},
			},
		}, Options{ForwardPool: pool, Observe: true})
		if err != nil {
			t.Fatal(err)
		}

		var gotUser string
		h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			protectedCalls.Add(1)
			gotUser = r.Header.Get("X-Auth-User")
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://app.example/secret", nil))
		if rec.Code != http.StatusOK || protectedCalls.Load() != 1 || gotUser != "alice" {
			t.Fatalf("failover result: code=%d protected=%d user=%q", rec.Code, protectedCalls.Load(), gotUser)
		}
		if badCalls.Load() != 1 || goodCalls.Load() != 1 {
			t.Fatalf("replica calls = (%d, %d), want (1, 1)", badCalls.Load(), goodCalls.Load())
		}
		if pool.Backends()[0].Available() {
			t.Fatalf("bad auth replica did not trip with circuit_on=[%s]", outcome)
		}
		if got := a.Evidence().Read().Checks[0].Outcomes; len(got) != 1 || got[0] != (DecisionCount{Reason: "allowed", Count: 1}) {
			t.Fatalf("discarded attempt entered the route window: %+v", got)
		}

		// Second request routes directly to the healthy replica without touching badSrv.
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://app.example/secret", nil))
		if rec2.Code != http.StatusOK || badCalls.Load() != 1 || goodCalls.Load() != 2 {
			t.Fatalf("post-trip calls = (%d, %d) code=%d", badCalls.Load(), goodCalls.Load(), rec2.Code)
		}
	}
	t.Run("503 fails over to healthy replica and trips failing replica", func(t *testing.T) {
		failover(t, http.StatusServiceUnavailable, "http_503")
	})
	t.Run("429 fails over without recording throttling", func(t *testing.T) {
		failover(t, http.StatusTooManyRequests, "http_429")
	})

	t.Run("exhausted 503 and abandoned-then-transport-failure both fail closed", func(t *testing.T) {
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer badSrv.Close()

		// Replica 1 returns 503, Replica 2 is unreachable (127.0.0.1:1): must fail closed (0 protected calls).
		pool, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "authpool-closed",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(badSrv.URL, "http://"), Weight: 1},
				{Address: "127.0.0.1:1", Weight: 1},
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
		defer pool.Close()

		a, err := New(context.Background(), config.AuthConfig{
			ForwardAuth: &config.ForwardAuthConfig{URL: "http://authpool-closed/verify"},
		}, Options{ForwardPool: pool})
		if err != nil {
			t.Fatal(err)
		}

		var protectedCalls atomic.Int64
		h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			protectedCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://app.example/secret", nil))
		if protectedCalls.Load() != 0 || rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("abandoned+transport failure: code=%d protected=%d, want 503 and 0 protected calls", rec.Code, protectedCalls.Load())
		}

		// Both replicas are now circuit-open; next request must also fail closed without calling protected handler.
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://app.example/secret", nil))
		if protectedCalls.Load() != 0 || rec2.Code != http.StatusServiceUnavailable {
			t.Fatalf("open-circuit follow-up: code=%d protected=%d, want 503 and 0 protected calls", rec2.Code, protectedCalls.Load())
		}
	})
}

func TestJWKSApplicationOutcomesCacheAndHalfOpenProbeSafety(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	validToken := signRS256(t, privKey, "kid-live", validClaims())
	forgedToken := signRS256(t, otherKey, "kid-live", validClaims())
	unknownKidToken := signRS256(t, privKey, "kid-unknown", validClaims())

	t.Run("503 on JWKS replica 1 fails over to replica 2 and trips replica 1", func(t *testing.T) {
		var badHits atomic.Int64
		badJWKS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			badHits.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer badJWKS.Close()

		goodJWKS := newJWKSServer(t, rsaJWK("kid-live", &privKey.PublicKey))

		pool, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwkspool",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(badJWKS.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(goodJWKS.URL, "http://"), Weight: 1},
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
		defer pool.Close()

		a, err := New(context.Background(), config.AuthConfig{
			JWT: &config.JWTAuthConfig{
				JWKSURL:    "http://jwkspool/jwks.json",
				Issuer:     "https://issuer.example",
				Audience:   "my-api",
				Algorithms: []string{"RS256"},
			},
		}, Options{JWKSPool: pool})
		if err != nil {
			t.Fatal(err)
		}

		var protectedCalls atomic.Int64
		h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			protectedCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, bearerReq(validToken))
		if rec.Code != http.StatusOK || protectedCalls.Load() != 1 {
			t.Fatalf("valid token after JWKS 503 failover: code=%d protected=%d", rec.Code, protectedCalls.Load())
		}
		if badHits.Load() != 1 || goodJWKS.fetchCount() != 1 {
			t.Fatalf("JWKS hits = (%d, %d), want (1, 1)", badHits.Load(), goodJWKS.fetchCount())
		}
		if pool.Backends()[0].Available() {
			t.Fatal("JWKS replica 1 should have tripped on 503 with circuit_on=[http_503]")
		}

		// Unverified/forged token and unknown kid must ALWAYS be denied (401).
		for _, badTok := range []string{forgedToken, unknownKidToken, ""} {
			r := httptest.NewRecorder()
			h.ServeHTTP(r, bearerReq(badTok))
			if r.Code != http.StatusUnauthorized {
				t.Fatalf("bad token produced status %d, want 401", r.Code)
			}
		}
		if protectedCalls.Load() != 1 {
			t.Fatalf("unverified or unknown-kid token reached protected handler: count=%d", protectedCalls.Load())
		}
	})

	t.Run("invalid 200 payload, oversized 200 payload and unselected 404 stay HealthNeutral and cannot close a half-open circuit", func(t *testing.T) {
		for _, payloadCase := range []struct {
			name   string
			status int
			body   []byte
		}{
			{"invalid json on 200", http.StatusOK, []byte(`{"not":"jwks"}`)},
			{"oversized >1MiB on 200", http.StatusOK, bytes.Repeat([]byte("a"), maxJWKSBytes+16)},
			{"unselected 404", http.StatusNotFound, []byte("not found")},
		} {
			t.Run(payloadCase.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(payloadCase.status)
					_, _ = w.Write(payloadCase.body)
				}))
				defer srv.Close()

				pool, err := upstream.NewPool(config.UpstreamConfig{
					Name:     "jwks-probe",
					Strategy: "round_robin",
					Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srv.URL, "http://"), Weight: 1}},
					Resilience: &config.ResilienceConfig{
						MaxFails:    1,
						FailTimeout: config.Duration(10 * time.Millisecond),
						CircuitOn:   []string{"http_503"},
					},
				}, "http")
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()

				// Trip the circuit, then let cooldown elapse so the next request is a HALF_OPEN probe.
				at, err := pool.Pick()
				if err != nil {
					t.Fatal(err)
				}
				pool.MarkFailure(at)
				pool.Release(at.Backend)
				time.Sleep(20 * time.Millisecond)
				if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
					t.Fatalf("state before JWKS probe = %s, want circuit_half_open", st)
				}

				c := newJWKSCache(srv.URL, srv.Client(), pool)
				if err := c.refresh(); err == nil {
					t.Fatal("expected broken JWKS refresh to fail")
				}
				// A failed JWKS refresh must return the probe slot neutrally, NOT close the half-open circuit!
				if st := pool.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
					t.Fatalf("failed JWKS refresh changed circuit state to %s, want circuit_half_open (must not credit HealthSuccess)", st)
				}
				if inf := pool.Backends()[0].Inflight(); inf != 0 {
					t.Fatalf("inflight = %d, want 0", inf)
				}
			})
		}
	})

	t.Run("dependency RetainOnStop, custom clock and body-read transport error paths", func(t *testing.T) {
		// Single-replica 503 with retry_on hits StopNoBackend -> RetainOnStop records exactly 1 failure.
		srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "Sun, 29 Nov 2026 12:00:00 GMT")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv503.Close()
		p1, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "auth-single",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(srv503.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:  2,
				RetryOn:   []string{"http_503"},
				CircuitOn: []string{"http_503"},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer p1.Close()

		fa := newForwardAuth(srv503.URL, nil, srv503.Client(), p1)
		fa.dep.now = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
		res, err := fa.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || res.statusCode != http.StatusServiceUnavailable || p1.Backends()[0].FailCount() != 1 {
			t.Fatalf("RetainOnStop: res=%+v err=%v fails=%d", res, err, p1.Backends()[0].FailCount())
		}

		// JWKS mid-body read error (both pooled and pool==nil) fails closed and counts transport failure.
		truncJWKS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("short"))
			if conn, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
				_ = conn.Close()
			}
		}))
		defer truncJWKS.Close()

		cNil := newJWKSCache(truncJWKS.URL, truncJWKS.Client(), nil)
		if err := cNil.refresh(); err == nil {
			t.Fatal("expected nil-pool truncated JWKS body to fail")
		}
		pTrunc, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-trunc",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(truncJWKS.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pTrunc.Close()
		cPool := newJWKSCache(truncJWKS.URL, truncJWKS.Client(), pTrunc)
		if err := cPool.refresh(); err == nil || pTrunc.Backends()[0].Available() {
			t.Fatalf("expected pooled truncated JWKS body to fail and trip circuit: err=%v avail=%t", err, pTrunc.Backends()[0].Available())
		}
	})

	t.Run("forward-auth retryable 503 without circuit_on does not close half-open circuit and JWKS blocks HTTPS downgrade redirect", func(t *testing.T) {
		badAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer badAuth.Close()
		goodAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer goodAuth.Close()

		pAuth, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-half-open",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(badAuth.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(goodAuth.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(10 * time.Millisecond),
				RetryOn:     []string{"http_503"},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pAuth.Close()

		at, err := pAuth.Pick()
		if err != nil {
			t.Fatal(err)
		}
		pAuth.MarkFailure(at)
		pAuth.Release(at.Backend)
		time.Sleep(20 * time.Millisecond)
		if st := pAuth.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
			t.Fatalf("replica 0 state before probe = %s, want circuit_half_open", st)
		}

		fa := newForwardAuth("http://fa-half-open/verify", nil, badAuth.Client(), pAuth)
		res, err := fa.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !res.ok {
			t.Fatalf("forward-auth failover failed: res=%+v err=%v", res, err)
		}
		if st := pAuth.Backends()[0].State(); st != upstream.StateCircuitHalfOpen {
			t.Fatalf("abandoned 503 probe closed half-open forward-auth replica: state=%s", st)
		}

		plainTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"keys":[]}`))
		}))
		defer plainTarget.Close()
		tlsRedirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plainTarget.URL+"/jwks.json", http.StatusFound)
		}))
		defer tlsRedirector.Close()

		jwksClient := jwksHTTPClient(nil, time.Second)
		jwksClient.Transport = tlsRedirector.Client().Transport
		if _, rerr := jwksClient.Get(tlsRedirector.URL + "/jwks.json"); rerr == nil || !strings.Contains(rerr.Error(), "refusing redirect from https to non-https") {
			t.Fatalf("expected HTTPS->HTTP JWKS redirect rejection, got err=%v", rerr)
		}

		// Pooled HTTPS->HTTP downgrade redirect and cross-host 503 redirect stay HealthNeutral on shared pool.
		pShared, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-shared",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(tlsRedirector.URL, "https://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				CircuitOn:   []string{"http_503"},
			},
		}, "https")
		if err != nil {
			t.Fatal(err)
		}
		defer pShared.Close()
		cDowngrade := newJWKSCache(tlsRedirector.URL+"/jwks.json", jwksClient, pShared)
		if err := cDowngrade.refresh(); err == nil || !pShared.Backends()[0].Available() {
			t.Fatalf("downgrade redirect err=%v available=%t, want fail-closed without tripping shared pool", err, pShared.Backends()[0].Available())
		}

		crossTarget503 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer crossTarget503.Close()
		crossOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, crossTarget503.URL+"/jwks.json", http.StatusFound)
		}))
		defer crossOrigin.Close()
		// Build a client trusting both test TLS certs by skipping cert verify in this unit test transport.
		baseTr := crossOrigin.Client().Transport.(*http.Transport).Clone()
		baseTr.TLSClientConfig = baseTr.TLSClientConfig.Clone()
		baseTr.TLSClientConfig.InsecureSkipVerify = true
		crossClient := jwksHTTPClient(nil, time.Second)
		crossClient.Transport = baseTr
		pCross, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-cross",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(crossOrigin.URL, "https://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				CircuitOn:   []string{"http_503"},
			},
		}, "https")
		if err != nil {
			t.Fatal(err)
		}
		defer pCross.Close()
		cCross := newJWKSCache(crossOrigin.URL+"/jwks.json", crossClient, pCross)
		if err := cCross.refresh(); err == nil || !pCross.Backends()[0].Available() {
			t.Fatalf("cross-host 503 redirect err=%v available=%t, want fail-closed without blaming origin peer", err, pCross.Backends()[0].Available())
		}
	})

	t.Run("forward-auth fails closed on truncated 200, abandons stalled 503 body immediately, keeps >64KiB capped 200 neutral on half-open, and bounds Retry-After by dependency timeout", func(t *testing.T) {
		// 1. Truncated 200 OK with X-Auth-User must NEVER authorize!
		trunc200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Auth-User", "alice")
			w.Header().Set("Content-Length", "200")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
			if conn, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
				_ = conn.Close()
			}
		}))
		defer trunc200.Close()

		aTrunc, err := New(context.Background(), config.AuthConfig{
			ForwardAuth: &config.ForwardAuthConfig{
				URL:                 trunc200.URL,
				AuthResponseHeaders: []string{"X-Auth-User"},
			},
		}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		var allowedTrunc atomic.Bool
		hTrunc := aTrunc.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			allowedTrunc.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		recTrunc := httptest.NewRecorder()
		hTrunc.ServeHTTP(recTrunc, httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if allowedTrunc.Load() || recTrunc.Code != http.StatusServiceUnavailable {
			t.Fatalf("truncated 200 auth response allowed=%t code=%d, want false/503", allowedTrunc.Load(), recTrunc.Code)
		}

		// 2. Stalled 503 body on replica 1 is abandoned from headers without waiting for body read.
		releaseStall := make(chan struct{})
		stalled503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-releaseStall
		}))
		defer stalled503.Close()
		defer close(releaseStall)
		fast200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer fast200.Close()

		pStall, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-stall",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(stalled503.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(fast200.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pStall.Close()
		faStall := newForwardAuth("http://fa-stall/verify", nil, forwardHTTPClient(nil, 2*time.Second), pStall)
		start := time.Now()
		resStall, err := faStall.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !resStall.ok || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("stalled 503 failover took %s res=%+v err=%v", time.Since(start), resStall, err)
		}

		// 3. Complete (>64 KiB) 200 body authorizes under default-off (preserving pre-#406 behaviour)
		// while leaving HALF_OPEN neutral, and (>64 KiB) 401 denial relays capped denial neutrally.
		big200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Auth-User", "bob")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("x"), (64<<10)+4096))
		}))
		defer big200.Close()
		pBig, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-big",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(big200.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(10 * time.Millisecond),
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pBig.Close()
		at, _ := pBig.Pick()
		pBig.MarkFailure(at)
		pBig.Release(at.Backend)
		time.Sleep(20 * time.Millisecond)
		faBig := newForwardAuth("http://fa-big/verify", []string{"X-Auth-User"}, forwardHTTPClient(nil, time.Second), pBig)
		resBig, err := faBig.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !resBig.ok || resBig.copyHeaders.Get("X-Auth-User") != "bob" || pBig.Backends()[0].State() != upstream.StateCircuitHalfOpen {
			t.Fatalf("complete >64KiB 200 res=%+v err=%v state=%s, want ok=true X-Auth-User=bob and circuit_half_open", resBig, err, pBig.Backends()[0].State())
		}

		big401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(bytes.Repeat([]byte("d"), (64<<10)+128))
		}))
		defer big401.Close()
		pBig401, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-big-401",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(big401.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(10 * time.Millisecond),
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pBig401.Close()
		at401, _ := pBig401.Pick()
		pBig401.MarkFailure(at401)
		pBig401.Release(at401.Backend)
		time.Sleep(20 * time.Millisecond)
		faBig401 := newForwardAuth("http://fa-big-401/verify", nil, forwardHTTPClient(nil, time.Second), pBig401)
		res401, err := faBig401.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || res401.ok || res401.statusCode != http.StatusUnauthorized || len(res401.body) != 64<<10 || pBig401.Backends()[0].State() != upstream.StateCircuitHalfOpen {
			t.Fatalf("capped >64KiB 401 res=%+v err=%v state=%s", res401, err, pBig401.Backends()[0].State())
		}

		// 4. Dependency timeout (100ms) bounds Retry-After: 5s sleep, while a stalled replica timing
		// out at 80ms still counts as HealthFailure, opens its circuit, and fails over to a healthy peer!
		ra5 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer ra5.Close()
		pRA, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-ra-timeout",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(ra5.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(fast200.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pRA.Close()
		faRA := newForwardAuth("http://fa-ra-timeout/verify", nil, forwardHTTPClient(nil, 100*time.Millisecond), pRA)
		t0 := time.Now()
		resRA, err := faRA.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || resRA.statusCode != http.StatusServiceUnavailable || time.Since(t0) > 500*time.Millisecond {
			t.Fatalf("Retry-After > dependency timeout took %s res=%+v err=%v", time.Since(t0), resRA, err)
		}

		releaseTimeoutPeer := make(chan struct{})
		slowPeer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
			<-releaseTimeoutPeer
		}))
		defer slowPeer.Close()
		defer close(releaseTimeoutPeer)
		pSlow, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-slow-failover",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(slowPeer.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(fast200.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pSlow.Close()
		faSlow := newForwardAuth("http://fa-slow-failover/verify", nil, forwardHTTPClient(nil, 60*time.Millisecond), pSlow)
		resSlow, err := faSlow.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !resSlow.ok || pSlow.Backends()[0].Available() {
			t.Fatalf("stalled auth peer failover res=%+v err=%v b0Avail=%t, want ok=true and b0 circuit open", resSlow, err, pSlow.Backends()[0].Available())
		}

		// 5. Cross-host redirected JWKS truncated 200 body stays HealthNeutral on origin peer.
		crossTruncTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("cut"))
			if conn, _, herr := http.NewResponseController(w).Hijack(); herr == nil {
				_ = conn.Close()
			}
		}))
		defer crossTruncTarget.Close()
		crossTruncOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, crossTruncTarget.URL+"/jwks.json", http.StatusFound)
		}))
		defer crossTruncOrigin.Close()
		truncTr := crossTruncOrigin.Client().Transport.(*http.Transport).Clone()
		truncTr.TLSClientConfig = truncTr.TLSClientConfig.Clone()
		truncTr.TLSClientConfig.InsecureSkipVerify = true
		truncClient := jwksHTTPClient(nil, time.Second)
		truncClient.Transport = truncTr
		pCrossTrunc, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-cross-trunc",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(crossTruncOrigin.URL, "https://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
			},
		}, "https")
		if err != nil {
			t.Fatal(err)
		}
		defer pCrossTrunc.Close()
		cCrossTrunc := newJWKSCache(crossTruncOrigin.URL+"/jwks.json", truncClient, pCrossTrunc)
		if err := cCrossTrunc.refresh(); err == nil || !pCrossTrunc.Backends()[0].Available() {
			t.Fatalf("cross-host truncated 200 JWKS err=%v avail=%t, want fail-closed without tripping origin peer", err, pCrossTrunc.Backends()[0].Available())
		}

		// 6. Cross-host JWKS redirect to an unreachable port fails closed without tripping origin peer,
		// and cumulative Retry-After sleep across 3 replicas never exceeds dependency timeout.
		deadRedirectOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://127.0.0.1:1/jwks.json", http.StatusFound)
		}))
		defer deadRedirectOrigin.Close()
		deadTr := deadRedirectOrigin.Client().Transport.(*http.Transport).Clone()
		deadTr.TLSClientConfig = deadTr.TLSClientConfig.Clone()
		deadTr.TLSClientConfig.InsecureSkipVerify = true
		deadClient := jwksHTTPClient(nil, 200*time.Millisecond)
		deadClient.Transport = deadTr
		pDeadRedir, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-dead-redir",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(deadRedirectOrigin.URL, "https://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
			},
		}, "https")
		if err != nil {
			t.Fatal(err)
		}
		defer pDeadRedir.Close()
		cDeadRedir := newJWKSCache(deadRedirectOrigin.URL+"/jwks.json", deadClient, pDeadRedir)
		if err := cDeadRedir.refresh(); err == nil || !pDeadRedir.Backends()[0].Available() {
			t.Fatalf("cross-host unreachable redirect err=%v avail=%t, want fail-closed without tripping origin peer", err, pDeadRedir.Backends()[0].Available())
		}

		raHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		ra1a := httptest.NewServer(raHandler)
		defer ra1a.Close()
		ra1b := httptest.NewServer(raHandler)
		defer ra1b.Close()
		ra1c := httptest.NewServer(raHandler)
		defer ra1c.Close()
		pCumRA, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-cum-ra",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(ra1a.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(ra1b.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(ra1c.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pCumRA.Close()
		faCum := newForwardAuth("http://fa-cum-ra/verify", nil, forwardHTTPClient(nil, 1100*time.Millisecond), pCumRA)
		tCum := time.Now()
		resCum, err := faCum.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || resCum.statusCode != http.StatusServiceUnavailable || time.Since(tCum) > 1600*time.Millisecond {
			t.Fatalf("cumulative Retry-After exceeded timeout budget: elapsed=%s res=%+v err=%v", time.Since(tCum), resCum, err)
		}
	})

	t.Run("JWKS closes discarded and retained bodies exactly once and late auth 503 after circuit_on rollback does not open circuit", func(t *testing.T) {
		goodJWKS := newJWKSServer(t, rsaJWK("kid-live", &privKey.PublicKey))
		srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("jwks-down"))
		}))
		defer srv503.Close()

		var closeCounts []*atomic.Int64
		var mu sync.Mutex
		wrapRT := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			c := &atomic.Int64{}
			mu.Lock()
			closeCounts = append(closeCounts, c)
			mu.Unlock()
			resp.Body = &countingBody{ReadCloser: resp.Body, closes: c}
			return resp, nil
		})
		countClient := &http.Client{Timeout: time.Second, Transport: wrapRT}

		pJWKS, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "jwks-close-once",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(srv503.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(goodJWKS.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{RetryOn: []string{"http_503"}},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pJWKS.Close()
		cache := newJWKSCache("http://jwks-close-once/jwks.json", countClient, pJWKS)
		if err := cache.refresh(); err != nil {
			t.Fatalf("refresh after 503 failover: %v", err)
		}
		mu.Lock()
		if len(closeCounts) != 2 || closeCounts[0].Load() != 1 || closeCounts[1].Load() != 1 {
			t.Fatalf("JWKS body close counts = [%d, %d], want [1, 1]", closeCounts[0].Load(), closeCounts[1].Load())
		}
		mu.Unlock()

		// Late forward-auth 503 arriving after circuit_on rollback must NOT open live circuit.
		enteredAuth := make(chan struct{})
		releaseAuth := make(chan struct{})
		lateAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(enteredAuth)
			<-releaseAuth
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer lateAuth.Close()
		pLateAuth, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-rollback",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(lateAuth.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				CircuitOn:   []string{"http_503"},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pLateAuth.Close()
		faLate := newForwardAuth("http://fa-rollback/verify", nil, forwardHTTPClient(nil, time.Second), pLateAuth)
		doneLate := make(chan forwardResult, 1)
		go func() {
			r, _ := faLate.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
			doneLate <- r
		}()
		<-enteredAuth
		emptyPol, err := resilience.Resolve(resilience.Options{})
		if err != nil {
			t.Fatal(err)
		}
		pLateAuth.SetPolicy(emptyPol)
		close(releaseAuth)
		if got := <-doneLate; got.statusCode != http.StatusServiceUnavailable {
			t.Fatalf("late auth status = %d, want 503", got.statusCode)
		}
		if !pLateAuth.Backends()[0].Available() {
			t.Fatal("late forward-auth 503 opened live circuit after circuit_on rollback")
		}

		// Rollback DURING slow retained forward-auth 503 body read also leaves live circuit available.
		authHdrSent := make(chan struct{})
		releaseAuthBody := make(chan struct{})
		slowAuth503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("err-"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(authHdrSent)
			<-releaseAuthBody
			_, _ = w.Write([]byte("tail"))
		}))
		defer slowAuth503.Close()
		pSlowBodyAuth, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-rollback-body",
			Strategy: "round_robin",
			Servers:  []config.UpstreamServer{{Address: strings.TrimPrefix(slowAuth503.URL, "http://"), Weight: 1}},
			Resilience: &config.ResilienceConfig{
				MaxFails:    1,
				FailTimeout: config.Duration(time.Hour),
				CircuitOn:   []string{"http_503"},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer pSlowBodyAuth.Close()
		faSlowBody := newForwardAuth("http://fa-rollback-body/verify", nil, forwardHTTPClient(nil, time.Second), pSlowBodyAuth)
		doneSlowBody := make(chan forwardResult, 1)
		go func() {
			r, _ := faSlowBody.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
			doneSlowBody <- r
		}()
		<-authHdrSent
		pSlowBodyAuth.SetPolicy(emptyPol)
		close(releaseAuthBody)
		if got := <-doneSlowBody; got.statusCode != http.StatusServiceUnavailable || !pSlowBodyAuth.Backends()[0].Available() {
			t.Fatalf("rollback during auth 503 body read: res=%+v avail=%t", got, pSlowBodyAuth.Backends()[0].Available())
		}

		// Oversized Content-Length (128 KiB) flushing 64 KiB and stalling authorizes immediately without waiting for byte 65,537.
		relStall64 := make(chan struct{})
		stallAfter64K := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "131072")
			w.Header().Set("X-Auth-User", "carol")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("z"), 64<<10))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-relStall64
		}))
		defer stallAfter64K.Close()
		defer close(relStall64)
		fa64 := newForwardAuth(stallAfter64K.URL, []string{"X-Auth-User"}, forwardHTTPClient(nil, 2*time.Second), nil)
		t64 := time.Now()
		res64, err := fa64.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !res64.ok || res64.copyHeaders.Get("X-Auth-User") != "carol" || time.Since(t64) > 500*time.Millisecond {
			t.Fatalf("64KiB prefix of 128KiB 200 stalled: elapsed=%s res=%+v err=%v", time.Since(t64), res64, err)
		}

		// 3-replica failover: replica 1 times out (60ms), replica 2 returns 503 (no Retry-After), replica 3 returns 200 OK.
		relSlow1 := make(chan struct{})
		rep1Slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-relSlow1 }))
		defer rep1Slow.Close()
		defer close(relSlow1)
		rep2503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		defer rep2503.Close()
		rep3200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		defer rep3200.Close()
		p3Rep, err := upstream.NewPool(config.UpstreamConfig{
			Name:     "fa-3rep",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: strings.TrimPrefix(rep1Slow.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(rep2503.URL, "http://"), Weight: 1},
				{Address: strings.TrimPrefix(rep3200.URL, "http://"), Weight: 1},
			},
			Resilience: &config.ResilienceConfig{
				RetryAttempts:       3,
				RetryBackoffInitial: config.Duration(5 * time.Millisecond),
				RetryBackoffMax:     config.Duration(10 * time.Millisecond),
				RetryOn:             []string{"http_503"},
			},
		}, "http")
		if err != nil {
			t.Fatal(err)
		}
		defer p3Rep.Close()
		fa3Rep := newForwardAuth("http://fa-3rep/verify", nil, forwardHTTPClient(nil, 60*time.Millisecond), p3Rep)
		res3Rep, err := fa3Rep.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil))
		if err != nil || !res3Rep.ok {
			t.Fatalf("3-replica timeout->503->200 failover failed: res=%+v err=%v", res3Rep, err)
		}

		// 204 No Content forward-auth authorizes cleanly; exact Retry-After == SleepBudget (1s) succeeds.
		srv204 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv204.Close()
		fa204 := newForwardAuth(srv204.URL, nil, forwardHTTPClient(nil, time.Second), nil)
		if r204, err := fa204.decide(context.Background(), httptest.NewRequest(http.MethodGet, "http://app.example/", nil)); err != nil || !r204.ok {
			t.Fatalf("204 forward-auth failed: res=%+v err=%v", r204, err)
		}
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingBody struct {
	io.ReadCloser
	closes *atomic.Int64
}

func (b *countingBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}
