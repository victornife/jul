// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/affinity"
	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/logthrottle"
	"jul/internal/resilience"
)

// ErrNoAvailableBackend is returned by Pick when every backend is in cooldown.
var ErrNoAvailableBackend = errors.New("no available upstream backend")

// ErrBackendAtCapacity is returned by Pick when every otherwise-eligible backend
// is already at max_active_per_backend. It is deliberately distinct from
// ErrNoAvailableBackend: both are 503 to a client, but one asks the operator to
// raise a limit and the other to look at backend health.
var ErrBackendAtCapacity = errors.New("all upstream backends are at capacity")

// dialFailureLogInterval bounds how often AllowDialFailureLog admits a
// heartbeat for one pool, independent of request/connection volume.
const dialFailureLogInterval = 10 * time.Second

// Pool is a named set of backends fronted by a load-balancing strategy and
// passive health checking.
type poolMetricGate struct {
	mu      sync.RWMutex
	retired bool

	// The gauges are labeled by name alone while each scheme has its own pool.
	// publishMu serializes reading the live pools with writing the gauge.
	publishMu sync.Mutex
	serving   atomic.Pointer[[]*Pool]
}

// publish reports the largest count across p and the live pools sharing its
// name, so one scheme cannot report zero while another still has members.
func (g *poolMetricGate) publish(p *Pool, hook func(string, int), count func(*Pool) int) {
	g.publishMu.Lock()
	defer g.publishMu.Unlock()
	n := count(p)
	if serving := g.serving.Load(); serving != nil {
		for _, sibling := range *serving {
			n = max(n, count(sibling))
		}
	}
	hook(p.name, n)
}

func backendCount(p *Pool) int { return len(p.Backends()) }

func (g *poolMetricGate) retire() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.retired = true
	g.mu.Unlock()
}

