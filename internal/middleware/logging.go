// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"sync/atomic"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/redact"
	"jul/internal/respwriter"
)

// AccessRecord is the data captured for one completed request. It is the stable
// contract of the access-log seam: every sink receives the record by value, so
// new sinks consume structured fields rather than a pre-formatted line. Current
// and planned sinks: the slog text/JSON writer (default); file/syslog writers
// with rotation (Y1-10); the Console log-tail ring buffer (Y2-09); the audit
// mirror (Y3-08). Add fields here as later sinks need them; removing or
// repurposing one changes every sink's output, so it is a reviewed change.
type AccessRecord struct {
	Time     time.Time
	Method   string
	Host     string
	Path     string
	Query    string
	Status   int
	Bytes    int64
	Duration time.Duration
	// CompletedAt is the normal handler return, not acknowledgment of delivery.
	CompletedAt time.Time
	// Client is the canonical client address derived by internal/clientaddr:
	// the transport peer unless the listener trusts the peer as a proxy.
	Client string
	// Peer is the direct transport peer. It equals Client for a direct client
	// and differs only when a trusted proxy asserted the client address.
	Peer string
	// ClientSource and ClientResult are the bounded enums describing how Client
	// was derived. Without them a request whose chain failed is byte-identical
	// in the log to one that genuinely originated at the proxy, because Peer is
	// omitted when it equals Client.
	ClientSource string
	ClientResult string
	RequestID    string
	TraceID      string
	// UpstreamReason is the bounded reason an upstream call failed, from the
	// taxonomy in internal/upstream. It is empty for a request that never
	// reached an upstream or reached one successfully.
	UpstreamReason string
	// PacingReason is a bounded download- or upload-pacing refusal/termination reason.
	PacingReason            string
	PacingDirection         string
	PacingTier              string
	PacingPool              string
	DownloadDeliveryRefusal bool
	TrafficControl          string
	TrafficReason           string
	Traffic                 TrafficDecision
	RateDecision            *RateDecision
	ServingListener         string
	TLS                     bool
	UserAgent               string
	Proto                   string
	// Generation is the serving handler generation that dispatched the
	// request, or 0 when the request was not dispatched by a serving generation.
	Generation uint64
	// Upstream is the ordered, bounded attempt history and the backend whose
	// response Jul relayed. The text, file and syslog sinks do not render it.
	Upstream UpstreamAttempts
	// ClientPath is the path the client sent when a location rewrite changed
	// it to Path before dispatch, or "". The sinks do not render it.
	ClientPath string
}

// AccessSink consumes completed access-log records. The access-log middleware
// calls Log from every request goroutine, so implementations must be safe for
// concurrent use and should not block (buffer or drop instead) — a slow sink
// otherwise backs up request handling.
type AccessSink interface {
	Log(AccessRecord)
}

// HeldAccessSink is implemented by sinks whose resources a generation can
// retire while requests are in flight. AccessLog holds each one from request
// start until the record is emitted. HoldAccessSink returns a release
// function, or nil when the sink is already retired and must not be written.
type HeldAccessSink interface {
	AccessSink
	HoldAccessSink() func()
}

// AccessSinkSet is one generation's access sinks. The server reserves its
// retirable sinks atomically with pinning the serving generation, so a forced
// retirement between dispatch and AccessLog cannot skip the record.
type AccessSinkSet struct {
	sinks     []AccessSink
	retirable bool
}

// NewAccessSinkSet groups the sinks AccessLogSet fans records out to.
func NewAccessSinkSet(sinks ...AccessSink) *AccessSinkSet {
	set := &AccessSinkSet{sinks: sinks}
	for _, s := range sinks {
		if _, ok := s.(HeldAccessSink); ok {
			set.retirable = true
		}
	}
	return set
}

// AccessHolds is one request's reservation of a set's retirable sinks.
// AccessLogSet claims it; a reservation nobody claims, such as one for a
// request answered before reaching AccessLog, is released by Release.
type AccessHolds struct {
	set     *AccessSinkSet
	held    []func()
	claimed atomic.Bool
}

// Reserve holds every retirable sink of the set, or returns nil when the set
// has none. A nil entry means that sink is already retired.
func (s *AccessSinkSet) Reserve() *AccessHolds {
	if s == nil || !s.retirable {
		return nil
	}
	h := &AccessHolds{set: s, held: make([]func(), len(s.sinks))}
	for i, sink := range s.sinks {
		if held, ok := sink.(HeldAccessSink); ok {
			h.held[i] = held.HoldAccessSink()
		}
	}
	return h
}

