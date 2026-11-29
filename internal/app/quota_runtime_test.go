// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/auth"
	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/quota"
)

func quotaRuntimeConfig(mode string) *config.Config {
	return &config.Config{
		QuotaPolicies: map[string]config.QuotaPolicyConfig{
			"app": {
				Mode:       mode,
				Rate:       3,
				Burst:      3,
				MaxCallers: 4,
				Classes: map[string]config.QuotaClassConfig{
					"public": {
						Shared:    config.QuotaLimitConfig{Rate: 1, Burst: 1},
						PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
					},
					"trusted": {
						Shared:    config.QuotaLimitConfig{Rate: 1, Burst: 1},
						PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
						Principals: []config.QuotaPrincipalMatch{
							{Method: "basic", Domain: "staff", Subject: "alice"},
							{Method: "forward", Domain: "services", Subject: "exporter"},
						},
					},
					"network": {
						Shared:    config.QuotaLimitConfig{Rate: 1, Burst: 1},
						PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
					},
				},
				Pools: map[string]config.QuotaPoolConfig{
					"trusted": {Class: "network", CIDRs: []string{"10.0.0.0/8", "192.168.0.0/16"}},
				},
			},
		},
	}
}

func prepareQuotaCandidate(t *testing.T, runtime *quotaRuntime, cfg *config.Config) *quotaCandidate {
	t.Helper()
	candidate, err := runtime.prepare(cfg, &Generation{basicByLoc: make(map[[2]int][]byte)})
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

func quotaRequest(binding *quotaBinding) (int, bool) {
	var dispatched atomic.Int32
	handler := quotaMiddleware(binding, "", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		dispatched.Add(1)
	}))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.1:1234"
	handler.ServeHTTP(recorder, request)
	return recorder.Code, dispatched.Load() == 1
}

func TestQuotaRuntimePreservesStateAcrossEquivalentReload(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	first := prepareQuotaCandidate(t, runtime, cfg)
	firstBinding := first.Binding("app")
	first.Commit()

	if code, dispatched := quotaRequest(firstBinding); code != http.StatusOK || !dispatched {
		t.Fatalf("first request: status=%d dispatched=%v", code, dispatched)
	}

	second := prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("enforce"))
	secondBinding := second.Binding("app")
	second.Commit()
	if code, dispatched := quotaRequest(secondBinding); code != http.StatusTooManyRequests || dispatched {
		t.Fatalf("request after equivalent reload: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaPublicationDoesNotPauseUnchangedPolicy(t *testing.T) {
	for _, change := range []string{"budget", "authorization", "removal"} {
		t.Run(change, func(t *testing.T) {
			runtime := newQuotaRuntime()
			cfg := quotaRuntimeConfig("enforce")
			cfg.QuotaPolicies["unrelated"] = quotaRuntimeConfig("enforce").QuotaPolicies["app"]
			initial := prepareQuotaCandidate(t, runtime, cfg)
			initial.Commit()
			unrelated := initial.Binding("unrelated").state

			next := quotaRuntimeConfig("enforce")
			next.QuotaPolicies["unrelated"] = cfg.QuotaPolicies["unrelated"]
			policy := next.QuotaPolicies["app"]
			switch change {
			case "budget":
				policy.Rate++
			case "authorization":
				policy.Mode = "observe"
			case "removal":
				delete(next.QuotaPolicies, "app")
			}
			if change != "removal" {
				next.QuotaPolicies["app"] = policy
			}
			candidate := prepareQuotaCandidate(t, runtime, next)
			resumeEnforce := sync.OnceFunc(unrelated.enforce.PauseAdmissions())
			resumeObserve := sync.OnceFunc(unrelated.observe.PauseAdmissions())
			defer resumeEnforce()
			defer resumeObserve()
			done := make(chan error, 1)
			go func() {
				release, err := candidate.pauseAndCheck()
				if err == nil {
					candidate.Commit()
					release()
				} else {
					candidate.Abort()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("publication failed: %v", err)
				}
			case <-time.After(time.Second):
				resumeEnforce()
				resumeObserve()
				<-done
				t.Fatal("publication waited on the unchanged policy admission gates")
			}
			if candidate.Binding("unrelated").state.enforce != unrelated.enforce {
				t.Fatal("publication replaced unchanged policy accounting")
			}
		})
	}
}

func TestQuotaVerifierChangePausesOnlyAffectedListener(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	cfg.QuotaPolicies["other"] = cfg.QuotaPolicies["app"]
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", Locations: []config.LocationConfig{{QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8081", Locations: []config.LocationConfig{{QuotaPolicy: "other"}}},
	}
	initial := prepareQuotaCandidate(t, runtime, cfg)
	initial.Commit()
	unrelated := initial.Binding("other")
	resume := sync.OnceFunc(unrelated.state.enforce.PauseAdmissions())
	defer resume()
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	done := make(chan error, 1)
	go func() {
		release, err := candidate.pauseAndCheckClientAuth(func(addr string) bool { return addr == "127.0.0.1:8080" })
		if err == nil {
			candidate.Commit()
			release()
		} else {
			candidate.Abort()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		resume()
		<-done
		t.Fatal("verifier rotation waited on an unrelated listener")
	}
	if code, dispatched := quotaRequest(initial.Binding("app")); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("old affected binding: status=%d dispatched=%v", code, dispatched)
	}
	if candidate.Binding("other").version.Load() != unrelated.version.Load() {
		t.Fatal("verifier rotation fenced the unrelated listener")
	}
}

func TestQuotaPublicationReclaimsFullOutgoingPolicyAtRegistryBound(t *testing.T) {
	for _, lateAdmission := range []bool{false, true} {
		t.Run(fmt.Sprintf("late-admission=%v", lateAdmission), func(t *testing.T) {
			runtime := newQuotaRuntime()
			retiredConfig := quotaRuntimeConfig("enforce")
			retiredPolicy := retiredConfig.QuotaPolicies["app"]
			retiredPolicy.Burst = 22
			public := retiredPolicy.Classes["public"]
			public.Shared.Burst = 20
			public.PerCaller.Burst = 20
			retiredPolicy.Classes["public"] = public
			retiredConfig.QuotaPolicies = map[string]config.QuotaPolicyConfig{"retired": retiredPolicy}
			retired := prepareQuotaCandidate(t, runtime, retiredConfig)
			retired.Commit()
			for i := 0; i < 20; i++ {
				if code, _ := quotaRequest(retired.Binding("retired")); code != http.StatusOK {
					t.Fatalf("deplete retired request %d: %d", i, code)
				}
			}
			prepareQuotaCandidate(t, runtime, &config.Config{}).Commit()
			retiredState := runtime.policies["retired"]
			activeConfig := func(outgoing string) *config.Config {
				cfg := quotaRuntimeConfig("enforce")
				policy := cfg.QuotaPolicies["app"]
				cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{outgoing: policy}
				for i := 0; i < 7; i++ {
					cfg.QuotaPolicies[fmt.Sprintf("retained-%d", i)] = policy
				}
				return cfg
			}
			initial := prepareQuotaCandidate(t, runtime, activeConfig("outgoing"))
			initial.Commit()
			oldBinding := initial.Binding("outgoing")
			oldVersion := oldBinding.version.Load()
			candidate := prepareQuotaCandidate(t, runtime, activeConfig("replacement"))
			if len(runtime.policies) != maxQuotaPolicyStates || !runtime.policies["outgoing"].active {
				t.Fatal("preparation changed the live registry")
			}
			if lateAdmission {
				if code, _ := quotaRequest(oldBinding); code != http.StatusOK {
					t.Fatalf("late outgoing admission: %d", code)
				}
			}
			release, err := candidate.pauseAndCheck()
			if lateAdmission {
				if err == nil {
					release()
					candidate.Abort()
					t.Fatal("publication reclaimed an outgoing policy depleted after preparation")
				}
				candidate.Abort()
				if runtime.policies["outgoing"] == nil || !runtime.policies["outgoing"].active ||
					runtime.policies["replacement"] != nil || oldBinding.state.enforce.AuthorizationVersion() != oldVersion {
					t.Fatal("rejected publication changed the serving policy registry or fence")
				}
			} else {
				if err != nil {
					candidate.Abort()
					t.Fatalf("safe same-size replacement failed: %v", err)
				}
				candidate.Commit()
				release()
				if runtime.policies["outgoing"] != nil || runtime.policies["replacement"] == nil {
					t.Fatal("publication did not reclaim the outgoing policy for its replacement")
				}
				if code, dispatched := quotaRequest(oldBinding); code != http.StatusServiceUnavailable || dispatched {
					t.Fatalf("reclaimed policy old binding: status=%d dispatched=%v", code, dispatched)
				}
			}
			if runtime.policies["retired"] != retiredState || len(runtime.policies) != maxQuotaPolicyStates {
				t.Fatal("publication changed unrelated depleted retired state")
			}
			if full, _ := retiredState.enforce.RefillStatus(); full {
				t.Fatal("unrelated retired policy was not depleted during the regression")
			}
		})
	}
}

