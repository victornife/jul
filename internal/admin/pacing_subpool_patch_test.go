// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestPacingPreviewIncludesAllRoutesInExpandableGroups(t *testing.T) {
	c := pacingSubpoolAdminConfig()
	c.DownloadPacing.Enabled = true
	for i := range 24 {
		c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: fmt.Sprintf("/route-%02d", i)},
			ProxyPass: "http://127.0.0.1:9001",
		})
	}
	diff := &ConfigDiff{}
	explainPacingSchedulingScope(diff, c, c, "download", true)
	entry := diff.Explanations[0]
	if strings.Contains(entry.Message, "/route-23") || !strings.Contains(entry.Message, "more") {
		t.Fatalf("unexpected compact preview: %s", entry.Message)
	}
	for _, group := range entry.RouteGroups {
		if group.Label == "After: Eligible direct-global routes" && len(group.Routes) >= 24 &&
			strings.Contains(group.Routes[len(group.Routes)-1], "/route-23") {
			return
		}
	}
	t.Fatalf("preview omitted routes outside its summary: %+v", entry.RouteGroups)
}

func TestPacingPreviewDisableKeepsSavedRoutesOutsideActiveScheduling(t *testing.T) {
	for _, direction := range []string{"download", "upload"} {
		t.Run(direction, func(t *testing.T) {
			on, off := pacingSubpoolAdminConfig(), pacingSubpoolAdminConfig()
			for _, c := range []*config.Config{on, off} {
				c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
					Match:     config.MatchConfig{Type: "exact", Path: "/direct"},
					ProxyPass: "http://127.0.0.1:9001", UploadPacingMethods: []string{http.MethodPut},
				})
			}
			on.DownloadPacing.Enabled = direction == "download"
			on.UploadPacing.Enabled = direction == "upload"
			off.DownloadPacing.Enabled, off.UploadPacing.Enabled = false, false
			for _, tc := range []struct {
				before, after *config.Config
				active        string
			}{
				{on, off, "Before:"},
				{off, on, "After:"},
			} {
				var diff ConfigDiff
				setDownloadPacingTransitionWarnings(&diff, tc.before, tc.after)
				found := false
				for _, explanation := range diff.Explanations {
					if explanation.Code != direction+"_pacing.scheduling_scope" {
						continue
					}
					found = true
					before, after, _ := strings.Cut(explanation.Message, " After:")
					active, inactive := before, after
					if tc.active == "After:" {
						active, inactive = after, before
					}
					if !strings.Contains(active, "Named routes: :8080 prefix /api") ||
						!strings.Contains(active, "Eligible direct-global routes: :8080 exact /direct") ||
						!strings.Contains(inactive, "Named routes: none. Eligible direct-global routes: none.") ||
						!strings.Contains(inactive, "/api") || !strings.Contains(inactive, "/direct") {
						t.Fatal(explanation.Message)
					}
				}
				if !found {
					t.Fatalf("missing %s active scheduling explanation: %+v", tc.active, diff.Explanations)
				}
			}
		})
	}
}

func TestPacingPreviewListsMethodsForChangedBinding(t *testing.T) {
	for _, test := range []struct {
		direction, detail string
	}{
		{"download", "old [GET, POST] -> Global [GET, POST]"},
		{"upload", "uploads [PUT] -> Global [PUT]"},
	} {
		t.Run(test.direction, func(t *testing.T) {
			before, after := pacingSubpoolAdminConfig(), pacingSubpoolAdminConfig()
			for _, c := range []*config.Config{before, after} {
				c.DownloadPacing.Enabled = test.direction == "download"
				c.UploadPacing.Enabled = test.direction == "upload"
				c.Servers[0].Locations[0].Match = config.MatchConfig{Type: "exact", Path: "/bulk"}
			}
			if test.direction == "download" {
				after.Servers[0].Locations[0].DownloadPacingSubpool = ""
			} else {
				after.Servers[0].Locations[0].UploadPacingSubpool = ""
			}
			diff := diffConfigs(before, after)
			for _, entry := range diff.Modifications {
				if entry.Kind == test.direction+"_pacing" && strings.Contains(entry.Detail, "/bulk") &&
					strings.HasSuffix(entry.Detail, test.detail) {
					return
				}
			}
			t.Fatalf("preview omitted route and eligible methods: %+v", diff.Modifications)
		})
	}
}

func TestPacingPreviewShowsPermanentMethodRestrictions(t *testing.T) {
	for _, test := range []struct {
		name             string
		methods          []string
		before, excluded string
	}{
		{name: "unrestricted", before: "all methods", excluded: "other methods"},
		{name: "GET also allows HEAD", methods: []string{"GET", "PUT"}, before: "GET, PUT, HEAD", excluded: "GET, HEAD"},
	} {
		t.Run(test.name, func(t *testing.T) {
			before, after := pacingSubpoolAdminConfig(), pacingSubpoolAdminConfig()
			before.UploadPacing.Enabled, after.UploadPacing.Enabled = true, true
			for _, cfg := range []*config.Config{before, after} {
				cfg.Servers[0].Locations[0].Match.Methods = test.methods
			}
			before.Servers[0].Locations[0].UploadPacingSubpool = ""
			diff := diffConfigs(before, after)
			for _, item := range diff.Explanations {
				if item.Code == "pacing.route_methods" &&
					strings.Contains(item.Message, test.before+" -> PUT") &&
					strings.Contains(item.NextAction, test.excluded+" can receive 405") {
					return
				}
			}
			t.Fatalf("preview omitted the permanent method restriction: %+v", diff.Explanations)
		})
	}
}

