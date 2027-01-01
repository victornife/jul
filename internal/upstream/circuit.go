// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"sync"
	"sync/atomic"
	"time"
)

// BackendState is the single answer to "why can this backend not take traffic".
//
// There is exactly one state per backend and one mechanism behind it. Jul used
// to describe the same condition two ways — "passively down" and, in the design
// that was rejected, "circuit open" — which would have given operators two
// overlapping verdicts about one backend with no explainable interaction
// between them.
type BackendState string

const (
	// StateAvailable means the backend may be selected.
	StateAvailable BackendState = "available"
	// StateCircuitOpen means consecutive failures took it out of rotation.
	StateCircuitOpen BackendState = "circuit_open"
	// StateCircuitHalfOpen means it is being probed by a bounded number of
	// requests to find out whether it recovered.
	StateCircuitHalfOpen BackendState = "circuit_half_open"
	// StateHealthUnhealthy means the active checker took it out of rotation.
	// It outranks circuit state: an out-of-band prover of liveness that says
	// "no" is more authoritative than traffic that has not been tried yet.
	StateHealthUnhealthy BackendState = "health_unhealthy"
	// StateAtCapacity means max_active_per_backend is reached. It is the only
	// state that is about load rather than health.
	StateAtCapacity BackendState = "at_capacity"
	// StateMaintenance means the operator withdrew it in configuration. It
	// outranks every other state because no evidence returns it to rotation.
	StateMaintenance BackendState = "maintenance"
)

// circuitPhase is the internal state; BackendState is what operators see.
type circuitPhase uint8

const (
	phaseClosed circuitPhase = iota
	phaseOpen
	phaseHalfOpen
)

// circuit is the per-backend failure state machine.
//
// It is not a second mechanism beside passive health: it *is* the mechanism
// that was already there, made explicit. `max_fails` was already the failure
// threshold and `fail_timeout` already the open duration; what was missing was
// a real HALF_OPEN state with a bounded probe allowance, so that when the
// cooldown elapsed every concurrent request saw the backend as available at
// once and a recovering backend took the full production load.
//
// Transitions are guarded by mu. They only execute when a backend is already
// failing, so there is nothing to win by making them lock-free — and two
// earlier lock-free designs for exactly this were specified and both were
// wrong. Do not reintroduce one without a benchmark showing the mutex is
// material.
type circuit struct {
	// closedEpoch is both the publication gate and the admission-generation
	// token. Zero means "take the slow path"; non-zero means "CLOSED, and this
	// is your epoch". One atomic load answers both questions, which is what
	// makes an epoch available on a path that does not take the lock. A
	// separate atomic epoch would reintroduce a multi-load race, and a
	// mu-guarded int64 could not be read here at all.
	closedEpoch atomic.Uint64

	// fails is written only under mu; the success fast path reads it without
	// the lock, which is the only reason it is atomic.
	fails atomic.Int32

	mu             sync.Mutex
	phase          circuitPhase
	epoch          uint64
	openUntil      time.Time
	halfOpenUntil  time.Time
	probesInFlight int

	maxFails    int
	failTimeout time.Duration
	maxProbes   int

	// now is the clock seam. Tests substitute it to make transitions
	// deterministic; production never sets it.
	now func() time.Time

	// onTransition is called under mu on every state change, which is the only
	// place HALF_OPEN entry is observable at all. It must not call back into
	// this circuit: it is a counter increment, nothing more.
	onTransition func(BackendState)
}

// setTransitionHook installs the hook under mu, because every reader of it
// holds mu and a plain assignment would be a data race with a backend that is
// already taking traffic.
func (c *circuit) setTransitionHook(h func(BackendState)) {
	c.mu.Lock()
	c.onTransition = h
	c.mu.Unlock()
}

// transitionNotifierLocked captures a pending state-change callback under mu so
// callers can invoke it strictly after releasing mu (and any outer policy lock).
func (c *circuit) transitionNotifierLocked(to BackendState) func() {
	fn := c.onTransition
	if fn == nil {
		return nil
	}
	return func() { fn(to) }
}

