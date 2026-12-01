// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReceiverWindowExcess(t *testing.T) {
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		name    string
		rate    int64
		samples []sample
		want    float64
	}{
		{"overlap", 100, []sample{{start, 100}, {start.Add(100 * time.Millisecond), 100}}, 190},
		{"large-rate", 1 << 30, []sample{{start, 200}, {start.Add(20 * time.Second), 500}}, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := collector{samples: tc.samples}
			if got := c.excess(tc.rate); math.Abs(got-tc.want) > 0.001 {
				t.Fatalf("maximum excess = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWorkloadOverHTTP2(t *testing.T) {
	body := make([]byte, 2<<20)
	for block := 0; block < 2048; block++ {
		for offset := 0; offset < 1024; offset += 2 {
			body[block*1024+offset] = byte(block >> 8)
			body[block*1024+offset+1] = byte(block)
		}
	}

	for _, tt := range []struct {
		name        string
		mode        string
		source      string
		corrupt     bool
		wantSuccess bool
	}{
		{"flood with cached downloads", "flood", "cache", false, true},
		{"corrupt download", "downloads", "static", true, false},
		{"POST exports", "downloads", "post", false, true},
		{"mixed GET and POST", "downloads", "mixed", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var apiRequests atomic.Int32
			var postRequests atomic.Int32
			release := make(chan struct{})
			var releaseOnce sync.Once
			if tt.mode == "downloads" {
				releaseOnce.Do(func() { close(release) })
			}
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/tiny.txt" {
					if apiRequests.Add(1) >= 26 {
						releaseOnce.Do(func() { close(release) })
					}
					_, _ = io.WriteString(w, "ok\n")
					return
				}
				if r.URL.Path == "/cached.bin" {
					w.Header().Set("X-Cache", "HIT")
				}
				if r.URL.Path == "/post.bin" {
					requestBody, err := io.ReadAll(r.Body)
					if err != nil || r.Method != http.MethodPost || string(requestBody) != "export" {
						http.Error(w, "invalid export", http.StatusBadRequest)
						return
					}
					w.Header().Set("X-Fixture-Origin", fmt.Sprint(postRequests.Add(1)))
				} else if r.Method != http.MethodGet {
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
					return
				}
				if tt.corrupt {
					_, _ = io.WriteString(w, "corrupt")
					return
				}
				_, _ = w.Write(body[:1])
				w.(http.Flusher).Flush()
				<-release
				_, _ = w.Write(body[1:])
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()
			defer releaseOnce.Do(func() { close(release) })
			var output bytes.Buffer
			err := runWorkload(server.Client(), server.URL, "h2", tt.mode, tt.source, 1<<30, 65536, 1<<30, &output)
			var got struct {
				Passed           bool     `json:"passed"`
				IntegrityPassed  bool     `json:"integrity_passed"`
				LatencyPassed    bool     `json:"latency_passed"`
				ConnectionReused bool     `json:"connection_reused"`
				Overlap          int      `json:"overlapping_api_count"`
				Downloads        []result `json:"downloads"`
				API              []result `json:"api"`
				ReceiverEnvelope struct {
					Passed bool `json:"passed"`
				} `json:"receiver_envelope"`
			}
			if err := json.Unmarshal(output.Bytes(), &got); err != nil {
				t.Fatalf("decode result: %v", err)
			}
			wantPassed := tt.wantSuccess && got.LatencyPassed
			if (err == nil) != wantPassed || got.Passed != wantPassed ||
				got.IntegrityPassed != tt.wantSuccess || !got.ConnectionReused || len(got.Downloads) != 2 {
				t.Fatalf("unexpected result: %+v", got)
			}
			if tt.wantSuccess && tt.mode == "flood" && (len(got.API) != 50 || got.Overlap < 20 || !got.ReceiverEnvelope.Passed) {
				t.Fatalf("flood did not satisfy its workload contract: %+v", got)
			}
			if tt.source == "post" || tt.source == "mixed" {
				methods := map[string]int{}
				for _, download := range got.Downloads {
					methods[download.Method]++
				}
				if methods[http.MethodPost] != map[bool]int{true: 2, false: 1}[tt.source == "post"] {
					t.Fatalf("unexpected download methods: %v", methods)
				}
			}
		})
	}
}

func TestPostBurstOverHTTP2RequiresUniqueCompleteResponses(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprintf("duplicate-origin=%t", duplicate), func(t *testing.T) {
			var arrivals atomic.Int32
			release := make(chan struct{})
			var releaseOnce sync.Once
			timer := time.AfterFunc(10*time.Second, func() { releaseOnce.Do(func() { close(release) }) })
			defer timer.Stop()
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/tiny.txt" {
					_, _ = io.WriteString(w, "ok\n")
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.Path != "/post-burst" || string(body) != "export" {
					http.Error(w, "invalid POST", http.StatusBadRequest)
					return
				}
				id := arrivals.Add(1)
				if id == burstPostCount {
					releaseOnce.Do(func() { close(release) })
				}
				<-release
				if duplicate && id == burstPostCount {
					id = 1
				}
				w.Header().Set("X-Fixture-Origin", fmt.Sprint(id))
				_, _ = io.WriteString(w, strings.Repeat("x", burstResponseSize))
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			defer func() {
				releaseOnce.Do(func() { close(release) })
				server.Close()
			}()
			tlsConfig := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			clients := make([]*http.Client, 0, burstClientCount)
			for range burstClientCount {
				client, closeTransport := fixtureClient("h2", tlsConfig)
				defer closeTransport()
				clients = append(clients, client)
			}
			var output bytes.Buffer
			err := runPostBurst(clients, server.URL, "h2", 1<<30, 65536, 1<<30, &output)
			var got struct {
				Passed           bool `json:"passed"`
				IntegrityPassed  bool `json:"integrity_passed"`
				ConnectionReused bool `json:"connection_reused"`
				UniqueOrigins    int  `json:"unique_origin_responses"`
			}
			if err := json.Unmarshal(output.Bytes(), &got); err != nil {
				t.Fatalf("decode result: %v", err)
			}
			wantUnique := burstPostCount
			if duplicate {
				wantUnique--
			}
			if (err == nil) == duplicate || got.Passed == duplicate || got.IntegrityPassed == duplicate ||
				!got.ConnectionReused || got.UniqueOrigins != wantUnique || arrivals.Load() != burstPostCount {
				t.Fatalf("burst result=%+v arrivals=%d error=%v", got, arrivals.Load(), err)
			}
		})
	}
}

