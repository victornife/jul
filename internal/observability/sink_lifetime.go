// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/middleware"
)

// errSinkRetired is returned by writes through a released access sink. A
// retired sink must never reopen its file or reconnect its socket.
var errSinkRetired = errors.New("access log sink retired")

const sinkClosingBit int64 = 1 << 62

// retiredSinkHoldLimit bounds how long requests still running when a sink is
// closed can keep it open. Close happens on generation drain or after
// shutdown_timeout, so teardown completes within shutdown_timeout plus this
// limit even for WebSockets or stalled transfers. Later records are dropped
// with errSinkRetired and reported by the sink's failure writer.
var retiredSinkHoldLimit = 5 * time.Second

// sinkLifetime defers the release of a generation's access sink until every
// request that began while it was open has emitted its record, or until
// retiredSinkHoldLimit after Close. Close marks the sink closing; later holds
// are refused and the release runs exactly once. Hold and done are lock-free.
type sinkLifetime struct {
	state    atomic.Int64 // hold count, plus sinkClosingBit once closing
	released atomic.Bool
	once     sync.Once
	release  func() error
	err      error
	timer    atomic.Pointer[time.Timer]
}

func (l *sinkLifetime) hold() bool {
	for {
		v := l.state.Load()
		if v&sinkClosingBit != 0 {
			return false
		}
		if l.state.CompareAndSwap(v, v+1) {
			return true
		}
	}
}

func (l *sinkLifetime) done() {
	if l.state.Add(-1) == sinkClosingBit {
		l.finish()
	}
}

// close returns the release error only when it releases immediately; a
// deferred release error is dropped with the last hold.
func (l *sinkLifetime) close() error {
	previous := l.state.Or(sinkClosingBit)
	if previous == 0 {
		l.finish()
		return l.err
	}
	if previous&sinkClosingBit == 0 {
		l.timer.Store(time.AfterFunc(retiredSinkHoldLimit, l.finish))
		if l.released.Load() {
			l.stopTimer()
		}
	}
	return nil
}

func (l *sinkLifetime) finish() {
	l.once.Do(func() {
		l.released.Store(true)
		l.err = l.release()
	})
	l.stopTimer()
}

func (l *sinkLifetime) stopTimer() {
	if t := l.timer.Load(); t != nil {
		t.Stop()
	}
}

// holdFunc returns a release function that runs at most once, or nil after
// Close.
func (l *sinkLifetime) holdFunc() func() {
	if !l.hold() {
		return nil
	}
	var once sync.Once
	return func() { once.Do(l.done) }
}

// heldAccessSink lets each request pin the sink for the lifetime of its
// access record.
type heldAccessSink struct {
	middleware.AccessSink
	lifetime *sinkLifetime
}

func (s heldAccessSink) HoldAccessSink() func() { return s.lifetime.holdFunc() }

// retirableWriter guards a syslog writer so a write after release fails
// instead of reconnecting. Release closes the writer without waiting for a
// write in progress; the writer's Close must interrupt such a write so the
// release limit holds even when the daemon stops reading.
type retirableWriter struct {
	mu       sync.Mutex
	w        io.WriteCloser
	lifetime sinkLifetime
}

func newRetirableWriter(w io.WriteCloser) *retirableWriter {
	r := &retirableWriter{w: w}
	r.lifetime.release = r.w.Close
	return r
}

func (r *retirableWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lifetime.released.Load() {
		return 0, errSinkRetired
	}
	return r.w.Write(p)
}

func (r *retirableWriter) Close() error { return r.lifetime.close() }

func (r *retirableWriter) sink(format string, log *slog.Logger) middleware.AccessSink {
	w := &failureReportingWriter{w: r, log: log, sink: "syslog"}
	return heldAccessSink{AccessSink: middleware.NewSlogSink(slog.New(accessHandler(w, format))), lifetime: &r.lifetime}
}
