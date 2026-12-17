// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build mcp

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"jul/internal/adminapi"
	"jul/internal/adminclient"
	"jul/internal/buildcaps"
)

type failedMCPTransport struct{}

func TestMCPProfileTimeout(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(profile, []byte(`{"profiles":{"reader":{"endpoint":"http://127.0.0.1:1","timeout":"125ms"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want time.Duration
	}{
		{"profile", nil, 125 * time.Millisecond},
		{"override", []string{"--timeout", "2s"}, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, common, _, _ := newMCPFlagSet()
			if err := fs.Parse(append([]string{"--profile", "reader"}, tc.args...)); err != nil {
				t.Fatal(err)
			}
			opts := common.connectionOptions(mcpTokenInput{})
			opts.ProfilesFile = profile
			opts.Getenv = func(string) string { return "" }
			cfg, _, err := adminclient.ResolveConnection(opts)
			if err != nil || cfg.Timeout != tc.want {
				t.Fatalf("resolved timeout = %v, want %v (%v)", cfg.Timeout, tc.want, err)
			}
		})
	}
}

func (failedMCPTransport) Connect(context.Context) (mcp.Connection, error) {
	return nil, errors.New("private frame")
}

func TestMCPCommandRequirements(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"missing target", nil, 2},
		{"positional", []string{"target"}, 2},
		{"both targets", []string{"--profile", "dev", "--endpoint", "http://127.0.0.1:1"}, 2},
		{"missing credential", []string{"--endpoint", "http://127.0.0.1:1"}, 2},
		{"stdin token", []string{"--endpoint", "http://127.0.0.1:1", "--token-file", "-"}, 2},
		{"unknown flag", []string{"--x"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, got := dispatchSubcommand(append([]string{"mcp"}, tc.args...))
			if got != tc.code {
				t.Fatalf("mcp exit = %d, want %d", got, tc.code)
			}
		})
	}
}

func TestMCPDocsOnlyDoesNotResolveTargetAndRejectsConnectionFlags(t *testing.T) {
	withCLIOutput(t, func(_ *bytes.Buffer, errOut *bytes.Buffer) {
		if code := runMCP([]string{"--docs-only"}, failedMCPTransport{}); code != 1 ||
			!strings.Contains(errOut.String(), "protocol connection failed") {
			t.Fatalf("docs-only startup resolved or required a target: exit %d, stderr %q", code, errOut)
		}
	})
	for _, args := range [][]string{
		{"--docs-only", "--profile", "missing"},
		{"--docs-only", "--endpoint", "http://127.0.0.1:1"},
		{"--docs-only", "--token-file", "missing"},
		{"--docs-only", "--ca-file", "missing"},
		{"--docs-only", "--client-cert", "missing"},
		{"--docs-only", "--client-key", "missing"},
		{"--docs-only", "--timeout", "1s"},
		{"--docs-only", "--allow-diagnose=false"},
	} {
		withCLIOutput(t, func(_ *bytes.Buffer, errOut *bytes.Buffer) {
			if code := runMCP(args, failedMCPTransport{}); code != 2 ||
				!strings.Contains(errOut.String(), "--docs-only cannot be combined") {
				t.Errorf("docs-only accepted explicit connection options %v: exit %d, stderr %q", args, code, errOut)
			}
		})
	}
	withCLIOutput(t, func(out, _ *bytes.Buffer) {
		if code := runMCP([]string{"--docs-only", "--help"}, failedMCPTransport{}); code != 0 ||
			!strings.Contains(out.String(), "--docs-only") {
			t.Fatalf("docs-only help exit %d, stdout %q", code, out)
		}
	})
}

func TestMCPTransportFailureDoesNotExposeFrame(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "reader.token")
	if err := os.WriteFile(tokenPath, []byte("test-mcp-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	withCLIOutput(t, func(out, errOut *bytes.Buffer) {
		code := runMCP([]string{"--endpoint", "http://127.0.0.1:1", "--token-file", tokenPath}, failedMCPTransport{})
		if code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "protocol connection failed") || strings.Contains(errOut.String(), "private frame") {
			t.Fatalf("exit %d, stdout=%q stderr=%q", code, out, errOut)
		}
	})
}

func TestMCPStdioCommand(t *testing.T) {
	t.Setenv("JUL_MCP_TEST_COMMAND", "1")
	t.Setenv("JUL_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("JUL_TOKEN_FILE", "-")
	if !buildcaps.Compiled().MCP {
		t.Fatal("MCP capability was not published")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/status" || r.Header.Get("Authorization") != "Bearer test-mcp-token" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(adminapi.StatusResponse{Ready: true}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	tokenPath := filepath.Join(t.TempDir(), "reader.token")
	if err := os.WriteFile(tokenPath, []byte("test-mcp-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPStdioSubprocess$", "--", "mcp",
		"--endpoint", server.URL, "--token-file", tokenPath)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_status"})
	if err != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("stdio get_status = %+v, %v", result, err)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil || !strings.Contains(string(data), `"ready":true`) {
		t.Fatalf("unexpected status: %s (%v)", data, err)
	}
}

func TestMCPDocsOnlyStdioCommand(t *testing.T) {
	t.Setenv("JUL_MCP_TEST_COMMAND", "1")
	t.Setenv("JUL_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("JUL_TOKEN_FILE", "-")
	t.Setenv("JUL_PROFILE", "missing-profile")

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPStdioSubprocess$", "--", "mcp", "--docs-only")
	session, err := mcp.NewClient(&mcp.Implementation{Name: "docs-stdio-test", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "search_docs" {
		t.Fatalf("docs-only stdio catalog = %+v (%v)", tools, err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "search_docs", Arguments: map[string]string{"query": "start a first reverse proxy"},
	})
	if err != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("docs-only stdio search = %+v (%v)", result, err)
	}
}

func TestMCPStdioSubprocess(t *testing.T) {
	if os.Getenv("JUL_MCP_TEST_COMMAND") != "1" {
		t.Skip("stdio command subprocess")
	}
	for i, arg := range os.Args {
		if arg == "--" {
			handled, code := dispatchSubcommand(os.Args[i+1:])
			if !handled {
				os.Exit(2)
			}
			os.Exit(code)
		}
	}
	os.Exit(2)
}
