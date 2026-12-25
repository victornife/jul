// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

func TestNativeGRPCDispatchResourceFailureAndRetirement(t *testing.T) {
	store := streamevidence.New()
	req := httptest.NewRequest(http.MethodPost, "http://example.test/example/Stream", nil)
	req = req.WithContext(streamevidence.WithSource(req.Context(), streamevidence.Source{Store: store, Activation: 1, Generation: 1}))
	pool := grpcAttributionPool(t, time.Minute)
	exhausted := syscall.EMFILE
	if runtime.GOOS == "windows" {
		exhausted = syscall.Errno(10024) // WSAEMFILE
	}
	tr := &grpcBalancingTransport{pool: pool, base: grpcRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: exhausted}
	})}
	w := httptest.NewRecorder()
	observed, finish := observeNativeGRPC("echo", "pool", "http")(w, req)
	if _, err := tr.RoundTrip(observed); !errors.Is(err, exhausted) {
		t.Fatalf("unexpected dispatch result: %v", err)
	}
	finish(nil)
	rec := awaitNativeGRPCRecord(t, store, w.Header().Get(streamevidence.GRPCReferenceHeader), func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
	if rec.Outcome != "local_dispatch_failure" || rec.Reason != string(upstream.ReasonProxyOverloaded) || !rec.Dispatched {
		t.Fatalf("local fault attributed to backend transport: %+v", rec)
	}
	bounded, err := upstream.NewPool(config.UpstreamConfig{
		Name: "admission", Strategy: "round_robin", Servers: []config.UpstreamServer{{Address: "backend.test:80"}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1},
	}, "http")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bounded.Close)
	adm := bounded.Admission()
	if err := adm.Acquire(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	defer adm.Release()
	handler := newAdmittedHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("retired handler dispatched")
	}), adm, nil)
	handler.observe = observeNativeGRPC("echo", "pool", "http")
	_ = handler.Close()
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	rec = awaitNativeGRPCRecord(t, store, w.Header().Get(streamevidence.GRPCReferenceHeader), func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
	if rec.Outcome != "admission_retired" || rec.Dispatched || rec.Reason != "admission_waiter_retired" {
		t.Fatalf("retired handler mislabeled as admission overload: %+v", rec)
	}
}

func serveNativeH2(t *testing.T, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{Protocols: &protocols, Handler: handler}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close(); _ = ln.Close() })
	return ln.Addr().String()
}

func observeNativeH2(t *testing.T, next http.Handler, store *streamevidence.Store, poolGeneration *atomic.Uint64, activation, generation uint64) string {
	t.Helper()
	return serveNativeH2(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := streamevidence.WithSource(r.Context(), streamevidence.Source{
			Store: store, Activation: activation, Generation: generation, PoolGeneration: poolGeneration,
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	}))
}

func nativeH2Client(t *testing.T) *http.Client {
	t.Helper()
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true)
	tr := &http.Transport{Protocols: &protocols}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 3 * time.Second}
}

func nativeEvidenceProxy(t *testing.T, reg *upstream.Registry, up config.UpstreamConfig) *admittedHandler {
	t.Helper()
	id := "echo"
	h, err := NewGRPCProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{
		RouteID: &id, GRPC: true, ProxyPass: "http://" + up.Name,
	}, map[string]config.UpstreamConfig{up.Name: up}, reg, grpcTestLogger(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.(io.Closer).Close() })
	return h.(*admittedHandler)
}