type Pool struct {
	name     string
	scheme   string
	strategy string
	balancer Balancer
	probeTLS atomic.Pointer[backendtls.TransportEvidence]

	// hash is the consistent_hash key source and fallback; the zero value for
	// every other strategy. Both are fixed at construction, which is why a
	// changed [upstreams.hash] block rebuilds the pool (upstreamMeta).
	hash         affinity.Source
	hashFallback string
	// affinityHook, when set, counts each keyed request's extraction outcome
	// by bounded status. It is set once by the registry.
	affinityHook func(pool, status string)

	// circuitHook is applied to every backend built after it is set, so a
	// discovery refresh does not silently stop reporting transitions.
	circuitHook atomic.Pointer[func(BackendState)]

	// conns counts physical connections open to this pool's backends. net/http
	// enforces MaxConnsPerHost internally and exposes no live count, so Jul's own
	// dialer is the only honest source.
	conns atomic.Int64

	// circuit is the pool's breaker configuration. It is an atomic pointer
	// because a reload retunes it in place while the discovery refresher may be
	// building backends from it on another goroutine.
	circuit atomic.Pointer[circuitParams]

	// healthHook, when set, is called on a passive-health transition (a dial or
	// request failure tripping a backend's cooldown, or a success clearing it).
	// It shares the active checker's HealthHook so a transition looks the same
	// on the gauge and the Console health-history panel regardless of which
	// mechanism caused it. It is set once by the registry and never by Pick's
	// callers directly, so it survives UpdateBackends and reuse across reload.
	healthHook HealthHook

	// dialLog throttles the per-pool dial-failure log heartbeat (AllowDialFailureLog).
	// It lives on the pool rather than a caller-local variable so stream and HTTP
	// share one bounded signal per backend pool, and — for a named upstream, which
	// the registry reuses across reload — a reload cannot reset it.
	dialLog logthrottle.Limiter

	// dynamic is true when the pool's backend set is owned by a discovery
	// refresher rather than a static server list. Dynamic snapshots read from
	// the live pool at request time so discovery convergence is visible to
	// in-flight requests; static snapshots freeze the backend set at commit.
	dynamic            bool
	memberDrainTracked bool

	// backends holds the current backend set as an immutable slice published
	// via an atomic pointer, so Pick performs a lock-free read on the hot path
	// while UpdateBackends swaps the whole set atomically.
	backends      atomic.Pointer[[]*Backend]
	probeInterval atomic.Int64

	// updateMu serializes UpdateBackends so concurrent updates (config reload
	// and dynamic service discovery) each merge against a stable snapshot.
	updateMu sync.Mutex
	// Paired HTTP pools also use updateMu for first dispatch and eligibility
	// transitions. closedSince is the start of continuous closed-member
	// eligibility, not a provider refresh timestamp or a second health verdict.
	dispatchOwners atomic.Int32
	closedSince    time.Time

	// done is closed by Close to stop pool-owned goroutines (active health
	// checks in Y1-05, discovery refreshers in Y2-05).
	done      chan struct{}
	closeOnce sync.Once
	// Serialize health-count publication with pool retirement. A draining
	// attempt can still report its outcome but cannot write this live gauge.
	healthMetricsMu sync.Mutex

	// Discovery is an auxiliary Boundary-C worker whose policy generation can
	// change while this backend pool stays alive for already-admitted requests.
	// Keep its cancellation/fencing separate from Close: a policy Publish must
	// stop generation A from starting another refresh immediately, without
	// retiring the pool admission/circuit state still referenced by old handlers.
	discoveryMu          sync.Mutex
	discoveryEpoch       atomic.Uint64
	discoveryCancel      context.CancelFunc
	discoveryLastSuccess atomic.Int64
	discoveryProgress    DiscoveryProgress
	// discoveryInstalls counts installed discovery results, so a reload can
	// tell whether its preflight result has been superseded. Under discoveryMu.
	discoveryInstalls uint64

	// admission bounds the pool's in-flight logical work and owns the resolved
	// resilience policy. It is created with the pool and never replaced, which is
	// what preserves counters and parked waiters across a policy swap.
	admission *Admission

	// budget is the pool-scoped retry allowance. Like admission it is created
	// once and never replaced: a policy swap changes the percentage and leaves
	// the accumulated window alone, so a reload cannot grant a fresh retry burst.
	budget *Budget

	// policyMu linearizes SetPolicy against RecordApplicationAttempt so a late
	// application response cannot open a live circuit after circuit_on rollback.
	policyMu sync.RWMutex

	metricGate          *poolMetricGate
	onRetryAttempt      atomic.Pointer[func(pool string, stop StopReason)]
	onRetryBudgetDenied atomic.Pointer[func(pool string)]
	// jitter overrides fullJitter in deterministic tests; nil in production.
	jitter func(time.Duration) time.Duration
}

// NewPool builds a Pool from an upstream config. scheme is the proxy scheme
// (http or https) applied to each backend address.
func NewPool(cfg config.UpstreamConfig, scheme string) (*Pool, error) {
	if len(cfg.Servers) == 0 && !discoveryEnabled(cfg.Discovery) {
		return nil, fmt.Errorf("upstream %q has no servers", cfg.Name)
	}
	policy, err := resilience.Resolve(cfg.Resilience.Options())
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", cfg.Name, err)
	}
	p := &Pool{
		name:       cfg.Name,
		scheme:     scheme,
		strategy:   cfg.Strategy,
		dynamic:    discoveryEnabled(cfg.Discovery),
		done:       make(chan struct{}),
		admission:  NewAdmission(policy),
		budget:     NewBudget(policy.RetryBudgetPercent()),
		metricGate: &poolMetricGate{},
	}
	if cfg.Strategy == "consistent_hash" && cfg.Hash != nil {
		p.hash = affinity.NewSource(cfg.Hash.Key, cfg.Hash.Name)
		p.hashFallback = cfg.Hash.Fallback
	}
	p.balancer = p.newBalancer()
	p.circuit.Store(&circuitParams{
		maxFails:       cfg.CircuitMaxFails(),
		failTimeout:    cfg.CircuitFailTimeout(),
		halfOpenProbes: cfg.Resilience.HalfOpenProbes(),
	})
	bs := buildBackends(cfg.Servers, scheme, p.circuitParams())
	p.backends.Store(&bs)
	return p, nil
}

