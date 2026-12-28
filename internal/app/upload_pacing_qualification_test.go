// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/waf"
)

type uploadFrontend struct {
	client *http.Client
	base   string
	close  func()
}

func TestNamedUploadCORSPreflightOverHTTP23(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.UploadSubpools = pacingTestSubpoolManager(t)
	f.UploadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("preflight reached the origin")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.UploadPacing = &config.UploadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	if waf.Compiled {
		cfg.WAF = config.WAFConfig{
			Enabled: true, Mode: "block", BlockStatus: http.StatusForbidden, RequestBodyLimit: 128 << 10,
			InlineRules: `SecRequestBodyAccess On
SecRule REQUEST_HEADERS:X-Fixture "@streq denied" "id:111423,phase:1,deny,status:403,log"`,
		}
	}
	loc := &cfg.Servers[0].Locations[0]
	loc.UploadPacingSubpool = "bulk"
	loc.UploadPacingMethods = []string{http.MethodPut}
	loc.CORS = &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}, AllowedMethods: []string{http.MethodPut}}
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []int{2, 3} {
		t.Run(fmt.Sprint(protocol), func(t *testing.T) {
			frontend := startUploadFrontend(t, protocol, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if protocol == 3 && r.ContentLength == 0 {
					t.Error("fixture did not exercise absent or nonzero Content-Length")
				}
				if length := r.Header.Get("X-Fixture-Length"); length != "" {
					// Model the fields the HTTP/2 decoder supplies for
					// either an explicit zero or an unparseable value.
					r.Header.Set("Content-Length", length)
					r.ContentLength = 0
				}
				r.Body = preflightNoPayloadReader{r.Body, t, protocol == 2}
				handlers[":0"].ServeHTTP(w, r)
			}))
			defer frontend.close()
			frontend.client.Timeout = 2 * time.Second
			type testCase struct {
				data           io.Reader
				length, header string
				want           int
				stalled        bool
			}
			cases := []testCase{
				{data: nil, want: http.StatusNoContent},
				{data: strings.NewReader("declared body"), want: http.StatusMethodNotAllowed},
				{data: io.NopCloser(strings.NewReader("undeclared body")), want: http.StatusMethodNotAllowed},
				{stalled: true, want: http.StatusMethodNotAllowed},
			}
			if protocol == 2 {
				cases = append(cases,
					testCase{stalled: true, length: "0", want: http.StatusNoContent},
					testCase{stalled: true, length: "invalid", want: http.StatusMethodNotAllowed},
				)
				if waf.Compiled {
					cases = append(cases, testCase{stalled: true, length: "0", header: "denied", want: http.StatusForbidden})
				}
			}
			for _, tc := range cases {
				data := tc.data
				if tc.stalled {
					reader, writer := io.Pipe()
					defer writer.Close()
					data = reader
				}
				var continued atomic.Bool
				ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got100Continue: func() { continued.Store(true) }})
				req, err := http.NewRequestWithContext(ctx, http.MethodOptions, frontend.base, data)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Origin", "https://example.test")
				req.Header.Set("Access-Control-Request-Method", http.MethodPut)
				if tc.length != "" {
					req.Header.Set("X-Fixture-Length", tc.length)
				}
				if tc.header != "" {
					req.Header.Set("X-Fixture", tc.header)
				}
				if protocol == 2 && tc.stalled {
					req.Header.Set("Expect", "100-continue")
				}
				res, err := frontend.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = res.Body.Close()
				want := tc.want
				if res.ProtoMajor != protocol || res.StatusCode != want || continued.Load() {
					t.Fatalf("protocol=%s status=%d continue=%t, want HTTP/%d status %d without 100 Continue",
						res.Proto, res.StatusCode, continued.Load(), protocol, want)
				}
			}
		})
	}
}

func TestNamedDownloadHEADVerifiesHTTP3EndOfStream(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	f.DownloadBudget = enabledPacingManager(t, 1_000_000, downloadbudget.MaxChunk)
	var calls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "123")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 1_000_000, BurstBytes: downloadbudget.MaxChunk,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk": {RateBytesPerSecond: 500_000, BurstBytes: downloadbudget.MaxChunk},
		},
	}
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	handlers, _, err := f.Build(t.Context(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	frontend := startUploadFrontend(t, 3, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != -1 {
			t.Errorf("fixture declared a length: %d", r.ContentLength)
		}
		if r.Header.Get("X-Fixture-Data") != "" {
			r.Body = preflightNoPayloadReader{ReadCloser: r.Body, t: t}
		}
		handlers[":0"].ServeHTTP(w, r)
	}))
	defer frontend.close()
	for _, hasData := range []bool{false, true} {
		var body io.Reader
		wantStatus, wantLength, wantCalls := http.StatusOK, "123", int64(1)
		if hasData {
			body = io.NopCloser(strings.NewReader("HEAD payload without Content-Length"))
			wantStatus, wantLength, wantCalls = http.StatusServiceUnavailable, "0", 0
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, frontend.base, body)
		if err != nil {
			t.Fatal(err)
		}
		if hasData {
			req.Header.Set("X-Fixture-Data", "yes")
		}
		before := calls.Load()
		res, err := frontend.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.ProtoMajor != 3 || res.StatusCode != wantStatus || res.Header.Get("Content-Length") != wantLength || calls.Load()-before != wantCalls {
			t.Fatalf("HEAD with DATA=%t: %s status=%d, Content-Length=%q, origin calls=%d",
				hasData, res.Proto, res.StatusCode, res.Header.Get("Content-Length"), calls.Load()-before)
		}
	}
}

type preflightNoPayloadReader struct {
	io.ReadCloser
	t       *testing.T
	noReads bool
}

