// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/cache"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/handler"
	"jul/internal/middleware"
)

func TestDownloadPacingStaticAndProxyPaths(t *testing.T) {
	runDownloadPacingPaths(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func TestDownloadPacingCachePaths(t *testing.T) {
	runDownloadPacingCachePaths(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func TestDownloadPacingHTTP2CompressionProbePassthrough(t *testing.T) {
	content := bytes.Repeat([]byte("x"), 92<<10)
	compress, err := middleware.NewCompression(middleware.CompressionOptions{
		Encoders: []string{"gzip"}, MinSize: 64 << 10, Types: []string{"text/plain"},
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
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		if _, err := w.Write(content[:60<<10]); err != nil {
			return
		}
		_, _ = w.Write(content[60<<10:])
	})
	served := pacing(compress(origin))
	client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}))
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.ProtoMajor != 2 || res.StatusCode != http.StatusOK ||
		res.Header.Get("Content-Encoding") != "" || !bytes.Equal(body, content) {
		t.Fatalf("protocol %s status %d coding %q body %d error %v",
			res.Proto, res.StatusCode, res.Header.Get("Content-Encoding"), len(body), err)
	}
	charged := int64(1<<20) - budget.Snapshot().AvailableBytes
	allowance := int64(time.Since(start)/time.Second) + 2
	if selected.Load() != 1 || charged > int64(len(body)) || charged < int64(len(body))-allowance {
		t.Fatalf("selected %d, charged %d for %d body bytes (refill allowance %d)",
			selected.Load(), charged, len(body), allowance)
	}
}

func TestDownloadPacingHTTP2LargeDirectoryListing(t *testing.T) {
	dir := t.TempDir()
	for i := range 600 {
		name := fmt.Sprintf("%04d-%s", i, strings.Repeat("x", 100))
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	static, err := handler.NewStatic(config.ServerConfig{}, config.LocationConfig{
		Root: dir, DirectoryListing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer static.(io.Closer).Close()
	baseline := httptest.NewRecorder()
	static.ServeHTTP(baseline, httptest.NewRequest(http.MethodGet, "/", nil))
	want := baseline.Body.Bytes()
	if baseline.Code != http.StatusOK || len(want) <= int(downloadbudget.MaxChunk) {
		t.Fatalf("baseline status %d, listing size %d", baseline.Code, len(want))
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
	served := pacing(static)
	client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}))
	start := time.Now()
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.ProtoMajor != 2 || res.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
		t.Fatalf("protocol %s status %d body %d error %v", res.Proto, res.StatusCode, len(body), err)
	}
	charged := int64(1<<20) - budget.Snapshot().AvailableBytes
	allowance := int64(time.Since(start)/time.Second) + 2
	if selected.Load() != 1 || charged > int64(len(body)) || charged < int64(len(body))-allowance {
		t.Fatalf("selected %d, charged %d for %d body bytes (refill allowance %d)",
			selected.Load(), charged, len(body), allowance)
	}
}

func TestDownloadPacingHTTP2LargeErrorPageRedirect(t *testing.T) {
	target := "https://example.test/?" + strings.Repeat("&x=1", 16000)
	pages, err := handler.NewErrorPages(map[string]string{"404": target})
	if err != nil {
		t.Fatal(err)
	}
	render := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages.Render(w, r, http.StatusNotFound)
	})
	baseline := httptest.NewRecorder()
	render.ServeHTTP(baseline, httptest.NewRequest(http.MethodGet, "/", nil))
	want := baseline.Body.Bytes()
	if baseline.Code != http.StatusFound || len(want) <= int(downloadbudget.MaxChunk) {
		t.Fatalf("baseline status %d, body size %d", baseline.Code, len(want))
	}
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1 << 20, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	client, serverURL := startPacingHTTP12(true)(t, pacing(render))
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Get(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if readErr != nil || res.ProtoMajor != 2 || res.StatusCode != http.StatusFound ||
		res.Header.Get("Location") != target || !bytes.Equal(body, want) {
		t.Fatalf("protocol %s status %d body %d, location length %d, error %v",
			res.Proto, res.StatusCode, len(body), len(res.Header.Get("Location")), readErr)
	}
}

func TestDownloadPacingHTTP2LargeCacheRevalidation(t *testing.T) {
	content := bytes.Repeat([]byte("x"), 256<<10)
	var origins, selected atomic.Int32
	origin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		origins.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		for offset := 0; offset < len(content); offset += 32 << 10 {
			if _, err := w.Write(content[offset : offset+(32<<10)]); err != nil {
				return
			}
		}
	})
	store, err := cache.New(config.CacheConfig{
		Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 1 << 20}, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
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
	served := pacing(store.HandlerForRoute(origin, cache.CompileRouteCacheConfig("revalidate", false, nil)))
	client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}))
	start := time.Now()
	for i := range 2 {
		request, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			request.Header.Set("Cache-Control", "no-cache")
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
			t.Fatalf("request %d protocol %s status %d body %d error %v",
				i, response.Proto, response.StatusCode, len(body), err)
		}
	}
	charged := int64(1<<20) - budget.Snapshot().AvailableBytes
	allowance := int64(time.Since(start)/time.Second) + 2
	if origins.Load() != 2 || selected.Load() != 2 || charged > 2*int64(len(content)) || charged < 2*int64(len(content))-allowance {
		t.Fatalf("origins %d selected %d charged %d for %d body bytes (refill allowance %d)",
			origins.Load(), selected.Load(), charged, 2*len(content), allowance)
	}
}

