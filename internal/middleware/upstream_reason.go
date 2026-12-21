// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"net/http"
	"sync/atomic"
)

// upstreamReasonKey carries the holder, not the value: the access-log
// middleware installs it on the way in and reads it on the way out, while the
// proxy handler deeper in the chain is the one that knows the reason. A plain
// context value cannot travel back up.
type upstreamReasonHolder struct{ v atomic.Pointer[string] }

func enableUpstreamReason(r *http.Request) *http.Request {
	if scope := requestScopeFrom(r.Context()); scope != nil && scope.upstreamReason == nil {
		scope.upstreamReason = &scope.reasonBuf
		scope.traffic = &scope.trafficBuf
		scope.rateDecision = &scope.rateDecisionBuf
		if scope.attempts == nil {
			scope.attempts = &scope.attemptsBuf
		}
		if scope.clientPath == nil {
			scope.clientPath = &scope.clientPathBuf
		}
		return r
	}
	return r.WithContext(WithUpstreamReason(r.Context()))
}

// WithUpstreamReason returns a context that can carry an upstream failure
// reason and attempt history set by a handler further down the chain.
func WithUpstreamReason(ctx context.Context) context.Context {
	scope := cloneRequestScope(ctx)
	scope.upstreamReason = &scope.reasonBuf
	scope.traffic = &scope.trafficBuf
	scope.rateDecision = &scope.rateDecisionBuf
	scope.attempts = &scope.attemptsBuf
	if scope.clientPath == nil {
		scope.clientPath = &scope.clientPathBuf
	}
	return context.WithValue(ctx, requestScopeKey{}, scope)
}

// SetUpstreamReason records the bounded reason an upstream call failed. It is a
// no-op when the context carries no holder, so a handler used outside the
// access-log chain needs no special case.
//
// The value must come from the closed taxonomy in internal/upstream. This
// package takes a string rather than importing it, keeping the dependency
// pointing one way, and the equality test against the enum lives where both are
// visible.
func SetUpstreamReason(ctx context.Context, reason string) {
	if reason == "" {
		return
	}
	if scope := requestScopeFrom(ctx); scope != nil && scope.upstreamReason != nil {
		scope.upstreamReason.v.Store(&reason)
	}
}

// UpstreamReasonFrom returns the reason recorded for this request, or "".
func UpstreamReasonFrom(ctx context.Context) string {
	scope := requestScopeFrom(ctx)
	if scope == nil || scope.upstreamReason == nil {
		return ""
	}
	if v := scope.upstreamReason.v.Load(); v != nil {
		return *v
	}
	return ""
}

// SetPacingReason records a bounded pacing refusal or termination reason.
func SetPacingReason(ctx context.Context, reason string) {
	if !ValidPacingReason(reason) {
		return
	}
	if scope := requestScopeFrom(ctx); scope != nil && scope.pacingReason != nil {
		scope.pacingReason.v.Store(&reason)
	}
}

// ValidPacingReason reports whether reason belongs to the bounded taxonomy.
func ValidPacingReason(reason string) bool {
	switch reason {
	case "download_admission_timeout", "download_admission_queue_full", "download_admission_unavailable",
		"download_transition", "download_unavailable", "download_unsupported_request",
		"download_unsupported_route", "download_unsupported_deadline", "download_stream_failure", "download_canceled",
		"download_wait_timeout", "download_write_timeout",
		"upload_admission_timeout", "upload_admission_queue_full", "upload_admission_unavailable",
		"upload_transition", "upload_unavailable", "upload_unsupported_request", "upload_unsupported_deadline",
		"upload_read_stall_timeout", "upload_max_duration", "upload_read_timeout", "upload_canceled":
		return true
	}
	return false
}

// PacingReasonFrom returns the pacing reason recorded for this request, or "".
func PacingReasonFrom(ctx context.Context) string {
	if scope := requestScopeFrom(ctx); scope != nil && scope.pacingReason != nil {
		if reason := scope.pacingReason.v.Load(); reason != nil {
			return *reason
		}
	}
	return ""
}
