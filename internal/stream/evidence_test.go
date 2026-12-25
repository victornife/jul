// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build stream

package stream

import (
	"io"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/streamevidence"
)

func TestNativeL4PublicationFailureKeepsPreviousInventory(t *testing.T) {
	s := newTestServer(t, Hooks{})
	origin, stop := tcpEcho(t)
	defer stop()
	addr := freeTCPAddr(t)
	cfg := config.StreamServer{Listen: addr, Protocol: "tcp", ProxyPass: origin}
	if err := s.ReloadForPublication([]config.StreamServer{cfg}, nil, 10); err != nil {
		t.Fatal(err)
	}
	original := s.ReadEvidence(streamevidence.Scope{})
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	cfg.Listen = occupied.Addr().String()
	if err := s.ReloadForPublication([]config.StreamServer{cfg}, nil, 11); err == nil {
		t.Fatal("occupied replacement listener unexpectedly bound")
	}
	failed := s.ReadEvidence(streamevidence.Scope{})
	if !failed.Publication.Failed || failed.Publication.AttemptedUnder != 11 || failed.Publication.InstalledUnder != 10 ||
		failed.Activation != original.Activation || len(failed.Installed) != 1 || failed.Installed[0].Listen != addr {
		t.Fatalf("failed bind misrepresented the prior owner: %+v", failed)
	}
	if release := s.TryPinEvidencePublication(original.Publication.Revision); release != nil {
		release()
		t.Fatal("superseded owner snapshot was pinned")
	}
	s.RelateEvidencePublication(11, 12)
	if p := s.ReadEvidence(streamevidence.Scope{}).Publication; !p.Failed || p.AttemptedUnder != 12 || p.InstalledUnder != 10 {
		t.Fatalf("an HTTP-only publication cleared the L4 failure: %+v", p)
	}
}

func TestNativeTCPOldRouteDoesNotClaimNewAdmissionPolicy(t *testing.T) {
	addr := freeTCPAddr(t)
	origin, stop := tcpEcho(t)
	defer stop()
	s := newTestServer(t, Hooks{})
	cfg := []config.StreamServer{{Listen: addr, Protocol: "tcp", ProxyPass: "named", SNIRoutes: map[string]string{"fixture.test": "named"}}}
	pool := config.UpstreamConfig{Name: "named", Servers: []config.UpstreamServer{{Address: origin}}}
	reload := func() {
		t.Helper()
		if err := s.Reload(cfg, map[string]config.UpstreamConfig{"named": pool}); err != nil {
			t.Fatal(err)
		}
	}
	reload()
	dial := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		return c
	}
	held := dial()
	payload := []byte("plain controlled input")
	if _, err := held.Write(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(held, make([]byte, len(payload))); err != nil {
		t.Fatal(err)
	}
	waiting := dial() // accept under old route; wait before releasing the inspector
	scope := streamevidence.Scope{Listen: addr}
	old := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Stage == "local_inspection" })
	pool.Resilience = &config.ResilienceConfig{MaxActiveRequests: 1}
	reload()
	if _, err := waiting.Write(payload); err != nil {
		t.Fatal(err)
	}
	got := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Outcome == "admission_refused" })
	if !got.DecisionUncertain || got.Activation != old.Activation || got.Dispatched {
		t.Fatalf("new admission under old route was stamped as exact policy: %+v", got)
	}
	_ = held.Close()
}

func TestNativeTCPFallbackFailureIsNotTerminal(t *testing.T) {
	first := freeTCPAddr(t)
	second, stop := tcpEcho(t)
	defer stop()
	observedFailure, proceed := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(proceed) })
	s := newTestServer(t, Hooks{OnDialFailure: func(_, _ string) {
		close(observedFailure)
		<-proceed
	}})
	defer unblock()
	addr := freeTCPAddr(t)
	ups := config.UpstreamConfig{Name: "fallback", Strategy: "round_robin", Servers: []config.UpstreamServer{
		{Address: first}, {Address: second},
	}}
	if err := s.Reload([]config.StreamServer{{Listen: addr, Protocol: "tcp", ProxyPass: ups.Name}},
		map[string]config.UpstreamConfig{ups.Name: ups}); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case <-observedFailure:
	case <-time.After(2 * time.Second):
		t.Fatal("first loopback attempt did not refuse")
	}
	scope := streamevidence.Scope{Listen: addr}
	inFlight := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.DialFailures == 1 })
	if inFlight.Outcome != "" || inFlight.LastDialFailure == "" || !inFlight.Ended.IsZero() {
		t.Fatalf("one failed attempt claimed the connection had failed: %+v", inFlight)
	}
	unblock()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write([]byte("fallback")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "fallback" {
		t.Fatalf("healthy fallback did not relay: %q / %v", buf, err)
	}
	active := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Stage == "relay" && r.Down == 8 })
	if active.Outcome != "" || active.DialAttempts != 2 || active.DialFailures != 1 || active.LastDialFailure != inFlight.LastDialFailure {
		t.Fatalf("successful fallback lost prior attempt provenance: %+v", active)
	}
}

