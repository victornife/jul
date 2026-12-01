// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/lifecycle"
	"jul/internal/respwriter"
)

type finalFlushPipeListener struct {
	conn   net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *finalFlushPipeListener) Accept() (net.Conn, error) {
	if c := l.conn; c != nil {
		l.conn = nil
		return c, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *finalFlushPipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *finalFlushPipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// A reload that retires a generation while net/http is still flushing its
// buffered HTTP/1 response must keep that generation's access-log sinks open
// until the deferred record has been emitted, then release exactly once.
func TestHTTP1FinalFlushHoldsGenerationUntilAccessRecord(t *testing.T) {
	for _, tt := range []struct {
		name  string
		abort bool
	}{
		{name: "flush timeout"},
		{name: "connection abort", abort: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			initial := cfgWithReturn(":0", http.StatusOK)
			srv := New(initial, initial, lifecycle.ComputeFingerprint(initial), quietLogger(), nil, nil, nil)
			srv.baseCtx = context.Background()

			var sinkClosed, lateRecords, records, retired atomic.Int64
			emitted := make(chan struct{}, 1)
			returned := make(chan struct{})
			old := newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{
				":0": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(returned)
					_, _ = io.WriteString(w, "buffered-export")
					_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(150 * time.Millisecond))
					respwriter.ObserveHTTP1Finalization(r, func(error) {})
					if !respwriter.AfterHTTP1Finalization(r, func() {
						if sinkClosed.Load() != 0 {
							lateRecords.Add(1)
						}
						records.Add(1)
						emitted <- struct{}{}
					}) {
						t.Error("final flush was not deferred")
					}
				}),
			}, nil, 1)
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
			if _, err := io.WriteString(peer, "GET / HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			<-returned
			// The handler returned but the peer is not reading: the final
			// flush is blocked. Publish a new generation and retire the old one,
			// whose resources include the access-log sink.
			srv.handlers.Store(newHandlerGen(srv.baseCtx, time.Second, map[string]http.Handler{}, nil, 2))
			srv.retireGen(old, func() {
				retired.Add(1)
				sinkClosed.Store(1)
			}, nil, nil)
			if old.inflight.Load() != 1 || retired.Load() != 0 {
				t.Fatalf("generation released before its record: inflight=%d retired=%d", old.inflight.Load(), retired.Load())
			}
			if tt.abort {
				_ = peer.Close()
			}
			select {
			case <-emitted:
			case <-time.After(2 * time.Second):
				t.Fatal("access record was not emitted")
			}
			select {
			case <-old.drained:
			case <-time.After(2 * time.Second):
				t.Fatal("generation did not drain after the record")
			}
			deadline := time.Now().Add(time.Second)
			for retired.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if lateRecords.Load() != 0 || records.Load() != 1 || retired.Load() != 1 || old.inflight.Load() != 0 {
				t.Fatalf("late=%d records=%d retired=%d inflight=%d",
					lateRecords.Load(), records.Load(), retired.Load(), old.inflight.Load())
			}
		})
	}
}
