// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"

	"jul/internal/downloadbudget"
)

type pacingGatePacketConn struct {
	net.PacketConn
	enabled atomic.Bool
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func TestDownloadPacingHTTP3TransportCapacitySurvivesResponseCompletion(t *testing.T) {
	tracker, err := downloadbudget.NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	created := make(chan *downloadbudget.TrackedTransport, 16)
	closed := make(chan *downloadbudget.TrackedTransport, 16)
	var overflow atomic.Bool
	server := &http3.Server{
		TLSConfig: certs.TLS,
		ConnContext: func(ctx context.Context, conn *quic.Conn) context.Context {
			transport := pacingTestTransport(tracker)
			select {
			case created <- transport:
			default:
				overflow.Store(true)
			}
			context.AfterFunc(conn.Context(), func() {
				transport.Close()
				select {
				case closed <- transport:
				default:
					overflow.Store(true)
				}
			})
			return context.WithValue(ctx, pacingTransportKey{}, transport)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/tracked" {
				transport := r.Context().Value(pacingTransportKey{}).(*downloadbudget.TrackedTransport)
				if err := transport.Track(); err != nil {
					if !errors.Is(err, downloadbudget.ErrTransportCapacity) {
						t.Errorf("track connection: %v", err)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
			_, _ = w.Write([]byte("ok"))
		}),
	}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(packet) }()
	defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
	tlsConfig := certs.Client().Transport.(*http.Transport).TLSClientConfig
	first := &http3.Transport{TLSClientConfig: tlsConfig.Clone()}
	second := &http3.Transport{TLSClientConfig: tlsConfig.Clone()}
	defer first.Close()
	defer second.Close()
	request := func(transport *http3.Transport, path string, status int) {
		t.Helper()
		response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String() + path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if err != nil || response.ProtoMajor != 3 || response.StatusCode != status {
			t.Fatalf("%s: protocol %s, status %d, body error %v", path, response.Proto, response.StatusCode, err)
		}
	}
	request(first, "/tracked", http.StatusOK)
	firstHandle := <-created
	request(second, "/tracked", http.StatusServiceUnavailable)
	<-created
	request(second, "/free", http.StatusOK)
	request(first, "/tracked", http.StatusOK)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case handle := <-closed:
		if handle != firstHandle {
			t.Fatal("wrong connection closed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first HTTP/3 connection did not close")
	}
	request(second, "/tracked", http.StatusOK)
	if overflow.Load() {
		t.Fatal("too many HTTP/3 connection events")
	}
}

func TestDownloadPacingHTTP3ParentCancellationIsNotATransportFence(t *testing.T) {
	tracker, err := downloadbudget.NewTransportTracker(1)
	if err != nil {
		t.Fatal(err)
	}
	defer tracker.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	parent, cancel := context.WithCancel(context.Background())
	quicTransport := &quic.Transport{
		Conn: gate,
		ConnContext: func(context.Context, *quic.ClientInfo) (context.Context, error) {
			return parent, nil
		},
	}
	listener, err := quicTransport.ListenEarly(http3.ConfigureTLSConfig(certs.TLS), &quic.Config{})
	if err != nil {
		cancel()
		_ = quicTransport.Close()
		_ = packet.Close()
		t.Fatal(err)
	}
	tracked := make(chan error, 1)
	written := make(chan error, 1)
	retired := make(chan struct{})
	var retireOnce sync.Once
	server := &http3.Server{
		ConnContext: func(ctx context.Context, conn *quic.Conn) context.Context {
			handle := pacingTestTransport(tracker)
			// This deliberately unsafe callback demonstrates why parent
			// cancellation must not be used as a transport teardown fence.
			context.AfterFunc(conn.Context(), func() {
				handle.Close()
				retireOnce.Do(func() { close(retired) })
			})
			return context.WithValue(ctx, pacingTransportKey{}, handle)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handle := r.Context().Value(pacingTransportKey{}).(*downloadbudget.TrackedTransport)
			tracked <- handle.Track()
			gate.enabled.Store(true)
			_, err := w.Write([]byte("buffered response"))
			written <- err
		}),
	}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.ServeListener(listener) }()
	clientTransport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer func() {
		close(gate.release)
		cancel()
		_ = clientTransport.Close()
		_ = server.Close()
		_ = quicTransport.Close()
		_ = packet.Close()
		<-serverDone
	}()
	result := make(chan error, 1)
	go func() {
		response, err := (&http.Client{Transport: clientTransport, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String())
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	select {
	case err := <-tracked:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-result:
		t.Fatalf("request failed before tracking: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach handler")
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("write response: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("response was not accepted")
	}
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	cancel()
	select {
	case <-retired:
	case <-time.After(5 * time.Second):
		t.Fatal("connection context was not cancelled")
	}
	other := pacingTestTransport(tracker)
	defer other.Close()
	if err := other.Track(); err != nil {
		t.Fatalf("context callback did not release the claim: %v", err)
	}
	select {
	case <-gate.release:
		t.Fatal("packet write was unexpectedly released")
	default:
	}
}

// This experimental fence holds an unpaced lease for the whole connection,
// including idle time. It does not bound GSO or kernel buffering.
func TestDownloadPacingHTTP3ServeQUICConnFenceWithDefaultParent(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	listener, err := quic.ListenEarly(gate, http3.ConfigureTLSConfig(certs.TLS), &quic.Config{})
	if err != nil {
		_ = packet.Close()
		t.Fatal(err)
	}
	written := make(chan error, 1)
	server := &http3.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/idle" {
			_, _ = w.Write([]byte("ok"))
			return
		}
		gate.enabled.Store(true)
		_, err := w.Write([]byte("buffered response"))
		written <- err
	})}
	served := make(chan error, 1)
	go func() {
		conn, err := listener.Accept(context.Background())
		if err != nil {
			served <- err
			return
		}
		_, lease, err := manager.Select()
		if err != nil {
			served <- err
			return
		}
		defer lease.Done()
		served <- server.ServeQUICConn(conn)
	}()
	client := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	var release sync.Once
	defer func() {
		release.Do(func() { close(gate.release) })
		_ = client.Close()
		_ = listener.Close()
		_ = server.Close()
		_ = packet.Close()
	}()
	idleResp, err := (&http.Client{Transport: client, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String() + "/idle")
	if err != nil {
		t.Fatal(err)
	}
	idleBody, err := io.ReadAll(idleResp.Body)
	_ = idleResp.Body.Close()
	if err != nil || idleResp.ProtoMajor != 3 || idleResp.StatusCode != http.StatusOK || string(idleBody) != "ok" {
		t.Fatalf("idle response: protocol %s, status %d, body %q, error %v",
			idleResp.Proto, idleResp.StatusCode, idleBody, err)
	}
	idleCtx, idleCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer idleCancel()
	if guard, err := manager.PrepareEnable(idleCtx); !errors.Is(err, context.DeadlineExceeded) {
		if guard != nil {
			guard.Release()
		}
		t.Fatalf("enable with an idle connection: %v", err)
	}
	requestDone := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Transport: client, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String())
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		requestDone <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-requestDone:
		t.Fatalf("request ended before the handler wrote: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not write")
	}
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	clientClosed := make(chan error, 1)
	go func() { clientClosed <- client.Close() }()
	select {
	case err := <-clientClosed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not close")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if guard, err := manager.PrepareEnable(ctx); !errors.Is(err, context.DeadlineExceeded) {
		if guard != nil {
			guard.Release()
		}
		t.Fatalf("enable while packet write is blocked: %v", err)
	}
	select {
	case err := <-served:
		t.Fatalf("ServeQUICConn returned while packet write was blocked: %v", err)
	default:
	}
	release.Do(func() { close(gate.release) })
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeQUICConn did not finish after packet release")
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	guard, err := manager.PrepareEnable(ctx2)
	if err != nil {
		t.Fatalf("enable after connection completion: %v", err)
	}
	if err := guard.Activate(downloadbudget.Policy{Rate: 1, Burst: 1}); err != nil {
		guard.Release()
		t.Fatal(err)
	}
	guard.Release()
}