type pacingWriteSizeObserver struct {
	http.ResponseWriter
	max *atomic.Int64
}

func (w pacingWriteSizeObserver) Write(p []byte) (int, error) {
	for old := w.max.Load(); int64(len(p)) > old; old = w.max.Load() {
		if w.max.CompareAndSwap(old, int64(len(p))) {
			break
		}
	}
	return w.ResponseWriter.Write(p)
}

func TestDownloadPacingCacheHitWritesStayUnchangedWithoutPacing(t *testing.T) {
	const size = 256 << 10
	content := bytes.Repeat([]byte("x"), size)
	origin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Content-Length", fmt.Sprint(size))
		_, _ = w.Write(content)
	})
	store, err := cache.New(config.CacheConfig{
		Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute), RangeEnabled: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cached := store.HandlerForRoute(origin, cache.CompileRouteCacheConfig("atomic-bound", false, nil))
	var maxWrite atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cached.ServeHTTP(pacingWriteSizeObserver{ResponseWriter: w, max: &maxWrite}, r)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	for _, variant := range []struct {
		name, cache, rangeHeader string
		want                     []byte
		status                   int
		wantWrite                int64
	}{
		{name: "fill", cache: "MISS", want: content, status: http.StatusOK},
		{name: "hit", cache: "HIT", want: content, status: http.StatusOK, wantWrite: size},
		{name: "range", cache: "HIT", rangeHeader: "bytes=0-131071", want: content[:128<<10], status: http.StatusPartialContent, wantWrite: 128 << 10},
	} {
		maxWrite.Store(0)
		request, err := http.NewRequest(http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if variant.rangeHeader != "" {
			request.Header.Set("Range", variant.rangeHeader)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.ProtoMajor != 2 || response.StatusCode != variant.status ||
			response.Header.Get("X-Cache") != variant.cache || !bytes.Equal(body, variant.want) {
			t.Fatalf("%s: protocol %s status %d cache %q body %d error %v",
				variant.name, response.Proto, response.StatusCode, response.Header.Get("X-Cache"), len(body), err)
		}
		if variant.wantWrite != 0 && maxWrite.Load() != variant.wantWrite {
			t.Fatalf("%s largest write = %d, want %d", variant.name, maxWrite.Load(), variant.wantWrite)
		}
	}
}

func TestDownloadPacingHTTP2LargeMemoryCacheHitAndRange(t *testing.T) {
	const size = 256 << 10
	content := make([]byte, size)
	if _, err := rand.New(rand.NewSource(42)).Read(content); err != nil {
		t.Fatal(err)
	}
	origin := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Content-Length", fmt.Sprint(size))
		w.Header().Set("Content-Type", "text/plain")
		for offset := 0; offset < len(content); offset += 32 << 10 {
			if _, err := w.Write(content[offset : offset+(32<<10)]); err != nil {
				return
			}
		}
	})
	store, err := cache.New(config.CacheConfig{
		Enabled: true, MemoryMaxSize: 1 << 20, MaxEntrySize: 1 << 20,
		DefaultTTL: config.Duration(time.Minute), RangeEnabled: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	served := store.HandlerForRoute(origin, cache.CompileRouteCacheConfig("large-atomic", false, nil))
	const burst = 2 << 20
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	var selections atomic.Int64
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
		OnSelection: func(s middleware.DownloadPacingSelection) {
			if s == middleware.DownloadPacingSelected {
				selections.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	compress, err := middleware.NewCompression(middleware.CompressionOptions{
		Encoders: []string{"gzip"}, MinSize: 1, Types: []string{"text/plain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	served = pacing(compress(served))
	client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}))
	start := time.Now()
	var wireBytes int64
	for _, variant := range []struct {
		name, cache, rangeHeader string
		want                     []byte
		status                   int
		gzip                     bool
	}{
		{name: "fill", cache: "MISS", want: content, status: http.StatusOK},
		{name: "hit", cache: "HIT", want: content, status: http.StatusOK},
		{name: "range", cache: "HIT", rangeHeader: "bytes=0-131071", want: content[:128<<10], status: http.StatusPartialContent},
		{name: "compressed-hit", cache: "HIT", gzip: true, want: content, status: http.StatusOK},
	} {
		t.Run(variant.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, url+"/file", nil)
			if err != nil {
				t.Fatal(err)
			}
			if variant.rangeHeader != "" {
				req.Header.Set("Range", variant.rangeHeader)
			}
			if variant.gzip {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			wire, readErr := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			wireBytes += int64(len(wire))
			body := wire
			if variant.gzip {
				if got := res.Header.Get("Content-Encoding"); got != "gzip" {
					t.Fatalf("Content-Encoding = %q, want gzip", got)
				}
				reader, err := gzip.NewReader(bytes.NewReader(wire))
				if err != nil {
					t.Fatal(err)
				}
				body, readErr = io.ReadAll(reader)
				_ = reader.Close()
			}
			if readErr != nil || res.ProtoMajor != 2 || res.StatusCode != variant.status ||
				res.Header.Get("X-Cache") != variant.cache || !bytes.Equal(body, variant.want) {
				t.Fatalf("protocol %s status %d cache %q body %d error %v",
					res.Proto, res.StatusCode, res.Header.Get("X-Cache"), len(body), readErr)
			}
		})
	}
	charged := burst - budget.Snapshot().AvailableBytes
	if selections.Load() != 4 || charged > wireBytes || wireBytes-charged > int64(time.Since(start)/time.Second)+2 {
		t.Fatalf("selected = %d, charged = %d, content-encoded bytes = %d", selections.Load(), charged, wireBytes)
	}
}

func TestDownloadPacingHTTP2LargeErrorPage(t *testing.T) {
	content := bytes.Repeat([]byte("error-page"), 16<<10)
	path := filepath.Join(t.TempDir(), "error.html")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	pages, err := handler.NewErrorPages(map[string]string{"404": path})
	if err != nil {
		t.Fatal(err)
	}
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 1 << 20}, 8, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	served := pacing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages.Render(w, r, http.StatusNotFound)
	}))
	client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
	}))
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.ProtoMajor != 2 || res.StatusCode != http.StatusNotFound || !bytes.Equal(body, content) {
		t.Fatalf("protocol %s status %d body %d error %v", res.Proto, res.StatusCode, len(body), err)
	}
}

