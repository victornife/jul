// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package quota

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func testPolicy() Policy {
	return Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public":  {Shared: Limit{Rate: 4, Burst: 4}, PerCaller: Limit{Rate: 1, Burst: 1}},
			"private": {Shared: Limit{Rate: 6, Burst: 6}, PerCaller: Limit{Rate: 2, Burst: 2}},
		},
	}
}

func testCoordinator(t *testing.T, policy Policy, maxCallers int, now *time.Time) *Coordinator {
	t.Helper()
	c, err := NewCoordinator(policy, maxCallers)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return *now }
	return c
}

func admit(t *testing.T, c *Coordinator, class, caller string) Decision {
	t.Helper()
	decision, err := c.Admit(class, caller)
	if err != nil {
		t.Fatal(err)
	}
	return decision
}

func TestPolicyValidation(t *testing.T) {
	tests := []struct {
		name       string
		policy     Policy
		maxCallers int
	}{
		{"valid", testPolicy(), 2},
		{"missing application rate", Policy{Application: Limit{Burst: 1}}, 2},
		{"zero caller capacity", testPolicy(), 0},
		{"no classes", Policy{Application: Limit{Rate: 1, Burst: 1}}, 2},
		{"empty class name", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"": {}}}, 2},
		{"invalid shared", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"x": {}}}, 2},
		{"invalid caller", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"rate too large", Policy{Application: Limit{Rate: maxRateOrBurst + 1, Burst: 1}}, 2},
		{"burst too large", Policy{Application: Limit{Rate: 1, Burst: maxRateOrBurst + 1}}, 2},
		{"rate oversubscribed", Policy{Application: Limit{Rate: 1, Burst: 3}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 2, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"burst oversubscribed", Policy{Application: Limit{Rate: 3, Burst: 1}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 1, Burst: 2}, PerCaller: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"empty operation name", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}, Operations: map[string]Operation{"": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"invalid operation shared", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}, Operations: map[string]Operation{"op": {PerCaller: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"invalid operation caller", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"x": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}, Operations: map[string]Operation{"op": {Shared: Limit{Rate: 1, Burst: 1}}}}, 2},
		{"too many active states", Policy{Application: Limit{Rate: 1, Burst: 1}, Classes: map[string]Class{"a": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}, "b": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}, Operations: map[string]Operation{"op": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}}}}, maxCallerSlots},
		{"caller state registry bound", testPolicy(), maxCallerSlots},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewCoordinator(tt.policy, tt.maxCallers)
			if (err == nil) != (tt.name == "valid") {
				t.Fatalf("NewCoordinator error = %v", err)
			}
		})
	}
}

func TestOperationCapacityConfigurationBounds(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Policy)
	}{
		{
			name: "negative shared capacity",
			edit: func(policy *Policy) {
				policy.Operations["export"] = Operation{
					Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1},
					MaxInFlight: -1,
				}
			},
		},
		{
			name: "per-caller exceeds shared capacity",
			edit: func(policy *Policy) {
				policy.Operations["export"] = Operation{
					Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1},
					MaxInFlight: 1, MaxInFlightPerCaller: 2,
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := testPolicy()
			policy.Operations = make(map[string]Operation)
			tt.edit(&policy)
			if _, err := NewCoordinator(policy, 10); err == nil {
				t.Fatal("invalid operation capacity was accepted")
			}
		})
	}
}

func TestShareOperationCapacityFromHandlesMissingAndRetiredStates(t *testing.T) {
	now := time.Unix(100, 0)
	policy := testPolicy()
	policy.Operations = map[string]Operation{
		"export": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}},
	}
	active := testCoordinator(t, policy, 10, &now)
	empty := testCoordinator(t, testPolicy(), 10, &now)
	if err := active.ShareOperationCapacityFrom(nil); err == nil {
		t.Fatal("nil peer coordinator was accepted")
	}
	var unavailable *Coordinator
	if err := unavailable.ShareOperationCapacityFrom(active); err == nil {
		t.Fatal("nil receiver coordinator was accepted")
	}
	if err := active.ShareOperationCapacityFrom(active); err != nil {
		t.Fatalf("self-sharing failed: %v", err)
	}
	if err := active.ShareOperationCapacityFrom(empty); err == nil {
		t.Fatal("missing active operation was accepted")
	}

	retiredPeer := testCoordinator(t, testPolicy(), 10, &now)
	retiredSlots := &operationSlots{callers: make(map[[sha256.Size]byte]int)}
	retiredPeer.retiredOperations["export"] = &classState{slots: retiredSlots}
	if err := active.ShareOperationCapacityFrom(retiredPeer); err != nil {
		t.Fatalf("active operation did not match retired peer operation: %v", err)
	}
	if got := retiredPeer.retiredOperations["export"].slots; got != active.operations["export"].slots {
		t.Fatal("active operation did not share the retired peer slot counter")
	}

	retiredOnly := testCoordinator(t, testPolicy(), 10, &now)
	retiredOnly.retiredOperations["removed"] = &classState{
		slots: &operationSlots{callers: make(map[[sha256.Size]byte]int)},
	}
	if err := retiredOnly.ShareOperationCapacityFrom(empty); err != nil {
		t.Fatalf("unpaired retired operation should be ignored: %v", err)
	}
}

func TestClassStateFullyRefilledRequiresAllBudgetsAndSlotsIdle(t *testing.T) {
	now := time.Now()
	limit := Limit{Rate: 1, Burst: 1}
	state := &classState{
		shared:  newLimiter(limit),
		callers: make(map[[sha256.Size]byte]*callerState),
	}
	if !state.fullyRefilled(now) {
		t.Fatal("empty class state should be fully refilled")
	}
	state.active = 1
	if state.fullyRefilled(now) {
		t.Fatal("active class was considered reclaimable")
	}
	state.active = 0
	state.slots = &operationSlots{active: 1, callers: make(map[[sha256.Size]byte]int)}
	if state.fullyRefilled(now) {
		t.Fatal("active operation slot was considered reclaimable")
	}
	state.slots.active = 0
	state.shared.AllowN(now, 1)
	if state.fullyRefilled(now) {
		t.Fatal("depleted shared budget was considered reclaimable")
	}
	state.shared = newLimiter(limit)
	key := sha256.Sum256([]byte("alice"))
	caller := &callerState{key: key, limiter: newLimiter(limit)}
	state.callers[key] = caller
	caller.active = 1
	if state.fullyRefilled(now) {
		t.Fatal("active caller was considered reclaimable")
	}
	caller.active = 0
	caller.limiter.AllowN(now, 1)
	if state.fullyRefilled(now) {
		t.Fatal("depleted caller budget was considered reclaimable")
	}
}

