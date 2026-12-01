// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// The client drives constrained-link workloads over HTTP/1, HTTP/2 or HTTP/3.
// Receiver observations are not an emission bound.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go/http3"
)

const (
	bodyHash          = "de92fade8fa07e8ebcb9cf9dacb387fee40947a0d94a9cb9e36504dd469823ed"
	apiHash           = "dc51b8c96c2d745df3bd5590d990230a482fd247123599548e0632fdbf97fc22"
	burstPostCount    = 200
	burstClientCount  = 4
	burstResponseSize = 1024
)

type result struct {
	Status    int     `json:"status"`
	Method    string  `json:"method"`
	Protocol  int     `json:"http_version"`
	Cache     string  `json:"cache_status"`
	Bytes     int64   `json:"bytes"`
	SHA256    string  `json:"sha256"`
	Seconds   float64 `json:"seconds"`
	Offered   float64 `json:"offered_seconds"`
	Reused    bool    `json:"reused"`
	LocalAddr string  `json:"-"`
	OriginID  string  `json:"-"`
	Error     string  `json:"error,omitempty"`
	start     time.Time
	end       time.Time
}

type sample struct {
	at    time.Time
	bytes int64
}

type collector struct {
	mu      sync.Mutex
	samples []sample
	full    bool
}

func (c *collector) add(n int) {
	c.mu.Lock()
	if len(c.samples) == 262144 {
		c.full = true
	} else {
		c.samples = append(c.samples, sample{time.Now(), int64(n)})
	}
	c.mu.Unlock()
}

func (c *collector) excess(rate int64) float64 {
	if len(c.samples) == 0 {
		return 0
	}
	start := c.samples[0].at
	var sum int64
	var minimum, maximum float64
	for _, s := range c.samples {
		before := float64(sum) - float64(rate)*s.at.Sub(start).Seconds()
		if before < minimum {
			minimum = before
		}
		sum += s.bytes
		after := float64(sum) - float64(rate)*s.at.Sub(start).Seconds()
		maximum = max(maximum, after-minimum)
	}
	return maximum
}

func request(client *http.Client, method, url string, scheduled time.Time, samples *collector) result {
	r := result{Method: method, start: time.Now()}
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		r.Reused = info.Reused
		r.LocalAddr = info.Conn.LocalAddr().String()
	}}
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader("export")
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), method, url, body)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	response, err := client.Do(req)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	defer response.Body.Close()
	r.Status, r.Protocol, r.Cache = response.StatusCode, response.ProtoMajor, response.Header.Get("X-Cache")
	r.OriginID = response.Header.Get("X-Fixture-Origin")
	hash := sha256.New()
	buf := make([]byte, 16*1024)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			if samples != nil {
				samples.add(n)
			}
			_, _ = hash.Write(buf[:n])
			r.Bytes += int64(n)
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				r.Error = readErr.Error()
			}
			break
		}
	}
	r.end = time.Now()
	r.SHA256 = hex.EncodeToString(hash.Sum(nil))
	r.Seconds = r.end.Sub(r.start).Seconds()
	r.Offered = r.end.Sub(scheduled).Seconds()
	return r
}

func percentile(values []float64, numerator int) float64 {
	sort.Float64s(values)
	return values[(len(values)*numerator+99)/100-1]
}

