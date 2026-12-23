// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"jul/internal/respwriter"
)

func TestUpstreamAttemptsAreBoundedAndOrdered(t *testing.T) {
	var got AccessRecord
	h := AccessLog(sinkFn(func(rec AccessRecord) { got = rec }))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RecordUpstreamAttempt(r.Context(), "", "upstream_connect_failed", 0)
		RecordUpstreamAttempt(r.Context(), "a:1", "", 0)
		for _, b := range []string{"a:1", "b:1", "c:1", "d:1", "e:1"} {
			RecordUpstreamAttempt(r.Context(), b, "upstream_connect_failed", 502)
		}
		RecordUpstreamAttempt(r.Context(), "f:1", AttemptOutcomeResponse, 200)
		SetUpstreamResponder(r.Context(), "")
		SetUpstreamResponder(r.Context(), "f:1")
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	req = req.WithContext(respwriter.WithExchangeRegistry(req.Context(), respwriter.NewExchangeRegistry(), 7))
	RequestID()(h).ServeHTTP(httptest.NewRecorder(), req)

	up := got.Upstream
	if up.Total != 6 || up.N != MaxRecordedAttempts || !up.Truncated() || up.Responder != "f:1" {
		t.Fatalf("attempts = %+v, want 6 total, %d kept, truncated, responder f:1", up, MaxRecordedAttempts)
	}
	for i, b := range []string{"a:1", "b:1", "c:1", "d:1"} {
		if at := up.Recorded()[i]; at.Backend != b || at.Status != 0 {
			t.Fatalf("attempt %d = %+v, want %s with no status", i, at, b)
		}
	}
	if got.Generation != 7 {
		t.Fatalf("generation = %d, want 7", got.Generation)
	}
}

func TestUpstreamAttemptsWithoutScopeAreNoOps(t *testing.T) {
	ctx := context.Background()
	RecordUpstreamAttempt(ctx, "a:1", AttemptOutcomeResponse, 200)
	RecordUpstreamFailure(ctx, "a:1", "upstream_tls_identity", "hostname_mismatch")
	SetUpstreamResponder(ctx, "a:1")
	if got := UpstreamAttemptsFrom(ctx); got.Total != 0 || got.Responder != "" {
		t.Fatalf("attempts without a scope = %+v, want none", got)
	}
	// A context made for the access chain without RequestID still records.
	ctx = WithUpstreamReason(ctx)
	RecordUpstreamAttempt(ctx, "a:1", AttemptOutcomeResponse, 200)
	SetUpstreamResponder(ctx, "a:1")
	if got := UpstreamAttemptsFrom(ctx); got.Total != 1 || got.Responder != "a:1" {
		t.Fatalf("attempts = %+v, want one response from a:1", got)
	}
}

func TestConflictingNativeReferencesCannotRebindTheExchange(t *testing.T) {
	ctx := WithUpstreamReason(t.Context())
	RecordCacheExchange(ctx, 3)
	RecordWAFEvent(ctx, "first")
	RecordCacheExchange(ctx, 3)
	RecordWAFEvent(ctx, "first")
	if got := UpstreamAttemptsFrom(ctx); got.CacheExchange != 3 || got.WAFEventID != "first" {
		t.Fatalf("the same owner should keep its association: %+v", got)
	}
	RecordCacheExchange(ctx, 4)
	RecordWAFEvent(ctx, "second")
	RecordCacheExchange(ctx, 3)
	RecordWAFEvent(ctx, "first")
	if got := UpstreamAttemptsFrom(ctx); got.CacheExchange != 0 || got.WAFEventID != "" {
		t.Fatalf("conflicting owner references must remain unbound: %+v", got)
	}
}

func TestHTTPObservationOnlyAttributesTheResponseJulRelays(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://edge/", nil)
	if got := CarryUpstreamAttempts(t.Context(), req.Context()); CollectsHTTPObservation(got) {
		t.Fatal("unobserved request installed an observation")
	}
	req, outcome := WithHTTPObservation(req)
	validation := CarryUpstreamAttempts(t.Context(), req.Context())
	EnterHTTPProxyPool(validation, "origin", "https")
	RecordHTTPOutcome(validation, HTTPRelayedBackend5xx, http.StatusServiceUnavailable)
	if outcome.Pool != "origin" || outcome.Outcome(http.StatusServiceUnavailable) != HTTPRelayedBackend5xx {
		t.Fatal("the synchronous validation's actual responder was not retained")
	}
	if outcome.Outcome(http.StatusBadGateway) != HTTPOutcomeUnknown {
		t.Fatal("attributed a different status to the backend")
	}
	ClearUpstreamResponder(req.Context())
	if outcome.Pool != "origin" || outcome.Outcome(http.StatusServiceUnavailable) != HTTPOutcomeUnknown {
		t.Fatal("a Jul response with the same status inherited the backend classification")
	}
}

func TestNoAttemptEvidenceIsExplicitAndClearedByAnAttempt(t *testing.T) {
	RecordUpstreamNotAttempted(context.Background(), UpstreamNotAttemptedAdmission)
	ctx := WithUpstreamReason(context.Background())
	RecordUpstreamNotAttempted(ctx, "unbounded reason")
	if got := UpstreamAttemptsFrom(ctx); got.NotAttempted != "" {
		t.Fatalf("unexpected unbounded reason: %+v", got)
	}
	RecordUpstreamNotAttempted(ctx, UpstreamNotAttemptedNoBackend)
	if got := UpstreamAttemptsFrom(ctx); got.NotAttempted != UpstreamNotAttemptedNoBackend || got.Total != 0 {
		t.Fatalf("missing explicit no-attempt evidence: %+v", got)
	}
	RecordUpstreamAttempt(ctx, "a:1", AttemptOutcomeResponse, 200)
	RecordUpstreamNotAttempted(ctx, UpstreamNotAttemptedAdmission)
	if got := UpstreamAttemptsFrom(ctx); got.NotAttempted != "" || got.Total != 1 {
		t.Fatalf("attempt must invalidate no-attempt evidence: %+v", got)
	}
}

type sinkFn func(AccessRecord)

func (f sinkFn) Log(rec AccessRecord) { f(rec) }
