// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
	"sync"
)

// MaxRecordedAttempts bounds the upstream attempts one access record retains.
// Later attempts are counted in UpstreamAttempts.Total but not described, so a
// record never grows with a retry policy.
const MaxRecordedAttempts = 4

// AttemptOutcomeResponse marks an attempt that received an upstream HTTP
// response. Every other outcome is a reason from internal/upstream.
const AttemptOutcomeResponse = "response"

const (
	UpstreamNotAttemptedAdmission = "admission_rejected"
	UpstreamNotAttemptedNoBackend = "no_eligible_backend"
)

// UpstreamAttempt is one backend attempt as the proxy observed it. Backend is
// the bounded label the proxy uses for the attempt (host:port, or an opaque
// unix:<hash>); Status is set only for a response outcome.
type UpstreamAttempt struct {
	Backend    string
	Outcome    string
	Status     int
	TLSFailure string
}

// UpstreamAttempts is the bounded, ordered attempt history of one request and
// the backend whose response Jul relayed, if any. Responder is set only when
// an upstream produced the response; a Jul-generated error leaves it empty.
type UpstreamAttempts struct {
	List           [MaxRecordedAttempts]UpstreamAttempt
	N              int
	Total          int
	Responder      string
	RouteID        string
	Route          ServingRouteCoordinates
	NotAttempted   string
	GRPC           GRPCRequestOutcome
	Plugin         PluginInvocationOutcome
	CacheExchange  uint64
	WAFEventID     string
	responseStatus uint16
	responsePool   string
	responseScheme string
	cacheAmbiguous bool
	wafAmbiguous   bool
}

// RecordCacheExchange binds a cache owner's private serial to this request.
func RecordCacheExchange(ctx context.Context, serial uint64) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil && serial != 0 {
		h := scope.attempts
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.v.cacheAmbiguous || h.v.CacheExchange != 0 && h.v.CacheExchange != serial {
			h.v.CacheExchange, h.v.cacheAmbiguous = 0, true
			return
		}
		h.v.CacheExchange = serial
	}
}

// RecordWAFEvent associates an event retained by the local WAF owner. Never
// recover this association from a request or response header.
func RecordWAFEvent(ctx context.Context, id string) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil && id != "" {
		h := scope.attempts
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.v.wafAmbiguous || h.v.WAFEventID != "" && h.v.WAFEventID != id {
			h.v.WAFEventID, h.v.wafAmbiguous = "", true
			return
		}
		h.v.WAFEventID = id
	}
}

// PluginInvocationOutcome identifies a failed call without retaining guest errors.
type PluginInvocationOutcome struct {
	Plugin, Digest, ABI, Phase, Outcome string
}

func (p PluginInvocationOutcome) EvidenceBytes() int {
	return len(p.Plugin) + len(p.Digest) + len(p.ABI) + len(p.Phase) + len(p.Outcome)
}

// GRPCRequestOutcome records protocol evidence without retaining messages or metadata.
type GRPCRequestOutcome struct {
	Mode       string
	Outcome    string
	RPC        string
	Descriptor string
	Status     string
	Backend    string
}

// Recorded returns the attempts retained in order.
func (a *UpstreamAttempts) Recorded() []UpstreamAttempt { return a.List[:a.N] }

// Truncated reports whether attempts happened that the record does not describe.
func (a *UpstreamAttempts) Truncated() bool { return a.Total > a.N }

// upstreamAttemptsHolder keeps the attempt list and responder consistent when
// multiple request paths share the scope.
type upstreamAttemptsHolder struct {
	mu sync.Mutex
	v  UpstreamAttempts
}

// EnableUpstreamResponseObservation lets a native handler correlate a proxy
// response for an opt-in exchange even when the access log is disabled.
func EnableUpstreamResponseObservation(r *http.Request) *http.Request {
	if scope := requestScopeFrom(r.Context()); scope != nil && scope.attempts != nil {
		return r
	}
	return enableUpstreamReason(r)
}

// ObservedHTTPUpstreamResponse returns the native responder and status, not values inferred
// from headers. Cache hits and locally generated responses lack a responder.
func ObservedHTTPUpstreamResponse(ctx context.Context) (backend, pool, scheme string, status int) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil {
		h := scope.attempts
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.v.NotAttempted == "" && h.v.responseStatus != 0 {
			return h.v.Responder, h.v.responsePool, h.v.responseScheme, int(h.v.responseStatus)
		}
	}
	return "", "", "", 0
}

func (h *upstreamAttemptsHolder) snapshot() UpstreamAttempts {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.v
}

// CarryUpstreamAttempts shares upstream observations with a detached context
// used for synchronous work on behalf of the same request.
func CarryUpstreamAttempts(ctx, src context.Context) context.Context {
	parent := requestScopeFrom(src)
	if parent == nil || parent.attempts == nil && parent.httpObservation == nil {
		return ctx
	}
	scope := cloneRequestScope(ctx)
	scope.attempts = parent.attempts
	scope.httpObservation = parent.httpObservation
	return context.WithValue(ctx, requestScopeKey{}, scope)
}

