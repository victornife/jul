// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !http3

package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
)

// http3Compiled reports whether this binary includes HTTP/3 support. It is false
// in the default build, which excludes the quic-go dependency entirely.
const http3Compiled = false

func h3ConnectionActivation(context.Context) uint64 { return 0 }

// startHTTP3 is the no-HTTP/3 stub. It is never reached for a valid run because
// CheckHTTP3 fails startup when a configuration enables HTTP/3 in this build;
// it returns a clear error defensively (e.g. if reached via a reload path).
func startHTTP3(_ string, _ func(*tls.ClientHelloInfo) (*tls.Certificate, error), _ http.Handler, _ func(int64), _ *slog.Logger) (h3Listener, error) {
	return nil, errors.New("http3 requires a build with -tags http3")
}

// newStagedHTTP3 is the no-HTTP/3 stub for certificate-only staged QUIC
// creation used by focused tests.
func newStagedHTTP3(_ string, _ func(*tls.ClientHelloInfo) (*tls.Certificate, error), _ http.Handler, _ func(int64), _ *slog.Logger) (h3Listener, error) {
	return nil, errors.New("http3 requires a build with -tags http3")
}

// newStagedHTTP3WithTLS is the no-HTTP/3 stub for production staged QUIC
// creation from a complete TLS policy.
func newStagedHTTP3WithTLS(_ string, _ *tls.Config, _ http.Handler, _ func(int64), _ *slog.Logger) (h3Listener, error) {
	return nil, errors.New("http3 requires a build with -tags http3")
}

// newStagedHTTP3WithLimits is the no-HTTP/3 stub for the production listener
// path, which also passes the listener limits.
func newStagedHTTP3WithLimits(_ string, _ *tls.Config, _ http.Handler, _ func(int64), _ *slog.Logger, _ h3Limits) (h3Listener, error) {
	return nil, errors.New("http3 requires a build with -tags http3")
}