// buildBackends constructs backend instances from server configs.
func buildBackends(servers []config.UpstreamServer, scheme string, cp circuitParams) []*Backend {
	backends := make([]*Backend, 0, len(servers))
	for _, s := range servers {
		backends = append(backends, newBackend(s, scheme, cp))
	}
	return backends
}

// newBackend builds a single backend with a normalized weight (minimum 1). A
// unix-socket address produces a backend with no URL: there is nothing
// meaningful to put in one, and consumers read Network and Address instead.
func newBackend(s config.UpstreamServer, scheme string, cp circuitParams) *Backend {
	b := newBackendFor(s.Address, s.Weight, "", scheme, cp)
	b.maintenance.Store(s.Maintenance)
	b.backup.Store(s.Backup)
	return b
}

// newBackendFor builds one backend from its resolved parts. id is the
// provider's logical identity, empty when there is none.
func newBackendFor(rawAddress string, weight int, id, scheme string, cp circuitParams) *Backend {
	if weight < 1 {
		weight = 1
	}
	network, address := ParseSocketAddress(rawAddress)
	b := &Backend{
		Address: address,
		Network: network,
		scheme:  scheme,
		id:      id,
	}
	if network == NetworkTCP {
		b.URL = &url.URL{Scheme: scheme, Host: address}
	}
	b.affinityID = affinity.Identity(network, address)
	b.affinitySum = affinity.Sum(b.affinityID)
	b.setWeight(weight)
	// A backend is healthy until an active checker (if any) proves otherwise.
	b.activeHealthy.Store(true)
	b.circuit = newCircuit(cp.maxFails, cp.failTimeout, cp.halfOpenProbes)
	return b
}

// circuitParams is the pool's breaker configuration, snapshotted for the
// backends it is about to build.
type circuitParams struct {
	maxFails       int
	failTimeout    time.Duration
	halfOpenProbes int
}

func (p *Pool) circuitParams() circuitParams { return *p.circuit.Load() }

// setCircuitLimits retunes every backend's breaker in place, so a reload of
// these thresholds does not discard accumulated failure state — which is the
// moment an operator is most likely to be watching it.
func (p *Pool) setCircuitLimits(cp circuitParams) {
	p.updateMu.Lock()
	defer p.updateMu.Unlock()
	p.circuit.Store(&cp)
	for _, b := range p.Backends() {
		b.circuit.setLimits(cp.maxFails, cp.failTimeout, cp.halfOpenProbes)
	}
}

// ForceClose closes a backend's circuit from outside the request path,
// reporting whether it changed anything. It exists for the active health
// checker, which has evidence no in-band result can provide.
func (p *Pool) ForceClose(b *Backend) bool {
	p.updateMu.Lock()
	changed, notify := b.circuit.forceCloseQuiet()
	if changed {
		p.refreshClosedSince()
	}
	p.updateMu.Unlock()
	if notify != nil {
		notify()
	}
	return changed
}

func (p *Pool) publishActiveHealth(b *Backend, healthy bool) bool {
	p.updateMu.Lock()
	b.setActiveHealthy(healthy)
	var recovered bool
	var notify func()
	if healthy {
		recovered, notify = b.circuit.forceCloseQuiet()
	}
	p.refreshClosedSince()
	p.updateMu.Unlock()
	if notify != nil {
		notify()
	}
	return recovered
}

// Name returns the pool name.
func (p *Pool) Name() string { return p.name }

// Dynamic reports whether this pool's backend set is driven by dynamic service
// discovery rather than a static server list.
func (p *Pool) Dynamic() bool { return p != nil && p.dynamic }

// TracksMemberDrain reports whether this named static HTTP pool participates in member retirement.
func (p *Pool) TracksMemberDrain() bool { return p.memberDrainTracked }

// Admission returns the pool's admission owner. Callers admit before doing any
// upstream work and release exactly once when that work ends.
func (p *Pool) Admission() *Admission { return p.admission }

// Policy returns the pool's resolved resilience policy. It never returns nil.
func (p *Pool) Policy() *resilience.Policy { return p.admission.Policy() }