func TestCallerCapacityDecisionObserveTrackingEdges(t *testing.T) {
	key := sha256.Sum256([]byte("alice"))
	if got := callerCapacityDecision(nil, key, true, func(func()) {}); got.Reason != ReasonCallerCapacity {
		t.Fatalf("nil class state decision = %+v", got)
	}
	state := &classState{
		slots: &operationSlots{callers: make(map[[sha256.Size]byte]int), maxInFlight: 1, active: 1},
	}
	if got := callerCapacityDecision(state, key, true, func(func()) {}); got.Reason != ReasonOperationCapacity {
		t.Fatalf("operation capacity decision = %+v", got)
	}
	state.slots.active = 0
	state.slots.maxInFlight = 0
	if got := callerCapacityDecision(state, key, false, func(func()) {}); got.Reason != ReasonCallerCapacity {
		t.Fatalf("enforcement capacity decision = %+v", got)
	}
	if got := callerCapacityDecision(state, key, true, nil); got.Reason != ReasonCallerCapacity {
		t.Fatalf("missing observe hold decision = %+v", got)
	}
	var release func()
	if got := callerCapacityDecision(state, key, true, func(done func()) { release = done }); got.Reason != ReasonCallerCapacity {
		t.Fatalf("observe caller-capacity decision = %+v", got)
	}
	if release == nil || state.active != 1 || state.slots.active != 1 || state.slots.untracked != 1 {
		t.Fatalf("observe work was not tracked: release=%v state=%+v slots=%+v", release != nil, state, state.slots)
	}
	release()
	release()
	if state.active != 0 || state.slots.active != 0 || state.slots.untracked != 0 {
		t.Fatalf("observe work was not released exactly once: state=%+v slots=%+v", state, state.slots)
	}
}

func TestAuthorizationVersionFencesAdmissions(t *testing.T) {
	now := time.Unix(100, 0)
	policy := testPolicy()
	policy.Operations = map[string]Operation{
		"export": {Shared: Limit{Rate: 2, Burst: 2}, PerCaller: Limit{Rate: 1, Burst: 1}},
	}
	c := testCoordinator(t, policy, 10, &now)
	initial := c.AuthorizationVersion()
	if got, err := c.AdmitForAuthorizationVersion("public", "alice", initial); err != nil || !got.Allowed {
		t.Fatalf("current version admission = %+v, %v", got, err)
	}
	if got, err := c.AdmitOperationForAuthorizationVersion("private", "export", "alice", initial); err != nil || !got.Allowed {
		t.Fatalf("current operation admission = %+v, %v", got, err)
	}
	if got, err := c.AdmitForAuthorizationVersion("public", "bob", initial-1); err != nil ||
		got.Allowed || got.Reason != ReasonStaleAuthorization {
		t.Fatalf("stale authorization admission = %+v, %v", got, err)
	}

	next, err := c.AdvanceAuthorization()
	if err != nil || next != initial+1 {
		t.Fatalf("advance authorization = %d, %v; want %d", next, err, initial+1)
	}
	if got, err := c.AdmitForAuthorizationVersion("public", "bob", next); err != nil || !got.Allowed {
		t.Fatalf("admission at advanced version = %+v, %v", got, err)
	}

	c.authorizationVersion.Store(^uint64(0))
	if _, err := c.AdvanceAuthorization(); err == nil || !strings.Contains(err.Error(), "version exhausted") {
		t.Fatalf("advance exhausted version error = %v", err)
	}
	if _, err := c.Reconfigure(policy, 10, true); err == nil || !strings.Contains(err.Error(), "version exhausted") {
		t.Fatalf("reconfigure exhausted version error = %v", err)
	}
}

func TestReconfigureChecksAndRestoresRetiredClassAndOperationState(t *testing.T) {
	now := time.Unix(100, 0)
	policy := testPolicy()
	policy.Operations = map[string]Operation{
		"export": {Shared: Limit{Rate: 2, Burst: 2}, PerCaller: Limit{Rate: 1, Burst: 1}},
	}
	c := testCoordinator(t, policy, 10, &now)
	if got, err := c.AdmitOperation("private", "export", "alice"); err != nil || !got.Allowed {
		t.Fatalf("initial operation admission = %+v, %v", got, err)
	}
	privateState := c.classes["private"]
	operationState := c.operations["export"]
	version := c.AuthorizationVersion()

	reduced := Policy{
		Application: policy.Application,
		Classes:     map[string]Class{"public": policy.Classes["public"]},
	}
	if err := c.CheckReconfigure(reduced, 10); err != nil {
		t.Fatalf("check reduced policy: %v", err)
	}
	if c.classes["private"] != privateState || c.operations["export"] != operationState ||
		c.AuthorizationVersion() != version {
		t.Fatal("CheckReconfigure mutated active state")
	}
	if got, err := c.Reconfigure(reduced, 10, true); err != nil || got != version+1 {
		t.Fatalf("remove class and operation = %d, %v", got, err)
	}
	if c.retiredClasses["private"] != privateState || c.retiredOperations["export"] != operationState {
		t.Fatal("depleted class or operation state was not retained")
	}
	if full, wait := c.RefillStatus(); full || wait <= 0 {
		t.Fatalf("depleted coordinator refill status = %v, %s", full, wait)
	}

	if _, err := c.Reconfigure(policy, 10, true); err != nil {
		t.Fatalf("restore retired class and operation: %v", err)
	}
	if c.classes["private"] != privateState || c.operations["export"] != operationState {
		t.Fatal("restoring a policy replaced its depleted class or operation state")
	}
	if _, ok := c.retiredClasses["private"]; ok {
		t.Fatal("restored class remains retired")
	}
	if _, ok := c.retiredOperations["export"]; ok {
		t.Fatal("restored operation remains retired")
	}

	now = now.Add(time.Second)
	if full, wait := c.RefillStatus(); !full || wait != 0 {
		t.Fatalf("refilled coordinator status = %v, %s", full, wait)
	}
}

func TestDeniedCallerDoesNotSpendSharedBudgets(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 20, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("first request denied")
	}
	if got := admit(t, c, "public", "alice"); got.Allowed || got.Reason != ReasonCaller || got.RetryAfter != time.Second {
		t.Fatalf("exhausted caller decision = %+v", got)
	}
	for _, caller := range []string{"bob", "carol", "david"} {
		if got := admit(t, c, "public", caller); !got.Allowed {
			t.Fatalf("%s denied after another caller was rejected: %+v", caller, got)
		}
	}
	if got := admit(t, c, "public", "eve"); got.Allowed || got.Reason != ReasonClass || got.RetryAfter != 250*time.Millisecond {
		t.Fatalf("exhausted class decision = %+v", got)
	}
	for i := 0; i < 6; i++ {
		if got := admit(t, c, "private", fmt.Sprint(i)); !got.Allowed {
			t.Fatalf("protected class denied after public refusals: %+v", got)
		}
	}
}

