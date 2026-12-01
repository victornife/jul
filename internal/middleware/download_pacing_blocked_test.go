// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"jul/internal/downloadbudget"
)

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