// SetPolicy swaps the pool's resolved resilience policy. This is the whole of a
// resilience reload: no pool is rebuilt, so admission counters, parked waiters
// and backend state all survive.
func (p *Pool) SetPolicy(policy *resilience.Policy) {
	p.policyMu.Lock()
	p.admission.SetPolicy(policy)
	p.budget.SetPercent(policy.RetryBudgetPercent())
	p.policyMu.Unlock()
}

// RecordApplicationAttempt records the passive-health verdict for an
// application response, linearizing both circuit_on enablement and rollback
// against SetPolicy under policyMu while invoking all external callbacks after
// releasing policyMu. Ordinary non-error responses (OutcomeNone, e.g. 200 OK)
// bypass policyMu completely.
func (p *Pool) RecordApplicationAttempt(at Attempt, outClass OutcomeClass, fallback AttemptClassification) (bool, AttemptClassification) {
	if p == nil {
		return false, fallback
	}
	if outClass == OutcomeNone {
		return p.RecordAttempt(at, fallback), fallback
	}
	p.policyMu.RLock()
	applied := fallback
	if p.Policy().CircuitOn().Contains(outClass) {
		applied = BackendApplicationFailure()
	}
	var (
		changed bool
		healthy bool
		notify  func()
	)
	if at.Valid() {
		p.updateMu.Lock()
		switch applied.Health() {
		case HealthFailure:
			changed, notify = at.circuit.failureQuiet(at.adm)
		case HealthSuccess:
			changed, notify = at.circuit.successQuiet(at.adm)
			healthy = true
		default:
			at.circuit.releaseProbe(at.adm)
		}
		if changed {
			p.refreshClosedSince()
		}
		p.updateMu.Unlock()
	}
	p.policyMu.RUnlock()
	if notify != nil {
		notify()
	}
	if changed && p.healthHook != nil {
		p.healthHook(p.name, at.Address, healthy)
	}
	return changed, applied
}

// HealthyCount returns how many backends the active health checks currently
// consider healthy. It is deliberately not "eligible": circuit state is reported
// separately, so one number never conflates two different reasons a backend is
// out of rotation.
func (p *Pool) HealthyCount() int {
	n := 0
	for _, b := range p.Backends() {
		if b.ActiveHealthy() {
			n++
		}
	}
	return n
}

func (p *Pool) publishHealthyCount(hook func(string, int)) {
	p.healthMetricsMu.Lock()
	defer p.healthMetricsMu.Unlock()
	select {
	case <-p.done:
		return
	default:
		p.metricGate.publish(p, hook, (*Pool).HealthyCount)
	}
}

// Backends returns the current backend set (for inspection/representative URL).
// The returned slice is shared and must not be modified by callers.
func (p *Pool) Backends() []*Backend { return *p.backends.Load() }

// Pick selects an available backend and increments its in-flight counter. The
// caller must call Release exactly once when the request completes.
func (p *Pool) Pick() (Attempt, error) {
	return p.pickExcluding(nil)
}

// Release decrements a backend's in-flight counter.
func (p *Pool) Release(b *Backend) {
	if b != nil {
		b.Release()
	}
}

// MarkSuccess records a successful request. It reports whether this call is the
// one that returned the backend to rotation, so a caller can log the recovery
// transition exactly once instead of on every subsequent success.
//
// It takes the Attempt rather than the Backend because the result has to be
// attributed to the generation that authorised it. A request admitted before
// the circuit opened can complete long after it recovered, and crediting that
// success to the current generation would clear failures it knows nothing
// about.
func (p *Pool) MarkSuccess(at Attempt) bool {
	if !at.Valid() {
		return false
	}
	if !at.adm.probe {
		return at.circuit.success(at.adm)
	}
	p.updateMu.Lock()
	recovered, notify := at.circuit.successQuiet(at.adm)
	if recovered {
		p.refreshClosedSince()
	}
	p.updateMu.Unlock()
	if notify != nil {
		notify()
	}
	if recovered && p.healthHook != nil {
		p.healthHook(p.name, at.Address, true)
	}
	return recovered
}

