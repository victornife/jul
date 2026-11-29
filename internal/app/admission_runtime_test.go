// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/quota"
)

func admissionTestPolicy(publicActive int) config.AdmissionPolicyConfig {
	return config.AdmissionPolicyConfig{
		MaxCallers: 16,
		Classes: map[string]config.AdmissionClassConfig{
			"public": {
				Attempts:           config.QuotaLimitConfig{Rate: 100, Burst: 100},
				MaxActive:          publicActive,
				MaxActivePerCaller: 1,
			},
			"ingress": {
				Attempts:  config.QuotaLimitConfig{Rate: 20, Burst: 20},
				MaxActive: 1,
			},
		},
		Certificates: []config.AdmissionCertificateMatch{{
			SHA256: strings.Repeat("a", 64),
			Class:  "ingress",
		}},
	}
}

func prepareAdmissionTestCandidate(t *testing.T, runtime *admissionRuntime, policies map[string]config.AdmissionPolicyConfig) *admissionCandidate {
	t.Helper()
	candidate, err := runtime.prepare(&config.Config{AdmissionPolicies: policies}, nil)
	if err != nil {
		t.Fatalf("prepare admission policies: %v", err)
	}
	t.Cleanup(candidate.Abort)
	return candidate
}

func TestAdmissionReservedSlotsCannotBeConsumedByPublicTraffic(t *testing.T) {
	runtime := newAdmissionRuntime()
	candidate := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	binding := candidate.Binding("edge")
	candidate.Commit()

	publicRelease, _, result, err := binding.admit("public", "client-a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("public admission: result=%v err=%v", result, err)
	}
	defer publicRelease()
	if _, _, result, err := binding.admit("public", "client-b"); err != nil || result != admissionOverloaded {
		t.Fatalf("second public admission: result=%v err=%v, want overloaded", result, err)
	}
	protectedRelease, _, result, err := binding.admit("ingress", "certificate-a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("protected admission while public full: result=%v err=%v", result, err)
	}
	protectedRelease()
}

func TestAdmissionReloadPreservesActiveSlotsAndFencesOldBinding(t *testing.T) {
	runtime := newAdmissionRuntime()
	first := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(2),
	})
	oldBinding := first.Binding("edge")
	first.Commit()

	release, _, result, err := oldBinding.admit("public", "client-a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("initial admission: result=%v err=%v", result, err)
	}
	second := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	newBinding := second.Binding("edge")
	second.Commit()

	if _, _, result, err := oldBinding.admit("public", "client-b"); err != nil || result != admissionStale {
		t.Fatalf("old binding after publication: result=%v err=%v, want stale", result, err)
	}
	if _, _, result, err := newBinding.admit("public", "client-b"); err != nil || result != admissionOverloaded {
		t.Fatalf("new admission while old slot is held: result=%v err=%v, want overloaded", result, err)
	}
	release()
	if rel, _, result, err := newBinding.admit("public", "client-b"); err != nil || result != admissionAllowed {
		t.Fatalf("admission after prior work drains: result=%v err=%v", result, err)
	} else {
		rel()
	}
}

func TestAdmissionRemovalAndRestoreRetainsActiveOwnership(t *testing.T) {
	runtime := newAdmissionRuntime()
	first := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	oldBinding := first.Binding("edge")
	first.Commit()
	release, _, result, err := oldBinding.admit("public", "client-a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("initial admission: result=%v err=%v", result, err)
	}

	removed := prepareAdmissionTestCandidate(t, runtime, nil)
	removed.Commit()
	restored := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	newBinding := restored.Binding("edge")
	restored.Commit()
	if _, _, result, err := newBinding.admit("public", "client-b"); err != nil || result != admissionOverloaded {
		t.Fatalf("restored policy minted an occupied slot: result=%v err=%v", result, err)
	}
	release()
	if rel, _, result, err := newBinding.admit("public", "client-b"); err != nil || result != admissionAllowed {
		t.Fatalf("restored policy after old work drains: result=%v err=%v", result, err)
	} else {
		rel()
	}
}

