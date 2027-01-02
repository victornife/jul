// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// MemberDrainMaximumWait bounds the operator's process-local observation window.
const MemberDrainMaximumWait = 24 * time.Hour

const (
	MemberDrainObserve      = "observe"
	MemberDrainForce        = "force"
	memberDrainClosingBound = 2 * time.Second
)

var (
	ErrDrainMember     = errors.New("member must be an unambiguous serving static HTTP member in maintenance")
	ErrDrainGeneration = errors.New("member maintenance generation changed")
	ErrDrainRequest    = errors.New("invalid member drain operation")
	ErrDrainConflict   = errors.New("member already has an operation for this maintenance generation")
)

// MemberDrainStatus is process-local evidence for one logical configured member.
// A missing status is not evidence that the member has no exchanges. SafeToStop
// is true only for the current withdrawn generation with zero admitted attempts.
// Forced counts attempts targeted by the operation that have subsequently left
// admission; it does not assert a clean protocol close handshake.
type MemberDrainStatus struct {
	Generation     string `json:"generation"`
	Operation      string `json:"operation,omitempty"`
	Mode           string `json:"mode,omitempty"`
	State          string `json:"state"`
	Inflight       int64  `json:"in_flight"`
	Natural        int64  `json:"natural_completions"`
	Forced         int64  `json:"forced_completions"`
	RemainingMS    *int64 `json:"remaining_ms,omitempty"`
	SafeToStop     bool   `json:"safe_to_stop"`
	ForceSupported bool   `json:"force_supported"`
	Reason         string `json:"reason,omitempty"`
}

type drainKey struct{ pool, network, address string }

type drainOperation struct {
	members        map[*Backend]string
	generation     string
	id             string
	previous       string
	mode           string
	wait           time.Duration
	deadline       time.Time
	state, reason  string
	initial        int64
	forceSupported bool
	retired        []*Backend
	timer          *time.Timer
	logger         *slog.Logger
}

// drainAttempt is an HTTP dispatch's exclusively owned retirement callback.
// The mutex serializes completion against retirement, so a failed/retried
// exchange cannot be retired after its attempt owner has been released.
type drainAttempt struct {
	mu        sync.Mutex
	retire    func(time.Time, time.Time)
	forced    string
	completed bool
}

func (a *drainAttempt) force(generation string, grace, bound time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.retire == nil || a.forced != "" {
		return false
	}
	a.forced = generation
	a.retire(grace, bound)
	return true
}

// TrackHTTPDrain attaches the retirement callback for an admitted HTTP attempt.
// Detach disarms retirement before retries/abandonment (an old attempt must
// never cancel a new attempt). Complete atomically removes the owner, records
// targeted completion, and releases admission exactly once.
func (b *Backend) TrackHTTPDrain(retire func(time.Time, time.Time)) (detach, complete func(), forced func() bool) {
	a := &drainAttempt{retire: retire}
	b.drainMu.Lock()
	if b.drainAttempts == nil {
		b.drainAttempts = make(map[*drainAttempt]struct{})
	}
	b.drainAttempts[a] = struct{}{}
	if b.drainForcing && b.Maintenance() && time.Now().Before(b.drainBound) {
		a.force(b.drainGeneration, b.drainGrace, b.drainBound)
	}
	b.drainMu.Unlock()
	return func() {
			b.drainMu.Lock()
			a.mu.Lock()
			a.retire = nil
			a.mu.Unlock()
			b.drainMu.Unlock()
		}, func() {
			b.drainMu.Lock()
			defer b.drainMu.Unlock()
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.completed {
				return
			}
			a.completed = true
			delete(b.drainAttempts, a)
			a.retire = nil
			if a.forced != "" && a.forced == b.drainGeneration {
				b.drainForced++
			}
			b.releaseLocked()
		}, func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.forced != ""
		}
}

func (b *Backend) setMemberIntent(maintenance, backup bool) {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if b.Maintenance() != maintenance || b.Backup() != backup {
		b.drainGeneration = ""
		b.drainForcing = false
		b.drainGrace, b.drainBound = time.Time{}, time.Time{}
		b.drainZeroAt = time.Time{}
		if maintenance && b.Inflight() == 0 {
			b.drainZeroAt = time.Now()
		}
		b.drainForced = 0
	}
	b.maintenance.Store(maintenance)
	b.backup.Store(backup)
}

func (b *Backend) memberGeneration() string {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if b.drainGeneration == "" {
		b.drainGeneration = rand.Text()
		if b.Inflight() == 0 && b.drainZeroAt.IsZero() {
			b.drainZeroAt = time.Now()
		}
	}
	return b.drainGeneration
}

