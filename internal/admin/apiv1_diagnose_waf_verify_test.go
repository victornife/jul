// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
	"jul/internal/versionid"
	"jul/internal/waf"
)

func TestWAFVerificationRejectsReplayAndAmbiguousReferences(t *testing.T) {
	id := "wob_" + strings.Repeat("a", 32)
	req := adminapi.DiagnoseRequest{Question: "waf_verify", WAFVerification: &adminapi.WAFVerificationRequest{BenignObservation: id}}
	if _, msg := normalizeDiagnoseScope(req); msg != "" {
		t.Fatal(msg)
	}
	req.WAFVerification.ProtectionObservation = id
	if _, msg := normalizeDiagnoseScope(req); !strings.Contains(msg, "distinct") {
		t.Fatalf("duplicate references accepted: %q", msg)
	}
	req.WAFVerification.ProtectionObservation = ""
	req.Path = "/would-be-replay"
	if _, msg := normalizeDiagnoseScope(req); msg == "" {
		t.Fatal("accepted a request path with verification")
	}
	req.Path = ""
	req.WAFVerification.ProtectionObservation = "client-supplied"
	if _, msg := normalizeDiagnoseScope(req); !strings.Contains(msg, "Jul-issued") {
		t.Fatalf("accepted a client-supplied reference: %q", msg)
	}
	req.WAFVerification.ProtectionObservation = ""
	req.WAFVerification.ExpectedBenignStatus = 403
	if _, msg := normalizeDiagnoseScope(req); !strings.Contains(msg, "2xx or 3xx") {
		t.Fatalf("accepted an error status as healthy traffic: %q", msg)
	}
	req.WAFVerification.ExpectedBenignStatus = 0
	req.WAFVerification.ApplyID = strings.Repeat("a", 65)
	if _, msg := normalizeDiagnoseScope(req); !strings.Contains(msg, "exceeds its bound") {
		t.Fatalf("accepted an oversized receipt: %q", msg)
	}
	req.WAFVerification.ApplyID = ""
	req.WAFVerification.Assets = &adminapi.WAFAssetProof{}
	if _, msg := normalizeDiagnoseScope(req); !strings.Contains(msg, "recovery only") {
		t.Fatalf("accepted recovery evidence during promotion: %q", msg)
	}
}

