// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"testing"
	"time"
)

func TestFallbackRecoveryResetsAfterUnobservedFlap(t *testing.T) {
	start := time.Unix(10_000, 0)
	recovered := start.Add(time.Second)
	flapped := recovered.Add(4 * time.Second)
	var state fallbackRecovery
	steps := []struct {
		name    string
		now     time.Time
		closed  time.Time
		primary bool
		standby bool
		want    fallbackServing
	}{
		{"normal primary", start, start, true, true, fallbackPrimary},
		{"last primary lost", start, time.Time{}, false, true, fallbackStandby},
		{"first recovery", recovered, recovered, true, true, fallbackStabilizing},
		{"previous stabilization deadline", recovered.Add(5 * time.Second), flapped, true, true, fallbackStabilizing},
		{"fallback lost during stabilization", flapped.Add(2 * time.Second), flapped, true, false, fallbackPrimaryEmergency},
		{"fallback restored without clearing guard", flapped.Add(3 * time.Second), flapped, true, true, fallbackStabilizing},
		{"just before deadline", flapped.Add(5*time.Second - time.Nanosecond), flapped, true, true, fallbackStabilizing},
		{"stable recovery", flapped.Add(5 * time.Second), flapped, true, true, fallbackPrimary},
		{"new outage", flapped.Add(6 * time.Second), time.Time{}, false, true, fallbackStandby},
		{"fresh stabilization", flapped.Add(7 * time.Second), flapped.Add(7 * time.Second), true, true, fallbackStabilizing},
	}
	for _, step := range steps {
		if got := state.selectGroup(step.now, step.closed, step.primary, step.standby); got != step.want {
			t.Fatalf("%s: serving group = %v, want %v", step.name, got, step.want)
		}
	}
}

func TestFallbackRecoveryAllowsBoundedProbePath(t *testing.T) {
	start := time.Unix(10_000, 0)
	var state fallbackRecovery
	if got := state.selectGroup(start, time.Time{}, false, false); got != fallbackNeither {
		t.Fatalf("before activation, both pools down: got %v", got)
	}
	if got := state.selectGroup(start, start, true, true); got != fallbackPrimary {
		t.Fatalf("a both-down sample without an available fallback must not arm stabilization: got %v", got)
	}
	state.selectGroup(start, time.Time{}, false, true)
	if got := state.selectGroup(start.Add(time.Second), time.Time{}, true, true); got != fallbackPrimaryProbe {
		t.Fatalf("half-open primary needs a path to serve a circuit probe: got %v", got)
	}
	if got := state.selectGroup(start.Add(2*time.Second), time.Time{}, false, true); got != fallbackStandby {
		t.Fatalf("exhausted probe slots must not be treated as eligibility: got %v", got)
	}
	if got := state.selectGroup(start.Add(3*time.Second), time.Time{}, false, false); got != fallbackNeither {
		t.Fatalf("both pools down after activation: got %v", got)
	}
	if got := state.selectGroup(start.Add(4*time.Second), start.Add(4*time.Second), true, true); got != fallbackStabilizing {
		t.Fatalf("completed probe starts stabilization, not instant failback: got %v", got)
	}
}