func TestQuotaPublicationRechecksRetiredPolicyAfterPrepare(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	policy := cfg.QuotaPolicies["app"]
	policy.Rate = 5
	policy.Burst = 1
	policy.Classes = map[string]config.QuotaClassConfig{
		"public": {Shared: config.QuotaLimitConfig{Rate: 5, Burst: 1}, PerCaller: config.QuotaLimitConfig{Rate: 5, Burst: 1}},
	}
	cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{"retired": policy}
	retired := prepareQuotaCandidate(t, runtime, cfg)
	retired.Commit()
	for _, coordinator := range []*quota.Coordinator{retired.Binding("retired").state.enforce, retired.Binding("retired").state.observe} {
		if decision, err := coordinator.Admit("public", "caller"); err != nil || !decision.Allowed {
			t.Fatalf("deplete retired state: %+v, %v", decision, err)
		}
	}
	prepareQuotaCandidate(t, runtime, &config.Config{}).Commit()
	active := quotaRuntimeConfig("enforce")
	active.QuotaPolicies = make(map[string]config.QuotaPolicyConfig)
	for i := 0; i < 7; i++ {
		active.QuotaPolicies[fmt.Sprintf("retained-%d", i)] = policy
	}
	active.QuotaPolicies["outgoing"] = quotaRuntimeConfig("enforce").QuotaPolicies["app"]
	initial := prepareQuotaCandidate(t, runtime, active)
	initial.Commit()
	delete(active.QuotaPolicies, "outgoing")
	active.QuotaPolicies["replacement"] = policy
	candidate := prepareQuotaCandidate(t, runtime, active)
	defer candidate.Abort()
	if slices.Contains(candidate.reclaim, "retired") {
		t.Fatal("retired policy refilled before preparation")
	}
	if code, _ := quotaRequest(initial.Binding("outgoing")); code != http.StatusOK {
		t.Fatalf("late outgoing admission: %d", code)
	}
	time.Sleep(300 * time.Millisecond)
	release, err := candidate.pauseAndCheck()
	if err != nil {
		t.Fatalf("publication failed after retired policy refilled: %v", err)
	}
	candidate.Commit()
	release()
	if runtime.policies["retired"] != nil || runtime.policies["outgoing"] == nil || runtime.policies["replacement"] == nil {
		t.Fatal("publication reclaimed the wrong policy")
	}
	if code, dispatched := quotaRequest(initial.Binding("outgoing")); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("old outgoing binding: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaSelectionFingerprintHostCompetition(t *testing.T) {
	tests := []struct {
		name        string
		boundNames  []string
		otherNames  []string
		boundFirst  bool
		wantChanged bool
	}{
		{"independent", []string{"b.example"}, []string{"a.example"}, false, false},
		{"normalized exact", []string{"B.Example."}, []string{"b.example"}, false, true},
		{"exact outranks wildcard", []string{"b.example"}, []string{"*.example"}, false, false},
		{"wildcard loses to exact", []string{"*.example"}, []string{"b.example"}, false, true},
		{"overlapping wildcards", []string{"*.sub.example"}, []string{"*.example"}, false, true},
		{"disjoint wildcards", []string{"*.a.example"}, []string{"*.b.example"}, false, false},
		{"default bound", []string{"b.example"}, []string{"a.example"}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := quotaRuntimeConfig("enforce")
			bound := config.ServerConfig{Listen: "127.0.0.1:8080", ServerNames: tt.boundNames,
				Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}}
			other := config.ServerConfig{Listen: bound.Listen, ServerNames: tt.otherNames,
				Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}}}}
			cfg.Servers = []config.ServerConfig{other, bound}
			if tt.boundFirst {
				cfg.Servers = []config.ServerConfig{bound, other}
			}
			gen := &Generation{basicByLoc: make(map[[2]int][]byte)}
			scope := quotaServerScope(bound)
			before, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
			if err != nil {
				t.Fatal(err)
			}
			index := 0
			if tt.boundFirst {
				index = 1
			}
			cfg.Servers[index].ServerNames = []string{"unrelated.invalid"}
			after, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
			if err != nil {
				t.Fatal(err)
			}
			if changed := before != after; changed != tt.wantChanged {
				t.Fatalf("fingerprint changed = %v, want %v", changed, tt.wantChanged)
			}
		})
	}
}

func TestQuotaSelectionFingerprintTracksDefaultHostInsertion(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	bound := config.ServerConfig{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"},
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}}
	cfg.Servers = []config.ServerConfig{bound}
	gen := &Generation{basicByLoc: make(map[[2]int][]byte)}
	scope := quotaServerScope(bound)
	before, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
	if err != nil {
		t.Fatal(err)
	}
	other := config.ServerConfig{Listen: bound.Listen, ServerNames: []string{"a.example"},
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}}}}
	cfg.Servers = []config.ServerConfig{other, bound}
	after, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("inserting an independent default host did not change the authorization fingerprint")
	}
}

func TestQuotaDefaultScopeIgnoresUnrelatedHostReorder(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	bound := config.ServerConfig{Listen: "127.0.0.1:8080", ServerNames: []string{"default.example"},
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}}
	other := config.ServerConfig{Listen: bound.Listen, ServerNames: []string{"a.example"}}
	third := config.ServerConfig{Listen: bound.Listen, ServerNames: []string{"b.example"}}
	cfg.Servers = []config.ServerConfig{bound, other, third}
	gen := &Generation{basicByLoc: make(map[[2]int][]byte)}
	scope := quotaServerScope(bound)
	before, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers[1], cfg.Servers[2] = cfg.Servers[2], cfg.Servers[1]
	after, err := quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("reordering independent hosts fenced the default scope")
	}
	cfg.Servers[1].ServerNames = []string{"changed.example"}
	after, err = quotaSecurityFingerprintScoped(cfg, "app", cfg.QuotaPolicies["app"], gen, nil, &scope)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("changing the default host's fallback coverage did not change its fence")
	}
}

func TestQuotaScopeIgnoresEquivalentServerNames(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{{
		Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"},
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}},
	}}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	old := first.BindingForServer("app", 0)
	cfg.Servers[0].ServerNames = []string{"A.Example.", "a.example"}
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	if !old.scope.Load() || next.BindingForServer("app", 0).scope != old.scope {
		t.Fatal("equivalent server names fenced an unchanged route")
	}
}

