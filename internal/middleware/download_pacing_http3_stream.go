// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/qpack"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"
	"golang.org/x/net/http/httpguts"

	"jul/internal/downloadbudget"
)

// HTTP3PacedBody writes DATA frames to an already-taken-over HTTP/3 stream.
// The owner must send response headers first, enforce status semantics, and
// call Finish after the last body write. The stream must not be
// written elsewhere concurrently. The owner must install and maintain
// appropriate stream write deadlines, and cancel the HTTP/3 stream if the
// enclosing handler panics. Credit is charged at QUIC packetization, not wire
// emission.
// HTTP3PacedBody must not be copied.
type HTTP3PacedBody struct {
	ctx         context.Context
	stream      *http3.Stream
	raw         *quic.Stream
	budget      *downloadbudget.Budget
	waitTimeout time.Duration
	length      int64
	written     int64
	stop        func() bool
	done        chan struct{}
	once        sync.Once
	released    atomic.Bool
	err         error
}

// NewHTTP3PacedBody starts cancellation tracking for the supplied stream.
// length is the response Content-Length, or -1 when none was declared.
func NewHTTP3PacedBody(ctx context.Context, stream *http3.Stream, budget *downloadbudget.Budget, waitTimeout time.Duration, length int64) (*HTTP3PacedBody, error) {
	if ctx == nil || stream == nil || budget == nil || waitTimeout <= 0 || length < -1 {
		return nil, downloadbudget.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w := &HTTP3PacedBody{ctx: ctx, stream: stream, raw: stream.QUICStream(), budget: budget, waitTimeout: waitTimeout, length: length, done: make(chan struct{})}
	w.stop = context.AfterFunc(ctx, func() {
		defer close(w.done)
		stream.CancelRead(quic.StreamErrorCode(http3.ErrCodeRequestCanceled))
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

// Finish writes the selected response trailers and closes the stream. The
// caller supplies only fields declared as trailers in the response. Invalid
// fields are omitted, matching the underlying HTTP/3 response writer.
func (w *HTTP3PacedBody) Finish(trailers http.Header) error {
	if w.err != nil {
		return w.err
	}
	if w.released.Load() {
		return io.ErrClosedPipe
	}
	if err := w.ctx.Err(); err != nil {
		return w.fail(err)
	}
	var encoded bytes.Buffer
	encoder := qpack.NewEncoder(&encoded)
	for name, values := range trailers {
		lower := strings.ToLower(name)
		if !httpguts.ValidTrailerHeader(name) || !httpguts.ValidHeaderFieldName(lower) || lower == "upgrade" {
			continue
		}
		for _, value := range values {
			if !httpguts.ValidHeaderFieldValue(value) {
				continue
			}
			if err := encoder.WriteField(qpack.HeaderField{Name: lower, Value: value}); err != nil {
				return w.fail(err)
			}
		}
		if err := encoder.Close(); err != nil {
			return w.fail(err)
		}
	}
	if encoded.Len() > 0 {
		frame := quicvarint.Append([]byte{1}, uint64(encoded.Len()))
		frame = append(frame, encoded.Bytes()...)
		n, err := w.raw.Write(frame)
		if err == nil && n != len(frame) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return w.fail(errors.Join(err, w.ctx.Err()))
		}
	}
	w.Release()
	if err := w.ctx.Err(); err != nil {
		return w.fail(err)
	}
	w.stream.CancelRead(quic.StreamErrorCode(http3.ErrCodeNoError))
	if err := w.stream.Close(); err != nil {
		return w.fail(err)
	}
	return nil
}

func (w *HTTP3PacedBody) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.released.Load() {
		return 0, io.ErrClosedPipe
	}
	if w.length >= 0 && (w.written > w.length || int64(len(p)) > w.length-w.written) {
		return 0, http.ErrContentLength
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
		w.written += int64(n)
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
			w.stream.CancelRead(quic.StreamErrorCode(http3.ErrCodeRequestCanceled))
			w.stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
			w.Release()
			if settleErr != nil {
				panic(fmt.Errorf("download pacing: settling grant after panic: %w", settleErr))
			}
			panic(value)
		}
		err = errors.Join(err, grant.Settle(charged))
	}()

	header := quicvarint.Append([]byte{0}, uint64(len(p)))
	headerWritten, err := w.raw.Write(header)
	if err != nil {
		return 0, err
	}
	if headerWritten != len(header) {
		return 0, io.ErrShortWrite
	}
	var remaining atomic.Int64
	remaining.Store(grant.Size())
	n, err = w.raw.WriteWithLimit(p, func(maxBytes int) int {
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
	w.stream.CancelRead(quic.StreamErrorCode(http3.ErrCodeRequestCanceled))
	w.stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
	w.Release()
	return err
}
