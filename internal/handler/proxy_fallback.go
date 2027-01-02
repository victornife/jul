// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package handler

import (
	"context"
	"errors"
	"net/http"

	"jul/internal/middleware"
	"jul/internal/upstream"
)

type fallbackHTTPLeaseKey struct{}

type fallbackHTTPLease struct {
	reservation upstream.DispatchReservation
	selected    *upstream.Pool
}

type fallbackHTTPTransport struct {
	primary  *balancingTransport
	fallback *balancingTransport
}

func (t *fallbackHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	lease, ok := ctx.Value(fallbackHTTPLeaseKey{}).(*fallbackHTTPLease)
	if !ok {
		return nil, errors.New("fallback transport requires an HTTP exchange lease")
	}
	admitted, err := lease.reservation.Claim(req)
	if err != nil {
		return nil, fallbackDispatchFailure(ctx, req.URL.Scheme, err, t.primary.dialFailure)
	}
	lease.selected = admitted.Pool
	transport := t.primary
	if admitted.Pool == t.fallback.pool {
		transport = t.fallback
	}
	middleware.EnterHTTPProxyPool(ctx, transport.pool.Name(), admitted.Attempt.Scheme())
	return transport.roundTrip(req, admitted)
}

func fallbackDispatchFailure(ctx context.Context, scheme string, err error, dialFailure func(string)) error {
	var refusal *upstream.DispatchRefusal
	if errors.As(err, &refusal) {
		middleware.EnterHTTPProxyPool(ctx, refusal.Pool.Name(), scheme)
	}
	switch {
	case errors.Is(err, upstream.ErrNoAvailableBackend):
		if dialFailure != nil && ctx.Err() == nil {
			dialFailure(upstream.ClassifyDialError(err))
		}
		middleware.RecordUpstreamNotAttempted(ctx, middleware.UpstreamNotAttemptedNoBackend)
		return &httpProxyFailure{error: err, outcome: middleware.HTTPNoEligibleBackend}
	case errors.Is(err, upstream.ErrOverloaded), errors.Is(err, upstream.ErrRetired), errors.Is(err, upstream.ErrBackendAtCapacity),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		middleware.RecordUpstreamNotAttempted(ctx, middleware.UpstreamNotAttemptedAdmission)
		return &httpProxyFailure{error: err, outcome: middleware.HTTPPoolAdmissionRefused}
	default:
		return err
	}
}