func TestQuotaSharedPolicyScopesPreserveBudgetsAcrossRollback(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
	}
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	oldA, oldB := first.BindingForServer("app", 0), first.BindingForServer("app", 1)
	cfg.Servers[0].Locations[0].Match.Path = "/changed"
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	newA, newB := next.BindingForServer("app", 0), next.BindingForServer("app", 1)
	if oldA.scope == newA.scope || oldA.scope.Load() || oldB.scope != newB.scope || !oldB.scope.Load() {
		t.Fatal("publication did not isolate the changed host fence")
	}
	if code, dispatched := quotaRequest(oldA); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("changed host old binding: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(oldB); code != http.StatusOK || !dispatched {
		t.Fatalf("unchanged host old binding: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(newA); code != http.StatusTooManyRequests || dispatched {
		t.Fatalf("shared caller budget on other host: status=%d dispatched=%v", code, dispatched)
	}
	cfg.Servers[0].Locations[0].Match.Path = "/"
	rollback := prepareQuotaCandidate(t, runtime, cfg)
	rollback.Commit()
	rollbackA := rollback.BindingForServer("app", 0)
	if rollbackA.scope == oldA.scope || rollbackA.scope == newA.scope || newA.scope.Load() {
		t.Fatal("rollback did not create a fresh authorization fence")
	}
	if got := len(runtime.policies["app"].scopes); got != len(cfg.Servers) {
		t.Fatalf("scope registry retained retired entries: got %d, want %d", got, len(cfg.Servers))
	}
	if code, dispatched := quotaRequest(rollbackA); code != http.StatusTooManyRequests || dispatched {
		t.Fatalf("rollback reset the shared budget: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaSharedPolicyTrustChangeFencesAffectedListeners(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared-listener=%v", shared), func(t *testing.T) {
			runtime := newQuotaRuntime()
			cfg := quotaRuntimeConfig("enforce")
			secondListen := "127.0.0.1:8081"
			if shared {
				secondListen = "127.0.0.1:8080"
			}
			cfg.Servers = []config.ServerConfig{
				{Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{QuotaPolicy: "app"}}},
				{Listen: secondListen, ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{QuotaPolicy: "app"}}},
			}
			first := prepareQuotaCandidate(t, runtime, cfg)
			first.Commit()
			oldA, oldB := first.BindingForServer("app", 0), first.BindingForServer("app", 1)
			candidate := prepareQuotaCandidate(t, runtime, cfg)
			release, err := candidate.pauseAndCheckClientAuth(func(addr string) bool { return addr == "127.0.0.1:8080" })
			if err != nil {
				candidate.Abort()
				t.Fatal(err)
			}
			candidate.Commit()
			release()
			if oldA.scope.Load() || candidate.BindingForServer("app", 0).scope == oldA.scope {
				t.Fatal("changed listener did not advance its scope")
			}
			if oldB.scope.Load() != !shared || (candidate.BindingForServer("app", 1).scope == oldB.scope) != !shared {
				t.Fatal("other host trust fence did not match listener sharing")
			}
		})
	}
}

func TestQuotaAbortedTrustChangePreservesLiveScope(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{{
		Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"},
		Locations: []config.LocationConfig{{QuotaPolicy: "app"}},
	}}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	old := first.BindingForServer("app", 0)
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	release, err := candidate.pauseAndCheckClientAuth(func(string) bool { return true })
	if err != nil {
		candidate.Abort()
		t.Fatal(err)
	}
	candidate.Abort()
	release()
	if !old.scope.Load() {
		t.Fatal("aborting publication invalidated the live scope")
	}
	if code, dispatched := quotaRequest(old); code != http.StatusOK || !dispatched {
		t.Fatalf("aborted trust change affected live admission: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaSharedPolicyHostsShareVerifiedCallerBudget(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Quota-User", "alice")
		w.WriteHeader(http.StatusOK)
	}))
	defer service.Close()
	authenticator, err := auth.New(context.Background(), config.AuthConfig{
		ForwardAuth: &config.ForwardAuthConfig{URL: service.URL, AuthResponseHeaders: []string{"X-Quota-User"}},
	}, auth.Options{HTTPClient: service.Client(), Principal: &auth.PrincipalOptions{Domain: "services", ForwardResponseHeader: "X-Quota-User"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := quotaRuntimeConfig("enforce")
	policy := cfg.QuotaPolicies["app"]
	policy.Burst = 3
	policy.Rate = 2
	policy.Classes = map[string]config.QuotaClassConfig{
		"public": quotaServingClass(1, 1, 1, 1),
		"service": {
			Shared: config.QuotaLimitConfig{Rate: 1, Burst: 2}, PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
			Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}},
		},
	}
	cfg.QuotaPolicies["app"] = policy
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{QuotaPolicy: "app"}}},
	}
	runtime := newQuotaRuntime()
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	candidate.Commit()
	for i, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
		handler := authenticator.Wrap(quotaMiddleware(candidate.BindingForServer("app", i), "", nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("host %d status=%d, want %d", i, rec.Code, want)
		}
	}
	if got := runtime.decisionSnapshot()["app"]["enforce:"+string(quota.ReasonCaller)]; got != 1 {
		t.Fatalf("second host did not exhaust the shared verified caller budget: %v", got)
	}
}

func TestQuotaSharedPolicyDefaultHostIgnoresOtherHostRouteEdits(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
	}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	oldA, oldB := first.BindingForServer("app", 0), first.BindingForServer("app", 1)
	cfg.Servers[1].Locations[0].Match.Path = "/changed"
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	if !oldA.scope.Load() || oldB.scope.Load() {
		t.Fatal("an unrelated route edit fenced the default host or preserved the changed host")
	}
}

func TestQuotaWildcardScopeFencesChangedHostPrecedence(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"default.example"}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"*.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}},
	}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	old := first.BindingForServer("app", 1)
	cfg.Servers[2].ServerNames = []string{"other.example"}
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	if old.scope.Load() || next.BindingForServer("app", 1).scope == old.scope {
		t.Fatal("changed wildcard-host precedence did not advance the affected scope")
	}
}

