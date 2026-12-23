// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package admin

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/plugins/wasmtest"
	"jul/internal/server"
)

func TestSelectivePluginRevisionRequiresReviewedNativePatch(t *testing.T) {
	const route, name, requestID = "wasm-review", "guest", "wasm-failed"
	dir := t.TempDir()
	guest := wasmtest.BodyReaderV2(0)
	pin := fmt.Sprintf("%x", sha256.Sum256(guest))
	currentPin := strings.Repeat("a", 64)
	staged := filepath.Join(dir, "prior.wasm")
	if err := os.WriteFile(staged, guest, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newDiagnoseFixture()
	loc := &f.cfg.Servers[0].Locations[2]
	loc.RouteID, loc.Plugins = new(route), []string{name}
	f.cfg.Plugins = map[string]config.PluginConfig{name: {
		Path: filepath.Join(dir, "current.wasm"), SHA256: currentPin, Type: "middleware", ABI: config.PluginABIV2,
	}}
	cfg, err := config.Marshal(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg, err = config.Parse(cfg)
	if err != nil {
		t.Fatal(err)
	}
	loc = &f.cfg.Servers[0].Locations[2]
	f.record(requestID, http.StatusInternalServerError, "")
	log := &f.logs[0]
	log.Path, log.RouteID, log.Generation, log.ServingListener = loc.Match.Path, route, 1, f.cfg.Servers[0].Listen
	log.Plugin = middleware.PluginInvocationOutcome{
		Plugin: name, Digest: "sha256:" + currentPin, ABI: config.PluginABIV2, Phase: "request", Outcome: "guest_exit",
	}
	deps := f.deps()
	deps.PluginsCompiled = true
	snapshot := deps.LiveSnapshot
	deps.LiveSnapshot = func() server.LiveSnapshot {
		live := snapshot()
		live.PluginModules = map[string]string{name: currentPin}
		return live
	}
	deps.ReadConfigRaw = func() ([]byte, error) { return cfg, nil }
	deps.Authority = func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "managed", Source: "explicit"} }
	var submissions []server.PluginModuleChange
	deps.ApplyConfig = func(ctx ApplyRequestContext, candidate *config.Config, mode string) (ConfigApplyResult, error) {
		if ctx.PluginRevisionReview == nil || candidate.Plugins[name].SHA256 != pin {
			t.Errorf("coordinator did not receive the bound module revision: %+v", ctx.PluginRevisionReview)
		} else {
			submissions = append(submissions, *ctx.PluginRevisionReview)
		}
		return ConfigApplyResult{OK: true, Mode: mode}, nil
	}
	s := newTestServer(t, config.AdminConfig{HistoryDir: dir, PluginUploadEnabled: ptr(true), PluginUploadDir: dir, PluginUploadMaxSize: 1}, deps)
	prior := withPluginRevision(f.cfg, name, config.PluginConfig{Path: staged, SHA256: pin})
	priorRaw, err := config.Marshal(prior)
	if err != nil {
		t.Fatal(err)
	}
	id, metaErr, err := s.hist.snapshotWithMeta(priorRaw, &HistoryMetadata{
		ApplyID: "rl_prior", Reason: historyReasonPreApply, Outcome: string(adminapi.OutcomeAppliedLive),
		PreviousVersion: server.CanonicalVersion(prior),
		PluginModules:   []server.PluginModuleChange{{Name: name, Before: "sha256:" + pin, After: "sha256:" + currentPin}},
	})
	if err != nil || metaErr != nil {
		t.Fatalf("history: %v; %v", err, metaErr)
	}
	query := fmt.Sprintf(`{"host":"127.0.0.1:18081","path":%q,"request_id":%q}`, loc.Match.Path, requestID)
	code, finding, reply := diagnoseRequest(t, s, query, t.Context())
	if code != http.StatusOK {
		t.Fatalf("diagnosis: %d %s", code, reply)
	}
	req := adminapi.RouteCorrectionProposalRequest{
		Action: adminapi.RouteCorrectionProposalReview, Finding: finding,
		Selective: &adminapi.SelectiveProposal{
			Recipe: adminapi.ProposalPluginRevision,
			Intent: adminapi.ProposalIntent{OwnerReference: "fixture-owner", PluginRevision: adminapi.PluginRevisionIntent{
				HistoryID: id, Filename: "prior.wasm", Digest: "sha256:" + pin,
			}},
		},
	}
	review := callRouteProposal(t, s, req)
	if review.Patch != nil || review.Selective.Edit.Resource != route || review.Selective.Edit.After != "sha256:"+pin {
		t.Fatalf("unexpected review: %+v", review)
	}
	bound := bindSelectiveReview(req, review)
	export := callRouteProposal(t, s, bound)
	if export.Patch == nil || export.Patch.Op != pluginRevisionOperation || export.Patch.PluginRevision == nil ||
		export.Patch.PluginRevision.Name != name || export.Patch.PluginRevision.SHA256 != pin {
		t.Fatalf("unexpected native handoff: %+v", export.Patch)
	}
	patch := patchApplyRequest{BaseVersion: bound.BaseVersion, Ops: []patchRequest{{
		Op: export.Patch.Op, PluginRevision: export.Patch.PluginRevision,
	}}}
	if got := submitSelectivePatch(t, s, "/api/config/patch/preview", patch); got.Code != http.StatusBadRequest {
		t.Fatalf("missing review accepted: %d %s", got.Code, got.Body)
	}
	patch.ProposalReview = &bound
	got := submitSelectivePatch(t, s, "/api/config/patch/preview", patch)
	var plan patchPreviewResponse
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &plan) != nil ||
		!plan.Valid || plan.ProposalSharingAcknowledgement == "" {
		t.Fatalf("bound preview did not require acknowledgement: %d %s", got.Code, got.Body)
	}
	for _, tc := range []struct {
		name  string
		widen func(*patchPreviewResponse)
	}{
		{"truncated consumers", func(p *patchPreviewResponse) { p.Sharing.FileBackedEntriesTruncated = true }},
		{"unreviewed file input", func(p *patchPreviewResponse) {
			p.Sharing.FileBackedEntries[0].InputKinds = []string{"plugin_module", "proxy_ca"}
		}},
		{"missing path change", func(p *patchPreviewResponse) { p.Lifecycle.Changes = p.Lifecycle.Changes[:1] }},
		{"repeated pin change", func(p *patchPreviewResponse) { p.Lifecycle.Changes[1] = p.Lifecycle.Changes[0] }},
		{"unreviewed semantic edit", func(p *patchPreviewResponse) {
			p.Diff.Modifications = append(p.Diff.Modifications, DiffEntry{Kind: "location", Name: "control", LifecycleClass: "hot_reload"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var widened patchPreviewResponse
			if err := json.Unmarshal(got.Body.Bytes(), &widened); err != nil {
				t.Fatal(err)
			}
			tc.widen(&widened)
			recipe := proposalRecipe{
				op: patch.Ops[0], edit: review.Selective.Edit, pluginBase: f.cfg.Plugins[name],
			}
			if proposalAssessmentAllowed(widened, recipe, adminapi.ProposalPluginRevision) {
				t.Fatal("an altered native assessment was allowed")
			}
		})
	}
	const applyURL = "/api/v1/config/patch/apply"
	if got := submitSelectivePatch(t, s, applyURL, patch); got.Code != http.StatusBadRequest || len(submissions) != 0 {
		t.Fatalf("publication without acknowledgement: %d %s; submissions=%+v", got.Code, got.Body, submissions)
	}
	patch.ProposalSharingAcknowledgement = plan.ProposalSharingAcknowledgement
	if got := submitSelectivePatch(t, s, applyURL, patch); got.Code >= 300 ||
		!slices.Equal(submissions, []server.PluginModuleChange{{Name: name, Before: currentPin, After: pin}}) {
		t.Fatalf("publication did not forward only the reviewed revision: %d %s; submissions=%+v", got.Code, got.Body, submissions)
	}
	if err := os.WriteFile(staged, append(guest, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := callRouteProposalError(t, s, bound); got.Error.Code != adminapi.CodeStaleEvidence {
		t.Fatalf("changed bytes accepted: %+v", got)
	}
	incompatible := wasmtest.StartTrapV1()
	badPin := fmt.Sprintf("%x", sha256.Sum256(incompatible))
	badPath := filepath.Join(dir, "incompatible.wasm")
	if err := os.WriteFile(badPath, incompatible, 0o600); err != nil {
		t.Fatal(err)
	}
	badPrior := withPluginRevision(f.cfg, name, config.PluginConfig{Path: badPath, SHA256: badPin})
	badRaw, err := config.Marshal(badPrior)
	if err != nil {
		t.Fatal(err)
	}
	badID, metaErr, err := s.hist.snapshotWithMeta(badRaw, &HistoryMetadata{
		ApplyID: "rl_other", Reason: historyReasonPreApply, Outcome: string(adminapi.OutcomeAppliedLive),
		PreviousVersion: server.CanonicalVersion(badPrior),
		PluginModules:   []server.PluginModuleChange{{Name: name, Before: "sha256:" + badPin, After: "sha256:" + currentPin}},
	})
	if err != nil || metaErr != nil {
		t.Fatalf("history: %v; %v", err, metaErr)
	}
	req.Selective.Intent.PluginRevision = adminapi.PluginRevisionIntent{HistoryID: badID, Filename: "incompatible.wasm", Digest: "sha256:" + badPin}
	if got := callRouteProposalError(t, s, req); got.Error.Code != adminapi.CodeValidationFailed {
		t.Fatalf("pin alone accepted an incompatible guest: %+v", got)
	}
}
