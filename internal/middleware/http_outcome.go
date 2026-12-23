// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
)

// HTTPOutcome describes an owner-observed outcome of a completed exchange.
// Zero means there is no owner evidence, not that the exchange succeeded.
type HTTPOutcome uint8

const (
	HTTPOutcomeUnknown HTTPOutcome = iota
	HTTPAdmissionRefused
	HTTPPoolAdmissionRefused
	HTTPNoEligibleBackend
	HTTPUpstreamConnectionFailed
	HTTPUpstreamTimeout
	HTTPRelayedBackend5xx
	HTTPOutcomeCount
)

type HTTPObservation struct {
	Pool, Scheme string
	outcome      HTTPOutcome
	status       int
}

func WithHTTPObservation(r *http.Request) (*http.Request, *HTTPObservation) {
	ctx := r.Context()
	if scope := requestScopeFrom(ctx); scope != nil && scope.httpObservation == nil {
		scope.httpObservation = &scope.httpObservationBuf
		return r, scope.httpObservation
	}
	scope := cloneRequestScope(ctx)
	scope.httpObservation = &scope.httpObservationBuf
	return r.WithContext(context.WithValue(ctx, requestScopeKey{}, scope)), scope.httpObservation
}

func CollectsHTTPObservation(ctx context.Context) bool {
	scope := requestScopeFrom(ctx)
	return scope != nil && scope.httpObservation != nil
}

func EnterHTTPProxyPool(ctx context.Context, pool, scheme string) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.httpObservation != nil {
		*scope.httpObservation = HTTPObservation{Pool: pool, Scheme: scheme}
	}
}

func RecordHTTPOutcome(ctx context.Context, outcome HTTPOutcome, status int) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.httpObservation != nil {
		scope.httpObservation.outcome = outcome
		scope.httpObservation.status = status
	}
}

func (o *HTTPObservation) Outcome(finalStatus int) HTTPOutcome {
	if o.status != finalStatus || o.outcome >= HTTPOutcomeCount {
		return HTTPOutcomeUnknown
	}
	return o.outcome
}
