// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wafBudgetTOML(bodyLimit string) string {
	return `
[waf]
enabled = true
crs_enabled = true
request_body_limit = "` + bodyLimit + `"

[[servers]]
listen = "127.0.0.1:0"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`
}

func TestCmdCheckWAFRouteAgainstDefaultInspectionBudget(t *testing.T) {
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", writeTemp(t, wafBudgetTOML("128k"))}) })
	if code != 0 || errOut != "" {
		t.Fatalf("default WAF: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = capture(t, func() int { return cmdCheck([]string{"-config", writeTemp(t, wafBudgetTOML("1m"))}) })
	if code != 1 || !strings.Contains(errOut, "needs at least 302694400 B") {
		t.Fatalf("1 MiB WAF body: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestCmdCheckWAFIsReadOnlyAndRejectsUnsupportedAuditWriter(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit-should-not-exist.log")
	debugPath := filepath.Join(dir, "debug-should-not-exist.log")

	cfg := `
[waf]
enabled = true
mode = "detect"
inline_rules = """
SecAuditEngine On
SecAuditLog ` + filepath.ToSlash(auditPath) + `
SecDebugLog ` + filepath.ToSlash(debugPath) + `
"""

[[servers]]
listen = "127.0.0.1:0"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`
	cfgFile := writeTemp(t, cfg)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", cfgFile}) })
	if code != 0 || !strings.Contains(out, "is valid") || errOut != "" {
		t.Fatalf("cmdCheck valid WAF audit config: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	for _, p := range []string{auditPath, debugPath} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("jul check created %s on disk", p)
		}
	}

	// Legacy --check path is also strictly read-only.
	origArgs, origFlags, origUsage := os.Args, flag.CommandLine, flag.Usage
	t.Cleanup(func() { os.Args, flag.CommandLine, flag.Usage = origArgs, origFlags, origUsage })
	flag.CommandLine = flag.NewFlagSet("jul", flag.ContinueOnError)
	os.Args = []string{"jul", "--check", "--config", cfgFile}
	if code := run(); code != 0 {
		t.Fatalf("jul --check exit = %d, want 0", code)
	}
	if _, err := os.Stat(auditPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jul --check created %s on disk", auditPath)
	}

	// Concurrent audit writer is rejected at check time just as under governed jul serve, without creating files.
	badAudit := filepath.Join(dir, "concurrent-should-not-exist.log")
	badCfg := writeTemp(t, `
[waf]
enabled = true
inline_rules = """
SecAuditLogType Concurrent
SecAuditLogStorageDir `+filepath.ToSlash(dir)+`
SecAuditLog `+filepath.ToSlash(badAudit)+`
"""

[[servers]]
listen = "127.0.0.1:0"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`)
	code, out, errOut = capture(t, func() int { return cmdCheck([]string{"-config", badCfg, "-json"}) })
	if code != 1 || !strings.Contains(out, `"ok":false`) || errOut != "" {
		t.Fatalf("concurrent writer check: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(badAudit); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected concurrent check created %s", badAudit)
	}

	// Location-scoped WAF failure and legacy --check failure branches (missing secret, budget shortfall, missing root).
	locBadCfg := writeTemp(t, `
[[servers]]
listen = "127.0.0.1:0"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
    [servers.locations.waf]
    enabled = true
    inline_rules = "SecUnknownDirective nope"
`)
	if code, _, _ := capture(t, func() int { return cmdCheck([]string{"-config", locBadCfg}) }); code != 1 {
		t.Fatalf("location WAF failure code = %d, want 1", code)
	}

	for _, legacyCfg := range []string{
		writeTemp(t, "[admin]\nenabled = true\ntoken = \"${env:JUL_MISSING_LEGACY_758}\"\n[[servers]]\nlisten = \"127.0.0.1:0\"\n[[servers.locations]]\nmatch = { type = \"prefix\", path = \"/\" }\nreturn = 204\n"),
		writeTemp(t, wafBudgetTOML("1m")),
		writeTemp(t, "[[servers]]\nlisten = \"127.0.0.1:0\"\n[[servers.locations]]\nmatch = { type = \"prefix\", path = \"/\" }\nroot = \"/nonexistent/legacy-root-758\"\n"),
	} {
		flag.CommandLine = flag.NewFlagSet("jul", flag.ContinueOnError)
		os.Args = []string{"jul", "--check", "--config", legacyCfg}
		if code := run(); code != 1 {
			t.Fatalf("jul --check on %s = %d, want 1", legacyCfg, code)
		}
	}

	// Regression (Pass 4 #2, #3, #5):
	// - leading-whitespace SecAuditLog with multi-segment secret path must not leak directory prefix
	// - jul waf verify-assets must redact secrets in res.Mismatches
	// - unused global [waf] overridden by location enabled=false does not fail ValidateRuntimeConfig
	const segSecret = "multiseg-secret-758"
	t.Setenv("JUL_WAF_SEG_SECRET_758", "/missing/"+segSecret+"/audit.log")
	wsAuditCfg := writeTemp(t, `
[waf]
enabled = true
inline_rules = "SecAuditLog  ${env:JUL_WAF_SEG_SECRET_758}"
[[servers]]
listen = "127.0.0.1:0"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`)
	code, out, errOut = capture(t, func() int { return cmdCheck([]string{"-config", wsAuditCfg, "-json"}) })
	if code != 1 || strings.Contains(out+errOut, segSecret) {
		t.Fatalf("multisegment whitespace log path secret leaked: code=%d out=%q err=%q", code, out, errOut)
	}

	validRuleCfg := writeTemp(t, `
[waf]
enabled = true
inline_rules = "SecRule ARGS:x \"@streq 1\" \"id:47589,phase:2,deny,status:403\""
[[servers]]
listen = "127.0.0.1:0"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`)
	manifestPath := filepath.Join(dir, "manifest.json")
	if mCode, mOut, mErr := capture(t, func() int {
		return cmdWAFManifest([]string{"-config", validRuleCfg, "-out", manifestPath})
	}); mCode != 0 {
		t.Fatalf("cmdWAFManifest: code=%d out=%q err=%q", mCode, mOut, mErr)
	}
	brokenSecretCfg := writeTemp(t, `
[waf]
enabled = true
directives_files = ["${env:JUL_WAF_SEG_SECRET_758}"]
[[servers]]
listen = "127.0.0.1:0"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
`)
	for _, extra := range [][]string{nil, {"-json"}} {
		vArgs := append([]string{"-config", brokenSecretCfg, "-manifest", manifestPath}, extra...)
		vCode, vOut, vErr := capture(t, func() int { return cmdWAFVerifyAssets(vArgs) })
		if vCode != 1 || strings.Contains(vOut+vErr, segSecret) {
			t.Fatalf("cmdWAFVerifyAssets (%v) leaked secret: code=%d out=%q err=%q", extra, vCode, vOut, vErr)
		}
	}

	overriddenGlobalCfg := writeTemp(t, `
[waf]
enabled = true
inline_rules = "SecUnknownDirective unused_global"
[[servers]]
listen = "127.0.0.1:0"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 204
    [servers.locations.waf]
    enabled = false
`)
	if oCode, oOut, oErr := capture(t, func() int { return cmdCheck([]string{"-config", overriddenGlobalCfg}) }); oCode != 0 {
		t.Fatalf("unused overridden global WAF rejected: code=%d out=%q err=%q", oCode, oOut, oErr)
	}
}
