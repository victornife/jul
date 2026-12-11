// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul && console

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/rbac"
)

const slowHelperModelPrefix = "shutdown-probe-"

// The production helper runner re-executes os.Executable() with
// "__askjul-helper". In this test binary that re-exec becomes a slow fake
// provider: it reports that it started by dialling the loopback probe encoded
// in the model name, then blocks as an unresponsive provider would.
func init() {
	if len(os.Args) < 2 || os.Args[1] != "__askjul-helper" {
		return
	}
	raw, _ := io.ReadAll(os.Stdin)
	var request struct {
		Model string `json:"model"`
	}
	if len(raw) < 4 || json.Unmarshal(raw[4:], &request) != nil ||
		!strings.HasPrefix(request.Model, slowHelperModelPrefix) {
		os.Exit(2)
	}
	conn, err := net.Dial("tcp", strings.TrimPrefix(request.Model, slowHelperModelPrefix))
	if err != nil {
		os.Exit(3)
	}
	_, _ = io.Copy(io.Discard, conn)
	os.Exit(4)
}

func testBinaryHasRevision() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			return true
		}
	}
	return false
}

// isConnectionReset reports the peer-closure outcome of a killed process:
// Unix normally yields EOF, while Windows terminates the socket with
// WSAECONNRESET (10054), which syscall.ECONNRESET does not represent there.
func isConnectionReset(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return false
	}
	return errors.Is(err, syscall.ECONNRESET) ||
		(runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10054)))
}

func TestAskJulAdminShutdownCancelsInFlightProviderCall(t *testing.T) {
	// Ask Jul only prepares for an identifiable build, and go test stamps the
	// source revision only with -buildvcs=true. CI must not silently skip.
	if !testBinaryHasRevision() {
		if os.Getenv("CI") != "" {
			t.Fatal("run Ask Jul admin tests with -buildvcs=true so the build identity is usable")
		}
		t.Skip("needs -buildvcs=true for a usable Ask Jul build identity")
	}
	probe, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()

	t.Setenv("ASKJUL_SHUTDOWN_TEST_CREDENTIAL", "shutdown-test-credential")
	settingsPath := filepath.Join(t.TempDir(), "ask-jul.toml")
	settings := `enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "` + slowHelperModelPrefix + probe.Addr().String() + `"
credential_ref = "${env:ASKJUL_SHUTDOWN_TEST_CREDENTIAL}"
`
	if err := os.WriteFile(settingsPath, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JUL_ASK_JUL_SETTINGS", settingsPath)

	const token = "explicit-ask-jul-token-32-chars--"
	addr := adminFreeAddr(t)
	s := New(config.AdminConfig{Enabled: true, Listen: addr, RBAC: config.AdminRBACConfig{Enabled: true}},
		slog.New(slog.NewTextHandler(io.Discard, nil)), Deps{})
	policy, err := rbac.Build(true, rbac.RoleViewer, map[string][]string{
		"ask-only": {string(rbac.AskUse)},
	}, []rbac.PrincipalDef{
		{Name: "root", Role: rbac.RoleAdmin, Token: "wildcard-admin-ask-jul-token-32--"},
		{Name: "explicit", Role: "ask-only", Token: token},
	}, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdatePolicy(policy)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	runErr := make(chan error, 1)
	go func() { runErr <- s.Run(ctx) }()

	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	post := func(path string, body any) (*http.Response, error) {
		encoded, _ := json.Marshal(body)
		request, _ := http.NewRequest(http.MethodPost, "http://"+addr+path, bytes.NewReader(encoded))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+token)
		return client.Do(request)
	}

	var prepared struct {
		Preview struct {
			Token string `json:"token"`
		} `json:"preview"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := post("/api/ask-jul/prepare", map[string]string{"question_id": "first-proxy"})
		if err == nil {
			raw, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			decodeErr := json.Unmarshal(raw, &prepared)
			if response.StatusCode != http.StatusOK || decodeErr != nil || prepared.Preview.Token == "" {
				t.Fatalf("prepare status = %d, token present = %t, err = %v", response.StatusCode, prepared.Preview.Token != "", decodeErr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("admin listener never became ready: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	type confirmOutcome struct {
		status int
		body   string
		err    error
	}
	confirmed := make(chan confirmOutcome, 1)
	go func() {
		response, err := post("/api/ask-jul/confirm", map[string]any{"token": prepared.Preview.Token, "confirmed": true})
		if err != nil {
			confirmed <- confirmOutcome{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		confirmed <- confirmOutcome{status: response.StatusCode, body: string(body)}
	}()

	_ = probe.(*net.TCPListener).SetDeadline(time.Now().Add(10 * time.Second))
	helperConn, err := probe.Accept()
	if err != nil {
		t.Fatalf("slow helper never started: %v", err)
	}
	defer func() { _ = helperConn.Close() }()

	started := time.Now()
	stop()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("admin Run returned %v; Ask Jul work held the shutdown drain", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("admin Run did not return")
	}
	if elapsed := time.Since(started); elapsed >= 4*time.Second {
		t.Fatalf("shutdown took %s; Ask Jul work must not consume the 5s drain", elapsed)
	}

	// The helper never closes its probe by itself, so closure proves it was
	// reaped. A live helper leaves the read blocked until the deadline.
	_ = helperConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, helperConn); err != nil && !isConnectionReset(err) {
		t.Fatalf("slow helper survived shutdown: %v", err)
	}

	outcome := <-confirmed
	if outcome.err != nil {
		t.Fatalf("connected client got a transport error instead of a response: %v", outcome.err)
	}
	if outcome.status != http.StatusOK || !strings.Contains(outcome.body, `"request_cancelled"`) ||
		strings.Contains(outcome.body, "shutdown-test-credential") {
		t.Fatalf("confirm response = %d %s", outcome.status, outcome.body)
	}
}
