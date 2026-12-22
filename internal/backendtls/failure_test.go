// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package backendtls

import "testing"

func TestValidFailureCategory(t *testing.T) {
	for _, tc := range []struct {
		category string
		valid    bool
	}{
		{FailureUnknownAuthority, true},
		{FailureHostnameMismatch, true},
		{FailureCertificateExpired, true},
		{FailureCertificateInvalid, true},
		{FailurePeerIdentity, true},
		{FailureVersion, true},
		{FailureClientCertificate, true},
		{FailureHandshake, true},
		{FailureOther, true},
		{"", false},
		{"tls: secret error text", false},
	} {
		if got := ValidFailureCategory(tc.category); got != tc.valid {
			t.Errorf("ValidFailureCategory(%q) = %t, want %t", tc.category, got, tc.valid)
		}
	}
}