func TestQuotaScopeFencesOnlyRoutingWinnerReorders(t *testing.T) {
	tests := []struct {
		name       string
		target     []string
		competitor []string
		wantFenced bool
	}{
		{"wildcard and higher exact", []string{"*.example"}, []string{"b.example"}, false},
		{"wildcards can tie", []string{"*.example"}, []string{"*.sub.example"}, true},
		{"mixed competitor can tie", []string{"*.example"}, []string{"b.example", "*.sub.example"}, true},
		{"exact names can tie", []string{"b.example"}, []string{"b.example", "other.example"}, true},
		{"exact outranks wildcard", []string{"b.example"}, []string{"*.example"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := quotaRuntimeConfig("enforce")
			cfg.Servers = []config.ServerConfig{
				{Listen: "127.0.0.1:8080", ServerNames: []string{"default.example"}},
				{Listen: "127.0.0.1:8080", ServerNames: tt.target, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
				{Listen: "127.0.0.1:8080", ServerNames: tt.competitor},
			}
			runtime := newQuotaRuntime()
			first := prepareQuotaCandidate(t, runtime, cfg)
			first.Commit()
			old := first.BindingForServer("app", 1)
			cfg.Servers[1], cfg.Servers[2] = cfg.Servers[2], cfg.Servers[1]
			next := prepareQuotaCandidate(t, runtime, cfg)
			next.Commit()
			fenced := !old.scope.Load()
			if fenced != tt.wantFenced {
				t.Fatalf("scope fenced = %v, want %v", fenced, tt.wantFenced)
			}
		})
	}
}

func TestQuotaRedirectFenceIsScopedAndRollbackKeepsBudgets(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"a.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
	}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	oldA, oldB := first.BindingForServer("app", 0), first.BindingForServer("app", 1)

	cfg.Servers[1].RedirectHTTPS = http.StatusMovedPermanently
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	redirected := next.BindingForServer("app", 1)
	if !oldA.scope.Load() || oldB.scope.Load() {
		t.Fatal("redirect enablement fenced the wrong host scope")
	}
	if code, dispatched := quotaRequest(oldB); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("old redirected host: status=%d dispatched=%v", code, dispatched)
	}

	cfg.Servers[1].RedirectHTTPS = http.StatusPermanentRedirect
	equivalent := prepareQuotaCandidate(t, runtime, cfg)
	equivalent.Commit()
	if !redirected.scope.Load() || equivalent.BindingForServer("app", 1).scope != redirected.scope {
		t.Fatal("changing only the redirect status fenced the unchanged admission path")
	}

	cfg.Servers[1].RedirectHTTPS = 0
	rollback := prepareQuotaCandidate(t, runtime, cfg)
	rollback.Commit()
	restored := rollback.BindingForServer("app", 1)
	if redirected.scope.Load() || oldB.scope.Load() || restored.scope == oldB.scope {
		t.Fatal("redirect rollback failed to retire or renewed a stale scope")
	}
	if code, dispatched := quotaRequest(oldA); code != http.StatusOK || !dispatched {
		t.Fatalf("unchanged host: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(restored); code != http.StatusTooManyRequests || dispatched {
		t.Fatalf("restored host did not share the original budget: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaScopeFencesPreflightAndWithdrawalChanges(t *testing.T) {
	tests := []struct {
		name       string
		before     *config.CORSConfig
		after      *config.CORSConfig
		withdraw   bool
		wantFenced bool
	}{
		{"enable preflight", nil, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://client.example"}}, false, true},
		{"disable preflight", &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://client.example"}}, nil, false, true},
		{"change allowed methods", &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://client.example"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://client.example"}, AllowedMethods: []string{"DELETE"}}, false, true},
		{"change allowed origin", &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://b.example"}}, false, true},
		{"change allowed header", &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example"}, AllowedHeaders: []string{"X-A"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example"}, AllowedHeaders: []string{"X-B"}}, false, true},
		{"equivalent preflight sets", &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example", "https://b.example"}, AllowedHeaders: []string{"X-A", "X-B"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://b.example", "https://a.example"}, AllowedMethods: []string{"POST", "HEAD", "GET"}, AllowedHeaders: []string{"x-b", "x-a"}, AllowCredentials: true}, false, false},
		{"disabled preflight settings", nil, &config.CORSConfig{AllowedOrigins: []string{"https://client.example"}}, false, false},
		{"withdraw", nil, nil, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := quotaRuntimeConfig("enforce")
			cfg.Servers = []config.ServerConfig{{
				Listen: "127.0.0.1:8080", ServerNames: []string{"app.example"},
				Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app", CORS: tt.before}},
			}}
			runtime := newQuotaRuntime()
			first := prepareQuotaCandidate(t, runtime, cfg)
			first.Commit()
			old := first.BindingForServer("app", 0)
			cfg.Servers[0].Locations[0].CORS = tt.after
			cfg.Servers[0].Locations[0].Withdrawn = tt.withdraw
			aborted := prepareQuotaCandidate(t, runtime, cfg)
			release, err := aborted.pauseAndCheck()
			if err != nil {
				t.Fatal(err)
			}
			release()
			aborted.Abort()
			if !old.scope.Load() {
				t.Fatal("aborting a checked candidate fenced the serving scope")
			}
			next := prepareQuotaCandidate(t, runtime, cfg)
			next.Commit()
			if fenced := !old.scope.Load(); fenced != tt.wantFenced {
				t.Fatalf("scope fenced = %v, want %v", fenced, tt.wantFenced)
			}
			if tt.wantFenced {
				if code, dispatched := quotaRequest(old); code != http.StatusServiceUnavailable || dispatched {
					t.Fatalf("old quota binding: status=%d dispatched=%v", code, dispatched)
				}
				if full, _ := old.state.enforce.RefillStatus(); !full {
					t.Fatal("stale quota binding charged a budget")
				}
				cfg.Servers[0].Locations[0].CORS = tt.before
				cfg.Servers[0].Locations[0].Withdrawn = false
				rollback := prepareQuotaCandidate(t, runtime, cfg)
				rollback.Commit()
				if old.scope.Load() || rollback.BindingForServer("app", 0).scope == old.scope {
					t.Fatal("rollback revived a retired authorization scope")
				}
			}
		})
	}
}

func TestQuotaScopeFencesOnlyOrderSensitiveRouteReorders(t *testing.T) {
	tests := []struct {
		name              string
		target            config.MatchConfig
		competitor        config.MatchConfig
		wantFenced        bool
		bothParticipating bool
	}{
		{"disjoint exact", config.MatchConfig{Type: "exact", Path: "/a"}, config.MatchConfig{Type: "exact", Path: "/b"}, false, false},
		{"exact outranks prefix", config.MatchConfig{Type: "exact", Path: "/a"}, config.MatchConfig{Type: "prefix", Path: "/a"}, false, false},
		{"longer prefix wins", config.MatchConfig{Type: "prefix", Path: "/a/b"}, config.MatchConfig{Type: "prefix", Path: "/a"}, false, false},
		{"regex outranks root", config.MatchConfig{Type: "regex", Path: "^/a"}, config.MatchConfig{Type: "prefix", Path: "/"}, false, false},
		{"duplicate exact can tie", config.MatchConfig{Type: "exact", Path: "/a"}, config.MatchConfig{Type: "exact", Path: "/a"}, true, false},
		{"duplicate prefix can tie", config.MatchConfig{Type: "prefix", Path: "/a"}, config.MatchConfig{Type: "prefix", Path: "/a"}, true, false},
		{"regexes can overlap", config.MatchConfig{Type: "regex", Path: "^/a"}, config.MatchConfig{Type: "regex", Path: "^/a/b"}, true, false},
		{"roots can tie", config.MatchConfig{Type: "prefix", Path: "/"}, config.MatchConfig{Type: "prefix", Path: "/"}, true, false},
		{"two participating disjoint routes", config.MatchConfig{Type: "exact", Path: "/a"}, config.MatchConfig{Type: "exact", Path: "/b"}, false, true},
		{"two participating tied routes", config.MatchConfig{Type: "exact", Path: "/a"}, config.MatchConfig{Type: "exact", Path: "/a"}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := quotaRuntimeConfig("enforce")
			cfg.Servers = []config.ServerConfig{{
				Listen: "127.0.0.1:8080", ServerNames: []string{"app.example"},
				Locations: []config.LocationConfig{{Match: tt.target, QuotaPolicy: "app"}, {Match: tt.competitor}},
			}}
			if tt.bothParticipating {
				cfg.Servers[0].Locations[1].QuotaPolicy = "app"
				cfg.Servers[0].Locations[1].Auth = &config.AuthConfig{Basic: &config.BasicAuthConfig{File: "different"}}
			}
			runtime := newQuotaRuntime()
			first := prepareQuotaCandidate(t, runtime, cfg)
			first.Commit()
			old := first.BindingForServer("app", 0)
			cfg.Servers[0].Locations[0], cfg.Servers[0].Locations[1] = cfg.Servers[0].Locations[1], cfg.Servers[0].Locations[0]
			next := prepareQuotaCandidate(t, runtime, cfg)
			next.Commit()
			if fenced := !old.scope.Load(); fenced != tt.wantFenced {
				t.Fatalf("scope fenced = %v, want %v", fenced, tt.wantFenced)
			}
		})
	}
}

func TestQuotaScopeIgnoresUnrelatedRouteMatchEdits(t *testing.T) {
	tests := []struct {
		name       string
		target     config.MatchConfig
		before     config.MatchConfig
		after      config.MatchConfig
		wantFenced bool
	}{
		{"disjoint exact", config.MatchConfig{Type: "exact", Path: "/account"}, config.MatchConfig{Type: "exact", Path: "/public"}, config.MatchConfig{Type: "exact", Path: "/other"}, false},
		{"unrelated prefix", config.MatchConfig{Type: "prefix", Path: "/account"}, config.MatchConfig{Type: "prefix", Path: "/public"}, config.MatchConfig{Type: "prefix", Path: "/other"}, false},
		{"new competing exact", config.MatchConfig{Type: "prefix", Path: "/account"}, config.MatchConfig{Type: "exact", Path: "/public"}, config.MatchConfig{Type: "exact", Path: "/account"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := quotaRuntimeConfig("enforce")
			cfg.Servers = []config.ServerConfig{{
				Listen: "127.0.0.1:8080", ServerNames: []string{"app.example"},
				Locations: []config.LocationConfig{{Match: tt.target, QuotaPolicy: "app"}, {Match: tt.before}},
			}}
			runtime := newQuotaRuntime()
			first := prepareQuotaCandidate(t, runtime, cfg)
			first.Commit()
			old := first.BindingForServer("app", 0)
			cfg.Servers[0].Locations[1].Match = tt.after
			next := prepareQuotaCandidate(t, runtime, cfg)
			next.Commit()
			if fenced := !old.scope.Load(); fenced != tt.wantFenced {
				t.Fatalf("scope fenced = %v, want %v", fenced, tt.wantFenced)
			}
		})
	}
}

func TestQuotaExactScopeIgnoresLowerPriorityWildcard(t *testing.T) {
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{
		{Listen: "127.0.0.1:8080", ServerNames: []string{"default.example"}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"*.example"}},
		{Listen: "127.0.0.1:8080", ServerNames: []string{"b.example"}, Locations: []config.LocationConfig{{Match: config.MatchConfig{Path: "/"}, QuotaPolicy: "app"}}},
	}
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, cfg)
	first.Commit()
	old := first.BindingForServer("app", 2)
	cfg.Servers[1].ServerNames = []string{"*.other"}
	next := prepareQuotaCandidate(t, runtime, cfg)
	next.Commit()
	if !old.scope.Load() || next.BindingForServer("app", 2).scope != old.scope {
		t.Fatal("lower-priority wildcard fenced the unchanged exact host")
	}
}

func TestQuotaMissingRoutingScopeBindingFailsPreparation(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	cfg.Servers = []config.ServerConfig{{
		Listen: "127.0.0.1:8080", Locations: []config.LocationConfig{{QuotaPolicy: "missing"}},
	}}
	if candidate, err := runtime.prepare(cfg, &Generation{}); err == nil {
		candidate.Abort()
		t.Fatal("missing quota policy binding was accepted")
	}
	prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("enforce")).Commit()
}