func TestOperationDenialDoesNotSpendOtherBudgets(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public":  {Shared: Limit{Rate: 5, Burst: 5}, PerCaller: Limit{Rate: 5, Burst: 5}},
			"trusted": {Shared: Limit{Rate: 5, Burst: 5}, PerCaller: Limit{Rate: 5, Burst: 5}},
		},
		Operations: map[string]Operation{
			"export": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}},
		},
	}
	c := testCoordinator(t, policy, 10, &now)
	if got, err := c.AdmitOperation("public", "export", "alice"); err != nil || !got.Allowed {
		t.Fatalf("first operation admission = %+v, %v", got, err)
	}
	if got, err := c.AdmitOperation("trusted", "export", "bob"); err != nil || got.Allowed || got.Reason != ReasonOperation {
		t.Fatalf("shared operation ceiling = %+v, %v", got, err)
	}
	if got := admit(t, c, "trusted", "bob"); !got.Allowed {
		t.Fatalf("operation denial spent application/class/caller budgets: %+v", got)
	}
	if got, err := c.AdmitOperation("trusted", "unknown", "carol"); err == nil || got.Allowed {
		t.Fatalf("unknown operation did not fail explicitly: %+v, %v", got, err)
	}
}

func TestOperationInFlightCapacityIsSharedAndLeaseReleaseIsIdempotent(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
		},
	}
	policy.Operations = map[string]Operation{
		"export": {
			Shared:               Limit{Rate: 10, Burst: 10},
			PerCaller:            Limit{Rate: 10, Burst: 10},
			MaxInFlight:          2,
			MaxInFlightPerCaller: 1,
		},
	}
	c := testCoordinator(t, policy, 10, &now)
	version := c.AuthorizationVersion()

	first, releaseFirst, err := c.AdmitOperationAndAcquireForScope("public", "export", "alice", version, nil, false)
	if err != nil || !first.Allowed || releaseFirst == nil {
		t.Fatalf("first leased admission = %+v, release=%v, err=%v", first, releaseFirst != nil, err)
	}
	snapshot := []float64{
		c.application.TokensAt(now),
		c.classes["public"].shared.TokensAt(now),
		c.classes["public"].callers[sha256.Sum256([]byte("alice"))].limiter.TokensAt(now),
		c.operations["export"].shared.TokensAt(now),
		c.operations["export"].callers[sha256.Sum256([]byte("alice"))].limiter.TokensAt(now),
	}

	perCaller, release, err := c.AdmitOperationAndAcquireForScope("public", "export", "alice", version, nil, false)
	if err != nil || perCaller.Allowed || perCaller.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("per-caller saturation = %+v, release=%v, err=%v", perCaller, release != nil, err)
	}
	for i, limiter := range []*rate.Limiter{
		c.application,
		c.classes["public"].shared,
		c.classes["public"].callers[sha256.Sum256([]byte("alice"))].limiter,
		c.operations["export"].shared,
		c.operations["export"].callers[sha256.Sum256([]byte("alice"))].limiter,
	} {
		if got := limiter.TokensAt(now); got != snapshot[i] {
			t.Fatalf("capacity rejection changed budget %d from %v to %v tokens", i, snapshot[i], got)
		}
	}

	second, releaseSecond, err := c.AdmitOperationAndAcquireForScope("public", "export", "bob", version, nil, false)
	if err != nil || !second.Allowed || releaseSecond == nil {
		t.Fatalf("second caller admission = %+v, release=%v, err=%v", second, releaseSecond != nil, err)
	}
	global, release, err := c.AdmitOperationAndAcquireForScope("public", "export", "carol", version, nil, false)
	if err != nil || global.Allowed || global.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("shared saturation = %+v, release=%v, err=%v", global, release != nil, err)
	}

	releaseFirst()
	releaseFirst()
	third, releaseThird, err := c.AdmitOperationAndAcquireForScope("public", "export", "alice", version, nil, false)
	if err != nil || !third.Allowed || releaseThird == nil {
		t.Fatalf("capacity after idempotent release = %+v, release=%v, err=%v", third, releaseThird != nil, err)
	}
	releaseSecond()
	releaseThird()
}

func TestOperationCapacityIsSharedBetweenPolicyModes(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
		},
		Operations: map[string]Operation{
			"export": {
				Shared:      Limit{Rate: 10, Burst: 10},
				PerCaller:   Limit{Rate: 10, Burst: 10},
				MaxInFlight: 1,
			},
		},
	}
	enforce := testCoordinator(t, policy, 10, &now)
	observe := testCoordinator(t, policy, 10, &now)
	if err := enforce.ShareOperationCapacityFrom(observe); err != nil {
		t.Fatal(err)
	}
	_, release, err := enforce.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", enforce.AuthorizationVersion(), nil, false,
	)
	if err != nil || release == nil {
		t.Fatalf("enforcement lease: release=%v, err=%v", release != nil, err)
	}
	decision, observeRelease, err := observe.AdmitOperationAndAcquireForScope(
		"public", "export", "bob", observe.AuthorizationVersion(), nil, true,
	)
	if err != nil || decision.Allowed || decision.Reason != ReasonOperationCapacity || observeRelease != nil {
		t.Fatalf("observe mode exceeded shared operation capacity: %+v, release=%v, err=%v", decision, observeRelease != nil, err)
	}
	release()
	decision, observeRelease, err = observe.AdmitOperationAndAcquireForScope(
		"public", "export", "bob", observe.AuthorizationVersion(), nil, true,
	)
	if err != nil || !decision.Allowed || observeRelease == nil {
		t.Fatalf("observe mode after release: %+v, release=%v, err=%v", decision, observeRelease != nil, err)
	}
	observeRelease()
}

