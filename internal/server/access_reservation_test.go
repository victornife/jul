// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/lifecycle"
	"jul/internal/middleware"
)

type hookHeldSink struct{ hold func() func() }

func (hookHeldSink) Log(middleware.AccessRecord) {}

func (s hookHeldSink) HoldAccessSink() func() { return s.hold() }

func reservingGen(t *testing.T, srv *Server, id uint64, sink middleware.AccessSink) *handlerGen {
	t.Helper()
	set := middleware.NewAccessSinkSet(sink)
	h := middleware.AccessLogSet(set)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	g := newHandlerGen(srv.baseCtx, time.Second, WrapHandlersWithLoadedAccess(map[string]http.Handler{
		":0": middleware.WithAccessSinks(h, set),
	}, nil, "", nil, nil, nil), nil, id)
	if len(g.accessSets) != 1 {
		t.Fatalf("generation discovered %d access sink sets through the loaded-access wrapper", len(g.accessSets))
	}
	return g
}

// A reservation discarded because its generation began retiring is released
// after download-budget selection, so a release blocked on sink I/O cannot
// hold the selection lock that every other request needs.
func TestDiscardedAccessReservationReleasedOutsidePacingLock(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	cfg := cfgWithReturn(":0", http.StatusOK)
	srv := New(cfg, cfg, lifecycle.ComputeFingerprint(cfg), quietLogger(), nil, nil, nil)
	srv.baseCtx = context.Background()
	srv.DownloadBudget = manager

	next := reservingGen(t, srv, 2, hookHeldSink{hold: func() func() { return func() {} }})
	releasing, unblock := make(chan struct{}), make(chan struct{})
	var old *handlerGen
	first := true
	old = reservingGen(t, srv, 1, hookHeldSink{hold: func() func() {
		if !first {
			return func() {}
		}
		first = false
		// Retirement begins after this request pinned old but before its
		// retiring check: the reservation is discarded and the request retries.
		old.retiring.Store(true)
		srv.handlers.Store(next)
		return func() {
			close(releasing)
			<-unblock
		}
	}})
	srv.handlers.Store(old)

	handler := srv.dynamicHandler(":0")
	stalled := make(chan struct{})
	go func() {
		defer close(stalled)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/stalled", nil))
	}()
	<-releasing
	unrelated := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/unrelated", nil))
		unrelated <- rec.Code
	}()
	select {
	case code := <-unrelated:
		if code != http.StatusOK {
			t.Fatalf("unrelated status=%d", code)
		}
	case <-time.After(2 * time.Second):
		close(unblock)
		t.Fatal("a stalled discarded reservation release blocked an unrelated request")
	}
	close(unblock)
	<-stalled
	if n := old.inflight.Load(); n != 0 {
		t.Fatalf("retired generation inflight=%d", n)
	}
}

// A request answered before it reaches AccessLog releases its reservation.
func TestEarlyExitReleasesAccessReservation(t *testing.T) {
	cfg := cfgWithReturn(":0", http.StatusOK)
	srv := New(cfg, cfg, lifecycle.ComputeFingerprint(cfg), quietLogger(), nil, nil, nil)
	srv.baseCtx = context.Background()
	held, released := 0, 0
	g := reservingGen(t, srv, 1, hookHeldSink{hold: func() func() {
		held++
		return func() { released++ }
	}})
	srv.handlers.Store(g)
	// No handler for this listener: the server answers 503 before AccessLog.
	rec := httptest.NewRecorder()
	srv.dynamicHandler(":missing").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable || held != 1 || released != 1 {
		t.Fatalf("status=%d held=%d released=%d", rec.Code, held, released)
	}
	// Through AccessLog the reservation is claimed and released exactly once.
	srv.dynamicHandler(":0").ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if held != 2 || released != 2 {
		t.Fatalf("held=%d released=%d", held, released)
	}
}
