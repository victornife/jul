// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package resilience

import (
	"testing"
	"time"
)

// TestResolveEmptyOptionsSharesDefault pins the compatibility path and the
// allocation property that goes with it: an upstream with no resilience block
// must resolve to the shared unlimited policy rather than a fresh one.
func TestResolveEmptyOptionsSharesDefault(t *testing.T) {
	p, err := Resolve(Options{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if p != Default {
		t.Fatal("an empty block did not resolve to the shared default policy")
	}
	if p.Bounded() {
		t.Fatal("the default policy reports Bounded")
	}
	if p.MaxActiveRequests() != 0 || p.MaxActivePerBackend() != 0 || p.MaxPendingRequests() != 0 || p.PendingTimeout() != 0 {
		t.Fatalf("the default policy is not unlimited: %+v", p)
	}
}

func TestResolveAccepts(t *testing.T) {
	o := Options{
		MaxActiveRequests:   1000,
		MaxActivePerBackend: 250,
		MaxPendingRequests:  100,
		PendingTimeout:      2 * time.Second,
	}
	p, err := Resolve(o)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := p.MaxActiveRequests(); got != 1000 {
		t.Fatalf("MaxActiveRequests = %d, want 1000", got)
	}
	if got := p.MaxActivePerBackend(); got != 250 {
		t.Fatalf("MaxActivePerBackend = %d, want 250", got)
	}
	if got := p.MaxPendingRequests(); got != 100 {
		t.Fatalf("MaxPendingRequests = %d, want 100", got)
	}
	if got := p.PendingTimeout(); got != 2*time.Second {
		t.Fatalf("PendingTimeout = %s, want 2s", got)
	}
	if !p.Bounded() {
		t.Fatal("a policy with an admission limit does not report Bounded")
	}
}

func TestResolveRejects(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"negative admission limit", Options{MaxActiveRequests: -1}},
		{"admission limit above ceiling", Options{MaxActiveRequests: MaxActiveRequestsCeiling + 1}},
		{"negative per-backend limit", Options{MaxActivePerBackend: -1}},
		{"per-backend limit above ceiling", Options{MaxActivePerBackend: MaxActivePerBackendCeiling + 1}},
		{"negative queue", Options{MaxPendingRequests: -1}},
		{"queue above ceiling", Options{MaxActiveRequests: 1, MaxPendingRequests: MaxPendingRequestsCeiling + 1}},
		{"negative pending timeout", Options{MaxActiveRequests: 1, MaxPendingRequests: 1, PendingTimeout: -time.Second}},
		{"pending timeout above ceiling", Options{MaxActiveRequests: 1, MaxPendingRequests: 1, PendingTimeout: PendingTimeoutCeiling + time.Second}},
		// A queue with no admission limit can never fill, because nothing ever
		// waits. Accepting it would mean shipping a control that silently does
		// nothing.
		{"queue without an admission limit", Options{MaxPendingRequests: 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Resolve(tc.opts); err == nil {
				t.Fatalf("Resolve accepted %+v", tc.opts)
			}
		})
	}
}

// TestPolicyBoundedIgnoresQueue pins that the queue alone does not make a policy
// bounded: the queue only exists behind an admission limit, so a consumer
// checking Bounded is asking about limits, not about waiting.
func TestPolicyBoundedIgnoresQueue(t *testing.T) {
	p, err := Resolve(Options{MaxActivePerBackend: 5})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !p.Bounded() {
		t.Fatal("a per-backend limit alone does not report Bounded")
	}
}

func TestResolveOutcomesAndRetryAfterMax(t *testing.T) {
	// Empty slices still return the shared Default singleton.
	def, err := Resolve(Options{RetryOn: []string{}, CircuitOn: []string{}})
	if err != nil || def != Default {
		t.Fatalf("empty outcome slices: policy=%p want Default=%p err=%v", def, Default, err)
	}
	if !def.RetryOn().Empty() || !def.CircuitOn().Empty() || def.RetryOn().Tokens() != nil {
		t.Fatalf("default outcomes not empty: retry=%v circuit=%v", def.RetryOn(), def.CircuitOn())
	}
	if got := def.RetryAfterMax(); got != DefaultRetryAfterMax {
		t.Fatalf("default RetryAfterMax = %s, want %s", got, DefaultRetryAfterMax)
	}

	// Independent retry_on and circuit_on, canonicalized token order, default vs explicit RetryAfterMax.
	p, err := Resolve(Options{
		RetryBackoffInitial: 50 * time.Millisecond,
		RetryOn:             []string{"http_429", "http_503"},
		CircuitOn:           []string{"http_504", "http_500", "http_502"},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !p.RetryOn().Contains(OutcomeUnavailable) || !p.RetryOn().Contains(OutcomeTooManyRequests) || p.RetryOn().Contains(OutcomeServerError) {
		t.Fatalf("unexpected RetryOn mask: %v", p.RetryOn().Tokens())
	}
	if !p.CircuitOn().Contains(OutcomeServerError) || !p.CircuitOn().Contains(OutcomeBadGateway) || !p.CircuitOn().Contains(OutcomeGatewayTimeout) || p.CircuitOn().Contains(OutcomeTooManyRequests) {
		t.Fatalf("unexpected CircuitOn mask: %v", p.CircuitOn().Tokens())
	}
	if p.RetryOn().Contains(OutcomeNone) {
		t.Fatal("OutcomeNone must never match")
	}
	wantRetry := []string{"http_503", "http_429"}
	gotRetry := p.RetryOn().Tokens()
	if len(gotRetry) != len(wantRetry) || gotRetry[0] != wantRetry[0] || gotRetry[1] != wantRetry[1] {
		t.Fatalf("canonical RetryOn tokens = %v, want %v", gotRetry, wantRetry)
	}
	// Implicit DefaultRetryBackoffMax (500ms) does not shrink RetryAfterMax below 5s.
	if got := p.RetryAfterMax(); got != DefaultRetryAfterMax {
		t.Fatalf("implicit backoff max RetryAfterMax = %s, want %s", got, DefaultRetryAfterMax)
	}

	explicit, err := Resolve(Options{
		RetryBackoffInitial: 50 * time.Millisecond,
		RetryBackoffMax:     2 * time.Second,
		RetryOn:             OutcomeTokens(),
	})
	if err != nil {
		t.Fatalf("Resolve explicit: %v", err)
	}
	if got := explicit.RetryAfterMax(); got != 2*time.Second {
		t.Fatalf("explicit RetryAfterMax = %s, want 2s", got)
	}

	for _, bad := range []Options{
		{RetryOn: []string{"503"}},
		{RetryOn: []string{"http_401"}},
		{RetryOn: []string{"http_403"}},
		{RetryOn: []string{"http_404"}},
		{RetryOn: []string{"*"}},
		{RetryOn: []string{"http_503", "http_503"}},
		{CircuitOn: []string{"http_500", "http_500"}},
		{CircuitOn: []string{"unknown"}},
	} {
		if _, err := Resolve(bad); err == nil {
			t.Fatalf("Resolve accepted invalid outcome options: %+v", bad)
		}
	}
}
