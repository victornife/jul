// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"net/http"
	"net/http/httptest"
	"strconv"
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
	if verificationRuleBinding(versions, fw.Info().PolicyDigest, false, denial, types.PhaseRequestHeaders, matches) == "" {
		t.Fatal("the native rule did not establish a fixture identity")
	}
	duplicate := append(append([]types.MatchedRule(nil), matches...), matches...)
	if verificationRuleBinding(versions, fw.Info().PolicyDigest, false, denial, types.PhaseRequestHeaders, duplicate) != "" {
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
		{name: "local rule cannot impersonate embedded CRS", mode: "block", rules: `
SecRule REQUEST_HEADERS:X-Fixture "@streq test-marker" "id:100104,phase:1,pass,setvar:tx.blocking_inbound_anomaly_score=5"
SecRule TX:blocking_inbound_anomaly_score "@ge 5" "id:949110,phase:2,deny,status:403"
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

func TestWAFVerificationEmbeddedCRSAnomalyDecision(t *testing.T) {
	versions := versionid.Process()
	cfg := config.WAFConfig{Enabled: true, Mode: "block", CRSEnabled: true, InlineRules: `
			SecRule REQUEST_HEADERS:X-Fixture "@streq apricot" "id:100101,phase:1,pass,log,setvar:'tx.inbound_anomaly_score_pl1=+5'"
			SecRule REQUEST_HEADERS:X-Fixture "@streq nectarine" "id:100102,phase:1,pass,log,setvar:'tx.inbound_anomaly_score_pl1=+5'"
			SecRule REQUEST_HEADERS:X-Orchard|REQUEST_HEADERS:X-Basket "@beginsWith fruit-" "id:100103,phase:1,pass,log,setvar:'tx.inbound_anomaly_score_pl1=+5'"
			SecRule REQUEST_HEADERS "@beginsWith flower-" "id:100104,phase:1,pass,log,setvar:'tx.inbound_anomaly_score_pl1=+5'"
			`}
	applyTestDefaults(&cfg)
	fw, err := New(t.Context(), cfg, Options{Versions: versions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	evaluate := func(field, marker string) VerificationExchange {
		t.Helper()
		var proof VerificationExchange
		outcome, status, reached, matched := runFixture(fw, WAFFixtureCase{
			Method: "GET", Host: "fixture.example.test", Path: "/fruit", Headers: map[string]string{field: marker},
		}, &proof)
		if outcome != OutcomeInterruptedRequest || status != 403 || reached || proof.RuleBinding == "" {
			t.Fatalf("fixture was not bound to a real CRS interruption: status=%d reached=%t rules=%v proof=%+v", status, reached, matched, proof)
		}
		return proof
	}
	apricot, repeated, nectarine := evaluate("X-Fixture", "apricot"), evaluate("X-Fixture", "apricot"), evaluate("X-Fixture", "nectarine")
	if apricot.RuleBinding != repeated.RuleBinding || apricot.RuleBinding == nectarine.RuleBinding {
		t.Fatal("same CRS finalizer and score must not conflate different matched scoring rules")
	}
	orchard := evaluate("X-Orchard", "fruit-apricot")
	anotherFruit := evaluate("X-Orchard", "fruit-nectarine")
	basket := evaluate("X-Basket", "fruit-apricot")
	if orchard.RuleBinding != anotherFruit.RuleBinding || orchard.RuleBinding == basket.RuleBinding {
		t.Fatal("same rule and score must bind the matched field, not its value")
	}
	bindFields := func(first, second string) string {
		t.Helper()
		tx := fw.newTransaction()
		defer func() { _ = tx.Close() }()
		tx.ProcessURI("/flowers", http.MethodGet, "HTTP/1.1")
		tx.AddRequestHeader("Host", "fixture.example.test")
		tx.AddRequestHeader(first, "flower-lily")
		tx.AddRequestHeader(second, "flower-lily")
		denial := tx.ProcessRequestHeaders()
		phase := types.PhaseRequestHeaders
		if denial == nil {
			denial, err = tx.ProcessRequestBody()
			if err != nil {
				t.Fatal(err)
			}
			phase = types.PhaseRequestBody
		}
		if denial == nil {
			t.Fatal("missing native CRS denial")
		}
		matches := tx.MatchedRules()
		for _, rule := range matches {
			if rule.Rule().ID() == 100104 {
				if len(rule.MatchedDatas()) != 2 || !strings.EqualFold(rule.MatchedDatas()[0].Key(), first) {
					t.Fatalf("fixture did not record both matching fields in input order: %v", rule.MatchedDatas())
				}
				return verificationRuleBinding(versions, fw.Info().PolicyDigest, true, denial, phase, matches)
			}
		}
		t.Fatal("missing native fixture scoring rule")
		return ""
	}
	forward, reverse := bindFields("X-Flower-A", "X-Flower-B"), bindFields("X-Flower-B", "X-Flower-A")
	if forward == "" || forward != reverse {
		t.Fatal("same matched fields must bind independent of header insertion order")
	}
}

func TestWAFVerificationHeaderDenialDoesNotReadBody(t *testing.T) {
	const payload = `{"fruit":"apple"}`
	cfg := config.WAFConfig{Enabled: true, Mode: "block",
		InlineRules: `SecRule REQUEST_HEADERS:X-Fixture "@streq test-marker" "id:100101,phase:1,deny,status:403"`}
	applyTestDefaults(&cfg)
	var store VerificationStore
	fw, err := New(t.Context(), cfg, Options{Versions: versionid.Process(), Verification: &store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	mw := fw.RouteMiddleware(RouteAttribution{RouteID: "body"}, func() uint64 { return 1 })(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("header-denied request reached the origin")
	}))
	body := strings.NewReader(payload)
	req := httptest.NewRequest(http.MethodPost, "http://fixture.example.test/fruit", body)
	req.Header.Set("X-Fixture", "test-marker")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderWAFObservation, "1")
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	got, state := store.Lookup(rec.Header().Get(HeaderWAFObservation), time.Now())
	if rec.Code != http.StatusForbidden || body.Len() != len(payload) || state != "observed" ||
		got.RuleBinding == "" || got.ControlBinding == "" || got.ControlBinding != got.RequestHeadBinding {
		t.Fatalf("status=%d unread=%d state=%s proof=%+v", rec.Code, body.Len(), state, got)
	}
}

func TestWAFVerificationBodyControlRequiresCompleteInspectedBytes(t *testing.T) {
	const first, second = "fruit=apricot", "fruit=applesx"
	cfg := config.WAFConfig{Enabled: true, Mode: "block", RequestBodyLimit: 32, InlineRules: `
			SecRequestBodyLimitAction ProcessPartial
			SecRule ARGS_POST:fruit "@streq apricot" "id:100101,phase:2,deny,status:403"
			`}
	applyTestDefaults(&cfg)
	var store VerificationStore
	fw, err := New(t.Context(), cfg, Options{Versions: versionid.Process(), Verification: &store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	mw := fw.RouteMiddleware(RouteAttribution{RouteID: "body"}, func() uint64 { return 1 })(newOKHandler())
	fixture := WAFFixtureCase{
		Method: "POST", Host: "fixture.example.test", Path: "/fruit", Body: first,
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	}
	var review VerificationExchange
	runFixture(fw, fixture, &review)
	if review.ControlBinding == "" || review.RuleBinding == "" {
		t.Fatalf("fixture did not prove the body match: %+v", review)
	}
	t.Run("wire request", func(t *testing.T) {
		server := httptest.NewServer(mw)
		defer server.Close()
		client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
		defer client.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), fixture.Method, server.URL+fixture.Path, strings.NewReader(fixture.Body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fixture.Host
		req.Header.Set("User-Agent", "")
		req.Header.Set("Content-Type", fixture.Headers["Content-Type"])
		req.Header.Set(HeaderWAFObservation, "1")
		rsp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		rsp.Body.Close()
		got, state := store.Lookup(rsp.Header.Get(HeaderWAFObservation), time.Now())
		if rsp.StatusCode != 403 || state != "observed" || got.ControlBinding != review.ControlBinding {
			t.Fatalf("wire status=%d state=%s proof=%+v", rsp.StatusCode, state, got)
		}
	})
	for _, tc := range []struct {
		name, body string
		length     int
		chunked    bool
		bound      bool
		status     int
	}{
		{name: "exact", body: first, length: len(first), bound: true, status: 403},
		{name: "different bytes", body: second, length: len(first), bound: true, status: 200},
		{name: "chunked", body: first, length: -1, chunked: true, status: 403},
		{name: "incomplete", body: first, length: len(first) + 1, status: 403},
		{name: "partial", body: first + strings.Repeat("a", 32), length: len(first) + 32, status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(fixture.Method, "http://"+fixture.Host+fixture.Path, strings.NewReader(tc.body))
			req.ContentLength = int64(tc.length)
			req.Header.Set("Content-Type", fixture.Headers["Content-Type"])
			if tc.chunked {
				req.TransferEncoding = []string{"chunked"}
			} else {
				req.Header.Set("Content-Length", strconv.Itoa(tc.length))
			}
			req.Header.Set(HeaderWAFObservation, "1")
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			got, state := store.Lookup(rec.Header().Get(HeaderWAFObservation), time.Now())
			if state != "observed" || got.Status != tc.status || (got.ControlBinding != "") != tc.bound ||
				(got.ControlBinding == review.ControlBinding) != (tc.name == "exact") {
				t.Fatalf("state=%s proof=%+v", state, got)
			}
		})
	}
}
