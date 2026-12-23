// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/server"
)

const pluginRevisionOperation = "plugin_set_revision"

func pluginRevisionEvidence(f adminapi.Diagnosis, now time.Time) ([]adminapi.DiagnosisEvidence, time.Time, bool) {
	var evidence []adminapi.DiagnosisEvidence
	for _, ev := range f.Evidence {
		if ev.Fact == "plugin_outcome" {
			if len(evidence) != 0 || ev.Plugin == nil || ev.Plugin.Outcome != "guest_exit" ||
				ev.Source != "access_log.tail" || ev.Type != "observed" || ev.RouteID == "" ||
				ev.Generation != f.Target.Generation || ev.RequestID != f.Scope.RequestID {
				return nil, time.Time{}, false
			}
			evidence = append(evidence, ev)
		}
	}
	expires, ok := proposalRequestEvidenceExpiry(f, "plugin_outcome", now)
	return evidence, expires, len(evidence) == 1 && ok
}

func (s *Server) derivePluginRevision(ctx context.Context, r *http.Request, source *config.Config, live server.LiveSnapshot, ev adminapi.DiagnosisEvidence, intent adminapi.PluginRevisionIntent) (proposalRecipe, *adminapi.Error) {
	consumer, ok := pluginRevisionConsumer(source, live, ev)
	if !ok || !s.deps.PluginsCompiled {
		return proposalIneligible("A current WASM guest exit and a single matching route consumer are required.")
	}
	upload := s.requestAdminSnapshot(r).cfg
	if !pluginUploadEnabled(upload) || upload.PluginUploadMaxSize <= 0 {
		return proposalIneligible("Native plugin upload staging is not enabled.")
	}
	name := ev.Plugin.Plugin
	type verification struct {
		rev config.PluginConfig
		err *adminapi.Error
	}
	ready := startDiagnosisWorker(s, r, func() verification {
		rev, apiErr := s.hist.verifyPriorPluginRevision(ctx, source, intent.HistoryID, name,
			consumer.RouteID, intent.Digest, normalizePluginUploadDir(upload.PluginUploadDir), intent.Filename)
		if apiErr != nil {
			return verification{err: apiErr}
		}
		mgr, err := plugins.NewManager(plugins.Options{MetadataOnly: true})
		if err != nil {
			return verification{err: adminapi.Errorf(adminapi.CodeOperationFailed, "Cannot create a WASM validation runtime.")}
		}
		candidate := withPluginRevision(live.EffectiveConfig, name, rev)
		factsErr := mgr.VerifyPinnedFileABI(ctx, name, candidate.Plugins[name])
		closeErr := mgr.Close()
		if factsErr != nil || closeErr != nil {
			return verification{err: adminapi.Errorf(adminapi.CodeValidationFailed, "The pinned staged module did not pass native ABI validation.")}
		}
		return verification{rev: rev}
	})
	if ready == nil {
		return proposalRecipe{}, adminapi.Errorf(adminapi.CodeRateLimited, "Another evidence read is still in progress.")
	}
	select {
	case v := <-ready:
		if ctx.Err() != nil {
			break
		}
		if v.err != nil {
			return proposalRecipe{}, v.err
		}
		if !proposalText(v.rev.Path, 2048) || "sha256:"+v.rev.SHA256 == ev.Plugin.Digest {
			return proposalIneligible("The review needs a disclosed staged path and a different approved digest.")
		}
		return proposalRecipe{
			op: patchRequest{Op: pluginRevisionOperation, PluginRevision: &adminapi.PluginRevisionPatch{
				Name: name, Path: v.rev.Path, SHA256: v.rev.SHA256,
			}},
			edit:       adminapi.ProposalEdit{Resource: consumer.RouteID, Field: "plugin.module_revision", Before: ev.Plugin.Digest, After: "sha256:" + v.rev.SHA256},
			consumer:   []adminapi.ProposalRouteConsumer{consumer},
			verify:     "After separate native publication, verify the installed digest, then send fresh requests to the reviewed and control routes.",
			pluginBase: source.Plugins[name],
		}, nil
	case <-ctx.Done():
	}
	return proposalRecipe{}, adminapi.Errorf(adminapi.CodeOperationTimeout, "WASM revision verification exceeded the evidence budget.")
}

