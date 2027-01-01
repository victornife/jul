// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"jul/internal/buildcaps"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/router"
)

var routeAssertExamples = filepath.Join("..", "..", "testdata", "route-assertions")

func runRouteAssert(t *testing.T, candidate, fixtures string) (int, routeAssertReport, string) {
	t.Helper()
	code, out, errOut := runWithArgs(t, "route-assert", "--config", candidate, "--fixtures", fixtures, "--json")
	var report routeAssertReport
	if errOut != "" {
		t.Fatalf("unexpected stderr: %s", errOut)
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid result: %v, stdout=%q", err, out)
	}
	return code, report, out
}

func routeAssertTempFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRouteAssertExamplesAgainstServingMatcher(t *testing.T) {
	fixtures := filepath.Join(routeAssertExamples, "assertions.toml")
	rawFixtures, err := os.ReadFile(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	var suite routeAssertSuite
	if err := toml.Unmarshal(rawFixtures, &suite); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"jul.toml", "shadowed.toml"} {
		t.Run(file, func(t *testing.T) {
			path := filepath.Join(routeAssertExamples, file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := config.Validate(cfg); err != nil {
				t.Fatalf("example must be a valid candidate: %v", err)
			}
			// Exercise the real handler dispatch without calling any configured
			// backend. It records the identity of the action it would have run.
			mark := func(_ config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Selected-Route", *loc.RouteID)
					w.WriteHeader(http.StatusNoContent)
				}), nil
			}
			rt, err := router.New(cfg, map[string]router.Builder{router.ActionProxy: mark, router.ActionReturn: mark}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			code, report, _ := runRouteAssert(t, path, fixtures)
			wantCode, wantCategory := 0, "passed"
			if file == "shadowed.toml" {
				wantCode, wantCategory = 1, "mismatch"
			}
			if code != wantCode || report.Category != wantCategory || report.Schema != "jul.route-assert.v1" ||
				report.CandidateSHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) || len(report.Cases) != len(suite.Cases) {
				t.Fatalf("exit=%d report=%+v", code, report)
			}
			for i, c := range suite.Cases {
				var wire strings.Builder
				target := c.Path
				if c.RawQuery != "" {
					target += "?" + c.RawQuery
				}
				fmt.Fprintf(&wire, "%s %s HTTP/1.1\r\nHost: %s\r\n", c.Method, target, c.Host)
				for _, field := range c.Headers {
					fmt.Fprintf(&wire, "%s: %s\r\n", field.Name, *field.Value)
				}
				wire.WriteString("\r\n")
				req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire.String())))
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				middleware.RequestID()(rt.For(cfg.Servers[0].Listen)).ServeHTTP(w, req)
				servingID := w.Header().Get("X-Selected-Route")
				actual := report.Cases[i].Actual
				if actual == nil || actual.Matched != (w.Code == http.StatusNoContent) || actual.RouteID != servingID {
					t.Errorf("%s: simulated %+v, serving selected %q with status %d", c.Name, actual, servingID, w.Code)
				}
			}
			first := report.Cases[0]
			if file == "shadowed.toml" && (first.Name != "write-item" || first.Category != "mismatch" ||
				*first.Expected.Upstream != "writer" || first.Actual == nil || first.Actual.Action != "proxy" || first.Actual.Upstream != "catalog") {
				t.Errorf("missing evidence of the shadowed write route: %+v", first)
			}
			if file == "shadowed.toml" {
				code, out, errOut := runWithArgs(t, "route-assert", "--config", path, "--fixtures", fixtures)
				if code != 1 || errOut != "" || !strings.Contains(out, report.CandidateSHA256) ||
					!strings.Contains(out, "write-item: mismatch") || !strings.Contains(out, `"upstream":"catalog"`) {
					t.Errorf("text exit=%d, stdout=%q, stderr=%q", code, out, errOut)
				}
			}
		})
	}
}

