// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/netip"
	"net/textproto"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/agenttraffic"
	"jul/internal/backendtls"
	"jul/internal/cache"
	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/resilience"
	"jul/internal/respwriter"
	"jul/internal/tracing"
	"jul/internal/upstream"
	"jul/internal/websocketx"
)

// NewProxy builds a reverse-proxy handler for a location. The target is a pool
// (a single concrete proxy_pass URL becomes a pool of one; an upstream
// reference becomes its configured pool). Requests are balanced across healthy
// backends with passive health checking and idempotent-method failover.
//
// The extra upstreams/log parameters are bound via a closure in main so the
// resulting function still satisfies router.Builder.
//
// srv is part of the router.Builder signature but is not needed here. ctx
// bounds the upstream registry lookup, including initial discovery resolution.
// dialFailure, when non-nil, is called once per backend dial/connect failure
// with a bounded reason from upstream.ClassifyDialError (excluding client
// cancellation and backend-TLS-identity failures, which are not dial failures).
func NewProxy(ctx context.Context, _ config.ServerConfig, loc config.LocationConfig, upstreams map[string]config.UpstreamConfig, reg *upstream.Registry, log *slog.Logger, dialFailure func(reason string)) (http.Handler, error) {
	h, err := buildPoolProxy(ctx, loc, upstreams, reg, log, dialFailure)
	if err != nil {
		return nil, err
	}
	fallback := upstreams[h.pool.Name()].FallbackUpstream
	if fallback == "" {
		return h, nil
	}
	if reg == nil {
		_ = h.Close()
		return nil, errors.New("fallback upstream requires the serving upstream registry")
	}
	fallbackLoc := loc
	target, _ := url.Parse(loc.ProxyPass) // buildPoolProxy validated the URL.
	target.Host = fallback
	fallbackLoc.ProxyPass = target.String()
	fallbackLoc.BackendTLS = nil
	other, err := buildPoolProxy(ctx, fallbackLoc, upstreams, reg, log, dialFailure)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	dispatch, err := reg.StageFallback(h.pool, other.pool)
	if err != nil {
		_ = errors.Join(h.Close(), other.Close())
		return nil, err
	}
	h.fallback = other
	h.dispatch = dispatch
	h.Transport = &fallbackHTTPTransport{primary: h.roundTripper, fallback: other.roundTripper}
	return h, nil
}