func pluginRevisionAssessmentMatches(a patchPreviewResponse, recipe proposalRecipe) bool {
	sharing := a.Sharing
	if sharing.FileBackedEntriesTruncated || sharing.FileBackedEntryCount != 1 || len(sharing.FileBackedEntries) != 1 {
		return false
	}
	file := sharing.FileBackedEntries[0]
	if file.Ref.RouteID != recipe.edit.Resource || !slices.Equal(file.InputKinds, []string{"plugin_module"}) {
		return false
	}
	revision := recipe.op.PluginRevision
	if revision == nil {
		return false
	}
	before, after := recipe.pluginBase, recipe.pluginBase
	after.Path, after.SHA256 = revision.Path, revision.SHA256
	var expected ConfigDiff
	diffPluginFields(revision.Name, before, after, &expected)
	paths := map[string]bool{"plugins.*.sha256": true}
	if before.Path != after.Path {
		paths["plugins.*.path"] = true
	}
	if len(a.Lifecycle.Changes) != len(paths) {
		return false
	}
	for _, change := range a.Lifecycle.Changes {
		if !paths[change.Path] {
			return false
		}
		delete(paths, change.Path)
	}
	values := make([]DiffEntry, 0, len(expected.Modifications))
	for _, edit := range a.Diff.Modifications {
		if edit.Before == "" && edit.After == "" {
			if edit.Kind != "plugins" || edit.LifecycleClass != "hot_reload" ||
				(edit.Name != "plugins.*.path" && edit.Name != "plugins.*.sha256") {
				return false
			}
			continue
		}
		values = append(values, edit)
	}
	return len(expected.Modifications) != 0 && slices.Equal(values, expected.Modifications)
}

func pluginRevisionConfigMatches(before, after *config.Config, rev *adminapi.PluginRevisionPatch) bool {
	decl, ok := before.Plugins[rev.Name]
	return ok && decl.Path != "" && decl.Inline == "" &&
		proposalConfigEqual(withPluginRevision(before, rev.Name, config.PluginConfig{Path: rev.Path, SHA256: rev.SHA256}), after)
}

// pluginRevisionConsumer proves attachment scope from both source and serving
// configuration. Server middleware, duplicate references, and shared modules
// cannot be described as a one-route edit.
func pluginRevisionConsumer(source *config.Config, live server.LiveSnapshot, ev adminapi.DiagnosisEvidence) (adminapi.ProposalRouteConsumer, bool) {
	var out adminapi.ProposalRouteConsumer
	if ev.Plugin == nil || ev.Type != "observed" || ev.Source != "access_log.tail" ||
		ev.Fact != "plugin_outcome" || ev.Plugin.Outcome != "guest_exit" || ev.Generation == 0 ||
		ev.Generation != live.Generation || ev.RouteID == "" || ev.RequestID == "" ||
		!proposalText(ev.Plugin.Plugin, 128) || source == nil || live.EffectiveConfig == nil {
		return out, false
	}
	pin, err := config.ParseSHA256Pin(ev.Plugin.Digest)
	if err != nil || pin == "" || ev.Plugin.Digest != "sha256:"+pin || live.PluginModules[ev.Plugin.Plugin] != pin {
		return out, false
	}
	for _, cfg := range []*config.Config{source, live.EffectiveConfig} {
		op, ok := proposalRouteOperation(cfg, ev.RouteID)
		if !ok {
			return out, false
		}
		i, j, _ := proposalRouteIndex(cfg, ev.RouteID)
		name := ev.Plugin.Plugin
		decl, ok := cfg.Plugins[name]
		loc := &cfg.Servers[i].Locations[j]
		refs := pluginAttachments(cfg, name)
		if !ok || decl.Path == "" || decl.Inline != "" || config.EffectivePluginABI(decl) != ev.Plugin.ABI ||
			len(refs) != 1 || refs[0].Scope != "location" || (loc.Plugin != name && !slices.Contains(loc.Plugins, name)) {
			return out, false
		}
		if out.RouteID != "" &&
			(out.Listen != op.Listen || out.Path != op.Path || out.Match != op.MatchType || !slices.Equal(out.ServerNames, op.ServerNames)) {
			return adminapi.ProposalRouteConsumer{}, false
		}
		out = adminapi.ProposalRouteConsumer{
			RouteID: ev.RouteID, Listen: op.Listen, ServerNames: op.ServerNames, Match: op.MatchType, Path: op.Path,
		}
	}
	return out, true
}

// withPluginRevision changes only the path and pin of an existing file-backed
// declaration. Host grants, guest config, ABI, limits and attachments remain
// exactly as reviewed.
func withPluginRevision(source *config.Config, name string, revision config.PluginConfig) *config.Config {
	out := *source
	out.Plugins = maps.Clone(source.Plugins)
	decl := out.Plugins[name]
	decl.Path, decl.SHA256 = revision.Path, revision.SHA256
	out.Plugins[name] = decl
	return &out
}

