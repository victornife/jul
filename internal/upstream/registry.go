// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/resilience"
)

// Registry owns the lifecycle of named-upstream pools across configuration
// reloads. It is the wiring that gives pool-owned goroutines (active health
// checks today, service discovery later) a defined lifetime: pools are reused
// across reloads when their shape is unchanged (so passive-health state and a
// running checker are preserved and only the backend set is updated via
// UpdateBackends), and replaced or closed when they change or disappear.
//
// A concrete proxy_pass URL (for example "http://127.0.0.1:3000") builds an
// anonymous pool-of-one outside the registry: it has no name and no health
// checks, owns no goroutines, and is simply garbage-collected when no longer
// referenced. Only named upstreams are tracked here.
//
// Builds are serial (startup, then one reload at a time), so a build proceeds
// as Begin, one For per referenced upstream, then Commit on success or Abort on
// failure. The mutex guards against any incidental concurrent access and makes
// the registry safe for a future concurrent discovery refresher.
type Registry struct {
	opts RegistryOptions

	// startHealthChecks is the per-registry activation seam. Production
	// uses Pool.StartHealthChecks; tests replace it to observe activation
	// directly instead of inferring worker creation from probe timing.
	startHealthChecks func(*Pool, config.HealthCheckConfig, HealthHook, ProbeHook)
	// startHealthChecksTLS is the policy-aware activation seam used in
	// production. The plain seam above is kept for tests that replace it.
	startHealthChecksTLS func(*Pool, config.HealthCheckConfig, *backendtls.Policy, HealthHook, ProbeHook)

	commitMu               sync.Mutex
	mu                     sync.Mutex
	live                   map[poolKey]*poolEntry // committed pools currently serving, keyed by (name, scheme)
	staged                 map[poolKey]*poolEntry // pools assembled by the in-progress build
	metricGates            map[string]*poolMetricGate
	stagedGates            map[string]*poolMetricGate
	memberDrains           map[drainKey]*drainOperation
	memberDrainPublication bool
	retiredDrainMembers    map[drainKey][]*Backend
	// Historical logical names with unqualified consumers or discovery
	// membership remain excluded across replacement/removal until restart.
	// Discovery can have removed still-active members before a reload, so
	// even a snapshot of its final installed backends is not complete evidence.
	memberDrainExcluded map[string]struct{}

	// stagedDial/stagedEgressID belong to the in-progress handler generation.
	// HandlerFactory sets them immediately after Begin. A discovery pool can be
	// reused only when this ID matches the generation that created its worker;
	// otherwise Consul/Kubernetes gets a fresh client/transport and worker so a
	// tightened egress policy cannot inherit an old H1/H2 pool (#94).
	stagedDial     DialFunc
	stagedEgressID uint64
}

// RegistryOptions configures a Registry. All fields are optional. The
// OnBackends, OnBackendsHealthy and OnDiscoveryError metric callbacks may run
// under publication locks and must not call back into discovery or the registry.
type RegistryOptions struct {
	Logger *slog.Logger
	// Source names which proxy surface owns this registry, and becomes a bounded
	// label on the probe metrics. An upstream shared between an HTTP location and
	// a stream route is probed by two registries, so without it an operator sees
	// an unexplained 2x and files a bug. Defaults to "http".
	Source string

	OnHealth HealthHook // backend health transitions -> Console health history
	OnProbe  ProbeHook  // per-probe outcome -> counter + latency histogram
	// OnBackendsHealthy reports how many of a pool's backends the active health
	// checks consider healthy. It replaces a per-backend gauge whose backend
	// label grew without bound under Kubernetes pod churn.
	OnBackendsHealthy func(pool string, n int)
	// OnCircuitTransition reports a backend circuit entering a new state. The
	// backend is deliberately not an argument: the counter is per pool and
	// destination state, and a backend address is an unbounded label.
	OnCircuitTransition func(pool string, to BackendState)
	// OnRetryAttempt reports one retry attempt and the bounded StopReason that
	// ended its sequence.
	OnRetryAttempt func(pool string, stop StopReason)
	// OnRetryBudgetDenied reports a retry suppressed because the pool's retry
	// budget was spent.
	OnRetryBudgetDenied func(pool string)
	// OnPoolRetired reports a pool identity leaving the live set, so its series
	// can be deleted. Without it a pool name churned by admin patches keeps its
	// series until the process restarts.
	OnPoolRetired func(pool string)
	// OnBackends reports installed membership at commit and after each
	// accepted discovery refresh -> gauge.
	OnBackends func(pool string, n int)
	// OnDiscoveryError reports a failed or non-authoritative empty resolve -> counter.
	OnDiscoveryError func(pool string)
	// OnAffinityKey reports each keyed request's affinity-key outcome on a
	// consistent_hash pool by bounded status (hashed/missing/invalid). The key
	// itself is never an argument.
	OnAffinityKey func(pool, status string)
	// DialContext, when non-nil, guards the outbound connections made by the
	// Consul and Kubernetes discoverers against the [egress] allow-list. DNS
	// discovery uses the system resolver and is unaffected.
	DialContext DialFunc
	// NewDiscoverer overrides discoverer construction. When nil the default
	// provider selection is used. Tests inject this to avoid real network
	// lookups while exercising Registry.For.
	NewDiscoverer func(config.DiscoveryConfig, DialFunc) (Discoverer, error)
}

