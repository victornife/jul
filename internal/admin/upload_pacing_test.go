// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/server"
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
	// Managed preview mirrors publication. A global timer edit fences
	// opted-in uploads but, with download pacing enabled, only explains that
	// downloads stay open. Route overrides apply to new uploads: no fence.
	managed := func(before, after *config.Config) ConfigDiff {
		var d ConfigDiff
		setDownloadPacingTransitionWarnings(&d, before, after)
		return d
	}
	timeout := cloneConfigForTest(t, withDownload)
	timeout.UploadPacing.MaxUploadDuration = config.Duration(4 * time.Hour)
	if d := managed(withDownload, timeout); strings.Join(d.Warnings, " ") != uploadPacingChangeTransitionWarning ||
		uploadPacingDiffHas(d, "upload_pacing.override_change") || !uploadPacingDiffHas(d, "download_pacing.upload_only") {
		t.Fatalf("timeout preview = %v %+v", d.Warnings, d.Explanations)
	}
	override := cloneConfigForTest(t, withDownload)
	override.Servers[0].Locations[0].UploadMaxDuration = config.Duration(6 * time.Hour)
	if d := managed(withDownload, override); len(d.Warnings) != 0 || !uploadPacingDiffHas(d, "upload_pacing.override_change") {
		t.Fatalf("override preview = %v %+v", d.Warnings, d.Explanations)
	}
	// An opt-in edit still fences uploads but leaves downloads open.
	optIn := cloneConfigForTest(t, withDownload)
	optIn.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT", "PATCH"}
	if d := managed(withDownload, optIn); strings.Join(d.Warnings, " ") != uploadPacingChangeTransitionWarning ||
		!uploadPacingDiffHas(d, "download_pacing.upload_only") {
		t.Fatalf("opt-in preview = %v", d.Warnings)
	}
	uploadPool := cloneConfigForTest(t, withDownload)
	uploadPool.UploadPacing.Subpools = map[string]config.PacingSubpoolConfig{
		"exports": {RateBytesPerSecond: 1000, BurstBytes: 65536},
	}
	bound := cloneConfigForTest(t, uploadPool)
	bound.Servers[0].Locations[0].UploadPacingSubpool = "exports"
	if !server.UploadOnlyChange(uploadPool, bound) {
		t.Fatal("test candidate is not an upload-only change")
	}
	if d := managed(uploadPool, bound); uploadPacingDiffHas(d, "download_pacing.upload_only") ||
		!uploadPacingDiffHas(d, "download_pacing.fence_scope") ||
		!slices.ContainsFunc(d.Warnings, func(w string) bool { return strings.HasPrefix(w, "Flat download pacing eligibility change") }) {
		t.Fatalf("named upload binding omitted the scoped download fence: %v %+v", d.Warnings, d.Explanations)
	}
	uploadPool.Servers[0].Locations[0].Match.Methods = []string{http.MethodPut}
	bound.Servers[0].Locations[0].Match.Methods = []string{http.MethodPut}
	if d := managed(uploadPool, bound); !uploadPacingDiffHas(d, "download_pacing.upload_only") ||
		uploadPacingDiffHas(d, "download_pacing.fence_scope") {
		t.Fatalf("PUT-only upload binding incorrectly changed flat download scope: %v %+v", d.Warnings, d.Explanations)
	}
	named := cloneConfigForTest(t, withDownload)
	named.DownloadPacing.Subpools = map[string]config.PacingSubpoolConfig{
		"media":   {RateBytesPerSecond: 1000, BurstBytes: 65536},
		"exports": {RateBytesPerSecond: 1000, BurstBytes: 65536},
	}
	named.Servers[0].Locations[0].DownloadPacingSubpool = "media"
	rebind := cloneConfigForTest(t, named)
	rebind.DownloadPacing.LendUnusedCapacity = true
	rebind.Servers[0].Locations[0].DownloadPacingSubpool = "exports"
	if d := managed(named, rebind); slices.Contains(d.Warnings, uploadPacingChangeTransitionWarning) ||
		!uploadPacingDiffHas(d, "upload_pacing.download_pool_binding_only") ||
		!uploadPacingDiffHas(d, "download_pacing.fence_scope") {
		t.Fatalf("download pool rebind preview = %v %+v", d.Warnings, d.Explanations)
	}
	// Mixed with another serving change, both directions fence.
	mixed := cloneConfigForTest(t, timeout)
	mixed.Servers[0].Locations[0].ProxyReadTimeout = config.Duration(time.Minute)
	if d := managed(withDownload, mixed); !slices.Contains(d.Warnings, pacingChangeTransitionWarning) ||
		!slices.Contains(d.Warnings, uploadPacingChangeTransitionWarning) || uploadPacingDiffHas(d, "download_pacing.upload_only") {
		t.Fatalf("mixed preview = %v", d.Warnings)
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
	if !reflect.DeepEqual(*cand.UploadPacing, before) {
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

func TestUploadPacingRouteTimersPatch(t *testing.T) {
	c := issue80BaseConfig()
	op := func(p *uploadPacingTimersPatch) patchRequest {
		return patchRequest{Op: "location_set_upload_pacing_timers", ServerIndex: ptr(0), LocationIndex: ptr(0), UploadPacingTimers: p}
	}
	if _, err := applyPatch(c, op(&uploadPacingTimersPatch{MaxDuration: ptr("6h")})); err == nil ||
		!strings.Contains(err.Error(), "requires upload_pacing_methods") {
		t.Fatalf("override without opt-in: %v", err)
	}
	c.Servers[0].Locations[0].UploadPacingMethods = []string{"PUT"}
	summary, err := applyPatch(c, op(&uploadPacingTimersPatch{AdmissionTimeout: ptr("2s"), ReadStallTimeout: ptr("5m"), MaxDuration: ptr("6h")}))
	if err != nil || !strings.Contains(summary, "upload_max_duration=6h0m0s") {
		t.Fatalf("apply = %q %v", summary, err)
	}
	loc := projectRoutes(c)[0].Locations[0]
	if loc.UploadAdmissionTimeout != "2s" || loc.UploadReadStallTimeout != "5m0s" || loc.UploadMaxDuration != "6h0m0s" {
		t.Fatalf("projection = %+v", loc)
	}
	before := c.Servers[0].Locations[0]
	for _, invalid := range []*uploadPacingTimersPatch{
		nil, {}, {AdmissionTimeout: ptr("6s")}, {ReadStallTimeout: ptr("2h")}, {MaxDuration: ptr("200h")}, {MaxDuration: ptr("soon")}, {MaxDuration: ptr("-1s")},
	} {
		if _, err := applyPatch(c, op(invalid)); err == nil {
			t.Fatalf("accepted %+v", invalid)
		}
	}
	if !reflect.DeepEqual(c.Servers[0].Locations[0], before) {
		t.Fatal("rejected patch changed the route")
	}
	if _, err := applyPatch(c, op(&uploadPacingTimersPatch{MaxDuration: ptr("")})); err != nil ||
		c.Servers[0].Locations[0].UploadMaxDuration != 0 || c.Servers[0].Locations[0].UploadAdmissionTimeout == 0 {
		t.Fatalf("\"\" did not inherit only that timer: %v", err)
	}
	if !IsPatchOpRepeatable(op(nil)) {
		t.Fatal("timer setter is not repeatable")
	}
	prev := cloneConfigForTest(t, c)
	if _, err := applyPatch(c, op(&uploadPacingTimersPatch{MaxDuration: ptr("12h")})); err != nil {
		t.Fatal(err)
	}
	d := diffConfigs(prev, c)
	found := false
	for _, e := range d.Modifications {
		found = found || (e.Kind == "upload_pacing" && e.Before == "inherit" && e.After == "12h0m0s")
	}
	if !found {
		t.Fatalf("diff = %+v", d.Modifications)
	}
}
