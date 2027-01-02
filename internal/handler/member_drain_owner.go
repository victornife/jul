// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"io"
	"net/http"
	"sync"
)

// drainTransportOwner retains the exact admission slot until both the terminal
// response/exchange and the transport-owned request upload have completed.
// RoundTripper may close request bodies asynchronously, including on failure.
type drainTransportOwner struct {
	mu                      sync.Mutex
	uploadPending, terminal bool
	release                 func()
}

func (o *drainTransportOwner) watchUpload(body io.ReadCloser) io.ReadCloser {
	if body == nil || body == http.NoBody {
		return body
	}
	o.mu.Lock()
	o.uploadPending = true
	o.mu.Unlock()
	return drainBodyOnClose(body, func() {
		o.mu.Lock()
		o.uploadPending = false
		o.tryReleaseLocked()
		o.mu.Unlock()
	})
}

func (o *drainTransportOwner) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.terminal = true
	o.tryReleaseLocked()
}

func (o *drainTransportOwner) tryReleaseLocked() {
	if o.terminal && !o.uploadPending && o.release != nil {
		release := o.release
		o.release = nil
		release()
	}
}

type drainCloseBody struct {
	io.ReadCloser
	once sync.Once
	err  error
	done func()
}

func (b *drainCloseBody) Close() error {
	b.once.Do(func() {
		b.err = b.ReadCloser.Close()
		b.done()
	})
	return b.err
}

type drainCloseRWBody struct {
	*drainCloseBody
	io.Writer
}

func drainBodyOnClose(b io.ReadCloser, done func()) io.ReadCloser {
	wrapped := &drainCloseBody{ReadCloser: b, done: done}
	if rw, ok := b.(io.ReadWriteCloser); ok {
		return &drainCloseRWBody{drainCloseBody: wrapped, Writer: rw}
	}
	return wrapped
}
