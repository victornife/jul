// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

// Package quota provides process-local admission accounting for an application.
package quota

import (
	"container/list"
	"crypto/sha256"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// Limit describes a sustained request rate and a burst in requests.
type Limit struct {
	Rate  int
	Burst int
}

// Class describes the shared and per-caller limits for one traffic class.
type Class struct {
	Shared    Limit
	PerCaller Limit
}

// Policy describes the aggregate application and its fixed class allocations.
type Policy struct {
	Application Limit
	Classes     map[string]Class
	Operations  map[string]Operation
}

// Operation adds a shared and per-caller ceiling to one named route operation.
type Operation struct {
	Shared               Limit
	PerCaller            Limit
	MaxInFlight          int
	MaxInFlightPerCaller int
}

// Reason identifies the first budget preventing admission.
type Reason string

const (
	ReasonApplication        Reason = "application"
	ReasonClass              Reason = "class"
	ReasonCaller             Reason = "caller"
	ReasonCallerCapacity     Reason = "caller_capacity"
	ReasonOperation          Reason = "operation"
	ReasonOperationCaller    Reason = "operation_caller"
	ReasonOperationCapacity  Reason = "operation_capacity"
	ReasonStaleAuthorization Reason = "stale_authorization"
)

// Decision is an admission result. RetryAfter is zero when no time estimate is
// available, including when the caller state store is full.
type Decision struct {
	Allowed    bool
	Reason     Reason
	RetryAfter time.Duration
}

const (
	maxRateOrBurst      = 1_000_000_000
	maxCallerBytes      = 4096
	maxCallerSlots      = 16_384
	maxActiveClasses    = 8
	maxActiveOperations = 8
	maxStoredClasses    = 16
	maxStoredOperations = 16
)

type classState struct {
	mu        sync.Mutex
	shared    *rate.Limiter
	perCaller Limit
	slots     *operationSlots
	active    int
	callers   map[[sha256.Size]byte]*callerState
	order     list.List
}

type operationSlots struct {
	mu                sync.Mutex
	maxInFlight       int
	maxInFlightCaller int
	active            int
	untracked         int
	callers           map[[sha256.Size]byte]int
}

type callerState struct {
	key       [sha256.Size]byte
	limiter   *rate.Limiter
	element   *list.Element
	active    int
	untracked bool
}

// Coordinator serializes admissions against an application and its classes.
// It is not connected to serving or configuration publication.
type Coordinator struct {
	mu                   sync.Mutex
	reconfigureMu        sync.Mutex
	admissionGate        sync.RWMutex
	application          *rate.Limiter
	classes              map[string]*classState
	retiredClasses       map[string]*classState
	operations           map[string]*classState
	retiredOperations    map[string]*classState
	maxCallers           int
	now                  func() time.Time
	authorizationVersion atomic.Uint64
}

// NewCoordinator creates an independent set of budgets. Class allocations must
// fit within the application rate and burst. Each class has its own caller
// capacity. A full caller store scans at most maxCallers entries for the least
// recently admitted caller that has fully refilled; otherwise it rejects new callers.
func NewCoordinator(policy Policy, maxCallers int) (*Coordinator, error) {
	if err := validateLimit(policy.Application); err != nil {
		return nil, fmt.Errorf("application limit: %w", err)
	}
	if maxCallers <= 0 {
		return nil, fmt.Errorf("max callers must be positive")
	}
	if len(policy.Classes) == 0 {
		return nil, fmt.Errorf("at least one class is required")
	}
	if len(policy.Classes) > maxActiveClasses || len(policy.Operations) > maxActiveOperations {
		return nil, fmt.Errorf("active quota state exceeds %d classes or %d operations", maxActiveClasses, maxActiveOperations)
	}
	if maxCallers > maxCallerSlots/(len(policy.Classes)+len(policy.Operations)) {
		return nil, fmt.Errorf("active class and operation caller stores exceed the %d-entry registry bound", maxCallerSlots)
	}

	classes := make(map[string]*classState, len(policy.Classes))
	totalRate, totalBurst := 0, 0
	for name, class := range policy.Classes {
		if name == "" {
			return nil, fmt.Errorf("class name must not be empty")
		}
		if err := validateLimit(class.Shared); err != nil {
			return nil, fmt.Errorf("class %q shared limit: %w", name, err)
		}
		if err := validateLimit(class.PerCaller); err != nil {
			return nil, fmt.Errorf("class %q caller limit: %w", name, err)
		}
		if class.Shared.Rate > policy.Application.Rate-totalRate ||
			class.Shared.Burst > policy.Application.Burst-totalBurst {
			return nil, fmt.Errorf("class allocations exceed application limit")
		}
		totalRate += class.Shared.Rate
		totalBurst += class.Shared.Burst
		classes[name] = &classState{
			shared:    newLimiter(class.Shared),
			perCaller: class.PerCaller,
			callers:   make(map[[sha256.Size]byte]*callerState),
		}
	}
	operations := make(map[string]*classState, len(policy.Operations))
	for name, operation := range policy.Operations {
		if name == "" {
			return nil, fmt.Errorf("operation name must not be empty")
		}
		if err := validateLimit(operation.Shared); err != nil {
			return nil, fmt.Errorf("operation %q shared limit: %w", name, err)
		}
		if err := validateLimit(operation.PerCaller); err != nil {
			return nil, fmt.Errorf("operation %q caller limit: %w", name, err)
		}
		if operation.MaxInFlight < 0 || operation.MaxInFlight > 1_000_000 {
			return nil, fmt.Errorf("operation %q max in-flight must be between 0 and 1000000", name)
		}
		if operation.MaxInFlightPerCaller < 0 ||
			operation.MaxInFlightPerCaller > operation.MaxInFlight {
			return nil, fmt.Errorf("operation %q max in-flight per caller must be between 0 and max in-flight", name)
		}
		operations[name] = &classState{
			shared:    newLimiter(operation.Shared),
			perCaller: operation.PerCaller,
			slots: &operationSlots{
				maxInFlight:       operation.MaxInFlight,
				maxInFlightCaller: operation.MaxInFlightPerCaller,
				callers:           make(map[[sha256.Size]byte]int),
			},
			callers: make(map[[sha256.Size]byte]*callerState),
		}
	}
	c := &Coordinator{
		application:       newLimiter(policy.Application),
		classes:           classes,
		retiredClasses:    make(map[string]*classState),
		operations:        operations,
		retiredOperations: make(map[string]*classState),
		maxCallers:        maxCallers,
		now:               time.Now,
	}
	c.authorizationVersion.Store(1)
	return c, nil
}

// ShareOperationCapacityFrom makes matching operations use the same live-slot
// counters. Call while both coordinators are unpublished or admission-paused.
func (c *Coordinator) ShareOperationCapacityFrom(other *Coordinator) error {
	if c == nil || other == nil {
		return fmt.Errorf("operation capacity coordinators must not be nil")
	}
	if c == other {
		return nil
	}
	c.mu.Lock()
	other.mu.Lock()
	defer other.mu.Unlock()
	defer c.mu.Unlock()
	for name, state := range c.operations {
		shared := other.operations[name]
		if shared == nil {
			shared = other.retiredOperations[name]
		}
		if shared == nil {
			return fmt.Errorf("operation %q is missing from the paired coordinator", name)
		}
		state.mu.Lock()
		slots := state.slots
		state.mu.Unlock()
		shared.mu.Lock()
		shared.slots = slots
		shared.mu.Unlock()
	}
	for name, state := range c.retiredOperations {
		shared := other.operations[name]
		if shared == nil {
			shared = other.retiredOperations[name]
		}
		if shared == nil {
			continue
		}
		state.mu.Lock()
		slots := state.slots
		state.mu.Unlock()
		shared.mu.Lock()
		shared.slots = slots
		shared.mu.Unlock()
	}
	return nil
}

func validateLimit(limit Limit) error {
	if limit.Rate <= 0 || limit.Burst <= 0 ||
		limit.Rate > maxRateOrBurst || limit.Burst > maxRateOrBurst {
		return fmt.Errorf("rate and burst must be between 1 and %d", maxRateOrBurst)
	}
	return nil
}

func newLimiter(limit Limit) *rate.Limiter {
	return rate.NewLimiter(rate.Limit(limit.Rate), limit.Burst)
}

// Admit charges one request to all three budgets or none of them. The caller
// string must already be a verified or canonical identity selected by the
// request path; this package does not classify or authenticate it. Admit does
// not fence authorization changes; serving paths that rely on the fence must
// use AdmitForAuthorizationVersion.
func (c *Coordinator) Admit(class, caller string) (Decision, error) {
	return c.admit(class, "", caller, 0, false, nil)
}

// AdmitOperation charges the named operation together with the application and
// selected class budgets.
func (c *Coordinator) AdmitOperation(class, operation, caller string) (Decision, error) {
	return c.admit(class, operation, caller, 0, false, nil)
}

// AuthorizationVersion identifies the currently published authorization.
func (c *Coordinator) AuthorizationVersion() uint64 {
	return c.authorizationVersion.Load()
}

// OperationCapacity is the current aggregate usage and configured ceiling.
// Zero limits mean the corresponding ceiling is disabled.
type OperationCapacity struct {
	Active         int
	Limit          int
	PerCallerLimit int
}

// OperationCapacities returns a bounded snapshot of active operations.
func (c *Coordinator) OperationCapacities() map[string]OperationCapacity {
	c.admissionGate.RLock()
	defer c.admissionGate.RUnlock()
	c.mu.Lock()
	operations := make(map[string]*classState, len(c.operations))
	for name, state := range c.operations {
		operations[name] = state
	}
	c.mu.Unlock()
	out := make(map[string]OperationCapacity, len(operations))
	for name, state := range operations {
		state.mu.Lock()
		slots := state.slots
		slots.mu.Lock()
		out[name] = OperationCapacity{
			Active:         slots.active,
			Limit:          slots.maxInFlight,
			PerCallerLimit: slots.maxInFlightCaller,
		}
		slots.mu.Unlock()
		state.mu.Unlock()
	}
	return out
}

// AdvanceAuthorization fences admissions prepared against earlier versions.
// Publication must call this only for an authorization change, including a
// rollback to an older policy. Equivalent policies retain their version.
func (c *Coordinator) AdvanceAuthorization() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	version := c.authorizationVersion.Load()
	if version == ^uint64(0) {
		return 0, fmt.Errorf("authorization version exhausted")
	}
	version++
	c.authorizationVersion.Store(version)
	return version, nil
}

