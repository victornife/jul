// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"jul/internal/affinity"
)

// FallbackDispatch coordinates only first dispatch. After that, the chosen
// pool owns admission and every backend attempt, including permitted retries.
// Registry publication must activate or retire this pair before a new handler
// can dispatch through it. Two adjacent generations can briefly own the same
// pool during the handler publication handoff.
type FallbackDispatch struct {
	// Publication fences first dispatch while a reload updates both reused
	// pools. Queue waits never hold it.
	publication sync.RWMutex
	primary     *Pool
	fallback    *Pool
	state       fallbackRecovery
	live        bool
	done        chan struct{}
	now         func() time.Time
}

func (p *Pool) refreshClosedSince() {
	if p.dispatchOwners.Load() == 0 || !p.Dynamic() {
		return
	}
	for _, b := range p.Backends() {
		if !b.Maintenance() && b.ActiveHealthy() && b.circuit.closedEpoch.Load() != 0 {
			if p.closedSince.IsZero() {
				p.closedSince = time.Now()
			}
			return
		}
	}
	p.closedSince = time.Time{}
}

func newFallbackDispatch(primary, fallback *Pool) (*FallbackDispatch, error) {
	if primary == nil || fallback == nil || !primary.Dynamic() || fallback.Dynamic() || primary.scheme != fallback.scheme {
		return nil, errors.New("fallback dispatch requires a dynamic primary and a static fallback using the same scheme")
	}
	return &FallbackDispatch{primary: primary, fallback: fallback, now: time.Now, done: make(chan struct{})}, nil
}

func (d *FallbackDispatch) activate() {
	d.primary.updateMu.Lock()
	d.fallback.updateMu.Lock()
	defer d.unlock()
	d.live = true
	d.primary.dispatchOwners.Add(1)
	d.fallback.dispatchOwners.Add(1)
	d.primary.refreshClosedSince()
}

func (d *FallbackDispatch) retire() {
	d.primary.updateMu.Lock()
	d.fallback.updateMu.Lock()
	defer d.unlock()
	if !d.live {
		return
	}
	d.live = false
	close(d.done)
	d.fallback.dispatchOwners.Add(-1)
	if d.primary.dispatchOwners.Add(-1) == 0 {
		d.primary.closedSince = time.Time{}
	}
}

func (d *FallbackDispatch) unlock() {
	d.fallback.updateMu.Unlock()
	d.primary.updateMu.Unlock()
}

// FallbackStatus describes the policy for a new dispatch, not the status of
// an application response or a count of admitted requests.
type FallbackStatus struct {
	Upstream          string
	State             string
	ObservedAt        time.Time
	ActivatedAt       time.Time
	PrimaryReadySince time.Time
	DiscoveryState    string
	DiscoveryOutcome  DiscoveryOutcome
}

func (d *FallbackDispatch) status() *FallbackStatus {
	if d == nil {
		return nil
	}
	d.publication.RLock()
	defer d.publication.RUnlock()
	d.primary.discoveryMu.Lock()
	defer d.primary.discoveryMu.Unlock()
	d.primary.updateMu.Lock()
	d.fallback.updateMu.Lock()
	defer d.unlock()
	if !d.live {
		return nil
	}
	state := d.state
	now := d.now()
	group := state.selectGroup(now, d.primary.closedSince, hasEligibleMember(d.primary.Backends(), nil), hasEligibleMember(d.fallback.Backends(), nil))
	progress := d.primary.discoveryProgress
	discoveryState := progress.MemberSource
	switch {
	case !progress.EmptyInstalledAt.IsZero():
		discoveryState = "authoritative_empty"
	case len(d.primary.Backends()) == 0:
		discoveryState = "unobserved"
	case progress.Outcome != "" && !progress.Outcome.Accepted(), discoveryState == "previous_worker":
		discoveryState = "retained"
	case discoveryState == "":
		discoveryState = "configured_seed"
	}
	return &FallbackStatus{
		Upstream: d.fallback.name, State: string(group), ObservedAt: now,
		ActivatedAt: d.state.activatedAt, PrimaryReadySince: d.primary.closedSince,
		DiscoveryState: discoveryState, DiscoveryOutcome: progress.Outcome,
	}
}

