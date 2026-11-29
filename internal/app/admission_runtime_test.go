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

func TestAdmissionReloadCountsAllOutstandingSlots(t *testing.T) {
	for _, removeClass := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove_class=%t", removeClass), func(t *testing.T) {
			runtime := newAdmissionRuntime()
			policy := admissionTestPolicy(2)
			first := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{"edge": policy})
			old := first.Binding("edge")
			first.Commit()
			var releases []func()
			for _, request := range []struct{ class, caller string }{
				{"public", "a"}, {"public", "b"}, {"ingress", "c"},
			} {
				release, _, result, err := old.admit(request.class, request.caller)
				if err != nil || result != admissionAllowed {
					t.Fatalf("initial admission: result=%v err=%v", result, err)
				}
				releases = append(releases, release)
				defer release()
			}
			public := policy.Classes["public"]
			public.MaxActive = 1
			policy.Classes["public"] = public
			ingress := policy.Classes["ingress"]
			ingress.MaxActive = 2
			policy.Classes["ingress"] = ingress
			if removeClass {
				delete(policy.Classes, "public")
			}
			next := prepareAdmissionTestCandidate(t, runtime, map[string]config.AdmissionPolicyConfig{"edge": policy})
			binding := next.Binding("edge")
			next.Commit()
			if removeClass {
				snapshot := runtime.capacitySnapshot()["edge"]
				if snapshot.Active != 3 || snapshot.Limit != 2 || snapshot.DrainingClasses["public"] != 2 || snapshot.Classes["ingress"].Active != 1 {
					t.Fatalf("capacity with removed class = %+v", snapshot)
				}
			}
			if _, _, result, err := binding.admit("ingress", "d"); err != nil || result != admissionOverloaded {
				t.Fatalf("admission with inherited slots: result=%v err=%v", result, err)
			}
			releases[0]()
			if removeClass {
				if _, _, result, err := binding.admit("ingress", "d"); err != nil || result != admissionOverloaded {
					t.Fatalf("admission while still at reduced ceiling: result=%v err=%v", result, err)
				}
				releases[1]()
			}
			release, _, result, err := binding.admit("ingress", "d")
			if err != nil || result != admissionAllowed {
				t.Fatalf("admission after slots drain: result=%v err=%v", result, err)
			}
			release()
			if removeClass && len(runtime.capacitySnapshot()["edge"].DrainingClasses) != 0 {
				t.Fatal("drained class remains in snapshot")
			}
		})
	}
}

func TestAdmissionDisjointRouteEditDoesNotFence(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{
				{AdmissionPolicy: "edge", Match: config.MatchConfig{Type: "exact", Path: "/protected"}},
				{AdmissionPolicy: "edge", Match: config.MatchConfig{Type: "exact", Path: "/other"}, ProxyPass: "http://old"},
			},
		}},
	}
	runtime := newAdmissionRuntime()
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Commit()
	old := first.BindingForRoute("edge", 0, 0)
	other := first.BindingForRoute("edge", 0, 1)
	cfg.Servers[0].Locations[1].ProxyPass = "http://new"
	next, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	next.Commit()
	if old.scope == other.scope || other.scope.Load() {
		t.Fatal("edited route did not retire only its own fence")
	}
	release, _, result, err := old.admit("public", "client")
	if err != nil || result != admissionAllowed {
		t.Fatalf("disjoint edit fenced admission: result=%v err=%v", result, err)
	}
	release()
	cfg.Servers[0].Locations[1].Match.Path = "/protected"
	overlap, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	overlap.Commit()
	if _, _, result, err := old.admit("public", "other"); err != nil || result != admissionStale {
		t.Fatalf("competing route did not fence admission: result=%v err=%v", result, err)
	}
}