func TestQuotaRuntimeEquivalentSecurityInputPreservesVersion(t *testing.T) {
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("enforce"))
	first.Commit()
	oldBinding := first.Binding("app")
	oldVersion := oldBinding.version.Load()

	equivalentCfg := quotaRuntimeConfig("enforce")
	policy := equivalentCfg.QuotaPolicies["app"]
	pool := policy.Pools["trusted"]
	pool.CIDRs = []string{"192.168.0.0/16", "10.2.3.4/8"}
	policy.Pools["trusted"] = pool
	class := policy.Classes["trusted"]
	class.Principals[0], class.Principals[1] = class.Principals[1], class.Principals[0]
	policy.Classes["trusted"] = class
	equivalentCfg.QuotaPolicies["app"] = policy

	second := prepareQuotaCandidate(t, runtime, equivalentCfg)
	newBinding := second.Binding("app")
	second.Commit()
	if got := newBinding.version.Load(); got != oldVersion {
		t.Fatalf("equivalent security policy advanced version from %d to %d", oldVersion, got)
	}
}

func TestQuotaRuntimeVersionsNamedAuthAuthorityChanges(t *testing.T) {
	for _, method := range []string{"forward", "jwt"} {
		t.Run(method, func(t *testing.T) {
			configFor := func(authority, origin string) *config.Config {
				cfg := quotaRuntimeConfig("enforce")
				proxy := config.ProxyTarget("http://origin", "127.0.0.1:0")
				cfg.Servers = proxy.Servers
				loc := &cfg.Servers[0].Locations[0]
				loc.QuotaPolicy = "app"
				loc.Auth = &config.AuthConfig{}
				if method == "forward" {
					loc.Auth.ForwardAuth = &config.ForwardAuthConfig{URL: "http://authority/verify"}
				} else {
					loc.Auth.JWT = &config.JWTAuthConfig{JWKSURL: "http://authority/keys"}
				}
				cfg.Upstreams = []config.UpstreamConfig{
					{Name: "authority", Servers: []config.UpstreamServer{{Address: authority}}},
					{Name: "origin", Servers: []config.UpstreamServer{{Address: origin}}},
				}
				return cfg
			}
			runtime := newQuotaRuntime()
			publish := func(authority, origin string) *quotaBinding {
				candidate := prepareQuotaCandidate(t, runtime, configFor(authority, origin))
				candidate.Commit()
				return candidate.Binding("app")
			}
			start := publish("127.0.0.1:8001", "127.0.0.1:9001")
			if got := publish("127.0.0.1:8001", "127.0.0.1:9002"); got.scope != start.scope || !start.scope.Load() {
				t.Fatal("unrelated upstream changed the routing-scope fence")
			}
			if got := publish("127.0.0.1:8002", "127.0.0.1:9002"); got.scope == start.scope || start.scope.Load() || !got.scope.Load() {
				t.Fatal("replacement authority did not advance the routing-scope fence")
			}
		})
	}
}

func TestQuotaRuntimeFencesOldBindingsOnSecurityChangeAndRemoval(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	first := prepareQuotaCandidate(t, runtime, cfg)
	oldBinding := first.Binding("app")
	first.Commit()

	changedCfg := quotaRuntimeConfig("enforce")
	pool := changedCfg.QuotaPolicies["app"].Pools["trusted"]
	pool.CIDRs = []string{"10.1.0.0/16"}
	changedCfg.QuotaPolicies["app"].Pools["trusted"] = pool
	changed := prepareQuotaCandidate(t, runtime, changedCfg)
	newBinding := changed.Binding("app")
	changed.Commit()

	if code, dispatched := quotaRequest(oldBinding); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("old binding after security change: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(newBinding); code != http.StatusOK || !dispatched {
		t.Fatalf("new binding after security change: status=%d dispatched=%v", code, dispatched)
	}

	removed := prepareQuotaCandidate(t, runtime, &config.Config{})
	removed.Commit()
	if code, dispatched := quotaRequest(newBinding); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("old binding after removal: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaRuntimePolicyRollbackRetainsBalanceAndFence(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	first := prepareQuotaCandidate(t, runtime, cfg)
	oldBinding := first.Binding("app")
	first.Commit()
	if code, dispatched := quotaRequest(oldBinding); code != http.StatusOK || !dispatched {
		t.Fatalf("initial request: status=%d dispatched=%v", code, dispatched)
	}
	oldVersion := oldBinding.version.Load()
	if full, _ := oldBinding.state.enforce.RefillStatus(); full {
		t.Fatal("enforcement buckets unexpectedly full after admission")
	}

	removed := prepareQuotaCandidate(t, runtime, &config.Config{})
	removed.Commit()
	retired := runtime.policies["app"]
	if retired == nil || retired.active {
		t.Fatalf("removed policy was not retained as retired state: %+v", retired)
	}
	retiredVersion := retired.enforce.AuthorizationVersion()
	if retiredVersion != oldVersion+1 {
		t.Fatalf("removal version = %d, want %d", retiredVersion, oldVersion+1)
	}
	if code, dispatched := quotaRequest(oldBinding); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("removed policy binding: status=%d dispatched=%v", code, dispatched)
	}

	restored := prepareQuotaCandidate(t, runtime, cfg)
	newBinding := restored.Binding("app")
	restored.Commit()
	if newBinding.state.enforce != oldBinding.state.enforce {
		t.Fatal("rollback replaced the retained policy coordinator")
	}
	if got := newBinding.version.Load(); got != retiredVersion {
		t.Fatalf("restored binding version = %d, want retained version %d", got, retiredVersion)
	}
	if full, _ := newBinding.state.enforce.RefillStatus(); full {
		t.Fatal("rollback restored a depleted policy with full buckets")
	}
	for name, binding := range map[string]*quotaBinding{"pre-removal": oldBinding, "restored": newBinding} {
		code, dispatched := quotaRequest(binding)
		switch name {
		case "pre-removal":
			if code != http.StatusServiceUnavailable || dispatched {
				t.Fatalf("pre-removal binding after rollback: status=%d dispatched=%v", code, dispatched)
			}
		case "restored":
			if code != http.StatusTooManyRequests || dispatched {
				t.Fatalf("restored depleted state: status=%d dispatched=%v", code, dispatched)
			}
		}
	}
}