func (r preflightNoPayloadReader) Read(p []byte) (int, error) {
	if len(p) != 0 || r.noReads {
		r.t.Error("named preflight attempted to read the transport body")
	}
	return r.ReadCloser.Read(p)
}

func TestReturningDownloadOwnerWithFullReferenceTableHTTP23(t *testing.T) {
	f, cleanup := minimalFactory(t)
	t.Cleanup(cleanup)
	f.DownloadSubpools = pacingTestSubpoolManager(t)
	parent := downloadbudget.Policy{Rate: 1_000_000, Burst: downloadbudget.MaxChunk}
	children := []downloadbudget.SubpoolPolicy{
		{Name: "bulk", Policy: parent, ReservedRateBytesPerSecond: parent.Rate},
		{Name: "other", Policy: parent},
	}
	if err := f.DownloadSubpools.ConfigureWithLending(parent, children, true); err != nil {
		t.Fatal(err)
	}
	f.DownloadBudget = enabledPacingManager(t, parent.Rate, parent.Burst)
	const payload = "returning reserved owner"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	t.Cleanup(origin.Close)
	cfg := config.ProxyTarget(origin.URL, ":0")
	cfg.DownloadPacing = &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, LendUnusedCapacity: true,
		Subpools: map[string]config.PacingSubpoolConfig{
			"bulk":  {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst, ReservedRateBytesPerSecond: parent.Rate},
			"other": {RateBytesPerSecond: parent.Rate, BurstBytes: parent.Burst},
		},
	}
	cfg.Servers[0].Locations[0].DownloadPacingSubpool = "bulk"
	cfg.Servers[0].Locations[0].Auth = pacingTestBasicAuth(t)
	handlers, _, err := f.Build(context.Background(), cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.DownloadSubpools.Select("other")
	if err != nil {
		t.Fatal(err)
	}
	for range downloadbudget.MaxSubpoolReferences {
		lease, err := other.ProtectMinimumBurst(downloadbudget.MaxChunk)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
	}
	for _, protocol := range []int{2, 3} {
		t.Run(fmt.Sprint(protocol), func(t *testing.T) {
			frontend := startUploadFrontend(t, protocol, handlers[":0"])
			defer frontend.close()
			frontend.client.Timeout = 2 * time.Second
			for _, tc := range []struct {
				authorized bool
				holdFirst  bool
				status     int
			}{
				{false, false, http.StatusUnauthorized},
				{true, false, http.StatusOK},
				{false, true, http.StatusUnauthorized},
				{true, true, http.StatusTooManyRequests},
			} {
				var release func()
				if tc.holdFirst {
					_, release, err = f.DownloadSubpools.SelectResponse("bulk")
					if err != nil {
						t.Fatal(err)
					}
					defer release()
				}
				req, err := http.NewRequest(http.MethodGet, frontend.base, nil)
				if err != nil {
					t.Fatal(err)
				}
				if tc.authorized {
					req.SetBasicAuth("alice", "pw")
				}
				resp, err := frontend.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || resp.ProtoMajor != protocol || resp.StatusCode != tc.status || (tc.status == http.StatusOK && string(body) != payload) {
					t.Fatalf("case=%+v status=%d protocol=%s body=%q err=%v", tc, resp.StatusCode, resp.Proto, body, err)
				}
				if tc.status == http.StatusTooManyRequests && resp.Header.Get("Retry-After") != "1" {
					t.Fatal("named selection saturation did not give retry guidance")
				}
				if release != nil {
					release()
				}
			}
		})
	}
}

func startUploadFrontend(t *testing.T, protocol int, h http.Handler) uploadFrontend {
	t.Helper()
	return startQualificationFrontend(t, protocol, h, false)
}

func startQualificationFrontend(t *testing.T, protocol int, h http.Handler, receiveHeadroom bool) uploadFrontend {
	t.Helper()
	const streamWindow = 1 << 20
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
		if receiveHeadroom {
			s.Config.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerConnection: 3 * streamWindow, MaxReceiveBufferPerStream: streamWindow}
		}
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
		if receiveHeadroom {
			server.QUICConfig = &quic.Config{
				InitialStreamReceiveWindow:     streamWindow,
				MaxStreamReceiveWindow:         streamWindow,
				InitialConnectionReceiveWindow: 4 * streamWindow,
				MaxConnectionReceiveWindow:     4 * streamWindow,
			}
		}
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

func TestPacingSubpoolSustainedReclaimHTTP123(t *testing.T) {
	testPacingSubpoolSustainedReclaim(t, downloadbudget.Policy{Rate: 4_000_000, Burst: downloadbudget.MaxChunk}, 1<<18, 1)
}

func TestPacingSubpoolReferenceRateReclaimHTTP123(t *testing.T) {
	if os.Getenv("JUL_TEST_PACING_REFERENCE_RATE") != "1" {
		t.Skip("requires a dedicated host with headroom for a 100 MB/s parent; set JUL_TEST_PACING_REFERENCE_RATE=1")
	}
	testPacingSubpoolSustainedReclaim(t, downloadbudget.Policy{Rate: 100_000_000, Burst: 1 << 20}, 5<<18, 8)
}

