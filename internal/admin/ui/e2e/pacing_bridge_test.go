// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package e2e

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/quic-go/quic-go/http3"
)

// The browser walkthrough drives the same traffic fixture over each data-plane
// protocol. This bridge preserves streaming backpressure and rejects fallback.
func TestPacingTransportBridge(t *testing.T) {
	address := os.Getenv("JUL_TEST_PACING_TARGET")
	if address == "" {
		t.Skip("used by the Console pacing walkthrough")
	}
	target, err := url.Parse(address)
	if err != nil || target.Scheme != "https" || target.Hostname() != "127.0.0.1" {
		t.Fatalf("invalid loopback TLS pacing target: %q", address)
	}
	major, err := strconv.Atoi(os.Getenv("JUL_TEST_PACING_PROTOCOL"))
	if err != nil || (major != 2 && major != 3) {
		t.Fatal("expected HTTP/2 or HTTP/3")
	}
	pem, err := os.ReadFile(os.Getenv("JUL_TEST_PACING_CERT"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("invalid fixture certificate")
	}
	newTransport := func() http.RoundTripper {
		clientTLS := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
		if major == 3 {
			h3 := &http3.Transport{TLSClientConfig: clientTLS, DisableCompression: true}
			t.Cleanup(func() { _ = h3.Close() })
			return h3
		}
		protocols := &http.Protocols{}
		protocols.SetHTTP2(true)
		h2 := &http.Transport{Protocols: protocols, TLSClientConfig: clientTLS, DisableCompression: true}
		t.Cleanup(h2.CloseIdleConnections)
		return h2
	}
	active, borrower := newTransport(), newTransport()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = "localhost"
		},
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			transport := active
			if r.URL.Path == "/pacing-lab-borrower" {
				transport = borrower
			}
			return transport.RoundTrip(r)
		}),
		ModifyResponse: func(r *http.Response) error {
			if r.ProtoMajor != major {
				return fmt.Errorf("got %s; expected HTTP/%d", r.Proto, major)
			}
			return nil
		},
		FlushInterval: -1,
	}
	bridge := httptest.NewServer(proxy)
	defer bridge.Close()
	defer bridge.CloseClientConnections()
	fmt.Fprintln(os.Stdout, bridge.URL)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
