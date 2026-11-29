// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
)

func TestAdmissionServingProtectsVerifiedIngressOverHTTP3(t *testing.T) {
	entered := make(chan struct{})
	releaseBackend := make(chan struct{})
	var released atomic.Bool
	var backendCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if backendCalls.Add(1) == 1 {
			close(entered)
			<-releaseBackend
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	defer func() {
		if released.CompareAndSwap(false, true) {
			close(releaseBackend)
		}
	}()

	caFile, certFile, keyFile, roots, clientCert, _ := generateTestPKI(t, t.TempDir())
	serverCert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("load test server certificate: %v", err)
	}
	fingerprint := sha256.Sum256(clientCert.Certificate[0])

	cfg := config.ProxyTarget(backend.URL, "127.0.0.1:0")
	cfg.Servers[0].TLS = &config.TLSConfig{
		Enabled: true,
		Cert:    certFile,
		Key:     keyFile,
		ClientAuth: &config.ClientAuthConfig{
			Mode:   "request",
			CAFile: caFile,
		},
	}
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true}
	cfg.AdmissionPolicies = map[string]config.AdmissionPolicyConfig{
		"edge": {
			MaxCallers: 16,
			Certificates: []config.AdmissionCertificateMatch{
				{SHA256: hex.EncodeToString(fingerprint[:]), Class: "ingress"},
			},
			Classes: map[string]config.AdmissionClassConfig{
				"public": {
					Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 100},
					MaxActive: 1,
				},
				"ingress": {
					Attempts:  config.QuotaLimitConfig{Rate: 100, Burst: 100},
					MaxActive: 1,
				},
			},
		},
	}
	cfg.Servers[0].Locations[0].AdmissionPolicy = "edge"
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("validate HTTP/3 admission config: %v", err)
	}

	factory, cleanup := minimalFactory(t)
	factory.AdmissionRuntime = newAdmissionRuntime()
	handlers, retire, err := factory.Build(t.Context(), cfg, true)
	if err != nil {
		cleanup()
		t.Fatalf("build HTTP/3 admission handler: %v", err)
	}
	handler := handlers[cfg.Servers[0].Listen]
	if handler == nil {
		cleanup()
		t.Fatalf("handler for %q was not built", cfg.Servers[0].Listen)
	}

	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		cleanup()
		t.Fatalf("listen for HTTP/3: %v", err)
	}
	h3 := &http3.Server{
		Handler: handler,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{serverCert},
			ClientAuth:   tls.VerifyClientCertIfGiven,
			ClientCAs:    roots,
			MinVersion:   tls.VersionTLS13,
			NextProtos:   []string{http3.NextProtoH3},
		},
	}
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- h3.Serve(packetConn)
	}()
	t.Cleanup(func() {
		_ = h3.Close()
		_ = packetConn.Close()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Error("HTTP/3 server did not stop")
		}
		if retire != nil {
			retire()
		}
		cleanup()
	})

	endpoint := "https://" + packetConn.LocalAddr().String() + "/"
	newClient := func(certificates ...tls.Certificate) *http.Client {
		transport := &http3.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:      roots,
				Certificates: certificates,
				MinVersion:   tls.VersionTLS13,
			},
		}
		t.Cleanup(func() { _ = transport.Close() })
		return &http.Client{Transport: transport, Timeout: 5 * time.Second}
	}
	publicClient := newClient()
	first := make(chan error, 1)
	go func() {
		response, err := publicClient.Get(endpoint)
		if err != nil {
			first <- err
			return
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			first <- readErr
			return
		}
		if response.StatusCode != http.StatusNoContent || response.ProtoMajor != 3 {
			first <- fmt.Errorf("first public response = HTTP/%d %d, want HTTP/3 204", response.ProtoMajor, response.StatusCode)
			return
		}
		first <- nil
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first public request did not reach the backend")
	}

	second, err := publicClient.Get(endpoint)
	if err != nil {
		t.Fatalf("second public request: %v", err)
	}
	_, _ = io.Copy(io.Discard, second.Body)
	_ = second.Body.Close()
	if second.StatusCode != http.StatusServiceUnavailable || second.ProtoMajor != 3 {
		t.Fatalf("second public response = HTTP/%d %d, want HTTP/3 503", second.ProtoMajor, second.StatusCode)
	}

	protected, err := newClient(clientCert).Get(endpoint)
	if err != nil {
		t.Fatalf("verified ingress request while public slots are full: %v", err)
	}
	_, _ = io.Copy(io.Discard, protected.Body)
	_ = protected.Body.Close()
	if protected.StatusCode != http.StatusNoContent || protected.ProtoMajor != 3 {
		t.Fatalf("verified ingress response = HTTP/%d %d, want HTTP/3 204", protected.ProtoMajor, protected.StatusCode)
	}

	if released.CompareAndSwap(false, true) {
		close(releaseBackend)
	}
	if err := <-first; err != nil {
		t.Fatalf("first public request: %v", err)
	}
	if got := backendCalls.Load(); got != 2 {
		t.Fatalf("backend calls = %d, want 2 (one public and one protected)", got)
	}
}
