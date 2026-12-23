// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package backendtls

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc/credentials"
)

func TestObservedGRPCHandshakePreservesVerificationAndReflectionScope(t *testing.T) {
	peer := httptest.NewUnstartedServer(http.NotFoundHandler())
	peer.EnableHTTP2 = true
	peer.StartTLS()
	defer peer.Close()

	member := peer.Listener.Addr().String()
	evidence := NewTransportEvidence(nil, "grpc")
	start := time.Now()
	for _, tt := range []struct {
		name       string
		authority  string
		reflection bool
	}{
		{name: "verified reflection", authority: member, reflection: true},
		{name: "invalid traffic peer", authority: "wrong.fixture"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := peer.Client().Transport.(*http.Transport).TLSClientConfig
			creds := ObserveGRPC(credentials.NewTLS(cfg), evidence, member, tt.reflection).Clone()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", member)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			conn, auth, err := creds.ClientHandshake(ctx, tt.authority, raw)
			if conn != nil {
				defer conn.Close()
			}
			if tt.authority != member {
				var hostname x509.HostnameError
				if !errors.As(err, &hostname) {
					t.Fatalf("handshake error = %v, want the native hostname verification failure", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			info, ok := auth.(credentials.TLSInfo)
			if !ok || len(info.State.VerifiedChains) == 0 {
				t.Fatal("verified handshake did not preserve native TLS auth info")
			}
		})
	}
	events, _ := evidence.Recent(start, time.Now())
	if len(events) != 2 || events[0].Outcome != FailureHostnameMismatch || events[0].Reflection ||
		events[1].Outcome != "verified_server" || !events[1].Reflection ||
		events[0].Member != sha256.Sum256([]byte(member)) || events[1].Member != events[0].Member {
		t.Fatalf("wrong transport evidence: %+v", events)
	}
	publishedAt := events[0].Ended.Add(time.Nanosecond)
	visible, _ := evidence.Recent(publishedAt, publishedAt)
	if len(visible) != 1 || !visible[0].Reflection {
		t.Fatalf("only installed reflection evidence may predate activation: %+v", visible)
	}
}
