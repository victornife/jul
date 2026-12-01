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
