// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build stream

package stream

import (
	"bufio"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/proxyproto"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

// diagLogInterval is the shortest gap between two diagnostics of one kind from
// one listener. A refused connection, a rejected header and an unmatched route
// are all triggered by whoever connects, so each line is a heartbeat rather
// than a per-connection record. It matches the interval the HTTP boundary uses
// for the same reason.
const diagLogInterval = 10 * time.Second

type tcpFlow struct {
	backend  net.Conn
	evidence *streamevidence.Handle
	teardown sync.Once
	forced   bool // read/written under listener.udpMu
}

// serveTCP accepts connections until the listener is closed and relays each to
// a backend in its own goroutine.
func (l *listener) serveTCP() {
	for {
		conn, err := l.tcpLn.Accept()
		if err != nil {
			if isClosedConn(err) {
				return
			}
			l.server.log.Warn("stream: accept failed", "addr", l.addr, "error", err)
			time.Sleep(20 * time.Millisecond) // guard against a hot error loop
			continue
		}
		l.udpMu.Lock()
		if l.tcpForced {
			l.udpMu.Unlock()
			_ = conn.Close()
			return
		}
		l.wg.Add(1)
		r := l.route.Load()
		flow := &tcpFlow{evidence: l.server.evidence.Start(l.evidenceRecord(r, nil, "local_inspection", ""), false)}
		l.tcpConns[conn] = flow
		l.udpMu.Unlock()
		go func(c net.Conn) {
			defer l.wg.Done()
			defer func() {
				l.udpMu.Lock()
				delete(l.tcpConns, c)
				l.udpMu.Unlock()
			}()
			l.handleTCP(c, r, flow)
		}(conn)
	}
}

// handleTCP performs the per-connection sequence: optional inbound PROXY header,
// optional SNI route selection, backend dial, optional outbound PROXY header,
// and full-duplex relay.
func (l *listener) handleTCP(client net.Conn, r *route, flow *tcpFlow) {
	s := l.server
	defer client.Close()
	evidence := flow.evidence
	defer evidence.Finish("", "", "")

	s.connDelta("tcp", 1)
	defer s.connDelta("tcp", -1)

	// Buffer large enough for the bounded multi-record ClientHello inspector.
	br := bufio.NewReaderSize(client, tlsInspectMax)

	clientAddr := client.RemoteAddr()
	if r.proxyIn {
		// The header is an assertion, so only a declared proxy may make it. A
		// listener in "in" mode states that all traffic arrives via that proxy,
		// so an untrusted peer is refused rather than degraded to its own
		// address: degrading would let a direct client bypass the requirement
		// simply by sending no header.
		if !r.trustedProxies.Trusts(clientaddr.PeerFromRemoteAddr(clientAddr.String())) {
			evidence.Finish("local_inspection", "proxy_protocol_untrusted", "")
			if l.proxyLog.Allow(diagLogInterval) {
				s.log.Warn("stream: proxy-protocol connection refused from an untrusted peer", "addr", l.addr)
			}
			return
		}
		_ = client.SetReadDeadline(time.Now().Add(r.connectTimeout))
		src, err := proxyproto.ReadHeader(br)
		if err != nil {
			evidence.Finish("local_inspection", "proxy_protocol_invalid", "")
			if l.proxyLog.Allow(diagLogInterval) {
				s.log.Warn("stream: proxy-protocol header rejected", "addr", l.addr, "error", err)
			}
			return
		}
		if src != nil {
			clientAddr = src
		}
		_ = client.SetReadDeadline(time.Time{})
	}

	pool, selection := r.defaultPool, "default"
	var selectorID string
	if len(r.sniPools) > 0 || len(r.alpnRoutes) > 0 {
		_ = client.SetReadDeadline(time.Now().Add(r.connectTimeout))
		hello := peekClientHello(br, len(r.alpnRoutes) > 0)
		_ = client.SetReadDeadline(time.Time{})
		pool, selection, selectorID = r.selectObservedPool(hello)
	}
	if pool == nil {
		evidence.Finish("local_selection", "no_route", "")
		if l.routeLog.Allow(diagLogInterval) {
			s.log.Warn("stream: no backend route for connection", "addr", l.addr)
		}
		return
	}
	evidence.Update(func(ev *streamevidence.Record) {
		ev.Stage, ev.Selection, ev.Pool = "upstream_admission", selection, namedStreamPool(pool)
		if selectorID != "" {
			ev.ParentRoute = ev.Route
			ev.Route = selectorID
		}
	})

	// Admission is taken once the pool is known and held for the connection's
	// whole life: at L4 the connection *is* the unit of work, so
	// max_active_requests means concurrent connections here.
	//
	// The wait is bounded by the server context and by pending_timeout, not by a
	// request context — a TCP client has no way to signal that it gave up short
	// of closing, and a closed socket is only observed once we try to read it.
	adm := pool.Admission()
	s.fenceRouteDecision(r.activation, evidence)
	err := adm.Acquire(s.ctx, nil)
	s.fenceRouteDecision(r.activation, evidence)
	if err != nil {
		if s.ctx.Err() != nil {
			evidence.Finish("upstream_admission", "shutdown_admission_canceled", "")
			return
		}
		reason := upstream.ClassifyAdmissionError(err)
		if errors.Is(err, upstream.ErrRetired) {
			evidence.Finish("upstream_admission", "admission_retired", "pool_retired")
		} else {
			evidence.Finish("upstream_admission", "admission_refused", reason)
		}
		// There is no status code to send on a raw socket; closing is the only
		// signal L4 has. The rejection is still counted.
		s.dialFailure("tcp", reason)
		if l.routeLog.Allow(diagLogInterval) {
			s.log.Warn("stream: connection rejected", "addr", l.addr, "upstream", pool.Name(), "error", err)
		}
		return
	}
	defer adm.Release()

	evidence.Update(func(ev *streamevidence.Record) { ev.Stage = "admitted" })
	backend, b, err := l.dialBackend(pool, "tcp", r.connectTimeout, clientAddr, r.activation, evidence)
	if err != nil {
		// Counted and logged (throttled once known-down) inside dialBackend, so
		// a broken backend plus ordinary connection volume cannot flood the log.
		return
	}
	defer pool.Release(b.Backend)
	defer backend.Close()
	l.udpMu.Lock()
	if flow.forced {
		l.udpMu.Unlock()
		return
	}
	flow.backend = backend
	l.udpMu.Unlock()

	if r.proxyOut {
		if err := writeOutboundProxyHeader(backend, clientAddr, client.LocalAddr(), r.connectTimeout); err != nil {
			evidence.Finish("outbound_proxy_protocol", "proxy_protocol_write_failed", "")
			s.log.Warn("stream: write proxy-protocol header", "addr", l.addr, "error", err)
			return
		}
	}

	l.relayTCP(client, backend, br, r.idleTimeout, flow)
}

func writeOutboundProxyHeader(conn net.Conn, src, dst net.Addr, timeout time.Duration) error {
	if timeout > 0 {
		if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		defer func() { _ = conn.SetWriteDeadline(time.Time{}) }()
	}
	return proxyproto.WriteV2(conn, src, dst)
}

// relayTCP copies data in both directions until either side closes, then tears
// down both connections to unblock the other copy.
func (l *listener) relayTCP(client, backend net.Conn, clientReader io.Reader, idle time.Duration, flow *tcpFlow) {
	evidence := flow.evidence
	evidence.Update(func(ev *streamevidence.Record) { ev.Stage = "relay" })
	var terminal, direction string
	teardown := func(outcome, dir string) {
		flow.teardown.Do(func() {
			terminal, direction = outcome, dir
			_ = client.Close()
			_ = backend.Close()
		})
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		teardown(l.copyStream(backend, clientReader, client, idle, "up", evidence), "client_to_backend")
	}()
	go func() {
		defer wg.Done()
		teardown(l.copyStream(client, backend, backend, idle, "down", evidence), "backend_to_client")
	}()
	wg.Wait()
	evidence.Finish("relay", terminal, direction)
}

const streamCopyBufferSize = 32 * 1024

var streamCopyBufferPool = sync.Pool{
	New: func() any {
		return new([streamCopyBufferSize]byte)
	},
}

// copyStream copies src->dst, refreshing the idle read deadline on srcConn each
// iteration and reporting relayed bytes. It returns when either side errors.
func (l *listener) copyStream(dst io.Writer, src io.Reader, srcConn net.Conn, idle time.Duration, dir string, evidence *streamevidence.Handle) string {
	bufPtr := streamCopyBufferPool.Get().(*[streamCopyBufferSize]byte)
	defer streamCopyBufferPool.Put(bufPtr)
	buf := bufPtr[:]
	for {
		deadlineOwned := false
		if idle > 0 {
			deadlineOwned = srcConn.SetReadDeadline(time.Now().Add(idle)) == nil
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			written, werr := writeStreamChunk(dst, buf[:n])
			l.server.addBytes(l.proto, dir, int64(written))
			if written > 0 {
				evidence.Progress(dir == "up", uint64(written))
			}
			if werr != nil {
				return "relay_write_ended"
			}
		}
		if rerr != nil {
			switch {
			case rerr == io.EOF:
				return "peer_read_eof"
			case deadlineOwned && isTimeout(rerr):
				return "local_read_idle_timeout"
			default:
				return "relay_read_ended"
			}
		}
	}
}

func writeStreamChunk(dst io.Writer, chunk []byte) (int, error) {
	written := 0
	for written < len(chunk) {
		n, err := dst.Write(chunk[written:])
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}