func awaitStreamRecord(t *testing.T, s *Server, scope streamevidence.Scope, pred func(streamevidence.Record) bool) streamevidence.Record {
	t.Helper()
	var selected streamevidence.Record
	if !eventually(func() bool {
		for _, r := range s.ReadEvidence(scope).Records {
			if pred(r) {
				selected = r
				return true
			}
		}
		return false
	}) {
		t.Fatalf("missing native L4 result: %+v", s.ReadEvidence(scope))
	}
	return selected
}

func TestNativeTCPEvidenceRefusalDialAndRecovery(t *testing.T) {
	host, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	var origins atomic.Int64
	startOrigin := func(ln net.Listener) {
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				origins.Add(1)
				go func() {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}()
			}
		}()
	}
	startOrigin(host)
	hostAddr := host.Addr().String()
	s := newTestServer(t, Hooks{})
	front := freeTCPAddr(t)
	control := freeTCPAddr(t)
	const poolName = "_stream:edge"
	routes := []config.StreamServer{
		{Listen: front, Protocol: "tcp", ProxyPass: poolName, IdleTimeout: config.Duration(450 * time.Millisecond)},
		{Listen: control, Protocol: "tcp", ProxyPass: hostAddr},
	}
	ups := map[string]config.UpstreamConfig{poolName: {
		Name: poolName, MaxFails: 1, FailTimeout: config.Duration(50 * time.Millisecond),
		Servers:    []config.UpstreamServer{{Address: hostAddr}},
		Resilience: &config.ResilienceConfig{MaxActiveRequests: 1},
	}}
	if err := s.Reload(routes, ups); err != nil {
		t.Fatal(err)
	}
	lookup := streamevidence.Scope{Protocol: "tcp", Listen: front, Pool: poolName}
	if got := s.ReadEvidence(lookup); len(got.Installed) != 1 || got.Installed[0].Pool != poolName ||
		!got.Installed[0].PoolStateKnown || got.Installed[0].PoolCap != 1 {
		t.Fatalf("named pool missing from filtered inventory: %+v", got.Installed)
	}
	dial := func(a string) *net.TCPConn {
		t.Helper()
		c, err := net.DialTimeout("tcp", a, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		t.Cleanup(func() { _ = c.Close() })
		return c.(*net.TCPConn)
	}
	checkEcho := func(c net.Conn) {
		t.Helper()
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 4)
		if _, err := io.ReadFull(c, got); err != nil || string(got) != "ping" {
			t.Fatalf("relay = %q, %v", got, err)
		}
	}
	awaitClosed := func(c net.Conn) {
		t.Helper()
		if _, err := c.Read(make([]byte, 1)); err == nil || isTimeout(err) {
			t.Fatalf("local owner did not close connection: %v", err)
		}
	}
	held := dial(front)
	checkEcho(held)
	idle := awaitStreamRecord(t, s, lookup, func(r streamevidence.Record) bool {
		return r.Ended.IsZero() && r.Stage == "relay" && r.Up == 4 && r.Down == 4
	})
	if idle.Selection != "default" || idle.DialAttempts != 1 {
		t.Fatalf("not attributed to selected route: %+v", idle)
	}
	rejected := dial(front)
	awaitClosed(rejected)
	refusal := awaitStreamRecord(t, s, lookup, func(r streamevidence.Record) bool { return r.Outcome == "admission_refused" })
	if refusal.Dispatched || refusal.DialAttempts != 0 || refusal.Stage != "upstream_admission" || origins.Load() != 1 {
		t.Fatalf("admission refusal reached backend: %+v, accepted=%d", refusal, origins.Load())
	}
	_ = held.CloseWrite()
	awaitClosed(held)
	half := awaitStreamRecord(t, s, lookup, func(r streamevidence.Record) bool { return r.Outcome == "peer_read_eof" })
	if half.Reason != "client_to_backend" || half.Up != 4 {
		t.Fatalf("half-close observation mismatch: %+v", half)
	}
	next := dial(front)
	checkEcho(next)
	checkEcho(dial(control))
	literal := awaitStreamRecord(t, s, streamevidence.Scope{Listen: control}, func(r streamevidence.Record) bool { return r.Stage == "relay" })
	if literal.Pool != "" {
		t.Fatalf("literal target leaked a synthesized pool name: %+v", literal)
	}
	awaitClosed(next)
	awaitStreamRecord(t, s, lookup, func(r streamevidence.Record) bool { return r.Outcome == "local_read_idle_timeout" })
	if got := s.ReadEvidence(streamevidence.Scope{Listen: control}); len(got.Installed) != 1 || got.Installed[0].Route == half.Route {
		t.Fatalf("TCP listener scope not isolated: %+v", got)
	}

	_ = host.Close() // Hold no listening socket; Jul's next admitted dial must fail.
	unavailable := dial(front)
	awaitClosed(unavailable)
	dialFailure := awaitStreamRecord(t, s, lookup, func(r streamevidence.Record) bool { return r.Outcome == "backend_dial_failed" })
	if dialFailure.DialAttempts != 1 || dialFailure.DialFailures != 1 || !dialFailure.Dispatched ||
		dialFailure.Stage != "backend_dial" || dialFailure.Reason == "" || origins.Load() != 3 {
		t.Fatalf("dial failure not attributed: %+v, accepted=%d", dialFailure, origins.Load())
	}
	reopened, err := net.Listen("tcp", hostAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	startOrigin(reopened)
	time.Sleep(60 * time.Millisecond) // configured failure cooldown
	checkEcho(dial(front))
	checkEcho(dial(control))
	if origins.Load() != 5 {
		t.Fatalf("separate recovery and control did not reach origin: %d", origins.Load())
	}
}

