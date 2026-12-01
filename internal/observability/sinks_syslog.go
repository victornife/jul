// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !windows

package observability

import (
	"errors"
	"io"
	"log/syslog"
	"net"
)

// newSyslogWriter connects to the local system log. Access lines are written at
// LOG_INFO with the "jul" tag over the LOG_LOCAL0 facility; each record is one
// syslog message. The returned writer is closed on shutdown.
func newSyslogWriter() (io.WriteCloser, error) {
	return newSyslogConn(dialLocalSyslog, int(syslog.LOG_INFO|syslog.LOG_LOCAL0), "jul")
}

// dialLocalSyslog tries the local syslog sockets in log/syslog's order.
func dialLocalSyslog() (net.Conn, error) {
	for _, network := range []string{"unixgram", "unix"} {
		for _, path := range []string{"/dev/log", "/var/run/syslog", "/var/run/log"} {
			if conn, err := net.Dial(network, path); err == nil {
				return conn, nil
			}
		}
	}
	return nil, errors.New("unix syslog delivery error")
}