// poolEntry pairs a live pool with the upstream shape it was built from, so a
// later reload can decide whether the pool can be reused or must be replaced.
// While staged during a build it also carries the backend update to apply, which
// is deferred to Commit so an aborted build never mutates a live pool.
type poolEntry struct {
	memberDrainUnsupported bool
	pool                   *Pool
	meta                   upstreamMeta
	fallback               *FallbackDispatch
	reused                 bool                    // staged: reuses a live pool (vs freshly built)
	pending                []config.UpstreamServer // staged: servers to apply at Commit when reused
	discovery              bool                    // pool's backend set is owned by a discovery refresher

	// policy is the staged resolved resilience policy, applied to a reused pool
	// at Commit. A freshly built pool resolves its own in NewPool.
	policy *resilience.Policy

	// circuit is the staged breaker configuration, applied to a reused pool at
	// Commit. It is deliberately not part of upstreamMeta: retuning a threshold
	// used to rebuild the pool, which discarded the record of which backends
	// were currently out of rotation and put all of them back under full load
	// at once — during a reload, which is when that record matters most.
	circuit circuitParams

	// activation state is set on freshly built staged pools and consumed by
	// Activate after Commit promotes the pool to live (R9-07).
	needsHealth bool
	healthCfg   config.HealthCheckConfig
	// healthTLS is the pool's resolved backend trust policy, applied to the
	// probe client so a backend is never called healthy under weaker
	// verification than live traffic uses.
	healthTLS         *backendtls.Policy
	discoverer        Discoverer
	discoCfg          config.DiscoveryConfig
	egressGen         uint64
	replaceDiscovery  bool
	awaitingCutover   bool
	pendingMembership discoveryMembership
	preflightSince    uint64 // pool's install count when the preflight began
}

// upstreamMeta captures the fields that determine a pool's identity. When any of
// them change the pool is rebuilt rather than updated in place, because they are
// fixed at construction (balancer strategy, scheme) or define the checker
// (health-check settings).
type upstreamMeta struct {
	scheme   string
	strategy string
	health   config.HealthCheckConfig
	// discoverySig captures the discovery config so a changed provider rebuilds
	// the pool (and its refresher) rather than being reused in place.
	discoverySig string
	// backendTLSSig is the resolved backend trust policy's fingerprint. It is
	// part of the pool's identity so a changed policy — including a certificate
	// rotated in place, which changes the fingerprint without changing the
	// configured paths — rebuilds the pool and with it the probe client. That
	// is what makes the whole field hot-reloadable rather than restart-bound.
	backendTLSSig string
	// hash is the consistent_hash block. A different key source, fallback or
	// algorithm is a different balancer, fixed at construction like strategy.
	hash config.HashConfig
}

// equal reports whether two metas describe the same pool shape. It cannot use
// == because HealthCheckConfig carries a slice (ExpectStatus).
func (m upstreamMeta) equal(o upstreamMeta) bool {
	return m.scheme == o.scheme &&
		m.strategy == o.strategy &&
		m.hash == o.hash &&
		m.discoverySig == o.discoverySig &&
		m.backendTLSSig == o.backendTLSSig &&
		healthConfigEqual(m.health, o.health)
}

// healthConfigEqual compares two health-check blocks field by field.
func healthConfigEqual(a, b config.HealthCheckConfig) bool {
	if a.Enabled != b.Enabled ||
		a.Type != b.Type ||
		a.Path != b.Path ||
		a.Host != b.Host ||
		a.Service != b.Service ||
		!maps.Equal(a.Headers, b.Headers) ||
		a.Interval != b.Interval ||
		a.Timeout != b.Timeout ||
		a.HealthyThreshold != b.HealthyThreshold ||
		a.UnhealthyThreshold != b.UnhealthyThreshold ||
		a.ExpectBody != b.ExpectBody ||
		len(a.ExpectStatus) != len(b.ExpectStatus) {
		return false
	}
	for i := range a.ExpectStatus {
		if a.ExpectStatus[i] != b.ExpectStatus[i] {
			return false
		}
	}
	return true
}

// poolKey uniquely identifies a live/staged pool by upstream name and scheme.
type poolKey struct {
	name   string
	scheme string
}

// NewRegistry creates an empty pool registry.
func NewRegistry(opts RegistryOptions) *Registry {
	return &Registry{
		opts: opts,
		// Only the policy-aware seam is wired by default; startHealthChecks
		// stays nil so a test that replaces it is still observed, while
		// production always passes the pool's resolved trust policy to the
		// probe client.
		startHealthChecksTLS: (*Pool).StartHealthChecksWithTLS,
		live:                 make(map[poolKey]*poolEntry),
		staged:               make(map[poolKey]*poolEntry),
		metricGates:          make(map[string]*poolMetricGate),
	}
}

func (r *Registry) stagedMetricGateLocked(name string) *poolMetricGate {
	if g, ok := r.metricGates[name]; ok {
		return g
	}
	if r.stagedGates == nil {
		r.stagedGates = make(map[string]*poolMetricGate)
	}
	g, ok := r.stagedGates[name]
	if !ok {
		g = &poolMetricGate{}
		r.stagedGates[name] = g
	}
	return g
}

// Begin starts a new build. It must be paired with exactly one of Commit or
// Abort.
func (r *Registry) Begin() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.staged = make(map[poolKey]*poolEntry)
	r.stagedGates = nil
	r.stagedDial = r.opts.DialContext
	r.stagedEgressID = 0
}

// StagedPoolsUnchanged reports whether the candidate reuses every live pool
// and discovery worker. It is called after handler preparation, before Commit.
func (r *Registry) StagedPoolsUnchanged() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.live) != len(r.staged) {
		return false
	}
	for key, staged := range r.staged {
		live := r.live[key]
		if live == nil || !staged.reused || staged.replaceDiscovery || staged.pool != live.pool || staged.fallback != live.fallback {
			return false
		}
	}
	return true
}

