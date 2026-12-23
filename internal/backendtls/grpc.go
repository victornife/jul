// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package backendtls

import (
	"context"
	"net"
	"time"

	"google.golang.org/grpc/credentials"
)

// ObserveGRPC records the local handshake before grpc-go flattens its error
// into an RPC status. The underlying credentials still own the handshake.
func ObserveGRPC(creds credentials.TransportCredentials, evidence *TransportEvidence, member string, reflection bool) credentials.TransportCredentials {
	if evidence == nil {
		return creds
	}
	return observedCredentials{TransportCredentials: creds, evidence: evidence, member: member, reflection: reflection}
}

type observedCredentials struct {
	credentials.TransportCredentials
	evidence   *TransportEvidence
	member     string
	reflection bool
}

func (c observedCredentials) Clone() credentials.TransportCredentials {
	c.TransportCredentials = c.TransportCredentials.Clone()
	return c
}

func (c observedCredentials) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	start := time.Now()
	conn, auth, err := c.TransportCredentials.ClientHandshake(ctx, authority, raw)
	if info, ok := auth.(credentials.TLSInfo); ok {
		c.evidence.record(c.member, start, &info.State, err, c.reflection)
	} else {
		c.evidence.record(c.member, start, nil, err, c.reflection)
	}
	return conn, auth, err
}
