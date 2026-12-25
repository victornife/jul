// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/app"
	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/upstream"
	"jul/internal/versionid"
)

func TestHTTP3StartupSocketLossPreservesPlannedRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jul.toml")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	static := httptest.NewTLSServer(http.NotFoundHandler())
	addr, cert := static.Listener.Addr().String(), static.TLS.Certificates[0]
	static.Close()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	write(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	write(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
	cfg := config.ProxyTarget("http://127.0.0.1:9000", addr)
	cfg.Global.ConfigAuthority = "managed"
	cfg.Servers[0].ServerNames = []string{static.Certificate().DNSNames[0]}
	cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: certPath, Key: keyPath}
	cfg.Servers[0].Locations[0].ProxyPass = ""
	cfg.Servers[0].Locations[0].Return = http.StatusNoContent
	marshal := func() ([]byte, *config.Candidate) {
		t.Helper()
		raw, err := config.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := config.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := config.NewCandidate(parsed)
		if err != nil {
			t.Fatal(err)
		}
		return raw, candidate
	}
	before, base := marshal()
	write(path, before)
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true, AltSvcMaxAge: 120}
	staged, next := marshal()
	versions, err := versionid.New(bytes.Repeat([]byte{14}, 32))
	if err != nil {
		t.Fatal(err)
	}
	stagedVersion := versions.Config(next.Effective)
	store := app.NewFilePlannedRestartStore(path)
	store.Versions = versions
	if err := store.StageManaged(before, staged, app.PlannedRestartMarker{
		BaseServingVersion: versions.Config(base.Effective),
		StagedVersion:      stagedVersion,
		StagedRawSHA256:    fmt.Sprintf("%x", sha256.Sum256(staged)),
		PendingSubsystems:  []string{"http3"},
	}); err != nil {
		t.Fatal(err)
	}
	write(path, staged)
	if err := store.PromoteToStaged(staged); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.NewTOMLSource(path).Load()
	if err != nil {
		t.Fatal(err)
	}
	markerPath, backupPath := path+".pending-restart.json", path+".pending-restart.bak"
	marker := read(markerPath)

	srv := server.New(next.Effective, next.Raw, lifecycle.Fingerprint{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			return map[string]http.Handler{addr: handler}, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, nil, nil
		}, nil, nil, versions)
	coordinator := &app.ConfigApplyCoordinator{
		Path: path, Versions: versions, Authority: app.AuthorityManaged, PlannedRestart: store,
		LiveSnapshot: srv.LiveSnapshot, TryPinServingPublication: srv.TryPinServingPublication,
		RefreshState: store.Refresh,
	}
	ctx, stop := context.WithCancel(t.Context())
	ready := make(chan error, 1)
	srv.OnInitialGenerationReady = func() {
		state := func() server.ListenerHTTP3State { return srv.LiveSnapshot().Listeners[addr].HTTP3State() }
		if got := state(); !got.Active || got.Failure != "" {
			ready <- fmt.Errorf("QUIC did not activate before socket loss: %+v", got)
			return
		}
		if err := server.CloseFixtureQUICSocket(srv, addr); err != nil {
			ready <- err
			return
		}
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
			got := state()
			if got.Failure == server.HTTP3AcceptLoopFailed && !got.Active && got.AltSvcMode == "clear" {
				_, err := coordinator.ReconcileStartupPlannedRestart(loaded.SourceSHA256())
				ready <- err
				return
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				ready <- fmt.Errorf("UDP socket loss never degraded QUIC: %+v", got)
				return
			}
		}
	}
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = srv.Run(ctx, nil, redact.EmptyState())
		close(done)
	}()
	defer func() {
		stop()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("server exited: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-done:
		t.Fatalf("server exited before startup reconciliation: %v", runErr)
	case <-time.After(5 * time.Second):
		t.Fatal("startup reconciliation timed out")
	}
	if !store.IsPending() || !bytes.Equal(read(markerPath), marker) || !bytes.Equal(read(backupPath), before) ||
		!bytes.Equal(read(path), staged) {
		t.Fatal("startup reconciliation did not preserve both sidecars and the staged configuration")
	}
	result, err := coordinator.DiscardPlannedRestart()
	if err != nil || !result.OK || !result.Restored || !result.RestartRequired ||
		result.AppOutcome != string(adminapi.OutcomeOwnedNotServing) ||
		result.PersistedVersion != server.CanonicalVersion(base.Raw) || result.ServingVersion != stagedVersion {
		t.Fatalf("native discard did not report disk-only restoration: %+v (%v)", result, err)
	}
	if !bytes.Equal(read(path), before) {
		t.Fatal("native discard did not restore the exact backup")
	}
	for _, sidecar := range []string{markerPath, backupPath} {
		if _, err := os.Stat(sidecar); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("native discard left %s: %v", filepath.Base(sidecar), err)
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(static.Certificate())
	transport := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer transport.CloseIdleConnections()
	resp, err := (&http.Client{Transport: transport, Timeout: 3 * time.Second}).Get("https://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusNoContent || resp.Header.Get("Alt-Svc") != "clear" ||
		srv.LiveSnapshot().EffectiveVersion != stagedVersion {
		t.Fatalf("disk-only discard changed serving state: %s %d Alt-Svc %q", resp.Proto, resp.StatusCode, resp.Header.Get("Alt-Svc"))
	}
}
