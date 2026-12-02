// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/reqdeadline"
)

type uploadFrontend struct {
	client *http.Client
	base   string
	close  func()
}

func startUploadFrontend(t *testing.T, protocol int, h http.Handler) uploadFrontend {
	t.Helper()
	switch protocol {
	case 1, 2:
		s := httptest.NewUnstartedServer(h)
		s.Config.ConnContext = reqdeadline.ConnContext
		if protocol == 1 {
			s.Start()
			transport := &http.Transport{DisableCompression: true}
			return uploadFrontend{client: &http.Client{Transport: transport, Timeout: 30 * time.Second}, base: s.URL, close: func() {
				transport.CloseIdleConnections()
				s.Close()
			}}
		}
		s.EnableHTTP2 = true
		s.StartTLS()
		client := s.Client()
		client.Timeout = 30 * time.Second
		transport := client.Transport.(*http.Transport)
		transport.DisableCompression = true
		transport.MaxConnsPerHost = 1 // concurrent streams share one connection
		return uploadFrontend{client: client, base: s.URL, close: s.Close}
	default:
		certs := httptest.NewTLSServer(http.NotFoundHandler())
		packet, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			certs.Close()
			t.Fatal(err)
		}
		server := &http3.Server{TLSConfig: certs.TLS, Handler: h}
		done := make(chan struct{})
		go func() { defer close(done); _ = server.Serve(packet) }()
		transport := &http3.Transport{
			TLSClientConfig:    certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
			DisableCompression: true,
		}
		return uploadFrontend{
			client: &http.Client{Transport: transport, Timeout: 30 * time.Second},
			base:   "https://" + packet.LocalAddr().String(),
			close: func() {
				_ = transport.Close()
				_ = server.Close()
				<-done
				_ = packet.Close()
				certs.Close()
			},
		}
	}
}

// generatedStream is an unsized, deterministic request body that records its
// digest as the client sends it.
type generatedStream struct {
	left, seed int
	sum        hash.Hash
}

func newGeneratedStream(size, seed int) *generatedStream {
	return &generatedStream{left: size, seed: seed, sum: sha256.New()}
}

func (g *generatedStream) Read(p []byte) (int, error) {
	if g.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), g.left, 8<<10)
	for i := range p[:n] {
		p[i] = byte((g.left-i)*31 + g.seed)
	}
	g.left -= n
	_, _ = g.sum.Write(p[:n])
	return n, nil
}