func pacingSubpoolAdminConfig() *config.Config {
	c := issue80BaseConfig()
	c.DownloadPacing = &config.DownloadPacingConfig{
		RateBytesPerSecond: 1000,
		BurstBytes:         65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"old": {RateBytesPerSecond: 500, BurstBytes: 65536, ReservedRateBytesPerSecond: 100},
		},
	}
	c.UploadPacing = &config.UploadPacingConfig{
		RateBytesPerSecond: 1000,
		BurstBytes:         65536,
		Subpools: map[string]config.PacingSubpoolConfig{
			"uploads": {RateBytesPerSecond: 500, BurstBytes: 65536},
		},
	}
	loc := &c.Servers[0].Locations[0]
	loc.DownloadPacingPost = true
	loc.DownloadPacingSubpool = "old"
	loc.UploadPacingMethods = []string{"PUT"}
	loc.UploadPacingSubpool = "uploads"
	return c
}

func TestPacingSubpoolSparsePatchPreservesOmittedFields(t *testing.T) {
	c := pacingSubpoolAdminConfig()
	summary, err := applyPatch(c, patchRequest{
		Op:          "download_pacing_subpool_set",
		SubpoolName: "old",
		PacingSubpool: &pacingSubpoolPatch{
			ReservedRateBytesPerSecond: ptr(int64(200)),
		},
	})
	if err != nil || !strings.Contains(summary, "updated") {
		t.Fatalf("sparse subpool update = %q, %v", summary, err)
	}
	pool := c.DownloadPacing.Subpools["old"]
	if pool.RateBytesPerSecond != 500 || pool.BurstBytes != 65536 || pool.ReservedRateBytesPerSecond != 200 {
		t.Fatalf("omitted subpool fields were not preserved: %+v", pool)
	}

	if _, err := applyPatch(c, patchRequest{
		Op:             "download_pacing_set",
		DownloadPacing: &downloadPacingPatch{LendUnusedCapacity: ptr(false)},
	}); err != nil {
		t.Fatalf("sparse lending toggle: %v", err)
	}
	if c.DownloadPacing.RateBytesPerSecond != 1000 || c.DownloadPacing.BurstBytes != 65536 ||
		c.DownloadPacing.LendUnusedCapacity {
		t.Fatalf("directional patch lost prior fields or ignored explicit false: %+v", c.DownloadPacing)
	}

	if _, err := applyPatch(c, patchRequest{
		Op: "upload_pacing_set",
		UploadPacing: &uploadPacingPatch{
			LendUnusedCapacity: ptr(true),
		},
	}); err != nil {
		t.Fatalf("upload lending toggle: %v", err)
	}
	if !c.UploadPacing.LendUnusedCapacity || c.UploadPacing.RateBytesPerSecond != 1000 {
		t.Fatalf("upload sparse patch lost prior fields: %+v", c.UploadPacing)
	}
	if _, err := applyPatch(c, patchRequest{
		Op:          "upload_pacing_subpool_set",
		SubpoolName: "uploads",
		PacingSubpool: &pacingSubpoolPatch{
			ReservedRateBytesPerSecond: ptr(int64(150)),
		},
	}); err != nil {
		t.Fatalf("sparse upload subpool update: %v", err)
	}
	uploadPool := c.UploadPacing.Subpools["uploads"]
	if uploadPool.RateBytesPerSecond != 500 || uploadPool.BurstBytes != 65536 ||
		uploadPool.ReservedRateBytesPerSecond != 150 {
		t.Fatalf("upload omitted subpool fields were not preserved: %+v", uploadPool)
	}

	target := patchRequest{Listen: ":8080", MatchType: "prefix", Path: "/api"}
	if _, err := applyPatch(c, patchRequest{Op: "location_clear_upload_pacing_subpool", Listen: target.Listen, MatchType: target.MatchType, Path: target.Path}); err != nil {
		t.Fatalf("clear upload subpool binding: %v", err)
	}
	if _, err := applyPatch(c, patchRequest{Op: "location_set_upload_pacing_subpool", Listen: target.Listen, MatchType: target.MatchType, Path: target.Path, SubpoolName: "uploads"}); err != nil {
		t.Fatalf("set upload subpool binding: %v", err)
	}
	if c.Servers[0].Locations[0].UploadPacingSubpool != "uploads" {
		t.Fatal("upload subpool binding did not round-trip through typed operations")
	}
}

