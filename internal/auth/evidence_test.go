// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/egress"
	"jul/internal/upstream"
)

func TestAuthEvidenceDecisionWindow(t *testing.T) {
	now := time.Now()
	e := &DecisionEvidence{since: now.Add(-DecisionRetention), cidr: true, method: "basic"}
	e.buckets[0].counts[cidrDenied] = 30
	e.last = 1
	window := e.Read()
	if !window.Expired || len(window.Checks) != 2 ||
		len(window.Checks[0].Outcomes)+len(window.Checks[1].Outcomes) != 0 {
		t.Fatalf("expired observations were retained: %+v", window)
	}
	e.record(cidrDenied, noDecision, noDecision)
	if checks := e.Read().Checks; !reflect.DeepEqual(checks[0].Outcomes, []DecisionCount{{Reason: "cidr_denied", Count: 1}}) ||
		len(checks[1].Outcomes) != 0 {
		t.Fatalf("after CIDR short circuit: %+v", checks)
	}
	e.record(cidrAllowed, credentialMissing, noDecision)
	if checks := e.Read().Checks; !reflect.DeepEqual(checks[0].Outcomes, []DecisionCount{{Reason: "allowed", Count: 1}, {Reason: "cidr_denied", Count: 1}}) ||
		!reflect.DeepEqual(checks[1].Outcomes, []DecisionCount{{Reason: "credential_missing", Count: 1}}) {
		t.Fatalf("after Basic challenge: %+v", checks)
	}
}

func TestAuthEvidenceConcurrentRead(t *testing.T) {
	e := &DecisionEvidence{since: time.Now(), cidr: true, method: "jwt"}
	const writers, perWriter = 12, 800
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range perWriter {
				e.record(cidrAllowed, cachedKeyAllowed, dependencyResponseError)
			}
		})
	}
	read := func() uint64 {
		t.Helper()
		checks := e.Read().Checks
		if len(checks[0].Outcomes) == 0 {
			return 0
		}
		count := checks[0].Outcomes[0].Count
		if !reflect.DeepEqual(checks, []DecisionCheck{
			{Stage: "cidr", Outcomes: []DecisionCount{{Reason: "allowed", Count: count}}},
			{Stage: "jwt", Outcomes: []DecisionCount{{Reason: "allowed_cached_key", Count: count}}},
			{Stage: "jwks_refresh", Outcomes: []DecisionCount{{Reason: "dependency_response_error", Count: count}}},
		}) {
			t.Fatalf("the read saw a partial decision: %+v", checks)
		}
		return count
	}
	for range 100 {
		read()
	}
	wg.Wait()
	if got := read(); got != writers*perWriter {
		t.Fatalf("count=%d, want %d", got, writers*perWriter)
	}
}

func TestAuthEvidenceDependencyFailures(t *testing.T) {
	for _, test := range []struct {
		err  error
		want reason
	}{
		{&egress.BlockError{Subsystem: egress.SubsystemAuth, Reason: egress.ReasonIPNotAllowed}, dependencyEgressDenied},
		{&egress.BlockError{Subsystem: egress.SubsystemDiscovery, Reason: egress.ReasonIPNotAllowed}, dependencyFailed},
		{upstream.ErrOverloaded, dependencyAdmission},
		{upstream.ErrBackendAtCapacity, dependencyAdmission},
		{upstream.ErrNoAvailableBackend, dependencyNoEligible},
		{authPolicyError{"fixture redirect policy"}, dependencyPolicy},
		{context.Canceled, dependencyCancelled},
		{context.DeadlineExceeded, dependencyTimeout},
		{errJWKSResponse, dependencyResponseError},
		{&url.Error{Err: errors.New("fixture transport")}, dependencyTransport},
		{io.ErrUnexpectedEOF, dependencyTransport},
	} {
		if got := dependencyFailure(fmt.Errorf("wrapped: %w", test.err)); got != test.want {
			t.Errorf("%T: got %s, want %s", test.err, reasonCodes[got], reasonCodes[test.want])
		}
	}
}

func BenchmarkRouteAuthCIDR(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("observe=%t", enabled), func(b *testing.B) {
			a, err := New(b.Context(), config.AuthConfig{Allow: []string{"127.0.0.0/8"}}, Options{Observe: enabled})
			if err != nil {
				b.Fatal(err)
			}
			h := a.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.RemoteAddr = "127.0.0.1:6666"
				w := httptest.NewRecorder()
				for pb.Next() {
					h.ServeHTTP(w, req)
				}
			})
		})
	}
}
