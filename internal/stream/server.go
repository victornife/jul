// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build stream

package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/logthrottle"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

// Compiled reports whether this binary includes L4 stream-proxy support. It is
// true in builds with the "stream" tag.
const Compiled = true

// Server runs the L4 (TCP/UDP) reverse-proxy listeners declared by [[stream]]
// blocks. It is created once by the composition root and persists across
// reloads; Reload diffs the desired listener set against the running one,
// binding added listeners, stopping removed ones, and atomically swapping the
// route of listeners whose address is unchanged so in-flight connections are
// never dropped.
type Server struct {
	log   *slog.Logger
	hooks Hooks

	// reg owns L4 pool lifecycle: reuse across reload, discovery refresh and
	// retirement. It is a second Registry instance, not the HTTP one, on purpose.
	// Registry.Begin/Commit is a single global staging transaction driven by the
	// handler factory under one mutex, while stream reload is a separate fan-in,
	// so sharing it would mean restructuring the apply transaction — the most
	// safety-critical code in the repository — for no gain in fidelity: an
	// upstream referenced by both an HTTP location and a stream route already had
	// two independent pools.
	reg *upstream.Registry

	// ctx is cancelled by Close. It bounds registry lookups and, because a TCP
	// connection has no request context, the admission wait of a connection
	// parked behind a full pool.
	ctx    context.Context
	cancel context.CancelFunc
	dialer net.Dialer

	mu            sync.RWMutex
	listeners     map[string]*listener // keyed by "proto|addr"
	evidence      *streamevidence.Store
	activation    uint64
	publication   streamevidence.Publication
	decisionEpoch atomic.Uint64

	// retiring tracks drains of listeners removed by Reload. They run off the
	// reload path so a long-lived session cannot stall the reload coordinator;
	// Close waits for them.
	retiring sync.WaitGroup
	// closing is closed when Close begins; it starts every drain's
	// shutdownDrainGrace bound.
	closing          chan struct{}
	closeOnce        sync.Once
	shutdownDeadline time.Time // immutable once closing is closed
}

// shutdownDrainGrace bounds how long Close lets established TCP sessions keep
// relaying before closing them, so process shutdown cannot wedge on a
// long-lived session. It is a variable so tests can shorten it.
var shutdownDrainGrace = 30 * time.Second

// NewServer builds a stream Server. The returned server holds no listeners
// until Reload is called.
func NewServer(opts Options) *Server {
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		log:       log,
		hooks:     opts.Hooks,
		ctx:       ctx,
		cancel:    cancel,
		reg:       upstream.NewRegistry(upstream.RegistryOptions{Logger: log, OnAffinityKey: opts.Hooks.OnAffinityKey}),
		listeners: map[string]*listener{},
		evidence:  streamevidence.New(),
		closing:   make(chan struct{}),
	}
}

func (s *Server) connDelta(proto string, d int64) {
	if s.hooks.OnConnDelta != nil {
		s.hooks.OnConnDelta(proto, d)
	}
}

func (s *Server) addBytes(proto, dir string, n int64) {
	if s.hooks.OnBytes != nil && n > 0 {
		s.hooks.OnBytes(proto, dir, n)
	}
}

func (s *Server) udpEvicted(reason string) {
	if s.hooks.OnUDPSessionEvicted != nil {
		s.hooks.OnUDPSessionEvicted(reason)
	}
}

func (s *Server) udpRejected() {
	if s.hooks.OnUDPSessionRejected != nil {
		s.hooks.OnUDPSessionRejected()
	}
}

func (s *Server) dialFailure(proto, reason string) {
	if s.hooks.OnDialFailure != nil {
		s.hooks.OnDialFailure(proto, reason)
	}
}

// route is the immutable forwarding decision for a listener: the default and
// SNI-keyed backend pools plus the per-connection options. A reload publishes a
// new route via the listener's atomic pointer; existing connections keep the
// route they started with.
type route struct {
	activation     uint64
	proto          string
	defaultPool    poolBinding            // proxy_pass target; may be unset
	sniPools       map[string]poolBinding // SNI host -> pool, incl "*" catch-all
	sniSelectorIDs map[string]string
	alpnRoutes     []alpnRoute
	selectors      []selectorEvidence
	defaultID      string
	proxyIn        bool
	proxyOut       bool
	trustedProxies *clientaddr.Policy // peers permitted to assert an inbound PROXY source
	connectTimeout time.Duration
	idleTimeout    time.Duration
	maxUDPSessions int
}