func buildPoolProxy(ctx context.Context, loc config.LocationConfig, upstreams map[string]config.UpstreamConfig, reg *upstream.Registry, log *slog.Logger, dialFailure func(reason string)) (*proxyHandler, error) {
	pool, basePath, scheme, err := resolvePool(ctx, loc, upstreams, reg)
	if err != nil {
		return nil, err
	}
	if err := validateHTTPPoolNetwork(scheme, pool); err != nil {
		return nil, err
	}

	// The backend trust policy is resolved here, while the handler generation
	// is being prepared, so unreadable or malformed material aborts the reload
	// instead of failing the first request.
	policy, err := resolveBackendTLS(loc, upstreams)
	if err != nil {
		return nil, err
	}
	var tlsEvidence *backendtls.TransportEvidence
	if scheme == "https" && loc.RouteID != nil && *loc.RouteID != "" {
		tlsEvidence = backendtls.NewTransportEvidence(policy, "https")
	}
	transport := newProxyTransport(loc, policy, maxConnsPerBackend(loc, pool), pool)
	websocketTransport, err := newWebSocketUpstreamTransport(upstreams[pool.Name()].WebSocketUpstreamProtocol, loc, policy, pool)
	if err != nil {
		return nil, err
	}
	baseTransport := http.RoundTripper(transport)
	if websocketTransport != nil {
		baseTransport = &websocketUpstreamSelector{http1: transport, http3: websocketTransport}
	}

	// Capturing the incoming Host requires a context value plus a request clone.
	// Pay that cost only for handler generations that can actually select a
	// Unix backend; pure TCP handlers keep their pre-#407 hot path allocation
	// profile. Unix members are static configuration in this contract.
	captureOriginalProxyHost := false
	for _, b := range pool.Backends() {
		if b.Network == upstream.NetworkUnix {
			captureOriginalProxyHost = true
			break
		}
	}

	// The target supplies the scheme and base path for path joining; the
	// balancing transport overrides the scheme and host per selected backend on
	// every request. The scheme comes from proxy_pass (not a backend) because a
	// discovery-backed pool can legitimately have zero backends at build time,
	// so indexing a backend here would panic.
	target := &url.URL{Scheme: scheme, Path: basePath}
	compiledHeaders := compileProxyHeaders(loc.Headers)

	retryOverride, err := parseLocationRetry(loc)
	if err != nil {
		return nil, err
	}

	balanced := &balancingTransport{
		pool:          pool,
		base:          baseTransport,
		log:           log,
		retryOverride: retryOverride,
		tlsBackend:    scheme == "https",
		tlsEvidence:   tlsEvidence,
		dialFailure:   dialFailure,
		websocketH3:   websocketTransport != nil,
	}
	rp := &httputil.ReverseProxy{
		FlushInterval: proxyFlushInterval(loc),
		BufferPool:    defaultProxyBufferPool,
		Transport:     balanced,
		Rewrite: func(pr *httputil.ProxyRequest) {
			if captureOriginalProxyHost {
				pr.Out = pr.Out.WithContext(withOriginalProxyHost(pr.Out.Context(), pr.In.Host))
			}
			pr.SetURL(target)
			// Secure defaults: clears client-supplied X-Forwarded-* and sets
			// them from Jul's own trusted view of the request.
			vars := proxyVarContext{in: pr.In}
			setCanonicalXForwardedWithVars(pr, &vars)
			applyCompiledProxyHeaders(pr, compiledHeaders, &vars)
			if loc.AgentTraffic != "" {
				pr.Out.Header.Del(config.AgentClassHeader)
				if class := agenttraffic.ProxyClass(pr.In.Context()); class != "" {
					pr.Out.Header.Set(config.AgentClassHeader, class)
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// The transport may have retained a backend response (for example
			// a 101 that Jul then rejects); the error Jul writes replaces it.
			middleware.ClearUpstreamResponder(r.Context())
			code := proxyErrorStatus(err, r.Context())
			errorPool := pool
			var refusal *upstream.DispatchRefusal
			if errors.As(err, &refusal) {
				errorPool = refusal.Pool
			} else if lease, _ := r.Context().Value(fallbackHTTPLeaseKey{}).(*fallbackHTTPLease); lease != nil && lease.selected != nil {
				errorPool = lease.selected
			}
			if errors.Is(err, upstream.ErrOverloaded) {
				w.Header().Set("Retry-After", "1")
			}
			var failure *httpProxyFailure
			if errors.As(err, &failure) {
				if code == statusClientClosedRequest && failure.outcome == middleware.HTTPPoolAdmissionRefused {
					writeAdmissionError(w, failure.error)
					return
				}
				if _, localBodyFailure := middleware.UploadPacingFailure(r.Context()); !localBodyFailure {
					middleware.RecordHTTPOutcome(r.Context(), failure.outcome, code)
				}
				err = failure.error
			}
			if log != nil && (failure == nil || failure.outcome != middleware.HTTPPoolAdmissionRefused) {
				// A dial/connect-shaped failure was already counted (and, if new,
				// logged once) per attempt inside RoundTrip. This request-level line
				// adds request context (path, status, request_id) an operator greps
				// for, but must not re-flood the log on its own, so it shares the
				// same pool heartbeat rather than a second counter. Client
				// cancellation and backend-TLS-identity failures are unrelated to
				// backend health and keep today's unconditional line.
				logLine := true
				if !errors.Is(err, context.Canceled) && tlsFailureCategory(err) == "" {
					logLine = errorPool.AllowDialFailureLog()
				}
				if logLine {
					attrs := []any{
						"upstream", errorPool.Name(),
						"path", r.URL.Path,
						"status", code,
						"error", err,
						"request_id", middleware.RequestIDFrom(r.Context()),
					}
					// A bounded category, so a backend-trust failure is greppable
					// and countable without the raw error becoming a label.
					if category := tlsFailureCategory(err); category != "" {
						attrs = append(attrs, "tls_failure", category)
					}
					log.Error("proxy upstream error", attrs...)
				}
			}
			http.Error(w, fmt.Sprintf("%d %s", code, http.StatusText(code)), code)
		},
	}
	return &proxyHandler{
		ReverseProxy:        rp,
		pool:                pool,
		inputIdentity:       "tls:" + policy.Fingerprint(),
		inputTLSWithoutName: policy.NameIndependentFingerprint(),
		inputRootCAs:        policy.ClientConfig().RootCAs,
		tlsEvidence:         tlsEvidence,
		retryOverride:       retryOverride,
		transport:           transport,
		websocket:           websocketTransport,
		websocketH3:         websocketTransport != nil,
		admission:           pool.Admission(),
		roundTripper:        balanced,
		scheme:              scheme,
		retire:              make(chan struct{}),
		logger:              log,
	}, nil
}

// proxyHandler is the reverse proxy plus ownership of its transport. The
// handler generation stages it, so the transport's idle connections — and with
// them any connection established under a superseded trust policy — are closed
// when that generation retires.
type proxyHandler struct {
	*httputil.ReverseProxy
	pool                *upstream.Pool
	inputIdentity       string
	inputRootCAs        *x509.CertPool
	inputTLSWithoutName string
	tlsEvidence         *backendtls.TransportEvidence
	retryOverride       upstream.RetryOverride
	roundTripper        *balancingTransport
	fallback            *proxyHandler
	dispatch            *upstream.FallbackDispatch
	transport           *http.Transport
	websocket           websocketUpstreamTransport
	websocketH3         bool
	scheme              string

	// admission bounds the pool's in-flight work. It is the pool's own admission
	// owner, so it is shared with every other route pointing at the same upstream
	// and survives reload; only the retire channel below is generation-scoped.
	admission *upstream.Admission

	// retire is closed when this generation is torn down. A request parked in the
	// pending queue holds a generation reference, but retirement is bounded by a
	// forced grace after which the transport is closed anyway — so without an
	// explicit wakeup a parked request could be admitted onto a closed transport.
	// The channel is per generation rather than per pool: a reused pool's waiters
	// belong to whichever generation parked them.
	retire     chan struct{}
	retireOnce sync.Once
	logger     *slog.Logger
}

// ReloadInputIdentity identifies the backend trust loaded for this handler.
func (h *proxyHandler) ReloadInputIdentity() (string, *x509.CertPool) {
	return h.inputIdentity, h.inputRootCAs
}

func (h *proxyHandler) ReloadTLSWithoutName() string { return h.inputTLSWithoutName }

func (h *proxyHandler) FallbackReloadInputIdentity() (string, *x509.CertPool) {
	if h.fallback == nil {
		return "", nil
	}
	return h.fallback.ReloadInputIdentity()
}

func (h *proxyHandler) InstalledBackendTLS() *backendtls.TransportEvidence {
	// The route-only diagnosis contract binds a single transport. For pairs,
	// inspect pool-specific health and the attributed request attempt instead.
	if h.fallback != nil {
		return nil
	}
	return h.tlsEvidence
}

// ServeHTTP admits the request before any upstream work happens, then delegates
// to the reverse proxy.
//
// This method exists because the type otherwise promotes ServeHTTP from the
// embedded *httputil.ReverseProxy. Admission belongs here rather than in
// RoundTrip because RoundTrip contains the retry loop, and admitting there would
// count one admission per attempt instead of per request.
//
// Being innermost has consequences, all of them intended: a cache hit never
// consumes a slot, a WAF-blocked or unauthenticated request never consumes one,
// background cache revalidation does, and under sustained overload Jul pays full
// WAF and authentication cost for requests it then rejects. Accounting
// correctness outranks CPU savings on the rejection path.
func (h *proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	middleware.EnterHTTPProxyPool(r.Context(), h.pool.Name(), h.scheme)
	if h.dispatch != nil {
		ctx, span := tracing.Active().Start(r.Context(), "upstream.admission")
		reservation, err := h.dispatch.Reserve(ctx, h.retire)
		if err != nil {
			span.RecordError(err)
		}
		span.End()
		if err != nil {
			h.ErrorHandler(w, r, fallbackDispatchFailure(r.Context(), h.scheme, err, h.roundTripper.dialFailure))
			return
		}
		lease := &fallbackHTTPLease{reservation: reservation}
		r = r.WithContext(context.WithValue(r.Context(), fallbackHTTPLeaseKey{}, lease))
		defer lease.reservation.Release()
	} else if err := admitTraced(r, h.admission, h.retire); err != nil {
		middleware.RecordUpstreamNotAttempted(r.Context(), middleware.UpstreamNotAttemptedAdmission)
		switch {
		case errors.Is(err, upstream.ErrOverloaded), errors.Is(err, upstream.ErrRetired):
			middleware.RecordHTTPOutcome(r.Context(), middleware.HTTPPoolAdmissionRefused, http.StatusServiceUnavailable)
		case errors.Is(err, context.DeadlineExceeded):
			middleware.RecordHTTPOutcome(r.Context(), middleware.HTTPPoolAdmissionRefused, http.StatusGatewayTimeout)
		}
		writeAdmissionError(w, err)
		return
	} else {
		defer h.admission.Release()
	}
	// ReverseProxy.ServeHTTP returns only once the response body has been copied,
	// and for a 101 upgrade only once the spliced connection closes, so the slot
	// spans the request's real lifetime including WebSocket and SSE streams.
	if !middleware.AdmitDownloadGET(w, r) || !middleware.AdmitDownloadPacing(w, r) {
		return
	}
	// Reserve upload credit last. It is held until the first body read or
	// returned on exit if a final dispatch check refuses the request.
	if !middleware.AdmitUploadPacing(w, r) {
		return
	}
	r = middleware.GuardDownloadPacingProxyBody(r)
	if respwriter.ActiveExchangeFrom(r.Context()) == nil {
		if reg, genID := respwriter.ExchangeRegistryFrom(r.Context()); reg != nil {
			var releaseEx func()
			w, r, _, releaseEx = reg.Admit(w, r, respwriter.EntryCoord{GenID: genID})
			defer releaseEx()
		}
	}
	if websocketx.IsExtendedRequest(r) {
		h.serveExtendedWebSocket(w, r)
		return
	}
	if h.needsCommitTracking(r) {
		var committed atomic.Bool
		w = respwriter.Wrap(&proxyCommitWriter{ResponseWriter: w, committed: &committed}, w)
		r = r.WithContext(context.WithValue(r.Context(), proxyCommitCtxKey{}, &committed))
	}
	h.ReverseProxy.ServeHTTP(w, r)
}

func (h *proxyHandler) needsCommitTracking(r *http.Request) bool {
	if !isIdempotent(r.Method) || h.pool == nil {
		return false
	}
	if h.pool.Dynamic() || len(h.pool.BackendsCtx(r.Context())) > 1 {
		return true
	}
	if h.retryOverride.RetryOnSet {
		return !h.retryOverride.RetryOn.Empty()
	}
	return !h.pool.Policy().RetryOn().Empty()
}

type proxyCommitCtxKey struct{}

func proxyCommitFrom(ctx context.Context) *atomic.Bool {
	c, _ := ctx.Value(proxyCommitCtxKey{}).(*atomic.Bool)
	return c
}

type proxyCommitWriter struct {
	http.ResponseWriter
	committed *atomic.Bool
}

func (w *proxyCommitWriter) WriteHeader(code int) {
	w.committed.Store(true)
	w.ResponseWriter.WriteHeader(code)
}

func (w *proxyCommitWriter) Write(p []byte) (int, error) {
	w.committed.Store(true)
	return w.ResponseWriter.Write(p)
}

func (w *proxyCommitWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.committed.Store(true)
	}
	return c, rw, err
}

// writeAdmissionError maps an admission rejection to a client-facing status.
// Overload is 503 with Retry-After, never 429: 429 says the client sent too many
// requests, but overload is not the client's fault.
func writeAdmissionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		// The client went away while queued. Nothing can be delivered; the status
		// is recorded for the access log rather than written to a live peer.
		w.WriteHeader(statusClientClosedRequest)
	case errors.Is(err, context.DeadlineExceeded):
		http.Error(w, "504 Gateway Timeout", http.StatusGatewayTimeout)
	case errors.Is(err, upstream.ErrOverloaded):
		w.Header().Set("Retry-After", "1")
		http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
	default: // upstream.ErrRetired
		http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
	}
}

