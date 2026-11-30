// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"

	"jul/internal/downloadbudget"
)

func TestDownloadPacingHTTP3LimitedPacketizationCanPrecedePacketWrite(t *testing.T) {
	const size = 1024
	payload := bytes.Repeat([]byte("x"), size)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: size}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	start := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	written := make(chan error, 1)
	s := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			written <- err
			return
		}
		<-start
		stream := w.(http3.HTTPStreamer).HTTPStream()
		raw := stream.QUICStream()
		header := quicvarint.Append([]byte{0}, size)
		if n, err := raw.Write(header); err != nil || n != len(header) {
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			written <- fmt.Errorf("DATA header write %d/%d: %v", n, len(header), err)
			return
		}
		grant, err := budget.AcquireAtLeast(r.Context(), size, size)
		if err != nil {
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			written <- err
			return
		}
		var remaining atomic.Int64
		remaining.Store(grant.Size())
		n, writeErr := raw.WriteWithLimit(payload, func(maxBytes int) int {
			for {
				credit := remaining.Load()
				allowed := min(int64(maxBytes), credit)
				if remaining.CompareAndSwap(credit, credit-allowed) {
					return int(allowed)
				}
			}
		})
		consumed := grant.Size() - remaining.Load()
		settleErr := grant.Settle(consumed)
		if writeErr != nil || n != size || consumed != size || settleErr != nil {
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			written <- fmt.Errorf("write %d, consumed %d, error %v, settle %v", n, consumed, writeErr, settleErr)
			return
		}
		written <- stream.Close()
	})}
	served := make(chan struct{})
	go func() { defer close(served); _ = s.Serve(gate) }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer func() {
		startOnce.Do(func() { close(start) })
		releaseOnce.Do(func() { close(gate.release) })
		_ = transport.Close()
		_ = s.Close()
		<-served
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.ProtoMajor != 3 || response.StatusCode != http.StatusOK {
		t.Fatalf("response: %s %d", response.Proto, response.StatusCode)
	}
	gate.enabled.Store(true)
	startOnce.Do(func() { close(start) })
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("limited packetization did not complete")
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
		t.Fatalf("budget retained a grant after packetization: %+v", snapshot)
	}
	type bodyResult struct {
		body []byte
		err  error
	}
	bodyStarted := make(chan struct{})
	bodyDone := make(chan bodyResult, 1)
	go func() {
		close(bodyStarted)
		body, err := io.ReadAll(response.Body)
		bodyDone <- bodyResult{body: body, err: err}
	}()
	<-bodyStarted
	select {
	case result := <-bodyDone:
		t.Fatalf("client completed before blocked packet write: %d bytes, %v", len(result.body), result.err)
	case <-time.After(30 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(gate.release) })
	select {
	case result := <-bodyDone:
		if result.err != nil || !bytes.Equal(result.body, payload) {
			t.Fatalf("body after packet release: %d bytes, %v", len(result.body), result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive the body after packet release")
	}
}