// SetEgressGeneration binds the current staged build to one immutable egress
// generation. It must be called after Begin and before For. ID 0 preserves the
// legacy RegistryOptions.DialContext behavior for callers that do not use the
// process-level egress generation manager.
func (r *Registry) SetEgressGeneration(id uint64, dial DialFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stagedEgressID = id
	r.stagedDial = dial
}

// For returns the pool for a named upstream within the current build, creating
// it (and starting its health checker when enabled) on first reference, or
// reusing the live pool from a previous build when its shape is unchanged. When
// the shape changed, a fresh pool is staged and the previous one is closed at
// Commit. The returned pool is ready for Pick immediately. ctx bounds the
// initial discovery resolution; request-time cancellations do not affect
// already-built pools.
func (r *Registry) For(ctx context.Context, up config.UpstreamConfig, scheme string) (*Pool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := poolKey{name: up.Name, scheme: scheme}
	if e, ok := r.staged[key]; ok {
		// Already staged by an earlier location referencing the same upstream.
		return e.pool, nil
	}

	meta := metaOf(up, scheme)
	disco := discoveryEnabled(up.Discovery)
	egressSensitiveDiscovery := discoveryUsesEgress(up.Discovery)
	// Resolved before the reuse check so a malformed policy fails the staged
	// build — and with it the reload — whether or not the pool is being reused.
	// It is deliberately not part of upstreamMeta: a policy change swaps a
	// pointer and must never rebuild the pool, because rebuilding would discard
	// exactly the admission counters and backend state the policy governs.
	resPolicy, perr := resilience.Resolve(up.Resilience.Options())
	if perr != nil {
		return nil, fmt.Errorf("upstream %q: %w", up.Name, perr)
	}
	pending := up.Servers
	if e, ok := r.live[key]; ok && e.meta.equal(meta) {
		// Same pool shape: preserve admission/circuit/in-flight state. An egress
		// generation change replaces only the Consul/Kubernetes discovery worker
		// and its HTTP transport; rebuilding the pool would reject old-generation
		// waiters before their handler generation drained (#94).
		if disco {
			pending = backendsToServers(e.pool.Backends())
		}
		entry := &poolEntry{pool: e.pool, meta: meta, reused: true, pending: pending, discovery: disco, policy: resPolicy, circuit: circuitParamsOf(up), egressGen: e.egressGen}
		if egressSensitiveDiscovery && e.egressGen != r.stagedEgressID {
			newDisco := r.opts.NewDiscoverer
			if newDisco == nil {
				newDisco = newDiscoverer
			}
			d, derr := newDisco(*up.Discovery, r.stagedDial)
			if derr != nil {
				return nil, derr
			}
			entry.discoverer = d
			entry.discoCfg = *up.Discovery
			entry.egressGen = r.stagedEgressID
			entry.replaceDiscovery = true

			entry.preflightSince = e.pool.discoveryInstallCount()
			membership, resolveErr := resolveDiscovery(ctx, d)
			if membership.installable() {
				entry.pendingMembership = membership
				entry.pending = targetsToServers(membership.targets)
			} else if r.opts.Logger != nil {
				r.opts.Logger.Warn("candidate discovery generation preflight did not supply membership; keeping installed backends",
					"upstream", up.Name, "discoverer", d.Describe(), "error", resolveErr)
			}
		}
		r.staged[key] = entry
		return e.pool, nil
	}

	// Resolved here so a malformed policy fails the staged build — and with it
	// the reload — rather than surfacing as an unhealthy backend later.
	var policy *backendtls.Policy
	if up.BackendTLS != nil {
		resolved, rerr := backendtls.Resolve(up.BackendTLS.Options(), up.Name)
		if rerr != nil {
			return nil, fmt.Errorf("upstream %q: %w", up.Name, rerr)
		}
		policy = resolved
	}

	pool, err := NewPool(up, scheme)
	if err != nil {
		return nil, err
	}
	// grpcHealthProbe is nil unless this binary was built with the "grpc" tag
	// (see health_grpc.go's init). Reported here, at pool-build/reload time,
	// rather than silently falling back to TCP/HTTP — the same convention
	// already used for grpc = true native passthrough (config validation
	// cannot see build tags without an import cycle through internal/config ->
	// internal/plugins -> internal/config).
	if up.HealthCheck != nil && up.HealthCheck.Enabled && up.HealthCheck.Type == "grpc" && grpcHealthProbe == nil {
		pool.Close()
		return nil, fmt.Errorf("upstream %q: health_check.type = \"grpc\" requires a build with the \"grpc\" tag", up.Name)
	}
	// Wired unconditionally, not only when health_check is enabled: a passive
	// (dial-triggered) transition deserves the same gauge/history entry as an
	// active-checker one even on a pool with no active checks configured.
	pool.memberDrainTracked = !disco && (scheme == "http" || scheme == "https") && r.opts.Source != "stream"
	pool.metricGate = r.stagedMetricGateLocked(up.Name)
	pool.SetHealthHook(r.healthHookFor(up.Name, pool))
	pool.SetCircuitHook(r.opts.OnCircuitTransition)
	pool.SetRetryHooks(r.opts.OnRetryAttempt, r.opts.OnRetryBudgetDenied)
	pool.SetAffinityHook(r.opts.OnAffinityKey)
	var d Discoverer
	if disco {
		newDisco := r.opts.NewDiscoverer
		if newDisco == nil {
			newDisco = newDiscoverer
		}
		d, err = newDisco(*up.Discovery, r.stagedDial)
		if err != nil {
			pool.Close()
			return nil, err
		}
		// One-shot discovery resolution during preflight/build so the pool
		// has an initial backend set before it serves traffic. The periodic
		// refresher started by Activate keeps the set converged afterwards
		// (R10-03).
		membership, resolveErr := resolveDiscovery(ctx, d)
		if membership.installable() {
			pool.seedDiscoveryTargets(membership)
			servers := targetsToServers(membership.targets)
			// CandidateSnapshot builds from pending; for discovery-only
			// upstreams the static seed is empty, so store the resolved
			// targets so build-time reflection sees the new backends
			// (R11-04).
			pending = servers
		} else {
			if r.opts.OnDiscoveryError != nil {
				r.opts.OnDiscoveryError(up.Name)
			}
			if r.opts.Logger != nil {
				r.opts.Logger.Warn("discovery preflight did not supply membership; keeping configured seeds",
					"upstream", up.Name, "discoverer", d.Describe(), "error", resolveErr)
			}
		}
	}
	entry := &poolEntry{
		pool:        pool,
		meta:        meta,
		pending:     pending,
		discovery:   disco,
		needsHealth: up.HealthCheck != nil && up.HealthCheck.Enabled,
		healthCfg:   healthCfgOrZero(up.HealthCheck),
		healthTLS:   policy,
		discoverer:  d,
		discoCfg:    discoveryCfgOrZero(up.Discovery),
		egressGen: func() uint64 {
			if egressSensitiveDiscovery {
				return r.stagedEgressID
			}
			return 0
		}(),
	}
	r.staged[key] = entry
	return pool, nil
}

