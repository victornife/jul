// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import "testing"

func TestTrafficDecisionLabelsAreBounded(t *testing.T) {
	for _, tc := range []struct {
		decision TrafficDecision
		control  string
		reason   string
	}{
		{TrafficRateRejected, "rate_limit", "rate"},
		{TrafficQuotaRejected, "application_quota", "budget"},
		{TrafficQuotaCapacity, "application_quota", "operation_capacity"},
		{TrafficAdmissionStale, "early_admission", "stale_authorization"},
		{TrafficQuotaRejected | TrafficAdmissionRate, "multiple", "conflicting"},
		{0, "", ""},
	} {
		control, reason := TrafficDecisionLabels(tc.decision)
		if control != tc.control || reason != tc.reason {
			t.Errorf("TrafficDecisionLabels(%b) = %q,%q; want %q,%q",
				tc.decision, control, reason, tc.control, tc.reason)
		}
	}
}
