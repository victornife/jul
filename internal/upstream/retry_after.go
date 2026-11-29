// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"jul/internal/resilience"
)

// RetryAfterKind classifies an HTTP Retry-After header at the adapter boundary.
type RetryAfterKind uint8

const (
	// RetryAfterAbsent means no Retry-After header was present.
	RetryAfterAbsent RetryAfterKind = iota
	// RetryAfterValid means a well-formed delay-seconds or HTTP-date was parsed
	// within MaxRetryAfterHorizon. Past dates clamp Delay to 0.
	RetryAfterValid
	// RetryAfterMalformed means the header had duplicate lines, invalid syntax,
	// negative values, overflow, or a horizon beyond MaxRetryAfterHorizon;
	// callers fall back to local configured backoff.
	RetryAfterMalformed
)

// RetryAfterHint is the protocol-neutral delay floor extracted from an upstream
// response's Retry-After header.
type RetryAfterHint struct {
	Kind  RetryAfterKind
	Delay time.Duration
}

// ParseRetryAfter parses HTTP Retry-After header field lines (RFC 9110 §10.2.3)
// relative to now.
func ParseRetryAfter(values []string, now time.Time) RetryAfterHint {
	if len(values) == 0 {
		return RetryAfterHint{Kind: RetryAfterAbsent}
	}
	if len(values) > 1 {
		return RetryAfterHint{Kind: RetryAfterMalformed}
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" {
		return RetryAfterHint{Kind: RetryAfterMalformed}
	}
	if isASCIIDigits(raw) {
		secs, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || secs > uint64(resilience.MaxRetryAfterHorizon/time.Second) {
			return RetryAfterHint{Kind: RetryAfterMalformed}
		}
		return RetryAfterHint{
			Kind:  RetryAfterValid,
			Delay: time.Duration(secs) * time.Second,
		}
	}
	parsed, err := http.ParseTime(raw)
	if err != nil {
		return RetryAfterHint{Kind: RetryAfterMalformed}
	}
	delta := parsed.Sub(now)
	if delta <= 0 {
		return RetryAfterHint{Kind: RetryAfterValid, Delay: 0}
	}
	if delta > resilience.MaxRetryAfterHorizon {
		return RetryAfterHint{Kind: RetryAfterMalformed}
	}
	return RetryAfterHint{Kind: RetryAfterValid, Delay: delta}
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// backoffWithHint combines local jittered exponential backoff with an optional
// upstream Retry-After hint as a lower bound.
//
// If an accepted Retry-After hint exceeds the policy ceiling (retryAfterMax,
// defaulting to resilience.DefaultRetryAfterMax) or leaves no room before the
// remaining retry/request deadline, StopRetryAfter is returned so the caller
// suppresses the retry without sleeping beyond the envelope or retrying earlier
// than instructed. Malformed hints fall back to local backoff.
func backoffWithHint(
	n int,
	initial, max, retryAfterMax, remaining time.Duration,
	hint RetryAfterHint,
	jitter func(time.Duration) time.Duration,
) (time.Duration, StopReason) {
	if hint.Kind == RetryAfterValid {
		cap := retryAfterMax
		if cap <= 0 {
			cap = resilience.DefaultRetryAfterMax
		}
		if hint.Delay > cap || hint.Delay >= remaining {
			return 0, StopRetryAfter
		}
	}
	localDelay, ok := backoffFor(n, initial, max, remaining, jitter)
	if !ok {
		return 0, StopDeadline
	}
	if hint.Kind == RetryAfterValid && hint.Delay > localDelay {
		return hint.Delay, StopNone
	}
	return localDelay, StopNone
}
