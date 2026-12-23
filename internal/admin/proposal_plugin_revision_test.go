// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
)

func TestPluginRevisionConsumerBindsInstalledDigestAndOneRoute(t *testing.T) {
	const id, name = "guest-route", "guest"
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name string
		edit func(*config.Config, *server.LiveSnapshot, *adminapi.DiagnosisEvidence)
	}{
		{"exact", nil},
		{"stale generation", func(_ *config.Config, _ *server.LiveSnapshot, ev *adminapi.DiagnosisEvidence) { ev.Generation-- }},
		{"wrong digest", func(_ *config.Config, _ *server.LiveSnapshot, ev *adminapi.DiagnosisEvidence) {
			ev.Plugin.Digest = "sha256:" + strings.Repeat("b", 64)
		}},
		{"unattributed call", func(_ *config.Config, _ *server.LiveSnapshot, ev *adminapi.DiagnosisEvidence) {
			ev.Plugin.Outcome = "unattributed_call_failure"
		}},
		{"wrong ABI", func(_ *config.Config, _ *server.LiveSnapshot, ev *adminapi.DiagnosisEvidence) {
			ev.Plugin.ABI = config.PluginABIV2
		}},
		{"server middleware", func(c *config.Config, _ *server.LiveSnapshot, _ *adminapi.DiagnosisEvidence) {
			c.Servers[0].Plugins = []string{name}
		}},
		{"control shares the plugin", func(c *config.Config, _ *server.LiveSnapshot, _ *adminapi.DiagnosisEvidence) {
			c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
				Match: config.MatchConfig{Type: "exact", Path: "/control"}, Plugins: []string{name},
			})
		}},
		{"live route selector differs from source", func(c *config.Config, live *server.LiveSnapshot, _ *adminapi.DiagnosisEvidence) {
			serving := proposalRouteCopy(c, 0)
			serving.Servers[0].Locations[0].Match.Path = "/other"
			live.EffectiveConfig = &serving
		}},
		{"source does not declare this route", func(c *config.Config, _ *server.LiveSnapshot, _ *adminapi.DiagnosisEvidence) {
			c.Servers[0].Locations[0].RouteID = ptr("other-route")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Plugins: map[string]config.PluginConfig{name: {Path: "/old/guest.wasm", SHA256: digest, Config: map[string]string{"setting": "keep"}, KV: true}},
				Servers: []config.ServerConfig{{Listen: "127.0.0.1:10801", Locations: []config.LocationConfig{{
					RouteID: ptr(id), Match: config.MatchConfig{Type: "exact", Path: "/guest"}, Plugins: []string{name},
				}}}},
			}
			live := server.LiveSnapshot{Generation: 7, EffectiveConfig: cfg, PluginModules: map[string]string{name: digest}}
			ev := adminapi.DiagnosisEvidence{
				Type: "observed", Source: "access_log.tail", Fact: "plugin_outcome", RequestID: "specific", RouteID: id, Generation: 7,
				Plugin: &adminapi.DiagnosisPluginOutcome{Plugin: name, Digest: "sha256:" + digest, ABI: config.PluginABIV1, Phase: "request", Outcome: "guest_exit"},
			}
			if tc.edit != nil {
				tc.edit(cfg, &live, &ev)
			}
			consumer, ok := pluginRevisionConsumer(cfg, live, ev)
			if ok != (tc.edit == nil) {
				t.Fatalf("consumer = %+v, eligible = %v", consumer, ok)
			}
			if !ok {
				return
			}
			if consumer.RouteID != id || consumer.Path != "/guest" {
				t.Fatalf("unexpected affected consumer: %+v", consumer)
			}
			change := config.PluginConfig{Path: "/prior/guest.wasm", SHA256: strings.Repeat("b", 64)}
			candidate := withPluginRevision(cfg, name, change)
			p := candidate.Plugins[name]
			if p.Path != change.Path || p.SHA256 != change.SHA256 || !p.KV || p.Config["setting"] != "keep" ||
				cfg.Plugins[name].Path == p.Path || candidate.Servers[0].Locations[0].Plugins[0] != name {
				t.Fatalf("revision misplaced or changed unrelated config: %+v", p)
			}
		})
	}
}

