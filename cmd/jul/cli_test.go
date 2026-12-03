// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"jul/internal/app"
	"jul/internal/config"
	"jul/internal/handler"
	"jul/internal/versionid"
)

// capture swaps the package output streams for buffers, runs fn, and returns the
// captured stdout and stderr. It restores the originals afterward.
func capture(t *testing.T, fn func() int) (code int, out, errOut string) {
	t.Helper()
	oldOut, oldErr := stdout, stderr
	var bo, be bytes.Buffer
	stdout, stderr = &bo, &be
	defer func() { stdout, stderr = oldOut, oldErr }()
	code = fn()
	return code, bo.String(), be.String()
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.toml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return path
}

const validConfig = `[compression]
enabled = true

[[servers]]
listen = ":8080"
read_timeout = "60s"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv"
`

const warnConfig = `[[servers]]
listen = ":8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv"
`

const invalidConfig = `[compression]
enabled = true

[[servers]]
listen = ":8080"
  [[servers.locations]]
  root = "/srv"
`

const invalidKnownValueConfig = `[global]
log_level = "verbose"
log_format = "yaml"
worker_threads = "0"

[[servers]]
listen = ":8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv"
`

// runtimePreflightConfig is structurally valid but references a missing htpasswd
// file so validateRuntimeConfig fails during the auth dry-run.
const runtimePreflightConfig = `[[servers]]
listen = ":8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/srv"
  auth = { basic = { file = "/nonexistent/htpasswd.txt" } }
`

func TestDispatchSubcommand(t *testing.T) {
	cases := map[string]bool{
		"lint": true, "fmt": true, "run": true, "serve": true, "import": true,
		"-config": false, "": false,
	}
	for arg, wantHandled := range cases {
		var args []string
		if arg != "" {
			args = []string{arg, "-h"}
		}
		// Only check the routing decision, not execution, for recognized verbs by
		// using an unknown flag that makes each handler return quickly.
		if arg == "lint" || arg == "fmt" || arg == "run" || arg == "import" || arg == "serve" {
			capture(t, func() int {
				handled, _ := dispatchSubcommand(args)
				if !handled {
					t.Errorf("dispatchSubcommand(%q) handled = false, want true", arg)
				}
				return 0
			})
			continue
		}
		handled, _ := dispatchSubcommand(args)
		if handled != wantHandled {
			t.Errorf("dispatchSubcommand(%q) handled = %v, want %v", arg, handled, wantHandled)
		}
	}
}

func TestCmdLintValid(t *testing.T) {
	path := writeTemp(t, validConfig)
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code != 0 {
		t.Errorf("exit code = %d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "is valid") {
		t.Errorf("expected 'is valid' in output:\n%s", out)
	}
}

func TestCmdLintInvalid(t *testing.T) {
	path := writeTemp(t, "")
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "error") {
		t.Errorf("expected an error in output:\n%s", out)
	}
}

// TestCmdLintReportsSurvivingFileOwnedArtifacts pins ADR 0019 §17.2's
// required lint finding: `jul lint` must surface managed-baseline sidecar
// files left behind by a failed file_owned cleanup, since they can carry
// literal configuration secrets and would otherwise stay invisible until
// the next restart tries the cleanup again.
func TestCmdLintReportsSurvivingFileOwnedArtifacts(t *testing.T) {
	path := writeTemp(t, validConfig)
	if err := app.NewManagedBaselineStore(path).CommitMark([]byte("a = 1\n"), "v1"); err != nil {
		t.Fatalf("CommitMark: %v", err)
	}
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code != 0 {
		t.Errorf("exit code = %d, want 0 (a warning alone, without -strict)\n%s", code, out)
	}
	if !strings.Contains(out, "managed-baseline artifacts survive") {
		t.Errorf("expected a surviving-artifacts warning in output:\n%s", out)
	}
}