func TestObserveFullRateCallerStoreUsesActualOperationCapacity(t *testing.T) {
	for _, store := range []string{"class", "operation"} {
		t.Run(store, func(t *testing.T) {
			now := time.Unix(100, 0)
			policy := Policy{
				Application: Limit{Rate: 20, Burst: 20},
				Classes: map[string]Class{
					"public":  {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
					"private": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
				},
				Operations: map[string]Operation{
					"export": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}, MaxInFlight: 4, MaxInFlightPerCaller: 1},
				},
			}
			observe := testCoordinator(t, policy, 1, &now)
			enforce := testCoordinator(t, policy, 1, &now)
			if err := enforce.ShareOperationCapacityFrom(observe); err != nil {
				t.Fatal(err)
			}
			if store == "class" {
				if got := admit(t, observe, "public", "ordinary"); !got.Allowed {
					t.Fatalf("ordinary request = %+v", got)
				}
			} else if got, err := observe.AdmitOperation("private", "export", "ordinary"); err != nil || !got.Allowed {
				t.Fatalf("operation rate store seed = %+v, %v", got, err)
			}

			leases := make([]func(), 0, 4)
			for i := 0; i < 4; i++ {
				decision, release, err := observe.AdmitOperationAndAcquireForScope(
					"public", "export", fmt.Sprintf("caller-%d", i), observe.AuthorizationVersion(), nil, true,
				)
				if err != nil || decision.Reason != ReasonCallerCapacity || release == nil {
					t.Fatalf("free slot %d: %+v, release=%v, error=%v", i, decision, release != nil, err)
				}
				leases = append(leases, release)
				if i == 0 {
					decision, release, err = observe.AdmitOperationAndAcquireForScope(
						"public", "export", "caller-0", observe.AuthorizationVersion(), nil, true,
					)
					if err != nil || decision.Reason != ReasonOperationCapacity || release != nil {
						t.Fatalf("per-caller saturation: %+v, release=%v, error=%v", decision, release != nil, err)
					}
					decision, release, err = enforce.AdmitOperationAndAcquireForScope(
						"public", "export", "caller-0", enforce.AuthorizationVersion(), nil, false,
					)
					if err != nil || decision.Reason != ReasonOperationCapacity || release != nil {
						t.Fatalf("shared per-caller saturation: %+v, release=%v, error=%v", decision, release != nil, err)
					}
				}
			}
			if got := enforce.OperationCapacities()["export"].Active; got != 4 {
				t.Fatalf("shared active slots = %d, want 4", got)
			}
			decision, release, err := observe.AdmitOperationAndAcquireForScope(
				"public", "export", "other", observe.AuthorizationVersion(), nil, true,
			)
			if err != nil || decision.Reason != ReasonOperationCapacity || release != nil {
				t.Fatalf("global saturation: %+v, release=%v, error=%v", decision, release != nil, err)
			}
			decision, release, err = enforce.AdmitOperationAndAcquireForScope(
				"public", "export", "other", enforce.AuthorizationVersion(), nil, false,
			)
			if err != nil || decision.Reason != ReasonOperationCapacity || release != nil {
				t.Fatalf("shared global saturation: %+v, release=%v, error=%v", decision, release != nil, err)
			}
			leases[0]()
			leases[0]()
			decision, release, err = observe.AdmitOperationAndAcquireForScope(
				"public", "export", "other", observe.AuthorizationVersion(), nil, true,
			)
			if err != nil || decision.Reason != ReasonCallerCapacity || release == nil {
				t.Fatalf("released slot: %+v, release=%v, error=%v", decision, release != nil, err)
			}
			release()
			for _, done := range leases[1:] {
				done()
			}
			if got := enforce.OperationCapacities()["export"].Active; got != 0 {
				t.Fatalf("slots after release = %d", got)
			}
			if got := len(observe.operations["export"].slots.callers); got != 0 {
				t.Fatalf("live caller identities after release = %d", got)
			}
		})
	}
}

func TestObserveFullRateCallerStoreConcurrentCapacity(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
		},
		Operations: map[string]Operation{
			"export": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}, MaxInFlight: 4, MaxInFlightPerCaller: 1},
		},
	}
	c := testCoordinator(t, policy, 1, &now)
	if got := admit(t, c, "public", "ordinary"); !got.Allowed {
		t.Fatal(got)
	}
	type result struct {
		decision Decision
		release  func()
		err      error
	}
	results := make(chan result, 32)
	start := make(chan struct{})
	for i := 0; i < cap(results); i++ {
		go func(i int) {
			<-start
			decision, release, err := c.AdmitOperationAndAcquireForScope(
				"public", "export", fmt.Sprintf("caller-%d", i), c.AuthorizationVersion(), nil, true,
			)
			results <- result{decision, release, err}
		}(i)
	}
	close(start)
	var releases []func()
	for i := 0; i < cap(results); i++ {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		switch got.decision.Reason {
		case ReasonCallerCapacity:
			if got.release == nil {
				t.Fatal("observe admission missing lease")
			}
			releases = append(releases, got.release)
		case ReasonOperationCapacity:
			if got.release != nil {
				t.Fatal("capacity denial returned a lease")
			}
		default:
			t.Fatalf("unexpected decision: %+v", got.decision)
		}
	}
	if len(releases) != 4 || c.OperationCapacities()["export"].Active != 4 {
		t.Fatalf("admitted %d requests, capacity %+v", len(releases), c.OperationCapacities()["export"])
	}
	var wg sync.WaitGroup
	for _, release := range releases {
		wg.Add(1)
		go func(done func()) { defer wg.Done(); done(); done() }(release)
	}
	wg.Wait()
	if got := c.OperationCapacities()["export"].Active; got != 0 {
		t.Fatalf("slots after concurrent release = %d", got)
	}
}

func TestObserveCallerCapacityTracksWorkBeforeEnablingOperationCaps(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
		},
		Operations: map[string]Operation{
			"export": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 10, Burst: 10}},
		},
	}
	c := testCoordinator(t, policy, 1, &now)
	first, firstRelease, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || !first.Allowed || firstRelease == nil {
		t.Fatalf("first request = %+v, release=%v, error=%v", first, firstRelease != nil, err)
	}
	firstRelease()
	second, secondRelease, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "bob", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || second.Reason != ReasonCallerCapacity || secondRelease == nil {
		t.Fatalf("untracked observe request = %+v, release=%v, error=%v", second, secondRelease != nil, err)
	}
	if got := c.OperationCapacities()["export"].Active; got != 1 {
		t.Fatalf("untracked observe work missing from capacity: %d", got)
	}
	operation := policy.Operations["export"]
	operation.MaxInFlight = 2
	operation.MaxInFlightPerCaller = 1
	policy.Operations["export"] = operation
	if _, err := c.Reconfigure(policy, 1, false); err != nil {
		t.Fatal(err)
	}
	decision, release, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || decision.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("per-caller cap overlooked untracked work: %+v, release=%v, error=%v", decision, release != nil, err)
	}
	secondRelease()
	decision, release, err = c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || !decision.Allowed || release == nil {
		t.Fatalf("operation did not resume after untracked work: %+v, release=%v, error=%v", decision, release != nil, err)
	}
	release()
}

func TestUncappedOperationEvictsRefilledLiveCaller(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	c := testCoordinator(t, policy, 1, &now)
	first, releaseFirst, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, false,
	)
	if err != nil || !first.Allowed || releaseFirst == nil {
		t.Fatalf("first request = %+v, release=%v, error=%v", first, releaseFirst != nil, err)
	}
	defer releaseFirst()
	now = now.Add(time.Second)
	second, releaseSecond, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "bob", c.AuthorizationVersion(), nil, false,
	)
	if err != nil || !second.Allowed || releaseSecond == nil {
		t.Fatalf("refilled caller eviction = %+v, release=%v, error=%v", second, releaseSecond != nil, err)
	}
	defer releaseSecond()
}

