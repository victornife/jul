// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
)

type pacingFinalFlushConn struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
	result   chan pacingFinalFlushResult
}

type pacingFinalFlushResult struct {
	deadline time.Time
	body     string
	err      error
}

func (c *pacingFinalFlushConn) SetWriteDeadline(deadline time.Time) error {
	c.mu.Lock()
	c.deadline = deadline
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(deadline)
}

func (c *pacingFinalFlushConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	n, err := c.Conn.Write(p)
	c.result <- pacingFinalFlushResult{deadline, string(p), err}
	return n, err
}

func TestDownloadPacingHTTP1FinalFlushDeadline(t *testing.T) {
	for _, trailers := range []bool{false, true} {
		for _, preserve := range []bool{false, true} {
			t.Run(fmt.Sprintf("trailers=%t/preserve=%t", trailers, preserve), func(t *testing.T) {
				budget := pacingBudget(t, 65536, 4)
				defer budget.Close()
				pacing, err := DownloadPacing(budget, DownloadPacingOptions{
					WriteTimeout: 75 * time.Millisecond, WaitTimeout: time.Second,
					PreserveServerDeadline: preserve, OnSelection: ignorePacingSelection,
					RouteEligible:  func(*http.Request) bool { return true },
					RouteSupported: func(*http.Request) bool { return true },
				})
				if err != nil {
					t.Fatal(err)
				}
				result := make(chan pacingFinalFlushResult, 4)
				returned := make(chan struct{})
				server := httptest.NewUnstartedServer(pacing(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					defer close(returned)
					if trailers {
						w.Header().Set("Trailer", "X-Result")
					}
					_, _ = io.WriteString(w, "buffered-export")
					if trailers {
						w.Header().Set("X-Result", "complete")
					}
				})))
				server.Config.ConnContext = reqdeadline.ConnContext
				serverSide, peer := net.Pipe()
				tracked := &pacingFinalFlushConn{Conn: serverSide, result: result}
				server.Listener.Close()
				server.Listener = &pacingPipeListener{conn: tracked, closed: make(chan struct{})}
				server.Start()
				defer server.Close()
				defer peer.Close()
				if err := peer.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(peer, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 8\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				select {
				case <-returned:
				case <-time.After(time.Second):
					t.Fatal("buffered handler did not return")
				}
				select {
				case got := <-result:
					var netErr net.Error
					if got.deadline.IsZero() || !errors.As(got.err, &netErr) || !netErr.Timeout() ||
						!strings.Contains(got.body, "buffered-export") ||
						(trailers && !strings.Contains(got.body, "X-Result: complete")) {
						t.Fatalf("final socket flush: deadline=%v error=%v body=%q", got.deadline, got.err, got.body)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("post-handler socket flush was not bounded")
				}
			})
		}
	}
}

type pacingPipeListener struct {
	conn   net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pacingPipeListener) Accept() (net.Conn, error) {
	if l.conn != nil {
		c := l.conn
		l.conn = nil
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}
func (l *pacingPipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}
func (l *pacingPipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestDownloadPacingHTTP1FinalizationPreservesDeadlineAndFailsClosed(t *testing.T) {
	writer := pacingWriter()
	var got time.Time
	writer.deadline = func(deadline time.Time) error { got = deadline; return nil }
	absolute := time.Now().Add(10 * time.Millisecond)
	pw := &downloadPacingWriter{
		controller: http.NewResponseController(writer),
		opts:       DownloadPacingOptions{WriteTimeout: time.Second},
	}
	pw.deadlines = newPacingDeadlines(context.Background(), pw.controller, absolute, true)
	defer pw.deadlines.close()
	pw.boundHTTP1Finalization()
	if !got.Equal(absolute) {
		t.Fatalf("finalization extended absolute deadline: got=%v want=%v", got, absolute)
	}
	pw.hijacked = true
	got = time.Time{}
	pw.boundHTTP1Finalization()
	if !got.IsZero() {
		t.Fatal("finalization touched a hijacked connection")
	}
	pw.hijacked = false
	failure := errors.New("write deadline unavailable")
	writer.deadline = func(time.Time) error { return failure }
	defer func() {
		if value := recover(); value != http.ErrAbortHandler || !errors.Is(pw.err, failure) {
			t.Fatalf("finalization did not abort: panic=%v error=%v", value, pw.err)
		}
	}()
	pw.boundHTTP1Finalization()
}

func TestDownloadPacingHTTP2BlockedWriteDeadlineIsStreamLocal(t *testing.T) {
	testDownloadPacingHTTP2BlockedWriteDeadlineIsStreamLocal(t, false)
}

func TestDownloadPacingHTTP2BlockedWriteWithOpenRequestBody(t *testing.T) {
	testDownloadPacingHTTP2BlockedWriteDeadlineIsStreamLocal(t, true)
}

func testDownloadPacingHTTP2BlockedWriteDeadlineIsStreamLocal(t *testing.T, openBody bool) {
	t.Helper()
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: downloadbudget.MaxBurst}, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	started := make(chan net.Conn, 1)
	result := make(chan error, 1)
	sibling := make(chan net.Conn, 1)
	pacing, err := DownloadPacing(budget, DownloadPacingOptions{
		WriteTimeout: 500 * time.Millisecond, WaitTimeout: 2 * time.Second, PreserveServerDeadline: true,
		OnSelection: func(DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	paced := pacing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(pacingHTTP2ConnKey{}).(net.Conn)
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
	server := httptest.NewUnstartedServer(paced)
	server.EnableHTTP2 = true
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, pacingHTTP2ConnKey{}, conn)
	}
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 10 * time.Second
	request, err := http.NewRequest(http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if openBody {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		request.Method = http.MethodPost
		request.Body = reader
		request.ContentLength = -1
	}
	response, err := client.Do(request)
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
		t.Fatal("blocked HTTP/2 stream did not time out")
	}
	probe, err := client.Head(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = probe.Body.Close()
	if probe.ProtoMajor != 2 || probe.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("deadline affected sibling connection: %s %d", probe.Proto, probe.StatusCode)
	}
}