func samePluginRevisionScope(prior, current *config.Config, name, route string) bool {
	previous, previousOK := prior.Plugins[name]
	next, nextOK := current.Plugins[name]
	if !previousOK || !nextOK || previous.Path == "" || next.Path == "" || previous.Inline != "" || next.Inline != "" {
		return false
	}
	previous.Path, previous.SHA256 = "", ""
	next.Path, next.SHA256 = "", ""
	if !reflect.DeepEqual(previous, next) {
		return false
	}
	decl, err := json.Marshal(previous)
	if err != nil || config.ContainsSecretRef(string(decl)) {
		return false
	}
	previousRoute, previousOK := proposalRouteOperation(prior, route)
	nextRoute, nextOK := proposalRouteOperation(current, route)
	if !previousOK || !nextOK || !reflect.DeepEqual(previousRoute, nextRoute) {
		return false
	}
	var beforeLocation *config.LocationConfig
	for _, cfg := range []*config.Config{prior, current} {
		refs := pluginAttachments(cfg, name)
		i, j, _ := proposalRouteIndex(cfg, route)
		loc := &cfg.Servers[i].Locations[j]
		if len(refs) != 1 || refs[0].Scope != "location" || (loc.Plugin != name && !slices.Contains(loc.Plugins, name)) {
			return false
		}
		if beforeLocation != nil && !reflect.DeepEqual(beforeLocation, loc) {
			return false
		}
		beforeLocation = loc
	}
	return true
}

// verifyPriorPluginRevision is used only from the bounded proposal worker.
// The pre-apply snapshot describes the Before digest, not the After digest.
func (h *history) verifyPriorPluginRevision(ctx context.Context, current *config.Config, snapshotID, name, route, digest, uploadDir, filename string) (config.PluginConfig, *adminapi.Error) {
	var candidate config.PluginConfig
	pin, err := config.ParseSHA256Pin(digest)
	if err != nil || pin == "" || !validHistoryID(snapshotID) || !validPluginFilename(filename) ||
		!strings.HasSuffix(filename, ".wasm") || filename == ".wasm" {
		return candidate, adminapi.Errorf(adminapi.CodeInvalidRequest, "Supply an exact prior History ID, module digest and staged WASM filename.")
	}
	approved := "sha256:" + pin
	meta, err := h.readMeta(snapshotID, func(path string) ([]byte, error) {
		return config.ReadBoundedRegularFile(ctx, path, int(v1MaxBodyBytes), false)
	})
	if err != nil || meta == nil || meta.SchemaVersion != historyMetaSchemaVersion ||
		meta.Reason != historyReasonPreApply || meta.ApplyID == "" || meta.Outcome != string(adminapi.OutcomeAppliedLive) {
		return candidate, proposalStale("The selected History entry does not prove a successful managed publication.")
	}
	active, err := h.activeConfigInfo()
	if err != nil {
		return candidate, proposalStale("The selected History snapshot could not be verified.")
	}
	snapshot := filepath.Join(h.dir, snapshotID+historyExt)
	if _, err := historyFileInfo(snapshot, active); err != nil {
		return candidate, proposalStale("The selected History snapshot is no longer available.")
	}
	raw, err := config.ReadBoundedRegularFile(ctx, snapshot, int(v1MaxBodyBytes), false)
	if err != nil {
		return candidate, proposalStale("The selected History snapshot could not be read.")
	}
	prior, err := config.Parse(raw)
	if err != nil || meta.PreviousVersion == "" || server.CanonicalVersion(prior) != meta.PreviousVersion {
		return candidate, proposalStale("The prior declaration does not match its History provenance.")
	}
	priorPin, err := config.ParseSHA256Pin(prior.Plugins[name].SHA256)
	if err != nil || priorPin != pin || current == nil || !samePluginRevisionScope(prior, current, name, route) {
		return candidate, proposalStale("The prior revision does not match the current declaration and unique route consumer.")
	}
	n := 0
	for _, change := range meta.PluginModules {
		if change.Name == name {
			if change.Before != approved {
				return candidate, proposalStale("The selected History entry does not identify that previously serving module digest.")
			}
			n++
		}
	}
	if n != 1 {
		return candidate, proposalStale("The selected History entry does not identify one approved module revision.")
	}
	candidate.Path = filepath.Join(uploadDir, filename)
	candidate.SHA256 = pin
	if identity, err := plugins.ReadVerifiedModuleFile(ctx, candidate.Path, pin); err != nil || identity.Digest != approved {
		return config.PluginConfig{}, proposalStale("The staged WASM bytes are unavailable or do not match the approved digest.")
	}
	return candidate, nil
}