func TestNativeGRPCSaturatedEvidenceClassifiesRealCalls(t *testing.T) {
	origin := serveNativeH2(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/reset":
			panic(http.ErrAbortHandler)
		case "/status":
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Trailer", "Grpc-Status")
			_, _ = w.Write([]byte{0, 0, 0, 0, 0})
			w.Header().Set("Grpc-Status", "9")
		default:
			t.Error("a refused request reached the origin")
		}
	}))
	proxy := nativeEvidenceProxy(t, nil, config.UpstreamConfig{
		Name: "origin", Servers: []config.UpstreamServer{{Address: origin}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: 1},
	})
	client := nativeH2Client(t)
	for _, step := range []struct {
		path, stage, outcome, status string
		httpStatus                   int
		dispatched, headers          bool
	}{
		{"/refused", "route_admission", "admission_refused", "", http.StatusServiceUnavailable, false, false},
		{"/status", "upstream_headers", "upstream_status", "FailedPrecondition", http.StatusOK, true, true},
		{"/reset", "upstream_dispatch", "upstream_transport_failure", "", http.StatusBadGateway, true, false},
	} {
		t.Run(step.path[1:], func(t *testing.T) {
			store := streamevidence.New()
			for range streamevidence.Capacity {
				h := store.Start(streamevidence.Record{Scope: streamevidence.Scope{Route: "other-route"}}, true)
				t.Cleanup(func() { h.Finish("", "", "") })
			}
			if !step.dispatched {
				if err := proxy.admission.Acquire(t.Context(), nil); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(proxy.admission.Release)
			}
			front := observeNativeH2(t, proxy, store, nil, 1, 1)
			resp, err := client.Post("http://"+front+step.path, "application/grpc", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != step.httpStatus || resp.Header.Get(streamevidence.GRPCReferenceHeader) != "" ||
				resp.Trailer.Get(streamevidence.GRPCReferenceHeader) != "" {
				t.Fatalf("unexpected HTTP outcome: status=%d headers=%v trailers=%v err=%v", resp.StatusCode, resp.Header, resp.Trailer, err)
			}
			got := awaitNativeGRPCRecord(t, store, "", func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
			if got.Route != "echo" || got.Pool != "origin" || got.Stage != step.stage || got.Outcome != step.outcome ||
				got.Status != step.status || got.Dispatched != step.dispatched || got.Headers != step.headers || got.Reference != "" {
				t.Fatalf("incorrect saturated terminal record: %+v", got)
			}
			if step.path == "/reset" && got.Reason != "http2_stream_reset" {
				t.Fatalf("lost transport reset reason: %+v", got)
			}
			if got := store.Read(streamevidence.Scope{Route: "echo"}, "", time.Now()); got.ActiveOmitted != 0 || len(got.Records) != 1 {
				t.Fatalf("saturation bookkeeping leaked: %+v", got)
			}
		})
	}
}

func TestNativeGRPCTrailersOnlyRequiresTransportEndStream(t *testing.T) {
	received := make(chan string, 3)
	origin := serveNativeH2(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		input, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		received <- string(input)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Content-Length", "0")
		switch req.URL.Path {
		case "/good":
			w.Header().Set("Grpc-Status", "0")
		case "/error", "/open":
			w.Header().Set("Grpc-Status", "9")
		}
		if req.URL.Path == "/open" {
			w.(http.Flusher).Flush() // HEADERS without END_STREAM, then empty DATA with END_STREAM.
		}
	}))
	proxy := nativeEvidenceProxy(t, nil, config.UpstreamConfig{Name: "origin", Servers: []config.UpstreamServer{{Address: origin}}})
	store := streamevidence.New()
	front := observeNativeH2(t, proxy, store, nil, 1, 1)
	client := nativeH2Client(t)
	for _, step := range []struct{ path, outcome, status, wire string }{
		{"/good", "upstream_status", "OK", "0"},
		{"/error", "upstream_status", "FailedPrecondition", "9"},
		{"/open", "no_attributable_status", "", ""},
	} {
		resp, err := client.Post("http://"+front+step.path, "application/grpc", strings.NewReader("probe"+step.path))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.Trailer.Get("Grpc-Status") != step.wire || <-received != "probe"+step.path {
			t.Fatalf("wire control %s: trailers=%v, error=%v", step.path, resp.Trailer, err)
		}
		got := awaitNativeGRPCRecord(t, store, resp.Header.Get(streamevidence.GRPCReferenceHeader), func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
		if got.Outcome != step.outcome || got.Status != step.status {
			t.Fatalf("%s: %+v", step.path, got)
		}
	}
}

