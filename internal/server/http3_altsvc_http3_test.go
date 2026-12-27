// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"runtime"
	"slices"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/redact"
	"jul/internal/upstream"
)

// TestH3ConnExitAfterCloseDoesNotFireOnExit proves an intentional Close never
// triggers onExit: acceptLoop's resulting Accept error is expected, not a
// live failure (#161).
func TestH3ConnExitAfterCloseDoesNotFireOnExit(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeSelfSigned(t, dir, "h3-altsvc-exit", "localhost")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("load cert: %v", err)
	}
	tlsConf := &tls.Config{Certificates: []tls.Certificate{cert}}

	h3, err := newStagedHTTP3WithTLS("127.0.0.1:0", tlsConf, http.NotFoundHandler(), nil, discardLogger())
	if err != nil {
		t.Fatalf("newStagedHTTP3WithTLS: %v", err)
	}
	var fired atomicFlag
	h3.SetOnExit(func(error) { fired.set() })
	if err := h3.Activate(); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h3.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Give acceptLoop's goroutine a moment to observe the close and return.
	time.Sleep(50 * time.Millisecond)
	if fired.get() {
		t.Fatal("onExit fired after an intentional Close")
	}
}

func newHTTP3ObservationFixture(t *testing.T, addr string) (cfg *config.Config, tcp *http.Client, cert string) {
	t.Helper()
	cert, key := writeSelfSigned(t, t.TempDir(), "h3-observations", "a.example.com")
	cfg = tlsCfgFor(addr, cert, key, "a.example.com")
	cfg.Servers[0].HTTP3 = &config.HTTP3Config{Enabled: true, AltSvcMaxAge: 120}
	transport := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: certificatePool(t, cert), ServerName: "a.example.com"},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return cfg, &http.Client{Transport: transport, Timeout: 3 * time.Second}, cert
}

func startHTTP3ObservationFixture(t *testing.T, cfg *config.Config, handler http.Handler) (*Server, func()) {
	t.Helper()
	addr := cfg.Servers[0].Listen
	srv := New(cfg, nil, lifecycle.Fingerprint{}, discardLogger(),
		func(context.Context, *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
			return map[string]http.Handler{addr: handler}, 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, nil, nil
		}, nil, nil)
	ready := make(chan struct{})
	srv.OnInitialGenerationReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = srv.Run(ctx, nil, redact.EmptyState())
		close(done)
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("server exited: %v", runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}
	t.Cleanup(stop)
	select {
	case <-ready:
	case <-done:
		t.Fatalf("server exited before publication: %v", runErr)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not publish")
	}
	return srv, stop
}

func http3Marker(marker string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, marker) })
}

func checkHTTP3FixtureExchange(t *testing.T, c *http.Client, addr, marker, altSvc string, major int) {
	t.Helper()
	resp, err := c.Get("https://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	var wantHeaders []string
	if altSvc != "" {
		wantHeaders = []string{altSvc}
	}
	if resp.ProtoMajor != major || !slices.Equal(resp.Header.Values("Alt-Svc"), wantHeaders) || string(body) != marker || err != nil {
		t.Fatalf("wanted HTTP/%d and Alt-Svc %q from %q, got %s %q %q: %v", major, altSvc, marker, resp.Proto, resp.Header.Get("Alt-Svc"), body, err)
	}
}

func assertHTTP3FixtureSamples(t *testing.T, srv *Server, addr string, wantH3 bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		live := srv.LiveSnapshot()
		at := live.Listeners[addr].ProtocolObservations(live.ActivationID, time.Now())
		hasH2, hasH3 := false, false
		for _, ev := range at {
			if ev.ActivationID != live.ActivationID {
				t.Fatalf("unexpected activation: %+v", ev)
			}
			hasH2 = hasH2 || ev.Protocol == "h2"
			hasH3 = hasH3 || ev.Protocol == "h3"
		}
		if hasH2 && hasH3 == wantH3 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing expected TCP and HTTP/3 samples (h3=%t): %+v", wantH3, at)
		}
	}
}

func TestHTTP3OccupiedUDPBindKeepsTCPAndRecoversAfterRestart(t *testing.T) {
	addr := freeUDPTCPPort(t)
	cfg, tcp, cert := newHTTP3ObservationFixture(t, addr)
	conflict, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conflict.Close() }()
	failed, stop := startHTTP3ObservationFixture(t, cfg, http3Marker("tcp-before-restart"))
	state := failed.LiveSnapshot().Listeners[addr].HTTP3State()
	// Winsock can refuse a duplicate bind with access denied instead of address in use.
	bindFailure := state.Failure == HTTP3AddressInUse || runtime.GOOS == "windows" && state.Failure == HTTP3BindFailed
	if !state.Configured || state.Active || !bindFailure || state.AltSvcMode != "clear" || state.FailedAt.IsZero() {
		t.Fatalf("wanted a local bind failure, got %+v", state)
	}
	checkHTTP3FixtureExchange(t, tcp, addr, "tcp-before-restart", "clear", 2)
	assertHTTP3FixtureSamples(t, failed, addr, false)
	stop()
	if err := conflict.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, _ := startHTTP3ObservationFixture(t, cfg, http3Marker("after-bind-recovery"))
	checkHTTP3FixtureExchange(t, tcp, addr, "after-bind-recovery", altSvcHeaderValue(addr, 120), 2)
	h3 := h3ClientTrusting(t, cert)
	defer func() { _ = h3.Close() }()
	checkHTTP3FixtureExchange(t, &http.Client{Transport: h3, Timeout: 5 * time.Second}, addr, "after-bind-recovery", "", 3)
	assertHTTP3FixtureSamples(t, recovered, addr, true)
}

