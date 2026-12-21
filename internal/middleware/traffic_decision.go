// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import "context"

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