func TestNativeGRPCRequestBodyLimitDoesNotBlameOrigin(t *testing.T) {
	var dispatch atomic.Int64
	received := make(chan string, 1)
	origin := serveNativeH2(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		buf, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		select {
		case received <- string(buf):
		default:
			t.Error("origin accepted an additional complete request")
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", "0")
	}))
	reg := upstream.NewRegistry(upstream.RegistryOptions{Logger: grpcTestLogger()})
	t.Cleanup(reg.CloseAll)
	reg.Begin()
	up := config.UpstreamConfig{
		Name: "origin", Servers: []config.UpstreamServer{{Address: origin}},
		Resilience: &config.ResilienceConfig{MaxFails: 1},
	}
	pool, err := reg.For(t.Context(), up, "http")
	if err != nil {
		t.Fatal(err)
	}
	proxy := nativeEvidenceProxy(t, reg, up)
	reg.Commit()
	// Count origin dispatch decisions even if the request is canceled before the
	// backend receives a complete RPC.
	limited := middleware.BodyLimitWithRejection(16, proxy.ObserveBodyLimit)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatch.Add(1)
		proxy.ServeHTTP(w, r)
	}))
	store := streamevidence.New()
	front := observeNativeH2(t, limited, store, nil, 1, 1)
	client := nativeH2Client(t)
	for _, step := range []struct {
		name       string
		body       []byte
		known      bool
		statusCode int
		dispatched bool
		outcome    string
	}{
		{"declared", bytes.Repeat([]byte{'d'}, 64), true, 413, false, "local_request_body_limit"},
		{"streamed", bytes.Repeat([]byte{'s'}, 64), false, 413, true, "local_request_body_limit"},
		{"healthy", []byte("healthy"), true, 200, true, "upstream_status"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+front+"/"+step.name, io.NopCloser(bytes.NewReader(step.body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/grpc")
		if step.known {
			req.ContentLength = int64(len(step.body))
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		got := awaitNativeGRPCRecord(t, store, resp.Header.Get(streamevidence.GRPCReferenceHeader), func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
		if resp.StatusCode != step.statusCode || got.Outcome != step.outcome || got.Dispatched != step.dispatched ||
			(step.statusCode == 413 && got.Reason != "client_max_body_size") || !pool.Backends()[0].Available() {
			t.Fatalf("%s: HTTP %d, native=%+v, backend eligible=%t", step.name, resp.StatusCode, got, pool.Backends()[0].Available())
		}
	}
	if dispatch.Load() != 2 || <-received != "healthy" {
		t.Fatal("declared limit dispatched or healthy origin control did not arrive")
	}
}

func TestNativeGRPCParkedAdmissionDoesNotClaimOldPoolPolicy(t *testing.T) {
	received := make(chan string, 2)
	origin := serveNativeH2(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		received <- string(data)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", "0")
	}))
	reg := upstream.NewRegistry(upstream.RegistryOptions{Logger: grpcTestLogger()})
	t.Cleanup(reg.CloseAll)
	reg.Begin()
	up := config.UpstreamConfig{
		Name: "origin", Servers: []config.UpstreamServer{{Address: origin}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: 1, MaxPendingRequests: 1},
	}
	old := nativeEvidenceProxy(t, reg, up)
	reg.Commit()
	adm := old.admission
	if err := adm.Acquire(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	defer adm.Release()
	store := streamevidence.New()
	var generation atomic.Uint64
	generation.Store(1)
	front := observeNativeH2(t, old, store, &generation, 10, 1)
	client := nativeH2Client(t)
	call := func(front, payload string) (*http.Response, error) {
		resp, err := client.Post("http://"+front+"/call", "application/grpc", strings.NewReader(payload))
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		return resp, err
	}
	type reply struct {
		response *http.Response
		err      error
	}
	done := make(chan reply, 1)
	go func() {
		res, err := call(front, "parked")
		done <- reply{res, err}
	}()
	for end := time.Now().Add(time.Second); adm.Pending() == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if adm.Pending() != 1 {
		t.Fatal("real request did not park under the old pool policy")
	}
	parked := awaitNativeGRPCRecord(t, store, "", func(r streamevidence.Record) bool { return r.Ended.IsZero() })
	if parked.DecisionUncertain || parked.Dispatched || parked.Activation != 10 {
		t.Fatalf("unexpected pending observation: %+v", parked)
	}
	reg.Begin()
	up.Resilience = &config.ResilienceConfig{MaxActiveRequests: 2, MaxPendingRequests: 1}
	current := nativeEvidenceProxy(t, reg, up)
	if current.admission != adm {
		t.Fatal("fixture did not reuse pool admission")
	}
	generation.Store(0)
	reg.Commit()
	generation.Store(2)
	res := <-done
	if res.err != nil || res.response.Trailer.Get("Grpc-Status") != "0" || <-received != "parked" {
		t.Fatalf("reused policy did not admit the real parked request: %+v", res)
	}
	terminal := awaitNativeGRPCRecord(t, store, parked.Reference, func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
	if terminal.Activation != 10 || terminal.Generation != 1 || !terminal.DecisionUncertain || terminal.Status != "OK" {
		t.Fatalf("new admission/pick attributed to old handler policy: %+v", terminal)
	}
	front = observeNativeH2(t, current, store, &generation, 11, 2)
	control, err := call(front, "current")
	if err != nil || control.Trailer.Get("Grpc-Status") != "0" || <-received != "current" {
		t.Fatalf("new-generation control failed: %v", err)
	}
	terminal = awaitNativeGRPCRecord(t, store, control.Header.Get(streamevidence.GRPCReferenceHeader), func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
	if terminal.DecisionUncertain || terminal.Activation != 11 || terminal.Generation != 2 || terminal.Status != "OK" {
		t.Fatalf("exact current-generation control: %+v", terminal)
	}
}

func TestNativeGRPCFixedLengthTrailersAtEOF(t *testing.T) {
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		return ln
	}
	backend, front := listen(), listen()
	serve := func(ln net.Listener, h http.Handler) {
		var proto http.Protocols
		proto.SetUnencryptedHTTP2(true)
		s := &http.Server{Protocols: &proto, Handler: h}
		go func() { _ = s.Serve(ln) }()
		t.Cleanup(func() { _ = s.Close() })
	}
	received := make(chan bool, 1)
	serve(backend, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		received <- err == nil && len(b) > 5 && string(b[5:]) == "origin-input"
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Content-Length", "6")
		w.Header().Set("Trailer", "Grpc-Status")
		_, _ = w.Write([]byte{0, 0, 0, 0, 1, 'x'})
		w.(http.Flusher).Flush() // deliver the last DATA before the trailers
		w.Header().Set("Grpc-Status", "9")
	}))
	store := streamevidence.New()
	id := "echo"
	h, err := NewGRPCProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{
		RouteID: &id, GRPC: true, ProxyPass: "http://origin",
	}, map[string]config.UpstreamConfig{"origin": {
		Name: "origin", Servers: []config.UpstreamServer{{Address: backend.Addr().String()}},
	}}, nil, grpcTestLogger(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.(io.Closer).Close() })
	serve(front, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := streamevidence.WithSource(r.Context(), streamevidence.Source{Store: store, Activation: 1, Generation: 1})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	conn := dialGRPC(t, front.Addr().String())
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var header metadata.MD
	var reply []byte
	err = conn.Invoke(ctx, "/example/Call", []byte("origin-input"), &reply, grpc.Header(&header))
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("client did not receive the fixed-length call trailers: %v", err)
	}
	if !<-received {
		t.Fatal("origin did not receive the independently sent payload")
	}
	refs := header.Get("jul-stream-reference")
	if len(refs) != 1 {
		t.Fatalf("reference count = %d", len(refs))
	}
	rec := awaitNativeGRPCRecord(t, store, refs[0], func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
	if rec.Outcome != "upstream_status" || rec.Status != "FailedPrecondition" || rec.Down != 1 {
		t.Fatalf("native status missed EOF after fixed-length body: %+v", rec)
	}
}

func awaitNativeGRPCRecord(t *testing.T, store *streamevidence.Store, ref string, pred func(streamevidence.Record) bool) streamevidence.Record {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		for _, rec := range store.Read(streamevidence.Scope{Route: "echo"}, ref, time.Now()).Records {
			if pred(rec) {
				return rec
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("missing native observation: %+v", store.Read(streamevidence.Scope{}, ref, time.Now()))
	return streamevidence.Record{}
}

func TestNativeGRPCStreamEvidence(t *testing.T) {
	for _, step := range []struct {
		name           string
		client, server bool
		outcome        string
		status         codes.Code
	}{
		{"server_stream", false, true, "upstream_status", codes.OK},
		{"client_stream", true, false, "upstream_status", codes.OK},
		{"bidi", true, true, "upstream_status", codes.OK},
		{"application_error", true, true, "upstream_status", codes.FailedPrecondition},
		{"transport_loss", true, true, "upstream_transport_failure", codes.Unavailable},
		{"client_cancel", true, true, "local_context_canceled", codes.Canceled},
		{"client_deadline", true, true, "local_context_canceled", codes.DeadlineExceeded},
	} {
		t.Run(step.name, func(t *testing.T) {
			backend, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			atOrigin := make(chan string, 2)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			origin := grpc.NewServer(grpc.ForceServerCodec(rawCodec{}), grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
				incoming, _ := metadata.FromIncomingContext(stream.Context())
				if len(incoming.Get("jul-stream-reference")) != 0 {
					return status.Error(codes.Internal, "unexpected reference at origin")
				}
				if err := stream.SetHeader(metadata.Pairs("jul-stream-reference", "forged-header")); err != nil {
					return err
				}
				stream.SetTrailer(metadata.Pairs("jul-stream-reference", "forged-trailer"))
				for i := 0; i < 1+btoi(!step.server); i++ {
					var msg []byte
					if err := stream.RecvMsg(&msg); err != nil {
						return err
					}
					atOrigin <- string(msg)
				}
				if step.server {
					msg := []byte("origin")
					if err := stream.SendMsg(&msg); err != nil {
						return err
					}
				}
				<-release
				if step.status == codes.FailedPrecondition {
					return status.Error(step.status, "origin-private-error")
				}
				if !step.server || !step.client {
					msg := []byte("terminal-origin")
					return stream.SendMsg(&msg)
				}
				return nil
			}))
			if step.name == "client_deadline" {
				// The origin keeps working even if the advertised RPC deadline
				// elapses. Using grpc.Server here would enforce its own deadline
				// and race the caller's timer with an upstream reset.
				var protocols http.Protocols
				protocols.SetUnencryptedHTTP2(true)
				wire := &http.Server{Protocols: &protocols, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var header [5]byte
					if _, err := io.ReadFull(r.Body, header[:]); err != nil || binary.BigEndian.Uint32(header[1:]) > 32 {
						return
					}
					message := make([]byte, binary.BigEndian.Uint32(header[1:]))
					if _, err := io.ReadFull(r.Body, message); err != nil {
						return
					}
					atOrigin <- string(message)
					w.Header().Set("Content-Type", "application/grpc")
					_, _ = w.Write([]byte("\x00\x00\x00\x00\x06origin"))
					w.(http.Flusher).Flush()
					<-release
				})}
				go func() { _ = wire.Serve(backend) }()
				t.Cleanup(func() { _ = wire.Close() })
			} else {
				go func() { _ = origin.Serve(backend) }()
				t.Cleanup(origin.Stop)
			}

			id := "echo"
			h, err := NewGRPCProxy(t.Context(), config.ServerConfig{}, config.LocationConfig{
				RouteID: &id, GRPC: true, ProxyPass: "http://origin",
			}, map[string]config.UpstreamConfig{"origin": {
				Name: "origin", Servers: []config.UpstreamServer{{Address: backend.Addr().String()}},
			}}, nil, grpcTestLogger(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer h.(io.Closer).Close()
			front, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			store := streamevidence.New()
			var proto http.Protocols
			proto.SetUnencryptedHTTP2(true)
			httpSrv := &http.Server{Protocols: &proto, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := streamevidence.WithSource(r.Context(), streamevidence.Source{Store: store, Listen: front.Addr().String(), Activation: 11, Generation: 7})
				h.ServeHTTP(w, r.WithContext(ctx))
			})}
			go func() { _ = httpSrv.Serve(front) }()
			t.Cleanup(func() { _ = httpSrv.Close() })
			conn := dialGRPC(t, front.Addr().String())

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if step.name == "client_deadline" {
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(ctx, 1500*time.Millisecond)
				defer deadlineCancel()
			}
			ctx = metadata.AppendToOutgoingContext(ctx, "jul-stream-reference", "forged-request")
			stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: step.client, ServerStreams: step.server}, "/diag.Echo/Call")
			if err != nil {
				t.Fatal(err)
			}
			messages := 1 + btoi(!step.server)
			for n := 0; n < messages; n++ {
				msg := fmt.Sprintf("client-%d", n)
				if err := stream.SendMsg([]byte(msg)); err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-atOrigin:
					if got != msg {
						t.Fatalf("origin read %q, want %q", got, msg)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("origin did not read the stream")
				}
			}
			if !step.client || !step.server {
				if err := stream.CloseSend(); err != nil {
					t.Fatal(err)
				}
			}
			if step.server {
				var response []byte
				if err := stream.RecvMsg(&response); err != nil || string(response) != "origin" {
					t.Fatalf("live progress missing: %q / %v", response, err)
				}
			}
			active := awaitNativeGRPCRecord(t, store, "", func(r streamevidence.Record) bool {
				return r.Ended.IsZero() && r.Up == uint64(messages) && (!step.server || r.Down == 1)
			})
			if !active.Dispatched || active.Backend == backend.Addr().String() || active.Backend == "" || active.Pool != "origin" || active.Activation != 11 {
				t.Fatalf("bad active provenance: %+v", active)
			}
			switch step.name {
			case "transport_loss":
				origin.Stop()
			case "client_cancel":
				cancel()
			case "client_deadline":
				// The peer is still working until the configured RPC deadline.
			default:
				_ = stream.CloseSend()
				unblock()
			}
			for {
				var response []byte
				err = stream.RecvMsg(&response)
				if err != nil {
					break
				}
			}
			if step.status == codes.OK && !errors.Is(err, io.EOF) ||
				step.status != codes.OK && step.name != "transport_loss" && status.Code(err) != step.status {
				t.Fatalf("client terminal status: %v", err)
			}
			md, _ := stream.Header()
			if got := md.Get("jul-stream-reference"); step.server && (len(got) != 1 || got[0] != active.Reference) {
				t.Fatalf("native reference not carried by client headers: %v", md)
			}
			if got := stream.Trailer().Get("jul-stream-reference"); len(got) != 0 {
				t.Fatalf("backend replaced native reference in trailers: %v", got)
			}
			terminal := awaitNativeGRPCRecord(t, store, active.Reference, func(r streamevidence.Record) bool { return !r.Ended.IsZero() })
			if terminal.Outcome != step.outcome || terminal.TimeoutAdvertised != (step.name == "client_deadline") ||
				(step.outcome == "upstream_status" && terminal.Status != step.status.String()) {
				t.Fatalf("attribution mismatch: %+v", terminal)
			}
		})
	}
}

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