func TestDownloadPacingHTTP3LimitedRawStreamRequiresTakeover(t *testing.T) {
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const payload = "limited response"
	result := make(chan error, 1)
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream := w.(http3.HTTPStreamer).HTTPStream()
		if _, err := w.Write([]byte("forbidden")); !errors.Is(err, http.ErrHijacked) {
			result <- fmt.Errorf("response writer after takeover: %v", err)
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			result <- err
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		frame := quicvarint.Append(nil, 0)
		frame = quicvarint.Append(frame, uint64(len(payload)))
		frame = append(frame, payload...)
		var remaining atomic.Int64
		remaining.Store(int64(len(frame) - 1))
		n, err := stream.QUICStream().WriteWithLimit(frame, func(maxBytes int) int {
			allowed := min(int64(maxBytes), remaining.Load())
			remaining.Add(-allowed)
			return int(allowed)
		})
		if !errors.Is(err, quic.ErrWriteLimitReached) || n != len(frame)-1 {
			result <- fmt.Errorf("limited write = %d, %v; want %d, %v", n, err, len(frame)-1, quic.ErrWriteLimitReached)
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		n2, err := stream.QUICStream().WriteWithLimit(frame[n:], func(maxBytes int) int { return maxBytes })
		if err != nil || n2 != 1 {
			result <- fmt.Errorf("remaining write = %d, %v", n2, err)
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		result <- stream.Close()
	})}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(packet) }()
	defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if readErr != nil || response.ProtoMajor != 3 || response.StatusCode != http.StatusOK || string(body) != payload {
		t.Fatalf("protocol %s, status %d, body %q, read error %v", response.Proto, response.StatusCode, body, readErr)
	}
}

