// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/downloadbudget"
)

func TestDownloadPacingFactoryHTTP3(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("q", 2048)
	if err := os.WriteFile(filepath.Join(root, "file"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	f, cleanup := minimalFactory(t)
	defer cleanup()
	manager, err := downloadbudget.NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	f.DownloadBudget = manager
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 65536}); err != nil {
		guard.Release()
		t.Fatal(err)
	}
	guard.Release()
	cfg := config.ProxyTarget("127.0.0.1:9001", ":0")
	cfg.Servers[0].Locations = []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: root}}
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http3.Server{TLSConfig: certs.TLS, Handler: handlers[":0"]}
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(packet) }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(), DisableCompression: true}
	defer func() {
		_ = transport.Close()
		_ = s.Close()
		<-done
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String() + "/file")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.ProtoMajor != 3 || response.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("HTTP/3 response: %s %d, bytes %d, error %v", response.Proto, response.StatusCode, len(got), err)
	}
	if available := manager.Current().Snapshot().AvailableBytes; available > 65536-int64(len(body))+2 {
		t.Fatalf("HTTP/3 body was not charged: %d bytes available", available)
	}
}
