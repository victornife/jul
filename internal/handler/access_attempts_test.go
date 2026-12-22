// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/upstream"
)

func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func recordAttempts(t *testing.T, h http.Handler, n int) []middleware.AccessRecord {
	t.Helper()
	var records []middleware.AccessRecord
	front := httptest.NewServer(middleware.AccessLog(sinkFunc(func(rec middleware.AccessRecord) {
		records = append(records, rec)
	}))(h))
	defer front.Close()
	for i := 0; i < n; i++ {
		resp, err := front.Client().Get(front.URL + "/attempt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	front.Close()
	if len(records) != n {
		t.Fatalf("got %d records, want %d", len(records), n)
	}
	return records
}

func TestProxyRecordsFailedAttemptWithoutResponder(t *testing.T) {
	dead := closedAddr(t)
	rec := recordAttempts(t, newProxy(t, config.LocationConfig{ProxyPass: "http://" + dead}, nil), 1)[0]
	got := rec.Upstream.Recorded()
	if len(got) != 1 || got[0].Backend != dead || got[0].Outcome != string(upstream.ReasonUpstreamConnectFailed) || got[0].Status != 0 {
		t.Fatalf("attempts = %+v, want one connect failure against %s", got, dead)
	}
	if rec.Upstream.Responder != "" {
		t.Fatalf("responder = %q for a Jul-generated %d, want none", rec.Upstream.Responder, rec.Status)
	}
	if rec.Status != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Status)
	}
}

func TestProxyRecordsNoEligibleBackendWithoutAnAttempt(t *testing.T) {
	addr := closedAddr(t)
	upstreams := map[string]config.UpstreamConfig{
		"api": {Name: "api", Strategy: "round_robin", MaxFails: 1, FailTimeout: config.Duration(10 * time.Second),
			Servers: []config.UpstreamServer{{Address: addr, Weight: 1}}},
	}
	h, err := NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://api"}, upstreams, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.(*proxyHandler).Close() })
	records := recordAttempts(t, h, 2)
	if records[0].Upstream.Total != 1 || records[0].Upstream.NotAttempted != "" {
		t.Fatalf("first request should attempt a connection: %+v", records[0].Upstream)
	}
	if records[1].Status != http.StatusServiceUnavailable || records[1].Upstream.Total != 0 ||
		records[1].Upstream.NotAttempted != middleware.UpstreamNotAttemptedNoBackend {
		t.Fatalf("second request should report an ineligible pool without an attempt: %+v", records[1])
	}
}

func TestProxyRecordsBackendTLSFailureWithoutResponder(t *testing.T) {
	ca := newBackendPKI(t)
	unrelatedCA := newBackendPKI(t)
	origin := tlsBackend(t, &tls.Config{
		Certificates: []tls.Certificate{ca.issue(t, "backend", []string{"inventory.internal"}, nil)},
	}, okBackend())
	for _, tc := range []struct {
		category string
		policy   config.BackendTLSConfig
	}{
		{backendtls.FailureHostnameMismatch, config.BackendTLSConfig{ServerName: "wrong.internal", CAMode: "file_only", CAFile: ca.caPath}},
		{backendtls.FailureUnknownAuthority, config.BackendTLSConfig{ServerName: "inventory.internal", CAMode: "file_only", CAFile: unrelatedCA.caPath}},
	} {
		t.Run(tc.category, func(t *testing.T) {
			rec := recordAttempts(t, newProxy(t, config.LocationConfig{ProxyPass: origin.URL, BackendTLS: &tc.policy}, nil), 1)[0]
			attempts := rec.Upstream.Recorded()
			if len(attempts) != 1 || attempts[0].Outcome != string(upstream.ReasonUpstreamTLSIdentity) ||
				attempts[0].TLSFailure != tc.category || attempts[0].Status != 0 ||
				rec.Upstream.Responder != "" || rec.Status != http.StatusBadGateway {
				t.Fatalf("want a TLS failure without a responder; attempts=%+v responder=%q status=%d",
					attempts, rec.Upstream.Responder, rec.Status)
			}
		})
	}
}