// MarkFailure records a failed request. It reports whether this call is the one
// that took the backend out of rotation, so a caller can log that transition
// once instead of on every subsequent failure against an already-open circuit.
func (p *Pool) MarkFailure(at Attempt) bool {
	if !at.Valid() {
		return false
	}
	p.updateMu.Lock()
	tripped, notify := at.circuit.failureQuiet(at.adm)
	if tripped {
		p.refreshClosedSince()
	}
	p.updateMu.Unlock()
	if notify != nil {
		notify()
	}
	if tripped && p.healthHook != nil {
		p.healthHook(p.name, at.Address, false)
	}
	return tripped
}

// ReleaseProbe returns a half-open probe allowance without recording a verdict,
// for an attempt that was admitted but never reached the backend. Without it a
// request abandoned between selection and dial would hold a probe slot until
// the half-open window expired.
func (p *Pool) ReleaseProbe(at Attempt) {
	if at.Valid() && at.adm.probe {
		p.updateMu.Lock()
		at.circuit.releaseProbe(at.adm)
		p.updateMu.Unlock()
	}
}

// SetCircuitHook wires the circuit-transition hook onto every current backend
// and onto those built later. It is set once by the registry.
func (p *Pool) SetCircuitHook(h func(pool string, to BackendState)) {
	if h == nil {
		return
	}
	name := p.name
	fn := func(to BackendState) {
		p.withActiveMetrics(func() { h(name, to) })
	}
	p.circuitHook.Store(&fn)
	for _, b := range p.Backends() {
		b.circuit.setTransitionHook(fn)
	}
}

// applyCircuitHook installs the pool's transition hook on a freshly built
// backend set, so a discovery refresh does not silently stop reporting.
func (p *Pool) applyCircuitHook(backends []*Backend) {
	fn := p.circuitHook.Load()
	if fn == nil {
		return
	}
	for _, b := range backends {
		b.circuit.setTransitionHook(*fn)
	}
}

// SetHealthHook wires the passive-health transition hook. It is called once by
// the registry when a pool is built, using the same HealthHook as the active
// checker (RegistryOptions.OnHealth), so passive and active transitions feed
// one gauge and one Console health-history entry per backend.
func (p *Pool) SetHealthHook(h HealthHook) { p.healthHook = h }

// SetRetryHooks wires bounded retry-attempt and budget-denial metric callbacks.
// Late completions after pool-name retirement are fenced under metricGate so
// retired pool series are never recreated after DeletePartialMatch across any
// number of draining pool generations.
func (p *Pool) SetRetryHooks(onAttempt func(pool string, stop StopReason), onBudgetDenied func(pool string)) {
	if p == nil {
		return
	}
	if onAttempt != nil {
		p.onRetryAttempt.Store(&onAttempt)
	} else {
		p.onRetryAttempt.Store(nil)
	}
	if onBudgetDenied != nil {
		p.onRetryBudgetDenied.Store(&onBudgetDenied)
	} else {
		p.onRetryBudgetDenied.Store(nil)
	}
}

// retireMetrics permanently silences retry and budget metric callbacks on this
// pool's metric gate strictly before OnPoolRetired deletes Prometheus series.
func (p *Pool) retireMetrics() {
	if p == nil || p.metricGate == nil {
		return
	}
	p.metricGate.retire()
}

func (p *Pool) withActiveMetrics(fn func()) {
	if p == nil {
		return
	}
	if p.metricGate == nil {
		fn()
		return
	}
	p.metricGate.mu.RLock()
	retired := p.metricGate.retired
	if !retired {
		fn()
	}
	p.metricGate.mu.RUnlock()
}

func (p *Pool) observeRetryAttempts(retriesMade int, stop StopReason) {
	if retriesMade <= 0 || p == nil {
		return
	}
	fn := p.onRetryAttempt.Load()
	if fn == nil {
		return
	}
	p.withActiveMetrics(func() {
		for range retriesMade {
			(*fn)(p.name, stop)
		}
	})
}

func (p *Pool) observeRetryBudgetDenied() {
	if p == nil {
		return
	}
	fn := p.onRetryBudgetDenied.Load()
	if fn == nil {
		return
	}
	p.withActiveMetrics(func() {
		(*fn)(p.name)
	})
}

func (p *Pool) jitterFn() func(time.Duration) time.Duration {
	if p != nil && p.jitter != nil {
		return p.jitter
	}
	return fullJitter
}