// CheckReconfigure validates a future policy update against the current
// balances without changing active or retired state.
func (c *Coordinator) CheckReconfigure(policy Policy, maxCallers int) error {
	_, err := c.reconfigure(policy, maxCallers, false, false)
	return err
}

func (c *Coordinator) CheckReconfigureAt(policy Policy, maxCallers int, now time.Time) error {
	_, err := c.reconfigureAt(policy, maxCallers, false, false, now)
	return err
}

// Reconfigure updates fixed limits in place, preserving accumulated tokens and
// caller state. Removed classes and operations remain as bounded tombstones
// until all of their buckets are full. A security change advances the
// authorization version in the same critical publication transaction.
func (c *Coordinator) Reconfigure(policy Policy, maxCallers int, securityChanged bool) (uint64, error) {
	c.admissionGate.Lock()
	defer c.admissionGate.Unlock()
	return c.reconfigure(policy, maxCallers, true, securityChanged)
}

func (c *Coordinator) PauseAdmissions() func() {
	c.admissionGate.Lock()
	return c.admissionGate.Unlock
}

// ReconfigureWhilePaused applies a previously checked policy while the caller
// holds the release function returned by PauseAdmissions.
func (c *Coordinator) ReconfigureWhilePaused(policy Policy, maxCallers int, securityChanged bool, now time.Time) (uint64, error) {
	return c.reconfigureAt(policy, maxCallers, true, securityChanged, now)
}