// TestNativeGRPCOperatorClient originates a real grpc-go call through the
// packaged fixture server. The browser fixture independently checks receipt.
func TestNativeGRPCOperatorClient(t *testing.T) {
	address := os.Getenv("JUL_NATIVE_GRPC_FRONT")
	mode := os.Getenv("JUL_NATIVE_GRPC_CLIENT_MODE")
	if address == "" {
		t.Skip("external native gRPC fixture not selected")
	}
	kind := &grpc.StreamDesc{ClientStreams: mode != "server-stream", ServerStreams: mode != "client-stream"}
	switch mode {
	case "server-stream", "client-stream", "bidi", "cancel", "deadline":
	default:
		t.Fatalf("unknown client mode %q", mode)
	}
	conn := dialGRPC(t, address)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if mode == "deadline" {
		var done context.CancelFunc
		ctx, done = context.WithTimeout(ctx, 3*time.Second)
		defer done()
	}
	call, err := conn.NewStream(ctx, kind, "/diag.Echo/Call")
	if err != nil {
		t.Fatal(err)
	}
	if err := call.SendMsg([]byte(mode)); err != nil {
		t.Fatal(err)
	}
	if !kind.ServerStreams {
		if err := call.SendMsg([]byte("client-stream-more")); err != nil {
			t.Fatal(err)
		}
	}
	var response []byte
	recv := func() {
		t.Helper()
		if err := call.RecvMsg(&response); err != nil || string(response) != "new" {
			t.Fatalf("no progress in %s fixture: %q / %v", mode, response, err)
		}
	}
	if kind.ServerStreams {
		recv()
	}
	md, err := call.Header()
	if ref := md.Get("jul-stream-reference"); err != nil || len(ref) != 1 {
		t.Fatalf("native reference missing: %v", err)
	} else {
		fmt.Println("READY", ref[0])
	}
	if mode != "deadline" {
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "cancel" {
		cancel()
	} else if mode != "deadline" {
		if err := call.CloseSend(); err != nil {
			t.Fatal(err)
		}
		if mode == "client-stream" || mode == "server-stream" {
			recv()
		}
		if err := call.RecvMsg(&response); !errors.Is(err, io.EOF) {
			t.Fatalf("missing successful terminal status in %s fixture: %v", mode, err)
		}
		fmt.Println("DONE", codes.OK)
		return
	}
	err = call.RecvMsg(&response)
	want := codes.Canceled
	if mode == "deadline" {
		want = codes.DeadlineExceeded
	}
	if status.Code(err) != want {
		t.Fatalf("client observed %v, want %s", err, want)
	}
	fmt.Println("DONE", want)
}