const oneRouteAssertCase = `
version = 1
[[cases]]
name = "read"
host = "example.test"
method = "HEAD"
path = "/old/%2e%2e/item"
expect = { matched = true, route_id = "item", action = "return" }
`

func TestRouteAssertListenerScope(t *testing.T) {
	path := routeAssertTempFile(t, `
[[servers]]
listen = "127.0.0.1:8080"
server_names = ["*.example.test"]
  [[servers.locations]]
  route_id = "fallback"
  match = { type = "prefix", path = "/" }
  return = 204
[[servers]]
listen = "127.0.0.1:8080"
server_names = ["example.test"]
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item", methods = ["GET"] }
  return = 204
[[servers]]
listen = "127.0.0.1:8081"
server_names = ["example.test"]
  [[servers.locations]]
  match = { type = "regex", path = "^/item$" }
  return = 204
`)
	fixtures := oneRouteAssertCase + `
[[cases]]
name = "exact-host-head-canonical-path"
listen = "127.0.0.1:8080"
host = "eXample.test:8080"
method = "HEAD"
path = "/old/%2e%2e/item"
expect = { matched = true, route_id = "item" }
[[cases]]
name = "wildcard-host"
listen = "127.0.0.1:8080"
host = "sub.example.test"
method = "GET"
path = "/item"
expect = { matched = true, route_id = "fallback" }
[[cases]]
name = "regex-other-listener"
listen = "127.0.0.1:8081"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = true, action = "return" }
[[cases]]
name = "unavailable-identity"
listen = "127.0.0.1:8081"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = true, route_id = "item" }
[[cases]]
name = "unknown-listener"
listen = "127.0.0.1:9000"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = false }
`
	code, report, _ := runRouteAssert(t, path, routeAssertTempFile(t, fixtures))
	if code != 2 || report.Category != "indeterminate" || len(report.Cases) != 6 {
		t.Fatalf("exit=%d report=%+v", code, report)
	}
	for i, category := range []string{"ambiguous", "passed", "passed", "passed", "unavailable", "unavailable"} {
		if got := report.Cases[i]; got.Category != category {
			t.Errorf("%s: got %+v, want %s", got.Name, got, category)
		}
	}
	if result := report.Cases[3]; result.Actual == nil || result.Actual.ServerIndex != 2 || result.Actual.RouteID != "" {
		t.Errorf("assertion inspected a route on the wrong listener: %+v", result)
	}
}