func testPacingSubpoolSustainedReclaim(t *testing.T, parent downloadbudget.Policy, repeats, competitors int) {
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
			t.Run(fmt.Sprintf("HTTP/%d/upload=%t", protocol, upload), func(t *testing.T) {
				t.Run("serving-with-returning-borrower", func(t *testing.T) {
					baseline := reclaimMeasurements{competitors: competitors}
					lending := reclaimMeasurements{competitors: competitors}
					testBlockedPacingBorrower(t, protocol, upload, true, false, parent, origins, payload, digest, &baseline)
					testBlockedPacingBorrower(t, protocol, upload, true, true, parent, origins, payload, digest, &lending)
					// These 250 ms samples compare relative recovery. Each run also
					// checks actual elapsed recovery against the two-second limit.
					if lending.firstGrant > baseline.firstGrant+100*time.Millisecond ||
						(baseline.ownerRecoveryWindow != 0 && lending.ownerRecoveryWindow > baseline.ownerRecoveryWindow+2) {
						t.Fatalf("lending materially lagged hard-cap baseline: lending=%+v baseline=%+v", lending, baseline)
					}
				})
				t.Run("serving-with-blocked-borrower", func(t *testing.T) {
					baseline := reclaimMeasurements{keepBlocked: true, competitors: competitors}
					lending := reclaimMeasurements{keepBlocked: true, competitors: competitors}
					testBlockedPacingBorrower(t, protocol, upload, true, false, parent, origins, payload, digest, &baseline)
					testBlockedPacingBorrower(t, protocol, upload, true, true, parent, origins, payload, digest, &lending)
					if lending.firstGrant > baseline.firstGrant+100*time.Millisecond ||
						(baseline.ownerRecoveryWindow != 0 && lending.ownerRecoveryWindow > baseline.ownerRecoveryWindow+2) {
						t.Fatalf("serving path lagged the blocked hard-cap baseline: lending=%+v baseline=%+v", lending, baseline)
					}
					t.Logf("while Exports remained blocked: first grant hard cap=%s lending=%s; settled-rate recovery hard cap=%s lending=%s",
						baseline.firstGrant, lending.firstGrant, baseline.rateRecovery, lending.rateRecovery)
				})
			})
		}
	}
}

type reclaimMeasurements struct {
	firstGrant, rateRecovery          time.Duration
	ownerRecoveryWindow               int
	globalPause, confirmed            time.Duration
	exportsBound, exportsConfirmation time.Duration
	keepBlocked                       bool
	competitors                       int
}

type grantTiming struct {
	start, issue time.Time
	bytes        int64
}

type interactiveProbeTrace struct {
	start  time.Time
	mu     sync.Mutex
	events []string
}

func (p *interactiveProbeTrace) record(phase string) {
	at := time.Since(p.start)
	p.mu.Lock()
	p.events = append(p.events, fmt.Sprintf("%s=%s", phase, at))
	p.mu.Unlock()
}

func (p *interactiveProbeTrace) describe() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.events, ", ")
}

func (p *interactiveProbeTrace) instrument(ctx context.Context, hop string) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { p.record(hop + " getting connection") },
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Reused {
				p.record(hop + " reused connection")
			} else {
				p.record(hop + " opened connection")
			}
		},
		WroteRequest:         func(httptrace.WroteRequestInfo) { p.record(hop + " wrote request") },
		GotFirstResponseByte: func() { p.record(hop + " received first byte") },
	})
}

func reclaimGlobalGrantPause(events []grantTiming, started, end time.Time, minimum time.Duration) (lastGrant, pause time.Time) {
	for _, event := range events {
		if !event.issue.After(end) && event.issue.After(lastGrant) {
			lastGrant = event.issue
		}
	}
	for _, event := range events {
		if event.start.After(end) || event.issue.Before(end) {
			continue
		}
		// One request proves continuing demand, but every stream must
		// have stopped receiving grants for the whole observed pause.
		begin := event.start
		for _, bound := range []time.Time{started, lastGrant} {
			if bound.After(begin) {
				begin = bound
			}
		}
		if end.Sub(begin) >= minimum && (pause.IsZero() || begin.Before(pause)) {
			pause = begin
		}
	}
	return lastGrant, pause
}

func TestReclaimGlobalGrantPauseCombinesSiblingStreams(t *testing.T) {
	start := time.Unix(0, 0)
	end := start.Add(3 * time.Second)
	parked := grantTiming{start: start, issue: end.Add(time.Second)}
	continuing := grantTiming{start: end.Add(-200 * time.Millisecond), issue: end.Add(-100 * time.Millisecond)}
	last, pause := reclaimGlobalGrantPause([]grantTiming{parked, continuing}, start, end, 500*time.Millisecond)
	if !last.Equal(continuing.issue) || !pause.IsZero() {
		t.Fatalf("one parked stream concealed a continuing peer: last=%s pause=%s", last, pause)
	}
	continuing = grantTiming{start: start.Add(900 * time.Millisecond), issue: start.Add(time.Second)}
	last, pause = reclaimGlobalGrantPause([]grantTiming{parked, continuing}, start, end, 500*time.Millisecond)
	if !last.Equal(continuing.issue) || !pause.Equal(last) {
		t.Fatalf("paused aggregate stream: last=%s pause=%s", last, pause)
	}
}

func reclaimGrantWindows(events []grantTiming, start, overlapEnd time.Time, rate, locality int64, interval time.Duration) (fullWindows []int64, lastBoundary, lastExcess time.Time) {
	lastBoundary = start
	i := 0
	for i < len(events) && events[i].issue.Before(start) {
		i++
	}
	for begin := start; begin.Before(overlapEnd); begin = begin.Add(interval) {
		end := begin.Add(interval)
		full := !end.After(overlapEnd)
		if !full {
			end = overlapEnd
		}
		limit := int64(end.Sub(begin))*rate/int64(time.Second) + locality
		var total int64
		for i < len(events) && events[i].issue.Before(end) {
			total += events[i].bytes
			if total > limit {
				lastExcess = events[i].issue
				lastBoundary = end
			}
			i++
		}
		if full {
			fullWindows = append(fullWindows, total)
		}
	}
	return fullWindows, lastBoundary, lastExcess
}