func TestLiveOperationCallerEvictionRequiresRefillAndNoCaps(t *testing.T) {
	for _, tc := range []struct {
		name        string
		elapsed     time.Duration
		maxInFlight int
	}{
		{name: "not refilled", elapsed: 500 * time.Millisecond},
		{name: "aggregate cap enabled", elapsed: time.Second, maxInFlight: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(100, 0)
			two := Limit{Rate: 2, Burst: 2}
			one := Limit{Rate: 1, Burst: 1}
			policy := Policy{
				Application: two,
				Classes:     map[string]Class{"public": {Shared: two, PerCaller: two}},
				Operations:  map[string]Operation{"export": {Shared: two, PerCaller: one, MaxInFlight: tc.maxInFlight}},
			}
			c := testCoordinator(t, policy, 1, &now)
			first, release, err := c.AdmitOperationAndAcquireForScope(
				"public", "export", "alice", c.AuthorizationVersion(), nil, false,
			)
			if err != nil || !first.Allowed || release == nil {
				t.Fatalf("first request: %+v, %v", first, err)
			}
			now = now.Add(tc.elapsed)
			decision, deniedRelease, err := c.AdmitOperationAndAcquireForScope(
				"public", "export", "bob", c.AuthorizationVersion(), nil, false,
			)
			if err != nil || decision.Reason != ReasonCallerCapacity || deniedRelease != nil {
				t.Fatalf("unsafe eviction: %+v, release=%v, error=%v", decision, deniedRelease != nil, err)
			}
			slots := c.operations["export"].slots
			if slots.untracked != 0 || slots.active != 1 || len(slots.callers) != 1 {
				t.Fatal("denied eviction changed live work accounting")
			}
			release()
		})
	}
}

func TestUnleasedOperationAdmissionEvictsLiveCallerSafely(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	c := testCoordinator(t, policy, 1, &now)
	first, release, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, false,
	)
	if err != nil || !first.Allowed || release == nil {
		t.Fatalf("first lease: %+v, %v", first, err)
	}
	now = now.Add(time.Second)
	decision, err := c.AdmitOperation("public", "export", "bob")
	if err != nil || !decision.Allowed {
		t.Fatalf("unleased admission: %+v, %v", decision, err)
	}
	slots := c.operations["export"].slots
	if slots.active != 1 || slots.untracked != 1 || len(slots.callers) != 0 {
		t.Fatal("unleased admission lost the live lease")
	}
	release()
	if slots.active != 0 || slots.untracked != 0 {
		t.Fatal("evicted lease did not release")
	}
}

func TestEvictedLiveCallersRemainBoundedAndGateReload(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	c := testCoordinator(t, policy, 1, &now)
	var releases []func()
	for i := 0; i < 32; i++ {
		decision, release, err := c.AdmitOperationAndAcquireForScope(
			"public", "export", fmt.Sprintf("caller-%d", i), c.AuthorizationVersion(), nil, false,
		)
		if err != nil || !decision.Allowed || release == nil {
			t.Fatalf("caller %d: %+v, release=%v, error=%v", i, decision, release != nil, err)
		}
		releases = append(releases, release)
		state := c.operations["export"]
		if len(c.classes["public"].callers) != 1 || len(state.callers) != 1 ||
			len(state.slots.callers) != 1 || state.slots.untracked != i || state.slots.active != i+1 {
			t.Fatalf("caller %d: rate identities=%d, live identities=%d, untracked=%d, active=%d",
				i, len(state.callers), len(state.slots.callers), state.slots.untracked, state.slots.active)
		}
		now = now.Add(time.Second)
	}
	state := c.operations["export"]
	reduced := policy
	reduced.Operations = nil
	if _, err := c.Reconfigure(reduced, 4, false); err != nil {
		t.Fatal(err)
	}
	if c.retiredOperations["export"] != state {
		t.Fatal("live operation was not retained after removal")
	}
	if full, _ := c.RefillStatus(); full {
		t.Fatal("live retired operation was considered reclaimable")
	}
	operation := policy.Operations["export"]
	operation.MaxInFlight = 33
	operation.MaxInFlightPerCaller = 1
	policy.Operations["export"] = operation
	if _, err := c.Reconfigure(policy, 4, false); err != nil {
		t.Fatal(err)
	}
	if c.operations["export"] != state {
		t.Fatal("restored operation did not retain live work")
	}
	attempt := func(caller string, observe bool) (Decision, func()) {
		t.Helper()
		decision, release, err := c.AdmitOperationAndAcquireForScope(
			"public", "export", caller, c.AuthorizationVersion(), nil, observe,
		)
		if err != nil {
			t.Fatal(err)
		}
		return decision, release
	}
	for _, observe := range []bool{false, true} {
		if decision, release := attempt("new", observe); decision.Reason != ReasonOperationCapacity || release != nil {
			t.Fatalf("unknown live work did not gate observe=%v: %+v", observe, decision)
		}
	}
	for _, release := range releases[:31] {
		release()
		release()
	}
	if state.slots.untracked != 0 || state.slots.active != 1 {
		t.Fatalf("released unknown work: untracked=%d, active=%d", state.slots.untracked, state.slots.active)
	}
	if decision, release := attempt("caller-31", false); decision.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("per-caller cap overlooked tracked work: %+v", decision)
	}
	decision, newRelease := attempt("new", false)
	if !decision.Allowed || newRelease == nil {
		t.Fatalf("admission after unknown work drained: %+v", decision)
	}
	operation.MaxInFlight = 2
	policy.Operations["export"] = operation
	if _, err := c.Reconfigure(policy, 4, false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if decision, release := attempt("third", true); decision.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("aggregate cap overlooked live work: %+v", decision)
	}
	releases[31]()
	newRelease()
	if state.slots.active != 0 || state.slots.untracked != 0 || len(state.slots.callers) != 0 {
		t.Fatalf("released slots: %+v", state.slots)
	}
}

func TestUncappedEvictionRacesRelease(t *testing.T) {
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	for i := 0; i < 100; i++ {
		now := time.Unix(100, 0)
		c := testCoordinator(t, policy, 1, &now)
		first, releaseFirst, err := c.AdmitOperationAndAcquireForScope(
			"public", "export", "alice", c.AuthorizationVersion(), nil, false,
		)
		if err != nil || !first.Allowed || releaseFirst == nil {
			t.Fatalf("first request: %+v, %v", first, err)
		}
		now = now.Add(time.Second)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			releaseFirst()
			releaseFirst()
		}()
		close(start)
		second, releaseSecond, err := c.AdmitOperationAndAcquireForScope(
			"public", "export", "bob", c.AuthorizationVersion(), nil, false,
		)
		wg.Wait()
		if err != nil || !second.Allowed || releaseSecond == nil {
			t.Fatalf("concurrent eviction: %+v, %v", second, err)
		}
		releaseSecond()
		state := c.operations["export"]
		if state.active != 0 || state.slots.active != 0 || state.slots.untracked != 0 ||
			len(state.slots.callers) != 0 || len(state.callers) != 1 {
			t.Fatalf("after concurrent release: active=%d slots=%d untracked=%d identities=%d",
				state.active, state.slots.active, state.slots.untracked, len(state.slots.callers))
		}
	}
}