// listener owns one bound socket and serves it until closed. Its route is
// swapped atomically on reload.
type listener struct {
	server  *Server
	key     string
	proto   string
	addr    string
	id      string
	started atomic.Bool
	stopped atomic.Bool
	tcpLn   net.Listener
	udpLn   *net.UDPConn
	route   atomic.Pointer[route]
	wg      sync.WaitGroup

	// proxyLog throttles the PROXY-protocol diagnostics, whose rate is chosen
	// by whoever connects. It outlives a route swap, so a reload cannot be used
	// to reset it.
	proxyLog logthrottle.Limiter

	// routeLog throttles the unmatched-route diagnostic. It is separate from
	// proxyLog so a peer provoking one condition cannot mask the other.
	routeLog logthrottle.Limiter

	udpMu       sync.Mutex
	udpSessions map[string]*udpSession
	udpPending  map[string]*udpPending

	// tcpConns includes both socket halves of each admitted relay. Guarded by
	// udpMu until the backend is attached; shutdown can win before attachment.
	tcpConns  map[net.Conn]*tcpFlow
	tcpForced bool
}

// Reload applies the desired stream configuration transactionally: all routes
// and pools are built and all new listeners are bound before any running state
// is mutated, so a failure (bad target, address in use) leaves the currently
// serving configuration untouched.
func (s *Server) Reload(streams []config.StreamServer, upstreams map[string]config.UpstreamConfig) error {
	return s.ReloadForPublication(streams, upstreams, 0)
}

func (s *Server) ReloadForPublication(streams []config.StreamServer, upstreams map[string]config.UpstreamConfig, serving uint64) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		s.publication.Revision++
		s.publication.AttemptedUnder = serving
		s.publication.Failed = err != nil
		if err == nil {
			s.publication.InstalledUnder = serving
		}
	}()

	// The registry stages every pool this reload wants and only promotes them at
	// Commit, so an aborted build leaves the running pools — and their in-flight
	// accounting — untouched. This is its own transaction, disjoint from the HTTP
	// apply path.
	s.reg.Begin()
	committed := false
	defer func() {
		if !committed {
			s.reg.Abort()
		}
	}()

	// Phase 1: build every route. On any error, close all pools built so far.
	want := make(map[string]*route, len(streams))
	var built []*route
	for i := range streams {
		st := streams[i]
		proto := normProto(st.Protocol)
		key := proto + "|" + st.Listen
		if _, dup := want[key]; dup {
			closeRoutes(built)
			return fmt.Errorf("stream: duplicate %s listener %q", proto, st.Listen)
		}
		r, err := s.buildRoute(st, upstreams)
		if err != nil {
			closeRoutes(built)
			return err
		}
		built = append(built, r)
		want[key] = r
	}

	// Phase 1b: bind listeners that are newly added. Roll back on error.
	//
	// TCP and UDP occupy independent port namespaces on every supported platform
	// (Linux hashes them in separate tables, and Windows likewise permits a UDP
	// bind while TCP holds the same port), so a protocol switch can bind the new
	// socket while the old one still serves. Binding before retiring anything is
	// what makes the switch atomic: a failed bind leaves the running
	// configuration untouched.
	var newlyBound []*listener
	nextActivation := s.activation + 1
	for _, r := range want {
		r.activation = nextActivation
	}
	for key, r := range want {
		if _, exists := s.listeners[key]; exists {
			continue
		}
		l, err := s.bindListener(key, r)
		if err != nil {
			for _, nl := range newlyBound {
				nl.shutdown()
			}
			closeRoutes(built)
			return err
		}
		newlyBound = append(newlyBound, l)
	}

	// Phase 2: commit. Promote the staged pools — which retires the ones no
	// route still wants — then swap routes on surviving listeners, start newly
	// bound ones, and stop listeners no longer desired.
	s.decisionEpoch.Store(2*nextActivation - 1)
	s.reg.Commit()
	committed = true
	s.activation = nextActivation
	for key, r := range want {
		if l, exists := s.listeners[key]; exists {
			l.route.Store(r)
		}
	}
	s.decisionEpoch.Store(2 * nextActivation)
	for _, l := range newlyBound {
		s.listeners[l.key] = l
		l.start()
		s.log.Info("stream: listening", "proto", l.proto, "addr", l.addr)
	}
	for key, l := range s.listeners {
		if _, kept := want[key]; !kept {
			delete(s.listeners, key)
			l.stopAccepting()
			s.retiring.Add(1)
			go func(l *listener) {
				defer s.retiring.Done()
				l.drain()
			}(l)
			s.log.Info("stream: stopped listener", "proto", l.proto, "addr", l.addr)
		}
	}
	// Health checkers and discovery refreshers for freshly built pools start
	// only after the routes that use them are live.
	s.reg.Activate()
	return nil
}