func TestRouteAssertOffline(t *testing.T) {
	const envName, secret = "JUL_ROUTE_ASSERT_TEST_SECRET", "fixture-secret-canary-7991"
	t.Setenv(envName, secret)
	missing := filepath.Join(t.TempDir(), "not-present")
	raw := fmt.Sprintf(`
[admin]
token = "${env:%s}"
[[servers]]
listen = %q
  [servers.tls]
  enabled = true
  cert = %q
  key = %q
    [servers.tls.client_auth]
    mode = "request"
    ca_file = %q

  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  proxy_pass = "https://upstream.example.invalid"
    [servers.locations.backend_tls]
    ca_mode = "system_and_file"
    ca_file = "${file:%s}"
    [servers.locations.auth.forward_auth]
    url = "https://auth.example.invalid/verify"
`, envName, "127.0.0.1:18081", missing, missing, missing, filepath.ToSlash(missing))
	candidate := routeAssertTempFile(t, raw)
	suite := strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "proxy"`, 1)
	fixtures := routeAssertTempFile(t, suite)
	var previous string
	for i := 0; i < 2; i++ {
		code, report, out := runRouteAssert(t, candidate, fixtures)
		if code != 0 || report.Category != "passed" || strings.Contains(out, secret) || strings.Contains(out, missing) {
			t.Fatalf("offline assertion: exit=%d, output=%s", code, out)
		}
		if i > 0 && out != previous {
			t.Fatal("JSON differs for identical inputs")
		}
		previous = out
	}
	if data, err := os.ReadFile(candidate); err != nil || string(data) != raw {
		t.Fatalf("candidate was changed: %v", err)
	}
	if data, err := os.ReadFile(fixtures); err != nil || string(data) != suite {
		t.Fatalf("fixture was changed: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("candidate's referenced file was unexpectedly created: %v", err)
	}
	t.Setenv("JUL_ROUTE_ASSERT_TEST_AUTH_URL", "https://auth.example.invalid/verify")
	unresolved := strings.Replace(raw, "https://auth.example.invalid/verify", "${env:JUL_ROUTE_ASSERT_TEST_AUTH_URL}", 1)
	code, report, out := runRouteAssert(t, routeAssertTempFile(t, unresolved), fixtures)
	if code != 2 || report.Category != "unavailable" || strings.Contains(out, "JUL_ROUTE_ASSERT_TEST_AUTH_URL") {
		t.Fatalf("candidate needing runtime inputs: exit=%d, output=%s", code, out)
	}
}

func TestRouteAssertInvalidInput(t *testing.T) {
	candidate := filepath.Join(routeAssertExamples, "jul.toml")
	fixtures := filepath.Join(routeAssertExamples, "assertions.toml")
	code, report, _ := runRouteAssert(t, "", fixtures)
	if code != 2 || report.Category != "invalid_input" || len(report.Cases) != 0 {
		t.Fatalf("implicit candidate: exit=%d report=%+v", code, report)
	}
	code, out, _ := runWithArgs(t, "route-assert", "--fixtures", fixtures)
	if code != 2 || !strings.Contains(out, "--config and --fixtures are required") {
		t.Errorf("missing candidate: exit=%d stdout=%q", code, out)
	}
	for _, selectCandidate := range []bool{true, false} {
		configPath, suitePath := candidate, fixtures
		if selectCandidate {
			configPath = t.TempDir()
		} else {
			suitePath = t.TempDir()
		}
		code, report, _ := runRouteAssert(t, configPath, suitePath)
		if code != 2 || len(report.Cases) != 0 {
			t.Errorf("non-file input evaluated: exit=%d report=%+v", code, report)
		}
	}
	for _, tc := range []struct{ name, raw string }{
		{"unknown-field", strings.Replace(oneRouteAssertCase, "method =", "methd =", 1)},
		{"unknown-version", strings.Replace(oneRouteAssertCase, "version = 1", "version = 2", 1)},
		{"invalid-name", strings.Replace(oneRouteAssertCase, `name = "read"`, `name = "not an identifier"`, 1)},
		{"missing-match", strings.Replace(oneRouteAssertCase, "matched = true, ", "", 1)},
		{"missing-host", strings.Replace(oneRouteAssertCase, `host = "example.test"`, "", 1)},
		{"unsupported-method", strings.Replace(oneRouteAssertCase, `method = "HEAD"`, `method = "CONNECT"`, 1)},
		{"bad-uri", strings.Replace(oneRouteAssertCase, "/old/%2e%2e/item", "/bad%ZZ", 1)},
		{"path-with-query", strings.Replace(oneRouteAssertCase, "/old/%2e%2e/item", "/item?query", 1)},
		{"malformed-query", oneRouteAssertCase + "raw_query = 'bad=%X'\n"},
		{"host-is-not-a-header", oneRouteAssertCase + "headers = [{ name = 'Host', value = 'other.example.test' }]\n"},
		{"no-match-with-action", strings.Replace(oneRouteAssertCase, "matched = true", "matched = false", 1)},
		{"unknown-action", strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "other"`, 1)},
		{"unresolved-expectation", strings.Replace(oneRouteAssertCase, `action = "return"`, `upstream = "${env:EXPECTED_UPSTREAM}"`, 1)},
		{"duplicate-name", oneRouteAssertCase + strings.TrimPrefix(oneRouteAssertCase, "\nversion = 1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, report, _ := runRouteAssert(t, candidate, routeAssertTempFile(t, tc.raw))
			if code != 2 || report.Category != "invalid_fixture" || len(report.Cases) != 0 || report.CandidateSHA256 == "" {
				t.Fatalf("exit=%d report=%+v", code, report)
			}
		})
	}

	raw, err := os.ReadFile(candidate)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTE_ASSERT_UNAVAILABLE", "/api/catalog/item")
	for _, tc := range []struct{ value, category string }{
		{`path = "unrecognized", type_typo = "exact"`, "invalid_candidate"},
		{`path = "/api/catalog/item", type = "unsupported"`, "invalid_candidate"},
		{`path = "${env:ROUTE_ASSERT_UNAVAILABLE}", type = "exact"`, "unavailable"},
	} {
		data := strings.Replace(string(raw), `type = "exact", path = "/api/catalog/item"`, tc.value, 1)
		code, report, out := runRouteAssert(t, routeAssertTempFile(t, data), fixtures)
		if code != 2 || report.Category != tc.category || strings.Contains(out, "ROUTE_ASSERT_UNAVAILABLE") {
			t.Errorf("exit=%d output=%s; want %s", code, out, tc.category)
		}
	}
	for _, tc := range []struct{ original, replacement, category string }{
		{`proxy_pass = "http://writer"`, "", "invalid_candidate"},
		{`listen = "127.0.0.1:18081"`, `listen = "${env:ROUTE_ASSERT_UNAVAILABLE}"`, "unavailable"},
		{`name = "catalog"`, `name = "${env:ROUTE_ASSERT_UNAVAILABLE}"`, "unavailable"},
	} {
		data := strings.Replace(string(raw), tc.original, tc.replacement, 1)
		code, report, out := runRouteAssert(t, routeAssertTempFile(t, data), fixtures)
		if code != 2 || report.Category != tc.category || strings.Contains(out, "ROUTE_ASSERT_UNAVAILABLE") {
			t.Errorf("exit=%d output=%s; want %s", code, out, tc.category)
		}
	}
}