func TestPriorPluginRevisionRequiresPublicationAndFreshBytes(t *testing.T) {
	h := newHistory(t.TempDir(), 10)
	upload := t.TempDir()
	artifact := filepath.Join(upload, "guest.wasm")
	module := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(module))
	raw := []byte(fmt.Sprintf(`
[plugins.guest]
path = "prior.wasm"
sha256 = %q
[[servers]]
listen = "127.0.0.1:10801"
[[servers.locations]]
route_id = "guest-route"
match = { type = "exact", path = "/guest" }
plugins = ["guest"]
return = 204
`, digest))
	prior, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	nextPin := strings.Repeat("a", 64)
	current := withPluginRevision(prior, "guest", config.PluginConfig{Path: "current.wasm", SHA256: nextPin})
	if err := os.WriteFile(artifact, module, 0o600); err != nil {
		t.Fatal(err)
	}
	writeHistory := func(outcome adminapi.ReloadOutcome, changes ...server.PluginModuleChange) string {
		t.Helper()
		id, metaErr, err := h.snapshotWithMeta(raw, &HistoryMetadata{
			ApplyID: "rl_1", Reason: historyReasonPreApply, Outcome: string(outcome), PluginModules: changes,
			PreviousVersion: server.CanonicalVersion(prior),
		})
		if err != nil || metaErr != nil {
			t.Fatalf("write history: %v; %v", err, metaErr)
		}
		return id
	}
	change := server.PluginModuleChange{Name: "guest", Before: digest, After: "sha256:" + nextPin}
	id := writeHistory(adminapi.OutcomeAppliedLive, change)
	afterOnlyID := writeHistory(adminapi.OutcomeAppliedLive, server.PluginModuleChange{Name: "guest", After: digest})
	rejectedID := writeHistory(adminapi.OutcomeNotApplied, change)
	ambiguousID := writeHistory(adminapi.OutcomeAppliedLive, change, change)
	orphanedID := writeHistory(adminapi.OutcomeAppliedLive, change)
	if err := os.Remove(filepath.Join(h.dir, orphanedID+historyExt)); err != nil {
		t.Fatal(err)
	}
	changedSnapshot := writeHistory(adminapi.OutcomeAppliedLive, change)
	changedRaw := strings.Replace(string(raw), "return = 204", "return = 205", 1)
	if err := os.WriteFile(filepath.Join(h.dir, changedSnapshot+historyExt), []byte(changedRaw), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, id, digest, filename string
		ok                         bool
	}{
		{"approved", id, digest, "guest.wasm", true},
		{"not published", rejectedID, digest, "guest.wasm", false},
		{"ambiguous publication", ambiguousID, digest, "guest.wasm", false},
		{"after digest lacks matching declaration provenance", afterOnlyID, digest, "guest.wasm", false},
		{"orphaned publication metadata", orphanedID, digest, "guest.wasm", false},
		{"snapshot no longer matches its recorded canonical version", changedSnapshot, digest, "guest.wasm", false},
		{"wrong digest", id, strings.Repeat("a", 64), "guest.wasm", false},
		{"missing staged bytes", id, digest, "absent.wasm", false},
		{"filename escapes upload directory", id, digest, "../guest.wasm", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, apiErr := h.verifyPriorPluginRevision(t.Context(), current, tc.id, "guest", "guest-route", tc.digest, upload, tc.filename)
			if (apiErr == nil) != tc.ok {
				t.Fatalf("verification error = %v, want success %v", apiErr, tc.ok)
			}
			decl := current.Plugins["guest"]
			decl.KV = true
			current.Plugins["guest"] = decl
			if _, apiErr := h.verifyPriorPluginRevision(t.Context(), current, id, "guest", "guest-route", digest, upload, "guest.wasm"); apiErr == nil {
				t.Fatal("a new host grant must invalidate the prior approval scope")
			}
			decl.KV = false
			current.Plugins["guest"] = decl
			if tc.ok && (got.Path != artifact || got.SHA256 != strings.TrimPrefix(digest, "sha256:")) {
				t.Fatalf("verified candidate = path %q, pin %q", got.Path, got.SHA256)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		alter func(*config.LocationConfig)
	}{
		{"route selector changed", func(loc *config.LocationConfig) { loc.Match.Path = "/other" }},
		{"different route behavior at the same selector", func(loc *config.LocationConfig) { loc.Return = 205 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := proposalRouteCopy(current, 0)
			tc.alter(&changed.Servers[0].Locations[0])
			if _, apiErr := h.verifyPriorPluginRevision(t.Context(), &changed, id, "guest", "guest-route", digest, upload, "guest.wasm"); apiErr == nil {
				t.Fatal("History approved a different route policy")
			}
		})
	}
	if err := os.WriteFile(artifact, append(module, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, apiErr := h.verifyPriorPluginRevision(t.Context(), current, id, "guest", "guest-route", digest, upload, "guest.wasm"); apiErr == nil {
		t.Fatal("same-path drift must invalidate previously approved bytes")
	}
}
