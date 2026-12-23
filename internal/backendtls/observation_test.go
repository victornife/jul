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
	"net/http/httptest"
	"testing"
	"time"
)

func TestTransportEvidenceRetainsOnlyCurrentBoundedLocalOutcomes(t *testing.T) {
	now := time.Now()
	activation := now.Add(-time.Second)
	evidence := NewTransportEvidence(nil, "https")
	evidence.Record("old", activation.Add(-time.Second), nil, context.DeadlineExceeded)
	evidence.Record("cancelled", now, nil, context.Canceled)
	if events, truncated := evidence.Recent(activation, time.Now()); len(events) != 0 || truncated {
		t.Fatalf("cancelled or earlier activation was visible: %+v", events)
	}
	for range observationLimit {
		evidence.Record("full", now, nil, &net.OpError{Op: "dial", Err: errors.New("not for disclosure")})
	}
	evidence.Record("selected", now, nil, x509.CertificateInvalidError{Reason: x509.Expired})
	visibleAt := time.Now()
	events, truncated := evidence.Recent(activation, visibleAt)
	if !truncated || len(events) != observationLimit || events[0].Outcome != "invalid_validity_period" ||
		events[0].Member != sha256.Sum256([]byte("selected")) || events[1].Outcome != "connection_failed" {
		t.Fatalf("bounded local observations = %+v, truncated=%v", events, truncated)
	}
	if events, _ := evidence.Recent(activation, visibleAt.Add(time.Minute+time.Second)); len(events) != 0 {
		t.Fatal("expired records still visible")
	}
}

func TestTransportEvidenceDoesNotInferPeerVerificationFromHTTPStatus(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	now := time.Now()
	e := NewTransportEvidence(nil, "https")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	e.RecordHTTP("verified", now, res, nil)
	e.RecordHTTP("not verified", now, &http.Response{TLS: &tls.ConnectionState{HandshakeComplete: true}}, nil)
	e.RecordHTTP("plaintext", now, &http.Response{StatusCode: http.StatusOK}, nil)
	events, _ := e.Recent(now, time.Now())
	if len(events) != 3 || events[0].Outcome != "tls_not_observed" ||
		events[1].Outcome != "peer_not_verified" || events[2].Outcome != "verified_server" {
		t.Fatalf("response status was conflated with connection evidence: %+v", events)
	}
}

func TestTransportEvidenceKeepsOnlyExplicitClientCertificateAlerts(t *testing.T) {
	for _, tc := range []struct{ op, alert, want string }{
		{"remote error", "tls: certificate required", "client_certificate_required"},
		{"remote error", "tls: bad certificate", "client_certificate_rejected"},
		{"remote error", "tls: unknown certificate authority", "unattributed_peer_alert"},
		{"read", "tls: bad certificate", "transport_unattributed"},
	} {
		t.Run(tc.op+"/"+tc.alert, func(t *testing.T) {
			now := time.Now()
			e := NewTransportEvidence(nil, "https")
			e.Record("member", now, nil, &net.OpError{Op: tc.op, Err: errors.New(tc.alert)})
			events, _ := e.Recent(now, time.Now())
			if len(events) != 1 || events[0].Outcome != tc.want {
				t.Fatalf("observations = %+v, want %s", events, tc.want)
			}
		})
	}
}

func BenchmarkHTTPSExchangeEvidence(b *testing.B) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := srv.Client()
	for _, record := range []bool{false, true} {
		name := "baseline"
		if record {
			name = "recorded"
		}
		b.Run(name, func(b *testing.B) {
			evidence := NewTransportEvidence(nil, "https")
			req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				started := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					b.Fatal(err)
				}
				if record {
					evidence.RecordHTTP(req.URL.Host, started, resp, nil)
				}
				if err := resp.Body.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
