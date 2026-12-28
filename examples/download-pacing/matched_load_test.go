// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build linux

package pacingload

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go/http3"
)

const (
	parentRate      = 8_000_000
	parentBurst     = 65_536
	bodyBytes       = 1 << 20
	capsChildRate   = 5_000_000
	capsExportsRate = 1_500_000
	apiRequests     = 25_000
	bodiesPerOrigin = 20
)

func TestMatchedPacingLoad(t *testing.T) {
	binary := os.Getenv("JUL_PACING_LOAD_BINARY")
	if binary == "" {
		t.Skip("set JUL_PACING_LOAD_BINARY to run the matched workload")
	}
	mode, traffic, direction := os.Getenv("JUL_PACING_LOAD_MODE"), os.Getenv("JUL_PACING_LOAD_TRAFFIC"), os.Getenv("JUL_PACING_LOAD_DIRECTION")
	if !slices.Contains([]string{"disabled", "flat", "hard", "lend"}, mode) ||
		!slices.Contains([]string{"solo", "mixed", "api", "stalled", "caps", "caps-bypass"}, traffic) ||
		!slices.Contains([]string{"download", "upload"}, direction) {
		t.Fatal("expected MODE=disabled|flat|hard|lend, TRAFFIC=solo|mixed|api|stalled|caps|caps-bypass, and DIRECTION=download|upload")
	}
	bypass := traffic == "caps-bypass"
	caps := traffic == "caps" || bypass
	if caps && mode == "disabled" {
		t.Fatal("caps requires flat (negative control), hard or lend")
	}
	if bypass && mode != "hard" {
		t.Fatal("caps-bypass requires hard mode so reservation priority cannot mask the removed ceiling")
	}
	protocol := 1
	if value := os.Getenv("JUL_PACING_LOAD_PROTOCOL"); value != "" {
		var err error
		protocol, err = strconv.Atoi(value)
		if err != nil || protocol < 1 || protocol > 3 {
			t.Fatal("expected PROTOCOL=1|2|3")
		}
	}
	topology := os.Getenv("JUL_PACING_LOAD_TOPOLOGY")
	if topology == "" {
		topology = "independent"
	}
	if topology != "independent" && topology != "shared" || topology == "shared" && protocol == 1 {
		t.Fatal("expected TOPOLOGY=independent|shared (shared requires HTTP/2 or HTTP/3)")
	}
	dir := t.TempDir()
	// Run in a private network namespace. The fixed non-ephemeral port
	// cannot be picked up by a loopback client or origin during startup.
	const addr = "127.0.0.1:18091"
	scheme := "http"
	var roots *x509.CertPool
	var tlsConfig string
	if protocol != 1 {
		scheme = "https"
		roots, tlsConfig = matchedPacingTLS(t, dir, protocol)
	}
	payload := bytes.Repeat([]byte{7}, bodyBytes)
	digest := fmt.Sprintf("%x", sha256.Sum256(payload))
	names := []string{"media", "exports", "direct"}
	cfg := "[observability.access_log]\nenabled = false\n"
	var adminToken string
	if caps {
		adminToken = rand.Text()
		cfg += fmt.Sprintf("\n[admin]\nenabled = true\nlisten = \"127.0.0.1:18092\"\nconsole = false\nrate_limit_read_per_min = 2400\ntoken = %q\n", adminToken)
	}
	upload, named := direction == "upload", mode == "hard" || mode == "lend"
	if mode != "disabled" {
		cfg += fmt.Sprintf("\n[%s_pacing]\nenabled = true\nrate_bytes_per_second = %d\nburst_bytes = %d\n", direction, parentRate, parentBurst)
		if upload {
			cfg += "admission_timeout = \"5s\"\n"
		}
	}
	if named {
		cfg += fmt.Sprintf("lend_unused_capacity = %t\n", mode == "lend")
		for i, name := range names[:2] {
			childRate, reserve := parentRate, []int{3_360_000, 2_240_000}[i]
			if caps {
				childRate = []int{capsChildRate, capsExportsRate}[i]
				if i == 1 {
					reserve = 1_200_000
					if bypass {
						childRate = parentRate
					}
				}
			}
			cfg += fmt.Sprintf("[%s_pacing.subpools.%s]\nrate_bytes_per_second = %d\nburst_bytes = %d\nreserved_rate_bytes_per_second = %d\n",
				direction, name, childRate, parentBurst, reserve)
		}
	}
	stalled := traffic == "stalled"
	shaped := stalled || traffic == "api"
	stallEntered, releaseStall, stopOrigin := make(chan struct{}), make(chan struct{}), make(chan struct{})
	reportStall := sync.OnceFunc(func() { close(stallEntered) })
	defer close(stopOrigin)
	origins := names
	if shaped {
		origins = append(slices.Clone(names), "interactive")
	}
	for _, name := range origins {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		origin := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if name == "interactive" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if name == "media" && stalled && r.URL.Query().Has("stall") {
				reportStall()
				select {
				case <-releaseStall:
				case <-r.Context().Done():
					return
				case <-stopOrigin:
					return
				}
			}
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				_, _ = w.Write(payload)
				return
			}
			hash := sha256.New()
			n, err := io.Copy(hash, r.Body)
			if err != nil || n != bodyBytes {
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			w.Header().Set("X-Body-SHA256", hex.EncodeToString(hash.Sum(nil)))
			w.WriteHeader(http.StatusNoContent)
		})}
		t.Cleanup(func() { _ = origin.Close() })
		go func() {
			if err := origin.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("%s origin: %v", name, err)
			}
		}()
		cfg += fmt.Sprintf("\n[[upstreams]]\nname = %q\nservers = [%q]\n", name, listener.Addr().String())
		if shaped {
			cfg += "[upstreams.resilience]\nmax_active_requests = 32\nmax_pending_requests = 32\n"
		}
	}
	cfg += fmt.Sprintf("\n[[servers]]\nlisten = %q\nclient_max_body_size = \"2m\"\n%s[[servers.locations]]\nmatch = {type = \"exact\", path = \"/interactive\"}\n", addr, tlsConfig)
	if shaped {
		cfg += "proxy_pass = \"http://interactive\"\n"
	} else {
		cfg += "return = 204\n"
	}
	for i, name := range names {
		cfg += fmt.Sprintf("\n[[servers.locations]]\nmatch = {type = \"exact\", path = \"/%s\"}\nproxy_pass = \"http://%s\"\n", name, name)
		if upload && mode != "disabled" {
			cfg += "upload_pacing_methods = [\"PUT\"]\n"
		}
		if named && i < 2 {
			cfg += fmt.Sprintf("%s_pacing_subpool = %q\n", direction, name)
		}
	}
	path := filepath.Join(dir, "jul.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "version.key")
	if output, err := exec.CommandContext(t.Context(), binary, "version-key", "init", "--file", key).CombinedOutput(); err != nil {
		t.Fatalf("provision fixture version key: %v: %s", err, output)
	}
	log, err := os.Create(filepath.Join(dir, "jul.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	ctx, cancel := context.WithCancel(t.Context())
	process := exec.CommandContext(ctx, binary, "serve", "-config", path, "--effective-version-key-file", key)
	process.Cancel = func() error { return process.Process.Signal(os.Interrupt) }
	process.WaitDelay = 5 * time.Second
	process.Env = append(os.Environ(), "GOMAXPROCS=4")
	process.Stdout, process.Stderr = log, log
	defer cancel()
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if err := process.Wait(); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("stop Jul: %v", err)
		}
	}()
	base := scheme + "://" + addr
	const interactive = 3
	apiMethod := http.MethodGet
	if shaped {
		apiMethod = http.MethodHead
	}
	client := matchedPacingClient(t, protocol, roots, topology == "shared")
	clients := [4]*http.Client{client, client, client, client}
	if topology == "independent" && (caps || stalled || traffic == "mixed") {
		for i := range names {
			clients[i] = matchedPacingClient(t, protocol, roots, false)
		}
	}
	var connections [4]sync.Map
	request := func(class int, target, method string, body []byte, want string, download bool) error {
		var observed *sync.Map
		if shaped || caps {
			observed = &connections[class]
		}
		return checkBody(clients[class], target, method, body, want, download, protocol, observed)
	}
	api := func() error { return request(interactive, base+"/interactive", apiMethod, nil, "", false) }
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if err := api(); err == nil {
			break
		} else if time.Now().After(deadline) {
			contents, readErr := os.ReadFile(log.Name())
			t.Fatalf("Jul did not start: %v; log read: %v\n%s", err, readErr, contents)
		}
	}
	if caps {
		testMatchedPacingCaps(t, func(class int, method string, body []byte) error {
			return request(class, base+"/"+names[class], method, body, digest, method == http.MethodGet)
		}, direction, adminToken, payload, named, bypass)
		if named {
			verifyMatchedConnections(t, &connections, topology, 0, 1, 2, interactive)
		} else {
			verifyMatchedConnections(t, &connections, topology, 0, interactive)
		}
		return
	}
	pid := process.Process.Pid
	before, _, err := processStats(pid)
	if err != nil {
		t.Fatal(err)
	}
	type job struct {
		index int
		due   time.Time
	}
	requests, batch := apiRequests, 10
	cadence, minRPS, p95Limit, p99Limit := 2*time.Millisecond, 4950.0, 25.0, 50.0
	if shaped {
		requests, batch, cadence = 1_000, 1, 5*time.Millisecond
		minRPS, p95Limit, p99Limit = 198, 100, 250
	}
	queue := make(chan job, requests)
	latencies := make([]time.Duration, requests)
	requestErrors := make([]error, requests)
	var workers sync.WaitGroup
	for range 32 {
		workers.Go(func() {
			for task := range queue {
				requestErrors[task.index] = api()
				latencies[task.index] = time.Since(task.due)
			}
		})
	}
	var done, window [3]atomic.Int32
	var transferErrors [3][bodiesPerOrigin]error
	var bulk sync.WaitGroup
	if stalled {
		bulk.Go(func() {
			target := base + "/media?stall"
			if upload {
				transferErrors[0][0] = request(0, target, http.MethodPut, payload, digest, false)
			} else {
				transferErrors[0][0] = request(0, target, http.MethodGet, nil, digest, true)
			}
			if transferErrors[0][0] == nil {
				done[0].Add(1)
			}
		})
		select {
		case <-stallEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("Media never reached its upstream stall")
		}
	}
	start := time.Now()
	if traffic == "mixed" || stalled {
		for i, name := range names {
			for j := range bodiesPerOrigin {
				if stalled && i == 0 && j == 0 {
					continue
				}
				bulk.Go(func() {
					time.Sleep(time.Until(start.Add(time.Duration(j)*250*time.Millisecond + time.Duration(i)*20*time.Millisecond)))
					var err error
					if upload {
						err = request(i, base+"/"+name, http.MethodPut, payload, digest, false)
					} else {
						err = request(i, base+"/"+name, http.MethodGet, nil, digest, true)
					}
					transferErrors[i][j] = err
					if err == nil {
						done[i].Add(1)
						if time.Since(start) <= 5*time.Second {
							window[i].Add(1)
						}
					}
				})
			}
		}
	}
	var beforeRelease [3]int32
	for i := 0; i < requests; i += batch {
		due := start.Add(time.Duration(i/batch) * cadence)
		time.Sleep(time.Until(due))
		if stalled && i == 600 {
			for j := range done {
				beforeRelease[j] = done[j].Load()
			}
			close(releaseStall)
		}
		for j := i; j < i+batch; j++ {
			queue <- job{j, due}
		}
	}
	close(queue)
	workers.Wait()
	elapsed := time.Since(start)
	afterWindow, _, windowErr := processStats(pid)
	bulk.Wait()
	totalElapsed := time.Since(start)
	after, peak, err := processStats(pid)
	if err := errors.Join(err, windowErr, errors.Join(requestErrors...)); err != nil {
		t.Fatal(err)
	}
	var verified, during [3]int32
	for i, origin := range transferErrors {
		if err := errors.Join(origin[:]...); err != nil {
			t.Fatal(err)
		}
		verified[i], during[i] = done[i].Load(), window[i].Load()
		if (traffic == "mixed" || stalled) && verified[i] != bodiesPerOrigin {
			t.Fatalf("%s: verified %d/%d bodies", names[i], verified[i], bodiesPerOrigin)
		}
	}
	slices.Sort(latencies)
	ms := func(p int) float64 { return float64(latencies[requests*p/100]) / float64(time.Millisecond) }
	rps := float64(requests) / elapsed.Seconds()
	result := map[string]any{
		"jul": binary, "mode": mode, "traffic": traffic, "direction": direction, "runs": requests,
		"protocol": protocol, "topology": topology, "transfers_completed_while_stalled": beforeRelease,
		"rps": rps, "cpu_ticks": afterWindow - before, "peak_rss_kib": peak,
		"p50_ms": ms(50), "p95_ms": ms(95), "p99_ms": ms(99),
		"transfers_verified": verified, "transfers_completed_in_window": during,
		"total_cpu_ticks": after - before, "total_seconds": totalElapsed.Seconds(),
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(err)
	}
	if rps < minRPS || ms(95) >= p95Limit || ms(99) >= p99Limit {
		t.Fatalf("API did not meet the predeclared %.0f req/s, p95 <%.0f ms, p99 <%.0f ms gate", minRPS, p95Limit, p99Limit)
	}
	if stalled && (beforeRelease[1] == 0 || beforeRelease[2] == 0) {
		t.Fatalf("Exports and Global must each finish a verified body with Media stalled: %v", beforeRelease)
	}
	if stalled {
		verifyMatchedConnections(t, &connections, topology, 0, 1, 2, interactive)
	} else if shaped {
		verifyMatchedConnections(t, &connections, topology, interactive)
	}
}

