// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestIDPreservesClientHeader(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "client-id-123")
	rec := httptest.NewRecorder()

	RequestID()(handler).ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderRequestID); got != "client-id-123" {
		t.Fatalf("response request-id = %q, want client-id-123", got)
	}
}

func TestRequestIDGeneratesNewWhenMissing(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	RequestID()(handler).ServeHTTP(rec, req)

	got := rec.Header().Get(HeaderRequestID)
	if got == "" {
		t.Fatal("expected generated request-id in response, got empty")
	}
	if len(got) != 16 {
		t.Fatalf("generated request-id length = %d, want 16 (hex of 8 bytes)", len(got))
	}
}

func TestRequestIDReplacesAmbiguousAndUnboundedClientValues(t *testing.T) {
	for _, values := range [][]string{{"first", "second"}, {strings.Repeat("x", 129)}, {"has spaces"}} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, value := range values {
			req.Header.Add(HeaderRequestID, value)
		}
		rec := httptest.NewRecorder()
		RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if got := r.Header.Values(HeaderRequestID); len(got) != 1 || got[0] != RequestIDFrom(r.Context()) {
				t.Errorf("forwarded ID differs from context: %v", got)
			}
		})).ServeHTTP(rec, req)
		if got := rec.Header().Get(HeaderRequestID); len(got) != 16 {
			t.Errorf("unsafe ID %v preserved as %q", values, got)
		}
	}
}

func TestRequestIDReusesListenerNormalization(t *testing.T) {
	req := NormalizeRequestID(httptest.NewRequest(http.MethodGet, "/", nil))
	original := GeneratedRequestIDFrom(req.Context())
	if original == "" {
		t.Fatal("listener did not record the generated request ID")
	}
	serve := func() string {
		rec := httptest.NewRecorder()
		RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			values := r.Header.Values(HeaderRequestID)
			if len(values) != 1 || values[0] != GeneratedRequestIDFrom(r.Context()) {
				t.Errorf("generated request ID did not agree with routing input: %v", values)
			}
		})).ServeHTTP(rec, req)
		return rec.Header().Get(HeaderRequestID)
	}
	if got := serve(); got != original {
		t.Fatalf("response ID %q differs from listener ID %q", got, original)
	}
	req.Header.Add(HeaderRequestID, "ambiguous")
	if got := serve(); got == "" || got == original {
		t.Fatalf("ambiguous ID was not replaced: %q", got)
	}
}

func TestRequestIDInContext(t *testing.T) {
	var captured string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = RequestIDFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "ctx-test")
	rec := httptest.NewRecorder()

	RequestID()(handler).ServeHTTP(rec, req)

	if captured != "ctx-test" {
		t.Fatalf("request-id from context = %q, want ctx-test", captured)
	}
}

func TestRequestIDFromEmptyContext(t *testing.T) {
	if got := RequestIDFrom(context.Background()); got != "" {
		t.Fatalf("expected empty string from empty context, got %q", got)
	}
}

func TestTraceIDRoundTrip(t *testing.T) {
	ctx := WithTraceID(context.Background(), "trace-42")
	if got := TraceIDFrom(ctx); got != "trace-42" {
		t.Fatalf("trace-id = %q, want trace-42", got)
	}
}

func TestTraceIDFromEmptyContext(t *testing.T) {
	if got := TraceIDFrom(context.Background()); got != "" {
		t.Fatalf("expected empty trace-id, got %q", got)
	}
}

func TestClaimsRoundTrip(t *testing.T) {
	claims := map[string]any{"sub": "user-1", "role": "admin"}
	ctx := WithClaims(context.Background(), claims)
	got := ClaimsFrom(ctx)
	if got == nil {
		t.Fatal("expected claims, got nil")
	}
	if got["sub"] != "user-1" {
		t.Fatalf("claim sub = %v, want user-1", got["sub"])
	}
}

func TestClaimsFromEmptyContext(t *testing.T) {
	if got := ClaimsFrom(context.Background()); got != nil {
		t.Fatalf("expected nil claims, got %v", got)
	}
}

func TestRequestScopeSharesAndIsolatesChildOverrides(t *testing.T) {
	var ran bool
	sink := &captureSink{}
	chain := Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ran = true
			r, outerLabels := WithHTTPMetricLabels(r)
			SetHTTPMetricLabels(r, "edge.example", "route-a")
			SetUpstreamReason(r.Context(), "upstream_timeout")

			// A second WithHTTPMetricLabels or WithUpstreamReason on a child
			// request/context must isolate its own copy without clobbering the
			// parent requestScope.
			childReq, childLabels := WithHTTPMetricLabels(r)
			SetHTTPMetricLabels(childReq, "child.example", "route-b")
			if h, rt := childLabels.Values(); h != "child.example" || rt != "route-b" {
				t.Fatalf("child labels = (%q, %q)", h, rt)
			}
			if h, rt := outerLabels.Values(); h != "edge.example" || rt != "route-a" {
				t.Fatalf("outer labels clobbered = (%q, %q)", h, rt)
			}

			childCtx := WithUpstreamReason(r.Context())
			SetUpstreamReason(childCtx, "circuit_open")
			if got := UpstreamReasonFrom(childCtx); got != "circuit_open" {
				t.Fatalf("child upstream reason = %q, want circuit_open", got)
			}
			if got := UpstreamReasonFrom(r.Context()); got != "upstream_timeout" {
				t.Fatalf("outer upstream reason clobbered = %q, want upstream_timeout", got)
			}

			overrideIDCtx := WithRequestID(r.Context(), "child-id")
			if got := RequestIDFrom(overrideIDCtx); got != "child-id" {
				t.Fatalf("child request id = %q, want child-id", got)
			}
			if got := RequestIDFrom(r.Context()); got != "scoped-id" {
				t.Fatalf("outer request id clobbered = %q, want scoped-id", got)
			}

			markGeneratedResponse(r)
			w.WriteHeader(http.StatusNoContent)
		}),
		RequestID(),
		AccessLog(sink),
		ResponsePolicy(nil, &CORSPolicy{}),
	)

	req := httptest.NewRequest(http.MethodGet, "http://edge.example/", nil)
	req.Header.Set(HeaderRequestID, "scoped-id")
	w := httptest.NewRecorder()
	chain.ServeHTTP(w, req)

	if !ran {
		t.Fatal("handler did not run")
	}
	if len(sink.records) != 1 || sink.records[0].RequestID != "scoped-id" || sink.records[0].UpstreamReason != "upstream_timeout" {
		t.Fatalf("access records = %+v", sink.records)
	}
}

func TestNewIDLength(t *testing.T) {
	id := newID()
	if len(id) != 16 {
		t.Fatalf("id length = %d, want 16", len(id))
	}
}

func TestNewIDUniqueness(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 100; i++ {
		id := newID()
		if _, ok := seen[id]; ok {
			t.Fatalf("duplicate id generated: %s", id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewIDIsHex(t *testing.T) {
	for i := 0; i < 50; i++ {
		id := newID()
		if !isHex(id) {
			t.Fatalf("id %q is not valid hex", id)
		}
	}
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