func (d *FallbackDispatch) chooseLocked(state *fallbackRecovery, reserve []*Backend, notifications *[]func()) (*Pool, error) {
	if !d.live {
		return nil, ErrRetired
	}
	now := d.now()
	group := state.selectGroup(now, d.primary.closedSince, hasEligibleMember(d.primary.Backends(), notifications), hasEligibleMember(reserve, notifications))
	switch group {
	case fallbackNeither:
		return nil, ErrNoAvailableBackend
	case fallbackStandby, fallbackStabilizing:
		return d.fallback, nil
	default:
		return d.primary, nil
	}
}

func hasEligibleMember(members []*Backend, notifications *[]func()) bool {
	for _, b := range members {
		if b.dispatchEligible(notifications) {
			return true
		}
	}
	return false
}

func (d *FallbackDispatch) reserveView(ctx context.Context) (members []*Backend, epoch *[]*Backend, balancer Balancer) {
	current := d.fallback.backends.Load()
	if s := snapshotFrom(ctx, d.fallback.name, d.fallback.scheme); s != nil && s.pool == d.fallback && s.memberEpoch != nil {
		return dispatchMembers(s.memberEpoch, current), s.memberEpoch, s.balancer
	}
	return *current, current, d.fallback.balancer
}

// Restrict new claims to members present in both epochs. Pointer identity
// distinguishes a surviving member from one removed and later re-added.
func dispatchMembers(frozen, current *[]*Backend) []*Backend {
	if frozen == current {
		return *current
	}
	if len(*frozen) == 0 || len(*current) == 0 {
		return nil
	}
	installed := make(map[*Backend]struct{}, len(*current))
	for _, b := range *current {
		installed[b] = struct{}{}
	}
	var members []*Backend
	for _, b := range *frozen {
		if _, ok := installed[b]; ok {
			members = append(members, b)
		}
	}
	return members
}

// Reserve obtains a pool slot before pacing or body reads. It does not claim
// a backend or activate recovery, and waits outside the publication fence.
func (d *FallbackDispatch) Reserve(ctx context.Context, retire <-chan struct{}) (DispatchReservation, error) {
	if err := dispatchContextError(ctx, retire); err != nil {
		return DispatchReservation{}, err
	}
	d.publication.RLock()
	d.primary.updateMu.Lock()
	d.fallback.updateMu.Lock()
	state := d.state
	var notifications []func()
	members, _, _ := d.reserveView(ctx)
	p, err := d.chooseLocked(&state, members, &notifications)
	d.unlock()
	d.publication.RUnlock()
	for _, notify := range notifications {
		notify()
	}
	if err != nil {
		return DispatchReservation{}, err
	}
	if err := p.admission.acquirePaired(ctx, retire, d.done); err != nil {
		return DispatchReservation{}, &DispatchRefusal{Pool: p, cause: err}
	}
	return DispatchReservation{pool: p, pair: d, retire: retire}, nil
}

// DispatchRefusal identifies the selected pool even when no backend was claimed.
type DispatchRefusal struct {
	Pool  *Pool
	cause error
}

func (e *DispatchRefusal) Error() string { return e.cause.Error() }
func (e *DispatchRefusal) Unwrap() error { return e.cause }

// DispatchReservation belongs to one HTTP exchange and is not shared across
// goroutines. The handler releases it even if no backend was claimed.
type DispatchReservation struct {
	pool    *Pool
	pair    *FallbackDispatch
	retire  <-chan struct{}
	claimed bool
}

func (s *DispatchReservation) Release() {
	if s.pool != nil {
		s.pool.admission.Release()
		s.pool = nil
	}
}

// DispatchAdmission ties the first backend claim to its pool and affinity key.
// The request owner releases the pool's admission; the retry driver takes
// ownership of Attempt.
type DispatchAdmission struct {
	Pool           *Pool
	Attempt        Attempt
	Key            affinity.Key
	pair           *FallbackDispatch
	retire         <-chan struct{}
	frozen         *[]*Backend
	frozenBalancer Balancer
}

