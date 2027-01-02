// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"crypto/sha256"
	"time"

	"jul/internal/affinity"
	"jul/internal/backendtls"
	"jul/internal/config"
)

// MemberHealth reports separate active-probe and passive-circuit observations.
type MemberHealth struct {
	Identity             BackendIdentity
	ProbeAt              time.Time
	ProbePassed          bool
	ProbeHTTPStatus      int
	ProbeDirectPasses    uint64
	ProbeDirectFailures  uint64
	ProbeDirectPassSince time.Time
	ProbeDirectFailSince time.Time
	Active               string
	Circuit              BackendState
	AtCapacity           bool
	Maintenance          bool
	Backup               bool
	Eligible             bool
	probePolicy          [sha256.Size]byte
	directHTTP           bool
}

// MatchesHTTPProbe binds a response received without redirects to the checker's
// settings. Callers must also check freshness, member identity and the pool fence.
func (m MemberHealth) MatchesHTTPProbe(cfg config.HealthCheckConfig) bool {
	if !cfg.Enabled || m.ProbeAt.IsZero() || m.ProbeHTTPStatus == 0 || !m.directHTTP {
		return false
	}
	params := healthParamsFrom(cfg)
	return params.typ == "http" && m.probePolicy == healthParamsID(params)
}

type PoolHealth struct {
	Members                             []MemberHealth
	Total                               int
	Dynamic                             bool
	Interval                            time.Duration
	Superseded                          bool
	ActiveRequests, MaxActiveRequests   int64
	PendingRequests, MaxPendingRequests int64
	TLSEvidence                         *backendtls.TransportEvidence
	Discovery                           DiscoveryProgress
	Fallback                            *FallbackStatus
}

// ReadHealth reads only this published pool's membership, without reserving
// capacity or half-open probe slots. The returned fence checks membership
// again in constant time without retaining a lock across the read.
func (s *PoolSnapshot) ReadHealth(limit int) (PoolHealth, func() bool) {
	return s.readHealth(limit, false)
}

func (s *PoolSnapshot) ReadDiscoveryHealth(limit int) (PoolHealth, func() bool) {
	return s.readHealth(limit, s.dynamic)
}

func (s *PoolSnapshot) readHealth(limit int, discovery bool) (PoolHealth, func() bool) {
	p := s.pool
	members := s.backends
	var progress DiscoveryProgress
	var epoch *[]*Backend
	if discovery {
		p.discoveryMu.Lock()
		epoch, progress = p.backends.Load(), p.discoveryProgress
		p.discoveryMu.Unlock()
	} else {
		epoch = p.backends.Load()
	}
	if s.dynamic {
		members = *epoch
	}
	policy := p.Policy()
	probeTLS := p.probeTLS.Load()
	current := func() bool {
		select {
		case <-p.Done():
			return false
		default:
			if discovery {
				p.discoveryMu.Lock()
				defer p.discoveryMu.Unlock()
				if p.discoveryProgress != progress {
					return false
				}
			}
			return p.backends.Load() == epoch && p.Policy() == policy && p.probeTLS.Load() == probeTLS
		}
	}
	if !s.dynamic && s.memberEpoch != epoch {
		// The frozen view need not be ordered like the new set. Do not infer
		// which individual members were removed from a pointer or index mismatch.
		return PoolHealth{Total: len(members), Superseded: true}, current
	}
	out := PoolHealth{
		Members: make([]MemberHealth, 0, min(len(members), max(0, limit))),
		Total:   len(members), Dynamic: s.dynamic, Interval: time.Duration(p.probeInterval.Load()),
		Discovery:      progress,
		Fallback:       s.fallback.status(),
		TLSEvidence:    probeTLS,
		ActiveRequests: p.admission.Active(), MaxActiveRequests: policy.MaxActiveRequests(),
		PendingRequests: p.admission.Pending(), MaxPendingRequests: int64(policy.MaxPendingRequests()),
	}
	capacity := policy.MaxActivePerBackend()
	// Saturation does not relinquish the primary tier. A partial member
	// observation cannot establish that standby is eligible.
	primaryEligible := len(members) > cap(out.Members)
	for _, b := range members[:cap(out.Members)] {
		active := b.ActiveHealthy()
		probe := b.lastProbe.Load()
		circuit := b.circuit.status()
		m := MemberHealth{Identity: b.Identity(), Circuit: circuit.State, Active: "pending"}
		switch {
		case out.Interval == 0:
			m.Active = "disabled"
		case probe != nil:
			m.ProbeAt, m.ProbePassed, m.ProbeHTTPStatus = probe.at, probe.passed, probe.httpStatus
			m.probePolicy = probe.policy
			m.directHTTP = probe.directHTTP
			m.ProbeDirectPasses, m.ProbeDirectFailures = probe.directPasses, probe.directFailures
			m.ProbeDirectPassSince, m.ProbeDirectFailSince = probe.directPassSince, probe.directFailSince
			if active == probe.healthy {
				m.Active = "healthy"
				if !active {
					m.Active = "unhealthy"
				}
			}
		}
		m.AtCapacity = capacity > 0 && b.Inflight() >= capacity
		m.Maintenance = b.Maintenance()
		m.Backup = b.Backup()
		tierEligible := !m.Maintenance && active && circuit.eligible
		primaryEligible = primaryEligible || (!m.Backup && tierEligible)
		m.Eligible = tierEligible && !m.AtCapacity
		out.Members = append(out.Members, m)
	}
	if primaryEligible {
		for i := range out.Members {
			if out.Members[i].Backup {
				out.Members[i].Eligible = false
			}
		}
	}
	return out, current
}

