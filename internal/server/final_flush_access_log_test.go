// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
	"jul/internal/observability"
	"jul/internal/respwriter"
)

// openDescriptorsFor counts this process's descriptors open on path.
func openDescriptorsFor(t *testing.T, path string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil && target == path {
			count++
		}
	}
	return count
}

// A reload that changes the access-log file while net/http is still flushing a
// buffered HTTP/1 response must write that request's record to the old file
// exactly once, before the old generation releases its file lease, and must not
// leave the retired file reopened afterwards.
func TestHTTP1FinalFlushAccessLogDestinationChange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("descriptor accounting uses /proc/self/fd")
	}
	for _, tt := range []struct {
		name    string
		outcome string
		// duringHandler retires the generation before the handler writes or
		// returns, rather than while the final flush is blocked.
		duringHandler bool
		// beforeAccessLog pauses after the generation pin but before the
		// access-log middleware runs.
		beforeAccessLog bool
	}{
		{name: "successful flush", outcome: "flush"},
		{name: "flush timeout", outcome: "timeout"},
		{name: "connection abort", outcome: "abort"},
		// The retirement grace expires and force-closes the old generation's
		// resources while the final flush is still blocked.
		{name: "forced retirement then flush", outcome: "forced"},
		{name: "graceful retirement during handler", outcome: "flush", duringHandler: true},
		{name: "forced retirement during handler", outcome: "forced", duringHandler: true},
		{name: "forced retirement before access log", outcome: "forced", duringHandler: true, beforeAccessLog: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			pathA, pathB := filepath.Join(dir, "a", "access.log"), filepath.Join(dir, "b", "access.log")
			sinks := func(path string) ([]middleware.AccessSink, func()) {
				sinks, closers, err := observability.BuildAccessSinks(config.AccessLogConfig{
					Sinks: []string{"file"}, File: path, Format: "json",
				}, quietLogger())
				if err != nil {
					t.Fatal(err)
				}
				return sinks, func() {
					for _, c := range closers {
						_ = c.Close()
					}
				}
			}
			sinksA, closeA := sinks(pathA)
			sinksB, closeB := sinks(pathB)
			defer closeB()

			initial := cfgWithReturn(":0", http.StatusOK)
			flushDeadline := 300 * time.Millisecond
			if tt.outcome == "forced" {
				initial.Global.ShutdownTimeout = config.Duration(50 * time.Millisecond)
				flushDeadline = 5 * time.Second
			}
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.baseCtx = context.Background()
			returned, entered, proceed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			setA := middleware.NewAccessSinkSet(sinksA...)
			oldHandler := http.Handler(middleware.AccessLogSet(setA)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				if !tt.beforeAccessLog {
					close(entered)
					if tt.duringHandler {
						<-proceed
					}
				}
				_, _ = io.WriteString(w, "buffered-export")
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(flushDeadline))
				respwriter.ObserveHTTP1Finalization(r, func(error) {})
			})))
			if tt.beforeAccessLog {
				logged := oldHandler
				oldHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(entered)
					<-proceed
					logged.ServeHTTP(w, r)
				})
			}
			// Wrap as HandlerFactory does, so the generation must discover the
			// sinks through the production loaded-access wrapper.
			old := newHandlerGen(srv.baseCtx, time.Second, WrapHandlersWithLoadedAccess(map[string]http.Handler{
				":0": middleware.WithAccessSinks(oldHandler, setA),
			}, nil, "", nil, nil, nil), nil, 1)
			srv.handlers.Store(old)

			server := httptest.NewUnstartedServer(srv.dynamicHandler(":0"))
			server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
				return respwriter.SendTimeoutContext(ctx, conn)
			}
			server.Config.ConnState = respwriter.SendTimeoutConnState
			serverSide, peer := net.Pipe()
			server.Listener.Close()
			server.Listener = &finalFlushPipeListener{conn: respwriter.WithSendTimeoutConnection(serverSide), closed: make(chan struct{})}
			server.Start()
			defer server.Close()
			defer peer.Close()
			if _, err := io.WriteString(peer, "GET /old HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if tt.duringHandler {
				<-entered
			} else {
				close(proceed)
				<-returned
			}

			// The final flush is blocked: publish a generation logging to B and
			// retire the old one, whose resources own file A.
			retired := make(chan struct{})
			srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{
				":0": middleware.WithAccessSinks(middleware.AccessLogSet(middleware.NewAccessSinkSet(sinksB...))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})), nil),
			}, nil, 2))
			srv.retireGen(old, func() { closeA(); close(retired) }, nil, nil)
			if tt.outcome == "forced" {
				select {
				case <-retired:
				case <-time.After(3 * time.Second):
					t.Fatal("grace expiry did not force retirement")
				}
			} else {
				select {
				case <-retired:
					t.Fatal("old access-log file closed before its final record")
				case <-time.After(50 * time.Millisecond):
				}
			}
			srv.dynamicHandler(":0").ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/new", nil))
			if tt.duringHandler {
				close(proceed)
				<-returned
			}

			switch tt.outcome {
			case "flush", "forced":
				response, err := http.ReadResponse(bufio.NewReader(peer), nil)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(io.LimitReader(response.Body, int64(len("buffered-export"))))
				if err != nil || string(body) != "buffered-export" {
					t.Fatalf("body=%q error=%v", body, err)
				}
			case "abort":
				_ = peer.Close()
			}
			select {
			case <-retired:
			case <-time.After(3 * time.Second):
				t.Fatal("old generation did not retire after its record")
			}
			if tt.outcome == "forced" {
				// Retirement already happened; wait for the deferred record and
				// the release of its held lease.
				deadline := time.Now().Add(3 * time.Second)
				for time.Now().Before(deadline) {
					data, _ := os.ReadFile(pathA)
					if strings.Contains(string(data), `"path":"/old"`) && openDescriptorsFor(t, pathA) == 0 {
						break
					}
					time.Sleep(time.Millisecond)
				}
			}

			dataA, err := os.ReadFile(pathA)
			if err != nil {
				t.Fatal(err)
			}
			dataB, err := os.ReadFile(pathB)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(dataA), `"path":"/old"`); got != 1 || strings.Contains(string(dataA), "/new") {
				t.Fatalf("old destination records=%d content=%s", got, dataA)
			}
			if got := strings.Count(string(dataB), `"path":"/new"`); got != 1 || strings.Contains(string(dataB), "/old") {
				t.Fatalf("new destination records=%d content=%s", got, dataB)
			}
			if n := openDescriptorsFor(t, pathA); n != 0 {
				t.Fatalf("retired access-log file has %d open descriptors", n)
			}
		})
	}
}
