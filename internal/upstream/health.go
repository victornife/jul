// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"jul/internal/backendtls"
	"jul/internal/config"
)

// HealthHook is called when the active checker changes a backend's health
// verdict (and once per backend at startup to seed the initial state). It is
// used to drive a per-backend health gauge. It may be nil.
type HealthHook func(pool, backend string, healthy bool)

// ProbeHook is called after every probe with its outcome and latency, used to
// drive probe counters and a latency histogram. It may be nil.
// ProbeHook reports one active health-check probe. source names the proxy
// surface that owns the registry ("http" or "stream"), because an upstream used
// by both is probed by each and the two must be separable.
type ProbeHook func(pool, source string, success bool, latency time.Duration)

// healthParams is the resolved, validated probe configuration for a pool.
type healthParams struct {
	typ                string // "http" | "tcp" | "grpc"
	host               string
	headers            map[string]string
	path               string
	interval           time.Duration
	timeout            time.Duration
	healthyThreshold   int
	unhealthyThreshold int
	expectStatus       []int
	expectBody         string
	// service is the grpc.health.v1.HealthCheckRequest service name for a
	// "grpc" probe. Empty means whole-server health. Unused otherwise.
	service string
}

// healthParamsFrom resolves a HealthCheckConfig into probe parameters, applying
// the same defaults as the config parser so a checker started directly (for
// example in tests) behaves identically to one built from a parsed config.
func healthParamsFrom(cfg config.HealthCheckConfig) healthParams {
	p := healthParams{
		typ:                cfg.Type,
		path:               cfg.Path,
		host:               cfg.Host,
		headers:            maps.Clone(cfg.Headers),
		interval:           cfg.Interval.Std(),
		timeout:            cfg.Timeout.Std(),
		healthyThreshold:   cfg.HealthyThreshold,
		unhealthyThreshold: cfg.UnhealthyThreshold,
		expectStatus:       append([]int(nil), cfg.ExpectStatus...),
		expectBody:         cfg.ExpectBody,
		service:            cfg.Service,
	}
	if p.typ == "" {
		p.typ = "http"
	}
	if p.interval <= 0 {
		p.interval = 5 * time.Second
	}
	if p.timeout <= 0 || p.timeout >= p.interval {
		p.timeout = p.interval / 2
	}
	if p.healthyThreshold < 1 {
		p.healthyThreshold = 2
	}
	if p.unhealthyThreshold < 1 {
		p.unhealthyThreshold = 3
	}
	if p.typ == "http" && len(p.expectStatus) == 0 {
		p.expectStatus = []int{200}
	}
	return p
}

// probeState tracks a single backend's consecutive-probe counters and current
// active-health verdict. It is owned by the checker goroutine, so it needs no
// synchronization.
type probeState struct {
	consecutiveOK   int
	consecutiveFail int
	healthy         bool
	directPasses    uint64
	directFailures  uint64
	directPassSince time.Time
	directFailSince time.Time
}

type probeObservation struct {
	at              time.Time
	healthy         bool
	passed          bool
	httpStatus      int
	directHTTP      bool
	policy          [sha256.Size]byte
	directPasses    uint64
	directFailures  uint64
	directPassSince time.Time
	directFailSince time.Time
}

// healthChecker runs active probes for one pool until the pool is closed.
type healthChecker struct {
	pool     *Pool
	params   healthParams
	onHealth HealthHook
	onProbe  ProbeHook
	client   *http.Client
	dialer   *net.Dialer
	// policy is the pool's resolved backend trust policy, reused by a "grpc"
	// probe so it verifies a backend exactly as live gRPC traffic does. nil
	// keeps Go's TLS defaults, as for the HTTP/TCP probes.
	policy      *backendtls.Policy
	tlsEvidence *backendtls.TransportEvidence
	states      map[*Backend]*probeState
	policyOnce  sync.Once
	policyID    [sha256.Size]byte
}

// StartHealthChecks launches the active health-check goroutine for the pool. It
// runs until the pool is Closed (via Done) and must be called at most once per
// pool. onHealth and onProbe (either may be nil) receive health transitions and
// per-probe outcomes for metrics.
func (p *Pool) StartHealthChecks(cfg config.HealthCheckConfig, onHealth HealthHook, onProbe ProbeHook) {
	p.StartHealthChecksWithTLS(cfg, nil, onHealth, onProbe)
}