// TestUploadPacingQualificationHTTP123 streams large paced uploads on every
// protocol while download pacing shapes their responses and sibling GETs.
// Concurrent uploads exhaust the shared budget after admission; they wait
// for credit instead of being refused, and every byte arrives intact and is
// charged once. Initial admission refusal and stall termination are the
// controls.
func TestUploadPacingQualificationHTTP123(t *testing.T) {
	const (
		uploads      = 4
		uploadSize   = 768 << 10
		responseSize = 256 << 10
		getSize      = 512 << 10
	)
	for _, protocol := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("HTTP/%d", protocol), func(t *testing.T) {
			response := make([]byte, responseSize)
			download := make([]byte, getSize)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write(download)
					return
				}
				sum := sha256.New()
				n, err := io.Copy(sum, r.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.Header().Set("X-Sum", hex.EncodeToString(sum.Sum(nil)))
				w.Header().Set("X-Received", fmt.Sprint(n))
				_, _ = w.Write(response)
			}))
			defer backend.Close()
			f, manager, h := uploadPacingHandler(t, backend.URL, &config.UploadPacingConfig{
				Enabled: true, RateBytesPerSecond: 2 << 20, BurstBytes: 64 << 10,
				AdmissionTimeout: config.Duration(time.Second), ReadStallTimeout: config.Duration(5 * time.Second),
				MaxUploadDuration: config.Duration(time.Minute),
			}, func(c *config.Config) {
				c.Servers[0].Locations[0].ClientMaxBodySize = config.Size(8 << 20)
				c.DownloadPacing = &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 4 << 20, BurstBytes: 64 << 10}
				c.Servers[0].Locations[0].DownloadPacingPost = true
			})
			frontend := startUploadFrontend(t, protocol, h)
			defer frontend.close()

			var wg sync.WaitGroup
			errs := make(chan error, uploads+2)
			for i := range uploads {
				wg.Go(func() {
					stream := newGeneratedStream(uploadSize, i)
					// POST responses are also download-paced; PUT responses are not.
					method := []string{http.MethodPost, http.MethodPut}[i%2]
					req, _ := http.NewRequest(method, frontend.base+"/objects", stream)
					resp, err := frontend.client.Do(req)
					if err != nil {
						errs <- fmt.Errorf("upload %d: %w", i, err)
						return
					}
					body, err := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if want := hex.EncodeToString(stream.sum.Sum(nil)); err != nil || resp.StatusCode != http.StatusOK ||
						resp.Header.Get("X-Sum") != want || len(body) != responseSize {
						errs <- fmt.Errorf("upload %d: status=%d received=%s body=%d err=%v", i, resp.StatusCode, resp.Header.Get("X-Received"), len(body), err)
					}
				})
			}
			for i := range 2 {
				wg.Go(func() {
					resp, err := frontend.client.Get(frontend.base + "/download")
					if err != nil {
						errs <- fmt.Errorf("download %d: %w", i, err)
						return
					}
					n, err := io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if err != nil || resp.StatusCode != http.StatusOK || n != getSize {
						errs <- fmt.Errorf("download %d: status=%d bytes=%d err=%v", i, resp.StatusCode, n, err)
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
			snap := manager.Current().Snapshot()
			if want := uint64(uploads * uploadSize); snap.ChargedBytes != want {
				t.Errorf("upload budget charged %d bytes, sent %d", snap.ChargedBytes, want)
			}
			if snap.Waits == 0 {
				t.Error("uploads never waited for credit; the budget was not exhausted after admission")
			}
			if charged, want := f.DownloadBudget.Current().Snapshot().ChargedBytes, uint64(uploads/2*responseSize+2*getSize); charged < want {
				t.Errorf("download budget charged %d bytes, want at least %d", charged, want)
			}
			for _, e := range f.AccessLogTail.Snapshot(0) {
				if e.Status == http.StatusTooManyRequests || e.PacingReason != "" {
					t.Errorf("admitted transfer was refused or terminated: %+v", e)
				}
			}
		})
		t.Run(fmt.Sprintf("HTTP/%d controls", protocol), func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			defer backend.Close()
			const burst = 64 << 10
			// Initial admission refuses before dispatch with an empty bucket.
			_, manager, h := uploadPacingHandler(t, backend.URL, &config.UploadPacingConfig{
				Enabled: true, RateBytesPerSecond: 1, BurstBytes: burst,
				AdmissionTimeout: config.Duration(50 * time.Millisecond),
			})
			frontend := startUploadFrontend(t, protocol, h)
			defer frontend.close()
			drainUploadBucket(t, manager, burst)
			resp, err := frontend.client.Post(frontend.base+"/objects", "application/octet-stream", newGeneratedStream(4096, 0))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
				t.Fatalf("initial admission: status=%d retry=%q", resp.StatusCode, resp.Header.Get("Retry-After"))
			}

			// A client that stops sending is ended by read_stall_timeout.
			f, _, h := uploadPacingHandler(t, backend.URL, &config.UploadPacingConfig{
				Enabled: true, RateBytesPerSecond: 1 << 20, BurstBytes: burst,
				AdmissionTimeout: config.Duration(time.Second), ReadStallTimeout: config.Duration(300 * time.Millisecond),
			})
			stalled := startUploadFrontend(t, protocol, h)
			defer stalled.close()
			reader, writer := io.Pipe()
			defer writer.Close()
			go func() { _, _ = writer.Write(make([]byte, 1024)) }()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, stalled.base+"/objects", reader)
			if resp, err := stalled.client.Do(req); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusRequestTimeout {
					t.Fatalf("stalled upload status = %d", resp.StatusCode)
				}
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				var attributed bool
				for _, e := range f.AccessLogTail.Snapshot(0) {
					attributed = attributed || e.PacingReason == "upload_read_stall_timeout"
				}
				if attributed {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("stall not attributed: %+v", f.AccessLogTail.Snapshot(0))
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// On a listener shared by several virtual hosts, an HTTP/3 upload is bounded
// by the listener's effective read_timeout (the first block on the address,
// the same value the TCP transport applies), not by the matched block's own.
func TestUploadPacingHTTP3UsesEffectiveListenerReadTimeout(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer backend.Close()
	f, _, h := uploadPacingHandler(t, backend.URL, &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 64 << 10, BurstBytes: 64 << 10,
	}, func(c *config.Config) {
		paced := c.Servers[0]
		paced.ServerNames = []string{"b.test"}
		paced.ReadTimeout = config.Duration(time.Hour)
		c.Servers[0] = config.ServerConfig{
			Listen: paced.Listen, ServerNames: []string{"a.test"}, ReadTimeout: config.Duration(200 * time.Millisecond),
			Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: http.StatusNoContent}},
		}
		c.Servers = append(c.Servers, paced)
	})
	frontend := startUploadFrontend(t, 3, h)
	defer frontend.close()
	req, err := http.NewRequest(http.MethodPut, frontend.base+"/object", newGeneratedStream(512<<10, 1))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "b.test"
	started := time.Now()
	resp, err := frontend.client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("upload ran %v; the listener's 200ms read_timeout did not bound it", elapsed)
	}
	var attributed bool
	for _, e := range f.AccessLogTail.Snapshot(0) {
		attributed = attributed || (e.Host == "b.test" && e.PacingReason == "upload_read_timeout")
	}
	if !attributed {
		t.Fatalf("missing upload_read_timeout on the b.test vhost: %+v", f.AccessLogTail.Snapshot(0))
	}
}