// StageFallback associates two already staged pools. It returns an active
// pair only when both pool identities are reused from the serving generation.
func (r *Registry) StageFallback(primary, fallback *Pool) (*FallbackDispatch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := poolKey{name: primary.name, scheme: primary.scheme}
	entry := r.staged[key]
	other := r.staged[poolKey{name: fallback.name, scheme: fallback.scheme}]
	if entry == nil || entry.pool != primary || other == nil || other.pool != fallback {
		return nil, errors.New("fallback dispatch requires two staged upstream pools")
	}
	if entry.fallback != nil {
		if entry.fallback.fallback != fallback {
			return nil, fmt.Errorf("upstream %q cannot stage multiple fallback pools", primary.name)
		}
		return entry.fallback, nil
	}
	if live := r.live[key]; live != nil && live.pool == primary && live.fallback != nil && live.fallback.fallback == fallback {
		entry.fallback = live.fallback
		return entry.fallback, nil
	}
	dispatch, err := newFallbackDispatch(primary, fallback)
	if err != nil {
		return nil, err
	}
	entry.fallback = dispatch
	return dispatch, nil
}

// healthCfgOrZero returns the enabled health check config or a zero value.
func healthCfgOrZero(cfg *config.HealthCheckConfig) config.HealthCheckConfig {
	if cfg != nil {
		c := *cfg
		c.Headers = maps.Clone(cfg.Headers)
		c.ExpectStatus = append([]int(nil), cfg.ExpectStatus...)
		return c
	}
	return config.HealthCheckConfig{}
}

// discoveryCfgOrZero returns the discovery config or a zero value.
func discoveryCfgOrZero(cfg *config.DiscoveryConfig) config.DiscoveryConfig {
	if cfg != nil {
		return *cfg
	}
	return config.DiscoveryConfig{}
}

// Commit promotes the staged pools to live. It first applies the deferred
// backend update to each reused pool (preserving its passive-health and
// in-flight state), then closes every previously live pool that was not reused
// (removed upstreams and replaced pools), stopping their goroutines. It is
// called only after a successful build.
func (r *Registry) Commit() {
	r.commit(false)
}

// CommitForPublication promotes the new pools, deferring updates to reused
// paired pools. The returned cutover must wrap the handler swap, finishing
// updates to its unpublished snapshots and fencing paired claims across it.
// A nil return means no paired cutover is needed.
func (r *Registry) CommitForPublication() func(SnapshotMap, func()) {
	return r.commit(true)
}