// RecordUpstreamAttempt appends one attempt to the request's history. It is a
// no-op without an access-log scope or without a backend label, so an attempt
// that never reached a backend is not described as one.
func RecordUpstreamAttempt(ctx context.Context, backend, outcome string, status int) {
	recordUpstreamAttempt(ctx, UpstreamAttempt{Backend: backend, Outcome: outcome, Status: status})
}

// RecordUpstreamFailure records a transport reason and any bounded TLS category.
func RecordUpstreamFailure(ctx context.Context, backend, outcome, tlsFailure string) {
	recordUpstreamAttempt(ctx, UpstreamAttempt{Backend: backend, Outcome: outcome, TLSFailure: tlsFailure})
}

func recordUpstreamAttempt(ctx context.Context, attempt UpstreamAttempt) {
	if attempt.Backend == "" || attempt.Outcome == "" {
		return
	}
	scope := requestScopeFrom(ctx)
	if scope == nil || scope.attempts == nil {
		return
	}
	h := scope.attempts
	h.mu.Lock()
	h.v.Total++
	h.v.NotAttempted = ""
	if h.v.N < MaxRecordedAttempts {
		if attempt.Outcome != AttemptOutcomeResponse {
			attempt.Status = 0
		}
		h.v.List[h.v.N] = attempt
		h.v.N++
	}
	h.mu.Unlock()
}

// RecordUpstreamNotAttempted records an explicit pre-connection refusal.
func RecordUpstreamNotAttempted(ctx context.Context, reason string) {
	if reason != UpstreamNotAttemptedAdmission && reason != UpstreamNotAttemptedNoBackend {
		return
	}
	scope := requestScopeFrom(ctx)
	if scope == nil || scope.attempts == nil {
		return
	}
	h := scope.attempts
	h.mu.Lock()
	if h.v.Total == 0 {
		h.v.NotAttempted = reason
	}
	h.mu.Unlock()
}

// SetUpstreamResponder records the backend whose response Jul relayed.
func SetUpstreamResponder(ctx context.Context, backend string) {
	setUpstreamResponder(ctx, backend, "", "", 0)
}

// SetHTTPUpstreamResponder records the concrete responder and its wire status
// before any later response handler can change the status.
func SetHTTPUpstreamResponder(ctx context.Context, backend, pool, scheme string, status int) {
	setUpstreamResponder(ctx, backend, pool, scheme, uint16(status))
}

func setUpstreamResponder(ctx context.Context, backend, pool, scheme string, status uint16) {
	if backend == "" {
		return
	}
	scope := requestScopeFrom(ctx)
	if scope == nil || scope.attempts == nil {
		return
	}
	scope.attempts.mu.Lock()
	scope.attempts.v.Responder = backend
	scope.attempts.v.responseStatus = status
	scope.attempts.v.responsePool = pool
	scope.attempts.v.responseScheme = scheme
	scope.attempts.mu.Unlock()
}

// ClearUpstreamResponder removes a response candidate that Jul did not relay.
func ClearUpstreamResponder(ctx context.Context) {
	RecordHTTPOutcome(ctx, HTTPOutcomeUnknown, 0)
	scope := requestScopeFrom(ctx)
	if scope == nil || scope.attempts == nil {
		return
	}

	scope.attempts.mu.Lock()
	scope.attempts.v.Responder = ""
	scope.attempts.v.responseStatus = 0
	scope.attempts.v.responsePool = ""
	scope.attempts.v.responseScheme = ""
	scope.attempts.mu.Unlock()
}

// ServingRouteCoordinates identify a route within its recorded serving generation.
type ServingRouteCoordinates struct {
	ServerIndex, LocationIndex int
	Recorded                   bool
}

// RecordServingRoute retains the router's selected route for the log tail.
func RecordServingRoute(ctx context.Context, id string, serverIndex, locationIndex int) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil {
		scope.attempts.mu.Lock()
		scope.attempts.v.RouteID = id
		scope.attempts.v.Route = ServingRouteCoordinates{ServerIndex: serverIndex, LocationIndex: locationIndex, Recorded: true}
		scope.attempts.mu.Unlock()
	}
}

func RecordGRPCOutcome(ctx context.Context, outcome GRPCRequestOutcome) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil {
		scope.attempts.mu.Lock()
		scope.attempts.v.GRPC = outcome
		scope.attempts.mu.Unlock()
	}
}

func RecordPluginInvocationOutcome(ctx context.Context, outcome PluginInvocationOutcome) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil {
		scope.attempts.mu.Lock()
		if scope.attempts.v.Plugin.Outcome == "" {
			scope.attempts.v.Plugin = outcome
		}
		scope.attempts.mu.Unlock()
	}
}

// UpstreamAttemptsFrom returns a copy of the request's attempt history.
func UpstreamAttemptsFrom(ctx context.Context) UpstreamAttempts {
	if scope := requestScopeFrom(ctx); scope != nil && scope.attempts != nil {
		return scope.attempts.snapshot()
	}
	return UpstreamAttempts{}
}
