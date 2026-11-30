// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"

	"jul/internal/downloadbudget"
)

// HTTP3PacedBody writes DATA frames to an already-taken-over HTTP/3 stream.
// The owner must send response headers first, serialize trailers after the
// last write, and close the stream. The stream must not be written elsewhere
// concurrently. The owner must install and maintain appropriate stream write
// deadlines. Credit is charged at QUIC packetization, not wire emission.
// HTTP3PacedBody must not be copied.
type HTTP3PacedBody struct {
	ctx         context.Context
	stream      *quic.Stream
	budget      *downloadbudget.Budget
	waitTimeout time.Duration
	stop        func() bool
	done        chan struct{}
	once        sync.Once
	released    atomic.Bool
	err         error
}

// NewHTTP3PacedBody starts cancellation tracking for the supplied stream.
func NewHTTP3PacedBody(ctx context.Context, stream *quic.Stream, budget *downloadbudget.Budget, waitTimeout time.Duration) (*HTTP3PacedBody, error) {
	if ctx == nil || stream == nil || budget == nil || waitTimeout <= 0 {
		return nil, downloadbudget.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w := &HTTP3PacedBody{ctx: ctx, stream: stream, budget: budget, waitTimeout: waitTimeout, done: make(chan struct{})}
	w.stop = context.AfterFunc(ctx, func() {
		defer close(w.done)
		stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeRequestCanceled))
	})
	return w, nil
}

// Release stops cancellation tracking after body and trailer writes, before
// the owner closes the stream. It waits for any concurrent cancellation.
func (w *HTTP3PacedBody) Release() {
	w.once.Do(func() {
		w.released.Store(true)
		if !w.stop() {
			<-w.done
		}
	})
}

func (w *HTTP3PacedBody) Write(p []byte) (int, error) {
	if w.released.Load() {
		return 0, io.ErrClosedPipe
	}
	if w.err != nil {
		return 0, w.err
	}
	written := 0
	for written < len(p) {
		waitCtx, cancel := context.WithTimeoutCause(w.ctx, w.waitTimeout, ErrDownloadPacingWaitTimeout)
		grant, err := w.budget.Acquire(waitCtx, int64(len(p)-written))
		waitErr, cause := waitCtx.Err(), context.Cause(waitCtx)
		cancel()
		if err == nil && waitErr != nil {
			err = errors.Join(waitErr, grant.Settle(0))
		}
		if err != nil {
			return written, w.fail(errors.Join(err, cause))
		}
		n, writeErr := w.writeGrant(p[written:written+int(grant.Size())], grant)
		written += n
		if writeErr != nil {
			return written, w.fail(errors.Join(writeErr, w.ctx.Err()))
		}
	}
	return written, nil
}

func (w *HTTP3PacedBody) writeGrant(p []byte, grant *downloadbudget.Grant) (n int, err error) {
	var charged int64
	defer func() {
		if value := recover(); value != nil {
			settleErr := grant.Settle(grant.Size())
			w.stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			if settleErr != nil {
				panic(fmt.Errorf("download pacing: settling grant after panic: %w", settleErr))
			}
			panic(value)
		}
		err = errors.Join(err, grant.Settle(charged))
	}()

	header := quicvarint.Append([]byte{0}, uint64(len(p)))
	headerWritten, err := w.stream.Write(header)
	if err != nil {
		return 0, err
	}
	if headerWritten != len(header) {
		return 0, io.ErrShortWrite
	}
	var remaining atomic.Int64
	remaining.Store(grant.Size())
	n, err = w.stream.WriteWithLimit(p, func(maxBytes int) int {
		for {
			available := remaining.Load()
			allowed := min(int64(maxBytes), available)
			if remaining.CompareAndSwap(available, available-allowed) {
				return int(allowed)
			}
		}
	})
	charged = grant.Size() - remaining.Load()
	if int64(n) != charged {
		err = errors.Join(err, fmt.Errorf("download pacing: QUIC wrote %d bytes but charged %d", n, charged))
	}
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	return n, err
}

func (w *HTTP3PacedBody) fail(err error) error {
	w.err = err
	w.stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
	return err
}