func TestProxyRecordsRetryOrderAndResponder(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer live.Close()
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer busy.Close()
	liveAddr := strings.TrimPrefix(live.URL, "http://")
	busyAddr := strings.TrimPrefix(busy.URL, "http://")
	dead := closedAddr(t)

	cases := []struct {
		name      string
		first     string
		retryOn   []string
		wantFirst middleware.UpstreamAttempt
	}{
		{"connect failure then response", dead, nil, middleware.UpstreamAttempt{Backend: dead, Outcome: string(upstream.ReasonUpstreamConnectFailed)}},
		{"retried 503 then response", busyAddr, []string{"http_503"}, middleware.UpstreamAttempt{Backend: busyAddr, Outcome: middleware.AttemptOutcomeResponse, Status: http.StatusServiceUnavailable}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ups := map[string]config.UpstreamConfig{"pool": {
				Name:     "pool",
				Strategy: "round_robin",
				Servers:  []config.UpstreamServer{{Address: tc.first, Weight: 1}, {Address: liveAddr, Weight: 1}},
				Resilience: &config.ResilienceConfig{
					MaxFails: 100,
					RetryOn:  tc.retryOn,
				},
			}}
			// Round robin starts each request on a different member, so one of
			// two requests begins on the failing one.
			records := recordAttempts(t, newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups), 2)
			var retried *middleware.AccessRecord
			for i := range records {
				if records[i].Upstream.Total == 2 {
					retried = &records[i]
				}
			}
			if retried == nil {
				t.Fatalf("no record retried: %+v", records)
			}
			want := []middleware.UpstreamAttempt{tc.wantFirst, {Backend: liveAddr, Outcome: middleware.AttemptOutcomeResponse, Status: http.StatusOK}}
			got := retried.Upstream.Recorded()
			if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("attempts = %+v, want %+v", got, want)
			}
			if retried.Upstream.Responder != liveAddr || retried.Status != http.StatusOK || retried.Upstream.Truncated() {
				t.Fatalf("responder = %q status = %d truncated = %v, want %s 200 complete", retried.Upstream.Responder, retried.Status, retried.Upstream.Truncated(), liveAddr)
			}
		})
	}
}

func TestProxyRecordsRetainedStopResponder(t *testing.T) {
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer busy.Close()
	busyAddr := strings.TrimPrefix(busy.URL, "http://")
	ups := map[string]config.UpstreamConfig{"pool": {
		Name:       "pool",
		Servers:    []config.UpstreamServer{{Address: busyAddr, Weight: 1}},
		Resilience: &config.ResilienceConfig{MaxFails: 100, RetryOn: []string{"http_503"}, RetryAttempts: 2},
	}}
	rec := recordAttempts(t, newProxy(t, config.LocationConfig{ProxyPass: "http://pool"}, ups), 1)[0]
	if rec.Status != http.StatusServiceUnavailable || rec.Upstream.Responder != busyAddr {
		t.Fatalf("status = %d responder = %q, want the relayed upstream 503 from %s", rec.Status, rec.Upstream.Responder, busyAddr)
	}
	for _, at := range rec.Upstream.Recorded() {
		if at.Backend != busyAddr || at.Outcome != middleware.AttemptOutcomeResponse || at.Status != http.StatusServiceUnavailable {
			t.Fatalf("attempt = %+v, want a 503 response from %s", at, busyAddr)
		}
	}
}

func TestProxyRejectedUpgradeKeepsAttemptWithoutResponder(t *testing.T) {
	switcher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_ = buf.Flush()
	}))
	defer switcher.Close()
	addr := strings.TrimPrefix(switcher.URL, "http://")
	// The client asked for no upgrade, so Jul rejects the backend's 101.
	rec := recordAttempts(t, newProxy(t, config.LocationConfig{ProxyPass: switcher.URL}, nil), 1)[0]
	got := rec.Upstream.Recorded()
	if len(got) != 1 || got[0] != (middleware.UpstreamAttempt{Backend: addr, Outcome: middleware.AttemptOutcomeResponse, Status: http.StatusSwitchingProtocols}) {
		t.Fatalf("attempts = %+v, want one 101 response from %s", got, addr)
	}
	if rec.Status != http.StatusBadGateway || rec.Upstream.Responder != "" {
		t.Fatalf("status = %d responder = %q, want a Jul-generated 502 with no responder", rec.Status, rec.Upstream.Responder)
	}
}