// Release drops an unclaimed reservation. It is a no-op once AccessLogSet has
// claimed it, because the claimer releases each hold after its record.
func (h *AccessHolds) Release() {
	if h == nil || !h.claimed.CompareAndSwap(false, true) {
		return
	}
	for _, release := range h.held {
		if release != nil {
			release()
		}
	}
}

type accessHoldsKey struct{}

// WithAccessHolds carries reservations made before dispatch to AccessLogSet.
func WithAccessHolds(ctx context.Context, holds ...*AccessHolds) context.Context {
	var all []*AccessHolds
	if prev, ok := ctx.Value(accessHoldsKey{}).([]*AccessHolds); ok {
		all = append(all, prev...)
	}
	for _, h := range holds {
		if h != nil {
			all = append(all, h)
		}
	}
	if len(all) == 0 {
		return ctx
	}
	return context.WithValue(ctx, accessHoldsKey{}, all)
}

// claimAccessHolds claims the pre-dispatch reservation of set, if any.
func claimAccessHolds(ctx context.Context, set *AccessSinkSet) *AccessHolds {
	all, _ := ctx.Value(accessHoldsKey{}).([]*AccessHolds)
	for _, h := range all {
		if h.set == set && h.claimed.CompareAndSwap(false, true) {
			return h
		}
	}
	return nil
}

// AccessReserver is implemented by a listener handler whose access sinks the
// server reserves when it pins the handler's generation.
type AccessReserver interface {
	http.Handler
	AccessSinks() *AccessSinkSet
}

type accessReservingHandler struct {
	http.Handler
	set *AccessSinkSet
}

func (h accessReservingHandler) AccessSinks() *AccessSinkSet { return h.set }

// WithAccessSinks marks h as served through set, so the server can reserve it.
func WithAccessSinks(h http.Handler, set *AccessSinkSet) http.Handler {
	if set == nil || !set.retirable {
		return h
	}
	return accessReservingHandler{Handler: h, set: set}
}

// SlogSink writes access records to an slog.Logger, reproducing the structured
// "access" line the server has always emitted. It is the default sink.
type SlogSink struct {
	log *slog.Logger
}

// NewSlogSink returns a Sink that logs each record at info level on log.
func NewSlogSink(log *slog.Logger) *SlogSink { return &SlogSink{log: log} }

// Log emits one structured access line. slog supplies its own time and level,
// so those are not duplicated from the record. The trace_id field is appended
// only when tracing populated one, so logs stay clean when tracing is off.
func (s *SlogSink) Log(rec AccessRecord) {
	attrs := []any{
		"method", rec.Method,
		"host", rec.Host,
		"path", rec.Path,
		"query", rec.Query,
		"status", rec.Status,
		"bytes", rec.Bytes,
		"duration_ms", float64(rec.Duration.Microseconds()) / 1000.0,
		"client_ip", rec.Client,
		"request_id", rec.RequestID,
		"user_agent", rec.UserAgent,
	}
	// peer_ip is emitted only when a trusted proxy actually changed the answer,
	// following the same "omit when it adds nothing" rule as trace_id.
	if rec.Peer != "" && rec.Peer != rec.Client {
		attrs = append(attrs, "peer_ip", rec.Peer)
	}
	// Same rule: the direct-deployment answer (peer/accepted) says nothing, but
	// anything else is what an operator needs to tell a genuine proxy-originated
	// request from one whose asserted chain was unusable.
	if rec.ClientSource != "" && rec.ClientSource != clientaddr.SourcePeer.String() {
		attrs = append(attrs, "client_addr_source", rec.ClientSource)
	}
	if rec.ClientResult != "" && rec.ClientResult != clientaddr.ResultAccepted.String() {
		attrs = append(attrs, "client_addr_result", rec.ClientResult)
	}
	// Same rule again: present only when an upstream call actually failed, so a
	// served request does not carry an empty field on every line.
	if rec.UpstreamReason != "" {
		attrs = append(attrs, "upstream_reason", rec.UpstreamReason)
	}
	if rec.PacingReason != "" {
		attrs = append(attrs, "pacing_reason", rec.PacingReason)
	}
	if rec.PacingDirection != "" {
		attrs = append(attrs, "pacing_direction", rec.PacingDirection)
	}
	if rec.PacingTier != "" {
		attrs = append(attrs, "pacing_tier", rec.PacingTier)
	}
	if rec.PacingPool != "" && !redact.Global().Overlaps(rec.PacingPool) {
		attrs = append(attrs, "pacing_pool", rec.PacingPool)
	}
	if rec.TrafficControl != "" {
		attrs = append(attrs, "traffic_control", rec.TrafficControl, "traffic_reason", rec.TrafficReason)
	}
	if rec.TraceID != "" {
		attrs = append(attrs, "trace_id", rec.TraceID)
	}
	s.log.Info("access", attrs...)
}