func TestWAFVerificationDoesNotReadTrafficFromOtherInstalledPolicies(t *testing.T) {
	fixture := newDiagnoseFixture()
	route := "affected"
	cfg := fixture.cfg
	cfg.Servers[0].Locations[0].RouteID = &route
	versions := versionid.Process()
	identity := versions.Config(cfg)
	now := time.Now().UTC()
	published := now.Add(-time.Second)
	live := server.LiveSnapshot{
		Generation: 2, ActivationID: 2, PublishedAt: published, RawConfig: cfg, EffectiveConfig: cfg,
		PreviousPublication: server.ServingPublication{ActivationID: 1, EffectiveVersion: identity},
	}
	diagnosis := adminapi.Diagnosis{Target: adminapi.DiagnosisTarget{BootID: "boot", Generation: 2, ServingVersion: identity}}
	for _, test := range []struct {
		name, want, mode, policy string
		generation               uint64
		listen                   string
		alter                    func(*adminapi.WAFVerificationReview, *WAFEffectivePolicy)
	}{
		{name: "listener moved", want: "scope_changed", generation: 2, mode: "block", policy: "candidate", listen: ":99999"},
		{name: "detect mode", want: "mode_changed", generation: 2, mode: "detect", policy: "candidate"},
		{name: "different engine", want: "identity_changed", generation: 2, mode: "block", policy: "different"},
		{name: "no installed policy", want: "uninstalled", generation: 2},
		{name: "handler changing", want: "unavailable", generation: 1, mode: "block", policy: "candidate"},
		{name: "policy lacks deployment provenance", want: "asset_provenance_unavailable", generation: 2, mode: "block", policy: "candidate",
			alter: func(_ *adminapi.WAFVerificationReview, p *WAFEffectivePolicy) {
				p.Global.AssetState, p.Global.AssetSet = "unavailable", ""
			}},
		{name: "deployment assets resolved elsewhere", want: "asset_scope_changed", generation: 2, mode: "block", policy: "candidate",
			alter: func(_ *adminapi.WAFVerificationReview, p *WAFEffectivePolicy) { p.Global.AssetSet = "other-directory" }},
		{name: "different raw config", want: "configuration_changed", generation: 2, mode: "block", policy: "candidate",
			alter: func(r *adminapi.WAFVerificationReview, _ *WAFEffectivePolicy) {
				r.CandidateRaw = versions.Digest("raw", nil)
			}},
		{name: "scope inventory exceeds bound", want: "scope_budget_exceeded", generation: 2, mode: "block", policy: "candidate",
			alter: func(_ *adminapi.WAFVerificationReview, p *WAFEffectivePolicy) {
				p.Overrides = make([]WAFRouteOverride, maxDiagnosisWAFOverrides+1)
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			listen := cfg.Servers[0].Listen
			if test.listen != "" {
				listen = test.listen
			}
			review := adminapi.WAFVerificationReview{
				Context: adminapi.WAFEvaluationContext{Target: diagnosis.Target, Scope: "global", Before: &adminapi.WAFVerificationBefore{
					Activation: 1, Authority: "file_owned", RouteID: route, Listen: listen,
					RouteBinding: wafVerificationRouteBinding(cfg, route, versions), RuleBinding: "incident",
				}},
				CandidateVersion: identity, CandidateRaw: identity, CandidatePolicy: "candidate",
				BenignControl: "benign", ProtectionControl: "protection", CandidateAssetState: "present", CandidateAssetSet: "assets",
				Evaluation: "verified", EvaluatedAt: now.Add(-time.Minute).Format(time.RFC3339Nano),
				ExpiresAt: now.Add(adminapi.WAFReviewLifetime - time.Minute).Format(time.RFC3339Nano),
			}
			installed := &WAFEffectivePolicy{Generation: test.generation}
			if test.mode != "" {
				installed.Global = &WAFPolicySummary{Mode: test.mode, PolicyDigest: test.policy, AssetState: "present", AssetSet: "assets"}
			}
			if test.alter != nil {
				test.alter(&review, installed)
			}
			review.Binding = review.Sign(versions)
			s := newTestServer(t, config.AdminConfig{}, Deps{
				Authority:          func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} },
				EffectiveVersions:  versions,
				WAFCompiled:        true,
				WAFDiagnosisPolicy: func() *WAFEffectivePolicy { return installed },
				WAFVerification: func(string, time.Time) (waf.VerificationExchange, string) {
					t.Error("unverified policy read protected traffic")
					return waf.VerificationExchange{}, "unavailable"
				},
			})
			got := s.readWAFVerification(t.Context(), nil, live, diagnosis, adminapi.WAFVerificationRequest{
				Review: &review, Activation: 2, BenignObservation: "wob_" + strings.Repeat("a", 32),
			}, func() bool { return true }).WAFVerification
			if got == nil || got.State != "unverified" || got.Publication != "confirmed" || got.Policy != test.want || got.Benign != "not_checked" {
				t.Fatalf("unexpected postconditions: %+v", got)
			}
		})
	}
}

