// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/admin"
	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/reqdeadline"
	"jul/internal/server"
	"jul/internal/versionid"
	"jul/internal/waf"
)

type unreadUploadFenceBody struct{ t *testing.T }

func (b unreadUploadFenceBody) Read([]byte) (int, error) {
	b.t.Error("fenced request reached body inspection")
	return 0, io.EOF
}

func TestScopedUploadFencePreservesWAFHeaders(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.Versions = versionid.Process()
	pools := pacingTestSubpoolManager(t)
	parent := pools.Snapshot().Policy
	f.UploadSubpools = pools
	f.UploadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("fenced request reached the origin")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.UploadPacing = &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 100_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	cfg.Servers[0].Locations[0].UploadPacingSubpool = "bulk"
	cfg.Servers[0].Locations[0].UploadPacingMethods = []string{http.MethodPut}
	cfg.WAF = config.WAFConfig{
		Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden, RequestBodyLimit: 128 << 10,
		InlineRules: `SecRequestBodyAccess On
SecRule REQUEST_HEADERS:X-Fixture "@streq denied" "id:111423,phase:1,deny,status:403,log"`,
	}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	affected := func(scope any) bool { return scope == "/" }
	pub, err := f.UploadBudget.PrepareScopedPublication(t.Context(), nil, affected, affected)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Release()
	for _, testcase := range []struct {
		header string
		status int
	}{{"denied", http.StatusForbidden}, {"allowed", http.StatusServiceUnavailable}} {
		budget, lease, err := f.UploadBudget.SelectScopedWith(nil, "/")
		r := httptest.NewRequest(http.MethodPut, "http://example.test/", unreadUploadFenceBody{t})
		r.ContentLength = 12
		r.Header.Set("X-Fixture", testcase.header)
		r.Header.Set("Expect", "100-continue")
		ctx := downloadbudget.WithUploadSelection(r.Context(), downloadbudget.Selection{Budget: budget, Lease: lease, Err: err})
		w := pacingDeadlineWriter{httptest.NewRecorder()}
		owner := reqdeadline.NewForRequest(w, r)
		handlers[":0"].ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
		owner.End()
		if w.Code != testcase.status {
			t.Fatalf("header %q: status=%d want=%d body=%q", testcase.header, w.Code, testcase.status, w.Body)
		}
	}
}

