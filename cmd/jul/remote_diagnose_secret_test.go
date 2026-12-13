// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jul/internal/admin"
	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/server"
)

// TestRemoteDiagnoseNeverPrintsResolvedSecrets runs the CLI against the real
// admin route stack with a serving configuration whose targets were expanded
// from secret references. Neither text nor JSON output may carry the secret.
func TestRemoteDiagnoseNeverPrintsResolvedSecrets(t *testing.T) {
	const canary = "diag-cli-canary-41d2"
	t.Setenv("DIAG_CLI_TARGET", canary+".internal:18082")
	src := []byte(`
[[servers]]
listen = "127.0.0.1:18081"
[[servers.locations]]
match = { type = "exact", path = "/api/" }
proxy_pass = "http://ops:` + canary + `@127.0.0.1:18083/?key=` + canary + `"
[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://${env:DIAG_CLI_TARGET}"
[[servers.locations]]
match = { type = "exact", path = "/pool/" }
proxy_pass = "http://backend?token=` + canary + `"
[[servers.locations]]
match = { type = "exact", path = "/go/" }
redirect = "/login?next=` + canary + `#` + canary + `"
[[upstreams]]
name = "backend"
[[upstreams.servers]]
address = "127.0.0.1:18083"
`)
	raw, err := config.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	eff, err := config.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.ExpandSecrets(eff); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s := admin.New(config.AdminConfig{Enabled: true, Token: "diag-cli-secret-token-0000000000"}, nil, admin.Deps{
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: eff, RawConfig: raw, EffectiveVersion: "ev1:gen1", Generation: 1, ActivatedAt: now.Add(-time.Minute)}
		},
		BootID: func() string { return "boot-cli" },
		RecentLogs: func(int) []observability.LogEntry {
			return []observability.LogEntry{
				{Time: now, Method: "GET", Host: "127.0.0.1", Path: "/", Status: 502, RequestID: "diag-root", UpstreamReason: "upstream_connect_failed"},
				{Time: now, Method: "GET", Host: "127.0.0.1", Path: "/api/", Status: 200, RequestID: "diag-api"},
			}
		},
	})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "admin.token")
	if err := os.WriteFile(file, []byte("diag-cli-secret-token-0000000000"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--path", "/", "--request-id", "diag-root"}, "${env:DIAG_CLI_TARGET}"},
		{[]string{"--path", "/", "--request-id", "diag-root", "--json"}, "${env:DIAG_CLI_TARGET}"},
		{[]string{"--path", "/api/", "--request-id", "diag-api"}, "http://REDACTED@127.0.0.1:18083/?REDACTED"},
		{[]string{"--path", "/api/", "--request-id", "diag-api", "--json"}, "http://REDACTED@127.0.0.1:18083/?REDACTED"},
		{[]string{"--path", "/pool/"}, "proxy upstream backend"},
		{[]string{"--path", "/pool/", "--json"}, `"target":"http://backend?REDACTED","upstream":"backend"`},
		{[]string{"--path", "/go/"}, "redirect /login?REDACTED"},
		{[]string{"--path", "/go/", "--json"}, `"target":"/login?REDACTED"`},
	} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			args := append([]string{"--endpoint", ts.URL, "--token-file", file, "--host", "127.0.0.1:18081"}, tc.args...)
			if code := cmdRemoteDiagnose(args); code != 0 {
				t.Fatalf("%v: exit %d: %s", tc.args, code, errOut.String())
			}
			text := out.String() + errOut.String()
			if strings.Contains(text, canary) {
				t.Fatalf("%v leaked the secret:\n%s", tc.args, text)
			}
			if !strings.Contains(text, tc.want) {
				t.Fatalf("%v: missing %q in:\n%s", tc.args, tc.want, text)
			}
		})
	}
}