// statusClientClosedRequest is nginx's 499: the client closed the connection
// before a response could be produced. It is not an IANA status and is only ever
// recorded, never negotiated.
const statusClientClosedRequest = 499

// Close retires this generation's proxy handler: it wakes any request parked in
// the pending queue on behalf of this generation, then closes the transport's
// idle connections. The order matters — a waiter granted a slot after the
// transport closed would dial nothing.
func (h *proxyHandler) Close() error {
	h.retireOnce.Do(func() { close(h.retire) })
	var closeErr error
	if err := (transportCloser{t: h.transport}).Close(); err != nil {
		closeErr = errors.Join(closeErr, err)
	}
	if h.websocket != nil {
		closeErr = errors.Join(closeErr, h.websocket.Close())
	}
	if h.fallback != nil {
		closeErr = errors.Join(closeErr, h.fallback.Close())
	}
	return closeErr
}

// resolvePool turns proxy_pass into a backend pool plus the base path to join.
// A reference to a named upstream is resolved through the registry (reg), which
// owns the pool's lifecycle across reloads and runs its active health checker; a
// concrete URL builds an anonymous pool-of-one outside the registry. When reg is
// nil (for example in unit tests) named upstreams are built directly without
// lifecycle management.
func resolvePool(ctx context.Context, loc config.LocationConfig, upstreams map[string]config.UpstreamConfig, reg *upstream.Registry) (*upstream.Pool, string, string, error) {
	if err := rejectDirectUnixProxyPass(loc.ProxyPass); err != nil {
		return nil, "", "", err
	}
	u, err := url.Parse(loc.ProxyPass)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, "", "", fmt.Errorf("invalid proxy_pass %q (want http(s)://host:port or http://upstream-name)", loc.ProxyPass)
	}
	if up, ok := upstreams[u.Host]; ok {
		if reg != nil {
			pool, err := reg.For(ctx, up, u.Scheme)
			return pool, u.Path, u.Scheme, err
		}
		pool, err := upstream.NewPool(up, u.Scheme)
		return pool, u.Path, u.Scheme, err
	}
	// Concrete URL: a pool of one backend.
	single := config.UpstreamConfig{
		Name:     u.Host,
		Strategy: "round_robin",
		Servers:  []config.UpstreamServer{{Address: u.Host, Weight: 1}},
		MaxFails: 3,
	}
	pool, err := upstream.NewPool(single, u.Scheme)
	return pool, u.Path, u.Scheme, err
}

// balancingTransport selects a backend per request, marks passive health, and
// retries idempotent requests against other backends on connection failures.
//
// It is an adapter, not a retry engine: selection, the overall deadline,
// backoff and the retry budget live in upstream.Pool.Do so that the CGI
// adapters and the transcoder answer to the same rule. What stays here is
// everything that is genuinely HTTP — body rewind, the scheme guard, spans and
// passive-health logging.
type balancingTransport struct {
	pool        *upstream.Pool
	base        http.RoundTripper
	websocketH3 bool
	log         *slog.Logger
	// retryOverride holds the location's retry settings. A zero field inherits
	// the pool policy, which is read per request so a reload takes effect
	// without rebuilding the transport.
	retryOverride upstream.RetryOverride
	// tlsBackend records that the configured target is https. A backend whose
	// scheme is not https is then refused rather than dialled: no retry,
	// failover or discovery result may move a request from TLS to plaintext.
	tlsBackend  bool
	tlsEvidence *backendtls.TransportEvidence
	// dialFailure, when non-nil, counts a backend dial/connect failure by a
	// bounded reason. It may be nil (for example in tests).
	dialFailure func(reason string)
	// now, when non-nil, supplies the clock for Retry-After HTTP-date parsing
	// in deterministic tests.
	now func() time.Time
}

type httpProxyFailure struct {
	error
	outcome middleware.HTTPOutcome
}

func (e *httpProxyFailure) Unwrap() error { return e.error }

func (t *balancingTransport) recordProxyResponder(ctx context.Context, backend, scheme string, status int) {
	middleware.SetHTTPUpstreamResponder(ctx, backend, t.pool.Name(), scheme, status)
	if status >= 500 && status < 600 {
		middleware.RecordHTTPOutcome(ctx, middleware.HTTPRelayedBackend5xx, status)
	} else {
		middleware.RecordHTTPOutcome(ctx, middleware.HTTPOutcomeUnknown, 0)
	}
}

func (t *balancingTransport) nowTime() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// newLocationRetry reads the location's retry overrides, accepting the
// deprecated proxy_retries spelling. Validation has already rejected setting
// both, so preferring either here cannot mask a conflict.
func newLocationRetry(loc config.LocationConfig) upstream.RetryOverride {
	lr, _ := parseLocationRetry(loc)
	return lr
}

func parseLocationRetry(loc config.LocationConfig) (upstream.RetryOverride, error) {
	lr := upstream.RetryOverride{Attempts: loc.ProxyRetries}
	if loc.Resilience == nil {
		return lr, nil
	}
	if loc.Resilience.RetryAttempts > 0 {
		lr.Attempts = loc.Resilience.RetryAttempts
	}
	lr.Deadline = loc.Resilience.RetryDeadline.Std()
	lr.BackoffInitial = loc.Resilience.RetryBackoffInitial.Std()
	lr.BackoffMax = loc.Resilience.RetryBackoffMax.Std()
	if loc.Resilience.RetryOn != nil {
		mask, err := resilience.ParseOutcomes("retry_on", *loc.Resilience.RetryOn)
		if err != nil {
			return upstream.RetryOverride{}, err
		}
		lr.RetryOn = mask
		lr.RetryOnSet = true
	}
	return lr, nil
}

// retryRequest resolves the effective retry settings for one request: the
// location wins where it set a value, the pool policy supplies the rest.
func (t *balancingTransport) retryRequest(replayable bool) upstream.RetryRequest {
	return t.pool.RetryRequestFor(t.retryOverride, replayable)
}

func (t *balancingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.roundTrip(req, upstream.DispatchAdmission{})
}