func testMatchedPacingCaps(t *testing.T, transfer func(int, string, []byte) error, direction, token string, payload []byte, named, bypass bool) {
	t.Helper()
	control := &http.Client{Timeout: 2 * time.Second}
	defer control.CloseIdleConnections()
	method := http.MethodGet
	requestPayload := []byte(nil)
	if direction == "upload" {
		method, requestPayload = http.MethodPut, payload
	}
	const transfersPerClass = 12
	parentMetric := "jul_" + direction + "_pacing_charged_bytes_total"
	childMetric := "jul_" + direction + "_pacing_subpool_charged_bytes_total"
	metrics := []string{parentMetric, childMetric + `{pool="media"}`, childMetric + `{pool="exports"}`}
	if !named {
		metrics = metrics[:1]
	}
	sample := func() []int64 { return readPacingCounters(t, control, token, metrics) }
	const groupBytes = int64(transfersPerClass * bodyBytes)
	rates := []int64{parentRate, capsChildRate, capsExportsRate}
	runPhase := func(classes ...int) {
		before := sample()
		start := time.Now()
		var workers sync.WaitGroup
		results := make(chan error, len(classes)*transfersPerClass)
		for _, class := range classes {
			for range transfersPerClass {
				workers.Go(func() {
					if bypass && class == 1 {
						time.Sleep(time.Until(start.Add(750 * time.Millisecond)))
					}
					results <- transfer(class, method, requestPayload)
				})
			}
		}
		finished := make(chan time.Duration, 1)
		go func() {
			workers.Wait()
			finished <- time.Since(start)
		}()
		type counterSample struct {
			at      time.Time
			charged []int64
			mixed   bool
		}
		var history []counterSample
		carry := []int64{int64(len(classes)*transfersPerClass) * parentBurst, transfersPerClass * parentBurst, transfersPerClass * parentBurst}
		exportOverrunUnderContention, saturated, sawContention := false, false, false
		check := func() []int64 {
			scrapeStart := time.Now()
			charged := sample()
			scrapeEnd := time.Now()
			elapsed := scrapeEnd.Sub(start)
			for i := range charged {
				charged[i] -= before[i]
				if limit := pacingCapEnvelope(rates[i], elapsed, 0); charged[i] > limit && (!bypass || i != 2) {
					t.Fatalf("classes=%v counter=%s exceeded its envelope: duration=%v bytes=%d limit=%d",
						classes, metrics[i], elapsed, charged[i], limit)
				}
			}
			direct := charged[0]
			if named {
				direct -= charged[1] + charged[2]
			}
			mixed := len(classes) == 3 && min(charged[1], charged[2], direct) >= parentBurst &&
				max(charged[1], charged[2], direct) < groupBytes
			sawContention = sawContention || mixed
			// Settlements can land after issue. Allow one pending grant
			// up to the burst per active transfer at the window's start.
			for _, prior := range history {
				if scrapeStart.Sub(prior.at) < 500*time.Millisecond {
					break
				}
				window := scrapeEnd.Sub(prior.at)
				for i := range charged {
					delta := charged[i] - prior.charged[i]
					if limit := pacingCapEnvelope(rates[i], window, carry[i]); delta > limit {
						if bypass && i == 2 {
							exportOverrunUnderContention = exportOverrunUnderContention || (prior.mixed && mixed)
						} else {
							t.Fatalf("classes=%v counter=%s exceeded its interval envelope: window=%v delta=%d limit=%d",
								classes, metrics[i], window, delta, limit)
						}
					}
				}
			}
			history = append(history, counterSample{at: scrapeStart, charged: charged, mixed: mixed})
			if len(classes) == 2 && min(charged[1], direct) >= parentBurst && max(charged[1], direct) < groupBytes &&
				elapsed >= time.Second && charged[0] >= parentRate*int64(elapsed)/int64(time.Second)*9/10 {
				saturated = true
			}
			return charged
		}
		var elapsed time.Duration
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for elapsed == 0 {
			select {
			case elapsed = <-finished:
			case <-ticker.C:
				check()
			}
		}
		close(results)
		for err := range results {
			if err != nil {
				t.Fatal(err)
			}
		}
		charged := check()
		want := []int64{groupBytes * int64(len(classes)), 0, 0}
		if named {
			for _, class := range classes {
				if class < 2 {
					want[class+1] = groupBytes
				}
			}
		}
		if !slices.Equal(charged, want[:len(metrics)]) {
			t.Fatalf("accounting for %v: got %v; want %v", classes, charged, want[:len(metrics)])
		}
		if !named && charged[0] <= pacingCapEnvelope(capsChildRate, elapsed, 0) {
			t.Fatalf("flat control stayed within the solo Media child envelope: charged=%d elapsed=%v", charged[0], elapsed)
		}
		if len(classes) == 1 {
			expectedRate := int64(parentRate)
			if named {
				expectedRate = rates[classes[0]+1]
			}
			if minimum := expectedRate * int64(elapsed) / int64(time.Second) * 9 / 10; charged[0] < minimum {
				t.Fatalf("solo class %v did not saturate the tested cap: time=%v settled=%d minimum=%d", classes, elapsed, charged[0], minimum)
			}
		} else if len(classes) == 2 && !saturated {
			t.Fatal("Media and Global did not saturate the parent while both were active")
		} else if len(classes) == 3 && (!sawContention || (bypass && !exportOverrunUnderContention)) {
			t.Fatalf("mixed run failed its contention control: overlapped=%t bypass=%t measured Exports interval overrun=%t", sawContention, bypass, exportOverrunUnderContention)
		}
		t.Logf("caps classes=%v duration=%v settled=%v saturated under contention=%t Exports overrun=%t",
			classes, elapsed, charged, saturated, exportOverrunUnderContention)
	}
	if !bypass {
		runPhase(0)
	}
	if named && !bypass {
		runPhase(1)
		runPhase(0, 2)
	}
	if named {
		runPhase(0, 1, 2)
	}
}

