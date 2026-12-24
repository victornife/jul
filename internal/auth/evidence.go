// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"jul/internal/egress"
	"jul/internal/upstream"
)

const (
	decisionBucketWidth = 10 * time.Second
	decisionBuckets     = 6
	DecisionRetention   = decisionBuckets * decisionBucketWidth
)

type reason uint8

const (
	noDecision reason = iota
	cidrAllowed
	cidrDenied
	credentialAllowed
	cachedKeyAllowed
	credentialMissing
	credentialInvalid
	forwardAmbiguousCredential
	forwardClientUnknown
	forwardRefused
	dependencyResponseError
	dependencyEgressDenied
	dependencyTimeout
	dependencyTransport
	dependencyAdmission
	dependencyNoEligible
	dependencyPolicy
	dependencyCancelled
	dependencyFailed
	jwksAccepted
	jwksKeyUnavailable
	forwardThrottled
	reasonCount
)

var reasonCodes = [reasonCount]string{
	cidrAllowed: "allowed", cidrDenied: "cidr_denied",
	credentialAllowed: "allowed", cachedKeyAllowed: "allowed_cached_key",
	credentialMissing: "credential_missing", credentialInvalid: "credential_invalid",
	forwardAmbiguousCredential: "credential_ambiguous", forwardClientUnknown: "client_address_unattributed",
	forwardRefused: "dependency_refused", dependencyResponseError: "dependency_response_error",
	dependencyEgressDenied: "egress_policy_denied", dependencyTimeout: "dependency_timeout",
	dependencyTransport: "dependency_transport_failure", dependencyAdmission: "dependency_admission_refused",
	dependencyNoEligible: "dependency_no_eligible_backend", dependencyPolicy: "dependency_client_policy",
	dependencyCancelled: "dependency_cancelled", dependencyFailed: "dependency_failure",
	jwksAccepted: "refresh_accepted", jwksKeyUnavailable: "jwks_key_unavailable",
	forwardThrottled: "dependency_throttled",
}

func dependencyFailure(err error) reason {
	var block *egress.BlockError
	var policy authPolicyError
	var netErr net.Error
	var urlErr *url.Error
	switch {
	case errors.As(err, &block) && block.Subsystem == egress.SubsystemAuth:
		return dependencyEgressDenied
	case errors.Is(err, upstream.ErrOverloaded), errors.Is(err, upstream.ErrBackendAtCapacity):
		return dependencyAdmission
	case errors.Is(err, upstream.ErrNoAvailableBackend):
		return dependencyNoEligible
	case errors.As(err, &policy):
		return dependencyPolicy
	case errors.Is(err, context.Canceled), errors.Is(err, upstream.ErrRetired):
		return dependencyCancelled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return dependencyTimeout
	case errors.Is(err, errJWKSResponse):
		return dependencyResponseError
	case errors.As(err, &urlErr) || netErr != nil || errors.Is(err, io.ErrUnexpectedEOF):
		return dependencyTransport
	default:
		return dependencyFailed
	}
}

func credentialFailure(r *http.Request) reason {
	if len(r.Header.Values("Authorization")) == 0 {
		return credentialMissing
	}
	return credentialInvalid
}

type decisionBucket struct {
	epoch  int64
	counts [reasonCount]uint64
}

// DecisionEvidence belongs to a single installed authenticator. It retains
// integer counts only, never any request or dependency identifiers.
type DecisionEvidence struct {
	since   time.Time
	method  string
	cidr    bool
	mu      sync.Mutex
	last    int64 // one plus the last recorded epoch; zero before any decisions
	buckets [decisionBuckets]decisionBucket
}

// DecisionWindow describes the covered bucket interval at the time of read.
type DecisionWindow struct {
	Start, End time.Time
	Expired    bool
	Checks     []DecisionCheck
}

type DecisionCheck struct {
	Stage    string
	Outcomes []DecisionCount
}

type DecisionCount struct {
	Reason string
	Count  uint64
}

func newDecisionEvidence(a *Authenticator) *DecisionEvidence {
	var method string
	switch {
	case a.basic != nil:
		method = "basic"
	case a.jwt != nil:
		method = "jwt"
	case a.forward != nil:
		method = "forward_auth"
	}
	return &DecisionEvidence{since: time.Now(), method: method, cidr: !a.cidr.empty()}
}

func (e *DecisionEvidence) record(cidr, decision, refresh reason) {
	if e == nil || cidr == noDecision && decision == noDecision {
		return
	}
	epoch := int64(time.Since(e.since) / decisionBucketWidth)
	e.mu.Lock()
	if e.last-epoch > decisionBuckets {
		e.mu.Unlock()
		return
	}
	b := &e.buckets[epoch%decisionBuckets]
	if b.epoch != epoch {
		*b = decisionBucket{epoch: epoch}
	}
	e.last = max(e.last, epoch+1)
	for _, r := range [...]reason{cidr, decision, refresh} {
		if r != noDecision && b.counts[r] != ^uint64(0) {
			b.counts[r]++
		}
	}
	e.mu.Unlock()
}

func (e *DecisionEvidence) Read() DecisionWindow {
	e.mu.Lock()
	now := time.Now()
	epoch := int64(now.Sub(e.since) / decisionBucketWidth)
	first := max(0, epoch-decisionBuckets+1)
	w := DecisionWindow{
		Start: e.since.Add(time.Duration(first) * decisionBucketWidth), End: now,
		Expired: e.last > 0 && e.last-1 < first,
	}
	buckets := e.buckets
	e.mu.Unlock()

	var counts [reasonCount]uint64
	for _, b := range &buckets {
		if b.epoch >= first && b.epoch <= epoch {
			for r, n := range b.counts {
				counts[r] += min(n, ^uint64(0)-counts[r])
			}
		}
	}
	add := func(stage string, include func(reason) bool) {
		check := DecisionCheck{Stage: stage, Outcomes: []DecisionCount{}}
		for r := reason(1); r < reasonCount; r++ {
			if counts[r] != 0 && include(r) {
				check.Outcomes = append(check.Outcomes, DecisionCount{Reason: reasonCodes[r], Count: counts[r]})
			}
		}
		w.Checks = append(w.Checks, check)
	}
	if e.cidr {
		add("cidr", func(r reason) bool { return r == cidrAllowed || r == cidrDenied })
	}
	if e.method != "" {
		add(e.method, func(r reason) bool {
			return r >= credentialAllowed && (e.method != "jwt" || r < dependencyResponseError || r == jwksKeyUnavailable)
		})
	}
	if e.method == "jwt" {
		add("jwks_refresh", func(r reason) bool { return r >= dependencyResponseError && r <= jwksAccepted })
	}
	return w
}
