// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
)

// reconnectingWriter mimics log/syslog: a write after Close silently
// reconnects, leaving a connection the closer no longer owns.
type reconnectingWriter struct {
	mu      sync.Mutex
	open    int
	closed  bool
	records []string
}

func (w *reconnectingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		w.closed = false
		w.open++
	}
	w.records = append(w.records, string(p))
	return len(p), nil
}

func (w *reconnectingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		w.open--
	}
	return nil
}

func (w *reconnectingWriter) state() (open int, records []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.open, append([]string(nil), w.records...)
}

type pipeListener struct {
	conn   net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	if c := l.conn; c != nil {
		l.conn = nil
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

type sinkProbe struct {
	name  string
	build func(t *testing.T) (sinks []middleware.AccessSink, retire func(), check func(wantRecords int) error)
}

func countOpenFile(path string) int {
	entries, _ := os.ReadDir("/proc/self/fd")
	n := 0
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil && target == path {
			n++
		}
	}
	return n
}

func sinkProbes() []sinkProbe {
	return []sinkProbe{
		{name: "file", build: func(t *testing.T) ([]middleware.AccessSink, func(), func(int) error) {
			path := filepath.Join(t.TempDir(), "access.log")
			sinks, closers, err := BuildAccessSinks(config.AccessLogConfig{Sinks: []string{"file"}, File: path, Format: "json"}, newBase())
			if err != nil {
				t.Fatal(err)
			}
			return sinks, func() { _ = closers[0].Close() }, func(want int) error {
				data, err := os.ReadFile(path)
				if err != nil && (want != 0 || !errors.Is(err, os.ErrNotExist)) {
					return err
				}
				if got := strings.Count(string(data), `"path":"/req"`); got != want {
					return fmt.Errorf("file records=%d want %d", got, want)
				}
				if n := countOpenFile(path); n != 0 {
					return fmt.Errorf("retired file has %d open descriptors", n)
				}
				return nil
			}
		}},
		{name: "syslog", build: func(t *testing.T) ([]middleware.AccessSink, func(), func(int) error) {
			fake := &reconnectingWriter{open: 1}
			previous := syslogWriterFactory
			syslogWriterFactory = func() (io.WriteCloser, error) { return fake, nil }
			t.Cleanup(func() { syslogWriterFactory = previous })
			sinks, closers, err := BuildAccessSinks(config.AccessLogConfig{Sinks: []string{"syslog"}, Format: "json"}, newBase())
			if err != nil {
				t.Fatal(err)
			}
			return sinks, func() { _ = closers[0].Close() }, func(want int) error {
				open, records := fake.state()
				if got := strings.Count(strings.Join(records, ""), `"path":"/req"`); got != want {
					return fmt.Errorf("syslog records=%d want %d", got, want)
				}
				if open != 0 {
					return fmt.Errorf("retired syslog writer has %d open connections", open)
				}
				return nil
			}
		}},
	}
}

// Retiring a sink while a request is in its handler or blocked in its HTTP/1
// final flush must emit that request's record exactly once and then release
// the sink without reopening it. A request arriving after retirement must not
// reopen the sink.
func TestAccessSinkRetirementOwnership(t *testing.T) {
	for _, probe := range sinkProbes() {
		t.Run(probe.name+"/during handler", func(t *testing.T) {
			sinks, retire, check := probe.build(t)
			entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			handler := middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-proceed
				_, _ = io.WriteString(w, "ok")
			}))
			go func() {
				defer close(done)
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/req", nil))
			}()
			<-entered
			retire()
			close(proceed)
			<-done
			if err := check(1); err != nil {
				t.Fatal(err)
			}
		})
		t.Run(probe.name+"/during final flush", func(t *testing.T) {
			sinks, retire, check := probe.build(t)
			returned := make(chan struct{})
			handler := middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				_, _ = io.WriteString(w, "buffered")
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
				respwriter.ObserveHTTP1Finalization(r, func(error) {})
			}))
			server := httptest.NewUnstartedServer(handler)
			server.Config.ConnContext = respwriter.SendTimeoutContext
			server.Config.ConnState = respwriter.SendTimeoutConnState
			serverSide, peer := net.Pipe()
			server.Listener.Close()
			server.Listener = &pipeListener{conn: respwriter.WithSendTimeoutConnection(serverSide), closed: make(chan struct{})}
			server.Start()
			defer server.Close()
			defer peer.Close()
			if _, err := io.WriteString(peer, "GET /req HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			<-returned
			retire()
			response, err := http.ReadResponse(bufio.NewReader(peer), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(io.LimitReader(response.Body, int64(len("buffered"))))
			// The record is emitted asynchronously after the final flush.
			deadline := time.Now().Add(2 * time.Second)
			err = check(1)
			for err != nil && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
				err = check(1)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
		t.Run(probe.name+"/after retirement", func(t *testing.T) {
			sinks, retire, check := probe.build(t)
			retire()
			middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "late")
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/req", nil))
			if err := check(0); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A request that outlives the retired-sink hold limit, such as a WebSocket,
// must not keep the sink open: it is released within the limit while the
// request is still running, its late record is dropped without reopening the
// file or reconnecting syslog, and the file's shared write health is unchanged.
func TestAccessSinkRetirementBoundedTeardown(t *testing.T) {
	previous := retiredSinkHoldLimit
	retiredSinkHoldLimit = 50 * time.Millisecond
	t.Cleanup(func() { retiredSinkHoldLimit = previous })
	for _, probe := range sinkProbes() {
		t.Run(probe.name, func(t *testing.T) {
			if probe.name == "file" && runtime.GOOS != "linux" {
				t.Skip("descriptor accounting uses /proc/self/fd")
			}
			sinks, retire, check := probe.build(t)
			// Emit one earlier record so the file sink holds an open descriptor.
			middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "first")
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/req", nil))
			entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			handler := middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-proceed
				_, _ = io.WriteString(w, "long-lived")
			}))
			go func() {
				defer close(done)
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/req", nil))
			}()
			<-entered
			retired := time.Now()
			retire()
			deadline := retired.Add(2 * time.Second)
			err := check(1)
			for err != nil && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
				err = check(1)
			}
			if err != nil {
				t.Fatalf("sink not released while request still running: %v", err)
			}
			if elapsed := time.Since(retired); elapsed < retiredSinkHoldLimit {
				t.Fatalf("sink released after %s, before the %s hold limit", elapsed, retiredSinkHoldLimit)
			}
			close(proceed)
			<-done
			if err := check(1); err != nil {
				t.Fatalf("late record reopened or wrote to the retired sink: %v", err)
			}
		})
	}
	t.Run("file health", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "access.log")
		cfg := config.AccessLogConfig{Sinks: []string{"file"}, File: path, Format: "json"}
		oldSinks, oldClosers, err := BuildAccessSinks(cfg, newBase())
		if err != nil {
			t.Fatal(err)
		}
		newSinks, newClosers, err := BuildAccessSinks(cfg, newBase())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = newClosers[0].Close() }()
		release := oldSinks[0].(middleware.HeldAccessSink).HoldAccessSink()
		_ = oldClosers[0].Close()
		time.Sleep(4 * retiredSinkHoldLimit)
		oldSinks[0].Log(middleware.AccessRecord{Method: "GET", Path: "/dropped", RequestID: "dropped"})
		release()
		newSinks[0].Log(middleware.AccessRecord{Method: "GET", Path: "/kept", RequestID: "kept"})
		if failures, _, failing := AccessLogWriteHealthForPath(path); failures != 0 || failing {
			t.Fatalf("retired drop changed shared health: failures=%d failing=%t", failures, failing)
		}
		if ids, _ := readAccessRecords(t, path); len(ids) != 1 || ids[0] != "kept" {
			t.Fatalf("records=%v", ids)
		}
	})
}