func TestEvictedWorkSharesCapacityAcrossModes(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	enforce := testCoordinator(t, policy, 1, &now)
	observe := testCoordinator(t, policy, 1, &now)
	if err := enforce.ShareOperationCapacityFrom(observe); err != nil {
		t.Fatal(err)
	}
	acquire := func(c *Coordinator, caller string, observing bool) (Decision, func()) {
		t.Helper()
		decision, release, err := c.AdmitOperationAndAcquireForScope(
			"public", "export", caller, c.AuthorizationVersion(), nil, observing,
		)
		if err != nil {
			t.Fatal(err)
		}
		return decision, release
	}
	first, firstRelease := acquire(enforce, "alice", false)
	second, secondRelease := acquire(observe, "alice", true)
	if !first.Allowed || firstRelease == nil || !second.Allowed || secondRelease == nil {
		t.Fatalf("initial leases: %+v, %+v", first, second)
	}
	now = now.Add(time.Second)
	third, thirdRelease := acquire(enforce, "bob", false)
	if !third.Allowed || thirdRelease == nil {
		t.Fatalf("eviction: %+v", third)
	}
	slots := enforce.operations["export"].slots
	alice := sha256.Sum256([]byte("alice"))
	if slots.untracked != 1 || slots.callers[alice] != 1 || slots.active != 3 {
		t.Fatalf("shared caller counts: untracked=%d alice=%d active=%d", slots.untracked, slots.callers[alice], slots.active)
	}
	operation := policy.Operations["export"]
	operation.MaxInFlight = 4
	operation.MaxInFlightPerCaller = 1
	policy.Operations["export"] = operation
	for _, c := range []*Coordinator{enforce, observe} {
		if _, err := c.Reconfigure(policy, 3, false); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Second)
	if decision, release := acquire(observe, "new", true); decision.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("shared untracked work did not gate observe: %+v", decision)
	}
	firstRelease()
	if decision, release := acquire(enforce, "alice", false); decision.Reason != ReasonOperationCapacity || release != nil {
		t.Fatalf("peer's tracked work did not enforce per-caller limit: %+v", decision)
	}
	secondRelease()
	decision, lastRelease := acquire(enforce, "alice", false)
	if !decision.Allowed || lastRelease == nil {
		t.Fatalf("shared capacity did not recover: %+v", decision)
	}
	thirdRelease()
	lastRelease()
	if slots.active != 0 || slots.untracked != 0 || len(slots.callers) != 0 {
		t.Fatalf("shared slots did not drain: active=%d untracked=%d callers=%d", slots.active, slots.untracked, len(slots.callers))
	}
}

func TestEvictionRechecksSharedCapsBeforeCommitting(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	enforce := testCoordinator(t, policy, 1, &now)
	observe := testCoordinator(t, policy, 1, &now)
	if err := enforce.ShareOperationCapacityFrom(observe); err != nil {
		t.Fatal(err)
	}
	first, release, err := enforce.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", enforce.AuthorizationVersion(), nil, false,
	)
	if err != nil || !first.Allowed || release == nil {
		t.Fatalf("first lease: %+v, %v", first, err)
	}
	defer release()
	now = now.Add(time.Second)
	scanned := make(chan struct{})
	resume := make(chan struct{})
	calls := 0
	enforce.now = func() time.Time {
		calls++
		if calls == 2 {
			close(scanned)
			<-resume
		}
		return now
	}
	type result struct {
		decision Decision
		release  func()
		err      error
	}
	results := make(chan result, 1)
	go func() {
		decision, done, err := enforce.AdmitOperationAndAcquireForScope(
			"public", "export", "bob", enforce.AuthorizationVersion(), nil, false,
		)
		results <- result{decision, done, err}
	}()
	<-scanned
	operation := policy.Operations["export"]
	operation.MaxInFlight = 2
	operation.MaxInFlightPerCaller = 1
	policy.Operations["export"] = operation
	_, reconfigureErr := observe.Reconfigure(policy, 1, false)
	close(resume)
	got := <-results
	if reconfigureErr != nil {
		t.Fatal(reconfigureErr)
	}
	if got.err != nil || got.decision.Reason != ReasonCallerCapacity || got.release != nil {
		t.Fatalf("eviction after shared cap enabled: %+v, release=%v, error=%v", got.decision, got.release != nil, got.err)
	}
	slots := enforce.operations["export"].slots
	if slots.untracked != 0 || slots.active != 1 || len(slots.callers) != 1 {
		t.Fatal("cap change caused tracked live work to be evicted")
	}
}

func TestObserveRateDenialEvictsRefilledLiveOperationCaller(t *testing.T) {
	now := time.Unix(100, 0)
	one := Limit{Rate: 1, Burst: 1}
	policy := Policy{
		Application: one,
		Classes:     map[string]Class{"public": {Shared: one, PerCaller: one}},
		Operations:  map[string]Operation{"export": {Shared: one, PerCaller: one}},
	}
	c := testCoordinator(t, policy, 1, &now)
	first, firstRelease, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "alice", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || !first.Allowed || firstRelease == nil {
		t.Fatalf("first lease: %+v, %v", first, err)
	}
	now = now.Add(time.Second)
	if decision := admit(t, c, "public", "bob"); !decision.Allowed {
		t.Fatalf("class-only admission: %+v", decision)
	}
	decision, secondRelease, err := c.AdmitOperationAndAcquireForScope(
		"public", "export", "bob", c.AuthorizationVersion(), nil, true,
	)
	if err != nil || decision.Reason != ReasonApplication || secondRelease == nil {
		t.Fatalf("observe rate denial: %+v, release=%v, error=%v", decision, secondRelease != nil, err)
	}
	slots := c.operations["export"].slots
	if slots.active != 2 || slots.untracked != 1 || len(slots.callers) != 1 {
		t.Fatalf("observe leases: active=%d untracked=%d callers=%d", slots.active, slots.untracked, len(slots.callers))
	}
	firstRelease()
	secondRelease()
	if slots.active != 0 || slots.untracked != 0 || len(slots.callers) != 0 {
		t.Fatal("observe leases did not drain")
	}
}

func TestRefillAndRetry(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 10, &now)
	admit(t, c, "public", "alice")
	now = now.Add(500 * time.Millisecond)
	if got := admit(t, c, "public", "alice"); got.Allowed || got.RetryAfter != 500*time.Millisecond {
		t.Fatalf("partial refill decision = %+v", got)
	}
	now = now.Add(500 * time.Millisecond)
	if got := admit(t, c, "public", "alice"); !got.Allowed {
		t.Fatalf("fully refilled caller denied: %+v", got)
	}
}