// PreflightBuild validates that the desired stream configuration can be built
// without binding any socket or mutating the running listeners. It runs the
// same Phase 1 as Reload — building every route and rejecting duplicate
// listener keys — then closes the throwaway routes. A nil return means a
// subsequent Reload cannot be rejected for configuration reasons; only a socket
// bind can still fail, and Reload performs that under the lock without touching
// the live set until it succeeds. PreflightBuild does not take s.mu because it
// neither reads nor writes the live listener set.
func (s *Server) PreflightBuild(_ context.Context, streams []config.StreamServer, upstreams map[string]config.UpstreamConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Building a route now stages pools, so preflight runs inside a transaction
	// it always aborts: it must answer "could this be built?" without touching a
	// live pool or its in-flight accounting.
	s.reg.Begin()
	defer s.reg.Abort()

	seen := make(map[string]struct{}, len(streams))
	for i := range streams {
		st := streams[i]
		proto := normProto(st.Protocol)
		key := proto + "|" + st.Listen
		if _, dup := seen[key]; dup {
			return fmt.Errorf("stream: duplicate %s listener %q", proto, st.Listen)
		}
		seen[key] = struct{}{}
		if _, err := s.buildRoute(st, upstreams); err != nil {
			return err
		}
	}
	return nil
}

// PreflightListeners probes that every NEWLY introduced stream listen address
// in next — one whose proto|addr key is not already present in old — can be
// bound, then immediately releases it. It mirrors the HTTP
// server.PreflightListeners gate: PreflightBuild proves a [[stream]] block's
// routes build but deliberately does not bind, so without this an apply that
// adds an unbindable port (already in use, privileged, or invalid) would be
// recorded as applied while the asynchronous Reload's bind fails and surfaces
// only in the Overview StreamStatus. Probing here lets the apply be rejected
// before the config is written. It does not touch the running listener set;
// the subsequent Reload performs the authoritative bind under the lock and
// rolls back on failure. A probe-then-bind race is possible but matches the
// established HTTP gate's semantics.
func (s *Server) PreflightListeners(_ context.Context, boundKeys map[string]struct{}, next []config.StreamServer) error {
	probed := make(map[string]struct{}, len(next))
	for i := range next {
		proto := normProto(next[i].Protocol)
		key := proto + "|" + next[i].Listen
		if _, bound := boundKeys[key]; bound {
			continue
		}
		if _, dup := probed[key]; dup {
			continue
		}
		probed[key] = struct{}{}
		if proto == "udp" {
			pc, err := net.ListenPacket("udp", next[i].Listen)
			if err != nil {
				return fmt.Errorf("stream listen address %s (udp): %w", next[i].Listen, err)
			}
			_ = pc.Close()
			continue
		}
		ln, err := ListenTCPWithReuse(next[i].Listen)
		if err != nil {
			return fmt.Errorf("stream: listen tcp %s: %w", next[i].Listen, err)
		}
		_ = ln.Close()
	}
	return nil
}

// BoundKeys returns a snapshot of the currently bound stream listener keys
// ("proto|addr") used by preflight to decide which stream addresses are new
// and which are already held by the running server (R9-04, R9-13).
func (s *Server) BoundKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.listeners))
	for k := range s.listeners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Close stops every listener and releases all sockets. Established TCP
// sessions, including those of listeners already removed by Reload, get
// shutdownDrainGrace to finish before they are closed.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.shutdownDeadline = time.Now().Add(shutdownDrainGrace)
		close(s.closing)
	})
	// Wake connections parked on admission or waiting for a backend dial.
	s.cancel()
	s.mu.Lock()
	s.publication = streamevidence.Publication{Revision: s.publication.Revision + 1}
	ls := s.listeners
	s.listeners = map[string]*listener{}
	s.mu.Unlock()
	for _, l := range ls {
		l.stopAccepting()
	}
	for _, l := range ls {
		l.drain()
	}
	s.retiring.Wait()
	// After the listeners are down, stop the pools' own workers.
	s.reg.CloseAll()
	return nil
}

