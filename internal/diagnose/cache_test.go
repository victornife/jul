// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/cache"
	"jul/internal/config"
)

func cachePolicy() *adminapi.DiagnosisCachePolicy {
	return &adminapi.DiagnosisCachePolicy{Enabled: true, Route: true, ActionCacheable: true, MethodCacheable: true, DecisionSamples: true}
}

func decision(reason, stage string, age time.Duration) CacheDecision {
	return CacheDecision{Reason: reason, Stage: stage, NextStep: "Inspect " + reason + ".", Time: activated.Add(time.Minute - age),
		Method: "GET", Listen: "127.0.0.1:18081"}
}

// madeFor stamps a decision with the request that made it.
func madeFor(id string, c CacheDecision) CacheDecision {
	c.RequestID = id
	return c
}

func cacheBase(obs Observation, ds ...CacheDecision) Input {
	in := base(api, obs)
	in.Scope.Question = adminapi.DiagnosisQuestionCache
	in.Scope.RequestID, in.Scope.IntendedTarget = "", ""
	in.Cache = CacheInput{Policy: cachePolicy(), State: CacheRead, Decisions: ds}
	return in
}

func TestCachePurgeHandoffRequiresExactCurrentRefusal(t *testing.T) {
	const listen = "127.0.0.1:18081"
	for _, test := range []struct {
		name string
		edit func(*Input, *CacheDecision, *Record)
	}{
		{name: "exact"},
		{name: "missing purge grant", edit: func(in *Input, _ *CacheDecision, _ *Record) { in.CanPreviewCachePurge = nil }},
		{name: "native refusal", edit: func(in *Input, _ *CacheDecision, _ *Record) {
			in.CanPreviewCachePurge = func(adminapi.CacheSelector) bool { return false }
		}},
		{name: "later generation", edit: func(in *Input, _ *CacheDecision, _ *Record) { in.Target.Generation++ }},
		{name: "path sample", edit: func(in *Input, _ *CacheDecision, _ *Record) { in.Scope.RequestID = "" }},
		{name: "refresh", edit: func(_ *Input, d *CacheDecision, _ *Record) { d.Refresh = true }},
		{name: "query redacted", edit: func(_ *Input, d *CacheDecision, _ *Record) { d.HasQuery = true }},
		{name: "scope changed", edit: func(_ *Input, _ *CacheDecision, rec *Record) { rec.RouteID = "other" }},
		{name: "foreign owner", edit: func(_ *Input, d *CacheDecision, _ *Record) { d.Reason = "route_ownership_mismatch" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			in := Input{
				Scope:                adminapi.DiagnosisScope{RequestID: "specific", Path: "/api"},
				Simulation:           Simulation{Scheme: "http", Selected: &adminapi.DiagnosisSelection{Listen: listen, RouteID: "api"}},
				Target:               adminapi.DiagnosisTarget{Generation: 2},
				ActivatedAt:          activated,
				CanPreviewCachePurge: func(adminapi.CacheSelector) bool { return true },
			}
			d := CacheDecision{Reason: "auth_reuse_restricted", Time: activated.Add(time.Second), Generation: 2,
				Exchange: 4, RecordedHost: listen, RecordedPath: "/api", Path: "/api"}
			rec := Record{Generation: 2, RouteID: "api", Listen: listen}
			f := adminapi.Diagnosis{Code: adminapi.DiagnosisCacheReuseRefused, Conclusion: adminapi.ConclusionLikely}
			if test.edit != nil {
				test.edit(&in, &d, &rec)
			}
			sel, ok := cachePurgeReviewSelector(in, &f, &d, &rec)
			if test.edit == nil {
				if !ok || sel.Kind != "exact_url" || sel.URL != "http://"+listen+"/api" || sel.RouteID != "api" {
					t.Fatalf("selector = %+v, eligible = %t", sel, ok)
				}
			} else if ok {
				t.Fatalf("unsafe handoff: %+v", sel)
			}
		})
	}
}