func (r *Registry) commit(handoff bool) func(SnapshotMap, func()) {
	r.commitMu.Lock()
	defer r.commitMu.Unlock()

	r.mu.Lock()
	if r.metricGates == nil {
		r.metricGates = make(map[string]*poolMetricGate)
	}
	previousDrainMembers := r.drainMemberSnapshotLocked()
	var activatePairs, retirePairs []*FallbackDispatch
	var finish []func()
	var heldPools map[*Pool]bool
	deferred := make(map[poolKey]*poolEntry)
	fences := make(map[*FallbackDispatch]struct{})
	deferPairUpdate := func(pair *FallbackDispatch) {
		if !handoff || pair == nil {
			return
		}
		for _, p := range []*Pool{pair.primary, pair.fallback} {
			key := poolKey{name: p.name, scheme: p.scheme}
			if entry := r.staged[key]; entry != nil && entry.reused && entry.pool == p {
				deferred[key] = entry
				fences[pair] = struct{}{}
			}
		}
	}
	for key, live := range r.live {
		deferPairUpdate(live.fallback)
		if staged := r.staged[key]; live.fallback != nil && (staged == nil || staged.fallback != live.fallback) {
			pair := live.fallback
			if !handoff {
				pair.retire()
				continue
			}
			retirePairs = append(retirePairs, pair)
			fences[pair] = struct{}{}
			if heldPools == nil {
				heldPools = make(map[*Pool]bool)
			}
			heldPools[pair.primary] = true
			heldPools[pair.fallback] = true
		}
	}
	for _, entry := range r.staged {
		deferPairUpdate(entry.fallback)
	}
	// Revoke obsolete workers before publishing auxiliary egress. Keep their
	// installed membership until paired dispatch can see both pools change.
	for _, e := range deferred {
		if e.replaceDiscovery {
			e.pool.StopDiscovery()
			e.awaitingCutover = true
		}
	}
	apply := func(key poolKey, e *poolEntry) {
		if !e.reused {
			if _, ok := r.metricGates[key.name]; !ok {
				r.metricGates[key.name] = e.pool.metricGate
			}
		}
		// Retuned before the backend set is replaced, so a backend built by this
		// same reload starts on the new thresholds rather than the old ones.
		if e.reused {
			e.pool.setCircuitLimits(e.circuit)
		}
		// A discovery pool's backends are normally owned by its refresher. When
		// replacing only the Consul/Kubernetes egress generation, fence/cancel A
		// here and atomically seed the pool with B's preflight result if one was
		// available. The pool itself stays live for old handler-generation work.
		if e.reused && e.replaceDiscovery {
			if !e.awaitingCutover {
				e.pool.StopDiscovery()
			}
			if e.pendingMembership.installable() {
				// The old worker is stopped, so the count can no longer move.
				e.pool.seedUnlessSuperseded(e.pendingMembership, e.preflightSince)
			}
		} else if e.reused && !e.discovery {
			e.pool.UpdateBackends(e.pending)
		}
		// A freshly built pool already resolved its policy in NewPool. A reused one
		// takes it here, so the swap lands with the rest of the reload and an
		// aborted build leaves the live limits untouched. Raising a limit wakes
		// parked waiters; lowering one lets the excess drain.
		if e.reused && e.policy != nil {
			e.pool.SetPolicy(e.policy)
		}
	}
	var immediateFences []*FallbackDispatch
	if !handoff {
		for _, entry := range r.staged {
			if pair := entry.fallback; pair != nil {
				pair.publication.Lock()
				immediateFences = append(immediateFences, pair)
			}
		}
	}
	for key, entry := range r.staged {
		if deferred[key] == nil {
			apply(key, entry)
		}
	}
	for _, pair := range immediateFences {
		pair.publication.Unlock()
	}
	for key, staged := range r.staged {
		if live := r.live[key]; staged.fallback != nil && (live == nil || live.fallback != staged.fallback) {
			pair := staged.fallback
			if handoff {
				activatePairs = append(activatePairs, pair)
				fences[pair] = struct{}{}
			} else {
				pair.activate()
			}
		}
	}
	// Retirement is decided by pool *name*, not by the (name, scheme) key that
	// owns the pool object: one name can serve both an http and an https pool,
	// and the metric label is the name alone. Retiring on the key would delete
	// series still being written by the sibling that stayed.
	wasLive := make(map[string]struct{}, len(r.live))
	for key := range r.live {
		wasLive[key.name] = struct{}{}
	}
	stop := func(key poolKey, pool *Pool) {
		pool.Close()
		if r.opts.Logger != nil {
			r.opts.Logger.Info("upstream pool stopped", "upstream", key.name, "scheme", key.scheme)
		}
	}
	for key, e := range r.live {
		if staged, ok := r.staged[key]; !ok || staged.pool != e.pool {
			if heldPools[e.pool] {
				if e.discovery {
					e.pool.StopDiscovery()
				}
				finish = append(finish, func() { stop(key, e.pool) })
			} else {
				stop(key, e.pool)
			}
		}
	}
	for key, entry := range r.staged {
		if entry.memberDrainUnsupported || entry.discovery {
			if r.memberDrainExcluded == nil {
				r.memberDrainExcluded = make(map[string]struct{})
			}
			r.memberDrainExcluded[key.name] = struct{}{}
		}
	}
	r.live = r.staged
	r.memberDrainPublication = handoff
	if !handoff {
		r.retireDrainMembersLocked(previousDrainMembers)
		r.reconcileDrainsLocked()
	}
	serving := make(map[*poolMetricGate][]*Pool, len(r.live))
	for _, e := range r.live {
		serving[e.pool.metricGate] = append(serving[e.pool.metricGate], e.pool)
	}
	for gate, pools := range serving {
		gate.serving.Store(&pools)
	}
	type retiredGate struct {
		name string
		gate *poolMetricGate
	}
	var retired []retiredGate
	for name := range wasLive {
		if !r.hasLiveName(name) {
			gate := r.metricGates[name]
			delete(r.metricGates, name)
			retired = append(retired, retiredGate{name: name, gate: gate})
		}
	}
	r.staged = make(map[poolKey]*poolEntry)
	r.stagedGates = nil
	r.mu.Unlock()

	// Retire metric gates and invoke OnPoolRetired outside r.mu (still serialized
	// by commitMu) so a retry callback querying Registry.Stats cannot deadlock.
	for _, rg := range retired {
		if rg.gate != nil {
			rg.gate.retire()
		}
		if r.opts.OnPoolRetired != nil {
			r.opts.OnPoolRetired(rg.name)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for key, e := range r.live {
		if deferred[key] == nil {
			r.publishBackendCounts(e)
		}
	}
	if !handoff {
		return nil
	}
	return func(snapshots SnapshotMap, publish func()) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for pair := range fences {
			pair.publication.Lock()
		}
		for key, entry := range deferred {
			apply(key, entry)
			k := PoolSnapshotKey{Name: key.name, Scheme: key.scheme}
			if snapshots[k] != nil {
				snapshots[k] = entry.snapshot()
			}
		}
		for _, pair := range activatePairs {
			pair.activate()
		}
		// Fence removed/replaced static owners before exposing the new
		// serving publication. Existing attempts remain counted.
		r.retireDrainMembersLocked(previousDrainMembers)
		publish()
		r.resumeMemberDrainTimersLocked()
		for _, pair := range retirePairs {
			pair.retire()
		}
		for pair := range fences {
			pair.publication.Unlock()
		}
		for key, entry := range deferred {
			if entry.awaitingCutover {
				entry.awaitingCutover = false
				r.activateEntry(key, entry)
			}
			r.publishBackendCounts(entry)
		}
		for _, release := range finish {
			release()
		}
	}
}

func (r *Registry) publishBackendCounts(e *poolEntry) {
	// Serialize republishing counts with discovery membership installation.
	if e.discovery {
		e.pool.discoveryMu.Lock()
		defer e.pool.discoveryMu.Unlock()
	}
	if r.opts.OnBackends != nil {
		e.pool.metricGate.publish(e.pool, r.opts.OnBackends, backendCount)
	}
	if r.opts.OnBackendsHealthy != nil {
		e.pool.publishHealthyCount(r.opts.OnBackendsHealthy)
	}
}

// Stats returns the live state of every pool currently serving, deduplicated
// by name: one name can back both an http and an https pool, and the metric
// label is the name alone, so the two are summed rather than reported twice.
func (r *Registry) Stats() []PoolStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	byName := make(map[string]PoolStats, len(r.live))
	for key, e := range r.live {
		s := e.pool.Stats()
		prev, seen := byName[key.name]
		if !seen {
			byName[key.name] = s
			continue
		}
		prev.Active += s.Active
		prev.Pending += s.Pending
		prev.Connections += s.Connections
		prev.Eligible += s.Eligible
		for st, n := range s.ByState {
			prev.ByState[st] += n
		}
		byName[key.name] = prev
	}
	out := make([]PoolStats, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	return out
}

// AllResilience returns the live resilience state (including configured
// limits and retry-budget status) of every pool currently serving,
// deduplicated by name exactly as Stats does. Limits/Budget come from the
// first pool seen for a name — the two are always built from the same
// upstream config, so they cannot actually disagree — while the runtime
// counters (Active/Pending/Connections/Eligible/ByState) are summed. It exists
// for #431's Overview capacity summary, which needs the configured
// denominators Stats does not carry.
func (r *Registry) AllResilience() []PoolResilience {
	r.mu.Lock()
	defer r.mu.Unlock()
	byName := make(map[string]PoolResilience, len(r.live))
	for key, e := range r.live {
		s := e.pool.Resilience()
		prev, seen := byName[key.name]
		if !seen {
			s.Name = key.name
			byName[key.name] = s
			continue
		}
		prev.Active += s.Active
		prev.Pending += s.Pending
		prev.Connections += s.Connections
		prev.Eligible += s.Eligible
		for st, n := range s.ByState {
			prev.ByState[st] += n
		}
		byName[key.name] = prev
	}
	out := make([]PoolResilience, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	return out
}

// probeHook binds this registry's source to the configured probe hook, so the
// label is bounded by construction rather than by every call site remembering
// to pass the right value.
func (r *Registry) probeHook() ProbeHook {
	if r.opts.OnProbe == nil {
		return nil
	}
	source := r.opts.Source
	if source == "" {
		source = "http"
	}
	onProbe := r.opts.OnProbe
	return func(pool, _ string, success bool, latency time.Duration) {
		onProbe(pool, source, success, latency)
	}
}

// hasLiveName reports whether any live pool still carries this name.
func (r *Registry) hasLiveName(name string) bool {
	for key := range r.live {
		if key.name == name {
			return true
		}
	}
	return false
}

// healthHookFor wraps the configured health hook so a transition also refreshes
// the pool's healthy count.
//
// The count is recomputed from the pool rather than accumulated from the events,
// because an accumulator that misses one event stays wrong forever, while a
// recomputed count is self-correcting at the next transition.
func (r *Registry) healthHookFor(name string, pool *Pool) HealthHook {
	if r.opts.OnHealth == nil && r.opts.OnBackendsHealthy == nil {
		return nil
	}
	return func(poolName, backend string, healthy bool) {
		if r.opts.OnHealth != nil {
			r.opts.OnHealth(poolName, backend, healthy)
		}
		if r.opts.OnBackendsHealthy != nil {
			pool.publishHealthyCount(r.opts.OnBackendsHealthy)
		}
	}
}

// Activate starts background workers (active health checks and discovery
// refreshers) for every freshly built pool that was just committed. It must be
// called after Commit and before the new configuration is considered live.
// Reused pools already have running workers and are left untouched (R9-07).
func (r *Registry) Activate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, e := range r.live {
		r.activateEntry(key, e)
	}
}

func (r *Registry) activateEntry(key poolKey, e *poolEntry) {
	if e.awaitingCutover || (e.reused && !e.replaceDiscovery) {
		return
	}
	if !e.reused && e.needsHealth {
		if r.startHealthChecks != nil {
			r.startHealthChecks(e.pool, e.healthCfg, r.healthHookFor(key.name, e.pool), r.probeHook())
		} else {
			startHealthChecksTLS := r.startHealthChecksTLS
			if startHealthChecksTLS == nil {
				startHealthChecksTLS = (*Pool).StartHealthChecksWithTLS
			}
			startHealthChecksTLS(e.pool, e.healthCfg, e.healthTLS, r.healthHookFor(key.name, e.pool), r.probeHook())
		}
	}
	if e.discovery && e.discoverer != nil {
		e.pool.startDiscovery(e.discoverer, e.discoCfg.Refresh.Std(), DiscoveryHooks{
			OnBackends:        r.opts.OnBackends,
			OnBackendsHealthy: r.opts.OnBackendsHealthy,
			OnError:           r.opts.OnDiscoveryError,
		}, r.opts.Logger, strings.ToLower(strings.TrimSpace(e.discoCfg.Type)), e.egressGen)
	}
	e.needsHealth = false
	e.healthTLS = nil
	e.discoverer = nil
	e.replaceDiscovery = false
	e.pendingMembership = discoveryMembership{}
}

// Abort discards a failed build, closing every freshly created staged pool (a
// reused entry shares a live pool and is left running) so checker goroutines do
// not leak. Because backend updates are deferred to Commit, live pools are
// untouched and keep serving the previous configuration.
func (r *Registry) Abort() {
	r.mu.Lock()
	for _, e := range r.staged {
		if e.replaceDiscovery {
			// The candidate worker never became live; close its candidate HTTP
			// transport without touching the live pool/worker generation.
			closeDiscoverer(e.discoverer)
			continue
		}
		if !e.reused {
			// Activate has not run on an aborted generation, so ownership of the
			// candidate discoverer's HTTP transport is still here rather than in
			// the refresher goroutine.
			closeDiscoverer(e.discoverer)
			e.pool.Close()
		}
	}
	var stagedOnlyGates []*poolMetricGate
	for _, g := range r.stagedGates {
		stagedOnlyGates = append(stagedOnlyGates, g)
	}
	r.staged = make(map[poolKey]*poolEntry)
	r.stagedGates = nil
	r.mu.Unlock()

	for _, g := range stagedOnlyGates {
		g.retire()
	}
}

// CandidateSnapshot returns a static snapshot of the staged pool for name and
// scheme, built from the candidate config's server list. It is used by build-
// time consumers such as gRPC reflection so they see the new generation's
// backends rather than the previous generation's live set (R9-06). It returns
// nil when no pool is staged for the requested key.
func (r *Registry) CandidateSnapshot(name, scheme string) *PoolSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.staged[poolKey{name: name, scheme: scheme}]
	if !ok {
		return nil
	}
	return e.pool.staticSnapshot(e.pending)
}

