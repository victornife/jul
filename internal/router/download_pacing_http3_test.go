// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package router

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
)

func TestDownloadPacingSendTimeoutHTTP3(t *testing.T) {
	testDownloadPacingTimeoutHTTP3(t, false)
}

func TestDownloadPacingWriteTimeoutHTTP3(t *testing.T) {
	testDownloadPacingTimeoutHTTP3(t, true)
}

func testDownloadPacingTimeoutHTTP3(t *testing.T, absolute bool) {
	t.Helper()
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 4096}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	held, err := budget.Acquire(context.Background(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Settle(0)
	results := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte("x"))
		results <- err
	})
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "test", SendTimeout: config.Duration(50 * time.Millisecond),
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
	}}}
	if absolute {
		cfg.Servers[0].SendTimeout = 0
		cfg.Servers[0].WriteTimeout = config.Duration(50 * time.Millisecond)
	}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return handler, nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
		OnSelection:   func(middleware.DownloadPacingSelection) {},
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer certServer.Close()
	connection, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	paced := pacing(router.For("test"))
	server := &http3.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paced.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}), TLSConfig: certServer.TLS}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = server.Serve(connection) }()
	defer func() { _ = server.Close(); <-serveDone }()
	transport := &http3.Transport{TLSClientConfig: certServer.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		response, err := client.Get("https://" + connection.LocalAddr().String())
		if err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case err := <-results:
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, middleware.ErrDownloadPacingWaitTimeout) {
			t.Errorf("write error = %v, want send timeout", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Error("send timeout did not bound grant wait")
	}
	<-done
}