func newCircuit(maxFails int, failTimeout time.Duration, maxProbes int) *circuit {
	if maxFails < 1 {
		maxFails = 1
	}
	if failTimeout <= 0 {
		failTimeout = 10 * time.Second
	}
	c := &circuit{
		phase:       phaseClosed,
		epoch:       1,
		maxFails:    maxFails,
		failTimeout: failTimeout,
		maxProbes:   maxProbes,
		now:         time.Now,
	}
	// Constructed CLOSED at epoch 1, so zero is never a live generation and is
	// unambiguous as the gate's sentinel.
	c.closedEpoch.Store(1)
	return c
}

// setLimits retunes the thresholds without disturbing accumulated state, which
// is what makes `max_fails` and `fail_timeout` hot-reloadable rather than
// pool-identity fields.
func (c *circuit) setLimits(maxFails int, failTimeout time.Duration, maxProbes int) {
	if maxFails < 1 {
		maxFails = 1
	}
	if failTimeout <= 0 {
		failTimeout = 10 * time.Second
	}
	c.mu.Lock()
	c.maxFails, c.failTimeout, c.maxProbes = maxFails, failTimeout, maxProbes
	c.mu.Unlock()
}

// admission is what a request carries from selection to result, so its outcome
// can be attributed to the generation that admitted it.
type admission struct {
	epoch uint64
	probe bool
}

// ok reports whether this admission came from a live generation. The zero value
// is not admitted, so a result reported without one is discarded.
func (a admission) ok() bool { return a.epoch != 0 }

// eligible reports whether the backend could take a request now, without
// claiming anything.
//
// Selection needs a look before it claims: the balancer chooses among
// candidates, and claiming a half-open probe slot for every candidate would
// spend the allowance on backends that are then not chosen.
func (c *circuit) eligible() bool {
	return c.sampleEligibility(false, nil)
}

func (c *circuit) sampleEligibility(checkExpiry bool, notifications *[]func()) bool {
	if c.closedEpoch.Load() != 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.phase {
	case phaseClosed:
		// The gate is conservative, never optimistic: it may still read zero
		// just after a close. Slower, not wrong.
		return true
	case phaseOpen:
		return !c.now().Before(c.openUntil)
	default:
		if checkExpiry {
			now := c.now()
			if !now.Before(c.halfOpenUntil) {
				if notifications != nil {
					if notify := c.openLocked(now); notify != nil {
						*notifications = append(*notifications, notify)
					}
				}
				return false
			}
		}
		return c.maxProbes <= 0 || c.probesInFlight < c.maxProbes
	}
}

// admit claims the right to send one request, returning the generation it
// belongs to. A zero admission means the circuit refused.
func (c *circuit) admit() admission {
	a, notify := c.admitQuiet()
	if notify != nil {
		notify()
	}
	return a
}

func (c *circuit) admitQuiet() (admission, func()) {
	if epoch := c.closedEpoch.Load(); epoch != 0 {
		return admission{epoch: epoch}, nil
	}

	var notify func()
	c.mu.Lock()
	now := c.now()
	var res admission
	switch c.phase {
	case phaseClosed:
		res = admission{epoch: c.epoch}

	case phaseOpen:
		if !now.Before(c.openUntil) {
			// The cooldown elapsed: this request becomes the first probe.
			c.phase = phaseHalfOpen
			c.probesInFlight = 1
			c.halfOpenUntil = now.Add(c.failTimeout)
			notify = c.transitionNotifierLocked(StateCircuitHalfOpen)
			res = admission{epoch: c.epoch, probe: true}
		}

	default: // phaseHalfOpen
		if !now.Before(c.halfOpenUntil) {
			// A probe may legitimately be a multi-hour gRPC stream, so
			// HALF_OPEN is bounded too: without this, one outstanding probe
			// pins the state forever, never closing and never re-opening. It
			// also bounds the one leak this design allows — an attempt
			// abandoned between admission and result never returns its slot.
			notify = c.openLocked(now)
		} else if c.maxProbes <= 0 || c.probesInFlight < c.maxProbes {
			c.probesInFlight++
			res = admission{epoch: c.epoch, probe: true}
		}
	}
	c.mu.Unlock()
	return res, notify
}