func (t *balancingTransport) roundTrip(req *http.Request, admission upstream.DispatchAdmission) (*http.Response, error) {
	// proxy.roundtrip spans the whole balanced call (including failover); each
	// backend attempt is an upstream.request child span so failover is visible.
	// The seam is a no-op unless the otel build wired a real tracer, so this is
	// free when tracing is off.
	tr := tracing.Active()
	ctx, span := tr.Start(req.Context(), "proxy.roundtrip")
	defer span.End()
	span.SetString("upstream.name", t.pool.Name())

	isUpgrade := websocketx.IsExtendedRequest(req) || websocketx.IsHTTP1Upgrade(req)
	websocketHandshake := t.websocketH3 && isUpgrade
	replayable := !websocketHandshake && isIdempotent(req.Method) && (req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
	// A transport error caused by the client's own body (malformed framing, over
	// client_max_body_size, cut off) is the client's failure, not the backend's.
	inbound := upstream.WatchInboundBody(req)
	var responseInbound *upstream.InboundBody
	if middleware.DownloadPacingPostSelected(req.Context()) {
		responseInbound = inbound
	}

	committed := proxyCommitFrom(req.Context())
	attempts := 0
	// A cache refresh or a focused handler fixture may have no downstream
	// exchange. In that case the private retry context is the only owner;
	// cancelling it cannot touch any sibling request or shared connection.
	dispatchCtx := req.Context()
	var cancelDrain context.CancelFunc
	var drainRetire func(time.Time, time.Time)
	if t.pool.TracksMemberDrain() {
		if ex := respwriter.ActiveExchangeFrom(dispatchCtx); ex != nil {
			drainRetire = ex.RetireForMemberDrain
		} else {
			dispatchCtx, cancelDrain = context.WithCancel(dispatchCtx)
			drainRetire = func(time.Time, time.Time) { cancelDrain() }
		}
	}
	var lastTransportErr error
	var lastTransportOutcome middleware.HTTPOutcome
	finishRetryContext := context.CancelFunc(func() {})
	policy := t.pool.Policy()
	rr := upstream.RetryRequestFromPolicy(policy, t.retryOverride, replayable)
	if isUpgrade {
		// WebSocket upgrade handshakes never retry on application HTTP status;
		// pre-response HTTP/1.1 transport failover remains governed by replayable.
		rr.RetryOn = 0
	}
	var resp *http.Response
	var retainedStopResp **http.Response
	if !rr.RetryOn.Empty() {
		retainedStopResp = new(*http.Response)
	}
	var rewindStopped bool
	var nextAttemptBody *io.ReadCloser
	if !rr.RetryOn.Empty() && req.GetBody != nil {
		nextAttemptBody = new(io.ReadCloser)
		defer func() {
			if *nextAttemptBody != nil {
				_ = (*nextAttemptBody).Close()
			}
		}()
	}
	track1xx := replayable && (!rr.RetryOn.Empty() || t.pool.Dynamic() || len(t.pool.BackendsCtx(req.Context())) > 1)
	if track1xx && committed == nil {
		committed = &atomic.Bool{}
	}
	// Read from the request as forwarded, so the backend a key selects is the
	// one that receives that value.
	if admission.Pool == nil {
		rr.Key = t.pool.AffinityKey(req)
	}
	var traceRetry *struct {
		backoffMS int64
		trigger   upstream.RetryTrigger
	}
	if tracing.Enabled() {
		traceRetry = &struct {
			backoffMS int64
			trigger   upstream.RetryTrigger
		}{}
		rr.OnBackoff = func(_ int, d time.Duration) { traceRetry.backoffMS = int64(d / time.Millisecond) }
		rr.OnRetry = func(_ int, trig upstream.RetryTrigger) { traceRetry.trigger = trig }
	}
	attempt := func(actx context.Context, b upstream.Attempt, n int) (result upstream.AttemptResult) {
		attempts++
		lastTransportErr = nil
		attemptCtx := actx
		var detach func()
		var drainOwner *drainTransportOwner
		retained := false
		if drainRetire != nil {
			var complete func()
			var targeted func() bool
			detach, complete, targeted = b.TrackHTTPDrain(drainRetire)
			drainOwner = &drainTransportOwner{release: complete}
			defer func() {
				if !retained {
					detach()
				}
				result.Release = drainOwner.finish
			}()
			if targeted() {
				t.pool.ReleaseProbe(b)
				return upstream.AttemptResult{Err: context.Canceled, Terminal: true}
			}
		}
		if track1xx {
			attemptCtx = httptrace.WithClientTrace(actx, &httptrace.ClientTrace{
				Got1xxResponse: func(_ int, _ textproto.MIMEHeader) error {
					committed.Store(true)
					return nil
				},
			})
		}
		out := req
		if n > 1 && req.GetBody != nil {
			var body io.ReadCloser
			if nextAttemptBody != nil {
				body = *nextAttemptBody
				*nextAttemptBody = nil
			}
			if body == nil {
				var berr error
				body, berr = req.GetBody()
				if berr != nil {
					// A body that cannot be rewound is not a backend failure and
					// retrying cannot fix it, so the sequence ends here — but the
					// error the client deserves is the upstream failure that
					// triggered the retry, which Do already carries as lastErr.
					t.pool.RecordAttempt(b, upstream.JulPolicyFailure(upstream.ReasonRequestNotReplayable))
					return upstream.AttemptResult{Err: berr, Terminal: true}
				}
			}
			out = req.Clone(attemptCtx)
			out.Body = body
		} else if attemptCtx != req.Context() {
			out = req.Clone(attemptCtx)
		}
		prepared, backendLabel, prepErr := prepareProxyAttempt(out, b, t.tlsBackend)
		if prepErr != nil {
			if n > 1 && out != req && out.Body != nil {
				_ = out.Body.Close()
			}
			t.pool.RecordAttempt(b, upstream.JulPolicyFailure(""))
			return upstream.AttemptResult{Err: prepErr, Terminal: true}
		}
		out = prepared

		// Child span per backend attempt. Inject W3C tracecontext from the
		// attempt's context so the upstream continues this trace under it.
		sctx, aspan := tr.Start(ctx, "upstream.request")
		aspan.SetString("upstream.backend", backendLabel)
		aspan.SetString("upstream.network", b.Network)
		aspan.SetInt("retry.attempt", int64(n))
		if n > 1 && traceRetry != nil {
			aspan.SetInt("retry.backoff_ms", traceRetry.backoffMS)
			if traceRetry.trigger != "" {
				aspan.SetString("retry.trigger", string(traceRetry.trigger))
			}
		}
		tr.Inject(sctx, out.Header)

		var tlsStart time.Time
		if t.tlsEvidence != nil && !cache.IsBackgroundRefresh(req.Context()) {
			tlsStart = time.Now()
		}
		if drainOwner != nil && out.Body != nil && out.Body != http.NoBody {
			out = out.Clone(out.Context())
			out.Body = drainOwner.watchUpload(out.Body)
			if getBody := out.GetBody; getBody != nil {
				out.GetBody = func() (io.ReadCloser, error) {
					body, err := getBody()
					if err != nil {
						return nil, err
					}
					return drainOwner.watchUpload(body), nil
				}
			}
		}
		r, err := t.base.RoundTrip(out)
		if !tlsStart.IsZero() && actx.Err() == nil {
			t.tlsEvidence.RecordHTTP(backendLabel, tlsStart, r, err)
		}
		if err == nil {
			retained = true
			aspan.SetStatus(r.StatusCode)
			aspan.End()
			middleware.RecordUpstreamAttempt(req.Context(), backendLabel, middleware.AttemptOutcomeResponse, r.StatusCode)
			if r.Body == nil {
				r.Body = http.NoBody
			}
			outClass := upstream.HTTPOutcomeClass(r.StatusCode)
			if outClass == upstream.OutcomeNone || !rr.RetryOn.Contains(outClass) {
				t.wrapRetainedResponse(req.Context(), actx, responseInbound, b, r, rr.RetryOn, backendLabel, &finishRetryContext, drainOwner, cancelDrain)
				resp = r
				// A retained final response is the one Jul relays, so this
				// backend is the responder; a Jul-generated error never is.
				t.recordProxyResponder(req.Context(), backendLabel, b.Scheme(), r.StatusCode)
				return upstream.AttemptResult{Retain: true, RetainContext: &finishRetryContext}
			}

			started := committed != nil && committed.Load()
			if !started && rr.Replayable && req.GetBody != nil && nextAttemptBody != nil {
				rewound, berr := req.GetBody()
				if berr != nil {
					t.wrapRetainedResponse(req.Context(), actx, responseInbound, b, r, rr.RetryOn, backendLabel, &finishRetryContext, drainOwner, cancelDrain)
					resp = r
					t.recordProxyResponder(req.Context(), backendLabel, b.Scheme(), r.StatusCode)
					rewindStopped = true
					return upstream.AttemptResult{Retain: true, RetainContext: &finishRetryContext}
				}
				*nextAttemptBody = rewound
			}
			hint := upstream.ParseRetryAfter(r.Header.Values("Retry-After"), t.nowTime())
			return upstream.AttemptResult{
				RetryOutcome:    true,
				RetryAfter:      hint,
				ResponseStarted: started,
				Retain:          true,
				RetainContext:   &finishRetryContext,
				RetainOnStop: func() {
					if nextAttemptBody != nil && *nextAttemptBody != nil {
						_ = (*nextAttemptBody).Close()
						*nextAttemptBody = nil
					}
					t.wrapRetainedResponse(req.Context(), actx, responseInbound, b, r, rr.RetryOn, backendLabel, &finishRetryContext, drainOwner, cancelDrain)
					if retainedStopResp != nil {
						*retainedStopResp = r
					}
					t.recordProxyResponder(req.Context(), backendLabel, b.Scheme(), r.StatusCode)
				},
				Abandon: func() {
					if detach != nil {
						detach()
					}
					_ = r.Body.Close()
					t.recordLiveApplicationOutcome(b, r.StatusCode, outClass, upstream.ApplicationNeutral(), backendLabel)
				},
			}
		}
		aspan.RecordError(err)
		aspan.End()
		err = inbound.Attribute(err)
		tlsFailure := tlsFailureCategory(err)
		reason := string(upstream.ReasonFor(err, req.Context()))
		if t.tlsBackend {
			middleware.RecordUpstreamFailure(req.Context(), backendLabel, reason, tlsFailure)
		} else {
			middleware.RecordUpstreamAttempt(req.Context(), backendLabel, reason, 0)
		}
		if errors.Is(err, errExtendedConnectUnsupported) || errors.Is(err, errWebSocketH3StreamUnavailable) || errors.Is(err, errWebSocketHandshakeBody) {
			t.pool.RecordAttempt(b, upstream.JulPolicyFailure(""))
			return upstream.AttemptResult{Err: err, Terminal: true}
		}
		lastTransportErr = err
		lastTransportOutcome = middleware.HTTPOutcomeUnknown
		classification := t.noteFailure(b, err, req.Context(), actx)
		if !isUpgrade && middleware.CollectsHTTPObservation(req.Context()) {
			switch classification.Reason() {
			case upstream.ReasonUpstreamConnectFailed:
				var op *net.OpError
				if errors.As(err, &op) && op.Op == "dial" {
					lastTransportOutcome = middleware.HTTPUpstreamConnectionFailed
				}
			case upstream.ReasonUpstreamTimeout:
				lastTransportOutcome = middleware.HTTPUpstreamTimeout
			}
		}
		var bodyErr *upstream.ClientBodyError
		if errors.As(err, &bodyErr) {
			// The body is consumed and was bad; another backend cannot help.
			return upstream.AttemptResult{Err: err, Terminal: true}
		}
		// A deterministic backend-identity failure is the same failure against
		// every backend, so retrying it is amplification with no chance of a
		// different answer.
		return upstream.AttemptResult{
			Err:             err,
			ResponseStarted: committed != nil && committed.Load(),
			Terminal:        tlsFailure != "",
		}
	}
	var stop upstream.StopReason
	var err error
	if admission.Pool != nil {
		stop, err = admission.Do(dispatchCtx, rr, attempt)
	} else {
		stop, err = t.pool.Do(dispatchCtx, rr, attempt)
	}
	if err != nil {
		if cancelDrain != nil {
			cancelDrain()
		}
		span.RecordError(err)
		if admission.Pool != nil && attempts == 0 && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return nil, fallbackDispatchFailure(req.Context(), req.URL.Scheme, err, nil)
		}
		outcome := middleware.HTTPOutcomeUnknown
		if attempts == 0 && stop == upstream.StopNoBackend && errors.Is(err, upstream.ErrNoAvailableBackend) && req.Context().Err() == nil {
			middleware.RecordUpstreamNotAttempted(req.Context(), middleware.UpstreamNotAttemptedNoBackend)
			outcome = middleware.HTTPNoEligibleBackend
		} else if lastTransportErr != nil && errors.Is(err, lastTransportErr) && req.Context().Err() == nil {
			outcome = lastTransportOutcome
		}
		if attempts == 0 && t.dialFailure != nil && req.Context().Err() == nil {
			// Every backend was already in cooldown before this call made any
			// attempt of its own: count it (bounded reason "no_backend"), same as
			// a real dial failure, so the counter is not undercounted relative to
			// what an operator would see logged.
			t.dialFailure(upstream.ClassifyDialError(err))
		}
		if outcome != middleware.HTTPOutcomeUnknown && !isUpgrade && middleware.CollectsHTTPObservation(req.Context()) {
			err = &httpProxyFailure{error: err, outcome: outcome}
		}
		return nil, err
	}
	if resp == nil && retainedStopResp != nil {
		resp = *retainedStopResp
	}
	if resp != nil {
		span.SetStatus(resp.StatusCode)
	}
	if rewindStopped {
		middleware.SetUpstreamReason(req.Context(), string(upstream.ReasonRequestNotReplayable))
	} else if resp != nil {
		finalDecision := t.liveApplicationDecision(resp.StatusCode, rr.RetryOn)
		if reason := upstream.ReasonForApplicationStop(stop, finalDecision, req.Context()); reason != "" {
			middleware.SetUpstreamReason(req.Context(), string(reason))
		}
	}
	return resp, nil
}

