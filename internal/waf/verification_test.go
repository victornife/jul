// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package waf

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"jul/internal/middleware"
	"jul/internal/versionid"
)

func TestWAFVerificationControlMatchesEvaluatedInputs(t *testing.T) {
	versions := versionid.Process()
	makeRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/fixture?example=one", nil)
		r.Header.Set("X-Fixture", "test-marker")
		return r
	}
	original := verificationControl(makeRequest(), versions)
	if original == "" {
		t.Fatal("missing identity for bodyless control")
	}
	h := middleware.RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if got := verificationControl(r, versions); got != original {
			t.Error("Jul's generated correlation ID changed the reviewed identity")
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), makeRequest())
	for _, tc := range []struct {
		name string
		edit func(*http.Request)
	}{
		{"target", func(r *http.Request) { r.URL.RawQuery = "example=two" }},
		{"protocol", func(r *http.Request) { r.Proto = "HTTP/2.0" }},
		{"caller request ID", func(r *http.Request) { r.Header.Set("X-Request-ID", "fixture-caller-id") }},
		{"ambiguous headers", func(r *http.Request) { r.Header.Add("X-Fixture", "test-marker") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := makeRequest()
			tc.edit(r)
			if got := verificationControl(r, versions); got == original {
				t.Error("different or ambiguous input matched the review")
			}
		})
	}
}

func TestWAFVerificationRetentionDoesNotTouchIncidents(t *testing.T) {
	var store VerificationStore
	incidents := NewInvestigationStore(2, time.Minute)
	now := time.Now()
	incidents.Record(TransactionEvent{EventID: "interrupt", Time: now, Outcome: OutcomeInterruptedRequest})
	store.Record(VerificationExchange{ID: "live", Time: now})
	store.Record(VerificationExchange{ID: "expired", Time: now.Add(-VerificationExchangeTTL - time.Second)})
	if _, state := store.Lookup("expired", now); state != "expired" {
		t.Fatalf("expired slot = %q", state)
	}
	store.Record(VerificationExchange{ID: "live", Time: now})
	if _, state := store.Lookup("live", now); state != "ambiguous" {
		t.Fatalf("duplicate = %q", state)
	}
	for i := 0; i < MaxVerificationExchanges; i++ {
		store.Record(VerificationExchange{ID: strconv.Itoa(i), Time: now})
	}
	if _, state := store.Lookup("live", now); state != "missing_or_evicted" {
		t.Fatalf("overwritten slot = %q", state)
	}
	if got := incidents.Snapshot(now, InvestigationFilter{EventID: "interrupt"}); len(got.Events) != 1 {
		t.Fatalf("verification traffic dropped the separate native interruption: %+v", got)
	}
}