func (c *Coordinator) reconfigure(policy Policy, maxCallers int, apply, securityChanged bool) (uint64, error) {
	return c.reconfigureAt(policy, maxCallers, apply, securityChanged, time.Time{})
}

func (c *Coordinator) reconfigureAt(policy Policy, maxCallers int, apply, securityChanged bool, at time.Time) (uint64, error) {
	c.reconfigureMu.Lock()
	defer c.reconfigureMu.Unlock()

	prepared, err := NewCoordinator(policy, maxCallers)
	if err != nil {
		return 0, err
	}

	c.mu.Lock()
	oldClasses := namedStates(c.classes, c.retiredClasses)
	oldOperations := namedStates(c.operations, c.retiredOperations)
	c.mu.Unlock()
	for _, entry := range oldClasses {
		entry.state.mu.Lock()
	}
	for _, entry := range oldOperations {
		entry.state.mu.Lock()
	}
	defer func() {
		for i := len(oldOperations) - 1; i >= 0; i-- {
			oldOperations[i].state.mu.Unlock()
		}
		for i := len(oldClasses) - 1; i >= 0; i-- {
			oldClasses[i].state.mu.Unlock()
		}
	}()

	c.mu.Lock()
	defer c.mu.Unlock()
	version := c.authorizationVersion.Load()
	if securityChanged && version == ^uint64(0) {
		return 0, fmt.Errorf("authorization version exhausted")
	}
	now := at
	if now.IsZero() {
		now = c.now()
	}
	retiredClasses := make(map[string]*classState, len(c.retiredClasses)+len(c.classes))
	for name, state := range c.retiredClasses {
		if _, restored := prepared.classes[name]; restored {
			continue
		}
		if state.fullyRefilled(now) {
			continue
		}
		retiredClasses[name] = state
	}
	for name, state := range c.classes {
		if _, retained := prepared.classes[name]; !retained {
			if !state.fullyRefilled(now) {
				retiredClasses[name] = state
			}
		}
	}
	retiredOperations := make(map[string]*classState, len(c.retiredOperations)+len(c.operations))
	for name, state := range c.retiredOperations {
		if _, restored := prepared.operations[name]; restored {
			continue
		}
		if state.fullyRefilled(now) {
			continue
		}
		retiredOperations[name] = state
	}
	for name, state := range c.operations {
		if _, retained := prepared.operations[name]; !retained {
			if !state.fullyRefilled(now) {
				retiredOperations[name] = state
			}
		}
	}

	if len(prepared.classes)+len(retiredClasses) > maxStoredClasses {
		name, wait := firstRefillBlocker(retiredClasses, now)
		return 0, fmt.Errorf("quota class-state registry is full (%d states); retired class %q is not fully refilled (estimated safe eviction in %s)", maxStoredClasses, name, wait)
	}
	if len(prepared.operations)+len(retiredOperations) > maxStoredOperations {
		name, wait := firstRefillBlocker(retiredOperations, now)
		return 0, fmt.Errorf("quota operation-state registry is full (%d states); retired operation %q is not fully refilled (estimated safe eviction in %s)", maxStoredOperations, name, wait)
	}

	activeCallerSlots := 0
	for name := range prepared.classes {
		state := c.classes[name]
		if state == nil {
			state = c.retiredClasses[name]
		}
		activeCallerSlots += callerReservation(state, maxCallers)
	}
	for name := range prepared.operations {
		state := c.operations[name]
		if state == nil {
			state = c.retiredOperations[name]
		}
		activeCallerSlots += callerReservation(state, maxCallers)
	}
	retiredCallerSlots := 0
	for name, state := range retiredClasses {
		if _, wasActive := c.classes[name]; wasActive {
			retiredCallerSlots += callerReservation(state, c.maxCallers)
		} else {
			retiredCallerSlots += len(state.callers)
		}
	}
	for name, state := range retiredOperations {
		if _, wasActive := c.operations[name]; wasActive {
			retiredCallerSlots += callerReservation(state, c.maxCallers)
		} else {
			retiredCallerSlots += len(state.callers)
		}
	}
	if activeCallerSlots+retiredCallerSlots > maxCallerSlots {
		needed := activeCallerSlots + retiredCallerSlots - maxCallerSlots
		name, kind, wait, reclaimable := earliestCallerEviction(retiredClasses, retiredOperations, c.classes, c.operations, now, needed)
		if reclaimable {
			return 0, fmt.Errorf("quota caller-state registry needs %d entries but is bounded at %d; retired %s %q can be safely evicted in approximately %s", activeCallerSlots+retiredCallerSlots, maxCallerSlots, kind, name, wait.Round(time.Millisecond))
		}
		return 0, fmt.Errorf("quota caller-state registry needs %d entries but is bounded at %d; no already-retired class or operation can free enough space safely", activeCallerSlots+retiredCallerSlots, maxCallerSlots)
	}

	if !apply {
		return version, nil
	}
	c.application.SetLimitAt(now, rate.Limit(policy.Application.Rate))
	c.application.SetBurstAt(now, policy.Application.Burst)
	for name, next := range prepared.classes {
		if current := c.classes[name]; current != nil {
			updateStateLimit(current, next.shared, next.perCaller, now)
			prepared.classes[name] = current
		} else if current := c.retiredClasses[name]; current != nil {
			updateStateLimit(current, next.shared, next.perCaller, now)
			prepared.classes[name] = current
		}
	}
	for name, next := range prepared.operations {
		if current := c.operations[name]; current != nil {
			updateStateLimit(current, next.shared, next.perCaller, now)
			updateOperationSlots(current.slots, next.slots)
			prepared.operations[name] = current
		} else if current := c.retiredOperations[name]; current != nil {
			updateStateLimit(current, next.shared, next.perCaller, now)
			updateOperationSlots(current.slots, next.slots)
			prepared.operations[name] = current
		}
	}
	c.classes = prepared.classes
	c.retiredClasses = retiredClasses
	c.operations = prepared.operations
	c.retiredOperations = retiredOperations
	c.maxCallers = prepared.maxCallers
	if securityChanged {
		version++
		c.authorizationVersion.Store(version)
	}
	return version, nil
}

