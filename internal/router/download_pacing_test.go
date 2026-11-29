// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/respwriter"
)

func TestDownloadPacingSendTimeoutAcrossProtocols(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "h1", true: "h2"}[h2], func(t *testing.T) {
			burst := int64(1)
			if h2 {
				burst = downloadbudget.MaxChunk
			}
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			held, err := budget.Acquire(context.Background(), 1)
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
			router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
				return handler, nil
			}}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
				WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
				OnSelection: func(middleware.DownloadPacingSelection) {},
			})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(pacing(router.For("test")))
			server.EnableHTTP2 = h2
			server.Config.ConnContext = respwriter.SendTimeoutContext
			server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
			server.StartTLS()
			defer server.Close()
			client := server.Client()
			client.Timeout = 2 * time.Second
			done := make(chan struct{})
			go func() {
				defer close(done)
				resp, err := client.Get(server.URL)
				if err == nil {
					_ = resp.Body.Close()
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
		})
	}
}

func TestDownloadPacingKeepsHTTP1ProgressingSendTimeout(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: 32768}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	results := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := io.WriteString(w, strings.Repeat("x", 32768))
		results <- err
	})
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "pipe", SendTimeout: config.Duration(100 * time.Millisecond),
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
	}}}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return handler, nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WriteTimeout: 2 * time.Second, WaitTimeout: 2 * time.Second, PreserveServerDeadline: true,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	serverConn, client := net.Pipe()
	listener := &timeoutPipeListener{
		connection: respwriter.WithSendTimeoutConnection(serverConn),
		closed:     make(chan struct{}),
	}
	server := &http.Server{Handler: pacing(router.For("pipe")), ConnContext: respwriter.SendTimeoutContext}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = server.Serve(listener) }()
	defer func() { _ = client.Close(); _ = server.Close(); <-serveDone }()
	go func() {
		_, _ = io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
	}()
	stopReading := make(chan struct{})
	defer close(stopReading)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		buf := make([]byte, 1024)
		for {
			select {
			case <-stopReading:
				return
			case <-ticker.C:
			}
			if _, err := client.Read(buf); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	select {
	case err := <-results:
		if err != nil || time.Since(start) <= 100*time.Millisecond {
			t.Fatalf("progressing write failed or was too short: error %v, duration %v", err, time.Since(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("progressing write did not finish")
	}
}

func TestDownloadPacingHTTP1ProgressingGrantWaits(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 20, Burst: 1}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	results := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte("abcdefg"))
		results <- err
	})
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "test", SendTimeout: config.Duration(200 * time.Millisecond),
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
	}}}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return handler, nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(pacing(router.For("test")))
	server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
	server.Config.ConnContext = respwriter.SendTimeoutContext
	server.Start()
	defer server.Close()
	start := time.Now()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err := <-results; err != nil || readErr != nil || string(body) != "abcdefg" {
		t.Fatalf("progressing paced response = %q, write %v, read %v", body, err, readErr)
	}
	if time.Since(start) <= 200*time.Millisecond {
		t.Fatalf("probe did not exercise successive waits: %v", time.Since(start))
	}
}