// StartHealthChecksWithTLS is StartHealthChecks with the pool's resolved
// backend trust policy.
//
// A backend is never reported healthy under weaker verification than the
// requests Jul will send it (ADR 0016 §9): the probe client uses the same
// resolved policy as live traffic, so a private-CA or mutually-authenticated
// backend is probed exactly as it is used. A nil policy keeps the previous
// behaviour — Go's defaults, which verify against the platform trust store.
//
// Raw TCP probes are unchanged: they are reachability checks and have never
// represented identity verification.
func (p *Pool) StartHealthChecksWithTLS(cfg config.HealthCheckConfig, policy *backendtls.Policy, onHealth HealthHook, onProbe ProbeHook) {
	params := healthParamsFrom(cfg)
	p.probeInterval.Store(int64(params.interval))
	hc := &healthChecker{
		pool:     p,
		params:   params,
		onHealth: onHealth,
		onProbe:  onProbe,
		dialer:   &net.Dialer{Timeout: params.timeout},
		policy:   policy,
		states:   make(map[*Backend]*probeState),
	}
	if p.scheme == "https" && params.typ != "tcp" {
		transport := "https"
		if params.typ == "grpc" {
			transport = "grpc"
		}
		hc.tlsEvidence = backendtls.NewTransportEvidence(policy, transport)
	}
	p.probeTLS.Store(hc.tlsEvidence)
	hc.client = &http.Client{
		Timeout: params.timeout,
		// Probes must not follow redirects: a 3xx that is not in expect_status
		// is a failed probe, not a reason to chase another URL.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     probeTransport(params.timeout, policy),
	}
	go hc.run()
}

// run is the checker loop. It staggers the first round by a random fraction of
// the interval to avoid synchronizing probe bursts across pools (thundering
// herd), then probes every interval until the pool is closed.
func (hc *healthChecker) run() {
	timer := time.NewTimer(jitter(hc.params.interval))
	defer timer.Stop()
	for {
		select {
		case <-hc.pool.Done():
			return
		case <-timer.C:
			hc.probeAll()
			timer.Reset(hc.params.interval)
		}
	}
}

// poolRetired reports whether the checker's pool has been closed.
func (hc *healthChecker) poolRetired() bool {
	if hc.pool == nil {
		return false
	}
	select {
	case <-hc.pool.Done():
		return true
	default:
		return false
	}
}

// probeAll probes every current backend once and updates its verdict. It reads
// the live backend set each round so backends added or removed by
// UpdateBackends are picked up without restarting the checker.
func (hc *healthChecker) probeAll() {
	backends := hc.pool.Backends()
	live := make(map[*Backend]struct{}, len(backends))
	for _, b := range backends {
		live[b] = struct{}{}
		select {
		case <-hc.pool.Done():
			return
		default:
		}
		hc.probeOne(b)
	}
	// Drop state for backends no longer in the pool so the map cannot grow
	// without bound across reloads.
	for b := range hc.states {
		if _, ok := live[b]; !ok {
			delete(hc.states, b)
		}
	}
}

