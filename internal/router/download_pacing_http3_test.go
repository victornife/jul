// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package router

import (
	"context"
	"errors"
	"io"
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

func TestDownloadPacingPreselectedHTTP3Routes(t *testing.T) {
	r := preselectionTestRouter(t)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	selected := make(chan middleware.DownloadPacingSelection, 1)
	eligible := func(req *http.Request) bool {
		server, location, ok := PreselectedLocation(req)
		return ok && server == 0 && location == 0
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible: eligible, RouteSupported: preselectedWithoutPlugins, HTTP3Eligible: eligible,
		HTTP3Contract: &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: downloadbudget.MaxChunk},
		OnSelection:   func(s middleware.DownloadPacingSelection) { selected <- s },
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
	handler := middleware.RequestID()(r.PreselectFor("test")(pacing(r.ForPreselected("test"))))
	server := &http3.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handler.ServeHTTP(middleware.NewRecorder(w).Writer(), req)
	}), TLSConfig: certServer.TLS}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = server.Serve(connection) }()
	defer func() { _ = server.Close(); <-serveDone }()
	transport := &http3.Transport{TLSClientConfig: certServer.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	for _, tc := range []struct {
		name, path, contentType string
		status                  int
		selection               middleware.DownloadPacingSelection
		body                    string
	}{
		{"protected", "/download", "", http.StatusOK, middleware.DownloadPacingSelected, "download"},
		{"spoofed-grpc", "/download", "application/grpc", http.StatusServiceUnavailable, middleware.DownloadPacingRejectedUnsupportedRequest, ""},
		{"excluded", "/other", "application/grpc", http.StatusOK, middleware.DownloadPacingBypassedScope, "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			before := budget.Snapshot().AvailableBytes
			req, err := http.NewRequest(http.MethodGet, "https://"+connection.LocalAddr().String()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.ProtoMajor != 3 || response.StatusCode != tc.status || string(body) != tc.body {
				t.Fatalf("response: %s %d %q, error %v", response.Proto, response.StatusCode, body, readErr)
			}
			select {
			case got := <-selected:
				if got != tc.selection {
					t.Fatalf("selection = %v, want %v", got, tc.selection)
				}
			case <-time.After(time.Second):
				t.Fatal("selection was not reported")
			}
			expected := before
			if tc.selection == middleware.DownloadPacingSelected {
				expected -= int64(len(body))
			}
			allowance := int64(time.Since(start)/time.Second) + 1
			if got := budget.Snapshot(); got.Outstanding != 0 || got.AvailableBytes < expected || got.AvailableBytes > expected+allowance {
				t.Fatalf("budget %+v, expected %d plus at most %d refill bytes", got, expected, allowance)
			}
		})
	}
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
