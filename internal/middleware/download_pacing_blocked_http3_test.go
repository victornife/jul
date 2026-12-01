// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"jul/internal/downloadbudget"
)

func TestDownloadPacingHTTP3BlockedWriteDeadlineIsStreamLocal(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: downloadbudget.MaxBurst}, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	started := make(chan *quic.Conn, 1)
	result := make(chan error, 1)
	sibling := make(chan *quic.Conn, 1)
	pacing, err := DownloadPacing(budget, DownloadPacingOptions{
		WriteTimeout: 500 * time.Millisecond, WaitTimeout: 2 * time.Second, PreserveServerDeadline: true,
		OnSelection:   func(DownloadPacingSelection) {},
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: downloadbudget.MaxBurst},
	})
	if err != nil {
		t.Fatal(err)
	}
	paced := pacing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(pacingHTTP3ConnKey{}).(*quic.Conn)
		if r.Method == http.MethodHead {
			sibling <- conn
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			result <- err
			return
		}
		started <- conn
		chunk := make([]byte, 16<<10)
		for {
			if _, err := w.Write(chunk); err != nil {
				result <- err
				return
			}
		}
	}))
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	server := &http3.Server{
		TLSConfig: certs.TLS,
		ConnContext: func(ctx context.Context, conn *quic.Conn) context.Context {
			return context.WithValue(ctx, pacingHTTP3ConnKey{}, conn)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paced.ServeHTTP(NewRecorder(w).Writer(), r)
		}),
	}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = server.Serve(packet) }()
	defer func() { _ = server.Close(); <-serveDone }()
	transport := &http3.Transport{
		TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		QUICConfig:      &quic.Config{InitialStreamReceiveWindow: 64 << 10, MaxStreamReceiveWindow: 64 << 10},
	}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	url := "https://" + packet.LocalAddr().String()
	response, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	conn := <-started
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("blocked write error = %v, want operation deadline", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked HTTP/3 stream did not time out")
	}
	probe, err := client.Head(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = probe.Body.Close()
	if probe.ProtoMajor != 3 || probe.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("deadline affected sibling connection: %s %d", probe.Proto, probe.StatusCode)
	}
}
