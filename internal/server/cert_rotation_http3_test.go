// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/redact"
	"jul/internal/upstream"
)

// h3ClientTrusting returns an http3.Transport whose root pool trusts exactly
// the certificate at certPath, so a successful request proves the server
// presented that certificate rather than merely that some cert was accepted.
func h3ClientTrusting(t *testing.T, certPath string) *http3.Transport {
	t.Helper()
	pool := x509.NewCertPool()
	pem, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("failed to add cert to pool")
	}
	return &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "a.example.com"}}
}

// getH3 retries a bounded QUIC request. Even after the listener is ready,
// Windows CI can take longer than 500ms to complete the initial handshake
// under the full-tag test load. A short timeout on every attempt would cancel
// each handshake before it could succeed.
func getH3(t *testing.T, tr *http3.Transport, addr string) (*http.Response, error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var resp *http.Response
	var err error
	for {
		client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
		resp, err = client.Get("https://" + addr + "/")
		if err == nil || time.Now().After(deadline) {
			return resp, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// freeUDPTCPPort lets the OS pick the UDP port: a TCP-allocated port may sit in
// a Windows UDP excluded range.
func freeUDPTCPPort(t *testing.T) string {
	t.Helper()
	lc := &net.ListenConfig{}
	return freeUDPTCPPortWithTCPProbe(t, lc.Listen)
}

func freeUDPTCPPortWithTCPProbe(t *testing.T, probe func(context.Context, string, string) (net.Listener, error)) string {
	t.Helper()
	lc := &net.ListenConfig{}
	const attempts = 20
	var lastBindError error
	rejected := make(map[string]struct{}, attempts)
	for range attempts {
		pc, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := pc.LocalAddr().String()
		if _, wasRejected := rejected[addr]; wasRejected {
			_ = pc.Close()
			continue
		}
		ln, err := probe(context.Background(), "tcp", addr)
		if err != nil {
			lastBindError = err
			rejected[addr] = struct{}{}
			_ = pc.Close()
			continue
		}
		_ = ln.Close()
		_ = pc.Close()
		return addr
	}

	// UDP ephemeral ports can all land in a Windows TCP-excluded range. Pick a
	// TCP port first, then reserve UDP on that same port before releasing TCP.
	for range attempts {
		ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			lastBindError = err
			continue
		}
		addr := ln.Addr().String()
		if _, wasRejected := rejected[addr]; wasRejected {
			_ = ln.Close()
			continue
		}
		pc, err := lc.ListenPacket(context.Background(), "udp", addr)
		if err != nil {
			lastBindError = err
			_ = ln.Close()
			continue
		}
		_ = ln.Close()
		defer func() { _ = pc.Close() }()
		return addr
	}

	// Windows may exclude every TCP ephemeral candidate from UDP. Scan a
	// non-ephemeral range and require both protocols to bind the same port.
	for port := 20000; port <= 32767; port++ {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		if _, wasRejected := rejected[addr]; wasRejected {
			continue
		}
		ln, err := lc.Listen(context.Background(), "tcp", addr)
		if err != nil {
			lastBindError = err
			continue
		}
		pc, err := lc.ListenPacket(context.Background(), "udp", addr)
		if err != nil {
			lastBindError = err
			_ = ln.Close()
			continue
		}
		_ = ln.Close()
		defer func() { _ = pc.Close() }()
		return addr
	}

	t.Fatalf("no loopback port free on both UDP and TCP: %v", lastBindError)
	return ""
}

// acceptedProbe is a TCP probe result that owns no socket.
type acceptedProbe struct{}

func (acceptedProbe) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (acceptedProbe) Close() error              { return nil }
func (acceptedProbe) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestFreeUDPTCPPortReleasesRejectedCandidates(t *testing.T) {
	var rejectedAddr string
	var probes int
	addr := freeUDPTCPPortWithTCPProbe(t, func(_ context.Context, _, candidate string) (net.Listener, error) {
		probes++
		if probes == 1 {
			rejectedAddr = candidate
			return nil, errors.New("TCP candidate unavailable")
		}
		if candidate == rejectedAddr {
			t.Fatal("retried the rejected UDP candidate")
		}
		reserved, err := net.ListenPacket("udp", rejectedAddr)
		if err != nil {
			t.Fatalf("rejected UDP candidate is still reserved: %v", err)
		}
		_ = reserved.Close()
		// A real TCP bind here can fail when a concurrently running package
		// holds that loopback port, which made the probe count flaky.
		return acceptedProbe{}, nil
	})
	if probes != 2 {
		t.Fatalf("TCP probes = %d, want 2", probes)
	}
	for _, candidate := range []string{rejectedAddr, addr} {
		reserved, err := net.ListenPacket("udp", candidate)
		if err != nil {
			t.Fatalf("UDP reservation not released for %s: %v", candidate, err)
		}
		_ = reserved.Close()
	}
}

func TestFreeUDPTCPPortFallsBackAfterTCPExcludedEphemeralRange(t *testing.T) {
	var candidates []string
	probed := make(map[string]bool)
	addr := freeUDPTCPPortWithTCPProbe(t, func(_ context.Context, _, candidate string) (net.Listener, error) {
		if probed[candidate] {
			t.Fatalf("retried rejected ephemeral candidate %s", candidate)
		}
		probed[candidate] = true
		candidates = append(candidates, candidate)
		return nil, errors.New("simulate TCP-excluded ephemeral port")
	})
	if len(candidates) == 0 || len(candidates) > 20 {
		t.Fatalf("ephemeral TCP probes = %d, want 1..20 unique candidates before fallback", len(candidates))
	}
	for _, candidate := range candidates {
		if candidate == addr {
			t.Fatalf("fallback reused rejected ephemeral candidate %s", addr)
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("fallback TCP port %s was not released: %v", addr, err)
	}
	defer ln.Close()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatalf("fallback UDP port %s was not released: %v", addr, err)
	}
	_ = pc.Close()
}

// getH3Once issues exactly one bounded HTTP/3 GET, for an assertion that
// expects a deterministic, fast failure (a TLS handshake the client's own
// certificate verification rejects) rather than a "listener not ready yet"
// condition that would need retrying.
func getH3Once(t *testing.T, tr *http3.Transport, addr string) (*http.Response, error) {
	t.Helper()
	client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
	return client.Get("https://" + addr + "/")
}

// TestReloadRotatesHTTP3CertificateWithoutRebind (#100 acceptance criterion:
// "New HTTP/3 handshakes after Publish observe candidate certificate in full
// build") proves the same live rotation reaches HTTP/3, not merely the TCP
// TLS path: the QUIC listener shares the exact same dynamicCertProvider
// object buildListenerEntry installs on the TCP listener, so no HTTP/3-
// specific code is needed — this test is the real-network confirmation of
// that structural sharing.
func TestReloadRotatesHTTP3CertificateWithoutRebind(t *testing.T) {
	dir := t.TempDir()
	certA, keyA := writeSelfSigned(t, dir, "h3-a", "a.example.com")
	certB, keyB := writeSelfSigned(t, dir, "h3-b", "a.example.com")
	addr := freeUDPTCPPort(t)

	withH3 := func(cert, key string) *config.Config {
		c := tlsCfgFor(addr, cert, key, "a.example.com")
		c.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true, AltSvcMaxAge: 86400}
		return c
	}

	initial := withH3(certA, keyA)
	src := &stubSource{}
	src.set(initial, nil)
	factory := func(_ context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
		return map[string]http.Handler{addr: h}, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, func() {}, nil
	}
	srv := New(initial, nil, lifecycle.Fingerprint{}, quietLogger(), factory, src, func(context.Context, *config.Config) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	stopped := make(chan struct{})
	srv.OnInitialGenerationReady = func() { close(ready) }
	reload := make(chan ReloadRequest, 2)
	var runErr error
	go func() {
		runErr = srv.Run(ctx, reload, redact.EmptyState())
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop after cancellation")
		}
	})
	select {
	case <-ready:
	case <-stopped:
		t.Fatalf("server stopped before HTTP/3 listener was ready: %v", runErr)
	case <-time.After(10 * time.Second):
		t.Fatal("server did not finish binding the HTTP/3 listener")
	}

	trA := h3ClientTrusting(t, certA)
	defer func() { _ = trA.Close() }()
	originalActivation := srv.LiveSnapshot().ActivationID
	awaitSample := func(handler, connection uint64) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
			live := srv.LiveSnapshot()
			samples := live.Listeners[addr].ProtocolObservations(live.ActivationID, time.Now())
			for _, sample := range samples {
				if sample.Protocol == "h3" && sample.ActivationID == handler && sample.ConnectionActivation == connection {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("no H3 sample with handler activation %d and connection activation %d: %+v", handler, connection, samples)
			}
		}
	}
	originalClient := &http.Client{Transport: trA, Timeout: 3 * time.Second}
	checkHTTP3FixtureExchange(t, originalClient, addr, "ok", "", 3)
	awaitSample(originalActivation, originalActivation)

	next := withH3(certB, keyB)
	src.set(next, nil)
	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{ID: "rotate-h3", Source: ReloadSourceFileWatch, Result: resultCh}
	if result := <-resultCh; result.Outcome != ReloadAppliedLive {
		t.Fatalf("reload outcome = %+v", result)
	}
	currentActivation := srv.LiveSnapshot().ActivationID
	if currentActivation == originalActivation {
		t.Fatal("certificate rotation did not advance the serving activation")
	}
	// A reused TLS connection only verifies progress on the current handler,
	// not acceptance of a new QUIC connection after publication.
	checkHTTP3FixtureExchange(t, originalClient, addr, "ok", "", 3)
	awaitSample(currentActivation, originalActivation)
	awaitSample(originalActivation, originalActivation)

	// A client that only trusts A must now be refused: the live provider no
	// longer serves A on new handshakes. The listener has been up and serving
	// since before rotation, so this is a deterministic certificate-mismatch
	// rejection, not a "not ready yet" condition — one bounded attempt proves it.
	trAAfter := h3ClientTrusting(t, certA)
	defer func() { _ = trAAfter.Close() }()
	if _, err := getH3Once(t, trAAfter, addr); err == nil {
		t.Fatal("expected a client trusting only the old certificate to fail after rotation")
	} else {
		var unknownAuthority x509.UnknownAuthorityError
		if !errors.As(err, &unknownAuthority) {
			t.Fatalf("old certificate was rejected for an unexpected reason: %v", err)
		}
	}

	// A client trusting B must succeed, over HTTP/3, without any rebind.
	trB := h3ClientTrusting(t, certB)
	defer func() { _ = trB.Close() }()
	respB, err := getH3(t, trB, addr)
	if err != nil {
		select {
		case <-stopped:
			t.Fatalf("server stopped before certificate B request: %v (request: %v)", runErr, err)
		default:
		}
		t.Fatalf("HTTP/3 request against certificate B never succeeded after rotation: %v", err)
	}
	defer func() { _ = respB.Body.Close() }()
	if respB.ProtoMajor != 3 {
		t.Fatalf("proto = %q, want HTTP/3", respB.Proto)
	}
	awaitSample(currentActivation, currentActivation)
}