func reclaimShareRecovery(windows []int64, start, lastExcessBoundary time.Time, interval time.Duration, minimum, maximum int64) (confirmed, underService time.Time) {
	matching := 0
	for i, granted := range windows {
		begin := start.Add(time.Duration(i) * interval)
		if begin.Before(lastExcessBoundary) {
			continue
		}
		if granted < minimum || granted > maximum {
			if !confirmed.IsZero() {
				return confirmed, begin
			}
			matching = 0
			continue
		}
		matching++
		if matching == 2 {
			confirmed = begin.Add(interval)
		}
	}
	return confirmed, time.Time{}
}

func TestReclaimShareRecoveryDetectsLaterUnderService(t *testing.T) {
	start := time.Unix(0, 0)
	interval := 500 * time.Millisecond
	confirmed, under := reclaimShareRecovery([]int64{20, 20, 1, 20, 20}, start, start, interval, 19, 21)
	if !confirmed.Equal(start.Add(time.Second)) || !under.Equal(confirmed) {
		t.Fatalf("recovery=%v under-service=%v", confirmed, under)
	}
}

func TestReclaimShareRecoveryAtDemandDeadline(t *testing.T) {
	started := time.Unix(0, 0)
	firstGrant := started.Add(2 * time.Millisecond)
	interval := 500 * time.Millisecond
	// The first window starts before Media has a usable grant. A low
	// second window leaves only the third and fourth to prove recovery.
	windows := []int64{720896, 655360, 753664, 819200}
	confirmed, under := reclaimShareRecovery(windows, started, firstGrant, interval, 668928, 931072)
	if !confirmed.Equal(started.Add(2*time.Second)) || !under.IsZero() {
		t.Fatalf("recovery=%v under-service=%v", confirmed.Sub(started), under)
	}
}

type tracedReclaimBudget struct {
	downloadbudget.PacingBudget
	record func(time.Time, time.Time, int64)
}

func (b tracedReclaimBudget) PacingReserveTransfer() (downloadbudget.PacingTransferSlot, error) {
	slot, err := b.PacingBudget.PacingReserveTransfer()
	if err != nil {
		return nil, err
	}
	return tracedReclaimSlot{slot, b.record}, nil
}

type tracedReclaimSlot struct {
	downloadbudget.PacingTransferSlot
	record func(time.Time, time.Time, int64)
}

func (s tracedReclaimSlot) Acquire(ctx context.Context, want int64) (downloadbudget.PacingGrant, error) {
	start := time.Now()
	grant, err := s.PacingTransferSlot.Acquire(ctx, want)
	if err == nil {
		s.record(start, time.Now(), grant.Size())
	}
	return grant, err
}

