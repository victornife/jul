// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	clientAuthHistorySize = 32
	clientAuthHistoryAge  = time.Minute
)

// ClientAuthPolicy is a summary of what the bound listener has installed.
// It discloses neither trust material nor names from the SAN policy.
type ClientAuthPolicy struct {
	Mode       string
	CAEntries  int
	CRLs       int
	SANEntries int
}

func (b BoundListenerInfo) ClientAuthPolicy() ClientAuthPolicy {
	p := ClientAuthPolicy{Mode: "none"}
	if ca := b.clientAuth; ca != nil {
		p.Mode = "request"
		if ca.mode == tls.RequireAndVerifyClientCert {
			p.Mode = "require"
		}
		p.CAEntries, p.CRLs, p.SANEntries = ca.caEntries, len(ca.crls), len(ca.sanAllow)
	}
	return p
}

// ClientAuthObservation contains only local, bounded, non-identifying facts.
// Protocol describes negotiated ALPN, not an HTTP exchange.
type ClientAuthObservation struct {
	At        time.Time
	Stage     string
	Transport string
	Protocol  string
	Outcome   string
}

type clientAuthRecord struct {
	ClientAuthObservation
	sni [sha256.Size]byte
}

type clientAuthHistory struct {
	mu         sync.Mutex
	activation uint64
	next       int
	count      int
	truncated  bool
	records    [clientAuthHistorySize]clientAuthRecord
}

func (h *clientAuthHistory) add(activation uint64, r clientAuthRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.activation != activation {
		h.activation, h.next, h.count, h.truncated = activation, 0, 0, false
	}
	h.truncated = h.truncated || h.count == len(h.records)
	h.count = min(h.count+1, len(h.records))
	h.records[h.next] = r
	h.next = (h.next + 1) % len(h.records)
}

// ClientAuthObservations returns observations newest first. Repeated and
// unmatched traffic can displace evidence, so this is not a complete count.
func (b BoundListenerInfo) ClientAuthObservations(activation uint64, sni string, now time.Time) ([]ClientAuthObservation, bool) {
	h := b.clientAuthHistory
	if h == nil {
		return nil, false
	}
	name := clientAuthName(sni)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.activation != activation {
		return nil, false
	}
	var out []ClientAuthObservation
	for offset := 1; offset <= h.count; offset++ {
		ev := h.records[(h.next+len(h.records)-offset)%len(h.records)]
		if ev.At.After(now) || now.Sub(ev.At) > clientAuthHistoryAge || sni != "" && ev.sni != name {
			continue
		}
		out = append(out, ev.ClientAuthObservation)
	}
	return out, h.truncated
}

func clientAuthName(sni string) [sha256.Size]byte {
	if len(sni) == 0 || len(sni) > 253 {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(strings.ToLower(sni)))
}

type clientAuthRecorder struct {
	server  *Server
	address string
	history *clientAuthHistory
}

// stamp and finish are short publication reads. Never pin a reload across a
// network handshake or attribute a handshake spanning two activations.
func (r clientAuthRecorder) stamp() uint64 {
	activation, observesAuth := r.connectionStamp()
	if !observesAuth {
		return 0
	}
	return activation
}

func (r clientAuthRecorder) connectionStamp() (uint64, bool) {
	release := r.server.TryPinServingPublication()
	if release == nil {
		return 0, false
	}
	defer release()
	if s := r.server.runtimeState.Load(); s != nil {
		b := s.Listeners[r.address]
		if b.clientAuthHistory == r.history {
			return s.ActivationID, b.clientAuth != nil
		}
	}
	return 0, false
}

func (r clientAuthRecorder) record(activation uint64, stage, transport string, sni [sha256.Size]byte, protocol, outcome string) {
	if activation == 0 {
		return
	}
	release := r.server.TryPinServingPublication()
	if release == nil {
		return
	}
	defer release()
	if s := r.server.runtimeState.Load(); s != nil && s.ActivationID == activation &&
		s.Listeners[r.address].clientAuth != nil && s.Listeners[r.address].clientAuthHistory == r.history {
		switch protocol {
		case "h2", "http/1.1", "h3":
		default:
			protocol = ""
		}
		r.history.add(activation, clientAuthRecord{
			ClientAuthObservation: ClientAuthObservation{At: time.Now(), Stage: stage, Transport: transport, Protocol: protocol, Outcome: outcome},
			sni:                   sni,
		})
	}
}

func clientAuthHandshakeOutcome(cs tls.ConnectionState, err error) string {
	if err == nil {
		if len(cs.VerifiedChains) > 0 {
			return "verified_client"
		}
		return "anonymous"
	}
	var failure *tls.CertificateVerificationError
	switch {
	case errors.Is(err, errClientCertRevoked), errors.Is(err, errClientCertSAN):
		return clientAuthRejectionOutcome(err)
	case errors.As(err, &failure):
		return clientAuthRejectionOutcome(failure.Err)
	case isMissingClientCert(err):
		return "client_certificate_missing"
	default:
		return "unattributed_handshake_failure"
	}
}

func clientAuthRejectionOutcome(err error) string {
	var invalid x509.CertificateInvalidError
	var authority x509.UnknownAuthorityError
	switch {
	case errors.Is(err, errClientCertRevoked):
		return "client_revoked"
	case errors.Is(err, errClientCertSAN):
		return "client_san_mismatch"
	case errors.As(err, &authority):
		return "client_unknown_authority"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "client_invalid_validity_period"
	default:
		return "client_invalid_chain"
	}
}

func isMissingClientCert(err error) bool {
	// crypto/tls has no exported sentinel for this exact local error.
	// QUIC wraps it along with the outgoing alert; a peer's alert alone
	// is not evidence of this condition.
	if err == nil {
		return false
	}
	if inner, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range inner.Unwrap() {
			if isMissingClientCert(child) {
				return true
			}
		}
		return false
	}
	if inner := errors.Unwrap(err); inner != nil {
		return isMissingClientCert(inner)
	}
	return err.Error() == "tls: client didn't provide a certificate"
}

type clientAuthListener struct {
	net.Listener
	recorder clientAuthRecorder
}

func (l clientAuthListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	t, ok := conn.(*tls.Conn)
	if !ok {
		return conn, nil
	}
	return &clientAuthConn{Conn: t, recorder: l.recorder}, nil
}

// net/http's HandshakeContext/ConnectionState seam keeps the same TLS
// implementation, deadlines, ALPN negotiation and request serving path.
type clientAuthConn struct {
	*tls.Conn
	recorder clientAuthRecorder
}

func (c *clientAuthConn) HandshakeContext(ctx context.Context) error {
	activation := c.recorder.stamp()
	err := c.Conn.HandshakeContext(ctx)
	if activation != 0 {
		cs := c.ConnectionState()
		c.recorder.record(activation, "handshake", "tcp", clientAuthName(cs.ServerName), cs.NegotiatedProtocol, clientAuthHandshakeOutcome(cs, err))
	}
	return err
}
