// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import "time"

const fallbackStabilization = 5 * time.Second

type fallbackServing string

const (
	fallbackNeither          fallbackServing = "none"
	fallbackPrimary          fallbackServing = "primary"
	fallbackStandby          fallbackServing = "fallback"
	fallbackStabilizing      fallbackServing = "stabilizing"
	fallbackPrimaryProbe     fallbackServing = "primary_probe"
	fallbackPrimaryEmergency fallbackServing = "emergency_primary"
)

// fallbackRecovery retains only the activation boundary. The pool supplies
// closedSince from its existing eligibility state, under the dispatch fence.
// In particular, a withdrawal and recovery between requests must replace
// closedSince; sampling eligibility on requests alone would miss that flap.
type fallbackRecovery struct {
	activatedAt time.Time
}

func (r *fallbackRecovery) selectGroup(now, closedSince time.Time, primary, standby bool) fallbackServing {
	if r.activatedAt.IsZero() {
		switch {
		case primary:
			return fallbackPrimary
		case standby:
			r.activatedAt = now
			return fallbackStandby
		default:
			return fallbackNeither
		}
	}
	if !primary {
		if standby {
			return fallbackStandby
		}
		return fallbackNeither
	}
	if !closedSince.IsZero() {
		if closedSince.Before(r.activatedAt) {
			closedSince = r.activatedAt
		}
		if now.Sub(closedSince) >= fallbackStabilization {
			r.activatedAt = time.Time{}
			return fallbackPrimary
		}
	}
	if !standby {
		return fallbackPrimaryEmergency
	}
	if closedSince.IsZero() {
		// Half-open probes must be able to close a passive circuit before the
		// full-traffic stabilization interval begins.
		return fallbackPrimaryProbe
	}
	return fallbackStabilizing
}