func TestAdmissionRouteFenceTracksCompetitorPrecedence(t *testing.T) {
	for _, tt := range []struct {
		name        string
		protected   config.MatchConfig
		competitors [2]config.MatchConfig
	}{
		{"exact predicates", config.MatchConfig{Type: "exact", Path: "/api", Methods: []string{"GET"}},
			[2]config.MatchConfig{{Type: "exact", Path: "/api", Methods: []string{"GET", "POST"}}, {Type: "exact", Path: "/api"}}},
		{"prefix descendants", config.MatchConfig{Type: "prefix", Path: "/api"},
			[2]config.MatchConfig{{Type: "exact", Path: "/api/data", Methods: []string{"GET"}}, {Type: "exact", Path: "/api/data"}}},
		{"root with regex competitors", config.MatchConfig{Path: "/"},
			[2]config.MatchConfig{{Type: "regex", Path: "^/api"}, {Type: "regex", Path: "^/api/data"}}},
		{"regex declaration order", config.MatchConfig{Type: "regex", Path: "^/api"},
			[2]config.MatchConfig{{Type: "regex", Path: "^/api/data"}, {Type: "regex", Path: "/data$"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
				Servers: []config.ServerConfig{{
					Listen: ":8080",
					Locations: []config.LocationConfig{
						{Match: tt.competitors[0], Return: http.StatusOK},
						{Match: tt.competitors[1], Return: http.StatusNoContent},
						{Match: tt.protected, AdmissionPolicy: "edge", Return: http.StatusOK},
					},
				}},
			}
			runtime := newAdmissionRuntime()
			publish := func() *admissionBinding {
				t.Helper()
				candidate, err := runtime.prepare(cfg, nil)
				if err != nil {
					t.Fatal(err)
				}
				candidate.Commit()
				return candidate.BindingForRoute("edge", 0, 2)
			}
			old := publish()
			locations := cfg.Servers[0].Locations
			locations[0].Return = http.StatusAccepted
			if next := publish(); old.scope != next.scope || !old.scope.Load() {
				t.Fatal("editing a competing route's action changed the fence")
			}
			locations[0], locations[1] = locations[1], locations[0]
			if next := publish(); old.scope == next.scope || old.scope.Load() {
				t.Fatal("reordering competing matchers did not retire the fence")
			}
		})
	}
}

func TestAdmissionRegexFenceSharesMatchersButNotSelectedActions(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
		Servers: []config.ServerConfig{
			{Listen: ":8080", ServerNames: []string{"example.test"}, Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "regex", Path: "^/a"}, AdmissionPolicy: "edge", Return: http.StatusOK},
				{Match: config.MatchConfig{Type: "regex", Path: "^/b"}, AdmissionPolicy: "edge", Return: http.StatusOK},
			}},
			{Listen: ":8080", ServerNames: []string{"example.test"}, Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Type: "regex", Path: "^/c"}, Return: http.StatusOK},
			}},
		},
	}
	runtime := newAdmissionRuntime()
	publish := func() (*admissionBinding, *admissionBinding) {
		t.Helper()
		candidate, err := runtime.prepare(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		candidate.Commit()
		return candidate.BindingForRoute("edge", 0, 0), candidate.BindingForRoute("edge", 0, 1)
	}
	a, b := publish()
	cfg.Servers[0].Locations[1].Return = http.StatusNoContent
	newA, newB := publish()
	if !a.scope.Load() || a.scope != newA.scope || b.scope.Load() || b.scope == newB.scope {
		t.Fatal("editing one selected regex action must fence only its own scope")
	}
	cfg.Servers[1].Locations[0].Return = http.StatusAccepted
	newA, b = publish()
	if a.scope != newA.scope || newB.scope != b.scope {
		t.Fatal("editing a competing regex action must not change either fence")
	}
	cfg.Servers[1].Locations[0].Match.Path = "^/other"
	newA, newB = publish()
	if a.scope.Load() || b.scope.Load() || a.scope == newA.scope || b.scope == newB.scope {
		t.Fatal("changing an unprotected sibling server's matcher must fence both scopes")
	}
}