func TestDownloadPacingHTTP2GeneratedOverlongParity(t *testing.T) {
	dir := t.TempDir()
	for i := range 600 {
		name := fmt.Sprintf("%04d-%s", i, strings.Repeat("x", 100))
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	static, err := handler.NewStatic(config.ServerConfig{}, config.LocationConfig{Root: dir, DirectoryListing: true})
	if err != nil {
		t.Fatal(err)
	}
	defer static.(io.Closer).Close()
	pagePath := filepath.Join(t.TempDir(), "error.html")
	if err := os.WriteFile(pagePath, bytes.Repeat([]byte("x"), 160<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	pages, err := handler.NewErrorPages(map[string]string{"404": pagePath})
	if err != nil {
		t.Fatal(err)
	}
	overlong := bytes.Repeat([]byte("x"), 160<<10)
	for _, tc := range []struct {
		name string
		h    http.Handler
	}{
		{"listing", static},
		{"direct-single-write", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(overlong)
		})},
		{"error-page", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pages.Render(w, r, http.StatusNotFound)
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received [2]int
			for i, paced := range []bool{false, true} {
				t.Run(fmt.Sprint(paced), func(t *testing.T) {
					budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 1 << 20}, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					defer budget.Close()
					h := tc.h
					if paced {
						mw, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
							WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
							OnSelection: func(middleware.DownloadPacingSelection) {},
						})
						if err != nil {
							t.Fatal(err)
						}
						h = mw(h)
					}
					client, url := startPacingHTTP12(true)(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Length", fmt.Sprint(downloadbudget.MaxChunk+1000))
						h.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
					}))
					response, err := client.Get(url)
					if err != nil {
						t.Fatal(err)
					}
					body, readErr := io.ReadAll(response.Body)
					_ = response.Body.Close()
					if response.ProtoMajor != 2 || readErr == nil {
						t.Fatalf("overlong response delivered %d bytes, error %v", len(body), readErr)
					}
					received[i] = len(body)
				})
			}
			if received[0] != int(downloadbudget.MaxChunk)+1000 || received[1] != received[0] {
				t.Fatalf("malformed Content-Length delivery differed: unpaced %d bytes, paced %d bytes", received[0], received[1])
			}
		})
	}
}