// pipeSyslog serves syslogConn over net.Pipe peers that never read, counting
// dials so a reconnect after retirement is visible.
type pipeSyslog struct {
	mu    sync.Mutex
	dials int
	peers []net.Conn
}

func (p *pipeSyslog) dial() (net.Conn, error) {
	client, peer := net.Pipe()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dials++
	p.peers = append(p.peers, peer)
	return client, nil
}

func (p *pipeSyslog) dialCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dials
}

func (p *pipeSyslog) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, peer := range p.peers {
		_ = peer.Close()
	}
}

// A syslog daemon that stops reading must not keep a retired sink open past
// the hold limit: release closes the connection under the blocked write.
func TestAccessSinkRetirementBlockedSyslogWrite(t *testing.T) {
	previousLimit, previousTimeout, previousFactory := retiredSinkHoldLimit, syslogWriteTimeout, syslogWriterFactory
	retiredSinkHoldLimit, syslogWriteTimeout = 50*time.Millisecond, time.Minute
	pipes := &pipeSyslog{}
	syslogWriterFactory = func() (io.WriteCloser, error) { return newSyslogConn(pipes.dial, 134, "jul") }
	t.Cleanup(func() {
		retiredSinkHoldLimit, syslogWriteTimeout, syslogWriterFactory = previousLimit, previousTimeout, previousFactory
		pipes.closeAll()
	})
	sinks, closers, err := BuildAccessSinks(config.AccessLogConfig{Sinks: []string{"syslog"}, Format: "json"}, newBase())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		middleware.AccessLog(sinks...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/req", nil))
	}()
	select {
	case <-done:
		t.Fatal("record write did not block on the non-reading peer")
	case <-time.After(50 * time.Millisecond):
	}
	retired := time.Now()
	if err := closers[0].Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked syslog write kept the retired sink open past the hold limit")
	}
	if elapsed := time.Since(retired); elapsed < retiredSinkHoldLimit {
		t.Fatalf("released after %s, before the %s hold limit", elapsed, retiredSinkHoldLimit)
	}
	if n := pipes.dialCount(); n != 1 {
		t.Fatalf("syslog dials=%d want 1 (no reconnect after retirement)", n)
	}
}