func run() error {
	protocol := flag.String("protocol", "", "h1, h2 or h3")
	mode := flag.String("mode", "", "baseline, downloads, flood or post-burst")
	source := flag.String("source", "static", "static, proxy, cache, post or mixed")
	certPath := flag.String("ca", "", "fixture CA certificate")
	rate := flag.Int64("rate", 0, "body-byte rate; zero disables receiver envelope check")
	burst := flag.Int64("burst", 0, "body-byte burst")
	tolerance := flag.Int64("tolerance", 0, "receiver tolerance")
	flag.Parse()
	if (*protocol != "h1" && *protocol != "h2" && *protocol != "h3") ||
		(*mode != "baseline" && *mode != "downloads" && *mode != "flood" && *mode != "post-burst") ||
		(*protocol == "h1" && *mode != "post-burst") ||
		(*mode == "post-burst" && *source != "post") ||
		(*source != "static" && *source != "proxy" && *source != "cache" && *source != "post" && *source != "mixed") ||
		(*protocol != "h1" && *certPath == "") ||
		*rate < 0 || *rate > 1<<30 || *burst < 0 || *burst > 16<<20 || *tolerance < 0 ||
		*tolerance > 1<<30 || (*rate > 0 && *burst == 0) {
		return errors.New("invalid workload arguments")
	}
	var tlsConfig *tls.Config
	base := "http://10.77.0.1:18080"
	if *protocol != "h1" {
		cert, err := os.ReadFile(*certPath)
		if err != nil {
			return err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(cert) {
			return errors.New("invalid fixture certificate")
		}
		tlsConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		base = "https://10.77.0.1:18080"
	}
	if *mode == "post-burst" {
		clients := make([]*http.Client, 0, burstClientCount)
		for range burstClientCount {
			client, closeTransport := fixtureClient(*protocol, tlsConfig)
			defer closeTransport()
			clients = append(clients, client)
		}
		return runPostBurst(clients, base, *protocol, *rate, *burst, *tolerance, os.Stdout)
	}
	client, closeTransport := fixtureClient(*protocol, tlsConfig)
	defer closeTransport()
	return runWorkload(client, base, *protocol, *mode, *source, *rate, *burst, *tolerance, os.Stdout)
}

func fixtureClient(protocol string, tlsConfig *tls.Config) (*http.Client, func()) {
	var transport http.RoundTripper
	var closeTransport func()
	switch protocol {
	case "h1":
		t := &http.Transport{DisableCompression: true, MaxIdleConns: burstPostCount}
		transport, closeTransport = t, t.CloseIdleConnections
	case "h2":
		t := &http.Transport{TLSClientConfig: tlsConfig, ForceAttemptHTTP2: true, MaxConnsPerHost: 1, DisableCompression: true}
		transport, closeTransport = t, t.CloseIdleConnections
	default:
		t := &http3.Transport{TLSClientConfig: tlsConfig, DisableCompression: true}
		transport, closeTransport = t, func() { _ = t.Close() }
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}, closeTransport
}

func runPostBurst(clients []*http.Client, base, protocol string, rate, burst, tolerance int64, output io.Writer) error {
	if len(clients) != burstClientCount {
		return errors.New("POST burst requires four client pools")
	}
	major := map[string]int{"h1": 1, "h2": 2, "h3": 3}[protocol]
	connections := make([]string, len(clients))
	for i, client := range clients {
		warm := request(client, http.MethodGet, base+"/tiny.txt", time.Now(), nil)
		if warm.Error != "" || warm.Status != http.StatusOK || warm.Protocol != major || warm.SHA256 != apiHash {
			return fmt.Errorf("protocol warmup failed: %+v", warm)
		}
		connections[i] = warm.LocalAddr
	}
	type burstResult struct {
		client int
		result result
	}
	var ready sync.WaitGroup
	ready.Add(burstPostCount)
	start := make(chan struct{})
	results := make(chan burstResult, burstPostCount)
	var samples collector
	var scheduled time.Time
	for i := range burstPostCount {
		go func() {
			ready.Done()
			<-start
			client := i % len(clients)
			results <- burstResult{client, request(clients[client], http.MethodPost, base+"/post-burst", scheduled, &samples)}
		}()
	}
	ready.Wait()
	scheduled = time.Now()
	close(start)

	wantHash := sha256.Sum256([]byte(strings.Repeat("x", burstResponseSize)))
	wantSHA := hex.EncodeToString(wantHash[:])
	statuses := make(map[int]int)
	origins := make(map[string]bool)
	latencies := make([]float64, 0, burstPostCount)
	integrity, reused := true, true
	for range burstPostCount {
		entry := <-results
		res := entry.result
		statuses[res.Status]++
		integrity = integrity && res.Error == "" && res.Status == http.StatusOK && res.Protocol == major &&
			res.Bytes == burstResponseSize && res.SHA256 == wantSHA && res.OriginID != "" && !origins[res.OriginID]
		if res.OriginID != "" {
			origins[res.OriginID] = true
		}
		if protocol != "h1" {
			reused = reused && res.Reused && res.LocalAddr == connections[entry.client]
		}
		latencies = append(latencies, res.Offered)
	}
	p95, p99 := percentile(latencies, 95), percentile(latencies, 99)
	latencyOK := p95 <= 10 && p99 <= 15
	envelopeOK := true
	summary := map[string]any{
		"protocol": protocol, "mode": "post-burst", "offered": burstPostCount,
		"client_pools": burstClientCount, "statuses": statuses,
		"unique_origin_responses": len(origins),
		"p95_seconds":             p95, "p99_seconds": p99,
		"integrity_passed": integrity && !samples.full, "latency_passed": latencyOK,
	}
	if protocol != "h1" {
		summary["connection_reused"] = reused
	}
	if rate > 0 {
		excess := samples.excess(rate)
		envelopeOK = excess <= float64(burst+tolerance)
		summary["receiver_envelope"] = map[string]any{
			"max_excess_bytes": excess, "burst_bytes": burst, "tolerance_bytes": tolerance,
			"sample_count": len(samples.samples), "passed": envelopeOK,
			"limitation": "receiver timing does not prove a server emission bound",
		}
	}
	ok := integrity && reused && !samples.full && latencyOK && envelopeOK
	summary["passed"] = ok
	if err := json.NewEncoder(output).Encode(summary); err != nil {
		return err
	}
	if !ok {
		return errors.New("POST burst failed integrity, protocol, connection, envelope or latency checks")
	}
	return nil
}

func runWorkload(client *http.Client, base, protocol, mode, source string, rate, burst, tolerance int64, output io.Writer) error {
	major := 2
	if protocol == "h3" {
		major = 3
	}
	warm := request(client, http.MethodGet, base+"/tiny.txt", time.Now(), nil)
	if warm.Error != "" || warm.Status != 200 || warm.Protocol != major || warm.SHA256 != apiHash {
		return fmt.Errorf("protocol warmup failed: %+v", warm)
	}
	paths := map[string]string{"static": "/sample.bin", "proxy": "/proxy.bin", "cache": "/cached.bin", "post": "/post.bin"}
	var samples collector
	downloads := make([]result, 0, 2)
	api := make([]result, 0, 50)
	var wg sync.WaitGroup
	var mu sync.Mutex
	start := time.Now()
	if mode != "baseline" {
		for i := 0; i < 2; i++ {
			downloadSource := source
			if source == "mixed" {
				downloadSource = "post"
				if i == 0 {
					downloadSource = "proxy"
				}
			}
			method := http.MethodGet
			if downloadSource == "post" {
				method = http.MethodPost
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := request(client, method, base+paths[downloadSource], start, &samples)
				mu.Lock()
				downloads = append(downloads, res)
				mu.Unlock()
			}()
		}
	}
	if mode != "downloads" {
		for i := 0; i < 50; i++ {
			scheduled := start.Add(time.Duration(i) * 200 * time.Millisecond)
			time.Sleep(time.Until(scheduled))
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := request(client, http.MethodGet, base+"/tiny.txt", scheduled, &samples)
				mu.Lock()
				api = append(api, res)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	integrity := true
	reused := true
	postOrigins := make(map[string]bool)
	var latencies []float64
	overlap := 0
	for _, res := range downloads {
		reused = reused && res.Reused && res.LocalAddr == warm.LocalAddr
		integrity = integrity && res.Error == "" && res.Status == 200 && res.Protocol == major && res.Bytes == 2<<20 &&
			res.SHA256 == bodyHash && (source != "cache" || res.Cache == "HIT") &&
			(res.Method != http.MethodPost || res.Cache != "HIT")
		if res.Method == http.MethodPost {
			integrity = integrity && res.OriginID != "" && !postOrigins[res.OriginID]
			postOrigins[res.OriginID] = true
		}
	}
	for _, res := range api {
		reused = reused && res.Reused && res.LocalAddr == warm.LocalAddr
		integrity = integrity && res.Error == "" && res.Status == 200 && res.Protocol == major && res.Bytes == 3 &&
			res.SHA256 == apiHash
		latencies = append(latencies, res.Offered)
		for _, download := range downloads {
			if res.start.Before(download.end) && download.start.Before(res.end) {
				overlap++
				break
			}
		}
	}
	summary := map[string]any{
		"protocol": protocol, "mode": mode, "download_source": source,
		"downloads": downloads, "api": api, "overlapping_api_count": overlap,
		"connection_reused": reused, "elapsed_seconds": time.Since(start).Seconds(),
	}
	integrity = integrity && reused && !samples.full
	latencyOK := true
	if len(latencies) > 0 {
		p95, p99 := percentile(latencies, 95), percentile(latencies, 99)
		summary["api_p95_seconds"], summary["api_p99_seconds"] = p95, p99
		latencyOK = p95 <= 0.150 && p99 <= 0.250
	}
	overlapOK := mode != "flood" || overlap >= 20
	envelopeOK := true
	if rate > 0 && mode != "baseline" {
		excess := samples.excess(rate)
		events := make([][2]int64, len(samples.samples))
		for i, s := range samples.samples {
			events[i] = [2]int64{s.at.Sub(samples.samples[0].at).Nanoseconds(), s.bytes}
		}
		summary["receiver_envelope"] = map[string]any{
			"max_excess_bytes": excess, "burst_bytes": burst, "tolerance_bytes": tolerance,
			"sample_count": len(samples.samples), "passed": excess <= float64(burst+tolerance),
			"scope": "downloads and API responses", "limitation": "receiver timing does not prove a server emission bound",
			"sample_fields": []string{"recorded_ns", "bytes"}, "samples": events,
		}
		envelopeOK = excess <= float64(burst+tolerance)
	}
	ok := integrity && latencyOK && overlapOK && envelopeOK
	summary["integrity_passed"] = integrity
	summary["latency_passed"] = latencyOK
	summary["overlap_passed"] = overlapOK
	summary["passed"] = ok
	if err := json.NewEncoder(output).Encode(summary); err != nil {
		return err
	}
	if !ok {
		return errors.New("workload failed its integrity, protocol, connection, envelope or latency checks")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