func TestQuotaRuntimeAbortPreservesLivePolicyState(t *testing.T) {
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("enforce"))
	binding := first.Binding("app")
	first.Commit()
	if code, dispatched := quotaRequest(binding); code != http.StatusOK || !dispatched {
		t.Fatalf("initial request: status=%d dispatched=%v", code, dispatched)
	}
	version := binding.state.enforce.AuthorizationVersion()

	candidate := prepareQuotaCandidate(t, runtime, &config.Config{})
	candidate.Abort()
	if runtime.policies["app"] == nil || !runtime.policies["app"].active {
		t.Fatal("aborting removal changed the live policy registry")
	}
	if got := binding.state.enforce.AuthorizationVersion(); got != version {
		t.Fatalf("aborting removal changed authorization version from %d to %d", version, got)
	}
	if full, _ := binding.state.enforce.RefillStatus(); full {
		t.Fatal("aborting removal restored depleted quota state")
	}
}

func TestQuotaRuntimeUnavailableRejectsConfiguredPolicy(t *testing.T) {
	var runtime *quotaRuntime
	cfg := &config.Config{
		QuotaPolicies: map[string]config.QuotaPolicyConfig{"app": {}},
	}
	if _, err := runtime.prepare(cfg, &Generation{}); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("prepare without process runtime error = %v", err)
	}
}

func TestQuotaRuntimeEvictsOnlyRefilledPoliciesUnderPressure(t *testing.T) {
	runtime := newQuotaRuntime()
	policyConfig := func(name string) *config.Config {
		cfg := quotaRuntimeConfig("enforce")
		policy := cfg.QuotaPolicies["app"]
		delete(cfg.QuotaPolicies, "app")
		cfg.QuotaPolicies[name] = policy
		return cfg
	}
	var oldest *quotaBinding
	for i := 0; i < maxQuotaPolicyStates; i++ {
		name := fmt.Sprintf("policy-%d", i)
		candidate := prepareQuotaCandidate(t, runtime, policyConfig(name))
		binding := candidate.Binding(name)
		candidate.Commit()
		if code, dispatched := quotaRequest(binding); code != http.StatusOK || !dispatched {
			t.Fatalf("deplete %s: status=%d dispatched=%v", name, code, dispatched)
		}
		if i == 0 {
			oldest = binding
		}
		removed := prepareQuotaCandidate(t, runtime, &config.Config{})
		removed.Commit()
	}
	if _, err := runtime.prepare(policyConfig("blocked"), &Generation{basicByLoc: make(map[[2]int][]byte)}); err == nil || !strings.Contains(err.Error(), "retired policy") {
		t.Fatalf("depleted policy registry did not reject overflow: %v", err)
	}

	time.Sleep(1050 * time.Millisecond)
	aborted := prepareQuotaCandidate(t, runtime, policyConfig("replacement"))
	aborted.Abort()
	if got := len(runtime.policies); got != maxQuotaPolicyStates {
		t.Fatalf("aborted candidate changed retired registry size to %d", got)
	}
	restored := prepareQuotaCandidate(t, runtime, policyConfig("policy-0"))
	binding := restored.Binding("policy-0")
	if binding.state.enforce != oldest.state.enforce {
		t.Fatal("restored policy did not reuse its retained state")
	}
	restored.Commit()
	if got := len(runtime.policies); got != 1 {
		t.Fatalf("publish left %d policies; want only the restored policy", got)
	}
	if code, dispatched := quotaRequest(oldest); code != http.StatusServiceUnavailable || dispatched {
		t.Fatalf("restored policy's stale binding was revived: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(binding); code != http.StatusOK || !dispatched {
		t.Fatalf("refilled policy restoration: status=%d dispatched=%v", code, dispatched)
	}
}

func TestQuotaObserveUsesCounterfactualStateAndStillServes(t *testing.T) {
	runtime := newQuotaRuntime()
	first := prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("observe"))
	observeBinding := first.Binding("app")
	first.Commit()

	var dispatched atomic.Int32
	var observed atomic.Int32
	handler := quotaMiddleware(observeBinding, "", nil, func(_ string, mode, reason string) {
		if mode == "observe" && reason == string(quota.ReasonClass) {
			observed.Add(1)
		}
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		dispatched.Add(1)
	}))
	for i := 0; i < 2; i++ {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	}
	if dispatched.Load() != 2 || observed.Load() != 1 {
		t.Fatalf("observe mode dispatched=%d counterfactual denials=%d", dispatched.Load(), observed.Load())
	}
	if got := runtime.decisionSnapshot()["app"]["observe:class"]; got != 1 {
		t.Fatalf("per-policy observe denial count = %v, want 1", got)
	}
	if got := runtime.decisionSnapshot()["app"]["observe:admitted"]; got != 1 {
		t.Fatalf("per-policy counterfactual admission count = %v, want 1", got)
	}

	enforce := prepareQuotaCandidate(t, runtime, quotaRuntimeConfig("enforce"))
	enforceBinding := enforce.Binding("app")
	enforce.Commit()
	if code, dispatched := quotaRequest(enforceBinding); code != http.StatusOK || !dispatched {
		t.Fatalf("observe traffic changed enforcement tokens: status=%d dispatched=%v", code, dispatched)
	}
	if code, dispatched := quotaRequest(enforceBinding); code != http.StatusTooManyRequests || dispatched {
		t.Fatalf("enforcement state failed after mode transition: status=%d dispatched=%v", code, dispatched)
	}
	if got := runtime.decisionSnapshot()["app"]["enforce:admitted"]; got != 1 {
		t.Fatalf("per-policy enforced admission count = %v, want 1", got)
	}
}

func TestQuotaOperationCapacityIsHardInObserveModeAndReleasedAfterHandler(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("observe")
	policy := cfg.QuotaPolicies["app"]
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
			PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
			MaxInFlight: 2,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	binding := candidate.Binding("app")
	candidate.Commit()

	entered := make(chan struct{}, 2)
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	handler := quotaMiddleware(binding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if dispatched.Add(1) <= 2 {
			entered <- struct{}{}
			<-unblock
		}
	}))
	startRequest := func() (<-chan struct{}, *httptest.ResponseRecorder) {
		done := make(chan struct{})
		recorder := httptest.NewRecorder()
		go func() {
			defer close(done)
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
		}()
		return done, recorder
	}
	waitEntered := func() {
		t.Helper()
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("operation did not reach the handler")
		}
	}

	firstDone, _ := startRequest()
	waitEntered()
	secondDone, second := startRequest()
	waitEntered()
	if second.Code != http.StatusOK || dispatched.Load() != 2 {
		t.Fatalf("rate-limited observe-mode operation did not run: status=%d dispatches=%d", second.Code, dispatched.Load())
	}
	saturated := httptest.NewRecorder()
	handler.ServeHTTP(saturated, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if saturated.Code != http.StatusServiceUnavailable || dispatched.Load() != 2 {
		t.Fatalf("saturated observe-mode operation: status=%d dispatches=%d", saturated.Code, dispatched.Load())
	}

	close(unblock)
	for _, done := range []<-chan struct{}{firstDone, secondDone} {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("operation did not return")
		}
	}

	third := httptest.NewRecorder()
	handler.ServeHTTP(third, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if third.Code != http.StatusOK || dispatched.Load() != 3 {
		t.Fatalf("operation capacity was not released: status=%d dispatches=%d", third.Code, dispatched.Load())
	}
}