func updateOperationSlots(current, prepared *operationSlots) {
	current.mu.Lock()
	current.maxInFlight = prepared.maxInFlight
	current.maxInFlightCaller = prepared.maxInFlightCaller
	current.mu.Unlock()
}

type namedClassState struct {
	name  string
	state *classState
}

func namedStates(active, retired map[string]*classState) []namedClassState {
	out := make([]namedClassState, 0, len(active)+len(retired))
	for name, state := range active {
		out = append(out, namedClassState{name: name, state: state})
	}
	for name, state := range retired {
		out = append(out, namedClassState{name: name, state: state})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func callerReservation(state *classState, maxCallers int) int {
	if state == nil || len(state.callers) >= maxCallers {
		if state == nil {
			return maxCallers
		}
		return len(state.callers)
	}
	return maxCallers
}

func firstRefillBlocker(states map[string]*classState, now time.Time) (string, time.Duration) {
	var (
		first string
		wait  time.Duration
	)
	for name, state := range states {
		if state.fullyRefilled(now) {
			continue
		}
		candidateWait := state.refillWait(now)
		if first == "" || candidateWait < wait || (candidateWait == wait && name < first) {
			first, wait = name, candidateWait
		}
	}
	return first, wait
}

func earliestCallerEviction(classes, operations, activeClasses, activeOperations map[string]*classState, now time.Time, needed int) (string, string, time.Duration, bool) {
	type candidate struct {
		name  string
		kind  string
		count int
		wait  time.Duration
	}
	candidates := make([]candidate, 0, len(classes)+len(operations))
	for name, state := range classes {
		if activeClasses[name] != nil || len(state.callers) == 0 || state.fullyRefilled(now) {
			continue
		}
		candidates = append(candidates, candidate{name: name, kind: "class", count: len(state.callers), wait: state.refillWait(now)})
	}
	for name, state := range operations {
		if activeOperations[name] != nil || len(state.callers) == 0 || state.fullyRefilled(now) {
			continue
		}
		candidates = append(candidates, candidate{name: name, kind: "operation", count: len(state.callers), wait: state.refillWait(now)})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].wait != candidates[j].wait {
			return candidates[i].wait < candidates[j].wait
		}
		if candidates[i].kind != candidates[j].kind {
			return candidates[i].kind < candidates[j].kind
		}
		return candidates[i].name < candidates[j].name
	})
	freed := 0
	for _, entry := range candidates {
		freed += entry.count
		if freed >= needed {
			return entry.name, entry.kind, entry.wait, true
		}
	}
	return "", "", 0, false
}

