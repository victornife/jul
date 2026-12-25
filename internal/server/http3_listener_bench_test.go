// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"jul/internal/config"
	"jul/internal/lifecycle"
)

func BenchmarkInstalledTLSListenerHandler(b *testing.B) {
	const addr = "127.0.0.1:0"
	cert, key := writeSelfSigned(b, b.TempDir(), "listener", "localhost")
	cfg := tlsCfgFor(addr, cert, key, "localhost")
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true}
	s := New(cfg, cfg, lifecycle.Fingerprint{}, discardLogger(), nil, nil, nil)
	g := s.newGeneration(map[string]http.Handler{addr: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil, 1)
	s.handlers.Store(g)
	entry, err := s.buildListenerEntry(addr, cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		_ = entry.ln.Close()
		_ = entry.h3.Close(context.Background())
	})
	s.listeners[addr] = entry
	s.publishRuntimeStateDirect(g.genID)
	for _, test := range []struct {
		name  string
		major int
		h     http.Handler
	}{
		{"h2", 2, entry.httpd.Handler},
		{"h3", 3, entry.h3.(*h3Conn).server.Handler},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				req := httptest.NewRequest(http.MethodGet, "https://localhost/", nil)
				req.ProtoMajor = test.major
				writer := httptest.NewRecorder()
				for pb.Next() {
					test.h.ServeHTTP(writer, req)
				}
			})
		})
	}
}
