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
	for _, tc := range [][]string{
		{"--path", "/", "--request-id", "diag-root"},
		{"--path", "/", "--request-id", "diag-root", "--json"},
		{"--path", "/api/", "--request-id", "diag-api"},
		{"--path", "/api/", "--request-id", "diag-api", "--json"},
	} {
		withRemoteOutput(t, func(out, errOut *bytes.Buffer) {
			args := append([]string{"--endpoint", ts.URL, "--token-file", file, "--host", "127.0.0.1:18081"}, tc...)
			if code := cmdRemoteDiagnose(args); code != 0 {
				t.Fatalf("%v: exit %d: %s", tc, code, errOut.String())
			}
			text := out.String() + errOut.String()
			if strings.Contains(text, canary) {
				t.Fatalf("%v leaked the secret:\n%s", tc, text)
			}
			if !strings.Contains(text, "${env:DIAG_CLI_TARGET}") && !strings.Contains(text, "REDACTED") {
				t.Fatalf("%v shows no published target:\n%s", tc, text)
			}
		})
	}
}
