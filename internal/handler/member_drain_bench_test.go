// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"jul/internal/config"
	"jul/internal/respwriter"
	"jul/internal/upstream"
)

// Measure the normal (non-maintenance) published named HTTP pool, including
// the production exchange owner and full backend round trip.
func BenchmarkMemberDrainNormalNamedProxy(b *testing.B) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer backend.Close()
	reg := upstream.NewRegistry(upstream.RegistryOptions{})
	defer reg.CloseAll()
	cfg := config.UpstreamConfig{Name: "api", Strategy: "round_robin",
		Servers: []config.UpstreamServer{{Address: backend.Listener.Addr().String(), Weight: 1}}}
	reg.Begin()
	h, err := NewProxy(b.Context(), config.ServerConfig{}, config.LocationConfig{ProxyPass: "http://api"},
		map[string]config.UpstreamConfig{"api": cfg}, reg, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer h.(*proxyHandler).Close()
	reg.Commit()
	reg.Activate()
	exchanges := respwriter.NewExchangeRegistry()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/bench", nil)
			w, r, _, done := exchanges.Admit(rec, req, respwriter.EntryCoord{})
			h.ServeHTTP(w, r)
			done()
			if rec.Code != http.StatusOK {
				b.Errorf("status: %d", rec.Code)
			}
		}
	})
}
