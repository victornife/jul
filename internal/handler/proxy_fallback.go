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
		return nil, fallbackDispatchFailure(ctx, err)
	}
	lease.selected = admitted.Pool
	transport := t.primary
	if admitted.Pool == t.fallback.pool {
		transport = t.fallback
	}
	middleware.EnterHTTPProxyPool(ctx, transport.pool.Name(), admitted.Attempt.Scheme())
	return transport.roundTrip(req, admitted)
}

func fallbackDispatchFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, upstream.ErrNoAvailableBackend):
		middleware.RecordUpstreamNotAttempted(ctx, middleware.UpstreamNotAttemptedNoBackend)
		return &httpProxyFailure{error: err, outcome: middleware.HTTPNoEligibleBackend}
	case errors.Is(err, upstream.ErrOverloaded), errors.Is(err, upstream.ErrRetired), errors.Is(err, context.DeadlineExceeded):
		middleware.RecordUpstreamNotAttempted(ctx, middleware.UpstreamNotAttemptedAdmission)
		return &httpProxyFailure{error: err, outcome: middleware.HTTPPoolAdmissionRefused}
	default:
		return err
	}
}
