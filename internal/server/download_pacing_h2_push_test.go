// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"jul/internal/downloadbudget"
)

func TestDownloadPacingHTTP2HandlerReturnDoesNotDrainUnpacedBody(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	const size = 1024
	payload := bytes.Repeat([]byte("x"), size)
	written := make(chan error, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, lease, err := manager.Select()
		if err != nil {
			written <- err
			return
		}
		defer lease.Done()
		n, err := w.Write(payload)
		if err == nil && n != len(payload) {
			err = io.ErrShortWrite
		}
		written <- err
	}))
	enableH2C(server.Config)
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	framer := http2.NewFramer(conn, conn)
	if err := framer.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: 0}); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	encoder := hpack.NewEncoder(&encoded)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "http"},
		{Name: ":authority", Value: "localhost"}, {Name: ":path", Value: "/"},
	} {
		if err := encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}
	if err := framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, EndStream: true, EndHeaders: true, BlockFragment: encoded.Bytes(),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not buffer the response")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guard, err := manager.PrepareEnable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 1}); err != nil {
		t.Fatal(err)
	}
	guard.Release()
	token := [8]byte{1, 2, 3}
	if err := framer.WritePing(false, token); err != nil {
		t.Fatal(err)
	}
	pingAcked := false
	for !pingAcked {
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		switch f := frame.(type) {
		case *http2.DataFrame:
			t.Fatalf("body sent without stream flow credit: %d bytes", len(f.Data()))
		case *http2.PingFrame:
			if f.IsAck() && f.Data == token {
				pingAcked = true
			}
		}
	}
	if err := framer.WriteWindowUpdate(1, size); err != nil {
		t.Fatal(err)
	}
	var body []byte
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if f, ok := frame.(*http2.DataFrame); ok && f.StreamID == 1 {
			body = append(body, f.Data()...)
			if f.StreamEnded() {
				break
			}
		}
	}
	if !bytes.Equal(body, payload) {
		t.Fatalf("body after enable: got %d bytes, want %d", len(body), len(payload))
	}
}

func TestDownloadPacingHTTP2PushExceedsClientStreamLimit(t *testing.T) {
	const pushes = 4
	release := make(chan struct{})
	written := make(chan error, pushes)
	pushResult := make(chan error, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/push" {
			n, err := w.Write(bytes.Repeat([]byte("x"), 1024))
			if err == nil && n != 1024 {
				err = io.ErrShortWrite
			}
			written <- err
			<-release
			return
		}
		pusher, ok := w.(http.Pusher)
		if !ok {
			pushResult <- fmt.Errorf("HTTP/2 writer lacks push")
			return
		}
		for range pushes {
			if err := pusher.Push("/push", nil); err != nil {
				pushResult <- err
				return
			}
		}

		pushResult <- nil
		<-release
	}))
	server.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: 1}
	enableH2C(server.Config)
	server.Start()
	defer server.Close()
	defer close(release)
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	framer := http2.NewFramer(conn, conn)
	if err := framer.WriteSettings(
		http2.Setting{ID: http2.SettingEnablePush, Val: 1},
		http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: pushes},
	); err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	encoder := hpack.NewEncoder(&encoded)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "http"},
		{Name: ":authority", Value: "localhost"}, {Name: ":path", Value: "/"},
	} {
		if err := encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}
	if err := framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, EndStream: true, EndHeaders: true, BlockFragment: encoded.Bytes(),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-pushResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("push calls did not finish")
	}
	for range pushes {
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pushed handlers did not write concurrently")
		}
	}
}

func TestDownloadPacingHTTP2ResetHandlerStillCountsAgainstLimit(t *testing.T) {
	firstWritten := make(chan error, 1)
	secondStarted := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			_, err := w.Write(bytes.Repeat([]byte("x"), 1024))
			firstWritten <- err
			<-release
			return
		}
		close(secondStarted)
	}))
	server.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: 1}
	enableH2C(server.Config)
	server.Start()
	defer server.Close()
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	framer := http2.NewFramer(conn, conn)
	if err := framer.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	request := func(id uint32, path string) {
		t.Helper()
		var encoded bytes.Buffer
		encoder := hpack.NewEncoder(&encoded)
		for _, field := range []hpack.HeaderField{
			{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "http"},
			{Name: ":authority", Value: "localhost"}, {Name: ":path", Value: path},
		} {
			if err := encoder.WriteField(field); err != nil {
				t.Fatal(err)
			}
		}
		if err := framer.WriteHeaders(http2.HeadersFrameParam{
			StreamID: id, EndStream: true, EndHeaders: true, BlockFragment: encoded.Bytes(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	request(1, "/first")
	select {
	case err := <-firstWritten:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first handler did not write")
	}
	if err := framer.WriteRSTStream(1, http2.ErrCodeCancel); err != nil {
		t.Fatal(err)
	}
	request(3, "/second")
	token := [8]byte{1, 2, 3}
	if err := framer.WritePing(false, token); err != nil {
		t.Fatal(err)
	}
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if ping, ok := frame.(*http2.PingFrame); ok && ping.IsAck() && ping.Data == token {
			break
		}
	}
	select {
	case <-secondStarted:
		t.Fatal("replacement handler started before the reset handler finished")
	default:
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-secondStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("replacement handler did not start after the first handler finished")
	}
}