// PoolSnapshot is an immutable point-in-time view of a pool's backend set and
// selection parameters. It is embedded in request context by the factory's
// generation-scoped snapshot middleware so an in-flight request never observes
// backends introduced by a later reload (R5-05). Backends are shared pointers
// with the live pool so passive/active health state and in-flight counters
// remain coherent for the request's lifetime.
//
// Discovery-owned pools are special: their backend set is refreshed by a
// background refresher, so a snapshot for a dynamic pool delegates backend
// selection to the live pool at request time. This keeps in-flight requests
// on the converged backend view instead of freezing them to a stale seed.
type PoolSnapshot struct {
	key         PoolSnapshotKey
	strategy    string
	backends    []*Backend
	memberEpoch *[]*Backend
	balancer    Balancer
	fallback    *FallbackDispatch

	// pool is the live pool this snapshot was captured from. For dynamic pools
	// it is used to serve request-time backend views.
	pool *Pool
	// dynamic is true when the snapshot belongs to a discovery-owned pool.
	dynamic bool
}

// Pick selects an available backend from the snapshot, mirroring Pool.Pick.
func (s *PoolSnapshot) Pick() (Attempt, error) {
	return s.pickKeyed(affinity.Key{}, nil)
}

// pick selects an available backend from the snapshot, mirroring Pool.Pick.
func (s *PoolSnapshot) pick() (Attempt, error) {
	return s.pickKeyed(affinity.Key{}, nil)
}

// pickKeyed selects an available backend from the snapshot for key, skipping
// any backend whose stable identity is in excluded. It returns
// ErrNoAvailableBackend when every available backend is excluded. For dynamic
// pools it delegates to the live pool so discovery convergence is visible to
// each request.
func (s *PoolSnapshot) pickKeyed(key affinity.Key, excluded map[BackendIdentity]struct{}) (Attempt, error) {
	if s.dynamic {
		return s.pool.pickKeyed(key, excluded)
	}
	// The live pool owns the policy even for a frozen snapshot: a resilience
	// reload swaps a pointer without rebuilding the pool, so a per-backend limit
	// takes effect on in-flight generations too.
	return selectBackend(s.backends, s.balancer, s.pool.Policy().MaxActivePerBackend(), excluded, key)
}

// Backends returns the snapshot's backend set. The returned slice must not be
// modified by callers. For dynamic pools this returns the live pool's current
// backend set.
func (s *PoolSnapshot) Backends() []*Backend {
	if s.dynamic {
		return s.pool.Backends()
	}
	return s.backends
}

// Key returns the identity (name, scheme) of this snapshot.
func (s *PoolSnapshot) Key() PoolSnapshotKey { return s.key }

// Snapshot returns an immutable snapshot of the pool's current backend set and
// selection parameters. The snapshot owns a dedicated balancer instance so
// selection state advances per request and concurrent snapshots do not race
// on shared backend state.
func (p *Pool) Snapshot() *PoolSnapshot {
	epoch := p.backends.Load()
	return &PoolSnapshot{
		key:         PoolSnapshotKey{Name: p.name, Scheme: p.scheme},
		strategy:    p.strategy,
		backends:    *epoch,
		memberEpoch: epoch,
		balancer:    p.newBalancer(),
		pool:        p,
		dynamic:     p.dynamic,
	}
}