func TestDownloadPacingHTTP3PacketizationLimitCanPrecedePacketWrite(t *testing.T) {
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	proceed := make(chan struct{})
	written := make(chan error, 1)
	const payload = "limited response"
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		stream := w.(http3.HTTPStreamer).HTTPStream()
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			written <- err
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		<-proceed
		frame := quicvarint.Append(nil, 0)
		frame = quicvarint.Append(frame, uint64(len(payload)))
		frame = append(frame, payload...)
		var charged atomic.Int64
		n, err := stream.QUICStream().WriteWithLimit(frame, func(maxBytes int) int {
			charged.Add(int64(maxBytes))
			return maxBytes
		})
		if err != nil || n != len(frame) || charged.Load() != int64(len(frame)) {
			written <- fmt.Errorf("write = %d, charged = %d, error = %v", n, charged.Load(), err)
			stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			return
		}
		written <- stream.Close()
	})}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(gate) }()
	defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	var release, start sync.Once
	defer release.Do(func() { close(gate.release) })
	defer start.Do(func() { close(proceed) })
	headers := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String())
		if err == nil {
			close(headers)
			var body []byte
			body, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && (response.ProtoMajor != 3 || string(body) != payload) {
				err = fmt.Errorf("protocol %s, body %q", response.Proto, body)
			}
		}
		result <- err
	}()
	select {
	case <-headers:
	case err := <-result:
		t.Fatalf("headers failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("headers did not reach client")
	}
	gate.enabled.Store(true)
	start.Do(func() { close(proceed) })
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("packetization-limited write did not return before packet write")
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked packet write was released: %v", err)
	default:
	}
	release.Do(func() { close(gate.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after packet write was released")
	}
}

func (c *pacingGatePacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if c.enabled.Load() {
		c.once.Do(func() { close(c.started) })
		<-c.release
	}
	return c.PacketConn.WriteTo(p, addr)
}

func TestDownloadPacingHTTP3ContextCanEndBeforePacketWrite(t *testing.T) {
	testDownloadPacingHTTP3ContextCanEndBeforePacketWrite(t, false)
}

func TestDownloadPacingHTTP3ExplicitFlushCanPrecedePacketWrite(t *testing.T) {
	testDownloadPacingHTTP3ContextCanEndBeforePacketWrite(t, true)
}

func testDownloadPacingHTTP3ContextCanEndBeforePacketWrite(t *testing.T, explicitFlush bool) {
	t.Helper()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	requestContext := make(chan context.Context, 1)
	returned := make(chan struct{})
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		requestContext <- r.Context()
		gate.enabled.Store(true)
		_, _ = w.Write([]byte("buffered"))
		if explicitFlush {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("explicit flush: %v", err)
			}
		}
	})}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(gate) }()
	defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	var release sync.Once
	defer release.Do(func() { close(gate.release) })
	result := make(chan error, 1)
	go func() {
		response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get("https://" + packet.LocalAddr().String())
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		result <- err
	}()
	var ctx context.Context
	select {
	case ctx = <-requestContext:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach handler")
	}
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return")
	}
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not start")
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("request context did not end while packet write was blocked")
	}
	select {
	case err := <-result:
		t.Fatalf("client completed before blocked packet write was released: %v", err)
	default:
	}
	release.Do(func() { close(gate.release) })
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not complete after packet write was released")
	}
}

