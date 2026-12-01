// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build brotli && zstd

package middleware_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"math/rand"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	"jul/internal/downloadbudget"
	"jul/internal/middleware"
)

func TestDownloadPacingHTTP2LargeCompressedResponse(t *testing.T) {
	content := make([]byte, 256<<10)
	if _, err := rand.New(rand.NewSource(42)).Read(content); err != nil {
		t.Fatal(err)
	}
	for _, coding := range []string{"gzip", "br", "zstd"} {
		t.Run(coding, func(t *testing.T) {
			compress, err := middleware.NewCompression(middleware.CompressionOptions{
				Encoders: []string{coding}, MinSize: 1, Types: []string{"text/plain"},
			})
			if err != nil {
				t.Fatal(err)
			}
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 1 << 20}, 8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			var selected atomic.Int32
			pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
				WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
				OnSelection: func(selection middleware.DownloadPacingSelection) {
					if selection == middleware.DownloadPacingSelected {
						selected.Add(1)
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			origin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				for offset := 0; offset < len(content); offset += 32 << 10 {
					if _, err := w.Write(content[offset : offset+(32<<10)]); err != nil {
						return
					}
				}
			})
			served := pacing(compress(origin))
			client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
			}))
			req, err := http.NewRequest(http.MethodGet, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept-Encoding", coding)
			start := time.Now()
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err != nil || res.ProtoMajor != 2 || res.StatusCode != http.StatusOK || res.Header.Get("Content-Encoding") != coding {
				t.Fatalf("protocol %s status %d coding %q body %d error %v",
					res.Proto, res.StatusCode, res.Header.Get("Content-Encoding"), len(wire), err)
			}
			var reader io.Reader
			switch coding {
			case "gzip":
				decoder, err := gzip.NewReader(bytes.NewReader(wire))
				if err != nil {
					t.Fatal(err)
				}
				defer decoder.Close()
				reader = decoder
			case "br":
				reader = brotli.NewReader(bytes.NewReader(wire))
			case "zstd":
				decoder, err := zstd.NewReader(bytes.NewReader(wire))
				if err != nil {
					t.Fatal(err)
				}
				defer decoder.Close()
				reader = decoder
			}
			body, err := io.ReadAll(reader)
			if err != nil || !bytes.Equal(body, content) {
				t.Fatalf("decoded body %d, error %v", len(body), err)
			}
			charged := int64(1<<20) - budget.Snapshot().AvailableBytes
			allowance := int64(time.Since(start)/time.Second) + 2
			if selected.Load() != 1 || charged > int64(len(wire)) || charged < int64(len(wire))-allowance {
				t.Fatalf("selected %d, charged %d for %d encoded bytes (refill allowance %d)",
					selected.Load(), charged, len(wire), allowance)
			}
		})
	}
}