func TestDownloadPacingCoalescedCachePaths(t *testing.T) {
	runDownloadPacingCoalescedCachePaths(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func TestDownloadPacingProxyOverlongOrigin(t *testing.T) {
	runDownloadPacingProxyOverlongOrigin(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func TestDownloadPacingProxyOverlongHTTP2Origin(t *testing.T) {
	runDownloadPacingProxyOverlongHTTP2Origin(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func TestDownloadPacingProxyShortHTTP2Origin(t *testing.T) {
	runDownloadPacingProxyShortHTTP2Origin(t, []pacingPathProtocol{
		{name: "h1", major: 1, start: startPacingHTTP12(false)},
		{name: "h2", major: 2, start: startPacingHTTP12(true)},
	})
}

func runDownloadPacingProxyShortHTTP2Origin(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	body := bytes.Repeat([]byte("abcd"), 25)
	var requests atomic.Int64
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("origin protocol = %s, want HTTP/2", r.Proto)
		}
		requests.Add(1)
		w.Header().Set("Content-Length", "1000")
		w.Header().Set("Cache-Control", "public, max-age=60")
		if _, err := w.Write(body); err != nil {
			t.Errorf("origin write: %v", err)
		}
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()
	caPath := filepath.Join(t.TempDir(), "origin.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range protocols {
		t.Run(protocol.name, func(t *testing.T) {
			for _, pacedMode := range []bool{false, true} {
				t.Run(fmt.Sprintf("paced-%t", pacedMode), func(t *testing.T) {
					proxy, err := handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{
						ProxyPass: origin.URL, BackendTLS: &config.BackendTLSConfig{CAMode: "file_only", CAFile: caPath},
					}, nil, nil, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					if closer, ok := proxy.(io.Closer); ok {
						defer closer.Close()
					}
					store, err := cache.New(config.CacheConfig{
						Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute),
					}, nil)
					if err != nil {
						t.Fatal(err)
					}
					served := store.HandlerForRoute(proxy, cache.CompileRouteCacheConfig("short-h2-origin", false, nil).WithProxyVaryGuard(nil, true))
					const burst = int64(1 << 20)
					budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					defer budget.Close()
					opts := middleware.DownloadPacingOptions{
						WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
						OnSelection: func(middleware.DownloadPacingSelection) {},
					}
					if protocol.major == 3 {
						opts.HTTP3Eligible = func(*http.Request) bool { return true }
						opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
					}
					pacing, err := middleware.DownloadPacing(budget, opts)
					if err != nil {
						t.Fatal(err)
					}
					if pacedMode {
						served = pacing(served)
					}
					client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						served.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
					}))
					before := requests.Load()
					for range 2 {
						res, err := client.Get(url + "/file")
						if err != nil {
							if !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "INTERNAL_ERROR") {
								t.Fatalf("request failed unexpectedly: %v", err)
							}
							continue
						}
						got, readErr := io.ReadAll(res.Body)
						res.Body.Close()
						if res.ProtoMajor != protocol.major || res.StatusCode != http.StatusOK ||
							res.ContentLength != 1000 || len(got) > len(body) || !bytes.Equal(got, body[:len(got)]) {
							t.Fatalf("response: protocol=%s status=%d length=%d body=%q headers=%v error=%v", res.Proto, res.StatusCode, res.ContentLength, got, res.Header, readErr)
						}
						if readErr == nil || (!errors.Is(readErr, io.ErrUnexpectedEOF) && !strings.Contains(readErr.Error(), "INTERNAL_ERROR")) {
							t.Fatalf("expected truncation error, got %v", readErr)
						}
						if res.Header.Get("X-Cache") == "HIT" {
							t.Fatal("served a truncated response from cache")
						}
					}
					if got := requests.Load() - before; got != 2 {
						t.Fatalf("HTTP/2 origin requests = %d, want two uncached responses", got)
					}
				})
			}
		})
	}
}