// AllowDialFailureLog reports whether a throttled dial-failure heartbeat may be
// logged now for this pool. Callers still count every failure regardless of
// this result; it only bounds the log line, matching the counter-plus-throttle
// shape used elsewhere in the codebase (internal/logthrottle) rather than
// dropping the signal entirely.
func (p *Pool) AllowDialFailureLog() bool { return p.dialLog.Allow(dialFailureLogInterval) }

// UpdateBackends atomically replaces the pool's backend set, preserving the
// runtime state (in-flight count, passive-failure cooldown) of any backend
// whose network and address are unchanged. New identities get fresh backends;
// removed backends are dropped (in-flight requests already holding a pointer
// keep working until they Release). This is the seam used by config reload and
// dynamic service discovery to update upstreams without a restart.
//
// The reuse key is logical ID, network and address; scheme is fixed by the
// owning pool. Including weight, as an older key did, made a Consul or DNS-SRV
// weight flap silently discard that backend's in-flight accounting and failure
// history — exactly when an operator is watching them. A changed weight is
// applied in place; Backend.weight is atomic and the hot-path reader holds
// weightedRR's mutex.
func (p *Pool) UpdateBackends(servers []config.UpstreamServer) {
	cp := p.circuitParams()
	next := make([]*Backend, 0, len(servers))
	for _, s := range servers {
		next = append(next, newBackend(s, p.scheme, cp))
	}
	p.replaceBackends(next)
}

// UpdateTargets applies a discovered target set, preserving state by the
// provider's logical identity where it offers one.
//
// It exists so discovery does not have to launder its results through the
// public server config, which has no place to put an identity and no reason to
// grow one: a pod UID is not something an operator writes in a TOML file.
func (p *Pool) UpdateTargets(targets []Target) {
	p.updateTargets(targets)
}

func (p *Pool) updateTargets(targets []Target) bool {
	cp := p.circuitParams()
	next := make([]*Backend, 0, len(targets))
	for _, t := range targets {
		next = append(next, newBackendFor(t.Address, t.Weight, t.ID, p.scheme, cp))
	}
	return p.replaceBackends(next)
}

// reuseKey is what decides whether an incoming backend is the same backend as
// one already in the pool.
//
// A provider identity narrows the address rather than replacing it: a new pod
// at a recycled address is a different workload and starts with clean state,
// which is the whole point. It deliberately does not let a backend survive an
// address change — Address is read without a lock by the dial path, so
// rewriting it in place would be a data race, and a moved workload is a
// different place to connect regardless of what it calls itself.
type reuseKey struct {
	id      string
	network string
	address string
}

func keyFor(b *Backend) reuseKey {
	return reuseKey{id: b.id, network: b.Network, address: b.Address}
}

func (p *Pool) replaceBackends(next []*Backend) bool {
	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	current := p.Backends()
	changed := len(current) != len(next)
	prev := make(map[reuseKey][]*Backend, len(current))
	for _, b := range current {
		key := keyFor(b)
		prev[key] = append(prev[key], b)
	}

	// Resumes are applied before withdrawals, so a reload that swaps which
	// member is in maintenance never leaves both withdrawn in between.
	// Promotions precede demotions for the same reason.
	var withdraw, demote []*Backend
	for i, b := range next {
		k := keyFor(b)
		matches := prev[k]
		if len(matches) == 0 {
			changed = true
			continue
		}
		existing := matches[0]
		changed = changed || existing.Weight() != b.Weight() || existing.Maintenance() != b.Maintenance() || existing.Backup() != b.Backup()
		existing.setWeight(b.Weight())
		if b.Maintenance() {
			withdraw = append(withdraw, existing)
		} else {
			existing.setMemberIntent(false, existing.Backup())
		}
		if b.Backup() {
			demote = append(demote, existing)
		} else {
			existing.setMemberIntent(existing.Maintenance(), false)
		}
		next[i] = existing
		prev[k] = matches[1:]
	}
	for _, b := range withdraw {
		b.setMemberIntent(true, b.Backup())
	}
	for _, b := range demote {
		b.setMemberIntent(b.Maintenance(), true)
	}
	p.applyCircuitHook(next)
	p.backends.Store(&next)
	p.balancer.updateBackends(next)
	p.refreshClosedSince()
	return changed
}