func TestDownloadPacingHTTP3HandlerReturnCanPrecedeServerFinalization(t *testing.T) {
	for _, streamFence := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream-fence-%t", streamFence), func(t *testing.T) {
			testDownloadPacingHTTP3ServerFinalization(t, streamFence)
		})
	}
}

func testDownloadPacingHTTP3ServerFinalization(t *testing.T, streamFence bool) {
	t.Helper()
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := quic.ListenEarly(packet, http3.ConfigureTLSConfig(certs.TLS), &quic.Config{})
	if err != nil {
		_ = packet.Close()
		t.Fatal(err)
	}
	smallReturned := make(chan error, 1)
	server := &http3.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !streamFence {
			_, lease, err := manager.Select()
			if err != nil {
				smallReturned <- err
				return
			}
			defer lease.Done()
		}
		_, err := w.Write(bytes.Repeat([]byte("y"), 4095))
		smallReturned <- err
	})}
	handled := make(chan struct{})
	serverErrors := make(chan error, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := listener.Accept(context.Background())
		if err != nil {
			serverErrors <- err
			return
		}
		defer conn.CloseWithError(0, "")
		raw, err := server.NewRawServerConn(conn)
		if err != nil {
			serverErrors <- err
			return
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				str, err := conn.AcceptUniStream(context.Background())
				if err != nil {
					return
				}
				go raw.HandleUnidirectionalStream(str)
			}
		}()
		str, err := conn.AcceptStream(context.Background())
		if err != nil {
			serverErrors <- err
		} else {
			err = func() error {
				if streamFence {
					_, lease, err := manager.Select()
					if err != nil {
						return err
					}
					defer lease.Done()
				}
				raw.HandleRequestStream(str)
				return nil
			}()
			if err != nil {
				serverErrors <- err
			} else {
				close(handled)
			}
		}
		wg.Wait()
	}()
	// A small receive window keeps Finish blocked until the client reads.
	transport := &http3.Transport{
		TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		QUICConfig:      &quic.Config{InitialStreamReceiveWindow: 512, MaxStreamReceiveWindow: 512},
	}
	defer func() {
		_ = transport.Close()
		_ = listener.Close()
		<-serverDone
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String() + "/small")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	select {
	case err := <-smallReturned:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("small handler did not return")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type enableResult struct {
		guard *downloadbudget.EnableGuard
		err   error
	}
	prepared := make(chan enableResult, 1)
	go func() {
		guard, err := manager.PrepareEnable(ctx)
		prepared <- enableResult{guard, err}
	}()
	deadline := time.After(5 * time.Second)
	for {
		_, lease, err := manager.Select()
		if errors.Is(err, downloadbudget.ErrTransition) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		lease.Done()
		select {
		case <-deadline:
			t.Fatal("enable did not fence new selections")
		case <-time.After(time.Millisecond):
		}
	}
	var result enableResult
	if !streamFence {
		select {
		case result = <-prepared:
			if result.err != nil {
				t.Fatal(result.err)
			}
			defer result.guard.Release()
		case <-time.After(5 * time.Second):
			t.Fatal("handler-scoped lease did not drain")
		}
	}
	select {
	case <-handled:
		t.Fatal("stream finalized before the slow client read its body")
	case result = <-prepared:
		if result.guard != nil {
			result.guard.Release()
		}
		t.Fatalf("stream-scoped fence completed before finalization: %v", result.err)
	case <-time.After(100 * time.Millisecond):
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || !bytes.Equal(body, bytes.Repeat([]byte("y"), 4095)) {
		t.Fatalf("small response body: length %d, error %v", len(body), err)
	}
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("server finalization did not finish after client read")
	}
	if streamFence {
		select {
		case result = <-prepared:
			if result.err != nil {
				t.Fatal(result.err)
			}
			result.guard.Release()
		case <-time.After(5 * time.Second):
			t.Fatal("stream-scoped fence did not drain after finalization")
		}
	}
}

