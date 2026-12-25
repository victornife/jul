// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// http3Compiled reports whether this binary includes HTTP/3 support. It is true
// only in builds with the http3 tag, which link the quic-go dependency.
const http3Compiled = true

// h3Conn is a running HTTP/3 listener: the QUIC listener, the quic-go HTTP/3
// server that handles accepted connections, and the UDP socket they share.
type h3Conn struct {
	server    *http3.Server
	ln        *quic.EarlyListener
	udp       *net.UDPConn
	transport *quic.Transport
	// gate caps concurrently served QUIC connections (max_conns).
	gate *h3ConnGate

	onConn func(int64)
	// onExit is invoked at most once by acceptLoop, with the error that ended
	// it, if that happens for any reason other than an intentional Close
	// (#161). Set via SetOnExit before Activate; the single serial reload
	// loop that calls both guarantees the happens-before order without
	// further synchronization.
	onExit func(error)
	log    *slog.Logger

	// activateOnce ensures the accept loop starts at most once.
	activateOnce sync.Once
	// closing is set before Close releases the listener, so acceptLoop can
	// tell an intentional shutdown apart from an unexpected accept failure.
	closing atomic.Bool
}

// SetOnExit installs f as the callback acceptLoop invokes if it ends for any
// reason other than Close. Must be called before Activate.
func (c *h3Conn) SetOnExit(f func(error)) { c.onExit = f }

// SetConnLimit publishes the max_conns cap for QUIC connections.
func (c *h3Conn) SetConnLimit(limit int) { c.gate.setLimit(limit) }

func (c *h3Conn) admission() (ConnectionAdmission, bool) { return c.gate.admission() }

// Close gracefully drains in-flight HTTP/3 requests (bounded by ctx, which the
// server lifecycle derives from the configured shutdown_timeout), stops
// accepting new QUIC connections, and releases the UDP socket.
func (c *h3Conn) Close(ctx context.Context) error {
	c.closing.Store(true)                 // acceptLoop's Accept error below is expected; suppress onExit.
	c.gate.close()                        // release an accepted connection waiting for admission
	shutdownErr := c.server.Shutdown(ctx) // GOAWAY + drain; marks the server closed
	listenerErr := c.ln.Close()           // unblock acceptLoop
	transportErr := c.transport.Close()
	udpErr := c.udp.Close()
	gateErr := c.gate.waitIdle(ctx) // include callbacks for accepted connections
	return errors.Join(shutdownErr, listenerErr, transportErr, udpErr, gateErr)
}

// Activate starts accepting QUIC connections and serving HTTP/3. It is safe to
// call multiple times; the accept loop runs once.
func (c *h3Conn) Activate() error {
	var err error
	c.activateOnce.Do(func() {
		go c.acceptLoop(c.onConn, c.log)
	})
	return err
}

// startHTTP3 creates and immediately activates an HTTP/3 listener. It exists
// for direct tests that need a running h3 endpoint without going through the
// server lifecycle. Prefer newStagedHTTP3WithTLS inside the listener build path.
func startHTTP3(addr string, getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), handler http.Handler, onConn func(int64), log *slog.Logger) (h3Listener, error) {
	h3, err := newStagedHTTP3(addr, getCert, handler, onConn, log)
	if err != nil {
		return nil, err
	}
	_ = h3.Activate()
	return h3, nil
}

// newStagedHTTP3 is the certificate-only compatibility seam used by focused
// HTTP/3 tests. Production listener construction must use
// newStagedHTTP3WithTLS so QUIC receives the complete server TLS policy,
// including client-auth mode, CA pool and additional peer verification.
func newStagedHTTP3(addr string, getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), handler http.Handler, onConn func(int64), log *slog.Logger) (h3Listener, error) {
	return newStagedHTTP3WithTLS(addr, &tls.Config{GetCertificate: getCert}, handler, onConn, log)
}

// newStagedHTTP3WithTLS opens a UDP listener on addr and prepares HTTP/3 (QUIC)
// serving there using handler, but does not start accepting connections. The
// accept loop is started by Activate.
//
// tlsTemplate is the fully prepared TLS policy used by the sibling TCP listener.
// It is cloned before QUIC-specific changes so the caller's config remains
// immutable. HTTP/3 mandates TLS 1.3; every other relevant policy field is
// preserved, including GetCertificate, ClientAuth, ClientCAs,
// VerifyPeerCertificate and VerifyConnection.
func newStagedHTTP3WithTLS(addr string, tlsTemplate *tls.Config, handler http.Handler, onConn func(int64), log *slog.Logger) (h3Listener, error) {
	return newStagedHTTP3WithLimits(addr, tlsTemplate, handler, onConn, log, h3Limits{})
}