func TestDownloadPacingPostWAFInspectionAndReplay(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(w, r.Body)
	}))
	defer backend.Close()
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.Versions = versionid.Process()
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	policy := &downloadbudget.Policy{Rate: 1 << 20, Burst: 65536}
	publication, err := manager.PreparePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	publication.Commit()
	publication.Release()
	factory.DownloadBudget = manager
	cfg := config.ProxyTarget(backend.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: policy.Rate, BurstBytes: policy.Burst}
	cfg.Servers[0].Locations[0].DownloadPacingPost = true
	cfg.WAF = config.WAFConfig{
		Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden, RequestBodyLimit: 128 << 10,
		InlineRules: `SecRequestBodyAccess On
SecRule ARGS:bad "@streq attack" "id:111422,phase:2,deny,status:403,log"`,
	}
	handlers, _, err := factory.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := httptest.NewUnstartedServer(handlers[":0"])
	frontend.Config.ConnContext = reqdeadline.ConnContext
	frontend.Start()
	defer frontend.Close()

	for _, tc := range []struct {
		body string
		want int
	}{
		{"bad=attack", http.StatusForbidden},
		{"bad=clean", http.StatusOK},
	} {
		response, err := frontend.Client().Post(frontend.URL, "application/x-www-form-urlencoded", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != tc.want || (tc.want == http.StatusOK && string(body) != tc.body) {
			t.Fatalf("body=%q status=%d response=%q error=%v", tc.body, response.StatusCode, body, err)
		}
	}
	if calls.Load() != 1 || factory.Metrics.DownloadPostAdmissionRefusalCount() != 0 {
		t.Fatalf("WAF replay: backend calls=%d pacing refusals=%d", calls.Load(), factory.Metrics.DownloadPostAdmissionRefusalCount())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := manager.Current().Reconfigure(downloadbudget.Policy{Rate: 1, Burst: policy.Burst}); err != nil {
		t.Fatal(err)
	}
	grant, err := manager.Current().Acquire(ctx, policy.Burst)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(grant.Size()); err != nil {
		t.Fatal(err)
	}
	before := manager.Current().Snapshot().ChargedBytes
	response, err := frontend.Client().Post(frontend.URL, "application/x-www-form-urlencoded", strings.NewReader("bad=clean"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusTooManyRequests || len(body) != 0 ||
		response.Header.Get("Retry-After") != "1" || calls.Load() != 1 ||
		factory.Metrics.DownloadPostAdmissionRefusalCount() != 1 || manager.Current().Snapshot().ChargedBytes != before {
		t.Fatalf("WAF then pacing refusal: status=%d body=%q backend calls=%d error=%v", response.StatusCode, body, calls.Load(), err)
	}
}

func TestWAFEventAttributionAfterPacingTuning(t *testing.T) {
	const secret = "waf-pacing-predicate"
	t.Setenv("JUL_WAF_PACING_PREDICATE", secret)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("paced"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DownloadPacing: &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 100, BurstBytes: 65536},
		WAF: config.WAFConfig{Enabled: true, Mode: "block", BlockStatus: 403,
			InlineRules: `SecRule ARGS:bad "@streq attack" "id:111421,phase:1,deny,status:403,log"`},
		Servers: []config.ServerConfig{{
			Listen: freePort(t),
			Locations: []config.LocationConfig{{
				Match: config.MatchConfig{Type: "prefix", Path: "/", Headers: []config.HeaderMatch{
					{Name: "X-App-Key", Op: "exact", Value: config.String("${env:JUL_WAF_PACING_PREDICATE}")},
				}},
				Root: root,
			}},
		}},
	}
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	write := func(c *config.Config) [32]byte {
		t.Helper()
		raw, err := config.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(raw)
	}
	write(cfg)
	factory, cleanup := minimalFactory(t)
	defer cleanup()
	factory.Versions = versionid.Process()
	manager, err := downloadbudget.NewManager(8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	factory.DownloadBudget = manager
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, config.NewTOMLSource(path), ValidateRuntimeConfig)
	factory.servingSnapshot = live.LiveSnapshot
	factory.servingRawConfig = live.RawConfigForGeneration
	live.DownloadBudget = manager
	ready := make(chan struct{})
	live.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("server did not start")
	}
	event := func() waf.TransactionEvent {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, "http://"+cfg.Servers[0].Listen+"/file?bad=attack", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-App-Key", secret)
		response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		id := response.Header.Get(waf.HeaderWAFEvent)
		if response.StatusCode != http.StatusForbidden || id == "" {
			t.Fatalf("WAF response = %d, event ID %q", response.StatusCode, id)
		}
		events := factory.WAFInvestigationSnapshot(waf.InvestigationFilter{EventID: id}).Events
		if len(events) != 1 {
			t.Fatalf("event %q not retained", id)
		}
		return events[0]
	}
	old := event()
	oldIdentity := factory.Versions.RoutePredicates(cfg.Servers[0].Locations[0].Match)
	if old.Route.CanonicalPredicates != oldIdentity {
		t.Fatal("initial event did not use the initial declaration")
	}
	before := live.LiveSnapshot()
	next, err := cfg.Clone()
	if err != nil {
		t.Fatal(err)
	}
	next.Servers[0].Locations[0].Match.Headers[0].Value = config.String(secret)
	next.DownloadPacing.RateBytesPerSecond++
	candidate, err := config.NewCandidate(next)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan server.ReloadResult, 1)
	reloads <- server.ReloadRequest{Source: server.ReloadSourceAdmin, Candidate: candidate, RawDigest: write(next), Result: results}
	select {
	case result := <-results:
		if !result.Published || result.Outcome != server.ReloadAppliedLive {
			t.Fatalf("tuning failed: %+v", result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("tuning did not complete")
	}
	if after := live.LiveSnapshot(); after.Generation != before.Generation {
		t.Fatalf("tuning replaced the WAF generation: %d -> %d", before.Generation, after.Generation)
	}
	want := factory.Versions.RoutePredicates(next.Servers[0].Locations[0].Match)
	if want == oldIdentity {
		t.Fatal("test requires distinct raw predicate identities")
	}
	current := event()
	if current.Route.CanonicalPredicates != want {
		t.Fatalf("new event retained obsolete predicate identity: got %q, want %q", current.Route.CanonicalPredicates, want)
	}
	policy := factory.WAFEffective()
	if len(policy.ServingRoutes) != 1 || policy.ServingRoutes[0].CanonicalPredicates != want {
		t.Fatalf("serving WAF projection retained obsolete route identity: %+v", policy.ServingRoutes)
	}
	retained := factory.WAFInvestigationSnapshot(waf.InvestigationFilter{EventID: old.EventID}).Events
	if len(retained) != 1 || retained[0].Route.CanonicalPredicates != oldIdentity {
		t.Fatal("a historical event's declaration was rewritten")
	}
}

// TestWAFSecretPredicateSecurityWorkflow uses the production raw loader,
// resolved Candidate, real routing/Coraza, authenticated admin handler and
// actual Console matcher. No canned serving attribution or effective loader
// can hide a disagreement between the three predicate-identity producers.
func TestWAFSecretPredicateSecurityWorkflow(t *testing.T) {
	const envSecret = "env-predicate-canary-719331"
	const fileSecret = "file-predicate-canary-823342"
	const operatorToken = "operator-snapshot-synthetic-token-12345"
	const adminToken = "admin-snapshot-synthetic-token-12345678"
	t.Setenv("JUL_WAF_SNAPSHOT_KEY", envSecret)
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "predicate-key")
	if err := os.WriteFile(secretPath, []byte(fileSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	adminCfg := config.AdminConfig{
		Enabled: true, Listen: "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{Enabled: true, Principals: []config.AdminPrincipal{
			{Name: "operator", Role: "operator", Token: operatorToken},
			{Name: "admin", Role: "admin", Token: adminToken},
		}},
	}
	cfg := &config.Config{
		Admin: adminCfg,
		WAF: config.WAFConfig{Enabled: true, Mode: "block", BlockStatus: 403,
			InlineRules: `SecRule ARGS:bad "@streq attack" "id:111421,phase:1,deny,status:403,log"`},
		Servers: []config.ServerConfig{{Listen: ":8080", ServerNames: []string{"app.example.test"}}},
	}
	refs := []string{"${env:JUL_WAF_SNAPSHOT_KEY}", "${file:" + filepath.ToSlash(secretPath) + "}"}
	for _, kind := range []string{"header", "query"} {
		for _, ref := range refs {
			match := config.MatchConfig{Type: "prefix", Path: "/api"}
			if kind == "header" {
				match.Methods = []string{"GET"}
				match.Headers = []config.HeaderMatch{{Name: "X-App-Key", Op: "exact", Value: config.String(ref)}}
			} else {
				match.Methods = []string{"POST"}
				match.Query = []config.QueryMatch{{Name: "access_key", Op: "exact", Value: config.String(ref)}}
			}
			cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, config.LocationConfig{Match: match, Return: 200})
		}
	}
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "jul.toml")
	if err := os.WriteFile(configPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	src := config.NewTOMLSource(configPath)
	parsed, err := src.Load()
	if err != nil {
		t.Fatal(err)
	}
	cand, err := config.NewCandidate(parsed)
	if err != nil {
		t.Fatal(err)
	}
	f, cleanup := minimalFactory(t)
	defer cleanup()
	f.Versions = versionid.Process()
	handlers, _, commit, abort, err := f.Prepare(config.WithRawConfig(context.Background(), cand.Raw), cand.Effective)
	if err != nil {
		t.Fatal(err)
	}
	defer abort()
	_, retire := commit()
	defer retire()

	a := admin.New(cand.Effective.Admin, f.Log, admin.Deps{
		LoadConfig:        src.Load,
		ReadConfigRaw:     func() ([]byte, error) { return os.ReadFile(configPath) },
		EffectiveVersions: f.Versions,
		WAFCompiled:       waf.Compiled,
		WAFEffective:      f.WAFEffective,
		WAFInvestigation:  f.WAFInvestigationSnapshot,
	})
	policy, err := buildRBACPolicy(cand.Effective.Admin)
	if err != nil {
		t.Fatal(err)
	}
	a.UpdatePolicy(policy)
	api := httptest.NewServer(a.Handler())
	defer api.Close()
	call := func(method, path string, body []byte, tokens ...string) (int, []byte) {
		t.Helper()
		r, err := http.NewRequest(method, api.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		token := operatorToken
		if len(tokens) > 0 {
			token = tokens[0]
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		resp, err := api.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), envSecret) || strings.Contains(string(b), fileSecret) {
			t.Fatalf("%s disclosed a predicate secret", path)
		}
		return resp.StatusCode, b
	}
	for i, secret := range []string{envSecret, fileSecret, envSecret, fileSecret} {
		method, target := http.MethodGet, "http://app.example.test/api?bad=attack"
		if i >= 2 {
			method = http.MethodPost
			target += "&access_key=" + secret
		}
		r := httptest.NewRequest(method, target, nil)
		if i < 2 {
			r.Header.Set("X-App-Key", secret)
		}
		w := httptest.NewRecorder()
		handlers[":8080"].ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || w.Header().Get(waf.HeaderWAFEvent) == "" {
			t.Fatalf("route %d did not produce a real WAF rejection: %d", i, w.Code)
		}
	}
	// Reads must use the retained declaration; changing provider contents must
	// neither re-resolve credentials nor prevent investigation of serving events.
	t.Setenv("JUL_WAF_SNAPSHOT_KEY", "not-loaded-env-replacement")
	if err := os.WriteFile(secretPath, []byte("not-loaded-file-replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, securityJSON := call(http.MethodGet, "/api/security", nil)
	if status != http.StatusOK {
		t.Fatalf("security status=%d: %s", status, securityJSON)
	}
	status, eventsJSON := call(http.MethodGet, "/api/v1/waf/events", nil)
	if status != http.StatusOK {
		t.Fatalf("events status=%d: %s", status, eventsJSON)
	}
	var projection admin.SecurityProjection
	var events adminapi.WAFEventsResponse
	if err := json.Unmarshal(securityJSON, &projection); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(eventsJSON, &events); err != nil {
		t.Fatal(err)
	}
	if len(projection.WAFRoutes) != 4 || projection.WAFEffective == nil || len(projection.WAFEffective.ServingRoutes) != 4 || len(events.Events) != 4 {
		t.Fatalf("missing route/event evidence: routes=%d events=%d", len(projection.WAFRoutes), len(events.Events))
	}
	if projection.BaseVersion != server.CanonicalVersion(cand.Raw) || projection.BaseVersion != projection.WAFEffective.ServingBaseVersion {
		t.Fatal("editable and serving revision are inconsistent")
	}
	seen := make(map[string]bool)
	for i, route := range projection.WAFRoutes {
		want := f.Versions.RoutePredicates(cand.Raw.Servers[0].Locations[i].Match)
		if _, ok := versionid.Parse(route.CanonicalPredicates); !ok || route.CanonicalPredicates != want || seen[want] {
			t.Fatalf("route %d identity is not a distinct keyed declaration", i)
		}
		seen[want] = true
		if projection.WAFEffective.ServingRoutes[i].CanonicalPredicates != want {
			t.Fatalf("route %d editable and serving identities disagree", i)
		}
	}
	for _, ev := range events.Events {
		if ev.StalePolicy || ev.Route.CanonicalPredicates != projection.WAFRoutes[ev.Route.MatchOrdinal].CanonicalPredicates {
			t.Fatalf("event for ordinal %d does not bind to its editable declaration", ev.Route.MatchOrdinal)
		}
	}
	// Restore providers only for a new preview candidate, which legitimately
	// resolves its own immutable inputs through the existing lifecycle owner.
	t.Setenv("JUL_WAF_SNAPSHOT_KEY", envSecret)
	if err := os.WriteFile(secretPath, []byte(fileSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("console handoff and preview", func(t *testing.T) {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("Console handoff requires Node; backend identity assertions ran above")
		}
		payload, err := json.Marshal(map[string]any{"security": projection, "events": events.Events})
		if err != nil {
			t.Fatal(err)
		}
		// The deadline only guards against a hung Node process. Node's start-up
		// with type stripping can take well over 15 s on a contended Windows
		// runner, so it is not a latency assertion.
		const handoffTimeout = 2 * time.Minute
		ctx, cancel := context.WithTimeout(context.Background(), handoffTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, node, "--experimental-strip-types", "--input-type=module", "-e", wafSnapshotConsoleHandoff)
		cmd.WaitDelay = 5 * time.Second
		cmd.Stdin = bytes.NewReader(payload)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		patches, err := cmd.Output()
		if ctx.Err() != nil {
			t.Fatalf("actual Console handoff timed out after %s: %v: %s", handoffTimeout, err, stderr.String())
		}
		if err != nil {
			t.Fatalf("actual Console handoff failed: %v: %s", err, stderr.String())
		}
		var bodies []json.RawMessage
		if err := json.Unmarshal(patches, &bodies); err != nil || len(bodies) != 4 {
			t.Fatalf("invalid Console patch output: %v", err)
		}
		if status, _ := call(http.MethodPost, "/api/config/patch/preview", bodies[0]); status != http.StatusForbidden {
			t.Fatalf("operator without config:raw preview status=%d, want 403", status)
		}
		for _, body := range bodies {
			status, out := call(http.MethodPost, "/api/config/patch/preview", body, adminToken)
			if status != http.StatusOK || !bytes.Contains(out, []byte(`"valid":true`)) {
				t.Fatalf("Console patch preview failed: %d %s", status, out)
			}
		}
		// A later persisted reorder leaves the old generation serving. The
		// already-created patch must now fail CAS, never silently change siblings.
		staged, err := cand.Raw.Clone()
		if err != nil {
			t.Fatal(err)
		}
		locs := staged.Servers[0].Locations
		locs[0], locs[1] = locs[1], locs[0]
		stagedBytes, err := config.Marshal(staged)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, stagedBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		status, out := call(http.MethodPost, "/api/config/patch/preview", bodies[0], adminToken)
		if status != http.StatusConflict {
			t.Fatalf("stale Console patch escaped CAS: %d %s", status, out)
		}
		status, out = call(http.MethodGet, "/api/security", nil)
		var changed admin.SecurityProjection
		if status != http.StatusOK || json.Unmarshal(out, &changed) != nil || changed.BaseVersion == projection.BaseVersion || changed.WAFRoutes[0].CanonicalPredicates != projection.WAFRoutes[1].CanonicalPredicates {
			t.Fatal("staged projection did not move selectors and version together")
		}
	})
}

// Imports the actual production Console helper; only UI-independent type
// annotations are stripped by Node. No translated copy of its matching logic.
const wafSnapshotConsoleHandoff = `
import {readFileSync} from 'node:fs';
import {matchLocationWAFForEvent} from '../admin/ui/src/lib/wafEffective.ts';
const {security,events} = JSON.parse(readFileSync(0,'utf8'));
const patches = events.map(ev => {
  const result = matchLocationWAFForEvent(ev, security.location_wafs ?? [], security);
  if (result.kind !== 'matched' || result.target.match_ordinal !== ev.route.match_ordinal)
    throw new Error('current secret-backed route was not matched: '+JSON.stringify(result));
  const r = result.target;
  const staged = {...security,base_version:'changed-after-event'};
  if (matchLocationWAFForEvent(ev,security.location_wafs ?? [],staged).kind !== 'rejected')
    throw new Error('staged revision was not rejected');
  const changed = structuredClone(security);
  changed.waf_routes[r.match_ordinal].canonical_predicates += 'changed';
  if (matchLocationWAFForEvent(ev,security.location_wafs ?? [],changed).kind !== 'rejected')
    throw new Error('changed predicate was not rejected');
  return {base_version:security.base_version,ops:[{
    op:'location_waf_set',listen:r.listen,server_names:r.server_names ?? [],
    match_type:r.match_type,path:r.path,match_ordinal:r.match_ordinal,
    selector_version:r.selector_version,
    waf:{enabled:true,mode:r.mode,crs_enabled:r.crs_enabled,inline_rules:r.inline_rules,
      exceptions:[{id:'snapshot-tune',rule_id:111421,scope:'narrow_target',target:'ARGS:bad'}]}
  }]};
});
process.stdout.write(JSON.stringify(patches));
`

func TestDeclaredWAFRouteMatchEmbeddingFallback(t *testing.T) {
	m := config.MatchConfig{Methods: []string{"POST"}}
	for _, raw := range []*config.Config{nil, {}, {Servers: []config.ServerConfig{{}}}} {
		if got := declaredWAFRouteMatch(raw, 0, 0, m); fmt.Sprint(got.Methods) != "[POST]" {
			t.Fatalf("embedding fallback changed match: %+v", got)
		}
	}
}
