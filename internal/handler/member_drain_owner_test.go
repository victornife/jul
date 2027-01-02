// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

type drainTestDuplex struct {
	bytes.Buffer
	closed atomic.Int32
}

func (d *drainTestDuplex) Close() error {
	d.closed.Add(1)
	return nil
}

func TestMemberDrainTransportOwner(t *testing.T) {
	for _, order := range []string{"terminal-first", "upload-first", "concurrent", "empty"} {
		t.Run(order, func(t *testing.T) {
			var releases atomic.Int32
			o := &drainTransportOwner{release: func() { releases.Add(1) }}
			if order == "empty" {
				if body := o.watchUpload(http.NoBody); body != http.NoBody {
					t.Fatal("empty body unexpectedly wrapped")
				}
				o.finish()
				o.finish()
				if releases.Load() != 1 {
					t.Fatal("empty release count", releases.Load())
				}
				return
			}
			raw := &drainTestDuplex{}
			body := o.watchUpload(raw)
			rw, ok := body.(io.ReadWriteCloser)
			if !ok {
				t.Fatal("duplex interface lost")
			}
			if _, err := rw.Write([]byte("already uploaded")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadAll(rw); err != nil {
				t.Fatal(err)
			}
			// EOF/known length alone is not terminal transport cleanup.
			if releases.Load() != 0 {
				t.Fatal("released at EOF")
			}
			switch order {
			case "terminal-first":
				o.finish()
				if releases.Load() != 0 {
					t.Fatal("released before upload Close")
				}
				_ = rw.Close()
			case "upload-first":
				_ = rw.Close()
				if releases.Load() != 0 {
					t.Fatal("released before terminal response")
				}
				o.finish()
			case "concurrent":
				var wg sync.WaitGroup
				wg.Add(2)
				go func() { defer wg.Done(); o.finish() }()
				go func() { defer wg.Done(); _ = rw.Close() }()
				wg.Wait()
			}
			o.finish()
			_ = rw.Close()
			if releases.Load() != 1 || raw.closed.Load() != 1 {
				t.Fatalf("release=%d close=%d", releases.Load(), raw.closed.Load())
			}
		})
	}
}