func TestRouteAssertMismatchVersusUnavailable(t *testing.T) {
	candidate := routeAssertTempFile(t, `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  uwsgi_pass = "127.0.0.1:9000"
[[servers]]
listen = "127.0.0.1:8081"
redirect_https = 308
`)
	fixtures := `
version = 1
[[cases]]
name = "changed-action"
listen = "127.0.0.1:8080"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = true, action = "fastcgi" }
[[cases]]
name = "changed-upstream"
listen = "127.0.0.1:8080"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = true, upstream = "old-pool" }
[[cases]]
name = "unexpected-match"
listen = "127.0.0.1:8080"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = false }
[[cases]]
name = "listener-redirect-is-not-a-route"
listen = "127.0.0.1:8081"
host = "example.test"
method = "GET"
path = "/item"
expect = { matched = false }
`
	code, report, _ := runRouteAssert(t, candidate, routeAssertTempFile(t, fixtures))
	if code != 2 || report.Category != "indeterminate" || len(report.Cases) != 4 {
		t.Fatalf("exit=%d report=%+v", code, report)
	}
	for i, detail := range []string{"action differs", "upstream differs", "matched differs"} {
		result := report.Cases[i]
		if result.Category != "mismatch" || result.Detail != detail || result.Actual == nil || result.Actual.Action != "uwsgi" {
			t.Errorf("wrong mismatch evidence: %+v", result)
		}
	}
	if result := report.Cases[3]; result.Category != "unavailable" || result.Actual != nil || !strings.Contains(result.Detail, "HTTPS") {
		t.Errorf("listener intercept was treated as a route assertion: %+v", result)
	}
}