func TestDownloadPacingHTTP3StreamFinalizationDoesNotFencePacketEmission(t *testing.T) {
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	listener, err := quic.ListenEarly(gate, http3.ConfigureTLSConfig(certs.TLS), &quic.Config{})
	if err != nil {
		_ = packet.Close()
		t.Fatal(err)
	}
	proceed := make(chan struct{})
	var proceedOnce, releaseOnce sync.Once
	payload := bytes.Repeat([]byte("x"), 1024)
	handlerResult := make(chan error, 1)
	server := &http3.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		n, err := w.Write(payload)
		if err == nil && n != len(payload) {
			err = io.ErrShortWrite
		}
		handlerResult <- err
	})}
	finalized := make(chan struct{})
	serverErrors := make(chan error, 1)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := listener.Accept(context.Background())
		if err != nil {
			serverErrors <- err
			return
		}
		defer conn.CloseWithError(0, "")
		raw, err := server.NewRawServerConn(conn)
		if err != nil {
			serverErrors <- err
			return
		}
		uniDone := make(chan struct{})
		go func() {
			defer close(uniDone)
			var handlers sync.WaitGroup
			defer handlers.Wait()
			for {
				str, err := conn.AcceptUniStream(context.Background())
				if err != nil {
					return
				}
				handlers.Add(1)
				go func() {
					defer handlers.Done()
					raw.HandleUnidirectionalStream(str)
				}()
			}
		}()
		str, err := conn.AcceptStream(context.Background())
		if err != nil {
			serverErrors <- err
		} else {
			_, lease, selectErr := manager.Select()
			if selectErr != nil {
				serverErrors <- selectErr
			} else {
				raw.HandleRequestStream(str)
				lease.Done()
				close(finalized)
			}
		}
		<-conn.Context().Done()
		<-uniDone
	}()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer func() {
		proceedOnce.Do(func() { close(proceed) })
		releaseOnce.Do(func() { close(gate.release) })
		_ = transport.Close()
		_ = listener.Close()
		<-serverDone
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	response, err := client.Get("https://" + packet.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.ProtoMajor != 3 {
		t.Fatalf("unexpected protocol: %s", response.Proto)
	}
	bodyResult := make(chan error, 1)
	go func() {
		body, err := io.ReadAll(response.Body)
		if err == nil && !bytes.Equal(body, payload) {
			err = fmt.Errorf("body length = %d", len(body))
		}
		bodyResult <- err
	}()

	gate.enabled.Store(true)
	proceedOnce.Do(func() { close(proceed) })
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	select {
	case err := <-handlerResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish its write")
	}
	select {
	case <-finalized:
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("request stream did not finalize")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	guard, err := manager.PrepareEnable(ctx)
	if err != nil {
		t.Fatalf("stream-scoped fence did not drain: %v", err)
	}
	guard.Release()
	select {
	case err := <-bodyResult:
		t.Fatalf("client completed before blocked packet write was released: %v", err)
	default:
	}
	releaseOnce.Do(func() { close(gate.release) })
	select {
	case err := <-bodyResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive the response after packet release")
	}
}

func TestDownloadPacingHTTP3AcceptedBytesCanRemainBuffered(t *testing.T) {
	const requests = 100
	const size = 1024
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: size}, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	proceed := make(chan struct{})
	turn := make(chan struct{}, requests)
	writes := make(chan error, requests)
	payload := bytes.Repeat([]byte("x"), size)
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-proceed
		<-turn
		grant, err := budget.AcquireAtLeast(r.Context(), size, size)
		if err != nil {
			writes <- err
			return
		}
		n, writeErr := w.Write(payload)
		settleErr := grant.Settle(int64(n))
		if writeErr != nil || settleErr != nil || n != size {
			writes <- fmt.Errorf("write %d: %v; settle: %v", n, writeErr, settleErr)
			return
		}
		writes <- nil
	})}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(gate) }()
	defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer transport.Close()
	var release, start sync.Once
	defer release.Do(func() { close(gate.release) })
	defer start.Do(func() { close(proceed) })
	defer close(turn)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	headers := make(chan struct{}, requests)
	results := make(chan error, requests)
	for range requests {
		go func() {
			response, err := client.Get("https://" + packet.LocalAddr().String())
			if err != nil {
				results <- err
				return
			}
			if response.ProtoMajor != 3 {
				_ = response.Body.Close()
				results <- fmt.Errorf("protocol = %s", response.Proto)
				return
			}
			headers <- struct{}{}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err == nil && !bytes.Equal(body, payload) {
				err = fmt.Errorf("body length = %d", len(body))
			}
			results <- err
		}()
	}
	for range requests {
		select {
		case <-headers:
		case err := <-results:
			t.Fatalf("request failed before headers: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("response headers did not reach client")
		}
	}
	gate.enabled.Store(true)
	start.Do(func() { close(proceed) })
	for range requests {
		time.Sleep(time.Millisecond)
		turn <- struct{}{}
		select {
		case err := <-writes:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("handler writes did not complete")
		}
	}
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.ReservedBytes != 0 {
		t.Fatalf("settled budget retains grants: %+v", snapshot)
	}
	select {
	case err := <-results:
		t.Fatalf("client completed before blocked packet write was released: %v", err)
	default:
	}
	release.Do(func() { close(gate.release) })
	for range requests {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("client did not complete")
		}
	}
}