// success records a completed request, reporting whether this call is the one
// that returned the backend to rotation.
//
// The caller cannot derive that by sampling the gate before and after: with
// several probes in flight, two of them would both observe a zero-to-non-zero
// transition and both claim the recovery. Only the goroutine that ran
// closeLocked knows, and it knows under the lock.
func (c *circuit) success(a admission) bool {
	changed, notify := c.successQuiet(a)
	if notify != nil {
		notify()
	}
	return changed
}

func (c *circuit) successQuiet(a admission) (bool, func()) {
	if !a.ok() {
		return false, nil
	}
	// Same generation, gate open, no failures on record: nothing to write. This
	// is the common case, and it costs two atomic loads and no store — where
	// the previous code performed two unconditional stores on every success.
	if !a.probe && c.closedEpoch.Load() == a.epoch && c.fails.Load() == 0 {
		return false, nil
	}

	c.mu.Lock()
	if a.epoch != c.epoch {
		c.mu.Unlock()
		return false, nil
	}
	if a.probe {
		notify := c.closeLocked()
		c.mu.Unlock()
		return true, notify
	}
	c.fails.Store(0)
	c.mu.Unlock()
	return false, nil
}

// failure records a failed request and reports whether it took the backend out
// of rotation.
func (c *circuit) failure(a admission) bool {
	changed, notify := c.failureQuiet(a)
	if notify != nil {
		notify()
	}
	return changed
}

func (c *circuit) failureQuiet(a admission) (bool, func()) {
	if !a.ok() {
		return false, nil
	}
	c.mu.Lock()
	if a.epoch != c.epoch {
		c.mu.Unlock()
		return false, nil
	}
	if a.probe {
		notify := c.openLocked(c.now())
		c.mu.Unlock()
		return true, notify
	}
	if c.phase != phaseClosed {
		c.mu.Unlock()
		return false, nil
	}
	if int(c.fails.Add(1)) < c.maxFails {
		c.mu.Unlock()
		return false, nil
	}
	notify := c.openLocked(c.now())
	c.mu.Unlock()
	return true, notify
}

