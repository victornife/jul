// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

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