func TestPacingSubpoolRejectsUnsafeSparseChangesWithoutMutation(t *testing.T) {
	for _, direction := range []string{"download", "upload"} {
		t.Run(direction, func(t *testing.T) {
			update, remove := direction+"_pacing_subpool_set", direction+"_pacing_subpool_remove"
			configured := pacingSubpoolAdminConfig()
			pool := "uploads"
			if direction == "download" {
				pool = "old"
			}
			pools := configured.UploadPacing.Subpools
			if direction == "download" {
				pools = configured.DownloadPacing.Subpools
			}
			pools["existing"] = pools[pool]
			rename := direction + "_pacing_subpool_rename"
			before, err := config.Marshal(configured)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				req  patchRequest
				want string
			}{
				{patchRequest{Op: update}, "subpool_name is required"},
				{patchRequest{Op: update, SubpoolName: pool}, "at least one subpool field"},
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{RateBytesPerSecond: ptr(int64(-1))}}, "rate_bytes_per_second must be between"},
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{BurstBytes: ptr(int64(-1))}}, "burst_bytes must be between"},
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{ReservedRateBytesPerSecond: ptr(int64(-1))}}, "reserved_rate_bytes_per_second must be between"},
				{patchRequest{Op: remove}, "subpool_name is required"},
				{patchRequest{Op: remove, SubpoolName: "missing"}, "does not exist"},
				{patchRequest{Op: rename, SubpoolName: pool, NewSubpoolName: "not a pool"}, "distinct valid pool names"},
				{patchRequest{Op: rename, SubpoolName: pool, NewSubpoolName: pool}, "distinct valid pool names"},
				{patchRequest{Op: rename, SubpoolName: "missing", NewSubpoolName: "new"}, "does not exist"},
				{patchRequest{Op: rename, SubpoolName: pool, NewSubpoolName: "existing"}, "already exists"},
			} {
				if _, err := applyPatch(configured, tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: got %v, want %q", tc.req.Op, err, tc.want)
				}
			}
			after, err := config.Marshal(configured)
			if err != nil || string(after) != string(before) {
				t.Fatalf("invalid operations changed configuration: %v", err)
			}
			unconfigured := issue80BaseConfig()
			for _, req := range []patchRequest{
				{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{RateBytesPerSecond: ptr(int64(1))}},
				{Op: remove, SubpoolName: pool},
			} {
				if _, err := applyPatch(unconfigured, req); err == nil || !strings.Contains(err.Error(), direction+"_pacing policy") {
					t.Errorf("%s created an implicit parent: %v", req.Op, err)
				}
			}
		})
	}
}

func TestPacingSubpoolBatchValidatesCombinedUploadLimits(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.UploadPacing.Enabled = true
	base.UploadPacing.RateBytesPerSecond = 1_000_000
	base.UploadPacing.BurstBytes = 131072
	base.UploadPacing.Subpools["uploads"] = config.PacingSubpoolConfig{RateBytesPerSecond: 1_000_000, BurstBytes: 131072}
	parent := patchRequest{Op: "upload_pacing_set", UploadPacing: &uploadPacingPatch{
		RateBytesPerSecond: ptr(int64(2_000_000)), BurstBytes: ptr(int64(65536)),
	}}
	child := patchRequest{Op: "upload_pacing_subpool_set", SubpoolName: "uploads", PacingSubpool: &pacingSubpoolPatch{
		RateBytesPerSecond: ptr(int64(2_000_000)), BurstBytes: ptr(int64(65536)),
	}}
	baseline := patchBatchBaseline{Config: base, Live: lifecycle.Live{BoundHTTPAddrs: []string{}}}
	for _, ops := range [][]patchRequest{{parent, child}, {child, parent}} {
		result, err := executePatchBatch(context.Background(), baseline, "", ops)
		if err != nil || !result.Valid {
			t.Fatalf("valid atomic limits rejected in %s order: valid=%t err=%v", ops[0].Op, result.Valid, err)
		}
		policy := result.CandidateConfig.UploadPacing
		if got := policy.Subpools["uploads"]; got.RateBytesPerSecond != policy.RateBytesPerSecond || got.BurstBytes != policy.BurstBytes {
			t.Fatalf("completed parent and child differ: %+v", policy)
		}
		invalid, err := executePatchBatch(context.Background(), baseline, "", ops[:1])
		if err != nil || invalid.Valid {
			t.Fatalf("intermediate %s must fail candidate validation: valid=%t err=%v", ops[0].Op, invalid.Valid, err)
		}
		t.Run(ops[0].Op+" first via HTTP", func(t *testing.T) {
			s, path := v2WriteServer(t)
			raw, err := config.Marshal(base)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			do := func(endpoint string, request patchApplyRequest) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				rec := httptest.NewRecorder()
				s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: status %d: %s", endpoint, rec.Code, rec.Body)
				}
				return rec
			}
			request := patchApplyRequest{Ops: ops}
			rec := do("/api/config/patch/preview", request)
			var preview patchPreviewResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			if !preview.Valid || preview.BaseVersion == "" {
				t.Fatalf("invalid preview: %s", rec.Body)
			}
			request.BaseVersion = preview.BaseVersion
			rec = do("/api/config/patch/apply", request)
			var applied ConfigApplyResult
			if err := json.Unmarshal(rec.Body.Bytes(), &applied); err != nil || !applied.OK {
				t.Fatalf("apply did not succeed: %s (%v)", rec.Body, err)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Parse(saved)
			if err != nil {
				t.Fatal(err)
			}
			policy := cfg.UploadPacing
			pool := policy.Subpools["uploads"]
			if policy.RateBytesPerSecond != 2_000_000 || policy.BurstBytes != 65536 ||
				pool.RateBytesPerSecond != 2_000_000 || pool.BurstBytes != 65536 {
				t.Fatalf("apply persisted different parent or child limits: %+v", policy)
			}
		})
	}
}

