// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package handler

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http2"
	"google.golang.org/grpc/codes"

	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

// NewGRPCProxy builds a native gRPC / HTTP-2 passthrough handler for a location
// whose proxy_pass names a gRPC backend and which sets grpc = true. Unlike
// gRPC-JSON transcoding, this forwards the request end-to-end over HTTP/2
// without touching the payload: trailers (grpc-status / grpc-message) are
// preserved and response buffering is disabled so streaming frames flush as
// they arrive. A proxy_pass scheme of http:// dials the backend over cleartext
// HTTP/2 (h2c); https:// dials over HTTP/2 with TLS.
//
// onStream, when non-nil, is invoked once per forwarded gRPC call.
func NewGRPCProxy(ctx context.Context, srv config.ServerConfig, loc config.LocationConfig, upstreams map[string]config.UpstreamConfig, reg *upstream.Registry, log *slog.Logger, onStream func()) (http.Handler, error) {
	pool, basePath, scheme, err := resolvePool(ctx, loc, upstreams, reg)
	if err != nil {
		return nil, err
	}

	if reg != nil {
		reg.MarkMemberDrainUnsupported(pool)
	}

	// scheme comes from proxy_pass, not a backend: a discovery-backed pool can
	// have zero backends at build time, and the per-backend scheme/host are set
	// on every request by the balancing transport anyway. https:// selects an
	// h2-over-TLS transport; http:// selects cleartext h2c.
	tlsBackend := scheme == "https"
	target := &url.URL{Scheme: scheme, Path: basePath}

	// Resolved while the handler generation is prepared, so unreadable or
	// malformed trust material aborts the reload rather than failing a call.
	policy, err := resolveBackendTLS(loc, upstreams)
	if err != nil {
		return nil, err
	}
	var tlsEvidence *backendtls.TransportEvidence
	if tlsBackend && loc.RouteID != nil && *loc.RouteID != "" {
		tlsEvidence = backendtls.NewTransportEvidence(policy, "grpc")
	}

	// max_connections_per_backend is deliberately not applied here. One HTTP/2
	// connection carries every stream to a backend, so a socket bound would not
	// bound concurrency; the request limit is what binds on this path, and
	// setting the field on a gRPC route is a lint warning.
	transport := newGRPCTransport(loc, tlsBackend, policy)
	compiledHeaders := compileProxyHeaders(loc.Headers)

	rp := &httputil.ReverseProxy{
		// FlushInterval -1 flushes every write immediately: gRPC streaming
		// frames (and unary trailers) must not be buffered, or a server-stream
		// would stall until the whole call completed.
		FlushInterval: -1,
		BufferPool:    defaultProxyBufferPool,
		Transport: &grpcBalancingTransport{
			pool:        pool,
			base:        transport,
			log:         log,
			onStream:    onStream,
			tlsBackend:  tlsBackend,
			tlsEvidence: tlsEvidence,
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			vars := proxyVarContext{in: pr.In}
			setCanonicalXForwardedWithVars(pr, &vars)
			applyCompiledProxyHeaders(pr, compiledHeaders, &vars)
			pr.Out.Header.Del(streamevidence.GRPCReferenceHeader)
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(streamevidence.GRPCReferenceHeader)
			resp.Trailer.Del(streamevidence.GRPCReferenceHeader)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			code := proxyErrorStatus(err, r.Context())
			if log != nil {
				log.Error("grpc proxy upstream error",
					"upstream", pool.Name(),
					"path", r.URL.Path,
					"status", code,
					"error", err,
					"request_id", middleware.RequestIDFrom(r.Context()),
				)
			}
			http.Error(w, fmt.Sprintf("%d %s", code, http.StatusText(code)), code)
		},
	}
	// A gRPC call holds its slot for the whole call, which for a server, client
	// or bidirectional stream is the stream's real lifetime. Closing the handler
	// also drops the transport's idle HTTP/2 connections, so a retired
	// generation stops holding sockets open.
	h := newAdmittedHandler(rp, pool.Admission(), func() error {
		transport.CloseIdleConnections()
		return nil
	})
	h.inputIdentity = "tls:" + policy.Fingerprint()
	h.inputRootCAs = policy.ClientConfig().RootCAs
	h.tlsEvidence = tlsEvidence
	poolName := ""
	if _, named := upstreams[pool.Name()]; named {
		poolName = pool.Name()
	}
	h.observe = observeNativeGRPC(config.NativeGRPCRouteID(srv, loc), poolName, scheme)
	h.admissionDone = func(r *http.Request) {
		ctx := r.Context()
		streamevidence.SourceFrom(ctx).FenceDecision(nativeGRPCFrom(ctx))
	}
	h.bodyLimit = observeNativeGRPCBodyLimit(config.NativeGRPCRouteID(srv, loc), poolName, scheme)
	return h, nil
}