func (b *Backend) forceMember(generation string, grace, bound time.Time) {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if b.drainGeneration != generation || !b.Maintenance() {
		return
	}
	b.drainForcing = true
	b.drainGrace, b.drainBound = grace, bound
	for a := range b.drainAttempts {
		a.force(b.drainGeneration, b.drainGrace, b.drainBound)
	}
}

func (b *Backend) stopMemberForce(generation string) {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if b.drainGeneration == generation {
		b.drainForcing = false
	}
}

func (b *Backend) memberCounts() (int64, int64) {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	return b.Inflight(), b.drainForced
}

// MarkDrainForceUnsupported records a staged native gRPC consumer. It changes
// no live policy until publication, and is conservative for mixed-use pools.
func (r *Registry) MarkDrainForceUnsupported(p *Pool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, entry := range r.staged {
		if entry.pool == p {
			entry.drainForceUnsupported = true
		}
	}
}

func (r *Registry) drainForceUnsupportedLocked(pool string) bool {
	for key, entry := range r.live {
		if key.name == pool && entry.drainForceUnsupported {
			return true
		}
	}
	return false
}

// Keep former logical members visible until their previously admitted work
// finishes. They are never targets of a new generation's forced operation.
func (r *Registry) drainMemberSnapshotLocked() map[drainKey][]*Backend {
	out := make(map[drainKey][]*Backend)
	for key, entry := range r.live {
		if !entry.pool.TracksMemberDrain() {
			continue
		}
		for _, b := range entry.pool.Backends() {
			k := drainKey{key.name, b.Network, b.Address}
			out[k] = append(out[k], b)
		}
	}
	return out
}

func (r *Registry) retireDrainMembersLocked(previous map[drainKey][]*Backend) {
	current := r.drainMemberSnapshotLocked()
	if r.retiredDrainMembers == nil {
		r.retiredDrainMembers = make(map[drainKey][]*Backend)
	}
	for k, members := range previous {
		for _, b := range members {
			found := false
			for _, cur := range current[k] {
				if cur == b {
					found = true
					break
				}
			}
			if !found {
				b.setMemberIntent(true, b.Backup())
				if b.Inflight() > 0 {
					r.retiredDrainMembers[k] = append(r.retiredDrainMembers[k], b)
				}
			}
		}
	}
	for key, members := range r.retiredDrainMembers {
		keep := members[:0]
		for _, b := range members {
			if b.Inflight() > 0 {
				keep = append(keep, b)
			}
		}
		if len(keep) == 0 {
			delete(r.retiredDrainMembers, key)
		} else {
			r.retiredDrainMembers[key] = keep
		}
	}
}

func (d *drainOperation) completedBy(deadline time.Time) bool {
	check := func(b *Backend) bool {
		b.drainMu.Lock()
		defer b.drainMu.Unlock()
		return b.Inflight() == 0 && !b.drainZeroAt.IsZero() && !b.drainZeroAt.After(deadline)
	}
	for b := range d.members {
		if !check(b) {
			return false
		}
	}
	for _, b := range d.retired {
		if !check(b) {
			return false
		}
	}
	return true
}

func (d *drainOperation) counts() (inflight, forced int64) {
	inflight, forced = drainCounts(d.members)
	for _, b := range d.retired {
		inflight += b.Inflight()
	}
	return inflight, forced
}

func (d *drainOperation) retiredActive() bool {
	for _, b := range d.retired {
		if b.Inflight() > 0 {
			return true
		}
	}
	return false
}

func (r *Registry) drainMembersLocked(key drainKey) (map[*Backend]string, error) {
	members := make(map[*Backend]string)
	for k, entry := range r.live {
		if k.name != key.pool {
			continue
		}
		if !entry.pool.TracksMemberDrain() || entry.discovery || (k.scheme != "http" && k.scheme != "https") {
			return nil, ErrDrainMember
		}
		var match *Backend
		for _, b := range entry.pool.Backends() {
			if b.Network != key.network || b.Address != key.address {
				continue
			}
			if match != nil || !b.Maintenance() {
				return nil, ErrDrainMember
			}
			match = b
		}
		if match == nil {
			return nil, ErrDrainMember
		}
		members[match] = match.memberGeneration()
	}
	if len(members) == 0 {
		return nil, ErrDrainMember
	}
	return members, nil
}

func sameDrainMembers(left, right map[*Backend]string) bool {
	if len(left) != len(right) {
		return false
	}
	for b, gen := range left {
		if right[b] != gen {
			return false
		}
	}
	return true
}

