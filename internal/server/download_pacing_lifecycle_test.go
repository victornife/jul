// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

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

	"jul/internal/downloadbudget"
	"jul/internal/inspection"
)

func TestDownloadPacingActivationWithInspectionPublication(t *testing.T) {
	limits := inspection.Limits{
		Mode: inspection.Enforce, MaxBytes: 32 << 20, MaxResponseHeaderBytes: 64 << 10,
		EvaluationSlots: 1, BaseChargeBytes: inspection.BaseChargeBytes,
	}
	governor, err := inspection.New(limits, inspection.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	staleVersion := governor.Snapshot().LimitsVersion
	newer := limits
	newer.MaxGuestCapacityBytes = 1
	if err := governor.PublishLimitsIfVersion(staleVersion, newer); err != nil {
		t.Fatal(err)
	}
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	guard, err := manager.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	policy := downloadbudget.Policy{Rate: 1, Burst: 10}
	candidate := newer
	candidate.Mode = inspection.Observe
	if err := guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return governor.TryPublishLimitsWithFinalizer(staleVersion, candidate)
	}); !errors.Is(err, inspection.ErrLimitsVersionConflict) {
		t.Fatalf("stale publication: %v", err)
	}
	if manager.Current() != nil || governor.Limits() != newer {
		t.Fatal("failed publication changed live state")
	}
	version := governor.Snapshot().LimitsVersion
	if err := guard.ActivateWithFinalizer(policy, func() (func(), error) {
		return governor.TryPublishLimitsWithFinalizer(version, candidate)
	}); err != nil {
		t.Fatalf("valid publication: %v", err)
	}
	if manager.Current() == nil || governor.Limits() != candidate {
		t.Fatal("successful publication did not install both policies")
	}
}

type pacingBlockingListener struct {
	net.Listener
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *pacingBlockingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pacingBlockingConn{Conn: conn, listener: l}, nil
}

type pacingBlockingConn struct {
	net.Conn
	listener *pacingBlockingListener
}

type pacingGateListener struct {
	net.Listener
	enabled atomic.Bool
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *pacingGateListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &pacingGateConn{Conn: conn, listener: l}, nil
}

type pacingGateConn struct {
	net.Conn
	listener *pacingGateListener
}

func (c *pacingGateConn) Write(p []byte) (int, error) {
	if c.listener.enabled.Load() {
		c.listener.once.Do(func() { close(c.listener.started) })
		<-c.listener.release
	}
	return c.Conn.Write(p)
}

func (c *pacingBlockingConn) Write(p []byte) (int, error) {
	c.listener.once.Do(func() { close(c.listener.started) })
	<-c.listener.release
	return c.Conn.Write(p)
}

func TestDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t *testing.T) {
	testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t, false)
}

func TestDownloadPacingHTTP2ExplicitFlushCanPrecedeSocketFlush(t *testing.T) {
	testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t, true)
}

func testDownloadPacingHTTP2ConnIdleCanPrecedeSocketFlush(t *testing.T, explicitFlush bool) {
	t.Helper()
	var returned atomic.Bool
	handlerDone := make(chan struct{})
	idle := make(chan struct{}, 1)
	proceed := make(chan struct{})
	var listener *pacingGateListener
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer func() {
			returned.Store(true)
			close(handlerDone)
		}()
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		_, _ = w.Write([]byte("buffered"))
		if explicitFlush {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("explicit flush: %v", err)
			}
		}
	}))
	listener = &pacingGateListener{Listener: s.Listener, started: make(chan struct{}), release: make(chan struct{})}
	s.Listener = listener
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateIdle && returned.Load() {
			select {
			case idle <- struct{}{}:
			default:
			}
		}
	}
	s.StartTLS()
	defer s.Close()
	var release sync.Once
	defer release.Do(func() { close(listener.release) })
	var start sync.Once
	defer start.Do(func() { close(proceed) })
	headers := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		response, err := s.Client().Get(s.URL)
		if err == nil {
			close(headers)
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-headers:
	case err := <-result:
		t.Fatalf("headers failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("response headers did not reach client")
	}
	listener.enabled.Store(true)
	start.Do(func() { close(proceed) })
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP/2 socket flush did not start")
	}
	if explicitFlush {
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Fatal("explicit response flush did not return before blocked socket flush")
		}
	} else {
		select {
		case <-idle:
		case <-time.After(5 * time.Second):
			t.Fatal("HTTP/2 connection did not become idle before blocked flush")
		}
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	release.Do(func() { close(listener.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after flush was released")
	}
}

func TestDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t *testing.T) {
	testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t, 250, 1)
}

func TestDownloadPacingHTTP2BufferedBytesAccumulateAcrossConnections(t *testing.T) {
	testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t, 32, 4)
}

