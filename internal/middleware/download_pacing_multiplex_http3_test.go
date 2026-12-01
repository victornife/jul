// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

func TestDownloadPacingHTTP3WaitDoesNotBlockSibling(t *testing.T) {
	budget := pacingBudget(t, 4096, 1)
	held, err := budget.Acquire(context.Background(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Settle(0)
	type observation struct {
		conn *quic.Conn
		err  error
	}
	largeStarted := make(chan *quic.Conn, 1)
	largeResult := make(chan observation, 1)
	sibling := make(chan *quic.Conn, 1)
	pacing, err := DownloadPacing(budget, DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: 2 * time.Second, PreserveServerDeadline: true,
		OnSelection:   func(DownloadPacingSelection) {},
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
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
		largeStarted <- conn
		_, err := w.Write([]byte("x"))
		largeResult <- observation{conn, err}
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
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	url := "https://" + packet.LocalAddr().String()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	conn := <-largeStarted
	deadline := time.After(time.Second)
	for budget.Snapshot().Waiters != 1 {
		select {
		case <-deadline:
			t.Fatal("download did not wait for a grant")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	response, err := client.Head(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.ProtoMajor != 3 || response.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("sibling did not complete on the same HTTP/3 connection: %s %d", response.Proto, response.StatusCode)
	}
	cancel()
	select {
	case result := <-largeResult:
		if result.conn != conn || !errors.Is(result.err, context.Canceled) {
			t.Fatalf("cancelled download = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled download remained blocked")
	}
	<-clientDone
	response, err = client.Head(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.ProtoMajor != 3 || response.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("connection did not survive cancellation: %s %d", response.Proto, response.StatusCode)
	}
	if snapshot := budget.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 1 {
		t.Fatalf("waiting download leaked budget state: %+v", snapshot)
	}
}