// buildRoute resolves a stream block into a route, building its backend pools.
func (s *Server) buildRoute(st config.StreamServer, upstreams map[string]config.UpstreamConfig) (*route, error) {
	if err := config.ValidateStreamALPNRoutes(st.ALPNRoutes); err != nil {
		return nil, err
	}
	if len(st.ALPNRoutes) > 0 && normProto(st.Protocol) != "tcp" {
		return nil, fmt.Errorf("stream: alpn_routes requires tcp")
	}
	r := &route{
		proto:          normProto(st.Protocol),
		connectTimeout: st.ConnectTimeout.Std(),
		idleTimeout:    st.IdleTimeout.Std(),
		maxUDPSessions: st.MaxUDPSessions,
	}
	if r.connectTimeout <= 0 {
		r.connectTimeout = 10 * time.Second
	}
	if r.idleTimeout <= 0 {
		r.idleTimeout = 5 * time.Minute
	}
	if r.maxUDPSessions <= 0 {
		r.maxUDPSessions = 10000
	}
	switch strings.ToLower(strings.TrimSpace(st.ProxyProtocol)) {
	case "in":
		r.proxyIn = true
	case "out":
		r.proxyOut = true
	case "both":
		r.proxyIn, r.proxyOut = true, true
	}
	if r.proxyIn {
		// Empty, non-nil header list: L4 shares the trust set and its parser with
		// the HTTP boundary, but never reads an HTTP forwarding header.
		policy, err := clientaddr.NewPolicy(st.TrustedProxies, []string{}, 0)
		if err != nil {
			return nil, err
		}
		r.trustedProxies = policy
	}

	if strings.TrimSpace(st.ProxyPass) != "" {
		p, err := s.pool(st.ProxyPass, r.proto, upstreams)
		if err != nil {
			return nil, err
		}
		r.defaultPool = p
	}
	if len(st.SNIRoutes) > 0 {
		r.sniPools = make(map[string]poolBinding, len(st.SNIRoutes))
		r.sniSelectorIDs = make(map[string]string, len(st.SNIRoutes))
		for host, target := range st.SNIRoutes {
			p, err := s.pool(target, r.proto, upstreams)
			if err != nil {
				return nil, err
			}
			r.sniPools[strings.ToLower(host)] = p
		}
	}
	for i, rule := range st.ALPNRoutes {
		target := strings.TrimSpace(rule.ProxyPass)
		if _, named := upstreams[target]; !named {
			if _, _, err := net.SplitHostPort(target); err != nil {
				return nil, fmt.Errorf("stream: alpn_routes[%d].proxy_pass: unknown upstream or invalid host:port: %w", i, err)
			}
		}
		p, err := s.pool(target, r.proto, upstreams)
		if err != nil {
			return nil, err
		}
		protocols := make(map[string]struct{}, len(rule.Protocols))
		for _, protocol := range rule.Protocols {
			protocols[protocol] = struct{}{}
		}
		r.alpnRoutes = append(r.alpnRoutes, alpnRoute{serverName: strings.ToLower(rule.ServerName), protocols: protocols, pool: p})
	}
	r.compileSelectorEvidence(r.proto + "|" + st.Listen)
	return r, nil
}

// bindListener opens the socket for a route without starting its accept loop.
func (s *Server) bindListener(key string, r *route) (*listener, error) {
	proto, addr, _ := strings.Cut(key, "|")
	l := &listener{
		server:      s,
		key:         key,
		proto:       proto,
		addr:        addr,
		id:          streamRouteID(key),
		udpSessions: map[string]*udpSession{},
		udpPending:  map[string]*udpPending{},
		tcpConns:    map[net.Conn]*tcpFlow{},
	}
	l.route.Store(r)
	if proto == "udp" {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return nil, fmt.Errorf("stream: listen udp %s: %w", addr, err)
		}
		l.udpLn = pc.(*net.UDPConn)
	} else {
		ln, err := ListenTCPWithReuse(addr)
		if err != nil {
			return nil, fmt.Errorf("stream: listen tcp %s: %w", addr, err)
		}
		l.tcpLn = ln
	}
	return l, nil
}

// start launches the listener's accept/serve goroutine.
func (l *listener) start() {
	l.started.Store(true)
	l.wg.Add(1)
	if l.proto == "udp" {
		go func() { defer l.wg.Done(); l.serveUDP() }()
	} else {
		go func() { defer l.wg.Done(); l.serveTCP() }()
	}
}

// shutdown stops accepting and drains. It is used only for listeners that
// were bound but never started serving, so the drain is immediate.
func (l *listener) shutdown() {
	l.stopAccepting()
	l.drain()
}

