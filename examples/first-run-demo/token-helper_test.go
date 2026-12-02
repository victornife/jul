// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenHandlerRequiresConsoleOrigin(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("demo-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler := tokenHandler(tokenFile, "http://127.0.0.1:19091")

	for _, origin := range []string{"", "http://localhost:19091", "https://127.0.0.1:19091"} {
		req := httptest.NewRequest(http.MethodGet, "/token", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "demo-token") {
			t.Errorf("origin %q response = %d, body %q; want 404 without token", origin, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("origin %q received CORS access", origin)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/token", nil)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "demo-token" ||
		rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("top-level navigation response = %d, %q, headers %v", rec.Code, rec.Body.String(), rec.Header())
	}

	req = httptest.NewRequest(http.MethodGet, "/token", nil)
	req.Header.Set("Origin", "http://127.0.0.1:19091")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "demo-token" {
		t.Fatalf("allowed origin response = %d, %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:19091" ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("token response headers are not narrowly scoped: %v", rec.Header())
	}
}
