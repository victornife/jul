// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build stream

package stream

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/streamevidence"
)

func TestNativeTCPShutdownClosesBothSidesOfBlockedRelay(t *testing.T) {
	prev := shutdownDrainGrace
	shutdownDrainGrace = 150 * time.Millisecond
	defer func() { shutdownDrainGrace = prev }()
	origin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	addr := freeTCPAddr(t)
	s := NewServer(Options{Logger: discardLogger()})
	if err := s.Reload([]config.StreamServer{{Listen: addr, ProxyPass: origin.Addr().String()}}, nil); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	local := s.listeners["tcp|"+addr]
	client, err := net.DialTCP("tcp", nil, local.tcpLn.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = origin.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	peer, err := origin.(*net.TCPListener).AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	scope := streamevidence.Scope{Listen: addr}
	awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Stage == "relay" })
	local.udpMu.Lock()
	for accepted, flow := range local.tcpConns {
		_ = accepted.(*net.TCPConn).SetReadBuffer(4096)
		_ = flow.backend.(*net.TCPConn).SetWriteBuffer(4096)
	}
	local.udpMu.Unlock()
	_ = client.SetWriteBuffer(4096)
	_ = peer.SetReadBuffer(4096)
	// Some loopback stacks accept significantly more than the requested
	// socket buffer sizes. Bound the write without allocating a 64 MiB body.
	const size = 64 << 20
	writer := make(chan error, 1)
	go func() {
		chunk := bytes.Repeat([]byte("w"), 32<<10)
		for written := 0; written < size; written += len(chunk) {
			if _, err := client.Write(chunk); err != nil {
				writer <- err
				return
			}
		}
		writer <- nil
	}()
	awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Up > 0 && r.Up < size })
	select {
	case err := <-writer:
		t.Fatalf("fixture origin did not backpressure the TCP relay: %v", err)
	case <-time.After(80 * time.Millisecond):
	}
	shutdown := make(chan struct{})
	go func() { _ = s.Close(); close(shutdown) }()
	select {
	case <-shutdown:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited for the paused origin to read")
	}
	select {
	case err := <-writer:
		if err == nil {
			t.Fatal("blocked client wrote everything into the paused relay")
		}
	case <-time.After(time.Second):
		t.Fatal("forced shutdown did not unblock the client")
	}
	_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := io.Copy(io.Discard, peer); err != nil || n == 0 || n >= size {
		t.Fatalf("paused peer did not observe bounded delivery and backend socket EOF: bytes=%d error=%v", n, err)
	}
	terminal := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Dispatched && !r.Ended.IsZero() })
	if terminal.Outcome != "shutdown_drain_deadline" || terminal.Stage != "relay" || terminal.Reason != "" {
		t.Fatalf("locally forced relay attributed to peer or write failure: %+v", terminal)
	}
}

func TestNativeL4ShutdownCancelsPendingTCPAndUDPDials(t *testing.T) {
	origin, stop := tcpEcho(t)
	defer stop()
	addr, udp := freeTCPAddr(t), freeUDPAddr(t)
	started := make(chan string, 2)
	resume := make(chan struct{})
	defer close(resume)
	var backendFailures atomic.Int64
	s := NewServer(Options{Logger: discardLogger(), Hooks: Hooks{
		OnDialFailure: func(string, string) { backendFailures.Add(1) },
	}})
	s.dialer.ControlContext = func(ctx context.Context, network, _ string, _ syscall.RawConn) error {
		started <- network
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-resume:
			return context.Canceled
		}
	}
	if err := s.Reload([]config.StreamServer{
		{Listen: addr, ProxyPass: origin},
		{Listen: udp, Protocol: "udp", ProxyPass: origin},
	}, nil); err != nil {
		t.Fatal(err)
	}
	tcpClient, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer tcpClient.Close()
	udpClient, err := net.DialTimeout("udp", udp, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer udpClient.Close()
	if _, err := udpClient.Write([]byte("local fixture")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("fixture dial never started")
		}
	}
	shutdown := make(chan struct{})
	go func() { _ = s.Close(); close(shutdown) }()
	select {
	case <-shutdown:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown left a pending dial waiting for its connect timeout")
	}
	for _, addr := range []string{addr, udp} {
		row := awaitStreamRecord(t, s, streamevidence.Scope{Listen: addr}, func(r streamevidence.Record) bool {
			return r.Dispatched && !r.Ended.IsZero()
		})
		if row.Outcome != "shutdown_dial_canceled" || row.DialAttempts != 1 || row.DialFailures != 0 {
			t.Fatalf("shutdown dial was misattributed: %+v", row)
		}
	}
	if backendFailures.Load() != 0 {
		t.Fatal("shutdown cancellation produced a backend failure")
	}
}

func pingRelay(t *testing.T, c net.Conn, msg string) error {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		return err
	}
	buf := make([]byte, len(msg))
	_, err := io.ReadFull(c, buf)
	return err
}

// TestReloadRemovingListenerDoesNotWaitForActiveSessions pins the #428 L4
// drain boundary. Removing a [[stream]] listener stops accepting at once and
// must not block Reload — it runs on the HTTP reload goroutine, so blocking it
// on a long-lived session stalled every later reload and wedged shutdown. The
// established session keeps relaying until it ends on its own, and process
// shutdown bounds it by shutdownDrainGrace.
func TestReloadRemovingListenerDoesNotWaitForActiveSessions(t *testing.T) {
	backend, stop := tcpEcho(t)
	defer stop()
	addr := freeTCPAddr(t)

	prev := shutdownDrainGrace
	shutdownDrainGrace = 200 * time.Millisecond
	defer func() { shutdownDrainGrace = prev }()

	s := NewServer(Options{Logger: discardLogger()})
	if err := s.Reload([]config.StreamServer{{Listen: addr, Protocol: "tcp", ProxyPass: backend}}, nil); err != nil {
		t.Fatalf("initial reload: %v", err)
	}
	client, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if err := pingRelay(t, client, "before"); err != nil {
		t.Fatalf("relay before reload: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- s.Reload(nil, nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("removing reload: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Reload blocked on an active session of a removed listener")
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Fatal("removed listener still accepts new connections")
	}
	if err := pingRelay(t, client, "draining"); err != nil {
		t.Fatalf("established session cut by listener removal: %v", err)
	}

	closed := make(chan struct{})
	go func() {
		_ = s.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not bound the removed listener's drain")
	}
	if err := pingRelay(t, client, "after"); err == nil {
		t.Fatal("session outlived the shutdown drain grace")
	}
}

// TestCloseWaitsForSessionsThatEndWithinGrace proves the shutdown bound only
// closes sessions that outlive it: one that ends inside the grace completes
// normally and Close returns as soon as it does.
func TestCloseWaitsForSessionsThatEndWithinGrace(t *testing.T) {
	backend, stop := tcpEcho(t)
	defer stop()
	addr := freeTCPAddr(t)
	s := NewServer(Options{Logger: discardLogger()})
	if err := s.Reload([]config.StreamServer{{Listen: addr, Protocol: "tcp", ProxyPass: backend}}, nil); err != nil {
		t.Fatalf("reload: %v", err)
	}
	client, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := pingRelay(t, client, "x"); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		_ = s.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned before an in-grace session ended")
	case <-time.After(100 * time.Millisecond):
	}
	_ = client.Close()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return after the session ended")
	}
}