func TestCompactPacingSubpoolRenameUpdatesEveryBinding(t *testing.T) {
	for _, direction := range []string{"download", "upload"} {
		t.Run(direction, func(t *testing.T) {
			base := pacingSubpoolAdminConfig()
			srv := &base.Servers[0]
			template := srv.Locations[0]
			srv.Locations = make([]config.LocationConfig, 500)
			for i := range srv.Locations {
				srv.Locations[i] = template
				srv.Locations[i].Match = config.MatchConfig{Type: "exact", Path: fmt.Sprintf("/transfer/%04d", i)}
			}
			old := "uploads"
			if direction == "download" {
				old = "old"
				base.DownloadPacing.Enabled = true
			} else {
				base.UploadPacing.Enabled = true
			}
			raw, err := config.Marshal(base)
			if err != nil {
				t.Fatal(err)
			}
			version := configVersion(raw)
			op := patchRequest{Op: direction + "_pacing_subpool_rename", SubpoolName: old, NewSubpoolName: "replacement"}
			body, err := json.Marshal(patchApplyRequest{BaseVersion: version, Ops: []patchRequest{op}})
			if err != nil {
				t.Fatal(err)
			}
			req, err := decodePatchBatch(httptest.NewRequest(http.MethodPost, "/api/v1/config/patch", bytes.NewReader(body)))
			if err != nil || len(body) >= 1024 {
				t.Fatalf("rename did not fit a compact request: bytes=%d error=%v", len(body), err)
			}
			baseline := patchBatchBaseline{Config: base, Version: version}
			for _, stale := range []string{"", "stale"} {
				_, err := executePatchBatch(t.Context(), baseline, stale, req.Ops)
				var conflict *patchVersionConflictError
				if !errors.As(err, &conflict) {
					t.Fatalf("unsafe revision %q did not conflict: %v", stale, err)
				}
			}
			out, err := executePatchBatch(t.Context(), baseline, req.BaseVersion, req.Ops)
			if err != nil || !out.Valid {
				t.Fatalf("rename rejected: valid=%v error=%v validation=%v", out.Valid, err, out.ValidationErrors)
			}
			beforePools, afterPools := base.UploadPacing.Subpools, out.CandidateConfig.UploadPacing.Subpools
			wantDownload, wantUpload := "old", "replacement"
			if direction == "download" {
				beforePools, afterPools = base.DownloadPacing.Subpools, out.CandidateConfig.DownloadPacing.Subpools
				wantDownload, wantUpload = "replacement", "uploads"
			}
			if len(afterPools) != 1 || afterPools["replacement"] != beforePools[old] {
				t.Fatalf("rename lost pool policy: %v", afterPools)
			}
			for i, loc := range out.CandidateConfig.Servers[0].Locations {
				if loc.DownloadPacingSubpool != wantDownload || loc.UploadPacingSubpool != wantUpload ||
					loc.Match.Path != srv.Locations[i].Match.Path {
					t.Fatalf("route %d changed incorrectly: %+v", i, loc)
				}
			}
			after, err := config.Marshal(base)
			if err != nil || !bytes.Equal(raw, after) {
				t.Fatalf("rename mutated the source baseline: %v", err)
			}
		})
	}
}

func TestPacingSubpoolBatchRenameRebindAndDeleteIsAtomic(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	if err := config.Validate(base); err != nil {
		t.Fatalf("invalid test baseline: %v", err)
	}
	ops := []patchRequest{
		{
			Op:          "download_pacing_subpool_set",
			SubpoolName: "new",
			PacingSubpool: &pacingSubpoolPatch{
				RateBytesPerSecond:         ptr(int64(500)),
				BurstBytes:                 ptr(int64(65536)),
				ReservedRateBytesPerSecond: ptr(int64(100)),
			},
		},
		{
			Op:     "location_set_download_pacing_subpool",
			Listen: ":8080", MatchType: "prefix", Path: "/api",
			SubpoolName: "new",
		},
		{Op: "download_pacing_subpool_remove", SubpoolName: "old"},
	}
	result, err := executePatchBatch(context.Background(), patchBatchBaseline{
		Config: base,
		Live:   lifecycle.Live{BoundHTTPAddrs: []string{}},
	}, "", ops)
	if err != nil {
		t.Fatalf("atomic rename batch rejected: %v", err)
	}
	if !result.Valid || len(result.CandidateConfig.DownloadPacing.Subpools) != 1 ||
		result.CandidateConfig.DownloadPacing.Subpools["new"].ReservedRateBytesPerSecond != 100 ||
		result.CandidateConfig.Servers[0].Locations[0].DownloadPacingSubpool != "new" {
		t.Fatalf("rename candidate is inconsistent: valid=%t config=%+v", result.Valid, result.CandidateConfig.DownloadPacing)
	}
	paths := make(map[string]bool)
	for _, change := range result.Lifecycle.Changes {
		if change.Subsystem == lifecycle.SubDownloadPacing {
			paths[change.Path] = true
		}
	}
	for _, path := range []string{
		"download_pacing.subpools.*.rate_bytes_per_second",
		"download_pacing.subpools.*.reserved_rate_bytes_per_second",
		"servers.*.locations.*.download_pacing_subpool",
	} {
		if !paths[path] {
			t.Errorf("Preview lifecycle omitted %s: %+v", path, result.Lifecycle.Changes)
		}
	}

	before, _ := config.Marshal(base)
	invalidDelete, err := executePatchBatch(context.Background(), patchBatchBaseline{
		Config: base,
		Live:   lifecycle.Live{BoundHTTPAddrs: []string{}},
	}, "", []patchRequest{{Op: "download_pacing_subpool_remove", SubpoolName: "old"}})
	if err != nil {
		t.Fatalf("referenced pool deletion should be reported as candidate validation: %v", err)
	}
	if invalidDelete.Valid || len(invalidDelete.ValidationErrors) == 0 {
		t.Fatalf("referenced pool deletion was not rejected by candidate validation: %+v", invalidDelete.ValidationErrors)
	}
	after, _ := config.Marshal(base)
	if string(before) != string(after) {
		t.Fatal("rejected batch mutated the authoritative baseline")
	}
}

