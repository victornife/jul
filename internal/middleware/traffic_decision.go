// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"context"
	"crypto/sha256"
)

type RateDecisionOwner uint8

const (
	RateOwnerRoute RateDecisionOwner = iota + 1
	RateOwnerGlobal
	RateOwnerPreflight
	rateOwnerAmbiguous
)

// RateDecision is immutable request-local evidence; it never retains a key value.
type RateDecision struct {
	owner   RateDecisionOwner
	routeID string
	rate    int
	burst   int
	keyID   [sha256.Size]byte
	allowed bool
}

func (d *RateDecision) Owner() RateDecisionOwner { return d.owner }
func (d *RateDecision) RouteID() string          { return d.routeID }
func (d *RateDecision) Allowed() bool            { return d.allowed }

// EvidenceBytes conservatively charges the retained, non-wire evidence.
func (d *RateDecision) EvidenceBytes() int {
	if d == nil {
		return 0
	}
	return len(d.routeID) + 64
}

// MatchesRoute checks policy identity, not freshness or request provenance.
func (d *RateDecision) MatchesRoute(routeID string, rate, burst int, key string) bool {
	return d != nil && d.owner == RateOwnerRoute && routeID != "" && d.routeID == routeID &&
		d.rate == rate && d.burst == burst && d.keyID == sha256.Sum256([]byte(key))
}

var ambiguousRateDecision = RateDecision{owner: rateOwnerAmbiguous}

func recordRateDecision(ctx context.Context, d *RateDecision) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.rateDecision != nil {
		if !scope.rateDecision.CompareAndSwap(nil, d) {
			scope.rateDecision.Store(&ambiguousRateDecision)
		}
	}
}

func rateDecisionFrom(ctx context.Context) *RateDecision {
	if scope := requestScopeFrom(ctx); scope != nil && scope.rateDecision != nil {
		return scope.rateDecision.Load()
	}
	return nil
}

type TrafficDecision uint32

const (
	TrafficRateRejected TrafficDecision = 1 << iota
	TrafficQuotaRejected
	TrafficQuotaCapacity
	TrafficQuotaStale
	TrafficAdmissionRate
	TrafficAdmissionCapacity
	TrafficAdmissionStale
)

const TrafficDecisionMask = TrafficRateRejected | TrafficQuotaRejected | TrafficQuotaCapacity | TrafficQuotaStale |
	TrafficAdmissionRate | TrafficAdmissionCapacity | TrafficAdmissionStale

// TrafficDecisionLabels returns the bounded owner category and reason for an
// access record. Multiple conflicting owner decisions stay explicit.
func TrafficDecisionLabels(d TrafficDecision) (string, string) {
	switch d & TrafficDecisionMask {
	case TrafficRateRejected:
		return "rate_limit", "rate"
	case TrafficQuotaRejected:
		return "application_quota", "budget"
	case TrafficQuotaCapacity:
		return "application_quota", "operation_capacity"
	case TrafficQuotaStale:
		return "application_quota", "stale_authorization"
	case TrafficAdmissionRate:
		return "early_admission", "rate"
	case TrafficAdmissionCapacity:
		return "early_admission", "capacity"
	case TrafficAdmissionStale:
		return "early_admission", "stale_authorization"
	case 0:
		return "", ""
	default:
		return "multiple", "conflicting"
	}
}

// RecordTrafficDecision accepts only owner-set categories, never policy keys.
func RecordTrafficDecision(ctx context.Context, decision TrafficDecision) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.traffic != nil {
		scope.traffic.Or(uint32(decision & TrafficDecisionMask))
	}
}

func trafficDecisionFrom(ctx context.Context) TrafficDecision {
	if scope := requestScopeFrom(ctx); scope != nil && scope.traffic != nil {
		return TrafficDecision(scope.traffic.Load())
	}
	return 0
}