func pacingCapEnvelope(rate int64, elapsed time.Duration, carry int64) int64 {
	return rate*int64(elapsed)/int64(time.Second) + parentBurst + carry
}

func TestPacingCapEnvelopeDetectsLateOverrun(t *testing.T) {
	const rate = capsExportsRate
	const earlier, later = 3_000_000, 9_000_000
	if earlier > pacingCapEnvelope(rate, 4*time.Second, 0) || later > pacingCapEnvelope(rate, 6*time.Second, 0) {
		t.Fatal("negative control must stay within both phase prefixes")
	}
	if later-earlier <= pacingCapEnvelope(rate, 2*time.Second, 12*parentBurst) {
		t.Fatal("late overrun must exceed the interval cap even with outstanding-grant carryover")
	}
}

func readPacingCounters(t *testing.T, client *http.Client, token string, metrics []string) []int64 {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:18092/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("pacing counters returned %d: %v", res.StatusCode, err)
	}
	totals := make([]int64, len(metrics))
	for i, name := range metrics {
		var found bool
		for line := range strings.SplitSeq(string(body), "\n") {
			raw, ok := strings.CutPrefix(line, name+" ")
			if !ok {
				continue
			}
			n, err := strconv.ParseFloat(raw, 64)
			if err != nil || n < 0 || n >= 1<<53 || n != float64(int64(n)) {
				t.Fatalf("invalid counter %q: %q", name, raw)
			}
			totals[i], found = int64(n), true
			break
		}
		if !found {
			t.Fatalf("missing counter %q", name)
		}
	}
	return totals
}