// SnapshotPool returns an immutable snapshot of the live pool for name and
// scheme, or nil if the pool is not currently live.
func (r *Registry) SnapshotPool(name, scheme string) *PoolSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.live[poolKey{name: name, scheme: scheme}]; ok {
		return e.snapshot()
	}
	return nil
}

// PoolSnapshotKey identifies a named upstream together with the scheme used to
// reach it. It is the public key for SnapshotPools.
type PoolSnapshotKey struct {
	Name   string
	Scheme string
}

// SnapshotPools returns the snapshots for each named/schemed live pool. Pools
// not currently live are omitted. It is called by HandlerFactory.Prepare to
// capture the generation-scoped pool view.
func (r *Registry) SnapshotPools(keys []PoolSnapshotKey) SnapshotMap {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(SnapshotMap, len(keys))
	for _, k := range keys {
		if e, ok := r.live[poolKey{name: k.Name, scheme: k.Scheme}]; ok {
			out[k] = e.snapshot()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (e *poolEntry) snapshot() *PoolSnapshot {
	s := e.pool.Snapshot()
	s.fallback = e.fallback
	return s
}

// CloseAll stops every live pool's goroutines. It is called once at shutdown.
func (r *Registry) CloseAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.live {
		if e.fallback != nil {
			e.fallback.retire()
		}
		e.pool.Close()
	}
	r.live = make(map[poolKey]*poolEntry)
	r.reconcileDrainsLocked()
}

// PoolStatus is a point-in-time view of one live pool for operational
// inspection (the admin console upstream panel).
type PoolStatus struct {
	Name                 string
	Scheme               string
	Strategy             string
	DiscoveryEnabled     bool
	DiscoveryLastSuccess time.Time
	// Hash is the effective consistent_hash configuration, nil for any other
	// strategy.
	Hash     *HashStatus
	Backends []BackendStatus
	// ServingGroup is empty unless the pool declares standby members.
	ServingGroup string
	Fallback     *FallbackStatus
}

// BackendStatus is a point-in-time view of one backend within a pool.
type BackendStatus struct {
	Address string
	Network string
	Weight  int
	// State is why this backend can or cannot take traffic. It replaces a
	// boolean, which could express three values at most and had to conflate an
	// ejected backend with one whose circuit is open — two conditions calling
	// for opposite operator responses.
	State    BackendState
	Inflight int64
	Backup   bool
}

// Snapshot returns the current live pools and their backend health, sorted by
// pool name for stable presentation. It reads committed pools only, so an
// in-progress reload never exposes half-built state.
func (r *Registry) Snapshot() []PoolStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PoolStatus, 0, len(r.live))
	for key, e := range r.live {
		ps := PoolStatus{
			Name:                 key.name,
			Scheme:               key.scheme,
			Strategy:             e.meta.strategy,
			Hash:                 e.pool.HashStatus(),
			DiscoveryEnabled:     e.discovery,
			DiscoveryLastSuccess: e.pool.DiscoveryLastSuccess(),
			Fallback:             e.fallback.status(),
		}
		perBackend := e.pool.Policy().MaxActivePerBackend()
		for _, b := range e.pool.Backends() {
			ps.Backends = append(ps.Backends, BackendStatus{
				Address:  b.Address,
				Network:  b.Network,
				Weight:   b.Weight(),
				State:    effectiveState(b, perBackend),
				Inflight: b.Inflight(),
				Backup:   b.Backup(),
			})
		}
		ps.ServingGroup = ServingGroup(e.pool.Backends())
		out = append(out, ps)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PoolDiscoveryFreshness is the bounded freshness view for one configured
// dynamic pool name. A zero LastSuccess means a current worker has not
// accepted a result yet.
type PoolDiscoveryFreshness struct {
	Name           string
	LastSuccess    time.Time
	InstalledEmpty bool
}

// DiscoveryFreshness returns one freshness value per configured dynamic pool.
// When one pool name has multiple serving schemes, the oldest accepted refresh
// is reported, and any worker without an accepted result makes the pool unknown.
func (r *Registry) DiscoveryFreshness() []PoolDiscoveryFreshness {
	r.mu.Lock()
	defer r.mu.Unlock()
	byName := make(map[string]PoolDiscoveryFreshness)
	for key, e := range r.live {
		if !e.discovery {
			continue
		}
		e.pool.discoveryMu.Lock()
		at := e.pool.DiscoveryLastSuccess()
		empty := !e.pool.discoveryProgress.EmptyInstalledAt.IsZero()
		e.pool.discoveryMu.Unlock()
		current, ok := byName[key.name]
		if !ok {
			byName[key.name] = PoolDiscoveryFreshness{Name: key.name, LastSuccess: at, InstalledEmpty: empty}
			continue
		}
		if at.IsZero() || (!current.LastSuccess.IsZero() && at.Before(current.LastSuccess)) {
			current.LastSuccess = at
		}
		current.InstalledEmpty = current.InstalledEmpty && empty
		byName[key.name] = current
	}
	out := make([]PoolDiscoveryFreshness, 0, len(byName))
	for _, sample := range byName {
		out = append(out, sample)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// backendsToServers converts the current pool backend set into upstream server
// configs. It is used when staging a reused discovery pool so CandidateSnapshot
// can reflect the discovered backends even though the static servers list is
// empty (R12-01).
func backendsToServers(backends []*Backend) []config.UpstreamServer {
	servers := make([]config.UpstreamServer, 0, len(backends))
	for _, b := range backends {
		// Re-prefix a unix backend so the round trip through newBackend derives
		// the same network again.
		addr := b.Address
		if b.Network == NetworkUnix {
			addr = "unix:" + addr
		}
		servers = append(servers, config.UpstreamServer{Address: addr, Weight: b.Weight(), Maintenance: b.Maintenance(), Backup: b.Backup()})
	}
	return servers
}

// circuitParamsOf resolves an upstream's breaker thresholds, applying the same
// defaults NewPool does.
func circuitParamsOf(up config.UpstreamConfig) circuitParams {
	return circuitParams{
		maxFails:       up.CircuitMaxFails(),
		failTimeout:    up.CircuitFailTimeout(),
		halfOpenProbes: up.Resilience.HalfOpenProbes(),
	}
}

// metaOf extracts the identity fields of an upstream.
func metaOf(up config.UpstreamConfig, scheme string) upstreamMeta {
	m := upstreamMeta{
		scheme:        scheme,
		strategy:      up.Strategy,
		discoverySig:  discoverySignature(up.Discovery),
		backendTLSSig: backendTLSSignature(up),
	}
	if up.HealthCheck != nil {
		m.health = healthCfgOrZero(up.HealthCheck)
	}
	if up.Hash != nil {
		m.hash = *up.Hash
	}
	return m
}

// backendTLSSignature returns the resolved policy's fingerprint, or "" when the
// pool declares no policy. A resolution failure yields a distinct marker rather
// than "" so a broken policy is never mistaken for an absent one; the same
// resolution runs again (and reports the error) when the probe client is built.
func backendTLSSignature(up config.UpstreamConfig) string {
	if up.BackendTLS == nil {
		return ""
	}
	policy, err := backendtls.Resolve(up.BackendTLS.Options(), up.Name)
	if err != nil {
		return "unresolvable:" + err.Error()
	}
	return policy.Fingerprint()
}

// discoverySignature builds a stable string identifying a discovery config, so a
// reload that changes any provider field rebuilds the pool (and restarts its
// refresher) rather than reusing the old one. It returns "" for static/no
// discovery so existing static pools keep being reused unchanged.
func discoverySignature(d *config.DiscoveryConfig) string {
	if !discoveryEnabled(d) {
		return ""
	}
	parts := []string{d.Type, d.Target, d.Refresh.Std().String()}
	if c := d.Consul; c != nil {
		passing := true
		if c.PassingOnly != nil {
			passing = *c.PassingOnly
		}
		parts = append(parts, "consul", c.Address, c.Service, c.Tag, c.Datacenter, c.Token, strconv.FormatBool(passing))
	}
	if k := d.Kubernetes; k != nil {
		parts = append(parts, "k8s", k.Namespace, k.Service, k.Port, k.APIServer, k.Token, k.CAFile, strconv.FormatBool(k.InsecureSkipTLSVerify), strconv.FormatBool(k.AuthoritativeEmpty))
	}
	return strings.Join(parts, "\x1f")
}
