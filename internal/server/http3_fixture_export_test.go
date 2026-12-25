// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build console && http3

package server

import "errors"

// CloseFixtureQUICSocket is only linked into the browser fixture's test binary.
func CloseFixtureQUICSocket(s *Server, addr string) error {
	bound := s.LiveSnapshot().Listeners[addr]
	h3, ok := bound.quic.(*h3Conn)
	if !ok {
		return errors.New("fixture listener has no QUIC socket")
	}
	return h3.udp.Close()
}