// grpcBalancingTransport selects a backend per call and forwards it over an
// HTTP/2 transport. gRPC streams are not replayable, so unlike the HTTP proxy
// it does not retry against other backends mid-call; a dial failure surfaces as
// a gateway error.
type grpcBalancingTransport struct {
	pool     *upstream.Pool
	base     grpcRoundTripper
	log      *slog.Logger
	onStream func()
	// tlsBackend records that the route is configured for TLS gRPC. A backend
	// whose scheme is not https is refused rather than dialled: nothing may
	// move a call from TLS gRPC to cleartext h2c.
	tlsBackend  bool
	tlsEvidence *backendtls.TransportEvidence
}

// grpcRoundTripper keeps the production HTTP/2 transport replaceable by a
// deterministic test transport. The interface is intentionally the single
// method the balancer consumes; transport ownership and retirement remain on
// the concrete *http2.Transport built by NewGRPCProxy.
type grpcRoundTripper interface {
	RoundTrip(*http.Request) (*http.Response, error)
}

func (t *grpcBalancingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	evidence := nativeGRPCFrom(ctx)
	evidence.Update(func(r *streamevidence.Record) { r.Stage = "admitted" })
	outcome := middleware.GRPCRequestOutcome{Mode: "native"}
	if service, method, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/"); ok &&
		service != "" && method != "" && len(service)+len(method) < 256 &&
		strings.Trim(service, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.") == "" &&
		strings.Trim(method, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == "" {
		outcome.RPC = service + "." + method
	}
	record := func(kind string) {
		outcome.Outcome = kind
		middleware.RecordGRPCOutcome(ctx, outcome)
	}
	source := streamevidence.SourceFrom(ctx)
	source.FenceDecision(evidence)
	b, err := t.pool.PickKeyed(req.Context(), t.pool.AffinityKey(req), nil)
	source.FenceDecision(evidence)
	if err != nil {
		record("no_eligible_backend")
		if ctx.Err() != nil {
			grpcEvidenceAttempt(evidence, upstream.ClassifyAttemptError(err, ctx, ctx), err, false)
		} else {
			grpcEvidenceOutcome(evidence, "no_eligible_backend", "", string(upstream.ReasonFor(err, ctx)))
		}
		return nil, err
	}
	outcome.Backend = b.Address
	backend := evidence.Backend(b.Address)
	evidence.Update(func(r *streamevidence.Record) {
		r.Stage, r.Backend = "backend_selected", backend
	})
	if b.URL == nil {
		record("unattributed")
		grpcEvidenceOutcome(evidence, "dispatch_rejected", "", "")
		t.pool.RecordAttempt(b, upstream.JulPolicyFailure(""))
		t.pool.Release(b.Backend)
		return nil, fmt.Errorf("grpc backend network %s is not supported", b.Network)
	}
	if t.tlsBackend && b.URL.Scheme != "https" {
		record("unattributed")
		grpcEvidenceOutcome(evidence, "dispatch_rejected", "", string(upstream.ReasonUpstreamTLSIdentity))
		t.pool.RecordAttempt(b, upstream.JulPolicyFailure(upstream.ReasonUpstreamTLSIdentity))
		t.pool.Release(b.Backend)
		return nil, fmt.Errorf("grpc backend %s is not https but the route is: refusing to downgrade to h2c", b.URL.Host)
	}
	req.URL.Scheme = b.URL.Scheme
	req.URL.Host = b.URL.Host

	var tlsStart time.Time
	if t.tlsEvidence != nil {
		tlsStart = time.Now()
	}
	evidence.Update(func(r *streamevidence.Record) {
		r.Stage, r.Dispatched = "upstream_dispatch", true
	})
	inbound := upstream.WatchInboundBody(req)
	resp, err := t.base.RoundTrip(req)
	if t.tlsEvidence != nil && ctx.Err() == nil {
		t.tlsEvidence.RecordHTTP(upstream.AttemptLabel(b.Identity()), tlsStart, resp, err)
	}
	if err != nil {
		err = inbound.Attribute(err)
		classification := upstream.ClassifyAttemptError(err, req.Context(), req.Context())
		grpcEvidenceAttempt(evidence, classification, err, false)
		if classification.Health() == upstream.HealthFailure {
			record("transport_failure")
		} else {
			record("unattributed")
		}
		t.pool.RecordAttempt(b, classification)
		t.pool.Release(b.Backend)
		return nil, err
	}
	if t.onStream != nil {
		t.onStream()
	}
	evidence.Update(func(r *streamevidence.Record) {
		r.Stage, r.Headers = "upstream_headers", true
	})
	// ReverseProxy can flush the initial downstream headers separately from
	// END_STREAM. Preserve a trailers-only gRPC status as terminal trailers.
	if resp.Header.Get("Grpc-Status") != "" && grpcHeadersEndedStream(resp.Body) {
		if _, ok := nativeGRPCStatus(resp); ok {
			if resp.Trailer == nil {
				resp.Trailer = make(http.Header)
			}
			for _, key := range []string{"Grpc-Status", "Grpc-Message", "Grpc-Status-Details-Bin"} {
				if values := resp.Header.Values(key); len(values) > 0 {
					resp.Trailer[key] = values
					resp.Header.Del(key)
				}
			}
		}
	}
	// Hold both the health verdict and the in-flight slot until the response
	// body ends. A client cancellation after headers is neutral; a complete
	// application response is success; a backend-owned body error is failure.
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	resp.Body = upstream.WrapAttemptBody(resp.Body, upstream.OwedBodyLength(resp), req.Context(), req.Context(),
		func(classification upstream.AttemptClassification, err error) {
			if err != nil {
				err = inbound.Attribute(err)
				classification = upstream.ClassifyAttemptError(err, ctx, ctx)
			}
			switch {
			case classification.Health() == upstream.HealthFailure && err != nil:
				record("transport_failure")
			case classification.Health() == upstream.HealthSuccess:
				if status, ok := nativeGRPCStatus(resp); ok {
					outcome.Status = status.String()
					record("application_status")
				} else {
					record("unattributed")
				}
			default:
				record("unattributed")
			}
			t.pool.RecordAttempt(b, classification)
			t.pool.Release(b.Backend)
		})
	resp.Body = &grpcMessageReader{ReadCloser: resp.Body, observation: evidence, response: resp, context: ctx}
	return resp, nil
}

func nativeGRPCStatus(resp *http.Response) (codes.Code, bool) {
	// For a fixed-length body the health callback can run before trailer EOF.
	if resp.ContentLength > 0 {
		return 0, false
	}
	return nativeGRPCStatusAtEnd(resp)
}

func nativeGRPCStatusAtEnd(resp *http.Response) (codes.Code, bool) {
	ct := resp.Header.Get("Content-Type")
	if resp.StatusCode != http.StatusOK ||
		(ct != "application/grpc" && !strings.HasPrefix(ct, "application/grpc+") && !strings.HasPrefix(ct, "application/grpc;")) {
		return 0, false
	}
	values := resp.Trailer.Values("Grpc-Status")
	headers := resp.Header.Values("Grpc-Status")
	if len(headers) > 0 {
		if len(values) > 0 || !grpcHeadersEndedStream(resp.Body) {
			return 0, false
		}

		values = headers
	}
	if len(values) != 1 {
		return 0, false
	}
	n, err := strconv.ParseUint(values[0], 10, 8)
	return codes.Code(n), err == nil && n <= uint64(codes.Unauthenticated)
}

func grpcHeadersEndedStream(body io.ReadCloser) bool {
	if body == http.NoBody {
		return true
	}
	// x/net/http2 returns its private noBodyReader for initial HEADERS with
	// END_STREAM (or HEAD, which does not enter native gRPC). A still-open
	// Content-Length: 0 stream has a transportResponseBody. If this changes,
	// leave the status unattributed until the new representation is qualified.
	typ := reflect.TypeOf(body)
	return typ != nil && typ.PkgPath() == "golang.org/x/net/http2" && typ.Name() == "noBodyReader"
}

// newGRPCTransport builds an HTTP/2 transport for the backend. For a cleartext
// (h2c) backend it dials plain TCP and serves prior-knowledge HTTP/2; for a TLS
// backend it dials TLS negotiating the h2 ALPN protocol. The connect timeout
// comes from the location's proxy_connect_timeout.
func newGRPCTransport(loc config.LocationConfig, tlsBackend bool, policy *backendtls.Policy) *http2.Transport {
	connectTimeout := loc.ProxyConnectTimeout.Std()
	if connectTimeout <= 0 {
		connectTimeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}

	if tlsBackend {
		// One config per transport, built here rather than per dial. ALPN must
		// advertise h2 explicitly: this transport speaks HTTP/2 only, and a
		// backend that negotiated http/1.1 would break gRPC framing.
		var policyCfg *tls.Config
		if policy != nil {
			policyCfg = policy.ClientConfig()
			policyCfg.NextProtos = []string{"h2"}
		}
		return &http2.Transport{
			DialTLSContext: func(ctx context.Context, network, addr string, cfg *tls.Config) (net.Conn, error) {
				if policyCfg != nil {
					// The policy decides the verified identity; the address is
					// only where to dial.
					cfg = policyCfg
				}
				td := &tls.Dialer{NetDialer: dialer, Config: cfg}
				return td.DialContext(ctx, network, addr)
			},
		}
	}
	// Cleartext HTTP/2: AllowHTTP lets the transport accept "http" URLs and use
	// DialTLSContext for a plain (non-TLS) connection \u2014 the standard h2c client.
	return &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
	}
}