// AccessLog returns middleware that builds one AccessRecord per completed
// request and fans it out to every sink. Sinks are the pluggable seam: the
// composition root assembles the set (slog today; Console ring and audit mirror
// later) and passes it here. With no sinks the middleware is a pass-through.
func AccessLog(sinks ...AccessSink) Middleware {
	return AccessLogSet(NewAccessSinkSet(sinks...))
}

// AccessLogSet is AccessLog over a set the server may have reserved before
// dispatch.
func AccessLogSet(set *AccessSinkSet) Middleware {
	return func(next http.Handler) http.Handler {
		if set == nil || len(set.sinks) == 0 {
			return next
		}
		sinks := set.sinks
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			// Retirable sinks stay held until the record is emitted. The server
			// normally reserved them with the generation; otherwise reserve now.
			var held []func()
			if set.retirable {
				holds := claimAccessHolds(r.Context(), set)
				if holds == nil {
					holds = set.Reserve()
					holds.claimed.Store(true)
				}
				held = holds.held
			}
			rec := NewRecorder(w)

			r = enableUpstreamReason(r)
			completed := false
			defer func() {
				status := rec.Status()
				if !completed && !rec.wroteHeader {
					status = 0
				}
				record := AccessRecord{
					Time:            start,
					Method:          r.Method,
					Host:            r.Host,
					Path:            r.URL.Path,
					ClientPath:      recordedClientPath(r.Context()),
					Query:           r.URL.RawQuery,
					Status:          status,
					Bytes:           rec.Bytes(),
					Duration:        time.Since(start),
					Client:          addrText(clientaddr.Client(r)),
					Peer:            addrText(clientaddr.Peer(r)),
					RequestID:       RequestIDFrom(r.Context()),
					UpstreamReason:  UpstreamReasonFrom(r.Context()),
					PacingReason:    PacingReasonFrom(r.Context()),
					TraceID:         TraceIDFrom(r.Context()),
					UserAgent:       r.UserAgent(),
					Proto:           r.Proto,
					TLS:             r.TLS != nil,
					ServingListener: respwriter.ServingListener(r.Context()),
				}
				if completed {
					record.CompletedAt = start.Add(record.Duration)
				}
				if id, ok := clientaddr.FromContext(r.Context()); ok {
					record.ClientSource, record.ClientResult = id.Source.String(), id.Result.String()
				}
				_, record.Generation = respwriter.ExchangeRegistryFrom(r.Context())
				record.Upstream = UpstreamAttemptsFrom(r.Context())
				emit := func() {
					record.PacingReason = PacingReasonFrom(r.Context())
					if scope := requestScopeFrom(r.Context()); scope != nil {
						record.DownloadDeliveryRefusal = scope.downloadDeliveryRefusal.Load()
					}
					if attribution, ok := PacingAttributionFrom(r.Context()); ok {
						record.PacingDirection = attribution.Direction
						record.PacingTier = attribution.Tier
						record.PacingPool = attribution.Pool
					}
					record.Traffic = trafficDecisionFrom(r.Context())
					record.TrafficControl, record.TrafficReason = TrafficDecisionLabels(record.Traffic)
					record.RateDecision = rateDecisionFrom(r.Context())
					for i, s := range sinks {
						if held == nil {
							s.Log(record)
							continue
						}
						if _, ok := s.(HeldAccessSink); !ok {
							s.Log(record)
						} else if held[i] != nil {
							s.Log(record)
							held[i]()
						}
					}
				}
				if !respwriter.AfterHTTP1Finalization(r, emit) {
					emit()
				}
			}()
			next.ServeHTTP(rec.Writer(), r)
			completed = true
		})
	}
}

// addrText renders an address for the log, returning "" for an address that
// could not be identified rather than a placeholder that reads like one.
func addrText(addr netip.Addr) string {
	if !addr.IsValid() {
		return ""
	}
	return addr.String()
}