func TestPacingBindingRejectsConflictingRouteSelectors(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.Servers[0].Locations = append(base.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/other"}, ProxyPass: "http://127.0.0.1:9001",
		DownloadPacingSubpool: "old",
	})
	op := patchRequest{
		Op:     "location_clear_download_pacing_subpool",
		Listen: ":8080", MatchType: "prefix", Path: "/api",
		ServerIndex: ptr(0), LocationIndex: ptr(1),
	}
	_, _, err := resolveLocationMutationTarget(base, op)
	if err == nil || !strings.Contains(err.Error(), "identify different routes") {
		t.Fatalf("conflicting route selectors were not rejected: %v", err)
	}
	if got := resolvePatchOpAuditIdentity(base, op); got != (routeAuditIdentity{}) {
		t.Fatalf("rejected selector produced an audit identity: %+v", got)
	}
	op.LocationIndex = ptr(0)
	if got := resolvePatchOpAuditIdentity(base, op); !strings.Contains(got.Selector, "path=/api") {
		t.Fatalf("matching selectors did not identify the mutated route: %+v", got)
	}
}

func TestPacingPreviewWarnsAboutRetiringCandidateNames(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.DownloadPacing.Enabled = true
	base.UploadPacing.Enabled = true
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return base, nil },
		PacingRetiringPools: func(direction string) []string {
			if direction == "download" {
				return []string{"retiring", "unrelated"}
			}
			return []string{"uploads"}
		},
	})
	raw, err := config.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(patchApplyRequest{
		BaseVersion: configVersion(raw), Ops: []patchRequest{{
			Op: "download_pacing_subpool_set", SubpoolName: "retiring",
			PacingSubpool: &pacingSubpoolPatch{RateBytesPerSecond: ptr(int64(500)), BurstBytes: ptr(int64(65536))},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/config/patch/preview", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", rec.Code, rec.Body)
	}
	var preview patchPreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(preview.Diff.Warnings, "\n")
	for _, want := range []string{`download pacing pool "retiring"`, `upload pacing pool "uploads"`, "Refresh this preview before retrying"} {
		if !strings.Contains(warnings, want) {
			t.Fatalf("Preview omitted %q: %s", want, warnings)
		}
	}
	if strings.Contains(warnings, "unrelated") {
		t.Fatalf("Preview disclosed a pool unrelated to the change: %s", warnings)
	}
}

func TestStructuredUploadPoolTunePreviewWarnsAboutOversubscriptionAndFallbackFence(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.DownloadPacing.Enabled, base.UploadPacing.Enabled = true, true
	base.DownloadPacing.Subpools = nil
	base.Servers[0].Locations[0].DownloadPacingSubpool = ""
	base.UploadPacing.Subpools["exports"] = config.PacingSubpoolConfig{RateBytesPerSecond: 750, BurstBytes: 65536}
	current, err := config.NewCandidateContext(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executePatchBatch(t.Context(), patchBatchBaseline{Config: base, Effective: current.Effective}, "", []patchRequest{{
		Op: "upload_pacing_subpool_set", SubpoolName: "uploads",
		PacingSubpool: &pacingSubpoolPatch{RateBytesPerSecond: ptr(int64(750))},
	}})
	if err != nil || !out.Valid {
		t.Fatalf("valid oversubscribed tune failed: %+v, %v", out.ValidationErrors, err)
	}
	want := map[string]string{
		"pacing.subpool_rates_oversubscribed":   "1500 bytes/s",
		"pacing.subpool_bursts_oversubscribed":  "131072 bytes",
		"download_pacing.tuning_fence_fallback": "unpaced routes",
	}
	for _, e := range out.Diff.Explanations {
		if text, ok := want[e.Code]; ok && e.Kind == "warning" && strings.Contains(e.Message+" "+e.NextAction, text) {
			delete(want, e.Code)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing conditional or oversubscription warnings: %v", want)
	}
}

func TestPacingLendingPreviewSeparatesSchedulingFromFences(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.DownloadPacing.Enabled = true
	base.DownloadPacing.Subpools["old"] = config.PacingSubpoolConfig{
		RateBytesPerSecond: 1000, BurstBytes: 65536, ReservedRateBytesPerSecond: 1000,
	}
	base.Servers[0].Locations = append(base.Servers[0].Locations,
		config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: "/direct", Methods: []string{"GET"}},
			ProxyPass: "http://127.0.0.1:9001",
		}, config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: "/interactive", Methods: []string{"PUT"}},
			ProxyPass: "http://127.0.0.1:9002",
		})
	current, err := config.NewCandidateContext(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: base, Effective: current.Effective}, "", []patchRequest{{
		Op: "download_pacing_set", DownloadPacing: &downloadPacingPatch{LendUnusedCapacity: ptr(true)},
	}})
	if err != nil || !out.Valid {
		t.Fatalf("lending Preview invalid: %+v, %v", out, err)
	}
	var scope, nextAction string
	for _, e := range out.Diff.Explanations {
		if e.Code == "download_pacing.fence_scope" {
			t.Errorf("lending-only Preview listed a publication fence: %q", e.Message)
		}
		if e.Code == "download_pacing.scheduling_scope" {
			scope = e.Message
			nextAction = e.NextAction
		}
	}
	for _, want := range []string{
		"Named routes: :8080 prefix /api [GET, POST] -> old",
		"Eligible direct-global routes: :8080 exact /direct [GET]",
		"Routes outside this pacing policy: :8080 exact /direct [HEAD]; :8080 exact /interactive; :8080 prefix /api [HEAD]",
	} {
		if !strings.Contains(scope, want) {
			t.Errorf("scheduling scope %q omits %q", scope, want)
		}
	}
	for _, want := range []string{"free parent grant slot for each idle protected source", "Both modes protect Global and every named pool", "leaves the active policy unchanged", "retry when the grants settle"} {
		if !strings.Contains(nextAction, want) {
			t.Errorf("scheduling guidance %q omits %q", nextAction, want)
		}
	}
	for _, warning := range out.Diff.Warnings {
		if strings.Contains(warning, "503") {
			t.Errorf("lending-only Preview predicted a route fence: %q", warning)
		}
	}
	assertPolicy := func(diff ConfigDiff, before, after string) {
		t.Helper()
		for _, explanation := range diff.Explanations {
			if explanation.Code != "download_pacing.pool_policy" {
				continue
			}
			oldPolicy, newPolicy, found := strings.Cut(explanation.Message, " After: ")
			if found && strings.HasPrefix(oldPolicy, "Before: ") && strings.Contains(oldPolicy, before) && strings.Contains(newPolicy, after) {
				return
			}
			t.Fatalf("unexpected before/after policy: %s", explanation.Message)
		}
		t.Fatal("missing pool policy comparison")
	}
	const dormant = "all saved reservations are dormant"
	const full = "0 bytes/s unreserved under full reservation demand"
	assertPolicy(out.Diff, dormant, full)
	var rollback ConfigDiff
	diffDownloadPacing(out.CandidateConfig, base, &rollback)
	assertPolicy(rollback, full, dormant)
}