func runDownloadPacingProxyOverlongHTTP2Origin(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	body := bytes.Repeat([]byte("abcd"), 2048)
	var h2Requests atomic.Int64
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 {
			h2Requests.Add(1)
		}
		w.Header().Set("Content-Length", "100")
		w.Header().Set("Cache-Control", "public, max-age=60")
		if n, err := w.Write(body); (n != len(body) || err != nil) && (n != 0 || err == nil || !strings.Contains(err.Error(), "http2: stream closed")) {
			t.Errorf("origin write: %d, %v", n, err)
		}
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()
	caPath := filepath.Join(t.TempDir(), "origin.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, protocol := range protocols {
		for _, cached := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cache-%t", protocol.name, cached), func(t *testing.T) {
				proxy, err := handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{
					ProxyPass:  origin.URL,
					BackendTLS: &config.BackendTLSConfig{CAMode: "file_only", CAFile: caPath},
				}, nil, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if closer, ok := proxy.(io.Closer); ok {
					defer closer.Close()
				}
				served := proxy
				if cached {
					store, err := cache.New(config.CacheConfig{
						Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute),
					}, nil)
					if err != nil {
						t.Fatal(err)
					}
					served = store.HandlerForRoute(proxy, cache.CompileRouteCacheConfig("overlong-h2-origin", false, nil).WithProxyVaryGuard(nil, true))
				}
				const burst = int64(1 << 20)
				budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
				if err != nil {
					t.Fatal(err)
				}
				defer budget.Close()
				opts := middleware.DownloadPacingOptions{
					WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
					OnSelection: func(middleware.DownloadPacingSelection) {},
				}
				if protocol.major == 3 {
					opts.HTTP3Eligible = func(*http.Request) bool { return true }
					opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
				}
				pacing, err := middleware.DownloadPacing(budget, opts)
				if err != nil {
					t.Fatal(err)
				}
				paced := pacing(served)
				client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					recorded := middleware.NewRecorder(w).Writer()
					if r.URL.Path == "/paced" {
						paced.ServeHTTP(recorded, r)
					} else {
						served.ServeHTTP(recorded, r)
					}
				}))
				before := h2Requests.Load()
				count := 1
				if cached {
					count = 2
				}
				for _, path := range []string{"/raw", "/paced"} {
					for i := 0; i < count; i++ {
						res, err := client.Get(url + path)
						if err != nil {
							if !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "INTERNAL_ERROR") {
								t.Fatalf("%s request failed unexpectedly: %v", path, err)
							}
							continue
						}
						got, readErr := io.ReadAll(res.Body)
						res.Body.Close()
						if res.ProtoMajor != protocol.major || res.StatusCode != http.StatusOK ||
							res.ContentLength != 100 || len(got) > 100 || !bytes.Equal(got, body[:len(got)]) {
							t.Fatalf("%s response: protocol=%s status=%d length=%d body=%d error=%v", path, res.Proto, res.StatusCode, res.ContentLength, len(got), readErr)
						}
						if readErr == nil && len(got) != 100 {
							t.Fatalf("%s completed with only %d bytes", path, len(got))
						}
						if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !strings.Contains(readErr.Error(), "INTERNAL_ERROR") {
							t.Fatalf("%s failed unexpectedly while reading: %v", path, readErr)
						}
						if cached && protocol.major == 3 && i == 1 && res.Header.Get("X-Cache") != "HIT" {
							t.Fatalf("%s second request cache status = %q, want HIT", path, res.Header.Get("X-Cache"))
						}
					}
				}
				want := int64(2 * count)
				if cached && protocol.major == 3 {
					want = 2
				}
				if got := h2Requests.Load() - before; got != want {
					t.Fatalf("HTTP/2 origin requests = %d, want %d", got, want)
				}
			})
		}
	}
}

func runDownloadPacingProxyOverlongOrigin(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	body := bytes.Repeat([]byte("abcd"), 2048)
	for _, protocol := range protocols {
		for _, cached := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cache-%t", protocol.name, cached), func(t *testing.T) {
				var origins atomic.Int64
				origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					origins.Add(1)
					conn, buf, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Errorf("hijack origin: %v", err)
						return
					}
					defer conn.Close()
					if _, err := fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\nCache-Control: public, max-age=60\r\nConnection: close\r\n\r\n%s", body); err != nil {
						t.Errorf("write origin: %v", err)
						return
					}
					if err := buf.Flush(); err != nil {
						t.Errorf("flush origin: %v", err)
					}
				}))
				defer origin.Close()
				proxy, err := handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: origin.URL}, nil, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if closer, ok := proxy.(io.Closer); ok {
					defer closer.Close()
				}
				served := proxy
				if cached {
					store, err := cache.New(config.CacheConfig{
						Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute),
					}, nil)
					if err != nil {
						t.Fatal(err)
					}
					served = store.HandlerForRoute(proxy, cache.CompileRouteCacheConfig("overlong-origin", false, nil).WithProxyVaryGuard(nil, true))
				}
				const burst = int64(1 << 20)
				budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
				if err != nil {
					t.Fatal(err)
				}
				defer budget.Close()
				opts := middleware.DownloadPacingOptions{
					WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
					OnSelection: func(middleware.DownloadPacingSelection) {},
				}
				if protocol.major == 3 {
					opts.HTTP3Eligible = func(*http.Request) bool { return true }
					opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
				}
				pacing, err := middleware.DownloadPacing(budget, opts)
				if err != nil {
					t.Fatal(err)
				}
				paced := pacing(served)
				client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					paced.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
				}))
				for i := 0; i < 2; i++ {
					res, err := client.Get(url + "/file")
					if err != nil {
						t.Fatal(err)
					}
					got, err := io.ReadAll(res.Body)
					res.Body.Close()
					if err != nil {
						t.Fatal(err)
					}
					if res.ProtoMajor != protocol.major || res.StatusCode != http.StatusOK ||
						res.ContentLength != 100 || !bytes.Equal(got, body[:100]) {
						t.Fatalf("response: protocol=%s status=%d length=%d body=%d", res.Proto, res.StatusCode, res.ContentLength, len(got))
					}
					if cached && i == 1 && res.Header.Get("X-Cache") != "HIT" {
						t.Fatalf("second response was not a cache hit: %q", res.Header.Get("X-Cache"))
					}
				}
				wantOrigins := int64(2)
				if cached {
					wantOrigins = 1
				}
				if got := origins.Load(); got != wantOrigins {
					t.Fatalf("origin requests = %d, want %d", got, wantOrigins)
				}
				if charged := burst - budget.Snapshot().AvailableBytes; charged < 199 || charged > 200 {
					t.Fatalf("charged %d for 200 downstream bytes", charged)
				}
			})
		}
	}
}

