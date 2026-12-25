// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseError(t *testing.T) {
	_, err := Parse([]byte("not valid toml = ["))
	if err == nil {
		t.Fatal("expected error for invalid TOML")
	}
	if !strings.Contains(err.Error(), "parse config:") {
		t.Errorf("expected error starting with 'parse config:', got: %v", err)
	}
}

func TestTOMLSourceLoad(t *testing.T) {
	t.Run("file not found", func(t *testing.T) {
		src := NewTOMLSource(filepath.Join(t.TempDir(), "missing.toml"))
		_, err := src.Load()
		if err == nil {
			t.Fatal("expected error for missing file")
		}
		if err.Error() != `read config "`+src.Name()+`": The system cannot find the file specified.` {
			t.Logf("expected error contains Windows message, got: %v", err)
		}
	})

	t.Run("load and parse round-trip", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.toml")
		data := []byte("[global]\nlog_level = \"debug\"\n\n[[servers]]\nlisten = \"127.0.0.1:8080\"\n")
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatalf("write temp file: %v", err)
		}
		src := NewTOMLSource(path)
		if src.Name() != path {
			t.Errorf("Name() = %q, want %q", src.Name(), path)
		}
		cfg, err := src.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.Global.LogLevel != "debug" {
			t.Errorf("log_level = %q, want debug", cfg.Global.LogLevel)
		}
		if len(cfg.Servers) != 1 {
			t.Fatalf("expected 1 server, got %d", len(cfg.Servers))
		}
		if cfg.Servers[0].Listen != "127.0.0.1:8080" {
			t.Errorf("listen = %q", cfg.Servers[0].Listen)
		}
	})
}

func TestTOMLSourceRetainsExactFileProvenance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provenance.toml")
	original := []byte("[[servers]]\nlisten = \"127.0.0.1:8080\"\n")
	replacement := append([]byte("# same configuration, different file bytes\n"), original...)
	load := func(data []byte) *Config {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := NewTOMLSource(path).Load()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	startup := load(original)
	latest := load(replacement)
	if !SameValues(startup, latest) {
		t.Fatal("a comment-only edit changed parsed configuration values")
	}
	before, after := sha256.Sum256(original), sha256.Sum256(replacement)
	if startup.SourceSHA256() != hex.EncodeToString(before[:]) || latest.SourceSHA256() != hex.EncodeToString(after[:]) {
		t.Fatal("startup and replacement did not retain the exact bytes each parsed")
	}
	clone, err := startup.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if clone.SourceSHA256() != "" {
		t.Fatal("clone must not claim provenance from a file it did not parse")
	}
}

