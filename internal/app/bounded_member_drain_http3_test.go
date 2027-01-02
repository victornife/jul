// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

func TestBoundedMemberDrainRealHTTP3Streams(t *testing.T) {
	testBoundedMemberDrainHTTP3(t, false)
}

func TestBoundedMemberDrainFullDuplexUploadHTTP3(t *testing.T) {
	testBoundedMemberDrainHTTP3(t, true)
}

func testBoundedMemberDrainHTTP3(t *testing.T, upload bool) {
	t.Helper()
	var connections atomic.Int32
	testBoundedMemberDrainHTTPStreams(t, 3, func(handler http.Handler) (*http.Client, string, func()) {
		certs := httptest.NewTLSServer(http.NotFoundHandler())
		packet, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			certs.Close()
			t.Fatal(err)
		}
		s := &http3.Server{TLSConfig: certs.TLS, Handler: handler, ConnContext: func(ctx context.Context, _ *quic.Conn) context.Context {
			connections.Add(1)
			return ctx
		}}
		stopped := make(chan struct{})
		go func() { defer close(stopped); _ = s.Serve(packet) }()
		transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(), DisableCompression: true}
		return &http.Client{Transport: transport, Timeout: 5 * time.Second}, "https://" + packet.LocalAddr().String(), func() {
			_ = transport.Close()
			_ = s.Close()
			<-stopped
			_ = packet.Close()
			certs.Close()
		}
	}, upload)
	if n := connections.Load(); n != 1 {
		t.Fatalf("forced stream affected sibling HTTP/3 connection: %d connections", n)
	}
}
