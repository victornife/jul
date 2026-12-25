// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/server"
	"jul/internal/versionid"
)

func TestPlannedRestartPreservesBackupWhenUDPBindFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jul.toml")
	static := httptest.NewTLSServer(http.NotFoundHandler())
	cert := static.TLS.Certificates[0]
	static.Close()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	write(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	write(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	addr := freePort(t)
	cfg := config.ProxyTarget("http://127.0.0.1:9000", addr)
	cfg.Global.ConfigAuthority = "managed"
	cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: certPath, Key: keyPath}
	cfg.Servers[0].Locations[0].ProxyPass = ""
	cfg.Servers[0].Locations[0].Return = http.StatusNoContent
	cfg.Admin = config.AdminConfig{Enabled: true, Listen: freePort(t), HistoryDir: filepath.Join(dir, "history")}
	marshal := func() []byte {
		t.Helper()
		raw, err := config.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := marshal()
	write(path, before)
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true, AltSvcMaxAge: 120}
	staged := marshal()
	versions, err := versionid.New(bytes.Repeat([]byte{14}, 32))
	if err != nil {
		t.Fatal(err)
	}
	version := func(raw []byte) string {
		t.Helper()
		parsed, err := config.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := config.NewCandidate(parsed)
		if err != nil {
			t.Fatal(err)
		}
		return versions.Config(candidate.Effective)
	}
	store := NewFilePlannedRestartStore(path)
	stage := func() {
		t.Helper()
		if err := store.StageManaged(before, staged, PlannedRestartMarker{
			BaseServingVersion: version(before), StagedVersion: version(staged),
			StagedRawSHA256: sha256Hex(staged), PendingSubsystems: []string{"http3"},
		}); err != nil {
			t.Fatal(err)
		}
		write(path, staged)
		if err := store.PromoteToStaged(staged); err != nil {
			t.Fatal(err)
		}
	}
	stage()
	udp, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	roots := x509.NewCertPool()
	roots.AddCert(static.Certificate())
	serve := func(wantAltSvc string, after func()) {
		t.Helper()
		source := config.NewTOMLSource(path)
		loaded, err := source.Load()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan int, 1)
		go func() {
			done <- Serve(ctx, nil, source, loaded, "Jul", "test", WithEffectiveVersions(versions), WithLogOutput(io.Discard))
		}()
		defer func() {
			cancel()
			select {
			case exit := <-done:
				if exit != 0 {
					t.Errorf("Serve exit = %d", exit)
				}
			case <-time.After(5 * time.Second):
				t.Error("Serve shutdown timed out")
			}
		}()
		rt := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots}}
		defer rt.CloseIdleConnections()
		client := &http.Client{Transport: rt, Timeout: time.Second}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			resp, err := client.Get("https://" + addr)
			if err == nil {
				_ = resp.Body.Close()
				if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusNoContent || resp.Header.Get("Alt-Svc") != wantAltSvc {
					t.Fatalf("unexpected negotiated response: %s %d Alt-Svc %q", resp.Proto, resp.StatusCode, resp.Header.Get("Alt-Svc"))
				}
				if after != nil {
					after()
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("TCP listener never became ready: %v", err)
			}
		}
	}
	serve("clear", nil)
	if got, err := os.ReadFile(store.backupPath()); err != nil || !bytes.Equal(got, before) || !NewFilePlannedRestartStore(path).IsPending() {
		t.Fatalf("degraded startup lost the staged rollback: %v", err)
	}
	if err := udp.Close(); err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	serve(`h3=":`+port+`"; ma=120`, nil)
	for _, sidecar := range []string{store.backupPath(), store.markerPath()} {
		if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("successful boot did not reconcile %s: %v", filepath.Base(sidecar), err)
		}
	}
	stage()
	conflict, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conflict.Close() }()
	serve("clear", func() {
		admin := &http.Client{Timeout: time.Second}
		parsed, err := config.Parse(staged)
		if err != nil {
			t.Fatal(err)
		}
		url := "http://" + cfg.Admin.Listen + "/api/v1/config/pending-restart/discard?base_version=" + server.CanonicalVersion(parsed)
		req, err := http.NewRequest(http.MethodPost, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Idempotency-Key", "degraded-http3-restart-fixture")
		resp, err := admin.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		var result adminapi.ConfigApplyResponse
		if err != nil || resp.StatusCode != http.StatusOK || json.Unmarshal(body, &result) != nil ||
			!result.OK || !result.Terminal || !result.Restored || !result.RestartRequired ||
			result.Outcome != adminapi.OutcomeOwnedNotServing || result.ConfigState != string(ConfigStateManagedDesiredAhead) ||
			result.PersistedVersion == "" || result.ServingVersion != version(staged) {
			t.Fatalf("native recovery did not report disk-only restoration: %v, %d, %s", err, resp.StatusCode, body)
		}
	})
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
		t.Fatalf("native recovery did not restore exact configuration: %v", err)
	}
	serve("clear", nil)
}