// staticSnapshot returns a non-dynamic snapshot built from the supplied server
// list. It is used for build-time consumers (such as gRPC reflection) that
// need the candidate backend set rather than the live pool view (R9-06).
func (p *Pool) staticSnapshot(servers []config.UpstreamServer) *PoolSnapshot {
	return &PoolSnapshot{
		key:      PoolSnapshotKey{Name: p.name, Scheme: p.scheme},
		strategy: p.strategy,
		backends: buildBackends(servers, p.scheme, p.circuitParams()),
		balancer: p.newBalancer(),
		pool:     p,
		dynamic:  false,
	}
}

// PickCtx returns a backend from the generation-scoped snapshot in ctx when
// one exists for this pool, otherwise falls back to the live pool.
func (p *Pool) PickCtx(ctx context.Context) (Attempt, error) {
	return p.PickExcluding(ctx, nil)
}

// PickExcluding returns a backend from the generation-scoped snapshot or live
// pool, skipping any backend whose stable identity is in excluded. It is used
// by the proxy retry loop so a failed backend does not consume an attempt while
// an untried backend remains.
func (p *Pool) PickExcluding(ctx context.Context, excluded map[BackendIdentity]struct{}) (Attempt, error) {
	return p.PickKeyed(ctx, affinity.Key{}, excluded)
}

// PickKeyed is PickExcluding for a request carrying an affinity key (see
// AffinityKey). A consistent_hash pool places a hashed key by rendezvous
// ranking over the eligible, non-excluded backends; any other key, and any
// other strategy, selects exactly as PickExcluding does.
func (p *Pool) PickKeyed(ctx context.Context, key affinity.Key, excluded map[BackendIdentity]struct{}) (Attempt, error) {
	if snap := snapshotFrom(ctx, p.name, p.scheme); snap != nil {
		return snap.pickKeyed(key, excluded)
	}
	return p.pickKeyed(key, excluded)
}

// pickExcluding selects an available backend from the live pool, skipping any
// backend whose stable identity is in excluded.
func (p *Pool) pickExcluding(excluded map[BackendIdentity]struct{}) (Attempt, error) {
	return p.pickKeyed(affinity.Key{}, excluded)
}

func (p *Pool) pickKeyed(key affinity.Key, excluded map[BackendIdentity]struct{}) (Attempt, error) {
	if p.dispatchOwners.Load() != 0 {
		var notifications []func()
		p.updateMu.Lock()
		at, err := p.pickWithDispatchLock(key, excluded, &notifications)
		p.updateMu.Unlock()
		for _, notify := range notifications {
			notify()
		}
		return at, err
	}
	return selectBackend(*p.backends.Load(), p.balancer, p.Policy().MaxActivePerBackend(), excluded, key)
}

func (p *Pool) pickWithDispatchLock(key affinity.Key, excluded map[BackendIdentity]struct{}, notifications *[]func()) (Attempt, error) {
	return selectBackendWithNotifications(p.Backends(), p.balancer, p.Policy().MaxActivePerBackend(), excluded, key, notifications)
}

// candidates returns the backend set the next selection would draw from, taking
// the generation-scoped snapshot when ctx carries one. It exists so the retry
// driver can ask whether an untried backend remains without claiming a slot it
// may not use.
func (p *Pool) candidates(ctx context.Context) []*Backend {
	if snap := snapshotFrom(ctx, p.name, p.scheme); snap != nil {
		return snap.Backends()
	}
	return *p.backends.Load()
}

// selectBackend filters a candidate set down to the eligible backends and asks
// the balancer to choose one.
//
// perBackend is applied here, as a filter, and never as a second queue. Nesting
// a wait inside backend selection is a deadlock generator and blocks one
// backend's traffic behind another's, so a saturated backend is simply not a
// candidate. When every otherwise-usable backend is saturated the caller learns
// that specifically, because "all backends are at capacity" and "no backend is
// healthy" call for opposite operator responses.
// The circuit gate runs in two steps, and the split is forced by two
// requirements that pull against each other.
//
// It has to run before the balancer, because a backend that just recovered has
// inflight == 0, so least_conn would hand it every request the moment it became
// eligible — the opposite of a cautious probe. But admitting a probe has a side
// effect (it consumes the half-open allowance), and running it inside the
// filter would spend that allowance on backends the balancer then discards.
//
// So: a non-consuming eligibility filter narrows the candidates, the balancer
// picks among them, and only the chosen backend is asked to admit. The claim
// can lose a race — another goroutine may take the last probe slot in between —
// so a lost claim retries with that backend removed rather than failing the
// request. That is what keeps "exactly N probes" true under contention instead
// of merely likely. For a hashed key the same removal makes the retry land on
// the key's next-ranked backend.
//
// Primaries and standbys are separate tiers. Standbys are considered only when
// no primary remains selectable; saturated primaries do not spill over.
func selectBackend(backends []*Backend, bal Balancer, perBackend int64, excluded map[BackendIdentity]struct{}, key affinity.Key) (Attempt, error) {
	return selectBackendWithNotifications(backends, bal, perBackend, excluded, key, nil)
}