func TestQuotaObserveFullRateStoreUsesActualOperationSlots(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("observe")
	policy := cfg.QuotaPolicies["app"]
	policy.MaxCallers = 1
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
			PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
			MaxInFlight: 1,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	binding := candidate.Binding("app")
	candidate.Commit()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := func(addr string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		req.RemoteAddr = addr
		return req
	}
	ordinary := httptest.NewRecorder()
	quotaMiddleware(binding, "", nil, nil)(ok).ServeHTTP(ordinary, request("192.0.2.1:1234"))
	if ordinary.Code != http.StatusNoContent {
		t.Fatalf("ordinary request: %d", ordinary.Code)
	}
	export := quotaMiddleware(binding, "export", nil, nil)(ok)
	for i := 0; i < 2; i++ {
		recorder := httptest.NewRecorder()
		export.ServeHTTP(recorder, request("192.0.2.2:1234"))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("export %d with free slot: %d", i, recorder.Code)
		}
	}
	if got := runtime.decisionSnapshot()["app"]["observe:caller_capacity"]; got != 2 {
		t.Fatalf("counterfactual caller capacity decisions = %v, want 2", got)
	}
}

func TestQuotaOperationCapacityFailsClosedWhenCallerStoreIsFull(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("observe")
	policy := cfg.QuotaPolicies["app"]
	policy.MaxCallers = 1
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
			PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
			MaxInFlight: 1,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	binding := candidate.Binding("app")
	candidate.Commit()

	entered := make(chan struct{})
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	handler := quotaMiddleware(binding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if dispatched.Add(1) == 1 {
			close(entered)
		}
		<-unblock
	}))
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "192.0.2.1:1234"
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(unblock)
		t.Fatal("first operation did not reach the handler")
	}

	second := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.2:1234"
	handler.ServeHTTP(second, request)
	if second.Code != http.StatusServiceUnavailable || dispatched.Load() != 1 {
		t.Fatalf("caller-store saturation bypassed operation cap: status=%d dispatches=%d", second.Code, dispatched.Load())
	}
	close(unblock)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first operation did not return")
	}
}

func TestQuotaOperationCapacitySurvivesModeReload(t *testing.T) {
	runtime := newQuotaRuntime()
	withOperation := func(mode string) *config.Config {
		cfg := quotaRuntimeConfig(mode)
		policy := cfg.QuotaPolicies["app"]
		policy.Operations = map[string]config.QuotaOperationConfig{
			"export": {
				Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
				PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
				MaxInFlight: 1,
			},
		}
		cfg.QuotaPolicies["app"] = policy
		return cfg
	}
	initial := prepareQuotaCandidate(t, runtime, withOperation("enforce"))
	enforceBinding := initial.Binding("app")
	initial.Commit()

	entered := make(chan struct{})
	unblock := make(chan struct{})
	var dispatched atomic.Int32
	enforceHandler := quotaMiddleware(enforceBinding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if dispatched.Add(1) == 1 {
			close(entered)
		}
		<-unblock
	}))
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		enforceHandler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(unblock)
		t.Fatal("enforced operation did not reach the handler")
	}
	if usage := runtime.capacitySnapshot()["app"]["export"]; usage.Active != 1 || usage.Limit != 1 {
		t.Fatalf("operation capacity while active: %+v", usage)
	}

	observeCandidate := prepareQuotaCandidate(t, runtime, withOperation("observe"))
	observeBinding := observeCandidate.Binding("app")
	observeCandidate.Commit()
	observeHandler := quotaMiddleware(observeBinding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		dispatched.Add(1)
	}))
	recorder := httptest.NewRecorder()
	observeHandler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusServiceUnavailable || dispatched.Load() != 1 {
		t.Fatalf("mode reload exceeded operation capacity: status=%d dispatches=%d", recorder.Code, dispatched.Load())
	}
	close(unblock)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("enforced operation did not return")
	}
	if usage := runtime.capacitySnapshot()["app"]["export"]; usage.Active != 0 || usage.Limit != 1 {
		t.Fatalf("operation capacity after release: %+v", usage)
	}

	recorder = httptest.NewRecorder()
	observeHandler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusOK || dispatched.Load() != 2 {
		t.Fatalf("operation capacity remained occupied after reload request completed: status=%d dispatches=%d", recorder.Code, dispatched.Load())
	}
}

func TestQuotaOperationRemovalWithDifferentModeBalances(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	policy := cfg.QuotaPolicies["app"]
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 1, Burst: 1},
			PerCaller:   config.QuotaLimitConfig{Rate: 1, Burst: 1},
			MaxInFlight: 1,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	first := prepareQuotaCandidate(t, runtime, cfg)
	binding := first.Binding("app")
	first.Commit()
	handler := quotaMiddleware(binding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("initial operation returned %d", recorder.Code)
	}

	withoutOperation := quotaRuntimeConfig("enforce")
	removed := prepareQuotaCandidate(t, runtime, withoutOperation)
	removed.Commit()
	restored := prepareQuotaCandidate(t, runtime, cfg)
	restoredBinding := restored.Binding("app")
	restored.Commit()
	handler = quotaMiddleware(restoredBinding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("restoring depleted operation returned %d, want 429", recorder.Code)
	}
}

