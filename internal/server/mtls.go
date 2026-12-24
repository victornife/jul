// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"jul/internal/config"
)

// clientAuthBundle is the resolved mutual-TLS configuration for one listen
// address: the handshake mode, the CA pool client certificates are verified
// against, and an optional post-verification callback enforcing CRL revocation
// and a SAN allow-list. A nil bundle means client authentication is off.
type clientAuthBundle struct {
	mode     tls.ClientAuthType
	pool     *x509.CertPool
	sanAllow []string
	verify   func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error
	// verifyConn is the data-plane check. It runs on full and resumed
	// handshakes, so a certificate revoked or de-trusted by a reload cannot keep
	// resuming a session ticket issued before it.
	verifyConn func(tls.ConnectionState) error
	// crls records each CRL's issuer and NextUpdate for expiry reporting.
	crls      []crlSet
	caEntries int
	// caDigest records the canonical digest of the loaded CA certificate DERs (#642).
	caDigest string
	// fp is the mtlsConfigFingerprint of the exact CA/CRL file bytes loaded into this bundle (#642).
	fp string
}

// clientAuthMode maps a config mode string to a tls.ClientAuthType. "request"
// admits connections whether or not a certificate is presented but verifies any
// certificate that is presented against the CA pool; "require" rejects the
// handshake unless a CA-verified certificate is presented. Anything else
// (including "" and "none") disables client authentication.
func clientAuthMode(mode string) tls.ClientAuthType {
	switch strings.TrimSpace(mode) {
	case "request":
		return tls.VerifyClientCertIfGiven
	case "require":
		return tls.RequireAndVerifyClientCert
	default:
		return tls.NoClientCert
	}
}

// clientAuthForAddr resolves the mutual-TLS bundle for addr by aggregating the
// tls.client_auth blocks of every server that listens on it. Across multiple
// blocks on one address it takes the strongest mode (require beats request),
// the union of CA pools, the union of SAN allow-lists, and the union of revoked
// serials, so a connection is admitted if any block would admit it and a
// certificate is accepted if it satisfies any block. The common case of a
// single block on an address resolves exactly. It returns (nil, nil) when no
// block on the address enables client authentication. onResult, when non-nil,
// is invoked with "verified" or "rejected" for each presented, CA-verified
// certificate.
func clientAuthForAddr(servers []config.ServerConfig, addr string, onResult func(string)) (*clientAuthBundle, error) {
	var (
		mode        = tls.NoClientCert
		pool        *x509.CertPool
		sanAllow    []string
		crls        []crlSet
		caCerts     []*x509.Certificate
		fpCAHashes  []string
		fpCRLHashes []string
	)
	for i := range servers {
		srv := &servers[i]
		if srv.Listen != addr || srv.TLS == nil || !srv.TLS.Enabled {
			continue
		}
		ca := srv.TLS.ClientAuth
		if !ca.Active() {
			continue
		}
		if m := clientAuthMode(ca.Mode); authStrength(m) > authStrength(mode) {
			mode = m
		}
		caFile := strings.TrimSpace(ca.CAFile)
		certs, caFileSum, err := loadCABundleWithHash(ca.CAFile)
		if err != nil {
			return nil, fmt.Errorf("server %q ca_file: %w", srv.Listen, err)
		}
		if caFile != "" {
			fpCAHashes = append(fpCAHashes, caFile+":"+caFileSum)
		}
		if pool == nil {
			pool = x509.NewCertPool()
		}
		for _, c := range certs {
			pool.AddCert(c)
		}
		caCerts = append(caCerts, certs...)
		for _, s := range ca.VerifySAN {
			if s = strings.TrimSpace(s); s != "" {
				sanAllow = append(sanAllow, strings.ToLower(s))
			}
		}
		if f := strings.TrimSpace(ca.CRLFile); f != "" {
			crl, crlFileSum, err := loadCRLWithHash(f, caCerts)
			if err != nil {
				return nil, fmt.Errorf("server %q crl_file: %w", srv.Listen, err)
			}
			crls = append(crls, crl)
			fpCRLHashes = append(fpCRLHashes, f+":"+crlFileSum)
		}
	}
	if mode == tls.NoClientCert || pool == nil {
		return nil, nil
	}
	caHashes := make([]string, 0, len(caCerts))
	for _, c := range caCerts {
		sum := sha256.Sum256(c.Raw)
		caHashes = append(caHashes, hex.EncodeToString(sum[:]))
	}
	sort.Strings(caHashes)
	sort.Strings(fpCAHashes)
	sortedSANs := append([]string(nil), sanAllow...)
	sort.Strings(sortedSANs)
	sort.Strings(fpCRLHashes)
	fp := fmt.Sprintf("mode=%d,ca=%s,san=%s,crl=%s", authStrength(mode),
		strings.Join(fpCAHashes, "+"), strings.Join(sortedSANs, "+"), strings.Join(fpCRLHashes, "+"))
	return &clientAuthBundle{
		mode:       mode,
		pool:       pool,
		sanAllow:   sanAllow,
		verify:     makeClientCertVerifier(sanAllow, crls, onResult),
		verifyConn: makeClientConnVerifier(sanAllow, crls, onResult),
		crls:       crls,
		caEntries:  len(caCerts),
		caDigest:   strings.Join(caHashes, "|"),
		fp:         fp,
	}, nil
}