// newStagedHTTP3WithLimits is newStagedHTTP3WithTLS plus the sibling TCP
// listener's limits: max_header_bytes, idle_timeout and max_conns apply to
// QUIC as well. 0-RTT stays disabled (explicitly, not by library default), so
// replayable early data never reaches a handler.
func newStagedHTTP3WithLimits(addr string, tlsTemplate *tls.Config, handler http.Handler, onConn func(int64), log *slog.Logger, limits h3Limits) (h3Listener, error) {
	if tlsTemplate == nil {
		return nil, errors.New("http3 requires a TLS configuration")
	}

	udpAddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("resolve udp address: %w", err)
	}
	udpConn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errHTTP3UDPBind, err)
	}

	// Clone the complete TCP listener policy before applying QUIC's mandatory
	// TLS 1.3 floor and h3 ALPN. This keeps server-level mTLS, CA, SAN and CRL
	// verification equivalent across TCP TLS and QUIC handshakes.
	h3TLS := tlsTemplate.Clone()
	if h3TLS.MaxVersion != 0 && h3TLS.MaxVersion < tls.VersionTLS13 {
		_ = udpConn.Close()
		return nil, errors.New("http3 requires TLS 1.3 but the configured maximum TLS version is lower")
	}
	h3TLS.MinVersion = tls.VersionTLS13
	if gfc := h3TLS.GetConfigForClient; gfc != nil || limits.clientAuth.server != nil {
		// A per-handshake config is cloned from the TCP policy; keep QUIC's floor.
		h3TLS.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if auth, _ := hello.Context().Value(quicClientAuthKey{}).(*quicClientAuth); auth != nil && auth.stop != nil {
				name := clientAuthName(hello.ServerName)
				auth.name.Store(&name)
			}
			if gfc == nil {
				return nil, nil
			}
			c, err := gfc(hello)
			if c != nil {
				c.MinVersion = tls.VersionTLS13
			}
			return c, err
		}
	}
	tlsConf := http3.ConfigureTLSConfig(h3TLS)

	transport := &quic.Transport{Conn: udpConn}
	if recorder := limits.clientAuth; recorder.server != nil {
		transport.ConnContext = func(ctx context.Context, _ *quic.ClientInfo) (context.Context, error) {
			activation, observesAuth := recorder.connectionStamp()
			if activation == 0 {
				return ctx, nil
			}
			auth := &quicClientAuth{recorder: recorder, activation: activation}
			if observesAuth {
				auth.stop = context.AfterFunc(ctx, func() {
					err := context.Cause(ctx)
					var transportErr *quic.TransportError
					if errors.As(err, &transportErr) && !transportErr.Remote && transportErr.ErrorCode.IsCryptoError() {
						auth.finish(tls.ConnectionState{}, err)
					}
				})
			}
			return context.WithValue(ctx, quicClientAuthKey{}, auth), nil
		}
	}
	ln, err := transport.ListenEarly(tlsConf, &quic.Config{
		Allow0RTT:      false,
		MaxIdleTimeout: limits.idleTimeout,
	})
	if err != nil {
		_ = transport.Close()
		_ = udpConn.Close()
		return nil, fmt.Errorf("listen quic: %w", err)
	}

	inst := &h3Conn{
		server: &http3.Server{
			Handler:        handler,
			MaxHeaderBytes: limits.maxHeaderBytes,
			IdleTimeout:    limits.idleTimeout,
		},
		ln:        ln,
		udp:       udpConn,
		transport: transport,
		gate:      newH3ConnGate(limits.connLimit),
		onConn:    onConn,
		log:       log,
	}
	return inst, nil
}

// acceptLoop accepts QUIC connections and serves each with the HTTP/3 server,
// adjusting the connection gauge around each connection's lifetime. It returns
// when the listener is closed (Accept then errors). An error observed while
// NOT in the middle of an intentional Close is unexpected — the listener
// stopped serving without anyone asking it to — and is reported through
// onExit exactly once (#161), so the caller can stop advertising Alt-Svc for
// a listener that is no longer actually running.
func (c *h3Conn) acceptLoop(onConn func(int64), log *slog.Logger) {
	for {
		conn, err := c.ln.Accept(context.Background())
		if err != nil {
			if !c.closing.Load() && c.onExit != nil {
				c.onExit(err)
			}
			return // listener closed
		}
		// Like the TCP limiter: an accepted connection waits for a slot while
		// quic-go queues (then refuses) further handshakes.
		if !c.gate.acquire(conn.Context()) {
			if c.closing.Load() {
				_ = conn.CloseWithError(h3ErrorNoError, "listener closing")
				return
			}
			continue // The queued connection closed; Accept can now report transport loss.
		}
		if onConn != nil {
			onConn(1)
		}
		go func() {
			defer c.gate.release()
			if onConn != nil {
				defer onConn(-1)
			}
			if auth, _ := conn.Context().Value(quicClientAuthKey{}).(*quicClientAuth); auth != nil && auth.stop != nil {
				go auth.waitForHandshake(conn)
			}
			if err := c.server.ServeQUICConn(conn); err != nil &&
				!errors.Is(err, http.ErrServerClosed) {
				log.Debug("http3 connection ended", "error", err)
			}
		}()
	}
}

type quicClientAuthKey struct{}

func h3ConnectionActivation(ctx context.Context) uint64 {
	if auth, _ := ctx.Value(quicClientAuthKey{}).(*quicClientAuth); auth != nil {
		return auth.activation
	}
	return 0
}

type quicClientAuth struct {
	recorder   clientAuthRecorder
	activation uint64
	name       atomic.Pointer[[sha256.Size]byte]
	recorded   atomic.Bool
	stop       func() bool
}

func (a *quicClientAuth) waitForHandshake(conn *quic.Conn) {
	select {
	case <-conn.Context().Done():
	case <-conn.HandshakeComplete():
		a.stop()
		a.finish(conn.ConnectionState().TLS, nil)
	}
}

func (a *quicClientAuth) finish(cs tls.ConnectionState, err error) {
	if !a.recorded.CompareAndSwap(false, true) {
		return
	}
	var name [sha256.Size]byte
	if sni := a.name.Load(); sni != nil {
		name = *sni
	}
	a.recorder.record(a.activation, "handshake", "quic", name, cs.NegotiatedProtocol, clientAuthHandshakeOutcome(cs, err))
}