func (t *balancingTransport) liveApplicationDecision(status int, retryOn upstream.OutcomeMask) upstream.ApplicationDecision {
	return upstream.ClassifyApplicationOutcome(upstream.HTTPOutcomeClass(status), retryOn, t.pool.Policy().CircuitOn())
}

func (t *balancingTransport) wrapRetainedResponse(
	inbound, actx context.Context,
	inboundBody *upstream.InboundBody,
	b upstream.Attempt,
	r *http.Response,
	retryOn upstream.OutcomeMask,
	backendLabel string,
	finishRetryContext *context.CancelFunc,
	drainOwner *drainTransportOwner,
	cancelDrain context.CancelFunc,
) {
	status := r.StatusCode
	outClass := upstream.HTTPOutcomeClass(status)
	closeOwner := func() {
		(*finishRetryContext)()
		if cancelDrain != nil {
			cancelDrain()
		}
		if drainOwner != nil {
			drainOwner.finish()
		} else {
			t.pool.Release(b.Backend)
		}
	}
	deferOwnerClose := false
	if drainOwner != nil {
		// A retained HTTP response may finish while request upload or the
		// downstream duplex side is still active. The exchange, not response
		// EOF or status (H3 extended CONNECT uses 200), owns cleanup.
		if ex := respwriter.ActiveExchangeFrom(inbound); ex != nil {
			deferOwnerClose = true
			ex.OnMemberExchangeClosed(closeOwner)
		}
	}
	nonCircuitClass := upstream.BackendApplicationResult()
	if outClass != upstream.OutcomeNone && retryOn.Contains(outClass) {
		nonCircuitClass = upstream.ApplicationNeutral()
	}
	r.Body = upstream.WrapAttemptBody(r.Body, upstream.OwedBodyLength(r), inbound, actx,
		func(classification upstream.AttemptClassification, bodyErr error) {
			attributed := inboundBody.Attribute(bodyErr)
			var clientBodyErr *upstream.ClientBodyError
			if errors.As(attributed, &clientBodyErr) {
				classification = upstream.ClassifyAttemptError(attributed, inbound, actx)
			}
			fallback := classification
			if classification.Origin() == upstream.OriginSuccess {
				fallback = nonCircuitClass
			}
			if outClass != upstream.OutcomeNone || classification.Origin() == upstream.OriginSuccess {
				changed, applied := t.pool.RecordApplicationAttempt(b, outClass, fallback)
				switch {
				case applied.Health() == upstream.HealthFailure && applied.Origin() == upstream.OriginBackendApplication:
					t.logApplicationOutcome(b, status, applied, changed, backendLabel)
				case applied.Health() == upstream.HealthFailure:
					t.logAndCountTransportFailure(b, bodyErr, applied, changed)
				case applied.Health() == upstream.HealthSuccess:
					t.logApplicationOutcome(b, status, applied, changed, backendLabel)
				}
			} else if classification.Health() == upstream.HealthFailure {
				t.recordFailure(b, bodyErr, classification)
			} else {
				t.pool.RecordAttempt(b, classification)
			}
			if drainOwner == nil {
				closeOwner()
			}
		})
	if status == http.StatusSwitchingProtocols {
		if rwc, ok := r.Body.(io.ReadWriteCloser); ok {
			isWebSocket := strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
			r.Body = respwriter.AttachUpgradedBackend(inbound, rwc, isWebSocket)
		}
	}
	if drainOwner != nil && !deferOwnerClose {
		// Background refresh and direct transport callers do not have a
		// frontend exchange owner. The final body Close, not a length/EOF
		// health verdict, establishes the terminal response boundary.
		r.Body = drainBodyOnClose(r.Body, closeOwner)
	}
	r.Header.Del("X-Jul-WAF-Event")
}