func TestNativeUDPIdleReclamation(t *testing.T) {
	origin, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	s := newTestServer(t, Hooks{})
	addr := freeUDPAddr(t)
	const idle = 700 * time.Millisecond
	if err := s.Reload([]config.StreamServer{
		{Listen: addr, Protocol: "udp", ProxyPass: origin.LocalAddr().String(), MaxUDPSessions: 1, IdleTimeout: config.Duration(idle)},
	}, nil); err != nil {
		t.Fatal(err)
	}
	dial := func() net.Conn {
		t.Helper()
		c, err := net.Dial("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	send := func(c net.Conn, marker string) time.Time {
		t.Helper()
		at := time.Now()
		if _, err := c.Write([]byte(marker)); err != nil {
			t.Fatal(err)
		}
		_ = origin.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 20)
		n, _, err := origin.ReadFrom(b)
		if err != nil || string(b[:n]) != marker {
			t.Fatalf("origin read %q, want %q: %v", b[:n], marker, err)
		}
		return at
	}
	first := dial()
	send(first, "initial")
	time.Sleep(idle / 3)
	reused := send(first, "still-active")
	// One-way traffic updated lastSeen without waking the backend reader.
	// At the first sweep the session was active; arrive after its new idle
	// age, but before the next sweep, so cap admission reclaims it.
	time.Sleep(time.Until(reused.Add(idle + idle/6)))
	send(dial(), "via-reclamation")
	scope := streamevidence.Scope{Protocol: "udp", Listen: addr}
	got := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Outcome == "idle_session_reclaimed" })
	if got.Reused != 1 || got.Up != 2 || got.Down != 0 {
		t.Fatalf("reclaimed the wrong session: %+v", got)
	}
}

func TestNativeUDPRemovalClaimsConcurrentRelayTeardown(t *testing.T) {
	origin, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	var occupancy atomic.Int64
	s := newTestServer(t, Hooks{OnConnDelta: func(_ string, delta int64) { occupancy.Add(delta) }})
	addr := freeUDPAddr(t)
	if err := s.Reload([]config.StreamServer{{Listen: addr, Protocol: "udp", ProxyPass: origin.LocalAddr().String()}}, nil); err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.Write([]byte("trigger")); err != nil {
		t.Fatal(err)
	}
	_ = origin.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 8)
	n, peer, err := origin.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "trigger" || occupancy.Load() != 1 {
		t.Fatalf("missing independent relay setup: %q / %v occupancy=%d", buf[:n], err, occupancy.Load())
	}
	running, repliesDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(repliesDone)
		for i := 0; i < 128; i++ {
			_, _ = origin.WriteTo([]byte("reply"), peer)
			if i == 0 {
				close(running)
			}
		}
	}()
	<-running
	if err := s.Reload(nil, nil); err != nil {
		t.Fatal(err)
	}
	<-repliesDone
	if !eventually(func() bool { return occupancy.Load() == 0 }) {
		t.Fatalf("cleanup did not release the session once: %d", occupancy.Load())
	}
	out := s.ReadEvidence(streamevidence.Scope{Listen: addr})
	if len(out.Installed) != 0 || len(out.Records) != 2 {
		t.Fatalf("expected one removal and one terminal relay observation: %+v", out)
	}
	for _, record := range out.Records {
		if record.Outcome != "listener_stopped" || record.Ended.IsZero() {
			t.Fatalf("teardown caused a spurious datagram error: %+v", record)
		}
	}
}

func TestNativeUDPBackendRelayFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux loopback ICMP delivery to a connected UDP socket")
	}
	addr, backend := freeUDPAddr(t), freeUDPAddr(t)
	s := newTestServer(t, Hooks{})
	if err := s.Reload([]config.StreamServer{{Listen: addr, Protocol: "udp", ProxyPass: backend}}, nil); err != nil {
		t.Fatal(err)
	}
	first, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_, _ = first.Write([]byte("trigger-local-closed-port"))
	got := awaitStreamRecord(t, s, streamevidence.Scope{Protocol: "udp", Listen: addr}, func(r streamevidence.Record) bool {
		return r.Outcome == "backend_datagram_read_failed"
	})
	if !got.Dispatched || got.Down != 0 {
		t.Fatalf("failure conferred peer delivery: %+v", got)
	}
	origin, err := net.ListenPacket("udp", backend)
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	second, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	_, _ = second.Write([]byte("recovered"))
	_ = origin.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 16)
	n, peer, err := origin.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "recovered" {
		t.Fatalf("recovery never reached the UDP origin: %q / %v", buf[:n], err)
	}
	_, _ = origin.WriteTo(buf[:n], peer)
	_ = second.SetReadDeadline(time.Now().Add(time.Second))
	if n, err = second.Read(buf); err != nil || string(buf[:n]) != "recovered" {
		t.Fatalf("origin response missing: %q / %v", buf[:n], err)
	}
}

func TestNativeUDPEvidenceListenerCapReuseAndExpiry(t *testing.T) {
	origin, stop := udpEcho(t)
	defer stop()
	s := newTestServer(t, Hooks{})
	addr, control := freeUDPAddr(t), freeUDPAddr(t)
	const poolName = "_stream:edge"
	if err := s.Reload([]config.StreamServer{
		{Listen: addr, Protocol: "udp", ProxyPass: poolName, MaxUDPSessions: 1, IdleTimeout: config.Duration(350 * time.Millisecond)},
		{Listen: control, Protocol: "udp", ProxyPass: origin, MaxUDPSessions: 1},
	}, map[string]config.UpstreamConfig{poolName: {Name: poolName, Servers: []config.UpstreamServer{{Address: origin}}}}); err != nil {
		t.Fatal(err)
	}
	dial := func(addr string) net.Conn {
		c, err := net.Dial("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	send := func(c net.Conn, want string, ok bool) {
		t.Helper()
		_ = c.SetDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err := c.Write([]byte(want)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 20)
		n, err := c.Read(buf)
		if ok && (err != nil || string(buf[:n]) != want) || !ok && !isTimeout(err) {
			t.Fatalf("UDP %q read %q, %v", want, buf[:n], err)
		}
	}
	first, other := dial(addr), dial(addr)
	send(first, "create", true)
	send(first, "reuse", true)
	scope := streamevidence.Scope{Protocol: "udp", Listen: addr, Pool: poolName}
	session := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool {
		return r.Stage == "session_installed" && r.Reused == 1 && r.Up == 2 && r.Down == 2
	})
	send(other, "at-cap", false)
	drop := awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Outcome == "datagram_dropped_at_active_cap" })
	if drop.Dispatched || drop.Route != session.Route {
		t.Fatalf("UDP cap drop misattributed: %+v", drop)
	}
	send(dial(control), "healthy-control", true)
	awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Outcome == "idle_session_expired" })
	send(other, "recovered", true)
	if obs := s.ReadEvidence(streamevidence.Scope{Listen: control}); len(obs.Records) != 1 || obs.Records[0].Route == session.Route {
		t.Fatalf("UDP scopes not isolated: %+v", obs)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed := s.ReadEvidence(scope)
	for _, r := range closed.Records {
		if r.Ended.IsZero() {
			t.Fatalf("session still retained as active after listener shutdown: %+v", r)
		}
	}
	if len(closed.Installed) != 0 || len(closed.Records) == 0 || closed.ActiveOmitted != 0 {
		t.Fatalf("shutdown did not remove native session occupancy: %+v", closed)
	}
	awaitStreamRecord(t, s, scope, func(r streamevidence.Record) bool { return r.Outcome == "listener_stopped" })
}