func TestDownloadPacingHTTP3ResponseWriterCanQueueAheadOfPacketEmission(t *testing.T) {
	const size = 8 << 20
	const chunk = 1024
	payload := bytes.Repeat([]byte("x"), size)
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := &pacingGatePacketConn{PacketConn: packet, started: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	start := make(chan struct{})
	var startOnce sync.Once
	handlerDone := make(chan int, 1)
	var accepted atomic.Int64
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-start
		total := 0
		for total < len(payload) {
			end := min(total+chunk, len(payload))
			n, err := w.Write(payload[total:end])
			total += n
			accepted.Add(int64(n))
			if err != nil {
				break
			}
		}
		handlerDone <- total
	})}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(gate) }()
	transport := &http3.Transport{
		TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		QUICConfig: &quic.Config{
			InitialStreamReceiveWindow:     size,
			MaxStreamReceiveWindow:         size,
			InitialConnectionReceiveWindow: size,
			MaxConnectionReceiveWindow:     size,
		},
	}
	defer transport.Close()
	defer func() {
		startOnce.Do(func() { close(start) })
		release.Do(func() { close(gate.release) })
		_ = server.Close()
		<-serverDone
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	responseCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		response, err := client.Get("https://" + packet.LocalAddr().String())
		if err != nil {
			errCh <- err
			return
		}
		responseCh <- response
	}()
	var response *http.Response
	select {
	case response = <-responseCh:
	case err := <-errCh:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("response headers did not reach client")
	}
	defer func() {
		release.Do(func() { close(gate.release) })
		_ = response.Body.Close()
	}()
	type bodyResult struct {
		body []byte
		err  error
	}
	bodyDone := make(chan bodyResult, 1)
	go func() {
		body, err := io.ReadAll(response.Body)
		bodyDone <- bodyResult{body: body, err: err}
	}()

	gate.enabled.Store(true)
	startOnce.Do(func() { close(start) })
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("packet write did not block")
	}
	select {
	case written := <-handlerDone:
		t.Fatalf("handler completed %d bytes while packet emission was blocked", written)
	case <-time.After(500 * time.Millisecond):
	}
	t.Logf("HTTP/3 response writer accepted %d of %d body bytes before packet emission", accepted.Load(), size)
	if accepted.Load() == 0 || accepted.Load() >= size {
		t.Fatalf("gated packet writer accepted %d bytes; want bounded partial progress", accepted.Load())
	}
	release.Do(func() { close(gate.release) })
	select {
	case written := <-handlerDone:
		if written != size {
			t.Fatalf("handler wrote %d bytes after packet release, want %d", written, size)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not resume after packet write was released")
	}
	select {
	case result := <-bodyDone:
		if result.err != nil || len(result.body) != size {
			t.Fatalf("body length after packet release = %d, error = %v; want %d", len(result.body), result.err, size)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive the body after packet write was released")
	}
}

func TestDownloadPacingHTTP3RequestContextLifecycle(t *testing.T) {
	for _, cancelEarly := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "cancelled"}[cancelEarly], func(t *testing.T) {
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			returned := make(chan struct{})
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				if cancelEarly {
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
				}

				entered <- r.Context()
				<-release
				_, _ = w.Write([]byte("buffered"))
			})
			certs := httptest.NewTLSServer(http.NotFoundHandler())
			defer certs.Close()
			packet, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := &http3.Server{TLSConfig: certs.TLS, Handler: handler}
			serverDone := make(chan struct{})
			go func() { defer close(serverDone); _ = server.Serve(packet) }()
			defer func() { _ = server.Close(); <-serverDone; _ = packet.Close() }()
			transport := &http3.Transport{
				TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
			}
			defer transport.Close()
			defer releaseOnce.Do(func() { close(release) })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+packet.LocalAddr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			responses := make(chan *http.Response, 1)
			failures := make(chan error, 1)
			go func() {
				response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
				if err != nil {
					failures <- err
					return
				}
				responses <- response
			}()
			var requestCtx context.Context
			select {
			case requestCtx = <-entered:
			case err := <-failures:
				t.Fatal(err)
			case <-time.After(5 * time.Second):
				t.Fatal("request did not reach handler")
			}
			if cancelEarly {
				var response *http.Response
				select {
				case response = <-responses:
				case err := <-failures:
					t.Fatal(err)
				case <-time.After(5 * time.Second):
					t.Fatal("flushed headers did not reach client")
				}
				cancel()
				_ = response.Body.Close()
				select {
				case <-requestCtx.Done():
				case <-time.After(5 * time.Second):
					t.Fatal("request context was not cancelled")
				}
				select {
				case <-returned:
					t.Fatal("handler returned before cancellation")
				default:
				}
			} else {
				select {
				case <-requestCtx.Done():
					t.Fatal("request context cancelled while handler was active")
				default:
				}
			}
			releaseOnce.Do(func() { close(release) })
			if !cancelEarly {
				select {
				case response := <-responses:
					body, err := io.ReadAll(response.Body)
					_ = response.Body.Close()
					if err != nil || string(body) != "buffered" {
						t.Fatalf("body = %q, err = %v", body, err)
					}
				case err := <-failures:
					t.Fatal(err)
				case <-time.After(5 * time.Second):
					t.Fatal("request did not complete")
				}
			}
			select {
			case <-requestCtx.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("request context not cancelled after completion")
			}
		})
	}
}