// stopAccepting closes the socket and tears down UDP sessions so no new work
// reaches the listener. Established TCP sessions keep relaying.
func (l *listener) stopAccepting() {
	l.udpMu.Lock()
	if l.stopped.Swap(true) {
		l.udpMu.Unlock()
		return
	}
	// Claim teardown before either socket is closed; a concurrent relay
	// failure caused by shutdown must not become an independent finding.
	for _, sess := range l.udpSessions {
		sess.evidence.Finish("listener", "listener_stopped", "")
		_ = sess.backend.Close()
	}
	l.udpMu.Unlock()
	if l.tcpLn != nil {
		_ = l.tcpLn.Close()
	}
	if l.udpLn != nil {
		_ = l.udpLn.Close()
	}
	if r := l.route.Load(); r != nil && l.started.Load() {
		l.server.evidence.Note(l.evidenceRecord(r, "", "listener", "listener_stopped"))
	}
}

// drain waits for the listener's sessions to end on their own (close or
// idle_timeout). Once Close begins it bounds the wait by shutdownDrainGrace
// and then closes the sessions still relaying.
func (l *listener) drain() {
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-l.server.closing:
		t := time.NewTimer(time.Until(l.server.shutdownDeadline))
		select {
		case <-done:
		case <-t.C:
			l.server.evidence.Note(l.evidenceRecord(l.route.Load(), "", "listener", "shutdown_drain_deadline"))
			l.udpMu.Lock()
			l.tcpForced = true
			for c, flow := range l.tcpConns {
				flow.teardown.Do(func() {
					flow.forced = true
					flow.evidence.Finish("", "shutdown_drain_deadline", "")
					_ = c.Close()
					if flow.backend != nil {
						_ = flow.backend.Close()
					}
				})
			}
			l.udpMu.Unlock()
			<-done
		}
		t.Stop()
	}
	if r := l.route.Load(); r != nil {
		closeRoutes([]*route{r})
	}
}

// dialBackend picks an available backend and dials it, retrying other backends
// on dial failure. Every failed pick/dial is counted via the server's
// OnDialFailure hook; the accompanying log line is a rare, unthrottled
// transition the moment a backend's cooldown trips or clears, plus a throttled
// heartbeat for failures in between, so a backend outage cannot flood the log
// regardless of connection volume while still being visible on the counter.
// The returned backend must be released to the pool when the
// connection/session ends.
//
// key is the connection's affinity key (the zero Key for a non-hashing pool).
// It is evaluated once, when the connection or UDP session is established;
// datagrams of an established session never re-select. A backend that failed
// to dial is excluded from the rest of this connection's attempts, so a keyed
// connection falls through its rendezvous order instead of retrying the
// preferred backend.
func (l *listener) dialBackend(pool *upstream.Pool, network string, timeout time.Duration, clientAddr net.Addr, activation uint64, evidence *streamevidence.Handle) (net.Conn, upstream.Attempt, error) {
	l.server.fenceRouteDecision(activation, evidence)
	key := pool.AffinityKeyForAddr(clientAddr)
	attempts := len(pool.Backends())
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	var tried map[upstream.BackendIdentity]struct{}
	dialer := l.server.dialer
	dialer.Timeout = timeout
	ctx := l.server.ctx
	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			evidence.Finish("", "shutdown_dial_canceled", "")
			return nil, upstream.Attempt{}, err
		}
		b, err := pool.PickKeyed(ctx, key, tried)
		l.server.fenceRouteDecision(activation, evidence)
		if err != nil {
			if ctx.Err() != nil {
				evidence.Finish("backend_selection", "shutdown_dial_canceled", "")
				return nil, upstream.Attempt{}, ctx.Err()
			}
			if lastErr != nil {
				// Every remaining backend was already tried; the failure worth
				// reporting is the dial error, which is already counted.
				break
			}
			l.server.dialFailure(network, upstream.ClassifyDialError(err))
			evidence.Update(func(r *streamevidence.Record) {
				r.Stage, r.Outcome, r.Reason = "backend_selection", "no_eligible_backend", upstream.ClassifyDialError(err)
			})
			return nil, upstream.Attempt{}, err
		}
		evidence.Update(func(r *streamevidence.Record) {
			r.Stage, r.Dispatched = "backend_dial", true
			r.DialAttempts++
		})
		conn, derr := dialer.DialContext(ctx, network, b.Address)
		if ctx.Err() != nil {
			if conn != nil {
				_ = conn.Close()
			}
			evidence.Finish("backend_dial", "shutdown_dial_canceled", "")
			pool.ReleaseProbe(b)
			pool.Release(b.Backend)
			return nil, upstream.Attempt{}, ctx.Err()
		}
		if derr == nil && network == "udp" {
			// A hostname or discovered backend can resolve to a group address
			// that validation could not see. Connecting a UDP socket sends
			// nothing, so refuse it here before any datagram is relayed (#511).
			if ua, ok := conn.RemoteAddr().(*net.UDPAddr); ok && config.IsGroupAddress(ua.IP) {
				_ = conn.Close()
				conn, derr = nil, fmt.Errorf("stream: UDP backend %s resolved to multicast or broadcast address %s; skipped", b.Address, ua.IP)
			}
		}
		if derr != nil {
			if tried == nil {
				tried = make(map[upstream.BackendIdentity]struct{}, attempts)
			}
			tried[b.Identity()] = struct{}{}
			reason := upstream.ClassifyDialError(derr)
			evidence.Update(func(r *streamevidence.Record) {
				r.DialFailures++
				r.LastDialFailure = reason
			})
			tripped := pool.RecordAttempt(b, upstream.ClassifyAttemptError(derr, nil, nil))
			pool.Release(b.Backend)
			l.server.dialFailure(network, reason)
			switch {
			case tripped:
				l.server.log.Warn("stream: backend marked down", "addr", l.addr, "proto", network, "backend", b.Address, "reason", reason, "error", derr)
			case pool.AllowDialFailureLog():
				l.server.log.Warn("stream: dial backend failed", "addr", l.addr, "proto", network, "backend", b.Address, "reason", reason, "error", derr)
			}
			lastErr = derr
			continue
		}
		if pool.RecordAttempt(b, upstream.SuccessfulAttempt()) {
			l.server.log.Info("stream: backend recovered", "addr", l.addr, "proto", network, "backend", b.Address)
		}
		evidence.Update(func(r *streamevidence.Record) {
			r.Stage, r.Outcome, r.Reason = "backend_socket", "", ""
		})
		return conn, b, nil
	}
	if lastErr == nil {
		lastErr = errors.New("stream: no backend available")
	}
	evidence.Update(func(r *streamevidence.Record) {
		r.Outcome, r.Reason = "backend_dial_failed", upstream.ClassifyDialError(lastErr)
	})
	return nil, upstream.Attempt{}, lastErr
}

