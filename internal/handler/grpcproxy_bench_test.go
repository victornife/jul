// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package handler

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"

	"google.golang.org/grpc"

	"jul/internal/config"
	"jul/internal/streamevidence"
)

// BenchmarkGRPCPassthroughUnary measures a unary gRPC call forwarded end to end
// through the passthrough proxy over h2c (client -> proxy -> backend).
func BenchmarkGRPCPassthroughUnary(b *testing.B) {
	backend := startGRPCEcho(b)
	front, _ := startGRPCProxyFront(b, backend)
	conn := dialGRPC(b, front)

	ctx := context.Background()
	req := []byte("hello gRPC")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var reply []byte
		if err := conn.Invoke(ctx, "/echo.Echo/Unary", req, &reply); err != nil {
			b.Fatalf("invoke: %v", err)
		}
	}
}

// BenchmarkGRPCDirectUnary is the baseline: the same unary call straight to the
// backend with no proxy in the path. The delta against
// BenchmarkGRPCPassthroughUnary is the passthrough proxy's per-call overhead.
func BenchmarkGRPCDirectUnary(b *testing.B) {
	backend := startGRPCEcho(b)
	conn := dialGRPC(b, backend)

	ctx := context.Background()
	req := []byte("hello gRPC")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var reply []byte
		if err := conn.Invoke(ctx, "/echo.Echo/Unary", req, &reply); err != nil {
			b.Fatalf("invoke: %v", err)
		}
	}
}

func BenchmarkGRPCNativeStreamRelay(b *testing.B) {
	backend := startGRPCEcho(b)
	for _, observed := range []bool{false, true} {
		name := "no_observer"
		if observed {
			name = "native_observer"
		}
		b.Run(name, func(b *testing.B) {
			h, err := NewGRPCProxy(b.Context(), config.ServerConfig{}, config.LocationConfig{
				GRPC: true, ProxyPass: "http://" + backend,
			}, nil, nil, grpcTestLogger(), nil)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = h.(io.Closer).Close() })
			front, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			addr := front.Addr().String()
			var proto http.Protocols
			proto.SetUnencryptedHTTP2(true)
			srv := &http.Server{Protocols: &proto, Handler: h}
			if observed {
				source := streamevidence.Source{Store: streamevidence.New(), Listen: addr, Activation: 1, Generation: 1}
				srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					h.ServeHTTP(w, r.WithContext(streamevidence.WithSource(r.Context(), source)))
				})
			}
			go func() { _ = srv.Serve(front) }()
			b.Cleanup(func() { _ = srv.Close() })
			conn := dialGRPC(b, addr)
			stream, err := conn.NewStream(b.Context(), &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, "/echo.Echo/Call")
			if err != nil {
				b.Fatal(err)
			}
			req := []byte("live gRPC")
			b.ReportAllocs()
			for b.Loop() {
				if err := stream.SendMsg(req); err != nil {
					b.Fatal(err)
				}
				var reply []byte
				if err := stream.RecvMsg(&reply); err != nil {
					b.Fatal(err)
				}
			}
			if err := stream.CloseSend(); err != nil {
				b.Fatal(err)
			}
			var trailing []byte
			if err := stream.RecvMsg(&trailing); !errors.Is(err, io.EOF) {
				b.Fatalf("stream did not finish with OK: %v", err)
			}
		})
	}
}