// probeOne runs a single probe against a backend and applies threshold-based
// hysteresis to its active-health verdict.
func (hc *healthChecker) probeOne(b *Backend) {
	st := hc.states[b]
	if st == nil {
		// First sighting: assume healthy (matches Backend's initial state) and
		// seed the health gauge.
		st = &probeState{healthy: true}
		hc.states[b] = st
		if hc.onHealth != nil {
			hc.onHealth(hc.pool.name, b.Address, true)
		}
	}

	start := time.Now()
	ok, status, direct := hc.probeWithStatus(b)
	// A probe that finishes after its pool retired belongs to a dead resource:
	// its verdict must not reach the metrics hooks, which are keyed by pool name
	// and therefore shared with a same-name replacement pool.
	if hc.poolRetired() {
		return
	}
	if hc.onProbe != nil {
		hc.onProbe(hc.pool.name, "", ok, time.Since(start))
	}
	completed := time.Now()
	hc.policyOnce.Do(func() { hc.policyID = healthParamsID(hc.params) })
	switch {
	case direct && ok:
		if st.directPasses == 0 {
			st.directPassSince = completed
		}
		if st.directPasses < ^uint64(0) {
			st.directPasses++
		}
		st.directFailures, st.directFailSince = 0, time.Time{}
	case direct:
		if st.directFailures == 0 {
			st.directFailSince = completed
		}
		if st.directFailures < ^uint64(0) {
			st.directFailures++
		}
		st.directPasses, st.directPassSince = 0, time.Time{}
	default:
		st.directPasses, st.directFailures = 0, 0
		st.directPassSince, st.directFailSince = time.Time{}, time.Time{}
	}
	defer func() {
		b.lastProbe.Store(&probeObservation{
			at: completed, passed: ok, healthy: st.healthy, httpStatus: status,
			directHTTP: direct, policy: hc.policyID, directPasses: st.directPasses,
			directFailures: st.directFailures, directPassSince: st.directPassSince,
			directFailSince: st.directFailSince,
		})
	}()

	if ok {
		st.consecutiveFail = 0
		st.consecutiveOK++
		if !st.healthy && st.consecutiveOK >= hc.params.healthyThreshold {
			st.healthy = true
			b.setActiveHealthy(true)
			// An active probe that proves liveness outranks failures
			// recorded from live traffic, so a recovered backend re-enters
			// rotation at full strength rather than being rate-limited by a
			// circuit that is still open. Only the transition does this:
			// steady-state probe successes must not keep papering over
			// failures that live traffic is still hitting.
			if hc.pool.ForceClose(b) && hc.pool.healthHook != nil {
				hc.pool.healthHook(hc.pool.name, b.Address, true)
			}
			if hc.onHealth != nil {
				hc.onHealth(hc.pool.name, b.Address, true)
			}
		}
		return
	}

	st.consecutiveOK = 0
	st.consecutiveFail++
	if st.healthy && st.consecutiveFail >= hc.params.unhealthyThreshold {
		st.healthy = false
		b.setActiveHealthy(false)
		if hc.onHealth != nil {
			hc.onHealth(hc.pool.name, b.Address, false)
		}
	}
}

// healthParamsID binds an observation to the settings used by its checker
// without retaining or exposing header values or body matchers in a snapshot.
func healthParamsID(p healthParams) [sha256.Size]byte {
	h := sha256.New()
	writeNumber := func(n uint64) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], n)
		_, _ = h.Write(b[:])
	}
	writeString := func(s string) {
		writeNumber(uint64(len(s)))
		_, _ = io.WriteString(h, s)
	}
	writeString(p.typ)
	writeString(p.path)
	writeString(p.host)
	writeNumber(uint64(len(p.headers)))
	for _, k := range slices.Sorted(maps.Keys(p.headers)) {
		writeString(k)
		writeString(p.headers[k])
	}
	writeNumber(uint64(p.interval))
	writeNumber(uint64(p.timeout))
	writeNumber(uint64(p.healthyThreshold))
	writeNumber(uint64(p.unhealthyThreshold))
	writeNumber(uint64(len(p.expectStatus)))
	for _, status := range p.expectStatus {
		writeNumber(uint64(status))
	}
	writeString(p.expectBody)
	writeString(p.service)
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// probe performs one probe of the configured type, returning whether it passed.
// The probe is cancelled when the pool retires so an in-flight probe never
// outlives its owner by up to a full probe timeout.
func (hc *healthChecker) probe(b *Backend) bool {
	ok, _, _ := hc.probeWithStatus(b)
	return ok
}

func (hc *healthChecker) probeWithStatus(b *Backend) (bool, int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), hc.params.timeout)
	defer cancel()
	if hc.pool != nil {
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			select {
			case <-hc.pool.Done():
				cancel()
			case <-stop:
			}
		}()
	}
	switch hc.params.typ {
	case "tcp":
		return hc.probeTCP(ctx, b), 0, false
	case "grpc":
		return hc.probeGRPC(ctx, b), 0, false
	default:
		return hc.probeHTTPWithStatus(ctx, b)
	}
}