// verifyPeerChain re-evaluates an established connection's peer certificates
// against this bundle's current mode, CA pool, CRLs, and SAN allow-list (#642, #563).
func (b *clientAuthBundle) verifyPeerChain(cs *tls.ConnectionState) error {
	if b == nil || b.mode == tls.NoClientCert {
		return nil
	}
	if cs == nil || len(cs.PeerCertificates) == 0 {
		if b.mode == tls.RequireAndVerifyClientCert {
			return errors.New("client certificate required")
		}
		return nil
	}
	leaf := cs.PeerCertificates[0]
	if b.pool == nil {
		return errors.New("client CA pool is empty")
	}
	intermediates := x509.NewCertPool()
	for _, ic := range cs.PeerCertificates[1:] {
		intermediates.AddCert(ic)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         b.pool,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return fmt.Errorf("client certificate CA verification failed: %w", err)
	}
	return checkClientLeaf(leaf, b.sanAllow, b.crls)
}

// verifyRequest evaluates cs and a location's require_client_cert flag against
// this bundle's current policy (#642, #563).
func (b *clientAuthBundle) verifyRequest(cs *tls.ConnectionState, locRequire bool) (bool, error) {
	if b == nil || b.mode == tls.NoClientCert {
		if locRequire {
			return false, errors.New("client certificate required")
		}
		return false, nil
	}
	mustHaveCert := b.mode == tls.RequireAndVerifyClientCert || locRequire
	if cs == nil || len(cs.PeerCertificates) == 0 {
		if mustHaveCert {
			return false, errors.New("client certificate required")
		}
		return false, nil
	}
	if err := b.verifyPeerChain(cs); err != nil {
		if mustHaveCert {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

// BuildClientCertVerifier compiles the per-request client-certificate verifier
// for addr from servers (#642, #563).
func BuildClientCertVerifier(servers []config.ServerConfig, addr string) (func(*tls.ConnectionState, bool) (bool, error), error) {
	bundle, err := clientAuthForAddr(servers, addr, nil)
	if err != nil {
		return nil, err
	}
	return bundle.verifyRequest, nil
}

// ClientAuthBundle is the resolved mutual-TLS configuration for one TLS
// listener, exported for direct reuse by a single-target listener that has no
// per-server-block aggregation to do — the admin listener (#336). A Mode of
// tls.NoClientCert means client authentication is off.
type ClientAuthBundle struct {
	Mode   tls.ClientAuthType
	Pool   *x509.CertPool
	Verify func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error
}

// NewSingleClientAuthBundle builds a ClientAuthBundle directly from one
// ClientAuthConfig, reusing the exact CA-loading, CRL-loading and
// verification-callback logic clientAuthForAddr uses for the data plane, but
// without its per-address aggregation across multiple server blocks — the
// admin listener has exactly one client_auth block, not many (#336). It
// returns (nil, nil) when ca is inactive (nil or mode "none").
func NewSingleClientAuthBundle(ca *config.ClientAuthConfig, onResult func(string)) (*ClientAuthBundle, error) {
	if !ca.Active() {
		return nil, nil
	}
	caCerts, err := loadCABundle(ca.CAFile)
	if err != nil {
		return nil, fmt.Errorf("ca_file: %w", err)
	}
	pool := x509.NewCertPool()
	for _, c := range caCerts {
		pool.AddCert(c)
	}
	var sanAllow []string
	for _, s := range ca.VerifySAN {
		if s = strings.TrimSpace(s); s != "" {
			sanAllow = append(sanAllow, strings.ToLower(s))
		}
	}
	var crls []crlSet
	if f := strings.TrimSpace(ca.CRLFile); f != "" {
		crl, err := loadCRL(f, caCerts)
		if err != nil {
			return nil, fmt.Errorf("crl_file: %w", err)
		}
		crls = append(crls, crl)
	}
	return &ClientAuthBundle{
		Mode:   clientAuthMode(ca.Mode),
		Pool:   pool,
		Verify: makeClientCertVerifier(sanAllow, crls, onResult),
	}, nil
}

// authStrength ranks client-auth modes so the aggregation can pick the
// strongest across blocks sharing a listen address.
func authStrength(m tls.ClientAuthType) int {
	switch m {
	case tls.RequireAndVerifyClientCert:
		return 2
	case tls.VerifyClientCertIfGiven:
		return 1
	default:
		return 0
	}
}

// loadCABundle reads a PEM file that may contain one or more CA certificates
// and returns them parsed. It errors if the file holds no usable certificate so
// a typo does not silently disable verification.
func loadCABundle(path string) ([]*x509.Certificate, error) {
	certs, _, err := loadCABundleWithHash(path)
	return certs, err
}

func loadCABundleWithHash(path string) ([]*x509.Certificate, string, error) {
	pemBytes, err := readBoundedMTLSFile(path, 4<<20)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(pemBytes)
	var certs []*x509.Certificate
	rest := pemBytes
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, "", fmt.Errorf("parse certificate: %w", err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, "", fmt.Errorf("no CERTIFICATE block found in %s", path)
	}
	return certs, hex.EncodeToString(sum[:]), nil
}

func readBoundedMTLSFile(path string, limit int64) ([]byte, error) {
	if preInfo, err := os.Stat(path); err == nil && !preInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("TLS trust file %q must be a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("TLS trust file %q must be a regular file", path)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, limit+1))
	closeErr := f.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("TLS trust file %q exceeds %d bytes", path, limit)
	}
	return data, nil
}

// crlSet is one verified revocation list: the revoked serials (lowercase hex)
// scoped to the issuer name that signed it, and when it says to expect the next.
type crlSet struct {
	issuer     []byte
	revoked    map[string]bool
	nextUpdate time.Time
}

// revokes reports whether the list revokes leaf. A serial is only unique per
// issuer (RFC 5280 §5.2.3), so another CA's certificate with the same serial is
// not affected.
func (c crlSet) revokes(leaf *x509.Certificate) bool {
	return bytes.Equal(c.issuer, leaf.RawIssuer) && c.revoked[strings.ToLower(leaf.SerialNumber.Text(16))]
}

// loadCRL parses a certificate revocation list (PEM "X509 CRL" block or raw
// DER). The CRL signature is verified against one of caCerts so a forged list
// cannot revoke valid certificates; it errors if no CA signed it.
func loadCRL(path string, caCerts []*x509.Certificate) (crlSet, error) {
	cs, _, err := loadCRLWithHash(path, caCerts)
	return cs, err
}

func loadCRLWithHash(path string, caCerts []*x509.Certificate) (crlSet, string, error) {
	raw, err := readBoundedMTLSFile(path, 16<<20)
	if err != nil {
		return crlSet{}, "", err
	}
	sum := sha256.Sum256(raw)
	der := raw
	if block, rest := pem.Decode(raw); block != nil {
		if block.Type != "X509 CRL" || len(bytes.TrimSpace(rest)) != 0 {
			return crlSet{}, "", fmt.Errorf("CRL %s must contain exactly one X509 CRL block", path)
		}
		der = block.Bytes
	}
	crl, err := x509.ParseRevocationList(der)
	if err != nil {
		return crlSet{}, "", fmt.Errorf("parse CRL: %w", err)
	}
	verified := false
	for _, ca := range caCerts {
		if err := crl.CheckSignatureFrom(ca); err == nil {
			verified = true
			break
		}
	}
	if !verified {
		return crlSet{}, "", fmt.Errorf("CRL %s is not signed by any configured CA", path)
	}
	revoked := make(map[string]bool, len(crl.RevokedCertificateEntries))
	for _, e := range crl.RevokedCertificateEntries {
		revoked[strings.ToLower(e.SerialNumber.Text(16))] = true
	}
	return crlSet{issuer: crl.RawIssuer, revoked: revoked, nextUpdate: crl.NextUpdate}, hex.EncodeToString(sum[:]), nil
}

var (
	errClientCertRevoked = errors.New("client certificate is revoked")
	errClientCertSAN     = errors.New("client certificate SAN not in allow-list")
)

// checkClientLeaf applies the CRL and SAN policy to a CA-verified leaf.
func checkClientLeaf(leaf *x509.Certificate, sanAllow []string, crls []crlSet) error {
	for _, c := range crls {
		if c.revokes(leaf) {
			return fmt.Errorf("%w: serial %s", errClientCertRevoked, leaf.SerialNumber.Text(16))
		}
	}
	if len(sanAllow) > 0 && !sanAllowed(leaf, sanAllow) {
		return errClientCertSAN
	}
	return nil
}

func reportClientCert(onResult func(string), err error) error {
	if onResult != nil {
		if err != nil {
			onResult("rejected")
		} else {
			onResult("verified")
		}
	}
	return err
}

// makeClientCertVerifier builds the tls.Config.VerifyPeerCertificate callback
// that runs after the stdlib chain check. It enforces the optional SAN
// allow-list and CRL revocation set and reports the outcome through onResult. It
// returns nil when there is nothing extra to enforce and no result hook, so the
// listener keeps the stdlib default. A handshake that presents no certificate
// (request mode) reaches here with an empty leaf and is accepted without a
// report, leaving the missing-certificate decision to per-location enforcement.
func makeClientCertVerifier(sanAllow []string, crls []crlSet, onResult func(string)) func([][]byte, [][]*x509.Certificate) error {
	if len(sanAllow) == 0 && len(crls) == 0 && onResult == nil {
		return nil
	}
	return func(rawCerts [][]byte, verifiedChains [][]*x509.Certificate) error {
		var leaf *x509.Certificate
		if len(verifiedChains) > 0 && len(verifiedChains[0]) > 0 {
			leaf = verifiedChains[0][0]
		} else if len(rawCerts) > 0 {
			if c, err := x509.ParseCertificate(rawCerts[0]); err == nil {
				leaf = c
			}
		}
		if leaf == nil {
			return nil
		}
		return reportClientCert(onResult, checkClientLeaf(leaf, sanAllow, crls))
	}
}

// makeClientConnVerifier builds the data-plane tls.Config.VerifyConnection
// callback. Unlike VerifyPeerCertificate it also runs on resumed handshakes
// (whose chain crypto/tls re-roots against the current ClientCAs), so a
// certificate revoked by a reload cannot keep resuming an older ticket.
func makeClientConnVerifier(sanAllow []string, crls []crlSet, onResult func(string)) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return nil
		}
		return reportClientCert(onResult, checkClientLeaf(cs.PeerCertificates[0], sanAllow, crls))
	}
}

// sanAllowed reports whether any of the certificate's subject alternative names
// (DNS, email, URI, or IP, compared case-insensitively) is in allow.
func sanAllowed(c *x509.Certificate, allow []string) bool {
	want := make(map[string]bool, len(allow))
	for _, a := range allow {
		want[a] = true
	}
	for _, n := range c.DNSNames {
		if want[strings.ToLower(n)] {
			return true
		}
	}
	for _, e := range c.EmailAddresses {
		if want[strings.ToLower(e)] {
			return true
		}
	}
	for _, u := range c.URIs {
		if want[strings.ToLower(u.String())] {
			return true
		}
	}
	for _, ip := range c.IPAddresses {
		if want[strings.ToLower(ip.String())] {
			return true
		}
	}
	return false
}