func TestDeniedAttemptsDoNotChangeRefill(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 1, Burst: 1},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 1, Burst: 1}},
		},
	}
	control := testCoordinator(t, policy, 1, &now)
	attempted := testCoordinator(t, policy, 1, &now)
	for _, c := range []*Coordinator{control, attempted} {
		if !admit(t, c, "public", "alice").Allowed {
			t.Fatal("initial request denied")
		}
	}
	start := now
	for _, elapsed := range []time.Duration{10 * time.Millisecond, 420 * time.Millisecond} {
		now = start.Add(elapsed)
		if got := admit(t, attempted, "public", "alice"); got.Allowed {
			t.Fatalf("premature admission at %s: %+v", elapsed, got)
		}
	}
	now = start.Add(time.Second)
	for name, c := range map[string]*Coordinator{"control": control, "attempted": attempted} {
		if got := admit(t, c, "public", "alice"); !got.Allowed {
			t.Errorf("%s denied at the exact refill boundary: %+v", name, got)
		}
	}
}

func TestSubnanosecondRefillDoesNotExceedBurst(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 750_000_000, Burst: 1},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 750_000_000, Burst: 1}, PerCaller: Limit{Rate: 750_000_000, Burst: 1}},
		},
	}
	c := testCoordinator(t, policy, 1, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("first request denied")
	}
	now = now.Add(time.Nanosecond)
	if got := admit(t, c, "public", "alice"); got.Allowed || got.RetryAfter != time.Nanosecond {
		t.Fatalf("partially refilled bucket admitted: %+v", got)
	}
	now = now.Add(time.Nanosecond)
	if got := admit(t, c, "public", "alice"); !got.Allowed {
		t.Fatalf("refilled bucket denied: %+v", got)
	}
}

func TestFractionalRefillRetry(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 3, Burst: 1},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 3, Burst: 1}, PerCaller: Limit{Rate: 3, Burst: 1}},
		},
	}
	c := testCoordinator(t, policy, 1, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("first request denied")
	}
	now = now.Add(333_333_333 * time.Nanosecond)
	if got := admit(t, c, "public", "alice"); got.Allowed || got.RetryAfter != time.Nanosecond {
		t.Fatalf("fractional refill decision = %+v", got)
	}
	now = now.Add(time.Nanosecond)
	if got := admit(t, c, "public", "alice"); !got.Allowed {
		t.Fatalf("request denied after retry interval: %+v", got)
	}
}

func TestCallerCapacityPreservesActiveBuckets(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 1, &now)
	if got := admit(t, c, "public", "alice"); !got.Allowed {
		t.Fatal(got)
	}
	if got := admit(t, c, "public", "bob"); got.Allowed || got.Reason != ReasonCallerCapacity || got.RetryAfter != 0 {
		t.Fatalf("full store decision = %+v", got)
	}
	if got := admit(t, c, "private", "carol"); !got.Allowed {
		t.Fatalf("public caller churn exhausted protected caller storage: %+v", got)
	}
	if got := admit(t, c, "public", "alice"); got.Allowed || got.Reason != ReasonCaller {
		t.Fatalf("active caller bucket reset: %+v", got)
	}
	now = now.Add(time.Second)
	if got := admit(t, c, "public", "bob"); !got.Allowed {
		t.Fatalf("fully refilled caller could not be retired: %+v", got)
	}
}

func TestCallerCapacityFindsRefilledEntryBeyondOldest(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 1, Burst: 2}},
		},
	}
	c := testCoordinator(t, policy, 2, &now)
	for i := 0; i < 2; i++ {
		if !admit(t, c, "public", "alice").Allowed {
			t.Fatal("initial alice request denied")
		}
	}
	now = now.Add(500 * time.Millisecond)
	if !admit(t, c, "public", "bob").Allowed {
		t.Fatal("initial bob request denied")
	}
	now = now.Add(time.Second)
	if got := admit(t, c, "public", "carol"); !got.Allowed {
		t.Fatalf("new caller denied despite a fully refilled candidate: %+v", got)
	}
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("partially refilled oldest caller lost its remaining token")
	}
	if got := admit(t, c, "public", "alice"); got.Allowed || got.Reason != ReasonCaller {
		t.Fatalf("partially refilled oldest caller was reset: %+v", got)
	}
}

func TestCallerCapacityDecreaseReclaimsEnoughRefilledEntries(t *testing.T) {
	now := time.Unix(100, 0)
	policy := testPolicy()
	policy.Operations = map[string]Operation{
		"export": {
			Shared:    Limit{Rate: 10, Burst: 10},
			PerCaller: Limit{Rate: 1, Burst: 1},
		},
	}
	c := testCoordinator(t, policy, 4, &now)
	for _, caller := range []string{"alice", "bob", "carol", "david"} {
		if got, err := c.AdmitOperation("public", "export", caller); err != nil || !got.Allowed {
			t.Fatalf("initial admission for %s = %+v, %v", caller, got, err)
		}
	}
	if _, err := c.Reconfigure(policy, 2, false); err != nil {
		t.Fatalf("lower caller cap: %v", err)
	}
	if got, err := c.AdmitOperation("public", "export", "erin"); err != nil ||
		got.Allowed || got.Reason != ReasonCallerCapacity {
		t.Fatalf("over-cap store admitted a caller without safe candidates: %+v, %v", got, err)
	}
	if len(c.classes["public"].callers) != 4 || len(c.operations["export"].callers) != 4 {
		t.Fatal("denied admission changed over-cap caller stores")
	}

	now = now.Add(time.Second)
	if got, err := c.AdmitOperation("public", "export", "erin"); err != nil || !got.Allowed {
		t.Fatalf("admission after buckets refilled = %+v, %v", got, err)
	}
	if len(c.classes["public"].callers) != 2 || len(c.operations["export"].callers) != 2 {
		t.Fatalf("caller stores after downsize admission = class:%d operation:%d, want 2 each",
			len(c.classes["public"].callers), len(c.operations["export"].callers))
	}
	if got, err := c.AdmitOperation("public", "export", "frank"); err != nil || !got.Allowed {
		t.Fatalf("admission at downsized capacity = %+v, %v", got, err)
	}
	if len(c.classes["public"].callers) != 2 || len(c.operations["export"].callers) != 2 {
		t.Fatalf("caller stores grew beyond downsized cap: class:%d operation:%d",
			len(c.classes["public"].callers), len(c.operations["export"].callers))
	}
}

