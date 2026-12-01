// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// syslogWriteTimeout bounds one access record write to the local syslog
// daemon. log/syslog has no deadline, so a daemon that stops reading blocked
// the request emitting the record and the sink's retirement indefinitely.
var syslogWriteTimeout = time.Second

// syslogConn is a local syslog writer in the format of log/syslog. Each write
// carries a deadline, Close interrupts a blocked write, and a closed writer
// never reconnects.
type syslogConn struct {
	dial     func() (net.Conn, error)
	priority int
	tag      string

	mu     sync.Mutex // serializes writes and reconnects
	conn   atomic.Pointer[syslogConnBox]
	closed atomic.Bool
}

type syslogConnBox struct{ net.Conn }

func newSyslogConn(dial func() (net.Conn, error), priority int, tag string) (*syslogConn, error) {
	c := &syslogConn{dial: dial, priority: priority, tag: tag}
	conn, err := dial()
	if err != nil {
		return nil, err
	}
	c.conn.Store(&syslogConnBox{conn})
	return c, nil
}

func (c *syslogConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	msg := string(p)
	nl := ""
	if !strings.HasSuffix(msg, "\n") {
		nl = "\n"
	}
	line := fmt.Sprintf("<%d>%s %s[%d]: %s%s", c.priority, time.Now().Format(time.Stamp), c.tag, os.Getpid(), msg, nl)
	var err error
	// Like log/syslog, reconnect once after a failed write, but not after a
	// timeout: a stalled daemon would only double the wait.
	for attempt := 0; attempt < 2; attempt++ {
		box, dialErr := c.current()
		if dialErr != nil {
			return 0, dialErr
		}
		_ = box.SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
		if _, err = box.Write([]byte(line)); err == nil {
			return len(p), nil
		}
		if c.conn.CompareAndSwap(box, nil) {
			_ = box.Close()
		}
		if c.closed.Load() {
			return 0, errSinkRetired
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			break
		}
	}
	return 0, err
}

// current returns the connection, redialing a dropped one unless closed.
func (c *syslogConn) current() (*syslogConnBox, error) {
	if c.closed.Load() {
		return nil, errSinkRetired
	}
	if box := c.conn.Load(); box != nil {
		return box, nil
	}
	conn, err := c.dial()
	if err != nil {
		return nil, err
	}
	box := &syslogConnBox{conn}
	c.conn.Store(box)
	// Close may have run between the check and the store; it then saw no
	// connection, so this write owns closing the new one.
	if c.closed.Load() {
		if c.conn.CompareAndSwap(box, nil) {
			_ = conn.Close()
		}
		return nil, errSinkRetired
	}
	return box, nil
}

// Close does not wait for a write in progress; closing the connection
// interrupts it.
func (c *syslogConn) Close() error {
	c.closed.Store(true)
	if box := c.conn.Swap(nil); box != nil {
		return box.Close()
	}
	return nil
}