func processStats(pid int) (cpuTicks int64, peakKiB int, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
	if len(fields) < 13 {
		return 0, 0, fmt.Errorf("missing CPU ticks in /proc/%d/stat", pid)
	}
	user, userErr := strconv.ParseInt(fields[11], 10, 64)
	kernel, kernelErr := strconv.ParseInt(fields[12], 10, 64)
	if err := errors.Join(userErr, kernelErr); err != nil {
		return 0, 0, err
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(status), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "VmHWM:" && fields[2] == "kB" {
			rss, err := strconv.Atoi(fields[1])
			return user + kernel, rss, err
		}
	}
	return 0, 0, fmt.Errorf("missing VmHWM in /proc/%d/status", pid)
}

func matchedPacingTLS(t *testing.T, dir string, protocol int) (*x509.CertPool, string) {
	t.Helper()
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, "fixture.crt"), filepath.Join(dir, "fixture.key")
	for _, entry := range []struct {
		path, kind string
		data       []byte
	}{{certPath, "CERTIFICATE", cert.Certificate[0]}, {keyPath, "PRIVATE KEY", key}} {
		if err := os.WriteFile(entry.path, pem.EncodeToMemory(&pem.Block{Type: entry.kind, Bytes: entry.data}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	config := fmt.Sprintf("[servers.tls]\nenabled = true\ncert = %q\nkey = %q\n", certPath, keyPath)
	if protocol == 3 {
		config += "[servers.http3]\nenabled = true\n"
	}
	return roots, config
}

func matchedPacingClient(t *testing.T, protocol int, roots *x509.CertPool, shared bool) *http.Client {
	t.Helper()
	tlsConfig := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	c := &http.Client{Timeout: 15 * time.Second}
	if protocol == 3 {
		transport := &http3.Transport{TLSClientConfig: tlsConfig, DisableCompression: true}
		c.Transport = transport
		t.Cleanup(func() {
			if err := transport.Close(); err != nil {
				t.Errorf("close HTTP/3 client: %v", err)
			}
		})
	} else {
		transport := &http.Transport{TLSClientConfig: tlsConfig, MaxIdleConnsPerHost: 64, DisableCompression: true}
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetHTTP1(protocol == 1)
		transport.Protocols.SetHTTP2(protocol == 2)
		if shared {
			transport.MaxConnsPerHost = 1
		}
		c.Transport = transport
		t.Cleanup(c.CloseIdleConnections)
	}
	return c
}

func verifyMatchedConnections(t *testing.T, connections *[4]sync.Map, topology string, classes ...int) {
	t.Helper()
	owners := make(map[string]int)
	for _, class := range classes {
		count := 0
		connections[class].Range(func(key, _ any) bool {
			id := key.(string)
			count++
			if owner, ok := owners[id]; topology == "independent" && ok && owner != class {
				t.Errorf("independent classes %d and %d shared a connection", owner, class)
			}
			owners[id] = class
			return true
		})
		if count == 0 {
			t.Errorf("class %d did not verify a connection", class)
		}
	}
	if topology == "shared" && len(owners) != 1 {
		t.Errorf("shared topology used %d connections, want exactly one", len(owners))
	}
}

func checkBody(c *http.Client, target, method string, payload []byte, want string, download bool, protocol int, observed *sync.Map) error {
	r, err := http.NewRequest(method, target, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	var tcpAddress string
	if observed != nil && protocol == 1 {
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			tcpAddress = info.Conn.LocalAddr().String()
		}}
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
	}
	res, err := c.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.ProtoMajor != protocol {
		return fmt.Errorf("%s %s: negotiated %s, want HTTP/%d", method, r.URL.Path, res.Proto, protocol)
	}
	if observed != nil {
		id := tcpAddress
		if protocol != 1 && res.TLS != nil {
			key, err := res.TLS.ExportKeyingMaterial("EXPORTER-jul-qualification-connection", nil, 32)
			if err != nil {
				return fmt.Errorf("identify fixture TLS connection: %w", err)
			}
			id = string(key)
		}
		if id == "" {
			return fmt.Errorf("%s %s: no connection identity for HTTP/%d", method, r.URL.Path, protocol)
		}
		observed.LoadOrStore(id, struct{}{})
	}
	h := sha256.New()
	n, err := io.Copy(h, res.Body)
	if err != nil {
		return err
	}
	if download {
		if res.StatusCode == http.StatusOK && n == bodyBytes && hex.EncodeToString(h.Sum(nil)) == want {
			return nil
		}
	} else if res.StatusCode == http.StatusNoContent && n == 0 && res.Header.Get("X-Body-SHA256") == want {
		return nil
	}
	return fmt.Errorf("%s %s: unexpected status %d, size %d, or checksum", method, r.URL.Path, res.StatusCode, n)
}