func TestRouteAssertBuildCapability(t *testing.T) {
	candidate := routeAssertTempFile(t, `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  grpc = true
  proxy_pass = "http://grpc.example.invalid"
`)
	fixtures := routeAssertTempFile(t, strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "grpc"`, 1))
	code, report, _ := runRouteAssert(t, candidate, fixtures)
	want := "unavailable"
	wantCode := 2
	if buildcaps.Compiled().GRPC {
		want, wantCode = "passed", 0
	}
	if code != wantCode || len(report.Cases) != 1 || report.Cases[0].Category != want {
		t.Fatalf("exit=%d report=%+v, want %s", code, report, want)
	}
	wasmCandidate := routeAssertTempFile(t, `
[plugins.main]
type = "handler"
path = "/not-loaded.wasm"
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  plugin = "main"
`)
	wasmFixture := routeAssertTempFile(t, strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "plugin"`, 1))
	code, report, _ = runRouteAssert(t, wasmCandidate, wasmFixture)
	want, wantCode = "unavailable", 2
	if buildcaps.Compiled().WASMPlugins {
		want, wantCode = "passed", 0
	}
	if code != wantCode || len(report.Cases) != 1 || report.Cases[0].Category != want {
		t.Fatalf("exit=%d report=%+v, want %s", code, report, want)
	}
}

func TestRouteAssertGeneratedRequestIDIsIndeterminate(t *testing.T) {
	candidate := routeAssertTempFile(t, `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item", headers = [{name = "x-request-id", op = "present"}] }
  return = 204
`)
	code, report, _ := runRouteAssert(t, candidate, routeAssertTempFile(t, oneRouteAssertCase))
	if code != 2 || len(report.Cases) != 1 || report.Cases[0].Category != "unavailable" {
		t.Fatalf("generated request ID: exit=%d, report=%+v", code, report)
	}
	withID := oneRouteAssertCase + `headers = [{ name = "X-Request-ID", value = "fixed-request-id" }]` + "\n"
	code, report, _ = runRouteAssert(t, candidate, routeAssertTempFile(t, withID))
	if code != 0 || report.Category != "passed" {
		t.Fatalf("fixed request ID: exit=%d, report=%+v", code, report)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestRouteAssertUnwritableResultsIsNotAPass(t *testing.T) {
	oldOut, oldErr := stdout, stderr
	var errOut strings.Builder
	stdout, stderr = failingWriter{}, &errOut
	t.Cleanup(func() { stdout, stderr = oldOut, oldErr })
	args := []string{"--config", filepath.Join(routeAssertExamples, "jul.toml"),
		"--fixtures", filepath.Join(routeAssertExamples, "assertions.toml")}
	for _, format := range [][]string{nil, {"--json"}} {
		errOut.Reset()
		if code := cmdRouteAssert(append(format, args...)); code != 2 || !strings.Contains(errOut.String(), "could not write results") {
			t.Errorf("%v: exit=%d stderr=%q", format, code, errOut.String())
		}
	}
}

func TestRouteAssertGRPCTranscodeUpstream(t *testing.T) {
	candidate := routeAssertTempFile(t, `
[[upstreams]]
name = "greeter"
servers = ["127.0.0.1:9000"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  [servers.locations.grpc_transcode]
  target = "greeter"
  use_reflection = true
`)
	fixtures := strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "grpc_transcode", upstream = "greeter"`, 1)
	_, report, _ := runRouteAssert(t, candidate, routeAssertTempFile(t, fixtures))
	if len(report.Cases) != 1 || report.Cases[0].Actual == nil || report.Cases[0].Actual.Upstream != "greeter" {
		t.Fatalf("report=%+v", report)
	}
}

func TestRouteAssertLiteralCGIPassIsNotNamedPool(t *testing.T) {
	candidate := routeAssertTempFile(t, `
[[upstreams]]
name = "writer"
servers = ["127.0.0.1:9000"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  route_id = "item"
  match = { type = "exact", path = "/item" }
  fastcgi_pass = "writer "
`)
	fixtures := strings.Replace(oneRouteAssertCase, `action = "return"`, `action = "fastcgi", upstream = "writer"`, 1)
	code, report, _ := runRouteAssert(t, candidate, routeAssertTempFile(t, fixtures))
	if code != 1 || len(report.Cases) != 1 || report.Cases[0].Detail != "upstream differs" {
		t.Fatalf("literal CGI pass should not select a named pool: exit=%d, report=%+v", code, report)
	}
}