func selectBackendWithNotifications(backends []*Backend, bal Balancer, perBackend int64, excluded map[BackendIdentity]struct{}, key affinity.Key, notifications *[]func()) (Attempt, error) {
	now := time.Now().UnixNano()
	var stackAvail [32]*Backend
	var avail []*Backend
	if len(backends) <= len(stackAvail) {
		avail = stackAvail[:0]
	} else {
		avail = make([]*Backend, 0, len(backends))
	}
	saturated := false
	for _, standby := range [2]bool{false, true} {
		for _, b := range backends {
			if b.backup.Load() != standby {
				continue
			}
			if notifications == nil && !b.available(now) || notifications != nil && !b.dispatchEligible(notifications) {
				continue
			}
			if len(excluded) > 0 {
				if _, ok := excluded[b.Identity()]; ok {
					continue
				}
			}
			if perBackend > 0 && b.inflight.Load() >= perBackend {
				saturated = true
				continue
			}
			avail = append(avail, b)
		}

		for len(avail) > 0 {
			b := pickFor(bal, avail, key)
			if b == nil {
				break
			}
			if at, ok := b.admitWithNotifications(notifications); ok {
				// Count the request before rechecking intent: a status reader that
				// sees maintenance and then zero in flight cannot miss this one.
				b.acquire()
				if !b.maintenance.Load() {
					return at, nil
				}
				b.Release()
				b.circuit.releaseProbe(at.adm)
			}
			// The claim lost the race. Drop this backend and let the balancer
			// choose again from what is left; bounded by len(avail) because each
			// iteration removes one candidate.
			avail = removeBackend(avail, b)
		}
		if saturated {
			return Attempt{}, ErrBackendAtCapacity
		}
		avail = avail[:0]
	}
	return Attempt{}, ErrNoAvailableBackend
}

func removeBackend(s []*Backend, b *Backend) []*Backend {
	for i, c := range s {
		if c == b {
			copy(s[i:], s[i+1:])
			s[len(s)-1] = nil
			return s[:len(s)-1]
		}
	}
	return s
}

// BackendsCtx returns the backend set from the generation-scoped snapshot in
// ctx when one exists for this pool, otherwise falls back to the live pool.
func (p *Pool) BackendsCtx(ctx context.Context) []*Backend {
	if snap := snapshotFrom(ctx, p.name, p.scheme); snap != nil {
		return snap.Backends()
	}
	return p.Backends()
}

// poolSnapshotKey is the context key for the map of upstream snapshots.
type poolSnapshotKey struct{}

// SnapshotMap is the generation-scoped view of upstream pools, keyed by
// (name, scheme).
type SnapshotMap map[PoolSnapshotKey]*PoolSnapshot

// WithSnapshot returns ctx carrying the supplied upstream snapshots, keyed by
// (name, scheme).
func WithSnapshot(ctx context.Context, snaps SnapshotMap) context.Context {
	return context.WithValue(ctx, poolSnapshotKey{}, snaps)
}

// SnapshotsFrom returns the generation-scoped snapshot map stored in ctx, or
// nil. It lets the background-lease seam carry a request's generation view onto
// the context of work that continues after the request returns.
func SnapshotsFrom(ctx context.Context) SnapshotMap {
	m, _ := ctx.Value(poolSnapshotKey{}).(SnapshotMap)
	return m
}

// snapshotFrom returns the snapshot for (name, scheme) stored in ctx, or nil.
func snapshotFrom(ctx context.Context, name, scheme string) *PoolSnapshot {
	if m, ok := ctx.Value(poolSnapshotKey{}).(SnapshotMap); ok {
		return m[PoolSnapshotKey{Name: name, Scheme: scheme}]
	}
	return nil
}