type pacingPathProtocol struct {
	name  string
	major int
	start func(*testing.T, http.Handler) (*http.Client, string)
}

func startPacingHTTP12(h2 bool) func(*testing.T, http.Handler) (*http.Client, string) {
	return func(t *testing.T, handler http.Handler) (*http.Client, string) {
		t.Helper()
		server := httptest.NewUnstartedServer(handler)
		server.EnableHTTP2 = h2
		server.StartTLS()
		t.Cleanup(server.Close)
		client := server.Client()
		client.Transport.(*http.Transport).DisableCompression = true
		return client, server.URL
	}
}

func runDownloadPacingPaths(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	content := make([]byte, 256<<10)
	if _, err := rand.New(rand.NewSource(42)).Read(content); err != nil {
		t.Fatal(err)
	}

	modtime := time.Unix(1700000000, 0).UTC()
	dir := t.TempDir()
	path := filepath.Join(dir, "download.txt")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modtime, modtime); err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		http.ServeContent(w, r, "download.txt", modtime, bytes.NewReader(content))
	}))
	defer origin.Close()

	for _, protocol := range protocols {
		for _, action := range []string{"static", "proxy"} {
			for _, variant := range []string{"plain", "gzip", "range", "range-multi", "range-mismatch", "head"} {
				t.Run(protocol.name+"/"+action+"/"+variant, func(t *testing.T) {
					var served http.Handler
					var err error
					if action == "static" {
						served, err = handler.NewStatic(config.ServerConfig{}, config.LocationConfig{Root: dir})
					} else {
						served, err = handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: origin.URL}, nil, nil, nil, nil)
					}
					if err != nil {
						t.Fatal(err)
					}
					if closer, ok := served.(io.Closer); ok {
						defer closer.Close()
					}
					compress, err := middleware.NewCompression(middleware.CompressionOptions{
						Encoders: []string{"gzip"}, MinSize: 1, Types: []string{"text/plain"},
					})
					if err != nil {
						t.Fatal(err)
					}
					const burst = int64(1 << 20)
					budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					defer budget.Close()
					selections := make(chan middleware.DownloadPacingSelection, 1)
					opts := middleware.DownloadPacingOptions{WaitTimeout: 2 * time.Second,
						WriteTimeout: 5 * time.Second, OnSelection: func(s middleware.DownloadPacingSelection) { selections <- s },
					}
					if protocol.major == 3 {
						opts.HTTP3Eligible = func(*http.Request) bool { return true }
						opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
					}
					pacing, err := middleware.DownloadPacing(budget, opts)
					if err != nil {
						t.Fatal(err)
					}
					paced := pacing(compress(served))
					done := make(chan struct{})
					client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						defer close(done)
						paced.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
					}))
					method := http.MethodGet
					if variant == "head" {
						method = http.MethodHead
					}
					req, err := http.NewRequest(method, url+"/download.txt", nil)
					if err != nil {
						t.Fatal(err)
					}
					if variant == "gzip" {
						req.Header.Set("Accept-Encoding", "gzip")
					}
					switch variant {
					case "range":
						req.Header.Set("Range", "bytes=1024-8191")
						req.Header.Set("If-Range", modtime.Format(http.TimeFormat))
					case "range-multi":
						req.Header.Set("Range", "bytes=0-31,2048-4095")
					case "range-mismatch":
						req.Header.Set("Range", "bytes=1024-8191")
						req.Header.Set("If-Range", `"stale"`)
					}
					start := time.Now()
					res, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					wire, err := io.ReadAll(res.Body)
					res.Body.Close()
					if err != nil {
						t.Fatal(err)
					}
					if res.ProtoMajor != protocol.major {
						t.Fatalf("unexpected protocol: %s", res.Proto)
					}
					wantStatus, want := http.StatusOK, content
					switch variant {
					case "range":
						wantStatus, want = http.StatusPartialContent, content[1024:8192]
					case "range-multi":
						wantStatus = http.StatusPartialContent
					case "head":
						want = nil
					}
					if res.StatusCode != wantStatus {
						t.Fatalf("status = %d, want %d", res.StatusCode, wantStatus)
					}
					body := wire
					if variant == "gzip" {
						if res.Header.Get("Content-Encoding") != "gzip" {
							t.Fatalf("content encoding = %q", res.Header.Get("Content-Encoding"))
						}
						reader, err := gzip.NewReader(bytes.NewReader(wire))
						if err != nil {
							t.Fatal(err)
						}
						body, err = io.ReadAll(reader)
						if err != nil {
							t.Fatal(err)
						}
						if err := reader.Close(); err != nil {
							t.Fatal(err)
						}
					}
					if variant == "range-multi" {
						mediaType, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
						if err != nil || mediaType != "multipart/byteranges" || params["boundary"] == "" {
							t.Fatalf("invalid multipart Content-Type %q: %v", res.Header.Get("Content-Type"), err)
						}
						reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
						for _, part := range []struct {
							contentRange string
							data         []byte
						}{
							{fmt.Sprintf("bytes 0-31/%d", len(content)), content[:32]},
							{fmt.Sprintf("bytes 2048-4095/%d", len(content)), content[2048:4096]},
						} {
							next, err := reader.NextPart()
							if err != nil {
								t.Fatal(err)
							}
							got, err := io.ReadAll(next)
							if err != nil || next.Header.Get("Content-Range") != part.contentRange || !bytes.Equal(got, part.data) {
								t.Fatalf("invalid multipart range %q: %v", next.Header.Get("Content-Range"), err)
							}
						}
						if _, err := reader.NextPart(); err != io.EOF {
							t.Fatalf("unexpected extra multipart data: %v", err)
						}
						if res.ContentLength != int64(len(wire)) {
							t.Fatalf("multipart length = %d, received %d bytes", res.ContentLength, len(wire))
						}
					} else if !bytes.Equal(body, want) {
						t.Fatalf("decoded body differs: got %d bytes, want %d", len(body), len(want))
					}
					expected := middleware.DownloadPacingSelected
					if variant == "head" {
						expected = middleware.DownloadPacingBypassedHEAD
					}
					selected := <-selections
					if selected != expected {
						t.Fatalf("selection = %v, want %v", selected, expected)
					}
					<-done
					charged := burst - budget.Snapshot().AvailableBytes
					refillAllowance := int64(time.Since(start)/time.Second) + 1
					if charged > int64(len(wire)) || charged < int64(len(wire))-refillAllowance {
						t.Fatalf("charged %d for %d encoded bytes (refill allowance %d)", charged, len(wire), refillAllowance)
					}
				})
			}
		}
	}
}