func TestPacingNamedParentTunePreviewListsConditionalFence(t *testing.T) {
	for _, direction := range []string{"download", "upload"} {
		t.Run(direction, func(t *testing.T) {
			before := pacingSubpoolAdminConfig()
			before.DownloadPacing.Enabled, before.UploadPacing.Enabled = direction == "download", direction == "upload"
			before.Servers[0].Locations = append(before.Servers[0].Locations,
				config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/health"}, Return: 204})
			current, err := config.NewCandidateContext(t.Context(), before)
			if err != nil {
				t.Fatal(err)
			}
			patch := patchRequest{Op: direction + "_pacing_set"}
			methods := "GET, HEAD, POST"
			if direction == "download" {
				patch.DownloadPacing = &downloadPacingPatch{RateBytesPerSecond: ptr(int64(1001))}
			} else {
				patch.UploadPacing = &uploadPacingPatch{RateBytesPerSecond: ptr(int64(1001))}
				methods = "PUT"
			}
			out, err := executePatchBatch(t.Context(), patchBatchBaseline{Config: before, Effective: current.Effective}, "", []patchRequest{patch})
			if err != nil || !out.Valid {
				t.Fatalf("valid parent tuning failed: %+v, %v", out.ValidationErrors, err)
			}
			for _, e := range out.Diff.Explanations {
				if e.Code == direction+"_pacing.fence_scope" {
					if e.Kind != "warning" || !strings.Contains(e.Message, "/api ["+methods+"]") ||
						strings.Contains(e.Message, "/health") || !strings.Contains(e.NextAction, "If verification fails") {
						t.Fatalf("unexpected conditional fence: %+v", e)
					}
					return
				}
			}
			t.Fatal("missing conditional named parent fence")
		})
	}
}

func TestPacingDownloadTunePreviewListsFlatUploadFallbackFence(t *testing.T) {
	before := pacingSubpoolAdminConfig()
	before.DownloadPacing.Enabled, before.UploadPacing.Enabled = true, true
	before.UploadPacing.Subpools = nil
	before.Servers[0].Locations[0].UploadPacingSubpool = ""
	before.Servers[0].Locations[0].UploadPacingMethods = nil
	before.Servers[0].Locations = append(before.Servers[0].Locations,
		config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: "/ingest", Methods: []string{"PUT"}},
			ProxyPass: "http://127.0.0.1:9001", UploadPacingMethods: []string{"PUT"},
		}, config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/health"}, Return: 204})
	current, err := config.NewCandidateContext(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executePatchBatch(t.Context(), patchBatchBaseline{Config: before, Effective: current.Effective}, "", []patchRequest{{
		Op: "download_pacing_set", DownloadPacing: &downloadPacingPatch{RateBytesPerSecond: ptr(int64(1001))},
	}})
	if err != nil || !out.Valid {
		t.Fatalf("valid parent tuning failed: %+v, %v", out.ValidationErrors, err)
	}
	for _, e := range out.Diff.Explanations {
		if e.Code == "upload_pacing.fence_scope" {
			if !strings.Contains(e.Message, "/ingest [PUT]") || strings.Contains(e.Message, "/health") ||
				!strings.Contains(e.NextAction, "Admission stays open") || !strings.Contains(e.NextAction, "503") {
				t.Fatalf("unexpected flat upload fence: %+v", e)
			}
			return
		}
	}
	t.Fatal("missing conditional flat upload fence")
}

func TestPacingPreviewListsOnlyEligibleRoutesForUploadTimerFence(t *testing.T) {
	before := pacingSubpoolAdminConfig()
	before.UploadPacing.Enabled = true
	before.Servers[0].Locations = append(before.Servers[0].Locations,
		config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/other-upload"},
			ProxyPass: "http://127.0.0.1:9001", UploadPacingMethods: []string{"PUT"}},
		config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/health"}, Return: 204},
	)
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.UploadPacing.AdmissionTimeout += config.Duration(time.Second)
	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	var scope string
	for _, e := range diff.Explanations {
		switch e.Code {
		case "upload_pacing.scheduling_scope":
			t.Errorf("a timer edit was classified as a scheduling change: %+v", e)
		case "upload_pacing.fence_scope":
			scope = e.Message
		}
	}
	if !strings.Contains(scope, "Before:") || !strings.Contains(scope, "After:") ||
		!strings.Contains(scope, "/api [PUT]") || !strings.Contains(scope, "/other-upload [PUT]") ||
		strings.Contains(scope, "/health") {
		t.Fatalf("upload timer fence scope = %q", scope)
	}
}