func TestAdmissionMiddlewareSeparatesAttemptThrottleFromOverload(t *testing.T) {
	policy := admissionTestPolicy(1)
	policy.Classes["public"] = config.AdmissionClassConfig{
		Attempts:  config.QuotaLimitConfig{Rate: 1, Burst: 1},
		MaxActive: 1,
	}
	runtime := newAdmissionRuntime()
	candidate := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{"edge": policy})
	binding := candidate.Binding("edge")
	candidate.Commit()
	handler := admissionMiddleware(binding, nil, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/", nil))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first response status = %d, want 204", first.Code)
	}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/", nil))
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" {
		t.Fatalf("second response = %d Retry-After=%q, want retryable 429", second.Code, second.Header().Get("Retry-After"))
	}
	decisions := runtime.decisionSnapshot()["edge"]
	if decisions["admitted"] != 1 || decisions["attempt_limited"] != 1 {
		t.Fatalf("admission decision snapshot = %#v", decisions)
	}
}

func TestAdmissionCapacitySnapshotReportsLiveReservedSlots(t *testing.T) {
	runtime := newAdmissionRuntime()
	candidate := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(2),
	})
	binding := candidate.Binding("edge")
	candidate.Commit()
	release, _, result, err := binding.admit("public", "client-a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("admission: result=%v err=%v", result, err)
	}
	defer release()
	got := runtime.capacitySnapshot()["edge"]["public"]
	if got.Active != 1 || got.Limit != 2 {
		t.Fatalf("public capacity = %+v, want active=1 limit=2", got)
	}
}

func TestAdmissionClassRequiresVerifiedCertificateAndIgnoresHeaders(t *testing.T) {
	raw := []byte("test certificate material")
	fingerprint := sha256.Sum256(raw)
	binding := &admissionBinding{certificates: map[string]string{
		admissionCertificateKey(fingerprint): "ingress",
	}}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("X-Admission-Class", "ingress")
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: raw}}}
	verifier := middleware.ClientCertVerifier(func(_ *tls.ConnectionState, _ bool) (bool, error) {
		return true, nil
	})
	request = request.WithContext(middleware.WithClientCertVerifier(context.Background(), verifier))

	class, caller := binding.classify(request, nil)
	if class != "ingress" || caller != "certificate:"+admissionCertificateKey(fingerprint) {
		t.Fatalf("verified certificate classification = %q %q", class, caller)
	}

	invalidVerifier := middleware.ClientCertVerifier(func(_ *tls.ConnectionState, _ bool) (bool, error) {
		return false, nil
	})
	request = request.WithContext(middleware.WithClientCertVerifier(context.Background(), invalidVerifier))
	if class, _ := binding.classify(request, nil); class != "public" {
		t.Fatalf("unverified certificate selected class %q, want public", class)
	}
}

func TestAdmissionRuntimeUnavailableAndInactiveSnapshots(t *testing.T) {
	var unavailable *admissionRuntime
	if unavailable.decisionSnapshot() != nil || unavailable.capacitySnapshot() != nil {
		t.Fatal("unavailable runtime returned snapshots")
	}
	if candidate, err := unavailable.prepare(&config.Config{}, nil); err != nil || candidate != nil {
		t.Fatalf("empty unavailable runtime preparation = %v, %v", candidate, err)
	}
	if _, err := unavailable.prepare(&config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": {}},
	}, nil); err == nil {
		t.Fatal("configured policies accepted without a runtime")
	}

	runtime := newAdmissionRuntime()
	first := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(2),
	})
	binding := first.Binding("edge")
	first.Commit()
	release, _, result, err := binding.admit("public", "client")
	if err != nil || result != admissionAllowed {
		t.Fatalf("initial admission: result=%v err=%v", result, err)
	}
	release()
	removed := prepareAdmissionTestCandidate(t, runtime, nil)
	removed.Commit()
	if got := runtime.decisionSnapshot(); len(got) != 0 {
		t.Fatalf("inactive decisions appeared in snapshot: %#v", got)
	}
	if got := runtime.capacitySnapshot(); len(got) != 0 {
		t.Fatalf("inactive capacity appeared in snapshot: %#v", got)
	}
	candidate, err := runtime.prepare(&config.Config{}, nil)
	if err != nil || candidate == nil {
		t.Fatalf("inactive policy cleanup preparation = %v, %v", candidate, err)
	}
	candidate.Commit()
}