func TestCacheDiagnoseMatrix(t *testing.T) {
	notRequested := Observation{State: ObservationNotRequested}
	cases := []struct {
		name       string
		in         func() Input
		code       string
		conclusion string
		summary    string
	}{
		{"bypass observed", func() Input {
			return cacheBase(notRequested, decision("cookie_bypass", "bypass", time.Second))
		}, adminapi.DiagnosisCacheBypassObserved, "likely", "cookie_bypass (bypass stage)"},
		{"not stored", func() Input {
			return cacheBase(notRequested, decision("response_private", "admission", time.Second))
		}, adminapi.DiagnosisCacheNotStored, "likely", "was not stored"},
		{"stored", func() Input {
			return cacheBase(notRequested, decision("response_stored", "publication", time.Second))
		}, adminapi.DiagnosisCacheStoredObserved, "likely", "was stored"},
		{"reuse newest wins over older store", func() Input {
			return cacheBase(notRequested, decision("fresh_hit", "reuse", time.Second), decision("response_stored", "publication", 5*time.Second))
		}, adminapi.DiagnosisCacheReuseObserved, "likely", "was reused"},
		{"reuse refused", func() Input {
			return cacheBase(notRequested, decision("route_policy_mismatch", "reuse", time.Second))
		}, adminapi.DiagnosisCacheReuseRefused, "likely", "not reused"},
		{"context decisions skipped", func() Input {
			return cacheBase(notRequested, decision("memory_eviction", "eviction", time.Second), decision("request_no_store", "bypass", 2*time.Second))
		}, adminapi.DiagnosisCacheBypassObserved, "likely", "request_no_store"},
		{"only context decisions", func() Input {
			return cacheBase(notRequested, decision("memory_eviction", "eviction", time.Second))
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "do not show"},
		{"no decision in window", func() Input { return cacheBase(notRequested) },
			adminapi.DiagnosisCacheNoEvidence, "unknown", "no cache decision for this path"},
		{"overwritten buffer may have dropped the decision", func() Input {
			in := cacheBase(notRequested)
			in.Cache.Overwritten = true
			return in
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "may have been dropped"},
		{"samples disabled", func() Input {
			in := cacheBase(notRequested)
			in.Cache.Policy.DecisionSamples = false
			in.Cache.State = CacheNotRead
			return in
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "decision samples are off"},
		{"cache disabled globally", func() Input {
			in := cacheBase(notRequested)
			in.Cache = CacheInput{Policy: &adminapi.DiagnosisCachePolicy{MethodCacheable: true, Route: true, ActionCacheable: true}}
			return in
		}, adminapi.DiagnosisCacheDisabled, "likely", "[cache].enabled = false"},
		{"route not cached", func() Input {
			in := cacheBase(notRequested)
			in.Cache.Policy.Route = false
			return in
		}, adminapi.DiagnosisCacheDisabled, "likely", "cache = false"},
		{"static action", func() Input {
			in := cacheBase(notRequested)
			in.Simulation.Selected.Action = "static"
			in.Cache.Policy.ActionCacheable = false
			return in
		}, adminapi.DiagnosisCacheDisabled, "likely", "uses the static action"},
		{"unsafe method", func() Input {
			in := cacheBase(notRequested)
			in.Scope.Method = "POST"
			in.Cache.Policy.MethodCacheable = false
			return in
		}, adminapi.DiagnosisCacheDisabled, "likely", "the method is POST"},
		{"cache permission denied", func() Input {
			in := cacheBase(notRequested)
			in.Cache = CacheInput{Policy: cachePolicy(), State: CacheDenied, Detail: "missing permission cache:inspect"}
			return in
		}, adminapi.DiagnosisPermissionDenied, "unknown", "needs cache:inspect"},
		{"inspector unavailable", func() Input {
			in := cacheBase(notRequested)
			in.Cache.State = CacheUnavailable
			return in
		}, adminapi.DiagnosisMalformed, "unknown", "could not be read"},
		{"unscoped host", func() Input {
			in := cacheBase(notRequested)
			in.Cache.State = CacheUnscoped
			return in
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "names it explicitly"},
		{"busy inspector", func() Input {
			in := cacheBase(notRequested)
			in.Cache.State = CacheBusy
			return in
		}, adminapi.DiagnosisLimitReached, "unknown", "concurrency budget"},
		{"duration budget", func() Input {
			return cacheBase(Observation{State: ObservationLimit, Limit: "duration"})
		}, adminapi.DiagnosisLimitReached, "unknown", "duration budget"},
		{"indeterminate selection", func() Input {
			in := cacheBase(notRequested)
			in.Simulation = Simulation{Indeterminate: []string{"prefix location /api/ match.headers"}}
			return in
		}, adminapi.DiagnosisRouteIndeterminate, "unknown", "No cache conclusion"},
		{"no route", func() Input {
			in := cacheBase(notRequested)
			in.Simulation = Simulation{Problem: "no location matches /api/."}
			in.Cache.Policy = nil
			return in
		}, adminapi.DiagnosisMalformed, "unknown", "no location matches"},
		{"decision predates activation", func() Input {
			c := decision("fresh_hit", "reuse", 0)
			c.Time = activated.Add(-time.Second)
			return cacheBase(notRequested, c)
		}, adminapi.DiagnosisCacheReuseObserved, "unknown", "predates the serving generation"},
		{"another method or listener without an ID", func() Input {
			head := decision("response_stored", "publication", time.Second)
			head.Method = "HEAD"
			other := decision("cookie_bypass", "bypass", 2*time.Second)
			other.Listen = "127.0.0.1:18086"
			return cacheBase(notRequested, head, other)
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "none for a GET request on 127.0.0.1:18081 to /api/"},
		{"bound decision wins over a newer one on another listener", func() Input {
			other := decision("cookie_bypass", "bypass", time.Second)
			other.Listen = "127.0.0.1:18086"
			return cacheBase(notRequested, other, decision("response_stored", "publication", 2*time.Second))
		}, adminapi.DiagnosisCacheStoredObserved, "likely", "response_stored"},
		{"dispatched by an earlier generation", func() Input {
			c := decision("response_stored", "publication", time.Second)
			c.Generation = 6
			in := cacheBase(notRequested, c)
			in.Simulation.Generation = 7
			return in
		}, adminapi.DiagnosisStaleGeneration, "unknown", "serving generation 6 handled the request"},
		{"same generation stays current", func() Input {
			c := decision("response_stored", "publication", time.Second)
			c.Generation = 7
			in := cacheBase(notRequested, c)
			in.Simulation.Generation = 7
			return in
		}, adminapi.DiagnosisCacheStoredObserved, "likely", "was stored"},
		{"stale-if-error eligibility is not reuse", func() Input {
			// A purge fenced the extension: the client got the origin's error.
			return cacheBase(notRequested, decision("stale_if_error", "validation", time.Second))
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "do not show"},
		{"the request's own validation steps are named", func() Input {
			stored := madeFor("r0", decision("response_stored", "publication", 3*time.Second))
			in := cacheBase(notRequested, madeFor("r1", decision("stale_if_error", "validation", time.Second)),
				madeFor("r1", decision("revalidation_required", "validation", 2*time.Second)), stored)
			in.Scope.RequestID = "r1"
			return in
		}, adminapi.DiagnosisCacheNoEvidence, "unknown", "For request r1 the cache recorded only stale_if_error, revalidation_required"},
		{"no-store is the specific cause", func() Input {
			a, b := decision("capture_not_stored", "capture", time.Second), decision("response_no_store", "admission", 2*time.Second)
			a.Exchange, b.Exchange = 4, 4
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheNotStored, "likely", "is response_no_store (admission stage): the response was not stored. The cache then recorded the summary decision capture_not_stored"},
		{"private is the specific cause", func() Input {
			a, b := decision("capture_not_stored", "capture", time.Second), decision("response_private", "admission", 2*time.Second)
			a.Exchange, b.Exchange = 4, 4
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheNotStored, "likely", "response_private"},
		{"a range fallback after a fill names the fill's outcome", func() Input {
			a, b := decision("range_bypass", "bypass", time.Second), decision("response_no_store", "admission", 2*time.Second)
			a.Exchange, b.Exchange = 4, 4
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheNotStored, "likely", "is response_no_store (admission stage): the response was not stored. The cache then passed the range request to the origin whole"},
		{"a range fallback after a stored fill keeps the store", func() Input {
			a, b := decision("range_bypass", "bypass", time.Second), decision("response_stored", "publication", 2*time.Second)
			a.Exchange, b.Exchange = 4, 4
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheStoredObserved, "likely", "range_bypass"},
		{"a range bypass alone is a bypass", func() Input {
			a, b := decision("range_bypass", "bypass", time.Second), decision("response_no_store", "admission", 2*time.Second)
			a.Exchange, b.Exchange = 4, 3
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheBypassObserved, "likely", "is range_bypass"},
		{"another exchange's cause is not borrowed", func() Input {
			a, b := decision("capture_not_stored", "capture", time.Second), decision("response_no_store", "admission", 2*time.Second)
			a.Exchange, b.Exchange = 4, 3
			return cacheBase(notRequested, a, b)
		}, adminapi.DiagnosisCacheNotStored, "likely", "is capture_not_stored"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Diagnose(c.in())
			if d.Code != c.code || d.Conclusion != c.conclusion || !strings.Contains(d.Summary, c.summary) {
				t.Fatalf("got %s/%s %q; want %s/%s containing %q", d.Code, d.Conclusion, d.Summary, c.code, c.conclusion, c.summary)
			}
			assertCacheInvariants(t, d)
		})
	}
}

// assertCacheInvariants checks what every cache finding must hold: a native
// next check limited to the finding's own reads, no request correlation and
// a likely conclusion only from serving policy or an observed decision.
func assertCacheInvariants(t *testing.T, d adminapi.Diagnosis) {
	t.Helper()
	if d.Scope.Question != adminapi.DiagnosisQuestionCache || d.Provenance.Provider != "not_used" {
		t.Fatalf("scope/provenance: %+v %+v", d.Scope, d.Provenance)
	}
	if d.Summary == "" || d.NextCheck.Confirm == "" || len(d.NextCheck.Jul) == 0 {
		t.Fatalf("finding without a native next check: %+v", d.NextCheck)
	}
	for _, c := range d.NextCheck.Jul {
		switch c.Permission {
		case PermStatusRead, PermObservabilityRead, PermCacheInspect:
		default:
			t.Fatalf("next check needs %s", c.Permission)
		}
		if strings.Contains(c.CLI, "purge") {
			t.Fatalf("next check mutates the cache: %+v", c)
		}
	}
	decisions := 0
	for _, ev := range d.Evidence {
		if ev.Source == "cache.decisions" && ev.Type == "observed" {
			decisions++
			if ev.RequestID != "" || ev.Decision == nil {
				t.Fatalf("decision evidence claims a request or lacks the decision: %+v", ev)
			}
		}
	}
	if d.Conclusion == adminapi.ConclusionLikely && decisions == 0 && d.Code != adminapi.DiagnosisCacheDisabled {
		t.Fatalf("likely %s without an observed decision", d.Code)
	}
	if decisions > 0 && !strings.Contains(strings.Join(d.Limitations, " "), "sampled per host and path") {
		t.Fatalf("decision evidence without the correlation limitation: %v", d.Limitations)
	}
	if d.Conclusion == adminapi.ConclusionObserved {
		t.Fatalf("a cache finding never concludes observed")
	}
}

func TestCacheDiagnoseWithRequestRecord(t *testing.T) {
	attributedRecord := func(responder string) Record {
		r := record(200, "")
		r.Generation, r.AttemptsTotal, r.Responder = 7, 1, responder
		r.Attempts = []adminapi.DiagnosisAttempt{{N: 1, Backend: "127.0.0.1:18083", Outcome: "response", Status: 200}}
		return r
	}
	in := cacheBase(read(attributedRecord("127.0.0.1:18083")), madeFor("diag-1", decision("fresh_hit", "reuse", time.Second)))
	in.Scope.RequestID = "diag-1"
	in.Target.Generation = 7
	d := Diagnose(in)
	if d.Code != adminapi.DiagnosisCacheReuseObserved || d.Conclusion != adminapi.ConclusionUnknown ||
		!strings.Contains(d.Summary, "was not served from the cache") || d.NextCheck.Request == "" {
		t.Fatalf("an origin responder must contradict reuse: %s %s %q", d.Code, d.Conclusion, d.Summary)
	}
	assertCacheInvariants(t, d)

	// A missing observability:read is reported but does not stop the answer.
	in = cacheBase(Observation{State: ObservationDenied}, madeFor("diag-1", decision("cookie_bypass", "bypass", time.Second)))
	in.Scope.RequestID = "diag-1"
	d = Diagnose(in)
	if d.Code != adminapi.DiagnosisCacheBypassObserved || !hasUnavailable(d, "access_log.tail", "observability:read") {
		t.Fatalf("denied tail must not stop the cache answer: %s %+v", d.Code, d.Evidence)
	}

	for _, state := range []ObservationState{ObservationDisabled, ObservationUnreadable} {
		in = cacheBase(Observation{State: state}, madeFor("diag-1", decision("cookie_bypass", "bypass", time.Second)))
		in.Scope.RequestID = "diag-1"
		if d = Diagnose(in); d.Code != adminapi.DiagnosisCacheBypassObserved || !hasUnavailable(d, "access_log.tail", "") {
			t.Fatalf("state %d: %s %+v", state, d.Code, d.Evidence)
		}
	}

	in = cacheBase(read(), decision("cookie_bypass", "bypass", time.Second))
	in.Scope.RequestID = "diag-1"
	if d = Diagnose(in); !hasUnavailable(d, "access_log.tail", "no record carries") {
		t.Fatalf("missing record not reported: %+v", d.Evidence)
	}

	in = cacheBase(read(record(200, ""), record(200, "")), decision("cookie_bypass", "bypass", time.Second))
	in.Scope.RequestID = "diag-1"
	if d = Diagnose(in); d.Code != adminapi.DiagnosisAmbiguous {
		t.Fatalf("two records must be ambiguous: %s", d.Code)
	}

	in = cacheBase(notRequested(), decision("cookie_bypass", "bypass", time.Second))
	in.SentUnder = &adminapi.DiagnosisTarget{BootID: "boot-old"}
	if d = Diagnose(in); d.Code != adminapi.DiagnosisStaleGeneration {
		t.Fatalf("restart must be stale: %s", d.Code)
	}

	in = cacheBase(notRequested(), decision("response_stored", "publication", time.Second))
	in.Cache.Policy.Route = false
	in.Observation = read(attributedRecord("127.0.0.1:18083"))
	in.Scope.RequestID = "diag-1"
	in.Target.Generation = 7
	if d = Diagnose(in); d.Code != adminapi.DiagnosisCacheDisabled || !strings.Contains(d.Summary, "names the upstream that responded") {
		t.Fatalf("disabled with responder: %s %q", d.Code, d.Summary)
	}
}

func notRequested() Observation { return Observation{State: ObservationNotRequested} }

func hasUnavailable(d adminapi.Diagnosis, source, detail string) bool {
	for _, ev := range d.Evidence {
		if ev.Type == "unavailable" && ev.Source == source && strings.Contains(ev.Detail, detail) {
			return true
		}
	}
	return false
}

func TestCacheDecisionsAreBounded(t *testing.T) {
	var ds []CacheDecision
	for i := range MaxCacheDecisions + 3 {
		ds = append(ds, decision("cookie_bypass", "bypass", time.Duration(i)*time.Second))
	}
	ds[0].HasQuery = true
	d := Diagnose(cacheBase(notRequested(), ds...))
	shown := 0
	for _, ev := range d.Evidence {
		if ev.Fact == "decision" {
			shown++
		}
	}
	if shown != MaxCacheDecisions || !strings.Contains(strings.Join(d.Limitations, " "), "the newest 8 are shown") ||
		!strings.Contains(d.Summary, "a request with a query string") {
		t.Fatalf("shown=%d limitations=%v summary=%q", shown, d.Limitations, d.Summary)
	}
	if d.NextCheck.Confirm != "Inspect cookie_bypass." {
		t.Fatalf("confirm should follow the cache catalog: %q", d.NextCheck.Confirm)
	}
}

func TestCacheInspectCheckSelector(t *testing.T) {
	for path, want := range map[string]string{
		"/api/":  "--prefix /api/",
		"/":      "--uri /",
		"/a//b":  "--uri /a//b",
		"/x y's": `--prefix '/x%20y'\''s'`,
		"/x'y":   `--prefix '/x'\''y'`,
		"/café":  "--prefix '/caf%C3%A9'",
		"/100%":  "--prefix '/100%25'",
		"/glob*": "--uri '/glob*'",
	} {
		got := inspectCheck("example.com", inspectablePath(path), false).CLI
		if !strings.Contains(got, want) || !strings.HasPrefix(got, "jul cache inspect --host example.com ") {
			t.Fatalf("%s: %s", path, got)
		}
	}
	for path, want := range map[string]string{
		"/":      "jul cache inspect --host example.com --json",
		"/a//b":  "jul cache inspect --host example.com --json",
		"/glob*": "jul cache inspect --host example.com --json",
		"/api/":  "jul cache inspect --host example.com --prefix /api/ --json",
	} {
		if got := inspectCheck("example.com", path, true).CLI; got != want {
			t.Fatalf("%s with a query: %s", path, got)
		}
	}
}

// TestCacheInspectCheckParses: whatever path a decision was recorded under,
// the suggested inspection is one the cache's selector syntax accepts.
func TestCacheInspectCheckParses(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{{ServerNames: []string{"example.com"}}}}
	unquote := func(f string) string {
		return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(f, "'"), "'"), `'\''`, "'")
	}
	for _, path := range []string{"/app/page", "/", "/a//b", "/glob*", "/x'y", "/café", "/100%",
		"/a\\b", "/a%5Cb", "/a%5cb", "/a%00b", "/a%1Fb", "/a%7Fb", "/a\x00b", "/a\x7fb", "/a/./b", "/a/../b",
		"/a/%2e%2E/b", "/a/.%2e", "/a%3Fb", "/a?b", "/a#b", "/a%23b", "/a%zz", "/a%2", "/" + strings.Repeat("a", 2100)} {
		for _, query := range []bool{false, true} {
			for _, check := range []adminapi.DiagnosisNativeCheck{
				inspectCheck("example.com", inspectablePath(path), query),
				inspectCheck("example.com", escapedPath(path), query),
			} {
				f := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(check.CLI, "jul cache inspect --host example.com"), "--json"))
				sel := cache.Selector{Kind: cache.SelectorHost, Host: "example.com"}
				switch {
				case len(f) == 0:
					if !strings.Contains(check.Purpose, "for the host") {
						t.Fatalf("%q: %q", check.CLI, check.Purpose)
					}
				case len(f) == 2 && f[0] == "--prefix":
					sel.Kind, sel.Prefix = cache.SelectorPrefix, unquote(f[1])
				case len(f) == 2 && f[0] == "--uri":
					sel.Kind, sel.URI = cache.SelectorExactURL, unquote(f[1])
				default:
					t.Fatalf("%q: %q", path, check.CLI)
				}
				if _, err := cache.ParseInspectionSelector(sel, cfg); err != nil {
					t.Errorf("%q (query %v): %q is refused: %v", path, query, check.CLI, err)
				}
			}
		}
	}
	if got := inspectCheck("example.com", "/a%5Cb", false).CLI; got != "jul cache inspect --host example.com --json" {
		t.Fatalf("backslash: %s", got)
	}
}

func TestCacheIneligibleRedirects(t *testing.T) {
	p := adminapi.DiagnosisCachePolicy{Enabled: true, Route: true, MethodCacheable: true}
	for action, want := range map[string]string{
		adminapi.DiagnosisActionRedirectHTTPS:   "redirects HTTP to HTTPS",
		adminapi.DiagnosisActionRewriteRedirect: "redirects through a rewrite",
		adminapi.DiagnosisActionWithdrawn:       "is withdrawn",
	} {
		if got := cacheIneligible(p, &adminapi.DiagnosisSelection{Action: action}, "GET"); !strings.Contains(got, want) {
			t.Fatalf("%s: %q", action, got)
		}
	}
	if capitalize("") != "" || orDefault("", "x") != "x" {
		t.Fatal("helpers")
	}
}

// TestCacheOutcomesCoverCatalog fails when the cache gains a decision reason
// that Diagnose neither classifies nor deliberately treats as context.
func TestCacheOutcomesCoverCatalog(t *testing.T) {
	context := map[string]bool{
		"revalidation_required": true, "vary_changed": true, "stale_if_error": true, "stale_if_error_extended": true, "memory_eviction": true, "disk_eviction": true,
	}
	for _, reason := range cache.DecisionReasons() {
		if _, ok := cacheOutcomes[reason]; ok == context[reason] {
			t.Errorf("reason %q: classified=%v context=%v; it must be exactly one", reason, ok, context[reason])
		}
	}
	known := map[string]bool{}
	for _, reason := range cache.DecisionReasons() {
		known[reason] = true
	}
	for reason := range cacheOutcomes {
		if !known[reason] {
			t.Errorf("classified reason %q is not a cache decision reason", reason)
		}
	}
}

// Samples are per path, so a decision another request made must not answer
// for the diagnosed one (#819 review): store for diag-1, then a bypass for
// diag-2 on the same path.
func TestCacheDecisionsCorrelateToTheRequest(t *testing.T) {
	samples := []CacheDecision{
		madeFor("diag-2", decision("cookie_bypass", "bypass", time.Second)),
		madeFor("", decision("memory_eviction", "eviction", 2*time.Second)),
		madeFor("diag-1", decision("response_stored", "publication", 3*time.Second)),
	}
	diagnoseID := func(id string) adminapi.Diagnosis {
		in := cacheBase(notRequested(), samples...)
		in.Scope.RequestID = id
		d := Diagnose(in)
		assertCacheInvariants(t, d)
		return d
	}
	forRequest := func(d adminapi.Diagnosis) []string {
		var out []string
		for _, ev := range d.Evidence {
			if ev.Decision != nil && ev.Decision.ForRequest {
				out = append(out, ev.Decision.Reason)
			}
		}
		return out
	}

	d := diagnoseID("diag-1")
	if d.Code != adminapi.DiagnosisCacheStoredObserved || d.Conclusion != adminapi.ConclusionLikely ||
		!strings.Contains(d.Summary, "decision for request diag-1 is response_stored") {
		t.Fatalf("diag-1: %s %s %q", d.Code, d.Conclusion, d.Summary)
	}
	if got := forRequest(d); len(got) != 1 || got[0] != "response_stored" {
		t.Fatalf("diag-1 for_request = %v", got)
	}

	if d = diagnoseID("diag-2"); d.Code != adminapi.DiagnosisCacheBypassObserved {
		t.Fatalf("diag-2: %s %q", d.Code, d.Summary)
	}

	d = diagnoseID("never-sent")
	if d.Code != adminapi.DiagnosisCacheNoEvidence || d.Conclusion != adminapi.ConclusionUnknown ||
		!strings.Contains(d.Summary, "2 outcome decision(s) for this path") || !strings.Contains(d.Summary, "none for request never-sent") ||
		d.NextCheck.Request == "" {
		t.Fatalf("never-sent: %s %s %q", d.Code, d.Conclusion, d.Summary)
	}
	if got := forRequest(d); len(got) != 0 {
		t.Fatalf("never-sent for_request = %v", got)
	}
	shown := 0
	for _, ev := range d.Evidence {
		if ev.Decision != nil {
			shown++
		}
	}
	if shown != len(samples) || !strings.Contains(strings.Join(d.Limitations, " "), "shown as path-level context") {
		t.Fatalf("path samples must stay visible: shown=%d limitations=%v", shown, d.Limitations)
	}
}

func diagnoseCacheRequest(t *testing.T, id string, samples ...CacheDecision) adminapi.Diagnosis {
	t.Helper()
	in := cacheBase(notRequested(), samples...)
	in.Scope.RequestID = id
	d := Diagnose(in)
	assertCacheInvariants(t, d)
	return d
}

func refreshOf(c CacheDecision) CacheDecision {
	c.Refresh = true
	return c
}

func onExchange(n uint64, c CacheDecision) CacheDecision {
	c.Exchange = n
	return c
}

func TestBackgroundRefreshNeverDecidesTheClientOutcome(t *testing.T) {
	samples := []CacheDecision{
		refreshOf(madeFor("swr-1", decision("response_stored", "publication", time.Second))),
		madeFor("swr-1", decision("stale_reuse", "reuse", 2*time.Second)),
	}
	d := diagnoseCacheRequest(t, "swr-1", samples...)
	if d.Code != adminapi.DiagnosisCacheReuseObserved || d.Conclusion != adminapi.ConclusionLikely ||
		!strings.Contains(d.Summary, "stale_reuse") || !strings.Contains(d.Summary, "background refresh this request triggered then recorded response_stored") {
		t.Fatalf("%s %s %q", d.Code, d.Conclusion, d.Summary)
	}
	var background []string
	for _, ev := range d.Evidence {
		if ev.Decision != nil && ev.Decision.Background {
			background = append(background, ev.Decision.Reason)
		}
	}
	if len(background) != 1 || background[0] != "response_stored" ||
		!strings.Contains(strings.Join(d.Limitations, " "), "background refresh runs after the client response") {
		t.Fatalf("background evidence %v limitations %q", background, d.Limitations)
	}
	if d := diagnoseCacheRequest(t, "", samples...); d.Code != adminapi.DiagnosisCacheReuseObserved {
		t.Fatalf("without an ID a refresh still decided: %s", d.Code)
	}
	if d := diagnoseCacheRequest(t, "swr-1", samples[0]); d.Code != adminapi.DiagnosisCacheNoEvidence ||
		!strings.Contains(d.Summary, "only background refresh decisions for request swr-1") {
		t.Fatalf("refresh only: %s %q", d.Code, d.Summary)
	}
	if d := diagnoseCacheRequest(t, "", samples[0]); d.Code != adminapi.DiagnosisCacheNoEvidence ||
		!strings.Contains(d.Summary, "come from background refreshes") {
		t.Fatalf("refresh only, no ID: %s %q", d.Code, d.Summary)
	}
}

func TestRequestsSharingAnIDAreAmbiguous(t *testing.T) {
	d := diagnoseCacheRequest(t, "dup",
		onExchange(2, madeFor("dup", decision("cookie_bypass", "bypass", time.Second))),
		onExchange(1, madeFor("dup", decision("response_stored", "publication", 2*time.Second))))
	if d.Code != adminapi.DiagnosisAmbiguous || d.Conclusion != adminapi.ConclusionUnknown ||
		!strings.Contains(d.Summary, "2 requests to this path used request ID dup") || d.NextCheck.Request == "" {
		t.Fatalf("%s %s %q", d.Code, d.Conclusion, d.Summary)
	}
	// One request's several decisions, including its refresh, are one exchange.
	d = diagnoseCacheRequest(t, "one",
		refreshOf(onExchange(3, madeFor("one", decision("response_stored", "publication", time.Second)))),
		onExchange(3, madeFor("one", decision("stale_reuse", "reuse", 2*time.Second))))
	if d.Code != adminapi.DiagnosisCacheReuseObserved {
		t.Fatalf("one exchange: %s", d.Code)
	}
}

func TestTheDecidingSampleSurvivesTheCap(t *testing.T) {
	var samples []CacheDecision
	for i := range 10 {
		samples = append(samples, madeFor(fmt.Sprintf("later-%d", i), decision("fresh_hit", "reuse", time.Duration(i+1)*time.Second)))
	}
	samples = append(samples, madeFor("", decision("memory_eviction", "eviction", 11*time.Second)),
		madeFor("first", decision("response_stored", "publication", 12*time.Second)))
	d := diagnoseCacheRequest(t, "first", samples...)
	var shown []string
	var last *adminapi.DiagnosisCacheDecision
	for _, ev := range d.Evidence {
		if ev.Decision != nil {
			shown, last = append(shown, ev.Decision.Reason), ev.Decision
		}
	}
	if d.Code != adminapi.DiagnosisCacheStoredObserved || len(shown) != MaxCacheDecisions ||
		last.Reason != "response_stored" || !last.ForRequest {
		t.Fatalf("%s shown %v", d.Code, shown)
	}
	if !strings.Contains(strings.Join(d.Limitations, " "), "12 cache decisions match the path; the 8 shown keep the deciding one") {
		t.Fatalf("limitations %q", d.Limitations)
	}
	if d := diagnoseCacheRequest(t, "", samples...); !strings.Contains(strings.Join(d.Limitations, " "), "the newest 8 are shown") {
		t.Fatalf("no ID limitations %q", d.Limitations)
	}
}

// A request ID alone may name another request: a GET on one listener must
// not answer for a HEAD, or for the same ID on another listener, and a
// decision without a recorded binding decides nothing (#819 review).
func TestCacheDecisionsNeedTheRequestMethodAndListener(t *testing.T) {
	stored := madeFor("diag-1", decision("response_stored", "publication", time.Second))
	unbound := stored
	unbound.Method, unbound.Listen = "", ""
	for name, tc := range map[string]struct {
		edit   func(*Input)
		sample CacheDecision
	}{
		"HEAD":           {func(in *Input) { in.Scope.Method = "HEAD" }, stored},
		"other listener": {func(in *Input) { in.Simulation.ServingListen = "127.0.0.1:18085" }, stored},
		"no binding":     {func(*Input) {}, unbound},
	} {
		in := cacheBase(notRequested(), tc.sample)
		in.Scope.RequestID = "diag-1"
		tc.edit(&in)
		d := Diagnose(in)
		assertCacheInvariants(t, d)
		if d.Code != adminapi.DiagnosisAmbiguous || d.Conclusion != adminapi.ConclusionUnknown ||
			!strings.Contains(d.Summary, "describe a different request") || d.NextCheck.Docs != DocsCacheDiagnose {
			t.Fatalf("%s: %s %s %q", name, d.Code, d.Conclusion, d.Summary)
		}
		for _, ev := range d.Evidence {
			if ev.Decision != nil && ev.Decision.ForRequest {
				t.Fatalf("%s: %s marked for_request", name, ev.Decision.Reason)
			}
		}
		if !slices.ContainsFunc(d.Evidence, func(ev adminapi.DiagnosisEvidence) bool { return ev.Decision != nil }) {
			t.Fatalf("%s: the sample must stay as path-level context", name)
		}
	}
	if d := diagnoseCacheRequest(t, "diag-1", stored); d.Code != adminapi.DiagnosisCacheStoredObserved {
		t.Fatalf("bound GET: %s %q", d.Code, d.Summary)
	}
	// The displayed listener may be an unexpanded ${ENV} reference; the
	// binding uses the resolved address the cache recorded.
	in := cacheBase(notRequested(), stored)
	in.Scope.RequestID = "diag-1"
	in.Simulation.Selected.Listen = "${JUL_LISTEN}"
	if d := Diagnose(in); d.Code != adminapi.DiagnosisCacheStoredObserved || strings.Contains(d.Summary, "127.0.0.1:18081") {
		t.Fatalf("env-backed listener: %s %q", d.Code, d.Summary)
	}
}

// A location that rewrites /legacy/ to /api/ keys the cache on /api/: a
// decision binds to the client path its request was sent to.
func TestCacheDecisionClientPath(t *testing.T) {
	rewritten := madeFor("r1", decision("response_stored", "publication", time.Second))
	rewritten.Path, rewritten.ClientPath = "/api/", "/legacy/"
	direct := madeFor("r2", decision("cookie_bypass", "bypass", 2*time.Second))
	direct.Path = "/api/"

	legacy := cacheBase(Observation{State: ObservationNotRequested}, rewritten, direct)
	legacy.Scope.Path, legacy.Simulation.CachePath = "/legacy/", "/api/"
	legacy.Scope.RequestID = "r1"
	d := Diagnose(legacy)
	if d.Code != adminapi.DiagnosisCacheStoredObserved || !slices.ContainsFunc(d.Limitations, func(l string) bool { return strings.Contains(l, "rewrites /legacy/ to /api/") }) {
		t.Fatalf("legacy: %s %q %q", d.Code, d.Summary, d.Limitations)
	}
	for _, ev := range d.Evidence {
		if ev.Decision != nil && (ev.Path != "/api/" || ev.Decision.ForRequest != (ev.Decision.Reason == "response_stored")) {
			t.Fatalf("legacy evidence: %+v %+v", ev, ev.Decision)
		}
	}
	// The cache keys and records under the rewritten path: inspect that one.
	if !slices.ContainsFunc(d.NextCheck.Jul, func(c adminapi.DiagnosisNativeCheck) bool {
		return strings.Contains(c.CLI, "jul cache inspect") && strings.Contains(c.CLI, "--prefix /api/")
	}) {
		t.Fatalf("legacy next check does not inspect the cache path: %+v", d.NextCheck)
	}
	legacy.Scope.RequestID = ""
	if d := Diagnose(legacy); d.Code != adminapi.DiagnosisCacheStoredObserved {
		t.Fatalf("legacy without ID: %s %q", d.Code, d.Summary)
	}

	api := cacheBase(Observation{State: ObservationNotRequested}, rewritten, direct)
	api.Scope.RequestID = "r1"
	if d := Diagnose(api); d.Code == adminapi.DiagnosisCacheStoredObserved || d.Conclusion != adminapi.ConclusionUnknown {
		t.Fatalf("api with the rewritten request's ID: %s %q", d.Code, d.Summary)
	}
	for _, ev := range Diagnose(api).Evidence {
		if ev.Decision != nil && ev.Decision.ForRequest {
			t.Fatalf("api: the rewritten request's decision is marked for_request: %+v", ev.Decision)
		}
	}
	api.Scope.RequestID = ""
	if d := Diagnose(api); d.Code != adminapi.DiagnosisCacheBypassObserved {
		t.Fatalf("api without ID: %s %q", d.Code, d.Summary)
	}
}