func TestQuotaOperationSlotHeldUntilCanceledHandlerReturns(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("observe")
	policy := cfg.QuotaPolicies["app"]
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
			PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
			MaxInFlight: 1,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	binding := candidate.Binding("app")
	candidate.Commit()
	started := make(chan struct{})
	canceled := make(chan struct{})
	finish := make(chan struct{})
	var finishOnce sync.Once
	defer finishOnce.Do(func() { close(finish) })
	var count atomic.Int32
	handler := quotaMiddleware(binding, "export", nil, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(started)
			<-r.Context().Done()
			close(canceled)
			<-finish
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil).WithContext(ctx))
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("operation did not start")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("handler did not receive cancellation")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusServiceUnavailable || count.Load() != 1 {
		t.Fatalf("canceled but running handler lost its slot: status=%d dispatches=%d", recorder.Code, count.Load())
	}
	finishOnce.Do(func() { close(finish) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("canceled handler did not return")
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	if recorder.Code != http.StatusOK || count.Load() != 2 {
		t.Fatalf("capacity was not released after cleanup: status=%d dispatches=%d", recorder.Code, count.Load())
	}
}

func TestQuotaEvictedLeaseReleasedAfterLiveHTTPCancellation(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("enforce")
	policy := cfg.QuotaPolicies["app"]
	policy.Rate, policy.Burst, policy.MaxCallers = 1000, 1000, 1
	policy.Classes = map[string]config.QuotaClassConfig{
		"public": {
			Shared:    config.QuotaLimitConfig{Rate: 1000, Burst: 1000},
			PerCaller: config.QuotaLimitConfig{Rate: 1000, Burst: 1},
		},
	}
	policy.Pools = nil
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:    config.QuotaLimitConfig{Rate: 1000, Burst: 1000},
			PerCaller: config.QuotaLimitConfig{Rate: 1000, Burst: 1},
		},
	}
	cfg.QuotaPolicies["app"] = policy
	initial := prepareQuotaCandidate(t, runtime, cfg)
	var current atomic.Pointer[quotaBinding]
	current.Store(initial.Binding("app"))
	initial.Commit()

	entered := make(chan string, 2)
	canceled := make(chan string, 2)
	finish := make(chan struct{})
	var finishOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address := netip.MustParseAddr(r.URL.Query().Get("caller"))
		r = r.WithContext(clientaddr.NewContext(r.Context(), clientaddr.Identity{Client: address}))
		quotaMiddleware(current.Load(), "export", nil, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/hold" {
				entered <- address.String()
				<-r.Context().Done()
				canceled <- address.String()
				if address.String() == "192.0.2.1" {
					<-finish
				}
			}
		})).ServeHTTP(w, r)
	}))
	defer server.Close()
	defer finishOnce.Do(func() { close(finish) })

	wait := func(ch <-chan string, want string) {
		t.Helper()
		select {
		case got := <-ch:
			if got != want {
				t.Fatalf("got caller %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for caller %s", want)
		}
	}
	start := func(caller string) context.CancelFunc {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/hold?caller="+caller, nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			resp, err := server.Client().Do(req)
			if err == nil {
				resp.Body.Close()
			}
		}()
		return cancel
	}
	alice, bob, charlie := "192.0.2.1", "192.0.2.2", "192.0.2.3"
	cancelAlice := start(alice)
	defer cancelAlice()
	wait(entered, alice)
	time.Sleep(20 * time.Millisecond)
	cancelBob := start(bob)
	defer cancelBob()
	wait(entered, bob)

	operation := policy.Operations["export"]
	operation.MaxInFlight, operation.MaxInFlightPerCaller = 3, 1
	policy.Operations["export"] = operation
	cfg.QuotaPolicies["app"] = policy
	next := prepareQuotaCandidate(t, runtime, cfg)
	current.Store(next.Binding("app"))
	next.Commit()
	checkStatus := func(caller string, want int) {
		t.Helper()
		resp, err := server.Client().Get(server.URL + "/probe?caller=" + caller)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("probe status = %d, want %d", resp.StatusCode, want)
		}
	}
	checkActive := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if runtime.capacitySnapshot()["app"]["export"].Active == want {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("active operations = %d, want %d", runtime.capacitySnapshot()["app"]["export"].Active, want)
	}
	checkActive(2)
	cancelBob()
	wait(canceled, bob)
	checkActive(1)
	time.Sleep(20 * time.Millisecond)
	checkStatus(bob, http.StatusServiceUnavailable)
	cancelAlice()
	wait(canceled, alice)
	checkActive(1)
	checkStatus(bob, http.StatusServiceUnavailable)
	finishOnce.Do(func() { close(finish) })
	checkActive(0)
	time.Sleep(20 * time.Millisecond)
	checkStatus(charlie, http.StatusOK)
}

func TestQuotaOperationSlotReleasedOnPanic(t *testing.T) {
	runtime := newQuotaRuntime()
	cfg := quotaRuntimeConfig("observe")
	policy := cfg.QuotaPolicies["app"]
	policy.Operations = map[string]config.QuotaOperationConfig{
		"export": {
			Shared:      config.QuotaLimitConfig{Rate: 10, Burst: 10},
			PerCaller:   config.QuotaLimitConfig{Rate: 10, Burst: 10},
			MaxInFlight: 1,
		},
	}
	cfg.QuotaPolicies["app"] = policy
	candidate := prepareQuotaCandidate(t, runtime, cfg)
	binding := candidate.Binding("app")
	candidate.Commit()
	handler := quotaMiddleware(binding, "export", nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler panic")
	}))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("handler did not panic")
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	}()
	if usage := runtime.capacitySnapshot()["app"]["export"]; usage.Active != 0 {
		t.Fatalf("operation slot leaked after panic: %+v", usage)
	}
}

func TestQuotaClassificationUsesLongestAttributedPool(t *testing.T) {
	binding := &quotaBinding{
		principals: map[quotaPrincipalKey]string{},
		pools: []quotaPool{
			{prefix: netip.MustParsePrefix("10.1.0.0/16"), class: "narrow"},
			{prefix: netip.MustParsePrefix("10.0.0.0/8"), class: "broad"},
		},
	}

	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.1:1234"
	request = request.WithContext(clientaddr.NewContext(request.Context(), clientaddr.Identity{
		Client: netip.MustParseAddr("10.1.2.3"),
		Peer:   netip.MustParseAddr("192.0.2.1"),
		Result: clientaddr.ResultAccepted,
	}))
	if class, caller := binding.classify(request); class != "narrow" || caller != "client:10.1.2.3" {
		t.Fatalf("attributed classification = %q, %q", class, caller)
	}

	request = request.WithContext(clientaddr.NewContext(request.Context(), clientaddr.Identity{
		Client: netip.MustParseAddr("10.1.2.3"),
		Peer:   netip.MustParseAddr("192.0.2.1"),
		Result: clientaddr.ResultMalformed,
	}))
	if class, caller := binding.classify(request); class != "public" || caller != "unattributed:192.0.2.1" {
		t.Fatalf("unattributed classification = %q, %q", class, caller)
	}
}

func TestQuotaClassificationDoesNotTrustCIDRWithoutAttributionContext(t *testing.T) {
	binding := &quotaBinding{
		principals: map[quotaPrincipalKey]string{},
		pools: []quotaPool{
			{prefix: netip.MustParsePrefix("192.0.2.0/24"), class: "network"},
		},
	}
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.1:1234"

	if class, caller := binding.classify(request); class != "public" || caller != "unattributed:192.0.2.1" {
		t.Fatalf("unattributed classification = %q, %q", class, caller)
	}
}

func TestQuotaClassificationFallsBackForInvalidRemoteAddresses(t *testing.T) {
	binding := &quotaBinding{principals: map[quotaPrincipalKey]string{}}
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "invalid remote address"
	if class, caller := binding.classify(request); class != "public" || caller != "unknown:invalid remote address" {
		t.Fatalf("invalid remote classification = %q, %q", class, caller)
	}

	request = request.WithContext(clientaddr.NewContext(request.Context(), clientaddr.Identity{
		Result: clientaddr.ResultMalformed,
	}))
	if class, caller := binding.classify(request); class != "public" || caller != "unattributed:invalid remote address" {
		t.Fatalf("unattributed invalid remote classification = %q, %q", class, caller)
	}
}

func TestQuotaMiddlewareAdmissionErrorFailsClosedAndLogs(t *testing.T) {
	policy := quota.Policy{
		Application: quota.Limit{Rate: 1, Burst: 1},
		Classes: map[string]quota.Class{
			"private": {
				Shared:    quota.Limit{Rate: 1, Burst: 1},
				PerCaller: quota.Limit{Rate: 1, Burst: 1},
			},
		},
	}
	coordinator, err := quota.NewCoordinator(policy, 4)
	if err != nil {
		t.Fatalf("create coordinator: %v", err)
	}
	state := &quotaPolicyState{enforce: coordinator}
	binding := &quotaBinding{state: state, mode: "enforce"}
	binding.version.Store(coordinator.AuthorizationVersion())

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var dispatched atomic.Int32
	handler := quotaMiddleware(binding, "", logger, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		dispatched.Add(1)
	}))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.1:1234"
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError || dispatched.Load() != 0 {
		t.Fatalf("admission error response = %d, dispatched=%d", recorder.Code, dispatched.Load())
	}
	if !strings.Contains(logs.String(), "quota admission failed") {
		t.Fatalf("admission error was not logged: %q", logs.String())
	}
}