func (t *balancingTransport) recordLiveApplicationOutcome(b upstream.Attempt, status int, outClass upstream.OutcomeClass, fallback upstream.AttemptClassification, backendLabel string) {
	changed, applied := t.pool.RecordApplicationAttempt(b, outClass, fallback)
	t.logApplicationOutcome(b, status, applied, changed, backendLabel)
}

func (t *balancingTransport) logApplicationOutcome(b upstream.Attempt, status int, classification upstream.AttemptClassification, changed bool, backendLabel string) {
	if t.log == nil {
		return
	}
	switch classification.Health() {
	case upstream.HealthFailure:
		if changed {
			t.log.Warn("proxy backend marked down", "upstream", t.pool.Name(), "backend", b.Address, "reason", classification.Reason(), "status", status)
		}
	case upstream.HealthSuccess:
		if changed {
			t.log.Info("proxy backend recovered", "upstream", t.pool.Name(), "backend", backendLabel)
		}
	}
}

// noteFailure records a failed attempt against passive health and the bounded
// dial-failure counter, logging a transition unconditionally and an ordinary
// failure only on the pool's throttle.
func (t *balancingTransport) noteFailure(b upstream.Attempt, err error, inbound, attempt context.Context) upstream.AttemptClassification {
	classification := upstream.ClassifyAttemptError(err, inbound, attempt)
	t.recordFailure(b, err, classification)
	return classification
}

func (t *balancingTransport) recordFailure(b upstream.Attempt, err error, classification upstream.AttemptClassification) {
	tripped := t.pool.RecordAttempt(b, classification)
	t.logAndCountTransportFailure(b, err, classification, tripped)
}

func (t *balancingTransport) logAndCountTransportFailure(b upstream.Attempt, err error, classification upstream.AttemptClassification, tripped bool) {
	// Only a backend-attributable transport failure belongs in the backend-dial
	// metric or passive circuit. Client lifecycle, Jul-owned deadlines and
	// route-level TLS identity failures retain their own bounded reason without
	// becoming evidence against a pool shared by other consumers.
	if classification.Health() != upstream.HealthFailure {
		return
	}
	reason := upstream.ClassifyDialError(err)
	if t.dialFailure != nil {
		t.dialFailure(reason)
	}
	if t.log == nil {
		return
	}
	switch {
	case tripped:
		t.log.Warn("proxy backend marked down", "upstream", t.pool.Name(), "backend", b.Address, "reason", reason, "error", err)
	case t.pool.AllowDialFailureLog():
		t.log.Warn("proxy dial failed", "upstream", t.pool.Name(), "backend", b.Address, "reason", reason, "error", err)
	}
}

func isIdempotent(method string) bool { return upstream.RetrySafeMethod(method) }

// replayableBody reports whether a request's body can be sent a second time.
//
// The obvious test, `Body == nil || GetBody != nil`, is right for the outbound
// request `httputil.ReverseProxy` builds — it nils the body when there is none
// — and silently wrong for a *server* request, where `Body` is always non-nil
// and merely returns EOF immediately. Applied there it reports "not replayable"
// for every request, which would disable retry entirely for the CGI adapters
// while looking correct. A body-less request is trivially replayable, so that
// case is recognised explicitly.
//
// A server request never carries GetBody, because net/http does not set one, so
// a CGI request that really has a body is not retried. Buffering it to make it
// replayable is exactly the unbounded-memory failure this programme exists to
// prevent, so the limit is deliberate rather than pending.
func replayableBody(r *http.Request) bool {
	if r.GetBody != nil {
		return true
	}
	return r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0
}

// newProxyTransport returns a connection-reusing transport tuned by the
// location's proxy timeouts.
//
// maxConns is max_connections_per_backend. It maps to MaxConnsPerHost, which is
// the only lever Go offers that bounds sockets without defeating connection
// pooling and that honours the request context while a request queues for a
// dial. Idle connections count toward it until IdleConnTimeout, so under
// HTTP/1.1 keep-alive it can bind while the pool's active count is low.
func newProxyTransport(loc config.LocationConfig, policy *backendtls.Policy, maxConns int, pool *upstream.Pool) *http.Transport {
	connectTimeout := loc.ProxyConnectTimeout.Std()
	if connectTimeout <= 0 {
		connectTimeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}

	readTimeout := loc.ProxyReadTimeout.Std()
	sendTimeout := loc.ProxySendTimeout.Std()

	// When either inactivity bound is configured, wrap each upstream connection
	// so a slow-trickle peer cannot stall the exchange indefinitely. The
	// deadlines are re-armed on every Read/Write, so they cap the gap *between*
	// successive I/O operations (NGINX proxy_read_timeout / proxy_send_timeout
	// semantics) rather than the total transfer — a steadily streaming response
	// (SSE, chunked downloads) is never interrupted while data keeps flowing.
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if target, ok := unixDialTarget(ctx); ok {
			c, err := dialer.DialContext(ctx, upstream.NetworkUnix, target)
			if err != nil {
				return nil, unixDialError{err: err}
			}
			return c, nil
		}
		return dialer.DialContext(ctx, network, addr)
	}
	if pool != nil {
		// net/http enforces MaxConnsPerHost internally and exposes no live count,
		// so the only honest source for jul_upstream_connections is Jul's own
		// dialer.
		base := dial
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := base(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &countedConn{Conn: c, release: pool.TrackConn()}, nil
		}
	}
	if readTimeout > 0 || sendTimeout > 0 {
		base := dial
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := base(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &timeoutConn{Conn: c, readTimeout: readTimeout, writeTimeout: sendTimeout}, nil
		}
	}

	t := &http.Transport{
		DialContext:           dial,
		ForceAttemptHTTP2:     true,
		MaxConnsPerHost:       maxConns,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if readTimeout > 0 {
		// Time allowed to receive the response headers (time-to-first-byte).
		// The per-read deadline above additionally bounds the body.
		t.ResponseHeaderTimeout = readTimeout
	}
	if policy != nil {
		// A fresh config per transport: the policy is shared, the tls.Config is
		// not, so nothing here can affect another consumer. ForceAttemptHTTP2
		// stays set, so HTTP/2 is still negotiated with a custom TLS config.
		t.TLSClientConfig = policy.ClientConfig()
	}
	return t
}

// timeoutConn enforces NGINX-style inactivity deadlines on a proxied upstream
// connection. Before each Read it (re)arms a read deadline of readTimeout
// (proxy_read_timeout: the maximum gap between successive reads of the response,
// covering both the headers and a slow-trickle body). Before each Write it arms
// a write deadline of writeTimeout (proxy_send_timeout: the maximum gap between
// successive writes of the request to the upstream). A non-positive timeout
// leaves that direction unbounded, so the wrapper is only installed when at
// least one bound is configured.
//
// Because the deadlines are refreshed per call, an actively streaming exchange
// (chunked download, SSE, a long-lived upgrade) is never torn down while data
// keeps moving inside the window; only true inactivity beyond the bound fails.
type timeoutConn struct {
	net.Conn
	readTimeout  time.Duration
	writeTimeout time.Duration
}