func TestAdmissionRegexFenceTracksSelectedDuplicateOrder(t *testing.T) {
	match := config.MatchConfig{Type: "regex", Path: "^/same"}
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{
				{Match: match, AdmissionPolicy: "edge", Return: http.StatusOK},
				{Match: match, Return: http.StatusNoContent},
			},
		}},
	}
	runtime := newAdmissionRuntime()
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Commit()
	old := first.BindingForRoute("edge", 0, 0)
	cfg.Servers[0].Locations[0], cfg.Servers[0].Locations[1] = cfg.Servers[0].Locations[1], cfg.Servers[0].Locations[0]
	next, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	next.Commit()
	if old.scope.Load() || old.scope == next.BindingForRoute("edge", 0, 1).scope {
		t.Fatal("moving a selected matcher past an identical competitor did not retire its fence")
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
	got := runtime.capacitySnapshot()["edge"].Classes["public"]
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

func TestAdmissionSharedPolicyScopesPreserveBudgetAndRollback(t *testing.T) {
	policy := admissionTestPolicy(2)
	public := policy.Classes["public"]
	public.Attempts = config.QuotaLimitConfig{Rate: 1, Burst: 1}
	policy.Classes["public"] = public
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": policy},
		Servers: []config.ServerConfig{
			{Listen: "localhost:8080", ServerNames: []string{"default.example"}},
			{Listen: "localhost:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge", Match: config.MatchConfig{Path: "/"}}}},
			{Listen: "localhost:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge", Match: config.MatchConfig{Path: "/"}}}},
		},
	}
	runtime := newAdmissionRuntime()
	prepare := func() *admissionCandidate {
		t.Helper()
		candidate, err := runtime.prepare(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(candidate.Abort)
		return candidate
	}
	first := prepare()
	first.Commit()
	oldA, oldB := first.BindingForServer("edge", 1), first.BindingForServer("edge", 2)
	cfg.Servers[2].Locations[0].Match.Path = "/changed"
	next := prepare()
	next.Commit()
	newA, newB := next.BindingForServer("edge", 1), next.BindingForServer("edge", 2)
	if oldA.scope != newA.scope || !oldA.scope.Load() || oldB.scope == newB.scope || oldB.scope.Load() {
		t.Fatal("changed independent host did not fence only its own scope")
	}
	if _, _, result, err := oldB.admit("public", "b"); err != nil || result != admissionStale {
		t.Fatalf("changed host old binding: result=%v err=%v", result, err)
	}
	release, _, result, err := oldA.admit("public", "a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("unchanged host old binding: result=%v err=%v", result, err)
	}
	release()
	if _, _, result, err := newB.admit("public", "b"); err != nil || result != admissionRateLimited {
		t.Fatalf("other host did not share attempt budget: result=%v err=%v", result, err)
	}
	cfg.Servers[2].Locations[0].Match.Path = "/"
	rollback := prepare()
	rollback.Commit()
	if restored := rollback.BindingForServer("edge", 2); restored.scope == oldB.scope || restored.scope == newB.scope || newB.scope.Load() {
		t.Fatal("rollback revived a retired fence")
	}
	if _, _, result, err := rollback.BindingForServer("edge", 2).admit("public", "c"); err != nil || result != admissionRateLimited {
		t.Fatalf("rollback reset shared budget: result=%v err=%v", result, err)
	}
}