func (a *DispatchAdmission) retryRetired() bool {
	return handlerRetired(a.retire) || handlerRetired(a.pair.done)
}

func dispatchContextError(ctx context.Context, retire <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if handlerRetired(retire) {
		return ErrRetired
	}
	return nil
}

func handlerRetired(retire <-chan struct{}) bool {
	select {
	case <-retire:
		return true
	default:
		return false
	}
}

// Claim linearizes first dispatch against configuration and eligibility. If
// the pool changed since Reserve, transfer the slot only if the new pool has
// room now; never join another queue while holding a pacing reservation.
func (s *DispatchReservation) Claim(r *http.Request) (admitted DispatchAdmission, err error) {
	if s.pool == nil || s.claimed {
		return DispatchAdmission{}, errors.New("fallback dispatch requires an unused reservation")
	}
	s.claimed = true
	d := s.pair
	var notifications []func()
	d.publication.RLock()
	d.primary.updateMu.Lock()
	d.fallback.updateMu.Lock()
	var release *Pool
	defer func() {
		d.unlock()
		d.publication.RUnlock()
		if release != nil {
			release.admission.Release()
		}
		for _, notify := range notifications {
			notify()
		}
		if admitted.Pool != nil && admitted.Pool.Hashing() {
			admitted.Pool.observeKey(admitted.Key)
		}
	}()
	if err := dispatchContextError(r.Context(), s.retire); err != nil {
		return DispatchAdmission{}, &DispatchRefusal{Pool: s.pool, cause: err}
	}
	state := d.state
	reserveMembers, reserveEpoch, reserveBalancer := d.reserveView(r.Context())
	p, err := d.chooseLocked(&state, reserveMembers, &notifications)
	if err != nil {
		return DispatchAdmission{}, &DispatchRefusal{Pool: s.pool, cause: err}
	}
	if p != s.pool {
		if !p.admission.claim(p.Policy().MaxActiveRequests()) {
			return DispatchAdmission{}, &DispatchRefusal{Pool: p, cause: ErrOverloaded}
		}
		release, s.pool = s.pool, p
	}
	key := p.hash.FromRequest(r)
	members, balancer := p.Backends(), p.balancer
	if p == d.fallback {
		members, balancer = reserveMembers, reserveBalancer
	}
	at, err := selectBackendWithNotifications(members, balancer, p.Policy().MaxActivePerBackend(), nil, key, &notifications)
	if err != nil {
		return DispatchAdmission{}, &DispatchRefusal{Pool: p, cause: err}
	}
	d.state = state
	admitted = DispatchAdmission{Pool: p, Attempt: at, Key: key, pair: d, retire: s.retire}
	if p == d.fallback {
		admitted.frozen, admitted.frozenBalancer = reserveEpoch, reserveBalancer
	}
	return admitted, nil
}

func (d *FallbackDispatch) pickRetry(ctx context.Context, owner *DispatchAdmission, key affinity.Key, tried map[BackendIdentity]struct{}) (Attempt, error) {
	p := owner.Pool
	d.publication.RLock()
	p.updateMu.Lock()
	var notifications []func()
	var at Attempt
	err := ctx.Err()
	if err == nil && owner.retryRetired() {
		err = ErrRetired
	}
	if err == nil {
		current := p.backends.Load()
		members, balancer := *current, p.balancer
		if owner.frozen != nil {
			members, balancer = dispatchMembers(owner.frozen, current), owner.frozenBalancer
			if len(members) != 0 && balancer == p.balancer && owner.frozen != current {
				balancer = p.newBalancer()
			}
		}
		at, err = selectBackendWithNotifications(members, balancer, p.Policy().MaxActivePerBackend(), tried, key, &notifications)
	}
	p.updateMu.Unlock()
	d.publication.RUnlock()
	for _, notify := range notifications {
		notify()
	}
	return at, err
}