func TestCLICommandsRejectInvalidKnownValuesConsistently(t *testing.T) {
	path := writeTemp(t, invalidKnownValueConfig)
	commands := []struct {
		name string
		run  func() int
	}{
		{"lint", func() int { return cmdLint([]string{"-config", path}) }},
		{"check", func() int { return cmdCheck([]string{"-config", path}) }},
		{"fmt", func() int { return cmdFmt([]string{"-config", path}) }},
	}
	for _, command := range commands {
		t.Run(command.name, func(t *testing.T) {
			code, out, errOut := capture(t, command.run)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			combined := out + errOut
			for _, want := range []string{
				`[global].log_level: invalid value "verbose"`,
				`[global].log_format: invalid value "yaml"`,
				`[global].worker_threads: invalid value "0"`,
			} {
				if !strings.Contains(combined, want) {
					t.Errorf("output missing %q:\n%s", want, combined)
				}
			}
		})
	}
}

func TestCmdLintStrictWarnings(t *testing.T) {
	path := writeTemp(t, warnConfig)
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path, "-strict"}) })
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (warnings under -strict)\n%s", code, out)
	}
	if !strings.Contains(out, "warning") {
		t.Errorf("expected a warning in output:\n%s", out)
	}
	// Without -strict the same config passes.
	code2, _, _ := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code2 != 0 {
		t.Errorf("non-strict exit code = %d, want 0", code2)
	}
}

func TestCmdLintQuietPreservesStrictExitStatus(t *testing.T) {
	path := writeTemp(t, warnConfig)
	code, out, errOut := capture(t, func() int { return cmdLint([]string{"-config", path, "-strict", "-quiet"}) })
	if code != 2 || out != "" || errOut != "" {
		t.Errorf("strict quiet lint: exit %d, stdout %q, stderr %q; want exit 2 and no output", code, out, errOut)
	}
	code, out, errOut = capture(t, func() int { return cmdLint([]string{"-config", path, "-quiet"}) })
	if code != 0 || out != "" || errOut != "" {
		t.Errorf("non-strict quiet lint: exit %d, stdout %q, stderr %q; want exit 0 and no output", code, out, errOut)
	}
}

func TestCmdLintInfoDoesNotFailStrict(t *testing.T) {
	path := writeTemp(t, strings.Replace(validConfig, "[compression]", "[global]\nconfig_authority = \"managed\"\n\n[compression]", 1))
	code, out, errOut := capture(t, func() int { return cmdLint([]string{"-config", path, "-strict"}) })
	if code != 0 || errOut != "" || !strings.Contains(out, "info: servers[0].locations[0]: route has no durable route_id") || !strings.Contains(out, "0 warning(s), 1 info") {
		t.Errorf("info-only strict lint: exit %d, stdout %q, stderr %q; want exit 0 with informational suggestion", code, out, errOut)
	}
}

func TestCmdLintParseError(t *testing.T) {
	path := writeTemp(t, "servers = [\n")
	code, _, errOut := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut, "line ") {
		t.Errorf("expected an annotated parse error with a line reference:\n%s", errOut)
	}
}