func TestAdmissionRoutingScopeChanges(t *testing.T) {
	for _, tt := range []struct {
		name       string
		hosts      []string
		change     func(*config.Config)
		wantFenced bool
	}{
		{"overlap route edit", []string{"*.example", "a.example"}, func(c *config.Config) {
			c.Servers[2].Locations[0].Match.Path = "/changed"
		}, false},
		{"new exact winner", []string{"*.example", "other.test"}, func(c *config.Config) {
			c.Servers[2].ServerNames = []string{"a.example"}
		}, true},
		{"tie order winner", []string{"*.example", "*.example"}, func(c *config.Config) {
			c.Servers[1], c.Servers[2] = c.Servers[2], c.Servers[1]
		}, true},
		{"default fallback coverage", []string{"default.example", "other.test"}, func(c *config.Config) {
			c.Servers[2].ServerNames = []string{"new.test"}
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
				Servers: []config.ServerConfig{
					{Listen: "localhost:8080", ServerNames: []string{"unrelated.test"}},
					{Listen: "localhost:8080", ServerNames: []string{tt.hosts[0]}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge", Match: config.MatchConfig{Path: "/"}}}},
					{Listen: "localhost:8080", ServerNames: []string{tt.hosts[1]}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge", Match: config.MatchConfig{Path: "/other"}}}},
				},
			}
			if tt.name == "default fallback coverage" {
				cfg.Servers[0], cfg.Servers[1] = cfg.Servers[1], cfg.Servers[0]
			}
			index := 1
			if tt.name == "default fallback coverage" {
				index = 0
			}
			runtime := newAdmissionRuntime()
			first, err := runtime.prepare(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			first.Commit()
			old := first.BindingForServer("edge", index)
			tt.change(cfg)
			next, err := runtime.prepare(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			next.Commit()
			if fenced := !old.scope.Load(); fenced != tt.wantFenced {
				t.Fatalf("fenced=%v, want %v", fenced, tt.wantFenced)
			}
		})
	}
}

func TestAdmissionVerifierChangeScopesListenersAndAbort(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
		Servers: []config.ServerConfig{
			{Listen: "localhost:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
			{Listen: "localhost:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
			{Listen: "localhost:8081", ServerNames: []string{"c.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
		},
	}
	runtime := newAdmissionRuntime()
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Commit()
	oldA, oldB, oldC := first.BindingForServer("edge", 0), first.BindingForServer("edge", 1), first.BindingForServer("edge", 2)
	for _, commit := range []bool{false, true} {
		next, err := runtime.prepare(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		release, err := next.pauseAndCheckClientAuth(func(addr string) bool { return addr == "localhost:8080" })
		if err != nil {
			next.Abort()
			t.Fatal(err)
		}
		if commit {
			next.Commit()
		} else {
			next.Abort()
		}
		release()
		if oldA.scope.Load() == commit || oldB.scope.Load() == commit || !oldC.scope.Load() {
			t.Fatalf("commit=%v: incorrect listener fences", commit)
		}
	}
}

func TestAdmissionSharedSlotsAndPolicyChangeFenceAllHosts(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(1)},
		Servers: []config.ServerConfig{
			{Listen: "localhost:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
			{Listen: "localhost:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
		},
	}
	runtime := newAdmissionRuntime()
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Commit()
	oldA, oldB := first.BindingForServer("edge", 0), first.BindingForServer("edge", 1)
	release, _, result, err := oldA.admit("public", "a")
	if err != nil || result != admissionAllowed {
		t.Fatalf("initial admission: result=%v err=%v", result, err)
	}
	defer release()
	if _, _, result, err := oldB.admit("public", "b"); err != nil || result != admissionOverloaded {
		t.Fatalf("active slot not shared: result=%v err=%v", result, err)
	}
	cfg.AdmissionPolicies["edge"] = admissionTestPolicy(2)
	next, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	next.Commit()
	for _, binding := range []*admissionBinding{oldA, oldB} {
		if _, _, result, err := binding.admit("public", "c"); err != nil || result != admissionStale {
			t.Fatalf("old binding after class change: result=%v err=%v", result, err)
		}
	}
}

func TestAdmissionListenerTrustConfigurationFencesSharedListener(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": admissionTestPolicy(2)},
		Servers: []config.ServerConfig{
			{Listen: "localhost:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
			{Listen: "localhost:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
			{Listen: "localhost:8081", ServerNames: []string{"c.example"}, Locations: []config.LocationConfig{{AdmissionPolicy: "edge"}}},
		},
	}
	runtime := newAdmissionRuntime()
	first, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Commit()
	oldA, oldB, oldC := first.BindingForServer("edge", 0), first.BindingForServer("edge", 1), first.BindingForServer("edge", 2)
	cfg.Servers[1].TLS = &config.TLSConfig{Enabled: true, ClientAuth: &config.ClientAuthConfig{Mode: "request", CAFile: "new-ca.pem"}}
	next, err := runtime.prepare(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	next.Commit()
	if oldA.scope.Load() || oldB.scope.Load() || !oldC.scope.Load() {
		t.Fatal("listener trust change did not fence exactly the affected listener")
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