type poolBinding struct {
	*upstream.Pool
	name string // Configured upstream name; empty for literal targets.
}

// pool stages a target (named upstream or literal host:port) through the
// stream registry, so it is reused across reloads instead of rebuilt.
//
// The active probe type is forced to tcp, and dropped entirely for a UDP-only
// route. This is correctness, not preference: the checker defaults to http and
// probeHTTP issues a GET, so a stream route fronting Postgres, Redis, MQTT or
// SMTP that shares an [[upstreams]] block with health_check.enabled would fail
// every probe, flip every backend to unhealthy — which available() honours — and
// take the whole route down. A raw connect is the only honest probe for a
// protocol-agnostic proxy, and a UDP-only backend does not answer a TCP dial at
// all. The shared upstream's own type still governs the HTTP registry's pool,
// which is a different object, so nothing is forced on the operator.
func (s *Server) pool(target, proto string, upstreams map[string]config.UpstreamConfig) (poolBinding, error) {
	up, ok := upstreams[target]
	var name string
	if !ok {
		up = config.UpstreamConfig{
			Name:        "_stream:" + target,
			Strategy:    "round_robin",
			Servers:     []config.UpstreamServer{{Address: target, Weight: 1}},
			MaxFails:    1,
			FailTimeout: config.Duration(10 * time.Second),
		}
	} else {
		name = up.Name
	}
	up.HealthCheck = streamHealthCheck(up.HealthCheck, proto)
	p, err := s.reg.For(s.ctx, up, "tcp")
	return poolBinding{Pool: p, name: name}, err
}

// streamHealthCheck returns the probe configuration a stream route may use.
func streamHealthCheck(hc *config.HealthCheckConfig, proto string) *config.HealthCheckConfig {
	if hc == nil || !hc.Enabled || proto == "udp" {
		return nil
	}
	forced := *hc
	forced.Type = "tcp"
	forced.Path = ""
	forced.ExpectStatus = nil
	forced.ExpectBody = ""
	return &forced
}

func closeRoutes(routes []*route) {}

func normProto(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" {
		return "tcp"
	}
	return p
}

func isClosedConn(err error) bool {
	return errors.Is(err, net.ErrClosed)
}