func TestWAFVerificationRequiresNativePreviousScopeAndAssetSet(t *testing.T) {
	const routeID, listen, selector = "affected", "127.0.0.1:8080", "original-selector"
	review := adminapi.WAFVerificationReview{
		Context: adminapi.WAFEvaluationContext{
			Before: &adminapi.WAFVerificationBefore{RouteID: routeID, Listen: listen, RouteBinding: selector},
		},
		CandidatePolicy: "policy", CandidateExternal: "bytes",
		CandidateAssetState: "present", CandidateAssetSet: "deployed-path-and-bytes",
	}
	installed := waf.VerificationPolicy{
		Mode: "block", Policy: "policy", External: "bytes", AssetState: "present", AssetSet: "deployed-path-and-bytes",
	}
	for _, tc := range []struct {
		name, scope, want string
		edit              func(*server.ServingPublication)
	}{
		{"matched override", "override", "matched", func(_ *server.ServingPublication) {}},
		{"matched global", "global", "matched", func(_ *server.ServingPublication) {}},
		{"version-only activation", "override", "unavailable", func(p *server.ServingPublication) { p.WAF = nil }},
		{"stale projection", "override", "unavailable", func(p *server.ServingPublication) { p.WAF.Generation-- }},
		{"global route removed", "global", "scope_changed", func(p *server.ServingPublication) {
			p.WAF.Routes["sibling"] = p.WAF.Routes[routeID]
			delete(p.WAF.Routes, routeID)
		}},
		{"global route moved to another listener", "global", "scope_changed", func(p *server.ServingPublication) {
			route := p.WAF.Routes[routeID]
			route.Listen = "127.0.0.1:8081"
			p.WAF.Routes[routeID] = route
		}},
		{"global route ID reassigned", "global", "scope_changed", func(p *server.ServingPublication) {
			route := p.WAF.Routes[routeID]
			route.Binding = "different-selector"
			p.WAF.Routes[routeID] = route
		}},
		{"same policy with different scope", "global", "scope_changed", func(p *server.ServingPublication) {
			route := p.WAF.Routes[routeID]
			route.Scope = "override"
			p.WAF.Routes[routeID] = route
		}},
		{"missing provenance", "override", "asset_provenance_unavailable", func(p *server.ServingPublication) {
			route := p.WAF.Routes[routeID]
			changed := installed
			changed.AssetState, changed.AssetSet = "unavailable", ""
			route.Policy = changed
			p.WAF.Routes[routeID] = route
		}},
		{"identical bytes from another target", "override", "asset_scope_changed", func(p *server.ServingPublication) {
			route := p.WAF.Routes[routeID]
			changed := installed
			changed.AssetSet = "different-path-same-bytes"
			route.Policy = changed
			p.WAF.Routes[routeID] = route
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			review.Context.Scope = routeID
			if tc.scope == "global" {
				review.Context.Scope = "global"
			}
			previous := server.ServingPublication{Generation: 2, WAF: &waf.InstalledVerification{
				Generation: 2, Routes: map[string]waf.VerificationRoute{routeID: {Listen: listen, Scope: tc.scope, Binding: selector, Policy: installed}},
			}}
			tc.edit(&previous)
			if got := wafPreviousVerificationPolicy(previous, review); got != tc.want {
				t.Fatalf("previous installed policy = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWAFVerificationRequiresFreshAssetsFromThisReview(t *testing.T) {
	now := time.Now().UTC()
	published := now.Add(-time.Minute)
	versions := versionid.Process()
	s := newTestServer(t, config.AdminConfig{}, Deps{EffectiveVersions: versions})
	for _, test := range []struct {
		name, want, reference string
		checked               time.Time
		started               time.Time
		published             time.Time
		tamper                bool
	}{
		{name: "before publication", want: "stale_proof", reference: "original", checked: published.Add(-time.Nanosecond)},
		{name: "same timestamp as publication", want: "stale_proof", reference: "original", started: published, checked: now},
		{name: "read spans publication", want: "stale_proof", reference: "original", started: published.Add(-time.Nanosecond), checked: now},
		{name: "old start with fresh completion", want: "stale_proof", reference: "original", published: now.Add(-4 * time.Minute), started: now.Add(-3 * time.Minute), checked: now},
		{name: "clock moves backward", want: "stale_proof", reference: "original", started: now, checked: now.Add(-time.Second)},
		{name: "expired", want: "stale_proof", reference: "original", checked: now.Add(-3 * time.Minute)},
		{name: "future", want: "stale_proof", reference: "original", checked: now.Add(time.Second)},
		{name: "different review", want: "invalid_proof", reference: "different", checked: now},
		{name: "tampered", want: "invalid_proof", reference: "original", checked: now, tamper: true},
		{name: "checked after restore", want: "verified", reference: "original", checked: now},
		{name: "good copy from another asset set", want: "deployment_asset_set_unverified", reference: "original", checked: now},
	} {
		t.Run(test.name, func(t *testing.T) {
			publication := published
			if !test.published.IsZero() {
				publication = test.published
			}
			started := test.started
			if started.IsZero() {
				started = test.checked
			}
			proof := adminapi.WAFAssetProof{ReviewBinding: test.reference, CheckedAt: test.checked.Format(time.RFC3339Nano), State: "verified",
				StartedAt: started.Format(time.RFC3339Nano), AssetState: "present", AssetSet: "set"}
			if test.want == "deployment_asset_set_unverified" {
				proof.AssetSet = "copy"
			}
			proof.Binding = proof.Sign(versions)
			if test.tamper {
				proof.StartedAt = now.Add(-time.Second).Format(time.RFC3339Nano)
			}
			req := adminapi.WAFVerificationRequest{Assets: &proof, Review: &adminapi.WAFVerificationReview{
				Binding: "original", Context: adminapi.WAFEvaluationContext{Before: &adminapi.WAFVerificationBefore{AssetState: "present", AssetSet: "set"}},
			}}
			if got := s.wafVerificationAssets(req, server.LiveSnapshot{PublishedAt: publication}, now); got != test.want {
				t.Fatalf("got %s; want %s", got, test.want)
			}
		})
	}
}

func TestWAFVerificationRequiresNativeOutcomeAndPin(t *testing.T) {
	now := time.Now()
	live := server.LiveSnapshot{Generation: 2, PublishedAt: now.Add(-time.Minute)}
	policy := &WAFPolicySummary{Mode: "block", PolicyDigest: "policy", ExternalDigest: "assets"}
	protected := waf.VerificationExchange{
		ID: "exact", RouteID: "route", Listen: "listen", Scope: "global", Time: now, Generation: 2,
		Mode: "block", PolicyDigest: "policy", ExternalDigest: "assets", Outcome: waf.OutcomeInterruptedRequest, Status: 403,
		Enforcement: "enforced", Decision: "policy_interruption", ControlBinding: "reviewed",
	}
	benign := protected
	benign.Decision = ""
	benign.Status, benign.OriginStatus, benign.Outcome = 200, 200, waf.OutcomeClean
	benign.UpstreamResponse, benign.EnteredHandler, benign.ResponderBinding = true, true, "pinned-origin"
	for _, test := range []struct {
		name, want, origin string
		base               waf.VerificationExchange
		status             int
		block              bool
		edit               func(*waf.VerificationExchange)
	}{
		{name: "scoped origin", want: "confirmed", origin: "pinned-origin", base: benign, status: 200},
		{name: "no unique origin", want: "origin_not_pinned", base: benign, status: 200},
		{name: "other origin", want: "wrong_origin", origin: "other", base: benign, status: 200},
		{name: "cache served", want: "upstream_response_missing", base: benign, status: 200, edit: func(ev *waf.VerificationExchange) { ev.UpstreamResponse = false }},
		{name: "client success masks origin failure", want: "unexpected_outcome", origin: "pinned-origin", base: benign, status: 200, edit: func(ev *waf.VerificationExchange) { ev.OriginStatus = 503 }},
		{name: "unexpected response", want: "unexpected_outcome", origin: "pinned-origin", base: benign, status: 204},
		{name: "evicted by time", want: "expired", base: benign, edit: func(ev *waf.VerificationExchange) { ev.Time = now.Add(-3 * time.Minute) }},
		{name: "old activated policy", want: "stale_activation", base: protected, block: true, edit: func(ev *waf.VerificationExchange) { ev.Generation-- }},
		{name: "changed assets", want: "policy_mismatch", base: protected, block: true, edit: func(ev *waf.VerificationExchange) { ev.ExternalDigest = "different" }},
		{name: "wrong harmless control", want: "reviewed_control_mismatch", base: benign, origin: "pinned-origin", status: 200, edit: func(ev *waf.VerificationExchange) { ev.ControlBinding = "other" }},
		{name: "no comparable control", want: "control_binding_unavailable", base: benign, origin: "pinned-origin", status: 200, edit: func(ev *waf.VerificationExchange) { ev.ControlBinding = "" }},
		{name: "partial response cannot be a control", want: "incomplete", base: benign, origin: "pinned-origin", status: 200, edit: func(ev *waf.VerificationExchange) { ev.PartialOrHijacked = true }},
		{name: "inspection disabled", want: "inspection_not_enforced", base: benign, edit: func(ev *waf.VerificationExchange) { ev.Enforcement = "off" }},
		{name: "parse error is not a block control", want: "parse_guard", base: protected, block: true, edit: func(ev *waf.VerificationExchange) { ev.Decision = "parse_guard" }},
		{name: "response interrupted not pre-dispatch", want: "expected_waf_interruption_missing", base: protected, block: true, edit: func(ev *waf.VerificationExchange) { ev.Outcome = waf.OutcomeInterruptedResponse }},
		{name: "native pre-dispatch interruption", want: "confirmed", base: protected, block: true, status: 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			ev := test.base
			if test.edit != nil {
				test.edit(&ev)
			}
			got := checkWAFVerificationExchange(ev, "exact", "route", "global", "listen", policy, live, now, test.status, test.block, test.origin, "reviewed")
			if got != test.want {
				t.Fatalf("got %s; want %s", got, test.want)
			}
		})
	}
}

func TestWAFVerificationRecoveryRequiresOriginalNativeRule(t *testing.T) {
	const route, baseline, candidate, assetSet = "original-route", "baseline-policy", "candidate-policy", "no-external-assets"
	cfg := newDiagnoseFixture().cfg
	cfg.Servers[0].Locations[0].RouteID = ptr(route)
	listen := cfg.Servers[0].Listen
	versions := versionid.Process()
	configuration := versions.Config(cfg)
	selector := wafVerificationRouteBinding(cfg, route, versions)
	at := time.Now().UTC().Add(-time.Minute)
	live := server.LiveSnapshot{
		Generation: 3, ActivationID: 3, PublishedAt: at.Add(20 * time.Second), RawConfig: cfg, EffectiveConfig: cfg,
		PreviousPublication: server.ServingPublication{Generation: 2, ActivationID: 2, EffectiveVersion: configuration, At: at.Add(10 * time.Second),
			WAF: &waf.InstalledVerification{Generation: 2, Routes: map[string]waf.VerificationRoute{
				route: {Listen: listen, Scope: "global", Binding: selector,
					Policy: waf.VerificationPolicy{Mode: "block", Policy: candidate, AssetState: "none", AssetSet: assetSet}},
			}},
		},
	}
	diagnosis := adminapi.Diagnosis{Target: adminapi.DiagnosisTarget{BootID: "boot", Generation: 3, ServingVersion: configuration}}
	for _, test := range []struct {
		name, original, restored, decision, wantEvaluation, wantBenign string
		reads                                                          int
	}{
		{"same native denial", "native-rule", "native-rule", "policy_interruption", "verified", "confirmed", 1},
		{"different denial at same status", "native-rule", "other-rule", "policy_interruption", "verified", "incident_rule_mismatch_or_unavailable", 1},
		{"unknown restored denial", "native-rule", "", "policy_interruption", "verified", "incident_rule_mismatch_or_unavailable", 1},
		{"no original denial proof", "", "native-rule", "policy_interruption", "incident_rule_unavailable", "not_checked", 0},
		{"guard not the original rule", "native-rule", "", "size_guard", "verified", "size_guard", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			review := adminapi.WAFVerificationReview{
				Context: adminapi.WAFEvaluationContext{Target: adminapi.DiagnosisTarget{BootID: "boot", ServingVersion: configuration},
					Scope: "global", PolicyDigest: baseline, Before: &adminapi.WAFVerificationBefore{
						Activation: 1, Authority: "file_owned", RouteID: route, Listen: listen, RouteBinding: selector, RuleBinding: test.original,
						Status: 403, RawVersion: configuration, AssetState: "none", AssetSet: assetSet,
					}},
				CandidateVersion: configuration, CandidatePolicy: candidate, CandidateAssetState: "none", CandidateAssetSet: assetSet,
				BenignControl: "reviewed-benign", ProtectionControl: "reviewed-protection", Evaluation: "verified",
				EvaluatedAt: adminapi.Timestamp(at), ExpiresAt: adminapi.Timestamp(at.Add(adminapi.WAFReviewLifetime)),
			}
			review.Binding = review.Sign(versions)
			reads := 0
			s := newTestServer(t, config.AdminConfig{}, Deps{
				Authority:         func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} },
				EffectiveVersions: versions,
				WAFCompiled:       true,
				WAFDiagnosisPolicy: func() *WAFEffectivePolicy {
					return &WAFEffectivePolicy{Generation: 3, Global: &WAFPolicySummary{
						Mode: "block", PolicyDigest: baseline, AssetState: "none", AssetSet: assetSet,
					}}
				},
				WAFVerification: func(id string, _ time.Time) (waf.VerificationExchange, string) {
					reads++
					return waf.VerificationExchange{
						ID: id, RouteID: route, Listen: listen, Scope: "global", Time: live.PublishedAt.Add(time.Second), Generation: 3,
						Mode: "block", PolicyDigest: baseline, Outcome: waf.OutcomeInterruptedRequest, Status: 403,
						Enforcement: "enforced", Decision: test.decision, ControlBinding: review.BenignControl, RuleBinding: test.restored,
					}, "observed"
				},
			})
			got := s.readWAFVerification(t.Context(), nil, live, diagnosis, adminapi.WAFVerificationRequest{
				Review: &review, Recovery: true, Activation: 3, BenignObservation: "wob_" + strings.Repeat("a", 32),
			}, func() bool { return true }).WAFVerification
			if got == nil || got.State != "unverified" || got.Evaluation != test.wantEvaluation || got.Benign != test.wantBenign || reads != test.reads {
				t.Fatalf("invalid recovered incident verdict: %+v, observation reads %d", got, reads)
			}
		})
	}
}

func TestWAFVerificationRequiresUnambiguousDirectOrigin(t *testing.T) {
	route := "affected"
	versions := versionid.Process()
	loc := config.LocationConfig{RouteID: &route, ProxyPass: "http://fixture-backend"}
	cfg := &config.Config{Servers: []config.ServerConfig{{Locations: []config.LocationConfig{loc}}}}
	if got := wafVerificationOrigin(cfg, route, versions); got == "" {
		t.Fatal("could not bind the direct fixture origin")
	}
	if got := wafVerificationOrigin(cfg, "absent-route", versions); got != "" {
		t.Fatal("bound an origin for a route that was not installed")
	}
	cfg.Upstreams = []config.UpstreamConfig{{Name: "fixture-backend"}}
	if got := wafVerificationOrigin(cfg, route, versions); got != "" {
		t.Fatal("treated a named pool as a concrete origin")
	}
	cfg.Upstreams = nil
	cfg.Servers[0].Locations[0].GRPC = true
	if got := wafVerificationOrigin(cfg, route, versions); got != "" {
		t.Fatal("treated a gRPC route as a supported HTTP origin")
	}
}

func TestWAFVerificationRejectsPublicationDuringObservation(t *testing.T) {
	fixture := newDiagnoseFixture()
	route := "affected"
	cfg := fixture.cfg
	cfg.Servers[0].Locations[0].RouteID = &route
	versions := versionid.Process()
	policy := versions.Digest("policy", []byte("after"))
	external := versions.Digest("external", nil)
	candidate := versions.Config(cfg)
	original := versions.Digest("config", []byte("before"))
	at := time.Now().Add(-time.Minute)
	publication := at.Add(20 * time.Second)
	live := server.LiveSnapshot{
		Generation: 2, ActivationID: 2, ActivatedAt: publication, PublishedAt: publication,
		RawConfig: cfg, EffectiveConfig: cfg, EffectiveVersion: candidate,
		PreviousPublication: server.ServingPublication{ActivationID: 1, EffectiveVersion: original, At: at},
	}
	review := adminapi.WAFVerificationReview{
		Context: adminapi.WAFEvaluationContext{
			Target: adminapi.DiagnosisTarget{BootID: "boot-1", ServingVersion: original},
			Scope:  "global",
			Before: &adminapi.WAFVerificationBefore{
				Activation: 1, Authority: "file_owned", RouteID: route, Listen: cfg.Servers[0].Listen,
				RouteBinding: wafVerificationRouteBinding(cfg, route, versions), RuleBinding: "incident",
			},
		},
		CandidateVersion: candidate, CandidateRaw: candidate, CandidatePolicy: policy, CandidateExternal: external,
		CandidateAssetState: "present", CandidateAssetSet: "set", BenignControl: "benign", ProtectionControl: "protection",
		Evaluation: "verified", EvaluatedAt: adminapi.Timestamp(at), ExpiresAt: adminapi.Timestamp(at.Add(adminapi.WAFReviewLifetime)),
	}
	review.Binding = review.Sign(versions)
	deps := fixture.deps()
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} }
	deps.EffectiveVersions = versions
	deps.WAFCompiled = true
	deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
		return &WAFEffectivePolicy{Generation: 2, Global: &WAFPolicySummary{Mode: "block", PolicyDigest: policy, ExternalDigest: external, AssetState: "present", AssetSet: "set"}}
	}
	reads := 0
	deps.WAFVerification = func(id string, _ time.Time) (waf.VerificationExchange, string) {
		reads++
		live.ActivationID++
		return waf.VerificationExchange{
			ID: id, Time: publication.Add(time.Second), Generation: 2, RouteID: route, Scope: "global",
			Listen: cfg.Servers[0].Listen, PolicyDigest: policy, ExternalDigest: external, Mode: "block",
			Outcome: waf.OutcomeClean, Status: 200, OriginStatus: 200, EnteredHandler: true, UpstreamResponse: true,
		}, "observed"
	}
	s := newTestServer(t, config.AdminConfig{}, deps)
	input := adminapi.DiagnoseRequest{Question: "waf_verify", WAFVerification: &adminapi.WAFVerificationRequest{
		Review: &review, Activation: 2, BenignObservation: "wob_" + strings.Repeat("a", 32), ExpectedBenignStatus: 200,
	}}
	run := func() adminapi.Diagnosis {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		_, d, _ := diagnoseRequest(t, s, string(raw), context.Background())
		return d
	}
	changed := run()
	if changed.Code != adminapi.DiagnosisStaleGeneration || changed.WAFVerification != nil || reads != 1 {
		t.Fatalf("publication did not fence disclosure: %+v, reads %d", changed, reads)
	}
	review.ExpiresAt = adminapi.Timestamp(at)
	review.EvaluatedAt = adminapi.Timestamp(at.Add(-adminapi.WAFReviewLifetime))
	review.Binding = review.Sign(versions)
	stale := run()
	if stale.WAFVerification == nil || stale.WAFVerification.Evaluation != "stale_review" || reads != 1 {
		t.Fatalf("stale review accessed observations: %+v, reads %d", stale, reads)
	}
}
