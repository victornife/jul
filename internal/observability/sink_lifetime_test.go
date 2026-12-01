// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// A dropped (non-timeout) connection is redialed once, like log/syslog; a
// failed redial is reported, and a failed initial dial builds no writer.
func TestSyslogConnReconnect(t *testing.T) {
	dialErr := errors.New("no syslog daemon")
	if _, err := newSyslogConn(func() (net.Conn, error) { return nil, dialErr }, 134, "jul"); !errors.Is(err, dialErr) {
		t.Fatalf("initial dial err=%v", err)
	}
	peers := make(chan net.Conn, 4)
	var opened []net.Conn
	t.Cleanup(func() {
		for _, p := range opened {
			_ = p.Close()
		}
	})
	fail := false
	dial := func() (net.Conn, error) {
		if fail {
			return nil, dialErr
		}
		local, peer := net.Pipe()
		opened = append(opened, peer)
		peers <- peer
		return local, nil
	}
	conn, err := newSyslogConn(dial, 134, "jul")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = (<-peers).Close() // the daemon restarted
	got := make(chan string, 1)
	go func() {
		peer := <-peers
		buf := make([]byte, 256)
		n, _ := peer.Read(buf)
		_ = peer.Close()
		got <- string(buf[:n])
	}()
	if n, err := conn.Write([]byte("record")); err != nil || n != len("record") {
		t.Fatalf("write after reconnect: n=%d err=%v", n, err)
	}
	if line := <-got; !strings.HasPrefix(line, "<134>") || !strings.HasSuffix(line, "jul["+strconv.Itoa(os.Getpid())+"]: record\n") {
		t.Fatalf("syslog line=%q", line)
	}
	fail = true
	if _, err := conn.Write([]byte("record\n")); !errors.Is(err, dialErr) {
		t.Fatalf("write with failed redial: err=%v", err)
	}
}

// Releasing a file whose writer is stalled must not hold the shared registry
// lock, which would block building sinks for unrelated paths.
func TestAccessFileReleaseDoesNotBlockRegistry(t *testing.T) {
	dir := t.TempDir()
	lease, err := acquireAccessFile(context.Background(), config.AccessLogConfig{File: filepath.Join(dir, "stalled.log")})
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
		other, err := acquireAccessFile(context.Background(), config.AccessLogConfig{File: filepath.Join(dir, "other.log")})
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

// A path whose last writer is still closing keeps a single rotating writer:
// reacquiring it waits (bounded by the caller's deadline) for that close,
// while unrelated paths and the serving sink keep working.
func TestAccessFileReacquireWaitsForClosingWriter(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("descriptor accounting uses /proc/self/fd")
	}
	dir := t.TempDir()
	pathA, pathB, pathC := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log"), filepath.Join(dir, "c.log")
	cfgA := config.AccessLogConfig{Sinks: []string{"file"}, File: pathA, Format: "json", RotateMaxMB: 1, RotateKeep: 3}

	// Generation 1 logs to A, filling it close to the 1 MB rotation size.
	a1, err := acquireAccessFile(context.Background(), cfgA)
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("x", 1023) + "\n"
	// 1023 KiB plus 1012 bytes plus the 8-byte last record leaves A 4 bytes
	// short of 1 MiB, so the next record must rotate.
	for i := 0; i < 1023; i++ {
		if _, err := a1.Write([]byte(filler)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a1.Write([]byte(filler[1024-1012:])); err != nil {
		t.Fatal(err)
	}
	if _, err := a1.Write([]byte("a1-last\n")); err != nil {
		t.Fatal(err)
	}
	// Generation 2 (B) serves while A's writer is stuck closing.
	sinksB, closersB, err := BuildAccessSinks(config.AccessLogConfig{Sinks: []string{"file"}, File: pathB, Format: "json"}, newBase())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closersB[0].Close() }()
	a1.state.mu.Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			a1.state.mu.Unlock()
		}
	}
	defer unlock()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = a1.Close()
	}()
	for deadline := time.Now().Add(2 * time.Second); ; {
		accessFiles.Lock()
		st := accessFiles.entries[pathA]
		closing := st != nil && st.closing != nil
		accessFiles.Unlock()
		if closing {
			break
		}
		if time.Now().After(deadline) {
			unlock()
			<-closed
			t.Fatal("A left the registry before its writer closed")
		}
		time.Sleep(time.Millisecond)
	}

	// Generation 3 returns to A before the old writer closed: its build times
	// out and leaves the serving generation (B) intact.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	_, _, err = BuildAccessSinksContext(ctx, cfgA, newBase())
	cancel()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("early reacquire err=%v, want deadline", err)
	}
	if n := countOpenFile(pathA); n != 1 {
		t.Fatalf("A has %d open descriptors during close, want only the old writer", n)
	}
	sinksB[0].Log(middleware.AccessRecord{Method: "GET", Path: "/b", RequestID: "b"})
	if ids, _ := readAccessRecords(t, pathB); len(ids) != 1 || ids[0] != "b" {
		t.Fatalf("serving generation records=%v", ids)
	}

	// An unrelated path acquires and writes while A is closing.
	c, err := acquireAccessFile(context.Background(), config.AccessLogConfig{File: pathC})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("c\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	// A reacquire waits for the close, then reopens the one writer.
	reacquired := make(chan *accessFileLease, 1)
	go func() {
		lease, err := acquireAccessFile(context.Background(), cfgA)
		if err != nil {
			t.Error(err)
		}
		reacquired <- lease
	}()
	select {
	case <-reacquired:
		t.Fatal("A reacquired before its previous writer closed")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-closed
	a2 := <-reacquired
	if a2 == nil {
		t.FailNow()
	}
	defer func() { _ = a2.Close() }()
	// The first record of the new writer crosses the rotation size.
	if _, err := a2.Write([]byte("a2-first\n")); err != nil {
		t.Fatal(err)
	}
	if n := countOpenFile(pathA); n != 1 {
		t.Fatalf("A has %d open descriptors after reopen", n)
	}
	active, err := os.ReadFile(pathA)
	if err != nil {
		t.Fatal(err)
	}
	if string(active) != "a2-first\n" {
		t.Fatalf("active A has %d bytes, want only the new record", len(active))
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "a-*.log"))
	if len(backups) != 1 {
		t.Fatalf("backups=%v", backups)
	}
	old, _ := os.ReadFile(backups[0])
	if !strings.HasSuffix(string(old), "a1-last\n") || strings.Contains(string(old), "a2") {
		t.Fatalf("rotated backup has wrong records (len %d)", len(old))
	}
}
