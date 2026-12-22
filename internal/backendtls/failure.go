// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package backendtls

const (
	FailureUnknownAuthority   = "unknown_authority"
	FailureHostnameMismatch   = "hostname_mismatch"
	FailureCertificateExpired = "certificate_expired"
	FailureCertificateInvalid = "certificate_invalid"
	FailurePeerIdentity       = "peer_identity_mismatch"
	FailureVersion            = "tls_version"
	FailureClientCertificate  = "client_certificate"
	FailureHandshake          = "tls_handshake"
	FailureOther              = "tls_other"
)

// ValidFailureCategory keeps transport errors out of the evidence payload.
func ValidFailureCategory(category string) bool {
	switch category {
	case FailureUnknownAuthority, FailureHostnameMismatch, FailureCertificateExpired, FailureCertificateInvalid,
		FailurePeerIdentity, FailureVersion, FailureClientCertificate, FailureHandshake, FailureOther:
		return true
	default:
		return false
	}
}
