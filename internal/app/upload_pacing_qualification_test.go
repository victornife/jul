// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"bytes"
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
	"jul/internal/downloadbudget"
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

func TestPacingSubpoolsHTTP123(t *testing.T) {
	testPacingSubpoolsHTTP123(t, func(t *testing.T, protocol int, h http.Handler) (*http.Client, string, func()) {
		frontend := startUploadFrontend(t, protocol, h)
		return frontend.client, frontend.base, frontend.close
	})
}

type reclaimBoundaryWriter struct {
	http.ResponseWriter
	once   sync.Once
	before func()
}

func (w *reclaimBoundaryWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *reclaimBoundaryWriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *reclaimBoundaryWriter) Write(p []byte) (int, error) {
	w.once.Do(w.before)
	return w.ResponseWriter.Write(p)
}

type reclaimBoundaryReader struct {
	io.ReadCloser
	once   sync.Once
	before func()
}

func (r *reclaimBoundaryReader) Read(p []byte) (int, error) {
	r.once.Do(r.before)
	return r.ReadCloser.Read(p)
}

// This barrier holds Exports inside a bounded body I/O operation after its
// consent to proceed was issued. It does not measure physical wire delivery.
func TestPacingSubpoolReclaimWhileBorrowerBlockedHTTP123(t *testing.T) {
	testPacingSubpoolNeighbors(t, downloadbudget.Policy{Rate: 100_000_000, Burst: 1 << 20}, 1<<18, true)
}

func TestPacingSubpoolNoisyNeighborWithHeadroomHTTP123(t *testing.T) {
	// The private 64 Mbit/s loopback link carries both proxy hops.
	parent := downloadbudget.Policy{Rate: 2_500_000, Burst: downloadbudget.MaxChunk}
	t.Run("hard-caps", func(t *testing.T) { testPacingSubpoolNeighbors(t, parent, 1<<14, false) })
	t.Run("lending", func(t *testing.T) { testPacingSubpoolNeighbors(t, parent, 1<<14, true) })
}

func testPacingSubpoolNeighbors(t *testing.T, parent downloadbudget.Policy, repeats int, lend bool) {
	t.Helper()
	payload := bytes.Repeat([]byte("qualified-pacing-payload"), repeats)
	digest := sha256.Sum256(payload)
	bulk := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			hash := sha256.New()
			n, err := io.Copy(hash, r.Body)
			if err != nil || n != int64(len(payload)) {
				http.Error(w, "upload did not complete", http.StatusBadGateway)
				return
			}
			w.Header().Set("X-Body-SHA256", hex.EncodeToString(hash.Sum(nil)))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		_, _ = w.Write(payload)
	})
	origins := make(map[string]string, 4)
	for _, name := range []string{"exports", "media", "direct", "interactive"} {
		handler := bulk
		if name == "interactive" {
			handler = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
		}
		origin := httptest.NewServer(handler)
		t.Cleanup(origin.Close)
		origins[name] = origin.Listener.Addr().String()
	}
	for _, protocol := range []int{1, 2, 3} {
		for _, upload := range []bool{false, true} {
			for _, blocked := range []bool{false, true} {
				t.Run(fmt.Sprintf("HTTP/%d/upload=%t/blocked=%t", protocol, upload, blocked), func(t *testing.T) {
					testBlockedPacingBorrower(t, protocol, upload, blocked, lend, parent, origins, payload, digest)
				})
			}
		}
	}
}