func TestWorkloadRejectsInvalidArgumentsAndCertificate(t *testing.T) {
	invalidCert := filepath.Join(t.TempDir(), "invalid.pem")
	if err := os.WriteFile(invalidCert, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name        string
		args        []string
		want        string
		wantMissing bool
	}{
		{"arguments", []string{"--protocol", "h1"}, "invalid workload arguments", false},
		{"burst source", []string{"--protocol", "h1", "--mode", "post-burst"}, "invalid workload arguments", false},
		{"missing certificate", []string{"--protocol", "h2", "--mode", "baseline", "--ca", filepath.Join(t.TempDir(), "missing")}, "", true},
		{"invalid certificate", []string{"--protocol", "h2", "--mode", "baseline", "--ca", invalidCert}, "invalid fixture certificate", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			originalArgs, originalFlags := os.Args, flag.CommandLine
			t.Cleanup(func() { os.Args, flag.CommandLine = originalArgs, originalFlags })
			os.Args = append([]string{"multiplex"}, tt.args...)
			flag.CommandLine = flag.NewFlagSet("multiplex", flag.ContinueOnError)
			err := run()
			if err == nil || (tt.wantMissing && !errors.Is(err, os.ErrNotExist)) ||
				(!tt.wantMissing && !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("run() error = %v, want %q (missing=%t)", err, tt.want, tt.wantMissing)
			}
		})
	}
}

func TestWorkloadRejectsInvalidWarmup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	err := runWorkload(server.Client(), server.URL, "h2", "downloads", "static", 0, 0, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "protocol warmup failed") {
		t.Fatalf("runWorkload error = %v", err)
	}
	clients := []*http.Client{server.Client(), server.Client(), server.Client(), server.Client()}
	err = runPostBurst(clients, server.URL, "h1", 0, 0, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "protocol warmup failed") {
		t.Fatalf("runPostBurst error = %v", err)
	}
}

type failingRoundTripper struct{}

func (failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("transport unavailable")
}

func TestRequestReportsFailures(t *testing.T) {
	invalid := request(http.DefaultClient, http.MethodGet, "://invalid", time.Now(), nil)
	if invalid.Error == "" {
		t.Fatal("invalid URL was accepted")
	}
	transport := request(&http.Client{Transport: failingRoundTripper{}}, http.MethodGet, "http://example.test", time.Now(), nil)
	if !strings.Contains(transport.Error, "transport unavailable") {
		t.Fatalf("transport error = %q", transport.Error)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "short")
	}))
	defer server.Close()
	body := request(server.Client(), http.MethodGet, server.URL, time.Now(), nil)
	if !strings.Contains(body.Error, "unexpected EOF") || body.Bytes != 5 {
		t.Fatalf("truncated response = %+v", body)
	}
}

func TestCollectorEnforcesSampleLimit(t *testing.T) {
	var c collector
	for i := 0; i < 262145; i++ {
		c.add(1)
	}
	if !c.full || len(c.samples) != 262144 {
		t.Fatalf("sample limit not enforced: full=%t count=%d", c.full, len(c.samples))
	}
}