func TestSharedDenialPreservesEvictionCandidate(t *testing.T) {
	now := time.Unix(100, 0)
	policy := Policy{
		Application: Limit{Rate: 1, Burst: 1},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 1, Burst: 1}, PerCaller: Limit{Rate: 2, Burst: 1}},
		},
	}
	c := testCoordinator(t, policy, 1, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("initial request denied")
	}
	now = now.Add(500 * time.Millisecond)
	if got := admit(t, c, "public", "bob"); got.Allowed || got.Reason != ReasonApplication {
		t.Fatalf("expected shared-budget denial: %+v", got)
	}
	if len(c.classes["public"].callers) != 1 || c.classes["public"].order.Len() != 1 {
		t.Fatal("shared-budget denial changed the caller store")
	}
	if c.classes["public"].callers[sha256.Sum256([]byte("alice"))] == nil {
		t.Fatal("shared-budget denial removed the eviction candidate")
	}
	if got := admit(t, c, "public", "carol"); got.Allowed || got.Reason != ReasonApplication {
		t.Fatalf("refilled candidate lost after denied admission: %+v", got)
	}
	now = now.Add(500 * time.Millisecond)
	if got := admit(t, c, "public", "bob"); !got.Allowed {
		t.Fatalf("refilled candidate was not available for later admission: %+v", got)
	}
}

func TestCallerKeysAreClassScoped(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 10, &now)
	if !admit(t, c, "public", "same").Allowed || !admit(t, c, "private", "same").Allowed {
		t.Fatal("classes unexpectedly share caller buckets")
	}
	if got := admit(t, c, "public", "same"); got.Allowed || got.Reason != ReasonCaller {
		t.Fatalf("public caller decision = %+v", got)
	}
	if !admit(t, c, "private", "same").Allowed {
		t.Fatal("private caller lost its independent burst")
	}
}

func TestInvalidAdmission(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 1, &now)
	if _, err := c.Admit("missing", "alice"); err == nil {
		t.Fatal("unknown class accepted")
	}
	if _, err := c.Admit("public", ""); err == nil {
		t.Fatal("empty identity accepted")
	}
	if _, err := c.Admit("public", strings.Repeat("x", maxCallerBytes+1)); err == nil {
		t.Fatal("oversized identity accepted")
	}
	if got := admit(t, c, "public", "alice"); !got.Allowed {
		t.Fatalf("invalid requests changed admission state: %+v", got)
	}
}

func TestConcurrentAdmissionsRespectSharedBurst(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 100, &now)
	const attempts = 64
	start := make(chan struct{})
	results := make(chan Decision, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			decision, err := c.Admit("public", fmt.Sprint(i))
			if err != nil {
				t.Errorf("Admit: %v", err)
			}
			results <- decision
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	allowed := 0
	for result := range results {
		if result.Allowed {
			allowed++
		}
	}
	if allowed != 4 {
		t.Fatalf("allowed %d concurrent requests, want 4", allowed)
	}
}

func TestFullStoreScanDoesNotBlockAnotherClass(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 1, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("initial public request denied")
	}

	var calls atomic.Int32
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	c.now = func() time.Time {
		if calls.Add(1) == 1 {
			close(scanStarted)
			<-releaseScan
		}
		return now
	}
	type result struct {
		decision Decision
		err      error
	}
	public := make(chan result, 1)
	go func() {
		decision, err := c.Admit("public", "bob")
		public <- result{decision, err}
	}()
	<-scanStarted
	protected := make(chan result, 1)
	go func() {
		decision, err := c.Admit("private", "carol")
		protected <- result{decision, err}
	}()
	select {
	case got := <-protected:
		if got.err != nil || !got.decision.Allowed {
			t.Errorf("protected admission: %+v, %v", got.decision, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Error("protected admission blocked by another class's scan")
	}
	close(releaseScan)
	if got := <-public; got.err != nil || got.decision.Reason != ReasonCallerCapacity {
		t.Errorf("public admission: %+v, %v", got.decision, got.err)
	}
}

func TestEvictionCandidateRecheckedWhenClockMovesBackwards(t *testing.T) {
	start := time.Unix(100, 0)
	now := start
	policy := Policy{
		Application: Limit{Rate: 10, Burst: 10},
		Classes: map[string]Class{
			"public": {Shared: Limit{Rate: 10, Burst: 10}, PerCaller: Limit{Rate: 1, Burst: 2}},
		},
	}
	c := testCoordinator(t, policy, 2, &now)
	for i := 0; i < 2; i++ {
		if !admit(t, c, "public", "alice").Allowed {
			t.Fatal("initial alice request denied")
		}
	}
	now = start.Add(500 * time.Millisecond)
	if !admit(t, c, "public", "bob").Allowed {
		t.Fatal("initial bob request denied")
	}
	var calls int
	c.now = func() time.Time {
		calls++
		if calls == 1 {
			return start.Add(2 * time.Second)
		}
		return start.Add(1500 * time.Millisecond)
	}
	if got := admit(t, c, "public", "carol"); !got.Allowed {
		t.Fatalf("new caller denied despite a safe candidate: %+v", got)
	}
	state := c.classes["public"]
	if state.callers[sha256.Sum256([]byte("alice"))] == nil {
		t.Fatal("partially refilled alice was evicted after clock moved backwards")
	}
	if state.callers[sha256.Sum256([]byte("bob"))] != nil {
		t.Fatal("fully refilled bob was not evicted")
	}
}

func TestEvictionDeniedWhenClockMovesBeforeFullRefill(t *testing.T) {
	start := time.Unix(100, 0)
	now := start
	c := testCoordinator(t, testPolicy(), 1, &now)
	if !admit(t, c, "public", "alice").Allowed {
		t.Fatal("initial request denied")
	}
	var calls int
	c.now = func() time.Time {
		calls++
		if calls == 1 {
			return start.Add(time.Second)
		}
		return start.Add(500 * time.Millisecond)
	}
	if got := admit(t, c, "public", "bob"); got.Allowed || got.Reason != ReasonCallerCapacity {
		t.Fatalf("partially refilled candidate was retired: %+v", got)
	}
	if c.classes["public"].callers[sha256.Sum256([]byte("alice"))] == nil {
		t.Fatal("caller state changed after capacity denial")
	}
}

func TestConcurrentAdmissionsAcrossClasses(t *testing.T) {
	now := time.Unix(100, 0)
	c := testCoordinator(t, testPolicy(), 100, &now)
	const attempts = 64
	start := make(chan struct{})
	type result struct {
		class    string
		decision Decision
	}
	results := make(chan result, attempts*2)
	var wg sync.WaitGroup
	for _, class := range []string{"public", "private"} {
		for i := 0; i < attempts; i++ {
			wg.Add(1)
			go func(class string, i int) {
				defer wg.Done()
				<-start
				decision, err := c.Admit(class, fmt.Sprint(i))
				if err != nil {
					t.Errorf("Admit: %v", err)
				}
				results <- result{class, decision}
			}(class, i)
		}
	}
	close(start)
	wg.Wait()
	close(results)
	counts := make(map[string]int)
	for result := range results {
		if result.decision.Allowed {
			counts[result.class]++
		}
	}
	if counts["public"] != 4 || counts["private"] != 6 {
		t.Fatalf("admitted across classes = %v, want public 4 and private 6", counts)
	}
}