func (c *timeoutConn) Read(b []byte) (int, error) {
	if c.readTimeout > 0 {
		if err := c.SetReadDeadline(time.Now().Add(c.readTimeout)); err != nil {
			return 0, err
		}
	}
	return c.Conn.Read(b)
}

func (c *timeoutConn) Write(b []byte) (int, error) {
	if c.writeTimeout > 0 {
		if err := c.SetWriteDeadline(time.Now().Add(c.writeTimeout)); err != nil {
			return 0, err
		}
	}
	return c.Conn.Write(b)
}

const proxyCopyBufferSize = 32 * 1024

// proxyBufferPool reuses the 32 KiB response-copy buffers httputil.ReverseProxy
// otherwise allocates on every proxied request. Storing a pointer to the
// fixed-size backing array avoids interface-boxing allocations on Put.
type proxyBufferPool struct {
	pool sync.Pool
}

var defaultProxyBufferPool = &proxyBufferPool{
	pool: sync.Pool{
		New: func() any {
			return new([proxyCopyBufferSize]byte)
		},
	},
}

func (p *proxyBufferPool) Get() []byte {
	buf := p.pool.Get().(*[proxyCopyBufferSize]byte)
	return buf[:]
}

func (p *proxyBufferPool) Put(b []byte) {
	if cap(b) < proxyCopyBufferSize {
		return
	}
	p.pool.Put((*[proxyCopyBufferSize]byte)(b[:proxyCopyBufferSize]))
}

type proxyVarKind uint8

const (
	proxyVarLiteral proxyVarKind = iota
	proxyVarForwardedFor
	proxyVarRealIPRemoteAddr
	proxyVarRemoteAddr
	proxyVarHost
	proxyVarScheme
	proxyVarSSLClientSDN
	proxyVarSSLClientIDN
	proxyVarSSLClientCN
	proxyVarSSLClientSerial
	proxyVarSSLClientFingerprint
	proxyVarSSLClientSAN
	proxyVarSSLClientVerify
)

type proxyVarSpec struct {
	token string
	kind  proxyVarKind
}

// proxyVarSpecs lists the supported NGINX-style proxy header variables.
var proxyVarSpecs = [...]proxyVarSpec{
	{"$proxy_add_x_forwarded_for", proxyVarForwardedFor},
	{"$realip_remote_addr", proxyVarRealIPRemoteAddr},
	{"$remote_addr", proxyVarRemoteAddr},
	{"$host", proxyVarHost},
	{"$scheme", proxyVarScheme},
	{"$ssl_client_s_dn", proxyVarSSLClientSDN},
	{"$ssl_client_i_dn", proxyVarSSLClientIDN},
	{"$ssl_client_cn", proxyVarSSLClientCN},
	{"$ssl_client_serial", proxyVarSSLClientSerial},
	{"$ssl_client_fingerprint", proxyVarSSLClientFingerprint},
	{"$ssl_client_san", proxyVarSSLClientSAN},
	{"$ssl_client_verify", proxyVarSSLClientVerify},
}

type proxyTemplatePart struct {
	kind    proxyVarKind
	literal string
}

// compiledProxyTemplate is a header value template parsed once at handler
// build time so per-request expansion never constructs a strings.Replacer.
type compiledProxyTemplate struct {
	raw       string
	singleVar proxyVarKind
	parts     []proxyTemplatePart
}

type compiledProxyHeader struct {
	name   string
	isHost bool
	tmpl   compiledProxyTemplate
}

// proxyVarContext lazily computes and caches request-derived variable values
// across a single request's X-Forwarded-* and custom header evaluation.
type proxyVarContext struct {
	in         *http.Request
	addrsReady bool
	client     string
	peer       string
	chainReady bool
	chain      string
	sslReady   bool
	ssl        *middleware.PeerCertIdentity
}

func (c *proxyVarContext) ensureAddrs() (string, string) {
	if !c.addrsReady {
		c.client, c.peer = forwardedAddrs(c.in)
		c.addrsReady = true
	}
	return c.client, c.peer
}

func (c *proxyVarContext) forwardedChain() string {
	if !c.chainReady {
		client, peer := c.ensureAddrs()
		c.chain = forwardedChain(client, peer)
		c.chainReady = true
	}
	return c.chain
}

func (c *proxyVarContext) peerIdentity() *middleware.PeerCertIdentity {
	if !c.sslReady {
		c.ssl = middleware.PeerCertIdentityFrom(c.in.Context())
		c.sslReady = true
	}
	return c.ssl
}

func (c *proxyVarContext) resolve(kind proxyVarKind) string {
	switch kind {
	case proxyVarForwardedFor:
		return c.forwardedChain()
	case proxyVarRealIPRemoteAddr:
		_, peer := c.ensureAddrs()
		return peer
	case proxyVarRemoteAddr:
		client, _ := c.ensureAddrs()
		return client
	case proxyVarHost:
		return c.in.Host
	case proxyVarScheme:
		if c.in.TLS != nil {
			return "https"
		}
		return "http"
	case proxyVarSSLClientVerify:
		if c.peerIdentity() != nil {
			return "SUCCESS"
		}
		return "NONE"
	}
	id := c.peerIdentity()
	if id == nil {
		return ""
	}
	switch kind {
	case proxyVarSSLClientSDN:
		return id.SubjectDN
	case proxyVarSSLClientIDN:
		return id.IssuerDN
	case proxyVarSSLClientCN:
		return id.CN
	case proxyVarSSLClientSerial:
		return id.Serial
	case proxyVarSSLClientFingerprint:
		return id.Fingerprint
	default:
		return id.SANs
	}
}

func compileProxyHeaders(headers map[string]string) []compiledProxyHeader {
	if len(headers) == 0 {
		return nil
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]compiledProxyHeader, 0, len(names))
	for _, name := range names {
		out = append(out, compiledProxyHeader{
			name:   http.CanonicalHeaderKey(name),
			isHost: strings.EqualFold(name, "Host"),
			tmpl:   compileProxyTemplate(headers[name]),
		})
	}
	return out
}

func compileProxyTemplate(tmpl string) compiledProxyTemplate {
	if !strings.Contains(tmpl, "$") {
		return compiledProxyTemplate{raw: tmpl}
	}
	var stackParts [8]proxyTemplatePart
	parts := parseProxyTemplateParts(tmpl, stackParts[:0])
	if len(parts) == 0 {
		return compiledProxyTemplate{raw: tmpl}
	}
	if len(parts) == 1 && parts[0].kind != proxyVarLiteral {
		return compiledProxyTemplate{raw: tmpl, singleVar: parts[0].kind}
	}
	owned := make([]proxyTemplatePart, len(parts))
	copy(owned, parts)
	return compiledProxyTemplate{raw: tmpl, parts: owned}
}

func parseProxyTemplateParts(tmpl string, dst []proxyTemplatePart) []proxyTemplatePart {
	parts := dst
	litStart := 0
	for cur := 0; cur < len(tmpl); {
		idx := strings.IndexByte(tmpl[cur:], '$')
		if idx < 0 {
			break
		}
		pos := cur + idx
		var matched proxyVarSpec
		for _, spec := range proxyVarSpecs {
			if strings.HasPrefix(tmpl[pos:], spec.token) {
				matched = spec
				break
			}
		}
		if matched.kind == proxyVarLiteral {
			cur = pos + 1
			continue
		}
		if pos > litStart {
			parts = append(parts, proxyTemplatePart{
				kind:    proxyVarLiteral,
				literal: tmpl[litStart:pos],
			})
		}
		parts = append(parts, proxyTemplatePart{kind: matched.kind})
		cur = pos + len(matched.token)
		litStart = cur
	}
	if len(parts) == 0 {
		return nil
	}
	if litStart < len(tmpl) {
		parts = append(parts, proxyTemplatePart{
			kind:    proxyVarLiteral,
			literal: tmpl[litStart:],
		})
	}
	return parts
}

