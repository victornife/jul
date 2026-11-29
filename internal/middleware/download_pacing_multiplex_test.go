// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"bytes"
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

type pacingHTTP2ConnKey struct{}

func testDownloadPacingActiveBurstReduction(t *testing.T, protocol int, start func(*testing.T, http.Handler) (*http.Client, string)) {
	t.Helper()
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	minimum := downloadbudget.MaxChunk
	opts := DownloadPacingOptions{WaitTimeout: time.Second, WriteTimeout: time.Second, OnSelection: ignorePacingSelection}
	if protocol == 3 {
		minimum = pacingHTTP3BufferSize
		opts.HTTP3Eligible = func(*http.Request) bool { return true }
		opts.HTTP3Contract = &DownloadPacingHTTP3Contract{ConfiguredBurst: downloadbudget.MaxChunk}
	}
	pacing, err := DownloadPacing(budget, opts)
	if err != nil {
		t.Fatal(err)
	}
	started, resume, finished := make(chan error, 1), make(chan struct{}, 1), make(chan struct{})
	defer close(resume)
	body := bytes.Repeat([]byte("x"), int(minimum))
	handler := pacing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("start")); err != nil {
			started <- err
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			started <- err
			return
		}
		started <- nil
		select {
		case <-resume:
			_, _ = w.Write(body)
		case <-r.Context().Done():
		}
	}))
	client, url := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		handler.ServeHTTP(w, r)
	}))
	type result struct {
		status, protocol int
		body             []byte
		err              error
	}
	results := make(chan result, 1)
	go func() {
		response, err := client.Get(url)
		if err != nil {
			results <- result{err: err}
			return
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		results <- result{response.StatusCode, response.ProtoMajor, data, err}
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("response did not start")
	}
	reduced := downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: minimum - 1}
	if err := budget.Reconfigure(reduced); !errors.Is(err, downloadbudget.ErrInvalid) {
		t.Fatalf("reduction with active response: %v", err)
	}
	resume <- struct{}{}
	select {
	case got := <-results:
		want := append([]byte("start"), body...)
		if got.err != nil || got.status != http.StatusOK || got.protocol != protocol || !bytes.Equal(got.body, want) {
			t.Fatalf("response: status %d, protocol %d, body %d bytes, error %v", got.status, got.protocol, len(got.body), got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("response did not complete")
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not finish")
	}
	if err := budget.Reconfigure(reduced); err != nil {
		t.Fatalf("reduction after response: %v", err)
	}
}

func TestDownloadPacingHTTP2ActiveBurstReduction(t *testing.T) {
	testDownloadPacingActiveBurstReduction(t, 2, func(t *testing.T, h http.Handler) (*http.Client, string) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(NewRecorder(w).Writer(), r)
		}))
		server.EnableHTTP2 = true
		server.StartTLS()
		t.Cleanup(server.Close)
		client := server.Client()
		client.Timeout = 3 * time.Second
		return client, server.URL
	})
}

func TestDownloadPacingHTTP2WaitDoesNotBlockSibling(t *testing.T) {
	testDownloadPacingHTTP2WaitDoesNotBlockSibling(t, false)
}

func TestDownloadPacingHTTP2OpenBodyWaitDoesNotBlockSibling(t *testing.T) {
	testDownloadPacingHTTP2WaitDoesNotBlockSibling(t, true)
}

func TestDownloadPacingHTTP2ResponseBeforeRequestBody(t *testing.T) {
	start := time.Now()
	budget := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer budget.Close()
	results := make(chan error, 1)
	handler := pacingHandler(t, budget, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, "start:"); err != nil {
			results <- err
			return
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			results <- err
			return
		}
		data, err := io.ReadAll(r.Body)
		if err == nil {
			_, err = w.Write(data)
		}
		results <- err
	}))
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	request, err := http.NewRequest(http.MethodPost, server.URL, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.ContentLength = 5
	client := server.Client()
	client.Timeout = 3 * time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	sent := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, "hello")
		closeErr := writer.Close()
		sent <- errors.Join(err, closeErr)
	}()
	body, readErr := io.ReadAll(response.Body)
	if readErr != nil || response.ProtoMajor != 2 || string(body) != "start:hello" {
		t.Fatalf("response %s %q, error %v", response.Proto, body, readErr)
	}
	for _, result := range []<-chan error{sent, results} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("request or response did not complete")
		}
	}
	snapshot := budget.Snapshot()
	expected := downloadbudget.MaxChunk - int64(len(body))
	allowance := int64(time.Since(start)/time.Second) + 1
	if snapshot.Outstanding != 0 || snapshot.AvailableBytes < expected || snapshot.AvailableBytes > expected+allowance {
		t.Fatalf("response accounting: %+v, expected %d plus at most %d refill bytes", snapshot, expected, allowance)
	}
}

func testDownloadPacingHTTP2WaitDoesNotBlockSibling(t *testing.T, openBody bool) {
	t.Helper()
	budget := pacingBudget(t, downloadbudget.MaxChunk, 1)
	held, err := budget.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Settle(0)
	type observation struct {
		conn net.Conn
		err  error
	}
	largeStarted := make(chan net.Conn, 1)
	largeResult := make(chan observation, 1)
	sibling := make(chan net.Conn, 1)
	paced := pacingHandler(t, budget, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn := r.Context().Value(pacingHTTP2ConnKey{}).(net.Conn)
		if r.Method == http.MethodHead {
			sibling <- conn
			w.WriteHeader(http.StatusNoContent)
			return
		}
		largeStarted <- conn
		_, err := w.Write([]byte("x"))
		largeResult <- observation{conn, err}
	}))
	server := httptest.NewUnstartedServer(paced)
	server.EnableHTTP2 = true
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, pacingHTTP2ConnKey{}, conn)
	}
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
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
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	var conn net.Conn
	select {
	case conn = <-largeStarted:
	case <-time.After(time.Second):
		t.Fatal("download handler did not start")
	}
	deadline := time.After(time.Second)
	for budget.Snapshot().Waiters != 1 {
		select {
		case <-deadline:
			t.Fatal("download did not wait for a grant")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	response, err := client.Head(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.ProtoMajor != 2 || response.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("sibling did not complete on the same HTTP/2 connection: %s %d", response.Proto, response.StatusCode)
	}
	cancel()
	select {
	case result := <-largeResult:
		if result.conn != conn || !errors.Is(result.err, context.Canceled) {
			t.Fatalf("cancelled download = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled download remained blocked")
	}
	<-clientDone
	response, err = client.Head(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.ProtoMajor != 2 || response.StatusCode != http.StatusNoContent || <-sibling != conn {
		t.Fatalf("connection did not survive cancellation: %s %d", response.Proto, response.StatusCode)
	}
	if snapshot := budget.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 1 {
		t.Fatalf("waiting download leaked budget state: %+v", snapshot)
	}
}
