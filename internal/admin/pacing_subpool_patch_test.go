// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
)

func TestPacingPreviewIncludesAllRoutesInExpandableGroups(t *testing.T) {
	c := pacingSubpoolAdminConfig()
	for i := range 24 {
		c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
			Match:     config.MatchConfig{Type: "exact", Path: fmt.Sprintf("/route-%02d", i)},
			ProxyPass: "http://127.0.0.1:9001",
		})
	}
	diff := &ConfigDiff{}
	explainPacingSchedulingScope(diff, c, c, "download", false, true)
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
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{RateBytesPerSecond: ptr(int64(1001))}}, "parent rate"},
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{BurstBytes: ptr(int64(65537))}}, "parent burst"},
				{patchRequest{Op: update, SubpoolName: pool, PacingSubpool: &pacingSubpoolPatch{ReservedRateBytesPerSecond: ptr(int64(501))}}, "subpool rate"},
				{patchRequest{Op: remove}, "subpool_name is required"},
				{patchRequest{Op: remove, SubpoolName: "missing"}, "does not exist"},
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

func TestPacingLendingPreviewSeparatesSchedulingFromFences(t *testing.T) {
	base := pacingSubpoolAdminConfig()
	base.DownloadPacing.Enabled = true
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
	var scope string
	for _, e := range out.Diff.Explanations {
		if e.Code == "download_pacing.scheduling_scope" {
			scope = e.Message
		}
	}
	for _, want := range []string{
		"Named routes: :8080 prefix /api [GET, HEAD, POST] -> old",
		"Eligible direct-global routes: :8080 exact /direct [GET, HEAD]",
		"Routes outside this pacing policy: :8080 exact /interactive",
	} {
		if !strings.Contains(scope, want) {
			t.Errorf("scheduling scope %q omits %q", scope, want)
		}
	}
	for _, warning := range out.Diff.Warnings {
		if strings.Contains(warning, "503") {
			t.Errorf("lending-only Preview predicted a route fence: %q", warning)
		}
	}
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