func (s *classState) fullyRefilled(now time.Time) bool {
	if s.active > 0 {
		return false
	}
	if s.slots != nil {
		s.slots.mu.Lock()
		active := s.slots.active > 0
		s.slots.mu.Unlock()
		if active {
			return false
		}
	}
	if !limiterFull(s.shared, now) {
		return false
	}
	for _, caller := range s.callers {
		if caller.active > 0 || !limiterFull(caller.limiter, now) {
			return false
		}
	}
	return true
}

func (s *classState) refillWait(now time.Time) time.Duration {
	wait := limiterRefillWait(s.shared, now)
	for _, caller := range s.callers {
		if callerWait := limiterRefillWait(caller.limiter, now); callerWait > wait {
			wait = callerWait
		}
	}
	return wait
}

func limiterFull(limiter *rate.Limiter, now time.Time) bool {
	return limiter.TokensAt(now) >= float64(limiter.Burst())
}

func limiterRefillWait(limiter *rate.Limiter, now time.Time) time.Duration {
	deficit := float64(limiter.Burst()) - limiter.TokensAt(now)
	if deficit <= 0 {
		return 0
	}
	limit := float64(limiter.Limit())
	if limit <= 0 {
		return 0
	}
	return time.Duration(math.Ceil(deficit / limit * float64(time.Second)))
}

// RefillStatus reports whether every budget held by the coordinator is full
// and the maximum estimated time remaining until that is true. It is intended
// for safe eviction of a coordinator whose authorization version is already
// fenced and which has no active serving binding.
func (c *Coordinator) RefillStatus() (bool, time.Duration) {
	return c.refillStatus(time.Time{})
}

// RefillStatusAt checks every held budget at a publication timestamp. Active
// coordinators must have admissions paused before using this for reclamation.
func (c *Coordinator) RefillStatusAt(now time.Time) (bool, time.Duration) {
	return c.refillStatus(now)
}

func (c *Coordinator) refillStatus(now time.Time) (bool, time.Duration) {
	c.reconfigureMu.Lock()
	defer c.reconfigureMu.Unlock()

	c.mu.Lock()
	classes := namedStates(c.classes, c.retiredClasses)
	operations := namedStates(c.operations, c.retiredOperations)
	c.mu.Unlock()
	for _, entry := range classes {
		entry.state.mu.Lock()
	}
	for _, entry := range operations {
		entry.state.mu.Lock()
	}
	defer func() {
		for i := len(operations) - 1; i >= 0; i-- {
			operations[i].state.mu.Unlock()
		}
		for i := len(classes) - 1; i >= 0; i-- {
			classes[i].state.mu.Unlock()
		}
	}()

	c.mu.Lock()
	defer c.mu.Unlock()
	if now.IsZero() {
		now = c.now()
	}
	wait := limiterRefillWait(c.application, now)
	full := limiterFull(c.application, now)
	for _, entry := range classes {
		if !entry.state.fullyRefilled(now) {
			full = false
		}
		if stateWait := entry.state.refillWait(now); stateWait > wait {
			wait = stateWait
		}
	}
	for _, entry := range operations {
		if !entry.state.fullyRefilled(now) {
			full = false
		}
		if stateWait := entry.state.refillWait(now); stateWait > wait {
			wait = stateWait
		}
	}
	return full, wait
}