func TestFlatDownloadEnablePreviewDoesNotClaimScopedFence(t *testing.T) {
	before := pacingSubpoolAdminConfig()
	before.DownloadPacing.Subpools = nil
	before.Servers[0].Locations[0].DownloadPacingSubpool = ""
	before.Servers[0].Locations = append(before.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/health"}, Return: 204,
	})
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.DownloadPacing.Enabled = true
	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	if !slices.Contains(diff.Warnings, pacingEnableTransitionWarning) ||
		slices.Contains(diff.Warnings, pacingChangeTransitionWarning) {
		t.Fatalf("flat enable warnings = %v", diff.Warnings)
	}
	for _, e := range diff.Explanations {
		if e.Code == "download_pacing.fence_scope" {
			t.Fatalf("flat enable misstated global fence scope: %q", e.Message)
		}
	}
}

func TestPacingPreviewDownloadFenceUsesWebSocketApplicationMethod(t *testing.T) {
	before := pacingSubpoolAdminConfig()
	before.DownloadPacing.Enabled = true
	for _, method := range []string{"GET", "CONNECT"} {
		before.Servers[0].Locations = append(before.Servers[0].Locations, config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: "/" + strings.ToLower(method), Methods: []string{method}},
			ProxyPass: "http://127.0.0.1:9001",
		})
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.DownloadPacing.RateBytesPerSecond++
	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	for _, e := range diff.Explanations {
		if e.Code == "download_pacing.fence_scope" {
			if strings.Count(e.Message, "/get [GET, HEAD, CONNECT (extended WebSocket only)]") != 2 ||
				strings.Contains(e.Message, "/connect") {
				t.Fatalf("download policy fence scope = %q", e.Message)
			}
			return
		}
	}
	t.Fatal("download policy edit did not describe a publication fence")
}

func TestPacingPreviewRebindFenceExcludesUnchangedGlobalRoute(t *testing.T) {
	before := pacingSubpoolAdminConfig()
	before.DownloadPacing.Enabled = true
	before.DownloadPacing.Subpools["other"] = before.DownloadPacing.Subpools["old"]
	before.Servers[0].Locations = append(before.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/other-route"}, ProxyPass: "http://127.0.0.1:9001",
	})
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].DownloadPacingSubpool = "other"
	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	for _, e := range diff.Explanations {
		if e.Code == "download_pacing.fence_scope" {
			if strings.Count(e.Message, "/api [GET, POST]") != 2 || strings.Contains(e.Message, "/other-route") {
				t.Fatalf("route rebind fence scope = %q", e.Message)
			}
			if !strings.Contains(e.NextAction, "reload_timeout") || !strings.Contains(e.NextAction, "keeps the old configuration") {
				t.Fatalf("route rebind omits the drain and timeout consequence: %q", e.NextAction)
			}
			return
		}
	}
	t.Fatal("route rebind did not describe a publication fence")
}

func TestPacingPreviewFirstNamedPoolWithLendingAlreadySaved(t *testing.T) {
	before, after := pacingSubpoolAdminConfig(), pacingSubpoolAdminConfig()
	for _, c := range []*config.Config{before, after} {
		c.DownloadPacing.Enabled, c.DownloadPacing.LendUnusedCapacity = true, true
		c.UploadPacing.Enabled, c.UploadPacing.LendUnusedCapacity = true, true
	}
	before.DownloadPacing.Subpools, before.UploadPacing.Subpools = nil, nil
	before.Servers[0].Locations[0].DownloadPacingSubpool = ""
	before.Servers[0].Locations[0].UploadPacingSubpool = ""

	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	for _, direction := range []string{"upload", "download"} {
		found := false
		for _, explanation := range diff.Explanations {
			if explanation.Code == direction+"_pacing.scheduling_scope" {
				found = strings.Contains(explanation.NextAction, "free parent grant slot for each idle protected source") &&
					strings.Contains(explanation.NextAction, "retry when the grants settle")
			}
		}

		if !found {
			t.Errorf("%s first-pool activation omitted the outstanding-grant bound: %+v", direction, diff.Explanations)
		}
	}
	diff = ConfigDiff{}
	setDownloadPacingTransitionWarnings(&diff, after, before)
	for _, direction := range []string{"upload", "download"} {
		found := false
		for _, explanation := range diff.Explanations {
			if explanation.Code == direction+"_pacing.scheduling_scope" {
				found = strings.Contains(explanation.Message, "After: Named routes: none") &&
					strings.Contains(explanation.Message, "Eligible direct-global routes:")
			}
		}
		if !found {
			t.Errorf("%s last-pool removal omitted flat scheduling scope: %+v", direction, diff.Explanations)
		}
	}
}