func (d *drainOperation) stop(state, reason string) {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	for b, generation := range d.members {
		b.stopMemberForce(generation)
	}
	wasActive := d.state == "waiting" || d.state == "closing"
	d.state, d.reason = state, reason
	if wasActive && d.logger != nil {
		inflight, forced := d.counts()
		// The operation ID correlates this terminal outcome with the admin
		// authorization audit event; do not log addresses or session IDs.
		d.logger.Info("upstream member drain outcome", "operation", d.id,
			"generation", d.generation, "mode", d.mode, "state", state,
			"reason", reason, "in_flight", inflight, "forced_completions", forced,
			"natural_completions", max(0, d.initial-inflight-forced))
	}
}

func drainCounts(members map[*Backend]string) (inflight, forced int64) {
	for b := range members {
		active, targeted := b.memberCounts()
		inflight += active
		forced += targeted
	}
	return inflight, forced
}

// reconcileDrainsLocked is called only at successful configuration publication,
// never while preparing a candidate. Replacement, role change, resume and
// removal invalidate the old generation, including any queued timer callback.
func (r *Registry) reconcileDrainsLocked() {
	for key, d := range r.memberDrains {
		members, err := r.drainMembersLocked(key)
		if err != nil || !sameDrainMembers(d.members, members) {
			d.stop("cancelled", "member_changed")
			delete(r.memberDrains, key)
		} else if r.drainForceUnsupportedLocked(key.pool) {
			d.stop("cancelled", "unsupported_consumer")
			delete(r.memberDrains, key)
		}
	}
}

// resumeMemberDrainTimersLocked releases callbacks held by paired publication.
func (r *Registry) resumeMemberDrainTimersLocked() {
	r.memberDrainPublication = false
	r.reconcileDrainsLocked()
	for key, d := range r.memberDrains {
		if d.timer == nil && (d.state == "waiting" || d.state == "closing") {
			d.timer = time.AfterFunc(max(0, time.Until(d.deadline)), func() { r.expireMemberDrain(key, d) })
		}
	}
}

func (r *Registry) drainLocked(key drainKey) (*drainOperation, error) {
	if r.memberDrainPublication {
		return nil, ErrDrainGeneration
	}
	// Native gRPC has not qualified terminal exchange ownership: even a
	// zero admission count is not safe-to-stop evidence for a mixed pool.
	if r.drainForceUnsupportedLocked(key.pool) {
		return nil, ErrDrainMember
	}
	members, err := r.drainMembersLocked(key)
	if err != nil {
		return nil, err
	}
	if r.memberDrains == nil {
		r.memberDrains = make(map[drainKey]*drainOperation)
	}
	if d := r.memberDrains[key]; d != nil {
		if sameDrainMembers(d.members, members) {
			d.forceSupported = !r.drainForceUnsupportedLocked(key.pool) && !d.retiredActive()
			return d, nil
		}
		d.stop("cancelled", "member_changed")
	}
	d := &drainOperation{members: members, generation: rand.Text(), state: "graceful", logger: r.opts.Logger, retired: append([]*Backend(nil), r.retiredDrainMembers[key]...)}
	d.initial, _ = d.counts()
	d.forceSupported = !r.drainForceUnsupportedLocked(key.pool) && !d.retiredActive()
	r.memberDrains[key] = d
	return d, nil
}

func (d *drainOperation) status(now time.Time) MemberDrainStatus {
	inflight, forced := d.counts()
	if inflight == 0 && (d.state == "waiting" || d.state == "closing") {
		if d.completedBy(d.deadline) {
			d.stop("complete", "")
		} else if !now.Before(d.deadline) {
			d.stop("incomplete", "deadline_exceeded")
		}
	}
	s := MemberDrainStatus{Generation: d.generation, Operation: d.id, Mode: d.mode, State: d.state, Inflight: inflight,
		Natural: max(0, d.initial-inflight-forced), Forced: forced, SafeToStop: inflight == 0, ForceSupported: d.forceSupported, Reason: d.reason}
	if d.state == "graceful" && inflight == 0 {
		s.State = "drained"
	}
	if d.state == "waiting" || d.state == "closing" {
		ms := max(0, d.deadline.Sub(now).Milliseconds())
		s.RemainingMS = &ms
	}
	return s
}