func runDownloadPacingCachePaths(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	content := bytes.Repeat([]byte("download content "), 2000)
	for _, protocol := range protocols {
		t.Run(protocol.name, func(t *testing.T) {
			var originCalls, originRanges atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originCalls.Add(1)
				if r.Header.Get("Range") != "" {
					originRanges.Add(1)
				}

				w.Header().Set("Cache-Control", "public, max-age=60")
				w.Header().Set("Content-Type", "text/plain")
				http.ServeContent(w, r, "file.txt", time.Unix(1700000000, 0), bytes.NewReader(content))
			}))
			defer origin.Close()
			proxy, err := handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: origin.URL}, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if closer, ok := proxy.(io.Closer); ok {
				defer closer.Close()
			}
			store, err := cache.New(config.CacheConfig{
				Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute), RangeEnabled: true,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			cached := store.HandlerForRoute(proxy, cache.CompileRouteCacheConfig("pacing-test", false, nil).WithProxyVaryGuard(nil, true))
			compress, err := middleware.NewCompression(middleware.CompressionOptions{
				Encoders: []string{"gzip"}, MinSize: 1, Types: []string{"text/plain"},
			})
			if err != nil {
				t.Fatal(err)
			}
			const burst = int64(1 << 20)
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			opts := middleware.DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second, OnSelection: func(middleware.DownloadPacingSelection) {}}
			if protocol.major == 3 {
				opts.HTTP3Eligible = func(*http.Request) bool { return true }
				opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
			}
			pacing, err := middleware.DownloadPacing(budget, opts)
			if err != nil {
				t.Fatal(err)
			}
			paced := pacing(compress(cached))
			done := make(chan struct{}, 4)
			client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { done <- struct{}{} }()
				paced.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
			}))
			start := time.Now()
			var chargedBytes int64
			for _, variant := range []string{"miss", "gzip-hit", "range-hit", "cold-range"} {
				path := "/file.txt"
				if variant == "cold-range" {
					path = "/cold.txt"
				}
				req, err := http.NewRequest(http.MethodGet, url+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if variant == "gzip-hit" {
					req.Header.Set("Accept-Encoding", "gzip")
				}
				if variant == "range-hit" || variant == "cold-range" {
					req.Header.Set("Range", "bytes=1024-8191")
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				wire, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				<-done
				wantCache := "HIT"
				switch variant {
				case "miss", "cold-range":
					wantCache = "MISS"
				}
				if res.Header.Get("X-Cache") != wantCache {
					t.Fatalf("%s cache = %q, want %s", variant, res.Header.Get("X-Cache"), wantCache)
				}
				body, want, wantStatus := wire, content, http.StatusOK
				switch variant {
				case "gzip-hit":
					if res.Header.Get("Content-Encoding") != "gzip" {
						t.Fatalf("gzip hit encoding = %q", res.Header.Get("Content-Encoding"))
					}
					reader, err := gzip.NewReader(bytes.NewReader(wire))
					if err != nil {
						t.Fatal(err)
					}
					body, err = io.ReadAll(reader)
					if err != nil {
						t.Fatal(err)
					}
					if err := reader.Close(); err != nil {
						t.Fatal(err)
					}
				case "range-hit", "cold-range":
					want, wantStatus = content[1024:8192], http.StatusPartialContent
				}
				if res.StatusCode != wantStatus || !bytes.Equal(body, want) {
					t.Fatalf("%s status %d, body size %d", variant, res.StatusCode, len(body))
				}
				chargedBytes += int64(len(wire))
			}
			if got := originCalls.Load(); got != 2 || originRanges.Load() != 0 {
				t.Fatalf("origin requests = %d, ranged requests = %d; want 2 full fills", got, originRanges.Load())
			}
			charged := burst - budget.Snapshot().AvailableBytes
			allowance := int64(time.Since(start)/time.Second) + 1
			if charged > chargedBytes || charged < chargedBytes-allowance {
				t.Fatalf("charged %d for %d encoded client bytes (refill allowance %d)", charged, chargedBytes, allowance)
			}
		})
	}
}