func TestPacingPreviewRenamingAHardCapPoolShowsGrantBound(t *testing.T) {
	before, after := pacingSubpoolAdminConfig(), pacingSubpoolAdminConfig()
	before.DownloadPacing.Enabled, after.DownloadPacing.Enabled = true, true
	after.DownloadPacing.Subpools["renamed"] = after.DownloadPacing.Subpools["old"]
	delete(after.DownloadPacing.Subpools, "old")
	after.Servers[0].Locations[0].DownloadPacingSubpool = "renamed"
	var diff ConfigDiff
	setDownloadPacingTransitionWarnings(&diff, before, after)
	for _, e := range diff.Explanations {
		if e.Code == "download_pacing.scheduling_scope" &&
			strings.Contains(e.NextAction, "Both modes protect Global and every named pool") {
			return
		}
	}
	t.Fatal("same-size replacement omitted the hard-cap grant bound")
}

func TestPacingSubpoolCandidateRejectsInvalidBinding(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	result, err := executePatchBatch(context.Background(), patchBatchBaseline{
		Config: base,
		Live:   lifecycle.Live{BoundHTTPAddrs: []string{}},
	}, "", []patchRequest{{
		Op:     "location_set_download_pacing_subpool",
		Listen: ":8080", MatchType: "prefix", Path: "/api",
		SubpoolName: "missing",
	}})
	if err != nil {
		t.Fatalf("invalid candidate execution error = %v", err)
	}
	if result.Valid {
		t.Fatal("candidate with an unknown subpool binding was marked valid")
	}
	if len(result.ValidationErrors) == 0 {
		t.Fatal("invalid subpool binding did not produce validation errors")
	}
}

func TestPacingSubpoolTrafficAndRouteProjections(t *testing.T) {
	c := pacingSubpoolAdminConfig()
	c.DownloadPacing.LendUnusedCapacity = true
	traffic := projectIssue81TrafficControls(c)
	if traffic.DownloadPacing.Subpools["old"].ReservedRateBytesPerSecond != 100 ||
		!traffic.DownloadPacing.LendUnusedCapacity ||
		traffic.UploadPacing.Subpools["uploads"].RateBytesPerSecond != 500 {
		t.Fatalf("traffic controls omitted pool policy: %+v %+v", traffic.DownloadPacing, traffic.UploadPacing)
	}

	route := projectRoutes(c)[0].Locations[0]
	if route.DownloadPacingSubpool != "old" || route.UploadPacingSubpool != "uploads" {
		t.Fatalf("route projection omitted bindings: %+v", route)
	}
}

func TestServingRoutePacingDoesNotUseStagedBindings(t *testing.T) {
	c := pacingSubpoolAdminConfig()
	c.DownloadPacing.Enabled = true
	c.UploadPacing.Enabled = true
	loc := &c.Servers[0].Locations[0]
	loc.DownloadPacingSubpool = ""
	loc.Match.Methods = []string{"PUT"}
	routes := projectRoutes(c)
	projectServingRoutePacing(routes, server.LiveSnapshot{RawConfig: c, EffectiveConfig: c})
	got := routes[0].Locations[0]
	if got.DownloadPacingServing == nil || got.DownloadPacingServing.Mode != "none" ||
		got.UploadPacingServing == nil || got.UploadPacingServing.Mode != "named" ||
		got.UploadPacingServing.Pool != "uploads" || strings.Join(got.UploadPacingServing.Methods, ",") != "PUT" {
		t.Fatalf("unexpected serving projection: download=%+v upload=%+v", got.DownloadPacingServing, got.UploadPacingServing)
	}
	staged := pacingSubpoolAdminConfig()
	stagedRoutes := projectRoutes(staged)
	projectServingRoutePacing(stagedRoutes, server.LiveSnapshot{RawConfig: c, EffectiveConfig: c})
	if got := stagedRoutes[0].Locations[0]; got.DownloadPacingServing != nil || got.UploadPacingServing != nil {
		t.Fatalf("staged routes were presented as serving: %+v", got)
	}
	loc.Match.Methods = []string{"GET"}
	loc.UploadPacingSubpool = ""
	routes = projectRoutes(c)
	projectServingRoutePacing(routes, server.LiveSnapshot{RawConfig: c, EffectiveConfig: c})
	if got := routes[0].Locations[0].DownloadPacingServing; got == nil || got.Mode != "global" || strings.Join(got.Methods, ",") != "GET" {
		t.Fatalf("expected global download pacing, got %+v", got)
	}
}

func TestPacingSubpoolStatusReportsConfiguredPolicy(t *testing.T) {
	rows := (&Server{}).runtimeStatus(pacingSubpoolAdminConfig())
	for _, name := range []string{"Download pacing", "Upload pacing"} {
		found := false
		for _, row := range rows {
			if row.Name == name {
				found = true
				if !strings.Contains(row.Detail, "1 configured hard-capped subpool") ||
					!strings.Contains(row.Detail, "1 route binding") ||
					!strings.Contains(row.Detail, "lend-unused-capacity=false") ||
					strings.Contains(row.Detail, "not runtime-enabled") {
					t.Fatalf("%s status omits or misstates pool policy: %q", name, row.Detail)
				}
			}
		}
		if !found {
			t.Fatalf("%s status row is missing", name)
		}
	}
}

func TestPacingSubpoolTypedPatchRequiresConfigWrite(t *testing.T) {
	spec := issue81Route(t, "/api/config/patch/preview")
	if spec.Permission != rbac.ConfigWrite {
		t.Fatalf("typed patch preview permission=%q, want config:write", spec.Permission)
	}
}