func updateStateLimit(current *classState, prepared *rate.Limiter, perCaller Limit, now time.Time) {
	current.shared.SetLimitAt(now, prepared.Limit())
	current.shared.SetBurstAt(now, prepared.Burst())
	current.perCaller = perCaller
	for _, caller := range current.callers {
		caller.limiter.SetLimitAt(now, rate.Limit(perCaller.Rate))
		caller.limiter.SetBurstAt(now, perCaller.Burst)
	}
}

// AdmitForAuthorizationVersion atomically checks the authorization version
// and charges budgets. It does not itself authenticate or authorize the caller.
func (c *Coordinator) AdmitForAuthorizationVersion(class, caller string, version uint64) (Decision, error) {
	return c.admit(class, "", caller, version, true, nil)
}

// AdmitOperationForAuthorizationVersion atomically fences and charges an
// operation admission against its published authorization version.
func (c *Coordinator) AdmitOperationForAuthorizationVersion(class, operation, caller string, version uint64) (Decision, error) {
	return c.admit(class, operation, caller, version, true, nil)
}

// AdmitOperationForScope checks both policy and routing-scope authorization
// while holding the admission gate. Publication invalidates scope only while
// both policy coordinators are paused.
func (c *Coordinator) AdmitOperationForScope(class, operation, caller string, version uint64, scope *atomic.Bool) (Decision, error) {
	return c.admit(class, operation, caller, version, true, scope)
}

// AdmitOperationAndAcquireForScope holds an operation slot until release is
// called. The returned release function is safe to invoke more than once.
func (c *Coordinator) AdmitOperationAndAcquireForScope(class, operation, caller string, version uint64, scope *atomic.Bool, acquireOnDenied bool) (Decision, func(), error) {
	var release func()
	decision, err := c.admitWithLease(class, operation, caller, version, true, scope, acquireOnDenied, func(fn func()) {
		release = fn
	})
	return decision, release, err
}

func (c *Coordinator) admit(class, operation, caller string, version uint64, fenced bool, scope *atomic.Bool) (Decision, error) {
	return c.admitWithLease(class, operation, caller, version, fenced, scope, false, nil)
}