func (t *compiledProxyTemplate) eval(vars *proxyVarContext) string {
	if t.singleVar != proxyVarLiteral {
		return vars.resolve(t.singleVar)
	}
	if len(t.parts) == 0 {
		return t.raw
	}
	return evalProxyParts(t.parts, vars)
}

func evalProxyParts(parts []proxyTemplatePart, vars *proxyVarContext) string {
	var stackVals [8]string
	var vals []string
	if len(parts) <= len(stackVals) {
		vals = stackVals[:len(parts)]
	} else {
		vals = make([]string, len(parts))
	}
	totalLen := 0
	for i, p := range parts {
		var s string
		if p.kind == proxyVarLiteral {
			s = p.literal
		} else {
			s = vars.resolve(p.kind)
		}
		vals[i] = s
		totalLen += len(s)
	}
	if totalLen == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(totalLen)
	for _, s := range vals {
		b.WriteString(s)
	}
	return b.String()
}

func applyCompiledProxyHeaders(pr *httputil.ProxyRequest, headers []compiledProxyHeader, vars *proxyVarContext) {
	for i := range headers {
		h := &headers[i]
		val := h.tmpl.eval(vars)
		if h.isHost {
			pr.Out.Host = val
			continue
		}
		pr.Out.Header[h.name] = []string{val}
	}
}

// expandProxyVar substitutes NGINX-style variables used in proxy headers.
//
// $remote_addr is the canonical client address, matching NGINX with its realip
// module configured — which is exactly what [servers.client_address] expresses.
// With no trusted proxy it is the transport peer, so a direct deployment is
// unchanged. $realip_remote_addr is NGINX's name for the address the connection
// actually came from, and carries the direct peer here too.
func expandProxyVar(tmpl string, in *http.Request) string {
	if !strings.Contains(tmpl, "$") {
		return tmpl
	}
	compiled := compileProxyTemplate(tmpl)
	vars := proxyVarContext{in: in}
	return compiled.eval(&vars)
}

// proxyErrorStatus maps a transport error to a gateway status code.
// proxyErrorStatus maps a transport error to a gateway status, using the
// inbound request context to tell a client that disconnected from Jul's own
// machinery giving up.
//
// Both arrive as context.Canceled — the retry driver derives its context from
// the inbound one — so without the inbound context the two are indistinguishable
// and every deadline Jul enforces would be recorded as a client going away.
func proxyErrorStatus(err error, inbound context.Context) int {
	// An upload pacing timeout cancels the forwarding context to end a stalled
	// upstream write, so it must be classified before client cancellation.
	if failure, ok := middleware.UploadPacingFailure(inbound); ok {
		middleware.SetUpstreamReason(inbound, string(upstream.ReasonClientRequestBody))
		return failure.UploadPacingStatus()
	}
	reason := upstream.ReasonFor(err, inbound)
	// The access log carries the operator-facing reason alongside the status,
	// because four different reasons share 503 and the status alone cannot say
	// which one this was.
	middleware.SetUpstreamReason(inbound, string(reason))
	var tooLarge *http.MaxBytesError
	if reason == upstream.ReasonClientRequestBody && errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	if status := reason.HTTPStatus(); status != upstream.StatusFromLastAttempt {
		return status
	}
	return http.StatusBadGateway
}

// setCanonicalXForwarded replaces every client-supplied X-Forwarded-* header
// with Jul's own view of the request, then overwrites X-Forwarded-For with the
// canonical chain.
//
// SetXForwarded already clears the inbound values and sets X-Forwarded-Host and
// X-Forwarded-Proto from the real connection; only the address chain needs the
// canonical identity, because the standard library derives it from RemoteAddr
// and therefore cannot know about trusted proxies.
func setCanonicalXForwarded(pr *httputil.ProxyRequest) {
	vars := proxyVarContext{in: pr.In}
	setCanonicalXForwardedWithVars(pr, &vars)
}

func setCanonicalXForwardedWithVars(pr *httputil.ProxyRequest, vars *proxyVarContext) {
	pr.SetXForwarded()
	if chain := vars.forwardedChain(); chain != "" {
		pr.Out.Header.Set("X-Forwarded-For", chain)
	}
	setClientCertHeadersWithVars(pr, vars)
}

// certAssertionHeaders are the channels that convey a client certificate to a
// backend. RFC 9440 §2.4 requires a terminating proxy to remove or overwrite
// them on every request it forwards, *including* requests where no client
// certificate was negotiated: a backend that trusts the header cannot tell an
// assertion Jul made from one the client made. X-Forwarded-Client-Cert is the
// widely deployed pre-standard spelling and is stripped on the same terms.
var certAssertionHeaders = []string{"Client-Cert", "Client-Cert-Chain", "X-Forwarded-Client-Cert"}

// ProxyTransformedRequestHeaders reports request header names that the HTTP
// reverse proxy rewrites, generates, or strips before forwarding to the origin,
// so the cache can reject Vary headers naming those fields (#672).
func ProxyTransformedRequestHeaders(loc config.LocationConfig, limit int) ([]string, bool) {
	names := []string{
		"Host",
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
		"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"Traceparent", "Tracestate", "Baggage",
	}
	names = append(names, certAssertionHeaders...)
	if limit <= 0 || len(names) > limit || len(loc.Headers) > limit-len(names) {
		return names, false
	}
	if len(loc.Headers) > 0 {
		extra := make([]string, 0, len(loc.Headers))
		for name := range loc.Headers {
			extra = append(extra, http.CanonicalHeaderKey(name))
		}
		sort.Strings(extra)
		names = append(names, extra...)
	}
	return names, true
}

// setClientCertHeadersWithVars sanitizes the certificate-assertion channel and,
// when the listener asks for it, emits Jul's own assertion.
//
// Sanitizing is unconditional, mirroring how X-Forwarded-* is cleared and
// rebuilt on every request: the guarantee must be a property of the code, not of
// the operator having remembered to list a header.
func setClientCertHeadersWithVars(pr *httputil.ProxyRequest, vars *proxyVarContext) {
	for _, h := range certAssertionHeaders {
		delete(pr.Out.Header, h)
	}
	id := vars.peerIdentity()
	if id == nil || len(id.Raw) == 0 {
		return
	}
	pr.Out.Header.Set("Client-Cert", certItem(id.Raw))
	if len(id.Chain) == 0 {
		return
	}
	items := make([]string, 0, len(id.Chain))
	for _, der := range id.Chain {
		items = append(items, certItem(der))
	}
	pr.Out.Header.Set("Client-Cert-Chain", strings.Join(items, ", "))
}

// certItem renders DER as an RFC 8941 Byte Sequence: base64 delimited by colons
// (RFC 9440 §2.1).
func certItem(der []byte) string {
	return ":" + base64.StdEncoding.EncodeToString(der) + ":"
}

// forwardedAddrs returns the canonical client and direct peer as text.
func forwardedAddrs(in *http.Request) (client, peer string) {
	return addrText(clientaddr.Client(in)), addrText(clientaddr.Peer(in))
}

// forwardedChain builds the outbound X-Forwarded-For value.
//
// It is deliberately lossy: Jul emits its own trusted knowledge — the canonical
// client and the peer it was received from — and never preserves an inbound
// chain. An inbound "client, P1" received from peer P2 is emitted as
// "client, P2", dropping intermediate trusted proxies. Jul is the last hop
// before the backend, and reconstructing the full chain would re-inject
// third-party data into a channel the backend authenticates.
func forwardedChain(client, peer string) string {
	switch {
	case client == "":
		return peer
	case peer == "" || peer == client:
		return client
	default:
		return client + ", " + peer
	}
}

// addrText renders an address, returning "" when it could not be identified.
func addrText(addr netip.Addr) string {
	if !addr.IsValid() {
		return ""
	}
	return addr.String()
}

// countedConn decrements a pool's live connection count when the transport
// closes it.
type countedConn struct {
	net.Conn
	release func()
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

func proxyFlushInterval(loc config.LocationConfig) time.Duration {
	if loc.ProxyBuffering != nil && !*loc.ProxyBuffering {
		return -1
	}
	return 0
}