func testBlockedPacingBorrower(t *testing.T, protocol int, upload, blocked, lend bool, parent downloadbudget.Policy, origins map[string]string, payload []byte, digest [sha256.Size]byte) {
	t.Helper()
	names := []string{"exports", "media"}
	children := map[string]config.PacingSubpoolConfig{}
	policies := make([]downloadbudget.SubpoolPolicy, 0, len(names))
	for i, name := range names {
		reserved := parent.Rate * int64(4+i*2) / 10
		child := downloadbudget.Policy{Rate: parent.Rate, Burst: min(parent.Burst, 786_432)}
		if !lend {
			child.Rate = reserved
		}
		children[name] = config.PacingSubpoolConfig{
			RateBytesPerSecond: child.Rate, BurstBytes: child.Burst, ReservedRateBytesPerSecond: reserved,
		}
		policies = append(policies, downloadbudget.SubpoolPolicy{Name: name, Policy: child, ReservedRateBytesPerSecond: reserved})
	}
	pools, err := downloadbudget.NewSubpoolManager(parent, downloadbudget.MaxTieredWaiters, downloadbudget.MaxTieredGrants)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pools.Close)
	if err := pools.ConfigureWithLending(parent, policies, lend); err != nil {
		t.Fatal(err)
	}
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	c := config.ProxyTarget("http://direct", ":0")
	for _, name := range []string{"exports", "media", "direct", "interactive"} {
		c.Upstreams = append(c.Upstreams, config.UpstreamConfig{
			Name: name, Servers: []config.UpstreamServer{{Address: origins[name], Weight: 1}},
			Resilience: &config.ResilienceConfig{MaxActiveRequests: 1},
		})
	}
	method := http.MethodGet
	if upload {
		method = http.MethodPost
		c.UploadPacing = &config.UploadPacingConfig{
			Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
			Subpools: children, LendUnusedCapacity: lend,
		}
		f.UploadSubpools = pools
		f.UploadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	} else {
		c.DownloadPacing = &config.DownloadPacingConfig{
			Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst,
			Subpools: children, LendUnusedCapacity: lend,
		}
		f.DownloadSubpools = pools
		f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	}
	for _, name := range []string{"exports", "media", "direct"} {
		loc := config.LocationConfig{Match: config.MatchConfig{Type: "exact", Path: "/" + name}, ProxyPass: "http://" + name}
		if upload {
			loc.UploadPacingMethods = []string{method}
			loc.ClientMaxBodySize = 8 << 20
			if name != "direct" {
				loc.UploadPacingSubpool = name
			}
		} else if name != "direct" {
			loc.DownloadPacingSubpool = name
		}
		c.Servers[0].Locations = append(c.Servers[0].Locations, loc)
	}
	c.Servers[0].Locations = append(c.Servers[0].Locations, config.LocationConfig{
		Match: config.MatchConfig{Type: "exact", Path: "/interactive"}, ProxyPass: "http://interactive",
	})
	handlers, _, err := f.Build(context.Background(), c, true)
	if err != nil {
		t.Fatal(err)
	}
	entered, mediaFirst := make(chan time.Time, 1), make(chan time.Time, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	settled := map[string]chan struct{}{
		"/media": make(chan struct{}), "/exports": make(chan struct{}), "/direct": make(chan struct{}),
	}
	frontend := startUploadFrontend(t, protocol, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if done := settled[r.URL.Path]; done != nil {
			defer close(done)
		}
		var before func()
		switch r.URL.Path {
		case "/exports":
			before = func() {
				entered <- time.Now()
				if !upload {
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
			}
		case "/media":
			before = func() { mediaFirst <- time.Now() }
		}
		if before != nil {
			if upload {
				r.Body = &reclaimBoundaryReader{ReadCloser: r.Body, before: before}
			} else {
				w = &reclaimBoundaryWriter{ResponseWriter: w, before: before}
			}
		}
		ctx := r.Context()
		if upload {
			ctx = downloadbudget.WithUploadSelection(ctx, downloadbudget.Selection{})
		}
		owner := reqdeadline.NewForRequest(w, r)
		defer owner.End()
		handlers[":0"].ServeHTTP(w, r.WithContext(reqdeadline.With(ctx, owner)))
	}))
	defer frontend.close()
	defer unblock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	do := func(method, path string, body io.Reader) error {
		request, err := http.NewRequestWithContext(ctx, method, frontend.base+path, body)
		if err != nil {
			return err
		}
		response, err := frontend.client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		hash := sha256.New()
		n, err := io.Copy(hash, response.Body)
		if err != nil || response.ProtoMajor != protocol {
			return fmt.Errorf("%s protocol=%s: %v", path, response.Proto, err)
		}
		switch {
		case path == "/interactive" && response.StatusCode == http.StatusNoContent && n == 0:
		case upload && response.StatusCode == http.StatusNoContent && response.Header.Get("X-Body-SHA256") == hex.EncodeToString(digest[:]):
		case !upload && response.StatusCode == http.StatusOK && n == int64(len(payload)) && bytes.Equal(hash.Sum(nil), digest[:]):
		default:
			return fmt.Errorf("%s status=%d bytes=%d sent-digest=%q received-digest=%x", path, response.StatusCode, n, response.Header.Get("X-Body-SHA256"), hash.Sum(nil))
		}
		if done := settled[path]; done != nil {
			// Receiver EOF can precede the server's final pacing settlement.
			select {
			case <-done:
			case <-ctx.Done():
				return fmt.Errorf("%s did not finish server-side settlement: %w", path, ctx.Err())
			}
		}
		return nil
	}
	// POST on this route is unpaced in both directions.
	probe := func() error { return do(http.MethodPost, "/interactive", nil) }
	probeStart := time.Now()
	if err := probe(); err != nil {
		t.Fatal(err)
	}
	t.Logf("API-only probe: %s (includes the initial handshake)", time.Since(probeStart))
	var exports chan error
	if blocked {
		var body io.Reader
		if upload {
			reader, writer := io.Pipe()
			defer reader.Close()
			body = reader
			go func() {
				select {
				case <-release:
					_, err := writer.Write(payload)
					_ = writer.CloseWithError(err)
				case <-ctx.Done():
					_ = writer.CloseWithError(ctx.Err())
				}
			}()
		}
		exports = make(chan error, 1)
		go func() { exports <- do(method, "/exports", body) }()
		select {
		case <-entered:
		case err := <-exports:
			t.Fatalf("Exports ended before entering body I/O: %v", err)
		case <-ctx.Done():
			t.Fatal("Exports never entered body I/O")
		}
		if accounting := pools.Snapshot(); accounting.Outstanding != 1 || accounting.ReservedBytes <= 0 || accounting.ChargedBytes != 0 {
			t.Fatalf("Exports did not hold an unsettled parent grant at the barrier: %+v", accounting)
		}
	}
	started := time.Now()
	var mediaBody io.Reader
	if upload {
		mediaBody = bytes.NewReader(payload)
	}
	media := make(chan error, 1)
	go func() { media <- do(method, "/media", mediaBody) }()
	select {
	case first := <-mediaFirst:
		t.Logf("Media first body I/O: %s from request start (includes local transport and dispatch)", first.Sub(started))
	case err := <-media:
		t.Fatalf("Media ended before entering body I/O: %v", err)
	case <-ctx.Done():
		t.Fatal("Media could not reach body I/O")
	}
	var direct <-chan error
	if blocked {
		var directBody io.Reader
		if upload {
			directBody = bytes.NewReader(payload)
		}
		result := make(chan error, 1)
		direct = result
		go func() { result <- do(method, "/direct", directBody) }()
	}
	probes := 0
	for media != nil || direct != nil {
		probeStart := time.Now()
		if err := probe(); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(probeStart); elapsed > 250*time.Millisecond {
			t.Errorf("interactive probe took %s, want at most 250ms", elapsed)
		}
		probes++
		select {
		case err := <-media:
			if err != nil {
				t.Fatal(err)
			}
			media = nil
		case err := <-direct:
			if err != nil {
				t.Fatal(err)
			}
			direct = nil
		case <-ctx.Done():
			t.Fatal("Media or direct-global did not complete while Exports was blocked")
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Logf("Ready bulk traffic completed in %s with %d successful interactive probes", time.Since(started), probes)
	if blocked {
		if accounting := pools.Snapshot(); accounting.Outstanding != 1 || accounting.ChargedBytes != 2*uint64(len(payload)) {
			t.Fatalf("Exports did not stay accounted through Media and direct-global completion: %+v", accounting)
		}
		unblock()
		if err := <-exports; err != nil {
			t.Fatal(err)
		}
	}
	totals := pools.Snapshot()
	want := uint64(len(payload))
	if blocked {
		want *= 3
	}
	if totals.Outstanding != 0 || totals.ReservedBytes != 0 || totals.ChargedBytes != want {
		t.Fatalf("parent accounting after completion: %+v, want %d settled bytes", totals, want)
	}
	for _, pool := range pools.LiveSubpoolSnapshots() {
		poolWant := uint64(len(payload))
		if !blocked && pool.Name == "exports" {
			poolWant = 0
		}
		if pool.Outstanding != 0 || pool.ReservedBytes != 0 || pool.ChargedBytes != poolWant {
			t.Fatalf("child accounting after completion: %+v, want %d settled bytes", pool, poolWant)
		}
	}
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