func runDownloadPacingCoalescedCachePaths(t *testing.T, protocols []pacingPathProtocol) {
	t.Helper()
	const clients = 3
	content := bytes.Repeat([]byte("coalesced response "), 2000)
	for _, protocol := range protocols {
		t.Run(protocol.name, func(t *testing.T) {
			originStarted := make(chan struct{})
			releaseOrigin := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseOrigin) }) }
			var originCalls atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if originCalls.Add(1) == 1 {
					close(originStarted)
				}
				<-releaseOrigin
				w.Header().Set("Cache-Control", "public, max-age=60")
				_, _ = w.Write(content)
			}))
			defer origin.Close()
			defer release()
			proxy, err := handler.NewProxy(context.Background(), config.ServerConfig{}, config.LocationConfig{ProxyPass: origin.URL}, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if closer, ok := proxy.(io.Closer); ok {
				defer closer.Close()
			}
			store, err := cache.New(config.CacheConfig{
				Enabled: true, MemoryMaxSize: 1 << 20, DefaultTTL: config.Duration(time.Minute),
				Lock: true, LockTimeout: config.Duration(10 * time.Second),
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			waiting := make(chan struct{}, clients-1)
			store.SetFillLockObserver(func(outcome string) {
				if outcome == "wait" {
					waiting <- struct{}{}
				}
			})
			cached := store.HandlerForRoute(proxy, cache.CompileRouteCacheConfig("coalesced-test", false, nil).WithProxyVaryGuard(nil, true))
			const burst = int64(1 << 20)
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			opts := middleware.DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second, OnSelection: func(middleware.DownloadPacingSelection) {}}
			if protocol.major == 3 {
				opts.HTTP3Eligible = func(*http.Request) bool { return true }
				opts.HTTP3Contract = &middleware.DownloadPacingHTTP3Contract{ConfiguredBurst: burst}
			}
			pacing, err := middleware.DownloadPacing(budget, opts)
			if err != nil {
				t.Fatal(err)
			}
			paced := pacing(cached)
			served := make(chan struct{}, clients)
			client, url := protocol.start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { served <- struct{}{} }()
				paced.ServeHTTP(middleware.NewRecorder(w).Writer(), r)
			}))
			type result struct {
				status, major int
				state         string
				body          []byte
				err           error
			}
			results := make(chan result, clients)
			request := func() {
				res, err := client.Get(url + "/file.txt")
				if err != nil {
					results <- result{err: err}
					return
				}
				body, err := io.ReadAll(res.Body)
				closeErr := res.Body.Close()
				if err == nil {
					err = closeErr
				}
				results <- result{status: res.StatusCode, major: res.ProtoMajor, state: res.Header.Get("X-Cache"), body: body, err: err}
			}
			start := time.Now()
			go request()
			select {
			case <-originStarted:
			case <-time.After(3 * time.Second):
				t.Fatal("origin fill did not begin")
			}
			for i := 1; i < clients; i++ {
				go request()
			}
			for i := 1; i < clients; i++ {
				select {
				case <-waiting:
				case <-time.After(3 * time.Second):
					t.Fatal("cache follower did not join the fill")
				}
			}
			release()
			states := make(map[string]int)
			for i := 0; i < clients; i++ {
				res := <-results
				<-served
				if res.err != nil || res.status != http.StatusOK || res.major != protocol.major || !bytes.Equal(res.body, content) {
					t.Fatalf("response: status %d, protocol %d, bytes %d, error %v", res.status, res.major, len(res.body), res.err)
				}
				states[res.state]++
			}
			if got := originCalls.Load(); got != 1 || states["MISS"] != 1 || states["HIT"] != clients-1 {
				t.Fatalf("origin requests %d, cache states %v", got, states)
			}
			charged := burst - budget.Snapshot().AvailableBytes
			want := int64(clients * len(content))
			allowance := int64(time.Since(start)/time.Second) + 1
			if charged > want || charged < want-allowance {
				t.Fatalf("charged %d for %d client bytes (refill allowance %d)", charged, want, allowance)
			}
		})
	}
}