func TestDownloadPacingHTTP3ResetCanOutliveStreamLimit(t *testing.T) {
	const requests = 3
	manager, err := downloadbudget.NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, requests)
	cancelled := make(chan error, requests)
	returned := make(chan struct{}, requests)
	release := make(chan struct{})
	var releaseOnce sync.Once
	var connections atomic.Int64
	server := &http3.Server{
		TLSConfig:  certs.TLS,
		QUICConfig: &quic.Config{MaxIncomingStreams: 1},
		ConnContext: func(ctx context.Context, _ *quic.Conn) context.Context {
			connections.Add(1)
			return ctx
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, lease, err := manager.Select()
			if err != nil {
				started <- err
				return
			}
			defer func() {
				lease.Done()
				returned <- struct{}{}
			}()
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				started <- err
				return
			}
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			_, err = w.Write(bytes.Repeat([]byte("x"), 1024))
			started <- err
			<-r.Context().Done()
			_, err = w.Write([]byte("x"))
			cancelled <- err
			<-release
		}),
	}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(packet) }()
	transport := &http3.Transport{TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	defer func() {
		releaseOnce.Do(func() { close(release) })
		_ = transport.Close()
		_ = server.Close()
		<-serverDone
		_ = packet.Close()
	}()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	for i := range requests {
		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+packet.LocalAddr().String(), nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		response, err := client.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("request %d: %v", i+1, err)
		}
		if response.ProtoMajor != 3 {
			cancel()
			_ = response.Body.Close()
			t.Fatalf("unexpected protocol: %s", response.Proto)
		}
		select {
		case err := <-started:
			if err != nil {
				cancel()
				_ = response.Body.Close()
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			cancel()
			_ = response.Body.Close()
			t.Fatal("handler did not write")
		}
		cancel()
		_ = response.Body.Close()
		select {
		case err := <-cancelled:
			if err == nil {
				t.Fatal("write succeeded after cancellation")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not observe cancellation")
		}
	}
	if got := connections.Load(); got != 1 {
		t.Fatalf("requests used %d connections, want one", got)
	}
	type result struct {
		guard *downloadbudget.EnableGuard
		err   error
	}
	prepared := make(chan result, 1)
	go func() {
		guard, err := manager.PrepareEnable(context.Background())
		prepared <- result{guard, err}
	}()
	deadline := time.After(5 * time.Second)
	for {
		_, lease, err := manager.Select()
		if errors.Is(err, downloadbudget.ErrTransition) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		lease.Done()
		select {
		case <-deadline:
			t.Fatal("enable did not fence new selections")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case r := <-prepared:
		if r.guard != nil {
			r.guard.Release()
		}
		t.Fatalf("enable completed before canceled handlers returned: %v", r.err)
	default:
	}
	releaseOnce.Do(func() { close(release) })
	for range requests {
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("canceled handler did not return")
		}
	}
	select {
	case r := <-prepared:
		if r.err != nil {
			t.Fatal(r.err)
		}
		r.guard.Release()
	case <-time.After(5 * time.Second):
		t.Fatal("enable did not complete after handlers returned")
	}
}
