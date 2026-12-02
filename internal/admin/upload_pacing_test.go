// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
)

func uploadPacingDiffHas(d ConfigDiff, code string) bool {
	for _, e := range d.Explanations {
		if e.Code == code {
			return true
		}
	}
	return false
}

func TestUploadPacingPatchProjectionAndPreview(t *testing.T) {
	base := issue80BaseConfig()
	set := patchRequest{Op: "upload_pacing_set", UploadPacing: &uploadPacingPatch{
		Enabled: ptr(true), RateBytesPerSecond: ptr(int64(1 << 20)), BurstBytes: ptr(int64(65536)),
		MaxUploadDuration: ptr("3h"),
	}}
	methods := []string{"PUT", "POST"}
	route := patchRequest{Op: "location_set_upload_pacing_methods", ServerIndex: ptr(0), LocationIndex: ptr(0), UploadPacingMethods: &methods}
	result, err := executePatchBatch(context.Background(), patchBatchBaseline{Config: base, Effective: base}, "", []patchRequest{set})
	if err != nil || !result.Valid {
		t.Fatalf("policy preview: %+v %v", result, err)
	}
	cand := result.CandidateConfig
	if _, err := applyPatch(cand, route); err != nil {
		t.Fatal(err)
	}
	if got := projectUploadPacing(cand); !got.Enabled || got.MaxUploadDuration != "3h0m0s" || got.AdmissionTimeout != "250ms" {
		t.Fatalf("projection = %+v", got)
	}
	if got := projectRoutes(cand)[0].Locations[0].UploadPacingMethods; strings.Join(got, ",") != "PUT,POST" {
		t.Fatalf("route projection = %v", got)
	}
	if uploadPacingRouteCount(cand) != 1 {
		t.Fatal("status route count missed the opted-in route")
	}

	d := diffConfigs(base, cand)
	warnings := strings.Join(d.Warnings, " ")
	if !strings.Contains(warnings, uploadPacingEnableTransitionWarning) || strings.Contains(warnings, pacingEnableTransitionWarning) {
		t.Fatalf("enable preview warnings = %s", warnings)
	}
	if !uploadPacingDiffHas(d, "upload_pacing.sizing") || !uploadPacingDiffHas(d, "upload_pacing.accounting") {
		t.Fatalf("enable preview explanations = %+v", d.Explanations)
	}

	tuned := cloneConfigForTest(t, cand)
	tuned.UploadPacing.RateBytesPerSecond = 2 << 20
	d = diffConfigs(cand, tuned)
	if strings.Contains(strings.Join(d.Warnings, " "), "upload") || !uploadPacingDiffHas(d, "upload_pacing.live_tuning") {
		t.Fatalf("tuning preview = %+v %+v", d.Warnings, d.Explanations)
	}
	// An upload-only rate edit is not download tuning, even with download
	// pacing enabled on both sides.
	withDownload := cloneConfigForTest(t, cand)
	withDownload.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: 65536}
	tunedUpload := cloneConfigForTest(t, withDownload)
	tunedUpload.UploadPacing.RateBytesPerSecond = 2 << 20
	if d := diffConfigs(withDownload, tunedUpload); uploadPacingDiffHas(d, "download_pacing.live_tuning") || !uploadPacingDiffHas(d, "upload_pacing.live_tuning") {
		t.Fatalf("upload-only rate preview = %+v", d.Explanations)
	}
	// A timeout edit rebuilds handlers, so it previews the scoped fence.
	timeout := cloneConfigForTest(t, cand)
	timeout.UploadPacing.MaxUploadDuration = config.Duration(4 * time.Hour)
	if d := diffConfigs(cand, timeout); !strings.Contains(strings.Join(d.Warnings, " "), uploadPacingChangeTransitionWarning) {
		t.Fatalf("timeout preview warnings = %v", d.Warnings)
	}

	dormant := cloneConfigForTest(t, base)
	dormant.Servers[0].Locations[0].UploadPacingMethods = []string{"PATCH"}
	if d := diffConfigs(base, dormant); strings.Contains(strings.Join(d.Warnings, " "), "upload") {
		t.Fatalf("dormant opt-in warned: %v", d.Warnings)
	}

	cleared := []string{}
	if _, err := applyPatch(cand, patchRequest{Op: route.Op, ServerIndex: ptr(0), LocationIndex: ptr(0), UploadPacingMethods: &cleared}); err != nil ||
		cand.Servers[0].Locations[0].UploadPacingMethods != nil {
		t.Fatalf("[] did not clear methods: %v %v", cand.Servers[0].Locations[0].UploadPacingMethods, err)
	}
	before := *cand.UploadPacing
	for _, invalid := range []patchRequest{
		{Op: set.Op},
		{Op: set.Op, UploadPacing: &uploadPacingPatch{AdmissionTimeout: ptr("6s")}},
		{Op: set.Op, UploadPacing: &uploadPacingPatch{ReadStallTimeout: ptr("soon")}},
		{Op: route.Op, ServerIndex: ptr(0), LocationIndex: ptr(0)},
		{Op: route.Op, ServerIndex: ptr(0), LocationIndex: ptr(0), UploadPacingMethods: &[]string{"GET"}},
		{Op: route.Op, ServerIndex: ptr(0), LocationIndex: ptr(0), UploadPacingMethods: &[]string{"PUT", "PUT"}},
	} {
		if _, err := applyPatch(cand, invalid); err == nil {
			t.Fatalf("accepted invalid patch %+v", invalid)
		}
	}
	if *cand.UploadPacing != before {
		t.Fatalf("rejected patch changed config: %+v", cand.UploadPacing)
	}
	if _, err := applyPatch(cand, patchRequest{Op: set.Op, UploadPacing: &uploadPacingPatch{MaxUploadDuration: ptr("")}}); err != nil ||
		cand.UploadPacing.MaxUploadDuration != 0 {
		t.Fatalf("empty duration did not restore the default: %v", err)
	}
}

func cloneConfigForTest(t *testing.T, c *config.Config) *config.Config {
	t.Helper()
	raw, err := config.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	out, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