// MemberDrain reports the current process-local maintenance generation.
func (r *Registry) MemberDrain(pool, rawAddress string) (MemberDrainStatus, error) {
	network, address := ParseSocketAddress(rawAddress)
	r.mu.Lock()
	defer r.mu.Unlock()
	d, err := r.drainLocked(drainKey{pool, network, address})
	if err != nil {
		return MemberDrainStatus{}, err
	}
	return d.status(time.Now()), nil
}

// StartMemberDrain initiates a bounded observation or explicitly authorized
// force operation for already-published maintenance. Identical retries return
// the existing operation, never an extended or rearmed deadline. Authorization
// of the force mode belongs to the calling administrative surface.
func (r *Registry) StartMemberDrain(pool, rawAddress, generation, mode string, wait time.Duration, previous string) (MemberDrainStatus, error) {
	if wait <= 0 || wait > MemberDrainMaximumWait || (mode != MemberDrainObserve && mode != MemberDrainForce) {
		return MemberDrainStatus{}, ErrDrainRequest
	}
	network, address := ParseSocketAddress(rawAddress)
	key := drainKey{pool, network, address}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, err := r.drainLocked(key)
	if err != nil {
		return MemberDrainStatus{}, err
	}
	if generation != d.generation {
		return MemberDrainStatus{}, ErrDrainGeneration
	}
	if mode == MemberDrainForce && (!d.forceSupported || r.drainForceUnsupportedLocked(pool)) {
		return MemberDrainStatus{}, ErrDrainMember
	}
	if d.id != "" {
		if d.mode == mode && d.wait == wait && d.previous == previous {
			return d.status(time.Now()), nil
		}
		current := d.status(time.Now())
		// Escalation is an explicit compare-and-swap against a terminal
		// non-destructive operation, never an implicit timeout policy.
		if mode != MemberDrainForce || previous != d.id || d.mode != MemberDrainObserve ||
			(current.State != "incomplete" && current.State != "cancelled") {
			return MemberDrainStatus{}, ErrDrainConflict
		}
		// A new pointer also fences any queued callback of the old operation.
		d = &drainOperation{members: d.members, generation: d.generation, retired: d.retired, forceSupported: d.forceSupported, logger: d.logger}
		r.memberDrains[key] = d
	} else if previous != "" {
		return MemberDrainStatus{}, ErrDrainConflict
	}
	d.id, d.mode, d.wait, d.state, d.previous = rand.Text(), mode, wait, "waiting", previous
	d.initial, _ = d.counts()
	d.deadline = time.Now().Add(wait)
	d.timer = time.AfterFunc(wait, func() { r.expireMemberDrain(key, d) })
	return d.status(time.Now()), nil
}

func (r *Registry) expireMemberDrain(key drainKey, d *drainOperation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.memberDrains[key] != d || (d.state != "waiting" && d.state != "closing") {
		return
	}
	if r.memberDrainPublication {
		d.timer = nil
		return
	}
	members, err := r.drainMembersLocked(key)
	if err != nil || !sameDrainMembers(d.members, members) {
		d.stop("cancelled", "member_changed")
		delete(r.memberDrains, key)
		return
	}
	if d.status(time.Now()).SafeToStop {
		return
	}
	if d.state == "closing" || d.mode == MemberDrainObserve {
		d.stop("incomplete", "deadline_exceeded")
		return
	}
	d.state = "closing"
	grace := d.deadline.Add(time.Second)
	d.deadline = d.deadline.Add(memberDrainClosingBound)
	if !time.Now().Before(d.deadline) {
		d.stop("incomplete", "deadline_exceeded")
		return
	}
	for b, generation := range d.members {
		b.forceMember(generation, grace, d.deadline)
	}
	d.timer = time.AfterFunc(time.Until(d.deadline), func() { r.expireMemberDrain(key, d) })
}

// CancelMemberDrain disarms only an operation that has not begun termination.
// Already initiated protocol closure cannot be undone.
func (r *Registry) CancelMemberDrain(pool, rawAddress, generation, operation string) (MemberDrainStatus, error) {
	network, address := ParseSocketAddress(rawAddress)
	r.mu.Lock()
	defer r.mu.Unlock()
	d, err := r.drainLocked(drainKey{pool, network, address})
	if err != nil {
		return MemberDrainStatus{}, err
	}
	if d.generation != generation {
		return MemberDrainStatus{}, ErrDrainGeneration
	}
	if operation == "" || d.id != operation {
		return MemberDrainStatus{}, ErrDrainConflict
	}
	switch d.state {
	case "waiting":
		d.stop("cancelled", "operator_cancelled")
	case "closing":
		return d.status(time.Now()), ErrDrainConflict
	}
	return d.status(time.Now()), nil
}