func TestSyslogConnWriteDeadline(t *testing.T) {
	previous := syslogWriteTimeout
	syslogWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { syslogWriteTimeout = previous })
	pipes := &pipeSyslog{}
	t.Cleanup(pipes.closeAll)
	conn, err := newSyslogConn(pipes.dial, 134, "jul")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = conn.Write([]byte("record"))
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("write error=%v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timed-out write took %s", elapsed)
	}
	if n := pipes.dialCount(); n != 1 {
		t.Fatalf("dials=%d, want no retry after a timeout", n)
	}
	_ = conn.Close()
	if _, err := conn.Write([]byte("late")); !errors.Is(err, errSinkRetired) || pipes.dialCount() != 1 {
		t.Fatalf("write after close: err=%v dials=%d", err, pipes.dialCount())
	}
}

// Releasing a file whose writer is stalled must not hold the shared registry
// lock, which would block building sinks for unrelated paths.
func TestAccessFileReleaseDoesNotBlockRegistry(t *testing.T) {
	dir := t.TempDir()
	lease, err := acquireAccessFile(config.AccessLogConfig{File: filepath.Join(dir, "stalled.log")})
	if err != nil {
		t.Fatal(err)
	}
	lease.state.mu.Lock() // a write in progress on a stalled disk
	released := make(chan struct{})
	go func() {
		defer close(released)
		_ = lease.Close()
	}()
	acquired := make(chan *accessFileLease)
	go func() {
		other, err := acquireAccessFile(config.AccessLogConfig{File: filepath.Join(dir, "other.log")})
		if err != nil {
			t.Error(err)
		}
		acquired <- other
	}()
	select {
	case other := <-acquired:
		_ = other.Close()
	case <-time.After(2 * time.Second):
		lease.state.mu.Unlock()
		t.Fatal("a stalled writer's release blocked an unrelated file sink")
	}
	lease.state.mu.Unlock()
	<-released
}