func TestAdmissionAttemptPolicyAggregateLimitAndClassComparison(t *testing.T) {
	cfg := config.AdmissionPolicyConfig{
		Classes: map[string]config.AdmissionClassConfig{
			"public":  {Attempts: config.QuotaLimitConfig{Rate: quotaMaxRate, Burst: quotaMaxRate}},
			"ingress": {Attempts: config.QuotaLimitConfig{Rate: 1, Burst: 1}},
		},
	}
	if _, err := admissionAttemptPolicy(cfg); err == nil {
		t.Fatal("aggregate attempt allocation above the ceiling was accepted")
	}
	a := map[string]quota.Class{"public": {Shared: quota.Limit{Rate: 1, Burst: 1}}}
	b := map[string]quota.Class{"public": {Shared: quota.Limit{Rate: 1, Burst: 1}}}
	if !sameAdmissionQuotaClasses(a, b) || sameAdmissionQuotaClasses(a, nil) {
		t.Fatal("admission quota class comparison returned an incorrect result")
	}
	b["public"] = quota.Class{Shared: quota.Limit{Rate: 2, Burst: 1}}
	if sameAdmissionQuotaClasses(a, b) {
		t.Fatal("different admission quota classes compared equal")
	}
}

func TestAdmissionRuntimeRegistryReclaimsOnlySafeRetiredPolicies(t *testing.T) {
	runtime := newAdmissionRuntime()
	policies := make(map[string]config.AdmissionPolicyConfig, maxAdmissionPolicyStates)
	for i := 0; i < maxAdmissionPolicyStates; i++ {
		policies[fmt.Sprintf("edge-%d", i)] = admissionTestPolicy(1)
	}
	first := prepareAdmissionTestCandidate(t, runtime, policies)
	first.Commit()

	replacement := make(map[string]config.AdmissionPolicyConfig, len(policies))
	for name, policy := range policies {
		replacement[name] = policy
	}
	replacement["edge-new"] = admissionTestPolicy(1)
	if _, err := runtime.prepare(&config.Config{AdmissionPolicies: replacement}, nil); err == nil {
		t.Fatal("registry accepted a new policy without reclaimable capacity")
	}

	state := runtime.policies["edge-0"]
	state.mu.Lock()
	state.classUsage["public"].active = 1
	state.mu.Unlock()
	delete(replacement, "edge-0")
	if _, err := runtime.prepare(&config.Config{AdmissionPolicies: replacement}, nil); err == nil {
		t.Fatal("registry reclaimed a policy with active slots")
	}

	state.mu.Lock()
	state.classUsage["public"].active = 0
	state.mu.Unlock()
	candidate := prepareAdmissionTestCandidate(t, runtime, replacement)
	candidate.Commit()
	if runtime.policies["edge-0"] != nil || runtime.policies["edge-new"] == nil {
		t.Fatal("safe replacement did not reclaim the outgoing policy")
	}
}

func TestAdmissionCandidateAbortAndNilMethodsAreIdempotent(t *testing.T) {
	var candidate *admissionCandidate
	candidate.Commit()
	candidate.Abort()

	runtime := newAdmissionRuntime()
	prepared := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	prepared.Abort()
	prepared.Abort()
	prepared.Commit()
	if len(runtime.policies) != 0 {
		t.Fatalf("aborted candidate published %d policies", len(runtime.policies))
	}
}

