// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package server

import (
	"os"
	"path/filepath"
	"testing"

	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/redact"
)

func TestRejectedPluginEvidenceRedactsCandidateSecrets(t *testing.T) {
	m, err := plugins.NewManager(plugins.Options{MetadataOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	path := filepath.Join(t.TempDir(), "malformed.wasm")
	if err := os.WriteFile(path, []byte{0, 'a', 's', 'm', 1, 0, 0, 0, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	const name = "fixture-secret-module"
	_, err = m.InspectionFacts(t.Context(), map[string]config.PluginConfig{
		name: {Path: path, Type: "middleware"},
	})
	failure, ok := plugins.ModuleFailureFrom(err)
	if !ok || failure.Outcome != plugins.ModuleCompileFailed || failure.Digest == "" {
		t.Fatalf("fixture did not produce bounded compile evidence: %+v, %v", failure, err)
	}
	for _, secret := range []string{name, failure.Digest} {
		var result ReloadResult
		result.recordPluginFailure(&config.Candidate{Redaction: redact.NewState([]string{secret}, 1)}, err)
		if secret == name {
			if result.PluginFailure != nil {
				t.Fatal("candidate secret leaked via the module name")
			}
		} else if result.PluginFailure == nil || result.PluginFailure.Digest != "" ||
			result.PluginFailure.Plugin != name || result.PluginFailure.Outcome != plugins.ModuleCompileFailed {
			t.Fatalf("expected compile evidence without digest: %+v", result.PluginFailure)
		}
	}
}
