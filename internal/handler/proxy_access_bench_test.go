// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/redact"
)

// BenchmarkProxyRoundTripAccessLog measures the access-record path around one
// proxied request: with a sink that ignores the record (the tail disabled) and
// with the Console log tail retaining it.
func BenchmarkProxyRoundTripAccessLog(b *testing.B) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer backend.Close()
	ups := map[string]config.UpstreamConfig{"api": {
		Name:     "api",
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: backend.Listener.Addr().String(), Weight: 1}},
		MaxFails: 3,
	}}
	h, err := NewProxy(context.Background(), config.ServerConfig{},
		config.LocationConfig{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://api"}, ups, nil, nil, nil)
	if err != nil {
		b.Fatalf("NewProxy: %v", err)
	}
	// tail-secrets measures the tail's secret-overlap check on backend labels
	// with a few resolved secrets installed.
	secrets := redact.NewState([]string{"tenant-token-0123456789", "db.internal.example:5432", "s3cr3t-password"}, 0)
	for _, tc := range []struct {
		name    string
		sink    middleware.AccessSink
		secrets bool
	}{
		{"tail-disabled", sinkFunc(func(middleware.AccessRecord) {}), false},
		{"tail-enabled", observability.NewLogTail(0), false},
		{"tail-secrets", observability.NewLogTail(0), true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if tc.secrets {
				prev := redact.Global()
				redact.Install(secrets)
				defer redact.Install(prev)
			}
			chain := middleware.RequestID()(middleware.AccessLog(tc.sink)(h))
			req := httptest.NewRequest(http.MethodGet, "/bench", nil)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rec := httptest.NewRecorder()
				chain.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("status = %d", rec.Code)
				}
			}
		})
	}
}
