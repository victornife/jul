// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/corazawaf/coraza/v3/types"

	"jul/internal/config"
	"jul/internal/versionid"
)

func TestWAFVerificationDoesNotBindAmbiguousNativeRuleMetadata(t *testing.T) {
	versions := versionid.Process()
	cfg := config.WAFConfig{Enabled: true, Mode: "block",
		InlineRules: `SecRule REQUEST_HEADERS:X-Fixture "@streq test-marker" "id:100101,phase:1,deny,status:403"`}
	applyTestDefaults(&cfg)
	fw, err := New(t.Context(), cfg, Options{Versions: versions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	tx := fw.newTransaction()
	t.Cleanup(func() { _ = tx.Close() })
	tx.ProcessURI("/fixture", http.MethodGet, "HTTP/1.1")
	tx.AddRequestHeader("X-Fixture", "test-marker")
	denial := tx.ProcessRequestHeaders()
	if denial == nil {
		t.Fatal("missing native fixture denial")
	}
	matches := tx.MatchedRules()
	if verificationRuleBinding(versions, fw.Info().PolicyDigest, denial, types.PhaseRequestHeaders, matches) == "" {
		t.Fatal("the native rule did not establish a fixture identity")
	}
	duplicate := append(append([]types.MatchedRule(nil), matches...), matches...)
	if verificationRuleBinding(versions, fw.Info().PolicyDigest, denial, types.PhaseRequestHeaders, duplicate) != "" {
		t.Fatal("ambiguous native rule evidence established a fixture identity")
	}
}

func TestWAFVerificationNativeDecisionAndEnforcement(t *testing.T) {
	const protection = `SecRule REQUEST_HEADERS:X-Fixture "@streq test-marker" "id:100101,phase:1,deny,status:403"`
	for _, tc := range []struct {
		name, mode, rules, body, contentType, enforcement, decision string
		limit                                                       config.Size
		status                                                      int
		bound                                                       bool
	}{
		{name: "policy", mode: "block", rules: protection, enforcement: "enforced", decision: "policy_interruption", status: 403, bound: true},
		{name: "unconditional decision has no direct match", mode: "block",
			rules: `SecAction "id:100103,phase:1,deny,status:403"`, enforcement: "enforced", decision: "policy_interruption", status: 403},
		{name: "aggregate decision has no direct match", mode: "block", rules: `
SecRule REQUEST_HEADERS:X-Fixture "@streq test-marker" "id:100104,phase:1,pass,setvar:tx.fixture_score=1"
SecRule TX:fixture_score "@eq 1" "id:100105,phase:1,deny,status:403"
`, enforcement: "enforced", decision: "policy_interruption", status: 403},
		{name: "observe not enforce", mode: "detect", rules: protection, enforcement: "detect", status: 200},
		{name: "size guard", mode: "block", rules: "SecRequestBodyLimitAction Reject", limit: 16,
			body: strings.Repeat("a", 32), contentType: "text/plain", enforcement: "enforced", decision: "size_guard", status: 413},
		{name: "parse guard", mode: "block",
			rules: `SecRule REQUEST_HEADERS:Content-Type "@streq application/json" "id:100102,phase:1,pass,ctl:requestBodyProcessor=JSON"`,
			body:  `{"fixture":`, contentType: "application/json", enforcement: "enforced", decision: "parse_guard", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observations VerificationStore
			cfg := config.WAFConfig{Enabled: true, Mode: tc.mode, InlineRules: tc.rules, RequestBodyLimit: tc.limit}
			applyTestDefaults(&cfg)
			fw, err := New(t.Context(), cfg, Options{Verification: &observations, Versions: versionid.Process()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = fw.Close() })
			h := fw.RouteMiddleware(RouteAttribution{RouteID: "fixture"}, nil)(newOKHandler())
			req := httptest.NewRequest(http.MethodPost, "/fixture", strings.NewReader(tc.body))
			req.Header.Set(HeaderWAFObservation, "1")
			req.Header.Set("X-Fixture", "test-marker")
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			observed, state := observations.Lookup(rr.Header().Get(HeaderWAFObservation), time.Now())
			if rr.Code != tc.status || state != "observed" || observed.Enforcement != tc.enforcement ||
				observed.Decision != tc.decision || (observed.RuleBinding != "") != tc.bound {
				t.Fatalf("status=%d lookup=%s observed=%+v; want status=%d enforcement=%s decision=%s",
					rr.Code, state, observed, tc.status, tc.enforcement, tc.decision)
			}
		})
	}
}