func testDownloadPacingHTTP2AcceptedBytesCanRemainBuffered(t *testing.T, requests, connections int) {
	t.Helper()
	const size = 4 << 10
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: size}, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	payload := bytes.Repeat([]byte("x"), size)
	proceed := make(chan struct{})
	turn := make(chan struct{}, requests)
	type writeResult struct {
		remote string
		err    error
	}
	writes := make(chan writeResult, requests)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		<-turn
		grant, err := budget.AcquireAtLeast(r.Context(), size, size)
		if err != nil {
			writes <- writeResult{r.RemoteAddr, err}
			return
		}
		n, writeErr := w.Write(payload)
		settleErr := grant.Settle(int64(n))
		if writeErr != nil || settleErr != nil || n != size {
			writes <- writeResult{r.RemoteAddr, fmt.Errorf("write %d: %v; settle: %v", n, writeErr, settleErr)}
			return
		}
		writes <- writeResult{r.RemoteAddr, nil}
	}))
	listener := &pacingGateListener{Listener: s.Listener, started: make(chan struct{}), release: make(chan struct{})}
	s.Listener = listener
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	var release, start sync.Once
	defer release.Do(func() { close(listener.release) })
	defer start.Do(func() { close(proceed) })
	defer close(turn)
	clients := make([]*http.Client, connections)
	for i := range clients {
		transport := s.Client().Transport.(*http.Transport).Clone()
		transport.MaxConnsPerHost = 1
		t.Cleanup(transport.CloseIdleConnections)
		clients[i] = &http.Client{Transport: transport, Timeout: 10 * time.Second}
	}
	headers := make(chan struct{}, requests)
	results := make(chan error, requests)
	for i := range requests {
		client := clients[i%len(clients)]
		go func() {
			response, err := client.Get(s.URL)
			if err != nil {
				results <- err
				return
			}
			if response.ProtoMajor != 2 {
				_ = response.Body.Close()
				results <- fmt.Errorf("protocol = %s", response.Proto)
				return
			}
			headers <- struct{}{}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && !bytes.Equal(body, payload) {
				err = fmt.Errorf("body length = %d", len(body))
			}
			results <- err
		}()
	}
	remotes := make(map[string]bool)
	for range requests {
		select {
		case <-headers:
		case err := <-results:
			t.Fatalf("request failed before headers: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("response headers did not reach client")
		}
	}
	listener.enabled.Store(true)
	start.Do(func() { close(proceed) })
	for range requests {
		time.Sleep(time.Millisecond)
		turn <- struct{}{}
		select {
		case result := <-writes:
			if result.err != nil {
				t.Fatal(result.err)
			}
			remotes[result.remote] = true
		case <-time.After(5 * time.Second):
			t.Fatal("handler writes did not complete")
		}
	}
	if len(remotes) != connections {
		t.Fatalf("used %d connections, want %d", len(remotes), connections)
	}
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("socket write did not block")
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
		t.Fatalf("settled budget retains grants: %+v", snapshot)
	}
	select {
	case err := <-results:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	release.Do(func() { close(listener.release) })
	for range requests {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("client did not complete")
		}
	}
}

func TestDownloadPacingHTTP1ContextEndsBeforeFinalFlush(t *testing.T) {
	requestContext := make(chan context.Context, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestContext <- r.Context()
		_, _ = w.Write([]byte("buffered"))
	}))
	listener := &pacingBlockingListener{
		Listener: s.Listener,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	s.Listener = listener
	s.Start()
	defer s.Close()
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(listener.release) })

	result := make(chan error, 1)
	go func() {
		response, err := s.Client().Get(s.URL)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	var ctx context.Context
	select {
	case ctx = <-requestContext:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach handler")
	}
	select {
	case <-listener.started:
	case <-time.After(5 * time.Second):
		t.Fatal("final socket write did not begin")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("request context remained active while final flush blocked")
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked flush was released: %v", err)
	default:
	}
	releaseOnce.Do(func() { close(listener.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after flush was released")
	}
}

func TestDownloadPacingHTTP2ConnIdleDoesNotProveHandlerReturned(t *testing.T) {
	var running atomic.Bool
	idle := make(chan struct{}, 1)
	returned := make(chan struct{})
	release := make(chan struct{})
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Store(true)
		defer func() {
			running.Store(false)
			close(returned)
		}()
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		<-release
	}))
	s.EnableHTTP2 = true
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateIdle && running.Load() {
			select {
			case idle <- struct{}{}:
			default:
			}
		}
	}
	s.StartTLS()
	defer s.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if response.ProtoMajor != 2 {
		t.Fatalf("protocol = %s, want HTTP/2", response.Proto)
	}
	cancel()
	_ = response.Body.Close()
	select {
	case <-idle:
	case <-returned:
		t.Fatal("handler returned before the connection became idle")
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled stream did not make its connection idle")
	}
	select {
	case <-returned:
		t.Fatal("connection idle was treated as handler completion")
	default:
	}
}