func (s tracedReclaimSlot) AcquireAtLeast(ctx context.Context, want, minimum int64) (downloadbudget.PacingGrant, error) {
	start := time.Now()
	grant, err := s.PacingTransferSlot.AcquireAtLeast(ctx, want, minimum)
	if err == nil {
		s.record(start, time.Now(), grant.Size())
	}
	return grant, err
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

func testBlockedPacingBorrower(t *testing.T, protocol int, upload, blocked, lend bool, parent downloadbudget.Policy, origins map[string]string, payload []byte, digest [sha256.Size]byte, observations ...*reclaimMeasurements) {
	t.Helper()
	var measurement *reclaimMeasurements
	if len(observations) != 0 {
		measurement = observations[0]
	}
	keepBlocked := measurement != nil && measurement.keepBlocked
	competitors := 1
	if measurement != nil {
		competitors = max(1, measurement.competitors)
	}
	exportTransfers := 1
	if !keepBlocked {
		exportTransfers = competitors
	}
	traceGrants := measurement != nil
	grantEvents := map[string]chan grantTiming{}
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
	if measurement != nil {
		for _, path := range []string{"/exports", "/media", "/direct"} {
			grantEvents[path] = make(chan grantTiming, max(8192, competitors*len(payload)/4096))
		}
		f.wrapPacingBudget = func(r *http.Request, budget downloadbudget.PacingBudget) downloadbudget.PacingBudget {
			events := grantEvents[r.URL.Path]
			if events == nil {
				return budget
			}
			return tracedReclaimBudget{budget, func(start, issue time.Time, bytes int64) {
				select {
				case events <- grantTiming{start, issue, bytes}:
				default:
					t.Error("grant trace capacity exceeded")
				}
			}}
		}
	}
	c := config.ProxyTarget("http://direct", ":0")
	for _, name := range []string{"exports", "media", "direct", "interactive"} {
		active := 1
		switch name {
		case "media", "direct":
			active = competitors
		case "exports":
			active = exportTransfers
		}
		c.Upstreams = append(c.Upstreams, config.UpstreamConfig{
			Name: name, Servers: []config.UpstreamServer{{Address: origins[name], Weight: 1}},
			Resilience: &config.ResilienceConfig{MaxActiveRequests: active},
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
			loc.ClientMaxBodySize = config.Size(len(payload))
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
	remaining := map[string]*atomic.Int32{"/media": {}, "/exports": {}, "/direct": {}}
	remaining["/media"].Store(int32(competitors))
	remaining["/direct"].Store(int32(competitors))
	remaining["/exports"].Store(int32(exportTransfers))
	halfFinished := map[string]*atomic.Pointer[time.Time]{"/media": {}, "/direct": {}, "/exports": {}}
	directFirst := make(chan struct{})
	reportMedia := sync.OnceFunc(func() { mediaFirst <- time.Now() })
	var directStarted atomic.Int32
	reportDirect := func() {
		if directStarted.Add(1) == int32(competitors) {
			close(directFirst)
		}
	}
	var activeProbe atomic.Pointer[interactiveProbeTrace]
	frontend := startQualificationFrontend(t, protocol, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/interactive" {
			if trace := activeProbe.Load(); trace != nil {
				trace.record("frontend accepted")
				defer trace.record("frontend returned")
				r = r.WithContext(trace.instrument(r.Context(), "origin hop"))
			}
		}
		if done := settled[r.URL.Path]; done != nil {
			count := remaining[r.URL.Path]
			defer func() {
				left := count.Add(-1)
				if completion := halfFinished[r.URL.Path]; competitors > 1 && completion != nil && left == int32(competitors/2-1) {
					now := time.Now()
					completion.Store(&now)
				}
				if left == 0 {
					close(done)
				}
			}()
		}
		var before func()
		switch r.URL.Path {
		case "/exports":
			if r.Header.Get("X-Jul-Qualification-Hold") == "1" {
				before = func() {
					entered <- time.Now()
					if !upload {
						select {
						case <-release:
						case <-r.Context().Done():
						}
					}
				}
			}
		case "/media":
			before = reportMedia
		case "/direct":
			if measurement != nil {
				before = reportDirect
			}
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
	}), measurement != nil && upload)
	defer frontend.close()
	defer unblock()

	timeout := 5 * time.Second
	if measurement != nil {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	independentClient := func() *http.Client {
		var transport http.RoundTripper
		switch bulk := frontend.client.Transport.(type) {
		case *http.Transport:
			transport = bulk.Clone()
		case *http3.Transport:
			quicTransport := &http3.Transport{TLSClientConfig: bulk.TLSClientConfig.Clone(), DisableCompression: true}
			t.Cleanup(func() { _ = quicTransport.Close() })
			transport = quicTransport
		default:
			t.Fatalf("unexpected qualification transport %T", bulk)
		}
		client := &http.Client{Transport: transport, Timeout: frontend.client.Timeout}
		t.Cleanup(client.CloseIdleConnections)
		return client
	}
	probeClient := frontend.client
	if measurement != nil {
		// Measure application isolation separately from connection flow control.
		probeClient = independentClient()
	}
	directClients, mediaClients := []*http.Client{frontend.client}, []*http.Client{frontend.client}
	var companionExports []*http.Client
	if competitors > 1 {
		directClients, mediaClients = make([]*http.Client, competitors), make([]*http.Client, competitors)
		for i := range directClients {
			directClients[i], mediaClients[i] = independentClient(), independentClient()
		}
	}
	for range exportTransfers - 1 {
		companionExports = append(companionExports, independentClient())
	}
	do := func(requestContext context.Context, client *http.Client, method, path string, body io.Reader) error {
		request, err := http.NewRequestWithContext(requestContext, method, frontend.base+path, body)
		if err != nil {
			return err
		}
		if path == "/exports" && client == frontend.client {
			request.Header.Set("X-Jul-Qualification-Hold", "1")
		}
		response, err := client.Do(request)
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
	probe := func(probeContext context.Context) error {
		return do(probeContext, probeClient, http.MethodPost, "/interactive", nil)
	}
	probeStart := time.Now()
	if err := probe(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("API-only probe: %s (includes the initial handshake)", time.Since(probeStart))
	if competitors > 1 {
		// Measure returning demand on established connections. Handshakes
		// must not serialize the start of Media's competing streams.
		for _, clients := range [][]*http.Client{directClients, mediaClients, companionExports} {
			for _, client := range clients {
				if err := do(ctx, client, http.MethodPost, "/interactive", nil); err != nil {
					t.Fatalf("warm competing transport: %v", err)
				}
			}
		}
	}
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
		go func() { exports <- do(ctx, frontend.client, method, "/exports", body) }()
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
	var direct <-chan error
	startBulk := func(path string, clients []*http.Client) <-chan error {
		result := make(chan error, 1)
		go func() {
			errs := make(chan error, len(clients))
			for _, client := range clients {
				go func() {
					var body io.Reader
					if upload {
						body = bytes.NewReader(payload)
					}
					errs <- do(ctx, client, method, path, body)
				}()
			}
			var err error
			for range clients {
				err = errors.Join(err, <-errs)
			}
			result <- err
		}()
		return result
	}
	if blocked && len(companionExports) > 0 {
		companions := startBulk("/exports", companionExports)
		primary := exports
		exports = make(chan error, 1)
		joined := exports
		go func() { joined <- errors.Join(<-primary, <-companions) }()
		pool, err := pools.Select("exports")
		if err != nil {
			t.Fatal(err)
		}
		before := pool.Snapshot().ChargedBytes
		start := time.Now()
		time.Sleep(500 * time.Millisecond)
		elapsed := time.Since(start)
		charged := pool.Snapshot().ChargedBytes - before
		limit := float64(pool.Snapshot().Policy.Burst) + float64(parent.Rate*4/10)*elapsed.Seconds()
		t.Logf("Exports with Media idle: lending=%t settled=%d B in %v, no-borrow envelope %.0f B", lend, charged, elapsed, limit)
		if (float64(charged) > limit) != lend {
			t.Fatalf("Exports idle borrowing did not match lending=%t: settled=%d B, no-borrow envelope %.0f B", lend, charged, limit)
		}
	}
	if measurement != nil {
		direct = startBulk("/direct", directClients)
		select {
		case <-directFirst:
		case err := <-direct:
			t.Fatalf("direct-global completed before the warmup barrier: %v", err)
		case <-ctx.Done():
			t.Fatal("direct-global could not enter body I/O before the owner")
		}
	}
	started := time.Now()
	type probeSample struct {
		start time.Time
		delay time.Duration
		err   error
		trace *interactiveProbeTrace
	}
	firstProbe, stopProbe := make(chan struct{}), make(chan struct{})
	probeDone := make(chan []probeSample, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		var samples []probeSample
		defer func() { probeDone <- samples }()
		for {
			at := time.Now()
			if len(samples) == 0 {
				close(firstProbe)
			}
			trace := &interactiveProbeTrace{start: at}
			activeProbe.Store(trace)
			err := probe(trace.instrument(ctx, "client"))
			delay := time.Since(at)
			activeProbe.Store(nil)
			samples = append(samples, probeSample{start: at, delay: delay, err: err, trace: trace})
			if err != nil {
				return
			}
			select {
			case <-stopProbe:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	var samples []probeSample
	stopProbes := sync.OnceFunc(func() {
		close(stopProbe)
		samples = <-probeDone
	})
	defer func() {
		cancel()
		stopProbes()
	}()
	<-firstProbe
	media := startBulk("/media", mediaClients)
	var firstMediaGrant time.Time
	select {
	case first := <-mediaFirst:
		t.Logf("Media first body I/O: %s from request start (includes local transport and dispatch)", first.Sub(started))
		if keepBlocked {
			select {
			case grant := <-grantEvents["/media"]:
				firstMediaGrant = grant.issue
				if grant.issue.After(first) {
					t.Fatal("Media entered body I/O before receiving its grant")
				}
			default:
				t.Fatal("Media entered body I/O without a grant from its selected budget")
			}
		}
		if traceGrants && !keepBlocked {
			unblock()
		}
	case err := <-media:
		t.Fatalf("Media ended before entering body I/O: %v", err)
	case <-ctx.Done():
		t.Fatal("Media could not reach body I/O")
	}
	if blocked && measurement == nil {
		direct = startBulk("/direct", directClients)
	}
	mediaPool, err := pools.Select("media")
	if err != nil {
		t.Fatal(err)
	}
	windowStart, previousMedia := started, uint64(0)
	var matchingWindows int
	var previousRateError float64
	var ownerWindows []uint64
	type settledWindow struct {
		start, end time.Time
		delta      float64
		tolerance  float64
	}
	var ownerSettled []settledWindow
	var readyExports <-chan error
	if measurement != nil {
		readyExports = exports
	}
	heldThroughOwner := false
	var blockedUntil time.Time
	for media != nil || direct != nil || readyExports != nil {
		if keepBlocked && media == nil && direct == nil && !heldThroughOwner {
			if accounting := pools.Snapshot(); accounting.Outstanding != 1 || accounting.ChargedBytes != 2*uint64(competitors)*uint64(len(payload)) {
				t.Fatalf("Exports did not stay accounted through Media and direct-global completion: %+v", accounting)
			}
			blockedUntil = time.Now()
			unblock()
			heldThroughOwner = true
		}
		if measurement != nil {
			if now := time.Now(); media != nil && now.Sub(windowStart) >= 250*time.Millisecond {
				charged := mediaPool.Snapshot().ChargedBytes
				target := float64(parent.Rate) * .6 * now.Sub(windowStart).Seconds()
				ownerWindows = append(ownerWindows, uint64(float64(charged-previousMedia)/now.Sub(windowStart).Seconds()))
				// Independent transfers can each carry one issued grant
				// across the settlement boundary; count that skew only once
				// across the two-window observation.
				tolerance := float64(2 * downloadbudget.MaxChunk)
				if competitors > 1 {
					tolerance += float64(int64(competitors) * downloadbudget.MaxChunk)
				}
				delta := float64(charged-previousMedia) - target
				if competitors > 1 {
					ownerSettled = append(ownerSettled, settledWindow{windowStart, now, delta, tolerance})
				}
				if delta >= -tolerance && (keepBlocked || delta <= tolerance) {
					matchingWindows++
					if matchingWindows >= 2 && measurement.rateRecovery == 0 &&
						(competitors == 1 || delta+previousRateError >= -tolerance) {
						measurement.rateRecovery = now.Sub(started)
						measurement.ownerRecoveryWindow = len(ownerWindows)
					}
				} else {
					matchingWindows = 0
				}
				previousRateError = delta
				windowStart, previousMedia = now, charged
			}
		}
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
		case err := <-readyExports:
			if err != nil {
				t.Fatal(err)
			}
			readyExports = nil
		case <-ctx.Done():
			t.Fatalf("bulk transfers did not complete: media pending=%t, direct-global pending=%t, Exports pending=%t, parent=%+v, pools=%+v",
				media != nil, direct != nil, readyExports != nil, pools.Snapshot(), pools.LiveSubpoolSnapshots())
		case <-time.After(5 * time.Millisecond):
		}
	}
	stopProbes()
	latencies := make([]time.Duration, 0, len(samples))
	var slowest probeSample
	for _, sample := range samples {
		if sample.err != nil {
			t.Fatalf("interactive probe failed after %s (lending=%v): %v; %s", sample.delay, lend, sample.err, sample.trace.describe())
		}
		if sample.delay > 250*time.Millisecond {
			t.Errorf("interactive probe took %s, want at most 250ms (lending=%v): %s", sample.delay, lend, sample.trace.describe())
		}
		if sample.delay > slowest.delay {
			slowest = sample
		}
		latencies = append(latencies, sample.delay)
	}
	if slowest.trace != nil {
		t.Logf("Interactive peak: %s (lending=%v): %s", slowest.delay, lend, slowest.trace.describe())
	}
	t.Logf("Ready bulk traffic completed in %s with %d successful interactive probes", time.Since(started), len(samples))
	if blocked && measurement == nil {
		if accounting := pools.Snapshot(); accounting.Outstanding != 1 || accounting.ChargedBytes != 2*uint64(len(payload)) {
			t.Fatalf("Exports did not stay accounted through Media and direct-global completion: %+v", accounting)
		}
		unblock()
		if err := <-exports; err != nil {
			t.Fatal(err)
		}
	}
	requireSteadyOwner := func(overlapEnd time.Time) {
		recovered := started.Add(measurement.rateRecovery)
		observed := 0
		for _, window := range ownerSettled {
			if window.start.Before(recovered) || window.end.After(overlapEnd) {
				continue
			}
			observed++
			if window.delta < -window.tolerance {
				t.Errorf("Media fell %.0f bytes below its settled share in a %s window after recovery", -window.delta, window.end.Sub(window.start))
			}
		}
		if observed == 0 {
			t.Error("reference run did not observe Media's settled rate after recovery")
		}
	}
	if keepBlocked {
		const interval = 500 * time.Millisecond
		locality := int64(2 * downloadbudget.MaxChunk)
		if competitors > 1 {
			locality += parent.Burst
		}
		lastMedia := firstMediaGrant
		for len(grantEvents["/media"]) > 0 {
			issue := (<-grantEvents["/media"]).issue
			if issue.After(lastMedia) {
				lastMedia = issue
			}
			if issue.Before(firstMediaGrant) {
				firstMediaGrant = issue
			}
		}
		if lastMedia.After(blockedUntil) {
			t.Fatal("Media grants escaped the blocked-borrower observation window")
		}
		measurement.firstGrant = firstMediaGrant.Sub(started)
		// Dispatch and a recorded grant can share a tick on a coarse clock.
		// Hard-cap recovery is measured only as a comparison.
		if measurement.firstGrant < 0 || measurement.firstGrant > 250*time.Millisecond ||
			(lend && (measurement.rateRecovery == 0 || measurement.rateRecovery > 2*time.Second)) {
			t.Errorf("serving path missed blocked-borrower limits: first grant=%v settled-rate recovery=%v; Media windows in B/s: %v",
				measurement.firstGrant, measurement.rateRecovery, ownerWindows)
		}
		start := firstMediaGrant
		expected := int64(interval) * (parent.Rate * 4 / 10) / int64(time.Second)
		minimum, limit := expected-locality, expected+locality
		var directIssues []grantTiming
		for len(grantEvents["/direct"]) > 0 {
			directIssues = append(directIssues, <-grantEvents["/direct"])
		}
		slices.SortFunc(directIssues, func(a, b grantTiming) int { return a.issue.Compare(b.issue) })
		if len(directIssues) == 0 {
			t.Fatal("direct-global recorded no competing grants")
		}
		overlapEnd := lastMedia
		if lastDirect := directIssues[len(directIssues)-1].issue; lastDirect.Before(overlapEnd) {
			overlapEnd = lastDirect
		}
		if competitors > 1 {
			const observation = 3 * time.Second
			end := start.Add(observation)
			if overlapEnd.Before(end) {
				t.Fatalf("reference grant overlap was %s, want %s", overlapEnd.Sub(start), observation)
			}
			for _, path := range []string{"/media", "/direct"} {
				if completion := halfFinished[path].Load(); completion != nil && completion.Before(end) {
					t.Fatalf("fewer than %d %s transfers remained active for the %s observation", competitors/2, path, observation)
				}
			}
			overlapEnd = end
			if lend {
				requireSteadyOwner(overlapEnd)
			}
		}
		lastIssue := start
		for _, event := range directIssues {
			if event.issue.Before(start) {
				continue
			}
			if event.start.After(overlapEnd) {
				break
			}
			if gap := event.start.Sub(lastIssue); gap >= interval {
				t.Fatalf("Global was not offering sustained demand: %v between grant calls", gap)
			}
			lastIssue = event.issue
		}
		windowOrigin := start
		if competitors == 1 {
			// Align the windows with the demand deadline. Otherwise a full
			// window ending at two seconds is unobservable whenever first
			// grant dispatch took even one clock tick.
			windowOrigin = started
		}
		directWindows, lastExcessBoundary, lastExcessGrant := reclaimGrantWindows(directIssues, windowOrigin, overlapEnd, parent.Rate*4/10, locality, interval)
		if lastExcessBoundary.Before(firstMediaGrant) {
			lastExcessBoundary = firstMediaGrant
		}
		confirmed, underService := reclaimShareRecovery(directWindows, windowOrigin, lastExcessBoundary, interval, minimum, limit)
		lastExcess := "none during overlap"
		if !lastExcessGrant.IsZero() {
			lastExcess = lastExcessGrant.Sub(started).String()
		}
		confirmation := "not confirmed"
		if !confirmed.IsZero() {
			confirmation = confirmed.Sub(started).String()
		}
		slices.Sort(latencies)
		t.Logf("while Exports remained blocked: lending=%v, Global %v bytes per 500ms, target %d–%d, last excess grant %s (recovery %s, overlap ended at %v), interactive p95=%v p99=%v",
			lend, directWindows, minimum, limit, lastExcess, confirmation, overlapEnd.Sub(started),
			latencies[(95*len(latencies)-1)/100], latencies[(99*len(latencies)-1)/100])
		if overlapEnd.Sub(firstMediaGrant) < 3*interval ||
			(lend && (confirmed.IsZero() || confirmed.Sub(started) > 2*time.Second)) {
			t.Errorf("Global did not reach the idle reservation while Exports held a grant: lending=%v windows=%v target=%d–%d",
				lend, directWindows, minimum, limit)
		}
		if lend && competitors > 1 && !underService.IsZero() {
			t.Errorf("Global fell below its idle share after recovery at %s: windows=%v minimum=%d",
				underService.Sub(started), directWindows, minimum)
		}
	}
	if traceGrants && !keepBlocked {
		overlapEnd := time.Time{}
		var exportIssues, globalIssues []grantTiming
		for _, path := range []string{"/media", "/exports", "/direct"} {
			events := grantEvents[path]
			var waiting, between, maxBetween time.Duration
			var last time.Time
			var total int64
			count := len(events)
			if count == 0 {
				t.Fatalf("%s did not record any usable grants", path)
			}
			issues := make([]grantTiming, 0, count)
			for range count {
				issues = append(issues, <-events)
			}
			slices.SortFunc(issues, func(a, b grantTiming) int { return a.issue.Compare(b.issue) })
			if path == "/direct" {
				globalIssues = issues
			}
			if competitors > 1 && path == "/direct" {
				end := started.Add(measurement.firstGrant).Add(3 * time.Second)
				if overlapEnd.Before(end) {
					t.Fatalf("reference owner and borrower overlapped for %s, want at least 3s", overlapEnd.Sub(started.Add(measurement.firstGrant)))
				}
				for _, active := range []string{"/media", "/exports"} {
					if completion := halfFinished[active].Load(); completion != nil && completion.Before(end) {
						t.Fatalf("fewer than %d %s transfers remained active during reference overlap", competitors/2, active)
					}
				}
				overlapEnd = end
			}
			for _, event := range issues {
				if path == "/exports" {
					exportIssues = append(exportIssues, event)
				}
				waiting += event.issue.Sub(event.start)
				if !last.IsZero() {
					gap := event.start.Sub(last)
					between += gap
					maxBetween = max(maxBetween, gap)
				} else if path == "/media" {
					measurement.firstGrant = event.issue.Sub(started)
				}
				last = event.issue
				total += event.bytes
			}
			if path != "/direct" && (overlapEnd.IsZero() || last.Before(overlapEnd)) {
				overlapEnd = last
			}
			if competitors == 1 {
				t.Logf("%s grant trace: %d grants, %d bytes, %v obtaining grants, %v between grant calls (max %v)", path, count, total, waiting, between, maxBetween)
			} else {
				t.Logf("%s grant trace: %d grants, %d bytes, %v aggregate acquisition time across %d streams", path, count, total, waiting, competitors)
			}
		}
		// Ignore the already-issued grant before Media arrived. During full
		// overlap, allow burst locality of two quanta but not sustained excess.
		const interval = 500 * time.Millisecond
		lastGlobalGrant, pause := reclaimGlobalGrantPause(globalIssues, started, overlapEnd, interval)
		if lend && !pause.IsZero() {
			measurement.globalPause = pause.Sub(started)
			measurement.confirmed = measurement.globalPause + interval
		}
		start := started.Add(measurement.firstGrant)
		exportRate := parent.Rate * 4 / 10
		locality := int64(2 * downloadbudget.MaxChunk)
		if competitors > 1 {
			locality += parent.Burst
		}
		expected := int64(interval) * exportRate / int64(time.Second)
		exportLimit := expected + locality
		exportWindows, lastExcess, lastExcessGrant := reclaimGrantWindows(exportIssues, start, overlapEnd, exportRate, locality, interval)
		if len(exportWindows) < 3 || lastExcess.Add(2*interval).After(overlapEnd) {
			t.Fatalf("insufficient conforming overlap for Exports: %v bytes per window, limit %d, overlap=%s",
				exportWindows, exportLimit, overlapEnd.Sub(start))
		}
		measurement.exportsBound = lastExcess.Sub(started)
		measurement.exportsConfirmation = lastExcess.Add(2 * interval).Sub(started)
		if competitors > 1 && lend {
			confirmed, underService := reclaimShareRecovery(exportWindows, start, lastExcess, interval, expected-locality, exportLimit)
			if confirmed.IsZero() || confirmed.Sub(started) > 2*time.Second || !underService.IsZero() {
				t.Errorf("ready Exports did not sustain its reserved rate: last excess=%v, windows=%v", lastExcessGrant, exportWindows)
			}
			requireSteadyOwner(overlapEnd)
		}
		slices.Sort(latencies)
		if measurement.firstGrant < 0 || measurement.firstGrant > 250*time.Millisecond ||
			(lend && (measurement.rateRecovery == 0 || measurement.rateRecovery > 2*time.Second ||
				measurement.confirmed == 0 || measurement.confirmed > 2*time.Second ||
				measurement.exportsConfirmation > 2*time.Second)) {
			t.Fatalf("lending=%t did not reach the owner timing limits: %+v; last Global grant %s after Media dispatch; Media windows in B/s: %v",
				lend, measurement, lastGlobalGrant.Sub(started), ownerWindows)
		}
		t.Logf("lending=%t first usable owner grant=%v; settled-rate recovery=%v; Global grant pause=%v (confirmed at %v); Exports within reserve plus two quanta from window boundary %v (confirmed at %v, windows %v B); interactive p95=%v p99=%v",
			lend, measurement.firstGrant, measurement.rateRecovery, measurement.globalPause, measurement.confirmed,
			measurement.exportsBound, measurement.exportsConfirmation, exportWindows,
			latencies[(95*len(latencies)-1)/100], latencies[(99*len(latencies)-1)/100])
		if !lastExcessGrant.IsZero() {
			t.Logf("last Exports excess grant during named-owner overlap: %v after Media dispatch", lastExcessGrant.Sub(started))
		}
		if !lastGlobalGrant.IsZero() {
			t.Logf("last Global grant during named-owner overlap: %v after Media dispatch", lastGlobalGrant.Sub(started))
		}
	}
	if measurement != nil {
		firstGrant := started.Add(measurement.firstGrant)
		if len(samples) == 0 || samples[0].start.After(firstGrant) {
			t.Fatalf("no interactive request was offered during the first-grant interval (%s)", measurement.firstGrant)
		}
	}
	totals := pools.Snapshot()
	want := uint64(len(payload))
	if blocked {
		want *= uint64(exportTransfers + 2*competitors)
	}
	if totals.Outstanding != 0 || totals.ReservedBytes != 0 || totals.ChargedBytes != want {
		t.Fatalf("parent accounting after completion: %+v, want %d settled bytes", totals, want)
	}
	for _, pool := range pools.LiveSubpoolSnapshots() {
		poolWant := uint64(len(payload))
		switch pool.Name {
		case "media":
			poolWant *= uint64(competitors)
		case "exports":
			if blocked {
				poolWant *= uint64(exportTransfers)
			} else {
				poolWant = 0
			}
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