// probeHTTP issues a GET to the backend's probe path and checks the status (and
// optionally a body substring).
func (hc *healthChecker) probeHTTP(ctx context.Context, b *Backend) bool {
	ok, _, _ := hc.probeHTTPWithStatus(ctx, b)
	return ok
}

func (hc *healthChecker) probeHTTPWithStatus(ctx context.Context, b *Backend) (bool, int, bool) {
	u := &url.URL{Scheme: b.URL.Scheme, Host: b.Address, Path: hc.params.path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, 0, false
	}
	req.Host = hc.params.host
	req.Header.Set("User-Agent", "jul-healthcheck")
	for name, value := range hc.params.headers {
		req.Header.Set(name, value)
	}
	var started time.Time
	if hc.tlsEvidence != nil {
		started = time.Now()
	}
	resp, err := hc.client.Do(req)
	if hc.tlsEvidence != nil && !hc.poolRetired() {
		hc.tlsEvidence.RecordHTTP(AttemptLabel(b.Identity()), started, resp, err)
	}
	if err != nil {
		return false, 0, false
	}
	direct := resp.Request != nil && resp.Request.Response == nil
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
	}()
	if !statusAllowed(resp.StatusCode, hc.params.expectStatus) {
		return false, resp.StatusCode, direct
	}
	if hc.params.expectBody != "" {
		body, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
		if err != nil || len(body) > 64<<10 {
			return false, resp.StatusCode, direct
		}
		if !strings.Contains(string(body), hc.params.expectBody) {
			return false, resp.StatusCode, direct
		}
	}
	return true, resp.StatusCode, direct
}

// probeTCP succeeds if a connection to the backend can be established. It dials
// the backend's own network, so a unix-socket backend is probed by connecting to
// its socket rather than to a TCP address it does not have.
func (hc *healthChecker) probeTCP(ctx context.Context, b *Backend) bool {
	network := b.Network
	if network == "" {
		network = NetworkTCP
	}
	conn, err := hc.dialer.DialContext(ctx, network, b.Address)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// grpcHealthProbe issues one standard grpc.health.v1.Health/Check RPC against b
// for the given service name (empty = whole-server health), using policy as the
// backend trust config, and reports whether the backend answered SERVING. It is
// nil in a build without the "grpc" tag; validateHealthCheck rejects type =
// "grpc" configuration in that build, so probeGRPC below only ever sees a nil
// seam in a test that constructs a healthChecker directly with typ = "grpc".
var grpcHealthProbe func(ctx context.Context, b *Backend, service string, policy *backendtls.Policy, authority string, evidence *backendtls.TransportEvidence) bool

// probeGRPC issues a standard gRPC health check. #427: the probe must never be
// weaker than live traffic, so it reuses the pool's resolved backend trust
// policy (hc.policy) exactly as the native gRPC proxy and transcoder do, and it
// never falls back to TCP/HTTP on failure — a nil seam or a failed RPC is
// simply an unhealthy probe.
func (hc *healthChecker) probeGRPC(ctx context.Context, b *Backend) bool {
	if grpcHealthProbe == nil {
		return false
	}
	return grpcHealthProbe(ctx, b, hc.params.service, hc.policy, hc.params.host, hc.tlsEvidence)
}

// statusAllowed reports whether code is in the expected set. An empty set
// accepts any 2xx.
func statusAllowed(code int, expect []int) bool {
	if len(expect) == 0 {
		return code >= 200 && code < 300
	}
	for _, c := range expect {
		if c == code {
			return true
		}
	}
	return false
}

// jitter returns a random duration in [d/2, d) used to stagger the first probe
// round across pools. For very small intervals it falls back to d.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)))
}

// probeTransport builds the probe client's transport. It sets the resolved
// backend TLS policy when there is one, so the probe verifies the backend the
// same way live traffic does.
func probeTransport(timeout time.Duration, policy *backendtls.Policy) *http.Transport {
	t := &http.Transport{
		// Each probe opens a fresh connection so a broken backend cannot be
		// masked by a pooled, already-established keep-alive connection.
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: timeout,
	}
	if policy != nil {
		t.TLSClientConfig = policy.ClientConfig()
	}
	return t
}
