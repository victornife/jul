// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/server"
	"jul/internal/versionid"
	"jul/internal/waf"
)

func TestWAFVerificationCredentialExpiry(t *testing.T) {
	testNativeDiagnosisCredentialExpiry(t, adminapi.DiagnosisQuestionWAFVerify)
}

func TestWAFVerificationOIDCLogoutDuringDisclosure(t *testing.T) {
	testOIDCAdminFlowRBACReloadAndAudit(t, adminapi.DiagnosisQuestionWAFVerify, `{"question":"waf_verify","waf_verification":{}}`)
}

func wafVerificationRouteBinding(cfg *config.Config, routeID string, versions *versionid.Context) string {
	si, li, ok := proposalRouteIndex(cfg, routeID)
	if !ok {
		return ""
	}
	return waf.VerificationRouteBinding(versions, cfg.Servers[si], cfg.Servers[si].Locations[li])
}

func wafVerificationOrigin(cfg *config.Config, routeID string, versions *versionid.Context) wafVerificationOriginBinding {
	si, li, ok := proposalRouteIndex(cfg, routeID)
	if !ok {
		return wafVerificationOriginBinding{}
	}
	return wafVerificationOriginForLocation(cfg, &cfg.Servers[si].Locations[li], versions)
}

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
			installed.IndexRouteIDs(cfg)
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
	pooled := benign
	pooled.PoolBinding = "pinned-pool"
	for _, test := range []struct {
		name, want, origin string
		pool               string
		base               waf.VerificationExchange
		status             int
		block              bool
		edit               func(*waf.VerificationExchange)
	}{
		{name: "scoped origin", want: "confirmed", origin: "pinned-origin", base: benign, status: 200},
		{name: "selected member in exact pool", want: "confirmed", pool: "pinned-pool", base: pooled, status: 200},
		{name: "same member from different pool", want: "wrong_origin", pool: "other-pool", base: pooled, status: 200},
		{name: "unrelated responder from same pool", want: "wrong_origin", pool: "pinned-pool", base: pooled, status: 200,
			edit: func(ev *waf.VerificationExchange) { ev.ResponderBinding = "unconfigured" }},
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
			origin := wafVerificationOriginBinding{direct: test.origin, pool: test.pool, members: []string{"other-member", "pinned-origin"}}
			got := checkWAFVerificationExchange(ev, "exact", "route", "global", "listen", policy, live, now, test.status, test.block, origin, "reviewed")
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
			installed := &WAFEffectivePolicy{Generation: 3, Global: &WAFPolicySummary{
				Mode: "block", PolicyDigest: baseline, AssetState: "none", AssetSet: assetSet,
			}}
			installed.IndexRouteIDs(cfg)
			s := newTestServer(t, config.AdminConfig{}, Deps{
				Authority:         func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} },
				EffectiveVersions: versions,
				WAFCompiled:       true,
				WAFDiagnosisPolicy: func() *WAFEffectivePolicy {
					return installed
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
	if got := wafVerificationOrigin(cfg, route, versions); got.direct == "" {
		t.Fatal("could not bind the direct fixture origin")
	}
	if got := wafVerificationOrigin(cfg, "absent-route", versions); got.direct != "" || got.pool != "" {
		t.Fatal("bound an origin for a route that was not installed")
	}
	cfg.Upstreams = []config.UpstreamConfig{{Name: "fixture-backend", Servers: []config.UpstreamServer{{Address: "member1:8080"}, {Address: "member2:8080"}}}}
	got := wafVerificationOrigin(cfg, route, versions)
	if got.direct != "" || got.pool == "" || len(got.members) != 2 || got.members[0] == got.members[1] {
		t.Fatal("named upstream did not bind both distinct members to the logical pool")
	}
	cfg.Upstreams[0].Discovery = &config.DiscoveryConfig{Type: "dns"}
	if dynamic := wafVerificationOrigin(cfg, route, versions); dynamic.direct != "" || dynamic.pool != "" {
		t.Fatal("a static seed list is not an exact pin for a dynamic pool")
	}
	cfg.Upstreams = nil
	cfg.Servers[0].Locations[0].GRPC = true
	if got := wafVerificationOrigin(cfg, route, versions); got.direct != "" || got.pool != "" {
		t.Fatal("treated a gRPC route as a supported HTTP origin")
	}
}

func TestWAFVerificationJoinsNativePublicationAndLiveControls(t *testing.T) {
	const boot, promotion, rollback = "abcdef123456", "rl_abcdef123456_1", "rl_abcdef123456_2"
	const route, sibling, baseline, candidate, assetSet = "affected", "sibling", "baseline-policy", "candidate-policy", "no-assets"
	const unrelatedOverrides = 65
	at := time.Now().UTC().Add(-time.Minute)
	versions := versionid.Process()
	fixtureConfig := func(blockStatus int) *config.Config {
		cfg := newDiagnoseFixture().cfg
		cfg.Servers[0].Locations[0].RouteID = ptr(route)
		cfg.Servers[0].Locations[0].WAF = &config.WAFConfig{Enabled: true, Mode: "block", BlockStatus: blockStatus}
		cfg.Servers[0].Locations[1].RouteID = ptr(sibling)
		cfg.Servers[0].Locations[1].WAF = &config.WAFConfig{Enabled: true, Mode: "block"}
		for i := range unrelatedOverrides {
			id := "unrelated-" + strconv.Itoa(i)
			cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{
				RouteID: ptr(id), Match: config.MatchConfig{Type: "exact", Path: "/" + id},
				WAF: &config.WAFConfig{Enabled: true, Mode: "block"},
			})
		}
		return cfg
	}
	original, promoted := fixtureConfig(403), fixtureConfig(406)
	before, after := versions.Config(original), versions.Config(promoted)
	listen := original.Servers[0].Listen
	selector := wafVerificationRouteBinding(original, route, versions)
	benignID := "wob_" + strings.Repeat("a", 32)
	protectionID := "wob_" + strings.Repeat("b", 32)
	siblingID := "wob_" + strings.Repeat("c", 32)

	for _, tc := range []struct {
		name, publication, policy, assets, code  string
		assetReaderState                         string
		recovery, fileOwned, missing, pending    bool
		rejected, stale, wrongOperation          bool
		wrongPrevious, wrongAuthority, duplicate bool
		noPrior, presentAssets, noObservations   bool
		signedAssets                             bool
	}{
		{name: "missing receipt", missing: true, publication: "receipt_unavailable"},
		{name: "pending receipt", pending: true, publication: "receipt_pending"},
		{name: "native rejection", rejected: true, publication: "not_published"},
		{name: "matching fingerprint on an older receipt", stale: true, publication: "stale_receipt"},
		{name: "rollback cannot promote", wrongOperation: true, publication: "promotion_receipt_required"},
		{name: "different predecessor", wrongPrevious: true, publication: "reviewed_baseline_superseded"},
		{name: "file activation cannot substitute for receipt", wrongAuthority: true, publication: "authority_mismatch"},
		{name: "file owner cannot use a managed receipt", wrongAuthority: true, fileOwned: true, publication: "authority_mismatch"},
		{name: "file owner must supply activation", fileOwned: true, missing: true, publication: "activation_required"},
		{name: "file owner must restore from reviewed predecessor", fileOwned: true, wrongPrevious: true, publication: "stale_activation"},
		{name: "duplicate override is not installed proof", duplicate: true, publication: "confirmed", policy: "uninstalled"},
		{name: "terminal receipt alone", noObservations: true, publication: "confirmed", policy: "matched"},
		{name: "promotion and exact live controls", publication: "confirmed", policy: "matched", code: "waf.live_verified"},
		{name: "apply cannot prove rollback", recovery: true, wrongOperation: true, publication: "rollback_required"},
		{name: "rollback missing exact promotion", recovery: true, missing: true, publication: "promotion_receipt_unavailable_or_stale"},
		{name: "old candidate installation unavailable", recovery: true, noPrior: true, publication: "confirmed", policy: "matched"},
		{name: "restored with no current external asset proof", recovery: true, presentAssets: true, publication: "confirmed", policy: "matched", assets: "missing"},
		{name: "signed proof without a live reader cannot prove recovery", recovery: true, presentAssets: true, signedAssets: true,
			publication: "confirmed", policy: "matched", assets: "asset_check_unavailable"},
		{name: "signed proof followed by asset drift cannot prove recovery", recovery: true, presentAssets: true, signedAssets: true,
			assetReaderState: "asset_changed", publication: "confirmed", policy: "matched", assets: "asset_changed"},
		{name: "signed proof and current assets prove recovery", recovery: true, presentAssets: true, signedAssets: true,
			assetReaderState: "verified", publication: "confirmed", policy: "matched", assets: "verified", code: "waf.recovery_verified"},
		{name: "rollback and fresh restored controls", recovery: true, publication: "confirmed", policy: "matched", assets: "no_external_assets", code: "waf.recovery_verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode := "managed"
			if tc.fileOwned {
				mode = "file_owned"
			}
			assetState := "none"
			if tc.presentAssets {
				assetState = "present"
			}
			cfg, installedVersion, installedPolicy := promoted, after, candidate
			live := server.LiveSnapshot{Generation: 2, ActivationID: 2, PublishedAt: at.Add(20 * time.Second),
				PreviousPublication: server.ServingPublication{ActivationID: 1, EffectiveVersion: before}}
			if tc.recovery {
				cfg, installedVersion, installedPolicy = original, before, baseline
				live.Generation, live.ActivationID = 3, 3
				live.PreviousPublication = server.ServingPublication{Generation: 2, ActivationID: 2, EffectiveVersion: after, At: at.Add(10 * time.Second)}
				if !tc.noPrior {
					live.PreviousPublication.WAF = &waf.InstalledVerification{Generation: 2, Routes: map[string]waf.VerificationRoute{
						route: {Listen: listen, Scope: "override", Binding: selector,
							Policy: waf.VerificationPolicy{Mode: "block", Policy: candidate, AssetState: assetState, AssetSet: assetSet}},
					}}
				}
			}
			if tc.wrongPrevious {
				live.PreviousPublication.EffectiveVersion = "ev1:intermediate"
			}
			live.RawConfig, live.EffectiveConfig = cfg, cfg
			live.ActivatedAt, live.EffectiveVersion = live.PublishedAt, installedVersion
			review := adminapi.WAFVerificationReview{
				Context: adminapi.WAFEvaluationContext{
					Target: adminapi.DiagnosisTarget{BootID: boot, ServingVersion: before, Generation: 1},
					Scope:  route, PolicyDigest: baseline, Before: &adminapi.WAFVerificationBefore{
						Activation: 1, Authority: mode, RouteID: route, Listen: listen, RouteBinding: selector, RuleBinding: "original-rule",
						Status: 403, RawVersion: before, AssetState: assetState, AssetSet: assetSet,
					},
				},
				CandidateVersion: after, CandidateRaw: after, CandidatePolicy: candidate, CandidateAssetState: assetState, CandidateAssetSet: assetSet,
				BenignControl: "reviewed-benign", ProtectionControl: "reviewed-protection", Evaluation: "verified",
				EvaluatedAt: adminapi.Timestamp(at), ExpiresAt: adminapi.Timestamp(at.Add(adminapi.WAFReviewLifetime)),
			}
			review.Binding = review.Sign(versions)
			req := adminapi.WAFVerificationRequest{
				Review: &review, ApplyID: promotion, Recovery: tc.recovery, BenignObservation: benignID, ProtectionObservation: protectionID,
				SiblingObservation: siblingID, SiblingRouteID: sibling, ExpectedBenignStatus: 200, ExpectedSiblingStatus: 200,
			}
			if tc.signedAssets {
				req.Assets = &adminapi.WAFAssetProof{
					ReviewBinding: review.Binding, StartedAt: adminapi.Timestamp(live.PublishedAt.Add(time.Second)),
					CheckedAt: adminapi.Timestamp(live.PublishedAt.Add(2 * time.Second)),
					State:     "verified", AssetState: "present", AssetSet: assetSet,
				}
				req.Assets.Binding = req.Assets.Sign(versions)
			}
			registry := NewManagedApplyRegistry(0, 0)
			record := func(id string, operation ApplyOperation, activation uint64, version string, rejected bool) ManagedApplyRecord {
				result := &server.ReloadResult{Outcome: server.ReloadAppliedLive, Published: true, Persisted: true,
					ServingVersion: version, PublicationActivation: activation}
				if rejected {
					result.Outcome, result.Published = server.ReloadNotApplied, false
				}
				return ManagedApplyRecord{ID: id, Operation: operation, Result: ConfigApplyResult{
					ApplyID: id, OK: !rejected, Mode: "hot", Persisted: !rejected, Reload: result,
				}}
			}
			complete := func(rec ManagedApplyRecord) {
				t.Helper()
				if err := registry.Complete(rec); err != nil {
					t.Fatal(err)
				}
			}
			op := ApplyOperationConfigApply
			if tc.wrongOperation && !tc.recovery {
				op = ApplyOperationRollback
			}
			switch {
			case tc.fileOwned:
				if !tc.wrongAuthority {
					req.ApplyID = ""
					if !tc.missing {
						req.Activation = live.ActivationID
					}
				}
			case tc.recovery:
				req.ApplyID, req.PromotionApplyID = rollback, promotion
				if !tc.missing {
					complete(record(promotion, ApplyOperationConfigApply, 2, after, false))
				}
				op = ApplyOperationRollback
				if tc.wrongOperation {
					op = ApplyOperationConfigApply
				}
				complete(record(rollback, op, 3, before, false))
			case tc.pending:
				if err := registry.BeginPending(ManagedApplyRecord{ID: promotion, Operation: op}); err != nil {
					t.Fatal(err)
				}
			case !tc.missing:
				activation := uint64(2)
				if tc.stale {
					activation = 1
				}
				complete(record(promotion, op, activation, after, tc.rejected))
			}
			if tc.wrongAuthority && !tc.fileOwned {
				req.Activation = live.ActivationID
			}
			deps := newDiagnoseFixture().deps()
			deps.BootID = func() string { return boot }
			deps.LiveSnapshot = func() server.LiveSnapshot { return live }
			deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode} }
			deps.ManagedApplies, deps.EffectiveVersions, deps.WAFCompiled = registry, versions, true
			installed := &WAFEffectivePolicy{Generation: live.Generation}
			locations := cfg.Servers[0].Locations
			for _, loc := range locations[len(locations)-unrelatedOverrides:] {
				installed.Overrides = append(installed.Overrides, WAFRouteOverride{RouteID: *loc.RouteID, Listen: listen, Enabled: true,
					Policy: &WAFPolicySummary{Mode: "block", PolicyDigest: "unrelated"},
				})
			}
			affected := WAFRouteOverride{RouteID: route, Listen: listen, Enabled: true, Policy: &WAFPolicySummary{
				Mode: "block", PolicyDigest: installedPolicy, AssetState: assetState, AssetSet: assetSet,
			}}
			installed.Overrides = append(installed.Overrides, affected, WAFRouteOverride{RouteID: sibling, Listen: listen, Enabled: true,
				Policy: &WAFPolicySummary{Mode: "block", PolicyDigest: "sibling-policy"},
			})
			if tc.duplicate {
				installed.Overrides = append(installed.Overrides, affected)
			}
			installed.IndexRouteIDs(cfg)
			deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy { return installed }
			reads := 0
			assetReads := 0
			if tc.assetReaderState != "" || tc.assets == "missing" {
				deps.WAFVerificationAssets = func(ctx context.Context, generation uint64, scope, id string, records int) (string, int) {
					assetReads++
					if ctx.Err() != nil || generation != live.Generation || scope != "override" || id != route ||
						records != diagnose.MaxRecords-4-3*waf.MaxVerificationExchanges {
						t.Errorf("incorrect live asset scope or budget: generation=%d scope=%s route=%s records=%d ctx=%v",
							generation, scope, id, records, ctx.Err())
					}
					return tc.assetReaderState, 1
				}
			}
			if !tc.noObservations {
				deps.WAFVerification = func(id string, _ time.Time) (waf.VerificationExchange, string) {
					reads++
					ev := waf.VerificationExchange{
						ID: id, Time: live.PublishedAt.Add(time.Second), Generation: live.Generation, RouteID: route,
						Listen: listen, Scope: "override", PolicyDigest: installedPolicy, Mode: "block", Enforcement: "enforced",
						Outcome: waf.OutcomeClean, Status: 200, OriginStatus: 200, EnteredHandler: true, UpstreamResponse: true,
						ResponderBinding: wafVerificationOrigin(cfg, route, versions).direct, ControlBinding: review.BenignControl,
					}
					switch id {
					case siblingID:
						ev.RouteID, ev.PolicyDigest = sibling, "sibling-policy"
						ev.ResponderBinding = wafVerificationOrigin(cfg, sibling, versions).direct
					case protectionID:
						ev.ControlBinding = review.ProtectionControl
					}
					if id == protectionID || (id == benignID && tc.recovery) {
						ev.Outcome, ev.Decision, ev.Status = waf.OutcomeInterruptedRequest, "policy_interruption", 403
						ev.EnteredHandler, ev.UpstreamResponse, ev.OriginStatus, ev.ResponderBinding = false, false, 0, ""
						ev.RuleBinding = "original-rule"
					}
					return ev, "observed"
				}
			}
			s := newTestServer(t, config.AdminConfig{}, deps)
			raw, err := json.Marshal(adminapi.DiagnoseRequest{Question: "waf_verify", WAFVerification: &req})
			if err != nil {
				t.Fatal(err)
			}
			_, d, got := diagnoseRequest(t, s, string(raw), t.Context())
			v := d.WAFVerification
			code := tc.code
			if code == "" {
				code = "waf.verification_incomplete"
			}
			if d.Code != code || v == nil || v.Publication != tc.publication ||
				(tc.policy != "" && v.Policy != tc.policy) || (tc.assets != "" && v.Assets != tc.assets) {
				t.Fatal(got)
			}
			wantReads := 0
			if tc.code != "" || tc.presentAssets {
				wantReads = 3
			}
			if reads != wantReads || (tc.code != "" && (v.Benign != "confirmed" || v.Protection != "confirmed" || v.Sibling != "confirmed")) {
				t.Fatalf("incorrect control attribution, reads %d: %s", reads, got)
			}
			wantRecords := 2 + 3*waf.MaxVerificationExchanges + 1
			if tc.recovery {
				wantRecords++
			}
			wantAssetReads := 0
			if tc.assetReaderState != "" {
				wantAssetReads = 1
			}
			if assetReads != wantAssetReads {
				t.Fatalf("live asset reads=%d, want %d: %s", assetReads, wantAssetReads, got)
			}
			if (tc.code != "" || tc.signedAssets) && d.Provenance.RecordsRead != wantRecords+wantAssetReads {
				t.Fatalf("verification charged more than the exact routes, controls and receipts: %s", got)
			}
			if assetReads != 0 && d.Provenance.BytesRead > diagnose.MaxBytes {
				t.Fatalf("filesystem hash was charged to the observation evidence budget: %s", got)
			}
			if tc.signedAssets && (v.Benign != "confirmed" || v.Protection != "confirmed" || v.Sibling != "confirmed") {
				t.Fatalf("asset result must be independent of the traffic controls: %s", got)
			}
		})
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
	mode := "file_owned"
	deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: mode} }
	deps.EffectiveVersions = versions
	deps.WAFCompiled = true
	installed := &WAFEffectivePolicy{Generation: 2, Global: &WAFPolicySummary{Mode: "block", PolicyDigest: policy, ExternalDigest: external, AssetState: "present", AssetSet: "set"}}
	installed.IndexRouteIDs(cfg)
	deps.WAFDiagnosisPolicy = func() *WAFEffectivePolicy {
		return installed
	}
	reads := 0
	changeDuringRead := func() { live.ActivationID++ }
	deps.WAFVerification = func(id string, _ time.Time) (waf.VerificationExchange, string) {
		reads++
		changeDuringRead()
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
	run := func(server *Server) adminapi.Diagnosis {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		_, d, _ := diagnoseRequest(t, server, string(raw), t.Context())
		return d
	}
	changed := run(s)
	if changed.Code != adminapi.DiagnosisStaleGeneration || changed.WAFVerification != nil || reads != 1 {
		t.Fatalf("publication did not fence disclosure: %+v, reads %d", changed, reads)
	}
	live.ActivationID = 2
	changeDuringRead = func() { mode = "managed" }
	changed = run(s)
	if changed.Code != adminapi.DiagnosisStaleGeneration || changed.WAFVerification != nil || reads != 2 {
		t.Fatalf("authority changed during evidence disclosure: %+v, reads %d", changed, reads)
	}
	changed = run(s)
	if changed.WAFVerification == nil || changed.WAFVerification.Publication != "authority_changed" || reads != 2 {
		t.Fatalf("file-owned review offered under managed authority: %+v, reads %d", changed, reads)
	}
	mode = "file_owned"
	review.ProtectionControl = ""
	if d := run(s); d.WAFVerification == nil || d.WAFVerification.Evaluation != "invalid_review" || reads != 2 {
		t.Fatalf("tampered review accessed observations: %+v, reads %d", d, reads)
	}
	review.Binding = review.Sign(versions)
	if d := run(s); d.WAFVerification == nil || d.WAFVerification.Evaluation != "control_binding_unavailable" || reads != 2 {
		t.Fatalf("signed review with missing control accessed observations: %+v, reads %d", d, reads)
	}
	review.ExpiresAt = adminapi.Timestamp(at)
	review.EvaluatedAt = adminapi.Timestamp(at.Add(-adminapi.WAFReviewLifetime))
	review.Binding = review.Sign(versions)
	stale := run(s)
	if stale.WAFVerification == nil || stale.WAFVerification.Evaluation != "stale_review" || reads != 2 {
		t.Fatalf("stale review accessed observations: %+v, reads %d", stale, reads)
	}
	input.WAFVerification.Review = nil
	if d := run(s); d.WAFVerification == nil || d.WAFVerification.Evaluation != "unavailable" || reads != 2 {
		t.Fatalf("missing review accessed observations: %+v, reads %d", d, reads)
	}
	deps.WAFCompiled = false
	if d := run(newTestServer(t, config.AdminConfig{}, deps)); d.Code != adminapi.DiagnosisWAFUnavailable ||
		d.WAFVerification != nil || reads != 2 {
		t.Fatalf("uncompiled WAF exposed verification evidence: %+v, reads %d", d, reads)
	}
}
