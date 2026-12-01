// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

func TestDownloadPacingHTTP3StaticAndProxyPaths(t *testing.T) {
	runDownloadPacingPaths(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func TestDownloadPacingHTTP3CachePaths(t *testing.T) {
	runDownloadPacingCachePaths(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func TestDownloadPacingHTTP3CoalescedCachePaths(t *testing.T) {
	runDownloadPacingCoalescedCachePaths(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func TestDownloadPacingHTTP3ProxyOverlongOrigin(t *testing.T) {
	runDownloadPacingProxyOverlongOrigin(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func TestDownloadPacingHTTP3ProxyOverlongHTTP2Origin(t *testing.T) {
	runDownloadPacingProxyOverlongHTTP2Origin(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func TestDownloadPacingHTTP3ProxyShortHTTP2Origin(t *testing.T) {
	runDownloadPacingProxyShortHTTP2Origin(t, []pacingPathProtocol{{name: "h3", major: 3, start: startPacingHTTP3}})
}

func startPacingHTTP3(t *testing.T, handler http.Handler) (*http.Client, string) {
	t.Helper()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certs.Close)
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packet.Close() })
	server := &http3.Server{TLSConfig: certs.TLS, Handler: handler}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(packet) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	transport := &http3.Transport{
		TLSClientConfig:    certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		DisableCompression: true,
	}
	t.Cleanup(func() { _ = transport.Close() })
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}, "https://" + packet.LocalAddr().String()
}