// releaseProbe returns a probe slot without deciding anything, for a request
// that was admitted but never reached the backend.
func (c *circuit) releaseProbe(a admission) {
	if !a.ok() || !a.probe {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a.epoch == c.epoch {
		c.releaseProbeLocked()
	}
}

func (c *circuit) releaseProbeLocked() {
	if c.probesInFlight > 0 {
		c.probesInFlight--
	}
}

// openLocked takes the backend out of rotation for a fresh failTimeout, from
// any phase. The gate is closed *before* the state mutates, so a request that
// read a non-zero gate linearizes before this transition rather than after it.
//
// Bumping the epoch is what makes every request admitted under the old
// generation harmless: their results arrive against an epoch that no longer
// matches and are discarded instead of clearing failures this transition is
// based on.
func (c *circuit) openLocked(now time.Time) func() {
	c.closedEpoch.Store(0)
	c.phase = phaseOpen
	c.openUntil = now.Add(c.failTimeout)
	c.probesInFlight = 0
	c.fails.Store(0)
	c.epoch++
	return c.transitionNotifierLocked(StateCircuitOpen)
}

// closeLocked establishes CLOSED and publishes the new generation *last*, so
// the gate is never non-zero for a generation that is not yet fully set up.
// The reverse interval — state CLOSED with the gate still zero — is intentional
// and merely costs those requests the slow path.
func (c *circuit) closeLocked() func() {
	c.phase = phaseClosed
	c.probesInFlight = 0
	c.openUntil = time.Time{}
	c.halfOpenUntil = time.Time{}
	c.fails.Store(0)
	c.epoch++
	c.closedEpoch.Store(c.epoch)
	return c.transitionNotifierLocked(StateAvailable)
}

// forceClose closes the circuit from outside the request path. The active
// health checker uses it on a transition to healthy: an out-of-band prover of
// liveness outranks stale traffic failures.
func (c *circuit) forceClose() bool {
	changed, notify := c.forceCloseQuiet()
	if notify != nil {
		notify()
	}
	return changed
}

func (c *circuit) forceCloseQuiet() (bool, func()) {
	c.mu.Lock()
	if c.phase == phaseClosed && c.fails.Load() == 0 {
		c.mu.Unlock()
		return false, nil
	}
	notify := c.closeLocked()
	c.mu.Unlock()
	return true, notify
}

// state reports the operator-facing verdict.
func (c *circuit) state() BackendState {
	if c.closedEpoch.Load() != 0 {
		return StateAvailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch c.phase {
	case phaseClosed:
		return StateAvailable
	case phaseOpen:
		if !c.now().Before(c.openUntil) {
			// The cooldown elapsed; the next request becomes a probe.
			return StateCircuitHalfOpen
		}
		return StateCircuitOpen
	default:
		return StateCircuitHalfOpen
	}
}

// CircuitStatus is a consistent point-in-time read of one backend's circuit.
//
// It exists because reading state, deadline and probe count through separate
// calls would take the lock three times and could interleave a transition
// between them, reporting a deadline that belongs to a phase the caller was
// never told about. An operator diagnosing a flapping backend would then be
// looking at a state that never existed.
type CircuitStatus struct {
	eligible bool
	State    BackendState
	// OpenUntil is when the cooldown ends. Zero unless State is circuit_open.
	OpenUntil time.Time
	// ProbesRemaining is how many more half-open probes may be admitted before
	// the circuit stops letting requests through to test recovery. Zero unless
	// State is circuit_half_open.
	ProbesRemaining int
	// Fails is the consecutive-failure count against MaxFails. It is what an
	// operator needs to tell a backend about to trip from one merely unlucky.
	Fails int
	// MaxFails and FailTimeout are the limits in force for this backend, which
	// may differ from the file on disk after a reload the operator has not seen.
	MaxFails    int
	FailTimeout time.Duration
}

// status reports the circuit's whole state under one acquisition of mu.
func (c *circuit) status() CircuitStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := CircuitStatus{
		Fails:       int(c.fails.Load()),
		MaxFails:    c.maxFails,
		FailTimeout: c.failTimeout,
	}
	switch {
	case c.phase == phaseClosed:
		st.State = StateAvailable
		st.eligible = true
	case c.phase == phaseOpen && c.now().Before(c.openUntil):
		st.State = StateCircuitOpen
		st.OpenUntil = c.openUntil
	default:
		// Either already half-open, or open with an elapsed cooldown, which is
		// the same thing to the next request: it becomes a probe.
		st.State = StateCircuitHalfOpen
		st.eligible = c.phase == phaseOpen ||
			(c.now().Before(c.halfOpenUntil) && (c.maxProbes <= 0 || c.probesInFlight < c.maxProbes))
		if r := c.maxProbes - c.probesInFlight; r > 0 {
			st.ProbesRemaining = r
		}
	}
	return st
}

// Attempt is one admitted use of a backend: the backend itself, plus the
// circuit generation that authorised it.
//
// It embeds *Backend so every existing field and method access still reads the
// same, which matters because the alternative — threading a second value
// through twenty-five result call sites across eight files — is exactly the
// kind of mechanical edit that goes wrong quietly.
//
// The generation is what makes a late result harmless. An ordinary request
// admitted while CLOSED may complete after the circuit has opened, recovered
// and closed again; without a token its stale success would clear live failures
// or its stale failure would count toward a fresh sequence.
type Attempt struct {
	*Backend
	adm admission
}

// Valid reports whether this attempt refers to a backend at all.
func (a Attempt) Valid() bool { return a.Backend != nil }
