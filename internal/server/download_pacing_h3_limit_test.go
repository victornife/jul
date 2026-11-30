// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"bytes"
	"context"
	"errors"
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

// This characterizes packetization control, not a wire-emission guarantee.
func TestDownloadPacingHTTP3TakeoverLimiterKeepsSiblingIndependent(t *testing.T) {
	const initial = 16 << 10
	payload := bytes.Repeat([]byte("abcd"), 16<<10)
	var connections atomic.Int32
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: initial}, 4, 4)
	if err != nil {
		t.Fatal(err)
	}

	defer budget.Close()
	type result struct {
		n   int
		err error
	}
	first := make(chan result, 1)
	done := make(chan error, 1)
	smallDone := make(chan error, 2)
	resume := make(chan struct{})
	cancelResume := make(chan struct{})
	var resumeOnce sync.Once
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http3.Server{
		TLSConfig: certs.TLS,
		ConnContext: func(ctx context.Context, _ *quic.Conn) context.Context {
			connections.Add(1)
			return ctx
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := payload
			small := r.URL.Path == "/small"
			if small {
				body = []byte("small")
			}
			reportFailure := func(err error) {
				if small {
					smallDone <- err
				} else {
					first <- result{err: err}
				}
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.WriteHeader(http.StatusOK)
			if err := http.NewResponseController(w).Flush(); err != nil {
				reportFailure(err)
				return
			}
			stream := w.(http3.HTTPStreamer).HTTPStream()
			raw := stream.QUICStream()
			header := quicvarint.Append([]byte{0}, uint64(len(body)))
			n, err := raw.Write(header)
			if err != nil || n != len(header) {
				reportFailure(fmt.Errorf("DATA header write %d/%d: %v", n, len(header), err))
				stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
				return
			}
			writeLimited := func(p []byte) (int, error) {
				size := min(len(p), initial)
				grant, err := budget.AcquireAtLeast(r.Context(), int64(size), int64(size))
				if err != nil {
					return 0, err
				}
				var credit atomic.Int64
				credit.Store(grant.Size())
				limiter := func(maxBytes int) int {
					for {
						available := credit.Load()
						allowed := min(int64(maxBytes), available)
						if credit.CompareAndSwap(available, available-allowed) {
							return int(allowed)
						}
					}
				}
				n, writeErr := raw.WriteWithLimit(p, limiter)
				consumed := grant.Size() - credit.Load()
				settleErr := grant.Settle(consumed)
				if int64(n) != consumed || settleErr != nil {
					return n, fmt.Errorf("write %d, limiter consumed %d, settle: %v", n, consumed, settleErr)
				}
				return n, writeErr
			}
			n, err = writeLimited(body)
			if small {
				if err == nil && n != len(body) {
					err = io.ErrShortWrite
				}
				if err == nil {
					err = stream.Close()
				} else {
					stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
				}
				smallDone <- err
				return
			}
			first <- result{n: n, err: err}
			if !errors.Is(err, quic.ErrWriteLimitReached) {
				stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
				return
			}
			wait := resume
			if r.URL.Path == "/cancel" {
				wait = cancelResume
			}
			select {
			case <-wait:
			case <-r.Context().Done():
				stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeRequestCanceled))
				done <- r.Context().Err()
				return
			}
			for n < len(body) {
				written, writeErr := writeLimited(body[n:])
				n += written
				if writeErr != nil && !errors.Is(writeErr, quic.ErrWriteLimitReached) {
					err = writeErr
					break
				}
				if written == 0 {
					err = io.ErrNoProgress
					break
				}
				err = nil
			}
			if err == nil {
				err = stream.Close()
			} else {
				stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			}
			done <- err
		}),
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = s.Serve(packet) }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer func() {
		resumeOnce.Do(func() { close(resume) })
		close(cancelResume)
		_ = transport.Close()
		_ = s.Close()
		<-served
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	url := "https://" + packet.LocalAddr().String()
	response, err := client.Get(url + "/large")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.ProtoMajor != 3 || response.StatusCode != http.StatusOK {
		t.Fatalf("large response: %s %d", response.Proto, response.StatusCode)
	}
	select {
	case got := <-first:
		if got.n != initial || !errors.Is(got.err, quic.ErrWriteLimitReached) {
			t.Fatalf("first limited write = %d, %v", got.n, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("limited write did not stop")
	}
	prefix := make([]byte, initial)
	if _, err := io.ReadFull(response.Body, prefix); err != nil || !bytes.Equal(prefix, payload[:initial]) {
		t.Fatalf("limited prefix: %d bytes, error %v", len(prefix), err)
	}
	small, err := client.Get(url + "/small")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(small.Body)
	_ = small.Body.Close()
	if readErr != nil || small.ProtoMajor != 3 || small.StatusCode != http.StatusOK || string(body) != "small" {
		t.Fatalf("sibling response: %s %d %q, error %v", small.Proto, small.StatusCode, body, readErr)
	}
	select {
	case err := <-smallDone:
		if err != nil {
			t.Fatalf("sibling handler: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sibling handler did not finish")
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("responses used %d connections, want one", got)
	}
	resumeOnce.Do(func() { close(resume) })
	rest, err := io.ReadAll(response.Body)
	if err != nil || !bytes.Equal(rest, payload[initial:]) {
		t.Fatalf("remaining body: %d bytes, error %v", len(rest), err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("limited handler did not finish")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/cancel", nil)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-first:
		if got.n != initial || !errors.Is(got.err, quic.ErrWriteLimitReached) {
			t.Fatalf("cancelled limited write = %d, %v", got.n, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled limited write did not stop")
	}
	if _, err := io.ReadFull(cancelled.Body, prefix); err != nil || !bytes.Equal(prefix, payload[:initial]) {
		t.Fatalf("cancelled prefix: error %v", err)
	}
	cancel()
	_ = cancelled.Body.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled handler: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled handler did not stop")
	}
	small, err = client.Get(url + "/small")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr = io.ReadAll(small.Body)
	_ = small.Body.Close()
	if readErr != nil || small.ProtoMajor != 3 || small.StatusCode != http.StatusOK || string(body) != "small" {
		t.Fatalf("sibling after cancellation: %s %d %q, error %v", small.Proto, small.StatusCode, body, readErr)
	}
	select {
	case err := <-smallDone:
		if err != nil {
			t.Fatalf("sibling handler after cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sibling handler after cancellation did not finish")
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("cancellation used %d connections, want one", got)
	}

	refillDeadline := time.Now().Add(5 * time.Second)
	for budget.Snapshot().AvailableBytes < initial {
		if time.Now().After(refillDeadline) {
			t.Fatal("budget did not refill")
		}
		time.Sleep(time.Millisecond)
	}
	if err := budget.Reconfigure(downloadbudget.Policy{Rate: 1000, Burst: initial}); err != nil {
		t.Fatal(err)
	}
	holdCtx, cancelHold := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelHold()
	held, err := budget.AcquireAtLeast(holdCtx, initial, initial)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if held != nil {
			_ = held.Settle(0)
		}
	}()
	waitCtx, cancelWait := context.WithCancel(context.Background())
	defer cancelWait()
	request, err = http.NewRequestWithContext(waitCtx, http.MethodGet, url+"/budget-cancel", nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for budget.Snapshot().Waiters == 0 {
		select {
		case <-ticker.C:
		case <-timeout.C:
			_ = waiting.Body.Close()
			t.Fatal("limited stream did not wait for a budget grant")
		}
	}
	small, err = client.Get(url + "/small")
	if err != nil {
		t.Fatal(err)
	}
	body, readErr = io.ReadAll(small.Body)
	_ = small.Body.Close()
	if readErr != nil || small.ProtoMajor != 3 || small.StatusCode != http.StatusOK || string(body) != "small" {
		t.Fatalf("sibling while budget exhausted: %s %d %q, error %v", small.Proto, small.StatusCode, body, readErr)
	}
	select {
	case err := <-smallDone:
		if err != nil {
			t.Fatalf("sibling handler while budget exhausted: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sibling handler while budget exhausted did not finish")
	}
	if snapshot := budget.Snapshot(); snapshot.Waiters != 1 {
		t.Fatalf("large request no longer waiting after sibling finished: %+v", snapshot)
	}
	cancelWait()
	_ = waiting.Body.Close()
	select {
	case got := <-first:
		if got.n != 0 || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("cancelled budget wait = %d, %v", got.n, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled budget waiter did not stop")
	}
	if err := held.Settle(0); err != nil {
		t.Fatal(err)
	}
	held = nil
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 || snapshot.Waiters != 0 {
		t.Fatalf("budget leaked grants or waiters: %+v", snapshot)
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("budget wait used %d connections, want one", got)
	}
}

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