func TestHTTP3SocketLossClearsAdvertisementAndRecoversAfterRestart(t *testing.T) {
	addr := freeUDPTCPPort(t)
	cfg, tcp, cert := newHTTP3ObservationFixture(t, addr)
	initial, stop := startHTTP3ObservationFixture(t, cfg, http3Marker("initial"))
	h3 := h3ClientTrusting(t, cert)
	defer func() { _ = h3.Close() }()
	checkHTTP3FixtureExchange(t, tcp, addr, "initial", altSvcHeaderValue(addr, 120), 2)
	checkHTTP3FixtureExchange(t, &http.Client{Transport: h3, Timeout: 5 * time.Second}, addr, "initial", "", 3)
	assertHTTP3FixtureSamples(t, initial, addr, true)

	live := initial.LiveSnapshot()
	udp := live.Listeners[addr].quic.(*h3Conn).udp
	if err := udp.Close(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		bound := initial.LiveSnapshot().Listeners[addr]
		state := bound.HTTP3State()
		if state.Failure != "" {
			if state.Failure != HTTP3AcceptLoopFailed || state.Active || state.AltSvcMode != "clear" {
				t.Fatalf("wanted loss of the installed accept loop, got %+v", state)
			}
			// HTTP3State reads the live Alt-Svc state. If it changed after
			// LiveSnapshot copied H3Degraded, the next snapshot must catch up.
			if bound.H3Degraded {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("closing the real socket did not show a degraded QUIC listener: degraded=%t state=%+v", bound.H3Degraded, state)
		}
	}
	checkHTTP3FixtureExchange(t, tcp, addr, "initial", "clear", 2)
	stop()

	recovered, _ := startHTTP3ObservationFixture(t, cfg, http3Marker("after-accept-recovery"))
	fresh := h3ClientTrusting(t, cert)
	defer func() { _ = fresh.Close() }()
	checkHTTP3FixtureExchange(t, &http.Client{Transport: fresh, Timeout: 5 * time.Second}, addr, "after-accept-recovery", "", 3)
	checkHTTP3FixtureExchange(t, tcp, addr, "after-accept-recovery", altSvcHeaderValue(addr, 120), 2)
	assertHTTP3FixtureSamples(t, recovered, addr, true)
}

func TestHTTP3SocketLossWhileQUICAdmissionWaits(t *testing.T) {
	addr := freeUDPTCPPort(t)
	cfg, tcp, cert := newHTTP3ObservationFixture(t, addr)
	cfg.RateLimit.Enabled = true
	cfg.RateLimit.MaxConns = 1
	entered, release := make(chan struct{}), make(chan struct{})
	initial, stop := startHTTP3ObservationFixture(t, cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			close(entered)
			<-release
			return
		}
		http3Marker("tcp-control").ServeHTTP(w, r)
	}))
	defer stop()
	defer close(release)
	connect := func(path string) <-chan error {
		tr := h3ClientTrusting(t, cert)
		t.Cleanup(func() { _ = tr.Close() })
		done := make(chan error, 1)
		go func() {
			resp, err := (&http.Client{Transport: tr, Timeout: 8 * time.Second}).Get("https://" + addr + path)
			if resp != nil {
				_ = resp.Body.Close()
			}
			done <- err
		}()
		return done
	}
	active := connect("/hold")
	select {
	case <-entered:
	case err := <-active:
		t.Fatalf("held stream ended before it entered the handler: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("held stream did not enter the handler")
	}
	queued := connect("/queued")
	bound := initial.LiveSnapshot().Listeners[addr]
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		if gate, ok := bound.QUICAdmission(); ok && gate.Waiting == 1 && gate.Active == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("new QUIC connection did not queue behind the active stream")
		}
	}
	if err := bound.quic.(*h3Conn).udp.Close(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		if state := bound.HTTP3State(); state.Failure == HTTP3AcceptLoopFailed && state.AltSvcMode == "clear" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("QUIC failure remained hidden by admission wait")
		}
	}
	select {
	case err := <-queued:
		if err == nil {
			t.Fatal("queued client served despite transport loss")
		}
	case <-time.After(9 * time.Second):
		t.Fatal("queued client did not terminate")
	}
	checkHTTP3FixtureExchange(t, tcp, addr, "tcp-control", "clear", 2)
}