func (c *Coordinator) admitWithLease(class, operation, caller string, version uint64, fenced bool, scope *atomic.Bool, acquireOnDenied bool, holdOperation func(func())) (Decision, error) {
	c.admissionGate.RLock()
	defer c.admissionGate.RUnlock()
	stale := func() bool {
		return (fenced && c.authorizationVersion.Load() != version) || (scope != nil && !scope.Load())
	}
	if stale() {
		return Decision{Reason: ReasonStaleAuthorization}, nil
	}
	if len(caller) == 0 || len(caller) > maxCallerBytes {
		return Decision{}, fmt.Errorf("caller identity must be between 1 and %d bytes", maxCallerBytes)
	}
	key := sha256.Sum256([]byte(caller))

	c.mu.Lock()
	if stale() {
		c.mu.Unlock()
		return Decision{Reason: ReasonStaleAuthorization}, nil
	}
	state, ok := c.classes[class]
	if !ok {
		c.mu.Unlock()
		return Decision{}, fmt.Errorf("unknown quota class %q", class)
	}
	var operationState *classState
	maxCallers := c.maxCallers
	if operation != "" {
		operationState, ok = c.operations[operation]
		if !ok {
			c.mu.Unlock()
			return Decision{}, fmt.Errorf("unknown quota operation %q", operation)
		}
	}
	c.mu.Unlock()
	// Always acquire the class lock before the application lock.
	state.mu.Lock()
	defer state.mu.Unlock()
	if operationState != nil {
		operationState.mu.Lock()
		defer operationState.mu.Unlock()
	}

	entry := state.callers[key]
	newEntry := entry == nil
	var evict []*callerState
	var operationEntry *callerState
	var operationEvict []*callerState
	newOperationEntry := false
	var scanTime time.Time
	if newEntry {
		evictionsNeeded := len(state.callers) - maxCallers + 1
		if evictionsNeeded > 0 {
			scanTime = c.now()
			evict = state.refilledCallers(scanTime, evictionsNeeded)
			if len(evict) != evictionsNeeded {
				if stale() {
					return Decision{Reason: ReasonStaleAuthorization}, nil
				}
				return callerCapacityDecision(operationState, key, acquireOnDenied, holdOperation), nil
			}
		}
		entry = &callerState{key: key, limiter: newLimiter(state.perCaller)}
	}
	if operationState != nil {
		operationEntry = operationState.callers[key]
		newOperationEntry = operationEntry == nil
		if newOperationEntry {
			evictionsNeeded := len(operationState.callers) - maxCallers + 1
			if evictionsNeeded > 0 {
				if scanTime.IsZero() {
					scanTime = c.now()
				}
				operationEvict = operationState.refilledCallers(scanTime, evictionsNeeded)
				if len(operationEvict) != evictionsNeeded {
					if stale() {
						return Decision{Reason: ReasonStaleAuthorization}, nil
					}
					return callerCapacityDecision(operationState, key, acquireOnDenied, holdOperation), nil
				}
			}
			operationEntry = &callerState{key: key, limiter: newLimiter(operationState.perCaller)}
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if stale() {
		return Decision{Reason: ReasonStaleAuthorization}, nil
	}
	now := c.now()
	// Recheck capacity under the publication lock: a concurrent reconfigure
	// may have lowered the bound after the initial snapshot.
	if newEntry {
		evictionsNeeded := len(state.callers) - c.maxCallers + 1
		if evictionsNeeded > 0 {
			if len(evict) != evictionsNeeded || now.Before(scanTime) {
				evict = state.refilledCallers(now, evictionsNeeded)
			}
			if len(evict) != evictionsNeeded {
				return callerCapacityDecision(operationState, key, acquireOnDenied, holdOperation), nil
			}
		} else {
			evict = nil
		}
	}
	if operationState != nil && newOperationEntry {
		evictionsNeeded := len(operationState.callers) - c.maxCallers + 1
		if evictionsNeeded > 0 {
			if len(operationEvict) != evictionsNeeded || now.Before(scanTime) {
				operationEvict = operationState.refilledCallers(now, evictionsNeeded)
			}
			if len(operationEvict) != evictionsNeeded {
				return callerCapacityDecision(operationState, key, acquireOnDenied, holdOperation), nil
			}
		} else {
			operationEvict = nil
		}
	}
	var limiters [5]struct {
		limiter *rate.Limiter
		reason  Reason
	}
	limiters[0] = struct {
		limiter *rate.Limiter
		reason  Reason
	}{c.application, ReasonApplication}
	limiters[1] = struct {
		limiter *rate.Limiter
		reason  Reason
	}{state.shared, ReasonClass}
	limiters[2] = struct {
		limiter *rate.Limiter
		reason  Reason
	}{entry.limiter, ReasonCaller}
	limitCount := 3
	if operationState != nil {
		limiters[3] = struct {
			limiter *rate.Limiter
			reason  Reason
		}{operationState.shared, ReasonOperation}
		limiters[4] = struct {
			limiter *rate.Limiter
			reason  Reason
		}{operationEntry.limiter, ReasonOperationCaller}
		limitCount = 5
	}
	var decision Decision
	for _, limit := range limiters[:limitCount] {
		tokens := limit.limiter.TokensAt(now)
		if tokens < 1 {
			delay := time.Duration(math.Ceil((1 - tokens) / float64(limit.limiter.Limit()) * float64(time.Second)))
			if decision.Reason == "" {
				decision.Reason = limit.reason
			}
			if delay > decision.RetryAfter {
				decision.RetryAfter = delay
			}
		}
	}
	slotsLocked := false
	if operationState != nil && (holdOperation != nil || len(operationEvict) > 0) {
		slots := operationState.slots
		slots.mu.Lock()
		slotsLocked = true
		if len(operationEvict) > 0 {
			operationEvict = operationState.refilledCallersLocked(now, len(operationEvict))
			if len(operationEvict) == 0 {
				slots.mu.Unlock()
				return callerCapacityDecision(operationState, key, acquireOnDenied, holdOperation), nil
			}
		}
		if holdOperation != nil && !slots.available(key) {
			slots.mu.Unlock()
			return Decision{Reason: ReasonOperationCapacity}, nil
		}
	}
	if decision.Reason != "" {
		if operationState != nil && holdOperation != nil && acquireOnDenied {
			operationState.evictCallers(operationEvict)
			if operationEntry.element == nil {
				operationEntry.element = operationState.order.PushBack(operationEntry)
				operationState.callers[key] = operationEntry
			} else {
				operationState.order.MoveToBack(operationEntry.element)
			}
			acquireOperationSlot(operationState, operationEntry, holdOperation)
		}
		if slotsLocked {
			operationState.slots.mu.Unlock()
		}
		return decision, nil
	}
	// Class state and the application budget remain locked through all charges.
	for _, limit := range limiters[:limitCount] {
		limit.limiter.AllowN(now, 1)
	}
	for _, caller := range evict {
		delete(state.callers, caller.key)
		state.order.Remove(caller.element)
	}
	if entry.element == nil {
		entry.element = state.order.PushBack(entry)
		state.callers[key] = entry
	} else {
		state.order.MoveToBack(entry.element)
	}
	if operationState != nil {
		operationState.evictCallers(operationEvict)
		if operationEntry.element == nil {
			operationEntry.element = operationState.order.PushBack(operationEntry)
			operationState.callers[key] = operationEntry
		} else {
			operationState.order.MoveToBack(operationEntry.element)
		}
	}
	if operationState != nil && holdOperation != nil {
		acquireOperationSlot(operationState, operationEntry, holdOperation)
	}
	if slotsLocked {
		operationState.slots.mu.Unlock()
	}
	return Decision{Allowed: true}, nil
}

// Observe mode may dispatch when the rate caller store is full. With a hard
// cap, live identities are bounded by that cap, not by the rate caller store.
// Without a cap, retain only the count to keep the live identity store bounded.
func callerCapacityDecision(state *classState, key [sha256.Size]byte, acquireOnDenied bool, hold func(func())) Decision {
	if state == nil || !acquireOnDenied || hold == nil {
		return Decision{Reason: ReasonCallerCapacity}
	}
	slots := state.slots
	slots.mu.Lock()
	if !slots.available(key) {
		slots.mu.Unlock()
		return Decision{Reason: ReasonOperationCapacity}
	}
	state.active++
	slots.active++
	tracked := slots.maxInFlight > 0
	if tracked {
		slots.callers[key]++
	} else {
		slots.untracked++
	}
	slots.mu.Unlock()
	var once sync.Once
	hold(func() {
		once.Do(func() {
			state.mu.Lock()
			slots.mu.Lock()
			state.active--
			slots.active--
			if tracked {
				slots.callers[key]--
				if slots.callers[key] == 0 {
					delete(slots.callers, key)
				}
			} else {
				slots.untracked--
			}
			slots.mu.Unlock()
			state.mu.Unlock()
		})
	})
	return Decision{Reason: ReasonCallerCapacity}
}

// available requires slots.mu. Unknown identities from work started while
// uncapped must drain before a newly enabled per-caller limit can be enforced.
func (slots *operationSlots) available(key [sha256.Size]byte) bool {
	return (slots.maxInFlight == 0 || slots.active < slots.maxInFlight) &&
		(slots.maxInFlightCaller == 0 || (slots.untracked == 0 && slots.callers[key] < slots.maxInFlightCaller))
}

func acquireOperationSlot(state *classState, caller *callerState, hold func(func())) {
	state.active++
	caller.active++
	state.slots.active++
	state.slots.callers[caller.key]++
	var once sync.Once
	hold(func() {
		once.Do(func() {
			state.mu.Lock()
			state.slots.mu.Lock()
			state.active--
			caller.active--
			state.slots.active--
			if caller.untracked {
				state.slots.untracked--
			} else {
				state.slots.callers[caller.key]--
				if state.slots.callers[caller.key] == 0 {
					delete(state.slots.callers, caller.key)
				}
			}
			state.slots.mu.Unlock()
			state.mu.Unlock()
		})
	})
}

func (s *classState) refilledCallers(now time.Time, count int) []*callerState {
	if s.slots != nil {
		s.slots.mu.Lock()
		defer s.slots.mu.Unlock()
	}
	return s.refilledCallersLocked(now, count)
}

// For operation states, the slot lock protects both the eligibility decision
// and the transfer of live leases to the conservative untracked count.
func (s *classState) refilledCallersLocked(now time.Time, count int) []*callerState {
	candidates := make([]*callerState, 0, count)
	for element := s.order.Front(); element != nil; element = element.Next() {
		candidate := element.Value.(*callerState)
		active := candidate.active > 0
		if s.slots != nil {
			active = active || s.slots.callers[candidate.key] > 0
			if s.slots.maxInFlight == 0 && s.slots.maxInFlightCaller == 0 {
				active = false
			}
		}
		if !active && candidate.limiter.TokensAt(now) >= float64(candidate.limiter.Burst()) {
			candidates = append(candidates, candidate)
			if len(candidates) == count {
				return candidates
			}
		}
	}
	return nil
}

// The operation state and its slot counter are locked by the caller.
func (s *classState) evictCallers(callers []*callerState) {
	for _, caller := range callers {
		delete(s.callers, caller.key)
		s.order.Remove(caller.element)
		if caller.active > 0 {
			s.slots.callers[caller.key] -= caller.active
			if s.slots.callers[caller.key] == 0 {
				delete(s.slots.callers, caller.key)
			}
			s.slots.untracked += caller.active
			caller.untracked = true
		}
		caller.key = [sha256.Size]byte{}
		caller.limiter = nil
		caller.element = nil
	}
}