// TestCmdLintJSONSchema pins the `jul lint -json` contract: lowercase field
// names and a string severity ("warning"/"error"), never an enum ordinal, so
// automation can rely on a stable shape (Finding UX-1).
func TestCmdLintJSONSchema(t *testing.T) {
	path := writeTemp(t, warnConfig)
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path, "-json"}) })
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (warnings are not errors)\n%s", code, out)
	}

	// Raw-string assertions guard against regressions in key casing / severity type.
	if !strings.Contains(out, `"severity":"warning"`) {
		t.Errorf("expected string severity %q in JSON:\n%s", `"severity":"warning"`, out)
	}
	if strings.Contains(out, `"Severity"`) || strings.Contains(out, `"severity":0`) || strings.Contains(out, `"severity":1`) {
		t.Errorf("JSON must not use uppercase keys or a numeric severity:\n%s", out)
	}

	// Decode into a mirror of the documented schema and assert the shape.
	var got struct {
		Source   string   `json:"source"`
		Errors   []string `json:"errors"`
		Warnings []struct {
			Severity string `json:"severity"`
			Field    string `json:"field"`
			Message  string `json:"message"`
			Hint     string `json:"hint"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if got.Source == "" {
		t.Errorf("expected a non-empty source field:\n%s", out)
	}
	if len(got.Warnings) == 0 {
		t.Fatalf("expected at least one warning:\n%s", out)
	}
	for i, w := range got.Warnings {
		if w.Severity != "warning" && w.Severity != "error" {
			t.Errorf("warnings[%d].severity = %q, want %q or %q", i, w.Severity, "warning", "error")
		}
		if w.Message == "" {
			t.Errorf("warnings[%d].message is empty", i)
		}
	}
}

func TestCmdFmtStdout(t *testing.T) {
	path := writeTemp(t, validConfig)
	code, out, _ := capture(t, func() int { return cmdFmt([]string{"-config", path}) })
	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !strings.Contains(out, "[[servers]]") {
		t.Errorf("expected canonical TOML on stdout:\n%s", out)
	}
	if _, err := config.Parse([]byte(out)); err != nil {
		t.Errorf("formatted output does not parse: %v", err)
	}
	// The source file is untouched without -w.
	orig, _ := os.ReadFile(path)
	if string(orig) != validConfig {
		t.Error("cmd fmt without -w must not modify the file")
	}
}

// TestCmdFmtOmitsReservedAndEmptyTables pins the UX-2 fix: a minimal static
// config declares no upstreams, streams, or plugins, so canonical `jul fmt`
// output must not surface any of them.
func TestCmdFmtOmitsReservedAndEmptyTables(t *testing.T) {
	path := writeTemp(t, validConfig)
	code, out, _ := capture(t, func() int { return cmdFmt([]string{"-config", path}) })
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\n%s", code, out)
	}
	for _, banned := range []string{"upstreams = []", "stream = []", "[plugins]"} {
		if strings.Contains(out, banned) {
			t.Errorf("canonical fmt output must not contain %q:\n%s", banned, out)
		}
	}
	if _, err := config.Parse([]byte(out)); err != nil {
		t.Errorf("formatted output does not parse: %v", err)
	}
}

func TestCmdFmtWriteIdempotent(t *testing.T) {
	path := writeTemp(t, validConfig)
	if code, _, errOut := capture(t, func() int { return cmdFmt([]string{"-config", path, "-w"}) }); code != 0 {
		t.Fatalf("first fmt -w exit = %d: %s", code, errOut)
	}
	after1, _ := os.ReadFile(path)
	if code, _, errOut := capture(t, func() int { return cmdFmt([]string{"-config", path, "-w"}) }); code != 0 {
		t.Fatalf("second fmt -w exit = %d: %s", code, errOut)
	}
	after2, _ := os.ReadFile(path)
	if !bytes.Equal(after1, after2) {
		t.Errorf("fmt -w not idempotent:\n--- first ---\n%s\n--- second ---\n%s", after1, after2)
	}
}

// TestCmdFmtDiffNoChange verifies that -diff exits 0 and produces no output
// when the file is already in canonical form.
func TestCmdFmtDiffNoChange(t *testing.T) {
	// Write a file in canonical form by first formatting it with -w, then
	// diff-ing it: a second -diff pass must exit 0 (no changes).
	path := writeTemp(t, validConfig)
	capture(t, func() int { return cmdFmt([]string{"-config", path, "-w"}) })
	code, out, _ := capture(t, func() int { return cmdFmt([]string{"-config", path, "-diff"}) })
	if code != 0 {
		t.Errorf("-diff exit code = %d on already-canonical file, want 0; stdout:\n%s", code, out)
	}
	if out != "" {
		t.Errorf("-diff produced output on already-canonical file, want empty:\n%s", out)
	}
}

// TestCmdFmtDiffChanges verifies that -diff exits 1 and emits a unified diff
// when the file differs from its canonical form.
func TestCmdFmtDiffChanges(t *testing.T) {
	// Write a non-canonical config (extra whitespace / ordering that fmt will
	// normalise) — the raw validConfig fixture has comments/ordering that
	// canonical marshal will change.
	path := writeTemp(t, validConfig)
	code, out, _ := capture(t, func() int { return cmdFmt([]string{"-config", path, "-diff"}) })
	if code != 1 {
		t.Fatalf("-diff exit code = %d on non-canonical file, want 1", code)
	}
	if !strings.Contains(out, "---") || !strings.Contains(out, "+++") || !strings.Contains(out, "@@") {
		t.Errorf("-diff output does not look like a unified diff:\n%s", out)
	}
}

// TestCmdServeMissingConfig verifies that `jul serve` exits 1 with an actionable
// message when the config file does not exist.
func TestCmdServeMissingConfig(t *testing.T) {
	code, _, errOut := capture(t, func() int {
		return cmdServe([]string{"-config", "/nonexistent/path/server.toml"})
	})
	if code != 1 {
		t.Errorf("cmdServe missing config exit = %d, want 1", code)
	}
	if !strings.Contains(errOut, "no configuration file") {
		t.Errorf("missing-config error missing 'no configuration file': %q", errOut)
	}
	if !strings.Contains(errOut, "jul run") {
		t.Errorf("missing-config error should suggest 'jul run': %q", errOut)
	}
}

func TestCmdRunRequiresTarget(t *testing.T) {
	if code, _, _ := capture(t, func() int { return cmdRun(nil) }); code != 2 {
		t.Errorf("cmdRun() with no target exit = %d, want 2", code)
	}
	if code, _, errOut := capture(t, func() int { return cmdRun([]string{"--serve", "x", "--proxy", "y"}) }); code != 2 {
		t.Errorf("cmdRun() with both flags exit = %d, want 2: %s", code, errOut)
	}
}

func TestCmdRunFirstRunStartupFailure(t *testing.T) {
	isolatePlatformKeyEnvironment(t, canonicalKeyTestDirectory(t))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	code, _, errOut := capture(t, func() int {
		return cmdRun([]string{"--serve", t.TempDir(), "--listen", listener.Addr().String()})
	})
	if code != 1 || !strings.Contains(errOut, "process-only effective-version context") {
		t.Fatalf("occupied first-run listener: code=%d stderr=%q", code, errOut)
	}
}

func TestCmdRunMissingEnvironmentKeyFailsClosed(t *testing.T) {
	t.Setenv(versionid.Environment, filepath.Join(canonicalKeyTestDirectory(t), "missing.key"))
	code, _, errOut := capture(t, func() int {
		return cmdRun([]string{"--serve", t.TempDir(), "--listen", "127.0.0.1:0"})
	})
	if code != 1 || !strings.Contains(errOut, "effective version key unavailable") ||
		strings.Contains(errOut, "process-only") {
		t.Fatalf("missing override must fail before startup: code=%d stderr=%q", code, errOut)
	}
}

func TestRunEffectiveVersionsKeySelection(t *testing.T) {
	state := canonicalKeyTestDirectory(t)
	isolatePlatformKeyEnvironment(t, state)
	platformPath, err := versionid.PlatformDefaultPath()
	if err != nil {
		t.Fatal(err)
	}

	first, ephemeral, err := runEffectiveVersions("", "127.0.0.1:8080")
	if err != nil || !ephemeral {
		t.Fatalf("first loopback launch: context=%v ephemeral=%v err=%v", first, ephemeral, err)
	}
	second, ephemeral, err := runEffectiveVersions("", "[::1]:8080")
	if err != nil || !ephemeral {
		t.Fatalf("second loopback launch: context=%v ephemeral=%v err=%v", second, ephemeral, err)
	}
	if first.ID() == second.ID() {
		t.Fatal("independent keyless launches unexpectedly reused an effective-version context")
	}
	if _, err := os.Lstat(platformPath); !os.IsNotExist(err) {
		t.Fatalf("keyless launch created platform key: %v", err)
	}
	entries, err := os.ReadDir(state)
	if err != nil || len(entries) != 0 {
		t.Fatalf("keyless launch created state: entries=%v err=%v", entries, err)
	}

	for _, listen := range []string{":8080", "0.0.0.0:8080", "localhost:8080", "192.0.2.1:8080"} {
		if ctx, ephemeral, err := runEffectiveVersions("", listen); err == nil || ctx != nil || ephemeral {
			t.Errorf("listener %q without a key: context=%v ephemeral=%v err=%v", listen, ctx, ephemeral, err)
		} else if !strings.Contains(err.Error(), "provision, select, or restore a protected key") {
			t.Errorf("listener %q diagnostic is not actionable: %v", listen, err)
		}
	}
}

func TestRunEffectiveVersionsExplicitPrecedenceAndFailClosed(t *testing.T) {
	state := canonicalKeyTestDirectory(t)
	isolatePlatformKeyEnvironment(t, state)
	defaultPath, err := versionid.PlatformDefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	defaultContext, err := versionid.Init(defaultPath)
	if err != nil {
		t.Fatal(err)
	}

	envPath := filepath.Join(canonicalKeyTestDirectory(t), "env.key")
	envContext, err := versionid.Init(envPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(versionid.Environment, envPath)
	explicitPath := filepath.Join(canonicalKeyTestDirectory(t), "flag.key")
	flagContext, err := versionid.Init(explicitPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, flagPath, wantID string
	}{
		{name: "flag overrides environment", flagPath: explicitPath, wantID: flagContext.ID()},
		{name: "environment overrides platform default", wantID: envContext.ID()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ephemeral, err := runEffectiveVersions(tc.flagPath, ":8080")
			if err != nil || ephemeral || got.ID() != tc.wantID {
				t.Fatalf("selected context=%v ephemeral=%v err=%v, want ID %s", got, ephemeral, err, tc.wantID)
			}
		})
	}

	missing := filepath.Join(t.TempDir(), "missing.key")
	if got, ephemeral, err := runEffectiveVersions(missing, "127.0.0.1:8080"); err == nil || got != nil || ephemeral {
		t.Fatalf("missing explicit key fell back: context=%v ephemeral=%v err=%v", got, ephemeral, err)
	}

	t.Setenv(versionid.Environment, "")
	got, ephemeral, err := runEffectiveVersions("", ":8080")
	if err != nil || ephemeral || got.ID() != defaultContext.ID() {
		t.Fatalf("platform default selection: context=%v ephemeral=%v err=%v", got, ephemeral, err)
	}
}

func TestRunEffectiveVersionsNormalizesEnvironmentOverride(t *testing.T) {
	dir := canonicalKeyTestDirectory(t)
	want, err := versionid.Init(filepath.Join(dir, "env.key"))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv(versionid.Environment, filepath.FromSlash("missing/../env.key"))
	configured, err := versionid.LoadDefault()
	if err != nil {
		t.Fatalf("configured serving rejected relative key override: %v", err)
	}
	got, ephemeral, err := runEffectiveVersions("", "127.0.0.1:8080")
	if err != nil || ephemeral || got.ID() != want.ID() || got.ID() != configured.ID() {
		t.Fatalf("relative key override: context=%v ephemeral=%v err=%v, want ID %s", got, ephemeral, err, want.ID())
	}
}

func canonicalKeyTestDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunEffectiveVersionsRejectsUnsafeMissingDefault(t *testing.T) {
	t.Run("non-directory ancestor", func(t *testing.T) {
		state := filepath.Join(canonicalKeyTestDirectory(t), "not-a-directory")
		if err := os.WriteFile(state, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		isolatePlatformKeyEnvironment(t, state)
		if ctx, ephemeral, err := runEffectiveVersions("", "127.0.0.1:8080"); err == nil || ctx != nil || ephemeral {
			t.Fatalf("invalid missing default accepted: context=%v ephemeral=%v err=%v", ctx, ephemeral, err)
		}
	})
	t.Run("world-writable ancestor", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix permission bits are not Windows ACLs")
		}
		state := filepath.Join(canonicalKeyTestDirectory(t), "unsafe")
		if err := os.Mkdir(state, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(state, 0o777); err != nil {
			t.Fatal(err)
		}
		isolatePlatformKeyEnvironment(t, state)
		if ctx, ephemeral, err := runEffectiveVersions("", "127.0.0.1:8080"); err == nil || ctx != nil || ephemeral {
			t.Fatalf("unsafe missing default accepted: context=%v ephemeral=%v err=%v", ctx, ephemeral, err)
		}
	})
}

func isolatePlatformKeyEnvironment(t *testing.T, state string) {
	t.Helper()
	t.Setenv(versionid.Environment, "")
	switch runtime.GOOS {
	case "windows":
		t.Setenv("AppData", state)
	case "darwin":
		t.Setenv("HOME", state)
	default:
		t.Setenv("XDG_STATE_HOME", state)
	}
}

// `jul run` warns once on stderr when it binds beyond loopback (#511).
func TestNoticeExposedListen(t *testing.T) {
	for listen, want := range map[string]bool{
		":8080":          true,
		"0.0.0.0:8080":   true,
		"[::]:8080":      true,
		"192.0.2.10:80":  true,
		"127.0.0.1:8080": false,
		"[::1]:8080":     false,
		"localhost:8080": false,
	} {
		var b strings.Builder
		noticeExposedListen(&b, listen)
		if got := strings.HasPrefix(b.String(), "notice: listening on "+listen); got != want {
			t.Errorf("listen %q: notice %q, want printed=%v", listen, b.String(), want)
		}
	}
}

func TestZeroConfigServesDirectory(t *testing.T) {
	// The static handler keeps an os.Root directory handle open for its whole
	// lifetime (path-traversal protection) and exposes no Close, so on Windows
	// the directory cannot be removed while the handler exists. Use a manual
	// temp dir with best-effort cleanup rather than t.TempDir (whose cleanup
	// would fail on the still-open handle).
	dir, err := os.MkdirTemp("", "zeroconf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) // best-effort; handle releases at process exit
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>zero-config</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.ServeDir(dir, ":8080")
	h, err := handler.NewStaticWithOptions(cfg.Servers[0], cfg.Servers[0].Locations[0], handler.StaticOptions{})
	if err != nil {
		t.Fatalf("build static handler: %v", err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "zero-config") {
		t.Errorf("unexpected body: %q", body)
	}
}

func TestCmdCheckInvalidNoJson(t *testing.T) {
	path := writeTemp(t, invalidConfig)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if out != "" {
		t.Errorf("expected no stdout output, got: %q", out)
	}
	if !strings.Contains(errOut, "error") && !strings.Contains(errOut, "Error") {
		t.Errorf("expected error text in stderr, got: %q", errOut)
	}
}

func TestCmdCheckInvalidJson(t *testing.T) {
	path := writeTemp(t, invalidConfig)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path, "-json"}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if errOut != "" {
		t.Errorf("expected no stderr output in json mode, got: %q", errOut)
	}
	if !strings.Contains(out, `"ok":false`) {
		t.Errorf("expected ok=false in JSON output: %s", out)
	}
	if !strings.Contains(out, `"errors":`) {
		t.Errorf("expected errors array in JSON output: %s", out)
	}
}

func TestCmdCheckValid(t *testing.T) {
	path := writeTemp(t, strings.Replace(validConfig, "/srv", filepath.ToSlash(t.TempDir()), 1))
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path}) })
	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "is valid (structural + runtime)") {
		t.Errorf("expected validation success message, got stdout: %q", out)
	}
	if errOut != "" {
		t.Errorf("expected no stderr, got: %q", errOut)
	}
}

func TestCmdCheckEnabledDownloadPacing(t *testing.T) {
	cfg := strings.Replace(validConfig, "/srv", filepath.ToSlash(t.TempDir()), 1)
	cfg += "\n[download_pacing]\nenabled = true\nrate_bytes_per_second = 262144\nburst_bytes = 65536\n"
	path := writeTemp(t, cfg)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path, "-json"}) })
	if code != 0 || errOut != "" || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestCmdCheckInvalidNoJSON(t *testing.T) {
	path := writeTemp(t, invalidConfig)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if out != "" {
		t.Errorf("expected no stdout output, got: %q", out)
	}
	if !strings.Contains(errOut, "error") && !strings.Contains(errOut, "Error") {
		t.Errorf("expected error text in stderr, got: %q", errOut)
	}
}

func TestCmdCheckInvalidJSON(t *testing.T) {
	path := writeTemp(t, invalidConfig)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path, "-json"}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if errOut != "" {
		t.Errorf("expected no stderr output in json mode, got: %q", errOut)
	}
	if !strings.Contains(out, `"ok":false`) {
		t.Errorf("expected ok=false in JSON output: %s", out)
	}
	if !strings.Contains(out, `"errors":`) {
		t.Errorf("expected errors array in JSON output: %s", out)
	}
}

func TestCmdCheckValidQuiet(t *testing.T) {
	path := writeTemp(t, strings.Replace(validConfig, "/srv", filepath.ToSlash(t.TempDir()), 1))
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path, "-quiet"}) })
	if code != 0 {
		t.Errorf("exit code = %d, want 0\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if out != "" {
		t.Errorf("expected no output with -quiet, got stdout: %q", out)
	}
	if errOut != "" {
		t.Errorf("expected no stderr with -quiet, got: %q", errOut)
	}
}

func TestCmdCheckRuntimePreflightFailure(t *testing.T) {
	path := writeTemp(t, runtimePreflightConfig)
	code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", path}) })
	if code != 1 {
		t.Errorf("exit code = %d, want 1 (runtime preflight failure)\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(errOut, "basic auth") {
		t.Errorf("expected stderr to mention basic auth error; got:\n%s", errOut)
	}
}

func TestCmdCheckRejectsMissingStaticRoot(t *testing.T) {
	missing := filepath.ToSlash(filepath.Join(t.TempDir(), "missing"))
	path := writeTemp(t, strings.Replace(validConfig, `root = "/srv"`, `root = "`+missing+`"`, 1))
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"text", nil},
		{"json", []string{"-json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"-config", path}, tc.args...)
			code, out, errOut := capture(t, func() int { return cmdCheck(args) })
			if code != 1 || !strings.Contains(out+errOut, "static root") {
				t.Fatalf("missing root: exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			if tc.name == "json" {
				var result struct {
					OK    bool   `json:"ok"`
					Error string `json:"error"`
				}
				if err := json.Unmarshal([]byte(out), &result); err != nil || result.OK || result.Error == "" || errOut != "" {
					t.Fatalf("invalid JSON failure: result %+v, parse error %v, stderr %q", result, err, errOut)
				}
			}
		})
	}
}

func TestCmdCheckTemplateSkipsStaticRoot(t *testing.T) {
	missing := filepath.ToSlash(filepath.Join(t.TempDir(), "missing"))
	path := writeTemp(t, strings.Replace(validConfig, `root = "/srv"`, `root = "`+missing+`"`, 1))
	code, out, errOut := capture(t, func() int {
		return cmdCheck([]string{"-config", path, "-skip-static-roots", "-quiet"})
	})
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("template validation: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// insecureBackendConfig disables backend certificate verification, which Lint
// reports at error severity.
const insecureBackendConfig = `
[[servers]]
listen = "127.0.0.1:8080"

  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "https://api"

[[upstreams]]
name = "api"
servers = ["10.0.0.1:8443"]

  [upstreams.backend_tls]
  insecure_skip_verify = true
`

// TestCmdLintFailsOnInsecureBackendWithoutStrict pins the contract from
// ADR 0016 §8: a lint finding at error severity fails the command even without
// -strict, while Validate (and therefore `jul check`) still accepts the
// configuration so the emergency path remains usable.
func TestCmdLintFailsOnInsecureBackendWithoutStrict(t *testing.T) {
	path := writeTemp(t, insecureBackendConfig)

	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path}) })
	if code != 1 {
		t.Fatalf("lint exit code = %d, want 1 without -strict\n%s", code, out)
	}
	if !strings.Contains(out, "not authenticated") {
		t.Errorf("output does not explain the finding:\n%s", out)
	}
	if !strings.Contains(out, "1 error(s)") {
		t.Errorf("summary does not count the finding as an error:\n%s", out)
	}

	if code, out, _ := capture(t, func() int { return cmdCheck([]string{"-config", path}) }); code != 0 {
		t.Errorf("check exit code = %d, want 0: an insecure mode must stay usable\n%s", code, out)
	}

	// -quiet suppresses warnings, not errors.
	code, out, _ = capture(t, func() int { return cmdLint([]string{"-config", path, "-quiet"}) })
	if code != 1 || !strings.Contains(out, "not authenticated") {
		t.Errorf("-quiet hid an error-severity finding: exit %d\n%s", code, out)
	}
}

func TestCmdLintJSONCarriesInsecureBackendSeverity(t *testing.T) {
	path := writeTemp(t, insecureBackendConfig)
	code, out, _ := capture(t, func() int { return cmdLint([]string{"-config", path, "-json"}) })
	if code != 1 {
		t.Fatalf("exit code = %d, want 1\n%s", code, out)
	}
	var parsed struct {
		Warnings []struct {
			Severity string `json:"severity"`
			Field    string `json:"field"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	var found bool
	for _, w := range parsed.Warnings {
		if strings.Contains(w.Field, "backend_tls") {
			found = true
			if w.Severity != "error" {
				t.Errorf("severity = %q, want error", w.Severity)
			}
		}
	}
	if !found {
		t.Fatalf("no backend_tls finding in JSON output:\n%s", out)
	}
}

func TestCmdCheckRedactsResolvedSecretsInTextAndJSON(t *testing.T) {
	const envSecret = "env-secret-canary-758"
	const fileSecret = "file-secret-canary-758"
	t.Setenv("JUL_CHECK_ENV_SECRET_758", envSecret)
	secretFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secretFile, []byte(fileSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileRef := "${file:" + filepath.ToSlash(secretFile) + "}"

	cases := []struct {
		name string
		toml string
	}{
		{
			name: "structural_validate_after_resolve",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [servers.tls]
  enabled = true
  cert = "/nonexistent/cert.pem"
  key = "/nonexistent/key.pem"
  [servers.tls.client_auth]
  mode = "require"
  ca_file = "/nonexistent/${env:JUL_CHECK_ENV_SECRET_758}/ca.pem"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 200
`,
		},
		{
			name: "runtime_auth_basic_after_resolve",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 200
    [servers.locations.auth.basic]
    file = "/nonexistent/` + fileRef + `/htpasswd"
`,
		},
		{
			name: "static_root_open_after_resolve",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/nonexistent/${env:JUL_CHECK_ENV_SECRET_758}/public"
`,
		},
		{
			name: "missing_secret_ref",
			toml: `
[admin]
enabled = true
token = "${env:JUL_CHECK_MISSING_SECRET_758}"
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  return = 200
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := writeTemp(t, tc.toml)
			for _, jsonMode := range []bool{false, true} {
				args := []string{"-config", cfgPath}
				if jsonMode {
					args = append(args, "-json")
				}
				code, out, errOut := capture(t, func() int { return cmdCheck(args) })
				if code != 1 {
					t.Fatalf("json=%v: exit=%d, want 1 (stdout=%q stderr=%q)", jsonMode, code, out, errOut)
				}
				combined := out + "\n" + errOut
				if strings.Contains(combined, envSecret) || strings.Contains(combined, fileSecret) {
					t.Fatalf("json=%v: secret leaked in output: %s", jsonMode, combined)
				}
			}
		})
	}

	// Resolved secret containing "${...}" must pass jul check without second-order expansion or partial leak.
	const braceSecret = "tok-${notascheme:inner}-end"
	t.Setenv("JUL_CHECK_BRACE_SECRET_758", braceSecret)
	validDir := filepath.ToSlash(t.TempDir())
	braceValid := writeTemp(t, `
[admin]
enabled = true
listen = "127.0.0.1:9090"
token = "${env:JUL_CHECK_BRACE_SECRET_758}"
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "`+validDir+`"
`)
	if code, out, errOut := capture(t, func() int { return cmdCheck([]string{"-config", braceValid}) }); code != 0 {
		t.Fatalf("brace secret valid config failed: code=%d stdout=%q stderr=%q", code, out, errOut)
	}

	// Secret containing quotes and backslashes must remain redacted even in %q-formatted errors.
	const quotedEnvSecret = `qtok"slash\tab` + "\tcanary-tail"
	t.Setenv("JUL_CHECK_QUOTED_SECRET_758", quotedEnvSecret)
	quotedInvalid := writeTemp(t, `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  root = "/nonexistent/${env:JUL_CHECK_QUOTED_SECRET_758}/public"
`)
	for _, args := range [][]string{{"-config", quotedInvalid}, {"-config", quotedInvalid, "-json"}} {
		code, out, errOut := capture(t, func() int { return cmdCheck(args) })
		if code != 1 || strings.Contains(out+errOut, "qtok") || strings.Contains(out+errOut, "canary-tail") {
			t.Fatalf("quoted secret leaked for %v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}

	// Regression (Pass 5 #3): URL host extracted by proxy_pass validator must remain redacted.
	t.Setenv("JUL_CHECK_URL_SECRET_758", "http://secret-upstream-host-758/v1")
	urlInvalid := writeTemp(t, `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "${env:JUL_CHECK_URL_SECRET_758}"
`)
	for _, args := range [][]string{{"-config", urlInvalid}, {"-config", urlInvalid, "-json"}} {
		code, out, errOut := capture(t, func() int { return cmdCheck(args) })
		if code != 1 || strings.Contains(out+errOut, "secret-upstream-host-758") {
			t.Fatalf("URL host secret leaked for %v: code=%d out=%q err=%q", args, code, out, errOut)
		}
	}
}