func TestTOMLSourceRejectsOversizedAndNonregularFiles(t *testing.T) {
	if _, err := NewTOMLSource(t.TempDir()).ReadRaw(); err == nil {
		t.Fatal("directory accepted as config")
	}
	path := filepath.Join(t.TempDir(), "oversized.toml")
	if err := os.WriteFile(path, []byte("[global]\n"+strings.Repeat(" ", 16<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewTOMLSource(path).Load(); err == nil {
		t.Fatal("oversized valid config prefix accepted")
	}
}

func TestMarshalRoundTripErrors(t *testing.T) {
	// This baseline test ensures Marshal encodes effectively.
	cfg := &Config{
		Global: GlobalConfig{
			LogLevel:        "info",
			LogFormat:       "text",
			ShutdownTimeout: Duration(45 * time.Second),
		},
		Servers: []ServerConfig{{
			Listen:            "127.0.0.1:8080",
			ClientMaxBodySize: Size(1 << 20),
			MaxHeaderBytes:    Size(1 << 10),
			ReadHeaderTimeout: Duration(10 * time.Second),
			IdleTimeout:       Duration(120 * time.Second),
		}},
	}
	data, err := Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("Marshal produced empty output")
	}
	// Should re-parse successfully.
	parsed, err := Parse(data)
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if parsed.Global.ShutdownTimeout.Std() != 45*time.Second {
		t.Errorf("round-trip shutdown_timeout: got %v", parsed.Global.ShutdownTimeout.Std())
	}
}

func TestApplyDefaults(t *testing.T) {
	cfg, err := Parse([]byte(`
[[servers]]
listen = "127.0.0.1:8080"

[[upstreams]]
name = "app"
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if cfg.Global.LogLevel != "info" {
		t.Errorf("default log_level = %q, want info", cfg.Global.LogLevel)
	}
	if cfg.Global.LogFormat != "text" {
		t.Errorf("default log_format = %q, want text", cfg.Global.LogFormat)
	}
	if cfg.Global.ShutdownTimeout.Std() != 30*time.Second {
		t.Errorf("default shutdown_timeout = %v, want 30s", cfg.Global.ShutdownTimeout.Std())
	}
	if cfg.Global.ReloadTimeout.Std() != 10*time.Second {
		t.Errorf("default reload_timeout = %v, want 10s", cfg.Global.ReloadTimeout.Std())
	}

	srv := cfg.Servers[0]
	if srv.ReadHeaderTimeout.Std() != 10*time.Second {
		t.Errorf("default read_header_timeout = %v", srv.ReadHeaderTimeout.Std())
	}
	if srv.IdleTimeout.Std() != 60*time.Second {
		t.Errorf("default idle_timeout = %v", srv.IdleTimeout.Std())
	}
	if srv.ClientMaxBodySize.Bytes() != 1<<20 {
		t.Errorf("default client_max_body_size = %d", srv.ClientMaxBodySize.Bytes())
	}
	if srv.MaxHeaderBytes.Bytes() != 1<<20 {
		t.Errorf("default max_header_bytes = %d", srv.MaxHeaderBytes.Bytes())
	}

	// Upstream defaults
	up := cfg.Upstreams[0]
	if up.Strategy != "round_robin" {
		t.Errorf("default strategy = %q, want round_robin", up.Strategy)
	}
	// The circuit defaults are resolved at the point of use, not written into
	// the deprecated fields: a materialised default is indistinguishable from
	// one the operator set, and validation rejects both spellings being present.
	if up.MaxFails != 0 || up.FailTimeout != 0 {
		t.Errorf("parser materialised the deprecated circuit fields: max_fails=%d fail_timeout=%v", up.MaxFails, up.FailTimeout.Std())
	}
	if got := up.CircuitMaxFails(); got != 3 {
		t.Errorf("effective max_fails = %d, want 3", got)
	}
	if got := up.CircuitFailTimeout(); got != 10*time.Second {
		t.Errorf("effective fail_timeout = %v, want 10s", got)
	}
}

func TestConfigClone(t *testing.T) {
	cfg, _ := Parse([]byte("[global]\nlog_level = \"debug\"\n\n[[servers]]\nlisten=\":80\"\n"))
	clone, err := cfg.Clone()
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if clone.Global.LogLevel != "debug" {
		t.Errorf("clone log_level = %q", clone.Global.LogLevel)
	}
	// Mutate clone; original should be unaffected.
	clone.Global.LogLevel = "error"
	if cfg.Global.LogLevel != "debug" {
		t.Error("original was mutated")
	}
}

func TestParseReloadTimeoutZeroDefaultsToTenSeconds(t *testing.T) {
	// Explicit zero in TOML must still default to 10s (unbounded reload is
	// intentionally not supported to prevent accidental production stalls).
	cfg, err := Parse([]byte(`[global]
reload_timeout = "0s"

[[servers]]
listen = "127.0.0.1:8080"
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := Duration(10 * time.Second)
	if cfg.Global.ReloadTimeout != want {
		t.Fatalf("reload_timeout = %v, want %v (zero/omitted must default to 10s)", cfg.Global.ReloadTimeout, want)
	}
}
func TestPreflightClone(t *testing.T) {
	cfg, _ := Parse([]byte("[global]\nlog_level = \"info\"\n\n[[servers]]\nlisten=\":80\"\n"))
	if err := PreflightClone(cfg); err != nil {
		t.Fatalf("PreflightClone: %v", err)
	}
}