func TestAdmissionRuntimeRejectsUnsafeReconfigurationAndVersionExhaustion(t *testing.T) {
	runtime := newAdmissionRuntime()
	makePolicy := func(prefix string) config.AdmissionPolicyConfig {
		policy := config.AdmissionPolicyConfig{
			MaxCallers: 2048,
			Classes:    make(map[string]config.AdmissionClassConfig, 8),
		}
		for i := 0; i < 8; i++ {
			policy.Classes[fmt.Sprintf("%s-%d", prefix, i)] = config.AdmissionClassConfig{
				Attempts:  config.QuotaLimitConfig{Rate: 1, Burst: 1},
				MaxActive: 1,
			}
		}
		return policy
	}
	policy := makePolicy("edge")
	first := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{"edge": policy})
	binding := first.Binding("edge")
	first.Commit()

	for class := range policy.Classes {
		release, _, result, err := binding.admit(class, "alice")
		if err != nil || result != admissionAllowed {
			t.Fatalf("admit %s: result=%v err=%v", class, result, err)
		}
		release()
	}
	if _, err := runtime.prepare(&config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": makePolicy("replacement")},
	}, nil); err == nil || !strings.Contains(err.Error(), "caller-state registry") {
		t.Fatalf("unsafe caller-state replacement: %v", err)
	}

	state := runtime.policies["edge"]
	state.mu.Lock()
	state.version = ^uint64(0)
	state.mu.Unlock()
	changed := config.AdmissionPolicyConfig{
		MaxCallers: policy.MaxCallers,
		Classes:    make(map[string]config.AdmissionClassConfig, len(policy.Classes)),
	}
	for name, class := range policy.Classes {
		changed.Classes[name] = class
	}
	class := changed.Classes["edge-0"]
	class.MaxActive++
	changed.Classes["edge-0"] = class
	if _, err := runtime.prepare(&config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": changed},
	}, nil); err == nil || !strings.Contains(err.Error(), "version exhausted") {
		t.Fatalf("changed policy at exhausted version: %v", err)
	}
	if _, err := runtime.prepare(&config.Config{}, nil); err == nil || !strings.Contains(err.Error(), "version exhausted") {
		t.Fatalf("removed policy at exhausted version: %v", err)
	}
}

func TestAdmissionPublicationClientAuthChangeFencesOldBinding(t *testing.T) {
	runtime := newAdmissionRuntime()
	policies := map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)}
	cfg := &config.Config{
		AdmissionPolicies: policies,
		Servers: []config.ServerConfig{{
			Listen:    "127.0.0.1:8080",
			Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}},
		}},
	}
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldBinding := first.Binding("edge")
	first.Commit()

	second, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	release, err := second.pauseAndCheckClientAuth(func(addr string) bool {
		return addr == "127.0.0.1:8080"
	})
	if err != nil {
		second.Abort()
		t.Fatal(err)
	}
	newBinding := second.Binding("edge")
	second.Commit()
	release()

	if _, _, result, err := oldBinding.admit("public", "client"); err != nil || result != admissionStale {
		t.Fatalf("old binding after client-auth change: result=%v err=%v", result, err)
	}
	if _, _, result, err := newBinding.admit("public", "client"); err != nil || result != admissionAllowed {
		t.Fatalf("new binding after client-auth change: result=%v err=%v", result, err)
	}
}

func TestAdmissionBindingDecisionAndLeaseEdges(t *testing.T) {
	runtime := newAdmissionRuntime()
	policy := admissionTestPolicy(2)
	public := policy.Classes["public"]
	public.Attempts = config.QuotaLimitConfig{Rate: 2, Burst: 2}
	public.MaxActivePerCaller = 1
	policy.Classes["public"] = public
	candidate := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{"edge": policy})
	binding := candidate.Binding("edge")
	candidate.Commit()

	firstRelease, _, result, err := binding.admit("public", "alice")
	if err != nil || result != admissionAllowed {
		t.Fatalf("first caller admission: result=%v err=%v", result, err)
	}
	if _, _, result, err := binding.admit("public", "alice"); err != nil || result != admissionOverloaded {
		t.Fatalf("per-caller saturation: result=%v err=%v", result, err)
	}
	firstRelease()
	firstRelease()
	if _, _, result, err := binding.admit("public", "bob"); err != nil || result != admissionRateLimited {
		t.Fatalf("depleted attempt budget: result=%v err=%v", result, err)
	}
	if _, _, result, err := binding.admit("missing", "alice"); err == nil || result != admissionOverloaded {
		t.Fatalf("unknown class: result=%v err=%v", result, err)
	}

	state := binding.state
	state.mu.Lock()
	delete(state.classLimits, "ingress")
	state.mu.Unlock()
	if _, _, result, err := binding.admit("ingress", "carol"); err != nil || result != admissionStale {
		t.Fatalf("missing published class limit: result=%v err=%v", result, err)
	}

	decisions := []struct {
		result admissionResult
		err    error
		want   string
	}{
		{admissionAllowed, nil, "admitted"},
		{admissionRateLimited, nil, "attempt_limited"},
		{admissionOverloaded, nil, "overloaded"},
		{admissionStale, nil, "stale"},
		{admissionAllowed, errors.New("internal"), "internal_error"},
	}
	for _, decision := range decisions {
		if got := state.recordDecision(decision.result, decision.err); got != decision.want {
			t.Errorf("recordDecision(%v, %v) = %q, want %q", decision.result, decision.err, got, decision.want)
		}
	}

	for _, test := range []struct {
		delay time.Duration
		want  string
	}{
		{delay: 0, want: ""},
		{delay: time.Nanosecond, want: "1"},
		{delay: time.Second, want: "1"},
		{delay: time.Second + 1, want: "2"},
	} {
		recorder := httptest.NewRecorder()
		admissionRetryAfter(recorder, test.delay)
		if got := recorder.Header().Get("Retry-After"); got != test.want {
			t.Errorf("Retry-After(%s) = %q, want %q", test.delay, got, test.want)
		}
	}
}

