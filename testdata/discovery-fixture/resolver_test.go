// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"context"
	"net"
	"net/netip"
	"os"
)

// This file is overlaid into the disposable discovery fixture binary only.
func init() {
	raw := os.Getenv("JUL_DISCOVERY_RESOLVER_ADDR")
	if raw == "" {
		return
	}
	addr, err := netip.ParseAddrPort(raw)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		panic("discovery fixture requires a loopback DNS address")
	}
	dialer := new(net.Dialer)
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr.String())
		},
	}
}
