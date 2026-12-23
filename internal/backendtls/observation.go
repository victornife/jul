// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package backendtls

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

const observationLimit = 16

// Observation belongs to the transport that observed it, not to a request ID.
// A failed application exchange does not always include a local TLS outcome.
type Observation struct {
	Started    time.Time
	Ended      time.Time
	Member     [sha256.Size]byte
	Outcome    string
	Reflection bool
}

// TransportEvidence is owned by one installed traffic or probe transport.
type TransportEvidence struct {
	policy    *Policy
	transport string
	mu        sync.Mutex
	records   []Observation
	cursor    int
	wrapped   bool
}

func NewTransportEvidence(policy *Policy, transport string) *TransportEvidence {
	return &TransportEvidence{policy: policy, transport: transport}
}

// InstalledPolicy contains only safe, actually installed policy properties.
type InstalledPolicy struct {
	CAMode             string
	ServerName         string
	PeerIdentityCount  int
	MinVersion         string
	ClientInstalled    bool
	ClientNotBefore    time.Time
	ClientNotAfter     time.Time
	InsecureSkipVerify bool
	Transport          string
}

func (t *TransportEvidence) Installed() InstalledPolicy {
	out := InstalledPolicy{CAMode: CAModeSystem, MinVersion: MinVersion12, Transport: t.transport}
	if p := t.policy; p != nil {
		out.CAMode, out.ServerName, out.PeerIdentityCount = p.caMode, p.serverName, len(p.peers)
		out.InsecureSkipVerify = p.insecure
		if p.minVersion == tls.VersionTLS13 {
			out.MinVersion = MinVersion13
		}
		if p.clientCert != nil {
			out.ClientInstalled = true
			out.ClientNotBefore, out.ClientNotAfter = p.certNotBefore, p.certNotAfter
		}
	}
	return out
}

func (t *TransportEvidence) RecordHTTP(member string, started time.Time, response *http.Response, err error) {
	var cs *tls.ConnectionState
	if response != nil {
		cs = response.TLS
	}
	t.Record(member, started, cs, err)
}

// Record retains only a fixed category. Never store error text, paths or a
// connection's certificate data. The caller supplies the selected TCP member.
func (t *TransportEvidence) Record(member string, started time.Time, cs *tls.ConnectionState, err error) {
	t.record(member, started, cs, err, false)
}

func (t *TransportEvidence) record(member string, started time.Time, cs *tls.ConnectionState, err error, reflection bool) {
	if t == nil || len(member) == 0 || len(member) > 261 || started.IsZero() || errors.Is(err, context.Canceled) {
		return
	}
	outcome := observedOutcome(cs, err)
	ev := Observation{Started: started, Ended: time.Now(), Member: sha256.Sum256([]byte(member)), Outcome: outcome, Reflection: reflection}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.records) < observationLimit {
		t.records = append(t.records, ev)
		return
	}
	t.records[t.cursor] = ev
	t.cursor = (t.cursor + 1) % observationLimit
	t.wrapped = true
}

func (t *TransportEvidence) Recent(activatedAt, now time.Time) ([]Observation, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Observation
	n := len(t.records)
	for i := 0; i < n; i++ {
		ev := t.records[(t.cursor+n-1-i)%n]
		// Reflection is performed before publication by the same handler
		// that owns its installed descriptor set and retains this record.
		if (ev.Reflection || !ev.Started.Before(activatedAt)) && !ev.Ended.After(now) && now.Sub(ev.Ended) <= time.Minute {
			out = append(out, ev)
		}
	}
	return out, t.wrapped
}

func observedOutcome(cs *tls.ConnectionState, err error) string {
	if err == nil {
		if cs == nil || !cs.HandshakeComplete {
			return "tls_not_observed"
		}
		if len(cs.VerifiedChains) == 0 {
			return "peer_not_verified"
		}
		return "verified_server"
	}
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	var op *net.OpError
	var record tls.RecordHeaderError
	switch {
	case errors.As(err, &hostname):
		return FailureHostnameMismatch
	case errors.As(err, &authority):
		return FailureUnknownAuthority
	case errors.As(err, &invalid):
		if invalid.Reason == x509.Expired {
			return "invalid_validity_period"
		}
		return FailureCertificateInvalid
	case errors.As(err, &verification):
		return FailureCertificateInvalid
	case errors.Is(err, errPeerIdentity):
		return FailurePeerIdentity
	case errors.As(err, &record):
		return FailureHandshake
	case errors.As(err, &op):
		switch op.Op {
		case "dial":
			return "connection_failed"
		case "remote error":
			if op.Err != nil {
				switch op.Err.Error() {
				case "tls: certificate required":
					return "client_certificate_required"
				case "tls: bad certificate":
					return "client_certificate_rejected"
				}
			}
			return "unattributed_peer_alert"
		}
	}
	return "transport_unattributed"
}
