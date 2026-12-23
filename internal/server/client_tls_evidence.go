// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"time"
)

// ClientTLSMaterial describes the installed certificate selected by the file
// provider. It does not establish what any particular connection negotiated.
type ClientTLSMaterial struct {
	Fingerprint string
	NotBefore   time.Time
	NotAfter    time.Time
	NameMatches bool
}

// CanCheckClientTLS is true only for a direct loopback TCP listener with an
// installed static provider.
func (b BoundListenerInfo) CanCheckClientTLS() bool {
	if !b.tlsCheckAddr.IsValid() || b.certProvider == nil {
		return false
	}
	_, ok := b.certProvider.p.(*fileCertProvider)
	return ok
}

// CheckClientTLS performs a new TCP TLS client handshake against a bound,
// loopback-only static listener. It uses system trust, sends no credentials
// or HTTP. Dynamic certificate providers are ineligible.
func (b BoundListenerInfo) CheckClientTLS(ctx context.Context, sni string, material ClientTLSMaterial) string {
	if !b.CanCheckClientTLS() {
		return "unsupported_listener"
	}

	dialer := net.Dialer{}
	raw, err := dialer.DialContext(ctx, "tcp", b.tlsCheckAddr.String())
	if err != nil {
		return "connection_failed"
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{ServerName: sni, MinVersion: tls.VersionTLS12})
	err = conn.HandshakeContext(ctx)
	if err == nil {
		chain := conn.ConnectionState().PeerCertificates
		if !matchesClientTLSLeaf(chain, material) {
			return "material_changed"
		}
		return "verified"
	}
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) {
		// The handshake can fail before a peer certificate is available.
		// Do not attribute the failure to the pinned certificate.
		return "unattributed_handshake_failure"
	}
	if !matchesClientTLSLeaf(verification.UnverifiedCertificates, material) {
		return "material_changed"
	}
	var name x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &name):
		return "hostname_mismatch"
	case errors.As(err, &authority):
		return "unknown_authority"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "invalid_validity_period"
	default:
		return "certificate_verification_failed"
	}
}

func matchesClientTLSLeaf(chain []*x509.Certificate, material ClientTLSMaterial) bool {
	if len(chain) == 0 {
		return false
	}
	sum := sha256.Sum256(chain[0].Raw)
	return hex.EncodeToString(sum[:]) == material.Fingerprint
}

// ClientTLSMaterial selects from the immutable provider captured at runtime
// publication. Never call a dynamic provider here: it may perform issuance.
func (b BoundListenerInfo) ClientTLSMaterial(sni string) (ClientTLSMaterial, bool) {
	if b.certProvider == nil {
		return ClientTLSMaterial{}, false
	}
	p, ok := b.certProvider.p.(*fileCertProvider)
	if !ok {
		return ClientTLSMaterial{}, false
	}
	cert, err := p.GetCertificate(&tls.ClientHelloInfo{ServerName: sni})
	if err != nil || cert == nil || len(cert.Certificate) == 0 {
		return ClientTLSMaterial{}, false
	}
	leaf := cert.Leaf
	if leaf == nil {
		leaf, err = x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return ClientTLSMaterial{}, false
		}
	}
	sum := sha256.Sum256(leaf.Raw)
	return ClientTLSMaterial{
		Fingerprint: hex.EncodeToString(sum[:]),
		NotBefore:   leaf.NotBefore,
		NotAfter:    leaf.NotAfter,
		NameMatches: leaf.VerifyHostname(sni) == nil,
	}, true
}