// Close stops the pool's background goroutines. It is idempotent and safe to
// call from reload paths that replace a pool with a freshly built one. Parked
// waiters are woken and rejected rather than left holding a pool that no longer
// has a health checker or a discovery refresher behind it.
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.StopDiscovery()
		p.healthMetricsMu.Lock()
		close(p.done)
		p.healthMetricsMu.Unlock()
		p.admission.Retire()
	})
}

// StopDiscovery fences and cancels only the current discovery worker. It does
// not retire the pool or its admission state. This is the #94 Publish seam: a
// Consul/Kubernetes worker built under policy A cannot begin another refresh
// after policy B is committed, while old handler-generation requests can keep
// using this pool until their normal generation retirement.
func (p *Pool) StopDiscovery() {
	if p == nil {
		return
	}
	p.discoveryMu.Lock()
	p.discoveryEpoch.Add(1) // fence any result already in flight
	if p.discoveryCancel != nil {
		p.discoveryCancel()
		p.discoveryCancel = nil
	}
	p.discoveryLastSuccess.Store(0)
	p.resetDiscoveryProgress()
	p.discoveryMu.Unlock()
}

func (p *Pool) beginDiscoveryGeneration(provider string, egressGeneration uint64) (context.Context, uint64) {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if p.discoveryCancel != nil {
		p.discoveryCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.discoveryCancel = cancel
	epoch := p.discoveryEpoch.Add(1)
	p.discoveryLastSuccess.Store(0)
	p.resetDiscoveryProgress()
	p.discoveryProgress.Worker = epoch
	p.discoveryProgress.Provider = provider
	p.discoveryProgress.EgressGeneration = egressGeneration
	if p.discoveryProgress.MemberSource == "" && len(p.Backends()) != 0 {
		p.discoveryProgress.MemberSource = "configured_seed"
	}
	return ctx, epoch
}

func (p *Pool) discoveryGenerationCurrent(epoch uint64) bool {
	return p != nil && p.discoveryEpoch.Load() == epoch
}

// applyDiscoveryTargets linearizes a successful discovery result against a
// policy-generation Publish. Holding discoveryMu across the epoch check and
// UpdateTargets removes the check/update race: either the A result commits
// before StopDiscovery acquires the lock, or StopDiscovery advances the epoch
// first and A is discarded. It can never pass the check under A and write after
// B has fenced the worker.
func (p *Pool) applyDiscoveryTargets(epoch uint64, m discoveryMembership, acceptedAt time.Time, hooks DiscoveryHooks) bool {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if p.discoveryEpoch.Load() != epoch {
		return false
	}
	progress := &p.discoveryProgress
	progress.Changed = p.installDiscoveryMembership(m, "worker", acceptedAt)
	if progress.Outcome != "" && !progress.Outcome.Accepted() {
		progress.RecoveredAt = acceptedAt
	}
	progress.Outcome, progress.Refreshing = DiscoveryAccepted, false
	if m.authoritativeEmpty {
		progress.Outcome = DiscoveryAcceptedEmpty
	}
	progress.AcceptedAt, progress.FinishedAt = acceptedAt, acceptedAt
	p.discoveryLastSuccess.Store(acceptedAt.UnixNano())
	if hooks.OnBackends != nil {
		p.metricGate.publish(p, hooks.OnBackends, backendCount)
	}
	if hooks.OnBackendsHealthy != nil {
		p.publishHealthyCount(hooks.OnBackendsHealthy)
	}
	return true
}

// DiscoveryLastSuccess returns the current discovery worker's last accepted
// result. The zero time means that worker has not accepted one.
func (p *Pool) DiscoveryLastSuccess() time.Time {
	if p == nil {
		return time.Time{}
	}
	n := p.discoveryLastSuccess.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// Done returns a channel closed when the pool is closed. Pool-owned goroutines
// (active health checks, discovery refreshers) select on it to exit.
func (p *Pool) Done() <-chan struct{} { return p.done }