func TestAdmissionMiddlewareDoesNotDispatchStaleOverloadedOrFailedRequests(t *testing.T) {
	if admissionMiddleware(nil, nil, nil, nil) != nil {
		t.Fatal("nil binding produced middleware")
	}

	runtime := newAdmissionRuntime()
	candidate := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{
		"edge": admissionTestPolicy(1),
	})
	binding := candidate.Binding("edge")
	candidate.Commit()
	dispatched := 0
	var outcomes []string
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched++
		w.WriteHeader(http.StatusNoContent)
	})
	observe := func(outcome string) { outcomes = append(outcomes, outcome) }

	activeRelease, _, result, err := binding.admit("public", "reserved")
	if err != nil || result != admissionAllowed {
		t.Fatalf("reserve public slot: result=%v err=%v", result, err)
	}
	overloaded := httptest.NewRecorder()
	admissionMiddleware(binding, nil, nil, observe)(next).ServeHTTP(
		overloaded, httptest.NewRequest(http.MethodGet, "/", nil),
	)
	activeRelease()
	if overloaded.Code != http.StatusServiceUnavailable || dispatched != 0 {
		t.Fatalf("overloaded response = %d, dispatched=%d", overloaded.Code, dispatched)
	}

	staleBinding := *binding
	staleBinding.version++
	stale := httptest.NewRecorder()
	admissionMiddleware(&staleBinding, nil, nil, observe)(next).ServeHTTP(
		stale, httptest.NewRequest(http.MethodGet, "/", nil),
	)
	if stale.Code != http.StatusServiceUnavailable || stale.Header().Get("Retry-After") != "1" || dispatched != 0 {
		t.Fatalf("stale response = %d Retry-After=%q dispatched=%d", stale.Code, stale.Header().Get("Retry-After"), dispatched)
	}

	raw := []byte("certificate mapped to an invalid class")
	fingerprint := sha256.Sum256(raw)
	binding.certificates = map[string]string{admissionCertificateKey(fingerprint): "missing"}
	failedRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	failedRequest.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Raw: raw}}}
	failedRequest = failedRequest.WithContext(middleware.WithClientCertVerifier(
		failedRequest.Context(),
		middleware.ClientCertVerifier(func(*tls.ConnectionState, bool) (bool, error) { return true, nil }),
	))
	failed := httptest.NewRecorder()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	admissionMiddleware(binding, nil, logger, observe)(next).ServeHTTP(failed, failedRequest)
	if failed.Code != http.StatusInternalServerError || dispatched != 0 {
		t.Fatalf("failed response = %d, dispatched=%d", failed.Code, dispatched)
	}
	if len(outcomes) != 3 || outcomes[0] != "overloaded" || outcomes[1] != "stale" || outcomes[2] != "internal_error" {
		t.Fatalf("observed outcomes = %#v", outcomes)
	}
}
